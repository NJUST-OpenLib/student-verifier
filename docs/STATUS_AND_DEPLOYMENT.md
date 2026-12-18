# 学籍认证服务现状与部署说明

更新日期：2026-12-18
适用版本：0.6.2
覆盖范围：学籍认证服务（`student-verifier`，线上 `https://verify.njust.store`）、梨课程客户端账号中心（`F:/Github/schedule`）、梨课程用户中心（Casdoor，`https://auth2.njust.store`）的配置项、线上部署事实与待办事项。

术语沿用 `PROMPT.md`：学校系统指 `https://ids.njust.edu.cn`，梨课程用户中心指 `https://auth2.njust.store`，学籍认证服务指本仓库，第三方校园应用指食堂点评等业务应用。

## 1. 结论

1. 服务端 0.6.2 已部署在 `110.40.210.215`，进程只监听 `127.0.0.1:5505`，由该机 AcePanel 站点 `verify_njust_store` 的 nginx 反向代理对外提供 HTTPS，证书为 Let's Encrypt。
2. 数据迁移到 v4：引入 `uid` 账号主键、身份映射、身份审计三张表，`student_profiles` 增量扩展五列；存量档案的 `uid` 已回填。
3. 账号模型已收敛为“学号唯一、账号可合并”：登录查询不再把账号名当学号；未绑定账号只能拿到 `bind_only` 会话；学号被其他账号占用时按规则拦截或合并；已登录用户用新学号票据核验按升学处理。
4. 校园直登 `POST /api/auth/campus-login` 支持两种当前账号凭证：本地待补认证 `Authorization` 与用户中心官方访问令牌 `X-UserCenter-Token`，前者优先。
5. 客户端已完成适配并提交（`c5a39aad`、`d72d8c9a`、`980bf817`），包括原生回调路径 `likecheng://oauth/account`、两种令牌请求头、待补认证不提前返回、引导弹窗关闭条件。仍需重新构建并发布 Web 包与 APK 后才能在线上生效。
6. 服务端测试当前为 `go test ./...` 顶层 133 条通过、0 条失败；本地模拟上游的全链路脚本 27 项通过。

## 2. 系统组成与边界

| 组件 | 地址 | 职责 | 代码位置 |
| --- | --- | --- | --- |
| 学校系统 | `https://ids.njust.edu.cn/authserver` | 统一身份认证，签发与核销一次性票据 | 第三方，不在本仓库 |
| 学籍认证服务 | `https://verify.njust.store` | 核销学校票据；经 Casdoor 管理 API 建号、合并与回写学籍属性；提供补认证、设密、昵称、登录记录、设备登记；提供网页端用户中心 | 本仓库 |
| 梨课程用户中心 | `https://auth2.njust.store` | Casdoor，全生态唯一账号与单点登录中心，签发 OAuth/OIDC 官方令牌 | 独立部署，本服务只经管理 API 读写 |
| 梨课程客户端 | `https://course.njust.store`（Web）与原生应用 | 登录学校系统换取票据，调本服务完成绑定；另走 PKCE 获取官方令牌；打开第三方应用时携带令牌 | `F:/Github/schedule` |
| 第三方校园应用 | 各自域名 | 只认用户中心，按标准 OIDC 解析令牌中的 `tag` 与 `properties` | 各自仓库 |

边界约束：

1. 第三方应用只认用户中心，不调用学籍认证服务的运行时接口。
2. 学籍认证服务不签发官方令牌，`campus-login` 只返回本服务会话令牌。
3. 官方 `access_token` 与 `refresh_token` 由客户端用 Authorization Code 加 PKCE 自行获取与刷新。
4. 学籍属性只从用户中心签发的 JWT 载荷读取，`/api/userinfo` 不含 `tag` 与 `properties`。
5. 客户端向学校系统申请票据使用的 `service` 只能是校内已登记业务地址，当前取 `https://ehall2.njust.edu.cn/login`；不得使用 `verify.njust.store` 自身地址。

## 3. 服务端实现现状

### 3.1 技术栈

Go 1.26.0（开发机为 windows/386，线上产物为 linux/amd64）、Gin、modernc.org/sqlite（纯 Go 驱动，无 CGO）、casdoor-go-sdk、go-cache、godotenv、golang-jwt/jwt/v5（本地会话 HS256）、golang-jwt/jwt/v4（仅在官方令牌验签中与 SDK 的 Claims 类型配合使用）。

### 3.2 数据模型与迁移

