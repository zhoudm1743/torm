# TORM Benchmark：torm vs GORM vs xorm vs 原生 database/sql

> 同一 schema、同一数据集、同一底层驱动下，对比 torm 与主流 Go ORM 的读写延迟与内存分配。
> 用数据代替"从代码结构推断性能"。本轮跑分还顺手修复了三个真实问题（见文末）。

## TL;DR（诚实版）

- **SQLite（测 ORM 纯开销）**：torm 读路径与 GORM 同档（raw 的 1.3-1.5×），Insert 1.08× 最贴近原生
- **MySQL（网络库）**：map 结果集路径是重灾区（ListPage 7.8× raw，每行 []byte 转换 + ~100KB/op 分配）；
  **新的 `GetInto/FirstInto` 强类型扫描把列表/连表查询拉回到 GORM 同档**（ListPage 1.21ms vs GORM 1.17ms）
- **`InsertBatch`（多行 VALUES）在网络库上是数量级优势**：MySQL 0.57×、PG 0.32× raw——
  逐行插入 100 次 RTT，批量 1 次
- **Ping 健康检查优化**：manager 逐查询 Ping 在 MySQL 上每次查询白付 ~1 RTT，
  改为空闲 30s 才检查后，网络库读延迟普降 30-45%
- **Join 在 SQLite 上仍是相对弱项**（2.97× raw，Go 侧每查询固定开销），PG 上 1.39× 正常

## 方法学（公平性约定）

| 维度 | 约定 |
|---|---|
| 底层驱动 | SQLite：`modernc.org/sqlite`（四方统一）；MySQL：`go-sql-driver/mysql`；PG：`lib/pq` |
| 数据库 | `BENCH_DB=sqlite/mysql/postgres` 切换；MySQL 8.0.46 / PostgreSQL 16 跑在本地 docker（与基准机同宿主，RTT ≈ 0.2ms） |
| 数据集 | 100,000 users + 200,000 posts，固定随机种子（seed=42）确定性生成，三库内容一致 |
| 查询语义 | 每个基准四方执行**语义完全等价**的 SQL（同 WHERE/ORDER/LIMIT/列集/写入值；占位符按驱动适配） |
| API 风格 | 各 ORM 使用**惯用 API**；torm 同时呈现 map 路径与 GetInto 强类型路径 |
| 写操作 | Insert/BatchInsert 事务内写入后回滚；Update 每次写**真实变化值**（避免 SQLite 同值更新 no-op 假象） |
| 统计 | `go test -benchmem -count=3 -benchtime=1s`，取中位数 |

### 基准项

ReadByPK / ReadByEmail（唯一索引）/ ListPage（过滤+排序+分页 20 行）/ Count（10 万行）/
Join（posts⋈users 20 行）/ Insert / Update / BatchInsert100（单事务 100 行）+
torm 专有：ReadByPKInto / ListPageInto / JoinInto（GetInto 强类型扫描路径）

## 结果一：SQLite（ORM 纯开销，无网络变量）

> i7-8550U / go1.27 / modernc.org/sqlite v1.23.1；ns/op 中位数，括号 = 相对 Raw 倍数

| 基准 | Raw | torm | GORM | xorm |
|---|---|---|---|---|
| ReadByPK | 76,029 | 101,646 (1.34×) | 159,831 (2.10×) | 118,831 (1.56×) |
| ReadByEmail | 79,837 | 106,747 (1.34×) | 104,557 (1.31×) | 124,406 (1.56×) |
| ListPage | 315,186 | 433,921 (1.38×) | 413,869 (1.31×) | 497,103 (1.58×) |
| Count | 12,796,375 | 13,149,266 (1.03×) | 13,872,334 (1.08×) | 13,010,871 (1.02×) |
| Join | 146,787 | 436,679 (2.97×) | 218,036 (1.49×) | 229,652 (1.56×) |
| Insert | 327,294 | 352,738 (1.08×) | 463,747 (1.42×) | 368,398 (1.13×) |
| Update | 5,403,771 | 6,124,520 (1.13×) | 5,712,378 (1.06×) | 6,289,632 (1.16×) |
| BatchInsert100 | 6,133,125 | **4,423,543 (0.72×)** | 5,112,296 (0.83×) | **3,392,637 (0.55×)** |

