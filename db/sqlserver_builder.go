package db

import (
	"fmt"
	"strings"
)

// SQLServerBuilderImpl SQL Server SQL构建器完整实现
// SQL Server 使用 @pN 占位符和 [方括号] 标识符引用
type SQLServerBuilderImpl struct {
	*BaseBuilder
}

// NewSQLServerBuilderImpl 创建SQL Server构建器
func NewSQLServerBuilderImpl() *SQLServerBuilderImpl {
	return &SQLServerBuilderImpl{
		BaseBuilder: NewBaseBuilder(PlaceholderQuestion, "["),
	}
}

// BuildSelect 构建SELECT语句
func (b *SQLServerBuilderImpl) BuildSelect(q interface{}) (string, []interface{}) {
	data := ExtractQueryData(q)
	if data == nil {
		return "", nil
	}

	var sql strings.Builder
	var args []interface{}
	argIndex := 0

	// SELECT子句
	sql.WriteString(b.BuildSelectClause(data.SelectColumns, data.Distinct))

	// FROM子句
	sql.WriteString(b.BuildFromClause(data.Table))

	// JOIN子句
	joinSQL := b.BuildJoinClause(data.JoinClauses, &argIndex, &args)
	sql.WriteString(joinSQL)

	// WHERE子句
	whereSQL := b.BuildWhereClause(data.WhereConditions, &argIndex, &args)
	sql.WriteString(whereSQL)

	// GROUP BY子句
	sql.WriteString(b.BuildGroupByClause(data.GroupByColumns))

	// HAVING子句
	havingSQL := b.BuildHavingClause(data.HavingConditions, &argIndex, &args)
	sql.WriteString(havingSQL)

	// ORDER BY子句
	sql.WriteString(b.BuildOrderByClause(data.OrderByColumns))

	// LIMIT和OFFSET子句（SQL Server使用OFFSET...FETCH，需要ORDER BY）
	if data.LimitCount > 0 || data.OffsetCount > 0 {
		if len(data.OrderByColumns) == 0 {
			sql.WriteString(" ORDER BY (SELECT NULL)")
		}
		offset := data.OffsetCount
		if offset < 0 {
			offset = 0
		}
		if data.LimitCount > 0 {
			sql.WriteString(fmt.Sprintf(" OFFSET %d ROWS FETCH NEXT %d ROWS ONLY", offset, data.LimitCount))
		} else {
			sql.WriteString(fmt.Sprintf(" OFFSET %d ROWS", offset))
		}
	}

	return sql.String(), args
}

// BuildInsert 构建INSERT语句
func (b *SQLServerBuilderImpl) BuildInsert(table string, data map[string]interface{}) (string, []interface{}) {
	return b.BaseBuilder.BuildInsertSQL(table, data)
}

// BuildInsertBatch 构建批量INSERT语句
func (b *SQLServerBuilderImpl) BuildInsertBatch(table string, data []map[string]interface{}) (string, []interface{}) {
	return b.BaseBuilder.BuildInsertBatchSQL(table, data)
}

// BuildUpdate 构建UPDATE语句
func (b *SQLServerBuilderImpl) BuildUpdate(q interface{}, data map[string]interface{}) (string, []interface{}) {
	queryData := ExtractQueryData(q)
	if queryData == nil {
		return "", nil
	}
	return b.BaseBuilder.BuildUpdateSQL(queryData.Table, data, queryData.WhereConditions)
}

// BuildDelete 构建DELETE语句
func (b *SQLServerBuilderImpl) BuildDelete(q interface{}) (string, []interface{}) {
	queryData := ExtractQueryData(q)
	if queryData == nil {
		return "", nil
	}
	return b.BaseBuilder.BuildDeleteSQL(queryData.Table, queryData.WhereConditions)
}

// BuildCount 构建COUNT语句
func (b *SQLServerBuilderImpl) BuildCount(q interface{}) (string, []interface{}) {
	queryData := ExtractQueryData(q)
	if queryData == nil {
		return "", nil
	}
	return b.BaseBuilder.BuildCountSQL(queryData.Table, queryData.WhereConditions, queryData.JoinClauses)
}

// BuildAggregate 构建聚合语句
func (b *SQLServerBuilderImpl) BuildAggregate(q interface{}, fn string, field string) (string, []interface{}) {
	queryData := ExtractQueryData(q)
	if queryData == nil {
		return "", nil
	}
	return b.BaseBuilder.BuildAggregateSQL(queryData.Table, fn, field, queryData.WhereConditions, queryData.JoinClauses)
}

// QuoteIdentifier 引用标识符（SQL Server使用方括号）
func (b *SQLServerBuilderImpl) QuoteIdentifier(name string) string {
	if name == "*" {
		return name
	}
	// 处理带表前缀的字段名 (table.column)
	if strings.Contains(name, ".") {
		parts := strings.Split(name, ".")
		quoted := make([]string, len(parts))
		for i, part := range parts {
			if part == "*" {
				quoted[i] = part
			} else {
				quoted[i] = "[" + part + "]"
			}
		}
		return strings.Join(quoted, ".")
	}
	return "[" + name + "]"
}

// QuotePlaceholder 返回占位符（SQL Server使用@pN）
func (b *SQLServerBuilderImpl) QuotePlaceholder(index int) string {
	return fmt.Sprintf("@p%d", index+1)
}

// GetPlaceholderStyle 获取占位符风格
func (b *SQLServerBuilderImpl) GetPlaceholderStyle() PlaceholderStyle {
	return PlaceholderQuestion
}

// SQL Server特定功能

// BuildInsertOutput 构建INSERT ... OUTPUT语句（SQL Server特有，用于返回插入的行）
func (b *SQLServerBuilderImpl) BuildInsertOutput(table string, data map[string]interface{}, outputColumns ...string) (string, []interface{}) {
	sql, args := b.BuildInsert(table, data)
	if sql == "" {
		return "", nil
	}

	if len(outputColumns) == 0 {
		outputColumns = []string{"INSERTED.id"}
	}

	columns := make([]string, len(outputColumns))
	for i, col := range outputColumns {
		if !strings.Contains(col, ".") {
			columns[i] = "INSERTED." + col
		} else {
			columns[i] = col
		}
	}

	sql = strings.Replace(sql, "VALUES", "OUTPUT "+strings.Join(columns, ", ")+" VALUES", 1)
	return sql, args
}

// BuildTopClause 构建TOP子句（SQL Server特有）
func (b *SQLServerBuilderImpl) BuildTopClause(n int) string {
	return fmt.Sprintf("TOP(%d) ", n)
}

// BuildForUpdate 构建WITH (UPDLOCK)提示（SQL Server的行锁方式不同）
func (b *SQLServerBuilderImpl) BuildForUpdate() string {
	return ""
}