当前最大迁移版本为 4。`schema_migrations` 记录已执行版本，启动时自动执行未应用的迁移。

账号相关表（迁移 v4 新增）：

| 表 | 关键字段 | 说明 |
| --- | --- | --- |
| `users` | `uid` 主键，`casdoor_user` 唯一（非空时），`status`，`merged_into` | `uid` 直接取账号中心用户内部 Id（OIDC 令牌 `sub`）；`status` 取值 `pending_verify`、`active`、`merged`、`disabled` |
| `user_identities` | `uid`，`provider`，`identifier`，`UNIQUE(provider, identifier)` | `provider` 取值 `wechat`、`qq`、`campus_password`、`edu_email` |
| `identity_audit_logs` | `action`，`from_uid`，`to_uid`，`provider`，`identifier`，`student_id`，`detail_json` | `action` 取值 `bind`、`merge`、`upgrade_sid`、`unbind`、`clean_pending`；`detail_json` 保存合并前凭证备份 |

`student_profiles` 保留原有列与 `student_id` 主键，追加五列：

| 列 | 默认值 | 说明 |
| --- | --- | --- |
| `uid` | 空字符串 | 所属账号，同一学号只有一条记录 |
| `is_primary` | 1 | 同一 `uid` 仅一条主档案，由部分唯一索引 `idx_student_profiles_primary` 约束 |
| `stage` | `undergraduate` | 升学时新档案记录阶段，例如 `master` |
| `status` | `active` | 取值 `active`、`graduated`；升学后旧档案置为 `graduated` |
| `verified_at` | 空字符串 | 核验时间，迁移时以 `last_login_at` 回填 |

原 `student_profiles.casdoor_user` 的唯一索引已删除，唯一性由 `users.casdoor_user` 的部分唯一索引承担，因为同一账号在升学后会在多条档案中出现。

其余既有表保持不变：`system_settings`、`campus_tickets`、`email_verifications`、`audit_logs`、`student_devices`。

### 3.3 接口清单

共 21 条路由。统一响应体为 `{"ok":true,"data":...}` 或 `{"ok":false,"error":{"code":"...","message":"..."}}`。

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| GET | `/healthz` | 公开 | 健康检查，含数据库连通性与版本号 |
| GET | `/` | 公开 | 内嵌前端页面 |
| POST | `/api/auth/campus-login` | 公开 | 核销学校票据，绑定、合并或新建账号；可选携带 `Authorization: Bearer <pending 令牌>` 或 `X-UserCenter-Token` |
| GET | `/api/auth/login-url` | 公开 | 返回用户中心授权地址，带 state |
| GET | `/api/auth/callback` | 公开 | 校验 state，用授权码换取账号信息，302 回跳并带一次性换取码 |
| POST | `/api/auth/oauth-exchange` | 公开 | 用一次性换取码换本服务会话 |
| GET | `/api/user/profile` | 任意会话 | 返回档案、账号资料与绑定状态；待补认证会话可读 |
| POST | `/api/user/nickname` | 学生 | 修改昵称并写回用户中心 |
| GET | `/api/user/login-history` | 学生 | 最近登录与认证记录 |
| POST | `/api/user/set-password` | 学生 | 免旧密码设置独立密码 |
| GET | `/api/user/devices` | 学生 | 设备列表 |
| POST | `/api/user/devices` | 学生 | 登记或更新设备 |
| DELETE | `/api/user/devices/:id` | 学生 | 删除设备 |
| POST | `/api/verify/school/ticket` | 任意会话 | 待补认证会话提交票据绑定学号；已绑定会话提交不同学号视为升学 |
| POST | `/api/verify/email/send` | 任意会话 | 向本人教育邮箱发送验证码 |
| POST | `/api/verify/email/confirm` | 任意会话 | 校验验证码并绑定学号 |
| GET | `/api/admin/settings` | 管理员 | 读取运行期配置，密码类字段脱敏 |
| PUT | `/api/admin/settings` | 管理员 | 批量热更新配置 |
| GET | `/api/admin/settings/catalog` | 管理员 | 配置项元数据与取值范围 |
| POST | `/api/admin/settings/smtp-test` | 管理员 | 发送测试邮件 |
| GET | `/api/admin/overview` | 管理员 | 学生数、审计事件等概览 |

