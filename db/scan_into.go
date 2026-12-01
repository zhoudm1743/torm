package db

import (
	"database/sql"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GetInto / FirstInto：强类型扫描路径。
// 与 Get()/First() 的 map 结果集相比，跳过每行 map 分配与装箱，
// 直接扫描到结构体字段（列名→字段映射按类型缓存，只反射一次）。

// structScanMeta 结构体扫描元数据（列名 → 字段索引）
type structScanMeta struct {
	fieldByCol map[string]int
}

var structMetaCache sync.Map // reflect.Type → *structScanMeta

func scanMetaFor(t reflect.Type) *structScanMeta {
	if cached, ok := structMetaCache.Load(t); ok {
		return cached.(*structScanMeta)
	}
	meta := &structScanMeta{fieldByCol: make(map[string]int, t.NumField())}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		meta.fieldByCol[scanColumnName(field)] = i
	}
	actual, _ := structMetaCache.LoadOrStore(t, meta)
	return actual.(*structScanMeta)
}

// scanColumnName 列名解析与 struct_map.go 的 structFieldColumn 统一
// （torm column:/db:/- > json > 蛇形，HTTPCode→httpcode 断词规则一致）
func scanColumnName(field reflect.StructField) string {
	return structFieldColumn(field)
}

// GetInto 查询并扫描到 *[]T 或 *[]*T
func (qb *QueryBuilder) GetInto(dest interface{}) error {
	sliceVal, elemType, isPtr, err := validateDest(dest)
	if err != nil {
		return err
	}

	sqlStr, args := qb.buildSelectSQL()
	rows, err := qb.queryRows(sqlStr, args)
	if err != nil {
		return err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return WrapError(err, ErrCodeQueryFailed, "获取结果列失败")
	}

	meta := scanMetaFor(elemType)
	result := reflect.MakeSlice(sliceVal.Type(), 0, 16)
	for rows.Next() {
		elem := reflect.New(elemType)
		if err := scanRowIntoStruct(rows, cols, elem.Elem(), meta, qb.scanMode); err != nil {
			return err
		}
		if isPtr {
			result = reflect.Append(result, elem)
		} else {
			result = reflect.Append(result, elem.Elem())
		}
	}
	if err := rows.Err(); err != nil {
		return WrapError(err, ErrCodeQueryFailed, "遍历查询结果失败")
	}

	sliceVal.Set(result)
	return nil
}

// FirstInto 查询第一条并扫描到 *T；无记录返回 ErrRecordNotFound
func (qb *QueryBuilder) FirstInto(dest interface{}) error {
	rv := reflect.ValueOf(dest)
	if rv.Kind() != reflect.Ptr || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		return ErrInvalidParameter.WithDetails("FirstInto 需要非空结构体指针")
	}

	prevLimit := qb.limitCount
	defer func() { qb.limitCount = prevLimit }()
	qb.Limit(1)
	sqlStr, args := qb.buildSelectSQL()
	rows, err := qb.queryRows(sqlStr, args)
	if err != nil {
		return err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return WrapError(err, ErrCodeQueryFailed, "获取结果列失败")
	}
	if !rows.Next() {
		return ErrRecordNotFound.WithContext("table", qb.tableName)
	}

	meta := scanMetaFor(rv.Elem().Type())
	if err := scanRowIntoStruct(rows, cols, rv.Elem(), meta, qb.scanMode); err != nil {
		return err
	}
	return rows.Err()
}

// queryRows 与 Get 一致的事务/连接选择逻辑
func (qb *QueryBuilder) queryRows(sqlStr string, args []interface{}) (*sql.Rows, error) {
	var rows *sql.Rows
	var err error
	if qb.transaction != nil {
		rows, err = qb.transaction.QueryContext(qb.ctx, sqlStr, args...)
	} else {
		conn, connErr := qb.getConnection()
		if connErr != nil {
			return nil, connErr
		}
		rows, err = conn.QueryContext(qb.ctx, sqlStr, args...)
	}
	if err != nil {
		return nil, WrapError(err, ErrCodeQueryFailed, "查询执行失败").
			WithContext("sql", sqlStr).
			WithContext("table", qb.tableName)
	}
	return rows, nil
}

func validateDest(dest interface{}) (sliceVal reflect.Value, elemType reflect.Type, isPtr bool, err error) {
	rv := reflect.ValueOf(dest)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return sliceVal, nil, false, ErrInvalidParameter.WithDetails("GetInto 需要非空切片指针")
	}
	sliceVal = rv.Elem()
	if sliceVal.Kind() != reflect.Slice {
		return sliceVal, nil, false, ErrInvalidParameter.WithDetails("GetInto 需要 *[]T 或 *[]*T")
	}
	elemType = sliceVal.Type().Elem()
	if elemType.Kind() == reflect.Ptr {
		isPtr = true
		elemType = elemType.Elem()
	}
	if elemType.Kind() != reflect.Struct {
		return sliceVal, nil, false, ErrInvalidParameter.WithDetails("GetInto 切片元素必须是结构体或结构体指针")
	}
	return sliceVal, elemType, isPtr, nil
}

