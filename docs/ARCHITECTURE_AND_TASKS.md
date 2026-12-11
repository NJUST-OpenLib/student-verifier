# 梨课程校园统一身份认证与账号体系需求与任务书 (`docs/ARCHITECTURE_AND_TASKS.md`)

> **命名铁律（严禁混淆）**：
> 1. **学校系统 (`SchoolAuth` / `SchoolClient`)**：专指南京理工大学官方统一身份认证系统（`https://ids.njust.edu.cn`）。（文档与代码中禁止笼统使用 `CAS` 缩写，防止与下文混淆）
> 2. **梨课程用户中心 (`UserCenter` / `Casdoor`)**：专指我们部署的 Casdoor 统一账号与单点登录中心（`https://auth2.njust.store`），它是全校生态**唯一的官方账号中心与认证中心（IdP）**。
> 3. **学籍认证服务 (`Verifier` / 本仓库 `student-verifier`)**：专指当前 Go 后端与个人中心服务（`https://verify.njust.store`），它是连接“学校系统”与“梨课程用户中心”的**学籍核验与账号初始化助手**，绝不做第二个认证中心。
> 4. **第三方校园应用 (`ThirdPartyApp`)**：指食堂点评（`canteen-review`）、课程评价（`comments`）、云备份（`backup`）等所有接入生态的业务应用。

---

## 一、 核心架构与业务全链路（严格遵循，严禁偏离）

### 1. 唯一真相源原则（Single IdP）
* **梨课程用户中心（`auth2.njust.store`）是全生态唯一账号中心与认证中心**。
* 所有**第三方校园应用**一律只配置**梨课程用户中心**分配的官方 `Client ID` 与 `Client Secret`，走标准 OAuth2 / OIDC 协议（通过 `/.well-known/jwks` 自动拉取公钥验签，读取 JWT 中的 `tag == "verified_student"` 与 `properties.student_id`）。
* **严禁重复造轮子**：**学籍认证服务（`verify.njust.store`）** 绝不允许自建 `SSO_CLIENTS` 配置表、绝不允许自建私有 `sso/ticket` 或 `sso/exchange` 换票接口。

### 2. 零组织万能密码原则（安全与全账号兼容性）
* **严禁引入 `CASDOOR_MASTER_PASSWORD`**：绝不在 `.env` 或代码中配置组织级万能密码，杜绝全组织越权风险。
* **严禁使用 `Password Grant` 模拟登录换票**：对于微信/QQ 注册（无密码）或开启了 MFA 的账号，密码模式会直接被拒并导致双账号分裂。客户端统一走标准的 **OAuth2 Authorization Code + PKCE** 获取长效 `refresh_token` 进行后台静默续期。

### 3. 三大核心业务场景全打通闭环

#### 场景 A：梨课程客户端全自动静默认证与账号归口（原生直连，零网页跳转）
1. **原生直连学校系统**：用户在梨课程客户端原生登录页输入学号与密码，客户端直接在后台通过 HTTP 协议请求**学校系统（`ids.njust.edu.cn`）**完成登录，并拿到目标服务（`bkjw.njust.edu.cn/cas_ticket_trap_404`）的 30 秒一次性 `ST` 票据（仅客户端内存瞬时流转，严禁落盘密码）。
2. **后台核验与唯一账号归口（`POST /api/auth/campus-login`）**：
   * 学籍认证服务向**学校系统**核销 `ST`，提取真实学号与姓名。
   * **防账号分裂校验（关键）**：在调用梨课程用户中心建号前，**必须先查询本地强绑定数据库该 `student_id` 是否已关联既有 `casdoor_user`**（例如用户此前在网页端通过微信注册并使用教育邮箱绑定的 `wechat_xxx`）。
     * 若本地已关联 `casdoor_user`：直接复用该既有账号，调用梨课程用户中心 `UpdateUser` 回写认证属性，**严禁按学号新建第二个重名账号**。
     * 若本地与梨课程用户中心均无此人：则调用 `AddUser` 以学号静默建号（`Name = 学号`、`Email = <学号>@njust.edu.cn`）。
   * **全量回写学籍属性**：统一写入 `Tag = "verified_student"`、`IsVerified = true`、`Properties["student_id"] = 学号`、`Properties["verified_by"] = "school_auth"`。
   * 接口签发本服务 HS256 会话（统一使用关联后的 `casdoor_user`）并返回绑定状态；响应只含本地 `token`，不含官方令牌，官方令牌由客户端走 PKCE 自行获取。

