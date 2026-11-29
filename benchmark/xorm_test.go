package benchmark

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"xorm.io/xorm"
)

// xorm 实现：惯用 API（结构体扫描）

var (
	xormOnce   sync.Once
	xormEngine *xorm.Engine
)

func setupXorm(b *testing.B) {
	b.Helper()
	xormOnce.Do(func() {
		engine, err := xorm.NewEngine(sqlDriverName(), dsn)
		if err != nil {
			b.Fatal(err)
		}
		engine.SetMaxOpenConns(1)
		engine.SetMaxIdleConns(1)
		engine.ShowSQL(false)
		xormEngine = engine
	})
}

// xormUser xorm 模型（xorm 标签与共享 schema 对齐）
type xormUser struct {
	ID        int64  `xorm:"'id' pk autoincr"`
	Username  string `xorm:"'username'"`
	Email     string `xorm:"'email'"`
	Age       int    `xorm:"'age'"`
	Status    string `xorm:"'status'"`
	CreatedAt string `xorm:"'created_at'"`
	UpdatedAt string `xorm:"'updated_at'"`
}

func (xormUser) TableName() string { return "users" }

func BenchmarkXorm_ReadByPK(b *testing.B) {
	ensureDataset(b)
	setupXorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var u xormUser
		has, err := xormEngine.ID(benchUserID).Get(&u)
		if err != nil {
			b.Fatal(err)
		}
		if !has {
			b.Fatal("not found")
		}
	}
}

func BenchmarkXorm_ReadByEmail(b *testing.B) {
	ensureDataset(b)
	setupXorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var u xormUser
		has, err := xormEngine.Where("email = ?", benchUserEmail).Get(&u)
		if err != nil {
			b.Fatal(err)
		}
		if !has {
			b.Fatal("not found")
		}
	}
}

func BenchmarkXorm_ListPage(b *testing.B) {
	ensureDataset(b)
	setupXorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var users []xormUser
		if err := xormEngine.Where("status = ?", "active").
			Desc("id").Limit(20, 40).
			Find(&users); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkXorm_Count(b *testing.B) {
	ensureDataset(b)
	setupXorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n, err := xormEngine.Where("status = ?", "active").Count(&xormUser{})
		if err != nil {
			b.Fatal(err)
		}
		_ = n
	}
}

func BenchmarkXorm_Join(b *testing.B) {
	ensureDataset(b)
	setupXorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var rows []PostWithAuthor
		if err := xormEngine.Table("posts").
			Select("posts.id, posts.title, users.username").
			Join("INNER", "users", "users.id = posts.author_id").
			Desc("posts.id").Limit(20).
			Find(&rows); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkXorm_Insert(b *testing.B) {
	ensureDataset(b)
	setupXorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		session := xormEngine.NewSession()
		if err := session.Begin(); err != nil {
			b.Fatal(err)
		}
		u := xormUser{
			Username: "xorm_insert_user", Email: "xorm_insert@example.com",
			Age: 30, Status: "active",
			CreatedAt: "2026-01-01 00:00:00", UpdatedAt: "2026-01-01 00:00:00",
		}
		if _, err := session.Insert(&u); err != nil {
			b.Fatal(err)
		}
		if err := session.Rollback(); err != nil {
			b.Fatal(err)
		}
		session.Close()
	}
}

func BenchmarkXorm_Update(b *testing.B) {
	ensureDataset(b)
	setupXorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := xormEngine.ID(benchUserID).
			Cols("age", "updated_at").
			Update(&xormUser{Age: 31, UpdatedAt: time.Now().Format("2006-01-02 15:04:05.000000")}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkXorm_BatchInsert100(b *testing.B) {
	ensureDataset(b)
	setupXorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		session := xormEngine.NewSession()
		if err := session.Begin(); err != nil {
			b.Fatal(err)
		}
		users := make([]xormUser, 100)
		for j := range users {
			users[j] = xormUser{
				Username: fmt.Sprintf("xorm_batch_%d", j),
				Email:    fmt.Sprintf("xorm_batch_%d@example.com", j),
				Age:      30, Status: "active",
				CreatedAt: "2026-01-01 00:00:00", UpdatedAt: "2026-01-01 00:00:00",
			}
		}
		if _, err := session.Insert(&users); err != nil {
			b.Fatal(err)
		}
		if err := session.Rollback(); err != nil {
			b.Fatal(err)
		}
		session.Close()
	}
}
