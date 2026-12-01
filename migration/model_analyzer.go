package migration

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// FieldPermission 字段权限配置
type FieldPermission struct {
	Read            bool // 是否允许读取
	Create          bool // 是否允许创建时写入
	Update          bool // 是否允许更新时写入
	IgnoreAll       bool // 完全忽略该字段（读写和迁移）
	IgnoreMigrate   bool // 迁移时忽略该字段
	IgnoreReadWrite bool // 读写时忽略该字段
}

// DefaultFieldPermission 返回默认字段权限（允许读写）
func DefaultFieldPermission() FieldPermission {
	return FieldPermission{
		Read:   true,
		Create: true,
		Update: true,
	}
}

// ModelAnalyzer 模型分析器
type ModelAnalyzer struct{}

// NewModelAnalyzer 创建模型分析器
var (
	scannerType = reflect.TypeOf((*interface{ Scan(interface{}) error })(nil)).Elem()
	valuerType  = reflect.TypeOf((*interface{ Value() (interface{}, error) })(nil)).Elem()
)

func NewModelAnalyzer() *ModelAnalyzer {
	return &ModelAnalyzer{}
}

// AnalyzeModel 分析模型结构体，提取列信息
func (ma *ModelAnalyzer) AnalyzeModel(modelType reflect.Type) ([]ModelColumn, error) {
	var columns []ModelColumn

	for i := 0; i < modelType.NumField(); i++ {
		field := modelType.Field(i)

		// 跳过嵌入的BaseModel字段，但递归分析其字段
		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			// 递归分析嵌入的结构体
			embeddedColumns, err := ma.AnalyzeModel(field.Type)
			if err != nil {
				return nil, err
			}
			columns = append(columns, embeddedColumns...)
			continue
		}

		// 跳过没有数据库标签的字段
		if !ma.HasDBTag(field) {
			continue
		}

		column, err := ma.analyzeField(field)
		if err != nil {
			return nil, err
		}

		// column 可能为 nil（如果字段被标记为忽略）
		if column != nil {
			columns = append(columns, *column)
		}
	}

	return columns, nil
}

// AnalyzeModelForMigration 分析模型结构体用于迁移（排除迁移忽略的字段）
func (ma *ModelAnalyzer) AnalyzeModelForMigration(modelType reflect.Type) ([]ModelColumn, error) {
	columns, err := ma.AnalyzeModel(modelType)
	if err != nil {
		return nil, err
	}

	// 过滤掉迁移忽略的字段
	var migrationColumns []ModelColumn
	for _, col := range columns {
		if !col.IgnoreAll && !col.IgnoreMigration {
			migrationColumns = append(migrationColumns, col)
		}
	}

	return migrationColumns, nil
}

// GetFieldPermission 获取字段的权限配置
func (ma *ModelAnalyzer) GetFieldPermission(field reflect.StructField) FieldPermission {
	perm := DefaultFieldPermission()

	tormTag := field.Tag.Get("torm")
	if tormTag == "" {
		return perm
	}

	// 创建临时列来解析权限
	column := &ModelColumn{
		CanRead:   true,
		CanCreate: true,
		CanUpdate: true,
	}

	// 解析权限指令
	semiParts := strings.Split(tormTag, ";")
	for _, semiPart := range semiParts {
		semiPart = strings.TrimSpace(semiPart)
		if ma.isPermissionDirective(semiPart) {
			ma.parsePermissionDirective(semiPart, column)
		}

		// 也检查逗号分隔的部分
		parts := strings.Split(semiPart, ",")
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if ma.isPermissionDirective(part) {
				ma.parsePermissionDirective(part, column)
			}
		}
	}

	perm.Read = column.CanRead
	perm.Create = column.CanCreate
	perm.Update = column.CanUpdate
	perm.IgnoreAll = column.IgnoreAll
	perm.IgnoreMigrate = column.IgnoreMigration
	perm.IgnoreReadWrite = column.IgnoreReadWrite

	return perm
}

