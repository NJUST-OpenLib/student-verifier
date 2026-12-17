# 梨课程校园统一身份认证与账号体系改造计划

> 术语：
> - **学校系统**：`https://ids.njust.edu.cn`（南京理工大学统一身份认证）
> - **梨课程用户中心**：`https://auth2.njust.store`（Casdoor，全生态唯一 IdP）
> - **学籍认证服务**：`https://verify.njust.store`（本服务，只做学籍核验与账号初始化助手）
> - **第三方校园应用**：食堂点评、课程评价、云备份等业务应用

## 1. 唯一真相源

```text
学校系统
   │ 只被学籍认证服务核验
   ▼
学籍认证服务（student-verifier）
   │ 管理 API 建号 / 回写 Tag、Properties
   ▼
梨课程用户中心（Casdoor，唯一账号与 SSO 中心）
   │ 标准 OAuth2 / OIDC
   ├──────────────┬──────────────┐
   ▼              ▼              ▼
梨课程客户端    第三方 Web     第三方 App / WebView
```

原则：

1. 第三方应用只配置用户中心的 `Issuer`、`Client ID`、`Client Secret`。
2. 第三方应用只解析用户中心签发并经验签的 JWT 载荷；`/api/userinfo` 只含 OIDC 基础字段，不含 `tag` 与 `properties`。
3. 学籍认证服务不提供任何供第三方运行时调用的身份接口。
4. 不新增 `SSO_CLIENTS`、自建 ticket、`sso/ticket`、`sso/exchange` 等第二套认证。
5. 不修改 Casdoor 源码与表结构，只通过 OpenAPI 读写。

## 2. 三个核心场景

### A. 客户端全自动静默登录与建号

1. 客户端原生登录学校系统，拿到目标服务的一次性 ST；学校密码只在内存瞬时使用。
2. 客户端调用 `POST /api/auth/campus-login` 提交 ST。
3. 学籍认证服务核销 ST，调用 Casdoor 管理 API：
   - **账号归并铁律**：建号前先查本地 `student_profiles` 是否已存在该 `student_id` 的
     `casdoor_user`（例如 `922110800724` 已绑 `user_qs38p7`），存在则直接复用该账号，
     严禁按学号另建第二个账号；
   - 新账号：`Name = 学号`、`Email = 学号@njust.edu.cn`、`Tag = verified_student`、
     `Properties.student_id = 学号`、`Properties.verified_by = school_auth`；
   - 已有账号：更新认证标签与属性，不新建。
4. `campus-login` 只返回本服务本地会话 `token`（用于 `/api/user/*` 管理接口）与绑定状态，
   响应中**不含** `access_token` / `refresh_token`。
5. 官方 `access_token` / `refresh_token` 由梨课程客户端通过标准 OAuth2 Authorization Code + PKCE(S256)
   自行获取并用 `refresh_token` 静默刷新；服务端不参与、不代签。该路径兼容微信/QQ 无密码账号与 MFA 账号。

### B. 客户端内打开第三方应用

客户端用官方令牌完成用户中心侧静默授权，向第三方应用交出标准 `?code=xxx`；
第三方后端用 `Client Secret` 换 token、校验 claims、建立自己的 HttpOnly 会话。
第三方只需要一套标准 Authorization Code 回调，不写客户端专用分支。

> 第三方严禁调用 `verify.njust.store`；客户端也不向第三方传递学校 ST 或学校密码。

### C. 浏览器访问与账号全端化

1. 外部浏览器访问第三方应用，跳转 Casdoor 登录（独立密码 / 微信 / QQ）。
2. 未绑定学号的新账号，登录后进入学籍认证服务网页端，用 `@njust.edu.cn` 邮箱验证码完成核验。
3. 学籍认证服务提供免旧密码设密：
   `POST /api/user/set-password` → Casdoor `/api/set-password` → 回写
   `Properties.has_custom_password=true`。
4. 昵称修改写回 Casdoor `DisplayName`；最近登录记录由本服务审计表提供。

## 3. 当前实现状态

