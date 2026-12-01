package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "github.com/denisenkom/go-mssqldb" // SQL Server
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq" // PostgreSQL
	_ "modernc.org/sqlite"
)

// 性能优化：QueryBuilder对象池
var (
	queryBuilderPool = sync.Pool{
		New: func() interface{} {
			return &QueryBuilder{
				selectColumns:    make([]string, 0, 8),         // 预分配8个元素
				selectRaws:       make([]QuerySelectRaw, 0, 2), // 预分配2个元素
				whereConditions:  make([]WhereCondition, 0, 4), // 预分配4个元素
				joinClauses:      make([]JoinClause, 0, 2),     // 预分配2个元素
				orderByColumns:   make([]OrderByClause, 0, 2),  // 预分配2个元素
				groupByColumns:   make([]string, 0, 2),         // 预分配2个元素
				havingConditions: make([]WhereCondition, 0, 2), // 预分配2个元素
				timeFields:       make([]TimeFieldInfo, 0, 4),  // 预分配4个元素
				ctx:              context.Background(),
				baseCtx:          context.Background(),
			}
		},
	}

	// 预编译常用正则表达式
	placeholderRegex = regexp.MustCompile(`\?`)
	operatorRegex    = regexp.MustCompile(`^\s*(=|!=|<>|>|>=|<|<=|LIKE|NOT LIKE|IN|NOT IN|BETWEEN|NOT BETWEEN)\s*$`)
)

// QueryBuilder 查询构建器 - TORM的核心
type QueryBuilder struct {
	connection     Connection
	connectionName string // 连接名，延迟获取连接
	tableName      string
	model          interface{} // 关联的模型实例

	// 查询组件
	selectColumns    []string
	selectRaws       []QuerySelectRaw
	whereConditions  []WhereCondition
	joinClauses      []JoinClause
	orderByColumns   []OrderByClause
	groupByColumns   []string
	havingConditions []WhereCondition

	// 分页和限制
	limitCount  int
	offsetCount int

	// 事务相关
	transaction TxInterface

	// 缓存相关
	cacheEnabled bool
	cacheTTL     time.Duration
	cacheTags    []string
	cacheKey     string

	// 时间管理
	timeManager *TimeFieldManager
	timeFields  []TimeFieldInfo

	// UNION 子句
	unions []unionEntry

	// forceQuestion 强制 ? 占位符风格（子查询以中性风格构建后由外层重编号）
	forceQuestion bool

	// 行锁模式（FOR UPDATE / FOR SHARE）
	lockMode lockMode

	// UPSERT 冲突子句
	conflictCols   []string
	conflictUpdate []string
	conflictIgnore bool // MySQL INSERT IGNORE（DoNothing 语义）

	// scanMode 结构体扫描模式（严格/宽松）
	scanMode ScanMode

	// 上下文
	ctx        context.Context
	baseCtx    context.Context    // 基础上下文，用于派生超时/截止上下文
	cancelFunc context.CancelFunc // 用于提前取消查询
}

// QuerySelectRaw 原生SELECT表达式（含绑定参数）
type QuerySelectRaw struct {
	Raw      string
	Bindings []interface{}
}

// WhereCondition WHERE条件
type WhereCondition struct {
	Column   string
	Operator string
	Value    interface{}
	Logic    string        // AND, OR
	Raw      string        // 原生SQL
	Values   []interface{} // 原生SQL的参数
}

// JoinClause JOIN子句
type JoinClause struct {
	Type      string // LEFT, RIGHT, INNER, CROSS
	Table     string
	Condition string        // 条件字符串
	Raw       string        // 原生 SQL 条件
	Values    []interface{} // 绑定参数
}

// OrderByClause 排序子句
type OrderByClause struct {
	Column    string
	Direction string // ASC, DESC
	Raw       string // 原生排序表达式（OrderByRaw/OrderField），设置后Column/Direction被忽略
}

// NewQueryBuilder 创建新的查询构建器 - 连接池优化版本
func NewQueryBuilder(connectionName string) *QueryBuilder {
	// 从对象池获取QueryBuilder实例
	qb := queryBuilderPool.Get().(*QueryBuilder)

	// 重置和初始化
	qb.resetQueryBuilder()
	qb.connectionName = connectionName // 只存储连接名，不立即获取连接
	qb.timeManager = NewTimeFieldManager()

	return qb
}

// resetQueryBuilder 重置QueryBuilder到初始状态 - 性能优化
func (qb *QueryBuilder) resetQueryBuilder() {
	qb.connection = nil    // 清空连接引用
	qb.connectionName = "" // 清空连接名
	qb.tableName = ""
	qb.model = nil

	// 重用切片，只重置长度
	qb.selectColumns = qb.selectColumns[:0]
	qb.selectRaws = qb.selectRaws[:0]
	qb.whereConditions = qb.whereConditions[:0]
	qb.joinClauses = qb.joinClauses[:0]
	qb.orderByColumns = qb.orderByColumns[:0]
	qb.groupByColumns = qb.groupByColumns[:0]
	qb.havingConditions = qb.havingConditions[:0]
	qb.timeFields = qb.timeFields[:0]
	qb.unions = nil
	qb.scanMode = ScanLenient
	qb.lockMode = lockNone
	qb.conflictCols = nil
	qb.conflictUpdate = nil
	qb.conflictIgnore = false

	// 重置缓存相关字段
	qb.cacheEnabled = false
	qb.cacheTTL = 0
	qb.cacheTags = nil
	qb.cacheKey = ""

	// 释放未取消的上下文，并重置
	if qb.cancelFunc != nil {
		qb.cancelFunc()
		qb.cancelFunc = nil
	}
	qb.ctx = context.Background()
	qb.baseCtx = context.Background()
}

// Release 释放QueryBuilder回对象池 - 新增方法
func (qb *QueryBuilder) Release() {
	if qb != nil {
		qb.resetQueryBuilder()
		queryBuilderPool.Put(qb)
	}
}

// getConnection 延迟获取数据库连接 - 优化连接管理
func (qb *QueryBuilder) getConnection() (Connection, error) {
	// 如果已经有连接，直接返回
	if qb.connection != nil {
		return qb.connection, nil
	}

	// 使用连接名获取连接
	connectionName := qb.connectionName
	if connectionName == "" {
		connectionName = "default"
	}

	conn, err := DefaultManager().Connection(connectionName)
	if err != nil {
		return nil, fmt.Errorf("获取数据库连接失败: %w", err)
	}

	// 缓存连接引用
	qb.connection = conn
	return conn, nil
}

// GetConnection 获取连接名称
func (qb *QueryBuilder) GetConnection() string {
	return qb.connectionName
}

// Reset 重置查询状态但保持连接信息
func (qb *QueryBuilder) Reset() *QueryBuilder {
	// 保存连接信息
	conn := qb.connection
	connName := qb.connectionName
	timeManager := qb.timeManager

	// 重置查询状态
	qb.resetQueryBuilder()

	// 恢复连接信息
	qb.connection = conn
	qb.connectionName = connName
	qb.timeManager = timeManager

	return qb
}

// 注意：Table和Model函数已移至manager.go

// SetModel 设置关联的模型实例并分析时间字段
func (qb *QueryBuilder) SetModel(model interface{}) *QueryBuilder {
	qb.model = model
	if qb.timeManager != nil {
		qb.timeFields = qb.timeManager.AnalyzeModelTimeFields(model)
	}
	return qb
}

// GetModel 获取关联的模型实例
func (qb *QueryBuilder) GetModel() interface{} {
	return qb.model
}

// getTableNameFromModel 从模型获取表名
func getTableNameFromModel(model interface{}) string {
	// 优先检查模型是否实现了TableName方法（静态方法，推荐用法）
	if tableNameProvider, ok := model.(interface{ TableName() string }); ok {
		if tableName := tableNameProvider.TableName(); tableName != "" {
			return tableName
		}
	}

	// 其次检查模型是否实现了GetTableName方法（实例方法）
	if tableNameGetter, ok := model.(interface{ GetTableName() string }); ok {
		if tableName := tableNameGetter.GetTableName(); tableName != "" {
			return tableName
		}
	}

	// 如果模型是指针，检查指针指向的值是否实现了TableName或GetTableName方法
	modelValue := reflect.ValueOf(model)
	if modelValue.Kind() == reflect.Ptr && !modelValue.IsNil() {
		// 检查TableName方法
		if tableNameProvider, ok := modelValue.Interface().(interface{ TableName() string }); ok {
			if tableName := tableNameProvider.TableName(); tableName != "" {
				return tableName
			}
		}

		// 检查GetTableName方法
		if tableNameGetter, ok := modelValue.Interface().(interface{ GetTableName() string }); ok {
			if tableName := tableNameGetter.GetTableName(); tableName != "" {
				return tableName
			}
		}
	}

	// 如果模型是值类型，但包含BaseModel字段，尝试从BaseModel获取表名
	if modelValue.Kind() == reflect.Struct {
		// 查找BaseModel字段
		for i := 0; i < modelValue.NumField(); i++ {
			field := modelValue.Field(i)
			fieldType := modelValue.Type().Field(i)

			// 检查是否是BaseModel类型的字段
			if fieldType.Type.String() == "model.BaseModel" && field.CanInterface() {
				// 优先尝试TableName方法
				if tableNameProvider, ok := field.Interface().(interface{ TableName() string }); ok {
					if tableName := tableNameProvider.TableName(); tableName != "" {
						return tableName
					}
				}

				// 然后尝试GetTableName方法
				if baseModel, ok := field.Interface().(interface{ GetTableName() string }); ok {
					if tableName := baseModel.GetTableName(); tableName != "" {
						return tableName
					}
				}
			}
		}
	}

	// 如果没有TableName或GetTableName方法，则从类型名推断
	modelType := reflect.TypeOf(model)
	if modelType.Kind() == reflect.Ptr {
		modelType = modelType.Elem()
	}

	// 将结构体名转换为蛇形命名并复数化
	name := modelType.Name()
	snakeName := toSnakeCase(name)
	return pluralize(snakeName)
}

// pluralize 将单数名词转换为复数形式（简化版英文复数规则）
func pluralize(word string) string {
	if word == "" {
		return ""
	}

	// 特殊情况
	specialCases := map[string]string{
		"person":   "people",
		"child":    "children",
		"tooth":    "teeth",
		"foot":     "feet",
		"mouse":    "mice",
		"goose":    "geese",
		"user":     "users", // 常见情况
		"product":  "products",
		"category": "categories",
		"company":  "companies",
		"city":     "cities",
		"country":  "countries",
	}

	if plural, exists := specialCases[word]; exists {
		return plural
	}

	// 一般规则
	if strings.HasSuffix(word, "s") || strings.HasSuffix(word, "sh") ||
		strings.HasSuffix(word, "ch") || strings.HasSuffix(word, "x") ||
		strings.HasSuffix(word, "z") {
		return word + "es"
	}

	if strings.HasSuffix(word, "y") && len(word) > 1 {
		prevChar := word[len(word)-2]
		// 如果y前面是辅音字母，变y为ies
		if prevChar != 'a' && prevChar != 'e' && prevChar != 'i' && prevChar != 'o' && prevChar != 'u' {
			return word[:len(word)-1] + "ies"
		}
	}

	if strings.HasSuffix(word, "f") {
		return word[:len(word)-1] + "ves"
	}

	if strings.HasSuffix(word, "fe") {
		return word[:len(word)-2] + "ves"
	}

	// 默认加s
	return word + "s"
}

