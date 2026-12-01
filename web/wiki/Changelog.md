# 更新日志

## [v1.6.1] - 2026-12-01

### 变更（行为）
- **表名命名策略统一**：推断逻辑收敛为单一实现 `db.InferTableName`（此前 db/migration/model 三处各有一份且单/复数规则不一致）。默认**复数化**（`User → users`），可用 `torm.SetSingularTable(true)` 切回单数，另支持 `torm.SetTablePrefix/SetTableSuffix`。显式 `TableName()/GetTableName()` 永不受配置影响。注意：模型层（AutoMigrate/模型元数据）此前默认为单数推断，未显式指定表名的存量模型迁移表名会发生变化；显式表名的项目不受影响。配置变更会自动清空模型元数据缓存立即生效。
- **移除第三方 ORM 标签兼容解析**：字段权限控制与 JSON 字段检测（`serializer:json`）不再读取 `gorm:"..."` 标签，只认 `torm:"..."`。存量使用 `gorm:"..."` 标签的模型需改写为 `torm` 标签。

### 重构
- 删除 db/migration 两处重复 pluralize 实现

## [v1.6.0] - 2026-12-01

### 新增
- **行锁**：FOR UPDATE / FOR SHARE（MySQL/PG 标准语法，SQL Server 表提示，SQLite 无操作）
- **UPSERT**：OnConflict(cols).DoUpdate(fields) / DoNothing（MySQL ON DUPLICATE KEY、PG/SQLite ON CONFLICT）
- **TransactionWithOptions**：隔离级别/只读 TxOptions 透传
- **Ctx 感知钩子**：8 个钩子的 XxxCtx(ctx) 可选变体 + 模型 WithContext
- **模型事务绑定**：BaseModel.InTransaction（事务内模型操作的正确姿势，修 SQLite 死锁/MySQL 脱事务）
- **Pluck / FirstOrCreate / FirstOrInit**（等值查询条件自动并入创建数据）
- **表别名与自连接**：Table("t AS a")、JOIN 条件支持全部比较运算符
- **缓存 singleflight**：GetOrSet 同 key 并发只加载一次（实测 10 协程 loader 10 次→1 次）
- **缓存计数器 Redis 语义**：Increment/Decrement 对缺失 key 从 0 开始
- **Config.SlowQueryThreshold**：慢查询 Warn 日志（毫秒阈值）
- **example/shop 实战回归网**：123 场景 x 4 库（SQLite/MySQL/PG/SQL Server），覆盖下单锁库存/防超卖/退款保存点/嵌套预加载/复合唯一/并发对账等真实业务流

### 修复（shop 实战驱动，12 项）
- InsertMany 把嵌入 BaseModel 序列化成列；迁移忽略仅 json 标签字段（列缺失）
- DeletedAt 等 Scanner/Valuer 结构体被映射为 JSON 列（MySQL 报 Invalid JSON text）
- 缓存双实例致 ClearCacheByTags 从未生效；JSONField.Value []byte 在 MSSQL NVARCHAR 乱码
- Load 预加载不识别模型类型化关联方法；嵌套预加载 tempParent 用错模型 + related 指针类型 panic
- unique_index 第二处解析开关仍设列级 Unique（复合约束失效）
- 空切片 IN 静默退化为全表（fail-closed）；WHERE 列名/操作符零清洗（白名单+fail-closed）
- UPDATE SET 顺序随机；First/Last/Paginate 状态污染；Save 对 MySQL changed 语义误报
- RETURNING 硬编码 id（现取模型主键）；双扫描路径规则分裂（统一委托）
- sanitizeTableName 吞空格致表别名失效；JOIN 只允许等值致自连接静默丢弃
- IS/IS NOT + nil 生成非法占位符 SQL（三库语法错误）

### 重构
- 条件渲染五处收口 renderCondition（补 Increment 路径清洗缺口）
- 表名解析三处委托 resolveModelTableName；扫描转换委托 setFieldValue

