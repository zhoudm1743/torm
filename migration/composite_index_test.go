package migration

import (
	"reflect"
	"testing"

	"github.com/zhoudm1743/torm/db"
)

// 复合唯一索引/复合索引的标签解析
func TestCompositeIndexTagParsing(t *testing.T) {
	type Pair struct {
		UserID  int `torm:"type:int,unique_index:uk_user_email"`
		EmailID int `torm:"type:int,unique_index:uk_user_email"`
		Tenant  int `torm:"type:int,index:idx_tenant_time"`
		Created int `torm:"type:int,index:idx_tenant_time"`
	}
	ma := NewModelAnalyzer()
	cols, err := ma.AnalyzeModelForMigration(reflect.TypeOf(Pair{}))
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]ModelColumn{}
	for _, c := range cols {
		byName[c.Name] = c
	}
	if byName["user_id"].UniqueGroup != "uk_user_email" || byName["email_id"].UniqueGroup != "uk_user_email" {
		t.Errorf("复合唯一组解析失败: %+v", byName)
	}
	if byName["tenant"].IndexGroup != "idx_tenant_time" || byName["created"].IndexGroup != "idx_tenant_time" {
		t.Errorf("复合索引组解析失败: %+v", byName)
	}
	// index:btree 仍按索引类型处理，不产生组名
	type Typed struct {
		A int `torm:"type:int,index:btree"`
	}
	cols2, _ := ma.AnalyzeModelForMigration(reflect.TypeOf(Typed{}))
	if cols2[0].IndexGroup != "" || cols2[0].IndexType != "btree" {
		t.Errorf("index:btree 语义被破坏: %+v", cols2[0])
	}
}

// SQLite 实测：复合唯一索引真实约束（重复组合被拒，换组合成功）
func TestCompositeUniqueIndexEnforced(t *testing.T) {
	conn, err := db.NewSQLiteConnection(&db.Config{Driver: "sqlite", Database: ":memory:"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Connect(); err != nil {
		t.Fatal(err)
	}

	am := NewAutoMigrator(conn)
	cols := []ModelColumn{
		{Name: "id", Type: ColumnTypeInt, PrimaryKey: true, AutoIncrement: true},
		{Name: "user_id", Type: ColumnTypeInt, UniqueGroup: "uk_pair"},
		{Name: "email_id", Type: ColumnTypeInt, UniqueGroup: "uk_pair"},
	}
	createSQL := am.buildCreateTableSQL("composite_pairs", cols, "sqlite")
	if _, err := conn.Exec(createSQL); err != nil {
		t.Fatalf("建表失败: %v\n%s", err, createSQL)
	}
	if err := am.createIndexes("composite_pairs", cols, "sqlite"); err != nil {
		t.Fatalf("建索引失败: %v", err)
	}
	if _, err := conn.Exec("INSERT INTO composite_pairs (user_id, email_id) VALUES (1, 1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("INSERT INTO composite_pairs (user_id, email_id) VALUES (1, 2)"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("INSERT INTO composite_pairs (user_id, email_id) VALUES (1, 1)"); err == nil {
		t.Fatal("复合唯一索引未生效：重复组合插入成功")
	}
}