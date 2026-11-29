package benchmark

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/zhoudm1743/torm"
	"github.com/zhoudm1743/torm/logger"
)

// torm 实现：使用其主打的 Table 链式 API（结果行为 map[string]interface{}）

var tormOnce sync.Once

func tormBenchConfig() *torm.Config {
	switch benchDriver {
	case "mysql":
		return &torm.Config{
			Driver: "mysql", Host: "127.0.0.1", Port: 3307,
			Database: "torm_benchmark", Username: "root", Password: "bench_root_2026",
			Options:      map[string]string{"parseTime": "true"},
			MaxOpenConns: 1, MaxIdleConns: 1,
		}
	case "postgres":
		return &torm.Config{
			Driver: "postgres", Host: "127.0.0.1", Port: 5433,
			Database: "torm_benchmark", Username: "postgres", Password: "postgres",
			SSLMode:      "disable",
			MaxOpenConns: 1, MaxIdleConns: 1,
		}
	default:
		return &torm.Config{
			Driver:   "sqlite",
			Database: "file:" + dbPath,
			Options: map[string]string{
				"_journal_mode": "WAL",
				"_synchronous":  "NORMAL",
				"_busy_timeout": "5000",
				"cache":         "shared",
			},
			MaxOpenConns: 1,
			MaxIdleConns: 1,
		}
	}
}

func setupTorm(b *testing.B) {
	b.Helper()
	tormOnce.Do(func() {
		if err := torm.AddConnection("default", tormBenchConfig()); err != nil {
			b.Fatal(err)
		}
		torm.SetLogger(logger.NewNullLogger())
	})
}

func BenchmarkTorm_ReadByPK(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		row, err := torm.Table("users").Where("id", "=", benchUserID).First()
		if err != nil {
			b.Fatal(err)
		}
		_ = row["username"]
	}
}

func BenchmarkTorm_ReadByEmail(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		row, err := torm.Table("users").Where("email", "=", benchUserEmail).First()
		if err != nil {
			b.Fatal(err)
		}
		_ = row["username"]
	}
}

func BenchmarkTorm_ListPage(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := torm.Table("users").
			Where("status", "=", "active").
			OrderBy("id", "desc").
			Limit(20).Offset(40).
			Get()
		if err != nil {
			b.Fatal(err)
		}
		_ = rows
	}
}

func BenchmarkTorm_Count(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n, err := torm.Table("users").Where("status", "=", "active").Count()
		if err != nil {
			b.Fatal(err)
		}
		_ = n
	}
}

func BenchmarkTorm_Join(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := torm.Table("posts").
			Select("posts.id", "posts.title", "users.username").
			Join("users", "users.id", "=", "posts.author_id").
			OrderBy("posts.id", "desc").
			Limit(20).
			Get()
		if err != nil {
			b.Fatal(err)
		}
		_ = rows
	}
}

var errBenchRollback = errors.New("bench rollback")

func BenchmarkTorm_Insert(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)
	now := time.Now().Format("2006-01-02 15:04:05")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		err := torm.Transaction(func(tx torm.TransactionInterface) error {
			_, err := tx.Exec(rawInsertSQL,
				"torm_insert_user", "torm_insert@example.com", 30, "active", now, now)
			if err != nil {
				return err
			}
			return errBenchRollback
		})
		if err != errBenchRollback {
			b.Fatal(err)
		}
	}
}

func BenchmarkTorm_Update(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := torm.Table("users").
			Where("id", "=", benchUserID).
			Update(map[string]interface{}{"age": 31, "updated_at": time.Now().Format("2006-01-02 15:04:05.000000")})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTorm_BatchInsert100(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)
	now := time.Now().Format("2006-01-02 15:04:05")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = torm.Transaction(func(tx torm.TransactionInterface) error {
			rows := make([]map[string]interface{}, 100)
			for j := range rows {
				rows[j] = map[string]interface{}{
					"username":   fmt.Sprintf("torm_batch_%d", j),
					"email":      fmt.Sprintf("torm_batch_%d@example.com", j),
					"age":        30,
					"status":     "active",
					"created_at": now,
					"updated_at": now,
				}
			}
			if _, err := torm.Table("users").InTransaction(tx).InsertBatch(rows); err != nil {
				return err
			}
			return errBenchRollback
		})
	}
}

// GetInto/FirstInto：强类型扫描路径（benchmark 改进项验证）

func BenchmarkTorm_ReadByPKInto(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var u User
		if err := torm.Table("users").Where("id", "=", benchUserID).FirstInto(&u); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTorm_ListPageInto(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var users []User
		if err := torm.Table("users").
			Where("status", "=", "active").
			OrderBy("id", "desc").
			Limit(20).Offset(40).
			GetInto(&users); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTorm_JoinInto(b *testing.B) {
	ensureDataset(b)
	setupTorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var rows []PostWithAuthor
		if err := torm.Table("posts").
			Select("posts.id", "posts.title", "users.username").
			Join("users", "users.id", "=", "posts.author_id").
			OrderBy("posts.id", "desc").
			Limit(20).
			GetInto(&rows); err != nil {
			b.Fatal(err)
		}
	}
}
