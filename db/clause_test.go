package db

import (
	"strings"
	"testing"
)

// clauseCompile 编译断言辅助
func clauseCompile(t *testing.T, e Expr, wantFrag string, wantArgs int) {
	t.Helper()
	s, args := e.build()
	if !strings.Contains(s, wantFrag) {
		t.Errorf("片段不含 %q: %s", wantFrag, s)
	}
	if len(args) != wantArgs {
		t.Errorf("参数数=%d, 期望 %d: %s", len(args), wantArgs, s)
	}
}

func TestClauseCompile(t *testing.T) {
	clauseCompile(t, Eq("a", 1), "a = ?", 1)
	clauseCompile(t, And(Eq("a", 1), Eq("b", 2)), "(a = ? AND b = ?)", 2)
	clauseCompile(t, Or(Gt("b", 2), Like("c", "x%")), "(b > ? OR c LIKE ?)", 2)
	clauseCompile(t, Not(IsNull("d")), "(NOT (d IS NULL))", 0)
	clauseCompile(t, In("e", 1, 2, 3), "e IN (?, ?, ?)", 3)
	clauseCompile(t, NotIn("e", 1, 2), "e NOT IN (?, ?)", 2)
	clauseCompile(t, Between("f", 1, 10), "f BETWEEN ? AND ?", 2)
	clauseCompile(t, NotBetween("f", 1, 10), "f NOT BETWEEN ? AND ?", 2)

	// 嵌套分组：AND 内嵌 OR
	e := And(Eq("a", 1), Or(Gt("b", 2), Like("c", "x%")))
	s, _ := e.build()
	if s != "(a = ? AND (b > ? OR c LIKE ?))" {
		t.Errorf("嵌套分组渲染错误: %s", s)
	}

	// 子查询比较：值槽内联子 SQL
	sub := NewQueryBuilder("").From("orders").Select("user_id").Where("amount", ">", 100)
	e2 := Gt("id", sub)
	s2, a2 := e2.build()
	if !strings.Contains(s2, "id > (SELECT user_id FROM orders WHERE amount > ?)") {
		t.Errorf("子查询比较渲染错误: %s", s2)
	}
	if len(a2) != 1 || a2[0] != 100 {
		t.Errorf("子查询参数错误: %v", a2)
	}

	// IN 子查询
	e3 := In("uid", NewQueryBuilder("").From("orders").Select("user_id").Where("paid", "=", true))
	s3, _ := e3.build()
	if !strings.Contains(s3, "uid IN (SELECT user_id FROM orders WHERE paid = ?)") {
		t.Errorf("IN 子查询渲染错误: %s", s3)
	}
}

// TestClauseRoundTrip 端到端：WhereExpr + 子查询 + UNION（sqlite 实测）
func TestClauseRoundTrip(t *testing.T) {
	manager := NewDbManager()
	t.Cleanup(func() { manager.CloseAll() })
	if err := manager.SetConfig("clause_test", &Config{Driver: "sqlite", Database: ":memory:"}); err != nil {
		t.Fatal(err)
	}
	conn, err := manager.Connection("clause_test")
	if err != nil {
		t.Fatal(err)
	}
	defaultManagerOverride(conn)

	if _, err := RawExec(`CREATE TABLE users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT, age INTEGER, city TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := RawExec(`CREATE TABLE orders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER, amount INTEGER)`); err != nil {
		t.Fatal(err)
	}
	uid1, _ := Table("users").Insert(map[string]interface{}{"name": "A", "age": 30, "city": "BJ"})
	uid2, _ := Table("users").Insert(map[string]interface{}{"name": "B", "age": 40, "city": "SH"})
	Table("users").Insert(map[string]interface{}{"name": "C", "age": 50, "city": "BJ"})
	Table("orders").Insert(map[string]interface{}{"user_id": uid1, "amount": 200})
	Table("orders").Insert(map[string]interface{}{"user_id": uid2, "amount": 50})

	// 1. Clause 嵌套分组：(city='BJ' AND (age>=30 AND age<50))
	rows, err := Table("users").WhereExpr(
		And(Eq("city", "BJ"), And(Gte("age", 30), Lt("age", 50))),
	).Get()
	if err != nil || len(rows) != 1 || rows[0]["name"] != "A" {
		t.Errorf("WhereExpr 嵌套: err=%v rows=%v", err, rows)
	}

	// 2. OR 组 + NOT
	rows, err = Table("users").WhereExpr(
		And(Not(IsNull("name")), Or(Eq("age", 30), Eq("age", 50))),
	).Get()
	if err != nil || len(rows) != 2 {
		t.Errorf("WhereExpr NOT+OR: err=%v rows=%v", err, rows)
	}

	// 3. Where 值子查询：年龄 >= 子查询结果(50) 的用户 → 只有 C(50)
	rows, err = Table("users").Where("age", ">=", Table("orders").Select("amount").Where("amount", "<", 100)).Get()
	if err != nil || len(rows) != 1 || rows[0]["name"] != "C" {
		t.Errorf("Where 子查询值: err=%v rows=%v", err, rows)
	}

	// 4. WhereInSub
	rows, err = Table("users").WhereInSub("id",
		Table("orders").Select("user_id").Where("amount", ">", 100)).Get()
	if err != nil || len(rows) != 1 || rows[0]["name"] != "A" {
		t.Errorf("WhereInSub: err=%v rows=%v", err, rows)
	}

	// 5. SelectSub：每用户订单数
	rows, err = Table("users").Select("name").SelectSub(
		Table("orders").Select("COUNT(*)").Where("orders.user_id", "=", "users.id"), "order_cnt",
	).OrderBy("id", "ASC").Get()
	if err != nil || len(rows) != 3 {
		t.Errorf("SelectSub: err=%v rows=%v", err, rows)
	}

	// 6. UNION：BJ 用户 UNION ALL SH 用户
	rows, err = Table("users").Select("name").Where("city", "=", "BJ").
		UnionAll(Table("users").Select("name").Where("city", "=", "SH")).Get()
	if err != nil || len(rows) != 3 {
		t.Errorf("UnionAll: err=%v rows=%v", err, rows)
	}
}

// defaultManagerOverride 将默认管理器的 default 连接替换为指定连接（测试辅助）
func defaultManagerOverride(conn Connection) {
	m := DefaultManager()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connections["default"] = conn
}