鉴权说明：任意会话包含 `pending` 角色且 `scope=bind_only` 的待补认证会话；学生指已完成学号绑定且 `scope=full` 的会话，由 `studentRequired` 中间件校验；管理员指学号在 `ADMIN_STUDENT_IDS` 中的会话。`bind_only` 会话访问学生接口返回 403 `NEED_BIND_STUDENT_ID`。项目不提供 `sso/ticket`、`sso/exchange` 一类第二套认证接口。

### 3.4 账号、令牌与绑定规则

1. 本地会话 JWT 声明包含 `sid`、`uid`、`role`、`scope`、`cau`，`sub` 取 `uid`（无 `uid` 时退回学号或账号名）。`role=pending` 只能配 `scope=bind_only`，正式角色只能配 `scope=full`；解析时校验作用域与角色匹配。旧令牌没有 `uid`、`scope` 字段时按正式会话兼容，过期前仍可用。
2. `oauthExchange` 只按 `user_identities`（微信、QQ 标识）与 `users`（账号中心用户 Id、账号名）查找归属账号，删除把账号名当学号查档案的兜底。未命中则建立 `pending_verify` 记录并签发 `bind_only` 会话；命中 `merged` 记录时沿 `merged_into` 跳转；命中 `active` 且有主档案时签发正式会话。
3. `campus-login` 的当前账号识别顺序：
   - 先解析本地 `Authorization` 中的 `pending` 会话令牌，有效则以其 `uid` 与账号名作为当前账号。
   - 本地令牌无效或不存在时，读取 `X-UserCenter-Token`，通过 `VerifyUserCenterToken` 验签：仅接受 RS256，要求带 `exp` 并校验过期（允许 30 秒偏差），`iss` 与配置的账号中心地址归一化比对，拒绝 `refresh-token`。验签失败返回 401，不建立任何档案或账号。
   - 两者都没有时按未登录处理。
4. `campus-login` 的学号处理：
   - 当前账号有效时进入统一绑定流程，把该账号绑定到票据学号。
   - 未携带当前账号凭证且学号已有档案时，复用档案所属 `uid` 与账号，不按学号另建账号。
   - 学号空闲且无当前账号时，按学号在用户中心新建账号并绑定，初始密码为随机值，学生不知道。
5. 统一绑定流程 `bindStudent` 按学号加互斥锁，分两个分支：
   - 学号空闲：写入主档案，`users.status=active`，回写 `Tag=verified_student`、`IsVerified` 与 `properties.student_id`、`properties.current_student_id`、`properties.verified_by`，写 `bind` 审计。
   - 学号归属其他 `uid`：目标账号已绑定同类型微信或 QQ 时返回 409 `STUDENT_ID_ALREADY_BOUND`，不覆盖。否则依次执行：写 `merge` 审计备份、撤销临时账号的核验标记与社交绑定、迁移登录方式、把社交绑定写到目标账号、刷新目标账号核验属性、将临时账号标 `merged` 并清空账号名、删除临时账号、异步向学号教育邮箱发送绑定变更提醒。
6. 已登录正式会话提交不同学号的票据时按升学处理：`uid` 不变，原主档案置 `is_primary=0`、`status=graduated`，新学号建立主档案，写入 `upgrade_sid` 审计，并同步账号属性 `current_student_id` 与 `history_student_ids`。新学号被其他账号占用时返回 409。
7. 定时任务每小时执行一次：清理过期票据与验证码；清理创建超过 48 小时仍未绑定学号的 `pending_verify` 账号，删除账号中心临时账号并清理本地记录，写 `clean_pending` 审计。
8. 启动时执行 `BackfillLegacyUIDs`，为缺少 `uid` 的存量档案按账号名回填；若账号中心不可达则跳过本次回填并告警。

### 3.5 配置分层

第一层为引导配置，启动时读取一次，来源为工作目录 `.env` 或 `env/.env`，字段如下：

