# 系统建设现状、接入可行性与服务端部署说明

编写日期：2026-12-16
范围：学籍认证服务（本仓库 `student-verifier`）、梨课程客户端（`F:/Github/schedule`）、梨课程用户中心（Casdoor）配置前提、服务端部署方法。
本次只做本机测试，不部署服务端，不改动线上任何配置。

术语沿用 `PROMPT.md`：学校系统指 `https://ids.njust.edu.cn`，梨课程用户中心指 `https://auth2.njust.store`，学籍认证服务指本仓库（线上地址 `https://verify.njust.store`），第三方校园应用指食堂点评等业务应用。

## 1. 结论

### 1.1 建设现状

1. 服务端代码、测试、内嵌前端、部署配置三件套（systemd 单元、Caddyfile 示例、部署说明）均已就位，版本 0.5.0（提交 `2e9c939`）。
2. 客户端（Flutter Web 与桌面、移动端）已完成账号中心模块、登录页入口、设置页账号卡片、Web 端授权回调捕获与破冰拦截，账号中心相关文件已入库。
3. 服务端本机验收：`gofmt -l` 无输出，`go vet ./...` 无输出，`go test ./...` 顶层用例 108 条全部通过，仓库自带联调脚本 77 项通过、0 项失败、2 项按只读约束跳过。
4. 客户端复核：账号中心相关的 16 个文件静态分析无告警，Web 端 Release 构建成功（2026-12-12 验证）。
5. 本地全链路联动：用本地模拟上游代替学校系统与用户中心，真实进程走完建号、设密、浏览器授权、待补认证、票据绑定与账号归并，25 项全部通过（见 6.7 节）。

### 1.2 能否完成接入

代码层面已经具备接入条件。截至 2026-12-17，第一、第二处均已修复，只剩第三处 Casdoor 后台配置待完成。

| 编号 | 问题 | 实测现象 | 影响 |
| --- | --- | --- | --- |
| 1 | 跨域只允许单一来源 | 修复前 `OPTIONS /api/user/profile` 带 `Origin: https://course.njust.store` 时响应没有任何 `Access-Control-Allow-*` 头 | Flutter Web 从 `course.njust.store` 直连 `verify.njust.store` 会被浏览器拦截。2026-12-17 已修复：新增引导配置 `ALLOWED_ORIGINS`，`corsMiddleware` 按来源列表匹配 |
| 2 | 建号票据的 `service` 填成了 verify 自己的地址 | `POST /api/auth/campus-login` 传 `service=https://verify.njust.store/api/auth/campus-login` 返回 400「service 域名 verify.njust.store 不在白名单内」；且学校系统只为校内已登记的业务地址发票，该地址连票都换不出 | 客户端登录后的静默建号必定失败。2026-12-17 已把客户端常量改为 `https://ehall2.njust.edu.cn/login` |
| 3 | Casdoor `app_course` 配置未登记 | 属于后台配置，本次未操作 | 客户端 PKCE 取官方令牌、账号中心登录的授权码往返无法完成 |

处理过程见第 5.2 节，部署前待办见第 8 节。这三项处理完后，Web 端与移动端可按第 6 节的方法逐条复测。

### 1.3 部署方式

单台 Linux 主机，systemd 托管 Go 静态二进制，Caddy 终止 TLS 并反向代理到本机 8080 端口，SQLite 单文件保存数据，前端页面经 `go:embed` 内嵌在二进制里。完整步骤见第 7 节，配套文件在 `deploy/` 目录。

## 2. 系统组成与边界

| 组件 | 地址 | 职责 | 代码位置 |
| --- | --- | --- | --- |
| 学校系统 | `https://ids.njust.edu.cn/authserver` | 统一身份认证，签发与核销一次性票据 | 第三方，不在本仓库 |
| 学籍认证服务 | `https://verify.njust.store` | 核销学校票据，经 Casdoor 管理 API 建号与回写学籍属性，提供补认证、站内设密、昵称、登录记录、设备登记 | 本仓库 |
| 梨课程用户中心 | `https://auth2.njust.store` | Casdoor，全生态唯一账号与单点登录中心 | 独立部署，本服务只经 OpenAPI 读写 |
| 梨课程客户端 | `https://course.njust.store`（Web）与原生应用 | 登录学校系统换取票据，调本服务建号，另走 PKCE 取官方令牌 | `F:/Github/schedule` |
| 第三方校园应用 | 各自域名 | 只接用户中心，按标准 OIDC 解析 JWT 中的 `tag` 与 `properties.student_id` | 各自仓库 |

四条边界：

1. 第三方应用只认用户中心，不调用学籍认证服务的任何运行时接口。
2. 学籍认证服务不签发官方令牌，`campus-login` 只返回本服务会话令牌。
3. 官方 `access_token` 与 `refresh_token` 由客户端用 Authorization Code + PKCE 自行取得与刷新。
4. 学籍属性只从用户中心签发的 JWT 载荷读取，`/api/userinfo` 不含 `tag` 与 `properties`。

## 3. 服务端建设现状

### 3.1 技术栈

