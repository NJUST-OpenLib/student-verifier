下面是一份**工业级、多而全、可直接作为研发实施蓝图与代码生成基准的完整规范文档（`DESIGN_AND_IMPLEMENTATION.md`）**。

它不仅覆盖了所有数据模型、状态机、错误码契约、安全防线、Mock/动态 SMTP 引擎细节，还拆分成了**六个可逐阶段验收的工程实施步骤（Phase 1 ~ Phase 6）**，方便你无论是交给 AI Agent 分步生成还是团队协作开发，都能做到**零遗漏、零歧义、可直接编译上线**。

---

```markdown
# 校园统一用户中心与学生身份核验服务（student-verifier）全栈实施规范

> **版本**：v2.0（定稿实施版）  
> **目标域名**：`https://verify.njust.store`  
> **上游 IdP**：`https://auth2.njust.store`（Casdoor）  
> **交付形态**：单文件 Go 二进制可执行文件（内嵌 HTML 前端 + 纯 Go SQLite，零外部运行时依赖）

---

## 目录
1. [架构总览与核心设计原则](#1-架构总览与核心设计原则)
2. [技术栈选型与工程目录结构](#2-技术栈选型与工程目录结构)
3. [数据库 Schema 与状态机设计](#3-数据库-schema-与状态机设计)
4. [统一响应格式与错误码字典](#4-统一响应格式与错误码字典)
5. [全量 RESTful API 接口契约](#5-全量-restful-api-接口契约)
6. [核心模块技术实现规范](#6-核心模块技术实现规范)
7. [分步骤工程实施路线图（Phase 1 - Phase 6）](#7-分步骤工程实施路线图phase-1---phase-6)
8. [生产环境部署与运维指南（Debian + Systemd + Caddy）](#8-生产环境部署与运维指南debian--systemd--caddy)

---

## 1. 架构总览与核心设计原则

### 1.1 核心设计原则
1. **冷启动零注册门槛（Silent Auto-Provisioning）**：用户通过 APP（WebView 拦截）或 Web 课表（携带 `CASTGC` 换票）获取学校金智 CAS 一次性 `ST` 票据，调用免鉴权直登接口。后端向学校 `serviceValidate` 核销票据后，自动以学号为用户名在 Casdoor 静默建号并打上 `verified_student` 标签，实现“校内认证即建号登录”。
2. **账号全端化能力交接（Credential Handover）**：用户在用户中心页面免旧密码设置独立登录密码，并一键跳转 Casdoor 原生账号中心（`https://auth2.njust.store/account`）绑定微信、QQ 与个人手机号。此后彻底脱离学校内网依赖，支持全端扫码/账密登录。
3. **双轨认证与防重放隔离**：除校内直登通道外，为已通过微信/QQ 注册的存量用户提供“CAS 票据补充认证”与“`@njust.edu.cn` 教育邮箱验证码认证”双通道；数据库层通过双 `UNIQUE` 索引严格保证 `1 个 Casdoor 账号 <-> 1 个学号` 的强一致映射。
4. **开发/生产双模平滑切换**：支持 `SMTP_MOCK_MODE=true` 调试模拟发信（控制台打印 + 响应体回显 `debug_code`），同时支持管理员通过 Web 后台实时热更新 SMTP 配置并发送测试邮件，无需重启服务。

### 1.2 全链路交互时序图
```text
[用户端: APP / Web 课表 / 浏览器]          [student-verifier (Go)]              [Casdoor (auth2)]         [学校 CAS (ids)]
        │                                          │                                    │                       │
        ├── 1. POST /api/auth/campus-login ───────►│                                    │                       │
        │      (携带 ST 票据与 service URL)         ├── 2. GET /p3/serviceValidate ────────────────────────────►│
        │                                          │◄── 3. 返回 XML (学号 + 真实姓名) ──────────────────────────┤
        │                                          │                                    │                       │
        │                                          ├── 4. 查本地 SQLite student_bindings │                       │
        │                                          │    ├─ 若不存在: 调用 AddUser ─────►│ (静默建号: Name=学号,  │
        │                                          │    │  并写入 SQLite 绑定表         │  Tag=verified_student)│
        │                                          │    └─ 若已存在: 同步/确认绑定状态   │                       │
        │                                          │                                    │                       │
        │                                          ├── 5. 签发本服务 HS256 会话令牌      │                       │
        │                                          ├── 5a. 仅首次建号: 用临时密码尝试 ──►│                       │
        │                                          │      Password Grant 换取 access_token                       │
        │◄── 6. 返回 session_token（必需）──────────┤      该步失败不阻断登录              │                       │
        │      以及 casdoor_access_token（可选）     │                                    │                       │
        │                                          │                                    │                       │
        ├── 7. POST /api/user/set-password ───────►├── 8. 调用 UpdateUser 设置新密码 ───►│                       │
        ├── 9. 跳转 auth2.njust.store/account ─────────────────────────────────────────►│ (官方绑定微信/QQ/手机) │

```

### 1.3 会话令牌策略（v2.1 修订）

本服务采用“自有会话令牌 + 可选身份中心令牌”的双令牌模型，替代初版“用临时密码反复重置换取 Casdoor AccessToken”的方案。原因是用户在用户中心改过独立密码后，服务端不掌握明文，任何“先改密码再换票”的做法都会破坏用户已设置的凭证。

1. **自有会话令牌（必需）**：登录态由本服务签发，算法 HS256，密钥来自 `SESSION_SECRET`（不少于 32 字节）。声明包含 `sid`（学号）、`role`（`student` 或 `admin`）、`jti`、`iss`、`iat`、`nbf`、`exp`，有效期取自 `system_settings` 的 `auth.session_ttl_hours`。`/api/me`、`/api/user/set-password`、`/api/verify/*`、`/api/admin/*` 一律只认该令牌。
2. **可选身份中心令牌**：仅在首次静默建号时，服务端手里存在刚生成的随机初始密码，可顺带调用 Casdoor OAuth2 Password Grant 换取 `casdoor_access_token`，作为附加字段返回给调用方。该字段属于附加能力，换取失败只记录 WARN 日志并跳过，不改变 HTTP 状态与业务码。
3. **老用户不重置密码**：用户已设置独立密码后，服务端与本次登录均不掌握明文，禁止通过改写 Casdoor 密码换取令牌。此类登录只签发自有会话令牌，返回体中不含 `casdoor_*` 字段。
4. **令牌不落库**：会话令牌无状态，吊销依赖有效期；轮换 `SESSION_SECRET` 会使存量令牌立即失效。随机初始密码只在本次请求内存中短暂存在，不写入日志、不写入数据库、不写入审计表。

---

## 2. 技术栈选型与工程目录结构

### 2.1 技术依赖清单 (`go.mod`)

* **Go 版本**：`go 1.22` 及以上
* **Web 框架**：`github.com/gin-gonic/gin`
* **Casdoor SDK**：`github.com/casdoor/casdoor-go-sdk/casdoorsdk`
* **纯 Go SQLite 驱动**：`modernc.org/sqlite`（无 CGO 依赖，支持跨平台单文件编译）
* **内存缓存（验证码与限流）**：`github.com/patrickmn/go-cache`
* **环境变量加载**：`github.com/joho/godotenv`
* **前端技术栈**：Go `embed` 内嵌单页 `web/index.html`，使用 **Tailwind CSS v3 CDN** + **Alpine.js v3 CDN**

### 2.2 完整工程目录树

```text
student-verifier/
├── main.go                     # 程序入口：初始化配置/DB/SDK、注册路由与中间件、优雅停机
├── config.go                   # 静态环境变量加载、多行/单行 PEM 证书兼容解析、白名单解析
├── db.go                       # SQLite WAL 初始化、建表迁移、绑定关系 CRUD、动态配置读写
├── middleware.go               # JWT 鉴权中间件、管理员权限校验中间件、请求限流与 CORS 配置
├── response.go                 # 统一 JSON 响应结构与标准业务错误码定义
├── casdoor_client.go           # Casdoor SDK 封装：静默建号、老用户免密代签 Token、属性回写、设密
├── verifier_cas.go             # 金智 CAS 3.0/2.0 serviceValidate 验票、Host 校验、raw_url 解析
├── verifier_email.go           # @njust.edu.cn 邮箱正则校验、验证码缓存、Mock 与真实 SMTP 发送器
├── handlers_auth.go            # 认证相关路由处理器 (/campus-login, /login-url, /callback, /me)
├── handlers_verify.go          # 核验与设密路由处理器 (/verify/cas/ticket, /verify/email/*, /set-password)
├── handlers_admin.go           # 管理员路由处理器 (/admin/smtp GET/POST, /admin/smtp/test POST)
├── verifier_cas_test.go        # 单元测试：CAS 3.0/2.0 XML 解析、错误票据处理、raw_url 拆分
├── verifier_email_test.go      # 单元测试：教育邮箱正则边界测试、Mock 模式发送与防重放验证
├── web/
│   └── index.html              # 校园用户中心与管理员 SMTP 配置后台单页 (Tailwind + Alpine.js)
├── deploy/
│   ├── student-verifier.service # Systemd 守护进程单元文件模板
│   └── Caddyfile.example       # Caddy 反向代理配置模板
├── .env.example                # 完整环境变量配置模板
└── go.mod

```

---

## 3. 数据库 Schema 与状态机设计

### 3.1 SQLite 初始化参数（`db.go`）

打开数据库连接后必须立即执行以下 Pragma 优化并发读写性能与数据一致性：

```sql
PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
PRAGMA busy_timeout = 5000;
PRAGMA foreign_keys = ON;

```

### 3.2 表结构定义

#### 表 1：`student_bindings`（学生身份强绑定表）

```sql
CREATE TABLE IF NOT EXISTS student_bindings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    casdoor_user_id TEXT NOT NULL UNIQUE, -- Casdoor 唯一标识，格式: <org>/<username>，如 built-in/2026000001
    student_id TEXT NOT NULL UNIQUE,      -- 纯学号，全局唯一防重放刷绑
    real_name TEXT NOT NULL DEFAULT '',   -- CAS 返回的真实姓名（邮箱认证时为空）
    verify_method TEXT NOT NULL,          -- 认证来源: 'campus_sso' | 'cas_ticket' | 'edu_email'
    verified_email TEXT NOT NULL DEFAULT '', -- 邮箱认证时记录完整邮箱，如 2026000001@njust.edu.cn
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_bindings_student_id ON student_bindings(student_id);
CREATE INDEX IF NOT EXISTS idx_bindings_casdoor_user_id ON student_bindings(casdoor_user_id);

```

#### 表 2：`system_settings`（动态系统配置表，支持热更新）

```sql
CREATE TABLE IF NOT EXISTS system_settings (
    setting_key TEXT PRIMARY KEY,
    setting_value TEXT NOT NULL,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

```

**预置配置键说明**：

| Key | 类型 | 默认值示例 | 说明 |
| --- | --- | --- | --- |
| `smtp_mock_mode` | string (`"true"`/`"false"`) | `"true"` | 是否开启调试模拟发信 |
| `smtp_host` | string | `"smtp.exmail.qq.com"` | SMTP 服务器域名 |
| `smtp_port` | string | `"465"` | SMTP 端口号 |
| `smtp_encryption` | string | `"ssl"` | 加密协议：`ssl`（隐式 TLS）、`starttls`、`none` |
| `smtp_user` | string | `"noreply@njust.store"` | SMTP 登录用户名 |
| `smtp_pass` | string | `""` | SMTP 密码或授权码 |
| `smtp_from` | string | `"南理工校园账号中心 <noreply@njust.store>"` | 发件人展示信息 |

#### 表 3：`audit_logs`（关键操作审计日志表）

```sql
CREATE TABLE IF NOT EXISTS audit_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    casdoor_user_id TEXT NOT NULL DEFAULT '',
    student_id TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,                 -- 'CAMPUS_LOGIN' | 'VERIFY_CAS' | 'VERIFY_EMAIL' | 'SET_PASSWORD' | 'UPDATE_SMTP'
    client_ip TEXT NOT NULL DEFAULT '',
    detail TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

```

---

## 4. 统一响应格式与错误码字典

### 4.1 统一 JSON 响应结构（`response.go`）

所有 HTTP API 均返回 HTTP 200（鉴权失败返回 HTTP 401/403，限流返回 HTTP 429），业务状态通过 `code` 字段区分：

```json
{
  "code": 0,
  "message": "ok",
  "data": { ... }
}

```

### 4.2 业务错误码字典

| 错误码 (`code`) | 常量名 | 含义说明 | 前端处理建议 |
| --- | --- | --- | --- |
| `0` | `ErrOK` | 请求成功 | 正常渲染 `data` |
| `40001` | `ErrInvalidParams` | 请求参数缺失或格式错误（如 URL 缺少 `ticket` 参数） | 提示检查输入格式 |
| `40002` | `ErrUntrustedCASHost` | `service` 域名不在 `ALLOWED_CAS_HOSTS` 白名单内 | 拒绝请求并提示非官方授权域名 |
| `40003` | `ErrCASTicketInvalid` | 学校 CAS 验票失败（票据已过期、已被消费或伪造） | 提示重新获取最新票据 |
| `40004` | `ErrInvalidEduEmail` | 邮箱不符合 `@njust.edu.cn` 后缀规范 | 提示必须使用南理工教育邮箱 |
| `40005` | `ErrEmailCodeInvalid` | 邮箱验证码错误或已过期 | 提示重新输入或重发 |
| `40006` | `ErrWeakPassword` | 独立密码长度不足 8 位或复杂度不符合要求 | 提示密码至少 8 位且包含字母和数字 |
| `40101` | `ErrUnauthorized` | 缺少或无效的 Casdoor JWT Token | 清除本地 Token 并引导重新登录 |
| `40301` | `ErrForbiddenAdmin` | 非管理员账号尝试访问 `/api/admin/*` 接口 | 隐藏管理面板并提示无权限 |
| `40901` | `ErrStudentAlreadyBound` | 该学号已被其他账号绑定（防一证多刷） | 提示学号已被占用，引导用原账号登录 |
| `40902` | `ErrAccountAlreadyBound` | 当前账号已绑定过学号，不可重复绑定 | 刷新用户状态展示已绑定学号 |
| `42901` | `ErrRateLimited` | 触发 60 秒发信冷却或 IP 频率限制 | 展示倒计时禁用发送按钮 |
| `50001` | `ErrCasdoorUpstream` | 调用 Casdoor SDK / 接口异常 | 提示认证中心服务暂不可用，请稍后重试 |
| `50002` | `ErrSMTPDelivery` | 真实 SMTP 服务器连接或投递失败 | 提示邮件发送失败并记录详细错误日志 |

---

## 5. 全量 RESTful API 接口契约

### 5.1 公开接口（无需携带 Token）

#### 1. `POST /api/auth/campus-login` —— 校内 CAS 票据一键直登（静默建号 + 认证）

* **Request Body**（二选一传入）：
```json
{
  "raw_url": "[https://bkjw.njust.edu.cn/cas_ticket_trap_404?ticket=ST-123456-abcdefg](https://bkjw.njust.edu.cn/cas_ticket_trap_404?ticket=ST-123456-abcdefg)"
}

```


或：
```json
{
  "ticket": "ST-123456-abcdefg",
  "service": "[https://bkjw.njust.edu.cn/cas_ticket_trap_404](https://bkjw.njust.edu.cn/cas_ticket_trap_404)"
}

```


* **Response (`code: 0`)**：
```json
{
  "code": 0,
  "message": "登录成功",
  "data": {
    "session_token": "eyJhbGciOiJIUzI1NiIs...",
    "token_type": "Bearer",
    "expires_in": 43200,
    "is_new_user": true,
    "student_id": "2026000001",
    "real_name": "张三",
    "casdoor_access_token": "eyJhbGciOiJSUzI1NiIs...",
    "casdoor_token_type": "Bearer",
    "casdoor_expires_in": 604800
  }
}

```



* **字段说明**：
  * `session_token` 为本服务签发的 HS256 会话令牌，所有需要登录态的接口只认此令牌，请求头写法 `Authorization: Bearer <session_token>`。
  * `casdoor_access_token`、`casdoor_token_type`、`casdoor_expires_in` 为可选字段，仅在该学号首次静默建号、且用临时随机密码向 Casdoor 换取成功时出现。
  * 换取失败、或该学号已存在时，三个 `casdoor_*` 字段整体不出现，`code` 仍为 `0`，登录流程不受影响。

#### 2. `GET /api/auth/login-url` —— 获取标准 Casdoor OAuth2 授权跳转地址

* **Query Params**：`?redirect_uri=http://localhost:8080/api/auth/callback`（可选，默认使用 `PUBLIC_BASE_URL + "/api/auth/callback"`）
* **Response (`code: 0`)**：
```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "login_url": "[https://auth2.njust.store/login/oauth/authorize?client_id=407ce655435bcc16e61f&response_type=code&redirect_uri=...&scope=read&state=](https://auth2.njust.store/login/oauth/authorize?client_id=407ce655435bcc16e61f&response_type=code&redirect_uri=...&scope=read&state=)..."
  }
}

```



#### 3. `GET /api/auth/callback` —— OAuth2 回调换取 Token 并重定向前端

* **Query Params**：`?code=xxxx&state=xxxx`
* **行为**：后端调用 `casdoorsdk.GetOAuthToken(code, state)` 获取 `access_token`，执行 HTTP `302 Found` 重定向至 `/#access_token=<token>&refresh_token=<refresh_token>`。

#### 4. `GET /api/system/public-info` —— 获取公开系统状态（供前端初始化渲染）

* **Response (`code: 0`)**：
```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "smtp_mock_mode": true,
    "allowed_email_suffix": "@njust.edu.cn",
    "casdoor_account_url": "[https://auth2.njust.store/account](https://auth2.njust.store/account)"
  }
}

```



---

### 5.2 用户态接口（需 Header `Authorization: Bearer <access_token>`）

#### 5. `GET /api/me` —— 获取当前用户档案、认证状态与第三方绑定详情

* **Response (`code: 0`)**：
```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "casdoor_user_id": "built-in/2026000001",
    "username": "2026000001",
    "display_name": "张三",
    "avatar": "[https://cdn.casbin.org/img/casbin.svg](https://cdn.casbin.org/img/casbin.svg)",
    "email": "2026000001@njust.edu.cn",
    "phone": "",
    "is_admin": true,
    "is_verified": true,
    "student_id": "2026000001",
    "real_name": "张三",
    "verify_method": "campus_sso",
    "has_custom_password": false,
    "bound_wechat": false,
    "bound_qq": false,
    "casdoor_account_url": "[https://auth2.njust.store/account](https://auth2.njust.store/account)"
  }
}

```



#### 6. `POST /api/user/set-password` —— 免旧密码设置/修改独立站内密码

* **Request Body**：
```json
{
  "new_password": "Njust2026Password"
}

```


* **Response (`code: 0`)**：
```json
{
  "code": 0,
  "message": "独立登录密码设置成功",
  "data": {
    "has_custom_password": true
  }
}

```



#### 7. `POST /api/verify/cas/ticket` —— 存量用户提交 CAS 票据补充核验

* **Request Body**：同 `/api/auth/campus-login`（传入 `raw_url` 或 `ticket + service`）。
* **Response (`code: 0`)**：返回更新后的学生绑定状态与 `student_id`。

#### 8. `POST /api/verify/email/send` —— 发送教育邮箱验证码

* **Request Body**：
```json
{
  "email": "2026000001@njust.edu.cn"
}

```


* **Response (`code: 0`)**：
```json
{
  "code": 0,
  "message": "验证码已发送",
  "data": {
    "cooldown_seconds": 60,
    "mock_mode": true,
    "debug_code": "839201"
  }
}

```


*(注：当 `smtp_mock_mode` 为 `false` 时，不返回 `debug_code` 字段)*

#### 9. `POST /api/verify/email/confirm` —— 核销教育邮箱验证码并完成学籍绑定

* **Request Body**：
```json
{
  "email": "2026000001@njust.edu.cn",
  "code": "839201"
}

```


* **Response (`code: 0`)**：返回绑定成功的 `student_id` 与更新状态。

---

### 5.3 管理员接口（需管理员权限 JWT）

#### 10. `GET /api/admin/smtp` —— 读取当前生效的 SMTP 配置（密码脱敏）

* **Response (`code: 0`)**：
```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "mock_mode": true,
    "host": "smtp.exmail.qq.com",
    "port": 465,
    "encryption": "ssl",
    "user": "noreply@njust.store",
    "has_password": true,
    "from": "南理工校园账号中心 <noreply@njust.store>"
  }
}

```



#### 11. `POST /api/admin/smtp` —— 热更新 SMTP 配置（持久化至 SQLite 并即时刷新内存）

* **Request Body**：
```json
{
  "mock_mode": false,
  "host": "smtp.exmail.qq.com",
  "port": 465,
  "encryption": "ssl",
  "user": "noreply@njust.store",
  "pass": "",
  "from": "南理工校园账号中心 <noreply@njust.store>"
}

```


*(约定：`pass` 传入空字符串 `""` 时，保留数据库中原有的 SMTP 密码不覆盖；传入非空字符串则更新密码)*

#### 12. `POST /api/admin/smtp/test` —— 发送测试邮件验证连通性

* **Request Body**：
```json
{
  "to_email": "admin@njust.edu.cn"
}

```


* **Response**：成功返回 `code: 0`；失败返回 `code: 50002` 及底层 SMTP 握手/认证报错文本（如 `535 Error: authentication failed`）。

---

## 6. 核心模块技术实现规范

### 6.1 `casdoor_client.go` 关键实现细节

1. **证书多行/单行兼容加载**：
读取 `CASDOOR_CERTIFICATE` 时，自动执行 `strings.ReplaceAll(rawCert, `\n`, "\n")`，确保无论在 `.env` 中写单行 `\n` 转义还是直接贴多行 PEM 块都能被 `casdoorsdk.InitConfig` 正常解析。
2. **登录时的 Token 签发机制（v2.1 修订）**：
* **会话令牌**：无论新用户还是老用户，`campus-login` 成功后统一签发本服务 HS256 会话令牌，规则见 1.3 节，有效期取自 `auth.session_ttl_hours`。
* **首次静默建号**：后端生成 32 位随机初始密码 `initPass` 调用 `casdoorsdk.AddUser`，随后用该密码调用 Casdoor OAuth2 Password Grant（`grant_type=password`、`client_id`、`client_secret`、`username=学号`、`password=initPass`）尝试换取 `access_token`。换取成功时作为可选字段 `casdoor_access_token` 返回，失败只记 WARN 日志并跳过。
* **老用户边界处理（禁止重置换票）**：该学号已存在时，服务端不掌握其密码。禁止使用 `casdoorsdk.UpdateUser` 改写密码后再换票，也禁止调用管理员接口强签发。此类登录只签发自有会话令牌，返回体不含 `casdoor_*` 字段，用户已设置的独立密码保持不变。


3. **Casdoor 用户属性回写规范**：
调用 `casdoorsdk.UpdateUser` 更新认证状态时，必须保留用户原有字段，仅增量修改：
```go
user.Tag = "verified_student"
if user.Properties == nil {
    user.Properties = make(map[string]string)
}
user.Properties["student_id"] = studentID
if realName != "" {
    user.Properties["real_name"] = realName
}
user.Properties["verify_method"] = method
user.Properties["verified_at"] = time.Now().Format(time.RFC3339)

```



### 6.2 `verifier_cas.go` 验票防重放与解析规范

1. **`raw_url` 拆分逻辑**：
使用标准库 `net/url.Parse(rawURL)` 解析，提取 `q := u.Query(); ticket := q.Get("ticket")`，随后 `q.Del("ticket"); u.RawQuery = q.Encode(); service := u.String()`。这样可以精准还原向金智申请票据时的原始 `service` 地址（即使原 URL 自带其他业务参数也不会丢失）。
2. **Host 白名单防御**：
校验解析出的 `u.Scheme == "https"` 且 `u.Hostname()` 严格匹配 `ALLOWED_CAS_HOSTS`（逗号分隔列表，如 `bkjw.njust.edu.cn,ehall2.njust.edu.cn`），杜绝 SSRF 和开放重定向攻击。
3. **CAS 3.0 / 2.0 双版本 XML 容错解析**：
优先请求 `https://ids.njust.edu.cn/authserver/p3/serviceValidate?service=<encoded>&ticket=<ticket>`（设置 `5s` 超时），解析 `<cas:serviceResponse>`：
* 若存在 `<cas:authenticationFailure>`，提取错误码与原因返回 `ErrCASTicketInvalid`。
* 若存在 `<cas:authenticationSuccess>`，提取 `<cas:user>` 作为 `StudentID`，并依次尝试从 `<cas:attributes><cas:name>`、`<cas:cn>`、`<cas:displayName>` 提取真实姓名。



### 6.3 `verifier_email.go` 双模邮件发送器规范

1. **邮箱后缀与学号提取**：
* 正则校验：`^[a-zA-Z0-9._-]+@njust\.edu\.cn$`（不区分大小写，统一转小写处理）。
* 提取 `@` 符号前的本地部分作为 `StudentID`（需校验非空且不含非法字符）。


2. **多端口 SMTP 发送支持（`net/smtp` + `crypto/tls`）**：
* **`encryption == "ssl"`（默认 465 端口）**：使用 `tls.DialWithDialer` 建立隐式 TLS 连接后创建 `smtp.NewClient` 完成 `Auth` 与发信。
* **`encryption == "starttls"`（常见 587 端口）**：先建立明文 `smtp.Dial`，发送 `STARTTLS` 升级为 TLS 后再执行 `Auth` 与发信。
* **`encryption == "none"`（常见内网 25 端口）**：直接明文连接发信。



---

## 7. 分步骤工程实施路线图（Phase 1 - Phase 6）

为确保代码质量与可调试性，请严格按以下 6 个阶段逐步实施与验收：

### Phase 1：基础骨架、配置管理与 SQLite 数据库层

* **实施目标**：搭建 Go 工程基础结构，完成 `.env` 配置加载与 SQLite WAL 数据库初始化。
* **涉及文件**：`go.mod`、`config.go`、`db.go`、`response.go`、`.env.example`
* **验收标准**：
1. 执行 `go mod tidy` 无依赖冲突。
2. 编写测试启动代码，自动创建 `./data/student_verifier.db` 及 `student_bindings`、`system_settings`、`audit_logs` 三张表，`PRAGMA journal_mode` 返回 `wal`。
3. 验证 `CASDOOR_CERTIFICATE` 在单行 `\n` 与多行格式下均能正确解析出 `-----BEGIN CERTIFICATE-----`。



### Phase 2：金智 CAS 验票核心与单元测试

* **实施目标**：实现 `raw_url` 解析、域名白名单防御及 CAS 3.0/2.0 XML 解析器。
* **涉及文件**：`verifier_cas.go`、`verifier_cas_test.go`
* **验收标准**：
1. `go test -v ./...` 全部通过（覆盖标准 CAS 3.0 成功 XML、缺少姓名属性 XML、CAS 2.0 响应、票据过期失败 XML、非法域名拦截 5 个测试用例）。
2. 在浏览器实际登录金智获取一条 `/cas_ticket_trap_404?ticket=ST-xxx` 链接，验证后端能实时核销并返回真实学号与姓名。



### Phase 3：Casdoor SDK 集成、静默建号与设密接口

* **实施目标**：打通 Casdoor 账号静默创建、JWT 鉴权中间件、属性回写以及免旧密码设密接口。
* **涉及文件**：`casdoor_client.go`、`middleware.go`、`handlers_auth.go`
* **验收标准**：
1. 调用 `POST /api/auth/campus-login` 传入真实 `ST` 票据，返回有效 `session_token`；若该学号为首次建号且 Casdoor 换取成功，同时返回 `casdoor_access_token`。在 `https://auth2.njust.store` 后台可见以学号命名的用户已自动创建、`Tag` 为 `verified_student`。
2. 携带 `session_token` 调用需要登录态的接口能正确返回用户信息；调用 `POST /api/user/set-password` 设密后，可在 Casdoor 登录页直接用“学号 + 新密码”登录。



### Phase 4：教育邮箱双模验证与管理员热更新 SMTP 引擎

* **实施目标**：实现 `SMTP_MOCK_MODE` 模拟发信、真实 SSL/STARTTLS 发信以及管理员动态配置接口。
* **涉及文件**：`verifier_email.go`、`handlers_verify.go`、`handlers_admin.go`、`verifier_email_test.go`
* **验收标准**：
1. `SMTP_MOCK_MODE=true` 时，调用 `POST /api/verify/email/send` 控制台打印验证码且响应体返回 `debug_code`；60 秒内重复请求触发 `42901` 冷却拦截；提交正确验证码后完成绑定并销毁缓存防重放。
2. 管理员账号调用 `POST /api/admin/smtp` 切换为真实 SMTP 参数后，`GET /api/system/public-info` 立即反映新状态，调用 `POST /api/admin/smtp/test` 可成功向指定邮箱投递测试邮件。



### Phase 5：嵌入式单页前端 (`web/index.html`) 与全链路联调

* **实施目标**：构建响应式用户中心单页并通过 `//go:embed` 打包进主程序。
* **涉及文件**：`web/index.html`、`main.go`
* **验收标准**：
1. 未登录状态下支持一键跳转 Casdoor 登录（微信/QQ/密码）以及粘贴/剪贴板自动嗅探 `ST` 链接直登。
2. 登录后清晰展示“已认证学生”徽章、独立密码内联设置卡片、跳转 `https://auth2.njust.store/account` 绑定微信/QQ 引导按钮；管理员账号登录后自动显示“SMTP 发信配置与测试”管理卡片。



### Phase 6：交叉编译与生产环境部署上线

* **实施目标**：编译无依赖 Linux 单文件并部署至服务器启用 HTTPS。
* **涉及文件**：`deploy/student-verifier.service`、`deploy/Caddyfile.example`
* **验收标准**：
1. 执行 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o student-verifier .` 生成单个可执行文件。
2. 部署至 Debian 服务器后，`https://verify.njust.store` 正常访问，OAuth2 回调登录与校内直登全流程畅通。



---

## 8. 生产环境部署与运维指南（Debian + Systemd + Caddy）

### 8.1 环境变量模板 (`.env.example`)

```env
# ================= 服务基础配置 =================
PORT=8080
PUBLIC_BASE_URL=[https://verify.njust.store](https://verify.njust.store)
SQLITE_PATH=/opt/student-verifier/data/student_verifier.db

# ================= Casdoor 核心配置 =================
CASDOOR_ENDPOINT=[https://auth2.njust.store](https://auth2.njust.store)
CASDOOR_CLIENT_ID=407ce655435bcc16e61f
CASDOOR_CLIENT_SECRET=请填入你的应用密钥
CASDOOR_ORGANIZATION_NAME=built-in
CASDOOR_APPLICATION_NAME=student-verifier
CASDOOR_CERTIFICATE="-----BEGIN CERTIFICATE-----\n请填入你的JWT公钥证书\n-----END CERTIFICATE-----"

# 管理员账号白名单（逗号分隔，除 Casdoor IsAdmin=true 外额外放行）
ADMIN_USER_IDS=built-in/admin

# ================= 学校 CAS 验票配置 =================
CAS_BASE_URL=[https://ids.njust.edu.cn/authserver](https://ids.njust.edu.cn/authserver)
ALLOWED_CAS_HOSTS=bkjw.njust.edu.cn,ehall2.njust.edu.cn

# ================= 教育邮箱与初始 SMTP 配置 =================
ALLOWED_EMAIL_SUFFIX=@njust.edu.cn
SMTP_MOCK_MODE=true
SMTP_HOST=smtp.exmail.qq.com
SMTP_PORT=465
SMTP_ENCRYPTION=ssl
SMTP_USER=noreply@njust.store
SMTP_PASS=你的邮箱授权码
SMTP_FROM="南理工校园账号中心 <noreply@njust.store>"

```

### 8.2 Systemd 守护进程配置 (`deploy/student-verifier.service`)

```ini
[Unit]
Description=NJUST Student Verifier & User Center Service
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=www-data
Group=www-data
WorkingDirectory=/opt/student-verifier
ExecStart=/opt/student-verifier/student-verifier
Restart=always
RestartSec=3
LimitNOFILE=65535

# 安全加固
NoNewPrivileges=true
ProtectSystem=strict
ReadWritePaths=/opt/student-verifier/data

[Install]
WantedBy=multi-user.target

```

### 8.3 Caddy 反向代理配置 (`deploy/Caddyfile.example`)

```caddyfile
verify.njust.store {
    encode zstd gzip

    reverse_proxy 127.0.0.1:8080 {
        header_up Host {host}
        header_up X-Real-IP {remote_host}
        header_up X-Forwarded-For {remote_host}
        header_up X-Forwarded-Proto {scheme}
    }
}

```

```

---

### 附录 A：实施偏差记录

本节记录代码落地与本文档正文不一致之处，避免文档与实现长期分叉。偏差 1 已由项目负责人确认，偏差 2 尚待决策。

#### 偏差 1：会话令牌策略（已确认，正文已按 1.3 节修订）

正文初版要求直登接口返回 Casdoor 标准 `access_token` 与 `refresh_token`，并为老用户临时改写密码后换票，以保证“100% 签发成功”。该做法会破坏用户已设置的独立密码，且需要在数据库中保存或反复重置明文密码。

现状：改为自有 HS256 会话令牌承担登录态；首次静默建号时顺带换取一次 Casdoor 令牌作为可选字段，失败不阻断。详见 1.3 节与 5.1 节。

#### 偏差 2：工程结构与接口契约（待决策）

第一批代码按 Go 常规分层实现，未采用本文档第 2、3、5 章规定的平铺文件与表结构。逐项对照如下。

| 项目 | 本文档正文 | 当前实现 |
| --- | --- | --- |
| 目录结构 | 根目录 12 个平铺文件（`config.go`、`db.go`、`casdoor_client.go` 等） | `internal/config`、`internal/db`、`internal/store`、`internal/cas`、`internal/identity`、`internal/httpapi` 等分包，入口 `main.go` |
| 学生绑定表 | `student_bindings`，`casdoor_user_id` 与 `student_id` 双 UNIQUE，字段 `verify_method`、`verified_email` | `student_profiles`（单学号主键，无跨账号占用约束）、`campus_tickets`、`email_verifications` |
| 配置表字段 | `setting_key`、`setting_value` | `key`、`value`、`updated_at` |
| 审计表字段 | `casdoor_user_id`、`action` | `event`、`student_id`、`client_ip`、`detail` |
| 响应格式 | `{"code":0,"message":"ok","data":{}}`，数字业务码 | `{"ok":true,"data":{}}` 与 `{"ok":false,"error":{"code","message"}}`，字符串错误码 |
| 用户信息接口 | `GET /api/me` | `GET /api/user/profile` |
| OAuth 跳转 | `/api/auth/login-url`、`/api/auth/callback` | 未实现，前端直接跳转 Casdoor 账号中心 |
| 公开状态 | `GET /api/system/public-info` | 未实现 |
| 存量用户补认证 | `POST /api/verify/cas/ticket` | 未实现 |
| 后台接口 | `/api/admin/smtp`（GET/POST）、`/api/admin/smtp/test` | `/api/admin/settings`（GET/PUT）、`/api/admin/settings/catalog`、`/api/admin/settings/smtp-test`、`/api/admin/overview` |
| 配置键命名 | 下划线，如 `smtp_mock_mode` | 点分，如 `smtp.mock_enabled` |
| Mock 发信 | 响应体回显 `debug_code` | 只写日志，接口不回显验证码 |
| 管理员判定 | `ADMIN_USER_IDS=built-in/admin` | `ADMIN_STUDENT_IDS=学号` |
| SMTP 加密 | `smtp_encryption` 三态：`ssl`、`starttls`、`none` | 按端口推导：465 用隐式 TLS，其余尝试 STARTTLS，未开放明文模式 |
| 票据入参 | 支持 `raw_url` 自动拆分 `ticket` 与 `service` | 只接受 `ticket` 与 `service` 两个字段 |
| 前端 | Tailwind CSS v3 + Alpine.js v3，`//go:embed` 内嵌 | 尚未实现；按项目指令将改用 Vue 3 CDN 全局构建 |

处置方式二选一：

1. 以本文档为准重排代码：迁移到平铺文件、改造三张表、改响应格式与接口路径、补 `raw_url` 与 OAuth 跳转。改动面覆盖全部已交付文件，需要重跑全部测试。
2. 以当前实现为准修订文档第 2、3、5 章：保留分包结构与现有契约，把文档改成实际形态，并补齐缺失功能的待办清单。

---

### 给开发 Agent 的执行建议
由于这份文档包含了 **12 个完整文件**和 **6 个实施阶段**，如果一次性让代码生成 Agent 输出全部代码，容易触发单次输出长度截断。最稳妥的用法是**按 Phase 分 2 批投喂**：
1. **第一批（后端核心）**：让 Agent 先严格按照文档实现 **Phase 1 ~ Phase 4**（全部 Go 后端文件 + 单元测试 + `.env.example`）。
2. **第二批（前端与部署）**：后端编译测试通过后，再让 Agent 实现 **Phase 5 ~ Phase 6**（`web/index.html`、`main.go` 路由挂载及 `deploy/` 部署文件）。

<ElicitationsGroup message="全栈规范文档已完整交付，接下来希望从哪一步开始生成代码？">
  <Elicitation label="直接开始生成第一批代码（Phase 1 - Phase 4 Go 后端核心文件）" query="请严格按照上述规范文档的 Phase 1 到 Phase 4 要求，输出 go.mod、config.go、db.go、response.go、middleware.go、casdoor_client.go、verifier_cas.go、verifier_email.go、handlers_auth.go、handlers_verify.go、handlers_admin.go 以及单元测试文件的完整代码。"/>
  <Elicitation label="直接生成第二批代码（Phase 5 - Phase 6 前端单页与部署文件）" query="请严格按照上述规范文档的 Phase 5 和 Phase 6 要求，输出完整的 web/index.html（Tailwind + Alpine.js）、main.go 入口文件以及 deploy/ 下的 Systemd 和 Caddy 配置文件。"/>
</ElicitationsGroup>

```