// Package benchmark 提供 torm / GORM / xorm / 原生 database/sql 在
// 同一 schema、同一数据集、同一底层驱动下的读写延迟与内存分配对比。
//
// 通过 BENCH_DB 选择数据库：sqlite（默认，文件库）/ mysql / postgres。
// MySQL 与 PostgreSQL 的 DDL 方言在 ensureDataset 中适配，
// 数据集内容与 SQLite 完全一致（同种子、同生成逻辑）。
package benchmark

import (
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

const (
	dbPath   = "testdata/bench.db"
	numUsers = 100_000
	numPosts = 200_000
)

// benchDriver 目标数据库：sqlite / mysql / postgres
var benchDriver = getEnv("BENCH_DB", "sqlite")

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// dsn 各驱动连接串（可用环境变量覆盖）
var dsn = resolveDSN()

func resolveDSN() string {
	switch benchDriver {
	case "mysql":
		return getEnv("BENCH_MYSQL_DSN",
			"root:bench_root_2026@tcp(127.0.0.1:3307)/torm_benchmark?parseTime=true")
	case "postgres":
		return getEnv("BENCH_PG_DSN",
			"postgres://postgres:postgres@127.0.0.1:5433/torm_benchmark?sslmode=disable")
	default:
		return "file:" + dbPath +
			"?_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=5000&cache=shared"
	}
}

// sqlDriverName database/sql 驱动注册名
func sqlDriverName() string {
	switch benchDriver {
	case "mysql":
		return "mysql"
	case "postgres":
		return "postgres"
	default:
		return "sqlite"
	}
}

// placeholder 各驱动的参数占位符
func placeholder(n int) string {
	if benchDriver == "postgres" {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

var setupOnce sync.Once

// ensureDataset 保证基准数据集存在（100k users + 200k posts，确定性随机）
func ensureDataset(b *testing.B) {
	b.Helper()
	setupOnce.Do(func() {
		if benchDriver == "sqlite" {
			if _, err := os.Stat(dbPath); err == nil && os.Getenv("BENCH_REBUILD") == "" {
				return
			}
			_ = os.MkdirAll("testdata", 0o755)
			_ = os.Remove(dbPath)
		} else if os.Getenv("BENCH_REBUILD") == "" {
			// 网络数据库：若已有数据则跳过重建
			if datasetExists(b) {
				return
			}
		}

		b.Logf("构建基准数据集（%s：100k users / 200k posts）…", benchDriver)
		start := time.Now()
		db, err := sql.Open(sqlDriverName(), dsn)
		if err != nil {
			b.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)

		if err := createSchema(db); err != nil {
			b.Fatal(err)
		}
		if err := seedData(db); err != nil {
			b.Fatal(err)
		}
		b.Logf("数据集构建完成，耗时 %s", time.Since(start).Round(time.Second))
	})
}

// datasetExists 网络数据库是否已有数据
func datasetExists(b *testing.B) bool {
	db, err := sql.Open(sqlDriverName(), dsn)
	if err != nil {
		return false
	}
	defer db.Close()
	var n int64
	if err := db.QueryRow("SELECT COUNT(*) FROM users").Scan(&n); err != nil {
		return false
	}
	return n >= numUsers
}

func createSchema(db *sql.DB) error {
	// 幂等：历史中断可能留下空表，先清再建
	for _, t := range []string{"posts", "users"} {
		if _, err := db.Exec("DROP TABLE IF EXISTS " + t); err != nil {
			return fmt.Errorf("清表失败: %w", err)
		}
	}
	var ddl []string
	switch benchDriver {
	case "mysql":
		ddl = []string{
			`CREATE TABLE users (
				id BIGINT PRIMARY KEY AUTO_INCREMENT,
				username VARCHAR(100) NOT NULL UNIQUE,
				email VARCHAR(100) NOT NULL UNIQUE,
				age INT NOT NULL DEFAULT 0,
				status VARCHAR(20) NOT NULL DEFAULT 'active',
				created_at DATETIME NOT NULL,
				updated_at DATETIME NOT NULL,
				INDEX idx_users_status (status)
			) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,
			`CREATE TABLE posts (
				id BIGINT PRIMARY KEY AUTO_INCREMENT,
				title VARCHAR(255) NOT NULL,
				content TEXT NOT NULL,
				author_id BIGINT NOT NULL,
				view_count INT NOT NULL DEFAULT 0,
				created_at DATETIME NOT NULL,
				INDEX idx_posts_author (author_id)
			) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,
		}
	case "postgres":
		ddl = []string{
			`CREATE TABLE users (
				id BIGSERIAL PRIMARY KEY,
				username VARCHAR(100) NOT NULL UNIQUE,
				email VARCHAR(100) NOT NULL UNIQUE,
				age INT NOT NULL DEFAULT 0,
				status VARCHAR(20) NOT NULL DEFAULT 'active',
				created_at TIMESTAMP NOT NULL,
				updated_at TIMESTAMP NOT NULL
			)`,
			`CREATE INDEX idx_users_status ON users(status)`,
			`CREATE TABLE posts (
				id BIGSERIAL PRIMARY KEY,
				title VARCHAR(255) NOT NULL,
				content TEXT NOT NULL,
				author_id BIGINT NOT NULL,
				view_count INT NOT NULL DEFAULT 0,
				created_at TIMESTAMP NOT NULL
			)`,
			`CREATE INDEX idx_posts_author ON posts(author_id)`,
		}
	default:
		ddl = []string{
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
	}
	for _, q := range ddl {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("DDL 失败: %w\n%s", err, q)
		}
	}
	return nil
}

func seedData(db *sql.DB) error {
	rng := rand.New(rand.NewSource(42))
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	stmtU, err := tx.Prepare(fmt.Sprintf(
		"INSERT INTO users (username, email, age, status, created_at, updated_at) VALUES (%s,%s,%s,%s,%s,%s)",
		placeholder(1), placeholder(2), placeholder(3), placeholder(4), placeholder(5), placeholder(6)))
	if err != nil {
		return err
	}
	for i := 1; i <= numUsers; i++ {
		status := "active"
		if rng.Intn(10) == 0 {
			status = "inactive"
		}
		ts := base.Add(time.Duration(rng.Intn(63072000)) * time.Second)
		if _, err := stmtU.Exec(
			fmt.Sprintf("user%06d", i),
			fmt.Sprintf("user%06d@example.com", i),
			18+rng.Intn(43),
			status,
			ts.Format("2006-01-02 15:04:05"),
			ts.Format("2006-01-02 15:04:05"),
		); err != nil {
			return err
		}
	}
	stmtU.Close()

	stmtP, err := tx.Prepare(fmt.Sprintf(
		"INSERT INTO posts (title, content, author_id, view_count, created_at) VALUES (%s,%s,%s,%s,%s)",
		placeholder(1), placeholder(2), placeholder(3), placeholder(4), placeholder(5)))
	if err != nil {
		return err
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
			return err
		}
	}
	stmtP.Close()

	return tx.Commit()
}

// openRaw 原生 database/sql 连接池（基线）
func openRaw(b *testing.B) *sql.DB {
	b.Helper()
	db, err := sql.Open(sqlDriverName(), dsn)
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
