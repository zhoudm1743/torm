package db

import (
	"testing"
)

// FOR UPDATE：SQL 形态（mysql 驱动靠 e2e 验证，这里验证锁子句开关与 sqlite 无操作）
func TestForUpdateClause(t *testing.T) {
	setupGenTable(t)
	Table("gen_users").Insert(map[string]interface{}{"name": "L1", "age": 1})

	// sqlite：无操作，正常执行
	rows, err := Table("gen_users").ForUpdate().Get()
	if err != nil || len(rows) != 1 {
		t.Errorf("sqlite FOR UPDATE 应为无操作: err=%v rows=%d", err, len(rows))
	}
}

// UPSERT：sqlite 实测 ON CONFLICT
func TestUpsertOnConflict(t *testing.T) {
	setupGenTable(t)
	if _, err := RawExec("CREATE TABLE IF NOT EXISTS upsert_users (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE, age INTEGER)"); err != nil {
		t.Fatal(err)
	}
	Table("upsert_users").Delete()

	_, err := Table("upsert_users").OnConflict("name").DoUpdate("age").Insert(map[string]interface{}{"name": "u1", "age": 10})
	if err != nil {
		t.Fatal(err)
	}
	// 冲突更新
	_, err = Table("upsert_users").OnConflict("name").DoUpdate("age").Insert(map[string]interface{}{"name": "u1", "age": 99})
	if err != nil {
		t.Fatal(err)
	}
	row, _ := Table("upsert_users").Where("name", "=", "u1").First()
	if ageVal(row["age"]) != 99 {
		t.Errorf("UPSERT 更新未生效: %v", row["age"])
	}
	cnt, _ := Table("upsert_users").Count()
	if cnt != 1 {
		t.Errorf("UPSERT 不应产生重复行: %d", cnt)
	}

	// DoNothing
	_, err = Table("upsert_users").OnConflict("name").DoNothing().Insert(map[string]interface{}{"name": "u1", "age": 1})
	if err != nil {
		t.Fatal(err)
	}
	row, _ = Table("upsert_users").Where("name", "=", "u1").First()
	if ageVal(row["age"]) != 99 {
		t.Errorf("DoNothing 不应覆盖: %v", row["age"])
	}
}
