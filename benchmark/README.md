# TORM Benchmark：torm vs GORM vs xorm vs 原生 database/sql

> 目标：在**同一 schema、同一数据集、同一底层驱动**下，对比 torm 与主流 Go ORM
> 的读写延迟与内存分配。用数据代替"从代码结构推断性能"。

## TL;DR（诚实版）

- **读路径 torm 与 GORM 同档**（raw 的 1.4× 左右），优于 xorm；map 结果集带来约 3× 内存分配（灵活性换内存）
- **单行插入 torm 最贴近原生**（1.02×），三 ORM 中最优
- **Join 是 torm 目前最弱项**（2.94×，GORM 1.31×）——map 结果集 + 每次调用重建 SQL 所致，已确认为真实差距而非测量误差
- **批量插入 torm 缺多行 VALUES API**：xorm/GORM 的 slice 批量插入生成单条多行 INSERT，比逐行快约 2×；torm 目前只能逐行 Exec（与 raw 持平）——这是明确的改进点
- **Count 等引擎主导场景所有 ORM ≈ raw**，ORM 开销可以忽略
- 跑分过程中还抓到一个测量陷阱并修正（见文末「Update 基准的 no-op 假象」）——**基准本身也需要被验证**

## 方法学（公平性约定）

| 维度 | 约定 |
|---|---|
| 底层驱动 | 四方全部使用 `modernc.org/sqlite`（纯 Go）。GORM 经 `sqlite.Dialector{Conn}` 复用同一连接池——**测的是 ORM 层开销，不是驱动差异** |
| 数据库 | SQLite 单文件（`testdata/bench.db`），WAL + `synchronous=NORMAL`，所有连接池 `MaxOpenConns=1` |
| 数据集 | 100,000 users + 200,000 posts，固定随机种子（seed=42）确定性生成，SQL 层构建，四方看到完全相同的数据 |
| 查询语义 | 每个基准四方执行**语义完全等价**的 SQL（同 WHERE/ORDER/LIMIT/列集/写入值） |
| API 风格 | 各 ORM 使用**惯用 API**（torm 链式 Table→map、GORM/xorm 结构体扫描）——API 形态是 ORM 设计的一部分，如实呈现 |
| 写操作 | Insert/BatchInsert 在事务内写入后回滚，保证数据集恒定；Update 每次写入**真实变化**（新时间戳），回滚开销四方均等 |
| 日志 | 四方全部静默（torm NullLogger / GORM Silent / xorm ShowSQL(false)） |
| 统计 | `go test -benchmem -count=3 -benchtime=1s`，取中位数 |

## 结果

> 机器：Intel i7-8550U @ 1.80GHz / 15GB / Linux 6.6 / go1.27.0 / modernc.org/sqlite v1.23.1
> ns/op 为中位数；括号内 = 相对 Raw 的倍数

### 延迟

| 基准 | Raw | torm | GORM | xorm |
|---|---|---|---|---|
| ReadByPK | 69,494 | 101,187 (1.46×) | 100,679 (1.45×) | 115,729 (1.67×) |
| ReadByEmail | 74,991 | 106,807 (1.42×) | 100,180 (1.34×) | 121,339 (1.62×) |
| ListPage(20行) | 302,868 | 426,299 (1.41×) | 377,855 (1.25×) | 478,573 (1.58×) |
| Count(10万行) | 13,053,392 | 12,853,251 (0.98×) | 12,414,993 (0.95×) | 12,791,294 (0.98×) |
| Join(20行) | 145,079 | 426,511 (2.94×) | 189,558 (1.31×) | 225,088 (1.55×) |
| Insert | 331,610 | 339,809 (1.02×) | 426,869 (1.29×) | 365,077 (1.10×) |
| Update | 6,258,903 | 5,910,483 (0.94×) | 4,810,707 (0.77×) | 6,970,891 (1.11×) |
| BatchInsert100 | 6,087,571 | 6,231,010 (1.02×) | 5,092,248 (0.84×) | 3,325,128 (0.55×) |

### 内存分配（B/op · allocs/op）

