# 梨课程校园统一身份认证与账号体系 — 端到端工程执行总则 (PROMPT.md)

> **最高指令声明**：本文件是整个代码仓库的**唯一架构宪法**。任何接入本仓库的 AI Agent 在阅读代码、修改配置、编写后端逻辑、构建前端界面或撰写文档前，**必须逐字遵守本文件的全部约束**。凡违反“第二章 绝对架构红线”的代码，一律视为严重缺陷并立即回滚。
>
> **基准声明**：本文件以**现有代码与数据库结构为基准**反向校准。变量命名、路由、响应字段、表名与 `system_settings` 键名一律沿用存量实现，不做破坏性重命名，不迁移存量数据。

---

## 一、 全局唯一术语字典（强制统一，严禁混用）

所有代码标识符（变量、结构体、注释）、日志文案、API 文档及对话回复**必须严格使用以下标准称谓**，严禁使用泛化的 `CAS` 缩写：

| 标准中文称谓 | 推荐代码前缀 | 对应物理实体 / 域名 | 职责边界定义 |
| :--- | :--- | :--- | :--- |
| **学校系统** | `SchoolAuth` / `SchoolClient` | `https://ids.njust.edu.cn` | 南京理工大学官方统一身份认证系统。仅用于校内身份源头核验，其签发的一次性服务票据（`ST`）有效期约 30 秒且严格校验回调地址。 |
| **梨课程用户中心** | `UserCenter` / `Casdoor` | `https://auth2.njust.store` | 基于开源 Casdoor 部署的**全生态唯一官方账号中心与单点登录中心（IdP）**。掌管用户实体、密码哈希、微信/QQ 绑定、第三方应用注册（`ClientID`/`ClientSecret`）与标准 OAuth2/OIDC 协议签发。 |
| **学籍认证服务** | `Verifier`（本服务） | `https://verify.njust.store` | 本仓库（`student-verifier`）。定位为**“学籍核验与账号初始化助手”**，负责核验学籍、静默建号、单向回写学生属性、签发本服务会话令牌。**绝不做第二个认证中心，也绝不为用户代取官方令牌。** |
| **梨课程客户端** | `PearClient` (`schedule`) | Flutter App / HarmonyOS / Web | 校园服务超级入口。用户在原生界面输入学号密码后，客户端后台直连**学校系统**拿到一次性 `ST`（密码仅内存瞬时使用，严禁落盘）；官方 `access_token` / `refresh_token` 由客户端自行通过 PKCE 流程获取与刷新。 |
| **第三方校园应用** | `ThirdPartyApp` | 如 `canteen-review`（食堂点评）、`comments`（课程评价）、`backup`（云备份） | 接入校园生态的各类业务系统或内嵌小程序。**只对接“梨课程用户中心”的标准 OAuth2/OIDC 协议**，不与“学籍认证服务”产生任何运行时接口调用。 |

---

## 二、 五条绝对架构红线（零容忍，违反即停工）

1. **【红线 1】单一身份源（Single IdP），绝不重复造轮子**
   * 全网只有**梨课程用户中心（`auth2.njust.store`）**负责应用注册、密钥分发、OAuth2 授权与 RS256 JWT 签发。
   * **严禁**在本仓库中自建任何 `SSO_CLIENTS` 配置表，禁止编写任何 `/api/auth/sso/ticket` 或 `/api/auth/sso/exchange` 等私有换票接口，仓库中不得存在 `internal/httpapi/sso.go` 一类历史残留。
   * 所有**第三方校园应用**一律只在梨课程用户中心官方后台注册，通过 `https://auth2.njust.store/.well-known/jwks` 自动拉取公钥验签，无需手动管理 `.pem` 公钥文件。