| 字段 | 说明 |
| --- | --- |
| `APP_ENV` | `production` 或 `development` |
| `PORT` | HTTP 监听端口，默认 8080 |
| `LISTEN_HOST` | 监听地址，默认 `127.0.0.1`，只接受 IP 字面量；由反向代理对外提供服务 |
| `PUBLIC_BASE_URL` | 对外基地址，含协议、不带结尾斜杠；会自动补入跨域允许来源 |
| `ALLOWED_ORIGINS` | 逗号分隔的浏览器来源列表，只接受 `scheme://host[:port]`，拒绝路径与通配符 |
| `SQLITE_PATH` | 数据库路径 |
| `LOG_LEVEL` | 日志级别 |
| `SESSION_SECRET` | 本地会话签名密钥，64 位十六进制 |
| `ADMIN_STUDENT_IDS` | 管理员学号，逗号分隔 |
| `CASDOOR_ENDPOINT`、`CASDOOR_CLIENT_ID`、`CASDOOR_CLIENT_SECRET`、`CASDOOR_ORGANIZATION_NAME`、`CASDOOR_APPLICATION_NAME`、`CASDOOR_CERTIFICATE` | 账号中心管理接口与证书配置 |
| `SCHOOL_AUTH_BASE_URL`、`ALLOWED_SCHOOL_HOSTS`、`ALLOWED_EMAIL_SUFFIX`、`SMTP_HOST`、`SMTP_PORT`、`SMTP_USER`、`SMTP_PASS`、`SMTP_FROM` | 运行期配置的初始值，仅在 `system_settings` 缺键时写入 |

第二层为 SQLite 的 `system_settings` 表，共 14 个键，只在缺键时用初始值写入，此后通过 `/api/admin/settings` 热更新，改 `.env` 不再生效：

| 键 | 初始值 |
| --- | --- |
| `cas.base_url` | `https://ids.njust.edu.cn/authserver` |
| `cas.allowed_hosts` | `bkjw.njust.edu.cn,ehall2.njust.edu.cn` |
| `email.allowed_suffix` | `@njust.edu.cn` |
| `auth.email_code_ttl_minutes` | 10 |
| `auth.email_code_max_attempts` | 5 |
| `auth.email_code_cooldown_seconds` | 60 |
| `auth.session_ttl_hours` | 2 |
| `security.ticket_retention_hours` | 72 |
| `smtp.host` | 取自 `SMTP_HOST` |
| `smtp.port` | 取自 `SMTP_PORT`，默认 465 |
| `smtp.username` | 取自 `SMTP_USER` |
| `smtp.password` | 取自 `SMTP_PASS`，接口层脱敏为 `******` |
| `smtp.from` | 取自 `SMTP_FROM` |
| `smtp.mock_enabled` | `false` |

`cas.allowed_hosts` 只放 `bkjw.njust.edu.cn` 与 `ehall2.njust.edu.cn`，不要加入 `verify.njust.store`。

### 3.6 安全机制

1. 票据按 `SHA256(ticket|service)` 存 `campus_tickets` 主键，唯一约束拦截重放并在服务端返回 409；学校系统对已核销票据同样拒绝，表现为 401。
2. `users.casdoor_user` 部分唯一索引保证一个用户中心账号只归属一条账号记录；`student_profiles` 的 `(uid) WHERE is_primary=1` 部分唯一索引保证同一账号只有一条主档案。
3. 验证码只保存 `SHA256(code|学号|用途)`，不落明文、不回显，常时间比较，用后置 `consumed_at`。
4. 请求体上限 1MB，未知字段直接拒绝，`service` 必须通过 `cas.allowed_hosts` 域名白名单。
5. 登录与设密按 IP 与学号限流；授权状态与一次性换取码均为一次性消费。
6. 日志不输出密码、授权码、客户端密钥与验证码；`smtp.password` 在接口层脱敏，提交空字符串表示保持原值。
7. `bind_only` 会话只能访问档案与补认证接口，不能设密、改昵称、登记设备或读登录记录。
8. 官方访问令牌只做验签与声明读取，不调用账号中心，不信任令牌之外的账号信息。
9. 跨域预检的 `Access-Control-Allow-Headers` 为 `Authorization, Content-Type, X-Request-Id, X-UserCenter-Token`；浏览器端校园直登携带官方令牌时走的就是 `X-UserCenter-Token`。

## 4. 客户端现状

客户端仓库位于 `F:/Github/schedule`。本节描述账号中心链路，不涉及课表、待办等其他模块。

### 4.1 账号中心关键常量

| 常量 | 取值 | 位置 |
| --- | --- | --- |
| 用户中心 issuer | `https://auth2.njust.store` | `lib/services/account_center_endpoints.dart` |
| Client ID | `c42fd7e2a1dca9af833a` | `lib/services/account_center_controller.dart` 的 `defaultClientId` |
| Web 回调地址 | `https://course.njust.store/` | `AccountCenterEndpoints.webRedirectUri` |
| 原生回调地址 | `likecheng://oauth/account` | `AccountCenterEndpoints.nativeRedirectUri` |
| 学籍认证服务地址 | `https://verify.njust.store` | `AccountCenterEndpoints.verifyBaseUrl` |
| 学校票据 `service` | `https://ehall2.njust.edu.cn/login` | `AccountCenterController.campusService` |
| 授权 scope | `openid profile email` | `lib/services/user_center_oauth.dart` |