// scanRowIntoStruct 整行先扫入暂存，再按类型转换赋值（兼容字符串时间、[]byte 等驱动差异）
func scanRowIntoStruct(rows *sql.Rows, cols []string, structVal reflect.Value, meta *structScanMeta, mode ScanMode) error {
	holders := make([]interface{}, len(cols))
	ptrs := make([]interface{}, len(cols))
	for i := range holders {
		ptrs[i] = &holders[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return WrapError(err, ErrCodeQueryFailed, "扫描行失败").
			WithDetails(fmt.Sprintf("扫描错误: %v", err))
	}
	var strictErrs []string
	for i, col := range cols {
		fi, ok := meta.fieldByCol[col]
		if !ok {
			if mode == ScanStrict {
				strictErrs = append(strictErrs, fmt.Sprintf("列 %s 无对应结构体字段", col))
			}
			continue
		}
		if err := assignScanValue(structVal.Field(fi), holders[i]); err != nil {
			if mode == ScanStrict {
				strictErrs = append(strictErrs, fmt.Sprintf("列 %s: %v", col, err))
				continue
			}
			return WrapError(err, ErrCodeQueryFailed, "字段赋值失败").
				WithContext("column", col).
				WithDetails(fmt.Sprintf("值 %v (%T) 无法赋给字段 %s", holders[i], holders[i], structVal.Type().Field(fi).Name))
		}
	}
	if mode == ScanStrict && len(strictErrs) > 0 {
		return NewErrorf(ErrCodeInvalidParameter, "严格扫描失败: %s", strings.Join(strictErrs, "; "))
	}
	return nil
}

// assignScanValue 把驱动返回值转换并赋给结构体字段
// 支持 sql.Scanner 自定义类型与指针字段（自动分配）
func assignScanValue(field reflect.Value, value interface{}) error {
	if value == nil {
		return nil
	}
	if !field.CanSet() {
		return fmt.Errorf("字段不可写")
	}

	// sql.Scanner 自定义类型优先
	if field.CanAddr() {
		if scanner, ok := field.Addr().Interface().(sql.Scanner); ok {
			return scanner.Scan(value)
		}
	}
	// 指针字段：分配底层值后递归
	if field.Kind() == reflect.Ptr {
		elem := reflect.New(field.Type().Elem())
		if err := assignScanValue(elem.Elem(), value); err != nil {
			return err
		}
		field.Set(elem)
		return nil
	}

	// 驱动原生类型直接可赋
	vv := reflect.ValueOf(value)
	if vv.Type().AssignableTo(field.Type()) {
		field.Set(vv)
		return nil
	}

	switch field.Kind() {
	case reflect.String:
		field.SetString(toStringValue(value))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := toInt64Value(value)
		if err != nil {
			return err
		}
		field.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := toInt64Value(value)
		if err != nil {
			return err
		}
		field.SetUint(uint64(n))
	case reflect.Float32, reflect.Float64:
		f, err := toFloat64Value(value)
		if err != nil {
			return err
		}
		field.SetFloat(f)
	case reflect.Bool:
		b, err := toBoolValue(value)
		if err != nil {
			return err
		}
		field.SetBool(b)
	case reflect.Struct:
		if field.Type() == reflect.TypeOf(time.Time{}) {
			t, err := toTimeValue(value)
			if err != nil {
				return err
			}
			field.Set(reflect.ValueOf(t))
		} else {
			return fmt.Errorf("不支持的结构体字段类型 %s", field.Type())
		}
	default:
		return fmt.Errorf("不支持的字段类型 %s", field.Type())
	}
	return nil
}

func toStringValue(value interface{}) string {
	switch v := value.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	case time.Time:
		return v.Format("2006-01-02 15:04:05")
	default:
		return fmt.Sprintf("%v", v)
	}
}

func toInt64Value(value interface{}) (int64, error) {
	switch v := value.(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case float64:
		return int64(v), nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case string:
		return strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	case []byte:
		return strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
	default:
		return 0, fmt.Errorf("无法转换为 int64: %T", value)
	}
}

func toFloat64Value(value interface{}) (float64, error) {
	switch v := value.(type) {
	case float64:
		return v, nil
	case int64:
		return float64(v), nil
	case string:
		return strconv.ParseFloat(strings.TrimSpace(v), 64)
	case []byte:
		return strconv.ParseFloat(strings.TrimSpace(string(v)), 64)
	default:
		return 0, fmt.Errorf("无法转换为 float64: %T", value)
	}
}

func toBoolValue(value interface{}) (bool, error) {
	switch v := value.(type) {
	case bool:
		return v, nil
	case int64:
		return v != 0, nil
	case string:
		return v == "1" || strings.EqualFold(v, "true"), nil
	case []byte:
		s := string(v)
		return s == "1" || strings.EqualFold(s, "true"), nil
	default:
		return false, fmt.Errorf("无法转换为 bool: %T", value)
	}
}

var timeLayouts = []string{
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05Z07:00",
	"2006-01-02",
}

func toTimeValue(value interface{}) (time.Time, error) {
	switch v := value.(type) {
	case time.Time:
		return v, nil
	case string:
		return parseTimeString(v)
	case []byte:
		return parseTimeString(string(v))
	case int64:
		return time.Unix(v, 0), nil
	default:
		return time.Time{}, fmt.Errorf("无法转换为 time.Time: %T", value)
	}
}

func parseTimeString(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range timeLayouts {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析时间: %q", s)
}