### 行为变更
- 空切片 IN 条件 fail-closed 为 1 = 0
- WHERE 非法列名/操作符 fail-closed
- 迁移把仅 json 标签的导出字段视为列（json:"-" 排除）

## [v1.4.1] - 2026-11-29

### 新增
- 时间字段支持精度档位：`:milli` / `:nano` / `:unix` / `:unixmilli` / `:unixnano`
- 时间字段支持自定义格式：`:format=Go时间布局`（如 `auto_create_time:format=2006-01-02`）
- int/int64 时间字段按精度写 Unix 秒/毫秒/纳秒戳；string 字段按精度或自定义布局格式化

### 修复
- 多时间字段模型最后一列被注入未转换的 time.Time（PostgreSQL 报长度溢出、MySQL 静默截断）

## [v1.4.0] - 2026-11-29

### 新增
- **SQL Server 完整支持**（go-mssqldb：@pN 占位符、OUTPUT INSERTED.id、OFFSET/FETCH 自动补 ORDER BY）
- 包级迁移入口 `torm.AutoMigrate(&User{})` / `torm.AutoMigrateOn(conn, ...)`
- QueryBuilder 补齐：WithConnection、Sum/Avg/Max/Min、Increment/Decrement、WithDeadline/Cancel/GetContext
- SelectRaw/FieldRaw 绑定参数修复；OrderByRaw/OrderField 表达式直通
- 端到端测试体系 e2e/（14 级别 × 3 数据库）+ docker/e2e-compose.yml

### 修复（重要）
- 字符串读取不再自动 Base64 解码（曾随机改写纯字母文本）
- 模型事件钩子（BeforeSave/AfterCreate 等）此前从不触发，现已生效（经 NewModel 创建）
- 重复键错误识别修复（MySQL 下 IsDuplicateError 恒 false）
- BelongsToMany 参数顺序统一为 Laravel 语义
- 时间戳按模型声明精确注入（无 updated_at 列的模型不再插入失败）
- AutoMigrate 无参调用不再静默迁移 base_model 表

### 行为变更
- `user.AutoMigrate()` 无参写法废弃，改用 `torm.AutoMigrate(&User{})`
- 读写分离 Hosts 列表为裸主机名（端口取 Config.Port）

本文档记录了 TORM 项目的所有重要变更。

## [v1.2.12] - 2024-12-20

 **重大重构版本！架构完全重写**

###  核心重构

####  架构重构
- **深度封装**: 对 database/sql 进行深度封装
- **统一连接管理**: 重新设计 DbManager 连接管理器
- **SQL 构建器分离**: 独立的 MySQL、PostgreSQL、SQLite 构建器
- **模型系统重构**: 完整的 BaseModel 实现

####  数据库连接
- **多连接支持**: 支持注册和管理多个命名数据库连接
- **连接池优化**: 可配置的最大连接数、空闲连接数、连接生命周期
- **读写分离**: 主从配置、负载均衡支持
- **优雅关闭**: CloseAll 方法关闭所有活动连接

####  查询构建器
- **链式调用**: 流畅的 API 设计
- **参数化查询**: 完全支持占位符，防止 SQL 注入
- **数组参数**: 原生支持 IN (?, ?, ?) 数组参数展开
- **跨数据库兼容**: 自动适配 MySQL(?) 和 PostgreSQL($N) 占位符

####  模型系统
- **BaseModel**: 完整的基础模型实现
- **时间戳管理**: 自动 created_at/updated_at
- **软删除**: SoftDelete 支持
- **访问器/修改器**: 字段获取器和设置器
- **JSON 字段**: 自动序列化/反序列化

####  关联关系
- **HasOne**: 一对一关联
- **HasMany**: 一对多关联
- **BelongsTo**: 反向关联
- **BelongsToMany**: 多对多关联（中间表）
- **预加载**: With 方法支持嵌套预加载

