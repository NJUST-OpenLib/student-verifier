# student-verifier 接口文档

版本 0.5.0。本文档描述服务对外暴露的全部 HTTP 接口，字段名与实现中的 JSON 标签一致。

## 1. 基本约定

### 1.1 基础地址

本地默认 `http://localhost:8080`，由 `.env` 的 `PUBLIC_BASE_URL` 决定。所有接口路径都以 `PUBLIC_BASE_URL` 为前缀。

### 1.2 响应信封

除根路径返回 HTML、回调返回 302 之外，所有接口统一返回以下两种结构。

成功：

```json
{
  "ok": true,
  "data": {}
}
```

失败：

```json
{
  "ok": false,
  "error": {
    "code": "invalid_request",
    "message": "缺少 service 参数"
  }
}
```

`code` 是稳定标识，用于程序分支；`message` 是面向用户的中文提示，可能随文案调整。判断成败只看 `ok` 与 HTTP 状态码，不要解析 `message`。

### 1.3 鉴权

需要登录的接口通过请求头携带会话令牌：

```
Authorization: Bearer <token>
```

令牌由本服务签发，算法 HS256，密钥来自 `.env` 的 `SESSION_SECRET`（长度不少于 32 字节）。令牌声明如下：

| 字段 | 含义 |
|---|---|
| `sid` | 学号，待补认证会话为空 |
| `role` | `student`、`admin`、`pending` 三档之一 |
| `cau` | 账号中心账号名，仅待补认证会话必需 |
| `iss` | 固定为 `student-verifier` |
| `sub` | 学号，待补认证会话取账号中心账号名 |
| `jti` | 令牌唯一标识 |
| `iat` | 签发时间 |
| `nbf` | 生效时间，签发时间前 30 秒 |
| `exp` | 过期时间，由 `auth.session_ttl_hours` 决定，默认 12 小时 |

角色能力边界：

| 角色 | 来源 | 可访问接口 |
|---|---|---|
| `student` | 校园票据核销、邮箱验证绑定 | 全部用户接口，不含管理接口 |
| `admin` | 学号出现在 `.env` 的 `ADMIN_STUDENT_IDS` | 用户接口与全部管理接口 |
| `pending` | 账号中心登录但尚未绑定学号 | 仅 `GET /api/user/profile` 与 `/api/verify/*`；用户设备接口同样返回 403 |

待补认证会话调用 `POST /api/user/set-password`、`GET/POST/DELETE /api/user/devices` 均返回 403 与 `verification_required`。

### 1.4 请求约定

1. 请求体上限 1 MB，超过返回 400 与 `invalid_request`。
2. 请求体只允许一个 JSON 对象，出现未知字段直接拒绝，返回 400。
3. 请求体与响应体字符集为 UTF-8。

### 1.5 响应头

| 响应头 | 说明 |
|---|---|
| `X-Request-Id` | 请求标识。调用方传入同名请求头且长度不超过 64 时沿用，否则服务端生成 |
| `X-Content-Type-Options` | 固定 `nosniff` |
| `X-Frame-Options` | 固定 `DENY` |
| `Referrer-Policy` | 固定 `no-referrer` |
| `Cache-Control` | 接口固定 `no-store`，根路径固定 `no-cache` |
| `Access-Control-Allow-Origin` | 仅当请求来源等于 `PUBLIC_BASE_URL` 时回写 |

### 1.6 错误码

| `code` | HTTP 状态码 | 含义 |
|---|---|---|
| `invalid_request` | 400 | 参数缺失、格式错误、校验未通过 |
| `unauthorized` | 401 | 缺少令牌、令牌无效、校园票据核销未通过 |
| `forbidden` | 403 | 角色不足，例如学生访问管理接口、票据学号与当前账号不一致 |
| `verification_required` | 403 | 会话尚未绑定学号，需要先补认证 |
| `not_found` | 404 | 路由不存在，学生档案不存在，设备记录不存在或不属于当前学号 |
| `conflict` | 409 | 票据重复使用、账号中心账号已绑定其他学号 |
| `rate_limited` | 429 | 触发限流或发送冷却 |
| `internal_error` | 500 | 服务内部错误 |
| `upstream_failed` | 502 | 学校 CAS、账号中心或 SMTP 不可用 |
| `unhealthy` | 503 | 健康检查中数据库不可用 |

### 1.7 限流阈值

| 接口 | 维度 | 阈值 |
|---|---|---|
| `POST /api/auth/campus-login` | 客户端 IP | 每分钟 30 次 |
| `POST /api/verify/cas/ticket` | 客户端 IP | 每分钟 30 次 |
| `POST /api/user/set-password` | 学号 | 每 10 分钟 10 次 |
| `POST /api/verify/email/send` | 学号 | 60 秒冷却，另每小时 5 次 |

触发发送冷却时响应带 `Retry-After` 头，值为建议等待秒数。

## 2. 接口清单

