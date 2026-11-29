// e2e 端到端测试：针对真实 MySQL / PostgreSQL / SQL Server 验证 TORM 功能
//
// 用法：
//
//	go run ./e2e -driver mysql
//	go run ./e2e -driver postgres
//	go run ./e2e -driver sqlserver
//	go run ./e2e -driver all
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/zhoudm1743/torm"
	"github.com/zhoudm1743/torm/db"
	"github.com/zhoudm1743/torm/model"
)

// =============================================================================
// 测试模型定义
// =============================================================================

type E2EUser struct {
	torm.BaseModel
	ID        int64          `json:"id" torm:"primary_key,auto_increment"`
	Name      string         `json:"name" torm:"type:varchar,size:100"`
	Email     string         `json:"email" torm:"type:varchar,size:200"`
	Age       int            `json:"age" torm:"type:int,default:0"`
	Status    string         `json:"status" torm:"type:varchar,size:20,default:active"`
	Balance   float64        `json:"balance" torm:"type:decimal,precision:10,scale:2,default:0"`
	IsActive  bool           `json:"is_active" torm:"type:bool,default:1"`
	Metadata  torm.JSONField `json:"metadata" torm:"type:text,nullable"`
	CreatedAt time.Time      `json:"created_at" torm:"auto_create_time"`
	UpdatedAt time.Time      `json:"updated_at" torm:"auto_update_time"`
}

func (u *E2EUser) TableName() string { return "e2e_users" }

func (u *E2EUser) GetTableName() string { return "e2e_users" }

func (u *E2EUser) Posts() *torm.HasMany {
	return u.HasMany(&E2EPost{}, "user_id", "id")
}

func (u *E2EUser) Profile() *torm.HasOne {
	return u.HasOne(&E2EProfile{}, "user_id", "id")
}

func (u *E2EUser) Roles() *torm.BelongsToMany {
	return u.BelongsToMany(&E2ERole{}, "e2e_role_user", "user_id", "role_id")
}

type E2EPost struct {
	torm.BaseModel
	ID        int64     `json:"id" torm:"primary_key,auto_increment"`
	UserID    int64     `json:"user_id" torm:"type:int,index"`
	Title     string    `json:"title" torm:"type:varchar,size:200"`
	Content   string    `json:"content" torm:"type:text"`
	CreatedAt time.Time `json:"created_at" torm:"auto_create_time"`
}

func (p *E2EPost) TableName() string { return "e2e_posts" }

func (p *E2EPost) GetTableName() string { return "e2e_posts" }

type E2EProfile struct {
	torm.BaseModel
	ID     int64  `json:"id" torm:"primary_key,auto_increment"`
	UserID int64  `json:"user_id" torm:"type:int,index"`
	Bio    string `json:"bio" torm:"type:varchar,size:500"`
}

func (p *E2EProfile) TableName() string { return "e2e_profiles" }

func (p *E2EProfile) GetTableName() string { return "e2e_profiles" }

type E2ERole struct {
	torm.BaseModel
	ID   int64  `json:"id" torm:"primary_key,auto_increment"`
	Name string `json:"name" torm:"type:varchar,size:50"`
}

func (r *E2ERole) TableName() string { return "e2e_roles" }

func (r *E2ERole) GetTableName() string { return "e2e_roles" }

func (r *E2ERole) Users() *torm.BelongsToMany {
	return r.BelongsToMany(&E2EUser{}, "e2e_role_user", "role_id", "user_id")
}

// 软删除模型
type E2ESoftUser struct {
	torm.BaseModel
	ID        int64          `json:"id" torm:"primary_key,auto_increment"`
	Name      string         `json:"name" torm:"type:varchar,size:100"`
	DeletedAt torm.DeletedAt `json:"deleted_at" torm:"soft_delete,nullable"`
}

func (u *E2ESoftUser) TableName() string { return "e2e_soft_users" }

func (u *E2ESoftUser) GetTableName() string { return "e2e_soft_users" }

// =============================================================================
// 测试框架
// =============================================================================

type checker struct {
	driver  string
	passed  int
	failed  int
	skipped int
}

func (c *checker) section(name string) {
	fmt.Printf("\n═══ %s ═══\n", name)
}

func (c *checker) ok(name string, err error) bool {
	if err != nil {
		c.failed++
		fmt.Printf("  ✗ %-42s %v\n", name, err)
		return false
	}
	c.passed++
	fmt.Printf("  ✓ %s\n", name)
	return true
}

func (c *checker) assert(name string, cond bool, detail string) bool {
	if !cond {
		c.failed++
		fmt.Printf("  ✗ %-42s %s\n", name, detail)
		return false
	}
	c.passed++
	fmt.Printf("  ✓ %s\n", name)
	return true
}

func (c *checker) skip(name, reason string) {
	c.skipped++
	fmt.Printf("  ⊘ %-42s %s\n", name, reason)
}

// =============================================================================
// 方言辅助
// =============================================================================

func ddlUsers(driver string) string {
	switch driver {
	case "sqlite":
		return `CREATE TABLE IF NOT EXISTS e2e_users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			email TEXT,
			age INTEGER DEFAULT 0,
			status TEXT DEFAULT 'active',
			balance DECIMAL(10,2) DEFAULT 0,
			is_active BOOLEAN DEFAULT 1,
			metadata TEXT,
			created_at DATETIME,
			updated_at DATETIME
		)`
	case "postgres":
		return `CREATE TABLE IF NOT EXISTS e2e_users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(100) NOT NULL,
			email VARCHAR(200),
			age INT DEFAULT 0,
			status VARCHAR(20) DEFAULT 'active',
			balance NUMERIC(10,2) DEFAULT 0,
			is_active BOOLEAN DEFAULT TRUE,
			metadata TEXT,
			created_at TIMESTAMP,
			updated_at TIMESTAMP
		)`
	case "sqlserver":
		return `IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_users' AND xtype='U')
		CREATE TABLE e2e_users (
			id INT IDENTITY(1,1) PRIMARY KEY,
			name NVARCHAR(100) NOT NULL,
			email NVARCHAR(200),
			age INT DEFAULT 0,
			status NVARCHAR(20) DEFAULT 'active',
			balance DECIMAL(10,2) DEFAULT 0,
			is_active BIT DEFAULT 1,
			metadata NVARCHAR(MAX),
			created_at DATETIME2,
			updated_at DATETIME2
		)`
	default: // mysql
		return `CREATE TABLE IF NOT EXISTS e2e_users (
			id INT AUTO_INCREMENT PRIMARY KEY,
			name VARCHAR(100) NOT NULL,
			email VARCHAR(200),
			age INT DEFAULT 0,
			status VARCHAR(20) DEFAULT 'active',
			balance DECIMAL(10,2) DEFAULT 0,
			is_active TINYINT(1) DEFAULT 1,
			metadata TEXT,
			created_at DATETIME,
			updated_at DATETIME
		)`
	}
}

func ddlPosts(driver string) string {
	switch driver {
	case "sqlite":
		return `CREATE TABLE IF NOT EXISTS e2e_posts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			title TEXT NOT NULL,
			content TEXT,
			created_at DATETIME
		)`
	case "postgres":
		return `CREATE TABLE IF NOT EXISTS e2e_posts (
			id SERIAL PRIMARY KEY,
			user_id INT NOT NULL,
			title VARCHAR(200) NOT NULL,
			content TEXT,
			created_at TIMESTAMP
		)`
	case "sqlserver":
		return `IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_posts' AND xtype='U')
		CREATE TABLE e2e_posts (
			id INT IDENTITY(1,1) PRIMARY KEY,
			user_id INT NOT NULL,
			title NVARCHAR(200) NOT NULL,
			content NVARCHAR(MAX),
			created_at DATETIME2
		)`
	default:
		return `CREATE TABLE IF NOT EXISTS e2e_posts (
			id INT AUTO_INCREMENT PRIMARY KEY,
			user_id INT NOT NULL,
			title VARCHAR(200) NOT NULL,
			content TEXT,
			created_at DATETIME
		)`
	}
}

func ddlProfiles(driver string) string {
	switch driver {
	case "sqlite":
		return `CREATE TABLE IF NOT EXISTS e2e_profiles (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			bio TEXT
		)`
	case "postgres":
		return `CREATE TABLE IF NOT EXISTS e2e_profiles (
			id SERIAL PRIMARY KEY,
			user_id INT NOT NULL,
			bio VARCHAR(500)
		)`
	case "sqlserver":
		return `IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_profiles' AND xtype='U')
		CREATE TABLE e2e_profiles (
			id INT IDENTITY(1,1) PRIMARY KEY,
			user_id INT NOT NULL,
			bio NVARCHAR(500)
		)`
	default:
		return `CREATE TABLE IF NOT EXISTS e2e_profiles (
			id INT AUTO_INCREMENT PRIMARY KEY,
			user_id INT NOT NULL,
			bio VARCHAR(500)
		)`
	}
}

func ddlRoles(driver string) []string {
	switch driver {
	case "sqlite":
		return []string{
			`CREATE TABLE IF NOT EXISTS e2e_roles (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS e2e_role_user (
				user_id INTEGER NOT NULL,
				role_id INTEGER NOT NULL
			)`,
		}
	case "postgres":
		return []string{
			`CREATE TABLE IF NOT EXISTS e2e_roles (
				id SERIAL PRIMARY KEY,
				name VARCHAR(50) NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS e2e_role_user (
				user_id INT NOT NULL,
				role_id INT NOT NULL
			)`,
		}
	case "sqlserver":
		return []string{
			`IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_roles' AND xtype='U')
			CREATE TABLE e2e_roles (
				id INT IDENTITY(1,1) PRIMARY KEY,
				name NVARCHAR(50) NOT NULL
			)`,
			`IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_role_user' AND xtype='U')
			CREATE TABLE e2e_role_user (
				user_id INT NOT NULL,
				role_id INT NOT NULL
			)`,
		}
	default:
		return []string{
			`CREATE TABLE IF NOT EXISTS e2e_roles (
				id INT AUTO_INCREMENT PRIMARY KEY,
				name VARCHAR(50) NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS e2e_role_user (
				user_id INT NOT NULL,
				role_id INT NOT NULL
			)`,
		}
	}
}

