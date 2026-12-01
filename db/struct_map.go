package db

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// ScanMode 扫描模式：严格模式对未映射列/类型转换失败报错，宽松模式静默跳过
type ScanMode int

const (
	// ScanLenient 宽松模式（默认）：未映射列忽略、类型转换失败保留零值
	ScanLenient ScanMode = iota
	// ScanStrict 严格模式：未映射列或类型转换失败返回错误
	ScanStrict
)

// structMapper 结构体与数据库行/列的反射映射
// 独立于 model 包实现（db 不能反向依赖 model），列名解析规则保持一致：
// torm标签 column:/db: > json标签 > 字段名蛇形

// structFieldColumn 解析结构体字段对应的数据库列名；返回空串表示该字段不参与映射
func structFieldColumn(field reflect.StructField) string {
	if field.PkgPath != "" {
		return "" // 未导出字段
	}
	if field.Anonymous {
		return "" // 嵌入结构体（如 BaseModel）不作为列
	}
	if t := field.Tag.Get("torm"); t != "" {
		for _, part := range strings.Split(t, ",") {
			part = strings.TrimSpace(part)
			if part == "-" || part == "ignore" {
				return ""
			}
			if strings.HasPrefix(part, "column:") {
				return strings.TrimPrefix(part, "column:")
			}
			if strings.HasPrefix(part, "db:") {
				return strings.TrimPrefix(part, "db:")
			}
		}
	}
	if j := field.Tag.Get("json"); j != "" {
		name := strings.Split(j, ",")[0]
		if name != "" && name != "-" {
			return name
		}
	}
	return simpleSnake(field.Name)
}

// simpleSnake 最小可用蛇形命名（大小写边界切分，不处理复数）
func simpleSnake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			prev := rune(s[i-1])
			if (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') {
				b.WriteByte('_')
			}
		}
		b.WriteRune(r)
	}
	return strings.ToLower(b.String())
}

// structToMap 将结构体实例映射为 列名->值（InsertMany 用）。
// skipZeroAutoInc 为 true 时跳过自增主键的零值（交由数据库生成），避免显式插 0/"" 触发唯一冲突
func structToMap(v reflect.Value, skipZeroAutoInc bool) map[string]interface{} {
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}
	data := make(map[string]interface{}, v.NumField())
	t := v.Type()
	for i := 0; i < v.NumField(); i++ {
		field := t.Field(i)
		col := structFieldColumn(field)
		if col == "" {
			continue
		}
		fv := v.Field(i)
		if skipZeroAutoInc && isAutoIncrementField(field) && fv.IsZero() {
			continue
		}
		data[col] = fv.Interface()
	}
	return data
}

// isAutoIncrementField 判断字段是否标记了自增
func isAutoIncrementField(field reflect.StructField) bool {
	tag := field.Tag.Get("torm")
	for _, part := range strings.Split(tag, ",") {
		p := strings.ToLower(strings.TrimSpace(part))
		if p == "auto_increment" || p == "autoincrement" || p == "auto_inc" {
			return true
		}
	}
	return false
}

// mapRowToStruct 把查询结果行填充到结构体指针（GetMany/First 用）。
// 支持指针字段（自动分配）与 sql.Scanner 自定义类型；mode 控制严格/宽松。
func mapRowToStruct(row map[string]interface{}, dest interface{}, mode ScanMode) error {
	v := reflect.ValueOf(dest)
	if v.Kind() != reflect.Ptr || v.Elem().Kind() != reflect.Struct {
		return NewError(ErrCodeInvalidParameter, "dest 必须是结构体指针")
	}
	v = v.Elem()
	t := v.Type()

	mapped := make(map[string]bool, len(row))
	var strictErrs []string

	for i := 0; i < v.NumField(); i++ {
		col := structFieldColumn(t.Field(i))
		if col == "" {
			continue
		}
		val, ok := row[col]
		if !ok {
			continue
		}
		mapped[col] = true
		if val == nil {
			// 显式 NULL：指针字段保持 nil，值字段保持零值
			continue
		}
		if err := setFieldValue(v.Field(i), val); err != nil && mode == ScanStrict {
			strictErrs = append(strictErrs, fmt.Sprintf("列 %s: %v", col, err))
		}
	}

	if mode == ScanStrict {
		for col := range row {
			if !mapped[col] {
				strictErrs = append(strictErrs, fmt.Sprintf("列 %s 无对应结构体字段", col))
			}
		}
		if len(strictErrs) > 0 {
			return NewErrorf(ErrCodeInvalidParameter, "严格扫描失败: %s", strings.Join(strictErrs, "; "))
		}
	}
	return nil
}

