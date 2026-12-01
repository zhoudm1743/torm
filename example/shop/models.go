// Package main shop 是 TORM 的全功能实战演练：
// 用真实电商业务流（注册/上架/下单/支付/退款/报表/注销）串起
// 模型、关联、事务+行锁、UPSERT、软删除、钩子(含ctx)、缓存、泛型、子查询、UNION 等能力。
//
//	go run ./example/shop                    # SQLite 内存库（零依赖）
//	go run ./example/shop -driver mysql      # 真实 MySQL
package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/zhoudm1743/torm"
	"github.com/zhoudm1743/torm/db"
	"github.com/zhoudm1743/torm/model"
)

// ============================================================================
// 模型
// ============================================================================

type User struct {
	torm.BaseModel
	ID        int64          `json:"id" torm:"primary_key,auto_increment"`
	Username  string         `json:"username" torm:"type:varchar,size:50,unique"`
	Email     string         `json:"email" torm:"type:varchar,size:100,unique"`
	Balance   int            `json:"balance" torm:"type:bigint,default:0"` // 余额（分，bigint 支持大额）
	Status    string         `json:"status" torm:"type:varchar,size:20,default:active"`
	DeletedAt torm.DeletedAt `json:"deleted_at" torm:"soft_delete,nullable"`
	CreatedAt int64          `json:"created_at" torm:"auto_create_time:milli,type:bigint"`
}

func (u *User) TableName() string    { return "shop_users" }
func (u *User) GetTableName() string { return "shop_users" }
func (u *User) Orders() *torm.HasMany {
	return u.HasMany(&Order{}, "user_id", "id")
}

// AfterCreateCtx 审计钩子：新用户注册成功后写入审计日志（Ctx 感知）
func (u *User) AfterCreateCtx(ctx context.Context) error {
	if v, ok := ctx.Value(auditKey).(func(string, string)); ok {
		v("user_register", u.Username)
	}
	return nil
}

type Product struct {
	torm.BaseModel
	ID     int64  `json:"id" torm:"primary_key,auto_increment"`
	SKU    string `json:"sku" torm:"type:varchar,size:50,unique"`
	Name   string `json:"name" torm:"type:varchar,size:100"`
	Price  int    `json:"price" torm:"type:int"` // 单价（分）
	Stock  int    `json:"stock" torm:"type:int,default:0"`
	Status string `json:"status" torm:"type:varchar,size:20,default:on"`
}

func (p *Product) TableName() string    { return "shop_products" }
func (p *Product) GetTableName() string { return "shop_products" }

// GetDisplayNameAttr 访问器：读取 name 时加展示前缀
func (p *Product) GetDisplayNameAttr(value interface{}) interface{} {
	if s, ok := value.(string); ok {
		return "[商城] " + s
	}
	return value
}

// SetPriceAttr 修改器：写入 price 时若小于 10000 视为"元"自动转"分"
func (p *Product) SetPriceAttr(value interface{}) interface{} {
	switch n := value.(type) {
	case int:
		if n > 0 && n < 10000 {
			return n * 100
		}
	case int64:
		if n > 0 && n < 10000 {
			return n * 100
		}
	}
	return value
}

type Order struct {
	torm.BaseModel
	ID        int64          `json:"id" torm:"primary_key,auto_increment"`
	OrderNo   string         `json:"order_no" torm:"type:varchar,size:40,unique"`
	UserID    int64          `json:"user_id" torm:"type:bigint,index:idx_shop_user"`
	Status    string         `json:"status" torm:"type:varchar,size:20,default:pending"`
	Total     int            `json:"total" torm:"type:int,default:0"`
	Snapshot  torm.JSONField `json:"snapshot" torm:"type:text,nullable"` // 下单时商品快照
	PaidAt    *time.Time     `json:"paid_at" torm:"nullable"`            // 指针字段：未支付为 NULL
	CreatedAt int64          `json:"created_at" torm:"auto_create_time:milli,type:bigint"`
}

func (o *Order) TableName() string    { return "shop_orders" }
func (o *Order) GetTableName() string { return "shop_orders" }
func (o *Order) User() *torm.BelongsTo {
	return o.BelongsTo(&User{}, "user_id", "id")
}
func (o *Order) Items() *torm.HasMany {
	return o.HasMany(&OrderItem{}, "order_id", "id")
}

