package db

import (
	"strings"
	"testing"
	"time"
)

type genUser struct {
	ID   int64  `json:"id" torm:"primary_key,auto_increment,column:id"`
	Name string `json:"name" torm:"type:varchar,size:100"`
	Age  int    `json:"age" torm:"type:int"`
}

func (u *genUser) TableName() string { return "gen_users" }

// setupGenTable 建内存库并建表
func setupGenTable(t *testing.T) {
	t.Helper()
	manager := NewDbManager()
	t.Cleanup(func() { manager.CloseAll() })
	if err := manager.SetConfig("gen_test", &Config{Driver: "sqlite", Database: ":memory:"}); err != nil {
		t.Fatal(err)
	}
	conn, err := manager.Connection("gen_test")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager2Default(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := RawExec(`CREATE TABLE IF NOT EXISTS gen_users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		age INTEGER DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	Table("gen_users").Delete()
}

// TestInsertManyGetMany 泛型批量插入 + 泛型查询往返
func TestInsertManyGetMany(t *testing.T) {
	setupGenTable(t)

	users := []genUser{
		{Name: "Alice", Age: 30},
		{Name: "Bob", Age: 40},
		{Name: "Carol", Age: 50},
	}
	n, err := Table("gen_users").InsertMany(users)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("InsertMany 影响行数=%d, 期望 3", n)
	}

	var dest []genUser
	if err := Table("gen_users").Where("age", ">=", 35).OrderBy("age", "ASC").GetMany(&dest); err != nil {
		t.Fatal(err)
	}
	if len(dest) != 2 || dest[0].Name != "Bob" || dest[0].Age != 40 || dest[1].Name != "Carol" {
		t.Fatalf("GetMany 结果不符: %+v", dest)
	}
	// int64 id 回填到 int64 字段
	if dest[0].ID <= 0 {
		t.Fatalf("ID 未回填: %+v", dest[0])
	}

	// []*T 形态
	var ptrs []*genUser
	if err := Table("gen_users").GetMany(&ptrs); err != nil || len(ptrs) != 3 {
		t.Fatalf("GetMany []*T: err=%v len=%d", err, len(ptrs))
	}

	// First 结构体指针回填
	var one genUser
	if _, err := Table("gen_users").Where("name", "=", "Alice").First(&one); err != nil {
		t.Fatal(err)
	}
	if one.Name != "Alice" || one.Age != 30 {
		t.Fatalf("First(&dest) 回填不符: %+v", one)
	}
}

// TestPreviewMethods SQL 预览（Dry Run）不访问数据库
func TestPreviewMethods(t *testing.T) {
	setupGenTable(t)

	qb := Table("gen_users").Where("age", ">", 18).OrderBy("id", "DESC").Limit(10)

	sql, args := qb.PreviewCount()
	if !strings.Contains(sql, "COUNT(*)") || len(args) != 1 {
		t.Errorf("PreviewCount: %s %v", sql, args)
	}

	isql, iargs := qb.PreviewInsert(map[string]interface{}{"name": "x", "age": 1})
	if !strings.HasPrefix(isql, "INSERT INTO gen_users") || len(iargs) != 2 {
		t.Errorf("PreviewInsert: %s %v", isql, iargs)
	}

	usql, uargs := qb.PreviewUpdate(map[string]interface{}{"age": 2})
	if !strings.HasPrefix(usql, "UPDATE gen_users") || !strings.Contains(usql, "WHERE") || len(uargs) != 2 {
		t.Errorf("PreviewUpdate: %s %v", usql, uargs)
	}

	dsql, dargs := qb.PreviewDelete()
	if !strings.HasPrefix(dsql, "DELETE FROM gen_users") || len(dargs) != 1 {
		t.Errorf("PreviewDelete: %s %v", dsql, dargs)
	}

	// 预览不改变原 builder 语义
	rows, err := qb.Get()
	if err != nil || len(rows) != 0 {
		t.Errorf("Preview 污染了 builder: err=%v rows=%d", err, len(rows))
	}
}

// manager2Default 让包级便捷函数走 gen_test 连接（替换默认管理器中的同名连接）
func manager2Default(conn Connection) error {
	m := DefaultManager()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connections["default"] = conn
	return nil
}

// upperString 测试用 sql.Scanner 自定义类型（大写字符串）
type upperString string

func (u *upperString) Scan(value interface{}) error {
	if value == nil {
		*u = ""
		return nil
	}
	switch s := value.(type) {
	case string:
		*u = upperString(strings.ToUpper(s))
	case []byte:
		*u = upperString(strings.ToUpper(string(s)))
	}
	return nil
}

type ptrUser struct {
	ID      int64       `json:"id" torm:"primary_key,auto_increment,column:id"`
	Name    *string     `json:"name"`
	Age     *int        `json:"age"`
	Created *time.Time  `json:"created"`
	Alias   upperString `json:"alias"`
}

func TestPointerAndScannerFields(t *testing.T) {
	setupGenTable2(t)

	name := "PtrUser"
	age := 30
	uid, err := Table("ptr_users").InsertMany([]ptrUser{{Name: &name, Age: &age, Alias: "abc"}})
	if err != nil || uid != 1 {
		t.Fatalf("InsertMany: n=%d err=%v", uid, err)
	}

	var got ptrUser
	if _, err := Table("ptr_users").Where("id", "=", 1).First(&got); err != nil {
		t.Fatal(err)
	}
	if got.Name == nil || *got.Name != "PtrUser" {
		t.Errorf("指针字段回填失败: %+v", got.Name)
	}
	if got.Age == nil || *got.Age != 30 {
		t.Errorf("*int 回填失败: %+v", got.Age)
	}
	if string(got.Alias) != "ABC" {
		t.Errorf("sql.Scanner 类型未生效: %q", got.Alias)
	}

	// NULL → 指针保持 nil
	Table("ptr_users").Insert(map[string]interface{}{"name": nil, "age": nil})
	var got2 ptrUser
	Table("ptr_users").Where("id", "=", 2).First(&got2)
	if got2.Name != nil || got2.Age != nil {
		t.Errorf("NULL 应保 nil: %+v", got2)
	}
}

func setupGenTable2(t *testing.T) {
	t.Helper()
	setupGenTable(t)
	if _, err := RawExec(`CREATE TABLE IF NOT EXISTS ptr_users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT, age INTEGER, created DATETIME, alias TEXT)`); err != nil {
		t.Fatal(err)
	}
	Table("ptr_users").Delete()
}

func TestScanModes(t *testing.T) {
	setupGenTable2(t)
	Table("ptr_users").Insert(map[string]interface{}{"name": "x", "age": 33})

	// 宽松：多余列（created/alias 无值）与未映射不报
	var u ptrUser
	if _, err := Table("ptr_users").WithScanMode(ScanLenient).Where("id", "=", 1).First(&u); err != nil {
		t.Errorf("宽松模式应忽略未映射列: %v", err)
	}

	// 严格：未映射列报错（row 含 created/alias 但... 实际行里这些列存在，结构体也有对应字段，改为制造真正未映射列）
	type slim struct {
		ID int64 `json:"id" torm:"column:id"`
	}
	var s slim
	_, err := Table("ptr_users").WithScanMode(ScanStrict).Where("id", "=", 1).First(&s)
	if err == nil || !strings.Contains(err.Error(), "无对应结构体字段") {
		t.Errorf("严格模式应报未映射列: %v", err)
	}

	// 严格：类型转换失败报错（age 是整数，塞进 *string 字段）
	type bad struct {
		ID  int64  `json:"id" torm:"column:id"`
		Age string `json:"age" torm:"column:age"`
	}
	var b bad
	_, err = Table("ptr_users").WithScanMode(ScanStrict).Where("id", "=", 1).First(&b)
	if err == nil {
		t.Errorf("严格模式应报类型转换失败")
	}

	// 宽松：同一场景静默
	var b2 bad
	if _, err := Table("ptr_users").WithScanMode(ScanLenient).Where("id", "=", 1).First(&b2); err != nil {
		t.Errorf("宽松模式不应报错: %v", err)
	}
}

func TestPluckAndFirstOrCreate(t *testing.T) {
	setupGenTable(t)
	Table("gen_users").Insert(map[string]interface{}{"name": "P1", "age": 21})
	Table("gen_users").Insert(map[string]interface{}{"name": "P2", "age": 22})

	// Pluck
	ids, err := Table("gen_users").OrderBy("id", "ASC").Pluck("id")
	if err != nil || len(ids) != 2 {
		t.Fatalf("Pluck: err=%v ids=%v", err, ids)
	}
	names, _ := Table("gen_users").Where("age", ">=", 22).Pluck("name")
	if len(names) != 1 || names[0] != "P2" {
		t.Fatalf("Pluck name: %v", names)
	}

	// FirstOrCreate：存在→返回既有
	row, created, err := Table("gen_users").Where("name", "=", "P1").FirstOrCreate(map[string]interface{}{"age": 99})
	if err != nil || created || row["name"] != "P1" || ageVal(row["age"]) != 21 {
		t.Fatalf("FirstOrCreate 已存在: err=%v created=%v row=%v", err, created, row)
	}
	// 不存在→创建（等值条件并入插入数据）
	row, created, err = Table("gen_users").Where("name", "=", "P3").FirstOrCreate(map[string]interface{}{"age": 33})
	if err != nil || !created || row["name"] != "P3" || ageVal(row["age"]) != 33 {
		t.Fatalf("FirstOrCreate 新建: err=%v created=%v row=%v", err, created, row)
	}
	cnt, _ := Table("gen_users").Count()
	if cnt != 3 {
		t.Fatalf("创建后 count=%d", cnt)
	}

	// FirstOrInit：不存在的返回未保存数据
	initRow, isNew, err := Table("gen_users").Where("name", "=", "P4").FirstOrInit(map[string]interface{}{"age": 44})
	if err != nil || !isNew || initRow["age"] != 44 {
		t.Fatalf("FirstOrInit: err=%v isNew=%v row=%v", err, isNew, initRow)
	}
	cnt, _ = Table("gen_users").Count()
	if cnt != 3 {
		t.Fatalf("FirstOrInit 不应落库 count=%d", cnt)
	}

	// 空切片 IN fail-closed
	rows, err := Table("gen_users").Where("id IN (?)", []int{}).Get()
	if err != nil || len(rows) != 0 {
		t.Fatalf("空切片应 fail-closed: err=%v rows=%d", err, len(rows))
	}
	// First/Paginate 状态不污染
	q := Table("gen_users")
	q.First()
	if q.limitCount != 0 {
		t.Fatalf("First 污染 limit: %d", q.limitCount)
	}
}

func ageVal(v interface{}) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	}
	return -1
}