####  事务支持
- **自动事务**: Transaction 回调自动提交/回滚
- **嵌套事务**: Savepoint 支持
- **手动控制**: Begin/Commit/Rollback

####  缓存系统
- **内存缓存**: 高性能内存缓存实现
- **缓存标签**: 支持按标签清除缓存
- **Redis 适配器**: 可选的 Redis 缓存支持

####  数据库迁移
- **AutoMigrate**: 根据模型自动创建/更新表
- **智能差异检测**: 只更新必要的字段
- **跨数据库 DDL**: 自动生成数据库特定的 DDL

####  上下文支持
- **WithContext**: 传递 context.Context
- **WithTimeout**: 设置操作超时
- **取消支持**: 查询取消和超时错误处理

###  技术改进
- **错误处理**: 完整的错误码和上下文信息
- **日志系统**: 可配置的日志级别和 SQL 日志
- **属性测试**: 14 个核心属性的 PBT 测试覆盖

---

## [v1.3.0] - 2025-08-22

 **实现所有核心查询功能**

###  新增功能

####  增强 WHERE 查询方法
- **WhereNull/WhereNotNull**: 支持 NULL 值查询判断
- **WhereBetween/WhereNotBetween**: 支持范围查询，自动参数绑定
- **WhereExists/WhereNotExists**: 支持子查询存在性检查
- **完整模型支持**: 所有新方法均支持模型链式调用

```go
// 使用示例
user.WhereNotNull("email").
    WhereBetween("age", []interface{}{18, 65}).
    WhereExists("SELECT 1 FROM orders WHERE orders.user_id = users.id").
    Get()
```

####  高级排序功能
- **OrderRand**: 跨数据库随机排序，自动适配 MySQL/PostgreSQL/SQLite
- **OrderField**: 按字段值优先级排序
- **FieldRaw**: 原生字段表达式

```go
// 使用示例
query.OrderField("status", []interface{}{"premium", "active", "trial"}, "asc").
    OrderRand()
```

---

## [v1.1.0] - 2025-08-10

 **重大功能更新！实现高级功能**

###  新增功能

####  关联预加载系统
- **预加载管理器**: 解决 N+1 查询问题
- **模型集合**: 支持批量关联数据预载入
- **条件预载入**: 支持为关联查询添加自定义条件

```go
// 使用示例
collection := model.NewModelCollection(users)
collection.With("profile", "posts").Load(ctx)
```

####  分页器系统
- **简单分页器**: 标准分页功能
- **游标分页器**: 适用于大数据量的高性能分页
- **JSON 序列化**: 完整的分页信息输出

```go
// 使用示例
result, _ := query.Paginate(1, 20)
```

---

## [v1.0.0] - 2024-01-10

 **首个正式版本发布！**

###  核心功能

- 完整的数据库连接管理系统
- 支持 MySQL、PostgreSQL、SQLite
- 查询构建器
- 模型系统
- 事务处理
- 缓存系统
- 日志系统
- 数据迁移

###  文档

- 完整的 GitHub Wiki 文档
- 详细的 API 参考文档
- 丰富的使用示例

---

##  升级指南

### 从 v1.1.x 升级到 v1.2.x

```bash
go get github.com/zhoudm1743/torm@v1.2.12
go mod tidy
```

### 从 v1.0.x 升级到 v1.1.x

```bash
go get github.com/zhoudm1743/torm@v1.1.0
go mod tidy
```

---

##  版本规划

### v1.3.0 (计划中)
- [ ] 分布式事务支持
- [ ] 读写分离增强

### v2.0.0 (长期规划)
- [ ] 代码生成工具
- [ ] 图形化管理界面
- [ ] 云原生支持

---

** 如有升级问题，请查看 [故障排除文档](Troubleshooting) 或联系 zhoudm1743@163.com**