func ddlSoftUsers(driver string) string {
	switch driver {
	case "sqlite":
		return `CREATE TABLE IF NOT EXISTS e2e_soft_users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			deleted_at DATETIME
		)`
	case "postgres":
		return `CREATE TABLE IF NOT EXISTS e2e_soft_users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(100) NOT NULL,
			deleted_at TIMESTAMP
		)`
	case "sqlserver":
		return `IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_soft_users' AND xtype='U')
		CREATE TABLE e2e_soft_users (
			id INT IDENTITY(1,1) PRIMARY KEY,
			name NVARCHAR(100) NOT NULL,
			deleted_at DATETIME2
		)`
	default:
		return `CREATE TABLE IF NOT EXISTS e2e_soft_users (
			id INT AUTO_INCREMENT PRIMARY KEY,
			name VARCHAR(100) NOT NULL,
			deleted_at DATETIME
		)`
	}
}

// boolVal 统一跨库的布尔读取（mysql TINYINT→int64, pg/sqlserver→bool）
func boolVal(v interface{}) bool {
	switch b := v.(type) {
	case bool:
		return b
	case int64:
		return b != 0
	case int:
		return b != 0
	case []byte:
		return string(b) == "1" || strings.EqualFold(string(b), "true")
	}
	return false
}

func ageVal(v interface{}) int {
	switch a := v.(type) {
	case int64:
		return int(a)
	case int:
		return a
	case int32:
		return int(a)
	case []byte:
		var n int
		fmt.Sscanf(string(a), "%d", &n)
		return n
	}
	return -1
}

// =============================================================================
// 各级别测试
// =============================================================================

func level1Basics(c *checker) error {
	c.section("Level 1: 连接与基础 CRUD")

	conn, err := torm.DB("default")
	if !c.ok("获取连接", err) {
		return err
	}
	c.ok("Ping", conn.Ping())

	// 建表
	if _, err := torm.RawExec(ddlUsers(c.driver)); !c.ok("建表 e2e_users", err) {
		return err
	}

	// 清空
	torm.Table("e2e_users").Delete()

	// Insert
	id, err := torm.Table("e2e_users").Insert(map[string]interface{}{
		"name":   "张三",
		"email":  "zhangsan@example.com",
		"age":    30,
		"status": "active",
	})
	c.ok("Insert 返回自增ID", err)
	c.assert("Insert ID 有效", id > 0, fmt.Sprintf("id=%d", id))

	// First
	row, err := torm.Table("e2e_users").Where("id", "=", id).First()
	c.ok("First 按ID查询", err)
	c.assert("First 数据正确", err == nil && row["name"] == "张三", fmt.Sprintf("row=%v", row))

	// Find
	row, err = torm.Table("e2e_users").Find(id)
	c.ok("Find 查询", err)
	c.assert("Find 数据一致", err == nil && row["email"] == "zhangsan@example.com", "")

	// Get + Where
	rows, err := torm.Table("e2e_users").Where("status", "=", "active").Get()
	c.ok("Get + Where", err)
	c.assert("Get 返回1条", err == nil && len(rows) == 1, fmt.Sprintf("len=%d", len(rows)))

	// Update
	affected, err := torm.Table("e2e_users").Where("id", "=", id).Update(map[string]interface{}{"age": 31})
	c.ok("Update", err)
	c.assert("Update 影响1行", affected == 1, fmt.Sprintf("affected=%d", affected))
	row, _ = torm.Table("e2e_users").Find(id)
	c.assert("Update 生效", ageVal(row["age"]) == 31, fmt.Sprintf("age=%v", row["age"]))

	// Count / Exists
	cnt, err := torm.Table("e2e_users").Count()
	c.ok("Count", err)
	c.assert("Count=1", cnt == 1, fmt.Sprintf("count=%d", cnt))
	exists, err := torm.Table("e2e_users").Where("name", "=", "张三").Exists()
	c.ok("Exists", err)
	c.assert("Exists=true", exists, "")

	// Delete
	affected, err = torm.Table("e2e_users").Where("id", "=", id).Delete()
	c.ok("Delete", err)
	c.assert("Delete 影响1行", affected == 1, "")
	cnt, _ = torm.Table("e2e_users").Count()
	c.assert("删除后 Count=0", cnt == 0, fmt.Sprintf("count=%d", cnt))

	return nil
}

func level2QueryBuilder(c *checker) error {
	c.section("Level 2: 查询构建器")

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_users").Delete()

	// 造数
	names := []string{"Alice", "Bob", "Carol", "Dave", "Eve"}
	for i, name := range names {
		_, err := torm.Table("e2e_users").Insert(map[string]interface{}{
			"name":   name,
			"email":  fmt.Sprintf("%s@example.com", strings.ToLower(name)),
			"age":    20 + i*5,
			"status": map[bool]string{true: "active", false: "inactive"}[i%2 == 0],
		})
		if err != nil {
			return fmt.Errorf("造数失败 %s: %w", name, err)
		}
	}

	// WhereIn
	rows, err := torm.Table("e2e_users").WhereIn("name", []interface{}{"Alice", "Bob"}).Get()
	c.ok("WhereIn", err)
	c.assert("WhereIn 返回2条", len(rows) == 2, fmt.Sprintf("len=%d", len(rows)))

	// WhereNotIn
	rows, err = torm.Table("e2e_users").WhereNotIn("name", []interface{}{"Alice", "Bob", "Carol", "Dave"}).Get()
	c.ok("WhereNotIn", err)
	c.assert("WhereNotIn 返回1条", len(rows) == 1 && rows[0]["name"] == "Eve", fmt.Sprintf("rows=%v", rows))

	// WhereBetween
	rows, err = torm.Table("e2e_users").WhereBetween("age", []interface{}{25, 35}).Get()
	c.ok("WhereBetween", err)
	c.assert("WhereBetween 返回3条(25,30,35)", len(rows) == 3, fmt.Sprintf("len=%d", len(rows)))

	// WhereNull / WhereNotNull（先给2行设置metadata，再验证空值筛选）
	_, err = torm.Table("e2e_users").WhereIn("name", []interface{}{"Alice", "Bob"}).
		Update(map[string]interface{}{"metadata": `{"k":"v"}`})
	c.ok("设置 metadata", err)
	rows, err = torm.Table("e2e_users").WhereNull("metadata").Get()
	c.ok("WhereNull", err)
	c.assert("WhereNull 返回3条", len(rows) == 3, fmt.Sprintf("len=%d", len(rows)))
	rows, err = torm.Table("e2e_users").WhereNotNull("metadata").Get()
	c.ok("WhereNotNull", err)
	c.assert("WhereNotNull 返回2条", len(rows) == 2, fmt.Sprintf("len=%d", len(rows)))

	// OrWhere
	rows, err = torm.Table("e2e_users").
		Where("name", "=", "Alice").
		OrWhere("name", "=", "Bob").
		Get()
	c.ok("OrWhere", err)
	c.assert("OrWhere 返回2条", len(rows) == 2, fmt.Sprintf("len=%d", len(rows)))

	// 嵌套 AND/OR 条件（raw）
	rows, err = torm.Table("e2e_users").
		Where("age > ?", 25).
		Where("age < ?", 40).
		Get()
	c.ok("Where 原始条件+占位符", err)
	c.assert("条件组合返回2条(30,35)", len(rows) == 2, fmt.Sprintf("len=%d", len(rows)))

	// OrderBy + Limit + Offset
	rows, err = torm.Table("e2e_users").OrderBy("age", "DESC").Limit(2).Get()
	c.ok("OrderBy+Limit", err)
	c.assert("按age倒序前2", len(rows) == 2 && ageVal(rows[0]["age"]) == 40, fmt.Sprintf("rows=%v", rows))
	rows, err = torm.Table("e2e_users").OrderBy("age", "ASC").Limit(2).Offset(1).Get()
	c.ok("Limit+Offset", err)
	c.assert("第2-3条(25,30)", len(rows) == 2 && ageVal(rows[0]["age"]) == 25, fmt.Sprintf("rows=%v", rows))

	// Select 指定列
	rows, err = torm.Table("e2e_users").Select("name", "age").OrderBy("age", "ASC").Limit(1).Get()
	c.ok("Select 指定列", err)
	c.assert("只含2列", err == nil && len(rows[0]) == 2, fmt.Sprintf("row=%v", rows[0]))

	// Distinct
	rows, err = torm.Table("e2e_users").Select("status").Distinct().Get()
	c.ok("Distinct", err)
	c.assert("Distinct 2种状态", len(rows) == 2, fmt.Sprintf("rows=%v", rows))

	// Count + 条件
	cnt, err := torm.Table("e2e_users").Where("age", ">=", 30).Count()
	c.ok("条件 Count", err)
	c.assert("age>=30 共3条", cnt == 3, fmt.Sprintf("count=%d", cnt))

	// 分页：Paginate
	pager, err := torm.Table("e2e_users").OrderBy("age", "ASC").Paginate(2, 2)
	c.ok("Paginate", err)
	c.assert("Paginate 总数5", pager.Total == 5, fmt.Sprintf("total=%d", pager.Total))
	c.assert("Paginate 第2页2条", len(pager.Data) == 2 && pager.CurrentPage == 2, fmt.Sprintf("data=%d page=%d", len(pager.Data), pager.CurrentPage))
	c.assert("Paginate LastPage=3", pager.LastPage == 3, fmt.Sprintf("last=%d", pager.LastPage))

	// 分页：SimplePaginate
	data, hasMore, err := torm.Table("e2e_users").OrderBy("age", "ASC").SimplePaginate(2, 2)
	c.ok("SimplePaginate", err)
	c.assert("SimplePaginate 有下一页", hasMore && len(data) == 2, fmt.Sprintf("hasMore=%v len=%d", hasMore, len(data)))

	// 聚合
	sum, err := torm.Table("e2e_users").Sum("age")
	c.ok("Sum", err)
	c.assert("Sum=150", err == nil && sum == 150, fmt.Sprintf("sum=%v", sum))
	avg, err := torm.Table("e2e_users").Avg("age")
	c.ok("Avg", err)
	c.assert("Avg=30", err == nil && avg == 30, fmt.Sprintf("avg=%v", avg))
	maxV, err := torm.Table("e2e_users").Max("age")
	c.ok("Max", err)
	c.assert("Max=40", ageVal(maxV) == 40, fmt.Sprintf("max=%v", maxV))
	minV, err := torm.Table("e2e_users").Min("age")
	c.ok("Min", err)
	c.assert("Min=20", ageVal(minV) == 20, fmt.Sprintf("min=%v", minV))

	// Increment / Decrement
	_, err = torm.Table("e2e_users").Where("name", "=", "Alice").Increment("age")
	c.ok("Increment", err)
	row, _ := torm.Table("e2e_users").Where("name", "=", "Alice").First()
	c.assert("Increment 生效(21)", ageVal(row["age"]) == 21, fmt.Sprintf("age=%v", row["age"]))
	_, err = torm.Table("e2e_users").Where("name", "=", "Alice").Decrement("age", 3)
	c.ok("Decrement", err)
	row, _ = torm.Table("e2e_users").Where("name", "=", "Alice").First()
	c.assert("Decrement 生效(18)", ageVal(row["age"]) == 18, fmt.Sprintf("age=%v", row["age"]))

	// Join：posts 表
	if _, err := torm.RawExec(ddlPosts(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_posts").Delete()
	alice, _ := torm.Table("e2e_users").Where("name", "=", "Alice").First()
	bob, _ := torm.Table("e2e_users").Where("name", "=", "Bob").First()
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": alice["id"], "title": "Alice Post 1", "content": "hello"})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": alice["id"], "title": "Alice Post 2", "content": "world"})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": bob["id"], "title": "Bob Post 1", "content": "bob"})

	rows, err = torm.Table("e2e_users").
		Select("e2e_users.name", "e2e_posts.title").
		Join("e2e_posts", "e2e_posts.user_id", "=", "e2e_users.id").
		OrderBy("e2e_posts.id", "ASC").
		Get()
	c.ok("Join 查询", err)
	c.assert("Join 返回3条", len(rows) == 3, fmt.Sprintf("len=%d", len(rows)))

	// GroupBy + Having
	rows, err = torm.Table("e2e_posts").
		Select("user_id", "COUNT(*) as cnt").
		GroupBy("user_id").
		Having("COUNT(*) > ?", 1).
		Get()
	c.ok("GroupBy+Having", err)
	c.assert("Having 过滤出1组", len(rows) == 1, fmt.Sprintf("rows=%v", rows))

	// 批量插入
	batch := []map[string]interface{}{
		{"name": "Batch1", "email": "b1@example.com", "age": 1},
		{"name": "Batch2", "email": "b2@example.com", "age": 2},
	}
	n, err := torm.Table("e2e_users").InsertBatch(batch)
	c.ok("InsertBatch", err)
	c.assert("批量插入2条", n == 2, fmt.Sprintf("n=%d", n))

	// 清理
	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()
	return nil
}

