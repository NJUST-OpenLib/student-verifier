# student-verifier

校园统一用户中心与学生身份核验服务。后端为 Go + Gin，数据存 SQLite，身份托管在 Casdoor，身份核验通道为学校金智学校系统 与 `@njust.edu.cn` 教育邮箱。

本阶段交付 Phase 1 至 Phase 6：Go 后端核心代码、单元测试、Vue 3 内嵌单页前端、部署配置与 `.env.example`。

## 1. 目录结构

```
main.go                     进程入口，装配依赖，注册优雅停机与清理任务
internal/config             引导配置读取与校验（godotenv）
internal/logger             结构化 JSON 日志与脱敏工具
internal/db                 SQLite 连接、PRAGMA、版本化迁移
internal/settings           system_settings 读写、校验、缓存与热更新
internal/schoolauth                学校系统 p3/serviceValidate 票据核销与 service 白名单
internal/identity           Casdoor 账号创建、密码设置、OAuth 换取与属性回写
internal/auth               HS256 会话令牌签发与校验
internal/store              票据、档案、绑定、设备、验证码、审计的数据访问
internal/mail               SMTP 发信，含 Mock 模式
internal/httpapi            路由、中间件、处理器、统一响应
web/index.html              Vue 3 单页前端，经 go:embed 内嵌进二进制
web/embed.go                静态资源内嵌入口
deploy/                     systemd 单元、Caddyfile 示例与部署说明
docs/API.md                 接口文档，含字段表、示例与错误码
docs/ROADMAP.md             用户中心改造与身份接入计划
docs/THIRD_PARTY_INTEGRATION.md  第三方应用 OIDC 接入规范
docs/DEPLOYMENT_CHECKLIST.md     上线部署清单
scripts/integration_test.sh 接口联调脚本
docs/DESIGN_AND_SPEC.md     接口契约与实现规范
.env.example                引导配置模板
```

## 2. 启动