| 方法 | 路径 | 鉴权 | 说明 |
|---|---|---|---|
| GET | `/healthz` | 无 | 健康检查 |
| GET | `/` | 无 | 前端单页 |
| POST | `/api/auth/campus-login` | 无 | 校园票据直登 |
| GET | `/api/auth/login-url` | 无 | 生成账号中心授权地址 |
| GET | `/api/auth/callback` | 无 | 账号中心回调 |
| POST | `/api/auth/oauth-exchange` | 无 | 用一次性换取码取回令牌 |
| GET | `/api/user/profile` | Bearer | 读取当前档案 |
| POST | `/api/user/nickname` | Bearer | 修改昵称并写回账号中心 |
| GET | `/api/user/login-history` | Bearer | 读取最近登录记录 |
| POST | `/api/user/set-password` | Bearer，需已绑定学号 | 设置站内密码 |
| GET | `/api/user/devices` | Bearer，需已绑定学号 | 读取当前学生登记的设备列表 |
| POST | `/api/user/devices` | Bearer，需已绑定学号 | 登记或更新一台设备 |
| DELETE | `/api/user/devices/:id` | Bearer，需已绑定学号 | 删除一台设备记录 |
| POST | `/api/verify/cas/ticket` | Bearer | 用校园票据补认证 |
| POST | `/api/verify/email/send` | Bearer | 发送教育邮箱验证码 |
| POST | `/api/verify/email/confirm` | Bearer | 校验验证码并完成绑定 |
| GET | `/api/admin/settings` | Bearer，需管理员 | 读取运行期配置 |
| PUT | `/api/admin/settings` | Bearer，需管理员 | 批量热更新配置 |
| GET | `/api/admin/settings/catalog` | Bearer，需管理员 | 读取配置项说明 |
| POST | `/api/admin/settings/smtp-test` | Bearer，需管理员 | 发送测试邮件 |
| GET | `/api/admin/overview` | Bearer，需管理员 | 后台概览 |

## 3. 基础接口

### 3.1 GET /healthz

探活接口，同时检查数据库连通性。

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "status": "ok",
    "version": "0.5.0",
    "uptimeSeconds": 128,
    "time": "2026-12-10T14:30:00Z"
  }
}
```

数据库不可用时返回 `503`：

```json
{
  "ok": false,
  "error": {
    "code": "unhealthy",
    "message": "数据库不可用"
  }
}
```

### 3.2 GET /

返回内嵌的前端单页，`Content-Type` 为 `text/html; charset=utf-8`，`Cache-Control` 为 `no-cache`。前端资源缺失时返回 500 与 `internal_error`。

## 4. 登录接口

### 4.1 POST /api/auth/campus-login

核销学校 CAS 票据，静默建立学生账号并签发登录态。请求体三种写法任选其一。

方式一，只给回跳地址：

```json
{
  "rawUrl": "https://bkjw.njust.edu.cn/login?ticket=ST-1234-abc"
}
```

`raw_url` 与 `rawUrl` 等价，两者同时出现时以 `rawUrl` 为准。服务端按 `&` 切分原始查询串，剔除 `ticket` 参数后的剩余地址即 `service`，不重新编码；`#` 之后的片段会被丢弃。

方式二，分别提供：

```json
{
  "ticket": "ST-1234-abc",
  "service": "https://bkjw.njust.edu.cn/login"
}
```

方式三，两者同时提供，用于一致性校验，`ticket` 或 `service` 与回跳地址不一致时返回 400。

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `ticket` | string | 条件必填 | 最长 512 字符 |
| `service` | string | 条件必填 | 最长 2048 字符，主机名必须命中 `cas.allowed_hosts` |
| `rawUrl` | string | 条件必填 | 最长 4096 字符，必须是 http 或 https 绝对地址，不得包含用户信息 |
| `raw_url` | string | 条件必填 | 同 `rawUrl` |
| `deviceId` | string | 否 | 设备标识，8 到 128 个字符，只允许字母、数字与 `.` `_` `:` `-` |
| `deviceName` | string | 否 | 设备名称，最长 64 个字符，超出部分截断 |
| `platform` | string | 否 | 平台标识，最长 32 个字符，超出部分截断 |
| `appVersion` | string | 否 | 应用版本，最长 32 个字符，超出部分截断 |

`service` 的主机名必须出现在运行期配置 `cas.allowed_hosts` 中，否则返回 400，用于防止开放重定向。