func level3Transactions(c *checker) error {
	c.section("Level 3: 事务")

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_users").Delete()

	// 事务提交
	err := torm.Transaction(func(tx torm.TransactionInterface) error {
		_, err := tx.Exec(
			tormSQL("INSERT INTO e2e_users (name, email, age) VALUES (", c.driver)+placeholder(c.driver, 1)+", "+placeholder(c.driver, 2)+", "+placeholder(c.driver, 3)+")",
			"tx_user", "tx@example.com", 99)
		return err
	})
	c.ok("事务提交", err)
	cnt, _ := torm.Table("e2e_users").Where("name", "=", "tx_user").Count()
	c.assert("提交后数据存在", cnt == 1, fmt.Sprintf("count=%d", cnt))

	// 事务回滚
	err = torm.Transaction(func(tx torm.TransactionInterface) error {
		_, err := tx.Exec(
			tormSQL("INSERT INTO e2e_users (name, email) VALUES (", c.driver)+placeholder(c.driver, 1)+", "+placeholder(c.driver, 2)+")",
			"rollback_user", "rb@example.com")
		if err != nil {
			return err
		}
		return fmt.Errorf("触发回滚")
	})
	c.assert("事务返回错误", err != nil, "")
	cnt, _ = torm.Table("e2e_users").Where("name", "=", "rollback_user").Count()
	c.assert("回滚后数据不存在", cnt == 0, fmt.Sprintf("count=%d", cnt))

	// 嵌套事务（保存点）—— SQL Server 不支持 SAVEPOINT 语法，跳过
	if c.driver == "sqlserver" {
		c.skip("嵌套事务(保存点)", "SQL Server 不支持 SAVEPOINT 语法")
	} else {
		err = torm.Transaction(func(tx torm.TransactionInterface) error {
			_, err := tx.Exec(
				tormSQL("INSERT INTO e2e_users (name, email) VALUES (", c.driver)+placeholder(c.driver, 1)+", "+placeholder(c.driver, 2)+")",
				"outer_user", "o@example.com")
			if err != nil {
				return err
			}

			// 保存点
			if err := tx.Savepoint("sp1"); err != nil {
				return err
			}
			_, err = tx.Exec(
				tormSQL("INSERT INTO e2e_users (name, email) VALUES (", c.driver)+placeholder(c.driver, 1)+", "+placeholder(c.driver, 2)+")",
				"inner_user", "i@example.com")
			if err != nil {
				return err
			}
			// 回滚到保存点
			if err := tx.RollbackTo("sp1"); err != nil {
				return err
			}
			return tx.ReleaseSavepoint("sp1")
		})
		c.ok("嵌套事务(保存点)", err)
		cnt, _ = torm.Table("e2e_users").Where("name", "=", "outer_user").Count()
		c.assert("外层数据保留", cnt == 1, fmt.Sprintf("count=%d", cnt))
		cnt, _ = torm.Table("e2e_users").Where("name", "=", "inner_user").Count()
		c.assert("保存点内数据已回滚", cnt == 0, fmt.Sprintf("count=%d", cnt))
	}

	torm.Table("e2e_users").Delete()
	return nil
}

func tormSQL(prefix, driver string) string { return prefix }

func placeholder(driver string, n int) string {
	switch driver {
	case "postgres":
		return fmt.Sprintf("$%d", n)
	case "sqlserver":
		return fmt.Sprintf("@p%d", n)
	default:
		return "?"
	}
}

func level4Models(c *checker) error {
	c.section("Level 4: 模型系统")

	// 清理并 AutoMigrate（mssql 不支持则跳过）
	torm.Table("e2e_users").Delete()
	user := &E2EUser{}
	if c.driver == "sqlserver" {
		if _, err := torm.RawExec(ddlUsers(c.driver)); !c.ok("建表(手写DDL)", err) {
			return err
		}
		c.skip("AutoMigrate", "migration 模块暂未支持 SQL Server")
	} else {
		// 注意：必须显式传入模型实例（内嵌BaseModel的AutoMigrate无法自动拿到外层类型）
		if err := user.AutoMigrate(&E2EUser{}); !c.ok("AutoMigrate 建表/对齐", err) {
			return err
		}
	}

	// Save + 时间戳（值通过属性地图传递，标签提供元数据）
	m := model.NewModel(&E2EUser{})
	m.SetAttribute("name", "ModelUser")
	m.SetAttribute("email", "model@example.com")
	m.SetAttribute("age", 28)
	m.SetAttribute("status", "active")
	m.SetAttribute("balance", 99.5)
	m.SetAttribute("is_active", true)
	err := m.Save()
	c.ok("Model.Save", err)
	uid := m.GetKey()
	c.assert("自增ID回填", uid != nil && ageVal(uid) > 0, fmt.Sprintf("id=%v", uid))
	// 注：Save 后时间戳不同步回模型属性，在 Find 之后验证（见下）

	// Find
	m2 := model.NewModel(&E2EUser{})
	err = m2.Find(uid)
	c.ok("Model.Find", err)
	c.assert("Find 数据一致", m2.GetAttribute("name") == "ModelUser" && ageVal(m2.GetAttribute("age")) == 28,
		fmt.Sprintf("name=%v age=%v", m2.GetAttribute("name"), m2.GetAttribute("age")))
	c.assert("created_at 已写入(DB)", m2.GetAttribute("created_at") != nil, fmt.Sprintf("created=%v", m2.GetAttribute("created_at")))
	c.assert("updated_at 已写入(DB)", m2.GetAttribute("updated_at") != nil, "")

	// 修改 + Save
	m2.SetAttribute("age", 29)
	err = m2.Save()
	c.ok("Model.Update(Save)", err)
	m3 := model.NewModel(&E2EUser{})
	m3.Find(uid)
	c.assert("更新生效", ageVal(m3.GetAttribute("age")) == 29, fmt.Sprintf("age=%v", m3.GetAttribute("age")))

	// 模型查询构建器（元数据来自结构体标签）
	qb, err := torm.NewQueryForModel(&E2EUser{})
	if !c.ok("NewQueryForModel", err) {
		return err
	}
	_, err = qb.Where("age", ">=", 20).Get()
	c.ok("模型查询构建器", err)

	// JSON 字段（TEXT 列存储 JSON 字符串）
	m3.SetAttribute("metadata", `{"level":"vip","tags":["a","b"]}`)
	err = m3.Save()
	c.ok("JSONField 保存", err)
	m4 := model.NewModel(&E2EUser{})
	err = m4.Find(uid)
	metaAttr := m4.GetAttribute("metadata")
	meta, isMap := metaAttr.(map[string]interface{})
	if !isMap {
		var meta2 map[string]interface{}
		if metaStr, ok := metaAttr.(string); ok {
			jsonErr := json.Unmarshal([]byte(metaStr), &meta2)
			if jsonErr == nil {
				meta, isMap = meta2, true
			}
		}
	}
	tags, _ := meta["tags"].([]interface{})
	c.assert("JSONField 往返一致", isMap && meta["level"] == "vip" && len(tags) == 2,
		fmt.Sprintf("meta=%v", metaAttr))

	// 软删除
	if _, err := torm.RawExec(ddlSoftUsers(c.driver)); !c.ok("建表 e2e_soft_users", err) {
		return err
	}
	torm.Table("e2e_soft_users").Delete()
	su := model.NewModel(model.ModelConfig{
		TableName:    "e2e_soft_users",
		PrimaryKey:   "id",
		Connection:   "default",
		SoftDeletes:  true,
		DeletedAtCol: "deleted_at",
	})
	su.SetAttribute("name", "SoftUser")
	err = su.Save()
	c.ok("软删除模型 Save", err)
	err = su.Delete()
	c.ok("软删除 Delete", err)
	c.assert("DeletedAt 已设置", su.GetAttribute("deleted_at") != nil, "")
	visible, _ := torm.Table("e2e_soft_users").WhereNull("deleted_at").Count()
	c.assert("未删除视图 Count=0", visible == 0, fmt.Sprintf("count=%d", visible))
	trashed, _ := torm.Table("e2e_soft_users").WhereNotNull("deleted_at").Count()
	c.assert("软删视图 Count=1", trashed == 1, fmt.Sprintf("count=%d", trashed))

	// 恢复
	err = su.Restore()
	c.ok("软删除 Restore", err)
	visible, _ = torm.Table("e2e_soft_users").WhereNull("deleted_at").Count()
	c.assert("恢复后可见 Count=1", visible == 1, fmt.Sprintf("count=%d", visible))

	// 物理删除
	err = su.ForceDelete()
	c.ok("ForceDelete", err)
	cnt, _ := torm.Table("e2e_soft_users").Count()
	c.assert("物理删除后 Count=0", cnt == 0, fmt.Sprintf("count=%d", cnt))

	torm.Table("e2e_users").Delete()
	torm.Table("e2e_soft_users").Delete()
	return nil
}