type OrderItem struct {
	torm.BaseModel
	ID        int64 `json:"id" torm:"primary_key,auto_increment"`
	OrderID   int64 `json:"order_id" torm:"type:bigint,index:idx_shop_order"`
	ProductID int64 `json:"product_id" torm:"type:bigint"`
	Qty       int   `json:"qty"`
	Price     int   `json:"price"`
}

func (i *OrderItem) TableName() string    { return "shop_order_items" }
func (i *OrderItem) GetTableName() string { return "shop_order_items" }
func (i *OrderItem) Product() *torm.BelongsTo {
	return i.BelongsTo(&Product{}, "product_id", "id")
}

// PointAccount 用户积分（UPSERT 场景）
type PointAccount struct {
	torm.BaseModel
	ID     int64 `json:"id" torm:"primary_key,auto_increment"`
	UserID int64 `json:"user_id" torm:"type:bigint,unique"`
	Points int   `json:"points" torm:"type:int,default:0"`
}

func (p *PointAccount) TableName() string    { return "shop_points" }
func (p *PointAccount) GetTableName() string { return "shop_points" }

// Category 商品分类（M2M）
type Category struct {
	torm.BaseModel
	ID   int64  `json:"id" torm:"primary_key,auto_increment"`
	Name string `json:"name" torm:"type:varchar,size:50,unique"`
}

func (c *Category) TableName() string    { return "shop_categories" }
func (c *Category) GetTableName() string { return "shop_categories" }
func (c *Category) Products() *torm.BelongsToMany {
	return c.BelongsToMany(&Product{}, "shop_product_category", "category_id", "product_id")
}

func (p *Product) Categories() *torm.BelongsToMany {
	return p.BelongsToMany(&Category{}, "shop_product_category", "product_id", "category_id")
}

// ProductVariant 商品规格（复合唯一索引实战：sku+spec 组合唯一）
type ProductVariant struct {
	torm.BaseModel
	ID        int64  `json:"id" torm:"primary_key,auto_increment"`
	SKU       string `json:"sku" torm:"type:varchar,size:50,unique_index:uk_sku_spec"`
	Spec      string `json:"spec" torm:"type:varchar,size:50,unique_index:uk_sku_spec"`
	CreatedAt int64  `json:"created_at" torm:"auto_create_time:milli,type:bigint"`
	UpdatedAt int64  `json:"updated_at" torm:"auto_update_time:milli,type:bigint"`
}

func (v *ProductVariant) TableName() string    { return "shop_variants" }
func (v *ProductVariant) GetTableName() string { return "shop_variants" }

// SKUModel 字符串主键模型
type SKUModel struct {
	torm.BaseModel
	Code  string `json:"code" torm:"primary_key,type:varchar,size:40"`
	Label string `json:"label" torm:"type:varchar,size:100"`
}

func (s *SKUModel) TableName() string    { return "shop_sku" }
func (s *SKUModel) GetTableName() string { return "shop_sku" }

// AuditLog 审计日志
type AuditLog struct {
	torm.BaseModel
	ID     int64  `json:"id" torm:"primary_key,auto_increment"`
	Action string `json:"action" torm:"type:varchar,size:50"`
	Detail string `json:"detail" torm:"type:varchar,size:200"`
}

func (a *AuditLog) TableName() string    { return "shop_audit" }
func (a *AuditLog) GetTableName() string { return "shop_audit" }

// ============================================================================
// 服务层
// ============================================================================

type auditKeyType struct{}

var auditKey auditKeyType

func audit(action, detail string) {
	a := model.NewModel(&AuditLog{})
	a.SetAttribute("action", action)
	a.SetAttribute("detail", detail)
	a.Save()
}

type Shop struct {
	driver string
	seq    int64
}

// Register 注册：FirstOrCreate + 重复邮箱识别 + Ctx 审计钩子
func (s *Shop) Register(username, email string) (*model.BaseModel, error) {
	ctx := context.WithValue(context.Background(), auditKey, func(action, detail string) { audit(action, detail) })
	m := model.NewModel(&User{}).WithContext(ctx)
	m.SetAttribute("username", username)
	m.SetAttribute("email", email)
	m.SetAttribute("balance", 1000000)
	if err := m.Save(); err != nil {
		if torm.IsDuplicateError(err) {
			return nil, fmt.Errorf("邮箱已被注册")
		}
		return nil, err
	}
	return m, nil
}

// ImportProducts 泛型批量上架
func (s *Shop) ImportProducts(products []Product) (int64, error) {
	return torm.Table("shop_products").InsertMany(products)
}