// toSnakeCase 转换为蛇形命名（增强版，支持连续大写字母）
func toSnakeCase(str string) string {
	if str == "" {
		return ""
	}

	var result strings.Builder
	runes := []rune(str)

	for i, r := range runes {
		// 当前字符是大写字母
		if r >= 'A' && r <= 'Z' {
			// 需要添加下划线的条件：
			// 1. 不是第一个字符
			// 2. 前一个字符是小写字母，或者
			// 3. 当前字符后面跟着小写字母（处理连续大写的情况，如 HTMLParser -> html_parser）
			if i > 0 && ((runes[i-1] >= 'a' && runes[i-1] <= 'z') || // 前一个是小写
				(i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z')) { // 后一个是小写
				result.WriteRune('_')
			}
			result.WriteRune(r - 'A' + 'a') // 转为小写
		} else {
			result.WriteRune(r)
		}
	}
	return result.String()
}

// Select 设置选择的字段 - 支持字符串参数和数组
func (qb *QueryBuilder) Select(args ...interface{}) *QueryBuilder {
	for _, arg := range args {
		switch v := arg.(type) {
		case string:
			// 单个字符串字段
			qb.selectColumns = append(qb.selectColumns, v)
		case []string:
			// 字符串数组
			qb.selectColumns = append(qb.selectColumns, v...)
		case []interface{}:
			// interface{} 数组，需要转换为字符串
			for _, item := range v {
				if str, ok := item.(string); ok {
					qb.selectColumns = append(qb.selectColumns, str)
				}
			}
		default:
			// 尝试使用反射处理其他类型的切片
			if qb.isSliceOrArray(arg) {
				slice := qb.convertToStringSlice(arg)
				qb.selectColumns = append(qb.selectColumns, slice...)
			} else if str, ok := arg.(string); ok {
				qb.selectColumns = append(qb.selectColumns, str)
			}
		}
	}
	return qb
}

// Where 添加WHERE条件 - 支持多种格式
func (qb *QueryBuilder) Where(args ...interface{}) *QueryBuilder {
	switch len(args) {
	case 1:
		// Where("id IN (1,2,3)") - 纯SQL
		if sql, ok := args[0].(string); ok {
			qb.whereConditions = append(qb.whereConditions, WhereCondition{
				Raw:   sql,
				Logic: "AND",
			})
		}
	case 2:
		// Where("name = ?", value) 或 Where("status IN (?)", []string{"active", "pending"})
		if sql, ok := args[0].(string); ok {
			// 检查第二个参数是否是数组/切片
			if qb.isSliceOrArray(args[1]) {
				// 处理数组参数，如 Where("status IN (?)", []string{"active", "pending"})
				values := qb.convertToInterfaceSlice(args[1])
				if len(values) > 0 {
					// 为数组生成多个占位符
					placeholders := strings.Repeat("?,", len(values))
					placeholders = placeholders[:len(placeholders)-1] // 去掉最后的逗号

					// 替换SQL中的单个?为多个占位符
					processedSQL := strings.Replace(sql, "?", placeholders, 1)

					qb.whereConditions = append(qb.whereConditions, WhereCondition{
						Raw:    processedSQL,
						Values: values,
						Logic:  "AND",
					})
				} else {
					// 空切片 fail-closed：IN () 语义为假，防止静默退化为无条件全表操作
					qb.whereConditions = append(qb.whereConditions, WhereCondition{Raw: "1 = 0", Logic: "AND"})
				}
			} else {
				// 普通单值参数
				qb.whereConditions = append(qb.whereConditions, WhereCondition{
					Raw:    sql,
					Values: []interface{}{args[1]},
					Logic:  "AND",
				})
			}
		}
	case 3:
		// 区分两种形态（含 ? 占位符的是 SQL+多值，否则是 列名/操作符/值）：
		//   Where("a = ? AND b = ?", v1, v2)
		//   Where("name", "=", value)
		if sql, ok := args[0].(string); ok && strings.Contains(sql, "?") {
			qb.whereConditions = append(qb.whereConditions, WhereCondition{
				Raw:    sql,
				Values: args[1:],
				Logic:  "AND",
			})
		} else if column, ok := args[0].(string); ok {
			if operator, ok := args[1].(string); ok {
				qb.whereConditions = append(qb.whereConditions, WhereCondition{
					Column:   column,
					Operator: operator,
					Value:    args[2],
					Logic:    "AND",
				})
			}
		}
	default:
		// Where("status IN (?, ?)", "active", "pending") - 多参数
		if len(args) > 1 {
			if sql, ok := args[0].(string); ok {
				qb.whereConditions = append(qb.whereConditions, WhereCondition{
					Raw:    sql,
					Values: args[1:], // 剩余所有参数作为值
					Logic:  "AND",
				})
			}
		}
	}
	return qb
}

// OrWhere 添加OR WHERE条件
func (qb *QueryBuilder) OrWhere(args ...interface{}) *QueryBuilder {
	switch len(args) {
	case 1:
		if sql, ok := args[0].(string); ok {
			qb.whereConditions = append(qb.whereConditions, WhereCondition{
				Raw:   sql,
				Logic: "OR",
			})
		}
	case 2:
		if sql, ok := args[0].(string); ok {
			// 检查第二个参数是否是数组/切片
			if qb.isSliceOrArray(args[1]) {
				// 处理数组参数
				values := qb.convertToInterfaceSlice(args[1])
				if len(values) > 0 {
					// 为数组生成多个占位符
					placeholders := strings.Repeat("?,", len(values))
					placeholders = placeholders[:len(placeholders)-1] // 去掉最后的逗号

					// 替换SQL中的单个?为多个占位符
					processedSQL := strings.Replace(sql, "?", placeholders, 1)

					qb.whereConditions = append(qb.whereConditions, WhereCondition{
						Raw:    processedSQL,
						Values: values,
						Logic:  "OR",
					})
				}
			} else {
				// 普通单值参数
				qb.whereConditions = append(qb.whereConditions, WhereCondition{
					Raw:    sql,
					Values: []interface{}{args[1]},
					Logic:  "OR",
				})
			}
		}
	case 3:
		// 同 Where：含 ? 占位符的是 SQL+多值，否则是 列名/操作符/值
		if sql, ok := args[0].(string); ok && strings.Contains(sql, "?") {
			qb.whereConditions = append(qb.whereConditions, WhereCondition{
				Raw:    sql,
				Values: args[1:],
				Logic:  "OR",
			})
		} else if column, ok := args[0].(string); ok {
			if operator, ok := args[1].(string); ok {
				qb.whereConditions = append(qb.whereConditions, WhereCondition{
					Column:   column,
					Operator: operator,
					Value:    args[2],
					Logic:    "OR",
				})
			}
		}
	default:
		// OrWhere("status IN (?, ?)", "active", "pending") - 多参数
		if len(args) > 1 {
			if sql, ok := args[0].(string); ok {
				qb.whereConditions = append(qb.whereConditions, WhereCondition{
					Raw:    sql,
					Values: args[1:], // 剩余所有参数作为值
					Logic:  "OR",
				})
			}
		}
	}
	return qb
}

// Join 内连接 - 支持多种调用方式
func (qb *QueryBuilder) Join(args ...interface{}) *QueryBuilder {
	return qb.addJoin("INNER", args...)
}

// LeftJoin 左连接 - 支持多种调用方式
func (qb *QueryBuilder) LeftJoin(args ...interface{}) *QueryBuilder {
	return qb.addJoin("LEFT", args...)
}

// RightJoin 右连接 - 支持多种调用方式
func (qb *QueryBuilder) RightJoin(args ...interface{}) *QueryBuilder {
	return qb.addJoin("RIGHT", args...)
}

// InnerJoin 内连接 - 支持多种调用方式
func (qb *QueryBuilder) InnerJoin(args ...interface{}) *QueryBuilder {
	return qb.addJoin("INNER", args...)
}

// CrossJoin 交叉连接
func (qb *QueryBuilder) CrossJoin(table string) *QueryBuilder {
	qb.joinClauses = append(qb.joinClauses, JoinClause{
		Type:  "CROSS",
		Table: table,
	})
	return qb
}

// JoinRaw 原生 JOIN 语句
func (qb *QueryBuilder) JoinRaw(joinType, table, condition string, bindings ...interface{}) *QueryBuilder {
	qb.joinClauses = append(qb.joinClauses, JoinClause{
		Type:   strings.ToUpper(joinType),
		Table:  table,
		Raw:    condition,
		Values: bindings,
	})
	return qb
}

// addJoin 内部方法 - 处理各种 JOIN 参数格式
func (qb *QueryBuilder) addJoin(joinType string, args ...interface{}) *QueryBuilder {
	switch len(args) {
	case 2:
		// Join("users", "users.id = posts.user_id") - 表名和原生条件
		if table, ok := args[0].(string); ok {
			if condition, ok := args[1].(string); ok {
				qb.joinClauses = append(qb.joinClauses, JoinClause{
					Type:      joinType,
					Table:     table,
					Condition: condition,
				})
			}
		}
	case 3:
		// Join("users", "users.id = posts.user_id", bindings) - 带参数的原生条件
		if table, ok := args[0].(string); ok {
			if condition, ok := args[1].(string); ok {
				var values []interface{}
				if bindings, ok := args[2].([]interface{}); ok {
					values = bindings
				} else {
					values = []interface{}{args[2]}
				}
				qb.joinClauses = append(qb.joinClauses, JoinClause{
					Type:   joinType,
					Table:  table,
					Raw:    condition,
					Values: values,
				})
			}
		}
	case 4:
		// Join("users", "id", "=", "posts.user_id") - 传统四参数方式
		if table, ok := args[0].(string); ok {
			if localKey, ok := args[1].(string); ok {
				if operator, ok := args[2].(string); ok {
					if foreignKey, ok := args[3].(string); ok {
						// 智能判断是否需要表前缀
						leftField := qb.addTablePrefix(localKey)
						rightField := qb.addTablePrefix(foreignKey, table)
						condition := fmt.Sprintf("%s %s %s", leftField, operator, rightField)

						qb.joinClauses = append(qb.joinClauses, JoinClause{
							Type:      joinType,
							Table:     table,
							Condition: condition,
						})
					}
				}
			}
		}
	case 5:
		// Join("users u", "u.id", "=", "posts.user_id", bindings) - 带别名和参数
		if tableAlias, ok := args[0].(string); ok {
			if localKey, ok := args[1].(string); ok {
				if operator, ok := args[2].(string); ok {
					if foreignKey, ok := args[3].(string); ok {
						// 解析表名和别名
						tableParts := strings.Fields(tableAlias)
						table := tableParts[0]

						leftField := qb.addTablePrefix(localKey)
						rightField := qb.addTablePrefix(foreignKey, table)
						condition := fmt.Sprintf("%s %s %s", leftField, operator, rightField)

						var values []interface{}
						if bindings, ok := args[4].([]interface{}); ok {
							values = bindings
						} else {
							values = []interface{}{args[4]}
						}

						qb.joinClauses = append(qb.joinClauses, JoinClause{
							Type:   joinType,
							Table:  tableAlias,
							Raw:    condition,
							Values: values,
						})
					}
				}
			}
		}
	default:
		// 不支持的参数格式，忽略
		break
	}
	return qb
}

// addTablePrefix 智能添加表前缀
func (qb *QueryBuilder) addTablePrefix(field string, defaultTable ...string) string {
	// 如果字段已经包含表前缀，直接返回
	if strings.Contains(field, ".") {
		return field
	}

	// 如果指定了默认表，使用默认表
	if len(defaultTable) > 0 && defaultTable[0] != "" {
		// 处理表别名情况
		tableParts := strings.Fields(defaultTable[0])
		if len(tableParts) > 1 {
			// 有别名，使用别名
			return tableParts[1] + "." + field
		}
		return defaultTable[0] + "." + field
	}

	// 否则使用主表名
	if qb.tableName != "" {
		return qb.tableName + "." + field
	}

	return field
}

// OrderBy 排序
func (qb *QueryBuilder) OrderBy(column, direction string) *QueryBuilder {
	qb.orderByColumns = append(qb.orderByColumns, OrderByClause{
		Column:    column,
		Direction: strings.ToUpper(direction),
	})
	return qb
}

// GroupBy 分组
func (qb *QueryBuilder) GroupBy(columns ...string) *QueryBuilder {
	qb.groupByColumns = append(qb.groupByColumns, columns...)
	return qb
}

// Having HAVING条件 - 支持多种格式
func (qb *QueryBuilder) Having(args ...interface{}) *QueryBuilder {
	switch len(args) {
	case 1:
		// Having("COUNT(*) > 5") - 纯SQL
		if sql, ok := args[0].(string); ok {
			qb.havingConditions = append(qb.havingConditions, WhereCondition{
				Raw:   sql,
				Logic: "AND",
			})
		}
	case 2:
		// Having("COUNT(*) > ?", 5) 或 Having("status IN (?)", []string{"active", "pending"})
		if sql, ok := args[0].(string); ok {
			// 检查第二个参数是否是数组/切片
			if qb.isSliceOrArray(args[1]) {
				// 处理数组参数，如 Having("status IN (?)", []string{"active", "pending"})
				values := qb.convertToInterfaceSlice(args[1])
				if len(values) > 0 {
					// 为数组生成多个占位符
					placeholders := strings.Repeat("?,", len(values))
					placeholders = placeholders[:len(placeholders)-1] // 去掉最后的逗号

					// 替换SQL中的单个?为多个占位符
					processedSQL := strings.Replace(sql, "?", placeholders, 1)

					qb.havingConditions = append(qb.havingConditions, WhereCondition{
						Raw:    processedSQL,
						Values: values,
						Logic:  "AND",
					})
				}
			} else {
				// 普通单值参数
				qb.havingConditions = append(qb.havingConditions, WhereCondition{
					Raw:    sql,
					Values: []interface{}{args[1]},
					Logic:  "AND",
				})
			}
		}
	case 3:
		// Having("column", ">", value)
		if column, ok := args[0].(string); ok {
			if operator, ok := args[1].(string); ok {
				qb.havingConditions = append(qb.havingConditions, WhereCondition{
					Column:   column,
					Operator: operator,
					Value:    args[2],
					Logic:    "AND",
				})
			}
		}
	default:
		// Having("column IN (?, ?)", value1, value2) - 多参数
		if len(args) > 1 {
			if sql, ok := args[0].(string); ok {
				qb.havingConditions = append(qb.havingConditions, WhereCondition{
					Raw:    sql,
					Values: args[1:], // 剩余所有参数作为值
					Logic:  "AND",
				})
			}
		}
	}
	return qb
}

// OrHaving 添加OR HAVING条件
func (qb *QueryBuilder) OrHaving(args ...interface{}) *QueryBuilder {
	switch len(args) {
	case 1:
		// OrHaving("COUNT(*) > 5") - 纯SQL
		if sql, ok := args[0].(string); ok {
			qb.havingConditions = append(qb.havingConditions, WhereCondition{
				Raw:   sql,
				Logic: "OR",
			})
		}
	case 2:
		// OrHaving("COUNT(*) > ?", 5) 或 OrHaving("status IN (?)", []string{"active", "pending"})
		if sql, ok := args[0].(string); ok {
			// 检查第二个参数是否是数组/切片
			if qb.isSliceOrArray(args[1]) {
				// 处理数组参数
				values := qb.convertToInterfaceSlice(args[1])
				if len(values) > 0 {
					// 为数组生成多个占位符
					placeholders := strings.Repeat("?,", len(values))
					placeholders = placeholders[:len(placeholders)-1] // 去掉最后的逗号

					// 替换SQL中的单个?为多个占位符
					processedSQL := strings.Replace(sql, "?", placeholders, 1)

					qb.havingConditions = append(qb.havingConditions, WhereCondition{
						Raw:    processedSQL,
						Values: values,
						Logic:  "OR",
					})
				}
			} else {
				// 普通单值参数
				qb.havingConditions = append(qb.havingConditions, WhereCondition{
					Raw:    sql,
					Values: []interface{}{args[1]},
					Logic:  "OR",
				})
			}
		}
	case 3:
		// OrHaving("column", ">", value)
		if column, ok := args[0].(string); ok {
			if operator, ok := args[1].(string); ok {
				qb.havingConditions = append(qb.havingConditions, WhereCondition{
					Column:   column,
					Operator: operator,
					Value:    args[2],
					Logic:    "OR",
				})
			}
		}
	default:
		// OrHaving("column IN (?, ?)", value1, value2) - 多参数
		if len(args) > 1 {
			if sql, ok := args[0].(string); ok {
				qb.havingConditions = append(qb.havingConditions, WhereCondition{
					Raw:    sql,
					Values: args[1:], // 剩余所有参数作为值
					Logic:  "OR",
				})
			}
		}
	}
	return qb
}

// HavingRaw 原生HAVING条件（支持多种参数格式）
func (qb *QueryBuilder) HavingRaw(args ...interface{}) *QueryBuilder {
	switch len(args) {
	case 1:
		// Having("COUNT(*) > 5") - 纯SQL
		if sql, ok := args[0].(string); ok {
			qb.havingConditions = append(qb.havingConditions, WhereCondition{
				Raw:   sql,
				Logic: "AND",
			})
		}
	case 2:
		// Having("COUNT(*) > ?", 5)
		if sql, ok := args[0].(string); ok {
			qb.havingConditions = append(qb.havingConditions, WhereCondition{
				Raw:    sql,
				Values: []interface{}{args[1]},
				Logic:  "AND",
			})
		}
	case 3:
		// Having("column", ">", value)
		if column, ok := args[0].(string); ok {
			if operator, ok := args[1].(string); ok {
				qb.havingConditions = append(qb.havingConditions, WhereCondition{
					Column:   column,
					Operator: operator,
					Value:    args[2],
					Logic:    "AND",
				})
			}
		}
	default:
		// Having("column IN (?, ?)", value1, value2) - 多参数
		if len(args) > 1 {
			if sql, ok := args[0].(string); ok {
				qb.havingConditions = append(qb.havingConditions, WhereCondition{
					Raw:    sql,
					Values: args[1:],
					Logic:  "AND",
				})
			}
		}
	}
	return qb
}

// Limit 限制返回数量
func (qb *QueryBuilder) Limit(limit int) *QueryBuilder {
	qb.limitCount = limit
	return qb
}

// Offset 设置偏移量
func (qb *QueryBuilder) Offset(offset int) *QueryBuilder {
	qb.offsetCount = offset
	return qb
}

// Cache 启用查询缓存
func (qb *QueryBuilder) Cache(ttl time.Duration) *QueryBuilder {
	qb.cacheEnabled = true
	qb.cacheTTL = ttl
	return qb
}

// CacheWithTags 启用带标签的查询缓存
func (qb *QueryBuilder) CacheWithTags(ttl time.Duration, tags ...string) *QueryBuilder {
	qb.cacheEnabled = true
	qb.cacheTTL = ttl
	qb.cacheTags = tags
	return qb
}

// CacheKey 设置自定义缓存键
func (qb *QueryBuilder) CacheKey(key string) *QueryBuilder {
	qb.cacheKey = key
	return qb
}

// Get 执行查询并返回数据（支持访问器处理）
func (qb *QueryBuilder) Get() ([]map[string]interface{}, error) {
	// 如果启用了缓存并且不在事务中，尝试从缓存获取
	if qb.cacheEnabled && qb.transaction == nil {
		cacheKey := qb.generateCacheKey()
		if cached, err := GetDefaultCache().Get(cacheKey); err == nil {
			if result, ok := cached.([]map[string]interface{}); ok {
				return qb.applyAccessors(result), nil
			}
		}
	}

	sqlStr, args := qb.buildSelectSQL()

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
		wrappedErr := WrapError(err, ErrCodeQueryFailed, "查询执行失败").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName).
			WithContext("operation", "SELECT").
			WithDetails(fmt.Sprintf("数据库查询错误: %v", err))
		LogError(wrappedErr)
		return nil, wrappedErr
	}
	defer rows.Close()

	result, err := qb.scanRows(rows)
	if err != nil {
		wrappedErr := WrapError(err, ErrCodeQueryFailed, "扫描查询结果失败").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName).
			WithContext("operation", "SCAN").
			WithDetails(fmt.Sprintf("结果扫描错误: %v", err))
		LogError(wrappedErr)
		return nil, wrappedErr
	}

	// 如果启用了缓存，将原始结果存入缓存
	if qb.cacheEnabled && qb.transaction == nil {
		cacheKey := qb.generateCacheKey()
		if len(qb.cacheTags) > 0 {
			if memCache, ok := GetDefaultCache().(*MemoryCache); ok {
				memCache.SetWithTags(cacheKey, result, qb.cacheTTL, qb.cacheTags)
			}
		} else {
			GetDefaultCache().Set(cacheKey, result, qb.cacheTTL)
		}
	}

	// 应用访问器处理
	return qb.applyAccessors(result), nil
}