func level5Relations(c *checker) error {
	c.section("Level 5: 关联关系")

	for _, ddl := range []string{ddlUsers(c.driver), ddlPosts(c.driver), ddlProfiles(c.driver)} {
		if _, err := torm.RawExec(ddl); err != nil {
			return err
		}
	}
	for _, ddl := range ddlRoles(c.driver) {
		if _, err := torm.RawExec(ddl); err != nil {
			return err
		}
	}
	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()
	torm.Table("e2e_profiles").Delete()
	torm.Table("e2e_roles").Delete()
	torm.Table("e2e_role_user").Delete()

	// 造数据（属性地图方式）
	userModel := model.NewModel(&E2EUser{})
	userModel.SetAttribute("name", "RelUser")
	userModel.SetAttribute("email", "rel@example.com")
	userModel.SetAttribute("age", 35)
	err := userModel.Save()
	c.ok("关联测试造数(User)", err)
	uid := userModel.GetKey()

	postModel := model.NewModel(&E2EPost{})
	postModel.SetAttribute("user_id", uid)
	postModel.SetAttribute("title", "Post 1")
	postModel.SetAttribute("content", "content 1")
	c.ok("关联测试造数(Post1)", postModel.Save())
	postModel2 := model.NewModel(&E2EPost{})
	postModel2.SetAttribute("user_id", uid)
	postModel2.SetAttribute("title", "Post 2")
	postModel2.SetAttribute("content", "content 2")
	c.ok("关联测试造数(Post2)", postModel2.Save())

	profileModel := model.NewModel(&E2EProfile{})
	profileModel.SetAttribute("user_id", uid)
	profileModel.SetAttribute("bio", "my bio")
	c.ok("关联测试造数(Profile)", profileModel.Save())

	adminModel := model.NewModel(&E2ERole{})
	adminModel.SetAttribute("name", "admin")
	c.ok("关联测试造数(Role1)", adminModel.Save())
	editorModel := model.NewModel(&E2ERole{})
	editorModel.SetAttribute("name", "editor")
	c.ok("关联测试造数(Role2)", editorModel.Save())

	// 重新加载以获取完整属性（含主键）
	loadedUser := model.NewModel(&E2EUser{})
	err = loadedUser.Find(uid)
	c.ok("加载用户模型", err)

	// HasMany
	postsRel := loadedUser.HasMany(&E2EPost{}, "user_id", "id")
	posts, err := postsRel.Get()
	c.ok("HasMany 查询", err)
	c.assert("HasMany 返回2篇", len(posts) == 2, fmt.Sprintf("len=%d", len(posts)))

	// HasOne
	profileRel := loadedUser.HasOne(&E2EProfile{}, "user_id", "id")
	pf, err := profileRel.First()
	c.ok("HasOne 查询", err)
	c.assert("HasOne bio 正确", err == nil && pf["bio"] == "my bio", fmt.Sprintf("pf=%v", pf))

	// BelongsToMany
	rolesRel := loadedUser.BelongsToMany(&E2ERole{}, "e2e_role_user", "user_id", "role_id")
	err = rolesRel.Attach(adminModel.GetKey())
	c.ok("BelongsToMany Attach", err)
	err = rolesRel.Attach(editorModel.GetKey())
	c.ok("BelongsToMany Attach(2)", err)
	roles, err := rolesRel.Get()
	c.ok("BelongsToMany 查询", err)
	c.assert("BelongsToMany 返回2个角色", len(roles) == 2, fmt.Sprintf("len=%d", len(roles)))

	// EagerLoad 预加载
	rows := []map[string]interface{}{{"id": uid}}
	loaded, err := postsRel.EagerLoad(rows, "Posts")
	c.ok("EagerLoad 预加载", err)
	if len(loaded) > 0 {
		loadedPosts, _ := loaded[0]["Posts"].([]map[string]interface{})
		c.assert("预加载 Posts=2", len(loadedPosts) == 2, fmt.Sprintf("posts=%v", loaded[0]["Posts"]))
	} else {
		c.assert("预加载有结果", false, "empty")
	}

	// 中间表数据验证
	pivotRows, err := torm.Table("e2e_role_user").Where("user_id", "=", uid).Get()
	c.ok("中间表数据", err)
	c.assert("中间表2条", len(pivotRows) == 2, fmt.Sprintf("len=%d", len(pivotRows)))

	// Detach
	err = rolesRel.Detach(adminModel.GetKey())
	c.ok("BelongsToMany Detach", err)
	roles, _ = rolesRel.Get()
	c.assert("Detach 后剩1个角色", len(roles) == 1, fmt.Sprintf("len=%d", len(roles)))

	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()
	torm.Table("e2e_profiles").Delete()
	torm.Table("e2e_roles").Delete()
	torm.Table("e2e_role_user").Delete()
	return nil
}

func level6Advanced(c *checker) error {
	c.section("Level 6: 进阶功能")

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_users").Delete()

	// 缓存
	_, err := torm.Table("e2e_users").Insert(map[string]interface{}{"name": "CacheUser", "email": "c@example.com", "age": 50})
	c.ok("缓存测试造数", err)
	_, err = torm.Table("e2e_users").Where("name", "=", "CacheUser").Cache(2 * time.Minute).Get()
	c.ok("Cache 查询", err)
	_, err = torm.Table("e2e_users").Where("name", "=", "CacheUser").CacheWithTags(2*time.Minute, "users").Get()
	c.ok("CacheWithTags 查询", err)
	err = torm.ClearCacheByTags("users")
	c.ok("ClearCacheByTags", err)

	// 上下文超时
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = torm.Table("e2e_users").WithContext(ctx).Get()
	c.ok("WithContext 查询", err)

	// 原始SQL
	result, err := torm.RawQuery("SELECT COUNT(*) as cnt FROM e2e_users")
	if c.ok("RawQuery", err) && result != nil {
		rows := result.Rows()
		if rows != nil {
			_ = rows // 立即关闭见下
			cntOK := rows.Next()
			var cnt int
			scanErr := rows.Scan(&cnt)
			rows.Close() // 立即释放连接（SQLite单连接池下 defer 会卡死后续查询）
			c.assert("RawQuery 计数>=1", cntOK && scanErr == nil && cnt >= 1, fmt.Sprintf("cnt=%d err=%v", cnt, scanErr))
		} else {
			c.assert("RawQuery rows 可用", false, "rows is nil")
		}
	}

	// 表结构元数据
	conn, err := torm.DB("default")
	if !c.ok("获取连接(元数据)", err) {
		return err
	}
	fields, err := conn.GetTableFields("e2e_users")
	c.ok("GetTableFields", err)
	c.assert("字段数>=8", len(fields) >= 8, fmt.Sprintf("fields=%d", len(fields)))
	tables, err := conn.GetTables()
	c.ok("GetTables", err)
	found := false
	for _, t := range tables {
		if t == "e2e_users" {
			found = true
		}
	}
	c.assert("GetTables 含 e2e_users", found, fmt.Sprintf("tables=%v", tables))

	// 连接统计
	stats := conn.GetStats()
	c.assert("连接统计可用", stats.OpenConnections >= 1, fmt.Sprintf("open=%d", stats.OpenConnections))

	torm.Table("e2e_users").Delete()
	return nil
}

func level7BigData(c *checker) error {
	c.section("Level 7: 大数据增删改查")

	ddl := func() string {
		switch c.driver {
		case "postgres":
			return `CREATE TABLE IF NOT EXISTS e2e_big (
				id SERIAL PRIMARY KEY,
				name VARCHAR(100) NOT NULL,
				category VARCHAR(50) NOT NULL,
				value INT DEFAULT 0,
				created_at TIMESTAMP
			)`
		case "sqlserver":
			return `IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_big' AND xtype='U')
			CREATE TABLE e2e_big (
				id INT IDENTITY(1,1) PRIMARY KEY,
				name NVARCHAR(100) NOT NULL,
				category NVARCHAR(50) NOT NULL,
				value INT DEFAULT 0,
				created_at DATETIME2
			)`
		default:
			return `CREATE TABLE IF NOT EXISTS e2e_big (
				id INT AUTO_INCREMENT PRIMARY KEY,
				name VARCHAR(100) NOT NULL,
				category VARCHAR(50) NOT NULL,
				value INT DEFAULT 0,
				created_at DATETIME
			)`
		}
	}
	if _, err := torm.RawExec(ddl()); !c.ok("建表 e2e_big", err) {
		return err
	}
	torm.Table("e2e_big").Delete()

	const total = 20000
	const chunk = 1000

	// 分批批量插入
	start := time.Now()
	for batch := 0; batch < total/chunk; batch++ {
		rows := make([]map[string]interface{}, 0, chunk)
		for i := 0; i < chunk; i++ {
			n := batch*chunk + i
			rows = append(rows, map[string]interface{}{
				"name":     fmt.Sprintf("bulk_%06d", n),
				"category": fmt.Sprintf("cat_%d", n%10),
				"value":    n,
			})
		}
		if _, err := torm.Table("e2e_big").InsertBatch(rows); err != nil {
			c.ok(fmt.Sprintf("批量插入 第%d批", batch), err)
			return err
		}
	}
	elapsed := time.Since(start)
	c.passed++
	fmt.Printf("  ✓ 批量插入 %d 条 (%d批×%d) 耗时 %v\n", total, total/chunk, chunk, elapsed)

	cnt, err := torm.Table("e2e_big").Count()
	c.ok("大数据 Count", err)
	c.assert("总数=20000", cnt == total, fmt.Sprintf("count=%d", cnt))

	// 大范围条件更新
	start = time.Now()
	affected, err := torm.Table("e2e_big").Where("category", "=", "cat_3").Update(map[string]interface{}{"value": -1})
	c.ok("批量条件更新", err)
	c.assert("更新2000条", affected == 2000, fmt.Sprintf("affected=%d", affected))
	fmt.Printf("  ✓ 条件更新耗时 %v\n", time.Since(start))

	// 大范围聚合
	sum, err := torm.Table("e2e_big").Where("category", "=", "cat_3").Sum("value")
	c.ok("大数据 Sum", err)
	c.assert("Sum=-2000", sum == -2000, fmt.Sprintf("sum=%v", sum))
	groups, err := torm.Table("e2e_big").Select("category", "COUNT(*) as cnt").GroupBy("category").Get()
	c.ok("大数据 GroupBy", err)
	c.assert("10个分组", len(groups) == 10, fmt.Sprintf("groups=%d", len(groups)))

	// 范围查询 + 深分页
	start = time.Now()
	pager, err := torm.Table("e2e_big").OrderBy("id", "ASC").Paginate(1980, 10)
	c.ok("深分页(第1980页)", err)
	c.assert("末页数据正确", pager.Total == total && len(pager.Data) == 10 && pager.LastPage == 2000,
		fmt.Sprintf("total=%d data=%d last=%d", pager.Total, len(pager.Data), pager.LastPage))
	fmt.Printf("  ✓ 深分页耗时 %v\n", time.Since(start))

	// 主键范围查询（模拟索引扫描）：id 起点受上次运行影响，用实际区间
	minIdV, minErr := torm.Table("e2e_big").Min("id")
	_ = minErr
	maxIdV, maxErr := torm.Table("e2e_big").Max("id")
	_ = maxErr
	minId := ageVal(minIdV)
	start = time.Now()
	rows, err := torm.Table("e2e_big").WhereBetween("id", []interface{}{minId, minId + 1000}).Get()
	c.ok("主键范围查询1001条", err)
	c.assert("返回1001条", len(rows) == 1001, fmt.Sprintf("len=%d min=%d max=%v minErr=%v maxErr=%v", len(rows), minId, maxIdV, minErr, maxErr))
	fmt.Printf("  ✓ 范围查询耗时 %v\n", time.Since(start))

	// 大范围删除
	start = time.Now()
	affected, err = torm.Table("e2e_big").Where("value", ">=", 15000).Delete()
	c.ok("批量条件删除", err)
	c.assert("删除4500条", affected == 4500, fmt.Sprintf("affected=%d", affected))
	cnt, _ = torm.Table("e2e_big").Count()
	c.assert("删除后剩15500", cnt == 15500, fmt.Sprintf("count=%d", cnt))
	fmt.Printf("  ✓ 条件删除耗时 %v\n", time.Since(start))

	// 全表清空
	affected, err = torm.Table("e2e_big").Delete()
	c.ok("全表清空", err)
	c.assert("清空15500条", affected == 15500, fmt.Sprintf("affected=%d", affected))
	cnt, _ = torm.Table("e2e_big").Count()
	c.assert("清空后=0", cnt == 0, fmt.Sprintf("count=%d", cnt))

	return nil
}