Go 1.26.0（本机为 windows/386）、Gin、modernc.org/sqlite（纯 Go 驱动，无 CGO）、casdoor-go-sdk、go-cache、godotenv、golang-jwt/jwt/v5（HS256）。

### 3.2 接口清单

共 21 条路由。统一响应体为 `{"ok":true,"data":...}` 或 `{"ok":false,"error":{"code":"...","message":"..."}}`，鉴权头为 `Authorization: Bearer <token>`。

| 方法 | 路径 | 鉴权 | 状态 |
| --- | --- | --- | --- |
| GET | `/healthz` | 无 | 已实现，含数据库连通性 |
| GET | `/` | 无 | 已实现，返回内嵌前端页面 |
| POST | `/api/auth/campus-login` | 无 | 已实现，核销票据、建号或归并账号、回写属性、签发本地会话 |
| GET | `/api/auth/login-url` | 无 | 已实现，返回账号中心授权地址 |
| GET | `/api/auth/callback` | 无 | 已实现，校验 state、换取账号名、302 带一次性换取码 |
| POST | `/api/auth/oauth-exchange` | 无 | 已实现，用换取码换本地会话 |
| GET | `/api/user/profile` | 任意会话 | 已实现，档案、账号资料、绑定状态 |
| POST | `/api/user/nickname` | 任意会话 | 已实现，改昵称并写回用户中心 |
| GET | `/api/user/login-history` | 任意会话 | 已实现，最近登录与认证记录 |
| POST | `/api/user/set-password` | 学生 | 已实现，免旧密码设密 |
| GET | `/api/user/devices` | 学生 | 已实现 |
| POST | `/api/user/devices` | 学生 | 已实现 |
| DELETE | `/api/user/devices/:id` | 学生 | 已实现 |
| POST | `/api/verify/school/ticket` | 任意会话 | 已实现，票据补认证 |
| POST | `/api/verify/email/send` | 任意会话 | 已实现，向本人教育邮箱发码 |
| POST | `/api/verify/email/confirm` | 任意会话 | 已实现，校验验证码并绑定学号 |
| GET | `/api/admin/settings` | 管理员 | 已实现 |
| PUT | `/api/admin/settings` | 管理员 | 已实现，批量热更新 |
| GET | `/api/admin/settings/catalog` | 管理员 | 已实现 |
| POST | `/api/admin/settings/smtp-test` | 管理员 | 已实现 |
| GET | `/api/admin/overview` | 管理员 | 已实现 |

鉴权列中，任意会话包含未绑定学号的待补认证会话（`pending`）；学生指已完成学号绑定；管理员指学号在 `ADMIN_STUDENT_IDS` 中的会话。项目明确不提供 `sso/ticket`、`sso/exchange` 一类第二套认证接口，实测 `POST /api/auth/sso/ticket` 返回 404。

### 3.3 配置分层

第一层为引导配置，启动时读取一次，来源为工作目录 `.env` 或 `env/.env`，字段如下：

`APP_ENV`、`PORT`、`LISTEN_HOST`、`PUBLIC_BASE_URL`、`ALLOWED_ORIGINS`、`SQLITE_PATH`、`LOG_LEVEL`、`SESSION_SECRET`、`ADMIN_STUDENT_IDS`、`CASDOOR_ENDPOINT`、`CASDOOR_CLIENT_ID`、`CASDOOR_CLIENT_SECRET`、`CASDOOR_ORGANIZATION_NAME`、`CASDOOR_APPLICATION_NAME`、`CASDOOR_CERTIFICATE`；以及作为运行期配置初始值的 `SCHOOL_AUTH_BASE_URL`、`ALLOWED_SCHOOL_HOSTS`、`ALLOWED_EMAIL_SUFFIX`、`SMTP_HOST`、`SMTP_PORT`、`SMTP_USER`、`SMTP_PASS`、`SMTP_FROM`。

`ALLOWED_ORIGINS` 为逗号分隔的浏览器来源列表，只写 `scheme://host[:port]`，不接受路径与通配符；不配置时只放行 `PUBLIC_BASE_URL` 自身，`PUBLIC_BASE_URL` 总会被自动补入。

第二层为 SQLite 的 `system_settings` 表，共 14 个键，只在缺少时用引导配置写入一次，此后通过 `/api/admin/settings` 热更新，改 `.env` 不再生效：

| 键 | 本次实测值（临时库） |
| --- | --- |
| `cas.base_url` | `https://ids.njust.edu.cn/authserver` |
| `cas.allowed_hosts` | `bkjw.njust.edu.cn,ehall2.njust.edu.cn` |
| `email.allowed_suffix` | `@njust.edu.cn` |
| `auth.email_code_ttl_minutes` | 10 |
| `auth.email_code_max_attempts` | 5 |
| `auth.email_code_cooldown_seconds` | 60 |
| `auth.session_ttl_hours` | 12 |
| `security.ticket_retention_hours` | 72 |
| `smtp.host` | `smtp.exmail.qq.com` |
| `smtp.port` | 465 |
| `smtp.username` | `noreply@njust.store` |
| `smtp.password` | 接口层脱敏 |
| `smtp.from` | `南理工校园账号中心 <noreply@njust.store>` |
| `smtp.mock_enabled` | false |

### 3.4 安全机制