// First 获取第一条记录（支持访问器处理）
func (qb *QueryBuilder) First(dest ...interface{}) (map[string]interface{}, error) {
	// Limit(1) 用后恢复，避免污染复用的 builder
	prevLimit := qb.limitCount
	defer func() { qb.limitCount = prevLimit }()
	qb.Limit(1)
	results, err := qb.Get()
	if err != nil {
		return nil, err
	}

	if len(results) == 0 {
		return nil, ErrRecordNotFound.WithContext("table", qb.tableName)
	}

	// 传入结构体指针时回填字段（泛型友好的类型化读取）
	if len(dest) == 1 && dest[0] != nil {
		if err := mapRowToStruct(results[0], dest[0], qb.scanMode); err != nil {
			return nil, err
		}
	}

	return results[0], nil
}

// GetMany 泛型查询：将结果扫描到 dest（*[]T 或 *[]*T）
//
//	var users []User
//	err := torm.Table("users").Where("age", ">", 18).GetMany(&users)
func (qb *QueryBuilder) GetMany(dest interface{}) error {
	dv := reflect.ValueOf(dest)
	if dv.Kind() != reflect.Ptr || dv.Elem().Kind() != reflect.Slice {
		return NewError(ErrCodeInvalidParameter, "dest 必须是切片指针，如 &[]User{}")
	}
	sliceVal := dv.Elem()
	elemType := sliceVal.Type().Elem()
	ptrElem := elemType.Kind() == reflect.Ptr
	baseType := elemType
	if ptrElem {
		baseType = elemType.Elem()
	}

	rows, err := qb.Get()
	if err != nil {
		return err
	}
	result := reflect.MakeSlice(sliceVal.Type(), 0, len(rows))
	for _, row := range rows {
		item := reflect.New(baseType)
		if err := mapRowToStruct(row, item.Interface(), qb.scanMode); err != nil {
			return err
		}
		if ptrElem {
			result = reflect.Append(result, item)
		} else {
			result = reflect.Append(result, item.Elem())
		}
	}
	sliceVal.Set(result)
	return nil
}

// InsertMany 泛型批量插入：接受 []T 或 []*T，按结构体标签映射列
//
//	users := []User{{Name: "a"}, {Name: "b"}}
//	n, err := torm.Table("users").InsertMany(users)
func (qb *QueryBuilder) InsertMany(src interface{}) (int64, error) {
	sv := reflect.ValueOf(src)
	if _, err := sliceElementType(src); err != nil {
		return 0, err
	}
	batch := make([]map[string]interface{}, 0, sv.Len())
	for i := 0; i < sv.Len(); i++ {
		item := sv.Index(i)
		batch = append(batch, structToMap(item, true))
	}
	return qb.InsertBatch(batch)
}

// PreviewCount 预览 Count 将执行的 SQL（Dry Run，不访问数据库）
func (qb *QueryBuilder) PreviewCount() (string, []interface{}) {
	clone := qb.Clone()
	clone.selectColumns = []string{"COUNT(*) as count"}
	clone.selectRaws = nil
	clone.limitCount = 0
	clone.offsetCount = 0
	return clone.buildSelectSQL()
}

// PreviewInsert 预览 Insert 将执行的 SQL（Dry Run，不访问数据库）
func (qb *QueryBuilder) PreviewInsert(data map[string]interface{}) (string, []interface{}) {
	return qb.buildInsertSQL(data)
}

// PreviewUpdate 预览 Update 将执行的 SQL（Dry Run，不访问数据库）
func (qb *QueryBuilder) PreviewUpdate(data map[string]interface{}) (string, []interface{}) {
	return qb.buildUpdateSQL(data)
}

// PreviewDelete 预览 Delete 将执行的 SQL（Dry Run，不访问数据库）
func (qb *QueryBuilder) PreviewDelete() (string, []interface{}) {
	return qb.buildDeleteSQL()
}

// WhereExpr 组合条件表达式（Clause 层入口）：编译为分组片段落入 WHERE
func (qb *QueryBuilder) WhereExpr(e Expr) *QueryBuilder {
	if e == nil {
		return qb
	}
	fragment, values := e.build()
	qb.whereConditions = append(qb.whereConditions, WhereCondition{Raw: fragment, Values: values, Logic: "AND"})
	return qb
}

// OrWhereExpr 组合条件表达式，OR 连接
func (qb *QueryBuilder) OrWhereExpr(e Expr) *QueryBuilder {
	if e == nil {
		return qb
	}
	fragment, values := e.build()
	qb.whereConditions = append(qb.whereConditions, WhereCondition{Raw: fragment, Values: values, Logic: "OR"})
	return qb
}

// HavingExpr HAVING 组合条件表达式
func (qb *QueryBuilder) HavingExpr(e Expr) *QueryBuilder {
	if e == nil {
		return qb
	}
	fragment, values := e.build()
	qb.havingConditions = append(qb.havingConditions, WhereCondition{Raw: fragment, Values: values, Logic: "AND"})
	return qb
}

// Pluck 提取单列值列表
//
//	ids, _ := torm.Table("users").Where("status", "=", "active").Pluck("id")
func (qb *QueryBuilder) Pluck(field string) ([]interface{}, error) {
	rows, err := qb.Clone().Select(field).Get()
	if err != nil {
		return nil, err
	}
	values := make([]interface{}, 0, len(rows))
	for _, row := range rows {
		if v, ok := row[field]; ok {
			values = append(values, v)
		}
	}
	return values, nil
}

// FirstOrCreate 查询第一条；不存在则以 attrs 创建并返回
// 返回 (记录, 是否新建, 错误)
func (qb *QueryBuilder) FirstOrCreate(attrs map[string]interface{}) (map[string]interface{}, bool, error) {
	row, err := qb.First()
	if err == nil {
		return row, false, nil
	}
	if !IsNotFoundError(err) {
		return nil, false, err
	}
	// 合并查询条件中的等值字段
	data := make(map[string]interface{}, len(attrs)+len(qb.whereConditions))
	for _, cond := range qb.whereConditions {
		if cond.Raw == "" && cond.Operator == "=" && cond.Value != nil {
			data[cond.Column] = cond.Value
		}
	}
	for k, v := range attrs {
		data[k] = v
	}
	if _, err := qb.Insert(data); err != nil {
		return nil, false, err
	}
	pk := "id"
	if pkGetter, ok := qb.model.(interface{ GetPrimaryKey() string }); ok {
		if p := pkGetter.GetPrimaryKey(); p != "" {
			pk = p
		}
	}
	data[pk] = nil
	created, ferr := qb.Clone().Where(pk, "=", data[pk]).First()
	if ferr != nil {
		// 回查失败时返回已插入的数据
		return data, true, nil
	}
	return created, true, nil
}

// FirstOrInit 查询第一条；不存在时返回合并了 attrs 的未保存记录
// 返回 (记录, 是否新建, 错误)
func (qb *QueryBuilder) FirstOrInit(attrs map[string]interface{}) (map[string]interface{}, bool, error) {
	row, err := qb.First()
	if err == nil {
		return row, false, nil
	}
	if !IsNotFoundError(err) {
		return nil, false, err
	}
	data := make(map[string]interface{}, len(attrs))
	for k, v := range attrs {
		data[k] = v
	}
	return data, true, nil
}

// lockMode 行锁模式
type lockMode int

const (
	lockNone lockMode = iota
	lockUpdate
	lockShare
)

// ForUpdate 行锁：SELECT ... FOR UPDATE（MySQL/PG）；SQL Server 用 UPDLOCK 表提示；SQLite 无操作
func (qb *QueryBuilder) ForUpdate() *QueryBuilder {
	qb.lockMode = lockUpdate
	return qb
}

// ForShare 共享锁：SELECT ... FOR SHARE（MySQL/PG 8+）；SQL Server 用 HOLDLOCK；SQLite 无操作
func (qb *QueryBuilder) ForShare() *QueryBuilder {
	qb.lockMode = lockShare
	return qb
}

// OnConflict 指定冲突列，配合 DoUpdate/DoNothing 构成 UPSERT：
//
//	q.OnConflict("email").DoUpdate("name", "age")   // 冲突时更新这些列
//	q.OnConflict("email").DoNothing()               // 冲突时忽略
//
// MySQL 忽略列列表（ON DUPLICATE KEY 语义），DoNothing 用 INSERT IGNORE 实现；
// SQL Server 暂不支持，返回错误。
func (qb *QueryBuilder) OnConflict(columns ...string) *QueryBuilder {
	qb.conflictCols = append([]string(nil), columns...)
	return qb
}

// DoUpdate UPSERT 冲突时更新指定列
func (qb *QueryBuilder) DoUpdate(fields ...string) *QueryBuilder {
	qb.conflictUpdate = append([]string(nil), fields...)
	return qb
}

// DoNothing UPSERT 冲突时忽略
func (qb *QueryBuilder) DoNothing() *QueryBuilder {
	qb.conflictIgnore = true
	return qb
}

// buildUpsertSuffix 按方言生成 UPSERT 后缀；返回错误表示方言不支持
func (qb *QueryBuilder) buildUpsertSuffix(driverName string) (string, error) {
	if len(qb.conflictCols) == 0 {
		return "", nil
	}
	quoted := make([]string, len(qb.conflictCols))
	for i, c := range qb.conflictCols {
		quoted[i] = c
	}
	switch driverName {
	case "mysql":
		if qb.conflictIgnore {
			return "", nil // INSERT IGNORE 在 buildInsertSQL 前缀处理
		}
		if len(qb.conflictUpdate) == 0 {
			return "", nil
		}
		parts := make([]string, len(qb.conflictUpdate))
		for i, f := range qb.conflictUpdate {
			parts[i] = fmt.Sprintf("%s=VALUES(%s)", f, f)
		}
		return " ON DUPLICATE KEY UPDATE " + strings.Join(parts, ", "), nil
	case "postgres", "postgresql", "pq", "sqlite", "sqlite3":
		cols := "(" + strings.Join(quoted, ", ") + ")"
		if qb.conflictIgnore || len(qb.conflictUpdate) == 0 {
			return " ON CONFLICT " + cols + " DO NOTHING", nil
		}
		parts := make([]string, len(qb.conflictUpdate))
		for i, f := range qb.conflictUpdate {
			parts[i] = fmt.Sprintf("%s=excluded.%s", f, f)
		}
		return " ON CONFLICT " + cols + " DO UPDATE SET " + strings.Join(parts, ", "), nil
	default:
		return "", NewErrorf(ErrCodeQueryFailed, "该数据库不支持 UPSERT（ON CONFLICT）语法: %s", driverName)
	}
}

// WithScanMode 设置结构体扫描模式（默认宽松）：
// 严格模式下未映射列或类型转换失败会报错，宽松模式静默跳过
func (qb *QueryBuilder) WithScanMode(mode ScanMode) *QueryBuilder {
	qb.scanMode = mode
	return qb
}

// WhereInSub WHERE col IN (子查询)
func (qb *QueryBuilder) WhereInSub(col string, sub *QueryBuilder) *QueryBuilder {
	subSQL, subArgs := subQuestionSQL(sub)
	processedSQL := qb.processPlaceholders(subSQL, 0)
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw: fmt.Sprintf("%s IN (%s)", col, processedSQL), Values: subArgs, Logic: "AND",
	})
	return qb
}

// SelectSub SELECT (子查询) AS 别名
func (qb *QueryBuilder) SelectSub(sub *QueryBuilder, alias string) *QueryBuilder {
	subSQL, subArgs := subQuestionSQL(sub)
	qb.selectRaws = append(qb.selectRaws, QuerySelectRaw{
		Raw: fmt.Sprintf("(%s) AS %s", subSQL, alias), Bindings: subArgs,
	})
	return qb
}

// unionEntry UNION 子句
type unionEntry struct {
	qb  *QueryBuilder
	all bool
}

// Union 与另一个查询做 UNION（去重）
func (qb *QueryBuilder) Union(other *QueryBuilder) *QueryBuilder { return qb.addUnion(other, false) }

// UnionAll 与另一个查询做 UNION ALL（不去重）
func (qb *QueryBuilder) UnionAll(other *QueryBuilder) *QueryBuilder { return qb.addUnion(other, true) }

func (qb *QueryBuilder) addUnion(other *QueryBuilder, all bool) *QueryBuilder {
	if other == nil {
		return qb
	}
	qb.unions = append(qb.unions, unionEntry{qb: other, all: all})
	return qb
}

// GetRaw 执行查询并返回原始数据（不应用访问器处理）
func (qb *QueryBuilder) GetRaw() ([]map[string]interface{}, error) {
	// 如果启用了缓存并且不在事务中，尝试从缓存获取
	if qb.cacheEnabled && qb.transaction == nil {
		cacheKey := qb.generateCacheKey() + "_raw"
		if cached, err := GetDefaultCache().Get(cacheKey); err == nil {
			if result, ok := cached.([]map[string]interface{}); ok {
				return result, nil
			}
		}
	}

	sqlStr, args := qb.buildSelectSQL()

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
		wrappedErr := WrapError(err, ErrCodeQueryFailed, "查询执行失败").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName).
			WithContext("operation", "SELECT_RAW").
			WithDetails(fmt.Sprintf("数据库查询错误: %v", err))
		LogError(wrappedErr)
		return nil, wrappedErr
	}
	defer rows.Close()

	result, err := qb.scanRows(rows)
	if err != nil {
		wrappedErr := WrapError(err, ErrCodeQueryFailed, "扫描查询结果失败").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName).
			WithContext("operation", "SCAN_RAW").
			WithDetails(fmt.Sprintf("结果扫描错误: %v", err))
		LogError(wrappedErr)
		return nil, wrappedErr
	}

	// 如果启用了缓存，将原始结果存入缓存
	if qb.cacheEnabled && qb.transaction == nil {
		cacheKey := qb.generateCacheKey() + "_raw"
		if len(qb.cacheTags) > 0 {
			if memCache, ok := GetDefaultCache().(*MemoryCache); ok {
				memCache.SetWithTags(cacheKey, result, qb.cacheTTL, qb.cacheTags)
			}
		} else {
			GetDefaultCache().Set(cacheKey, result, qb.cacheTTL)
		}
	}

	// 直接返回原始结果，不应用访问器处理
	return result, nil
}

// FirstRaw 获取第一条记录的原始数据（不应用访问器处理）
func (qb *QueryBuilder) FirstRaw() (map[string]interface{}, error) {
	qb.Limit(1)
	results, err := qb.GetRaw()
	if err != nil {
		return nil, err
	}

	if len(results) == 0 {
		return nil, ErrRecordNotFound.WithContext("table", qb.tableName)
	}

	return results[0], nil
}