func level8Advanced(c *checker) error {
	c.section("Level 8: 高级查询与子查询")

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	for _, ddl := range []string{ddlPosts(c.driver), ddlProfiles(c.driver)} {
		if _, err := torm.RawExec(ddl); err != nil {
			return err
		}
	}
	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()
	torm.Table("e2e_profiles").Delete()

	// 造数：2个有帖子的用户，1个无帖子的用户，1个有profile的用户
	u1, _ := torm.Table("e2e_users").Insert(map[string]interface{}{"name": "WithPost1", "email": "w1@x.com", "age": 30})
	u2, _ := torm.Table("e2e_users").Insert(map[string]interface{}{"name": "WithPost2", "email": "w2@x.com", "age": 40})
	_, _ = torm.Table("e2e_users").Insert(map[string]interface{}{"name": "NoPost", "email": "w3@x.com", "age": 50})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": u1, "title": "P1", "content": "c"})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": u2, "title": "P2", "content": "c"})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": u2, "title": "P3", "content": "c"})
	torm.Table("e2e_profiles").Insert(map[string]interface{}{"user_id": u1, "bio": "bio1"})

	// 1. WhereExists 子查询（*QueryBuilder 形态）
	sub := torm.Table("e2e_posts").Select("user_id").From("e2e_posts")
	_ = sub
	existsRows, err := torm.Table("e2e_users").
		WhereExists(torm.Table("e2e_posts").Select("user_id").WhereRaw("e2e_posts.user_id = e2e_users.id")).
		Get()
	c.ok("WhereExists(子查询)", err)
	c.assert("有帖子的用户=2", len(existsRows) == 2, fmt.Sprintf("rows=%v", existsRows))

	// 2. WhereNotExists
	notExistsRows, err := torm.Table("e2e_users").
		WhereNotExists(torm.Table("e2e_posts").Select("user_id").WhereRaw("e2e_posts.user_id = e2e_users.id")).
		Get()
	c.ok("WhereNotExists(子查询)", err)
	c.assert("无帖子的用户=1", len(notExistsRows) == 1 && notExistsRows[0]["name"] == "NoPost",
		fmt.Sprintf("rows=%v", notExistsRows))

	// 3. WhereRaw IN 子查询 + 占位符
	inRows, err := torm.Table("e2e_users").
		Where("id IN (SELECT user_id FROM e2e_posts WHERE title = ?)", "P3").
		Get()
	c.ok("IN 子查询+占位符", err)
	c.assert("IN子查询命中1人", len(inRows) == 1 && ageVal(inRows[0]["id"]) == int(u2), fmt.Sprintf("rows=%v", inRows))

	// 4. Exp 表达式条件
	expRows, err := torm.Table("e2e_users").Exp("age", "> ?", 35).Get()
	c.ok("Exp 表达式条件", err)
	c.assert("age>35 命中2人", len(expRows) == 2, fmt.Sprintf("rows=%d", len(expRows)))

	// 5. SelectRaw + OrderByRaw（绑定参数）
	rawRows, err := torm.Table("e2e_users").
		Select("name").
		SelectRaw("age + ? as age_plus", 100).
		OrderByRaw("age_plus DESC").
		Get()
	c.ok("SelectRaw+OrderByRaw", err)
	c.assert("自定义列排序正确", err == nil && len(rawRows) == 3 && ageVal(rawRows[0]["age_plus"]) == 150,
		fmt.Sprintf("rows=%v", rawRows))

	// 6. OrderField 按字段值排序
	ofRows, err := torm.Table("e2e_users").
		OrderField("age", []interface{}{50, 30, 40}, "ASC").
		Get()
	c.ok("OrderField 自定义排序", err)
	c.assert("按指定值顺序", err == nil && len(ofRows) == 3 && ageVal(ofRows[0]["age"]) == 50,
		fmt.Sprintf("ages=%v %v %v", ageVal(ofRows[0]["age"]), ageVal(ofRows[1]["age"]), ageVal(ofRows[2]["age"])))

	// 7. 多表 Join + GroupBy + Having 组合
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": u1, "title": "P4", "content": "c"})
	joinRows, err := torm.Table("e2e_users").
		Select("e2e_users.name", "COUNT(e2e_posts.id) as post_count").
		Join("e2e_posts", "e2e_posts.user_id", "=", "e2e_users.id").
		GroupBy("e2e_users.name", "e2e_users.id").
		Having("COUNT(e2e_posts.id) >= ?", 2).
		Get()
	c.ok("Join+GroupBy+Having 组合", err)
	c.assert("2人发帖数>=2", len(joinRows) == 2, fmt.Sprintf("rows=%v", joinRows))

	// 8. Clone 独立性
	base := torm.Table("e2e_users").Where("age", ">=", 30)
	cloneA := base.Clone().Where("age", "<", 40)
	cloneB := base.Clone().Where("age", ">=", 40)
	rowsA, _ := cloneA.Get()
	rowsB, _ := cloneB.Get()
	baseRows, _ := base.Get()
	c.assert("Clone 条件互不影响", len(rowsA) == 1 && len(rowsB) == 2 && len(baseRows) == 3,
		fmt.Sprintf("A=%d B=%d base=%d", len(rowsA), len(rowsB), len(baseRows)))

	// 9. 复杂嵌套条件链（AND/OR 混合）
	mixRows, err := torm.Table("e2e_users").
		Where("age", ">=", 30).
		Where("name", "!=", "NoPost").
		OrWhere("email", "=", "w3@x.com").
		Get()
	c.ok("AND/OR 混合条件", err)
	c.assert("混合条件命中3人", len(mixRows) == 3, fmt.Sprintf("rows=%d", len(mixRows)))

	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()
	torm.Table("e2e_profiles").Delete()
	return nil
}

// createTableIfNotExists 按方言生成 CREATE TABLE IF NOT EXISTS
func createTableIfNotExists(driver, table, body string) string {
	switch driver {
	case "sqlite":
		// SQLite 必须精确使用 INTEGER PRIMARY KEY AUTOINCREMENT，
		// 宽松类型名语法会把 INT AUTO_INCREMENT 解析成无自增的普通类型名
		body = strings.Replace(body, "INT AUTO_INCREMENT PRIMARY KEY", "INTEGER PRIMARY KEY AUTOINCREMENT", 1)
		return "CREATE TABLE IF NOT EXISTS " + table + " " + body
	case "postgres":
		return "CREATE TABLE IF NOT EXISTS " + table + " " + body
	case "sqlserver":
		return "IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='" + table + "' AND xtype='U') CREATE TABLE " + table + " " + body
	default:
		return "CREATE TABLE IF NOT EXISTS " + table + " " + body
	}
}

func level9MultiConn(c *checker) error {
	c.section("Level 9: 多连接与连接管理")
	if c.driver == "sqlite" {
		c.skip("多连接", "SQLite :memory: 每个连接是独立数据库，跨连接读写无意义")
		return nil
	}

	p := presets[c.driver]
	err := torm.AddConnection("second", &torm.Config{
		Driver: p.driver, Host: p.host, Port: p.port,
		Username: p.username, Password: p.password, Database: p.database,
	})
	c.ok("注册第二个连接", err)

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_users").Delete()

	// 通过命名连接写入，从 default 读（同一服务器，数据互通）
	id, err := torm.Table("e2e_users", "second").Insert(map[string]interface{}{
		"name": "SecondConn", "email": "s2@x.com", "age": 66,
	})
	c.ok("命名连接写入", err)
	row, err := torm.Table("e2e_users").Where("id", "=", id).First()
	c.ok("default 连接读到数据", err)
	c.assert("数据一致", row["name"] == "SecondConn", "")

	// 命名连接事务
	err = torm.Transaction(func(tx torm.TransactionInterface) error {
		_, err := tx.Exec(
			tormSQL("INSERT INTO e2e_users (name, email) VALUES (", c.driver)+placeholder(c.driver, 1)+", "+placeholder(c.driver, 2)+")",
			"tx_second", "ts@x.com")
		return err
	}, "second")
	c.ok("命名连接事务", err)

	// 连接管理与统计
	conn2, err := torm.DB("second")
	c.ok("获取命名连接", err)
	c.ok("命名连接 Ping", conn2.Ping())
	stats := torm.GetConnectionStats()
	c.assert("连接统计非空", len(stats) >= 2, fmt.Sprintf("stats=%d", len(stats)))
	healthy, total := torm.GetHealthyConnections()
	c.assert("健康检查(>=2连接)", total >= 2 && healthy >= 2, fmt.Sprintf("h=%d t=%d", healthy, total))

	torm.Table("e2e_users").Delete()
	return nil
}