// HasDBTag 检查字段是否有数据库相关的标签
func (ma *ModelAnalyzer) HasDBTag(field reflect.StructField) bool {
	// 检查是否有torm标签或传统的数据库标签
	if field.Tag.Get("torm") != "" {
		return true
	}

	// json 标签（非 "-"）也视为列声明（与 GORM 一致：导出字段默认是列，json:"-" 排除）
	if j := field.Tag.Get("json"); j != "" && strings.Split(j, ",")[0] != "-" {
		return true
	}

	// 检查传统标签
	tags := []string{"db", "primaryKey", "autoIncrement", "size", "unique", "default", "comment"}
	for _, tag := range tags {
		if field.Tag.Get(tag) != "" {
			return true
		}
	}

	return false
}

// analyzeField 分析单个字段
func (ma *ModelAnalyzer) analyzeField(field reflect.StructField) (*ModelColumn, error) {
	column := &ModelColumn{
		Name: ma.GetColumnName(field),
		// 默认权限：允许读写
		CanRead:   true,
		CanCreate: true,
		CanUpdate: true,
	}

	// 分析Go类型并映射到数据库类型
	column.Type = ma.mapGoTypeToColumnType(field.Type)
	column.GoType = field.Type.String()

	// 解析标签
	if err := ma.parseFieldTags(field, column); err != nil {
		return nil, err
	}

	// 如果字段被标记为完全忽略或迁移忽略，返回nil
	if column.IgnoreAll || column.IgnoreMigration {
		return nil, nil
	}

	return column, nil
}

// GetColumnName 获取列名
func (ma *ModelAnalyzer) GetColumnName(field reflect.StructField) string {
	// 优先使用torm标签中的列名
	if tormTag := field.Tag.Get("torm"); tormTag != "" {
		if name := ma.ExtractColumnNameFromTorm(tormTag); name != "" {
			return name
		}
	}

	// 使用db标签
	if dbTag := field.Tag.Get("db"); dbTag != "" {
		return dbTag
	}

	// 使用字段名的蛇形命名
	return ma.toSnakeCase(field.Name)
}

// ExtractColumnNameFromTorm 从torm标签中提取列名
func (ma *ModelAnalyzer) ExtractColumnNameFromTorm(tormTag string) string {
	parts := strings.Split(tormTag, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "column:") {
			return strings.TrimPrefix(part, "column:")
		}
		if strings.HasPrefix(part, "db:") {
			return strings.TrimPrefix(part, "db:")
		}
	}
	return ""
}

// parseFieldTags 解析字段标签
func (ma *ModelAnalyzer) parseFieldTags(field reflect.StructField, column *ModelColumn) error {
	// 优先解析torm标签
	if tormTag := field.Tag.Get("torm"); tormTag != "" {
		return ma.parseTormTag(tormTag, column)
	}

	// 解析传统标签
	return ma.parseLegacyTags(field, column)
}

// parseTormTag 解析torm标签
func (ma *ModelAnalyzer) parseTormTag(tormTag string, column *ModelColumn) error {
	// 首先处理分号分隔的权限指令（如 "->;<-:create"）
	// 然后处理逗号分隔的其他属性

	// 分割分号分隔的部分（权限指令）
	semiParts := strings.Split(tormTag, ";")

	for _, semiPart := range semiParts {
		semiPart = strings.TrimSpace(semiPart)
		if semiPart == "" {
			continue
		}

		// 检查是否是权限指令
		if ma.isPermissionDirective(semiPart) {
			ma.parsePermissionDirective(semiPart, column)
			continue
		}

		// 处理逗号分隔的属性
		parts := strings.Split(semiPart, ",")
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}

			// 检查是否是权限指令
			if ma.isPermissionDirective(part) {
				ma.parsePermissionDirective(part, column)
				continue
			}

			if strings.Contains(part, ":") {
				// 键值对形式: key:value
				if err := ma.ParseTormKeyValue(part, column); err != nil {
					return err
				}
			} else {
				// 标志形式: primary_key, unique等
				ma.ParseTormFlag(part, column)
			}
		}
	}

	return nil
}

