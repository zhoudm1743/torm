package db

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestParseTimeTagPart 验证时间标签解析（精度/格式后缀）
func TestParseTimeTagPart(t *testing.T) {
	tfm := NewTimeFieldManager()

	tests := []struct {
		part      string
		isCreate  bool
		isUpdate  bool
		precision string
		format    string
	}{
		{"auto_create_time", true, false, "", ""},
		{"auto_update_time", false, true, "", ""},
		{"auto_create_time:milli", true, false, "milli", ""},
		{"auto_update_time:nano", false, true, "nano", ""},
		{"auto_create_time:unix", true, false, "", ""},
		{"auto_create_time:unixmilli", true, false, "milli", ""},
		{"auto_create_time:unixnano", true, false, "nano", ""},
		{"auto_create_time:format=2006-01-02", true, false, "", "2006-01-02"},
		{"auto_update_time:format=2006-01-02 15:04:05Z07:00", false, true, "", "2006-01-02 15:04:05Z07:00"},
		{"primary_key", false, false, "", ""},
		{"size:50", false, false, "", ""},
	}

	for _, tt := range tests {
		c, u, p, f := tfm.parseTimeTagPart(tt.part)
		if c != tt.isCreate || u != tt.isUpdate || p != tt.precision || f != tt.format {
			t.Errorf("parseTimeTagPart(%q) = (%v,%v,%q,%q), 期望 (%v,%v,%q,%q)",
				tt.part, c, u, p, f, tt.isCreate, tt.isUpdate, tt.precision, tt.format)
		}
	}
}

// TestConvertByFieldInfoPrecision 验证三种精度档位的转换
func TestConvertByFieldInfoPrecision(t *testing.T) {
	tfm := NewTimeFieldManager()
	tm := time.Date(2026, 11, 29, 10, 30, 45, 123456789, time.UTC)
	int64Type := reflect.TypeOf(int64(0))
	strType := reflect.TypeOf("")

	// int64 秒/毫秒/纳秒
	if v := tfm.convertByFieldInfo(tm, TimeFieldInfo{FieldType: int64Type}); v != tm.Unix() {
		t.Errorf("秒级 int64 = %v, 期望 %v", v, tm.Unix())
	}
	if v := tfm.convertByFieldInfo(tm, TimeFieldInfo{FieldType: int64Type, Precision: "milli"}); v != tm.UnixMilli() {
		t.Errorf("毫秒 int64 = %v, 期望 %v", v, tm.UnixMilli())
	}
	if v := tfm.convertByFieldInfo(tm, TimeFieldInfo{FieldType: int64Type, Precision: "nano"}); v != tm.UnixNano() {
		t.Errorf("纳秒 int64 = %v, 期望 %v", v, tm.UnixNano())
	}

	// string 默认布局按精度变化
	if v := tfm.convertByFieldInfo(tm, TimeFieldInfo{FieldType: strType}).(string); !strings.HasPrefix(v, "2026-11-29 10:30:45") {
		t.Errorf("秒级 string = %q", v)
	}
	if v := tfm.convertByFieldInfo(tm, TimeFieldInfo{FieldType: strType, Precision: "milli"}).(string); !strings.Contains(v, "2026-11-29 10:30:45.123") {
		t.Errorf("毫秒 string = %q", v)
	}

	// 自定义格式
	if v := tfm.convertByFieldInfo(tm, TimeFieldInfo{FieldType: strType, Format: "2006-01-02"}).(string); v != "2026-11-29" {
		t.Errorf("自定义格式 = %q, 期望 2026-11-29", v)
	}
	if v := tfm.convertByFieldInfo(tm, TimeFieldInfo{FieldType: strType, Format: time.RFC3339}).(string); v != "2026-11-29T10:30:45Z" {
		t.Errorf("RFC3339 = %q", v)
	}
}

// TestAnalyzeModelTimeFieldsWithPrecision 验证模型分析能提取精度与格式
func TestAnalyzeModelTimeFieldsWithPrecision(t *testing.T) {
	tfm := NewTimeFieldManager()

	type Model struct {
		ID        int64  `torm:"primary_key"`
		Millis    int64  `torm:"auto_create_time:milli,column:created_milli"`
		Nanos     int64  `torm:"auto_create_time:unixnano,column:created_nano"`
		Day       string `torm:"auto_create_time:format=2006-01-02,column:day"`
		UpdatedAt string `torm:"auto_update_time:milli"`
	}

	fields := tfm.AnalyzeModelTimeFields(&Model{})
	if len(fields) != 4 {
		t.Fatalf("期望4个时间字段, 得到 %d", len(fields))
	}

	byColumn := make(map[string]TimeFieldInfo)
	for _, f := range fields {
		byColumn[f.ColumnName] = f
	}

	if f := byColumn["created_milli"]; f.Precision != "milli" || !f.IsCreateTime {
		t.Errorf("created_milli 解析错误: %+v", f)
	}
	if f := byColumn["created_nano"]; f.Precision != "nano" {
		t.Errorf("created_nano 解析错误: %+v", f)
	}
	if f := byColumn["day"]; f.Format != "2006-01-02" {
		t.Errorf("day 格式解析错误: %+v", f)
	}
	if f := byColumn["updated_at"]; f.Precision != "milli" || !f.IsUpdateTime {
		t.Errorf("updated_at 解析错误: %+v", f)
	}
}

// TestProcessInsertDataWithPrecision 验证插入数据加工
func TestProcessInsertDataWithPrecision(t *testing.T) {
	tfm := NewTimeFieldManager()
	fields := []TimeFieldInfo{
		{ColumnName: "created_milli", FieldType: reflect.TypeOf(int64(0)), IsCreateTime: true, Precision: "milli"},
		{ColumnName: "day", FieldType: reflect.TypeOf(""), IsCreateTime: true, Format: "2006-01-02"},
	}

	result := tfm.ProcessInsertData(map[string]interface{}{"name": "x"}, fields)

	millis, ok := result["created_milli"].(int64)
	if !ok || millis <= 0 {
		t.Errorf("created_milli = %v (%T)", result["created_milli"], result["created_milli"])
	}
	if day, ok := result["day"].(string); !ok || len(day) != 10 {
		t.Errorf("day = %v", result["day"])
	}
	if result["name"] != "x" {
		t.Errorf("原有数据丢失: %v", result)
	}
}