1. 票据按 `SHA256(ticket|service)` 存 `campus_tickets` 主键，唯一约束拦截重放。
2. `student_profiles.casdoor_user` 建有部分唯一索引，一个用户中心账号只能绑定一个学号。
3. 验证码只保存 `SHA256(code|学号|用途)`，不落明文，不回显。
4. 请求体上限 1MB，未知字段直接拒绝，`service` 必须过域名白名单。
5. 登录、设密按 IP 与学号限流。
6. 日志不输出密码、授权码、客户端密钥与验证码；实测服务端日志未命中测试密钥明文。
7. 授权状态与一次性换取码均为一次性消费。

## 4. 客户端建设现状

### 4.1 账号中心相关模块

| 文件（`lib/` 下） | 作用 |
| --- | --- |
| `models/user_center_claims.dart` | 解析用户中心 JWT 载荷，读 `tag` 与 `properties.student_id` |
| `services/account_center_endpoints.dart` | 端点与回调地址常量：用户中心、账号页、`verify.njust.store`、两个回调地址 |
| `services/user_center_oauth.dart` | Authorization Code + PKCE（S256），纯 Public Client |
| `services/verify_account_service.dart` | `verify.njust.store` 直连客户端：建号、档案、设密 |
| `services/pkce_state_storage.dart` 及 `_io`、`_web` | Web 用 `sessionStorage`，原生用进程内存储 |
| `services/oauth_callback_params.dart` | 回调参数解析与地址栏清理，纯函数 |
| `services/oauth_callback_capture.dart` 及 `_io`、`_web` | Web 读取地址栏并 `history.replaceState` 清理 |
| `services/oauth_navigation.dart` 及 `_io`、`_web` | Web 同标签页跳转，原生交系统浏览器 |
| `services/account_center_controller.dart` | 状态中枢：会话、令牌、档案、四态判断、设密 |
| `widgets/set_password_dialog.dart` | 站内设密弹窗，无旧密码字段 |
| `widgets/account_center_card.dart` | 设置页账号安全卡片 |
| `widgets/ecosystem_guard.dart` | `ensureEcosystemReady(BuildContext)` 统一拦截 |
| `widgets/student_verification_guide.dart` | 未绑定学籍时的引导弹窗 |

### 4.2 已接线位置

1. `AppDependencies` 装配 `AccountCenterController`，启动时恢复本地状态，并处理 Web 端授权回调。
2. `SessionActions` 在密码登录与扫码登录成功后后台触发建号，失败不阻断登录。
3. 设置页在「通用设置」与「网络」之间新增「账号」分组，挂账号卡片。
4. 登录页底部新增次要入口「使用梨课程账号中心登录（微信 / QQ / 独立密码）」。
5. `MyApp` 监听账号中心，回调账号未绑定学籍时弹一次补认证引导。

### 4.3 平台差异

1. Web 端为完整闭环：授权、回调捕获、换票、清理地址栏均已实现，并以 Release 构建验证可编译。
2. 原生端回调捕获实现直接返回 `null`，`likecheng://oauth/account` 尚未在原生层分发：应用已注册 `likecheng` scheme（现有回调为 `likecheng://oauth/github` 与 `likecheng://oauth/baidu`），Android 的 `MainActivity.routeOAuthUri` 与 iOS 的 `AppDelegate` 目前只路由 `/baidu` 与 `/github` 两路。移动端点「账号中心登录」会打开浏览器，但回调回到应用后无人接手。
3. 移动端登录后的静默建号不依赖回调，走 `campus-login`，与平台无关。

## 5. 接入可行性

### 5.1 逐条判定

| 链路 | 判定 | 依据 |
| --- | --- | --- |
| 客户端直登建号 `POST /api/auth/campus-login` | 修跨域后可用 | 白名单内 `service` 加假票据可正常走到学校系统并返回 401；客户端 `service` 常量已于 2026-12-17 改为 `https://ehall2.njust.edu.cn/login`，剩余障碍是 Web 端 CORS |
| 客户端 PKCE 取官方令牌 | 需配置 | 客户端实现与 37 项相关单测通过；需 Casdoor 登记回调地址并开启 PKCE |
| 浏览器访问 `verify.njust.store` 内嵌页 | 可用 | 同源，不受 CORS 限制；联调脚本覆盖登录地址、回调失败跳转、换取码等用例全部通过 |
| 站内设密、昵称、设备、登录记录 | 可用 | 本地校验与鉴权边界实测通过；写用户中心的用例按只读约束跳过，需上线后验证 |
| 第三方应用接入 | 需配置 | 与应用中心无关，只按 `THIRD_PARTY_INTEGRATION.md` 在 Casdoor 注册应用 |

### 5.2 阻塞项与处理办法

**阻塞项 1：跨域只允许单一来源（2026-12-17 已修复）。**

修复前 `internal/httpapi/router.go` 把 `PublicBaseURL` 单个字符串传给 `corsMiddleware`，只放行与该值完全相等的一个 `Origin`。线上 `PUBLIC_BASE_URL` 为 `https://verify.njust.store`，浏览器从 `https://course.njust.store` 发起的请求拿不到 `Access-Control-Allow-Origin`；内嵌页与接口同源，网页端自测时不会暴露。

