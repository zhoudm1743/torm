# shop — TORM 全功能实战演练

用真实电商业务流（注册/上架/下单/支付/退款/报表/注销）串联 TORM 的核心能力，
每个场景都有断言，可当作"应用形态"的集成测试运行。

## 运行

```bash
go run ./example/shop                     # SQLite 内存库（零依赖）
go run ./example/shop -driver mysql       # MySQL（gofast 容器）
go run ./example/shop -driver postgres    # PostgreSQL
go run ./example/shop -driver sqlserver   # SQL Server
```

## 覆盖场景

| 场景 | TORM 能力 |
|---|---|
| 注册/重复邮箱 | FirstOrCreate 语义、唯一约束识别、Ctx 审计钩子(AfterCreateCtx) |
| 批量上架/改价 | 泛型 InsertMany、UPSERT(OnConflict/DoUpdate，mssql 回退) |
| 下单 | 事务 + FOR UPDATE 行锁 + 原子 Decrement + JSONField 快照 + 明细 InsertBatch |
| 超卖防护 | 5 协程抢 3 件：成交数与库存精确 |
| 支付 | 状态机、余额条件扣减、积分 UPSERT、*time.Time 指针字段 |
| 退款 | 保存点嵌套事务（mssql 自动跳过）恢复库存 |
| 注销/恢复 | 软删除 + RestoreByPK |
| 报表 | GroupBy+Having 热销榜、Where 值子查询、SelectSub、UNION |
| 缓存 | CacheWithTags + ClearCacheByTags 失效 |
| 类型化 | GetMany 到含 *time.Time 的 DTO |
| Dry Run | 迁移 DDL 预览（不执行） |

## 实战发现并已修复的问题

- InsertMany 把嵌入的 BaseModel 序列化成列（structFieldColumn 跳过匿名嵌入）
- 模型在事务内另取连接：MySQL/PG 脱离事务、SQLite 单连接死锁（新增 BaseModel.InTransaction）
- 迁移分析器忽略仅有 json 标签的字段（列缺失；现与 GORM 一致：导出字段默认是列）
- DeletedAt 等 Scanner/Valuer 结构体被映射成 JSON 列（MySQL 报 Invalid JSON text；现映射 DATETIME）
- 缓存双实例：ClearCacheByTags 清的是管理器 nil 缓存，查询写入的是包级默认缓存（GetCache 回落统一）
- JSONField.Value 返回 []byte 在 SQL Server NVARCHAR 列乱码（改返回 string）