### 4.2 模块与接线

| 文件或位置 | 作用 |
| --- | --- |
| `lib/services/user_center_oauth.dart` | Authorization Code 加 PKCE（S256），公共客户端，换令牌不带 Client Secret |
| `lib/services/verify_account_service.dart` | 调用 `verify.njust.store`：建号、读档案、设密、设备等；支持 `Authorization` 与 `X-UserCenter-Token` 两种请求头 |
| `lib/services/account_center_controller.dart` | 状态中枢：会话、令牌、档案、四态判断、设密、校园登录凭证选择 |
| `lib/services/pkce_state_storage.dart` 及 `_io`、`_web` | PKCE 状态存储，Web 用 `sessionStorage`，原生用进程内存储 |
| `lib/services/oauth_callback_params.dart`、`oauth_callback_capture.dart` 及 `_io`、`_web` | 解析回调参数并在换票前清理地址栏 |
| `lib/services/oauth_navigation.dart` 及 `_io`、`_web` | Web 同标签页授权跳转，原生交系统浏览器 |
| `lib/services/account_oauth_link_service.dart` | 原生端接收 `likecheng://oauth/account` 回调并换取会话 |
| `android/app/src/main/kotlin/com/njustschedule/njust_schedule/MainActivity.kt`、`ios/Runner/AppDelegate.swift` | 把 `/account` 路径分发到账号中心回调通道；应用已注册 `likecheng` scheme |
| `lib/app/app.dart`、`lib/viewmodels/session_actions.dart` | 启动恢复会话与回调；登录成功后后台触发建号；退出时清理账号中心会话 |
| `lib/views/login_page.dart`、`lib/widgets/account_center_card.dart`、`lib/widgets/set_password_dialog.dart` | 登录页账号中心入口、设置页账号卡片、站内设密弹窗 |
| `lib/widgets/student_verification_guide.dart` | 未绑定学籍时的引导弹窗 |

### 4.3 对 0.6.x 服务端的适配

1. `VerifyApiException.needsVerification` 同时识别 `verification_required` 与 `403 NEED_BIND_STUDENT_ID`。
2. `VerifyAccountService.campusLogin` 新增可选参数 `bearerToken` 与 `userCenterToken`，分别写入 `Authorization: Bearer ...` 与 `X-UserCenter-Token`。
3. `signInWithCampusSession` 的提前返回条件加上 `!_profile.pending`，待补认证档案仍会换票；`signInWithTicket` 在待补认证且持有本地令牌时传 `bearerToken`，否则在持有官方令牌时传 `userCenterToken`。
4. `StudentVerificationGuide` 的自动关闭改为同时依据官方令牌声明与学籍认证档案：`claims.isVerifiedStudent == true` 或档案非待补且学号非空即关闭。
5. 原生回调统一走 `likecheng://oauth/account`，Android 与 iOS 均把 `/account` 路径转给账号中心回调服务。

### 4.4 平台差异与当前工作区状态

1. Web 端闭环完整：PKCE 授权跳转、回调参数清理、换票、错误码识别均已实现，并且已通过 Release 构建验证可编译。
2. 原生端回调路由已补齐到 Android 与 iOS；本轮改动后尚未重新构建安装包在真机上验证。
3. 本轮提交范围：`c5a39aad`（默认 Client ID）、`d72d8c9a`（原生回调与令牌适配）、`980bf817`（相关测试）。工作区仍有其他未提交改动（格式化与其他功能），不属于账号中心模块，发布前需要确认是否一并入库。
4. `flutter analyze` 对本轮涉及的 7 个文件无告警。`flutter build web --release` 用当前代码构建成功（2026-12-18），产物 `build/web` 已包含账号中心模块；线上 `course.njust.store` 仍是旧构建，不含该模块。
5. `flutter test` 在本机未能执行：原生资产编译缺少 Windows SDK 头文件，且安全策略拦截 `reg.exe`，与本次改动无关。

## 5. 梨课程用户中心配置

用户中心为自建 Casdoor，控制台地址 `https://auth2.njust.store`。

### 5.1 客户端应用

应用显示名为「梨课程」，Client ID 为 `c42fd7e2a1dca9af833a`，客户端常量 `defaultClientId` 已指向该值。配置要求如下：