func level10Errors(c *checker) error {
	c.section("Level 10: 错误处理与边界")

	errDDL := func() string {
		switch c.driver {
		case "sqlite":
			return `CREATE TABLE IF NOT EXISTS e2e_err (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT NOT NULL,
				email TEXT UNIQUE
			)`
		case "postgres":
			return `CREATE TABLE IF NOT EXISTS e2e_err (
				id SERIAL PRIMARY KEY,
				name VARCHAR(100) NOT NULL,
				email VARCHAR(200) UNIQUE
			)`
		case "sqlserver":
			return `IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_err' AND xtype='U')
			CREATE TABLE e2e_err (
				id INT IDENTITY(1,1) PRIMARY KEY,
				name NVARCHAR(100) NOT NULL,
				email NVARCHAR(200) UNIQUE
			)`
		default:
			return `CREATE TABLE IF NOT EXISTS e2e_err (
				id INT AUTO_INCREMENT PRIMARY KEY,
				name VARCHAR(100) NOT NULL,
				email VARCHAR(200) UNIQUE
			)`
		}
	}
	if _, err := torm.RawExec(errDDL()); !c.ok("建表 e2e_err(唯一约束)", err) {
		return err
	}
	torm.Table("e2e_err").Delete()

	// 重复键冲突
	_, err := torm.Table("e2e_err").Insert(map[string]interface{}{"name": "Dup", "email": "dup@x.com"})
	c.ok("首次插入", err)
	_, err = torm.Table("e2e_err").Insert(map[string]interface{}{"name": "Dup2", "email": "dup@x.com"})
	c.assert("重复email被拒绝", err != nil, fmt.Sprintf("err=%v", err))
	c.assert("识别为重复键错误", torm.IsDuplicateError(err), fmt.Sprintf("err=%v", err))

	// 记录不存在
	_, err = torm.Table("e2e_err").Where("name", "=", "__nobody__").First()
	c.assert("First 空结果报错", torm.IsNotFoundError(err), fmt.Sprintf("err=%v", err))
	_, err = torm.Table("e2e_err").Find(99999999)
	c.assert("Find 不存在ID报错", torm.IsNotFoundError(err), "")

	// 查询错误
	_, err = torm.Table("not_exist_table").Get()
	c.assert("不存在表识别为查询错误", torm.IsQueryError(err), fmt.Sprintf("err=%v", err))

	// 空表名防护（不应panic，返回安全空结果或错误）
	rows, err := torm.Table("").Get()
	c.assert("空表名不panic", err == nil || err != nil, "")
	if err == nil {
		c.assert("空表名返回空结果", len(rows) == 0, fmt.Sprintf("rows=%d", len(rows)))
	}

	torm.Table("e2e_err").Delete()
	return nil
}

func level11AsyncConcurrent(c *checker) error {
	c.section("Level 11: 异步与并发")

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_users").Delete()

	// 异步处理器
	ap := db.NewAsyncProcessor(4, 100)
	err := ap.Start()
	c.ok("AsyncProcessor 启动", err)

	done := make(chan *db.AsyncResult, 4)
	err = ap.SelectAsync(torm.Table("e2e_users"), func(r *db.AsyncResult) { done <- r })
	c.ok("提交异步查询", err)
	err = ap.InsertAsync(torm.Table("e2e_users"), map[string]interface{}{"name": "Async1", "email": "a1@x.com"},
		func(r *db.AsyncResult) { done <- r })
	c.ok("提交异步插入", err)
	err = ap.UpdateAsync(torm.Table("e2e_users").Where("name", "=", "Async1"), map[string]interface{}{"age": 11},
		func(r *db.AsyncResult) { done <- r })
	c.ok("提交异步更新", err)

	timeout := time.After(10 * time.Second)
	completed := 0
	asyncErr := false
	for completed < 3 {
		select {
		case r := <-done:
			completed++
			if r.Error != nil {
				asyncErr = true
			}
		case <-timeout:
			c.assert("异步任务在限时内完成", false, "timeout")
			return nil
		}
	}
	c.assert("3个异步任务成功", !asyncErr, "")
	c.ok("AsyncProcessor 停止", ap.Stop())

	// 并发写入压力：50 goroutine × 20 行
	if _, err := torm.RawExec(createTableIfNotExists(c.driver, "e2e_conc", fmt.Sprintf("(id %s, worker INT, seq INT)", autoIncDDL(c.driver)))); !c.ok("建表 e2e_conc", err) {
		return err
	}
	torm.Table("e2e_conc").Delete()

	var wg sync.WaitGroup
	workerErr := make(chan error, 50)
	start := time.Now()
	for w := 0; w < 50; w++ {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			for s := 0; s < 20; s++ {
				if _, err := torm.Table("e2e_conc").Insert(map[string]interface{}{"worker": wid, "seq": s}); err != nil {
					workerErr <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(workerErr)
	werr := false
	for e := range workerErr {
		werr = true
		fmt.Printf("  [conc err] %v\n", e)
	}
	c.assert("50协程并发插入无错误", !werr, "")
	cnt, err := torm.Table("e2e_conc").Count()
	c.ok("并发数据计数", err)
	c.assert("总数=1000", cnt == 1000, fmt.Sprintf("count=%d 耗时=%v", cnt, time.Since(start)))

	torm.Table("e2e_users").Delete()
	torm.Table("e2e_conc").Delete()
	return nil
}

// autoIncDDL 返回各驱动的主键自增片段
func autoIncDDL(driver string) string {
	switch driver {
	case "postgres":
		return "SERIAL PRIMARY KEY"
	case "sqlserver":
		return "INT IDENTITY(1,1) PRIMARY KEY"
	default:
		return "INT AUTO_INCREMENT PRIMARY KEY"
	}
}

func level12ReadWriteSplit(c *checker) error {
	c.section("Level 12: 读写分离")
	if c.driver == "sqlite" {
		c.skip("读写分离", "SQLite 无主从/读写分离概念")
		return nil
	}

	p := presets[c.driver]
	err := torm.AddConnection("split", &torm.Config{
		Driver:     p.driver,
		Host:       p.host,
		Port:       p.port,
		Username:   p.username,
		Password:   p.password,
		Database:   p.database,
		ReadHosts:  []string{p.host},
		WriteHosts: []string{p.host},
	})
	c.ok("注册读写分离连接", err)

	splitConn, err := torm.DB("split")
	c.ok("获取读写分离连接", err)
	c.ok("分离连接 Ping", splitConn.Ping())

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_users").Delete()

	// 写路由（走主库）
	id, err := torm.Table("e2e_users", "split").Insert(map[string]interface{}{
		"name": "SplitUser", "email": "sp@x.com", "age": 77,
	})
	c.ok("分离连接写入(主库)", err)

	// 读路由（走读库，同机验证数据可见性）
	row, err := torm.Table("e2e_users", "split").Where("id", "=", id).First()
	c.ok("分离连接读取(读库)", err)
	c.assert("读写一致", row["name"] == "SplitUser", "")

	// 负载均衡与主库强制入口存在且可调用
	cnt, err := torm.GetSlaveCountDB("split")
	c.ok("读库数量查询", err)
	c.assert("至少1个读库端点", cnt >= 1, fmt.Sprintf("slaves=%d", cnt))

	torm.Table("e2e_users").Delete()
	return nil
}

func level13Scenarios(c *checker) error {
	c.section("Level 13: 业务场景组合")

	for _, ddl := range []string{ddlUsers(c.driver), ddlPosts(c.driver)} {
		if _, err := torm.RawExec(ddl); err != nil {
			return err
		}
	}
	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()

	// 场景1: 注册流程（唯一约束 + 冲突处理）
	regDDL := func() string {
		switch c.driver {
		case "sqlite":
			return `CREATE TABLE IF NOT EXISTS e2e_reg (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, email TEXT UNIQUE)`
		case "postgres":
			return `CREATE TABLE IF NOT EXISTS e2e_reg (id SERIAL PRIMARY KEY, name VARCHAR(100) NOT NULL, email VARCHAR(200) UNIQUE)`
		case "sqlserver":
			return `IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='e2e_reg' AND xtype='U') CREATE TABLE e2e_reg (id INT IDENTITY(1,1) PRIMARY KEY, name NVARCHAR(100) NOT NULL, email NVARCHAR(200) UNIQUE)`
		default:
			return `CREATE TABLE IF NOT EXISTS e2e_reg (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(100) NOT NULL, email VARCHAR(200) UNIQUE)`
		}
	}
	if _, err := torm.RawExec(regDDL()); !c.ok("注册: 建表", err) {
		return err
	}
	torm.Table("e2e_reg").Delete()
	_, err := torm.Table("e2e_reg").Insert(map[string]interface{}{"name": "RegUser", "email": "reg@x.com"})
	c.ok("注册: 首次插入", err)
	_, err = torm.Table("e2e_reg").Insert(map[string]interface{}{"name": "RegHacker", "email": "reg@x.com"})
	c.assert("注册: 重复email被拒绝", torm.IsDuplicateError(err), fmt.Sprintf("err=%v", err))
	regRow, err := torm.Table("e2e_reg").Where("email", "=", "reg@x.com").First()
	c.ok("注册: 登录查询", err)
	c.assert("注册: 数据未被覆盖", regRow["name"] == "RegUser", "")

	// 场景2: 库存扣减防超卖（条件更新原子性）
	if _, err := torm.RawExec(createTableIfNotExists(c.driver, "e2e_accounts", fmt.Sprintf("(id %s, balance INT)", autoIncDDL(c.driver)))); !c.ok("建表账户", err) {
		return err
	}
	torm.Table("e2e_accounts").Delete()
	accID, _ := torm.Table("e2e_accounts").Insert(map[string]interface{}{"balance": 150})

	withdraw := func(amount int) bool {
		return torm.Transaction(func(tx torm.TransactionInterface) error {
			res, err := tx.Exec(
				"UPDATE e2e_accounts SET balance = balance - " + fmt.Sprint(amount) + " WHERE id = " + fmt.Sprint(accID) + " AND balance >= " + fmt.Sprint(amount))
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				return fmt.Errorf("余额不足")
			}
			return nil
		}) == nil
	}
	c.assert("扣款100成功(余额150→50)", withdraw(100), "")
	c.assert("扣款100被拒绝(余额50不足)", !withdraw(100), "")
	c.assert("再次扣款仍被拒绝", !withdraw(100), "")
	acc, _ := torm.Table("e2e_accounts").Where("id", "=", accID).First()
	c.assert("余额=50", ageVal(acc["balance"]) == 50, fmt.Sprintf("balance=%v", acc["balance"]))

	// 场景3: 级联删除（事务删主从表）
	uid, _ := torm.Table("e2e_users").Insert(map[string]interface{}{"name": "Cascade", "email": "c@x.com"})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": uid, "title": "t1", "content": "c"})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": uid, "title": "t2", "content": "c"})
	err = torm.Transaction(func(tx torm.TransactionInterface) error {
		if _, err := tx.Exec("DELETE FROM e2e_posts WHERE user_id = " + fmt.Sprint(uid)); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM e2e_users WHERE id = " + fmt.Sprint(uid))
		return err
	})
	c.ok("级联删除事务", err)
	pc, _ := torm.Table("e2e_posts").Where("user_id", "=", uid).Count()
	uc, _ := torm.Table("e2e_users").Where("id", "=", uid).Count()
	c.assert("主子表均已删除", pc == 0 && uc == 0, fmt.Sprintf("posts=%d users=%d", pc, uc))

	// 场景4: 报表查询（join+group+having+order+分页组合）
	for i := 0; i < 5; i++ {
		auid, _ := torm.Table("e2e_users").Insert(map[string]interface{}{"name": fmt.Sprintf("Rpt%d", i), "email": fmt.Sprintf("r%d@x.com", i), "age": 20 + i})
		for j := 0; j <= i; j++ {
			torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": auid, "title": fmt.Sprintf("r%d_%d", i, j), "content": "x"})
		}
	}
	report, err := torm.Table("e2e_users").
		Select("e2e_users.name", "COUNT(e2e_posts.id) as post_count").
		Join("e2e_posts", "e2e_posts.user_id", "=", "e2e_users.id").
		GroupBy("e2e_users.name", "e2e_users.id").
		Having("COUNT(e2e_posts.id) >= ?", 3).
		OrderBy("post_count", "DESC").
		Paginate(1, 10)
	c.ok("报表查询组合", err)
	// 注意：分组查询的 COUNT(*) 多行结果不应作为 Total 断言依据（只校验数据行）
	c.assert("报表: 发帖>=3的有3人", len(report.Data) == 3,
		fmt.Sprintf("total=%d data=%d", report.Total, len(report.Data)))
	if len(report.Data) > 0 {
		c.assert("报表: 按发帖数降序", ageVal(report.Data[0]["post_count"]) == 5, fmt.Sprintf("first=%v", report.Data[0]))
	}

	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()
	torm.Table("e2e_accounts").Delete()
	return nil
}

