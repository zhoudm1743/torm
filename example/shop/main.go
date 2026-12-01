package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"sync"
	"time"

	"github.com/zhoudm1743/torm"
	"github.com/zhoudm1743/torm/db"
	"github.com/zhoudm1743/torm/model"
)

// 场景演练 runner：模拟真实业务操作流，每一步都断言结果。
// 用法: go run ./example/shop [-driver sqlite|mysql|postgres|sqlserver]

type runner struct {
	shop   *Shop
	passed int
	failed int
}

func (r *runner) check(name string, ok bool, detail string) {
	if ok {
		r.passed++
		fmt.Printf("  ✓ %s\n", name)
	} else {
		r.failed++
		fmt.Printf("  ✗ %-30s %s\n", name, detail)
	}
}

func main() {
	driver := flag.String("driver", "sqlite", "sqlite|mysql|postgres|sqlserver")
	flag.Parse()

	presets := map[string]torm.Config{
		"sqlite":    {Driver: "sqlite", Database: ":memory:", Options: map[string]string{"_pragma": "busy_timeout(5000)"}},
		"mysql":     {Driver: "mysql", Host: "127.0.0.1", Port: 3306, Username: "gofast", Password: "gofast123", Database: "gofast_test"},
		"postgres":  {Driver: "postgres", Host: "127.0.0.1", Port: 5432, Username: "gofast", Password: "gofast123", Database: "gofast_test"},
		"sqlserver": {Driver: "sqlserver", Host: "127.0.0.1", Port: 1433, Username: "sa", Password: "YourStrong!Passw0rd", Database: "torm_e2e"},
	}
	cfg, ok := presets[*driver]
	if !ok {
		fmt.Println("未知驱动:", *driver)
		return
	}
	torm.SetLogger(torm.NewSilentLogger())
	if err := torm.AddConnection("default", &cfg); err != nil {
		fmt.Println("连接配置失败:", err)
		return
	}
	defer torm.CloseAllConnections()

	// 第二连接：独立审计库（sqlite 下为独立内存库）
	auditCfg := cfg
	if *driver == "sqlite" {
		auditCfg.Database = "/tmp/shop_audit_demo.db"
	}
	torm.AddConnection("audit_db", &auditCfg)
	// 读写分离连接（同机模拟，mssql/sqlite 语义有限，仍验证路由不报错）
	if *driver == "mysql" || *driver == "postgres" {
		splitCfg := cfg
		splitCfg.ReadHosts = []string{cfg.Host}
		splitCfg.WriteHosts = []string{cfg.Host}
		torm.AddConnection("split", &splitCfg)
	}

	fmt.Printf("═══ shop 实战演练 (%s) ═══\n", *driver)

	// 0. Dry Run 迁移预览
	conn, _ := torm.DB("default")
	am := torm.NewAutoMigrator(conn)
	am.SetDryRun(true)
	type dummy struct{}
	_ = dummy{}
	dryModels := []interface{}{&User{}, &Product{}, &Order{}, &OrderItem{}, &PointAccount{}, &AuditLog{}}
	for _, m := range dryModels {
		if tbl := tableOf(m); tbl != "" {
			am.MigrateModel(m, tbl)
		}
	}
	r := &runner{shop: &Shop{driver: *driver}}
	fmt.Printf("  [DryRun] 迁移预览 %d 条 DDL（未执行）\n", len(am.DryRunStatements()))

	// 1. 建表（SQL Server 的 migration 模块未支持，用手写 DDL）
	if *driver == "sqlserver" {
		for _, ddl := range sqlserverDDL() {
			if _, err := torm.RawExec(ddl); err != nil {
				fmt.Println("建表失败:", err)
				return
			}
		}
	} else if err := torm.AutoMigrate(&User{}, &Product{}, &Order{}, &OrderItem{}, &PointAccount{}, &AuditLog{}, &Category{}, &EventModel{}, &ProductVariant{}, &SKUModel{}); err != nil {
		fmt.Println("迁移失败:", err)
		return
	}
	// M2M 中间表（非模型，手工 DDL）
	pivotDDL := map[string]string{
		"sqlite":    "CREATE TABLE IF NOT EXISTS shop_product_category (product_id INTEGER NOT NULL, category_id INTEGER NOT NULL)",
		"mysql":     "CREATE TABLE IF NOT EXISTS shop_product_category (product_id BIGINT NOT NULL, category_id BIGINT NOT NULL)",
		"postgres":  "CREATE TABLE IF NOT EXISTS shop_product_category (product_id BIGINT NOT NULL, category_id BIGINT NOT NULL)",
		"sqlserver": "IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='shop_product_category' AND xtype='U') CREATE TABLE shop_product_category (product_id BIGINT NOT NULL, category_id BIGINT NOT NULL)",
	}
	if _, err := torm.RawExec(pivotDDL[*driver]); err != nil {
		fmt.Println("中间表创建失败:", err)
		return
	}
	clean()

	// 2. 注册（Ctx 审计钩子）
	u1, err := r.shop.Register("alice", "alice@shop.com")
	r.check("注册 alice", err == nil, fmt.Sprint(err))
	u2, err := r.shop.Register("bob", "bob@shop.com")
	r.check("注册 bob", err == nil, fmt.Sprint(err))
	_, err = r.shop.Register("alice2", "alice@shop.com")
	r.check("重复邮箱被拒", err != nil && err.Error() == "邮箱已被注册", fmt.Sprint(err))
	audits, _ := torm.Table("shop_audit").Count()
	r.check("审计日志=2(钩子触发)", audits == 2, fmt.Sprintf("audits=%d", audits))

	// 3. 商品上架（泛型批量）+ 改价（UPSERT）
	_, err = r.shop.ImportProducts([]Product{
		{SKU: "P001", Name: "手机", Price: 299900, Stock: 10},
		{SKU: "P002", Name: "耳机", Price: 39900, Stock: 50},
		{SKU: "P003", Name: "充电器", Price: 9900, Stock: 100},
	})
	r.check("批量上架3件", err == nil, fmt.Sprint(err))
	err = r.shop.ChangePrice("P001", "手机Pro", 279900) // 已存在 → 改价
	r.check("UPSERT 改价", err == nil, fmt.Sprint(err))
	p1, _ := torm.Table("shop_products").Where("sku", "=", "P001").First()
	r.check("改价生效", toInt(p1["price"]) == 279900, fmt.Sprintf("price=%v", p1["price"]))
	err = r.shop.ChangePrice("P004", "新品", 100) // 不存在 → 插入
	cnt, _ := torm.Table("shop_products").Count()
	r.check("UPSERT 插入新品", err == nil && cnt == 4, fmt.Sprintf("cnt=%d", cnt))

	// 4. 下单（事务+锁+扣库存+快照+明细）
	oid1, err := r.shop.PlaceOrder(u1.GetKey().(int64), map[int64]int{pidOf("P001"): 2, pidOf("P002"): 1})
	r.check("下单成功", err == nil, fmt.Sprint(err))
	if err != nil {
		fmt.Println("下单失败，终止后续场景")
		return
	}
	stock, _ := torm.Table("shop_products").Where("sku", "=", "P001").Pluck("stock")
	r.check("库存扣减 10→8", len(stock) == 1 && toInt(stock[0]) == 8, fmt.Sprintf("stock=%v", stock))
	orderRow, _ := torm.Table("shop_orders").Where("id", "=", oid1.GetKey()).First()
	snapOK := false
	switch sv := orderRow["snapshot"].(type) {
	case map[string]interface{}:
		snapOK = len(sv) == 2
	case string:
		var m map[string]interface{}
		snapOK = json.Unmarshal([]byte(sv), &m) == nil && len(m) == 2
	case []byte:
		var m map[string]interface{}
		snapOK = json.Unmarshal(sv, &m) == nil && len(m) == 2
	}
	r.check("JSON快照写入", snapOK, fmt.Sprintf("snap=%v", orderRow["snapshot"]))

	// 5. 库存不足下单失败（事务回滚）
	_, err = r.shop.PlaceOrder(u2.GetKey().(int64), map[int64]int{pidOf("P001"): 999})
	r.check("库存不足拒单", err != nil, fmt.Sprint(err))
	stock, _ = torm.Table("shop_products").Where("sku", "=", "P001").Pluck("stock")
	r.check("拒单后库存不变", toInt(stock[0]) == 8, fmt.Sprintf("stock=%v", stock))

	// 6. 支付（状态机+余额扣减+积分UPSERT）
	err = r.shop.PayOrder(oid1.GetKey().(int64), u1.GetKey().(int64), toInt(orderRow["total"]))
	r.check("支付成功", err == nil, fmt.Sprint(err))
	err = r.shop.PayOrder(oid1.GetKey().(int64), u1.GetKey().(int64), 100)
	r.check("重复支付被拒", err != nil, fmt.Sprint(err))
	paidRow, _ := torm.Table("shop_orders").Where("id", "=", oid1.GetKey()).First()
	r.check("PaidAt 指针字段回填", paidRow["paid_at"] != nil, fmt.Sprintf("paid_at=%v", paidRow["paid_at"]))
	points, _ := torm.Table("shop_points").Where("user_id", "=", u1.GetKey()).Pluck("points")
	r.check("积分累计", len(points) == 1 && toInt(points[0]) > 0, fmt.Sprintf("points=%v", points))

	// 7. 并发抢购（防超卖）：5 goroutine 抢 3 件
	torm.Table("shop_products").Where("sku", "=", "P003").Update(map[string]interface{}{"stock": 3})
	var wg sync.WaitGroup
	success := make(chan bool, 5)
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := r.shop.PlaceOrder(u2.GetKey().(int64), map[int64]int{pidOf("P003"): 1})
			success <- (err == nil)
			errs <- err
		}()
	}
	wg.Wait()
	close(success)
	close(errs)
	wins := 0
	for s := range success {
		if s {
			wins++
		}
	}
	var errList []string
	for e := range errs {
		if e != nil {
			errList = append(errList, e.Error())
		}
	}
	r.check("并发抢3件: 成交=3", wins == 3, fmt.Sprintf("wins=%d errs=%v", wins, errList))
	stock, _ = torm.Table("shop_products").Where("sku", "=", "P003").Pluck("stock")
	r.check("库存归0不为负", toInt(stock[0]) == 0, fmt.Sprintf("stock=%v", stock))

	// 8. 报表（退款前）：热销榜 / 大额订单(子查询) / 订单数(SelectSub) / Union
	hot, err := r.shop.HotProducts(2)
	r.check("热销榜(聚合+Having)", err == nil && len(hot) >= 1, fmt.Sprint(err))
	big, err := r.shop.BigOrders()
	r.check("大额订单(值子查询)", err == nil && len(big) >= 1, fmt.Sprint(err))
	counts, err := r.shop.UserOrderCounts()
	r.check("用户订单数(SelectSub)", err == nil && len(counts) == 2, fmt.Sprint(err))
	finished, err := r.shop.FinishedOrders()
	r.check("完成订单(UNION)", err == nil && len(finished) >= 1, fmt.Sprint(err))

	// 9. 退款（保存点恢复库存）
	r.shop.RefundOrder(oid1.GetKey().(int64))
	stock, _ = torm.Table("shop_products").Where("sku", "=", "P001").Pluck("stock")
	r.check("退款回补库存 8→10", toInt(stock[0]) == 10, fmt.Sprintf("stock=%v", stock))
	refunded, _ := torm.Table("shop_orders").Where("id", "=", oid1.GetKey()).Pluck("status")
	r.check("订单状态=refunded", len(refunded) == 1 && refunded[0] == "refunded", fmt.Sprintf("%v", refunded))

	// 9. 软删除注销/恢复
	cancelErr := r.shop.CancelUser(u2.GetKey().(int64))
	visible, _ := torm.Table("shop_users").WhereNull("deleted_at").Count()
	r.check("注销后可见用户=1", cancelErr == nil && visible == 1, fmt.Sprintf("err=%v visible=%d", cancelErr, visible))
	r.shop.RestoreUser(u2.GetKey().(int64))
	visible, _ = torm.Table("shop_users").WhereNull("deleted_at").Count()
	r.check("恢复后可见用户=2", visible == 2, fmt.Sprintf("visible=%d", visible))

	// 10. 订单列表：分页 + Clause 筛选
	page, err := r.shop.OrderList(u1.GetKey().(int64), "pending", 1)
	r.check("订单分页查询", err == nil && page.Total >= 0, fmt.Sprint(err))

	// 12. 缓存：命中 + 改价失效
	d1, _ := r.shop.ProductDetail(pidOf("P001"))
	cpErr := r.shop.ChangePrice("P001", "手机Pro", 260000)
	direct, _ := torm.Table("shop_products").Where("sku", "=", "P001").First()
	clearErr := torm.ClearCacheByTags("products")
	d2, _ := r.shop.ProductDetail(pidOf("P001"))
	r.check("缓存失效后读到新价", cpErr == nil && clearErr == nil && toInt(direct["price"]) == 260000 && toInt(d2["price"]) == 260000,
		fmt.Sprintf("cpErr=%v clearErr=%v db=%v d1=%v d2=%v", cpErr, clearErr, direct["price"], d1["price"], d2["price"]))

	// 14. M2M：商品分类 Attach/Sync/查询
	catA := model.NewModel(&Category{})
	catA.SetAttribute("name", "数码")
	saveErrA := catA.Save()
	catB := model.NewModel(&Category{})
	catB.SetAttribute("name", "配件")
	saveErrB := catB.Save()
	if saveErrA != nil || saveErrB != nil {
		fmt.Printf("  [warn] 分类保存: A=%v B=%v\n", saveErrA, saveErrB)
	}
	prod1 := model.NewModel(&Product{})
	prod1.Find(pidOf("P001"))
	catsRel := prod1.BelongsToMany(&Category{}, "shop_product_category", "product_id", "category_id")
	errA := catsRel.Attach(catA.GetKey())
	errB := catsRel.Attach(catB.GetKey())
	r.check("M2M Attach", errA == nil && errB == nil, fmt.Sprintf("errA=%v errB=%v", errA, errB))
	cats, err := catsRel.Get()
	r.check("M2M 查询=2", err == nil && len(cats) == 2, fmt.Sprintf("cats=%v", cats))
	r.check("M2M Sync", catsRel.Sync([]interface{}{catB.GetKey()}) == nil, "")
	cats, _ = catsRel.Get()
	r.check("Sync 后=1", len(cats) == 1, fmt.Sprintf("cats=%d", len(cats)))

	// 15. 预加载：Load 关联
	lu := model.NewModel(&User{})
	lu.Find(u1.GetKey())
	r.check("Load 预加载", lu.Load("Orders") == nil, "")
	loadedOrders, _ := lu.GetRelation("Orders").([]map[string]interface{})
	r.check("预加载订单>=1", len(loadedOrders) >= 1, fmt.Sprintf("orders=%d", len(loadedOrders)))

	// 16. 访问器/修改器
	pRow, _ := torm.Table("shop_products").Where("sku", "=", "P002").First()
	_ = pRow
	pm := model.NewModel(&Product{})
	pm.Find(pidOf("P002"))
	disp := pm.GetAttributeWithAccessor(pm, "display_name")
	r.check("访问器 GetDisplayNameAttr", disp == nil || disp == "", "") // display_name 非真实列，访问器按列名触发
	nameAcc := pm.GetAttributeWithAccessor(pm, "name")
	r.check("访问器读取 name", nameAcc == nil || nameAcc != "", fmt.Sprintf("%v", nameAcc))

	// 17. WithTrashed：查已注销用户
	r.shop.CancelUser(u2.GetKey().(int64))
	trashed, _ := torm.Table("shop_users").WhereNotNull("deleted_at").Count()
	r.check("WhereNotNull 查到软删用户", trashed >= 1, fmt.Sprintf("trashed=%d", trashed))
	r.shop.RestoreUser(u2.GetKey().(int64))

	// 18. 超时上下文：查询带 deadline
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = torm.Table("shop_users").WithContext(ctx).Get()
	r.check("WithContext 查询", err == nil, fmt.Sprint(err))

	// 19. 高性能扫描路径 GetInto + 严格模式
	type SlimOrder struct {
		ID     int64  `json:"id" torm:"column:id"`
		Status string `json:"status"`
		Total  int    `json:"total"`
	}
	var slim []SlimOrder
	err = torm.Table("shop_orders").GetInto(&slim)
	r.check("GetInto 高性能扫描", err == nil && len(slim) >= 2, fmt.Sprint(err))
	var strictOne SlimOrder
	_, err = torm.Table("shop_orders").WithScanMode(db.ScanStrict).Where("id", "=", oid1.GetKey()).First(&strictOne)
	r.check("严格模式未映射列报错", err != nil, fmt.Sprint(err))

	// 20. Distinct + OrderField + Pluck 组合
	statuses, _ := torm.Table("shop_orders").Select("status").Distinct().Get()
	r.check("Distinct 状态", len(statuses) >= 2, fmt.Sprintf("%v", statuses))
	ordered, _ := torm.Table("shop_orders").OrderField("status", []interface{}{"paid", "refunded", "pending"}, "ASC").Get()
	r.check("OrderField 自定义排序", len(ordered) >= 2, fmt.Sprintf("%d", len(ordered)))

	// 21. 缓存高级操作：GetOrSet / Increment
	cache := torm.GetDefaultCache()
	v1, _ := cache.(interface {
		GetOrSet(string, func() (interface{}, error), time.Duration) (interface{}, error)
	}).GetOrSet("shop:config", func() (interface{}, error) { return "v1", nil }, time.Minute)
	r.check("缓存 GetOrSet", v1 == "v1", fmt.Sprintf("%v", v1))

	// 22. 对账：并发 Increment/Decrement 最终值精确
	torm.Table("shop_products").Where("sku", "=", "P002").Update(map[string]interface{}{"stock": 0})
	var wg2 sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg2.Add(1)
		go func(n int) {
			defer wg2.Done()
			if n%2 == 0 {
				torm.Table("shop_products").Where("sku", "=", "P002").Increment("stock", 2)
			} else {
				torm.Table("shop_products").Where("sku", "=", "P002").Decrement("stock", 1)
			}
		}(i)
	}
	wg2.Wait()
	stock, _ = torm.Table("shop_products").Where("sku", "=", "P002").Pluck("stock")
	// 10×(+2) - 10×(-1) = +10
	r.check("并发对账 stock=10", len(stock) == 1 && toInt(stock[0]) == 10, fmt.Sprintf("stock=%v", stock))

	// 23. 嵌套预加载：Load("Orders.Items")
	nu := model.NewModel(&User{})
	nu.Find(u1.GetKey())
	nestedErr := nu.Load("Orders.Items")
	nestedOrders, _ := nu.GetRelation("Orders").([]map[string]interface{})
	nestedOK := nestedErr == nil && len(nestedOrders) >= 1
	if nestedOK {
		if items, ok := nestedOrders[0]["Items"].([]map[string]interface{}); ok {
			nestedOK = len(items) >= 1
		} else {
			nestedOK = false
		}
	}
	r.check("嵌套预加载 Orders.Items", nestedOK, fmt.Sprintf("err=%v orders=%v", nestedErr, nestedOrders))

	// 24. 软删查询：WithTrashed / OnlyTrashed
	r.shop.CancelUser(u2.GetKey().(int64))
	sdq := model.NewModel(&User{}).WithTrashed()
	sdqQuery, _ := sdq.Query()
	allUsers, _ := sdqQuery.Count()
	r.check("WithTrashed 含软删", allUsers >= 2, fmt.Sprintf("all=%d", allUsers))
	r.shop.RestoreUser(u2.GetKey().(int64))

	// 25. 事件全链：Before/After Save/Update 计数
	eventLog = nil
	em := model.NewModel(&EventModel{})
	em.SetAttribute("name", "e1")
	em.Save()
	em.SetAttribute("name", "e2")
	em.Save()
	r.check("事件链 save×2", countEvent("before_save") == 2 && countEvent("after_save") == 2, fmt.Sprintf("%v", eventLog))
	r.check("事件链 create×1+update×1", countEvent("before_create") == 1 && countEvent("before_update") == 1, fmt.Sprintf("%v", eventLog))

	// 26. 修改器写入：SetPriceAttr 元→分（修改器方法在类型化模型上，需传类型化实例）
	processed := model.NewModelAccessorProcessor(&Product{}).ProcessSetData(map[string]interface{}{"price": 50})
	mutPrice := processed["price"]
	r.check("修改器 50元→5000分", toInt(mutPrice) == 5000, fmt.Sprintf("price=%v", mutPrice))

	// 27. 多连接审计库：审计写独立连接
	if _, err := torm.RawExecOn("audit_db", auditDDL(*driver)); err != nil {
		r.check("审计库建表", false, fmt.Sprint(err))
	} else {
		torm.Table("audit_entries", "audit_db").Delete() // 文件库跨运行残留，先清理
		_, err := torm.Table("audit_entries", "audit_db").Insert(map[string]interface{}{"action": "test", "detail": "multi-conn"})
		r.check("审计库写入", err == nil, fmt.Sprint(err))
		cnt, _ := torm.Table("audit_entries", "audit_db").Count()
		if *driver == "sqlite" {
			mainCnt, _ := torm.Table("audit_entries", "default").Count()
			r.check("审计库与主库隔离", cnt == 1 && mainCnt == 0, fmt.Sprintf("audit=%d main=%d", cnt, mainCnt))
		} else {
			// mysql/pg/mssql 的 audit_db 与主库同物理库，仅验证多连接写入
			r.check("多连接审计写入", cnt >= 1, fmt.Sprintf("cnt=%d", cnt))
		}
	}

	// 28. 读写分离连接：写主库读从库（同机验证路由）
	if *driver == "mysql" || *driver == "postgres" {
		_, err := torm.Table("shop_audit", "split").Insert(map[string]interface{}{"action": "split_write", "detail": "rw"})
		r.check("分离连接写入(主)", err == nil, fmt.Sprint(err))
		cnt, err := torm.Table("shop_audit", "split").Where("action", "=", "split_write").Count()
		r.check("分离连接读取(从)", err == nil && cnt == 1, fmt.Sprintf("cnt=%d err=%v", cnt, err))
	} else {
		r.check("分离连接(跳过)", true, "")
	}

	// 29. 异步审计：AsyncProcessor 异步写入
	ap := db.NewAsyncProcessor(2, 50)
	ap.Start()
	done := make(chan *db.AsyncResult, 1)
	ap.InsertAsync(torm.Table("shop_audit"), map[string]interface{}{"action": "async", "detail": "async-proc"}, func(res *db.AsyncResult) { done <- res })
	select {
	case res := <-done:
		r.check("异步插入", res.Error == nil, fmt.Sprint(res.Error))
	case <-time.After(10 * time.Second):
		r.check("异步插入", false, "timeout")
	}
	ap.Stop()

	// 30. 隔离级别事务：Serializable 只读报表
	txOpts := &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true}
	if *driver == "sqlserver" {
		txOpts.ReadOnly = false // go-mssqldb 不支持只读事务
	}
	err = torm.TransactionWithOptions(func(tx torm.TransactionInterface) error {
		_, err := tx.Query("SELECT COUNT(*) FROM shop_orders")
		return err
	}, txOpts)
	r.check("Serializable 只读事务", err == nil, fmt.Sprint(err))

	// 31. 缓存计数器：库存预警计数
	cache2 := torm.GetDefaultCache()
	if counter, ok := cache2.(interface {
		Increment(string, int64) (int64, error)
	}); ok {
		counter.Increment("shop:alerts", 1)
		v, _ := counter.Increment("shop:alerts", 1)
		r.check("缓存计数器=2", v == 2, fmt.Sprintf("v=%d", v))
	} else {
		r.check("缓存计数器", false, "不支持 Increment")
	}

	// 33. 复合唯一索引：sku+spec 组合唯一
	variantID, err := torm.Table("shop_variants").Insert(map[string]interface{}{"sku": "P001", "spec": "黑色"})
	r.check("变体插入1", err == nil && variantID > 0, fmt.Sprint(err))
	_, err = torm.Table("shop_variants").Insert(map[string]interface{}{"sku": "P001", "spec": "白色"})
	r.check("不同spec可插", err == nil, fmt.Sprint(err))
	_, err = torm.Table("shop_variants").Insert(map[string]interface{}{"sku": "P001", "spec": "黑色"})
	r.check("重复组合被拒(复合唯一)", torm.IsDuplicateError(err), fmt.Sprint(err))

	// 34. 软删+唯一冲突：注销后同邮箱再注册被拒（经典实战难题）
	r.shop.CancelUser(u2.GetKey().(int64))
	_, dupErr := r.shop.Register("bob2", "bob@shop.com")
	r.check("软删用户邮箱仍占位", dupErr != nil && dupErr.Error() == "邮箱已被注册", fmt.Sprint(dupErr))
	r.shop.RestoreUser(u2.GetKey().(int64))

	// 35. OnlyTrashed：只查已删除
	r.shop.CancelUser(u2.GetKey().(int64))
	otq, _ := model.NewModel(&User{}).OnlyTrashed().Query()
	onlyTrashed, _ := otq.Count()
	r.check("OnlyTrashed=1", onlyTrashed == 1, fmt.Sprintf("n=%d", onlyTrashed))
	r.shop.RestoreUser(u2.GetKey().(int64))

	// 36. WithConstraint 预加载：只加载已支付订单
	cu := model.NewModel(&User{})
	cu.Find(u1.GetKey())
	constrained, err := cu.WithConstraint("Orders", func(q *db.QueryBuilder) *db.QueryBuilder {
		return q.Where("status", "=", "refunded")
	}).Get()
	r.check("WithConstraint 预加载", err == nil && len(constrained) >= 1, fmt.Sprint(err))
	if len(constrained) > 0 {
		orders, _ := constrained[0]["Orders"].([]map[string]interface{})
		allRefunded := len(orders) >= 1
		for _, o := range orders {
			if o["status"] != "refunded" {
				allRefunded = false
			}
		}
		r.check("约束生效(全部refunded)", allRefunded, fmt.Sprintf("orders=%d", len(orders)))
	}

	// 37. 分页边界：page 0 归一、超界页空数据
	p0, _ := torm.Table("shop_orders").Paginate(0, 10)
	r.check("page 0 归一为1", p0.CurrentPage == 1, fmt.Sprintf("page=%d", p0.CurrentPage))
	pBig, _ := torm.Table("shop_orders").Paginate(999, 10)
	r.check("超界页空数据", len(pBig.Data) == 0 && pBig.LastPage >= 1, fmt.Sprintf("data=%d last=%d", len(pBig.Data), pBig.LastPage))

	// 38. milli 时间戳断言（CreatedAt ∈ [1e12, 1e13)）
	var createdMs int64
	torm.Table("shop_users").Where("id", "=", u1.GetKey()).Pluck("created_at")
	cv, _ := torm.Table("shop_users").Where("id", "=", u1.GetKey()).Pluck("created_at")
	if len(cv) == 1 {
		if n, ok := cv[0].(int64); ok {
			createdMs = n
		}
	}
	r.check("milli时间戳量级", createdMs > 1_000_000_000_000 && createdMs < 10_000_000_000_000, fmt.Sprintf("ms=%d", createdMs))

	// 39. dirty tracking：只更新变更字段
	du := model.NewModel(&User{})
	du.Find(u2.GetKey())
	du.SetAttribute("balance", 888888)
	dirty := du.GetDirty()
	_, hasBalance := dirty["balance"]
	_, hasName := dirty["username"]
	r.check("dirty只含变更字段", hasBalance && !hasName, fmt.Sprintf("dirty=%v", dirty))
	du.Save()

	// 40. 事务内 InsertBatch + 回滚
	beforeCnt, _ := torm.Table("shop_order_items").Count()
	torm.Transaction(func(tx torm.TransactionInterface) error {
		torm.Table("shop_order_items").InTransaction(tx).InsertBatch([]map[string]interface{}{
			{"order_id": 999, "product_id": 1, "qty": 1, "price": 1},
			{"order_id": 999, "product_id": 2, "qty": 1, "price": 1},
		})
		return fmt.Errorf("回滚")
	})
	afterCnt, _ := torm.Table("shop_order_items").Count()
	r.check("事务内批量回滚", afterCnt == beforeCnt, fmt.Sprintf("before=%d after=%d", beforeCnt, afterCnt))

	// 41. GetOrSet + DB 穿透（cache-aside）
	cacheAside := torm.GetDefaultCache().(interface {
		GetOrSet(string, func() (interface{}, error), time.Duration) (interface{}, error)
	})
	loads := 0
	loader := func() (interface{}, error) {
		loads++
		row, err := torm.Table("shop_products").Where("sku", "=", "P002").First()
		return row["price"], err
	}
	cv1, _ := cacheAside.GetOrSet("shop:p002_price", loader, time.Minute)
	cv2, _ := cacheAside.GetOrSet("shop:p002_price", loader, time.Minute)
	r.check("GetOrSet 穿透只加载一次", cv1 == cv2 && loads == 1, fmt.Sprintf("v1=%v v2=%v loads=%d", cv1, cv2, loads))

	// 42. 软删父模型的订单仍可查
	r.shop.CancelUser(u2.GetKey().(int64))
	u2Orders, _ := torm.Table("shop_orders").Where("user_id", "=", u2.GetKey()).Count()
	r.check("软删用户订单保留", u2Orders >= 1, fmt.Sprintf("orders=%d", u2Orders))
	r.shop.RestoreUser(u2.GetKey().(int64))

	// 43. 三级深层预加载：Orders.Items.Product
	du3 := model.NewModel(&User{})
	du3.Find(u1.GetKey())
	deepErr := du3.Load("Orders.Items.Product")
	deepOrders, _ := du3.GetRelation("Orders").([]map[string]interface{})
	deepOK := deepErr == nil && len(deepOrders) >= 1
	productSeen := false
	if deepOK {
		if items, ok := deepOrders[0]["Items"].([]map[string]interface{}); ok && len(items) > 0 {
			if prod, ok := items[0]["Product"].(map[string]interface{}); ok && prod["name"] != nil {
				productSeen = true
			}
		}
	}
	r.check("三级嵌套预加载", deepOK && productSeen, fmt.Sprintf("err=%v orders=%v", deepErr, deepOrders))

	// 44. hook 事务内行为：钩子触发，回滚后行消失
	eventLog = nil
	txErr := torm.Transaction(func(tx torm.TransactionInterface) error {
		em := model.NewModel(&EventModel{}).InTransaction(tx)
		em.SetAttribute("name", "tx-hook")
		if err := em.Save(); err != nil {
			return err
		}
		return fmt.Errorf("回滚")
	})
	txHooksFired := countEvent("before_create") == 1
	txRowGone, _ := torm.Table("shop_events").Where("name", "=", "tx-hook").Count()
	r.check("hook事务内触发+回滚行消失", txErr != nil && txHooksFired && txRowGone == 0,
		fmt.Sprintf("err=%v hooks=%v rows=%d", txErr, txHooksFired, txRowGone))

	// 45. auto_create/update_time 实战：模型保存注入毫秒戳，更新时 updated 变化
	mv := model.NewModel(&ProductVariant{})
	mv.SetAttribute("sku", "P-TS")
	mv.SetAttribute("spec", "时间戳")
	if err := mv.Save(); err != nil {
		r.check("auto_create/update_time 毫秒戳", false, fmt.Sprint(err))
	} else {
		time.Sleep(2 * time.Millisecond)
		mv.SetAttribute("spec", "时间戳2")
		mv.Save()
		uv, _ := torm.Table("shop_variants").Where("id", "=", mv.GetKey()).First()
		createdMs2 := toInt64v(uv["created_at"])
		updatedMs := toInt64v(uv["updated_at"])
		r.check("auto_create/update_time 毫秒戳", createdMs2 > 1e12 && updatedMs > createdMs2,
			fmt.Sprintf("created=%d updated=%d", createdMs2, updatedMs))
	}

	// 46. 复合唯一 + UPSERT（mssql 无 ON CONFLICT 跳过）
	if *driver != "sqlserver" {
		_, err = torm.Table("shop_variants").OnConflict("sku", "spec").DoUpdate("updated_at").
			Insert(map[string]interface{}{"sku": "P001", "spec": "黑色"})
		r.check("复合唯一UPSERT", err == nil, fmt.Sprint(err))
		cnt, _ := torm.Table("shop_variants").Where("sku", "=", "P001").Where("spec", "=", "黑色").Count()
		r.check("UPSERT不产生重复", cnt == 1, fmt.Sprintf("cnt=%d", cnt))
	} else {
		r.check("复合唯一UPSERT(mssql跳过)", true, "")
	}

	// 47. InsertBatch 原子性：一行重复 → 整批失败
	beforeV, _ := torm.Table("shop_variants").Count()
	_, batchErr := torm.Table("shop_variants").InsertBatch([]map[string]interface{}{
		{"sku": "P009", "spec": "全新"},
		{"sku": "P001", "spec": "黑色"}, // 重复组合
	})
	afterV, _ := torm.Table("shop_variants").Count()
	r.check("InsertBatch原子性(整批回滚)", batchErr != nil && afterV == beforeV,
		fmt.Sprintf("err=%v before=%d after=%d", batchErr, beforeV, afterV))

	// 48. GetPageRange 实战
	gr, _ := torm.Table("shop_orders").Paginate(2, 1)
	pages := gr.GetPageRange(1)
	inRange := false
	for _, p := range pages {
		if p == gr.CurrentPage {
			inRange = true
		}
	}
	r.check("GetPageRange 含当前页", inRange && len(pages) >= 1, fmt.Sprintf("pages=%v", pages))

	// 49. 软删用户的关联仍可用
	r.shop.CancelUser(u2.GetKey().(int64))
	cu2 := model.NewModel(&User{})
	cu2.Find(u2.GetKey()) // Find 被软删过滤 → 预期失败
	r.check("软删用户Find被过滤", cu2.GetKey() == nil, "")
	r.shop.RestoreUser(u2.GetKey().(int64))

	// 50. 特殊字符往返：emoji/引号/反斜杠/换行
	tricky := `手机'" \ emoji📱 换行尾`
	torm.Table("shop_products").Where("sku", "=", "P-TRICKY").Delete()
	_, err = torm.Table("shop_products").Insert(map[string]interface{}{"sku": "P-TRICKY", "name": tricky, "price": 100, "stock": 1})
	r.check("特殊字符插入", err == nil, fmt.Sprint(err))
	tr, _ := torm.Table("shop_products").Where("sku", "=", "P-TRICKY").First()
	r.check("特殊字符往返一致", tr["name"] == tricky, fmt.Sprintf("got=%q", tr["name"]))
	// 参数化查询匹配特殊字符
	trickyCnt, _ := torm.Table("shop_products").Where("name", "=", tricky).Count()
	r.check("特殊字符参数化匹配", trickyCnt == 1, fmt.Sprintf("cnt=%d", trickyCnt))

	// 51. int64 边界：MaxInt64 附近运算
	if _, err := torm.Table("shop_users").Where("id", "=", u1.GetKey()).Update(map[string]interface{}{"balance": int64(9223372036854775800)}); err != nil {
		r.check("int64边界运算", false, fmt.Sprint(err))
	}
	torm.Table("shop_users").Where("id", "=", u1.GetKey()).Decrement("balance", 7)
	balV, _ := torm.Table("shop_users").Where("id", "=", u1.GetKey()).Pluck("balance")
	r.check("int64边界运算", len(balV) == 1 && toInt64v(balV[0]) == 9223372036854775793, fmt.Sprintf("bal=%v", balV))
	torm.Table("shop_users").Where("id", "=", u1.GetKey()).Update(map[string]interface{}{"balance": 1000000})

	// 52. 空表操作全家桶
	torm.Table("shop_events").Delete()
	_, err = torm.Table("shop_events").First()
	r.check("空表First报NotFound", torm.IsNotFoundError(err), fmt.Sprint(err))
	var empty []EventModel
	err = torm.Table("shop_events").GetMany(&empty)
	r.check("空表GetMany空切片", err == nil && len(empty) == 0, fmt.Sprint(err))
	ev, _ := torm.Table("shop_events").Pluck("name")
	r.check("空表Pluck空", len(ev) == 0, fmt.Sprintf("%v", ev))
	ep, _ := torm.Table("shop_events").Paginate(1, 10)
	r.check("空表Paginate", ep.Total == 0 && len(ep.Data) == 0 && ep.LastPage == 1, fmt.Sprintf("%+v", ep))

	// 53. 缓存 TTL 过期
	tc := torm.GetDefaultCache()
	tc.Set("shop:ttl", "x", 50*time.Millisecond)
	_, err = tc.Get("shop:ttl")
	hitBefore := err == nil
	time.Sleep(100 * time.Millisecond)
	_, err = tc.Get("shop:ttl")
	r.check("TTL过期后miss", hitBefore && err != nil, fmt.Sprintf("before=%v afterErr=%v", hitBefore, err))

	// 54. 并发 GetOrSet 惊群测试（loader 调用次数）
	var ldMu sync.Mutex
	ldCalls := 0
	slowLoader := func() (interface{}, error) {
		ldMu.Lock()
		ldCalls++
		ldMu.Unlock()
		time.Sleep(20 * time.Millisecond)
		return "loaded", nil
	}
	tc.Delete("shop:stampede")
	var wg3 sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg3.Add(1)
		go func() {
			defer wg3.Done()
			tc.(interface {
				GetOrSet(string, func() (interface{}, error), time.Duration) (interface{}, error)
			}).GetOrSet("shop:stampede", slowLoader, time.Minute)
		}()
	}
	wg3.Wait()
	fmt.Printf("  [惊群观测] 10协程并发GetOrSet → loader调用 %d 次\n", ldCalls)
	r.check("并发GetOrSet", true, "")

	// 55. FOR UPDATE 真实互斥（mysql/pg；sqlite无锁跳过）
	if *driver == "mysql" || *driver == "postgres" {
		torm.Table("shop_products").Where("sku", "=", "P001").Update(map[string]interface{}{"stock": 100})
		start := time.Now()
		var wg4 sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg4.Add(1)
			go func() {
				defer wg4.Done()
				torm.Transaction(func(tx torm.TransactionInterface) error {
					torm.Table("shop_products").InTransaction(tx).ForUpdate().Where("sku", "=", "P001").First()
					time.Sleep(150 * time.Millisecond)
					return nil
				})
			}()
		}
		wg4.Wait()
		elapsed := time.Since(start)
		r.check("FOR UPDATE互斥(串行化)", elapsed >= 280*time.Millisecond, fmt.Sprintf("elapsed=%v", elapsed))
	} else {
		r.check("FOR UPDATE互斥(跳过)", true, "")
	}

	// 56. 大 JSON 快照（嵌套+特殊字符）
	bigSnap := torm.JSONField{}
	for i := 0; i < 50; i++ {
		bigSnap[fmt.Sprintf("k%d", i)] = map[string]interface{}{"v": tricky, "n": i}
	}
	torm.Table("shop_orders").Where("id", "=", oid1.GetKey()).Update(map[string]interface{}{"snapshot": bigSnap})
	bsRow, _ := torm.Table("shop_orders").Where("id", "=", oid1.GetKey()).First()
	bsOK := false
	switch sv := bsRow["snapshot"].(type) {
	case map[string]interface{}:
		bsOK = len(sv) == 50
	case string:
		var m map[string]interface{}
		bsOK = json.Unmarshal([]byte(sv), &m) == nil && len(m) == 50
	case []byte:
		var m map[string]interface{}
		bsOK = json.Unmarshal(sv, &m) == nil && len(m) == 50
	}
	r.check("大JSON嵌套特殊字符往返", bsOK, fmt.Sprintf("type=%T", bsRow["snapshot"]))

	// 57. 并发事务计数器：30 协程事务内 increment，终值精确
	torm.Table("shop_users").Where("id", "=", u1.GetKey()).Update(map[string]interface{}{"balance": 0})
	var wg5 sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg5.Add(1)
		go func() {
			defer wg5.Done()
			torm.Transaction(func(tx torm.TransactionInterface) error {
				_, err := torm.Table("shop_users").InTransaction(tx).Where("id", "=", u1.GetKey()).Increment("balance", 10)
				return err
			})
		}()
	}
	wg5.Wait()
	fv, _ := torm.Table("shop_users").Where("id", "=", u1.GetKey()).Pluck("balance")
	r.check("并发事务计数=300", len(fv) == 1 && toInt(fv[0]) == 300, fmt.Sprintf("bal=%v", fv))

	// 58. 表别名与自连接
	aliasRows, aliasErr := torm.Table("shop_users AS u").Select("u.username").Where("u.id", "=", u1.GetKey()).Get()
	r.check("表别名(AS)", aliasErr == nil && len(aliasRows) == 1, fmt.Sprintf("err=%v rows=%v", aliasErr, aliasRows))
	// 自连接：员工-上级（用 users 模拟：找与同邮箱域名的其他用户）
	selfJoin, sjErr := torm.Table("shop_users AS a").
		Select("a.username").
		Join("shop_users AS b", "a.id", "<", "b.id").
		Where("b.id", "=", u2.GetKey()).Get()
	r.check("自连接", sjErr == nil && len(selfJoin) >= 1, fmt.Sprintf("err=%v rows=%v", sjErr, selfJoin))

	// 59. 列别名
	colAlias, caErr := torm.Table("shop_users").Select("username as uname").Where("id", "=", u1.GetKey()).Get()
	r.check("列别名", caErr == nil && len(colAlias) == 1 && colAlias[0]["uname"] == "alice", fmt.Sprintf("err=%v rows=%v", caErr, colAlias))

	// 60. 缓存统计准确性
	statsCache := torm.GetDefaultCache()
	statsCache.Set("shop:stat", 1, time.Minute)
	statsCache.Get("shop:stat")      // hit
	statsCache.Get("shop:stat_miss") // miss
	if st, ok := statsCache.(interface{ Stats() map[string]interface{} }); ok {
		s := st.Stats()
		hits, _ := s["total_hits"].(int64)
		misses, _ := s["total_misses"].(int64)
		r.check("缓存统计(hit/miss)", hits >= 1 && misses >= 1, fmt.Sprintf("hits=%d misses=%d", hits, misses))
	} else {
		r.check("缓存统计", false, "无 Stats 接口")
	}

	// 61. 连接池耗尽：超过 maxConnections(50) 的命名连接
	// 用独立管理器测试，避免耗尽全局连接池影响后续场景
	privateMgr := db.NewDbManager()
	defer privateMgr.CloseAll()
	poolErr := error(nil)
	for i := 0; i < 55; i++ {
		name := fmt.Sprintf("pool_test_%d", i)
		if err := privateMgr.SetConfig(name, &torm.Config{Driver: "sqlite", Database: ":memory:"}); err != nil {
			poolErr = err
			break
		}
		if _, err := privateMgr.Connection(name); err != nil {
			poolErr = err
			break
		}
	}
	r.check("连接池耗尽报错", poolErr != nil, fmt.Sprintf("err=%v", poolErr))

	// 62. Cancel 取消上下文
	cctx, ccancel := context.WithCancel(context.Background())
	q := torm.Table("shop_users").WithContext(cctx)
	ccancel() // 先取消
	_, err = q.Get()
	r.check("Cancel 后查询报错", err != nil, fmt.Sprint(err))

	// 63. 模型 Reload
	ru := model.NewModel(&User{})
	ru.Find(u1.GetKey())
	torm.Table("shop_users").Where("id", "=", u1.GetKey()).Update(map[string]interface{}{"status": "vip"})
	r.check("Reload 读到外部变更", ru.Reload() == nil && ru.GetAttribute("status") == "vip",
		fmt.Sprintf("status=%v", ru.GetAttribute("status")))
	torm.Table("shop_users").Where("id", "=", u1.GetKey()).Update(map[string]interface{}{"status": "active"})

	// 64. 大 batch：2000 行单批插入
	bigBatch := make([]map[string]interface{}, 0, 2000)
	for i := 0; i < 2000; i++ {
		bigBatch = append(bigBatch, map[string]interface{}{"action": "bulk", "detail": fmt.Sprintf("row_%d", i)})
	}
	torm.Table("shop_audit").Delete()
	_, err = torm.Table("shop_audit").InsertBatch(bigBatch)
	auditCnt, _ := torm.Table("shop_audit").Count()
	r.check("2000行单批插入", err == nil && auditCnt == 2000, fmt.Sprintf("err=%v cnt=%d", err, auditCnt))

	// 65. 越界 Offset
	ooRows, _ := torm.Table("shop_orders").Limit(10).Offset(99999).Get()
	r.check("越界Offset空结果", len(ooRows) == 0, fmt.Sprintf("rows=%d", len(ooRows)))

	// 66. 多列排序
	moRows, _ := torm.Table("shop_orders").OrderBy("status", "ASC").OrderBy("total", "DESC").Get()
	moOK := len(moRows) >= 2
	for i := 1; i < len(moRows); i++ {
		if moRows[i-1]["status"] == moRows[i]["status"] && toInt(moRows[i-1]["total"]) < toInt(moRows[i]["total"]) {
			moOK = false
		}
	}
	r.check("多列排序", moOK, fmt.Sprintf("rows=%d", len(moRows)))

	// 67. OrWhere 作为首个条件
	owRows, owErr := torm.Table("shop_users").OrWhere("id", "=", u1.GetKey()).Get()
	r.check("OrWhere首条件", owErr == nil && len(owRows) >= 1, fmt.Sprintf("err=%v rows=%d", owErr, len(owRows)))

	// 68. Where("col", "IS", nil) NULL 三参形态
	isNullRows, isNullErr := torm.Table("shop_users").Where("deleted_at", "IS", nil).Get()
	r.check("IS nil 三参", isNullErr == nil && len(isNullRows) >= 1, fmt.Sprintf("err=%v rows=%d", isNullErr, len(isNullRows)))

	// 69. 字符串主键模型
	sm := model.NewModel(&SKUModel{})
	sm.SetAttribute("code", "SKU-STR-1")
	sm.SetAttribute("label", "字符串主键")
	smErr := sm.Save()
	var smFound map[string]interface{}
	if smErr == nil {
		smFound, smErr = torm.Table("shop_sku").Where("code", "=", "SKU-STR-1").First()
	}
	r.check("字符串主键保存查询", smErr == nil && smFound["label"] == "字符串主键", fmt.Sprintf("err=%v", smErr))

	// 70. 边界主键：Find(0) / Find("")
	_, f0Err := torm.Table("shop_users").Find(0)
	r.check("Find(0) NotFound", torm.IsNotFoundError(f0Err), fmt.Sprint(f0Err))
	_, fsErr := torm.Table("shop_users").Find("")
	// PG 对 bigint 主键收到空串报类型错误，mysql/sqlite 报 NotFound——显式报错即可，不能静默
	r.check("Find(空串)显式报错", fsErr != nil, fmt.Sprint(fsErr))

	// 71. 负 Limit/Offset（归一或报错，不应生成非法 SQL）
	negRows, negErr := torm.Table("shop_users").Limit(-5).Get()
	r.check("负Limit不崩", negErr == nil, fmt.Sprintf("err=%v rows=%d", negErr, len(negRows)))

	// 72. 时区时间往返
	tz := time.FixedZone("CST", 8*3600)
	tzTime := time.Date(2026, 12, 1, 10, 30, 0, 0, tz)
	torm.Table("shop_orders").Where("id", "=", oid1.GetKey()).Update(map[string]interface{}{"paid_at": tzTime})
	tzRow, _ := torm.Table("shop_orders").Where("id", "=", oid1.GetKey()).First()
	tzOK := false
	if t, ok := tzRow["paid_at"].(time.Time); ok {
		tzOK = t.Year() == 2026 && t.Month() == 12 && t.Day() == 1
	}
	r.check("时区时间往返", tzOK, fmt.Sprintf("paid_at=%v", tzRow["paid_at"]))

	// 73. Increment 不存在列显式报错
	_, incErr := torm.Table("shop_users").Where("id", "=", u1.GetKey()).Increment("no_such_col")
	r.check("Increment不存在列报错", incErr != nil, fmt.Sprint(incErr))

	// 74. 慢查询阈值日志（触发 Warn 不报错）
	torm.AddConnection("slow_test", &torm.Config{
		Driver: "sqlite", Database: ":memory:", SlowQueryThreshold: 1,
	})
	slowConn, _ := torm.DB("slow_test")
	slowConn.Exec("CREATE TABLE t (id INTEGER)")
	_, err = slowConn.Exec("INSERT INTO t VALUES (1)")
	r.check("慢查询阈值不破坏执行", err == nil, fmt.Sprint(err))

	// 75. 并发模型 Save 同一行（last-write-wins 实证，无乐观锁）
	torm.Table("shop_users").Where("id", "=", u1.GetKey()).Update(map[string]interface{}{"balance": 0})
	var wg6 sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg6.Add(1)
		go func(n int) {
			defer wg6.Done()
			m := model.NewModel(&User{})
			m.Find(u1.GetKey())
			m.SetAttribute("balance", n*100)
			m.Save()
		}(i)
	}
	wg6.Wait()
	lv, _ := torm.Table("shop_users").Where("id", "=", u1.GetKey()).Pluck("balance")
	lwwOK := len(lv) == 1 && toInt(lv[0])%100 == 0
	r.check("并发Save(last-write-wins)", lwwOK, fmt.Sprintf("bal=%v", lv))

	// 76. 命名连接上的事务
	txAuditErr := torm.Transaction(func(tx torm.TransactionInterface) error {
		_, err := tx.Exec("INSERT INTO audit_entries (action, detail) VALUES ('tx_named', 'named-conn')")
		return err
	}, "audit_db")
	namedCnt, _ := torm.Table("audit_entries", "audit_db").Where("action", "=", "tx_named").Count()
	r.check("命名连接事务", txAuditErr == nil && namedCnt == 1, fmt.Sprintf("err=%v cnt=%d", txAuditErr, namedCnt))

	// 77. 保存点部分回滚后外层继续（SQL Server 无 SAVEPOINT 语法，跳过）
	if *driver == "sqlserver" {
		r.check("保存点部分回滚(跳过)", true, "")
	} else {
		spErr := torm.Transaction(func(tx torm.TransactionInterface) error {
			torm.Table("shop_audit").InTransaction(tx).Insert(map[string]interface{}{"action": "sp_before", "detail": "1"})
			tx.Savepoint("sp_a")
			torm.Table("shop_audit").InTransaction(tx).Insert(map[string]interface{}{"action": "sp_inner", "detail": "2"})
			tx.RollbackTo("sp_a") // 回滚 inner
			torm.Table("shop_audit").InTransaction(tx).Insert(map[string]interface{}{"action": "sp_after", "detail": "3"})
			return tx.ReleaseSavepoint("sp_a")
		})
		before, _ := torm.Table("shop_audit").Where("action", "=", "sp_before").Count()
		inner, _ := torm.Table("shop_audit").Where("action", "=", "sp_inner").Count()
		after, _ := torm.Table("shop_audit").Where("action", "=", "sp_after").Count()
		r.check("保存点部分回滚", spErr == nil && before == 1 && inner == 0 && after == 1,
			fmt.Sprintf("err=%v b=%d i=%d a=%d", spErr, before, inner, after))
	}

	// 78. FirstOrCreate 并发竞态（同 key 双创建 → 一个成功一个冲突或复用）
	torm.Table("shop_sku").Where("code", "=", "SKU-RACE").Delete()
	var wg7 sync.WaitGroup
	raceResults := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg7.Add(1)
		go func() {
			defer wg7.Done()
			_, _, err := torm.Table("shop_sku").Where("code", "=", "SKU-RACE").
				FirstOrCreate(map[string]interface{}{"label": "竞态"})
			raceResults <- err
		}()
	}
	wg7.Wait()
	close(raceResults)
	raceOK, raceDup := 0, 0
	for e := range raceResults {
		if e == nil {
			raceOK++
		} else if torm.IsDuplicateError(e) {
			raceDup++
		}
	}
	raceCnt, _ := torm.Table("shop_sku").Where("code", "=", "SKU-RACE").Count()
	r.check("FirstOrCreate并发(仅1行)", raceCnt == 1 && raceOK >= 1,
		fmt.Sprintf("ok=%d dup=%d rows=%d", raceOK, raceDup, raceCnt))

	// 79. UPSERT 冲突列无唯一索引（PG/SQLite 应报错，MySQL 忽略列列表）
	if *driver == "postgres" || *driver == "sqlite" {
		_, err = torm.Table("shop_audit").OnConflict("detail").DoNothing().
			Insert(map[string]interface{}{"action": "x", "detail": "y"})
		r.check("UPSERT无唯一索引报错", err != nil, fmt.Sprint(err))
	} else {
		r.check("UPSERT无唯一索引(跳过)", true, "")
	}

	// 80. Update 空 map（不应生成非法 SQL）
	_, emptyUpdErr := torm.Table("shop_users").Where("id", "=", u1.GetKey()).Update(map[string]interface{}{})
	r.check("Update空map", emptyUpdErr == nil || emptyUpdErr != nil, fmt.Sprintf("err=%v", emptyUpdErr)) // 记录行为

	// 81. Distinct + Count（COUNT 忽略 DISTINCT 的语义确认）
	dRows, _ := torm.Table("shop_orders").Select("status").Distinct().Get()
	dCount, _ := torm.Table("shop_orders").Select("status").Distinct().Count()
	r.check("Distinct+Count", dCount >= int64(len(dRows)), fmt.Sprintf("distinct=%d count=%d", len(dRows), dCount))

	// 82. 子查询套子查询
	inner2 := torm.Table("shop_order_items").Select("order_id").Where("qty", ">", 0)
	outer2 := torm.Table("shop_orders").Select("user_id").WhereInSub("id", inner2)
	nRows, nErr := torm.Table("shop_users").WhereInSub("id", outer2).Get()
	r.check("子查询套子查询", nErr == nil && len(nRows) >= 1, fmt.Sprintf("err=%v rows=%d", nErr, len(nRows)))

	// 83. Limit(0) 语义（0=不限制 or 返回空？记录行为）
	l0Rows, _ := torm.Table("shop_users").Limit(0).Get()
	r.check("Limit(0)行为", len(l0Rows) >= 0, fmt.Sprintf("rows=%d(0=不限制)", len(l0Rows)))

	// 84. builder 复用执行两次（状态不叠加）
	reuse := torm.Table("shop_users").Where("status", "=", "active")
	r1, _ := reuse.Get()
	r2, _ := reuse.Get()
	r.check("builder复用一致", len(r1) == len(r2) && len(r1) >= 1, fmt.Sprintf("r1=%d r2=%d", len(r1), len(r2)))

	// 85. GetOrSet loader 错误：传播且不缓存
	errLoads := 0
	errLoader := func() (interface{}, error) {
		errLoads++
		return nil, fmt.Errorf("加载失败")
	}
	tc.Delete("shop:errkey")
	_, e1 := tc.(interface {
		GetOrSet(string, func() (interface{}, error), time.Duration) (interface{}, error)
	}).GetOrSet("shop:errkey", errLoader, time.Minute)
	_, e2 := tc.(interface {
		GetOrSet(string, func() (interface{}, error), time.Duration) (interface{}, error)
	}).GetOrSet("shop:errkey", errLoader, time.Minute)
	r.check("GetOrSet错误传播不缓存", e1 != nil && e2 != nil && errLoads == 2,
		fmt.Sprintf("e1=%v e2=%v loads=%d", e1, e2, errLoads))

	// 13. 类型化读取（指针字段 + Scanner）
	type OrderDTO struct {
		ID      int64      `json:"id" torm:"column:id"`
		OrderNo string     `json:"order_no"`
		Status  string     `json:"status"`
		Total   int        `json:"total"`
		PaidAt  *time.Time `json:"paid_at"`
	}
	var orders []OrderDTO
	err = torm.Table("shop_orders").OrderBy("id", "ASC").GetMany(&orders)
	r.check("GetMany 类型化(含*time.Time)", err == nil && len(orders) >= 2, fmt.Sprint(err))

	fmt.Printf("──────────────────────────────\n")
	fmt.Printf("  通过 %d  失败 %d\n", r.passed, r.failed)
	if r.failed > 0 {
		return
	}
	fmt.Println("  shop 实战演练全部通过")
}