2. **【红线 2】官方令牌由客户端获取，服务端不做换票**
   * **彻底禁止**在 `.env`、代码或文档中引入组织级万能密码（`CASDOOR_MASTER_PASSWORD`），禁止调用 `ImpersonateUser`，禁止使用 Password Grant 模拟用户密码换取令牌。仓库中不得出现该变量名。
   * **严禁**拆分“新用户随机密码登录 / 老用户代签”的双分支，也**严禁**在本服务内实现 `IssueOfficialUserToken` 一类服务端代取授权码的逻辑。
   * `POST /api/auth/campus-login` 的职责严格收口为四件事：核销学校票据、复用或新建账号并回写认证属性、写入本地绑定与审计、签发**本服务 HS256 会话 `token`** 并返回绑定状态。响应中不包含 `access_token` 与 `refresh_token`。
   * 官方 `access_token` / `refresh_token` 一律由**梨课程客户端**通过标准 **OAuth2 Authorization Code + PKCE(S256)** 自行获取，并在后台用 `refresh_token` 静默续期。该路径天然兼容无密码的微信/QQ 账号与已开启 MFA 的账号。

3. **【红线 3】学籍核验结果单向全量回写梨课程用户中心，且严禁账号分裂**
   * 无论用户通过哪种途径完成学籍核验（客户端 `POST /api/auth/campus-login` 的学校票据，或网页端 `@njust.edu.cn` 教育邮箱验证码），本服务必须立即调用**梨课程用户中心** Admin API（`AddUser` / `UpdateUser`）写入：
     * `Tag = "verified_student"`
     * `IsVerified = true`
     * `Properties["student_id"] = "<学号>"`
     * `Properties["verified_by"] = "school_auth" | "edu_email"`
   * **账号归并铁律**：建号前必须先查本地 `student_profiles` 该 `student_id` 是否已关联 `casdoor_user`（例如 `922110800724` 已绑 `user_qs38p7`），已关联则**直接复用该账号**并 `UpdateUser` 回写属性；仅当本地与用户中心均无此人时才按学号 `AddUser`。**严禁按学号另建第二个账号。**
   * 梨课程用户中心应用开启 `JWT-Custom` 后，签发的 JWT Payload 自动包含 `tag` 与 `properties.student_id`，供第三方校园应用直接解析。

4. **【红线 4】保留站内免旧密码设置独立密码**
   * 静默建号生成的初始密码为 32 位高强度随机字符串，学生并不知晓，无法直接在梨课程用户中心原生页面修改密码。
   * 本服务**必须保留 `POST /api/user/set-password` 接口及前端独立密码设置面板**。实现规范：先调用梨课程用户中心官方 `/api/set-password`（`oldPassword` 传空字符串 `""`），确认上游返回成功后，再调用 `GetUser` + `UpdateUser` 回写 `Properties["has_custom_password"] = "true"`（不直接覆盖 `Password` 字段，避免“假成功”）。
   * 微信、QQ 与手机号的绑定/解绑不自建接口，引导外链跳转 `{CASDOOR_ENDPOINT}/account`。

5. **【红线 5】安全与隐私铁律**
   * 开启 `smtp.mock_enabled=true` 时，验证码**仅允许输出至服务端结构化日志**（掩码脱敏），**严禁在任何 HTTP 响应体中回显验证码**。
   * SMTP 强制要求 TLS 或 STARTTLS 加密传输，不提供明文 SMTP 选项。
   * 管理员权限由环境变量 `ADMIN_STUDENT_IDS` 白名单与梨课程用户中心管理员标记双重判定。
   * 严禁在任何日志、测试脚本（包括 `tool/` 目录）或输出中打印明文 `CASDOOR_CLIENT_SECRET`、学校密码、令牌或 `SMTP_PASS`。

---

## 三、 端到端全链路业务流程契约

### 链路 1：梨课程客户端静默认证与账号归口