| 项 | 状态 |
|---|---|
| `campus-login` 核销 ST、建号/回写、签发本地会话 | 已完成 |
| `campus-login` 账号归并（复用既有 `casdoor_user`，不新建重复账号） | 待补齐 |
| `campus-login` 返回官方令牌 | 已移除，改由客户端 PKCE 自行获取 |
| 免旧密码设密、昵称、登录记录 | 已完成 |
| Vue 3 用户中心页面（登录、待补认证、已登录） | 已完成；登录页已移除手动粘贴票据卡片 |
| 设备登记接口 | 已完成 |
| 自建 SSO ticket / exchange | 已删除 |
| 第三方接入文档 | 本文 + `THIRD_PARTY_INTEGRATION.md` |
| 客户端官方令牌持久化 / 刷新 | 客户端内存持有；后续按安全存储方案增强 |

## 4. 接口边界

本服务保留：

- `POST /api/auth/campus-login`
- `GET /api/auth/login-url`
- `POST /api/auth/oauth-exchange`
- `POST /api/auth/callback`
- `GET /api/user/profile`
- `POST /api/user/set-password`
- `POST /api/user/nickname`
- `GET /api/user/login-history`
- 设备接口、补认证接口、管理接口

本服务明确不提供：

- `SSO_CLIENTS` / 应用注册表 / 应用密钥；
- 任何 `sso/ticket`、`sso/exchange`、第三方身份查询接口；
- 第三方运行时依赖的 JWKS 或令牌签发。

## 5. 验收

1. `gofmt -l .`、`go vet ./...`、`go test ./...` 通过。
2. 新用户 `campus-login` 返回本地 `token` 与 `student.studentId`，响应中不含 `access_token` / `refresh_token`。
3. 老用户重复登录复用同一 `casdoor_user`，不产生第二个账号，响应同样只含 `token`。
4. 梨课程客户端按 `THIRD_PARTY_INTEGRATION.md` 走 PKCE 拿到官方令牌，经 JWKS 本地验签后解析
   JWT 载荷，能读到 `tag=verified_student` 与 `properties.student_id`；`/api/userinfo` 只返回 OIDC
   基础字段，不作为核验依据（该步骤由客户端完成，本服务不参与）。
5. 任意第三方应用按 `THIRD_PARTY_INTEGRATION.md` 接入，不调用本服务。
6. 浏览器登录页只出现用户中心登录入口，不再有手动粘贴 ST 卡片。
7. 设置独立密码、修改昵称、查看登录记录、设备列表均可用。
8. 代码与文档中不再出现 `sso/ticket`、`sso/exchange`、`SSO_CLIENTS`、`CASDOOR_MASTER_PASSWORD`。

## 6. 上线前置

1. Casdoor 应用令牌格式保持 `JWT`（或改用 `JWT-Custom` 并在 Token fields 显式加入 `Tag` 与 `Properties`），确保令牌载荷里有 `tag` 与 `properties.student_id`。
2. 配置 `PUBLIC_BASE_URL=https://verify.njust.store` 与 Casdoor 回调地址。
3. 梨课程客户端接入 OAuth2 Authorization Code + PKCE，回调地址在用户中心应用登记。
4. 第三方应用在 Casdoor 注册，拿到 `Client ID` / `Client Secret`。
5. 用户中心证书通过 JWKS 自动发现，不手工分发 `.pem`。

## 7. 风险

| 风险 | 影响 | 处理 |
|---|---|---|
| 客户端 PKCE 实现有误 | 拿不到官方令牌或令牌被第三方误用 | 统一用成熟 OIDC 库，强制校验 iss/aud/exp/tag |
| Casdoor 不可用 | 无法登录或刷新令牌 | 本地会话按需降级；客户端提示稍后重试 |
| 第三方不校验 aud | 令牌跨应用重放 | 接入文档强制 aud/iss/exp/tag 四项断言 |
| 客户端令牌落盘 | 设备丢失导致凭证泄漏 | 仅内存持有；后续接系统安全存储 |
| 旧 auth 服务仍在 | 生态出现第二个 IdP | 明确下线计划，第三方只允许 Casdoor |
