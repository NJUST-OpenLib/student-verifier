# Student Verifier 部署说明

本文描述单台 Linux 主机上的部署方式。目标形态为：systemd 托管 Go 静态二进制，Caddy 终止 TLS 并反向代理到 127.0.0.1:8080，SQLite 单文件保存数据。

## 1. 部署前提

1. 目标主机操作系统为 Linux，CPU 架构为 x86_64（amd64）或 arm64。
2. 目标主机已安装 systemd，且 systemctl 可用。
3. 目标主机已安装 Caddy，版本需支持 `log_skip` 指令。
4. 已准备域名，该域名已完成 ICP 备案，且 A 记录或 AAAA 记录已解析到该主机。
5. 该服务为单进程单端口结构：前端页面 `web/index.html` 已通过 go:embed 内嵌进二进制，进程只监听一个 HTTP 端口（默认 8080）。因此不需要额外的 nginx、静态站点服务或独立的静态文件目录。反向代理只需转发到该端口。
6. 运行账户需要对 SQLite 文件所在目录有写权限。SQLite 在该目录下同时产生 `student_verifier.db`、`student_verifier.db-wal`、`student_verifier.db-shm` 三个文件，目录只读会导致数据库打开失败或运行期报错。
7. 进程支持 `SIGINT` 与 `SIGTERM` 优雅停机：收到信号后先停止接收新请求，等待在途请求最多 15 秒，再关闭数据库。systemd 的 `TimeoutStopSec` 应大于该值。
8. 页面在浏览器侧从两个外部地址加载脚本：`https://cdn.tailwindcss.com` 与 `https://cdn.jsdelivr.net/npm/vue@3.5.13/dist/vue.global.prod.js`。这两个地址由访问页面的客户端访问，不由服务端访问。因此在访问端无法连接公网的环境中（例如纯内网部署），页面样式与交互会失效。此时需先把这两个脚本镜像到内网可访问的位置，修改 `web/index.html` 中对应的 script 地址，再重新构建二进制。该限制不影响服务端启动与 `/healthz` 检查。

## 2. 构建产物

在开发机上执行以下命令交叉编译。三条命令均使用纯 Go 的 SQLite 驱动，`CGO_ENABLED=0` 可正常构建，产物为静态二进制。输出路径统一为 `bin/student-verifier`。

Linux x86_64：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.version=0.4.0" \
  -o bin/student-verifier .
```

Linux arm64：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath \
  -ldflags "-s -w -X main.version=0.4.0" \
  -o bin/student-verifier .
```

本机平台（用于本地验证）：

```bash
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X main.version=0.4.0" \
  -o bin/student-verifier .
```

说明：

1. `<版本号>` 替换为本次发布的版本，写入 `main.version`，运行期由 `/healthz` 与页面角标读取。
2. `-trimpath` 去除编译机路径，保证二进制可复现。
3. `-s -w` 去除符号表与调试信息，减小体积。
4. 在 Windows 上执行本机平台命令时，Go 会为输出文件补上 `.exe` 扩展名，实际文件为 `bin/student-verifier.exe`。

## 3. 首次安装

以下步骤以 root 身份执行。

1. 创建系统用户与用户组。该用户不设可登录 shell，仅用于运行服务。

   ```bash
   useradd --system --user-group --home-dir /opt/student-verifier \
     --shell /usr/sbin/nologin student-verifier
   ```

2. 创建目录与权限。程序目录归 root 所有，服务账户只读取；数据目录归服务账户所有并可写；配置目录归 root 所有，组内可读。

   ```bash
   install -d -o root -g root -m 0755 /opt/student-verifier
   install -d -o root -g root -m 0755 /opt/student-verifier/deploy
   install -d -o student-verifier -g student-verifier -m 0750 /var/lib/student-verifier
   install -d -o root -g student-verifier -m 0750 /etc/student-verifier
   install -d -o caddy -g caddy -m 0750 /var/log/caddy
   ```

3. 上传二进制。将构建产物上传到主机后安装为可执行文件，属主为 root，权限 0755。

   ```bash
   install -o root -g root -m 0755 student-verifier /opt/student-verifier/student-verifier
   ```

   同时把本目录下的 `README.md` 安装到 `/opt/student-verifier/deploy/README.md`，systemd 单元的 `Documentation` 字段会引用该路径。

   ```bash
   install -o root -g root -m 0644 README.md /opt/student-verifier/deploy/README.md
   ```

4. 放置环境文件。写入 `/etc/student-verifier/env`，属主为 root，属组为 student-verifier，权限 0640。

   ```bash
   install -o root -g student-verifier -m 0640 /dev/null /etc/student-verifier/env
   ```

   文件内容与字段含义见本节末尾的环境文件字段说明。写入后按下节确认 `SQLITE_PATH` 指向 `/var/lib/student-verifier/student_verifier.db`。

5. 安装 systemd 单元。将 `student-verifier.service` 复制到 `/etc/systemd/system/`，重载配置并设置为开机自启。

   ```bash
   install -o root -g root -m 0644 student-verifier.service /etc/systemd/system/student-verifier.service
   systemctl daemon-reload
   systemctl enable student-verifier
   ```