1. **原生直连学校系统**：用户在梨课程客户端原生登录页输入学号密码，客户端后台直接请求**学校系统（`ids.njust.edu.cn`）**，获取目标服务（`bkjw.njust.edu.cn` 或 `ehall2.njust.edu.cn`）对应的一次性 `ST` 票据。
2. **后台核销与建号**：客户端在票据有效期内调用 `POST /api/auth/campus-login`（支持 `{"ticket","service"}` 或 `{"rawUrl"}`、`{"raw_url"}` 自动解析）：
   * 学籍认证服务向 `https://ids.njust.edu.cn/authserver/p3/serviceValidate` 校验票据，解析 XML 提取学号（`student_id`）与姓名（`real_name`）。
   * `service` 主机名必须命中 `ALLOWED_SCHOOL_HOSTS` 白名单，否则返回 400。
   * **先查绑定**：按 `student_id` 查本地 `student_profiles`，已关联 `casdoor_user` 则复用；未关联则查用户中心是否存在同名账号，仍不存在才 `AddUser` 静默建号（`Owner = 组织名`、`Name = 学号`、`DisplayName = 真实姓名或学号`、`Email = <学号>@njust.edu.cn`、`Password = 32 位随机密码`）。
   * 回写 `Tag`、`IsVerified`、`Properties["student_id"]`、`Properties["verified_by"]`，并在 `campus_tickets` 记录票据哈希用于防重放，同时写审计。
3. **签发本地会话**：服务端签发本服务 HS256 会话 `token`，返回绑定状态（`student`、`isNewUser`、`accountCenterUrl` 等）。
4. **客户端取官方令牌**：客户端凭本地会话完成登录后，另行通过 **OAuth2 Authorization Code + PKCE(S256)** 向梨课程用户中心申请官方 `access_token` / `refresh_token`，用于无感打开第三方应用。该步骤不经过本服务。

### 链路 2：梨课程客户端内无感打开第三方校园应用（零弹窗）

1. 第三方校园应用（如 `canteen-review`）仅在梨课程用户中心官方后台注册，获得官方 `ClientID` 与 `ClientSecret`。
2. 用户在客户端内点击进入食堂点评时，客户端携带自己持有的官方登录态向梨课程用户中心授权端点静默换取针对该应用的一次性 `code`，并生成配套 `state` 与 PKCE `code_verifier`，随 `?code=` 一并交给 WebView。
3. 食堂点评后端走标准 `POST /api/login/oauth/access_token` 换票并校验 JWT（`iss`、`aud`、`exp`、`tag == "verified_student"`、`properties.student_id`），建立自己的 HttpOnly 会话。**全链路零弹窗、零自建中间层。**

### 链路 3：纯浏览器网页端注册、教育邮箱补绑与自助管理

1. 浏览器访问学籍认证服务（`https://verify.njust.store`）时，点击【前往梨课程用户中心登录】跳转至 `https://auth2.njust.store` 完成密码、微信或 QQ 登录/注册。
2. 回调至本服务后，系统查询当前用户是否已完成学籍绑定：
   * **未绑定（待补认证态）**：前端展示【`@njust.edu.cn` 教育邮箱验证码认证】主面板（60 秒冷却防刷、验证码哈希存储、错误次数限制），核验通过后 `UpdateUser` 回写 `verified_student`、`student_id` 与 `verified_by = edu_email`。
   * **已绑定（用户中心态）**：展示完整个人中心，支持站内修改昵称（同步写回 `DisplayName`）、免旧密码设置独立登录密码、外链跳转 `{CASDOOR_ENDPOINT}/account` 绑定微信/QQ/手机，以及查看最近 10 条登录与认证记录。

---

## 四、 后端工程与接口规范（Go 1.22+，以现有代码为基准）