// ChangePrice 改价：UPSERT（存在改价，不存在插入）
func (s *Shop) ChangePrice(sku, name string, price int) error {
	if s.driver == "sqlserver" {
		// SQL Server 无 ON CONFLICT，用 更新→不存在则插入 回退
		n, err := torm.Table("shop_products").Where("sku", "=", sku).Update(map[string]interface{}{"name": name, "price": price})
		if err != nil {
			return err
		}
		if n == 0 {
			_, err = torm.Table("shop_products").Insert(map[string]interface{}{"sku": sku, "name": name, "price": price, "stock": 0})
		}
		return err
	}
	_, err := torm.Table("shop_products").OnConflict("sku").DoUpdate("name", "price").
		Insert(map[string]interface{}{"sku": sku, "name": name, "price": price, "stock": 0})
	return err
}

// PlaceOrder 下单：事务 + FOR UPDATE 行锁 + 原子扣库存 + JSON 快照 + 明细批量
func (s *Shop) PlaceOrder(userID int64, items map[int64]int) (*model.BaseModel, error) {
	var order *model.BaseModel
	err := torm.Transaction(func(tx torm.TransactionInterface) error {
		total := 0
		snapshot := torm.JSONField{}
		itemRows := []map[string]interface{}{}

		for pid, qty := range items {
			// 行锁读库存（sqlite 无操作，mysql/pg 真实锁，mssql 表提示）
			row, err := torm.Table("shop_products").ForUpdate().
				InTransaction(tx).Where("id", "=", pid).First()
			if err != nil {
				return fmt.Errorf("商品 %d 不存在", pid)
			}
			stock := toInt(row["stock"])
			if stock < qty {
				return fmt.Errorf("商品 %v 库存不足: 剩%d 需%d", row["name"], stock, qty)
			}
			price := toInt(row["price"])
			total += price * qty
			snapshot[fmt.Sprint(pid)] = map[string]interface{}{"name": row["name"], "price": price, "qty": qty}

			// 原子扣减
			n, err := torm.Table("shop_products").InTransaction(tx).
				Where("id", "=", pid).Where("stock", ">=", qty).Decrement("stock", qty)
			if err != nil || n == 0 {
				return fmt.Errorf("扣减库存失败")
			}
			itemRows = append(itemRows, map[string]interface{}{
				"product_id": pid, "qty": qty, "price": price,
			})
		}

		order = model.NewModel(&Order{}).InTransaction(tx)
		seq := atomic.AddInt64(&s.seq, 1)
		order.SetAttribute("order_no", fmt.Sprintf("SO%d%06d%04d", time.Now().UnixNano()/1e6, userID, seq))
		order.SetAttribute("user_id", userID)
		order.SetAttribute("status", "pending")
		order.SetAttribute("total", total)
		order.SetAttribute("snapshot", snapshot)
		if err := order.Save(); err != nil {
			return err
		}
		oid := order.GetKey()
		for i := range itemRows {
			itemRows[i]["order_id"] = oid
		}
		if _, err := torm.Table("shop_order_items").InTransaction(tx).InsertBatch(itemRows); err != nil {
			return err
		}
		return nil
	})
	return order, err
}

// PayOrder 支付：状态机 + 积分 UPSERT 累计 + 支付时间指针字段
func (s *Shop) PayOrder(orderID, userID int64, amount int) error {
	return torm.Transaction(func(tx torm.TransactionInterface) error {
		row, err := torm.Table("shop_orders").InTransaction(tx).Where("id", "=", orderID).First()
		if err != nil {
			return err
		}
		if row["status"] != "pending" {
			return fmt.Errorf("订单状态不允许支付: %v", row["status"])
		}
		now := time.Now()
		if _, err := torm.Table("shop_orders").InTransaction(tx).Where("id", "=", orderID).
			Update(map[string]interface{}{"status": "paid", "paid_at": now}); err != nil {
			return err
		}
		// 余额原子扣减（防并发透支）
		n, err := torm.Table("shop_users").InTransaction(tx).
			Where("id", "=", userID).Where("balance", ">=", amount).Decrement("balance", amount)
		if err != nil || n == 0 {
			return fmt.Errorf("余额不足")
		}
		// 积分 UPSERT：首单建档，后续累计
		if s.driver == "sqlserver" {
			n, err := torm.Table("shop_points").InTransaction(tx).Where("user_id", "=", userID).
				Increment("points", amount/100)
			if err != nil {
				return err
			}
			if n == 0 {
				_, err = torm.Table("shop_points").InTransaction(tx).
					Insert(map[string]interface{}{"user_id": userID, "points": amount / 100})
			}
			return err
		}
		_, err = torm.Table("shop_points").InTransaction(tx).OnConflict("user_id").DoUpdate("points").
			Insert(map[string]interface{}{"user_id": userID, "points": amount / 100})
		return err
	})
}