1. Redirect URLs 包含 `https://course.njust.store/` 与 `likecheng://oauth/account` 两条；不需要的示例地址可以删除。
2. OAuth 授权类型只勾 `Authorization Code` 与 `Refresh Token`，取消 `Password`、`Client Credentials`、`Token`、`ID Token`。
3. PKCE 不需要后台开关：授权请求携带 `code_challenge` 与 `code_challenge_method=S256`，换令牌携带 `code_verifier` 时由 Casdoor 自动校验；公共客户端换令牌不带 Client Secret。Client Secret 不写入客户端，也不放入仓库。
4. Access Token 格式保持 `JWT`。Casdoor 的 `JWT` 格式包含全部用户字段，令牌中自然带 `tag` 与 `properties`；`JWT-Custom` 只包含 Token fields 中勾选的字段，并把 `/userinfo` 变成同样字段的白名单，除有明确需要外不采用。
5. Access Token 与 Refresh Token 过期时间当前为 168 小时；禁止轮换 Refresh Token 保持关闭。

### 5.2 服务端使用的管理应用

学籍认证服务通过 `CASDOOR_CLIENT_ID` 与 `CASDOOR_CLIENT_SECRET` 访问 Casdoor 管理 API，需要用户查询、新增、修改、删除、设置密码与读取证书的权限。该凭证与服务端 `CASDOOR_CERTIFICATE` 一起配置在服务器环境文件中，不出现在仓库与客户端。

### 5.3 配置现状核对

1. 客户端已在真实 Casdoor 探测到 Client ID 生效：以 `c42fd7e2a1dca9af833a`、不带密钥、带 `code_verifier` 与假授权码请求令牌端点，返回 `invalid_grant`（授权码无效），说明应用被识别且 PKCE 公共客户端通过校验。
2. Casdoor 授权端点为单页应用，对任意 `redirect_uri` 返回同一份 HTML，仅凭响应无法判断回调地址是否保存生效。需要确认 Redirect URLs 与授权类型已在后台保存，并经一次真实账号登录验证。
3. 官方 `access_token` 有效期缩短至 1 到 2 小时、Refresh 时回查学籍，属于 Casdoor 应用配置与 Casdoor 自身刷新逻辑，本服务无法控制，列为部署检查项。

### 5.4 测试遗留

验证合并能力时在 Casdoor 自建过两个临时账号 `svprobe_a_568059`、`svprobe_b_568059`，已调用 `delete-user`，Casdoor 返回成功但为软删除，后台用户列表仍可见 `isDeleted=true` 的记录，可按需人工清理。

## 6. 验证记录

### 6.1 服务端本机验证（2026-12-18）

| 检查 | 结果 |
| --- | --- |
| `gofmt -l`（排除临时目录） | 无输出 |
| `go vet ./...` | 无输出 |
| `go test ./... -count=1` | 全部包通过 |
| 顶层用例统计 | `--- PASS` 133 条，`--- FAIL` 0 条 |
| 本地全链路脚本 `python .verify/e2e-chain/e2e.py` | 27 项通过，0 项失败 |

全链路脚本用本地模拟上游代替学校系统与用户中心，启动真实编译的 `student-verifier.exe`，覆盖直登建号、档案与设备、站内设密、浏览器授权换取、待补认证、票据补认证与账号归并、重放票据与一次性换取码、跨域预检放行与拒绝。脚本位于 `.verify/e2e-chain/`，被 `.gitignore` 忽略。

跨域允许请求头的回归由 `internal/httpapi/cors_test.go` 的 `TestCORSPreflightForWhitelistedOrigin` 覆盖，断言允许列表含 `authorization`、`content-type`、`x-usercenter-token`。

规格验收 6 项均有对应单元测试：昵称碰撞只得到待补认证且读不到档案；先网页绑定后 App 登录保持 1 个账号与同一 `uid`；先 App 建号后社交验证合并到原 `uid` 且临时账号标 `merged` 并删除；同类型社交重复绑定返回 `STUDENT_ID_ALREADY_BOUND` 且原绑定不变；`bind_only` 访问昵称、登录记录、设密、设备均返回 403 `NEED_BIND_STUDENT_ID`；升学后 `uid` 不变、新学号为主档案、旧档案为 `graduated`。

另有无数据库测试覆盖：48 小时未绑定账号清理；令牌 `uid`、`scope`、`sub` 声明与角色作用域匹配校验；官方令牌验签，覆盖合法令牌、尾斜杠 `iss`、错误签发者、已过期、缺少 `exp`、缺少账号 Id、刷新令牌、RS512、HS256、签名篡改。

