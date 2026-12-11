# 校园统一用户中心与学生身份核验服务（student-verifier）实施规范

> **版本**：v2.2（以实现为准的修订版）
> **目标域名**：`https://verify.njust.store`
> **上游身份中心**：`https://auth2.njust.store`（Casdoor）
> **学校统一身份认证**：`https://ids.njust.edu.cn/authserver`（金智学校系统，CAS 3.0 协议）
> **交付形态**：单个 Go 二进制文件，内嵌 HTML 前端，使用纯 Go SQLite 驱动，无外部运行时依赖

本文件描述当前已交付代码的实际形态。与初版 v2.0 的差异集中记录在附录 A。

---

## 目录

1. [架构总览与核心设计原则](#1-架构总览与核心设计原则)
2. [技术栈选型与工程目录结构](#2-技术栈选型与工程目录结构)
3. [数据库 Schema](#3-数据库-schema)
4. [统一响应格式与错误码字典](#4-统一响应格式与错误码字典)
5. [RESTful API 接口契约](#5-restful-api-接口契约)
6. [核心模块技术实现规范](#6-核心模块技术实现规范)
7. [工程实施路线图与完成情况](#7-工程实施路线图与完成情况)
8. [生产环境部署](#8-生产环境部署)
9. [附录 A：实施偏差记录](#9-附录-a实施偏差记录)
10. [附录 B：验证命令与验收清单](#10-附录-b验证命令与验收清单)

---

## 1. 架构总览与核心设计原则

### 1.1 核心设计原则

1. **零注册门槛**：用户从应用内 WebView 或 Web 课表取得学校金智学校系统 一次性票据（`ST-` 开头）后调用直登接口。服务端向学校 `p3/serviceValidate` 核销票据，按学号在 Casdoor 静默建号，写入 `verified_student` 标签，随即签发本服务会话令牌。
2. **账号能力交接**：用户在用户中心免旧密码设置独立密码，并跳转 Casdoor 账号中心绑定微信、QQ 与手机号。此后可脱离学校内网登录。
3. **三通道认证与防重放隔离**：校内直登、学校票据补认证、教育邮箱验证码补认证三条通道并存。数据库层以 `student_id` 主键与 `casdoor_user` 唯一索引保证「1 个账号中心账号对应 1 个学号」。
4. **配置分层与热更新**：`.env` 只承载引导配置，进程启动读取一次；学校系统地址、域名白名单、邮箱后缀、SMTP 全套、验证码策略、会话有效期、票据保留时长一律存放在 SQLite 的 `system_settings` 表，由后台接口热更新，写库后立即失效进程内缓存，不依赖重启。
5. **开源优先**：底层能力全部使用成熟库，不自行实现协议解析、加密算法与邮件传输。

### 1.2 全链路交互时序

```text
[用户端]                 [student-verifier]                  [Casdoor]              [学校系统]        [SMTP]
   │                            │                                │                     │                │
   ├─1. POST /api/auth/campus-login（rawUrl 或 ticket+service）──►│                     │                │
   │                            ├─2. GET /p3/serviceValidate ───────────────────────►│                │
   │                            │◄─3. 学号与姓名属性 ────────────────────────────────┤                │
   │                            ├─4. 写入 campus_tickets（主键冲突即重放）             │                │
   │                            ├─5. AddUser（不存在时）───────────►│                 │                │
   │                            ├─6. 签发 HS256 会话令牌            │                 │                │
   │◄─7. session_token（本地会话，不含官方令牌）─────────────────────┤                 │                │
   │                            │                                │                     │                │
   ├─8. GET /api/auth/login-url ─►├─9. 302 至 Casdoor 授权页 ─────►│                     │                │
   │                            │◄─10. 回调 code 与 state ────────┤                     │                │
   │                            ├─11. 换取访问令牌并读取账号名      │                     │                │
   │                            ├─12. 已绑定：正式会话；未绑定：待补认证会话              │                │
   │◄─13. 302 至前端，携带一次性换取码 ────────────────────────────┤                 │                │
   │                            │                                │                     │                │
   ├─14. POST /api/verify/school/ticket 或 /api/verify/email/* ──────►│                     │                │
   │                            ├─15. 建立学号绑定                  │                     │                │
   │                            ├─16. UpdateUser 回写 Tag 与 Properties ───────────────►│                │
   │                            ├─17. 重新签发正式会话令牌          │                     │                │
   │◄─18. 新 session_token ──────┤                                │                     │                │
   │                            │                                │                     │                │
   ├─19. POST /api/verify/email/send ───────────────────────────────────────────────────────────────────►│
```

### 1.3 会话令牌策略

登录态由本服务签发，算法 HS256，密钥来自 `SESSION_SECRET`（不少于 32 字节）。不使用「改写 Casdoor 密码后换票」的做法，原因是用户设置独立密码后服务端不再掌握明文，任何重置都会破坏用户凭证。

1. **声明字段**：`sid`（学号）、`role`（`student`、`admin`、`pending`）、`cau`（账号中心账号名，待补认证会话必填）、`jti`、`iss`、`iat`、`nbf`、`exp`。
2. **有效期**：取自 `system_settings` 的 `auth.session_ttl_hours`，默认 12 小时。校验时允许 30 秒时钟偏移。
3. **待补认证会话**：`role` 为 `pending`，`sid` 为空，只允许访问 `GET /api/user/profile` 与 `/api/verify/*`。其余需登录的接口返回 403 与错误码 `verification_required`。
4. **不代取官方令牌**：官方 `access_token` / `refresh_token` 一律由梨课程客户端通过 OAuth2 Authorization Code + PKCE(S256) 自行获取与刷新。服务端不持有组织级万能密码，也不模拟用户密码换票，因此不存在「换票失败是否阻断登录」的分支。
5. **令牌不落库**：会话无状态，吊销依赖有效期；轮换 `SESSION_SECRET` 会使存量令牌立即失效。随机初始密码只在单次请求内存中存在，不写入日志、数据库与审计表。

### 1.4 账号绑定模型

1. `student_profiles.student_id` 为主键，保证一个学号只有一份档案。
2. `student_profiles.casdoor_user` 建立部分唯一索引（`WHERE casdoor_user <> ''`），保证一个账号中心账号只能绑定一个学号。空字符串表示尚未绑定，不参与唯一性判定。
3. 校园直登时 `casdoor_user` 写入学号本身（Casdoor 账号名即学号）。已存在非空绑定时，直登不覆盖原值，避免覆盖微信或 QQ 的绑定结果。
4. OAuth 登录解析学号时先按 `casdoor_user` 查找，未命中再按 `student_id` 查找，以兼容「账号中心账号名即学号」的情形。
5. 绑定被占用时返回 409 与错误码 `conflict`，消息为「该账号中心账号已绑定其他学号」。

---

## 2. 技术栈选型与工程目录结构

### 2.1 技术依赖清单

| 用途 | 依赖 | 版本 |
| --- | --- | --- |
| 语言 | Go | 1.23.5 |
| Web 框架 | `github.com/gin-gonic/gin` | v1.12.0 |
| 身份中心客户端 | `github.com/casdoor/casdoor-go-sdk` | v1.63.0 |
| SQLite 驱动 | `modernc.org/sqlite` | v1.64.0（纯 Go，无 CGO） |
| 进程内缓存 | `github.com/patrickmn/go-cache` | v2.1.0 |
| 引导配置加载 | `github.com/joho/godotenv` | v1.5.1 |
| 会话令牌 | `github.com/golang-jwt/jwt/v5` | v5.4.0 |
| 前端 | Vue 3 全局构建版与 Tailwind CSS Play CDN | 通过 `go:embed` 内嵌单文件 |

依赖下载使用 `GOPROXY=https://goproxy.cn,direct`。

### 2.2 工程目录结构

```text
student-verifier/
├── main.go                         入口：加载配置、迁移、装配依赖、优雅停机、小时级清理任务
├── main_test.go                    入口级测试：优雅停机等待在途请求
├── internal/
│   ├── config/config.go            引导配置加载与校验，产出 SettingsSeed
│   ├── db/
│   │   ├── db.go                   SQLite 打开参数与版本化迁移
│   │   └── time.go                 全库统一的 RFC3339 时间文本
│   ├── logger/logger.go            slog JSON 日志
│   ├── settings/settings.go        运行期配置读写、校验、缓存与脱敏
│   ├── store/
│   │   ├── store.go                数据访问入口与领域错误
│   │   ├── profile.go              学生档案、票据核销、学号绑定
│   │   ├── verification.go         邮箱验证码
│   │   └── audit.go                审计日志
│   ├── schoolauth/client.go        学校系统票据核销（CAS 3.0 协议），JSON 与 XML 双格式解析
│   ├── identity/
│   │   ├── provider.go             身份中心接口与可选能力接口
│   │   └── casdoor.go              Casdoor 实现：建号、设密、换票、OAuth 换取、属性回写
│   ├── auth/token.go               HS256 会话令牌签发与校验
│   ├── mail/sender.go              SMTP 发送器与 Mock 模式
│   └── httpapi/
│       ├── router.go               路由表与依赖装配
│       ├── middleware.go           请求标识、日志、恢复、安全头、CORS、鉴权、角色校验
│       ├── response.go             统一响应信封与错误码
│       ├── handlers.go             直登、档案、设密、邮箱验证码
│       ├── verify.go               学校票据补认证
│       ├── ticket.go               票据入参解析（rawUrl 拆票）
│       ├── oauth.go                Casdoor OAuth2 授权、回调与换取
│       ├── admin.go                配置管理与概览
│       └── static.go               内嵌前端资源
├── web/index.html                  Vue 3 单页前端
├── deploy/
│   ├── student-verifier.service    systemd 单元
│   ├── Caddyfile.example           Caddy 反向代理示例
│   └── README.md                   部署与运维说明
├── docs/DESIGN_AND_SPEC.md         本文件
├── env/.env                        本地引导配置（不纳入版本控制）
├── .env.example                    引导配置模板
└── go.mod
```

---

## 3. 数据库 Schema

### 3.1 连接参数

```sql
PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
PRAGMA busy_timeout = 5000;
PRAGMA foreign_keys = ON;
```

连接池固定为单连接（`SetMaxOpenConns(1)`），SQLite 写入本身串行，多连接只会引入 `SQLITE_BUSY` 抖动。

### 3.2 表结构

迁移由 `schema_migrations` 表记录版本，按序执行，已执行版本跳过。

#### 表 1：`system_settings`（运行期配置）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `key` | TEXT 主键 | 配置键，点分命名 |
| `value` | TEXT NOT NULL | 配置值，统一按文本存储 |
| `updated_at` | TEXT NOT NULL | 最后更新时间，RFC3339 |

配置键与默认值：

| 键 | 默认值 | 说明 |
| --- | --- | --- |
| `cas.base_url` | `https://ids.njust.edu.cn/authserver` | 学校系统 基地址 |
| `cas.allowed_hosts` | `bkjw.njust.edu.cn,ehall2.njust.edu.cn` | 允许核销的 service 域名，逗号分隔 |
| `email.allowed_suffix` | `@njust.edu.cn` | 教育邮箱后缀 |
| `smtp.host` | 空 | SMTP 服务器 |
| `smtp.port` | `465` | SMTP 端口 |
| `smtp.username` | 空 | SMTP 账号 |
| `smtp.password` | 空 | SMTP 授权码，接口层固定脱敏 |
| `smtp.from` | 空 | 发件人显示名与地址 |
| `smtp.mock_enabled` | `false` | Mock 发信开关，开启后只写日志不投递 |
| `auth.session_ttl_hours` | `12` | 会话有效期，单位小时 |
| `auth.email_code_ttl_minutes` | `10` | 验证码有效期，单位分钟 |
| `auth.email_code_max_attempts` | `5` | 单条验证码最大校验次数 |
| `auth.email_code_cooldown_seconds` | `60` | 同一学号发码冷却，单位秒 |
| `security.ticket_retention_hours` | `72` | 票据记录保留时长，单位小时 |

#### 表 2：`student_profiles`（学生档案）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `student_id` | TEXT 主键 | 学号 |
| `cas_account` | TEXT NOT NULL DEFAULT '' | 学校系统返回的账号 |
| `email` | TEXT NOT NULL DEFAULT '' | 教育邮箱 |
| `casdoor_user` | TEXT NOT NULL DEFAULT '' | 已绑定的账号中心账号名 |
| `email_verified` | INTEGER NOT NULL DEFAULT 0 | 邮箱是否已验证 |
| `first_login_at` | TEXT NOT NULL | 首次建档时间 |
| `last_login_at` | TEXT NOT NULL | 最近登录时间 |
| `login_count` | INTEGER NOT NULL DEFAULT 0 | 登录次数 |

索引：`CREATE UNIQUE INDEX idx_student_profiles_casdoor_user ON student_profiles(casdoor_user) WHERE casdoor_user <> ''`。

#### 表 3：`campus_tickets`（票据核销记录）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `ticket_hash` | TEXT 主键 | `SHA256(ticket + "|" + service)` |
| `student_id` | TEXT NOT NULL | 核销得到的学号 |
| `service` | TEXT NOT NULL | 核销使用的 service |
| `client_ip` | TEXT NOT NULL | 来源地址 |
| `consumed_at` | TEXT NOT NULL | 核销时间 |

索引：`idx_campus_tickets_consumed_at`。主键冲突即判定为重放，返回 409。

#### 表 4：`email_verifications`（邮箱验证码）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | INTEGER 主键自增 | 记录标识 |
| `student_id` | TEXT NOT NULL | 学号 |
| `email` | TEXT NOT NULL | 接收验证码的邮箱 |
| `purpose` | TEXT NOT NULL | 用途，当前仅 `email_verify` |
| `code_hash` | TEXT NOT NULL | `SHA256(code + "|" + 学号 + "|" + purpose)` |
| `attempts` | INTEGER NOT NULL DEFAULT 0 | 已校验次数 |
| `expires_at` | TEXT NOT NULL | 过期时间 |
| `consumed_at` | TEXT 可空 | 消费时间，非空表示已使用 |
| `created_at` | TEXT NOT NULL | 创建时间 |

索引：`idx_email_verifications_student(student_id, purpose, created_at DESC)`。

#### 表 5：`audit_logs`（审计日志）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | INTEGER 主键自增 | 记录标识 |
| `event` | TEXT NOT NULL | 事件名 |
| `student_id` | TEXT NOT NULL DEFAULT '' | 相关学号 |
| `client_ip` | TEXT NOT NULL DEFAULT '' | 来源地址 |
| `detail` | TEXT NOT NULL DEFAULT '' | 补充信息，不得包含密码、授权码与验证码 |
| `created_at` | TEXT NOT NULL | 事件时间 |

索引：`idx_audit_logs_created_at`。

#### 表 6：`schema_migrations`（迁移版本）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `version` | INTEGER 主键 | 版本号 |
| `name` | TEXT NOT NULL | 迁移名称 |
| `applied_at` | TEXT NOT NULL | 执行时间 |

### 3.3 迁移版本

| 版本 | 名称 | 内容 |
| --- | --- | --- |
| 1 | 初始表结构 | 建立上述六张表与索引 |
| 2 | 账号中心账号唯一约束 | 先消解历史重复（同一账号仅保留最早建档的一行，其余置空），再建立 `casdoor_user` 部分唯一索引 |

---

## 4. 统一响应格式与错误码字典

### 4.1 统一 JSON 响应结构

所有接口返回同一信封，成功与失败互斥。

```json
{"ok": true, "data": {"...": "..."}}
```

```json
{"ok": false, "error": {"code": "invalid_request", "message": "请求体格式错误"}}
```

约定：

1. `data` 仅在成功时出现，`error` 仅在失败时出现。
2. `message` 为可直接展示给终端用户的中文短句。
3. 请求体上限 1 MB，JSON 解码启用 `DisallowUnknownFields`，出现未声明字段即报错。
4. 每个响应带 `X-Request-Id` 头，与日志中的 `request_id` 一致。

### 4.2 业务错误码字典

| 错误码 | 常配 HTTP 状态 | 含义 |
| --- | --- | --- |
| `invalid_request` | 400 | 入参缺失、格式错误或校验未通过 |
| `unauthorized` | 401 | 缺少令牌、令牌无效或过期 |
| `verification_required` | 403 | 会话尚未绑定学号，需先完成补认证 |
| `forbidden` | 403 | 权限不足，或票据学号与当前账号不一致 |
| `not_found` | 404 | 资源或接口不存在 |
| `conflict` | 409 | 票据重放，或账号中心账号已被其他学号占用 |
| `rate_limited` | 429 | 触发限流或发码冷却 |
| `upstream_failed` | 502 | 学校系统、账号中心或 SMTP 侧失败 |
| `internal_error` | 500 | 服务内部错误 |
| `unhealthy` | 503 | 仅用于 `/healthz`，数据库不可用 |

### 4.3 限流阈值

| 场景 | 阈值 | 维度 |
| --- | --- | --- |
| 校内直登与票据补认证 | 30 次每分钟 | 来源地址 |
| 设置密码 | 10 次每 10 分钟 | 学号 |
| 发送验证码 | 5 次每小时 | 学号 |
| 发送验证码冷却 | 由 `auth.email_code_cooldown_seconds` 控制，默认 60 秒 | 学号 |

---

## 5. RESTful API 接口契约

### 5.1 服务级接口

#### 1. `GET /healthz`

无需令牌。返回服务与数据库连通状态。

```json
{"ok": true, "data": {"status": "ok", "version": "0.5.0", "uptimeSeconds": 3600, "time": "2025-12-10T12:00:00Z"}}
```

数据库不可用时返回 503，`error.code` 为 `unhealthy`。

#### 2. `GET /`

无需令牌。返回内嵌前端单页 `web/index.html`，`Content-Type` 为 `text/html; charset=utf-8`。

### 5.2 认证接口

#### 3. `POST /api/auth/campus-login`

无需令牌。核销学校系统 票据，静默建号并签发会话令牌。

请求体，两种写法择一：

```json
{"rawUrl": "https://bkjw.njust.edu.cn/index?ticket=ST-123456"}
```

```json
{"ticket": "ST-123456", "service": "https://bkjw.njust.edu.cn/index"}
```

`rawUrl` 与 `raw_url` 两种字段名均接受。同时提供回跳地址与显式字段时，以回跳地址为准，显式字段只做一致性校验，冲突返回 400。

响应：

```json
{
  "ok": true,
  "data": {
    "token": "eyJhbGciOiJIUzI1NiIs...",
    "tokenType": "Bearer",
    "expiresAt": "2025-12-10T22:00:00Z",
    "isNewUser": true,
    "student": {"studentId": "2026000001", "email": "2026000001@njust.edu.cn", "emailVerified": false, "role": "student"},
    "accountCenterUrl": "https://auth2.njust.store/account"
  }
}
```

响应不含官方令牌。梨课程用户中心的 `access_token` / `refresh_token` 由客户端通过 OAuth2 Authorization Code + PKCE(S256) 自行获取与刷新，服务端不代取。

失败场景：service 不在白名单返回 400；票据无效或已使用返回 401；票据重放返回 409；账号中心不可用返回 502。

#### 4. `GET /api/auth/login-url`

无需令牌。返回账号中心授权地址，同时登记一次性授权状态。

```json
{"ok": true, "data": {"authorizeUrl": "https://auth2.njust.store/login/oauth/authorize?client_id=...&state=...", "expiresIn": 600}}
```

`authorizeUrl` 中的 `redirect_uri` 由 `PUBLIC_BASE_URL` 拼接为 `{PUBLIC_BASE_URL}/api/auth/callback`，必须与账号中心应用登记的重定向地址一致。授权状态有效期 600 秒，一次性。

#### 5. `GET /api/auth/callback`

由账号中心重定向到浏览器，不返回 JSON。

成功时 302 至 `{PUBLIC_BASE_URL}/?oauthCode=<一次性换取码>`，失败时 302 至 `{PUBLIC_BASE_URL}/?oauthError=<错误说明>`。一次性换取码有效期 60 秒，只能使用一次。

错误说明取值：账号中心返回错误、回调参数不完整、授权状态已失效、账号中心登录失败。令牌不进入跳转地址。

#### 6. `POST /api/auth/oauth-exchange`

无需令牌。用一次性换取码取回登录态。

```json
{"code": "一次性换取码"}
```

已绑定学号时返回正式会话：

```json
{
  "ok": true,
  "data": {
    "token": "eyJhbGciOiJIUzI1NiIs...",
    "tokenType": "Bearer",
    "expiresAt": "2025-12-10T22:00:00Z",
    "pending": false,
    "student": {"studentId": "2026000001", "email": "2026000001@njust.edu.cn", "emailVerified": false, "role": "student"},
    "casdoorUser": "wechat_abc123",
    "accountCenterUrl": "https://auth2.njust.store/account"
  }
}
```

未绑定学号时返回待补认证会话，`pending` 为 `true`，`student` 为 `null`：

```json
{"ok": true, "data": {"token": "...", "tokenType": "Bearer", "expiresAt": "...", "pending": true, "student": null, "casdoorUser": "wechat_abc123", "accountCenterUrl": "..."}}
```

换取码不存在、已使用或已过期时返回 400。

### 5.3 用户接口

以下接口需要请求头 `Authorization: Bearer <token>`。

#### 7. `GET /api/user/profile`

已绑定学号时：

```json
{
  "ok": true,
  "data": {
    "pending": false,
    "student": {"studentId": "2026000001", "email": "2026000001@njust.edu.cn", "emailVerified": true, "role": "student"},
    "casdoorUser": "2026000001",
    "account": {"centerUrl": "https://auth2.njust.store/account", "casdoorUser": "2026000001"},
    "bindings": {"schoolBound": true, "emailBound": true}
  }
}
```

待补认证会话：

```json
{"ok": true, "data": {"pending": true, "student": null, "casdoorUser": "wechat_abc123", "account": {"centerUrl": "...", "casdoorUser": "wechat_abc123"}, "bindings": {"schoolBound": false, "emailBound": false}}}
```

`bindings.schoolBound` 表示存在 学校系统账号记录，`bindings.emailBound` 表示教育邮箱已验证。`student.role` 取值 `student` 或 `admin`。

#### 8. `POST /api/user/set-password`

已绑定学号的会话方可调用，待补认证会话返回 403 与 `verification_required`。

```json
{"password": "abc12345", "confirmPassword": "abc12345"}
```

密码规则：长度 8 到 72 个字符，不含空白字符，不等于学号，同时包含字母与数字。

```json
{"ok": true, "data": {"passwordSet": true, "message": "站内密码已更新，可使用学号与密码登录账号中心"}}
```

### 5.4 补认证接口

#### 9. `POST /api/verify/school/ticket`

已绑定会话用于复核，待补认证会话用于建立绑定。请求体与接口 3 相同。

响应：

```json
{
  "ok": true,
  "data": {
    "token": "新会话令牌",
    "tokenType": "Bearer",
    "expiresAt": "2025-12-10T22:00:00Z",
    "student": {"studentId": "2026000002", "email": "2026000002@njust.edu.cn", "emailVerified": false, "role": "student"},
    "casdoorSynced": true,
    "isNewUser": false
  }
}
```

1. 返回的 `token` 必须覆盖本地旧令牌，待补认证会话由此升级为正式会话。
2. `casdoorSynced` 表示是否成功回写账号中心的 `Tag` 与 `Properties`，失败不影响本地绑定。
3. 已绑定会话提交的票据学号必须与当前学号一致，否则返回 403。
4. 票据重放返回 409；账号中心账号已被其他学号占用返回 409；票据无效返回 401。

#### 10. `POST /api/verify/email/send`

```json
{"studentId": "2026000001", "email": "2026000001@njust.edu.cn"}
```

已绑定会话可省略两个字段，服务端按令牌中的学号与 `email.allowed_suffix` 推导；待补认证会话必须提供 `studentId`。显式提供的邮箱必须满足「本地部分等于学号，后缀等于配置后缀」。

```json
{"ok": true, "data": {"expiresIn": 600, "email": "2***@njust.edu.cn"}}
```

冷却期内返回 429，并带 `Retry-After` 头。

#### 11. `POST /api/verify/email/confirm`

```json
{"studentId": "2026000001", "code": "123456"}
```

待补认证会话必须提供 `studentId`。已绑定会话的响应：

```json
{"ok": true, "data": {"emailVerified": true, "email": "2***@njust.edu.cn", "casdoorSynced": true}}
```

待补认证会话额外返回升级后的令牌与档案：

```json
{"ok": true, "data": {"emailVerified": true, "email": "2***@njust.edu.cn", "casdoorSynced": true, "token": "...", "tokenType": "Bearer", "expiresAt": "...", "student": {"studentId": "2026000003", "email": "...", "emailVerified": true, "role": "student"}}}
```

验证码错误累加校验次数，达到 `auth.email_code_max_attempts` 后返回 429；验证码过期或已使用返回 400。

### 5.5 管理员接口

需要 `role` 为 `admin` 的会话，由 `ADMIN_STUDENT_IDS` 判定。

#### 12. `GET /api/admin/settings`

```json
{"ok": true, "data": {"items": [{"key": "smtp.host", "value": "smtp.exmail.qq.com", "secret": false, "updatedAt": "2025-12-10T12:00:00Z"}], "editableKeys": ["auth.email_code_cooldown_seconds", "..."]}}
```

`smtp.password` 的 `value` 固定返回 `******`，`secret` 为 `true`。

#### 13. `PUT /api/admin/settings`

```json
{"items": {"smtp.host": "smtp.exmail.qq.com", "auth.session_ttl_hours": "24"}}
```

```json
{"ok": true, "data": {"items": ["..."], "updated": ["auth.session_ttl_hours", "smtp.host"]}}
```

1. 单次最多更新 32 个配置项。
2. 每个键写库前做类型与取值校验，任一失败整批回滚。
3. 密钥类字段提交空字符串表示保持原值。
4. 写入成功后立即失效进程内缓存，下一个请求即生效。

#### 14. `GET /api/admin/settings/catalog`

```json
{"ok": true, "data": {"catalog": [{"key": "smtp.host", "label": "SMTP 服务器", "group": "SMTP"}]}}
```

#### 15. `POST /api/admin/settings/smtp-test`

```json
{"to": "someone@example.com"}
```

```json
{"ok": true, "data": {"sent": true, "mock": false, "latencyMs": 218}}
```

`mock` 为 `true` 表示当前处于 Mock 发信状态，邮件未真实投递。

#### 16. `GET /api/admin/overview`

```json
{
  "ok": true,
  "data": {
    "students": 12,
    "events24h": 30,
    "uptimeSeconds": 3600,
    "recentAudits": [{"id": 1, "event": "campus_login", "studentId": "2026000001", "clientIp": "10.0.0.1", "detail": "new_user=true", "createdAt": "2025-12-10T12:00:00Z"}],
    "config": {"casBaseUrl": "...", "allowedHosts": ["..."], "emailSuffix": "@njust.edu.cn", "smtpHost": "...", "smtpPort": 465, "smtpUsername": "...", "smtpPassword": "true", "smtpMock": false, "sessionHours": 12, "codeTtlMinute": 10}
  }
}
```

`config.smtpPassword` 是字符串形式的布尔值，表示是否已设置授权码。

---

## 6. 核心模块技术实现规范

### 6.1 Casdoor 集成

1. **静默建号与账号归并**：`EnsureStudent` 先按学号查本地 `student_profiles`，若 `casdoor_user` 非空则直接复用该账号（例如 `922110800724` 已绑 `user_qs38p7`），只做属性回写，严禁按学号另建；本地无绑定时再调用 `GetUser` 判断账号是否存在。确实不存在时才生成 24 字节随机密码（十六进制表示），调用 `AddUser` 写入 `Owner`、`Name`（学号）、`DisplayName`、`Email`、`EmailVerified`、`IsVerified`、`Tag`、`Password`，并在 `Properties` 写入 `student_id` 与 `verified_by`。返回「是否新建」与本次随机密码。
2. **免旧密码设密**：`SetPassword` 调用 SDK 的 `SetPassword(org, name, "", newPassword)`，空旧密码由应用级凭证授权。
3. **不代取官方令牌**：官方 `access_token` / `refresh_token` 由梨课程客户端走 OAuth2 Authorization Code + PKCE 自行获取，本服务不实现 Password Grant、ImpersonateUser 或任何服务端代签路径。
4. **OAuth 换取身份**：`ExchangeCode` 先调用 `GetOAuthToken(code, "")` 取得访问令牌，再用 `ParseJwtToken` 以 `CASDOOR_CERTIFICATE` 在本地验签并解析，从令牌中取得账号名。不调用任何以“当前登录用户”为前提的管理接口，因此不受 Casdoor 逐请求授权策略影响。取得账号名后再调用一次 `GetUser` 补全头像与属性，该步骤失败只告警并回退到令牌内的字段，不阻断登录。`CASDOOR_CERTIFICATE` 为必填项，启动时校验其可解析。
5. **属性回写**：`MarkVerified` 先 `GetUser` 取回完整账号，仅增量修改 `Tag = verified_student`、`IsVerified = true`、`Properties["student_id"]`、`Properties["verified_by"]`，再 `UpdateUser` 回写。不构造不完整对象，避免清空未触及的字段。

### 6.2 学校票据验签与防重放

1. **协议**：请求 `{cas.base_url}/p3/serviceValidate?service=<encoded>&ticket=<ticket>&format=JSON`，超时 10 秒，禁止跟随重定向。响应优先按 JSON 解析，失败时回退 XML 解析。
2. **结果区分**：`authenticationFailure` 映射为 `ErrInvalidTicket`（业务失败，返回 401）；网络或解析异常映射为上游故障（返回 502）。
3. **service 白名单**：`ValidateServiceURL` 要求协议为 http 或 https，主机名严格匹配 `cas.allowed_hosts`，且不得包含用户信息，防止开放重定向与 SSRF。
4. **防重放**：以 `SHA256(ticket + "|" + service)` 作为 `campus_tickets` 主键。插入冲突即判定重放，返回 409。此约束在数据库层生效，多实例部署时同样有效。
5. **清理**：进程每小时删除超过 `security.ticket_retention_hours` 的票据记录，同时清理过期验证码。

### 6.3 票据入参解析

1. 接受三种写法：`rawUrl`、`raw_url`、`ticket` 与 `service` 分开提供。
2. 解析回跳地址时，先按 `&` 切分原始查询串，逐段剔除键为 `ticket` 的片段，再拼回地址。不重新编码查询串，避免 `service` 的既有形态被改写而导致核销失败。
3. 移除地址片段（`#` 之后部分），片段不会发送到服务端，不应出现在 `service` 中。
4. 长度上限：`ticket` 512 字符，`service` 2048 字符，回跳地址 4096 字符。
5. 回跳地址与显式字段冲突时返回 400，避免出现「核销的 service 与记录的不一致」。

### 6.4 邮箱验证

1. **仅限本人邮箱**：邮箱必须是「学号 + `email.allowed_suffix`」，本地部分与学号不区分大小写比较。禁止把验证码发送到任意地址。
2. **只存摘要**：`code_hash` 为 `SHA256(code + "|" + 学号 + "|" + purpose)`，数据库中不存在验证码明文。
3. **常时间比较**：校验使用 `subtle.ConstantTimeCompare`。
4. **一次性消费**：校验通过后写入 `consumed_at`，重复提交返回 400。
5. **Mock 模式**：`smtp.mock_enabled` 为真时只写日志，不建立 SMTP 连接。接口不返回验证码，避免误开该开关后形成任意学号的验证码泄露。
6. **传输加密**：465 端口使用隐式 TLS，其余端口在服务器支持时升级为 STARTTLS。不提供明文发信模式。

### 6.5 鉴权与角色

中间件顺序为：请求标识、panic 恢复、访问日志、安全响应头、CORS。

1. `authRequired` 解析 Bearer 令牌，将 `sid`、`role`、`cau` 写入请求上下文。
2. `studentRequired` 拦截 `pending` 会话，返回 403 与 `verification_required`。
3. `adminRequired` 要求 `role` 为 `admin`。
4. CORS 仅对 `PUBLIC_BASE_URL` 同源放行，且只允许 `Authorization`、`Content-Type`、`X-Request-Id` 三个请求头。

### 6.6 配置热更新

1. 启动时把 `SettingsSeed` 中的键以 `INSERT ... ON CONFLICT DO NOTHING` 写入，已存在的键不覆盖。
2. 读取带 5 分钟进程内缓存，写入成功后立即失效对应键，不等待过期。
3. 后台接口写入前逐键校验：URL 必须可解析且为 http 或 https；域名列表逐项校验；邮箱后缀必须以 `@` 开头；端口、小时、次数、冷却秒数必须为正整数且在合理区间。
4. 审计表只记录被修改的键名，不记录键值。

---

## 7. 工程实施路线图与完成情况

| 阶段 | 内容 | 状态 |
| --- | --- | --- |
| Phase 1 | 基础骨架、配置分层、SQLite 初始化与迁移 | 已完成 |
| Phase 2 | 学校票据核销、service 白名单、双格式解析、单元测试 | 已完成 |
| Phase 3 | Casdoor 集成、静默建号、会话令牌、免旧密码设密 | 已完成 |
| Phase 4 | 邮箱验证码、Mock 与真实 SMTP、管理员配置热更新 | 已完成 |
| Phase 5 | 内嵌单页前端与全链路联调 | 已完成 |
| Phase 6 | 交叉编译与生产部署配置 | 已完成 |

第 5 阶段前端采用 Vue 3 全局构建版与 Tailwind CSS Play CDN，单文件交付，无 Node 构建流程。初版计划使用的 Alpine.js 已按项目要求替换。

---

## 8. 生产环境部署

部署步骤、目录规划、编译命令、运维与排障清单见 `deploy/README.md`。本节只记录部署必须满足的三条约束。

1. **域名一致性**：Caddy 站点域名必须与后端 `PUBLIC_BASE_URL` 完全一致（含协议），否则账号中心 OAuth 回调地址会拼错。
2. **数据目录可写**：`SQLITE_PATH` 所在目录必须对服务用户可写，SQLite 会在同目录生成 `-wal` 与 `-shm` 文件。
3. **单实例运行**：OAuth 授权状态与一次性换取码存放在进程内缓存。部署多个实例时，回调请求与换取请求必须命中同一实例，否则返回「授权状态已失效」。当前部署形态为单机单进程。

引导配置项（`env/.env` 或 systemd 的 `EnvironmentFile`）：

| 变量 | 必填 | 说明 |
| --- | --- | --- |
| `APP_ENV` | 是 | `development` 或 `production`，生产环境强制校验 `SESSION_SECRET` |
| `PORT` | 是 | 监听端口，默认 8080 |
| `PUBLIC_BASE_URL` | 是 | 对外访问地址，用于拼接 OAuth 回调与前端跳转 |
| `SQLITE_PATH` | 是 | 数据库文件路径 |
| `LOG_LEVEL` | 否 | `debug`、`info`、`warn`、`error`，默认 `info` |
| `SESSION_SECRET` | 生产必填 | 会话令牌密钥，不少于 32 字节 |
| `ADMIN_STUDENT_IDS` | 否 | 管理员学号，逗号分隔 |
| `CASDOOR_ENDPOINT` | 是 | 账号中心地址 |
| `CASDOOR_CLIENT_ID` | 是 | 应用客户端标识 |
| `CASDOOR_CLIENT_SECRET` | 是 | 应用客户端密钥 |
| `CASDOOR_ORGANIZATION_NAME` | 是 | 组织名 |
| `CASDOOR_APPLICATION_NAME` | 是 | 应用名 |
| `CASDOOR_CERTIFICATE` | 是 | 账号中心证书 PEM，用于本地校验访问令牌签名，启动时校验可解析 |

运行期初始值（首次启动写入 `system_settings`，之后由后台维护）：`SCHOOL_AUTH_BASE_URL`、`ALLOWED_SCHOOL_HOSTS`、`ALLOWED_EMAIL_SUFFIX`、`SMTP_HOST`、`SMTP_PORT`、`SMTP_USER`、`SMTP_PASS`、`SMTP_FROM`。

---

## 9. 附录 A：实施偏差记录

### 偏差 1：会话令牌策略（已确认）

初版要求直登接口返回账号中心标准访问令牌，并为老用户临时改写密码后换票。该做法会破坏用户已设置的独立密码。现改为自有 HS256 会话令牌承担登录态，首次静默建号时顺带换取一次账号中心令牌作为可选字段，失败不阻断。详见 1.3 节与 5.2 节接口 3。

### 偏差 2：工程结构与接口契约（已确认，按实现修订正文）

第一批代码按 Go 常规分层实现，未采用初版规定的平铺文件与表结构。经决策，以当前实现为准修订正文，第 2、3、4、5 章均已改为实际形态。逐项对照如下。

| 项目 | 初版正文 | 当前实现 |
| --- | --- | --- |
| 目录结构 | 根目录平铺 12 个文件 | `internal/` 下按职责分包，入口 `main.go` |
| 学生绑定表 | `student_bindings`，双 UNIQUE | `student_profiles`，主键加 `casdoor_user` 部分唯一索引 |
| 配置表字段 | `setting_key`、`setting_value` | `key`、`value`、`updated_at` |
| 审计表字段 | `casdoor_user_id`、`action` | `event`、`student_id`、`client_ip`、`detail` |
| 响应格式 | `{"code":0,"message":"ok","data":{}}`，数字业务码 | `{"ok":true,"data":{}}` 与 `{"ok":false,"error":{...}}`，字符串错误码 |
| 用户信息接口 | `GET /api/me` | `GET /api/user/profile` |
| 后台接口 | `/api/admin/smtp`（GET/POST）与 `/api/admin/smtp/test` | `/api/admin/settings`（GET/PUT）、`/settings/catalog`、`/settings/smtp-test`、`/api/admin/overview` |
| 配置键命名 | 下划线，如 `smtp_mock_mode` | 点分，如 `smtp.mock_enabled` |
| 管理员判定 | `ADMIN_USER_IDS=built-in/admin` | `ADMIN_STUDENT_IDS=学号` |
| 前端 | Tailwind CSS v3 与 Alpine.js v3 | Vue 3 全局构建版与 Tailwind CSS Play CDN |
| 公开状态接口 | `GET /api/system/public-info` | 已取消，概览接口替代 |
| 存量用户复验 | `POST /api/verify/school/ticket` | 已实现，见 5.4 节接口 9 |

### 偏差 3：v2.2 新增能力与安全取舍（已确认）

1. **`rawUrl` 拆票**：在 `ticket` 与 `service` 之外接受完整回跳地址，服务端剥离 `ticket` 并还原 `service`。
2. **账号中心 OAuth2 登录**：新增 `login-url`、`callback`、`oauth-exchange` 三个接口，微信与 QQ 登录后可进入用户中心。
3. **待补认证会话**：新增 `pending` 角色，使未绑定学号的账号中心用户可以登录，但只能访问补认证接口。
4. **双唯一约束**：`student_profiles` 增加 `casdoor_user` 部分唯一索引，防止单个账号中心账号反复绑定多个学号。
5. **Mock 发信不回显验证码**：初版要求开发模式在响应体返回 `debug_code`。现改为只写日志，原因是该开关被误开后会形成任意学号的验证码泄露。本地联调需查看日志。
6. **SMTP 不提供明文模式**：初版三态中的 `none` 已取消，仅保留 465 隐式 TLS 与 STARTTLS 升级两种。
7. **管理员按学号判定**：初版以账号中心内置管理员标识判定，本服务登录态以学号为主体，改用 `ADMIN_STUDENT_IDS`。

---

## 10. 附录 B：验证命令与验收清单

### 10.1 本地验证命令

```bash
go vet ./...
go test ./... -count=1
CGO_ENABLED=0 go build -trimpath -o bin/student-verifier .
GOPROXY=https://goproxy.cn,direct go mod tidy
```

### 10.2 验收清单

1. `GET /healthz` 返回 `status` 为 `ok`，日志中不出现密钥、密码与验证码。
2. `POST /api/auth/campus-login` 使用真实票据返回 `token`，重复提交同一票据返回 409。
3. 使用非白名单 `service` 调用直登接口返回 400，日志记录一条拒绝记录。
4. 登录成功后响应只含本地 `token`，不含官方 `access_token` / `refresh_token`；官方令牌由客户端 PKCE 流程自行获取，本服务不参与。
5. `GET /api/auth/login-url` 返回的 `authorizeUrl` 中 `redirect_uri` 与 `PUBLIC_BASE_URL` 一致。
6. 未绑定学号的账号中心账号登录后 `GET /api/user/profile` 返回 `pending` 为 `true`。
7. 待补认证会话调用 `POST /api/user/set-password` 返回 403 与 `verification_required`。
8. 提交 学校票据补认证后响应带新 `token`，用新令牌访问档案时 `pending` 为 `false`。
9. 教育邮箱补认证成功后账号中心对应账号的 `Tag` 为 `verified_student`，`Properties` 含 `student_id`。
10. 同一账号中心账号绑定第二个学号返回 409。
11. 修改 `smtp.host` 后立即调用 `POST /api/admin/settings/smtp-test` 生效，无需重启。
12. `GET /api/admin/settings` 中 `smtp.password` 返回 `******`。
13. 发送 `SIGTERM` 后进程等待在途请求完成再退出，退出码为 0。