修复内容：引导配置新增 `ALLOWED_ORIGINS`（逗号分隔，未配置时等于 `PUBLIC_BASE_URL`，且总会自动补入 `PUBLIC_BASE_URL`），校验只接受 `scheme://host[:port]`，拒绝通配符与带路径的写法；`corsMiddleware` 按列表匹配来源，命中时回显 `Access-Control-Allow-Origin`、`Access-Control-Allow-Credentials`、`Access-Control-Allow-Headers`、`Access-Control-Allow-Methods` 与 `Access-Control-Max-Age`，所有响应带 `Vary: Origin`，预检仍返回 204。线上部署时在环境文件写 `ALLOWED_ORIGINS=https://course.njust.store` 即可。

**阻塞项 2：`service` 填错（2026-12-17 已在客户端修正）。**

`service` 是向学校系统申请票据时填写的目标应用地址，学校只为校内已登记的业务地址签发与核销票据，例如网上办事大厅与教务。客户端常量 `AccountCenterController.campusService` 原先填的是学籍认证服务自己的地址 `https://verify.njust.store/api/auth/campus-login`。这个值有两重问题：学校系统不会为该地址发票，票根本换不出来；它也不在本服务 `cas.allowed_hosts`（`bkjw.njust.edu.cn,ehall2.njust.edu.cn`）里，即便有票也会先被服务端返回 400。

处理办法：把常量改成客户端 `fetchCasUsername` 一直在用的 `https://ehall2.njust.edu.cn/login`，该地址已确认能向学校正常换票与核销，主机也在 `cas.allowed_hosts` 中。票据仍按原流程 POST 给 `/api/auth/campus-login` 核销，服务端不需要改配置，也不应把 `verify.njust.store` 加进白名单，学校那边不认那个地址。

**阻塞项 3：Casdoor 后台配置。**

「梨课程」应用（2026-12-18 新建，Casdoor Client ID 为 `c42fd7e2a1dca9af833a`，客户端常量 `defaultClientId` 已同步）需要完成：登记 Redirect URLs `https://course.njust.store/` 与 `likecheng://oauth/account`；授权类型只勾 Authorization Code 与 Refresh Token，关闭 Password、Implicit、Client Credentials；PKCE 无需后台开关，Casdoor 按授权请求里的 `code_challenge(S256)` 与换票时的 `code_verifier` 自动支持；令牌格式保持 `JWT`（会带上全部用户字段，含 `tag` 与 `properties`），若改用 `JWT-Custom` 须在 Token fields 显式加入 Tag 与 Properties。账号中心应用还需要用户读写权限，供本服务建号与回写。

### 5.3 非阻塞差异

1. `GET /api/user/profile` 在待补认证（`pending`）状态下返回的 `bindings` 只含 `schoolBound` 与 `emailBound`，不含 `wechatBound` 与 `qqBound`；学生状态响应含全部四个键。客户端把缺失键按未绑定处理，不影响功能，建议补齐以保持一致。
2. 账号中心检索用户资料失败时接口降级为默认值并返回 200，日志记录 WARN「读取账号中心资料失败，已降级展示」，属于设计内行为。
3. 服务端进程监听地址为 `:8080`，即全部网卡。`deploy/README.md` 字段表写「仅绑定本机回环地址」与实际不符，需要用防火墙或安全组限制外部访问 8080。

## 6. 本次测试记录

### 6.1 测试方法

1. 未修改 `env/.env`。服务端引导配置全部用环境变量覆盖，`godotenv` 不覆盖已存在的进程环境变量。
2. 服务端使用独立端口 18977 与独立数据库 `.verify/status-check.db`，不触碰 `data/student_verifier.db`。
3. `SESSION_SECRET` 使用测试用固定值，仅用于本次手工构造令牌。
4. 涉及学校系统与账号中心的调用只发只读请求，未写入任何账户数据。
5. 测试结束后已删除临时数据库、临时令牌文件与临时目录，工作区 `git status` 干净。

### 6.2 静态检查与单元测试（服务端）

| 命令 | 结果 |
| --- | --- |
| `go version` | go1.26.0 windows/386 |
| `gofmt -l .`（排除临时目录） | 无输出 |
| `go vet ./...` | 无输出 |
| `go test ./... -count=1` | 7 个含测试的包全部 ok；6 个包无测试文件 |
| `go test ./... -count=1 -v` | 顶层 `--- PASS` 108 条，`--- FAIL` 0 条，`--- SKIP` 0 条 |
| `go build -o bin/student-verifier.exe .` | 成功 |

### 6.3 联调脚本

`PORT=18199 bash scripts/integration_test.sh`：通过 77，失败 0，跳过 2，被测版本 0.5.0。脚本自建独立进程与临时库，退出时已自行清理。

两项跳过均为写账号中心数据的用例（写入账号中心密码、昵称写回账号中心），属于脚本的只读约束。

### 6.4 手工接口实测

服务以 `APP_ENV=development PORT=18977 PUBLIC_BASE_URL=http://localhost:18977` 启动，日志显示「配置已加载」「数据库迁移完成」「HTTP 服务已启动」。

