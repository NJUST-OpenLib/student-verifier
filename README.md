# student-verifier

校园统一用户中心与学生身份核验服务。后端为 Go + Gin，数据存 SQLite，身份托管在 Casdoor，身份核验通道为学校金智 CAS 与 `@njust.edu.cn` 教育邮箱。

本阶段交付 Phase 1 至 Phase 4：Go 后端核心代码、单元测试、`.env.example`。前端页面在后续阶段交付。

## 1. 目录结构

```
main.go                     进程入口，装配依赖，注册优雅停机与清理任务
internal/config             引导配置读取与校验（godotenv）
internal/logger             结构化 JSON 日志与脱敏工具
internal/db                 SQLite 连接、PRAGMA、版本化迁移
internal/settings           system_settings 读写、校验、缓存与热更新
internal/cas                CAS p3/serviceValidate 票据核销与 service 白名单
internal/identity           Casdoor 账号创建与密码设置
internal/auth               HS256 会话令牌签发与校验
internal/store              票据、档案、验证码、审计的数据访问
internal/mail               SMTP 发信，含 Mock 模式
internal/httpapi            路由、中间件、处理器、统一响应
.env.example                引导配置模板
```

## 2. 启动

```
cp .env.example env/.env
# 编辑 env/.env，至少填写 SESSION_SECRET、CASDOOR_CLIENT_SECRET、SMTP_PASS
go run .
```

编译产物：

```
go build -o bin/student-verifier.exe .
```

默认监听 `:8080`，健康检查 `GET /healthz`。

## 3. 配置分层

第一层是 `.env` 引导配置，只在进程启动时读取，用于端口、数据库路径、Casdoor 凭证与管理员名单。查找顺序为工作目录 `.env`，其次 `env/.env`。

第二层是 `system_settings` 表，保存运行期可调参数。启动时若对应键不存在，则用 `.env` 中的初始值写入一次；此后只能通过后台接口修改，修改后立即生效，不需要重启。

| 键 | 含义 | 默认值 |
| --- | --- | --- |
| cas.base_url | 统一身份认证服务地址 | .env 的 CAS_BASE_URL |
| cas.allowed_hosts | 允许核销票据的 service 域名 | .env 的 ALLOWED_CAS_HOSTS |
| email.allowed_suffix | 教育邮箱后缀 | .env 的 ALLOWED_EMAIL_SUFFIX |
| auth.email_code_ttl_minutes | 验证码有效期 | 10 |
| auth.email_code_max_attempts | 验证码最大校验次数 | 5 |
| auth.email_code_cooldown_seconds | 同一用户发码冷却 | 60 |
| smtp.host | SMTP 服务器 | .env 的 SMTP_HOST |
| smtp.port | SMTP 端口 | 465 |
| smtp.username | SMTP 账号 | .env 的 SMTP_USER |
| smtp.password | SMTP 授权码 | .env 的 SMTP_PASS |
| smtp.from | 发件人 | .env 的 SMTP_FROM |
| smtp.mock_enabled | Mock 发信开关 | false |
| auth.session_ttl_hours | 登录态有效期 | 12 |
| security.ticket_retention_hours | 票据记录保留时长 | 72 |

`smtp.password` 读取时脱敏返回，提交空字符串表示保持原值。

## 4. 接口

统一响应体为 `{"ok":true,"data":...}` 或 `{"ok":false,"error":{"code":"...","message":"..."}}`。鉴权使用 `Authorization: Bearer <token>`。

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| GET | /healthz | 无 | 健康检查，包含数据库连通性 |
| POST | /api/auth/campus-login | 无 | 核销 CAS 票据，静默建号并签发登录态 |
| GET | /api/user/profile | 学生 | 读取当前学生档案 |
| POST | /api/user/set-password | 学生 | 免旧密码设置站内密码 |
| POST | /api/verify/email/send | 学生 | 向本人教育邮箱发送验证码 |
| POST | /api/verify/email/confirm | 学生 | 校验验证码并标记邮箱已验证 |
| GET | /api/admin/settings | 管理员 | 读取运行期配置，密钥脱敏 |
| PUT | /api/admin/settings | 管理员 | 批量热更新配置 |
| GET | /api/admin/settings/catalog | 管理员 | 配置项中文说明 |
| POST | /api/admin/settings/smtp-test | 管理员 | 按当前配置发送测试邮件 |
| GET | /api/admin/overview | 管理员 | 学生数、审计事件、配置概览 |

直登请求示例：

```
POST /api/auth/campus-login
{"ticket":"ST-123456","service":"https://bkjw.njust.edu.cn/index"}
```

成功响应包含 `token`、`expiresAt`、`isNewUser`、`student.studentId`、`student.email`、`student.role`、`accountCenterUrl`。

首次静默建号时，服务端会用刚生成的随机初始密码向 Casdoor 换取一次标准令牌，成功则在响应中附加 `casdoorAccessToken`、`casdoorTokenType`、`casdoorExpiresIn`。换取失败只记录告警，登录照常成功。该初始密码只在本次请求的内存中存在，不写库、不写日志。

## 5. 验证命令

```
go vet ./...
go test ./...
go test -race ./internal/store ./internal/settings
go build -o bin/student-verifier.exe .
```

启动后手工验证：

```
curl -s http://localhost:8080/healthz
curl -s -X POST http://localhost:8080/api/auth/campus-login \
  -H "Content-Type: application/json" \
  -d '{"ticket":"ST-123456","service":"https://bkjw.njust.edu.cn/index"}'
curl -s http://localhost:8080/api/user/profile -H "Authorization: Bearer <token>"
```

## 6. 验收清单

1. `go vet ./...` 与 `go test ./...` 全部通过。
2. `GET /healthz` 返回 `status=ok`，数据库不可用时返回 503。
3. 首次直登返回 `isNewUser=true`，同一票据第二次提交返回 409。
4. `service` 域名不在白名单时返回 400，票据无效时返回 401。
5. 未携带令牌访问 `/api/user/profile` 返回 401，学生访问 `/api/admin/*` 返回 403。
6. 弱密码返回 400，合法密码返回 200 并写入 Casdoor。
7. 验证码只允许发送到本人教育邮箱，重复使用同一验证码返回 400。
8. 修改 `email.allowed_suffix` 后立即生效，无需重启。
9. 进程收到 `Ctrl+C` 或 `SIGTERM` 后完成在途请求并关闭数据库连接。

## 7. 安全约定

1. 票据按 `SHA256(ticket|service)` 存库，主键唯一，重放由数据库约束拦截。
2. 验证码只保存 `SHA256(code|学号|用途)`，不落明文。
3. 日志不输出密码、授权码、客户端密钥与验证码；`smtp.password` 在接口层脱敏。
4. 请求体限制 1MB，未知字段直接拒绝，所有配置值经白名单校验后写库。
5. 登录与设置密码按 IP 与学号限流，验证码按小时限额。
