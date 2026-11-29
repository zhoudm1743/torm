package db

import (
	"fmt"
	"testing"
	"time"
)

func setupBatchTestDB(t *testing.T, connName string) {
	t.Helper()
	err := AddConnection(connName, &Config{
		Driver:   "sqlite",
		Database: ":memory:",
	})
	if err != nil {
		t.Fatalf("AddConnection 失败: %v", err)
	}
	if _, err := RawExecOn(connName,
		"CREATE TABLE batch_users (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT UNIQUE, email TEXT UNIQUE, age INTEGER, created_at DATETIME)"); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	t.Cleanup(func() { RawExecOn(connName, "DROP TABLE IF EXISTS batch_users") })
}

func TestInsertBatch(t *testing.T) {
	connName := "batch_insert_test"
	setupBatchTestDB(t, connName)

	rows := []map[string]interface{}{
		{"username": "u1", "email": "u1@example.com", "age": 20, "created_at": "2026-01-01 00:00:00"},
		{"username": "u2", "email": "u2@example.com", "age": 21, "created_at": "2026-01-02 00:00:00"},
		{"username": "u3", "email": "u3@example.com", "age": 22, "created_at": "2026-01-03 00:00:00"},
	}

	affected, err := Table("batch_users", connName).InsertBatch(rows)
	if err != nil {
		t.Fatalf("InsertBatch 失败: %v", err)
	}
	if affected != 3 {
		t.Errorf("期望影响 3 行，实际 %d", affected)
	}

	count, err := Table("batch_users", connName).Count()
	if err != nil {
		t.Fatalf("Count 失败: %v", err)
	}
	if count != 3 {
		t.Errorf("期望 3 行，实际 %d", count)
	}

	row, err := Table("batch_users", connName).Where("username", "=", "u2").First()
	if err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if fmt.Sprintf("%v", row["email"]) != "u2@example.com" {
		t.Errorf("回读 email 不符: %v", row["email"])
	}
}

func TestInsertBatchValidation(t *testing.T) {
	connName := "batch_insert_validate_test"
	setupBatchTestDB(t, connName)

	// 现有 API 语义：空批次返回 (0, nil)
	affected, err := Table("batch_users", connName).InsertBatch(nil)
	if err != nil || affected != 0 {
		t.Errorf("空批次期望 (0, nil)，实际 (%d, %v)", affected, err)
	}
	// 现有 API 语义：键集合不一致时缺失列补 NULL
	affected, err = Table("batch_users", connName).InsertBatch([]map[string]interface{}{
		{"username": "u1", "email": "u1@example.com", "age": 20, "created_at": "2026-01-01 00:00:00"},
		{"username": "u2", "email": "u2@example.com"},
	})
	if err != nil {
		t.Fatalf("混合键批量插入失败: %v", err)
	}
	if affected != 2 {
		t.Errorf("期望 2 行，实际 %d", affected)
	}
}

type scanIntoUser struct {
	ID        int64     `json:"id"`
	Username  string    `json:"username"`
	Email     string    `json:"email"`
	Age       int       `json:"age"`
	CreatedAt time.Time `json:"created_at"`
}

func TestGetInto(t *testing.T) {
	connName := "get_into_test"
	setupBatchTestDB(t, connName)

	Table("batch_users", connName).InsertBatch([]map[string]interface{}{
		{"username": "u1", "email": "u1@example.com", "age": 20, "created_at": "2026-01-01 10:00:00"},
		{"username": "u2", "email": "u2@example.com", "age": 21, "created_at": "2026-01-02 10:00:00"},
	})

	var users []scanIntoUser
	if err := Table("batch_users", connName).OrderBy("id", "asc").GetInto(&users); err != nil {
		t.Fatalf("GetInto 失败: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("期望 2 行，实际 %d", len(users))
	}
	if users[0].Username != "u1" || users[0].Age != 20 {
		t.Errorf("首行不符: %+v", users[0])
	}
	if users[1].Email != "u2@example.com" {
		t.Errorf("次行 email 不符: %s", users[1].Email)
	}
	if users[0].CreatedAt.IsZero() {
		t.Error("CreatedAt 未解析（字符串时间应转换）")
	}

	// 指针切片
	var ptrUsers []*scanIntoUser
	if err := Table("batch_users", connName).OrderBy("id", "asc").GetInto(&ptrUsers); err != nil {
		t.Fatalf("GetInto(*[]*T) 失败: %v", err)
	}
	if len(ptrUsers) != 2 || ptrUsers[1].Username != "u2" {
		t.Errorf("指针切片结果不符: %+v", ptrUsers)
	}
}

func TestFirstInto(t *testing.T) {
	connName := "first_into_test"
	setupBatchTestDB(t, connName)

	Table("batch_users", connName).InsertBatch([]map[string]interface{}{
		{"username": "u1", "email": "u1@example.com", "age": 20, "created_at": "2026-01-01 10:00:00"},
	})

	var u scanIntoUser
	if err := Table("batch_users", connName).Where("username", "=", "u1").FirstInto(&u); err != nil {
		t.Fatalf("FirstInto 失败: %v", err)
	}
	if u.Username != "u1" || u.Age != 20 {
		t.Errorf("结果不符: %+v", u)
	}

	var missing scanIntoUser
	err := Table("batch_users", connName).Where("username", "=", "nobody").FirstInto(&missing)
	if err != ErrRecordNotFound {
		t.Errorf("期望 ErrRecordNotFound，实际 %v", err)
	}
}

// TestInsertBatchInTransaction 回归：事务内（池耗尽）调用 InsertBatch 不得死锁。
// 此前 getDriverName 经 manager Ping 健康检查获取驱动名，池被事务占满时永久阻塞。
func TestInsertBatchInTransaction(t *testing.T) {
	connName := "batch_tx_deadlock_test"
	// 池上限 1，制造"事务占满连接"的场景
	if err := AddConnection(connName, &Config{
		Driver:       "sqlite",
		Database:     ":memory:",
		MaxOpenConns: 1,
		MaxIdleConns: 1,
	}); err != nil {
		t.Fatalf("AddConnection 失败: %v", err)
	}
	if _, err := RawExecOn(connName,
		"CREATE TABLE batch_users (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT UNIQUE, email TEXT UNIQUE, age INTEGER, created_at DATETIME)"); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	t.Cleanup(func() { RawExecOn(connName, "DROP TABLE IF EXISTS batch_users") })

	done := make(chan error, 1)
	go func() {
		done <- Transaction(func(tx TxInterface) error {
			_, err := Table("batch_users", connName).InTransaction(tx).InsertBatch([]map[string]interface{}{
				{"username": "tx1", "email": "tx1@example.com", "age": 1, "created_at": "2026-01-01 00:00:00"},
			})
			return err
		}, connName)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("事务内 InsertBatch 失败: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("事务内 InsertBatch 死锁（5s 超时）")
	}

	count, err := Table("batch_users", connName).Count()
	if err != nil {
		t.Fatalf("Count 失败: %v", err)
	}
	if count != 1 {
		t.Errorf("期望 1 行，实际 %d", count)
	}
}