`deviceId`、`deviceName`、`platform`、`appVersion` 是可选设备登记字段，只由移动端或其他客户端在持有设备标识时上报。未提供 `deviceId` 时本次登录不登记设备；提供时登录成功后按 `(学号, deviceId)` 新增或更新一条设备记录，同时刷新 `lastSeenAt`。设备登记仅用于账号中心展示与问题排查，**不是认证因子，也不承担会话吊销职责**；`deviceId` 格式非法或登记写入失败时只记录告警并跳过登记，**不影响本次登录**。需要严格校验设备字段时使用独立的 `POST /api/user/devices`。

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...",
    "tokenType": "Bearer",
    "expiresAt": "2026-12-11T02:30:00Z",
    "isNewUser": true,
    "student": {
      "studentId": "202312345",
      "email": "202312345@njust.edu.cn",
      "emailVerified": false,
      "role": "student"
    },
    "accountCenterUrl": "https://auth2.njust.store/account",
    "casdoorAccessToken": "eyJhbGciOiJSUzI1NiIs...",
    "casdoorTokenType": "Bearer",
    "casdoorExpiresIn": 604800
  }
}
```

`casdoorAccessToken`、`casdoorTokenType`、`casdoorExpiresIn` 仅在首次建号且向账号中心换取成功时出现。换取失败只记录告警，不影响登录结果，调用方不得依赖这三个字段。

失败响应：

| 状态码 | `code` | 触发条件 |
|---|---|---|
| 400 | `invalid_request` | 请求体格式错误、缺少 ticket 或 service、service 非白名单、ticket 与回跳地址冲突、学号格式不正确 |
| 401 | `unauthorized` | 校园票据无效或已使用 |
| 409 | `conflict` | 该票据已被使用 |
| 429 | `rate_limited` | 同一 IP 每分钟超过 30 次 |
| 502 | `upstream_failed` | 学校 CAS 或账号中心不可用 |

### 4.2 GET /api/auth/login-url

生成账号中心授权地址。服务端同时登记一次性 `state`，有效期 10 分钟。

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "authorizeUrl": "https://auth2.njust.store/login/oauth/authorize?client_id=xxx&redirect_uri=http%3A%2F%2Flocalhost%3A8080%2Fapi%2Fauth%2Fcallback&response_type=code&scope=read&state=9f2c...",
    "expiresIn": 600
  }
}
```

调用方跳转到 `authorizeUrl` 完成授权。`state` 单次有效，重复使用同一个 `state` 会被判定为失效。

### 4.3 GET /api/auth/callback

账号中心回调地址，由本服务在生成授权地址时写入 `redirect_uri`。该接口不返回 JSON，一律 302 跳转到 `PUBLIC_BASE_URL/`。

成功时跳转参数带一次性换取码：

```
302 Location: https://verify.njust.store/?oauthCode=5f3a...
```

失败时跳转参数带错误提示：

```
302 Location: https://verify.njust.store/?oauthError=授权状态已失效，请重新发起登录
```

一次性换取码有效期 60 秒，单次有效。令牌本身不出现在跳转地址中。

触发 `oauthError` 的情形：账号中心返回 `error`、缺少 `state` 或 `code`、`state` 已失效或已使用、当前部署未启用账号中心登录、授权码换取失败。

### 4.4 POST /api/auth/oauth-exchange

用一次性换取码取回登录态。

请求体：

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `code` | string | 是 | 回调跳转地址中的 `oauthCode` 参数 |

```json
{
  "code": "5f3a..."
}
```

已绑定学号的账号，响应 `200`：

```json
{
  "ok": true,
  "data": {
    "token": "eyJhbGciOiJIUzI1NiIs...",
    "tokenType": "Bearer",
    "expiresAt": "2026-12-11T02:30:00Z",
    "pending": false,
    "student": {
      "studentId": "202312345",
      "email": "202312345@njust.edu.cn",
      "emailVerified": true,
      "role": "student"
    },
    "casdoorUser": "202312345",
    "accountCenterUrl": "https://auth2.njust.store/account"
  }
}
```

未绑定学号的账号，响应 `200`，`pending` 为 `true`，`student` 为 `null`：

```json
{
  "ok": true,
  "data": {
    "token": "eyJhbGciOiJIUzI1NiIs...",
    "tokenType": "Bearer",
    "expiresAt": "2026-12-11T02:30:00Z",
    "pending": true,
    "student": null,
    "casdoorUser": "wechat_abc123",
    "accountCenterUrl": "https://auth2.njust.store/account"
  }
}
```

`pending` 为 `true` 时，前端应引导用户进入补认证流程。

换取码无效、已使用、已过期时返回 400 与 `invalid_request`。

## 5. 用户接口

### 5.1 GET /api/user/profile

读取当前会话对应的档案。需要 Bearer 令牌。

已绑定学号的会话，响应 `200`：

```json
{
  "ok": true,
  "data": {
    "pending": false,
    "student": {
      "studentId": "202312345",
      "email": "202312345@njust.edu.cn",
      "emailVerified": true,
      "role": "student"
    },
    "casdoorUser": "202312345",
    "account": {
      "centerUrl": "https://auth2.njust.store/account",
      "casdoorUser": "202312345",
      "nickname": "张同学",
      "avatarUrl": "https://auth2.njust.store/avatar/202312345.png",
      "hasCustomPassword": true
    },
    "bindings": {
      "casBound": true,
      "emailBound": true
    }
  }
}
```

待补认证会话，响应 `200`，`student` 为 `null`：

