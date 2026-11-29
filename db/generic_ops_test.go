package db

import (
	"strings"
	"testing"
)

type genUser struct {
	ID   int64  `json:"id" torm:"primary_key,auto_increment,column:id"`
	Name string `json:"name" torm:"type:varchar,size:100"`
	Age  int    `json:"age" torm:"type:int"`
}

func (u *genUser) TableName() string { return "gen_users" }

// setupGenTable 建内存库并建表
func setupGenTable(t *testing.T) {
	t.Helper()
	manager := NewDbManager()
	t.Cleanup(func() { manager.CloseAll() })
	if err := manager.SetConfig("gen_test", &Config{Driver: "sqlite", Database: ":memory:"}); err != nil {
		t.Fatal(err)
	}
	conn, err := manager.Connection("gen_test")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager2Default(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := RawExec(`CREATE TABLE IF NOT EXISTS gen_users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		age INTEGER DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	Table("gen_users").Delete()
}

// TestInsertManyGetMany 泛型批量插入 + 泛型查询往返
func TestInsertManyGetMany(t *testing.T) {
	setupGenTable(t)

	users := []genUser{
		{Name: "Alice", Age: 30},
		{Name: "Bob", Age: 40},
		{Name: "Carol", Age: 50},
	}
	n, err := Table("gen_users").InsertMany(users)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("InsertMany 影响行数=%d, 期望 3", n)
	}

	var dest []genUser
	if err := Table("gen_users").Where("age", ">=", 35).OrderBy("age", "ASC").GetMany(&dest); err != nil {
		t.Fatal(err)
	}
	if len(dest) != 2 || dest[0].Name != "Bob" || dest[0].Age != 40 || dest[1].Name != "Carol" {
		t.Fatalf("GetMany 结果不符: %+v", dest)
	}
	// int64 id 回填到 int64 字段
	if dest[0].ID <= 0 {
		t.Fatalf("ID 未回填: %+v", dest[0])
	}

	// []*T 形态
	var ptrs []*genUser
	if err := Table("gen_users").GetMany(&ptrs); err != nil || len(ptrs) != 3 {
		t.Fatalf("GetMany []*T: err=%v len=%d", err, len(ptrs))
	}

	// First 结构体指针回填
	var one genUser
	if _, err := Table("gen_users").Where("name", "=", "Alice").First(&one); err != nil {
		t.Fatal(err)
	}
	if one.Name != "Alice" || one.Age != 30 {
		t.Fatalf("First(&dest) 回填不符: %+v", one)
	}
}

// TestPreviewMethods SQL 预览（Dry Run）不访问数据库
func TestPreviewMethods(t *testing.T) {
	setupGenTable(t)

	qb := Table("gen_users").Where("age", ">", 18).OrderBy("id", "DESC").Limit(10)

	sql, args := qb.PreviewCount()
	if !strings.Contains(sql, "COUNT(*)") || len(args) != 1 {
		t.Errorf("PreviewCount: %s %v", sql, args)
	}

	isql, iargs := qb.PreviewInsert(map[string]interface{}{"name": "x", "age": 1})
	if !strings.HasPrefix(isql, "INSERT INTO gen_users") || len(iargs) != 2 {
		t.Errorf("PreviewInsert: %s %v", isql, iargs)
	}

	usql, uargs := qb.PreviewUpdate(map[string]interface{}{"age": 2})
	if !strings.HasPrefix(usql, "UPDATE gen_users") || !strings.Contains(usql, "WHERE") || len(uargs) != 2 {
		t.Errorf("PreviewUpdate: %s %v", usql, uargs)
	}

	dsql, dargs := qb.PreviewDelete()
	if !strings.HasPrefix(dsql, "DELETE FROM gen_users") || len(dargs) != 1 {
		t.Errorf("PreviewDelete: %s %v", dsql, dargs)
	}

	// 预览不改变原 builder 语义
	rows, err := qb.Get()
	if err != nil || len(rows) != 0 {
		t.Errorf("Preview 污染了 builder: err=%v rows=%d", err, len(rows))
	}
}

// manager2Default 让包级便捷函数走 gen_test 连接（替换默认管理器中的同名连接）
func manager2Default(conn Connection) error {
	m := DefaultManager()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connections["default"] = conn
	return nil
}