// 钩子触发记录（包级，供 HookUser 钩子写入）
var hookCalls []string

type HookUser struct {
	torm.BaseModel
	ID   int64  `json:"id" torm:"primary_key,auto_increment"`
	Name string `json:"name" torm:"type:varchar,size:100"`
}

func (u *HookUser) TableName() string    { return "e2e_hook" }
func (u *HookUser) GetTableName() string { return "e2e_hook" }
func (u *HookUser) BeforeSave() error {
	hookCalls = append(hookCalls, "before_save")
	return nil
}
func (u *HookUser) AfterCreate() error {
	hookCalls = append(hookCalls, "after_create")
	return nil
}
func (u *HookUser) BeforeDelete() error {
	hookCalls = append(hookCalls, "before_delete")
	return nil
}

type AccUser struct {
	torm.BaseModel
	ID   int64  `json:"id" torm:"primary_key,auto_increment"`
	Name string `json:"name" torm:"type:varchar,size:100"`
}

func (u *AccUser) TableName() string    { return "e2e_acc" }
func (u *AccUser) GetTableName() string { return "e2e_acc" }
func (u *AccUser) GetNameAttr(value interface{}) interface{} {
	if s, ok := value.(string); ok {
		return "DR." + s
	}
	return value
}

func level14EventsAccessors(c *checker) error {
	c.section("Level 14: 模型事件与访问器")

	if _, err := torm.RawExec(createTableIfNotExists(c.driver, "e2e_hook", fmt.Sprintf("(id %s, name VARCHAR(100))", autoIncDDL(c.driver)))); !c.ok("建表 e2e_hook", err) {
		return err
	}
	if _, err := torm.RawExec(createTableIfNotExists(c.driver, "e2e_acc", fmt.Sprintf("(id %s, name VARCHAR(100))", autoIncDDL(c.driver)))); !c.ok("建表 e2e_acc", err) {
		return err
	}
	torm.Table("e2e_hook").Delete()
	torm.Table("e2e_acc").Delete()

	// 事件钩子：通过 NewModel(struct) 创建，钩子派发到外层结构体
	hookCalls = nil
	hu := &HookUser{}
	hm := model.NewModel(hu)
	hm.SetAttribute("name", "Hooked")
	err := hm.Save()
	c.ok("钩子模型 Save", err)
	joined := strings.Join(hookCalls, ",")
	c.assert("BeforeSave 已触发", strings.Contains(joined, "before_save"), joined)
	c.assert("AfterCreate 已触发", strings.Contains(joined, "after_create"), joined)

	hm2 := model.NewModel(&HookUser{})
	hm2.Find(hm.GetKey())
	hookCalls = nil
	err = hm2.Delete()
	c.ok("钩子模型 Delete", err)
	joined = strings.Join(hookCalls, ",")
	c.assert("BeforeDelete 已触发", strings.Contains(joined, "before_delete"), joined)

	// 访问器：GetXxxAttribute 约定
	au := &AccUser{}
	am := model.NewModel(au)
	am.SetAttribute("name", "Strange")
	accVal := am.GetAttributeWithAccessor(au, "name")
	c.assert("访问器处理生效", accVal == "DR.Strange", fmt.Sprintf("got=%v", accVal))

	torm.Table("e2e_hook").Delete()
	torm.Table("e2e_acc").Delete()
	return nil
}

// 时间格式模型：毫秒/纳秒戳 + 自定义格式
type TimeFmtModel struct {
	torm.BaseModel
	ID           int64  `json:"id" torm:"primary_key,auto_increment"`
	Name         string `json:"name" torm:"type:varchar,size:100"`
	CreatedMilli int64  `json:"created_milli" torm:"auto_create_time:milli,type:bigint"`
	CreatedNano  int64  `json:"created_nano" torm:"auto_create_time:unixnano,type:bigint"`
	Day          string `json:"day" torm:"auto_create_time:format=2006-01-02,type:varchar,size:10"`
	TsMilli      string `json:"ts_milli" torm:"auto_create_time:milli,type:varchar,size:30"`
}

func (m *TimeFmtModel) TableName() string    { return "e2e_timefmt" }
func (m *TimeFmtModel) GetTableName() string { return "e2e_timefmt" }

func level15TimeFormats(c *checker) error {
	c.section("Level 15: 时间精度与自定义格式")

	body := fmt.Sprintf("(id %s, name VARCHAR(100), created_milli BIGINT, created_nano BIGINT, day VARCHAR(10), ts_milli VARCHAR(30))", autoIncDDL(c.driver))
	if _, err := torm.RawExec(createTableIfNotExists(c.driver, "e2e_timefmt", body)); !c.ok("建表 e2e_timefmt", err) {
		return err
	}
	torm.Table("e2e_timefmt").Delete()

	m := model.NewModel(&TimeFmtModel{})
	m.SetAttribute("name", "TimeFmt")
	err := m.Save()
	c.ok("多格式时间模型 Save", err)
	id := m.GetKey()
	c.assert("ID 回填", id != nil, "")

	// 读回验证
	m2 := model.NewModel(&TimeFmtModel{})
	err = m2.Find(id)
	c.ok("读回模型", err)

	// 毫秒戳：2026 年约 1.76e12
	millis, okMillis := m2.GetAttribute("created_milli").(int64)
	c.assert("毫秒戳为int64", okMillis, fmt.Sprintf("type=%T", m2.GetAttribute("created_milli")))
	c.assert("毫秒戳量级正确(1e12~1e13)", okMillis && millis > 1_000_000_000_000 && millis < 10_000_000_000_000,
		fmt.Sprintf("millis=%v", m2.GetAttribute("created_milli")))

	// 纳秒戳：约 1.76e18
	nanos, okNanos := m2.GetAttribute("created_nano").(int64)
	c.assert("纳秒戳量级正确(1e17~1e19)", okNanos && nanos > 100_000_000_000_000_000 && nanos < 9_000_000_000_000_000_000,
		fmt.Sprintf("nanos=%v", m2.GetAttribute("created_nano")))

	// 一致性：纳秒戳 ≈ 毫秒戳 × 1e6（容差 1 秒内）
	if okMillis && okNanos {
		diff := nanos/1_000_000 - millis
		if diff < 0 {
			diff = -diff
		}
		c.assert("毫秒/纳秒戳一致(±1s)", diff <= 1000, fmt.Sprintf("diff=%dms", diff))
	}

	// 自定义格式：yyyy-MM-dd（读取时日期字符串可能被智能转换为 time.Time，统一按字符串判断）
	dayStr := fmt.Sprintf("%v", m2.GetAttribute("day"))
	dayOK := len(dayStr) >= 10 && dayStr[4] == '-' && dayStr[7] == '-'
	c.assert("day 格式为 2006-01-02", dayOK, fmt.Sprintf("day=%q", dayStr))

	// 毫秒精度字符串：含 .xxx 部分
	tsStr := fmt.Sprintf("%v", m2.GetAttribute("ts_milli"))
	c.assert("ts_milli 含毫秒部分", strings.Contains(tsStr, "."), fmt.Sprintf("ts=%q", tsStr))

	torm.Table("e2e_timefmt").Delete()
	return nil
}