// setFieldValue 带宽松类型转换的字段赋值，返回转换失败原因（供严格模式收集）。
// 处理顺序：sql.Scanner 自定义类型 > 指针字段（分配+递归） > 内建类型转换
func setFieldValue(field reflect.Value, val interface{}) error {
	if !field.CanSet() {
		return nil
	}

	// sql.Scanner 自定义类型（如 DeletedAt/JSONField）：交给类型的 Scan 实现
	if field.CanAddr() {
		if scanner, ok := field.Addr().Interface().(sql.Scanner); ok {
			return scanner.Scan(val)
		}
	}
	// 指针字段：分配底层值后递归
	if field.Kind() == reflect.Ptr {
		elem := reflect.New(field.Type().Elem())
		if err := setFieldValue(elem.Elem(), val); err != nil {
			return err
		}
		field.Set(elem)
		return nil
	}

	switch field.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if field.Type() == reflect.TypeOf(time.Duration(0)) {
			return nil
		}
		switch n := val.(type) {
		case int64:
			field.SetInt(n)
		case int:
			field.SetInt(int64(n))
		case float64:
			field.SetInt(int64(n))
		case []byte:
			var x int64
			if _, err := fmt.Sscanf(string(n), "%d", &x); err != nil {
				return fmt.Errorf("无法把 %q 转为整数", string(n))
			}
			field.SetInt(x)
		default:
			return fmt.Errorf("无法把 %T 转为整数", val)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		switch n := val.(type) {
		case int64:
			field.SetUint(uint64(n))
		case float64:
			field.SetUint(uint64(n))
		default:
			return fmt.Errorf("无法把 %T 转为无符号整数", val)
		}
	case reflect.Float32, reflect.Float64:
		switch n := val.(type) {
		case float64:
			field.SetFloat(n)
		case int64:
			field.SetFloat(float64(n))
		case []byte:
			var x float64
			if _, err := fmt.Sscanf(string(n), "%g", &x); err != nil {
				return fmt.Errorf("无法把 %q 转为浮点", string(n))
			}
			field.SetFloat(x)
		default:
			return fmt.Errorf("无法把 %T 转为浮点", val)
		}
	case reflect.String:
		switch s := val.(type) {
		case string:
			field.SetString(s)
		case []byte:
			field.SetString(string(s))
		case time.Time:
			field.SetString(s.Format("2006-01-02 15:04:05"))
		default:
			return fmt.Errorf("无法把 %T 转为字符串", val)
		}
	case reflect.Bool:
		switch b := val.(type) {
		case bool:
			field.SetBool(b)
		case int64:
			field.SetBool(b != 0)
		case []byte:
			field.SetBool(string(b) == "1" || strings.EqualFold(string(b), "true"))
		default:
			return fmt.Errorf("无法把 %T 转为布尔", val)
		}
	case reflect.Struct:
		if field.Type() == reflect.TypeOf(time.Time{}) {
			switch tt := val.(type) {
			case time.Time:
				field.Set(reflect.ValueOf(tt))
			case string:
				ts, err := time.Parse("2006-01-02 15:04:05", tt)
				if err != nil {
					return fmt.Errorf("无法解析时间 %q", tt)
				}
				field.Set(reflect.ValueOf(ts))
			default:
				return fmt.Errorf("无法把 %T 转为 time.Time", val)
			}
		}
	case reflect.Slice:
		if b, ok := val.([]byte); ok && field.Type().Elem().Kind() == reflect.Uint8 {
			field.SetBytes(b)
		}
	}
	return nil
}

// driver.Valuer 类型（自定义出参）由 database/sql 在执行层自动处理，
// InsertMany 的 structToMap 直接透传字段值即可，无需额外逻辑。
var _ = driver.Valuer(nil)

// sliceElementType 解析切片的元素类型（InsertMany/GetMany 入参校验）
func sliceElementType(src interface{}) (reflect.Type, error) {
	v := reflect.ValueOf(src)
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return nil, NewError(ErrCodeInvalidParameter, "入参必须是切片或数组")
	}
	t := v.Type().Elem()
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil, NewError(ErrCodeInvalidParameter, "切片元素必须是结构体")
	}
	return t, nil
}
