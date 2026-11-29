package db

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"sync"

	_ "github.com/denisenkom/go-mssqldb" // SQL Server 驱动
)

// SQLServerConnection SQL Server数据库连接
type SQLServerConnection struct {
	*BaseConnection
	mu sync.RWMutex
}

// NewSQLServerConnection 创建SQL Server连接
func NewSQLServerConnection(config *Config, log LoggerInterface) (Connection, error) {
	if config == nil {
		return nil, NewError(ErrCodeConfigurationError, "config cannot be nil")
	}

	conn := &SQLServerConnection{
		BaseConnection: NewBaseConnection(config),
	}
	conn.SetLogger(log)

	return conn, nil
}

// Connect 连接到SQL Server数据库
func (c *SQLServerConnection) Connect() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.IsConnected() {
		return nil
	}

	config := c.GetConfig()
	dsn := c.buildDSN(config)

	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		return NewConnectionError(err, "sqlserver", config.Host, config.Database)
	}

	// 配置连接池
	c.SetDB(db)
	c.ConfigurePool()

	// 测试连接
	if err := db.Ping(); err != nil {
		db.Close()
		c.SetDB(nil)
		return NewConnectionError(err, "sqlserver", config.Host, config.Database)
	}

	// 设置SQL Server构建器
	c.SetBuilder(NewSQLServerBuilder())

	if c.GetLogger() != nil {
		c.GetLogger().Info("SQL Server连接建立成功",
			"host", config.Host,
			"port", config.Port,
			"database", config.Database)
	}

	return nil
}

// buildDSN 构建SQL Server DSN
// go-mssqldb格式: server=host;port=1433;user id=sa;password=xxx;database=db
func (c *SQLServerConnection) buildDSN(config *Config) string {
	var dsn strings.Builder

	dsn.WriteString("server=")
	dsn.WriteString(config.Host)

	if config.Port > 0 {
		dsn.WriteString(";port=")
		dsn.WriteString(strconv.Itoa(config.Port))
	}

	dsn.WriteString(";user id=")
	dsn.WriteString(config.Username)

	dsn.WriteString(";password=")
	dsn.WriteString(config.Password)

	if config.Database != "" {
		dsn.WriteString(";database=")
		dsn.WriteString(config.Database)
	}

	// 附加选项
	for k, v := range config.Options {
		dsn.WriteString(";")
		dsn.WriteString(k)
		dsn.WriteString("=")
		dsn.WriteString(v)
	}

	return dsn.String()
}

// Close 关闭连接
func (c *SQLServerConnection) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	log := c.GetLogger()
	err := c.BaseConnection.Close()

	if log != nil {
		if err != nil {
			log.Error("关闭SQL Server连接失败", "error", err)
		} else {
			log.Info("SQL Server连接已关闭")
		}
	}

	return err
}

// GetDriver 获取驱动名称
func (c *SQLServerConnection) GetDriver() string {
	return "sqlserver"
}

// Begin 开始事务
func (c *SQLServerConnection) Begin() (TxInterface, error) {
	return c.BeginTx(context.Background(), nil)
}

// BeginTx 开始事务（带选项）
func (c *SQLServerConnection) BeginTx(ctx context.Context, opts *sql.TxOptions) (TxInterface, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	db := c.GetDB()
	if db == nil {
		return nil, NewError(ErrCodeConnectionClosed, "connection not established")
	}

	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, NewTransactionError(err, "begin")
	}

	if c.GetLogger() != nil {
		c.GetLogger().Debug("SQL Server事务已开始")
	}

	return NewSQLServerTransaction(tx, c.GetLogger(), c.GetConfig()), nil
}

// RunTransaction 执行事务
func (c *SQLServerConnection) RunTransaction(fn func(tx TxInterface) error) error {
	return c.BaseConnection.RunTransaction(fn, c.Begin)
}

// GetTableFields 获取表字段信息
func (c *SQLServerConnection) GetTableFields(table string) ([]ConnFieldInfo, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	db := c.GetDB()
	if db == nil {
		return nil, NewError(ErrCodeConnectionClosed, "connection not established")
	}

	query := `SELECT COLUMN_NAME, DATA_TYPE, IS_NULLABLE, COLUMN_DEFAULT
		FROM INFORMATION_SCHEMA.COLUMNS
		WHERE TABLE_NAME = @p1
		ORDER BY ORDINAL_POSITION`

	rows, err := db.Query(query, table)
	if err != nil {
		return nil, NewQueryError(err, query, []interface{}{table})
	}
	defer rows.Close()

	var fields []ConnFieldInfo
	for rows.Next() {
		var (
			name       string
			dataType   string
			isNullable string
			defaultVal sql.NullString
		)

		if err := rows.Scan(&name, &dataType, &isNullable, &defaultVal); err != nil {
			return nil, WrapError(err, ErrCodeQueryFailed, "failed to scan column info")
		}

		field := ConnFieldInfo{
			Name:     name,
			Type:     dataType,
			Nullable: strings.EqualFold(isNullable, "YES"),
		}

		if defaultVal.Valid {
			field.Default = defaultVal.String
		}

		fields = append(fields, field)
	}

	// 补充主键信息
	pkQuery := `SELECT KCU.COLUMN_NAME
		FROM INFORMATION_SCHEMA.TABLE_CONSTRAINTS TC
		JOIN INFORMATION_SCHEMA.KEY_COLUMN_USAGE KCU
			ON TC.CONSTRAINT_NAME = KCU.CONSTRAINT_NAME
		WHERE TC.CONSTRAINT_TYPE = 'PRIMARY KEY' AND TC.TABLE_NAME = @p1`

	pkRows, err := db.Query(pkQuery, table)
	if err == nil {
		defer pkRows.Close()
		pkSet := make(map[string]bool)
		for pkRows.Next() {
			var col string
			if err := pkRows.Scan(&col); err == nil {
				pkSet[col] = true
			}
		}
		for i := range fields {
			if pkSet[fields[i].Name] {
				fields[i].PrimaryKey = true
			}
		}
	}

	return fields, nil
}

// GetTables 获取所有表名
func (c *SQLServerConnection) GetTables() ([]string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	db := c.GetDB()
	if db == nil {
		return nil, NewError(ErrCodeConnectionClosed, "connection not established")
	}

	query := "SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_TYPE = 'BASE TABLE' ORDER BY TABLE_NAME"
	rows, err := db.Query(query)
	if err != nil {
		return nil, NewQueryError(err, query, nil)
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, WrapError(err, ErrCodeQueryFailed, "failed to scan table name")
		}
		tables = append(tables, table)
	}

	return tables, nil
}

// itoa helper removed - strconv.Itoa is used instead

// SQLServerTransaction SQL Server事务
type SQLServerTransaction struct {
	*BaseTransaction
}

// NewSQLServerTransaction 创建SQL Server事务
func NewSQLServerTransaction(tx *sql.Tx, log LoggerInterface, config *Config) *SQLServerTransaction {
	return &SQLServerTransaction{
		BaseTransaction: NewBaseTransaction(tx, log, config),
	}
}

// NewSQLServerBuilder 创建SQL Server构建器（使用完整实现）
func NewSQLServerBuilder() Builder {
	return NewSQLServerBuilderImpl()
}

// 确保编译期接口匹配
var (
	_ Connection  = (*SQLServerConnection)(nil)
	_ TxInterface = (*SQLServerTransaction)(nil)
)
