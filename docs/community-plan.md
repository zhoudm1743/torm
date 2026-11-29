# TORM 社区模块实施方案

> 目标：为 torm.site / inzj.cn 增加「社区」版块（论坛形态：版块 → 帖子 → 评论），**Go + torm（自研 ORM）+ MySQL**。本文档供实现 Agent 直接执行。
>
> ⚠️ 安全约定：本文档**禁止记录任何密码/密钥**。凭据统一存放于服务器 1Panel 面板与本地私有笔记；数据库凭据以 `.env`（权限 600）注入，不进 git。

## 1. 基础设施（已就绪）

| 项 | 值 |
|---|---|
| 服务器 | `root@panel.inzj.cn`（密码见 1Panel 面板，expect+sshpass 均可） |
| MySQL | 容器 `1Panel-mysql-YAds`，root 密码见 1Panel 面板，宿主 3306 已开放远程（**建议尽快收敛为仅内网/白名单**） |
| **业务库** | `torm_community`（utf8mb4） |
| **业务账号** | `torm` / 密码见私有笔记（仅该库权限，应用代码禁止用 root） |
| 主站 | 静态文件 `/opt/1panel/www/sites/inzj.cn/index`（openresty，80 端口） |

## 2. 技术选型（Go 技术栈）

- Go 1.21+ + **Gin**（路由、中间件、绑定校验一体）
- **torm ORM**（`github.com/zhoudm1743/torm`，本仓库）+ mysql 驱动：模型即文档，建表用 `torm.AutoMigrate`，复合唯一索引等 DDL 用 `migration` 包补齐
- 鉴权：httpOnly Cookie + JWT（`github.com/golang-jwt/jwt/v5`），密码 `golang.org/x/crypto/bcrypt`（cost 10）
- 校验：Gin binding（go-playground/validator）；限流：`golang.org/x/time/rate` 中间件
- 前端：服务端渲染 `html/template`，**视觉与主站一致**（绿色主题 #16a34a 系，直接复用 web/styles/main.css）
- Markdown 渲染：`github.com/yuin/goldmark` + `github.com/microcosm-cc/bluemonday`（服务端 sanitize，防 XSS）
- 配置：`github.com/joho/godotenv` 读 `.env`

### 与 Node 方案的对照（存档）

Fastify→Gin、Prisma→torm、@fastify/jwt→golang-jwt、zod→validator、marked+DOMPurify→goldmark+bluemonday、eta/ejs→html/template。

### 后端架构（MVC）

经典 MVC 分层：**Model**（torm 模型，只做数据与关联）、**View**（html/template 模板）、**Controller**（Gin 处理器，解析请求/校验/组装响应）；Controller 与 Model 之间隔一层 Service 承载业务逻辑（认证、Markdown 渲染、点赞 toggle 等），中间件独立成包。

```
torm-community/
├── cmd/server/main.go      # 入口：加载配置 → 初始化 torm → AutoMigrate+种子 → 启动 Gin
├── internal/
│   ├── config/             # .env 配置加载
│   ├── models/             # M：User/Category/Post/Comment/Like（torm 模型 + 关联）
│   ├── views/              # V：html/template 模板与静态资源（复用主站 main.css）
│   ├── controllers/        # C：auth/post/comment/like/admin 处理器
│   ├── services/           # 业务逻辑层（Controller 不直接碰 Model）
│   ├── middleware/         # JWT 鉴权、限流、CORS、错误格式统一
│   └── routes/             # 路由注册（API + 页面）
├── .env                    # 凭据（600，不进 git）
├── Dockerfile              # 多阶段构建
└── docker-compose.yml
```

## 3. 数据模型（torm 模型要点）