6. 启动服务并查看启动日志。

   ```bash
   systemctl start student-verifier
   journalctl -u student-verifier -n 50 --no-pager
   ```

7. 验证健康检查接口。返回 `{"ok":true,...}` 表示进程与数据库均正常。

   ```bash
   curl http://127.0.0.1:8080/healthz
   ```

   若返回 503，说明数据库不可用，检查 `SQLITE_PATH` 指向的目录是否存在且对服务账户可写。

### 关于环境文件位置的两种选择

程序启动时按顺序查找工作目录下的 `.env` 与 `env/.env`，先命中者生效。systemd 单元的工作目录为 `/opt/student-verifier`，因此存在两种可行做法。

1. 使用 `EnvironmentFile=/etc/student-verifier/env`（本文默认做法）。配置文件位于 `/etc` 下，权限独立于程序目录，升级二进制时不受影响。推荐采用该做法。
2. 把配置写在 `/opt/student-verifier/.env`，同时从单元中删除 `EnvironmentFile` 行，并保证该文件对服务账户可读（例如 `chown root:student-verifier` 与 `chmod 0640`）。

两种做法不要同时使用。若两者并存，`EnvironmentFile` 的变量先注入进程环境，而后端加载 `.env` 时不会覆盖已存在的进程环境变量，最终以 `EnvironmentFile` 的值为准，容易造成误判。

### 环境文件字段

以下字段写入 `/etc/student-verifier/env`，每行一个 `键=值`，不加引号的行不要包含空格。`CASDOOR_CERTIFICATE` 因含换行必须使用双引号并用 `\n` 表示换行。

| 字段 | 示例值 | 说明 |
| --- | --- | --- |
| `APP_ENV` | `production` | 运行环境。设为 production 时 `SESSION_SECRET` 为必填项，缺失将拒绝启动 |
| `PORT` | `8080` | HTTP 监听端口，默认只绑定本机回环地址，由反向代理访问 |
| `LISTEN_HOST` | `127.0.0.1` | 可选。HTTP 监听地址，默认 `127.0.0.1`；只接受 IP 字面量。仅在需要监听其它网卡时才修改，通常不要改 |
| `PUBLIC_BASE_URL` | `https://accounts.example.com` | 对外访问基地址，必须与 Caddyfile 中的站点域名一致，含协议 |
| `ALLOWED_ORIGINS` | `https://course.njust.store` | 可选。浏览器跨域允许来源，逗号分隔，只写 `scheme://host[:port]`；不填时只放行 `PUBLIC_BASE_URL` 自身，该值总会被自动补入。不接受路径与通配符 |
| `SQLITE_PATH` | `/var/lib/student-verifier/student_verifier.db` | SQLite 文件绝对路径，同目录会产生 `-wal` 与 `-shm` 文件 |
| `LOG_LEVEL` | `info` | 日志级别，可选 debug、info、warn、error |
| `SESSION_SECRET` | `openssl rand -hex 32` 的输出 | 会话令牌签名密钥，不少于 32 字节的随机字符串，生成命令为 `openssl rand -hex 32` |
| `ADMIN_STUDENT_IDS` | `2026000001,2026000002` | 管理员学号列表，逗号分隔，命中者登录后获得后台管理权限 |
| `CASDOOR_ENDPOINT` | `https://auth2.njust.store` | 账号中心地址，含协议，不带结尾斜杠 |
| `CASDOOR_CLIENT_ID` | `407ce655435bcc16e61f` | 账号中心应用的客户端标识 |
| `CASDOOR_CLIENT_SECRET` | `请填写客户端密钥` | 账号中心应用的客户端密钥 |
| `CASDOOR_ORGANIZATION_NAME` | `njust-group` | 该 clientId 对应应用所属的组织名。必须与账号中心里的实际值一致，填错会让所有 OpenAPI 调用落到其他组织并被授权层拒绝 |
| `CASDOOR_APPLICATION_NAME` | `application_bf6a0n` | 该 clientId 对应的应用名。注意 Casdoor 可能把应用自动命名为 `application_` 加随机后缀，不要凭印象填写 |
| `CASDOOR_CERTIFICATE` | `"-----BEGIN CERTIFICATE-----\n...\n-----END CERTIFICATE-----"` | 账号中心证书 PEM，必填，用于本地校验访问令牌签名。填写时换行需写成 `\n`，整个值用双引号包裹，不要写成多行。可从账号中心证书页面或 `{CASDOOR_ENDPOINT}/.well-known/jwks` 获取 |

环境文件示例：

```bash
APP_ENV=production
PORT=8080
LISTEN_HOST=127.0.0.1
PUBLIC_BASE_URL=https://accounts.example.com
ALLOWED_ORIGINS=https://course.njust.store
SQLITE_PATH=/var/lib/student-verifier/student_verifier.db
LOG_LEVEL=info
SESSION_SECRET=替换为 openssl rand -hex 32 的输出
ADMIN_STUDENT_IDS=2026000001
CASDOOR_ENDPOINT=https://auth2.njust.store
CASDOOR_CLIENT_ID=407ce655435bcc16e61f
CASDOOR_CLIENT_SECRET=替换为客户端密钥
CASDOOR_ORGANIZATION_NAME=替换为该应用所属组织名
CASDOOR_APPLICATION_NAME=替换为该 clientId 对应的应用名
CASDOOR_CERTIFICATE="-----BEGIN CERTIFICATE-----\n替换为证书内容\n-----END CERTIFICATE-----"
```