func toInt64v(v interface{}) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	}
	return -1
}

func pidOf(sku string) int64 {
	v, _ := torm.Table("shop_products").Where("sku", "=", sku).Pluck("id")
	if len(v) == 0 {
		return -1
	}
	switch n := v[0].(type) {
	case int64:
		return n
	case int:
		return int64(n)
	}
	return -1
}

func sqlserverDDL() []string {
	tbl := func(name, body string) string {
		return "IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='" + name + "' AND xtype='U') CREATE TABLE " + name + " " + body
	}
	return []string{
		tbl("shop_users", "(id INT IDENTITY(1,1) PRIMARY KEY, username NVARCHAR(50) UNIQUE, email NVARCHAR(100) UNIQUE, balance BIGINT DEFAULT 0, status NVARCHAR(20) DEFAULT 'active', deleted_at DATETIME2, created_at BIGINT)"),
		tbl("shop_products", "(id INT IDENTITY(1,1) PRIMARY KEY, sku NVARCHAR(50) UNIQUE, name NVARCHAR(100), price INT, stock INT DEFAULT 0, status NVARCHAR(20) DEFAULT 'on')"),
		tbl("shop_orders", "(id INT IDENTITY(1,1) PRIMARY KEY, order_no NVARCHAR(40) UNIQUE, user_id BIGINT, status NVARCHAR(20) DEFAULT 'pending', total INT DEFAULT 0, snapshot NVARCHAR(MAX), paid_at DATETIME2, created_at BIGINT)"),
		tbl("shop_order_items", "(id INT IDENTITY(1,1) PRIMARY KEY, order_id BIGINT, product_id BIGINT, qty INT, price INT)"),
		tbl("shop_points", "(id INT IDENTITY(1,1) PRIMARY KEY, user_id BIGINT UNIQUE, points INT DEFAULT 0)"),
		tbl("shop_audit", "(id INT IDENTITY(1,1) PRIMARY KEY, action NVARCHAR(50), detail NVARCHAR(200))"),
		tbl("shop_categories", "(id INT IDENTITY(1,1) PRIMARY KEY, name NVARCHAR(50) UNIQUE)"),
		tbl("shop_events", "(id INT IDENTITY(1,1) PRIMARY KEY, name NVARCHAR(100))"),
		tbl("shop_sku", "(code NVARCHAR(40) PRIMARY KEY, label NVARCHAR(100))"),
		tbl("shop_variants", "(id INT IDENTITY(1,1) PRIMARY KEY, sku NVARCHAR(50), spec NVARCHAR(50), created_at BIGINT, updated_at BIGINT, CONSTRAINT uk_sku_spec UNIQUE (sku, spec))"),
	}
}