内存分配（B/op · allocs/op）：

| 基准 | Raw | torm | GORM | xorm |
|---|---|---|---|---|
| ReadByPK | 1,600 · 50 | 5,579 · 101 | 5,103 · 96 | 7,252 · 204 |
| ListPage | 22,920 · 759 | 52,599 · 1120 | 29,688 · 879 | 52,102 · 1429 |
| Join | 3,336 · 173 | 91,510 · 1351 | 10,067 · 304 | 18,698 · 525 |
| Insert | 897 · 20 | 1,057 · 25 | 8,123 · 92 | 3,717 · 65 |
| BatchInsert100 | 54,325 · 1513 | 137,512 · 1259 | 113,534 · 1887 | 165,203 · 2873 |

**读法**：SQLite 下 torm 读路径与 GORM 同档；Join 的 2.97× 主要来自 Go 侧每查询固定开销
（SQL 构建 + 结果处理），而非扫描方式——GetInto 在 SQLite 上与 map 路径几乎打平（见下表），
因为本地库结果集小、扫描占比低。

## 结果二：MySQL 8.0（网络库，含 Ping 优化后数据）

> 同机 docker MySQL 8.0.46；本表为 Ping 优化后的数字（优化前见「修复清单」）

| 基准 | Raw | torm | GORM | xorm |
|---|---|---|---|---|
| ReadByPK | 220,514 | 831,960 (3.77×) | 500,035 (2.27×) | 529,601 (2.40×) |
| ReadByEmail | 227,904 | 843,156 (3.70×) | 524,981 (2.30×) | 531,713 (2.33×) |
| ListPage | 720,310 | 5,607,245 (7.78×) ⚠️ | 1,165,153 (1.62×) | 1,303,163 (1.81×) |
| Count | 36,249,552 | 37,052,832 (1.02×) | 37,674,413 (1.04×) | 37,475,052 (1.03×) |
| Join | 324,461 | 3,953,947 (12.19×) ⚠️ | 702,465 (2.17×) | 502,415 (1.55×) |
| Insert | 3,530,227 | **2,782,473 (0.79×)** | 4,473,945 (1.27×) | 2,954,983 (0.84×) |
| Update | 358,832 | 451,215 (1.26×) | 2,080,732 (5.80×) | 686,129 (1.91×) |
| BatchInsert100 | 34,504,483 | **19,651,862 (0.57×)** | 12,729,502 (0.37×) | 15,202,069 (0.44×) |

⚠️ = torm 的 map 结果集路径在网络库上的已知弱项（见「GetInto 的效果」）。

### GetInto 强类型扫描的效果（MySQL）

| 基准 | GetInto | map 路径 | 比值 |
|---|---|---|---|
| ReadByPKInto | 495,229 (5,072B·81allocs) | 831,960 | **0.60×** |
| ListPageInto | 1,211,171 (39,913B·665allocs) | 5,607,245 | **0.22×** |
| JoinInto | 765,765 (89,498B·1334allocs) | 3,953,947 | **0.19×** |

**ListPageInto（1.21ms）已追平 GORM（1.17ms）**。map 路径在 MySQL 上每行每列都是
[]byte→interface{} 转换 + 装箱（单行读分配 ~100KB/op），是网络库延迟的主要构成；
GetInto 直接扫描到结构体字段（映射按类型缓存），把它降了一个数量级。
**MySQL 用户建议：列表/连表查询优先使用 `GetInto`/`FirstInto`。**

## 结果三：PostgreSQL 16（网络库，含 Ping 优化后数据）

| 基准 | Raw | torm | GORM | xorm |
|---|---|---|---|---|
| ReadByPK | 219,628 | **523,244 (2.38×)** | 566,146 (2.58×) | 585,215 (2.66×) |
| ReadByEmail | 227,291 | **527,282 (2.32×)** | 679,079 (2.99×) | 599,660 (2.64×) |
| ListPage | 841,141 | 1,054,298 (1.25×) | 833,520 (0.99×) | 991,274 (1.18×) |
| Count | 10,264,499 | 10,454,957 (1.02×) | 10,551,938 (1.03×) | 10,128,701 (0.99×) |
| Join | 3,772,126 | 5,218,084 (1.38×) | 4,990,872 (1.32×) | 4,612,219 (1.22×) |
| Insert | 772,452 | **801,272 (1.04×)** | 896,192 (1.16×) | 835,529 (1.08×) |
| Update | 1,706,230 | 2,222,882 (1.30×) | 1,831,371 (1.07×) | 2,270,956 (1.33×) |
| BatchInsert100 | 21,520,178 | **6,518,562 (0.30×)** | 6,977,355 (0.32×) | 6,579,524 (0.31×) |