```json
{
  "ok": true,
  "data": {
    "pending": true,
    "student": null,
    "casdoorUser": "wechat_abc123",
    "account": {
      "centerUrl": "https://auth2.njust.store/account",
      "casdoorUser": "wechat_abc123",
      "nickname": "",
      "avatarUrl": "",
      "hasCustomPassword": false
    },
    "bindings": {
      "casBound": false,
      "emailBound": false
    }
  }
}
```

| 字段 | 含义 |
|---|---|
| `pending` | 是否处于待补认证状态 |
| `student.role` | `student` 或 `admin`，由 `ADMIN_STUDENT_IDS` 判定 |
| `bindings.casBound` | 是否已通过校园票据记录过 CAS 账号 |
| `bindings.emailBound` | 是否已通过教育邮箱完成验证 |
| `account.centerUrl` | 账号中心账号页地址，用于微信与 QQ 绑定、找回密码 |
| `account.nickname` | 账号中心昵称，读取失败为空串 |
| `account.avatarUrl` | 账号中心头像地址，读取失败为空串 |
| `account.hasCustomPassword` | 是否已设置过站内密码，来源为账号中心属性 `has_custom_password` |

`account` 中的昵称与头像来自账号中心，缓存在进程内五分钟。账号中心不可用时该三项降级为空串与 `false`，其余字段照常返回，接口状态仍为 `200`。

失败响应：401 `unauthorized`（缺少或无效令牌）、404 `not_found`（令牌有效但档案不存在）。

### 5.2 POST /api/user/nickname

修改昵称并写回账号中心 `DisplayName`。昵称不落本地库，账号中心始终是唯一数据源。

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `nickname` | string | 是 | 去除首尾空格后长度 1 到 32 个字符，不允许控制字符 |

```json
{
  "nickname": "张同学"
}
```

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "nickname": "张同学",
    "synced": true
  }
}
```

`nickname` 为去除首尾空格后的实际保存值。写回成功后本地缓存立即失效，下一次读取档案返回新值。

失败响应：400 `invalid_request`（空值、超长、含控制字符）、401 `unauthorized`、502 `upstream_failed`（账号中心不可用）。写回失败时本地不保存，页面提示稍后重试。

### 5.3 GET /api/user/login-history

返回当前学号最近 10 条登录与认证事件，按时间倒序。待补认证会话没有学号，返回空数组。

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "items": [
      {
        "event": "oauth_login",
        "method": "账号中心",
        "clientIp": "10.0.0.8",
        "createdAt": "2026-12-10T16:00:00Z"
      },
      {
        "event": "campus_login",
        "method": "校园认证",
        "clientIp": "10.0.0.9",
        "createdAt": "2026-12-09T09:12:31Z"
      }
    ]
  }
}
```

| 字段 | 含义 |
|---|---|
| `event` | 审计事件名，只有 `campus_login`、`cas_ticket_bound`、`oauth_login`、`oauth_login_pending` 四类 |
| `method` | 由事件名映射的登录方式，`campus_login` 与 `cas_ticket_bound` 为「校园认证」，`oauth_login` 与 `oauth_login_pending` 为「账号中心」 |
| `clientIp` | 客户端地址，取自请求来源 |
| `createdAt` | 事件时间，RFC3339 |

空结果返回 `{"ok":true,"data":{"items":[]}}`，不返回 404。

失败响应：401 `unauthorized`。

### 5.4 POST /api/user/set-password

免旧密码为学生账号设置站内密码，写入账号中心。需要已绑定学号的会话。

通过 `POST /api/auth/campus-login` 静默建号的学生，初始密码是服务端生成的 32 位随机字符串，学生并不知晓，因此该接口不接受旧密码。密码写入走后账号中心管理接口，成功后写入账号中心属性 `has_custom_password` 为 `true`。

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `password` | string | 是 | 长度 8 到 72，不允许空白字符，必须同时包含字母与数字，不能与学号相同 |
| `confirmPassword` | string | 是 | 必须与 `password` 完全一致 |

```json
{
  "password": "Abcd1234",
  "confirmPassword": "Abcd1234"
}
```

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "passwordSet": true,
    "message": "站内密码已更新，可使用学号与密码登录账号中心"
  }
}
```

失败响应：400 `invalid_request`（两次输入不一致、长度、字符类型、含空白、与学号相同）、401 `unauthorized`、403 `verification_required`（待补认证会话）、429 `rate_limited`、502 `upstream_failed`（账号中心不可用）。

### 5.5 GET /api/user/devices

读取当前学号登记的设备列表，按 `lastSeenAt` 倒序。需要已绑定学号的会话，待补认证会话返回 403。

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "items": [
      {
        "id": "9f2c4a1e8b7d4c6f9a0b1c2d3e4f5a6b",
        "deviceId": "campus-device-0001",
        "deviceName": "Xiaomi 14",
        "platform": "android",
        "appVersion": "2.1.0",
        "createdAt": "2026-12-10T16:00:00Z",
        "lastSeenAt": "2026-12-11T02:30:00Z"
      }
    ]
  }
}
```

