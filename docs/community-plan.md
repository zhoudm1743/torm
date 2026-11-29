# TORM 社区模块实施方案

> 目标：为 torm.site / inzj.cn 增加「社区」版块（论坛形态：版块 → 帖子 → 评论），Node.js + ORM + MySQL。本文档供实现 Agent 直接执行。

## 1. 基础设施（已就绪）

| 项 | 值 |
|---|---|
| 服务器 | `root@panel.inzj.cn`（密码 Zhou8384495@，expect+sshpass 均可） |
| MySQL | 容器 `1Panel-mysql-YAds`，root 密码 `mysql_krAWj8`，宿主 3306 已开放远程 |
| **业务库** | `torm_community`（utf8mb4） |
| **业务账号** | `torm` / `torm_Community2026`（仅该库权限，应用代码禁止用 root） |
| 主站 | 静态文件 `/opt/1panel/www/sites/inzj.cn/index`（openresty，80 端口） |

## 2. 技术选型

- Node.js 20 + **Fastify**（轻量、schema 校验原生）
- **Prisma ORM** + mysql8（schema 即文档，迁移 `prisma migrate deploy`）
- 鉴权：httpOnly Cookie + JWT（@fastify/jwt），密码 bcrypt(10)
- 校验：zod / fastify schema；限流：@fastify/rate-limit
- 前端：服务端渲染模板（eta/ejs）或轻量 SPA 均可，**视觉与主站一致**（绿色主题 #16a34a 系，直接复用 web/styles/main.css）
- Markdown 渲染：marked + DOMPurify（服务端 sanitize，防 XSS）

## 3. 数据模型（Prisma schema 要点）

```prisma
model User { id Int @id @default(autoincrement()) email String @unique username String @unique passwordHash String role String @default("user") createdAt DateTime @default(now()) posts Post[] comments Comment[] }
model Category { id Int @id @default(autoincrement()) slug String @unique name String description String? sort Int @default(0) posts Post[] }
model Post { id Int @id @default(autoincrement()) title String contentMd String @db.Text categoryId Int authorId Int viewCount Int @default(0) isPinned Boolean @default(false) isLocked Boolean @default(false) createdAt DateTime @default(now()) updatedAt DateTime @updatedAt category Category @relation(fields:[categoryId]) author User @relation(fields:[authorId]) comments Comment[] }
model Comment { id Int @id @default(autoincrement()) postId Int authorId Int contentMd String @db.Text createdAt DateTime @default(now()) post Post @relation(...) author User @relation(...) }
model Like { id Int @id @default(autoincrement()) userId Int targetType String targetId Int @@unique([userId,targetType,targetId]) }
```

初始版块种子：公告(announcements) / 问答(Q&A) / 分享(showcase) / 反馈(feedback)。

## 4. API 设计（REST，前缀 /api）

- `POST /api/auth/register` `{email,username,password}` → 发 cookie
- `POST /api/auth/login` / `POST /api/auth/logout` / `GET /api/auth/me`
- `GET /api/categories`（含每版帖子数）
- `GET /api/posts?category=&page=&q=`（分页 20/页，支持标题搜索）
- `POST /api/posts` `{title,contentMd,categoryId}`（需登录；限流 10/小时）
- `GET /api/posts/:id`（viewCount+1，含作者、评论）
- `POST /api/posts/:id/comments`（需登录）
- `POST /api/posts/:id/like` `DELETE` 同上（toggle）
- 管理端：`PATCH /api/posts/:id/pin|lock`、`DELETE /api/posts/:id`（role=admin）

错误格式统一 `{error: {code, message}}`；登录态 401。

## 5. 页面（路由）

| 路由 | 内容 |
|---|---|
| `/` | 版块列表 + 最新/热门帖子 |
| `/c/:slug` | 版块内帖子列表（分页） |
| `/p/:id` | 帖子详情 + 评论 + 回复框 |
| `/new` | 发帖（登录） |
| `/login` `/register` | 认证页 |
| `/u/:username` | 用户主页（帖子/评论历史） |

导航「社区」指向社区入口（建议独立子域 `community.inzj.cn`，也可路径 `/community`，二选一在反代决定）。

## 6. 部署（1Panel 环境）

1. 代码放 `/opt/community`，`.env`：`DATABASE_URL="mysql://torm:torm_Community2026@<宿主机IP>/torm_community"`、`JWT_SECRET`（随机32位）、`PORT=3000`
2. 运行方式：**docker-compose**（node:20-alpine + 构建 + 容器内 `node server.js`），1Panel 的「容器」管理或纯 docker 均可；重启策略 always
3. openresty 反代：新增 `/opt/1panel/www/conf.d/community.inzj.cn.conf`，80 端口 `proxy_pass http://127.0.0.1:3000`，`proxy_set_header` 同主站；HTTPS 等 acme 任务完成后再加 443
4. MySQL 连接走容器网络 `1Panel-mysql-YAds:3306` 或宿主机外网 IP

## 7. 安全清单

- bcrypt 哈希、JWT 放 httpOnly+SameSite=Lax cookie、CORS 白名单仅限主站域名
- 所有用户输入经 zod 校验；Markdown 必须服务端 sanitize 后输出
- rate-limit：登录 5 次/分/IP，发帖/评论 20 次/分
- 私密信息不进 git；.env 权限 600
- 数据库账号最小权限（已完成，勿用 root）

## 8. 里程碑

1. M1：Prisma schema + 迁移 + 种子数据，认证闭环（注册/登录/me）
2. M2：版块/帖子/评论 CRUD + 页面渲染 + 分页
3. M3：点赞、置顶/锁定、管理操作、限流与安全项
4. M4：反代上线、主站导航「社区」改指社区地址、端到端验收
