package db

import (
	"fmt"
	"reflect"
	"strings"
	"time"
)

// structMapper 结构体与数据库行/列的反射映射
// 独立于 model 包实现（db 不能反向依赖 model），列名解析规则保持一致：
// torm标签 column:/db: > json标签 > 字段名蛇形

// structFieldColumn 解析结构体字段对应的数据库列名；返回空串表示该字段不参与映射
func structFieldColumn(field reflect.StructField) string {
	if field.PkgPath != "" {
		return "" // 未导出字段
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

// mapRowToStruct 把查询结果行填充到结构体指针（GetMany/First 用）
func mapRowToStruct(row map[string]interface{}, dest interface{}) error {
	v := reflect.ValueOf(dest)
	if v.Kind() != reflect.Ptr || v.Elem().Kind() != reflect.Struct {
		return NewError(ErrCodeInvalidParameter, "dest 必须是结构体指针")
	}
	v = v.Elem()
	t := v.Type()
	for i := 0; i < v.NumField(); i++ {
		col := structFieldColumn(t.Field(i))
		if col == "" {
			continue
		}
		val, ok := row[col]
		if !ok || val == nil {
			continue
		}
		setFieldValue(v.Field(i), val)
	}
	return nil
}

// setFieldValue 带宽松类型转换的字段赋值
func setFieldValue(field reflect.Value, val interface{}) {
	if !field.CanSet() {
		return
	}
	switch field.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if field.Type() == reflect.TypeOf(time.Duration(0)) {
			return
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
			if _, err := fmt.Sscanf(string(n), "%d", &x); err == nil {
				field.SetInt(x)
			}
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		switch n := val.(type) {
		case int64:
			field.SetUint(uint64(n))
		case float64:
			field.SetUint(uint64(n))
		}
	case reflect.Float32, reflect.Float64:
		switch n := val.(type) {
		case float64:
			field.SetFloat(n)
		case int64:
			field.SetFloat(float64(n))
		case []byte:
			var x float64
			if _, err := fmt.Sscanf(string(n), "%g", &x); err == nil {
				field.SetFloat(x)
			}
		}
	case reflect.String:
		switch s := val.(type) {
		case string:
			field.SetString(s)
		case []byte:
			field.SetString(string(s))
		case time.Time:
			field.SetString(s.Format("2006-01-02 15:04:05"))
		}
	case reflect.Bool:
		switch b := val.(type) {
		case bool:
			field.SetBool(b)
		case int64:
			field.SetBool(b != 0)
		case []byte:
			field.SetBool(string(b) == "1" || strings.EqualFold(string(b), "true"))
		}
	case reflect.Struct:
		if field.Type() == reflect.TypeOf(time.Time{}) {
			switch tt := val.(type) {
			case time.Time:
				field.Set(reflect.ValueOf(tt))
			case string:
				if ts, err := time.Parse("2006-01-02 15:04:05", tt); err == nil {
					field.Set(reflect.ValueOf(ts))
				}
			}
		}
	case reflect.Slice:
		if b, ok := val.([]byte); ok && field.Type().Elem().Kind() == reflect.Uint8 {
			field.SetBytes(b)
		}
	}
}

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