| 字段 | 类型 | 含义 |
|---|---|---|
| `id` | string | 设备记录标识，服务端生成，删除时使用 |
| `deviceId` | string | 客户端生成的设备标识，同一设备重复上报时保持不变 |
| `deviceName` | string | 设备名称，最长 64 个字符 |
| `platform` | string | 平台标识，最长 32 个字符 |
| `appVersion` | string | 应用版本，最长 32 个字符 |
| `createdAt` | string | 首次登记时间，RFC3339 |
| `lastSeenAt` | string | 最近上报时间，RFC3339 |

空结果返回 `{"ok":true,"data":{"items":[]}}`，不返回 404。设备记录只用于展示与排查，不是认证因子，删除设备不会使任何登录态失效。

失败响应：401 `unauthorized`（缺少或无效令牌）、403 `verification_required`（待补认证会话）、500 `internal_error`。

### 5.6 POST /api/user/devices

登记或更新当前学号的一台设备，按 `(学号, deviceId)` 幂等：同一设备重复上报只更新展示字段与 `lastSeenAt`，记录 `id` 与 `createdAt` 保持不变。

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `deviceId` | string | 是 | 8 到 128 个字符，只允许字母、数字与 `.` `_` `:` `-` |
| `deviceName` | string | 否 | 最长 64 个字符，超出部分截断 |
| `platform` | string | 否 | 最长 32 个字符，超出部分截断 |
| `appVersion` | string | 否 | 最长 32 个字符，超出部分截断 |

```json
{
  "deviceId": "campus-device-0001",
  "deviceName": "Xiaomi 14",
  "platform": "android",
  "appVersion": "2.1.0"
}
```

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "device": {
      "id": "9f2c4a1e8b7d4c6f9a0b1c2d3e4f5a6b",
      "deviceId": "campus-device-0001",
      "deviceName": "Xiaomi 14",
      "platform": "android",
      "appVersion": "2.1.0",
      "createdAt": "2026-12-10T16:00:00Z",
      "lastSeenAt": "2026-12-11T02:30:00Z"
    }
  }
}
```

失败响应：400 `invalid_request`（缺少 deviceId、长度或字符集非法）、401 `unauthorized`、403 `verification_required`（待补认证会话）、500 `internal_error`。

### 5.7 DELETE /api/user/devices/:id

删除当前学号名下的一台设备记录。路径参数 `id` 是设备记录标识，不是 `deviceId`。只能删除本人的设备，删除他人或不存在的记录均返回 404。

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "deleted": true
  }
}
```

失败响应：401 `unauthorized`、403 `verification_required`（待补认证会话）、404 `not_found`（记录不存在或不属于当前学号）、500 `internal_error`。

## 6. 补认证接口

补认证用于把账号中心账号（微信、QQ 登录来源）与学号建立绑定。两个通道任选其一，绑定成功后服务端会回写账号中心：`Tag` 置为 `verified_student`，`IsVerified` 置为真，`Properties["student_id"]` 写入学号。回写失败只记录告警，接口返回的 `casdoorSynced` 为 `false`。

### 6.1 POST /api/verify/cas/ticket

用校园票据补认证。请求体与 `POST /api/auth/campus-login` 完全一致，`ticket`、`service`、`rawUrl`、`raw_url` 四条规则相同。

已绑定会话调用时，票据对应的学号必须与当前令牌中的学号一致，否则返回 403。

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "token": "eyJhbGciOiJIUzI1NiIs...",
    "tokenType": "Bearer",
    "expiresAt": "2026-12-11T02:30:00Z",
    "student": {
      "studentId": "202312345",
      "email": "202312345@njust.edu.cn",
      "emailVerified": false,
      "role": "student"
    },
    "casdoorSynced": true,
    "isNewUser": false
  }
}
```

补认证会改变会话身份，调用方必须用响应中的 `token` 覆盖本地旧令牌，否则后续请求仍按旧角色处理。

失败响应：

| 状态码 | `code` | 触发条件 |
|---|---|---|
| 400 | `invalid_request` | 请求体格式错误、service 非白名单、学号格式不正确 |
| 401 | `unauthorized` | 缺少令牌、令牌无效、校园票据无效或已使用 |
| 403 | `forbidden` | 票据学号与当前登录账号不一致 |
| 409 | `conflict` | 票据已被使用，或账号中心账号已绑定其他学号 |
| 429 | `rate_limited` | 同一 IP 每分钟超过 30 次 |
| 502 | `upstream_failed` | 学校 CAS 不可用 |

### 6.2 POST /api/verify/email/send

向学生教育邮箱发送 6 位数字验证码。

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `studentId` | string | 待补认证会话必填 | 4 到 32 位字母或数字；已绑定会话可不填，填了必须与令牌中的学号一致 |
| `email` | string | 否 | 省略时按 `学号 + email.allowed_suffix` 生成 |

邮箱必须满足三条：后缀命中 `email.allowed_suffix`，账号部分与学号一致（忽略大小写），整体能通过邮件地址解析。这只允许发送到本人教育邮箱。

```json
{
  "studentId": "202312345"
}
```

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "expiresIn": 600,
    "email": "2***@njust.edu.cn"
  }
}
```