// isPermissionDirective 检查是否是权限指令
func (ma *ModelAnalyzer) isPermissionDirective(part string) bool {
	part = strings.TrimSpace(part)
	// 权限指令以 "<-", "->", 或 "-" 开头
	return strings.HasPrefix(part, "<-") ||
		strings.HasPrefix(part, "->") ||
		(strings.HasPrefix(part, "-") && !strings.HasPrefix(part, "-:"))
}

// parsePermissionDirective 解析权限指令
// 支持的格式:
// `torm:"<-:create"` - 允许读和创建
// `torm:"<-:update"` - 允许读和更新
// `torm:"<-"`        - 允许读和写（创建和更新）
// `torm:"<-:false"`  - 允许读，禁止写
// `torm:"->"`        - 只读（除非有自定义配置，否则禁止写）
// `torm:"->;<-:create"` - 允许读和创建
// `torm:"->:false;<-:create"` - 仅创建（禁止从db读）
// `torm:"-"`         - 通过struct读写会忽略该字段
// `torm:"-:all"`     - 通过struct读写、迁移会忽略该字段
// `torm:"-:migration"` - 通过struct迁移会忽略该字段
func (ma *ModelAnalyzer) parsePermissionDirective(directive string, column *ModelColumn) {
	directive = strings.TrimSpace(directive)

	// 处理 "-" 开头的忽略指令
	if strings.HasPrefix(directive, "-") && !strings.HasPrefix(directive, "->") && !strings.HasPrefix(directive, "<-") {
		if directive == "-" {
			// `torm:"-"` - 通过struct读写会忽略该字段
			column.IgnoreReadWrite = true
			column.CanRead = false
			column.CanCreate = false
			column.CanUpdate = false
		} else if strings.HasPrefix(directive, "-:") {
			value := strings.TrimPrefix(directive, "-:")
			switch strings.ToLower(value) {
			case "all":
				// `torm:"-:all"` - 通过struct读写、迁移会忽略该字段
				column.IgnoreAll = true
				column.IgnoreReadWrite = true
				column.IgnoreMigration = true
				column.CanRead = false
				column.CanCreate = false
				column.CanUpdate = false
			case "migration":
				// `torm:"-:migration"` - 通过struct迁移会忽略该字段
				column.IgnoreMigration = true
			}
		}
		return
	}

	// 处理 "->" 读取权限指令
	if strings.HasPrefix(directive, "->") {
		if directive == "->" {
			// `torm:"->"` - 只读
			column.CanRead = true
			// 注意：只读模式下，如果没有其他写入指令，则禁止写入
			// 但这里不直接设置 CanCreate/CanUpdate = false，
			// 因为可能后续有 "<-:create" 等指令
		} else if strings.HasPrefix(directive, "->:") {
			value := strings.TrimPrefix(directive, "->:")
			if strings.ToLower(value) == "false" {
				// `torm:"->:false"` - 禁止从db读
				column.CanRead = false
			}
		}
		return
	}

	// 处理 "<-" 写入权限指令
	if strings.HasPrefix(directive, "<-") {
		if directive == "<-" {
			// `torm:"<-"` - 允许读和写（创建和更新）
			column.CanRead = true
			column.CanCreate = true
			column.CanUpdate = true
		} else if strings.HasPrefix(directive, "<-:") {
			value := strings.TrimPrefix(directive, "<-:")
			switch strings.ToLower(value) {
			case "create":
				// `torm:"<-:create"` - 允许创建
				column.CanCreate = true
			case "update":
				// `torm:"<-:update"` - 允许更新
				column.CanUpdate = true
			case "false":
				// `torm:"<-:false"` - 禁止写
				column.CanCreate = false
				column.CanUpdate = false
			}
		}
		return
	}
}