#### 场景 B：梨课程客户端获取官方长效凭证与无感打开第三方应用
1. 梨课程客户端通过标准 **OAuth2 Authorization Code + PKCE** 流程向**梨课程用户中心（`auth2.njust.store`）**获取官方 `access_token` 与长效 `refresh_token`，后续在后台通过 `refresh_token` 静默刷新，**100% 兼容纯学号建号、微信补绑账号与 MFA 账号**。
2. 用户在梨课程客户端内点开食堂点评（`canteen-review`）等**第三方校园应用**时，客户端直接携带官方凭证走标准 OAuth2/OIDC 协议授权并进入应用，全程零弹窗、零自建票据中间层。

#### 场景 C：纯浏览器网页访问与账号全端化升级
1. **网页登录与教育邮箱补绑**：外部浏览器访问第三方应用或学籍认证服务网页端时，跳转至**梨课程用户中心（`auth2.njust.store`）**使用独立密码、微信或 QQ 登录/注册；未绑定学号的账号回调后进入学籍认证服务网页端，通过 **`@njust.edu.cn` 教育邮箱验证码**完成学籍核验并回写 `verified_student`。
2. **免旧密码设置独立密码**：静默建号生成的初始密码为 32 位随机字符串，学生不可知。学籍认证服务提供 `POST /api/user/set-password`（后台先调用梨课程用户中心 `/api/set-password` 且 `oldPassword` 留空，确认成功后再调用 `UpdateUser` 回写 `Properties["has_custom_password"] = "true"`）；微信、QQ 与手机号的绑定/解绑引导外链跳转 `{CASDOOR_ENDPOINT}/account`。

---

## 二、 分阶段执行任务书（Agent 严格按顺序交付）

### 阶段 1：彻底清理历史残留（减法重构）
1. 删除仓库中任何残留的 `SSO_CLIENTS` 配置、`/api/auth/sso/*` 路由（如 `sso.go`）、`CASDOOR_MASTER_PASSWORD` 环境变量读取以及 `ImpersonateUser` / `PasswordGrant` 模拟登录换票代码。
2. 清理代码与文档中混用的 `CAS` 缩写，统一替换为 `SchoolAuth` / `SchoolClient` 与 `UserCenter` / `Casdoor`。
3. 清理 `tool/webvpn_login_test.py` 中的示例凭据为占位符，移除本地明文会话缓存文件，确保仓库无任何明文敏感信息。

### 阶段 2：修复 `EnsureStudent` 账号归口与 `campus-login` 收口
1. 改造 `EnsureStudent` 与 `campusLogin`：
   * 核销学校 `ST` 后优先查询本地 `student_profiles` 表获取既有 `casdoor_user`；若存在则直接复用并更新属性，不存在才按学号新建。
   * `campusLogin` 签发本地会话统一使用该 `casdoor_user`，移除所有模拟密码换票调用。
2. 补充单元测试与集成测试：
   * 覆盖“微信先建号 (`wechat_xxx`) -> 教育邮箱绑定学号 -> App 端 `campus-login` 登录”全链路，验证账号不分裂、属性完整回写、接口正常返回 `200`。

### 阶段 3：完成 `web/index.html` 四分区用户中心前端收尾
1. 采用 **Vue 3 (CDN) + Tailwind CSS** 实现单文件页面，通过 Go `//go:embed` 打包进主程序。
2. 界面与交互规范：
   * **登录页**：极简设计，仅保留【前往梨课程用户中心登录】（支持微信 / QQ / 独立密码），不放置手动粘贴 `ST` 卡片。
   * **待补认证视图**：提供 `@njust.edu.cn` 教育邮箱验证码绑定主面板（含 60 秒发送倒计时）。
   * **已登录四分区用户中心**：顶部身份信息区（头像/学号/昵称/角色徽标/退出）、认证状态三徽标（学校认证/教育邮箱/梨课程用户中心）、账号信息与安全升级区（昵称内联编辑、**站内免旧密码设置独立密码面板**、外链跳转 `{CASDOOR_ENDPOINT}/account` 绑定微信/QQ/手机）、最近 10 条登录与认证记录区，以及仅管理员可见的动态配置与发信测试面板（严格保持 `smtp.mock_enabled=true` 时仅输出服务端结构化日志、绝不在 HTTP 响应中回显验证码的安全红线）。

### 阶段 4：文档对齐与全量验收
1. 同步更新 `docs/ROADMAP.md` 与 `docs/API.md`，确保与代码实现 100% 一致。
2. 执行 `gofmt -l .`、`go vet ./...`、`go test -v ./...` 确认全部通过，按 `refactor:`、`feat:`、`test:`、`docs:` 分阶段提交 Git 并输出上线部署核对清单。