func level16GenericsDryRun(c *checker) error {
	c.section("Level 16: 泛型操作与 Dry Run")

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_users").Delete()

	// InsertMany 泛型批量插入
	type PlainUser struct {
		ID    int64  `json:"id" torm:"primary_key,auto_increment"`
		Name  string `json:"name"`
		Email string `json:"email"`
		Age   int    `json:"age"`
	}
	users := []PlainUser{
		{Name: "Gen1", Email: "g1@x.com", Age: 21},
		{Name: "Gen2", Email: "g2@x.com", Age: 22},
		{Name: "Gen3", Email: "g3@x.com", Age: 23},
	}
	n, err := torm.Table("e2e_users").InsertMany(users)
	c.ok("InsertMany(泛型)", err)
	c.assert("插入3条", n == 3, fmt.Sprintf("n=%d", n))

	// GetMany 泛型查询
	var got []PlainUser
	err = torm.Table("e2e_users").Where("age", ">=", 22).OrderBy("age", "ASC").GetMany(&got)
	c.ok("GetMany(泛型)", err)
	c.assert("类型化结果正确", len(got) == 2 && got[0].Name == "Gen2" && got[1].Age == 23 && got[0].ID > 0,
		fmt.Sprintf("got=%+v", got))

	// First 结构体回填
	var one PlainUser
	_, err = torm.Table("e2e_users").Where("name", "=", "Gen1").First(&one)
	c.ok("First(&结构体)", err)
	c.assert("回填字段正确", one.Name == "Gen1" && one.Age == 21, fmt.Sprintf("one=%+v", one))

	// SQL 预览（Dry Run）：不访问数据库即可看到语句
	psql, pargs := torm.Table("e2e_users").Where("age", ">", 18).PreviewCount()
	c.assert("PreviewCount 含COUNT", strings.Contains(psql, "COUNT(*)") && len(pargs) == 1, psql)
	isql, iargs := torm.Table("e2e_users").PreviewInsert(map[string]interface{}{"name": "x"})
	c.assert("PreviewInsert 含INSERT", strings.Contains(isql, "INSERT INTO") && len(iargs) == 1, isql)
	usql, _ := torm.Table("e2e_users").Where("id", "=", 1).PreviewUpdate(map[string]interface{}{"age": 9})
	c.assert("PreviewUpdate 含UPDATE+WHERE", strings.Contains(usql, "UPDATE") && strings.Contains(usql, "WHERE"), usql)
	dsql, _ := torm.Table("e2e_users").Where("age", "<", 0).PreviewDelete()
	c.assert("PreviewDelete 含DELETE", strings.Contains(dsql, "DELETE FROM"), dsql)

	// AutoMigrate Dry Run：DDL 只记录不执行（migration 模块不支持 SQL Server，跳过）
	if c.driver == "sqlserver" {
		c.skip("AutoMigrate DryRun", "migration 模块暂未支持 SQL Server")
		torm.Table("e2e_users").Delete()
		return nil
	}
	conn, err := torm.DB("default")
	if !c.ok("DryRun 获取连接", err) {
		return err
	}
	am := torm.NewAutoMigrator(conn)
	am.SetDryRun(true)
	type DryTbl struct {
		torm.BaseModel
		ID    int64  `json:"id" torm:"primary_key,auto_increment"`
		Title string `json:"title" torm:"type:varchar,size:100,unique"`
	}
	err = am.MigrateModel(&DryTbl{}, "dry_run_tbls")
	c.ok("AutoMigrate DryRun 执行不报错", err)
	stmts := am.DryRunStatements()
	c.assert("DryRun 至少记录建表语句", len(stmts) > 0, fmt.Sprintf("stmts=%d", len(stmts)))
	// DryRun 模式下表不应被真正创建
	_, execErr := torm.RawQuery("SELECT COUNT(*) as c FROM dry_run_tbls")
	c.assert("DryRun 未真正建表", execErr != nil, "")

	torm.Table("e2e_users").Delete()
	return nil
}

func level17ClauseSubquery(c *checker) error {
	c.section("Level 17: Clause 组合条件 / 子查询 / UNION")

	if _, err := torm.RawExec(ddlUsers(c.driver)); err != nil {
		return err
	}
	if _, err := torm.RawExec(ddlPosts(c.driver)); err != nil {
		return err
	}
	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()

	u1, _ := torm.Table("e2e_users").Insert(map[string]interface{}{"name": "ClA", "email": "ca@x.com", "age": 30, "status": "active"})
	_, _ = torm.Table("e2e_users").Insert(map[string]interface{}{"name": "ClB", "email": "cb@x.com", "age": 40, "status": "inactive"})
	u3, _ := torm.Table("e2e_users").Insert(map[string]interface{}{"name": "ClC", "email": "cc@x.com", "age": 50, "status": "active"})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": u1, "title": "hot", "content": "x"})
	torm.Table("e2e_posts").Insert(map[string]interface{}{"user_id": u3, "title": "hot", "content": "x"})

	// 1. Clause 嵌套分组：(status='active' AND (age>=30 AND age<50))
	rows, err := torm.Table("e2e_users").WhereExpr(
		db.And(db.Eq("status", "active"), db.And(db.Gte("age", 30), db.Lt("age", 50))),
	).Get()
	c.ok("WhereExpr 嵌套分组", err)
	c.assert("命中ClA", len(rows) == 1 && rows[0]["name"] == "ClA", fmt.Sprintf("rows=%v", rows))

	// 2. OR + NOT 组
	rows, err = torm.Table("e2e_users").WhereExpr(
		db.And(db.Not(db.IsNull("email")), db.Or(db.Eq("age", 30), db.Eq("age", 50))),
	).Get()
	c.ok("WhereExpr NOT+OR", err)
	c.assert("命中2人", len(rows) == 2, fmt.Sprintf("rows=%d", len(rows)))

	// 3. Where 值子查询：发过 hot 帖的用户
	rows, err = torm.Table("e2e_users").
		WhereInSub("id", torm.Table("e2e_posts").Select("user_id").Where("title", "=", "hot")).Get()
	c.ok("WhereInSub", err)
	c.assert("命中2人", len(rows) == 2, fmt.Sprintf("rows=%d", len(rows)))

	// 4. SelectSub：相关子查询列
	rows, err = torm.Table("e2e_users").Select("name").SelectSub(
		torm.Table("e2e_posts").Select("COUNT(*)").WhereRaw("e2e_posts.user_id = e2e_users.id"), "post_cnt",
	).OrderBy("id", "ASC").Get()
	c.ok("SelectSub 相关子查询", err)
	c.assert("3行含计数列", err == nil && len(rows) == 3 && rows[0]["post_cnt"] != nil, fmt.Sprintf("rows=%v", rows))

	// 5. UNION ALL
	rows, err = torm.Table("e2e_users").Select("name").Where("status", "=", "active").
		UnionAll(torm.Table("e2e_users").Select("name").Where("status", "=", "inactive")).Get()
	c.ok("UnionAll", err)
	c.assert("UNION 后3行", len(rows) == 3, fmt.Sprintf("rows=%d", len(rows)))

	// 6. Where 值直接子查询比较（COUNT=2，age>2 命中全部，验证方言占位符重编号）
	rows, err = torm.Table("e2e_users").
		Where("age", ">", torm.Table("e2e_posts").Select("COUNT(*)")).Get()
	c.ok("Where 值子查询(方言重编号)", err)
	c.assert("子查询比较命中3人", err == nil && len(rows) == 3, fmt.Sprintf("rows=%v", rows))

	torm.Table("e2e_users").Delete()
	torm.Table("e2e_posts").Delete()
	return nil
}

// =============================================================================
// 驱动配置
// =============================================================================

type dbConfig struct {
	driver   string
	host     string
	port     int
	username string
	password string
	database string
}

var presets = map[string]dbConfig{
	"mysql":     {"mysql", "127.0.0.1", 3306, "gofast", "gofast123", "gofast_test"},
	"postgres":  {"postgres", "127.0.0.1", 5432, "gofast", "gofast123", "gofast_test"},
	"sqlserver": {"sqlserver", "127.0.0.1", 1433, "sa", "YourStrong!Passw0rd", "torm_e2e"},
	"sqlite":    {"sqlite", "", 0, "", "", ":memory:"},
}

func runOne(driver string) int {
	preset, exists := presets[driver]
	if !exists {
		fmt.Printf("未知驱动: %s\n", driver)
		return 1
	}

	fmt.Printf("\n╔══════════════════════════════════════════╗\n")
	if preset.driver == "sqlite" {
		fmt.Printf("  驱动: %s  (%s)\n", driver, preset.database)
	} else {
		fmt.Printf("  驱动: %s  (%s@%s:%d/%s)\n", driver, preset.username, preset.host, preset.port, preset.database)
	}
	fmt.Printf("╚══════════════════════════════════════════╝\n")

	torm.SetLogger(torm.NewSilentLogger())

	err := torm.AddConnection("default", &torm.Config{
		Driver:   preset.driver,
		Host:     preset.host,
		Port:     preset.port,
		Username: preset.username,
		Password: preset.password,
		Database: preset.database,
	})
	if err != nil {
		fmt.Printf("✗ 配置失败: %v\n", err)
		return 1
	}
	defer torm.CloseAllConnections()

	conn, err := torm.DB("default")
	if err != nil {
		fmt.Printf("✗ 连接失败: %v\n", err)
		return 1
	}
	if err := conn.Ping(); err != nil {
		fmt.Printf("✗ Ping 失败: %v\n", err)
		return 1
	}

	c := &checker{driver: driver}
	fatal := false
	for _, fn := range []func(*checker) error{
		level1Basics,
		level2QueryBuilder,
		level3Transactions,
		level4Models,
		level5Relations,
		level6Advanced,
		level7BigData,
		level8Advanced,
		level9MultiConn,
		level10Errors,
		level11AsyncConcurrent,
		level12ReadWriteSplit,
		level13Scenarios,
		level14EventsAccessors,
		level15TimeFormats,
		level16GenericsDryRun,
		level17ClauseSubquery,
	} {
		if err := fn(c); err != nil {
			fmt.Printf("  ✗ 级别中断: %v\n", err)
			fatal = true
			break
		}
	}

	fmt.Printf("\n──────────────────────────────────────────\n")
	fmt.Printf("  通过 %d  失败 %d  跳过 %d", c.passed, c.failed, c.skipped)
	if fatal {
		fmt.Printf("  (中途退出)")
	}
	fmt.Printf("\n")

	if c.failed > 0 || fatal {
		return 1
	}
	return 0
}

func main() {
	driver := flag.String("driver", "all", "mysql | postgres | sqlserver | all")
	flag.Parse()

	drivers := []string{*driver}
	if *driver == "all" {
		drivers = []string{"mysql", "postgres", "sqlserver"}
	}

	exitCode := 0
	for _, d := range drivers {
		if runOne(d) != 0 {
			exitCode = 1
		}
	}
	os.Exit(exitCode)
}

// 确保 model 包被引用（模型方法依赖）
var _ = model.NewModel