// ParseTormKeyValue 解析torm标签的键值对
func (ma *ModelAnalyzer) ParseTormKeyValue(part string, column *ModelColumn) error {
	kv := strings.SplitN(part, ":", 2)
	if len(kv) != 2 {
		return nil
	}

	key := strings.ToLower(strings.TrimSpace(kv[0]))
	value := strings.TrimSpace(kv[1])

	switch key {
	case "type":
		ma.SetColumnType(value, column)
	case "size":
		if size, err := strconv.Atoi(value); err == nil {
			column.Length = size
		}
	case "precision":
		if precision, err := strconv.Atoi(value); err == nil {
			column.Precision = precision
		}
	case "scale":
		if scale, err := strconv.Atoi(value); err == nil {
			column.Scale = scale
		}
	case "default":
		defaultVal := ma.ParseDefaultValue(value)
		column.Default = defaultVal
	case "comment":
		column.Comment = value
	case "column", "db":
		// 自定义列名支持 - column 和 db 标签都可以指定字段名
		column.Name = value
	case "foreign_key", "fk":
		// 外键标记，值格式: "table.column" 或 "table(column)"
		column.ForeignKey = value
	case "references", "ref":
		// 引用标记，外键表.字段
		column.ForeignKey = value
	case "on_delete":
		// 删除时动作
		column.OnDelete = strings.ToLower(value)
	case "on_update":
		// 更新时动作
		column.OnUpdate = strings.ToLower(value)
	case "generated":
		// 生成列，值可以是 "virtual" 或 "stored"
		column.Generated = strings.ToLower(value)
	case "index", "idx":
		// index:btree/hash/rtree 为索引类型；
		// 其他值视为复合索引组名（多个字段同组名合并为复合索引）
		column.Index = true
		if value != "" {
			switch strings.ToLower(value) {
			case "btree", "hash", "rtree":
				column.IndexType = strings.ToLower(value)
			default:
				column.IndexGroup = value
			}
		}
	case "unique_index", "uniqueindex":
		// 复合唯一索引组名: unique_index:uk_user_email。
		// 只设置组名不设列级 Unique（列级 UNIQUE 会让每列各自唯一，复合约束失去意义）；
		// 无组名的裸 unique_index 退化为单列唯一
		if value != "" {
			column.UniqueGroup = value
		} else {
			column.Unique = true
		}
	case "length", "len":
		// 长度的别名支持
		if size, err := strconv.Atoi(value); err == nil {
			column.Length = size
		}
	case "width":
		// 宽度的别名支持(与长度相同)
		if size, err := strconv.Atoi(value); err == nil {
			column.Length = size
		}
	case "prec":
		// 精度的别名支持
		if precision, err := strconv.Atoi(value); err == nil {
			column.Precision = precision
		}
	case "digits":
		// 小数位的别名支持
		if scale, err := strconv.Atoi(value); err == nil {
			column.Scale = scale
		}
	case "charset":
		// 字符集支持 (仅MySQL相关，可以存储在扩展属性中)
		// 这里先忽略，因为ModelColumn结构体没有字符集字段
	case "collation", "collate":
		// 排序规则支持 (仅MySQL相关)
		// 这里先忽略，因为ModelColumn结构体没有排序规则字段
	case "engine":
		// 存储引擎 (仅MySQL相关)
		// 这里先忽略，因为这是表级别的属性
	case "auto_update":
		// ON UPDATE 子句
		if strings.ToLower(value) == "current_timestamp" {
			// 这是 auto_update_time 的另一种写法
			column.NotNull = true
			if column.Default == nil {
				defaultVal := "CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP"
				column.Default = defaultVal
			}
		}
	case "auto_create", "on_create":
		// 创建时自动设置
		if strings.ToLower(value) == "current_timestamp" {
			column.NotNull = true
			if column.Default == nil {
				defaultVal := "CURRENT_TIMESTAMP"
				column.Default = defaultVal
			}
		}
	}

	return nil
}