| 编号 | 请求 | 预期 | 实际 |
| --- | --- | --- | --- |
| 1 | `GET /healthz` | 200 | 200，`{"ok":true,"data":{"status":"ok",...,"version":"0.5.0"}}` |
| 2 | `GET /` | 200 且返回页面 | 200，63423 字节 |
| 3 | `OPTIONS /api/user/profile`，`Origin: https://course.njust.store` | 应带 `Access-Control-Allow-Origin` | 204，无任何 `Access-Control-Allow-*` 头 |
| 4 | 同上，`Origin: http://localhost:18977` | 应带 | 204，带 `Access-Control-Allow-Origin: http://localhost:18977` |
| 5 | `POST /api/auth/campus-login`，`service=https://verify.njust.store/api/auth/campus-login` | 白名单通过 | 400，`service 域名 verify.njust.store 不在白名单内` |
| 6 | 同上，`service=https://bkjw.njust.edu.cn/index`，假票据 | 走到学校系统并拒绝 | 401，`学校票据无效或已使用，请重新进入` |
| 7 | 同上，附加未知字段 `newPassword` | 拒绝 | 400，`请求体格式错误` |
| 8 | `GET /api/user/profile` 无令牌 | 401 | 401，`缺少登录凭证` |
| 9 | `GET /api/user/profile`，学生令牌，库中无档案 | 404 | 404，`学生档案不存在` |
| 10 | `GET /api/user/profile`，待补认证令牌 | 200 且 `pending=true` | 200，`bindings` 仅含 `schoolBound`、`emailBound` |
| 11 | 同上，学生令牌，库中有档案 | 200 | 200，`bindings` 含四个键，`student.emailVerified=true` |
| 12 | `POST /api/user/set-password`，待补认证令牌 | 403 | 403，`请先完成学号认证` |
| 13 | 同上，学生令牌，密码 `abc` | 400 | 400，`密码长度需为 8 到 72 个字符` |
| 14 | `GET /api/admin/overview`，学生令牌 | 403 | 403，`需要管理员权限` |
| 15 | `POST /api/auth/sso/ticket` | 404 | 404，`接口不存在` |

补充说明：

1. 第 6 项耗时 678 毫秒，说明请求到达了学校系统并返回了票据无效，本机到学校系统的网络链路正常。
2. 第 10、11 项日志中出现「读取账号中心账号失败: 账号不存在」，说明本机到 `auth2.njust.store` 的管理 API 可连通，测试用账号在用户中心并不存在，符合预期。

### 6.5 客户端复核

| 检查 | 结果 |
| --- | --- |
| `flutter analyze` 账号中心相关 16 个文件 | No issues found |
| `flutter build web --release`（2026-12-12） | 成功 |
| `flutter test`（2026-12-12 全量） | 1739 通过，1 失败 |

全量测试中的 1 项失败为 `test/services/session_failure_diagnostics_test.dart` 的「等不到响应时按超时失败」，属于本机环境相关的既有失败，与账号中心改动无关。

2026-12-16 复核时，客户端仓库另有 27 项未提交改动（关于页、导航壳、可信资源页等，不属于账号中心模块）。全量 `flutter analyze lib test` 因此报告 20 条问题，集中在未提交的 `test/widgets/adaptive_nav_shell_test.dart` 与 `test/widgets/schedule_view_switch_test.dart`（大量 `Undefined name` 与语法错误），另有一条 `lib/models/agenda_entry.dart:406` 的 `curly_braces_in_flow_control_structures` 提示。账号中心相关的 16 个文件单独分析无告警。上述 20 条未处理。

### 6.6 本次未覆盖的验证

1. 真实票据的核销、建号与属性回写。需要有效的学校登录态，本次未做。
2. 用户中心真实账号的写入：新增学生、回写 `Tag` 与 `Properties`、设置密码、修改昵称。
3. 客户端 PKCE 到 `auth2.njust.store` 的完整授权码往返与官方令牌验签。
4. 教育邮箱验证码的真实投递。`smtp.mock_enabled=false` 且 SMTP 授权码已配置，但本次未发信。
5. 服务端在 Linux 主机上的 systemd 启动、Caddy 反代与证书签发。

### 6.7 本地全链路联动（模拟上游，2026-12-16 追加）

为在不接触真实学校系统与真实用户中心的前提下把服务端链路走完整，在 `.verify/e2e-chain/`（已被 `.gitignore` 忽略）放置了两个脚本：

1. `mock.py`：监听 127.0.0.1:18950，同时扮演两个上游。学校系统侧提供 `/authserver/login`（302 带票据）与 `/authserver/p3/serviceValidate`（JSON 成功响应）；用户中心侧提供 `/api/get-user`、`/api/add-user`、`/api/update-user`、`/api/set-password`、`/api/login/oauth/access_token`、`/login/oauth/authorize`，用本地 openssl 生成的 RSA 密钥对签发 RS256 令牌。
2. `e2e.py`：启动真实 `bin/student-verifier.exe`（端口 18977，独立数据库，环境变量把 `CASDOOR_ENDPOINT` 与 `SCHOOL_AUTH_BASE_URL` 指向模拟上游），按客户端与浏览器的调用顺序发请求并逐项断言。

