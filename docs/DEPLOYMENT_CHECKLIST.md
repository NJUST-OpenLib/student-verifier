# 上线部署清单（用户中心唯一 IdP 版）

## 1. 账号中心（student-verifier）

- [ ] `PUBLIC_BASE_URL=https://verify.njust.store`
- [ ] `SESSION_SECRET` 至少 32 字节
- [ ] `CASDOOR_ENDPOINT=https://auth2.njust.store`
- [ ] `CASDOOR_CLIENT_ID` / `CASDOOR_CLIENT_SECRET` / `CASDOOR_CERTIFICATE`
- [ ] `CASDOOR_ORGANIZATION_NAME` / `CASDOOR_APPLICATION_NAME`
- [ ] **`CASDOOR_MASTER_PASSWORD`**：与 Casdoor 组织 Master Password 一致，仅服务端保存
- [ ] 确认 `.env` 中没有 `SSO_CLIENTS`、`SSO_TICKET_TTL_SECONDS`、`SSO_USER_ID_SECRET`
- [ ] `SCHOOL_AUTH_BASE_URL=https://ids.njust.edu.cn/authserver`（旧名 `CAS_BASE_URL`）
- [ ] `ALLOWED_SCHOOL_HOSTS`（旧名 `ALLOWED_CAS_HOSTS`） 至少包含 `bkjw.njust.edu.cn`
- [ ] 执行 `gofmt -l .`（排除 `.probe3`、`.uitest-work` 等临时目录）、`go vet ./...`、`go test ./...`
- [ ] 部署后检查日志不出现学校密码、初始密码、master password、access_token、refresh_token

## 2. Casdoor 用户中心

- [ ] 应用开启 JWT-Custom，把 `Tag` 与 `Properties` 加入令牌载荷
- [ ] 应用允许 password grant（新用户初始密码换取）与 impersonation
- [ ] 组织设置 Master Password，并与账号中心环境变量一致
- [ ] 账号中心应用具备用户读写权限（建号、回写 Tag/Properties、设密、改昵称）
- [ ] 第三方应用只注册 Casdoor 应用，不注册到账号中心
- [ ] 不手工分发 `.pem`；第三方使用 JWKS 自动发现

## 3. 梨课程客户端

- [ ] 构建参数 `CLOUD_ACCOUNT_BASE_URL=https://verify.njust.store`
- [ ] `campus-login` 响应包含 `access_token` / `refresh_token` / `expires_in`
- [ ] 客户端只把官方令牌放内存；退出/切号清理
- [ ] 不再调用 `/api/auth/sso/*`，不存在 `SSO_CLIENTS`
- [ ] 真实账号验证：新用户首登 → 官方令牌 → `/api/userinfo` 返回
      `tag=verified_student` 与 `properties.student_id`
- [ ] 老用户二次登录同样返回官方令牌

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
# 用官方 access_token 验证身份
curl -s https://auth2.njust.store/api/userinfo \
  -H "Authorization: Bearer $ACCESS_TOKEN"
```

期望响应包含：

```json
{
  "tag": "verified_student",
  "properties": {
    "student_id": "2026000001"
  }
}
```