`email` 为脱敏展示，首位字符加 `***` 加域名。验证码本身不会出现在响应中。

失败响应：400 `invalid_request`（学号缺失或格式错误、邮箱与学号不一致、非教育邮箱）、401 `unauthorized`、429 `rate_limited`（冷却中或超每小时 5 次，带 `Retry-After`）、500 `internal_error`、502 `upstream_failed`（发信失败）。

### 6.3 POST /api/verify/email/confirm

校验验证码。校验通过后，待补认证会话完成学号绑定并升级为正式会话，已绑定会话只更新邮箱验证状态。

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `code` | string | 是 | 6 位数字 |
| `studentId` | string | 待补认证会话必填 | 规则同 6.2 |

```json
{
  "code": "482913",
  "studentId": "202312345"
}
```

已绑定会话的成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "emailVerified": true,
    "email": "2***@njust.edu.cn",
    "casdoorSynced": true
  }
}
```

待补认证会话绑定成功后的响应 `200`，额外带升级后的令牌与档案：

```json
{
  "ok": true,
  "data": {
    "emailVerified": true,
    "email": "2***@njust.edu.cn",
    "casdoorSynced": true,
    "token": "eyJhbGciOiJIUzI1NiIs...",
    "tokenType": "Bearer",
    "expiresAt": "2026-12-11T02:30:00Z",
    "student": {
      "studentId": "202312345",
      "email": "202312345@njust.edu.cn",
      "emailVerified": true,
      "role": "student"
    }
  }
}
```

`token` 出现即表示会话已升级，调用方必须覆盖本地旧令牌。

失败响应：

| 状态码 | `code` | 触发条件 |
|---|---|---|
| 400 | `invalid_request` | 验证码非 6 位数字、验证码不正确、验证码已使用、验证码已过期、未先获取验证码、学号缺失或与登录账号不一致 |
| 401 | `unauthorized` | 缺少令牌，或待补认证会话缺少账号中心账号声明 |
| 409 | `conflict` | 账号中心账号已绑定其他学号 |
| 429 | `rate_limited` | 校验次数达到 `auth.email_code_max_attempts` |
| 500 | `internal_error` | 内部错误 |

验证码通过 `SHA256(code|学号|用途)` 存储，校验使用常时间比较，校验成功后立即标记已消费。

## 6.4 SSO 一次性票据（第三方 WebView 免登）

用于“App 已登录梨课程云端账号 → 打开第三方 WebView 时静默登录”。ticket 只返回给 App 一次，服务端只存 SHA-256 哈希；第三方凭 `client_secret` 在服务端核验，禁止把 secret 放进浏览器。

配置（`SSO_CLIENTS`）：

```text
clientId|clientSecret|显示名|https://service.example/sso?ticket={ticket}
```

多个客户端用英文逗号分隔；secret 至少 16 字符。`{ticket}` 会被替换为 URL 编码后的票据。`SSO_TICKET_TTL_SECONDS` 默认 60 秒（30–300）。

### 6.4.1 POST /api/auth/sso/ticket

鉴权：Bearer，且已绑定学号（student；pending 返回 403）。

请求：

```json
{"clientId": "canteen"}
```

响应 200：

```json
{
  "ok": true,
  "data": {
    "ticket": "opaque-ticket",
    "clientId": "canteen",
    "name": "食堂评价",
    "expiresAt": "2026-12-11T13:00:00Z",
    "redirectUrl": "https://canteen.example/?ticket=opaque-ticket#/"
  }
}
```

错误：400 未配置的 client、503 `sso_not_configured`、429 限流。

### 6.4.2 GET /api/auth/sso/clients

鉴权：Bearer + student。返回已配置服务列表，**不含 secret**：

```json
{"ok":true,"data":{"items":[{"id":"canteen","name":"食堂评价","hasRedirectUrl":true}]}}
```

### 6.4.3 POST /api/auth/sso/exchange

鉴权：无（服务端到服务端），必须提供 `client_id` + `client_secret`。

请求（兼容 canteen-review 既有契约）：

```json
{"ticket":"opaque-ticket","client_id":"canteen","client_secret":"..."}
```

响应 200：

```json
{
  "ok": true,
  "data": {
    "user_id": "HMAC-SHA256 稳定标识（不是学号明文）",
    "student_id": "2026000001",
    "nickname": "",
    "verified": true,
    "tag": "verified_student"
  }
}
```

错误：400 缺字段；401 `invalid_client` / `ticket_invalid`（无效、过期、重放）；429 限流；503 未配置。

安全约定：

- ticket 单次使用、绑定学号 + clientId、默认 60 秒过期；重放返回 401。
- `user_id` 是 HMAC 稳定标识，第三方可把它当主键；`student_id` 仅在受信服务端返回。
- 票据、secret 不写日志；票据明文不落库。
- App 打开 WebView 时把 ticket 放 URL，第三方前端应立即换取自己的会话并从地址栏移除 ticket。

## 7. 管理接口

以下接口要求令牌 `role` 为 `admin`。角色由学号是否出现在 `.env` 的 `ADMIN_STUDENT_IDS` 决定，签发令牌时写入，运行期修改该配置需要重启。

### 7.1 GET /api/admin/settings

读取全部运行期配置。密钥类字段返回脱敏值。

```json
{
  "ok": true,
  "data": {
    "items": [
      {
        "key": "auth.email_code_cooldown_seconds",
        "value": "60",
        "secret": false,
        "updatedAt": "2026-12-10T06:00:00Z"
      },
      {
        "key": "smtp.password",
        "value": "******",
        "secret": true,
        "updatedAt": "2026-12-10T06:00:00Z"
      }
    ],
    "editableKeys": [
      "auth.email_code_cooldown_seconds",
      "auth.email_code_max_attempts",
      "auth.email_code_ttl_minutes",
      "auth.session_ttl_hours",
      "cas.allowed_hosts",
      "cas.base_url",
      "email.allowed_suffix",
      "security.ticket_retention_hours",
      "smtp.from",
      "smtp.host",
      "smtp.mock_enabled",
      "smtp.password",
      "smtp.port",
      "smtp.username"
    ]
  }
}
```

`items` 是按 `key` 升序排列的数组。`secret` 为 `true` 时 `value` 恒为 `******`。

### 7.2 PUT /api/admin/settings

批量热更新配置，写库后立即失效缓存，不需要重启。

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `items` | object | 是 | 键为配置键，值为字符串；单次最多 32 项 |

```json
{
  "items": {
    "smtp.mock_enabled": "true",
    "auth.session_ttl_hours": "24"
  }
}
```

成功响应 `200`，返回更新后的完整配置与本次更新的键：

```json
{
  "ok": true,
  "data": {
    "items": [],
    "updated": [
      "auth.session_ttl_hours",
      "smtp.mock_enabled"
    ]
  }
}
```

`smtp.password` 属于密钥类字段，提交空字符串表示保持原值，不会清空。

配置值校验规则：

| 配置键 | 允许值 |
|---|---|
| `cas.base_url` | 合法的 http 或 https 地址 |
| `cas.allowed_hosts` | 逗号分隔的主机名，至少一个，最多 32 个，不带协议与端口，必须含点号 |
| `email.allowed_suffix` | 以 `@` 开头，不含空格与斜杠 |
| `smtp.port` | 1 到 65535 的整数 |
| `smtp.host` | 不含空格与斜杠 |
| `smtp.username` | 不含空格与斜杠 |
| `smtp.from` | 非空 |
| `smtp.password` | 非空，空字符串表示保持原值 |
| `smtp.mock_enabled` | `true` 或 `false` |
| `auth.session_ttl_hours` | 1 到 720 的整数 |
| `auth.email_code_ttl_minutes` | 1 到 120 的整数 |
| `auth.email_code_max_attempts` | 1 到 20 的整数 |
| `auth.email_code_cooldown_seconds` | 0 到 3600 的整数 |
| `security.ticket_retention_hours` | 1 到 720 的整数 |

所有值最长 512 字符，不允许包含控制字符。失败响应统一为 400 与 `invalid_request`，`message` 指明具体原因，例如 `不支持修改的配置项: xxx`、`smtp.port 必须是 1 到 65535 之间的整数`。

### 7.3 GET /api/admin/settings/catalog

返回配置项的中文名称与分组，供后台渲染表单。

```json
{
  "ok": true,
  "data": {
    "catalog": [
      {
        "key": "cas.base_url",
        "label": "统一身份认证地址",
        "group": "学校 CAS"
      },
      {
        "key": "smtp.mock_enabled",
        "label": "Mock 发信（调试）",
        "group": "SMTP"
      }
    ]
  }
}
```

分组取值：`学校 CAS`、`邮箱验证`、`SMTP`、`会话`、`安全`。

### 7.4 POST /api/admin/settings/smtp-test

使用当前运行期配置发送一封测试邮件。

| 字段 | 类型 | 必填 | 约束 |
|---|---|---|---|
| `to` | string | 是 | 必须是合法邮件地址 |

```json
{
  "to": "noreply@njust.store"
}
```

成功响应 `200`：

```json
{
  "ok": true,
  "data": {
    "sent": true,
    "mock": false,
    "latencyMs": 412
  }
}
```

`mock` 为 `true` 表示当前处于 Mock 模式，只写日志不连接 SMTP 服务器。

失败响应：400 `invalid_request`（收件人为空或格式错误）、502 `upstream_failed`（发送失败，含服务器不可达与授权码错误）。

### 7.5 GET /api/admin/overview

返回后台概览数据。

```json
{
  "ok": true,
  "data": {
    "students": 128,
    "events24h": 46,
    "uptimeSeconds": 3600,
    "recentAudits": [
      {
        "id": 46,
        "event": "email_bound",
        "studentId": "202312345",
        "clientIp": "10.0.0.8",
        "detail": "email=2***@njust.edu.cn",
        "createdAt": "2026-12-10T06:20:00Z"
      }
    ],
    "config": {
      "casBaseUrl": "https://ids.njust.edu.cn/authserver",
      "allowedHosts": [
        "bkjw.njust.edu.cn",
        "ehall2.njust.edu.cn"
      ],
      "emailSuffix": "@njust.edu.cn",
      "smtpHost": "smtp.exmail.qq.com",
      "smtpPort": 465,
      "smtpUsername": "noreply@njust.store",
      "smtpPassword": "true",
      "smtpMock": false,
      "sessionHours": 12,
      "codeTtlMinute": 10
    }
  }
}
```

`config.smtpPassword` 是布尔值的字符串形式，表示是否已配置授权码，不返回明文。`recentAudits` 按 id 倒序，最多 20 条。

审计事件名取值：`campus_login`、`campus_login_invalid_ticket`、`password_set`、`email_code_sent`、`email_code_mismatch`、`email_verified`、`email_bound`、`email_bind_conflict`、`cas_ticket_invalid`、`cas_ticket_mismatch`、`cas_ticket_conflict`、`cas_ticket_bound`、`oauth_callback`、`oauth_login`、`oauth_login_pending`、`settings_updated`、`smtp_test`、`smtp_test_failed`。

## 8. 配置项默认值

启动时若 `system_settings` 中缺少某个键，按下列默认值写入，已有值不会被覆盖。前六项取自 `.env`，其余为固定默认值。

| 配置键 | 默认值 | 来源 |
|---|---|---|
| `cas.base_url` | `https://ids.njust.edu.cn/authserver` | `CAS_BASE_URL` |
| `cas.allowed_hosts` | `bkjw.njust.edu.cn,ehall2.njust.edu.cn` | `ALLOWED_CAS_HOSTS` |
| `email.allowed_suffix` | `@njust.edu.cn` | `ALLOWED_EMAIL_SUFFIX` |
| `smtp.host` | 空 | `SMTP_HOST` |
| `smtp.port` | `465` | `SMTP_PORT` |
| `smtp.username` | 空 | `SMTP_USER` |
| `smtp.password` | 空 | `SMTP_PASS` |
| `smtp.from` | 空 | `SMTP_FROM` |
| `smtp.mock_enabled` | `false` | 固定 |
| `auth.session_ttl_hours` | `12` | 固定 |
| `auth.email_code_ttl_minutes` | `10` | 固定 |
| `auth.email_code_max_attempts` | `5` | 固定 |
| `auth.email_code_cooldown_seconds` | `60` | 固定 |
| `security.ticket_retention_hours` | `72` | 固定 |

