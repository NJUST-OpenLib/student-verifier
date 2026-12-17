# 上线部署清单（用户中心唯一 IdP 版）

## 1. 账号中心（student-verifier）

- [ ] `PUBLIC_BASE_URL=https://verify.njust.store`
- [ ] `SESSION_SECRET` 至少 32 字节
- [ ] `CASDOOR_ENDPOINT=https://auth2.njust.store`
- [ ] `CASDOOR_CLIENT_ID` / `CASDOOR_CLIENT_SECRET` / `CASDOOR_CERTIFICATE`
- [ ] `CASDOOR_ORGANIZATION_NAME` / `CASDOOR_APPLICATION_NAME`
- [ ] 确认 `.env` 中没有 `CASDOOR_MASTER_PASSWORD`、`SSO_CLIENTS`、`SSO_TICKET_TTL_SECONDS`、`SSO_USER_ID_SECRET`
- [ ] `SCHOOL_AUTH_BASE_URL=https://ids.njust.edu.cn/authserver`（旧名 `CAS_BASE_URL`）
- [ ] `ALLOWED_SCHOOL_HOSTS`（旧名 `ALLOWED_CAS_HOSTS`） 至少包含 `bkjw.njust.edu.cn`
- [ ] 执行 `gofmt -l .`（排除 `.probe3`、`.uitest-work` 等临时目录）、`go vet ./...`、`go test ./...`
- [ ] 部署后检查日志不出现学校密码、初始密码、学校票据、会话 token 与 SMTP 授权码

## 2. Casdoor 用户中心

- [ ] 令牌格式保持 `JWT`（Casdoor 的 JWT 带全部用户字段，含 `tag` 与 `properties`）；若改用 `JWT-Custom`，须在 Token fields 显式加入 Tag 与 Properties，并以解码后的令牌能读到这两项为准
- [ ] 应用允许 Authorization Code + PKCE 授权（供梨课程客户端取官方令牌）
- [ ] 关闭 password grant 与 impersonation，组织不设置 Master Password
- [ ] 账号中心应用具备用户读写权限（建号、回写 Tag/Properties、设密、改昵称）
- [ ] 第三方应用只注册 Casdoor 应用，不注册到账号中心
- [ ] 不手工分发 `.pem`；第三方使用 JWKS 自动发现

## 3. 梨课程客户端

- [ ] 构建参数 `CLOUD_ACCOUNT_BASE_URL=https://verify.njust.store`
- [ ] `campus-login` 响应只含本地 `token` / `tokenType` / `expiresAt` / `student` / `accountCenterUrl`，不含官方令牌
- [ ] 客户端自行实现 OAuth2 Authorization Code + PKCE(S256)，用 `refresh_token` 静默续期
- [ ] 客户端只把官方令牌放内存；退出/切号清理
- [ ] 不再调用 `/api/auth/sso/*`，不存在 `SSO_CLIENTS`
- [ ] 真实账号验证：PKCE 换到的官方令牌经 JWKS 本地验签后，JWT 载荷含 `tag=verified_student`
      与 `properties.student_id`；`/api/userinfo` 只返回 OIDC 基础字段，不含这两项
- [ ] 老用户二次登录复用同一账号中心账号，不产生第二个账号

## 4. 第三方校园应用

- [ ] 只配置 `Issuer`、`Client ID`、`Client Secret`
- [ ] 实现标准 Authorization Code 回调
- [ ] JWKS 验签并断言 `iss` / `aud` / `exp` / `tag` / `properties.student_id`
- [ ] 建立自己的 HttpOnly Cookie 会话，清理地址栏 `code`
- [ ] 删除 `OAUTH_TICKET_URL`、`OAUTH_CLIENT_ID/SECRET` 等旧票据配置
- [ ] 不调用 `verify.njust.store` 的运行时接口

## 5. 验收命令

```bash
gofmt -l . | grep -v '^.probe3/' | grep -v '^.uitest-work/'
go vet ./...
go test ./...
```

```bash
# 在线接口只作连通性与基础字段检查，它不含 tag 与 properties
curl -s https://auth2.njust.store/api/userinfo \
  -H "Authorization: Bearer $ACCESS_TOKEN"
```

期望响应只含 OIDC 基础字段：

```json
{
  "aud": ["app_xxxx"],
  "email": "user@example.com",
  "iss": "https://auth2.njust.store",
  "name": "user_qs38p7",
  "preferred_username": "user_qs38p7",
  "sub": "..."
}
```

核验结果必须从令牌载荷读取，验签后断言：

```json
{
  "tag": "verified_student",
  "properties": {
    "student_id": "2026000001"
  }
}
```
