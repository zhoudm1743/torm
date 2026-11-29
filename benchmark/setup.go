// Package benchmark 提供 torm / GORM / xorm / 原生 database/sql 在
// 同一 schema、同一数据集、同一底层驱动（modernc.org/sqlite）下的
// 读写延迟与内存分配对比。所有基准共用 testdata/bench.db（不存在则自动构建）。
package benchmark

import (
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	dbPath   = "testdata/bench.db"
	numUsers = 100_000
	numPosts = 200_000
)

// DSN 四个连接池（raw/torm/gorm/xorm）共用同一参数，保证 DB 侧成本一致
const dsn = "file:" + dbPath +
	"?_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=5000&cache=shared"

var setupOnce sync.Once

// ensureDataset 保证基准数据集存在（100k users + 200k posts，确定性随机）
func ensureDataset(b *testing.B) {
	b.Helper()
	setupOnce.Do(func() {
		if _, err := os.Stat(dbPath); err == nil && os.Getenv("BENCH_REBUILD") == "" {
			return
		}
		b.Log("构建基准数据集（100k users / 200k posts）…")
		start := time.Now()
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			b.Fatal(err)
		}
		_ = os.Remove(dbPath)
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			b.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)

		ddl := []string{
			`CREATE TABLE users (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				username TEXT NOT NULL UNIQUE,
				email TEXT NOT NULL UNIQUE,
				age INTEGER NOT NULL DEFAULT 0,
				status TEXT NOT NULL DEFAULT 'active',
				created_at DATETIME NOT NULL,
				updated_at DATETIME NOT NULL
			)`,
			`CREATE INDEX idx_users_status ON users(status)`,
			`CREATE TABLE posts (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				title TEXT NOT NULL,
				content TEXT NOT NULL,
				author_id INTEGER NOT NULL,
				view_count INTEGER NOT NULL DEFAULT 0,
				created_at DATETIME NOT NULL
			)`,
			`CREATE INDEX idx_posts_author ON posts(author_id)`,
		}
		for _, q := range ddl {
			if _, err := db.Exec(q); err != nil {
				b.Fatal(err)
			}
		}

		rng := rand.New(rand.NewSource(42))
		base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

		tx, err := db.Begin()
		if err != nil {
			b.Fatal(err)
		}
		stmtU, err := tx.Prepare(
			"INSERT INTO users (username, email, age, status, created_at, updated_at) VALUES (?,?,?,?,?,?)")
		if err != nil {
			b.Fatal(err)
		}
		for i := 1; i <= numUsers; i++ {
			status := "active"
			if rng.Intn(10) == 0 {
				status = "inactive"
			}
			ts := base.Add(time.Duration(rng.Intn(63072000)) * time.Second) // 两年内
			if _, err := stmtU.Exec(
				fmt.Sprintf("user%06d", i),
				fmt.Sprintf("user%06d@example.com", i),
				18+rng.Intn(43),
				status,
				ts.Format("2006-01-02 15:04:05"),
				ts.Format("2006-01-02 15:04:05"),
			); err != nil {
				b.Fatal(err)
			}
		}
		stmtU.Close()

		stmtP, err := tx.Prepare(
			"INSERT INTO posts (title, content, author_id, view_count, created_at) VALUES (?,?,?,?,?)")
		if err != nil {
			b.Fatal(err)
		}
		for i := 1; i <= numPosts; i++ {
			ts := base.Add(time.Duration(rng.Intn(63072000)) * time.Second)
			if _, err := stmtP.Exec(
				fmt.Sprintf("benchmark post title %06d", i),
				"benchmark content body, deterministic seed 42.",
				1+rng.Intn(numUsers),
				rng.Intn(5000),
				ts.Format("2006-01-02 15:04:05"),
			); err != nil {
				b.Fatal(err)
			}
		}
		stmtP.Close()

		if err := tx.Commit(); err != nil {
			b.Fatal(err)
		}
		b.Logf("数据集构建完成，耗时 %s", time.Since(start).Round(time.Second))
	})
}

// openRaw 原生 database/sql 连接池（基线）
func openRaw(b *testing.B) *sql.DB {
	b.Helper()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		b.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	b.Cleanup(func() { db.Close() })
	return db
}

// User 各 ORM 共用的目标结构（字段与列一一对应）
type User struct {
	ID        int64     `json:"id"`
	Username  string    `json:"username"`
	Email     string    `json:"email"`
	Age       int       `json:"age"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PostWithAuthor JOIN 查询的目标结构
type PostWithAuthor struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Username string `json:"username"`
}

// 每个基准选定的目标行（确定性）
const (
	benchUserID    = 50000
	benchUserEmail = "user050000@example.com"
)