### 6.2 线上探测（2026-12-18）

| 检查 | 结果 |
| --- | --- |
| `GET https://verify.njust.store/healthz` | 200，`status=ok`，`version=0.6.2` |
| `GET https://verify.njust.store/` | 200，返回内嵌页面 |
| `OPTIONS /api/auth/campus-login`，`Access-Control-Request-Headers: authorization,x-user-center-token,content-type` | 204，`Access-Control-Allow-Headers` 含 `X-UserCenter-Token` |
| 带 `Origin: https://course.njust.store` 的 `OPTIONS /api/user/profile` | 204，带 `Access-Control-Allow-Origin: https://course.njust.store` 与 `Vary: Origin` |
| 未登记来源的预检 | 204，不带 `Access-Control-Allow-Origin` |
| 无令牌 `GET /api/user/profile` | 401 |
| 进程监听 | 仅 `127.0.0.1:5505`，外部直连 5505 失败 |
| 数据库迁移 | `schema_migrations` 最大版本 4；存量 1 条档案 `uid` 非空；`users` 1 条 `active`；`user_identities` 为空 |

### 6.3 尚未覆盖的验证

1. 真实学校票据的核销、建号与属性回写，需要真实学校账号登录。
2. 真实用户中心账号的写入：新增学生、回写 `Tag` 与 `Properties`、设置密码、修改昵称。
3. 客户端 PKCE 到 `auth2.njust.store` 的完整授权码往返与官方令牌验签，需要真实账号在 Casdoor 登录一次。
4. 教育邮箱验证码的真实投递与接收。
5. 新构建的 Web 包与 APK 在真实环境中的完整链路。
6. 客户端 `flutter test` 相关用例，本机环境受限未能执行。

## 7. 线上部署与升级

### 7.1 当前部署事实

| 项目 | 内容 |
| --- | --- |
| 主机 | `110.40.210.215`，Debian 12 x86_64，与 `auth2.njust.store` 同机 |
| 面板与代理 | AcePanel 站点 `verify_njust_store`，nginx 反向代理到 `http://127.0.0.1:5505`，Let's Encrypt 证书 |
| 进程管理 | systemd 单元 `student-verifier.service`，已 `enable` 并常驻 |
| 二进制 | `/opt/student-verifier/student-verifier` |
| 环境文件 | `/etc/student-verifier/env`，权限 `0640`，属主 `root:student-verifier` |
| 数据库 | `/var/lib/student-verifier/student_verifier.db`（WAL 模式，同目录有 `-wal` 与 `-shm`） |
| 历史二进制备份 | `student-verifier.0.5.0.bak`、`student-verifier.0.6.0.bak`、`student-verifier.0.6.1.bak` |
| 数据库备份 | `student_verifier.db.bak-20261218`，权限 `0640` |
| 版本历程 | 0.5.0 首次上线；0.6.0 引入迁移 v4 并使进程只监听回环；0.6.1 增加 `X-UserCenter-Token` 支持；0.6.2 在跨域允许请求头中补入 `X-UserCenter-Token` |

生产环境文件要点：`APP_ENV=production`、`PORT=5505`、`LISTEN_HOST=127.0.0.1`、`PUBLIC_BASE_URL=https://verify.njust.store`、`ALLOWED_ORIGINS=https://course.njust.store`、`SQLITE_PATH=/var/lib/student-verifier/student_verifier.db`、`SESSION_SECRET` 为上线时新生成的 64 位十六进制，其余 Casdoor 与 SMTP 字段沿用部署时的取值。端口取 5505 是为与 AcePanel 站点已有的反向代理目标一致。

升级到 0.6.0 时已在停服状态下把 `system_settings.auth.session_ttl_hours` 由 12 改为 2；新签发的本地会话有效期为 2 小时。

### 7.2 构建

开发机 Go 为 windows/386，产物不可直接用于 Linux，必须交叉编译：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.version=0.6.2" \
  -o bin/student-verifier-linux-amd64 .