运行方式：`python .verify/e2e-chain/e2e.py`。结果：通过 25，失败 0。覆盖内容如下：

| 环节 | 验证点 |
| --- | --- |
| 直登建号 | 领票、核销、`isNewUser=true`、学号正确、响应不含官方令牌、账号中心地址正确 |
| 用户中心侧 | 账号已建立，`tag=verified_student`、`student_id` 与 `verified_by=school_auth` 正确，邮箱为学号加后缀，初始密码为 48 位十六进制 |
| 本地档案 | 会话可读档案，`pending=false`，学校已绑定，邮箱未验证，未设独立密码；可选设备字段已登记 |
| 站内设密 | 免旧密码设密返回成功，新密码与 `has_custom_password=true` 写入用户中心，档案随即反映 |
| 浏览器授权 | `login-url` 带 state；授权回调带一次性换取码回跳；`oauth-exchange` 为已绑定账号签发正式会话 |
| 待补认证 | 未绑定账号得到 `pending=true` 会话；档案 `pending=true`；设密返回 403 `verification_required` |
| 票据补认证与账号归并 | 待补会话提交票据后绑定学号并换发新会话；复用既有 `wechat_abc` 账号，未按学号另建账号；用户中心侧属性已回写 |
| 反向用例 | 重放同一票据返回 401；一次性换取码第二次使用返回 400 |

写模拟上游时发现的三个对接细节，对真实部署同样适用：

1. casdoor-go-sdk 的 `SetPassword` 发送的是 `multipart/form-data`，其余用户写接口发送 JSON 且 `Content-Type` 为 `text/plain;charset=UTF-8`。
2. 令牌验签走 `jwt.ParseRSAPublicKeyFromPEM`，`CASDOOR_CERTIFICATE` 可填 `BEGIN PUBLIC KEY` 公钥 PEM，配置校验同样接受。
3. 建号后 `student.emailVerified` 为 false 属于正常状态，邮箱验证是独立路径。

该结果证明服务端代码与数据流是通的，不替代真实上游验证：学校系统与用户中心的真实响应、SMTP 真实投递均未被本脚本覆盖。跨域已修复，脚本中已加入两条预检用例（放行 `course.njust.store`、拒绝未登记来源），2026-12-17 重跑后共 27 项全过。

## 7. 服务端部署说明

详细步骤与排障清单见 `deploy/README.md`，本节给出与本项目当前状态相关的要点与顺序。

### 7.1 目标形态

单台 Linux 主机（x86_64 或 arm64），systemd 托管 Go 静态二进制，Caddy 终止 TLS 并反代到 `127.0.0.1:8080`，SQLite 单文件位于 `/var/lib/student-verifier/`。前端已内嵌，不需要单独的静态站点服务。

### 7.2 前提条件

1. 主机安装 systemd 与 Caddy，Caddy 版本支持 `log_skip` 指令。
2. 域名 `verify.njust.store` 已完成 ICP 备案并解析到该主机，80 与 443 端口可从公网访问。
3. 主机可出网访问 `ids.njust.edu.cn`、`auth2.njust.store` 与 SMTP 服务器 465 端口。
4. 运行账户对 SQLite 所在目录有写权限，同目录会产生 `-wal` 与 `-shm` 两个文件。
5. Casdoor 侧已完成第 5.2 节阻塞项 3 的配置，并拿到 `CASDOOR_CLIENT_ID`、`CASDOOR_CLIENT_SECRET`、组织名、应用名与证书。
6. `PUBLIC_BASE_URL` 与 Caddy 站点域名完全一致，含协议与不带结尾斜杠，例如 `https://verify.njust.store`。

### 7.3 构建

当前开发机 Go 为 windows/386，产物不可直接用于 Linux，必须交叉编译。在仓库根目录执行：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.version=0.5.0" \
  -o bin/student-verifier .
```

arm64 主机把 `GOARCH` 改为 `arm64`。纯 Go SQLite 驱动，`CGO_ENABLED=0` 可正常构建。

### 7.4 主机准备

```bash
useradd --system --user-group --home-dir /opt/student-verifier \
  --shell /usr/sbin/nologin student-verifier