### 1. 目录结构（与仓库现状一致，不重排）
```text
main.go                     # 程序入口、优雅停机、静态资源嵌入
internal/
  auth/                     # HS256 会话令牌签发与校验
  config/                   # 引导配置加载与严格校验（无 MASTER_PASSWORD / SSO_CLIENTS）
  db/                       # SQLite 初始化（WAL、外键、自动迁移）
  schoolauth/               # 学校系统 ST 票据核销客户端
  identity/                 # 梨课程用户中心封装：AddUser / GetUser / UpdateUser / SetPassword
  settings/                 # system_settings 读写与进程内缓存
  store/                    # 持久层：profile、binding、verification、audit、device
  mail/                     # SMTP 发送（强制 TLS）
  logger/                   # 结构化日志
  httpapi/                  # 路由与处理器
    router.go               # 路由注册、CORS、限流、鉴权与管理员守卫
    account.go              # campus-login、login-url、callback、oauth-exchange
    verify.go               # 学校票据补认证、教育邮箱验证码
    handlers.go             # profile、nickname、login-history、set-password
    device.go               # 设备登记
    admin.go                # 动态配置与发信测试
web/index.html              # 单文件 Vue 3 (CDN) + Tailwind CSS，通过 //go:embed 嵌入
docs/                       # 架构、接口、设计、接入与部署文档
```

### 2. 环境变量契约（`.env.example`，沿用存量命名）
```dotenv
APP_ENV=development
PORT=8080
PUBLIC_BASE_URL=http://localhost:8080
SQLITE_PATH=./data/student_verifier.db
LOG_LEVEL=info
SESSION_SECRET=请替换为至少32字节随机密钥

CASDOOR_ENDPOINT=https://auth2.njust.store
CASDOOR_CLIENT_ID=你的应用ClientID
CASDOOR_CLIENT_SECRET=你的应用ClientSecret
CASDOOR_ORGANIZATION_NAME=应用所属组织名
CASDOOR_APPLICATION_NAME=应用名称
CASDOOR_CERTIFICATE="-----BEGIN CERTIFICATE-----\n证书内容\n-----END CERTIFICATE-----"

SCHOOL_AUTH_BASE_URL=https://ids.njust.edu.cn/authserver
ALLOWED_SCHOOL_HOSTS=bkjw.njust.edu.cn,ehall2.njust.edu.cn
ALLOWED_EMAIL_SUFFIX=@njust.edu.cn

SMTP_HOST=smtp.exmail.qq.com
SMTP_PORT=465
SMTP_USER=noreply@njust.store
SMTP_PASS=替换为授权码
SMTP_FROM="南理工校园账号中心 <noreply@njust.store>"

ADMIN_STUDENT_IDS=922110800724
```
* `CAS_BASE_URL`、`ALLOWED_CAS_HOSTS` 是已废弃的旧名，仅为兼容保留读取，新配置一律用 `SCHOOL_AUTH_BASE_URL`、`ALLOWED_SCHOOL_HOSTS`。
* **`CASDOOR_MASTER_PASSWORD` 已彻底废弃，任何情况下不得新增。**

### 3. 数据表与配置键（沿用存量）
* 表：`system_settings`、`student_profiles`、`campus_tickets`、`email_verifications`、`audit_logs`、`student_devices`。
* `campus_tickets` 以 `sha256(ticket|service)` 为主键承担一次性票据的本地防重放，**保留不动**。
* `system_settings` 键名沿用历史命名 `cas.base_url`、`cas.allowed_hosts`，不做迁移；文档说明时同时标注其语义为学校系统地址与主机白名单。

### 4. 接口清单（与路由表一一对应）
* `GET /healthz`
* `GET /`（前端页面）
* `POST /api/auth/campus-login`、`GET /api/auth/login-url`、`GET /api/auth/callback`、`POST /api/auth/oauth-exchange`
* `GET /api/user/profile`、`POST /api/user/nickname`、`GET /api/user/login-history`、`POST /api/user/set-password`
* `GET|POST /api/user/devices`、`DELETE /api/user/devices/:id`
* `POST /api/verify/school/ticket`、`POST /api/verify/email/send`、`POST /api/verify/email/confirm`
* `GET|PUT /api/admin/settings`、`GET /api/admin/settings/catalog`、`POST /api/admin/settings/smtp-test`、`GET /api/admin/overview`

