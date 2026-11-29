package db

import (
	"fmt"
	"strings"
)

// Clause 组合条件表达式树（包装层设计）：
// 表达式编译为带括号的分组片段 + 绑定值，落入现有 WhereCondition{Raw, Values} 通道，
// 占位符统一输出 "?"，由 QueryBuilder 按方言重编号（$N / @pN），执行引擎零改动。
//
//	q.Where(db.Group(db.Eq("a", 1), db.Or(db.Gt("b", 2), db.Like("c", "x%"))))
//	// WHERE (a = ? AND (b > ? OR c LIKE ?))

// Expr 条件表达式节点
type Expr interface {
	// build 渲染为 ? 风格 SQL 片段与绑定值
	build() (string, []interface{})
}

// exprLeaf 叶子：col op ?
type exprLeaf struct {
	col string
	op  string
	val interface{}
}

func (e *exprLeaf) build() (string, []interface{}) {
	if sub, ok := e.val.(*QueryBuilder); ok {
		sql, args := subQuestionSQL(sub)
		return fmt.Sprintf("%s %s (%s)", e.col, e.op, sql), args
	}
	return fmt.Sprintf("%s %s ?", e.col, e.op), []interface{}{e.val}
}

// exprComposite 复合：AND / OR 分组
type exprComposite struct {
	op    string // "AND" | "OR"
	exprs []Expr
}

func (e *exprComposite) build() (string, []interface{}) {
	parts := make([]string, 0, len(e.exprs))
	var args []interface{}
	for _, ex := range e.exprs {
		s, a := ex.build()
		parts = append(parts, s)
		args = append(args, a...)
	}
	return "(" + strings.Join(parts, " "+e.op+" ") + ")", args
}

// exprNot NOT 分组
type exprNot struct{ e Expr }

func (e *exprNot) build() (string, []interface{}) {
	s, a := e.e.build()
	// 保证操作数被分组，避免 NOT a IS NULL 被解析为 (NOT a) IS NULL
	return "(NOT " + ensureGrouped(s) + ")", a
}

// ensureGrouped 片段未被括号包裹时补括号
func ensureGrouped(s string) string {
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		return s
	}
	return "(" + s + ")"
}

// exprIn IN / NOT IN
type exprIn struct {
	col    string
	values []interface{}
	not    bool
}

func (e *exprIn) build() (string, []interface{}) {
	op := "IN"
	if e.not {
		op = "NOT IN"
	}
	if len(e.values) == 1 {
		if sub, ok := e.values[0].(*QueryBuilder); ok {
			sql, args := subQuestionSQL(sub)
			return fmt.Sprintf("%s %s (%s)", e.col, op, sql), args
		}
	}
	ph := make([]string, len(e.values))
	for i := range e.values {
		ph[i] = "?"
	}
	return fmt.Sprintf("%s %s (%s)", e.col, op, strings.Join(ph, ", ")), e.values
}

// exprBetween BETWEEN ? AND ?
type exprBetween struct {
	col    string
	lo, hi interface{}
	not    bool
}

func (e *exprBetween) build() (string, []interface{}) {
	op := "BETWEEN"
	if e.not {
		op = "NOT BETWEEN"
	}
	return fmt.Sprintf("%s %s ? AND ?", e.col, op), []interface{}{e.lo, e.hi}
}

// exprNull IS NULL / IS NOT NULL
type exprNull struct {
	col string
	not bool
}

func (e *exprNull) build() (string, []interface{}) {
	if e.not {
		return e.col + " IS NOT NULL", nil
	}
	return e.col + " IS NULL", nil
}

// exprRaw 原生片段（保持 ? 风格）
type exprRaw struct {
	sql  string
	args []interface{}
}

func (e *exprRaw) build() (string, []interface{}) { return e.sql, e.args }

// 构造器

// Eq 等于
func Eq(col string, val interface{}) Expr { return &exprLeaf{col, "=", val} }

// Neq 不等于
func Neq(col string, val interface{}) Expr { return &exprLeaf{col, "!=", val} }

// Gt 大于（值可为 *QueryBuilder 子查询）
func Gt(col string, val interface{}) Expr { return &exprLeaf{col, ">", val} }

// Gte 大于等于
func Gte(col string, val interface{}) Expr { return &exprLeaf{col, ">=", val} }

// Lt 小于
func Lt(col string, val interface{}) Expr { return &exprLeaf{col, "<", val} }

// Lte 小于等于
func Lte(col string, val interface{}) Expr { return &exprLeaf{col, "<=", val} }

// Like 模糊匹配
func Like(col string, pattern string) Expr { return &exprLeaf{col, "LIKE", pattern} }

// In IN 列表（单元素为 *QueryBuilder 时编译为 IN 子查询）
func In(col string, values ...interface{}) Expr { return &exprIn{col: col, values: values} }

// NotIn NOT IN
func NotIn(col string, values ...interface{}) Expr {
	return &exprIn{col: col, values: values, not: true}
}

// Between 范围
func Between(col string, lo, hi interface{}) Expr { return &exprBetween{col: col, lo: lo, hi: hi} }

// NotBetween 范围外
func NotBetween(col string, lo, hi interface{}) Expr {
	return &exprBetween{col: col, lo: lo, hi: hi, not: true}
}

// IsNull 为空
func IsNull(col string) Expr { return &exprNull{col: col} }

// IsNotNull 非空
func IsNotNull(col string) Expr { return &exprNull{col: col, not: true} }

// Raw 原生条件（? 风格，由方言层重编号）
func Raw(sql string, args ...interface{}) Expr { return &exprRaw{sql: sql, args: args} }

// And 逻辑与分组
func And(exprs ...Expr) Expr { return &exprComposite{op: "AND", exprs: exprs} }

// Or 逻辑或分组
func Or(exprs ...Expr) Expr { return &exprComposite{op: "OR", exprs: exprs} }

// Group 与 And 等价（语义化别名，显式分组）
func Group(exprs ...Expr) Expr { return And(exprs...) }

// Not 逻辑非
func Not(e Expr) Expr { return &exprNot{e: e} }

// subQuestionSQL 以问号占位符风格构建子查询 SQL（抹掉子构建器的方言编号，
// 交由外层 QueryBuilder 统一重编号，避免 $N 冲突）
func subQuestionSQL(sub *QueryBuilder) (string, []interface{}) {
	if sub == nil {
		return "SELECT 1 WHERE 1=0", nil
	}
	// 拷贝并强制 ? 占位符风格（连接信息仍保留用于表名/驱动无关的构建），
	// 由外层 QueryBuilder 按方言统一重编号
	tmp := *sub
	tmp.forceQuestion = true
	return tmp.buildSelectSQL()
}