install -d -o root -g root -m 0755 /opt/student-verifier /opt/student-verifier/deploy
install -d -o student-verifier -g student-verifier -m 0750 /var/lib/student-verifier
install -d -o root -g student-verifier -m 0750 /etc/student-verifier
install -d -o caddy -g caddy -m 0750 /var/log/caddy
install -o root -g root -m 0755 student-verifier /opt/student-verifier/student-verifier
install -o root -g root -m 0644 deploy/README.md /opt/student-verifier/deploy/README.md
install -o root -g student-verifier -m 0640 /dev/null /etc/student-verifier/env
```

### 7.5 环境文件

写入 `/etc/student-verifier/env`，权限 `0640`，属主 `root:student-verifier`。生产环境必填项如下（`CASDOOR_CERTIFICATE` 为整段 PEM，用双引号包裹并把换行写成 `\n`）：

```bash
APP_ENV=production
PORT=8080
LISTEN_HOST=127.0.0.1
PUBLIC_BASE_URL=https://verify.njust.store
ALLOWED_ORIGINS=https://course.njust.store
SQLITE_PATH=/var/lib/student-verifier/student_verifier.db
LOG_LEVEL=info
SESSION_SECRET=<openssl rand -hex 32 的输出>
ADMIN_STUDENT_IDS=<管理员学号，逗号分隔>
CASDOOR_ENDPOINT=https://auth2.njust.store
CASDOOR_CLIENT_ID=<账号中心应用 clientId>
CASDOOR_CLIENT_SECRET=<账号中心应用密钥>
CASDOOR_ORGANIZATION_NAME=<组织名>
CASDOOR_APPLICATION_NAME=<应用名>
CASDOOR_CERTIFICATE="<PEM>"
SCHOOL_AUTH_BASE_URL=https://ids.njust.edu.cn/authserver
ALLOWED_SCHOOL_HOSTS=<见下文说明>
ALLOWED_EMAIL_SUFFIX=@njust.edu.cn
SMTP_HOST=smtp.exmail.qq.com
SMTP_PORT=465
SMTP_USER=noreply@njust.store
SMTP_PASS=<邮箱授权码>
SMTP_FROM="南理工校园账号中心 <noreply@njust.store>"
```

`ALLOWED_SCHOOL_HOSTS` 是运行期配置 `cas.allowed_hosts` 的初始值，只在数据库为空时写入一次。保持 `bkjw.njust.edu.cn,ehall2.njust.edu.cn` 即可，不要加入 `verify.njust.store`，学校系统不为该地址发票。

### 7.6 systemd 与反向代理

```bash
install -o root -g root -m 0644 deploy/student-verifier.service /etc/systemd/system/student-verifier.service
systemctl daemon-reload
systemctl enable student-verifier
systemctl start student-verifier
journalctl -u student-verifier -n 50 --no-pager
```

Caddy 使用 `deploy/Caddyfile.example`，把站点地址替换为 `verify.njust.store` 后安装到 `/etc/caddy/Caddyfile`，执行 `caddy validate --config /etc/caddy/Caddyfile` 与 `systemctl reload caddy`。Caddy 自动申请与续期证书。

### 7.7 首次启动验证

```bash
curl -s http://127.0.0.1:8080/healthz
curl -I https://verify.njust.store/healthz
curl -s https://verify.njust.store/ | head -c 200
```

期望：`/healthz` 返回 `status=ok` 与版本号；首页返回 HTML。若 `/healthz` 在反向代理后返回 502，先在本机直接访问 8080 判断是进程问题还是代理问题。

### 7.8 部署后修改运行期配置

`system_settings` 已有数据后，修改 `/etc/student-verifier/env` 不再影响这些键。需要通过管理员会话调用接口：

```bash
curl -s -X PUT https://verify.njust.store/api/admin/settings \
  -H "Authorization: Bearer <管理员令牌>" \
  -H "Content-Type: application/json" \
  -d '{"cas.allowed_hosts":"bkjw.njust.edu.cn,ehall2.njust.edu.cn,verify.njust.store"}'
```

字段名与取值范围以 `GET /api/admin/settings/catalog` 的返回为准。管理员令牌来自管理员学号完成登录后的会话；首次部署阶段若还没有可用会话，可停服后直接修改 SQLite 中 `system_settings` 的值，再启动服务。

### 7.9 升级、日志、备份与排障

1. 升级：上传新二进制到临时路径，`systemctl stop student-verifier`，`install` 覆盖 `/opt/student-verifier/student-verifier`，`systemctl start student-verifier`，核对 `/healthz` 的版本号。
2. 日志：`journalctl -u student-verifier -f`；Caddy 访问日志在 `/var/log/caddy/student-verifier.log`，格式为 JSON。
3. 备份：运行期使用 WAL，停服复制 `student_verifier.db` 与同目录的 `-wal`、`-shm`，或用 `sqlite3 ... ".backup ..."` 在线备份。
4. 排障：按 `deploy/README.md` 5.4 节逐条检查，重点为环境文件权限、`SQLITE_PATH` 目录写权限、`PUBLIC_BASE_URL` 与站点域名一致性。

## 8. 上线前待办清单

按执行顺序排列，前两项不做则客户端联调无法通过。

1. 服务端多来源跨域：2026-12-17 已实现并补测试。部署时在环境文件补 `ALLOWED_ORIGINS=https://course.njust.store`。
2. 客户端 `service` 常量已于 2026-12-17 改为 `https://ehall2.njust.edu.cn/login`，服务端 `cas.allowed_hosts` 保持原值即可，不需要改动。
3. Casdoor 后台：「梨课程」应用（Client ID `c42fd7e2a1dca9af833a`）登记两个 Redirect URL，授权类型只留 Authorization Code 与 Refresh Token，令牌格式保持 `JWT` 并按解码结果确认含 `tag` 与 `properties.student_id`；关闭 password grant 与 impersonation；给账号中心应用用户读写权限。
4. 服务端部署：按第 7 节交叉编译、准备环境文件、安装 systemd 单元与 Caddy 配置、启动并验证 `/healthz` 与首页。
5. 端到端验证：真实学校账号登录后建号；确认用户中心出现对应账号且 `Tag` 为 `verified_student`、`properties.student_id` 正确；在梨课程客户端站点内设置独立密码；用该密码在用户中心登录一次。
6. 补齐项（不阻塞上线）：`pending` 档案响应补 `wechatBound` 与 `qqBound`；原生端回调承接与 scheme 注册。