## 4. 反向代理

1. 将 `Caddyfile.example` 上传到主机，安装为 `/etc/caddy/Caddyfile`。若该主机已有 Caddy 站点配置，先备份原文件，并把本示例中的站点块并入现有配置。

   ```bash
   install -o root -g root -m 0644 Caddyfile.example /etc/caddy/Caddyfile
   ```

2. 编辑 `/etc/caddy/Caddyfile`。将站点地址改为该服务的真实域名，并确认该域名与后端环境变量 `PUBLIC_BASE_URL` 完全一致（含 `https://` 协议前缀）。两者不一致时，账号中心 OAuth 回调地址会拼错，登录回调返回地址不匹配错误。
3. 确认 `/var/log/caddy` 目录存在且属主为 caddy 用户，`Caddyfile` 中访问日志指向 `/var/log/caddy/student-verifier.log`。
4. 校验配置语法并重载 Caddy。

   ```bash
   caddy validate --config /etc/caddy/Caddyfile
   systemctl reload caddy
   ```

5. 重载后通过公网域名验证。

   ```bash
   curl -I https://accounts.example.com/healthz
   ```

Caddy 自身负责申请与续期 TLS 证书，不需要额外配置证书路径。若该主机 80 端口与 443 端口被占用或前方存在其他负载均衡，需在 Caddy 配置中改用对应的监听方式。

## 5. 运维

### 5.1 升级

1. 记录当前版本：`curl -s http://127.0.0.1:8080/healthz`。
2. 上传新二进制到临时路径，例如 `/tmp/student-verifier.new`。
3. 停止服务：`systemctl stop student-verifier`。
4. 替换二进制并恢复权限：`install -o root -g root -m 0755 /tmp/student-verifier.new /opt/student-verifier/student-verifier`。
5. 启动服务：`systemctl start student-verifier`。
6. 查看日志与健康检查，确认版本号已变化：`journalctl -u student-verifier -n 50 --no-pager`。

也可以在替换二进制后直接执行 `systemctl restart student-verifier`，该命令等价于停止后启动，停机期间服务不可用。

### 5.2 查看日志

```bash
journalctl -u student-verifier -f
```

按时间段查看：`journalctl -u student-verifier --since "2026-12-10 09:00" --until "2026-12-10 10:00"`。Caddy 的访问日志位于 `/var/log/caddy/student-verifier.log`，格式为 json。

### 5.3 备份

SQLite 在运行期使用 WAL 日志，备份必须包含 `student_verifier.db` 同目录下的 `-wal` 与 `-shm` 文件，或改用 SQLite 自身的备份命令。

方式一，停止服务后复制文件：

```bash
systemctl stop student-verifier
cp /var/lib/student-verifier/student_verifier.db* /var/backups/student-verifier/
systemctl start student-verifier
```

方式二，运行期在线备份，不停服务：

```bash
sqlite3 /var/lib/student-verifier/student_verifier.db ".backup '/var/backups/student-verifier-$(date +%F).db'"
```

方式二生成的单文件已包含 WAL 中已提交的数据，可直接用于恢复。恢复时须停止服务，替换数据库文件后重新启动。

### 5.4 排障清单

1. 服务起不来：先看 `journalctl -u student-verifier -n 100 --no-pager`。若提示读取配置失败，检查 `EnvironmentFile` 指向的文件是否存在、是否对 student-verifier 组可读（`0640` 与 `root:student-verifier`）。若提示 `SESSION_SECRET` 缺失或长度不足，检查环境文件中该字段是否已填写且不少于 32 字节。
2. 启动时报权限错误：确认 `/var/lib/student-verifier` 属主为 `student-verifier`，且 systemd 单元的 `ReadWritePaths` 与实际 `SQLITE_PATH` 目录一致。单元启用了 `ProtectSystem=strict`，未放行的路径一律只读。
3. `/healthz` 返回 503：数据库不可用。检查 SQLite 目录的写权限与磁盘剩余空间，并确认该目录下能创建 `-wal` 与 `-shm` 文件。
4. 登录后回调失败或提示地址不匹配：核对 `PUBLIC_BASE_URL` 与 Caddyfile 中的站点域名是否完全一致（含协议），并核对账号中心应用的回调地址是否指向该域名。
5. 反向代理返回 502：确认服务进程已启动且监听 `127.0.0.1:8080`，可用 `curl http://127.0.0.1:8080/healthz` 在本机直接验证。
6. 停止服务时间过长：`SIGTERM` 后进程最多等待 15 秒处理在途请求，单元设置的 `TimeoutStopSec=30` 已覆盖该窗口。若日志出现优雅停机超时，说明存在长链接或阻塞请求。