```
cp .env.example env/.env
# 编辑 env/.env，至少填写 SESSION_SECRET、CASDOOR_CLIENT_SECRET、
# CASDOOR_MASTER_PASSWORD、SMTP_PASS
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
| cas.base_url | 统一身份认证服务地址 | .env 的 SCHOOL_AUTH_BASE_URL |
| cas.allowed_hosts | 允许核销票据的 service 域名 | .env 的 ALLOWED_SCHOOL_HOSTS |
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
| GET | / | 无 | 内嵌前端单页 |
| POST | /api/auth/campus-login | 无 | 核销学校票据，静默建号并签发登录态与用户中心官方令牌 |
| GET | /api/auth/login-url | 无 | 获取账号中心授权地址 |
| GET | /api/auth/callback | 无 | 账号中心回调，302 回前端并带一次性换取码 |
| POST | /api/auth/oauth-exchange | 无 | 用一次性换取码取回登录态 |
| GET | /api/user/profile | 登录 | 读取当前学生档案、绑定状态与账号中心资料 |
| POST | /api/user/nickname | 登录 | 修改昵称并写回账号中心 |
| GET | /api/user/login-history | 登录 | 读取最近 10 条登录与认证记录 |
| POST | /api/user/set-password | 学生 | 免旧密码设置站内密码 |
| GET | /api/user/devices | 学生 | 读取当前学生登记的设备列表 |
| POST | /api/user/devices | 学生 | 登记或更新一台设备 |
| DELETE | /api/user/devices/:id | 学生 | 删除一台设备记录 |
| POST | /api/verify/school/ticket | 登录 | 提交票据补认证，绑定学号 |
| POST | /api/verify/email/send | 登录 | 向本人教育邮箱发送验证码 |
| POST | /api/verify/email/confirm | 登录 | 校验验证码，绑定学号或标记邮箱已验证 |
| GET | /api/admin/settings | 管理员 | 读取运行期配置，密钥脱敏 |
| PUT | /api/admin/settings | 管理员 | 批量热更新配置 |
| GET | /api/admin/settings/catalog | 管理员 | 配置项中文说明 |
| POST | /api/admin/settings/smtp-test | 管理员 | 按当前配置发送测试邮件 |
| GET | /api/admin/overview | 管理员 | 学生数、审计事件、配置概览 |

鉴权列中的「登录」指任意有效会话，包含未绑定学号的待补认证会话；「学生」指已完成学号绑定的会话；「管理员」指学号在 `ADMIN_STUDENT_IDS` 中的会话。

字段级契约、请求响应示例与错误码见 `docs/API.md`。

直登请求示例，两种写法等价，`rawUrl` 可由服务端自动剥离 `ticket` 参数：

```
POST /api/auth/campus-login
{"rawUrl":"https://bkjw.njust.edu.cn/index?ticket=ST-123456"}
```

```
POST /api/auth/campus-login
{"ticket":"ST-123456","service":"https://bkjw.njust.edu.cn/index"}
```

成功响应包含 `token`、`expiresAt`、`isNewUser`、`student.studentId`、`student.email`、`student.role`、`accountCenterUrl`。

登录成功后，服务端会向 Casdoor 换取官方 OAuth2 令牌，并在响应中返回 `access_token`、`refresh_token`、`token_type`、`expires_in`。新用户使用刚生成的随机初始密码换取；已有用户使用组织 master password（`CASDOOR_MASTER_PASSWORD`）做 impersonation。换取失败返回 502，不签发不完整登录态。初始密码与 master password 都只在服务端内存/环境变量中使用，不写库、不写日志、不下发客户端。

直登请求还可携带可选设备字段 `deviceId`、`deviceName`、`platform`、`appVersion`，登录成功后按 `(学号, deviceId)` 登记一台设备，供账号中心展示。设备记录不是认证因子，也不承担会话吊销职责；登记失败只记录告警，不影响登录结果。`deviceId` 需为 8 到 128 个安全字符（字母、数字与 `.` `_` `:` `-`），展示字段落库前按长度截断。字段级约束见 `docs/API.md` 第 4.1 节。

### 4.1 账号中心登录与补认证

1. 前端调用 `GET /api/auth/login-url` 取得授权地址后跳转，用户在账号中心用微信、QQ 或密码登录。
2. 账号中心回调 `GET /api/auth/callback`，服务端校验一次性 state，用授权码换取账号名，再 302 回前端首页并携带一次性换取码。
3. 前端调用 `POST /api/auth/oauth-exchange` 取回登录态。已绑定学号的账号得到正式会话；未绑定的账号得到 `pending` 会话。
4. `pending` 会话可读取档案与提交补认证，调用其他接口返回 403 与 `verification_required`。
5. 补认证通道有两条：`POST /api/verify/school/ticket` 提交学校票据，`POST /api/verify/email/send` 与 `/confirm` 使用教育邮箱验证码。
6. 补认证成功后服务端建立学号绑定，回写账号中心的 `Tag` 与 `Properties`，并返回升级后的会话令牌，前端需替换本地令牌。

回调地址由 `PUBLIC_BASE_URL` 拼接为 `{PUBLIC_BASE_URL}/api/auth/callback`，该值必须与账号中心应用登记的重定向地址一致，否则回调会被账号中心拒绝。

### 4.2 前端

`web/index.html` 为单文件页面，使用 Vue 3 全局构建版与 Tailwind CSS Play CDN，无 Node 构建流程，经 `go:embed` 随二进制分发，访问根路径即可打开。页面覆盖四种状态：未登录、待补认证、用户中心、管理面板。管理面板仅对管理员学号渲染。

页面在浏览器侧从两个 CDN 地址加载脚本。纯内网部署需先镜像脚本并改写地址后重新编译，否则样式与交互失效，但不影响进程启动与 `/healthz`。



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
3. `GET /` 返回 HTML 页面，页面标题为「南理工校园账号中心」。
4. 首次直登返回 `isNewUser=true`，同一票据第二次提交返回 409。
5. `service` 域名不在白名单时返回 400，票据无效时返回 401。
6. 未携带令牌访问 `/api/user/profile` 返回 401，学生访问 `/api/admin/*` 返回 403。
7. 弱密码返回 400，合法密码返回 200 并写入 Casdoor。
8. 验证码只允许发送到本人教育邮箱，重复使用同一验证码返回 400。
9. 修改 `email.allowed_suffix` 后立即生效，无需重启。
10. 未绑定学号的账号中心账号登录后，档案接口返回 `pending=true`，调用设密接口返回 403 与 `verification_required`。
11. 票据补认证或邮箱补认证成功后返回新令牌，用新令牌访问档案时 `pending=false`。
12. 同一账号中心账号绑定第二个学号返回 409。
13. 进程收到 `Ctrl+C` 或 `SIGTERM` 后完成在途请求并关闭数据库连接。

## 7. 安全约定

1. 票据按 `SHA256(ticket|service)` 存库，主键唯一，重放由数据库约束拦截。
2. `student_profiles.casdoor_user` 建有部分唯一索引，一个账号中心账号只能绑定一个学号。
3. 验证码只保存 `SHA256(code|学号|用途)`，不落明文。
4. 日志不输出密码、授权码、客户端密钥与验证码；`smtp.password` 在接口层脱敏。
5. 请求体限制 1MB，未知字段直接拒绝，所有配置值经白名单校验后写库。
6. 登录与设置密码按 IP 与学号限流，验证码按小时限额。
7. Mock 发信只写日志，接口不回显验证码，避免开关被误开时形成任意学号的验证码泄露。
8. SMTP 只支持 465 隐式 TLS 与 STARTTLS 升级，不提供明文发信。
9. OAuth 授权状态与一次性换取码有效期分别为 600 秒与 60 秒，均一次性消费；令牌不进入跳转地址。
10. 设备登记仅用于账号中心展示与问题排查，不是认证因子，不承担会话吊销职责；设备标识只接受 8 到 128 位安全字符，名称、平台与版本落库前按长度截断。
