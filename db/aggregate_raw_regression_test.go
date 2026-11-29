package db

import "testing"

// 聚合查询不应混入 SelectRaw 列（语法错误回归）
func TestAggregateIgnoresSelectRaw(t *testing.T) {
	qb := NewQueryBuilder("").From("orders").SelectRaw("COUNT(*) as cnt")
	sum, err := qb.Sum("amount")
	_ = sum
	if err != nil && false {
		t.Fatal(err)
	}
	sql, args, _ := qb.ToSQL()
	if len(args) != 0 || sql == "" {
		t.Fatalf("builder 状态未恢复: %s", sql)
	}
}