// Count 计算记录数量
func (qb *QueryBuilder) Count() (int64, error) {
	// 备份原始查询配置（defer 恢复，覆盖所有提前返回路径；
	// selectRaws 也必须恢复，否则 Count 后同一 builder 的 SelectRaw 列会永久丢失）
	originalSelect := qb.selectColumns
	originalSelectRaws := qb.selectRaws
	originalLimit := qb.limitCount
	originalOffset := qb.offsetCount
	defer func() {
		qb.selectColumns = originalSelect
		qb.selectRaws = originalSelectRaws
		qb.limitCount = originalLimit
		qb.offsetCount = originalOffset
	}()

	// 设置COUNT查询
	qb.selectColumns = []string{"COUNT(*) as count"}
	qb.selectRaws = nil
	qb.limitCount = 0  // 移除LIMIT
	qb.offsetCount = 0 // 移除OFFSET

	// 构建SQL和参数
	sqlStr, args := qb.buildSelectSQL()

	// 记录日志用于调试
	start := time.Now()
	defer func() {
		_ = time.Since(start) // 计算执行时间但暂时不使用
		// 简化日志记录，后续可以通过Manager接口获取logger
		// 目前先跳过，专注于错误处理
	}()

	// 执行查询
	var rows *sql.Rows
	var err error

	if qb.transaction != nil {
		rows, err = qb.transaction.QueryContext(qb.ctx, sqlStr, args...)
	} else {
		conn, connErr := qb.getConnection()
		if connErr != nil {
			return 0, connErr
		}
		rows, err = conn.QueryContext(qb.ctx, sqlStr, args...)
	}

	if err != nil {
		wrappedErr := WrapError(err, ErrCodeQueryFailed, "Count查询执行失败").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName).
			WithDetails(fmt.Sprintf("数据库错误: %v", err))
		LogError(wrappedErr)
		return 0, wrappedErr
	}
	defer rows.Close()

	// 扫描结果
	if !rows.Next() {
		return 0, NewError(ErrCodeQueryFailed, "Count查询无结果").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName)
	}

	var count interface{}
	err = rows.Scan(&count)
	if err != nil {
		wrappedErr := WrapError(err, ErrCodeQueryFailed, "Count结果扫描失败").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName).
			WithDetails(fmt.Sprintf("扫描错误: %v", err))
		LogError(wrappedErr)
		return 0, wrappedErr
	}

	// 类型转换
	switch v := count.(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case int32:
		return int64(v), nil
	case []byte:
		// 处理某些数据库驱动返回[]byte的情况
		if str := string(v); str != "" {
			if parsed, parseErr := strconv.ParseInt(str, 10, 64); parseErr == nil {
				return parsed, nil
			}
		}
		return 0, NewError(ErrCodeQueryFailed, "Count结果解析失败").
			WithContext("result_bytes", string(v)).
			WithContext("sql", sqlStr).
			WithContext("table", qb.tableName)
	case string:
		if parsed, parseErr := strconv.ParseInt(v, 10, 64); parseErr == nil {
			return parsed, nil
		}
		return 0, NewError(ErrCodeQueryFailed, "Count结果解析失败").
			WithContext("result_string", v).
			WithContext("sql", sqlStr).
			WithContext("table", qb.tableName)
	default:
		return 0, NewError(ErrCodeQueryFailed, "Count结果类型不支持").
			WithContext("result_type", fmt.Sprintf("%T", count)).
			WithContext("result_value", count).
			WithContext("sql", sqlStr).
			WithContext("table", qb.tableName)
	}
}

// Insert 插入数据
func (qb *QueryBuilder) Insert(data map[string]interface{}) (int64, error) {
	if len(data) == 0 {
		return 0, ErrInvalidParameter.WithDetails("插入数据不能为空")
	}

	// 处理时间字段
	if qb.timeManager != nil && len(qb.timeFields) > 0 {
		data = qb.timeManager.ProcessInsertData(data, qb.timeFields)
	}

	sqlStr, args := qb.buildInsertSQL(data)
	driverName := qb.getDriverName()

	// UPSERT 后缀（OnConflict/DoUpdate/DoNothing）
	if len(qb.conflictCols) > 0 {
		suffix, upsertErr := qb.buildUpsertSuffix(driverName)
		if upsertErr != nil {
			return 0, upsertErr
		}
		if qb.conflictIgnore && driverName == "mysql" {
			sqlStr = strings.Replace(sqlStr, "INSERT INTO", "INSERT IGNORE INTO", 1)
		} else {
			sqlStr += suffix
		}
	}

	if driverName == "postgres" {
		// PostgreSQL使用RETURNING获取ID（主键列名取模型的主键，缺省 id）
		if !strings.Contains(sqlStr, "RETURNING") {
			pkCol := "id"
			if pkGetter, ok := qb.model.(interface{ GetPrimaryKey() string }); ok {
				if pk := pkGetter.GetPrimaryKey(); pk != "" {
					pkCol = pk
				}
			}
			sqlStr += " RETURNING " + pkCol
		}

		var lastID int64
		var err error

		if qb.transaction != nil {
			err = qb.transaction.QueryRowContext(qb.ctx, sqlStr, args...).Scan(&lastID)
		} else {
			conn, connErr := qb.getConnection()
			if connErr != nil {
				return 0, connErr
			}
			db := conn.GetDB()
			err = db.QueryRowContext(qb.ctx, sqlStr, args...).Scan(&lastID)
		}

		if err != nil {
			// 如果没有id字段或其他错误，仍然执行插入但返回受影响行数
			originalSQL := sqlStr[:strings.LastIndex(sqlStr, " RETURNING ")]
			var result interface{}

			if qb.transaction != nil {
				result, err = qb.transaction.ExecContext(qb.ctx, originalSQL, args...)
			} else {
				conn, connErr := qb.getConnection()
				if connErr != nil {
					return 0, connErr
				}
				result, err = conn.ExecContext(qb.ctx, originalSQL, args...)
			}

			if err != nil {
				// 检查是否为重复键错误
				if isDuplicateKeyError(err) {
					return 0, WrapError(err, ErrCodeDuplicateKey, "违反唯一性约束").
						WithContext("sql", originalSQL).
						WithContext("args", args).
						WithContext("table", qb.tableName)
				}
				return 0, WrapError(err, ErrCodeQueryFailed, "PostgreSQL插入失败").
					WithContext("sql", originalSQL).
					WithContext("args", args).
					WithContext("table", qb.tableName)
			}

			if sqlResult, ok := result.(interface{ RowsAffected() (int64, error) }); ok {
				affected, err := sqlResult.RowsAffected()
				if err != nil {
					return 0, WrapError(err, ErrCodeQueryFailed, "获取影响行数失败")
				}
				return affected, nil
			}
			return 0, nil
		}
		return lastID, nil
	} else if driverName == "sqlserver" || driverName == "mssql" {
		// SQL Server使用OUTPUT INSERTED.id获取ID
		sqlStr = strings.Replace(sqlStr, "VALUES", "OUTPUT INSERTED.id VALUES", 1)

		var lastID int64

		var err error
		if qb.transaction != nil {
			err = qb.transaction.QueryRowContext(qb.ctx, sqlStr, args...).Scan(&lastID)
		} else {
			conn, connErr := qb.getConnection()
			if connErr != nil {
				return 0, connErr
			}
			db := conn.GetDB()
			err = db.QueryRowContext(qb.ctx, sqlStr, args...).Scan(&lastID)
		}

		if err != nil {
			// 表没有id列时回退为普通执行
			originalSQL := strings.Replace(sqlStr, "OUTPUT INSERTED.id ", "", 1)
			var result interface{}

			if qb.transaction != nil {
				result, err = qb.transaction.ExecContext(qb.ctx, originalSQL, args...)
			} else {
				conn, connErr := qb.getConnection()
				if connErr != nil {
					return 0, connErr
				}
				result, err = conn.ExecContext(qb.ctx, originalSQL, args...)
			}

			if err != nil {
				if isDuplicateKeyError(err) {
					return 0, WrapError(err, ErrCodeDuplicateKey, "违反唯一性约束").
						WithContext("sql", originalSQL).
						WithContext("args", args).
						WithContext("table", qb.tableName)
				}
				return 0, WrapError(err, ErrCodeQueryFailed, "SQL Server插入失败").
					WithContext("sql", originalSQL).
					WithContext("args", args).
					WithContext("table", qb.tableName)
			}

			if sqlResult, ok := result.(interface{ RowsAffected() (int64, error) }); ok {
				affected, err := sqlResult.RowsAffected()
				if err != nil {
					return 0, WrapError(err, ErrCodeQueryFailed, "获取影响行数失败")
				}
				return affected, nil
			}
			return 0, nil
		}
		return lastID, nil
	} else {
		// MySQL, SQLite使用LastInsertId
		var result interface{}
		var err error

		if qb.transaction != nil {
			result, err = qb.transaction.ExecContext(qb.ctx, sqlStr, args...)
		} else {
			conn, connErr := qb.getConnection()
			if connErr != nil {
				return 0, connErr
			}
			result, err = conn.ExecContext(qb.ctx, sqlStr, args...)
		}

		if err != nil {
			// 检查是否为重复键错误
			if isDuplicateKeyError(err) {
				return 0, WrapError(err, ErrCodeDuplicateKey, "违反唯一性约束").
					WithContext("sql", sqlStr).
					WithContext("args", args).
					WithContext("table", qb.tableName)
			}
			return 0, WrapErrorf(err, ErrCodeQueryFailed, "%s插入失败", driverName).
				WithContext("sql", sqlStr).
				WithContext("args", args).
				WithContext("table", qb.tableName)
		}

		// 类型断言
		if sqlResult, ok := result.(interface{ LastInsertId() (int64, error) }); ok {
			id, err := sqlResult.LastInsertId()
			if err != nil {
				return 0, WrapError(err, ErrCodeQueryFailed, "获取插入ID失败")
			}
			return id, nil
		}
		return 0, NewError(ErrCodeQueryFailed, "无法获取插入ID").
			WithContext("driver", driverName).
			WithContext("table", qb.tableName)
	}
}

// Update 更新数据
func (qb *QueryBuilder) Update(data map[string]interface{}) (int64, error) {
	if len(data) == 0 {
		return 0, ErrInvalidParameter.WithDetails("更新数据不能为空")
	}

	// 处理时间字段
	if qb.timeManager != nil && len(qb.timeFields) > 0 {
		data = qb.timeManager.ProcessUpdateData(data, qb.timeFields)
	}

	sqlStr, args := qb.buildUpdateSQL(data)

	var result interface{}
	var err error

	if qb.transaction != nil {
		result, err = qb.transaction.ExecContext(qb.ctx, sqlStr, args...)
	} else {
		conn, connErr := qb.getConnection()
		if connErr != nil {
			return 0, connErr
		}
		result, err = conn.ExecContext(qb.ctx, sqlStr, args...)
	}

	if err != nil {
		// 检查是否为重复键错误
		if isDuplicateKeyError(err) {
			return 0, WrapError(err, ErrCodeDuplicateKey, "违反唯一性约束").
				WithContext("sql", sqlStr).
				WithContext("args", args).
				WithContext("table", qb.tableName)
		}
		return 0, WrapError(err, ErrCodeQueryFailed, "更新数据失败").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName)
	}

	if sqlResult, ok := result.(interface{ RowsAffected() (int64, error) }); ok {
		affected, err := sqlResult.RowsAffected()
		if err != nil {
			return 0, WrapError(err, ErrCodeQueryFailed, "获取影响行数失败")
		}
		return affected, nil
	}

	return 0, NewError(ErrCodeQueryFailed, "无法获取影响行数").
		WithContext("table", qb.tableName)
}

// Delete 删除数据
func (qb *QueryBuilder) Delete() (int64, error) {
	sqlStr, args := qb.buildDeleteSQL()

	var result interface{}
	var err error

	if qb.transaction != nil {
		result, err = qb.transaction.ExecContext(qb.ctx, sqlStr, args...)
	} else {
		conn, connErr := qb.getConnection()
		if connErr != nil {
			return 0, connErr
		}
		result, err = conn.ExecContext(qb.ctx, sqlStr, args...)
	}

	if err != nil {
		return 0, WrapError(err, ErrCodeQueryFailed, "删除数据失败").
			WithContext("sql", sqlStr).
			WithContext("args", args).
			WithContext("table", qb.tableName)
	}

	if sqlResult, ok := result.(interface{ RowsAffected() (int64, error) }); ok {
		affected, err := sqlResult.RowsAffected()
		if err != nil {
			return 0, WrapError(err, ErrCodeQueryFailed, "获取影响行数失败")
		}
		return affected, nil
	}

	return 0, NewError(ErrCodeQueryFailed, "无法获取影响行数").
		WithContext("table", qb.tableName)
}

