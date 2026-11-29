package db

import "testing"

// TestWhereThreeArgForms 回归：三参 Where/OrWhere 必须区分
// 「SQL 占位符 + 多值」与「列名/操作符/值」两种形态。
// 此前 Where("a = ? AND b = ?", v1, v2) 被误判为列名形式，生成畸形 SQL。
func TestWhereThreeArgForms(t *testing.T) {
	// SQL 占位符 + 两个值（README  documented 用法）
	qb := NewQueryBuilder("x").From("users").
		Where("status = ? AND age >= ?", "active", 18)
	if len(qb.whereConditions) != 1 {
		t.Fatalf("期望 1 个条件，实际 %d", len(qb.whereConditions))
	}
	cond := qb.whereConditions[0]
	if cond.Raw != "status = ? AND age >= ?" {
		t.Errorf("Raw 不符: %q", cond.Raw)
	}
	if len(cond.Values) != 2 || cond.Values[0] != "active" || cond.Values[1] != 18 {
		t.Errorf("Values 不符: %v", cond.Values)
	}
	if cond.Column != "" || cond.Operator != "" {
		t.Errorf("被误判为列名形式: Column=%q Operator=%q", cond.Column, cond.Operator)
	}

	// 列名/操作符/值 形式不受影响
	qb2 := NewQueryBuilder("x").From("users").Where("name", "=", "john")
	cond2 := qb2.whereConditions[0]
	if cond2.Column != "name" || cond2.Operator != "=" || cond2.Value != "john" {
		t.Errorf("列名形式被破坏: %+v", cond2)
	}

	// OrWhere 同样区分
	qb3 := NewQueryBuilder("x").From("users").
		OrWhere("email = ? OR username = ?", "a@b.c", "abc")
	cond3 := qb3.whereConditions[0]
	if cond3.Raw != "email = ? OR username = ?" || len(cond3.Values) != 2 || cond3.Logic != "OR" {
		t.Errorf("OrWhere SQL 形式不符: %+v", cond3)
	}
	qb4 := NewQueryBuilder("x").From("users").OrWhere("age", ">", 18)
	cond4 := qb4.whereConditions[0]
	if cond4.Column != "age" || cond4.Operator != ">" || cond4.Logic != "OR" {
		t.Errorf("OrWhere 列名形式被破坏: %+v", cond4)
	}
}
