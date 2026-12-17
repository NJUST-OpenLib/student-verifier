# 第三方校园应用接入梨课程用户中心（OIDC）

> 唯一账号与认证中心：`https://auth2.njust.store`（Casdoor）
>
> 学籍认证服务 `https://verify.njust.store` 只负责学籍核验与账号初始化写回，
> **第三方应用严禁与它产生任何运行时接口耦合**。

## 1. 接入准备

向用户中心管理员申请一个 Casdoor 应用，只拿 3 个参数：

| 参数 | 示例 | 保管 |
|---|---|---|
| `Issuer` | `https://auth2.njust.store` | 固定值 |
| `Client ID` | `app_canteen_xxxxxx` | 公开，可进前端 |
| `Client Secret` | `xxxxxxxx` | 仅后端环境变量，禁止下发前端/移动端 |

## 2. 令牌验签

### 模式 A：JWKS 本地验签（推荐）

```text
https://auth2.njust.store/.well-known/openid-configuration
  → jwks_uri = https://auth2.njust.store/.well-known/jwks
```

验签库自动缓存公钥，遇到新 `kid` 自动刷新；不要手工复制 `.pem`。

必须断言：

1. `iss == "https://auth2.njust.store"`
2. `aud` 包含自己的 `Client ID`
3. `exp` 未过期（允许 30 秒时钟偏差）
4. `tag == "verified_student"`
5. `properties.student_id` 非空且为合法学号

### 模式 B：在线 userinfo（不能用于核验）

```http
GET https://auth2.njust.store/api/userinfo
Authorization: Bearer <access_token>
```

实测返回字段只有 `aud`、`email`、`iss`、`name`、`preferred_username`、`sub`，属标准 OIDC 基础字段。
它不返回 `tag`，也不返回 `properties`，因此**不能**用该接口判断学生身份是否已核验。

需要 `tag` 与 `properties.student_id` 时只能用模式 A：先 JWKS 本地验签，再解析 `access_token` 或 `id_token` 的 JWT 载荷。
`userinfo` 仅适合取基础展示字段，不要因为该接口返回 200 就跳过验签，也不要解析未验签的 JWT。

## 3. 接入时序

```text
浏览器 / 梨课程客户端
   │ 1. GET /login/oauth/authorize
   │    Web 使用 Authorization Code + PKCE(S256)
   ▼
梨课程用户中心
   │ 2. 登录（独立密码 / 微信 / QQ）或已有 SSO 会话
   │ 3. 302 回调 ?code=xxx&state=xxx
   ▼
第三方后端
   │ 4. POST /api/login/oauth/access_token
   │    code + client_id + client_secret
   ▼
梨课程用户中心
   │ 5. access_token / id_token / refresh_token
   ▼
第三方后端
   │ 6. 校验 iss/aud/exp/tag/student_id
   │ 7. 建立 HttpOnly Cookie 会话
   ▼
第三方业务
```

第三方只需要实现一套标准 `Authorization Code` 回调；外部浏览器与梨课程客户端
内嵌使用同一套代码。

## 4. Claims 结构

Casdoor 应用令牌格式保持 `JWT`（或改用 `JWT-Custom` 并在 Token fields 显式加入 `Tag` 与 `Properties`），确保令牌载荷里有 `tag` 与 `properties`：

```json
{
  "iss": "https://auth2.njust.store",
  "aud": "app_canteen_xxxxxx",
  "sub": "2026000001",
  "name": "2026000001",
  "displayName": "张三",
  "tag": "verified_student",
  "properties": {
    "student_id": "2026000001",
    "verified_by": "school_auth",
    "has_custom_password": "true"
  }
}
```

`sub` 或 `properties.student_id` 作为业务唯一主键；禁止用可修改的 `displayName`。

## 5. Go 参考实现

```go
provider, err := oidc.NewProvider(ctx, "https://auth2.njust.store")
if err != nil {
    return err
}

oauth2Config := &oauth2.Config{
    ClientID:     clientID,
    ClientSecret: clientSecret,
    RedirectURL:  redirectURL,
    Endpoint:     provider.Endpoint(),
    Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
}

verifier := provider.Verifier(&oidc.Config{ClientID: clientID})

token, err := oauth2Config.Exchange(ctx, code)
if err != nil {
    return err
}
rawIDToken, _ := token.Extra("id_token").(string)
if rawIDToken == "" {
    rawIDToken = token.AccessToken
}
idToken, err := verifier.Verify(ctx, rawIDToken)
if err != nil {
    return err
}

var claims struct {
    Sub        string `json:"sub"`
    Tag        string `json:"tag"`
    Properties struct {
        StudentID string `json:"student_id"`
    } `json:"properties"`
}
if err := idToken.Claims(&claims); err != nil {
    return err
}
if claims.Tag != "verified_student" || claims.Properties.StudentID == "" {
    return errors.New("account is not a verified student")
}
```

Python / TypeScript：

- Python：`PyJWKClient("https://auth2.njust.store/.well-known/jwks")` +
  `jwt.decode(..., algorithms=["RS256"], audience=CLIENT_ID, issuer=ISSUER)`。
- Node：`createRemoteJWKSet(new URL("https://auth2.njust.store/.well-known/jwks"))` +
  `jwtVerify(token, JWKS, { issuer, audience: CLIENT_ID })`。

## 6. 安全清单

- [ ] `Client Secret` 只在后端环境变量。
- [ ] 只用 JWKS 自动发现，不硬编码 `.pem`。
- [ ] 同时校验 `iss` / `aud` / `exp`。
- [ ] 核心业务要求 `tag == "verified_student"`。
- [ ] 用 `student_id` / `sub` 做唯一关联。
- [ ] 回调后清理地址栏 `code`，建立 `HttpOnly; Secure; SameSite=Lax` Cookie。
- [ ] 不把原始令牌长期放 `localStorage`。
- [ ] 不调用 `verify.njust.store`；不使用任何自建 ticket / exchange。
- [ ] 不信任客户端传入的 `user_id` / `student_id`，只信用户中心签发的令牌。