## 9. 文档不一致项

以下为本次核对发现的文档与实现不一致之处，未修改，供确认后统一订正。

| 位置 | 文档写法 | 实际 |
| --- | --- | --- |
| `README.md` 接口表 `campus-login` 行 | 签发登录态与用户中心官方令牌 | 只返回本地 `token`，不含官方令牌，同文档第 4 节已说明 |
| `README.md` 验收清单第 3 条 | 页面标题为「南理工校园账号中心」 | `web/index.html` 的 `<title>` 为「梨课程用户中心」 |
| `docs/ROADMAP.md` 第 3 节 | 账号归并「待补齐」 | 已实现并有测试覆盖（提交 `146891b`、`c401d2f`） |
| `docs/ROADMAP.md` 第 4 节 | `POST /api/auth/callback` | 路由为 `GET /api/auth/callback` |
| `deploy/README.md` 环境字段表 `PORT` | 仅绑定本机回环地址 | 进程监听 `:8080`，为全部网卡，需防火墙限制 |
| `docs/DEPLOYMENT_CHECKLIST.md` 第 3 节 | 构建参数 `CLOUD_ACCOUNT_BASE_URL` | 客户端为常量 `VerifyAccountService.defaultBaseUrl`，不是构建参数 |

## 10. 附录：本次实测命令

```bash
# 服务端静态检查与测试
gofmt -l . | grep -v '^.probe3/' | grep -v '^.uitest-work/' | grep -v '^tool/'
go vet ./...
go test ./... -count=1
go build -o bin/student-verifier.exe .

# 联调脚本（独立端口、独立临时库，退出自动清理）
PORT=18199 bash scripts/integration_test.sh

# 手工启动（隔离数据库，不改 env/.env）
APP_ENV=development PORT=18977 PUBLIC_BASE_URL=http://localhost:18977 \
SQLITE_PATH=G:/workbuddy/spaces/2026_12_10_20-53-51/.verify/status-check.db \
SESSION_SECRET=<64 位十六进制> LOG_LEVEL=info ./bin/student-verifier.exe

# 关键复现
curl -i -X OPTIONS http://127.0.0.1:18977/api/user/profile \
  -H "Origin: https://course.njust.store" \
  -H "Access-Control-Request-Method: GET" \
  -H "Access-Control-Request-Headers: authorization"

curl -s -X POST http://127.0.0.1:18977/api/auth/campus-login \
  -H "Content-Type: application/json" \
  -d '{"ticket":"ST-STATUSCHECK-1","service":"https://verify.njust.store/api/auth/campus-login"}'

curl -s -X POST http://127.0.0.1:18977/api/auth/campus-login \
  -H "Content-Type: application/json" \
  -d '{"ticket":"ST-STATUSCHECK-2","service":"https://bkjw.njust.edu.cn/index"}'
```

### 7.10 部署记录（2026-12-18）

1. 主机：`110.40.210.215`（与 `auth2.njust.store` 同机，Debian 12 x86_64，AcePanel + nginx）；DNS A 记录 `verify.njust.store -> 110.40.210.215`。
2. 产物：`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=0.5.0"`，安装到 `/opt/student-verifier/student-verifier`。
3. 运行：systemd 单元 `student-verifier.service`，已 `enable` 并常驻；环境文件 `/etc/student-verifier/env`（`APP_ENV=production`、`PUBLIC_BASE_URL=https://verify.njust.store`、`ALLOWED_ORIGINS=https://course.njust.store`、`PORT=5505`、`SQLITE_PATH=/var/lib/student-verifier/student_verifier.db`、`SESSION_SECRET` 新生成，其余 Casdoor 与 SMTP 字段沿用本机 `env/.env`）。端口取 5505 是为与 AcePanel 站点已配置的反向代理目标一致。
4. 反向代理：AcePanel 站点 `verify_njust_store`，Let's Encrypt 证书，`/` 反代到 `http://127.0.0.1:5505`（`proxy_buffering off`）。
5. 验证：`https://verify.njust.store/healthz` 返回 200 与版本 0.5.0；首页 200（63423 字节）；带 `Origin: https://course.njust.store` 的预检返回 204 且带 `Access-Control-Allow-Origin` 与 `Vary: Origin`，未登记来源不带允许头。
6. 待补：环境文件里 `ADMIN_STUDENT_IDS` 为空（本机 `env/.env` 未填），需要管理员账号时补上学号并重启；Casdoor 后台 `app_course` 仍需按 5.2 节配置。
7. 2026-12-18 补丁：进程改为默认只监听 `127.0.0.1`（引导配置 `LISTEN_HOST`，默认 `127.0.0.1`），环境文件显式写入 `LISTEN_HOST=127.0.0.1` 后重启，`ss` 显示只监听 `127.0.0.1:5505`，公网仍经 nginx 正常访问。