## 9. 调用示例

### 9.1 校园票据直登

```bash
curl -s http://localhost:8080/api/auth/campus-login \
  -H 'Content-Type: application/json' \
  -d '{"rawUrl":"https://bkjw.njust.edu.cn/login?ticket=ST-1234-abc"}'
```

### 9.2 读取档案

```bash
curl -s http://localhost:8080/api/user/profile \
  -H "Authorization: Bearer $TOKEN"
```

### 9.3 账号中心登录

```bash
# 1 取授权地址
curl -s http://localhost:8080/api/auth/login-url

# 2 浏览器访问返回的 authorizeUrl，完成后回调地址带 oauthCode

# 3 用换取码取回令牌
curl -s http://localhost:8080/api/auth/oauth-exchange \
  -H 'Content-Type: application/json' \
  -d '{"code":"<oauthCode>"}'
```

### 9.4 邮箱补认证

```bash
# 1 发送验证码
curl -s http://localhost:8080/api/verify/email/send \
  -H "Authorization: Bearer $PENDING_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"studentId":"202312345"}'

# 2 提交验证码
curl -s http://localhost:8080/api/verify/email/confirm \
  -H "Authorization: Bearer $PENDING_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"code":"482913","studentId":"202312345"}'
```

### 9.5 更新配置

```bash
curl -s -X PUT http://localhost:8080/api/admin/settings \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"items":{"smtp.mock_enabled":"true"}}'
```

## 10. 联调脚本

`scripts/integration_test.sh` 用独立端口与临时数据库启动真实进程，覆盖本文档描述的全部接口，包含正向用例与反向用例，共 68 项检查。脚本会先构建可执行文件，再构造三个角色的测试令牌，跑完后清理临时数据。

```bash
bash scripts/integration_test.sh
PORT=18099 bash scripts/integration_test.sh
```

脚本约束：

1. 不修改 `env/.env`，所有引导配置通过环境变量覆盖。
2. 数据库与日志落在 `.itest-work/` 目录，退出时删除。
3. 涉及学校 CAS 与账号中心的用例只发只读请求，不写入任何账号数据。
4. 邮箱验证码用例通过改写测试库中的验证码哈希构造已知验证码，不依赖真实投递。
5. 写入账号中心密码的用例按只读约定跳过。

失败时脚本以非零状态退出，并列出失败项与响应片段。