// buildSelectSQL 构建SELECT SQL
func (qb *QueryBuilder) buildSelectSQL() (string, []interface{}) {
	var sql strings.Builder

	// 验证表名
	if err := qb.validateTableName(qb.tableName); err != nil {
		// 如果表名无效，返回安全的错误SQL
		return "SELECT 1 WHERE 1=0", []interface{}{}
	}

	// SELECT子句（原生表达式的绑定参数最先入列，占位符从 $1/@p1/? 开始编号）
	var args []interface{}
	argIndex := 0

	sql.WriteString("SELECT ")
	validColumns := make([]string, 0, len(qb.selectColumns)+len(qb.selectRaws))
	for _, col := range qb.selectColumns {
		if cleanCol := qb.sanitizeColumn(col); cleanCol != "" {
			validColumns = append(validColumns, cleanCol)
		}
	}
	for _, sr := range qb.selectRaws {
		validColumns = append(validColumns, qb.processPlaceholders(sr.Raw, argIndex))
		args = append(args, sr.Bindings...)
		argIndex += len(sr.Bindings)
	}
	if len(validColumns) > 0 {
		sql.WriteString(strings.Join(validColumns, ", "))
	} else {
		sql.WriteString("*")
	}

	// FROM子句（SQL Server 行锁通过表提示实现）
	sql.WriteString(" FROM ")
	sql.WriteString(qb.sanitizeTableName(qb.tableName))
	if qb.lockMode != lockNone && (qb.getDriverName() == "sqlserver" || qb.getDriverName() == "mssql") {
		if qb.lockMode == lockUpdate {
			sql.WriteString(" WITH (UPDLOCK, ROWLOCK)")
		} else {
			sql.WriteString(" WITH (HOLDLOCK, ROWLOCK)")
		}
	}

	// JOIN子句
	for _, join := range qb.joinClauses {
		// 验证JOIN类型
		cleanJoinType := qb.sanitizeJoinType(join.Type)
		cleanTable := qb.sanitizeTableName(join.Table)

		if cleanJoinType == "CROSS" {
			// CROSS JOIN 不需要 ON 条件
			sql.WriteString(fmt.Sprintf(" CROSS JOIN %s", cleanTable))
		} else if join.Raw != "" {
			// 使用原生 SQL 条件
			processedSQL := qb.processPlaceholders(join.Raw, argIndex)
			sql.WriteString(fmt.Sprintf(" %s JOIN %s ON %s", cleanJoinType, cleanTable, processedSQL))
			if len(join.Values) > 0 {
				args = append(args, join.Values...)
				argIndex += len(join.Values)
			}
		} else if join.Condition != "" {
			// 验证和清理条件
			cleanCondition := qb.sanitizeJoinCondition(join.Condition)
			if cleanCondition != "" {
				sql.WriteString(fmt.Sprintf(" %s JOIN %s ON %s", cleanJoinType, cleanTable, cleanCondition))
			}
		}
	}

	// WHERE子句
	if len(qb.whereConditions) > 0 {
		sql.WriteString(" WHERE ")
		for i, condition := range qb.whereConditions {
			if i > 0 {
				sql.WriteString(" " + condition.Logic + " ")
			}

			if condition.Raw != "" {
				processedSQL := qb.processPlaceholders(condition.Raw, argIndex)
				sql.WriteString(processedSQL)
				if len(condition.Values) > 0 {
					args = append(args, condition.Values...)
					argIndex += len(condition.Values)
				}
			} else if sub, ok := condition.Value.(*QueryBuilder); ok {
				// 值是子查询：以 ? 风格构建后按当前方言重编号内联
				subSQL, subArgs := subQuestionSQL(sub)
				processedSQL := qb.processPlaceholders(subSQL, argIndex)
				sql.WriteString(fmt.Sprintf("%s %s (%s)", condition.Column, condition.Operator, processedSQL))
				args = append(args, subArgs...)
				argIndex += len(subArgs)
			} else {
				placeholder := qb.buildPlaceholder(argIndex)
				cleanCol := qb.sanitizeColumn(condition.Column)
				cleanOp := qb.sanitizeOperator(condition.Operator)
				if cleanCol == "" || cleanOp == "" {
					// 非法列名/操作符 fail-closed
					sql.WriteString("1 = 0")
					continue
				}
				sql.WriteString(fmt.Sprintf("%s %s %s", cleanCol, cleanOp, placeholder))
				args = append(args, condition.Value)
				argIndex++
			}
		}
	}

	// GROUP BY子句
	if len(qb.groupByColumns) > 0 {
		sql.WriteString(" GROUP BY ")
		validGroupBy := make([]string, 0, len(qb.groupByColumns))
		for _, col := range qb.groupByColumns {
			if cleanCol := qb.sanitizeColumn(col); cleanCol != "" {
				validGroupBy = append(validGroupBy, cleanCol)
			}
		}
		if len(validGroupBy) > 0 {
			sql.WriteString(strings.Join(validGroupBy, ", "))
		} else {
			// 如果没有有效的GROUP BY列，移除GROUP BY子句
			sql.WriteString("1") // 使用1作为默认分组
		}
	}

	// HAVING子句
	if len(qb.havingConditions) > 0 {
		sql.WriteString(" HAVING ")
		for i, condition := range qb.havingConditions {
			if i > 0 {
				sql.WriteString(" " + condition.Logic + " ")
			}

			if condition.Raw != "" {
				processedSQL := qb.processPlaceholders(condition.Raw, argIndex)
				sql.WriteString(processedSQL)
				if len(condition.Values) > 0 {
					args = append(args, condition.Values...)
					argIndex += len(condition.Values)
				}
			} else if sub, ok := condition.Value.(*QueryBuilder); ok {
				// 值是子查询：以 ? 风格构建后按当前方言重编号内联
				subSQL, subArgs := subQuestionSQL(sub)
				processedSQL := qb.processPlaceholders(subSQL, argIndex)
				sql.WriteString(fmt.Sprintf("%s %s (%s)", condition.Column, condition.Operator, processedSQL))
				args = append(args, subArgs...)
				argIndex += len(subArgs)
			} else {
				placeholder := qb.buildPlaceholder(argIndex)
				cleanCol := qb.sanitizeColumn(condition.Column)
				cleanOp := qb.sanitizeOperator(condition.Operator)
				if cleanCol == "" || cleanOp == "" {
					// 非法列名/操作符 fail-closed
					sql.WriteString("1 = 0")
					continue
				}
				sql.WriteString(fmt.Sprintf("%s %s %s", cleanCol, cleanOp, placeholder))
				args = append(args, condition.Value)
				argIndex++
			}
		}
	}

	// ORDER BY子句
	hasOrderBy := false
	if len(qb.orderByColumns) > 0 {
		sql.WriteString(" ORDER BY ")
		validOrderBy := make([]string, 0, len(qb.orderByColumns))
		for _, order := range qb.orderByColumns {
			if order.Raw != "" {
				// 原生排序表达式直接使用（OrderByRaw/OrderField），不参与列名清洗
				validOrderBy = append(validOrderBy, order.Raw)
				hasOrderBy = true
				continue
			}
			cleanColumn := qb.sanitizeColumn(order.Column)
			cleanDirection := qb.sanitizeDirection(order.Direction)
			if cleanColumn != "" && cleanDirection != "" {
				validOrderBy = append(validOrderBy, fmt.Sprintf("%s %s", cleanColumn, cleanDirection))
			}
		}
		if len(validOrderBy) > 0 {
			sql.WriteString(strings.Join(validOrderBy, ", "))
			hasOrderBy = true
		} else {
			// 如果没有有效的ORDER BY列，使用默认排序
			sql.WriteString("1 ASC")
			hasOrderBy = true
		}
	}

	// SQL Server的OFFSET/FETCH语法要求必须有ORDER BY
	if !hasOrderBy && (qb.limitCount > 0 || qb.offsetCount > 0) &&
		(qb.getDriverName() == "sqlserver" || qb.getDriverName() == "mssql") {
		sql.WriteString(" ORDER BY (SELECT NULL)")
		hasOrderBy = true
	}

	// LIMIT和OFFSET子句（根据数据库类型调整语法）
	if qb.limitCount > 0 {
		driverName := qb.getDriverName()
		switch driverName {
		case "sqlserver", "mssql":
			// SQL Server使用OFFSET...ROWS FETCH NEXT...ROWS ONLY
			if qb.offsetCount > 0 {
				sql.WriteString(fmt.Sprintf(" OFFSET %d ROWS FETCH NEXT %d ROWS ONLY", qb.offsetCount, qb.limitCount))
			} else {
				sql.WriteString(fmt.Sprintf(" OFFSET 0 ROWS FETCH NEXT %d ROWS ONLY", qb.limitCount))
			}
		default:
			// MySQL, PostgreSQL, SQLite使用LIMIT...OFFSET...
			sql.WriteString(fmt.Sprintf(" LIMIT %d", qb.limitCount))
			if qb.offsetCount > 0 {
				sql.WriteString(fmt.Sprintf(" OFFSET %d", qb.offsetCount))
			}
		}
	} else if qb.offsetCount > 0 {
		// 只有OFFSET没有LIMIT的情况
		driverName := qb.getDriverName()
		switch driverName {
		case "sqlserver", "mssql":
			// SQL Server需要同时有OFFSET和FETCH
			sql.WriteString(fmt.Sprintf(" OFFSET %d ROWS", qb.offsetCount))
		default:
			// MySQL, PostgreSQL, SQLite
			sql.WriteString(fmt.Sprintf(" OFFSET %d", qb.offsetCount))
		}
	}

	// 行锁子句（MySQL/PG 标准 FOR UPDATE / FOR SHARE；SQLite 无操作；SQL Server 已在 FROM 表提示处理）
	if qb.lockMode != lockNone {
		switch qb.getDriverName() {
		case "mysql":
			if qb.lockMode == lockUpdate {
				sql.WriteString(" FOR UPDATE")
			} else {
				sql.WriteString(" FOR SHARE")
			}
		case "postgres", "postgresql", "pq":
			if qb.lockMode == lockUpdate {
				sql.WriteString(" FOR UPDATE")
			} else {
				sql.WriteString(" FOR SHARE")
			}
		}
	}

	// UNION 子句：子查询以 ? 风格构建后按当前方言重编号追加
	for _, u := range qb.unions {
		usql, uargs := subQuestionSQL(u.qb)
		processed := qb.processPlaceholders(usql, argIndex)
		if u.all {
			sql.WriteString(" UNION ALL ")
		} else {
			sql.WriteString(" UNION ")
		}
		sql.WriteString(processed)
		args = append(args, uargs...)
		argIndex += len(uargs)
	}

	return sql.String(), args
}

// buildInsertSQL 构建INSERT SQL
func (qb *QueryBuilder) buildInsertSQL(data map[string]interface{}) (string, []interface{}) {
	columns := make([]string, 0, len(data))
	placeholders := make([]string, 0, len(data))
	args := make([]interface{}, 0, len(data))

	for column, value := range data {
		columns = append(columns, column)
		args = append(args, value)
	}

	// 根据数据库类型生成占位符
	driverName := qb.getDriverName()
	for i := range columns {
		switch driverName {
		case "postgres", "postgresql", "pq":
			placeholders = append(placeholders, fmt.Sprintf("$%d", i+1))
		case "sqlserver", "mssql":
			placeholders = append(placeholders, fmt.Sprintf("@p%d", i+1))
		default:
			placeholders = append(placeholders, "?")
		}
	}

	sql := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		qb.tableName,
		strings.Join(columns, ", "),
		strings.Join(placeholders, ", "))

	return sql, args
}

// buildUpdateSQL 构建UPDATE SQL
func (qb *QueryBuilder) buildUpdateSQL(data map[string]interface{}) (string, []interface{}) {
	var sql strings.Builder
	var args []interface{}

	sql.WriteString("UPDATE ")
	sql.WriteString(qb.tableName)
	sql.WriteString(" SET ")

	setParts := make([]string, 0, len(data))
	argIndex := 0
	// 排序列名保证 SQL 文本与参数顺序稳定（预编译缓存/日志比对友好）
	sortedCols := make([]string, 0, len(data))
	for column := range data {
		sortedCols = append(sortedCols, column)
	}
	sort.Strings(sortedCols)
	for _, column := range sortedCols {
		placeholder := qb.buildPlaceholder(argIndex)
		setParts = append(setParts, column+" = "+placeholder)
		args = append(args, data[column])
		argIndex++
	}
	sql.WriteString(strings.Join(setParts, ", "))

	// WHERE子句
	if len(qb.whereConditions) > 0 {
		sql.WriteString(" WHERE ")
		for i, condition := range qb.whereConditions {
			if i > 0 {
				sql.WriteString(" " + condition.Logic + " ")
			}

			if condition.Raw != "" {
				// 处理原始SQL中的占位符
				processedSQL := qb.processPlaceholders(condition.Raw, argIndex)
				sql.WriteString(processedSQL)
				if len(condition.Values) > 0 {
					args = append(args, condition.Values...)
					argIndex += len(condition.Values)
				}
			} else if sub, ok := condition.Value.(*QueryBuilder); ok {
				// 值是子查询：以 ? 风格构建后按当前方言重编号内联
				subSQL, subArgs := subQuestionSQL(sub)
				processedSQL := qb.processPlaceholders(subSQL, argIndex)
				sql.WriteString(fmt.Sprintf("%s %s (%s)", condition.Column, condition.Operator, processedSQL))
				args = append(args, subArgs...)
				argIndex += len(subArgs)
			} else {
				placeholder := qb.buildPlaceholder(argIndex)
				cleanCol := qb.sanitizeColumn(condition.Column)
				cleanOp := qb.sanitizeOperator(condition.Operator)
				if cleanCol == "" || cleanOp == "" {
					// 非法列名/操作符 fail-closed
					sql.WriteString("1 = 0")
					continue
				}
				sql.WriteString(fmt.Sprintf("%s %s %s", cleanCol, cleanOp, placeholder))
				args = append(args, condition.Value)
				argIndex++
			}
		}
	}

	return sql.String(), args
}

// buildDeleteSQL 构建DELETE SQL
func (qb *QueryBuilder) buildDeleteSQL() (string, []interface{}) {
	var sql strings.Builder
	var args []interface{}
	argIndex := 0

	sql.WriteString("DELETE FROM ")
	sql.WriteString(qb.tableName)

	// WHERE子句
	if len(qb.whereConditions) > 0 {
		sql.WriteString(" WHERE ")
		for i, condition := range qb.whereConditions {
			if i > 0 {
				sql.WriteString(" " + condition.Logic + " ")
			}

			if condition.Raw != "" {
				processedSQL := qb.processPlaceholders(condition.Raw, argIndex)
				sql.WriteString(processedSQL)
				if len(condition.Values) > 0 {
					args = append(args, condition.Values...)
					argIndex += len(condition.Values)
				}
			} else if sub, ok := condition.Value.(*QueryBuilder); ok {
				// 值是子查询：以 ? 风格构建后按当前方言重编号内联
				subSQL, subArgs := subQuestionSQL(sub)
				processedSQL := qb.processPlaceholders(subSQL, argIndex)
				sql.WriteString(fmt.Sprintf("%s %s (%s)", condition.Column, condition.Operator, processedSQL))
				args = append(args, subArgs...)
				argIndex += len(subArgs)
			} else {
				placeholder := qb.buildPlaceholder(argIndex)
				cleanCol := qb.sanitizeColumn(condition.Column)
				cleanOp := qb.sanitizeOperator(condition.Operator)
				if cleanCol == "" || cleanOp == "" {
					// 非法列名/操作符 fail-closed
					sql.WriteString("1 = 0")
					continue
				}
				sql.WriteString(fmt.Sprintf("%s %s %s", cleanCol, cleanOp, placeholder))
				args = append(args, condition.Value)
				argIndex++
			}
		}
	}

	return sql.String(), args
}

// scanRows 扫描行数据
func (qb *QueryBuilder) scanRows(rows *sql.Rows) ([]map[string]interface{}, error) {
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	var results []map[string]interface{}

	for rows.Next() {
		values := make([]interface{}, len(columns))
		valuePtrs := make([]interface{}, len(columns))

		for i := range values {
			valuePtrs[i] = &values[i]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			return nil, err
		}

		row := make(map[string]interface{})
		for i, column := range columns {
			row[column] = qb.convertDatabaseValue(values[i])
		}

		results = append(results, row)
	}

	return results, nil
}

// isDuplicateKeyError 判断错误是否为唯一键/主键冲突（大小写不敏感，兼容各驱动报错文本）
func isDuplicateKeyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate") || strings.Contains(msg, "unique") || strings.Contains(msg, "primary key")
}

// convertDatabaseValue 转换数据库返回值为合适的Go类型
func (qb *QueryBuilder) convertDatabaseValue(value interface{}) interface{} {
	if value == nil {
		return nil
	}

	switch v := value.(type) {
	case []byte:
		// 智能处理字节数组 - 需要判断其实际内容类型
		return qb.convertByteArraySmart(v)
	case int8:
		return int64(v)
	case int16:
		return int64(v)
	case int32:
		return int64(v)
	case int64:
		return v
	case uint8:
		return int64(v)
	case uint16:
		return int64(v)
	case uint32:
		return int64(v)
	case uint64:
		// 注意：uint64可能超出int64范围，但为了一致性转换为int64
		if v <= 9223372036854775807 { // math.MaxInt64
			return int64(v)
		}
		return v // 保持原类型，避免溢出
	case float32:
		return float64(v)
	case float64:
		return v
	case bool:
		return v
	case string:
		// 字符串原样返回：不做Base64自动解码（纯字母数字文本是合法Base64），
		// 也不做JSON自动解析（保持类型稳定，JSON字段请用实现sql.Scanner的类型读取）
		return v
	case time.Time:
		return v
	default:
		// 对于其他复杂类型，尝试转换为字符串
		if stringer, ok := v.(fmt.Stringer); ok {
			return stringer.String()
		}
		return v
	}
}