// ParseTormFlag 解析torm标签的标志
func (ma *ModelAnalyzer) ParseTormFlag(flag string, column *ModelColumn) {
	flag = strings.ToLower(flag)

	// 拆分 key:value（value 可能为索引类型、复合索引组名、默认值等）
	key := flag
	value := ""
	if idx := strings.Index(flag, ":"); idx >= 0 {
		key = flag[:idx]
		value = flag[idx+1:]
	}

	switch key {
	case "primary_key", "pk", "primary", "primarykey":
		column.PrimaryKey = true
	case "auto_increment", "autoincrement", "auto_inc", "autoinc":
		column.AutoIncrement = true
	case "unique", "uniq":
		column.Unique = true
	case "not_null", "not null", "notnull", "not_nil", "notnil":
		column.NotNull = true
	case "nullable", "null":
		column.NotNull = false
	case "auto_create_time", "create_time", "created_at", "auto_created_at",
		"autocreate_time", "autocreatetime", "auto_create", "autocreate":
		// 自动创建时间字段 - 支持多种标记格式
		column.NotNull = true
		if column.Default == nil {
			defaultVal := "CURRENT_TIMESTAMP"
			column.Default = defaultVal
		}
		// 标记为自动创建时间字段
		column.AutoCreateTime = true
	case "auto_update_time", "update_time", "updated_at", "auto_updated_at",
		"autoupdate_time", "autoupdatetime", "auto_update", "autoupdate":
		// 自动更新时间字段 - 支持多种标记格式
		column.NotNull = true
		if column.Default == nil {
			defaultVal := "CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP"
			column.Default = defaultVal
		}
		// 标记为自动更新时间字段
		column.AutoUpdateTime = true
	case "timestamp", "current_timestamp":
		// 时间戳字段
		column.NotNull = true
		if column.Default == nil {
			defaultVal := "CURRENT_TIMESTAMP"
			column.Default = defaultVal
		}
	case "unsigned":
		// 无符号数字类型 (主要用于MySQL)
		column.Unsigned = true
	case "zerofill":
		// 零填充 (主要用于MySQL)
		column.Zerofill = true
	case "binary":
		// 二进制存储
		column.Binary = true
	case "index", "idx":
		// 普通索引标记；带值时 index:组名 作为复合索引组名（index:btree 等仍为索引类型）
		column.Index = true
		switch value {
		case "btree", "hash", "rtree":
			column.IndexType = value
		case "":
		default:
			column.IndexGroup = value
		}
	case "unique_index", "uniqueindex":
		// 复合唯一索引组名: unique_index:uk_user_email。
		// 只设置组名不设列级 Unique（列级 UNIQUE 会让每列各自唯一，复合约束就失去意义）；
		// 无组名的裸 unique_index 退化为单列唯一
		if value != "" {
			column.UniqueGroup = value
		} else {
			column.Unique = true
		}
	case "fulltext", "fulltext_index":
		// 全文索引标记
		column.FulltextIndex = true
	case "spatial", "spatial_index":
		// 空间索引标记
		column.SpatialIndex = true
	case "btree":
		// B-tree索引类型
		column.IndexType = "btree"
		column.Index = true
	case "hash":
		// Hash索引类型
		column.IndexType = "hash"
		column.Index = true
	case "rtree":
		// R-tree索引类型
		column.IndexType = "rtree"
		column.Index = true
	case "foreign_key", "fk":
		// 外键标记（无值版本，需要配合references使用）
		// 具体的外键值在ParseTormKeyValue中处理
	case "references", "ref":
		// 引用标记（无值版本）
		// 具体的引用值在ParseTormKeyValue中处理
	case "on_delete_cascade", "cascade_delete":
		// 级联删除
		column.OnDelete = "cascade"
	case "on_update_cascade", "cascade_update":
		// 级联更新
		column.OnUpdate = "cascade"
	case "on_delete_restrict", "restrict_delete":
		// 限制删除
		column.OnDelete = "restrict"
	case "on_update_restrict", "restrict_update":
		// 限制更新
		column.OnUpdate = "restrict"
	case "on_delete_set_null", "set_null_delete":
		// 删除时设为NULL
		column.OnDelete = "set null"
	case "on_update_set_null", "set_null_update":
		// 更新时设为NULL
		column.OnUpdate = "set null"
	case "on_delete_set_default", "set_default_delete":
		// 删除时设为默认值
		column.OnDelete = "set default"
	case "on_update_set_default", "set_default_update":
		// 更新时设为默认值
		column.OnUpdate = "set default"
	case "generated":
		// 生成列（无值版本，默认虚拟列）
		column.Generated = "virtual"
	case "virtual":
		// 虚拟生成列
		column.Generated = "virtual"
	case "stored":
		// 存储生成列
		column.Generated = "stored"
	case "json", "is_json":
		// JSON字段标记
		if column.Type == "" {
			column.Type = ColumnTypeJSON
		}
	case "encrypted", "encrypt":
		// 加密字段标记
		column.Encrypted = true
	case "hidden", "invisible":
		// 隐藏字段标记
		column.Hidden = true
	case "readonly", "immutable":
		// 只读字段标记
		column.Readonly = true
	}
}