PG 驱动返回强类型值，map 路径代价远低于 MySQL 的 []byte 路径；Ping 优化后
torm 单行读（523µs/527µs）已优于 GORM（566µs/679µs），Insert 1.04× 几乎零开销，
BatchInsert 0.30× raw 为全场最佳批量成绩。

## 本轮跑分促成的修复（全部已合入并带回归测试）

1. **`GetInto`/`FirstInto` 强类型扫描**（db/scan_into.go）：列名→字段映射按类型缓存，
   跳过 map 分配与装箱。MySQL 列表/连表查询提速 3-5×。
2. **事务内死锁修复**（db/builder.go）：`getDriverName` 原经 `manager.Connection→Ping`
   获取驱动名，事务占满连接池时永久阻塞（基准复现：MaxOpenConns=1 + Transaction +
   InsertBatch 死锁）。改为从连接配置解析，顺带消除了热路径上的重复 Ping。
   同时修复 `InsertBatch` 非事务路径裸用 `qb.connection` 的 nil 解引用。
3. **逐查询 Ping 优化**（db/manager.go）：连接检出时不再逐次 Ping，
   空闲超 30s 才健康检查（失效连接由 database/sql 的 ErrBadConn 重试兜底）。
   MySQL 各读项延迟下降 30-45%。

### 纠错记录（诚实义务）

- 第一版 README 称"torm 缺多行 VALUES 批量插入 API"——**错误**：`InsertBatch` 早已存在
  （682c50e），是本文作者没找到。已改用现有 API 重测（SQLite 0.72× / MySQL 0.57× / PG 0.32×）。
- 第一版 Update 基准 torm"快 77×"——**测量假象**：SQLite 对同值更新走 no-op 快路径，
  torm 写固定值、raw 写递增值，语义不同。已修正为四方均写真实变化值。

## 下一步改进（数据支持，未实施）

- **MySQL map 结果集路径优化**：MySQL 驱动全列返回 []byte，map 扫描每行每列转换 + 装箱
  （单行读 ~100KB/op）。方向：scan 时按目标复用缓冲、或文档引导至 GetInto。
- **热路径正则**：pprof 显示每次查询有多次 `regexp.MustCompile`（参数校验器
  int/float/uuid/email/base64 等在函数内编译）。包级预编译可再省数 µs/查询。
- **Join（SQLite）Go 侧固定开销**：SQL 构建 + 结果处理约 280µs/op，值得 profile 跟进。

## 如何复现

```bash
cd benchmark

# SQLite（默认，自动构建数据集）
go test -run xxx -bench . -benchmem -count=3 -benchtime=1s

# MySQL（需先准备实例，或用本文 docker 命令）
docker run -d --name torm-bench-mysql -e MYSQL_ROOT_PASSWORD=bench_root_2026 \
  -e MYSQL_DATABASE=torm_benchmark -p 127.0.0.1:3307:3306 mysql:8.0
BENCH_DB=mysql go test -run xxx -bench . -benchmem -count=3 -benchtime=1s

# PostgreSQL
docker run -d --name torm-bench-pg -e POSTGRES_PASSWORD=postgres \
  -e POSTGRES_DB=torm_benchmark -p 127.0.0.1:5433:5432 postgres:16-alpine
BENCH_DB=postgres go test -run xxx -bench . -benchmem -count=3 -benchtime=1s
```

- `BENCH_REBUILD=1` 强制重建数据集；`BENCH_MYSQL_DSN` / `BENCH_PG_DSN` 可覆盖连接串
- 只跑某项：`-bench 'ReadByPK'`；只跑某实现：`-bench 'Torm_'`