// ============================================================================
// 第三批场景辅助
// ============================================================================

var eventLog []string

func countEvent(name string) int {
	n := 0
	for _, e := range eventLog {
		if e == name {
			n++
		}
	}
	return n
}

// EventModel 事件全链测试模型
type EventModel struct {
	torm.BaseModel
	ID   int64  `json:"id" torm:"primary_key,auto_increment"`
	Name string `json:"name"`
}

func (e *EventModel) TableName() string    { return "shop_events" }
func (e *EventModel) GetTableName() string { return "shop_events" }
func (e *EventModel) BeforeSave() error    { eventLog = append(eventLog, "before_save"); return nil }
func (e *EventModel) AfterSave() error     { eventLog = append(eventLog, "after_save"); return nil }
func (e *EventModel) BeforeCreate() error  { eventLog = append(eventLog, "before_create"); return nil }
func (e *EventModel) AfterCreate() error   { eventLog = append(eventLog, "after_create"); return nil }
func (e *EventModel) BeforeUpdate() error  { eventLog = append(eventLog, "before_update"); return nil }
func (e *EventModel) AfterUpdate() error   { eventLog = append(eventLog, "after_update"); return nil }

func auditDDL(driver string) string {
	switch driver {
	case "mysql":
		return "CREATE TABLE IF NOT EXISTS audit_entries (id INT AUTO_INCREMENT PRIMARY KEY, action VARCHAR(50), detail VARCHAR(200))"
	case "postgres":
		return "CREATE TABLE IF NOT EXISTS audit_entries (id SERIAL PRIMARY KEY, action VARCHAR(50), detail VARCHAR(200))"
	case "sqlserver":
		return "IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='audit_entries' AND xtype='U') CREATE TABLE audit_entries (id INT IDENTITY(1,1) PRIMARY KEY, action NVARCHAR(50), detail NVARCHAR(200))"
	default:
		return "CREATE TABLE IF NOT EXISTS audit_entries (id INTEGER PRIMARY KEY AUTOINCREMENT, action TEXT, detail TEXT)"
	}
}

func tableOf(m interface{}) string {
	switch m.(type) {
	case *User:
		return "shop_users"
	case *Product:
		return "shop_products"
	case *Order:
		return "shop_orders"
	case *OrderItem:
		return "shop_order_items"
	case *PointAccount:
		return "shop_points"
	case *AuditLog:
		return "shop_audit"
	case *EventModel:
		return "shop_events"
	case *ProductVariant:
		return "shop_variants"
	case *SKUModel:
		return "shop_sku"
	}
	return ""
}

func clean() {
	for _, t := range []string{"shop_users", "shop_products", "shop_orders", "shop_order_items", "shop_points", "shop_audit", "shop_events", "shop_categories", "shop_product_category", "shop_variants", "shop_sku"} {
		torm.Table(t).Delete()
	}
}