`campus-login` 成功响应字段固定为 `token`、`tokenType`、`expiresAt`、`isNewUser`、`student`、`accountCenterUrl`，不含任何官方令牌字段。

---

## 五、 前端单页应用规范 (`web/index.html`)

必须使用 **Vue 3 (CDN 全局构建版) + Tailwind CSS (CDN)** 实现单文件响应式页面，由 Go `//go:embed` 直接打包，零 Node.js 构建依赖。严禁出现任何 `TODO` 或占位逻辑。

1. **视图 1：未登录页（极简入口）**
   * 仅保留【使用梨课程用户中心登录】主按钮（支持独立密码、微信、QQ 登录与注册）。
   * **严禁**放置手动输入或粘贴学校系统 `ST` 票据的输入框。
2. **视图 2：已登录但未绑学号（待补认证视图）**
   * 展示当前账号昵称与退出按钮。
   * 提供【`@njust.edu.cn` 教育邮箱验证码认证】主卡片：学号/前缀输入框、发送验证码按钮（60 秒倒计时与防连点 `loading`）、6 位验证码输入框与提交按钮。
3. **视图 3：已认证学生用户中心（四分区，外加一块条件渲染的管理员面板）**
   * **分区 A（顶部身份区）**：头像（无头像时取首字母）、学号、昵称、角色徽标（`管理员` / `已认证学生`）、右上角【退出登录】。
   * **分区 B（认证与绑定状态区）**：三项徽标卡片——`学校系统认证`、`教育邮箱认证`、`梨课程用户中心`（含微信/QQ 绑定状态指示）。
   * **分区 C（账号信息与安全升级区）**：只读展示学号与教育邮箱；昵称内联修改（`POST /api/user/nickname`）；站内设置独立密码（新密码不少于 8 位，调用 `POST /api/user/set-password`，成功后展示“已设置独立密码”）；社交绑定外链按钮，新标签页打开 `{CASDOOR_ENDPOINT}/account`。
   * **分区 D（最近登录与认证记录区）**：展示 `GET /api/user/login-history` 最近 10 条（时间、方式中文标签、脱敏 IP），无记录时给空状态提示。
   * **管理员面板（仅 `isAdmin == true` 渲染）**：`smtp.mock_enabled` 开关、SMTP 地址与端口（强制 TLS/STARTTLS）、发信账号与授权码（留空表示保持原值）、在线发信测试。

---

## 六、 端到端执行与验收自检清单（交付前必须逐项验证并汇报）

1. **架构红线静态扫描**
   * 在 Go 源码、`.env.example`、`docs/` 中检索 `CASDOOR_MASTER_PASSWORD`、`ImpersonateUser`、`PasswordGrant`、`SSO_CLIENTS`、`sso/ticket`、`sso/exchange`，除本文件的禁用条款与清理任务清单外，实际实现处命中数必须为 0。
   * 确认 `internal/httpapi/sso.go` 不存在，路由表中没有 `/api/auth/sso/*`。
2. **Go 代码质量与全量测试**
   * `gofmt -l .` 输出为空（排除临时目录）。
   * `go vet ./...` 零警告。
   * `go test ./...` 全部通过，须覆盖：campus-login 新老用户与账号归并（`user_qs38p7` 场景不产生第二个账号）、票据重放拦截、教育邮箱验证码正确性与防暴力破解、免旧密码设密、昵称同步、管理员权限隔离、Mock SMTP 不回显验证码。
