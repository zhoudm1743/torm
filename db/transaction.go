package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

// DBTransaction 事务实现
type DBTransaction struct {
	tx             *sql.Tx
	ctx            context.Context
	savepointCount int
	mu             sync.Mutex
}

// NewTransaction 创建新事务
func NewTransaction(conn Connection) (*DBTransaction, error) {
	if conn == nil {
		return nil, fmt.Errorf("连接不能为空")
	}

	db := conn.GetDB()
	if db == nil {
		return nil, fmt.Errorf("数据库连接未初始化")
	}

	tx, err := db.Begin()
	if err != nil {
		return nil, fmt.Errorf("开始事务失败: %w", err)
	}

	return &DBTransaction{
		tx:  tx,
		ctx: context.Background(),
	}, nil
}

// Query 执行查询
func (t *DBTransaction) Query(query string, args ...interface{}) (*sql.Rows, error) {
	return t.QueryContext(context.Background(), query, args...)
}

// QueryContext 执行带上下文的查询
func (t *DBTransaction) QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	return t.tx.QueryContext(ctx, query, args...)
}

// QueryRow 执行查询单行
func (t *DBTransaction) QueryRow(query string, args ...interface{}) *sql.Row {
	return t.QueryRowContext(context.Background(), query, args...)
}

// QueryRowContext 执行带上下文的单行查询
func (t *DBTransaction) QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row {
	return t.tx.QueryRowContext(ctx, query, args...)
}

// Exec 执行语句
func (t *DBTransaction) Exec(query string, args ...interface{}) (sql.Result, error) {
	return t.ExecContext(context.Background(), query, args...)
}

// ExecContext 执行带上下文的语句
func (t *DBTransaction) ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	return t.tx.ExecContext(ctx, query, args...)
}

// Commit 提交事务
func (t *DBTransaction) Commit() error {
	return t.tx.Commit()
}

// Rollback 回滚事务
func (t *DBTransaction) Rollback() error {
	return t.tx.Rollback()
}

// Savepoint 创建保存点（嵌套事务）
func (t *DBTransaction) Savepoint(name string) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	_, err := t.tx.Exec(fmt.Sprintf("SAVEPOINT %s", name))
	if err != nil {
		return WrapErrorf(err, ErrCodeTransactionFailed, "failed to create savepoint: %s", name)
	}

	t.savepointCount++
	return nil
}

// RollbackTo 回滚到保存点
func (t *DBTransaction) RollbackTo(name string) error {
	_, err := t.tx.Exec(fmt.Sprintf("ROLLBACK TO SAVEPOINT %s", name))
	if err != nil {
		return WrapErrorf(err, ErrCodeTransactionRollbackFailed, "failed to rollback to savepoint: %s", name)
	}

	return nil
}

// ReleaseSavepoint 释放保存点
func (t *DBTransaction) ReleaseSavepoint(name string) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	_, err := t.tx.Exec(fmt.Sprintf("RELEASE SAVEPOINT %s", name))
	if err != nil {
		return WrapErrorf(err, ErrCodeTransactionFailed, "failed to release savepoint: %s", name)
	}

	if t.savepointCount > 0 {
		t.savepointCount--
	}

	return nil
}

// GetTx 获取底层事务
func (t *DBTransaction) GetTx() *sql.Tx {
	return t.tx
}

// Transaction 便捷的事务执行函数
func Transaction(fn func(tx TransactionInterface) error, connectionName ...string) error {
	connName := "default"
	if len(connectionName) > 0 {
		connName = connectionName[0]
	}

	conn, err := DefaultManager().Connection(connName)
	if err != nil {
		return fmt.Errorf("获取数据库连接失败: %w", err)
	}

	return conn.RunTransaction(fn)
}


// TransactionWithOptions 在指定隔离级别/只读选项下执行事务（TxOptions 透传）
func TransactionWithOptions(fn func(tx TransactionInterface) error, opts *sql.TxOptions, connectionName ...string) error {
	connName := "default"
	if len(connectionName) > 0 {
		connName = connectionName[0]
	}

	conn, err := DefaultManager().Connection(connName)
	if err != nil {
		return fmt.Errorf("获取数据库连接失败: %w", err)
	}

	tx, err := conn.BeginTx(context.Background(), opts)
	if err != nil {
		return err
	}

	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
			panic(r)
		}
	}()

	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return WrapErrorf(err, ErrCodeTransactionRollbackFailed, "rollback failed after error: %v", rbErr)
		}
		return err
	}

	return tx.Commit()
}

// BeginTransaction 开始事务
func BeginTransaction(connectionName ...string) (*DBTransaction, error) {
	connName := "default"
	if len(connectionName) > 0 {
		connName = connectionName[0]
	}

	conn, err := DefaultManager().Connection(connName)
	if err != nil {
		return nil, fmt.Errorf("获取数据库连接失败: %w", err)
	}

	return NewTransaction(conn)
}

// RunInTransaction 在事务中执行函数
func RunInTransaction(fn func(tx TxInterface) error, connectionName ...string) error {
	connName := "default"
	if len(connectionName) > 0 {
		connName = connectionName[0]
	}

	conn, err := DefaultManager().Connection(connName)
	if err != nil {
		return fmt.Errorf("获取数据库连接失败: %w", err)
	}

	return conn.RunTransaction(fn)
}