// SetColumnType 设置列类型
func (ma *ModelAnalyzer) SetColumnType(typeStr string, column *ModelColumn) {
	typeStr = strings.ToLower(typeStr)

	switch typeStr {
	// 字符串类型
	case "varchar", "string":
		column.Type = ColumnTypeVarchar
	case "char", "character":
		column.Type = ColumnTypeChar
	case "text", "longtext", "mediumtext":
		column.Type = ColumnTypeText
	case "tinytext":
		column.Type = ColumnTypeText

	// 整数类型
	case "int", "integer", "int32":
		column.Type = ColumnTypeInt
	case "tinyint", "int8", "byte":
		column.Type = ColumnTypeTinyInt
	case "smallint", "int16", "short":
		column.Type = ColumnTypeSmallInt
	case "bigint", "int64", "long":
		column.Type = ColumnTypeBigInt
	case "mediumint":
		column.Type = ColumnTypeInt

	// 浮点类型
	case "float", "float32", "real":
		column.Type = ColumnTypeFloat
	case "double", "float64", "double_precision":
		column.Type = ColumnTypeDouble
	case "decimal", "numeric", "money":
		column.Type = ColumnTypeDecimal
		if column.Precision == 0 {
			column.Precision = 10 // 默认精度
		}
		if column.Scale == 0 {
			column.Scale = 2 // 默认小数位
		}

	// 布尔类型
	case "boolean", "bool", "bit":
		column.Type = ColumnTypeBoolean

	// 日期时间类型
	case "date":
		column.Type = ColumnTypeDate
	case "datetime", "datetime2":
		column.Type = ColumnTypeDateTime
	case "timestamp", "timestamptz":
		column.Type = ColumnTypeTimestamp
	case "time", "timetz":
		column.Type = ColumnTypeTime
	case "year":
		column.Type = ColumnTypeInt // 年份作为整数处理

	// 二进制类型
	case "blob", "binary", "varbinary":
		column.Type = ColumnTypeBlob
	case "tinyblob":
		column.Type = ColumnTypeBlob
	case "mediumblob":
		column.Type = ColumnTypeBlob
	case "longblob":
		column.Type = ColumnTypeBlob

	// JSON类型
	case "json", "jsonb":
		column.Type = ColumnTypeJSON

	// UUID类型 (作为VARCHAR处理)
	case "uuid", "guid":
		column.Type = ColumnTypeVarchar
		if column.Length == 0 {
			column.Length = 36 // UUID标准长度
		}

	// 枚举类型 (作为VARCHAR处理)
	case "enum", "set":
		column.Type = ColumnTypeVarchar
		if column.Length == 0 {
			column.Length = 255
		}

	// 几何类型 (作为TEXT处理)
	case "geometry", "point", "linestring", "polygon":
		column.Type = ColumnTypeText

	// 其他类型
	case "xml":
		column.Type = ColumnTypeText
	case "inet", "cidr", "macaddr":
		column.Type = ColumnTypeVarchar
	case "array":
		column.Type = ColumnTypeJSON // 数组作为JSON处理

	default:
		// 如果没有明确指定类型，保持从Go类型推断的类型
	}
}

// ParseDefaultValue 解析默认值
func (ma *ModelAnalyzer) ParseDefaultValue(value string) string {
	value = strings.TrimSpace(value)
	lowerValue := strings.ToLower(value)

	switch lowerValue {
	case "null":
		return "NULL"
	case "current_timestamp", "now()":
		return "CURRENT_TIMESTAMP"
	case "true":
		return "1"
	case "false":
		return "0"
	default:
		// 如果是数字，直接返回
		if _, err := strconv.ParseFloat(value, 64); err == nil {
			return value
		}
		// 其他情况添加引号
		return fmt.Sprintf("'%s'", strings.ReplaceAll(value, "'", "''"))
	}
}