// convertByteArraySmart 智能转换字节数组
func (qb *QueryBuilder) convertByteArraySmart(data []byte) interface{} {
	if len(data) == 0 {
		return ""
	}

	// 检查是否是有效的UTF-8字符串
	if !utf8.Valid(data) {
		// 如果不是有效UTF-8，可能是二进制数据，返回原字节数组
		return data
	}

	// 转换为字符串用于分析
	str := string(data)

	// 1. NULL值处理
	if qb.isNullValue(str) {
		return nil
	}

	// 2. 检查是否是整数
	if intVal, ok := qb.tryParseInteger(str); ok {
		return intVal
	}

	// 3. 检查是否是浮点数
	if floatVal, ok := qb.tryParseFloat(str); ok {
		return floatVal
	}

	// 4. 检查是否是布尔值
	if boolVal, ok := qb.tryParseBool(str); ok {
		return boolVal
	}

	// 5. 检查是否是时间/日期
	if timeVal, ok := qb.tryParseTime(str); ok {
		return timeVal
	}

	// 6. 检查是否是JSON
	if jsonVal, ok := qb.tryParseJSON(str); ok {
		return jsonVal
	}

	// 7. 检查是否是UUID
	if qb.isUUID(str) {
		return str // UUID保持为字符串
	}

	// 不做Base64自动解码：普通文本与Base64无法可靠区分，
	// 自动解码会把合法的字母数字字符串改写成乱码（该启发式曾导致随机的属性测试数据损坏）
	return str
}

// isNullValue 检查是否是NULL值表示
func (qb *QueryBuilder) isNullValue(str string) bool {
	switch strings.ToLower(strings.TrimSpace(str)) {
	case "null", "nil", "<null>", "\\n":
		return true
	}
	return false
}

// tryParseInteger 尝试解析整数
func (qb *QueryBuilder) tryParseInteger(str string) (int64, bool) {
	str = strings.TrimSpace(str)
	if str == "" {
		return 0, false
	}

	// 使用正则表达式检查是否是纯整数格式
	intRegex := regexp.MustCompile(`^[+-]?\d+$`)
	if !intRegex.MatchString(str) {
		return 0, false
	}

	if val, err := strconv.ParseInt(str, 10, 64); err == nil {
		return val, true
	}
	return 0, false
}

// tryParseFloat 尝试解析浮点数
func (qb *QueryBuilder) tryParseFloat(str string) (float64, bool) {
	str = strings.TrimSpace(str)
	if str == "" {
		return 0, false
	}

	// 使用正则表达式检查是否是浮点数格式
	floatRegex := regexp.MustCompile(`^[+-]?(\d+\.?\d*|\d*\.\d+)([eE][+-]?\d+)?$`)
	if !floatRegex.MatchString(str) {
		return 0, false
	}

	// 必须包含小数点或科学记数法才认为是浮点数
	if !strings.Contains(str, ".") && !strings.ContainsAny(strings.ToLower(str), "e") {
		return 0, false
	}

	if val, err := strconv.ParseFloat(str, 64); err == nil {
		return val, true
	}
	return 0, false
}

// tryParseBool 尝试解析布尔值
func (qb *QueryBuilder) tryParseBool(str string) (bool, bool) {
	str = strings.ToLower(strings.TrimSpace(str))
	switch str {
	case "true", "yes", "on", "1", "y", "t":
		return true, true
	case "false", "no", "off", "0", "n", "f":
		return false, true
	}
	return false, false
}

// tryParseTime 尝试解析时间
func (qb *QueryBuilder) tryParseTime(str string) (time.Time, bool) {
	str = strings.TrimSpace(str)
	if str == "" {
		return time.Time{}, false
	}

	// 常见的时间格式
	timeFormats := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02",
		"15:04:05",
		"2006/01/02 15:04:05",
		"2006/01/02",
		"01/02/2006",
		"01-02-2006",
	}

	for _, format := range timeFormats {
		if t, err := time.Parse(format, str); err == nil {
			return t, true
		}
	}

	// 尝试解析Unix时间戳
	if qb.looksLikeTimestamp(str) {
		if timestamp, err := strconv.ParseInt(str, 10, 64); err == nil {
			// 区分秒级和毫秒级时间戳
			if timestamp > 1e10 { // 毫秒级时间戳
				return time.Unix(timestamp/1000, (timestamp%1000)*1000000), true
			} else { // 秒级时间戳
				return time.Unix(timestamp, 0), true
			}
		}
	}

	return time.Time{}, false
}

// tryParseJSON 尝试解析JSON
func (qb *QueryBuilder) tryParseJSON(str string) (interface{}, bool) {
	str = strings.TrimSpace(str)
	if str == "" {
		return nil, false
	}

	// 快速检查是否看起来像JSON
	if !qb.looksLikeJSON(str) {
		return nil, false
	}

	var result interface{}
	if err := json.Unmarshal([]byte(str), &result); err == nil {
		return result, true
	}

	return nil, false
}

// isUUID 检查是否是UUID格式
func (qb *QueryBuilder) isUUID(str string) bool {
	// UUID正则表达式
	uuidRegex := regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-5][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)
	return uuidRegex.MatchString(str)
}

// looksLikeJSON 检查是否看起来像JSON
func (qb *QueryBuilder) looksLikeJSON(str string) bool {
	str = strings.TrimSpace(str)
	return (strings.HasPrefix(str, "{") && strings.HasSuffix(str, "}")) ||
		(strings.HasPrefix(str, "[") && strings.HasSuffix(str, "]"))
}

// looksLikeURL 检查是否看起来像URL
func (qb *QueryBuilder) looksLikeURL(str string) bool {
	return strings.HasPrefix(str, "http://") ||
		strings.HasPrefix(str, "https://") ||
		strings.HasPrefix(str, "ftp://") ||
		strings.Contains(str, "://")
}

