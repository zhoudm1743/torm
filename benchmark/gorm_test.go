package benchmark

import (
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// GORM 实现：惯用 API（结构体扫描）。
// 注意：gorm 通过 Dialector{Conn} 复用与 torm/xorm 相同的 modernc 连接池，
// 官方驱动包仅提供方言（其注册的 sqlite3 驱动名与 modernc 的 sqlite 不冲突），
// 四个实现实际跑在同一驱动上。

var (
	gormOnce sync.Once
	gormDB   *gorm.DB
)

func setupGorm(b *testing.B) {
	b.Helper()
	gormOnce.Do(func() {
		sqlDB, err := sql.Open(sqlDriverName(), dsn)
		if err != nil {
			b.Fatal(err)
		}
		sqlDB.SetMaxOpenConns(1)
		sqlDB.SetMaxIdleConns(1)
		var dialector gorm.Dialector
		switch benchDriver {
		case "mysql":
			dialector = mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true})
		case "postgres":
			dialector = postgres.New(postgres.Config{Conn: sqlDB})
		default:
			dialector = sqlite.Dialector{Conn: sqlDB}
		}
		db, err := gorm.Open(dialector, &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			b.Fatal(err)
		}
		gormDB = db
	})
}

// gormUser GORM 模型（gorm 标签指定列名，与共享 schema 对齐）
type gormUser struct {
	ID        int64     `gorm:"column:id;primaryKey"`
	Username  string    `gorm:"column:username"`
	Email     string    `gorm:"column:email"`
	Age       int       `gorm:"column:age"`
	Status    string    `gorm:"column:status"`
	CreatedAt time.Time `gorm:"column:created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

func (gormUser) TableName() string { return "users" }

func BenchmarkGorm_ReadByPK(b *testing.B) {
	ensureDataset(b)
	setupGorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var u gormUser
		if err := gormDB.First(&u, benchUserID).Error; err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGorm_ReadByEmail(b *testing.B) {
	ensureDataset(b)
	setupGorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var u gormUser
		if err := gormDB.Where("email = ?", benchUserEmail).First(&u).Error; err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGorm_ListPage(b *testing.B) {
	ensureDataset(b)
	setupGorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var users []gormUser
		if err := gormDB.Where("status = ?", "active").
			Order("id DESC").Limit(20).Offset(40).
			Find(&users).Error; err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGorm_Count(b *testing.B) {
	ensureDataset(b)
	setupGorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var n int64
		if err := gormDB.Model(&gormUser{}).Where("status = ?", "active").Count(&n).Error; err != nil {
			b.Fatal(err)
		}
	}
}

type gormPostAuthor struct {
	ID       int64  `gorm:"column:id"`
	Title    string `gorm:"column:title"`
	Username string `gorm:"column:username"`
}

func BenchmarkGorm_Join(b *testing.B) {
	ensureDataset(b)
	setupGorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var rows []gormPostAuthor
		if err := gormDB.Table("posts").
			Select("posts.id, posts.title, users.username").
			Joins("JOIN users ON users.id = posts.author_id").
			Order("posts.id DESC").Limit(20).
			Scan(&rows).Error; err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGorm_Insert(b *testing.B) {
	ensureDataset(b)
	setupGorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		err := gormDB.Transaction(func(tx *gorm.DB) error {
			u := gormUser{
				Username: "gorm_insert_user", Email: "gorm_insert@example.com",
				Age: 30, Status: "active",
			}
			if err := tx.Create(&u).Error; err != nil {
				return err
			}
			return errBenchRollback
		})
		if err != errBenchRollback {
			b.Fatal(err)
		}
	}
}

func BenchmarkGorm_Update(b *testing.B) {
	ensureDataset(b)
	setupGorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := gormDB.Model(&gormUser{}).Where("id = ?", benchUserID).
			Updates(map[string]interface{}{"age": 31, "updated_at": time.Now()}).Error; err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGorm_BatchInsert100(b *testing.B) {
	ensureDataset(b)
	setupGorm(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		err := gormDB.Transaction(func(tx *gorm.DB) error {
			users := make([]gormUser, 100)
			for j := range users {
				users[j] = gormUser{
					Username: fmt.Sprintf("gorm_batch_%d", j),
					Email:    fmt.Sprintf("gorm_batch_%d@example.com", j),
					Age:      30, Status: "active",
				}
			}
			if err := tx.Create(&users).Error; err != nil {
				return err
			}
			return errBenchRollback
		})
		if err != errBenchRollback {
			b.Fatal(err)
		}
	}
}