3. **真实环境联调**
   * 用真实学校票据调用 `POST /api/auth/campus-login`，确认返回 `token` 且 `student.studentId` 正确、`isNewUser` 符合预期，响应中**不含** `access_token` / `refresh_token`。
   * 用该 `token` 访问 `/api/user/profile` 与 `/api/user/login-history` 正常，访问 `/api/admin/*` 返回 403。
   * 官方令牌验收由**梨课程客户端**完成：客户端 PKCE 流程拿到 `access_token` 与 `id_token` 后，须通过 `https://auth2.njust.store/.well-known/jwks` 拉取公钥在本地验签，再解析 JWT 载荷并断言 `tag == "verified_student"` 与 `properties.student_id` 非空。
   * `https://auth2.njust.store/api/userinfo` 只返回标准 OIDC 基础字段（`aud`、`email`、`iss`、`name`、`preferred_username`、`sub`），**不含** `tag` 与 `properties`，不得作为核验依据。本服务不参与该步骤。
4. **提交与交付**
   * 按 `refactor:`、`feat:`、`test:`、`docs:` 拆分提交。
   * 输出构建命令 `go build -ldflags="-s -w" -o student-verifier .`、`systemd` 单元模板与 Caddy 反向代理示例。

---

## 七、账号 uid 与学籍绑定重构（2026-12-18，增量，不改存量契约）

1. **uid 即账号中心用户 Id**：`users.uid = Casdoor user.Id`（官方 JWT 的 `sub`），本地不可变主键；`users` 另存 `casdoor_user`（账号名，唯一）、`status`（`pending_verify` / `active` / `merged` / `disabled`）、`merged_into`。
2. **新增表**：`users`、`user_identities`（`provider`：`wechat` / `qq` / `campus_password` / `edu_email`，`(provider, identifier)` 唯一）、`identity_audit_logs`（`bind` / `merge` / `upgrade_sid` / `unbind` / `clean_pending`，`detail_json` 为迁移前凭证备份）。
3. **student_profiles 增量列**：保留既有列与 `student_id` 主键，新增 `uid`、`is_primary`、`stage`、`status`（`active` / `graduated`）、`verified_at`；同一 uid 仅一条主档案。原 `casdoor_user` 唯一索引由 `users.casdoor_user` 承担。
4. **登录查询严禁把账号名当学号**：`oauthExchange` 只按账号中心用户 Id / 账号名映射 uid；未绑定学号即签发 `scope=bind_only` 会话（`role=pending`）。业务接口必须经 `studentRequired`，命中 `bind_only` 或 `pending` 返回 403 `NEED_BIND_STUDENT_ID`。
5. **campus-login**：命中已建档案复用其 uid 与账号，不按学号新建；请求携带待补认证 Bearer 令牌时直接把该账号绑定到票据学号。已登录会话用不同学号票据核验视为升学（uid 不变，旧档案 `is_primary=0, status=graduated`，写入 `upgrade_sid` 与 `history_student_ids`）。
6. **绑定合并**：学号已归属其他 uid 时，若目标已绑定同类型微信/QQ 则返回 409 `STUDENT_ID_ALREADY_BOUND`；否则先写合并审计备份，清空临时账号核验标记与社交绑定，迁移登录方式与微信/QQ 到目标账号并刷新核验属性，临时账号标 `merged` 并删除。合并后向学号教育邮箱异步发送提醒。
7. **清理**：每小时检查 `pending_verify` 且创建超过 48 小时的账号，删除账号中心临时账号并清理本地记录，写入 `clean_pending` 审计。
8. **会话**：本地 JWT 增加 `uid` 与 `scope`（`full` / `bind_only`），`sub = uid`；`auth.session_ttl_hours` 默认 2。官方 `access_token` 有效期与刷新回查属 Casdoor 配置，不在本服务内。
9. **校园直登的官方令牌识别**：`POST /api/auth/campus-login` 读取 `X-UserCenter-Token`（客户端 PKCE 得到的用户中心官方 `access_token`）；验签限定 RS256、校验 `exp` 与 `iss`，取令牌内用户 `id` 作为当前账号进入绑定或合并。与本地待补认证 `Authorization` 同时出现时本地令牌优先；无效官方令牌返回 401 `unauthorized`。