| 基准 | Raw | torm | GORM | xorm |
|---|---|---|---|---|
| ReadByPK | 1,600 · 50 | 5,593 · 101 | 5,102 · 96 | 7,252 · 204 |
| ReadByEmail | 1,616 · 50 | 5,591 · 101 | 4,970 · 93 | 6,972 · 202 |
| ListPage | 22,920 · 759 | 52,531 · 1120 | 29,689 · 879 | 52,102 · 1429 |
| Count | 496 · 16 | 4,881 · 55 | 3,064 · 41 | 3,033 · 90 |
| Join | 3,336 · 173 | 91,393 · 1351 | 10,051 · 304 | 18,699 · 525 |
| Insert | 899 · 20 | 1,058 · 25 | 8,090 · 92 | 3,717 · 65 |
| Update | 217 · 9 | 2,636 · 35 | 6,365 · 68 | 3,720 · 93 |
| BatchInsert100 | 54,324 · 1513 | 66,047 · 1712 | 113,512 · 1887 | 165,207 · 2873 |

## 分析

### 读路径：torm 与 GORM 同档，代价是内存

三个单行/分页读基准上，torm（1.41-1.46×）与 GORM（1.25-1.45×）处于同一档，
xorm 稳定慢 15-25%。torm 的链式构建器本身开销很小——差距主要来自结果载体：
`Table().Get()` 返回 `[]map[string]interface{}`，每行每列都有 map 分配与装箱
（ListPage 52KB/op vs raw 23KB/op）。这是 torm "免模型"灵活性的直接成本，
数据如实呈现。

### 写入：单行插入 torm 最贴近原生

Insert 基准 torm 仅 1.02×（GORM 1.29×、xorm 1.10×），内存分配 25 次/op 也接近 raw 的 20。
torm 的 `Insert(map)` 路径几乎没有多余动作。

### Join：torm 当前最弱项（2.94×）

排查确认不是测量误差：同一 SQL 文本，raw（预编译复用）143µs，
torm（每次调用重建 + map 结果）427µs，GORM 190µs。
差距由两部分构成：join 查询的 parse/plan 无法摊销，以及 20 行 × 3 列的 map 分配（91KB/op）。
**改进方向**：statement 缓存 + 强类型扫描路径（如 `GetInto(&structs)`）。

### 批量插入：xorm/GORM 的多行 VALUES 优势

xorm（0.55×）与 GORM（0.84×）的 slice 批量插入会生成**单条多行 INSERT**，
100 行一次 parse 一次写入；torm 与 raw 一样逐行 Exec（1.02×）。
**结论**：torm 需要批量插入 API（`InsertBatch([]map)` 生成多行 VALUES），
这是本基准发现的第一个可执行改进项。

### Update/Count：引擎主导，ORM 开销被淹没

真实单行 UPDATE（WAL 追加 + checkpoint fsync 摊销）约 5-6ms，四方差距 ±25%
主要是 checkpoint 调度噪声，不构成 ORM 优劣证据。Count 全表同理（≈13ms，全部 ≈1.0×）。

## Update 基准的 no-op 假象（测量陷阱复盘）

第一版数据中 torm/xorm 的 Update 曾"快"达 raw 的 1/77——追查发现：
SQLite 对**写入值与现值完全相同**的 UPDATE 走 no-op 快路径（不脏页、不写 WAL）。
当时 torm/xorm 基准写入的是固定值（第二次迭代起全是 no-op），
而 raw/GORM 写的是变化值（`age+1` / 新时间戳）， pay 的是真实写入成本。
**同一基准，语义不同**——修正为四方均写真实变化值后，数字落到同一量级。
教训：基准对比前，先验证各方"做的事情"真的一样。

## 如何复现

```bash
cd benchmark
go test -run xxx -bench . -benchmem -count=3 -benchtime=1s
```

- 首次运行自动构建数据集（约 10 秒）；`BENCH_REBUILD=1` 强制重建
- 只跑某项：`-bench 'ReadByPK'`；只跑某实现：`-bench 'Torm_'`
- 代码即本文全部基准的实现：`raw_test.go` / `torm_test.go` / `gorm_test.go` / `xorm_test.go`

## 结论（给 torm 的叙事校准）

数据支持的表述应该是：

- torm 的查询构建器**开销与 GORM 同档**，读延迟约为原生 SQL 的 1.4×，
  单行写入几乎零开销（1.02×）——"高性能"的准确含义是"ORM 层不成为瓶颈"，
  而不是"比别的 ORM 快一个数量级"
- map 结果集是有代价的（约 3× 内存分配），强类型扫描路径值得做
- Join 与批量插入是当前两个明确的改进点，已列入 roadmap

不支持的表述：任何"torm 比 GORM/xorm 快 N 倍"的说法——本基准中不存在这种数量级差异。