```go
type User struct {
    torm.BaseModel
    ID           int       `json:"id" torm:"primary_key,auto_increment"`
    Email        string    `json:"email" torm:"type:varchar,size:100,unique"`
    Username     string    `json:"username" torm:"type:varchar,size:50,unique"`
    PasswordHash string    `json:"-" torm:"type:varchar,size:255"`
    Role         string    `json:"role" torm:"type:varchar,size:20,default:user"` // user / admin
    CreatedAt    time.Time `json:"created_at" torm:"auto_create_time"`
}

type Category struct {
    torm.BaseModel
    ID          int    `json:"id" torm:"primary_key,auto_increment"`
    Slug        string `json:"slug" torm:"type:varchar,size:50,unique"`
    Name        string `json:"name" torm:"type:varchar,size:50"`
    Description string `json:"description" torm:"type:varchar,size:255"`
    Sort        int    `json:"sort" torm:"type:int,default:0"`
}

type Post struct {
    torm.BaseModel
    ID         int       `json:"id" torm:"primary_key,auto_increment"`
    Title      string    `json:"title" torm:"type:varchar,size:200"`
    ContentMd  string    `json:"content_md" torm:"type:text"`
    CategoryID int       `json:"category_id" torm:"type:int,index"`
    AuthorID   int       `json:"author_id" torm:"type:int,index"`
    ViewCount  int       `json:"view_count" torm:"type:int,default:0"`
    IsPinned   bool      `json:"is_pinned" torm:"type:tinyint,default:0"`
    IsLocked   bool      `json:"is_locked" torm:"type:tinyint,default:0"`
    CreatedAt  time.Time `json:"created_at" torm:"auto_create_time"`
    UpdatedAt  time.Time `json:"updated_at" torm:"auto_update_time"`
}

type Comment struct {
    torm.BaseModel
    ID        int       `json:"id" torm:"primary_key,auto_increment"`
    PostID    int       `json:"post_id" torm:"type:int,index"`
    AuthorID  int       `json:"author_id" torm:"type:int,index"`
    ContentMd string    `json:"content_md" torm:"type:text"`
    CreatedAt time.Time `json:"created_at" torm:"auto_create_time"`
}

type Like struct {
    torm.BaseModel
    ID         int    `json:"id" torm:"primary_key,auto_increment"`
    UserID     int    `json:"user_id" torm:"type:int"`
    TargetType string `json:"target_type" torm:"type:varchar,size:20"` // post / comment
    TargetID   int    `json:"target_id" torm:"type:int"`
}
// Like 需复合唯一索引 uk_like (user_id, target_type, target_id)：AutoMigrate 后用 migration 包补 DDL
```

关联（预加载用）：`User.HasMany(Post)`、`Post.BelongsTo(User/Category)`、`Post.HasMany(Comment)`。

初始版块种子：公告(announcements) / 问答(qa) / 分享(showcase) / 反馈(feedback)。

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

## 6. 部署（1Panel 环境，已上线）

1. 代码放 `/opt/community/{torm,torm-community}`，`.env`（600）：`DB_HOST=1Panel-mysql-YAds`、`DB_USER=torm`、`DB_PASS`（见私有笔记）、`JWT_SECRET`（随机32位）、`PORT=3000`、`GIN_MODE=release`、`TZ=Asia/Shanghai`
2. 运行方式：**docker-compose + Dockerfile.runtime**（alpine + 本地交叉编译的二进制，**服务器零构建**；⚠️ 教训：禁止在这台小内存机器上跑多阶段编译，会把主机压垮）。容器 `torm-community`，`127.0.0.1:3000`，restart=always，加入 `1panel-network`
3. openresty 反代：`/opt/1panel/www/conf.d/community.inzj.cn.conf`，80 端口 `proxy_pass http://127.0.0.1:3000`（openresty 为 host 网络模式，直连宿主机回环）；HTTPS 等 acme 任务完成后再加 443
4. MySQL 连接走容器网络 `1Panel-mysql-YAds:3306`
5. go.mod 通过 `replace github.com/zhoudm1743/torm => ../torm`（本地联调）；服务器构建上下文为父目录 `/opt/community`，两个仓库并列拷贝
6. 发布流程：本地 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/server ./cmd/server` → 传服务器 → `docker build -f Dockerfile.runtime -t torm-community:latest ..` → `docker compose up -d`
7. **MySQL CLI 操作必须加 `--default-character-set=utf8mb4`**（docker exec 的 mysql 客户端默认 latin1，中文会双编码成乱码）

## 7. 安全清单

- bcrypt 哈希、JWT 放 httpOnly+SameSite=Lax cookie、CORS 白名单仅限主站域名
- 所有用户输入经 validator 校验；Markdown 必须经 bluemonday sanitize 后输出
- rate-limit：登录 5 次/分/IP，发帖/评论 20 次/分
- 私密信息不进 git；.env 权限 600；**文档/代码/提交信息中禁止出现任何凭据**
- 数据库账号最小权限（已完成，勿用 root）

## 8. 里程碑

1. M1：torm 模型 + AutoMigrate + 种子数据，认证闭环（注册/登录/me）✅
2. M2：版块/帖子/评论 CRUD + 页面渲染 + 分页 ✅
3. M3：点赞、置顶/锁定、管理操作、限流与安全项 ✅
4. M4：反代上线、主站导航「社区」改指社区地址、端到端验收 ✅（2026-11-29，http://community.inzj.cn 上线）

## 9. 安全事件备忘（2026-11）

本文档历史版本（commit c4de916）曾明文记录服务器 root 密码、MySQL root 密码与业务库密码，且已推送至公开仓库。**处置：所有凭据必须轮换（改密后历史泄露即失效），文档已脱敏；如需彻底清理可重写 git 历史，但轮换是必选项。**