// parseLegacyTags 解析传统标签
func (ma *ModelAnalyzer) parseLegacyTags(field reflect.StructField, column *ModelColumn) error {
	// 主键
	if field.Tag.Get("primaryKey") == "true" || field.Tag.Get("pk") != "" {
		column.PrimaryKey = true
	}

	// 自增
	if field.Tag.Get("autoIncrement") == "true" {
		column.AutoIncrement = true
	}

	// 大小
	if sizeStr := field.Tag.Get("size"); sizeStr != "" {
		if size, err := strconv.Atoi(sizeStr); err == nil {
			column.Length = size
		}
	}

	// 唯一
	if field.Tag.Get("unique") == "true" {
		column.Unique = true
	}

	// 默认值
	if defaultVal := field.Tag.Get("default"); defaultVal != "" {
		parsedDefault := ma.ParseDefaultValue(defaultVal)
		column.Default = parsedDefault
	}

	// 注释
	if comment := field.Tag.Get("comment"); comment != "" {
		column.Comment = comment
	}

	// NOT NULL
	if field.Tag.Get("not_null") == "true" {
		column.NotNull = true
	}

	if field.Tag.Get("nullable") == "true" {
		column.NotNull = false
	}

	// 自动创建时间 - 支持多种标记格式
	if field.Tag.Get("autoCreateTime") != "" || field.Tag.Get("AutoCreateTime") != "" ||
		field.Tag.Get("auto_create_time") != "" {
		column.NotNull = true
		if column.Default == nil {
			defaultVal := "CURRENT_TIMESTAMP"
			column.Default = defaultVal
		}
		column.AutoCreateTime = true
	}

	// 自动更新时间 - 支持多种标记格式
	if field.Tag.Get("autoUpdateTime") != "" || field.Tag.Get("AutoUpdateTime") != "" ||
		field.Tag.Get("auto_update_time") != "" {
		column.NotNull = true
		if column.Default == nil {
			defaultVal := "CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP"
			column.Default = defaultVal
		}
		column.AutoUpdateTime = true
	}

	return nil
}

// mapGoTypeToColumnType 将Go类型映射到数据库列类型
func (ma *ModelAnalyzer) mapGoTypeToColumnType(goType reflect.Type) ColumnType {
	// 处理指针类型
	if goType.Kind() == reflect.Ptr {
		goType = goType.Elem()
	}

	switch goType.Kind() {
	case reflect.String:
		return ColumnTypeVarchar
	case reflect.Int, reflect.Int32:
		return ColumnTypeInt
	case reflect.Int8:
		return ColumnTypeTinyInt
	case reflect.Int16:
		return ColumnTypeSmallInt
	case reflect.Int64:
		return ColumnTypeBigInt
	case reflect.Uint, reflect.Uint32:
		return ColumnTypeInt
	case reflect.Uint8:
		return ColumnTypeTinyInt
	case reflect.Uint16:
		return ColumnTypeSmallInt
	case reflect.Uint64:
		return ColumnTypeBigInt
	case reflect.Float32:
		return ColumnTypeFloat
	case reflect.Float64:
		return ColumnTypeDouble
	case reflect.Bool:
		return ColumnTypeBoolean
	case reflect.Slice:
		if goType.Elem().Kind() == reflect.Uint8 {
			// []byte
			return ColumnTypeBlob
		}
		// []string, []int等 - 存储为JSON
		return ColumnTypeJSON
	case reflect.Map:
		// map[string]interface{}等 - 存储为JSON
		return ColumnTypeJSON
	case reflect.Struct:
		// 检查是否是time.Time
		if goType.PkgPath() == "time" && goType.Name() == "Time" {
			return ColumnTypeDateTime
		}
		// 实现 sql.Scanner/driver.Valuer 的结构体（如 model.DeletedAt、自定义时间类型）
		// 按其 Value() 返回的基础类型映射，而非一律 JSON
		if reflect.PtrTo(goType).Implements(scannerType) || goType.Implements(valuerType) {
			return ColumnTypeDateTime
		}
		// 其他结构体存储为JSON
		return ColumnTypeJSON
	default:
		return ColumnTypeVarchar
	}
}