```

arm64 主机把 `GOARCH` 改为 `arm64`。SQLite 为纯 Go 驱动，`CGO_ENABLED=0` 可正常构建。

### 7.3 升级步骤

1. 在开发机执行 7.2 的构建命令。
2. 上传新二进制到服务器临时路径。
3. 服务器上先停服：`systemctl stop student-verifier`。
4. 备份旧二进制与数据库：旧二进制复制为 `/opt/student-verifier/student-verifier.<旧版本>.bak`；数据库用 Python 的 `sqlite3` 备份接口生成 `/var/lib/student-verifier/student_verifier.db.bak-<日期>`，属主 `student-verifier:student-verifier`，权限 `0640`。
5. 覆盖安装 `/opt/student-verifier/student-verifier`，权限 `0755`，属主 `root:root`。
6. 如需调整 `system_settings` 中已有键的值（例如 `auth.session_ttl_hours`），在停服状态下直接修改数据库，再启动服务；运行中则改用 `PUT /api/admin/settings` 热更新。
7. 启动：`systemctl start student-verifier`，检查 `systemctl is-active` 与 `journalctl -u student-verifier -n 20 --no-pager`。
8. 验证：`curl -s https://verify.njust.store/healthz` 确认版本号；`ss -lntp | grep 5505` 确认仅监听 `127.0.0.1:5505`；确认带 `Origin: https://course.njust.store` 的预检带 `Access-Control-Allow-Origin`。

### 7.4 环境文件字段

`/etc/student-verifier/env` 字段与 `deploy/README.md` 对应，权限 `0640`，属主 `root:student-verifier`。`CASDOOR_CERTIFICATE` 为整段 PEM，用双引号包裹，换行写成 `\n`。`ALLOWED_ORIGINS` 写浏览器来源，不含路径与通配符；不配置时只放行 `PUBLIC_BASE_URL` 自身。

## 8. 待办与已知限制

1. 客户端重新构建并发布 Web 包与 APK：线上 0.6.2 的 `bind_only` 新错误码、`X-UserCenter-Token` 请求头与原生回调只有新包才具备。已核实当前 `https://course.njust.store/` 的 Web 产物不含账号中心模块：检索 `main.dart.js` 与 74 个分包，均无 `c42fd7e2a1dca9af833a`、`X-UserCenter-Token`、`verify.njust.store`、`auth2.njust.store` 等字符串；本地用当前代码执行 `flutter build web --release` 成功，产物含上述字符串，需要把 `build/web` 发布到站点。
2. Casdoor 后台确认「梨课程」应用已保存 Redirect URLs 与授权类型，并用真实账号完成一次 PKCE 登录与令牌解码验证。
3. 核对服务器环境文件：`ADMIN_STUDENT_IDS` 当前为空，需要管理员账号时补上学号并重启；`SMTP_PASS` 需确认是真实邮箱授权码而非占位值，否则邮箱验证码无法投递。
4. Casdoor 官方 `access_token` 有效期缩短至 1 到 2 小时属于后台配置，未在本服务内控制。
5. 0.6.0 之前签发的本地会话令牌在过期前仍可用，最长按当时的有效期；升级前已登录用户重新登录后按新格式签发。
6. 合并或升学均不会吊销此前已签发的官方令牌：旧账号在被合并前拿到的官方 `access_token` 在过期前仍然有效，最长 168 小时，撤销标记只影响之后换到的令牌。
7. 未绑定账号 48 小时清理会删除超过两天未完成绑定的临时账号，用户再次登录会生成全新账号，属于既定策略。
8. 客户端工作区仍有其他未提交改动，发版前需确认范围；相关 `flutter test` 需在具备完整原生构建环境的机器上补跑。
9. 合并场景的邮件提醒依赖 SMTP 配置；`smtp.mock_enabled=true` 或授权码无效时只记录告警，不阻断合并。
10. 原生端 `likecheng://oauth/account` 回调已接入路由但尚未真机回归；Web 端 Release 构建与真实登录链路需随发版复测。

## 9. 文档索引

| 文档 | 内容 |
| --- | --- |
| `PROMPT.md` | 架构契约与硬性约束，改代码前先读 |
| `README.md` | 项目说明、接口概览、验收清单 |
| `docs/API.md` | 接口字段、示例与错误码 |
| `docs/DESIGN_AND_SPEC.md` | 设计与规格 |
| `docs/THIRD_PARTY_INTEGRATION.md` | 第三方应用接入方式 |
| `docs/DEPLOYMENT_CHECKLIST.md` | 部署与上线检查清单 |
| `docs/ROADMAP.md` | 用户中心改造与身份接入计划 |
| `deploy/README.md` | systemd、反向代理、环境文件字段与排障 |
| `docs/STATUS_AND_DEPLOYMENT.md` | 本文，现状、验证记录、线上部署事实与待办 |