// RefundOrder 退款：保存点嵌套事务（非 mssql）恢复库存 + 状态
func (s *Shop) RefundOrder(orderID int64) error {
	return torm.Transaction(func(tx torm.TransactionInterface) error {
		items, err := torm.Table("shop_order_items").InTransaction(tx).Where("order_id", "=", orderID).Get()
		if err != nil {
			return err
		}
		useSavepoint := s.driver != "sqlserver"
		sp := "sp_refund"
		if useSavepoint {
			if err := tx.Savepoint(sp); err != nil {
				return err
			}
		}
		for _, it := range items {
			if _, err := torm.Table("shop_products").InTransaction(tx).
				Where("id", "=", it["product_id"]).Increment("stock", toInt(it["qty"])); err != nil {
				if useSavepoint {
					tx.RollbackTo(sp)
				}
				return err
			}
		}
		if useSavepoint {
			if err := tx.ReleaseSavepoint(sp); err != nil {
				return err
			}
		}
		_, err = torm.Table("shop_orders").InTransaction(tx).Where("id", "=", orderID).
			Update(map[string]interface{}{"status": "refunded"})
		return err
	})
}

// CancelUser / RestoreUser 软删除
func (s *Shop) CancelUser(id int64) error {
	m := model.NewModel(&User{})
	if err := m.Find(id); err != nil {
		return err
	}
	return m.Delete() // 软删除
}
func (s *Shop) RestoreUser(id int64) error {
	// Find 会被软删除作用域过滤，恢复须用 RestoreByPK
	m := model.NewModel(&User{})
	return m.RestoreByPK(id)
}

// OrderList 分页 + Clause 组合筛选 + Pluck
func (s *Shop) OrderList(userID int64, status string, page int) (*torm.SimplePagination, error) {
	q := torm.Table("shop_orders").Where("user_id", "=", userID)
	if status != "" {
		q = q.WhereExpr(db.Or(db.Eq("status", status), db.Eq("status", "paid")))
	}
	return q.OrderBy("id", "DESC").Paginate(page, 10)
}

// HotProducts 热销榜：GroupBy + Having
func (s *Shop) HotProducts(minQty int) ([]map[string]interface{}, error) {
	return torm.Table("shop_order_items").
		Select("product_id", "SUM(qty) as total_qty").
		GroupBy("product_id").
		Having("SUM(qty) >= ?", minQty).
		OrderBy("total_qty", "DESC").Get()
}

// BigOrders 金额超过平均订单金额的订单：Where 值子查询
func (s *Shop) BigOrders() ([]map[string]interface{}, error) {
	avg := torm.Table("shop_orders").Select("AVG(total)")
	return torm.Table("shop_orders").Where("status", "=", "paid").
		Where("total", ">", avg).Get()
}

// UserOrderCounts SelectSub 相关子查询
func (s *Shop) UserOrderCounts() ([]map[string]interface{}, error) {
	return torm.Table("shop_users").Select("username").SelectSub(
		torm.Table("shop_orders").Select("COUNT(*)").WhereRaw("shop_orders.user_id = shop_users.id"),
		"order_cnt").Get()
}

// FinishedOrders Union：已支付 UNION 已退款
func (s *Shop) FinishedOrders() ([]map[string]interface{}, error) {
	return torm.Table("shop_orders").Select("order_no", "status").Where("status", "=", "paid").
		Union(torm.Table("shop_orders").Select("order_no", "status").Where("status", "=", "refunded")).Get()
}

// ProductDetail 缓存：标签缓存 + 改价失效
func (s *Shop) ProductDetail(id int64) (map[string]interface{}, error) {
	return torm.Table("shop_products").Where("id", "=", id).CacheWithTags(5*time.Minute, "products").First()
}

// ============================================================================
// 工具
// ============================================================================

func toInt(v interface{}) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	case []byte:
		var x int
		fmt.Sscanf(string(n), "%d", &x)
		return x
	}
	return -1
}