// toSnakeCase 将驼峰命名转换为蛇形命名
// 特别处理常见缩写，如 ID -> id, URL -> url, JSON -> json 等
func (ma *ModelAnalyzer) toSnakeCase(str string) string {
	// 常见的缩写词映射
	commonAcronyms := map[string]string{
		"ID":    "id",
		"URL":   "url",
		"JSON":  "json",
		"XML":   "xml",
		"API":   "api",
		"HTTP":  "http",
		"HTTPS": "https",
		"SQL":   "sql",
		"UUID":  "uuid",
		"JWT":   "jwt",
		"HTML":  "html",
		"CSS":   "css",
		"JS":    "js",
		"DB":    "db",
		"IP":    "ip",
		"TCP":   "tcp",
		"UDP":   "udp",
		"FTP":   "ftp",
		"SSH":   "ssh",
		"SSL":   "ssl",
		"TLS":   "tls",
		"DNS":   "dns",
		"CPU":   "cpu",
		"GPU":   "gpu",
		"RAM":   "ram",
		"SSD":   "ssd",
		"HDD":   "hdd",
		"UI":    "ui",
		"UX":    "ux",
		"AI":    "ai",
		"ML":    "ml",
		"VIP":   "vip",
		"CEO":   "ceo",
		"CTO":   "cto",
		"CFO":   "cfo",
		"HR":    "hr",
		"QR":    "qr",
		"PDF":   "pdf",
		"CSV":   "csv",
		"PNG":   "png",
		"JPG":   "jpg",
		"JPEG":  "jpeg",
		"GIF":   "gif",
		"SVG":   "svg",
		"MP3":   "mp3",
		"MP4":   "mp4",
		"ZIP":   "zip",
		"RAR":   "rar",
		"MD5":   "md5",
		"SHA":   "sha",
		"CRC":   "crc",
		"RFC":   "rfc",
		"ISO":   "iso",
		"UTC":   "utc",
		"GMT":   "gmt",
		"OS":    "os",
		"PC":    "pc",
		"TV":    "tv",
		"DVD":   "dvd",
		"CD":    "cd",
		"USB":   "usb",
		"WIFI":  "wifi",
		"GPS":   "gps",
		"SMS":   "sms",
		"MMS":   "mms",
		"FAQ":   "faq",
		"SEO":   "seo",
		"CMS":   "cms",
		"ERP":   "erp",
		"CRM":   "crm",
		"B2B":   "b2b",
		"B2C":   "b2c",
		"P2P":   "p2p",
		"IoT":   "iot",
		"AR":    "ar",
		"VR":    "vr",
		"3D":    "3d",
		"2D":    "2d",
	}

	// 如果整个字符串就是一个缩写，直接返回小写
	if mapped, exists := commonAcronyms[str]; exists {
		return mapped
	}

	var result strings.Builder
	runes := []rune(str)

	for i, r := range runes {
		// 检查是否在大写字母序列中
		if 'A' <= r && r <= 'Z' {
			// 如果不是第一个字符，且前一个字符不是大写，或者下一个字符是小写，则添加下划线
			if i > 0 {
				prevIsUpper := i > 0 && 'A' <= runes[i-1] && runes[i-1] <= 'Z'
				nextIsLower := i+1 < len(runes) && 'a' <= runes[i+1] && runes[i+1] <= 'z'

				// 在以下情况下添加下划线：
				// 1. 前一个字符不是大写（如 userName -> user_name）
				// 2. 前一个字符是大写但下一个字符是小写（如 URLPath -> url_path）
				if !prevIsUpper || nextIsLower {
					result.WriteRune('_')
				}
			}
		}
		result.WriteRune(r)
	}

	return strings.ToLower(result.String())
}