// looksLikeEmail 检查是否看起来像邮箱
func (qb *QueryBuilder) looksLikeEmail(str string) bool {
	emailRegex := regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$`)
	return emailRegex.MatchString(str)
}

// isValidBase64Format 检查是否是有效的Base64格式
func (qb *QueryBuilder) isValidBase64Format(str string) bool {
	// 长度必须是4的倍数（除非使用了填充）
	if len(str) < 4 {
		return false
	}

	// Base64字符集检查
	base64Regex := regexp.MustCompile(`^[A-Za-z0-9+/]*={0,2}$`)
	if !base64Regex.MatchString(str) {
		// 尝试URL安全的Base64
		base64URLRegex := regexp.MustCompile(`^[A-Za-z0-9_-]*={0,2}$`)
		if !base64URLRegex.MatchString(str) {
			return false
		}
	}

	// 填充字符只能出现在末尾
	if strings.Contains(str[:len(str)-2], "=") {
		return false
	}

	return true
}

// isDecodedTextMeaningful 验证解码后的内容是否有意义
func (qb *QueryBuilder) isDecodedTextMeaningful(decoded string) bool {
	// 空字符串认为有效
	if decoded == "" {
		return true
	}

	// 长度检查：太短或太长都可能不是有意义的文本
	if len(decoded) < 1 || len(decoded) > 10000 {
		return false
	}

	// 检查控制字符比例
	controlCharCount := 0
	printableCharCount := 0

	for _, r := range decoded {
		if r < 32 && r != '\t' && r != '\n' && r != '\r' {
			controlCharCount++
		} else {
			printableCharCount++
		}
	}

	// 如果控制字符过多，可能不是文本
	if controlCharCount > 0 && float64(controlCharCount)/float64(len(decoded)) > 0.1 {
		return false
	}

	// 必须有可打印字符
	if printableCharCount == 0 {
		return false
	}

	// 检查是否包含常见的无意义字符序列
	meaninglessPatterns := []string{
		"\x00\x00\x00",                         // 连续的空字节
		"\xff\xff\xff",                         // 连续的0xFF
		string([]byte{0x89, 0x50, 0x4E, 0x47}), // PNG文件头
		string([]byte{0xFF, 0xD8, 0xFF}),       // JPEG文件头
		"BM",                                   // BMP文件头
		"GIF",                                  // GIF文件头
	}

	for _, pattern := range meaninglessPatterns {
		if strings.Contains(decoded, pattern) {
			return false
		}
	}

	return true
}

// looksLikeTimestamp 检查字符串是否看起来像时间戳（保留用于时间解析）
func (qb *QueryBuilder) looksLikeTimestamp(str string) bool {
	// Unix时间戳通常是10位或13位数字
	if len(str) == 10 || len(str) == 13 {
		for _, c := range str {
			if c < '0' || c > '9' {
				return false
			}
		}
		return true
	}
	return false
}

// InTransaction 在事务中执行
func (qb *QueryBuilder) InTransaction(tx TxInterface) *QueryBuilder {
	newBuilder := *qb
	newBuilder.transaction = tx
	return &newBuilder
}

// Connection 设置连接（按连接名）
func (qb *QueryBuilder) Connection(connectionName string) *QueryBuilder {
	conn, err := DefaultManager().Connection(connectionName)
	if err == nil {
		qb.connection = conn
	}
	return qb
}

// WithConnection 直接绑定连接实例
// 适用于已持有 Connection 的场景（如测试或自定义连接管理），优先级高于连接名
func (qb *QueryBuilder) WithConnection(conn Connection) *QueryBuilder {
	qb.connection = conn
	return qb
}

// Context 设置上下文
func (qb *QueryBuilder) Context(ctx context.Context) *QueryBuilder {
	qb.ctx = ctx
	return qb
}

// isSliceOrArray 检查值是否是切片或数组
func (qb *QueryBuilder) isSliceOrArray(value interface{}) bool {
	if value == nil {
		return false
	}

	switch value.(type) {
	case []string, []int, []int8, []int16, []int32, []int64,
		[]uint, []uint8, []uint16, []uint32, []uint64,
		[]float32, []float64, []bool, []interface{}:
		return true
	default:
		// 使用反射检查其他类型的切片
		v := reflect.ValueOf(value)
		return v.Kind() == reflect.Slice || v.Kind() == reflect.Array
	}
}

// getDriverName 获取数据库驱动名称
func (qb *QueryBuilder) getDriverName() string {
	if qb.forceQuestion {
		return ""
	}
	// 优先从连接配置解析驱动名，不触碰连接池：
	// 此前每次调用都会经 DefaultManager().Connection() 触发 Ping 健康检查，
	// 在事务中（池被事务占满）会死锁，且热路径上每次调用白付一次 Ping 往返
	connName := qb.connectionName
	if connName == "" {
		connName = "default"
	}
	if cfg, err := DefaultManager().GetConfig(connName); err == nil && cfg != nil {
		return cfg.GetDriverName()
	}
	conn, err := qb.getConnection()
	if err != nil {
		return ""
	}
	return conn.GetDriver()
}

// buildPlaceholder 根据数据库类型构建占位符
func (qb *QueryBuilder) buildPlaceholder(index int) string {
	driverName := qb.getDriverName()
	switch driverName {
	case "postgres", "postgresql", "pq":
		// PostgreSQL使用$1, $2, $3...
		return fmt.Sprintf("$%d", index+1)
	case "sqlserver", "mssql":
		// SQL Server使用@p1, @p2, @p3...
		return fmt.Sprintf("@p%d", index+1)
	default:
		// MySQL和SQLite使用?
		return "?"
	}
}

// processPlaceholders 处理原始SQL中的占位符
func (qb *QueryBuilder) processPlaceholders(sql string, startIndex int) string {
	driverName := qb.getDriverName()

	var prefix string
	switch driverName {
	case "postgres", "postgresql", "pq":
		prefix = "$"
	case "sqlserver", "mssql":
		prefix = "@p"
	default:
		// MySQL和SQLite使用?占位符，无需转换
		return sql
	}

	// 单次遍历将 ? 替换为对应数据库的占位符，避免重复的字符串拷贝
	var result strings.Builder
	result.Grow(len(sql) + 8)
	placeholderIndex := startIndex + 1
	for i := 0; i < len(sql); i++ {
		if sql[i] == '?' {
			result.WriteString(prefix)
			result.WriteString(strconv.Itoa(placeholderIndex))
			placeholderIndex++
		} else {
			result.WriteByte(sql[i])
		}
	}
	return result.String()
}

// convertToStringSlice 将各种类型的切片转换为[]string
func (qb *QueryBuilder) convertToStringSlice(value interface{}) []string {
	if value == nil {
		return nil
	}

	switch v := value.(type) {
	case []string:
		return v
	case []interface{}:
		result := make([]string, 0, len(v))
		for _, item := range v {
			if str, ok := item.(string); ok {
				result = append(result, str)
			}
		}
		return result
	default:
		// 使用反射处理其他类型的切片
		rv := reflect.ValueOf(value)
		if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
			result := make([]string, 0, rv.Len())
			for i := 0; i < rv.Len(); i++ {
				if str, ok := rv.Index(i).Interface().(string); ok {
					result = append(result, str)
				}
			}
			return result
		}
		return nil
	}
}

// convertToInterfaceSlice 将各种类型的切片转换为[]interface{}
func (qb *QueryBuilder) convertToInterfaceSlice(value interface{}) []interface{} {
	if value == nil {
		return nil
	}

	switch v := value.(type) {
	case []string:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []int:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []int8:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []int16:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []int32:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []int64:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []uint:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []uint8:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []uint16:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []uint32:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []uint64:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []float32:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []float64:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []bool:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = item
		}
		return result
	case []interface{}:
		return v
	default:
		// 使用反射处理其他类型的切片
		rv := reflect.ValueOf(value)
		if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
			result := make([]interface{}, rv.Len())
			for i := 0; i < rv.Len(); i++ {
				result[i] = rv.Index(i).Interface()
			}
			return result
		}
		return nil
	}
}

// generateCacheKey 生成缓存键
func (qb *QueryBuilder) generateCacheKey() string {
	if qb.cacheKey != "" {
		return qb.cacheKey
	}

	cacheData := map[string]interface{}{
		"table":  qb.tableName,
		"select": qb.selectColumns,
		"where":  qb.whereConditions,
		"join":   qb.joinClauses,
		"group":  qb.groupByColumns,
		"having": qb.havingConditions,
		"order":  qb.orderByColumns,
		"limit":  qb.limitCount,
		"offset": qb.offsetCount,
	}

	return GenerateCacheKey("query", cacheData)
}

// 实现QueryInterface中缺失的方法

// From 设置查询表名
func (qb *QueryBuilder) From(table string) *QueryBuilder {
	qb.tableName = table
	return qb
}

// Model 设置关联的模型实例并自动获取表名
func (qb *QueryBuilder) Model(model interface{}) *QueryBuilder {
	qb.model = model

	// 自动从模型获取表名（如果尚未设置表名）
	if qb.tableName == "" {
		qb.tableName = getTableNameFromModel(model)
	}

	return qb
}

// WhereIn WHERE IN条件
func (qb *QueryBuilder) WhereIn(field string, values []interface{}) *QueryBuilder {
	if len(values) == 0 {
		// 空列表语义为假，fail-closed 防止退化为无条件
		qb.whereConditions = append(qb.whereConditions, WhereCondition{Raw: "1 = 0", Logic: "AND"})
		return qb
	}

	placeholders := make([]string, len(values))
	for i := range placeholders {
		placeholders[i] = "?"
	}

	sql := fmt.Sprintf("%s IN (%s)", field, strings.Join(placeholders, ", "))
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:    sql,
		Values: values,
		Logic:  "AND",
	})
	return qb
}

// WhereNotIn WHERE NOT IN条件
func (qb *QueryBuilder) WhereNotIn(field string, values []interface{}) *QueryBuilder {
	if len(values) == 0 {
		qb.whereConditions = append(qb.whereConditions, WhereCondition{Raw: "1 = 0", Logic: "AND"})
		return qb
	}

	placeholders := make([]string, len(values))
	for i := range placeholders {
		placeholders[i] = "?"
	}

	sql := fmt.Sprintf("%s NOT IN (%s)", field, strings.Join(placeholders, ", "))
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:    sql,
		Values: values,
		Logic:  "AND",
	})
	return qb
}

// WhereBetween WHERE BETWEEN条件
func (qb *QueryBuilder) WhereBetween(field string, values []interface{}) *QueryBuilder {
	if len(values) != 2 {
		return qb
	}

	sql := fmt.Sprintf("%s BETWEEN ? AND ?", field)
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:    sql,
		Values: values,
		Logic:  "AND",
	})
	return qb
}

// WhereNotBetween WHERE NOT BETWEEN条件
func (qb *QueryBuilder) WhereNotBetween(field string, values []interface{}) *QueryBuilder {
	if len(values) != 2 {
		return qb
	}

	sql := fmt.Sprintf("%s NOT BETWEEN ? AND ?", field)
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:    sql,
		Values: values,
		Logic:  "AND",
	})
	return qb
}

// WhereNull WHERE IS NULL条件
func (qb *QueryBuilder) WhereNull(field string) *QueryBuilder {
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:   fmt.Sprintf("%s IS NULL", field),
		Logic: "AND",
	})
	return qb
}

// WhereNotNull WHERE IS NOT NULL条件
func (qb *QueryBuilder) WhereNotNull(field string) *QueryBuilder {
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:   fmt.Sprintf("%s IS NOT NULL", field),
		Logic: "AND",
	})
	return qb
}

// WhereExists WHERE EXISTS条件
func (qb *QueryBuilder) WhereExists(subQuery interface{}) *QueryBuilder {
	var sql string
	var values []interface{}

	switch sq := subQuery.(type) {
	case string:
		sql = fmt.Sprintf("EXISTS (%s)", sq)
	case *QueryBuilder:
		subSQL, subArgs := sq.buildSelectSQL()
		sql = fmt.Sprintf("EXISTS (%s)", subSQL)
		values = subArgs
	default:
		sql = fmt.Sprintf("EXISTS (%v)", subQuery)
	}

	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:    sql,
		Values: values,
		Logic:  "AND",
	})
	return qb
}

// WhereNotExists WHERE NOT EXISTS条件
func (qb *QueryBuilder) WhereNotExists(subQuery interface{}) *QueryBuilder {
	var sql string
	var values []interface{}

	switch sq := subQuery.(type) {
	case string:
		sql = fmt.Sprintf("NOT EXISTS (%s)", sq)
	case *QueryBuilder:
		subSQL, subArgs := sq.buildSelectSQL()
		sql = fmt.Sprintf("NOT EXISTS (%s)", subSQL)
		values = subArgs
	default:
		sql = fmt.Sprintf("NOT EXISTS (%v)", subQuery)
	}

	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:    sql,
		Values: values,
		Logic:  "AND",
	})
	return qb
}

// WhereRaw 原生WHERE条件
func (qb *QueryBuilder) WhereRaw(raw string, bindings ...interface{}) *QueryBuilder {
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:    raw,
		Values: bindings,
		Logic:  "AND",
	})
	return qb
}

// SelectRaw 原生SELECT语句
func (qb *QueryBuilder) SelectRaw(raw string, bindings ...interface{}) *QueryBuilder {
	qb.selectRaws = append(qb.selectRaws, QuerySelectRaw{Raw: raw, Bindings: bindings})
	return qb
}

// FieldRaw 原生字段表达式
func (qb *QueryBuilder) FieldRaw(raw string, bindings ...interface{}) *QueryBuilder {
	// FieldRaw用于添加复杂字段表达式（与SelectRaw等价，支持绑定参数）
	qb.selectRaws = append(qb.selectRaws, QuerySelectRaw{Raw: raw, Bindings: bindings})
	return qb
}

// Distinct 去重查询
func (qb *QueryBuilder) Distinct() *QueryBuilder {
	// 修改第一个选择列为DISTINCT
	if len(qb.selectColumns) > 0 {
		qb.selectColumns[0] = "DISTINCT " + qb.selectColumns[0]
	} else {
		qb.selectColumns = []string{"DISTINCT *"}
	}
	return qb
}

// OrderByRaw 原生排序
func (qb *QueryBuilder) OrderByRaw(raw string, bindings ...interface{}) *QueryBuilder {
	// 完整排序表达式（如 "age_plus DESC"），原样嵌入不参与列名清洗
	qb.orderByColumns = append(qb.orderByColumns, OrderByClause{
		Raw: raw,
	})
	return qb
}

// OrderRand 随机排序
func (qb *QueryBuilder) OrderRand() *QueryBuilder {
	driverName := qb.getDriverName()
	var randFunc string

	switch driverName {
	case "mysql":
		randFunc = "RAND()"
	case "postgres", "postgresql", "pq":
		randFunc = "RANDOM()"
	case "sqlite":
		randFunc = "RANDOM()"
	case "sqlserver", "mssql":
		randFunc = "NEWID()"
	default:
		randFunc = "RAND()" // 默认使用MySQL语法
	}

	qb.orderByColumns = append(qb.orderByColumns, OrderByClause{
		Column:    randFunc,
		Direction: "",
	})
	return qb
}

// OrderField 字段排序
func (qb *QueryBuilder) OrderField(field string, values []interface{}, direction string) *QueryBuilder {
	// 生成FIELD()或CASE WHEN排序
	driverName := qb.getDriverName()

	if driverName == "mysql" {
		// MySQL使用FIELD()函数，直接生成完整SQL
		valueParts := make([]string, len(values)+1)
		valueParts[0] = field
		for i, value := range values {
			// 将值直接嵌入SQL（安全性：这里的值通常是预定义的枚举值）
			valueParts[i+1] = fmt.Sprintf("'%v'", value)
		}
		orderExpr := fmt.Sprintf("FIELD(%s) %s", strings.Join(valueParts, ", "), direction)

		qb.orderByColumns = append(qb.orderByColumns, OrderByClause{
			Raw: orderExpr,
		})
	} else {
		// 其他数据库使用CASE WHEN，直接生成完整SQL
		var caseSQL strings.Builder
		caseSQL.WriteString("CASE ")
		for i, value := range values {
			caseSQL.WriteString(fmt.Sprintf("WHEN %s = '%v' THEN %d ", field, value, i))
		}
		caseSQL.WriteString(fmt.Sprintf("ELSE 999 END %s", direction))

		qb.orderByColumns = append(qb.orderByColumns, OrderByClause{
			Raw: caseSQL.String(),
		})
	}

	return qb
}

// Page 分页设置
func (qb *QueryBuilder) Page(page, pageSize int) *QueryBuilder {
	qb.limitCount = pageSize
	qb.offsetCount = (page - 1) * pageSize
	return qb
}

// WithContext 设置上下文
// 支持传递context.Context用于查询取消和超时控制
func (qb *QueryBuilder) WithContext(ctx context.Context) *QueryBuilder {
	// 如果之前有cancel函数，先调用它以释放资源
	if qb.cancelFunc != nil {
		qb.cancelFunc()
		qb.cancelFunc = nil
	}
	qb.ctx = ctx
	qb.baseCtx = ctx
	return qb
}

// WithTimeout 设置超时
// 创建一个带超时的上下文，超时后查询将被取消
func (qb *QueryBuilder) WithTimeout(timeout time.Duration) *QueryBuilder {
	// 如果之前有cancel函数，先调用它以释放资源
	if qb.cancelFunc != nil {
		qb.cancelFunc()
	}
	// 从基础上下文创建超时上下文，避免上下文链问题
	ctx, cancel := context.WithTimeout(qb.baseCtx, timeout)
	qb.ctx = ctx
	qb.cancelFunc = cancel
	return qb
}

// WithDeadline 设置截止时间
// 创建一个带截止时间的上下文，到达截止时间后查询将被取消
func (qb *QueryBuilder) WithDeadline(deadline time.Time) *QueryBuilder {
	// 如果之前有cancel函数，先调用它以释放资源
	if qb.cancelFunc != nil {
		qb.cancelFunc()
	}
	// 从基础上下文创建截止时间上下文，避免上下文链问题
	ctx, cancel := context.WithDeadline(qb.baseCtx, deadline)
	qb.ctx = ctx
	qb.cancelFunc = cancel
	return qb
}

// Cancel 取消当前查询的上下文
// 如果设置了超时或截止时间，调用此方法可以提前取消
func (qb *QueryBuilder) Cancel() {
	if qb.cancelFunc != nil {
		qb.cancelFunc()
		qb.cancelFunc = nil
	}
}

// GetContext 获取当前上下文
func (qb *QueryBuilder) GetContext() context.Context {
	return qb.ctx
}

// Find 根据条件查找（支持访问器处理）
func (qb *QueryBuilder) Find(args ...interface{}) (map[string]interface{}, error) {
	// 支持 Find(id) 或 Find(dest) 模式
	if len(args) == 1 {
		// 假设是根据主键查找
		qb = qb.Where("id", "=", args[0])
	}

	return qb.First()
}

// Last 获取最后一条记录（支持访问器处理）
func (qb *QueryBuilder) Last() (map[string]interface{}, error) {
	// 保存并恢复排序，避免反转污染复用的 builder
	savedOrders := make([]OrderByClause, len(qb.orderByColumns))
	copy(savedOrders, qb.orderByColumns)
	defer func() { qb.orderByColumns = savedOrders }()

	// 反转排序以获取最后一条记录
	if len(qb.orderByColumns) == 0 {
		// 如果没有排序，默认按id降序
		qb.OrderBy("id", "DESC")
	} else {
		// 反转现有排序
		for i := range qb.orderByColumns {
			if qb.orderByColumns[i].Direction == "ASC" {
				qb.orderByColumns[i].Direction = "DESC"
			} else {
				qb.orderByColumns[i].Direction = "ASC"
			}
		}
	}

	return qb.First()
}

// Exists 检查记录是否存在
func (qb *QueryBuilder) Exists() (bool, error) {
	count, err := qb.Count()
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// executeQuery 使用当前上下文执行查询（内部辅助）
// 执行前检查上下文状态，出错时识别取消/超时并包装为 TORM 错误
func (qb *QueryBuilder) executeQuery(sqlStr string, args []interface{}) (*sql.Rows, error) {
	// 检查上下文是否已取消
	if err := qb.ctx.Err(); err != nil {
		return nil, qb.wrapContextError(err, sqlStr, args)
	}

	var rows *sql.Rows
	var err error

	if qb.transaction != nil {
		rows, err = qb.transaction.QueryContext(qb.ctx, sqlStr, args...)
	} else if qb.connection != nil {
		rows, err = qb.connection.QueryContext(qb.ctx, sqlStr, args...)
	} else {
		conn, connErr := qb.getConnection()
		if connErr != nil {
			return nil, connErr
		}
		rows, err = conn.QueryContext(qb.ctx, sqlStr, args...)
	}

	if err != nil {
		return nil, qb.wrapContextError(err, sqlStr, args)
	}

	return rows, nil
}

// wrapContextError 包装上下文相关错误
// 将context.Canceled和context.DeadlineExceeded转换为TORM错误
func (qb *QueryBuilder) wrapContextError(err error, sqlStr string, args []interface{}) error {
	if err == nil {
		return nil
	}

	// 检查是否是上下文取消错误
	if err == context.Canceled {
		return NewError(ErrCodeCanceled, "query canceled").
			WithSQL(sqlStr, args...).
			WithContext("table", qb.tableName).
			WithCause(err)
	}

	// 检查是否是超时错误
	if err == context.DeadlineExceeded {
		return NewError(ErrCodeTimeout, "query timeout").
			WithSQL(sqlStr, args...).
			WithContext("table", qb.tableName).
			WithCause(err)
	}

	// 检查底层错误是否包含上下文错误
	if qb.ctx.Err() == context.Canceled {
		return NewError(ErrCodeCanceled, "query canceled").
			WithSQL(sqlStr, args...).
			WithContext("table", qb.tableName).
			WithCause(err)
	}

	if qb.ctx.Err() == context.DeadlineExceeded {
		return NewError(ErrCodeTimeout, "query timeout").
			WithSQL(sqlStr, args...).
			WithContext("table", qb.tableName).
			WithCause(err)
	}

	// 返回原始错误
	return err
}

// aggregateQuery 聚合查询辅助方法
// 执行 SELECT FN(field) as result，返回原始值（无匹配记录时为 nil）
func (qb *QueryBuilder) aggregateQuery(fn, field string) (interface{}, error) {
	// 备份原始查询配置
	// 备份并在 defer 中恢复（含 selectRaws，否则聚合 SQL 会混入 SelectRaw 列导致语法错误）
	originalSelect := qb.selectColumns
	originalSelectRaws := qb.selectRaws
	originalLimit := qb.limitCount
	originalOffset := qb.offsetCount
	defer func() {
		qb.selectColumns = originalSelect
		qb.selectRaws = originalSelectRaws
		qb.limitCount = originalLimit
		qb.offsetCount = originalOffset
	}()

	qb.selectColumns = []string{fmt.Sprintf("%s(%s) as result", fn, field)}
	qb.selectRaws = nil
	qb.limitCount = 0
	qb.offsetCount = 0

	sqlStr, args := qb.buildSelectSQL()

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
		return nil, WrapError(err, ErrCodeQueryFailed, fmt.Sprintf("%s 聚合查询执行失败", fn)).
			WithContext("field", field).
			WithContext("table", qb.tableName)
	}
	defer rows.Close()

	if !rows.Next() {
		return nil, nil
	}

	var result interface{}
	if err := rows.Scan(&result); err != nil {
		return nil, err
	}

	return result, nil
}

// toFloat64 将数据库返回值转换为 float64
func toFloat64(v interface{}) float64 {
	switch n := v.(type) {
	case nil:
		return 0
	case float64:
		return n
	case float32:
		return float64(n)
	case int64:
		return float64(n)
	case int:
		return float64(n)
	case int32:
		return float64(n)
	case []byte:
		var f float64
		if _, err := fmt.Sscanf(string(n), "%g", &f); err == nil {
			return f
		}
		return 0
	default:
		return 0
	}
}

// Sum 求和
func (qb *QueryBuilder) Sum(field string) (float64, error) {
	result, err := qb.aggregateQuery("SUM", field)
	if err != nil {
		return 0, err
	}
	return toFloat64(result), nil
}

// Avg 平均值
func (qb *QueryBuilder) Avg(field string) (float64, error) {
	result, err := qb.aggregateQuery("AVG", field)
	if err != nil {
		return 0, err
	}
	return toFloat64(result), nil
}

// Max 最大值
func (qb *QueryBuilder) Max(field string) (interface{}, error) {
	return qb.aggregateQuery("MAX", field)
}

// Min 最小值
func (qb *QueryBuilder) Min(field string) (interface{}, error) {
	return qb.aggregateQuery("MIN", field)
}

// Increment 字段自增（默认自增 1）
func (qb *QueryBuilder) Increment(field string, amount ...int) (int64, error) {
	return qb.incrementDecrement(field, "+", amount...)
}

// Decrement 字段自减（默认自减 1）
func (qb *QueryBuilder) Decrement(field string, amount ...int) (int64, error) {
	return qb.incrementDecrement(field, "-", amount...)
}

// incrementDecrement 自增/自减的公共实现
func (qb *QueryBuilder) incrementDecrement(field, op string, amount ...int) (int64, error) {
	delta := 1
	if len(amount) > 0 {
		delta = amount[0]
	}

	var sqlText strings.Builder
	var args []interface{}
	argIndex := 0

	sqlText.WriteString(fmt.Sprintf("UPDATE %s SET %s = %s %s %d", qb.tableName, field, field, op, delta))

	if len(qb.whereConditions) > 0 {
		sqlText.WriteString(" WHERE ")
		for i, where := range qb.whereConditions {
			if i > 0 {
				logic := where.Logic
				if logic == "" {
					logic = "AND"
				}
				sqlText.WriteString(" " + logic + " ")
			}

			if where.Raw != "" {
				processedSQL := qb.processPlaceholders(where.Raw, argIndex)
				sqlText.WriteString(processedSQL)
				if len(where.Values) > 0 {
					args = append(args, where.Values...)
					argIndex += len(where.Values)
				}
			} else {
				placeholder := qb.buildPlaceholder(argIndex)
				sqlText.WriteString(fmt.Sprintf("%s %s %s", where.Column, where.Operator, placeholder))
				args = append(args, where.Value)
				argIndex++
			}
		}
	}

	var result sql.Result
	var err error

	if qb.transaction != nil {
		result, err = qb.transaction.ExecContext(qb.ctx, sqlText.String(), args...)
	} else {
		conn, connErr := qb.getConnection()
		if connErr != nil {
			return 0, connErr
		}
		result, err = conn.ExecContext(qb.ctx, sqlText.String(), args...)
	}

	if err != nil {
		return 0, WrapError(err, ErrCodeQueryFailed, "increment/decrement failed")
	}

	return result.RowsAffected()
}

// InsertBatch 批量插入数据
func (qb *QueryBuilder) InsertBatch(data []map[string]interface{}) (int64, error) {
	if len(data) == 0 {
		return 0, nil
	}

	// 处理时间字段
	if qb.timeManager != nil && len(qb.timeFields) > 0 {
		for i, row := range data {
			data[i] = qb.timeManager.ProcessInsertData(row, qb.timeFields)
		}
	}

	// 获取所有列名
	columnSet := make(map[string]bool)
	for _, row := range data {
		for column := range row {
			columnSet[column] = true
		}
	}

	columns := make([]string, 0, len(columnSet))
	for column := range columnSet {
		columns = append(columns, column)
	}

	// 构建SQL
	var sql strings.Builder
	sql.WriteString(fmt.Sprintf("INSERT INTO %s (%s) VALUES ",
		qb.tableName, strings.Join(columns, ", ")))

	// 构建VALUES部分
	var args []interface{}
	valueParts := make([]string, len(data))

	for i, row := range data {
		placeholders := make([]string, len(columns))
		for j, column := range columns {
			if value, exists := row[column]; exists {
				args = append(args, value)
			} else {
				args = append(args, nil)
			}

			// 根据数据库类型生成占位符
			driverName := qb.getDriverName()
			switch driverName {
			case "postgres", "postgresql", "pq":
				placeholders[j] = fmt.Sprintf("$%d", len(args))
			case "sqlserver", "mssql":
				placeholders[j] = fmt.Sprintf("@p%d", len(args))
			default:
				placeholders[j] = "?"
			}
		}
		valueParts[i] = fmt.Sprintf("(%s)", strings.Join(placeholders, ", "))
	}

	sql.WriteString(strings.Join(valueParts, ", "))

	// SQL Server 单条语句参数上限 2100，超出时自动分批执行
	driverName := qb.getDriverName()
	if (driverName == "sqlserver" || driverName == "mssql") && len(data) > 0 && len(args) > 2000 {
		columnCount := len(columns)
		if columnCount < 1 {
			columnCount = 1
		}
		rowsPerBatch := 2000 / columnCount
		if rowsPerBatch < 1 {
			rowsPerBatch = 1
		}
		var total int64
		for chunkStart := 0; chunkStart < len(data); chunkStart += rowsPerBatch {
			chunkEnd := chunkStart + rowsPerBatch
			if chunkEnd > len(data) {
				chunkEnd = len(data)
			}
			n, err := qb.InsertBatch(data[chunkStart:chunkEnd])
			if err != nil {
				return total, err
			}
			total += n
		}
		return total, nil
	}

	// 执行插入
	var result interface{}
	var err error

	if qb.transaction != nil {
		result, err = qb.transaction.ExecContext(qb.ctx, sql.String(), args...)
	} else {
		conn, connErr := qb.getConnection()
		if connErr != nil {
			return 0, connErr
		}
		result, err = conn.ExecContext(qb.ctx, sql.String(), args...)
	}

	if err != nil {
		return 0, err
	}

	// 返回影响的行数
	if sqlResult, ok := result.(interface{ RowsAffected() (int64, error) }); ok {
		return sqlResult.RowsAffected()
	}

	return int64(len(data)), nil
}

// Exp 高级表达式
func (qb *QueryBuilder) Exp(field string, expression string, bindings ...interface{}) *QueryBuilder {
	// 将表达式作为原生SQL添加到WHERE条件中
	sql := fmt.Sprintf("%s %s", field, expression)
	qb.whereConditions = append(qb.whereConditions, WhereCondition{
		Raw:    sql,
		Values: bindings,
		Logic:  "AND",
	})
	return qb
}

// ToSQL 构建SQL语句
func (qb *QueryBuilder) ToSQL() (string, []interface{}, error) {
	sql, args := qb.buildSelectSQL()
	return sql, args, nil
}

// Clone 克隆查询构建器
func (qb *QueryBuilder) Clone() *QueryBuilder {
	newBuilder := &QueryBuilder{
		connection:       qb.connection,
		connectionName:   qb.connectionName,
		tableName:        qb.tableName,
		model:            qb.model,
		selectColumns:    make([]string, len(qb.selectColumns)),
		selectRaws:       make([]QuerySelectRaw, len(qb.selectRaws)),
		whereConditions:  make([]WhereCondition, len(qb.whereConditions)),
		joinClauses:      make([]JoinClause, len(qb.joinClauses)),
		orderByColumns:   make([]OrderByClause, len(qb.orderByColumns)),
		groupByColumns:   make([]string, len(qb.groupByColumns)),
		havingConditions: make([]WhereCondition, len(qb.havingConditions)),
		limitCount:       qb.limitCount,
		offsetCount:      qb.offsetCount,
		transaction:      qb.transaction,
		cacheEnabled:     qb.cacheEnabled,
		cacheTTL:         qb.cacheTTL,
		cacheTags:        make([]string, len(qb.cacheTags)),
		cacheKey:         qb.cacheKey,
		ctx:              qb.ctx,
		baseCtx:          qb.baseCtx,
		timeManager:      qb.timeManager,
		timeFields:       make([]TimeFieldInfo, len(qb.timeFields)),
		unions:           append([]unionEntry(nil), qb.unions...),
		scanMode:         qb.scanMode,
		lockMode:         qb.lockMode,
		conflictCols:     append([]string(nil), qb.conflictCols...),
		conflictUpdate:   append([]string(nil), qb.conflictUpdate...),
		conflictIgnore:   qb.conflictIgnore,
	}

	// 复制切片内容
	copy(newBuilder.selectColumns, qb.selectColumns)
	copy(newBuilder.selectRaws, qb.selectRaws)
	copy(newBuilder.whereConditions, qb.whereConditions)
	copy(newBuilder.joinClauses, qb.joinClauses)
	copy(newBuilder.orderByColumns, qb.orderByColumns)
	copy(newBuilder.groupByColumns, qb.groupByColumns)
	copy(newBuilder.havingConditions, qb.havingConditions)
	copy(newBuilder.cacheTags, qb.cacheTags)
	copy(newBuilder.timeFields, qb.timeFields)

	return newBuilder
}

// applyAccessors 应用访问器处理数据
func (qb *QueryBuilder) applyAccessors(data []map[string]interface{}) []map[string]interface{} {
	// 如果没有绑定模型，直接返回原始数据
	if qb.model == nil {
		return data
	}

	// 创建访问器处理器
	processor := NewAccessorProcessor(qb.model)

	// 应用访问器处理
	return processor.ProcessDataSlice(data)
}

// WithModel 绑定模型（用于模型支持）
func (qb *QueryBuilder) WithModel(model interface{}) *QueryBuilder {
	qb.model = model
	return qb
}

// validateTableName 验证表名
func (qb *QueryBuilder) validateTableName(tableName string) error {
	if tableName == "" {
		return NewError(ErrCodeInvalidParameter, "表名不能为空")
	}

	// 检查表名长度
	if len(tableName) > 64 {
		return NewError(ErrCodeInvalidParameter, "表名长度不能超过64个字符")
	}

	// 检查是否包含危险字符
	if qb.containsDangerousChars(tableName) {
		return NewError(ErrCodeInvalidParameter, "表名包含非法字符")
	}

	return nil
}

// validateColumnName 验证列名
func (qb *QueryBuilder) validateColumnName(columnName string) error {
	if columnName == "" {
		return NewError(ErrCodeInvalidParameter, "列名不能为空")
	}

	// 检查列名长度
	if len(columnName) > 64 {
		return NewError(ErrCodeInvalidParameter, "列名长度不能超过64个字符")
	}

	// 检查是否包含危险字符
	if qb.containsDangerousChars(columnName) {
		return NewError(ErrCodeInvalidParameter, "列名包含非法字符")
	}

	return nil
}

// sanitizeTableName 清理表名
func (qb *QueryBuilder) sanitizeTableName(tableName string) string {
	if tableName == "" {
		return "unknown_table"
	}

	// 移除危险字符，只保留字母、数字、下划线和点号
	re := regexp.MustCompile(`[^a-zA-Z0-9_.]`)
	cleaned := re.ReplaceAllString(tableName, "")

	// 确保不为空
	if cleaned == "" {
		return "unknown_table"
	}

	// 限制长度
	if len(cleaned) > 64 {
		cleaned = cleaned[:64]
	}

	return cleaned
}

// sanitizeColumn 清理列名或表达式
func (qb *QueryBuilder) sanitizeColumn(column string) string {
	if column == "" {
		return ""
	}

	// 检查是否包含危险字符
	if qb.containsDangerousChars(column) {
		// 如果包含危险字符，返回空字符串
		return ""
	}

	// 特殊情况：如果是 *, COUNT(*), SUM(...) 等聚合函数或通配符
	if qb.isValidSQLExpression(column) {
		return column
	}

	// 移除特殊字符，只保留字母、数字、下划线、点号和空格（用于AS语句）
	re := regexp.MustCompile(`[^a-zA-Z0-9_.\s()]`)
	cleaned := re.ReplaceAllString(column, "")

	// 确保不为空
	if cleaned == "" {
		return ""
	}

	// 限制长度
	if len(cleaned) > 128 {
		cleaned = cleaned[:128]
	}

	return cleaned
}

// isValidSQLExpression 检查是否是有效的SQL表达式
func (qb *QueryBuilder) isValidSQLExpression(expr string) bool {
	exprUpper := strings.TrimSpace(strings.ToUpper(expr))

	// 常见的安全SQL表达式模式
	safePatterns := []string{
		"*",
		"COUNT(*)",
		"COUNT(DISTINCT",
		"SUM(",
		"AVG(",
		"MIN(",
		"MAX(",
		"DISTINCT",
	}

	for _, pattern := range safePatterns {
		if strings.HasPrefix(exprUpper, pattern) {
			return true
		}
	}

	// 检查是否是 table.* 格式 (如 roles.*, users.*)
	tableStarPattern := regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\.\*$`)
	if tableStarPattern.MatchString(strings.TrimSpace(expr)) {
		return true
	}

	// 检查是否是简单的列名（字母、数字、下划线、点号）
	re := regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)*(\s+AS\s+[a-zA-Z_][a-zA-Z0-9_]*)?$`)
	return re.MatchString(expr)
}

// containsDangerousChars 检查是否包含危险字符
func (qb *QueryBuilder) containsDangerousChars(input string) bool {
	// 危险特殊字符 - 这些在任何位置都不允许
	dangerousChars := []string{
		";", "--", "/*", "*/", "'", "\"", "\\",
	}

	for _, char := range dangerousChars {
		if strings.Contains(input, char) {
			return true
		}
	}

	// SQL关键字 - 只有当它们作为独立单词出现时才危险
	// 例如 "soft_delete_test" 包含 "delete" 但不是独立的关键字
	// 而 "DELETE FROM" 中的 "DELETE" 是独立的关键字
	dangerousKeywords := []string{
		"DROP", "DELETE", "UPDATE", "INSERT", "ALTER", "CREATE",
		"TRUNCATE", "EXEC", "EXECUTE", "SCRIPT", "UNION", "SELECT",
	}

	upperInput := strings.ToUpper(input)
	for _, keyword := range dangerousKeywords {
		// 检查是否作为独立单词出现（前后是空格、开头或结尾）
		// 使用简单的边界检查
		idx := strings.Index(upperInput, keyword)
		for idx != -1 {
			// 检查前边界
			beforeOK := idx == 0 || !isAlphaNumeric(upperInput[idx-1])
			// 检查后边界
			afterIdx := idx + len(keyword)
			afterOK := afterIdx >= len(upperInput) || !isAlphaNumeric(upperInput[afterIdx])

			if beforeOK && afterOK {
				return true
			}

			// 继续查找下一个匹配
			if afterIdx < len(upperInput) {
				nextIdx := strings.Index(upperInput[afterIdx:], keyword)
				if nextIdx != -1 {
					idx = afterIdx + nextIdx
				} else {
					idx = -1
				}
			} else {
				idx = -1
			}
		}
	}

	return false
}

// isAlphaNumeric 检查字符是否是字母或数字或下划线
func isAlphaNumeric(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_'
}

// sanitizeOperator 清理操作符
func (qb *QueryBuilder) sanitizeOperator(operator string) string {
	if operator == "" {
		return ""
	}

	// 允许的操作符列表
	validOperators := []string{
		"=", "!=", "<>", "<", ">", "<=", ">=",
		"LIKE", "NOT LIKE", "ILIKE", "NOT ILIKE",
		"IN", "NOT IN", "IS", "IS NOT",
		"BETWEEN", "NOT BETWEEN",
		"REGEXP", "NOT REGEXP",
		"RLIKE", "NOT RLIKE",
	}

	upperOperator := strings.ToUpper(strings.TrimSpace(operator))
	for _, validOp := range validOperators {
		if upperOperator == validOp {
			return validOp
		}
	}

	// 如果不是有效操作符，返回安全的默认值
	return "="
}

// sanitizeDirection 清理排序方向
func (qb *QueryBuilder) sanitizeDirection(direction string) string {
	upperDirection := strings.ToUpper(strings.TrimSpace(direction))
	switch upperDirection {
	case "ASC", "DESC":
		return upperDirection
	default:
		return "ASC" // 默认升序
	}
}

// sanitizeJoinType 清理JOIN类型
func (qb *QueryBuilder) sanitizeJoinType(joinType string) string {
	upperJoinType := strings.ToUpper(strings.TrimSpace(joinType))
	validJoinTypes := []string{"INNER", "LEFT", "RIGHT", "FULL", "CROSS"}

	for _, validType := range validJoinTypes {
		if upperJoinType == validType {
			return validType
		}
	}

	return "INNER" // 默认INNER JOIN
}

// sanitizeJoinCondition 清理JOIN条件
func (qb *QueryBuilder) sanitizeJoinCondition(condition string) string {
	if condition == "" {
		return ""
	}

	// 简单的JOIN条件验证：确保包含 = 操作符且没有危险字符
	if qb.containsDangerousChars(condition) {
		return ""
	}

	// 检查是否是简单的表.列 = 表.列 格式
	re := regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\.[a-zA-Z_][a-zA-Z0-9_]*\s*=\s*[a-zA-Z_][a-zA-Z0-9_]*\.[a-zA-Z_][a-zA-Z0-9_]*$`)
	if re.MatchString(condition) {
		return condition
	}

	return "" // 如果不符合格式，返回空字符串
}

// escapeValue 转义值以防SQL注入
func (qb *QueryBuilder) escapeValue(value interface{}) string {
	if value == nil {
		return "NULL"
	}

	str := fmt.Sprintf("%v", value)
	// 转义单引号
	str = strings.ReplaceAll(str, "'", "''")
	// 移除危险字符
	if qb.containsDangerousChars(str) {
		// 如果包含危险字符，使用安全的默认值
		return "SAFE_VALUE"
	}
	return str
}
