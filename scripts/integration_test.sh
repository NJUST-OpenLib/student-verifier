#!/usr/bin/env bash
# student-verifier 接口联调脚本。
#
# 行为：用独立端口、独立临时数据库启动一个真实进程，逐个调用 16 个接口，
# 覆盖正向用例与反向用例，最后输出结果表。
#
# 约束：
# 1. 不修改 env/.env，所有引导配置通过环境变量覆盖。
# 2. 数据库落在临时目录，退出时删除。
# 3. 涉及学校系统与账号中心的用例只做只读请求，不写入任何账号数据。
# 4. 邮箱验证码用例通过改写测试库中的验证码哈希构造已知验证码，不依赖真实投递。
#
# 用法：
#   bash scripts/integration_test.sh
#   PORT=18099 bash scripts/integration_test.sh
set -u

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT_DIR" || exit 1

PORT=${PORT:-18099}
BASE="http://127.0.0.1:$PORT"
# 固定测试密钥，只用于本次联调签发的临时令牌。
TEST_SECRET="itest-secret-0000000000000000000000000000000000000000000000000000"
TEST_ADMIN="90000001"
TEST_STUDENT="202312345"
TEST_PENDING_USER="itest-pending-user"

WORK_DIR="$ROOT_DIR/.itest-work"
if [ -d "$WORK_DIR" ]; then
  find "$WORK_DIR" -mindepth 1 -delete 2>/dev/null
fi
mkdir -p "$WORK_DIR"
DB="$WORK_DIR/itest.db"
LOG="$WORK_DIR/server.log"
BODY="$WORK_DIR/body.json"
HEADERS="$WORK_DIR/headers.txt"
RESULTS="$WORK_DIR/results.tsv"
: >"$RESULTS"

PYTHON=$(command -v python || command -v python3 || true)

PASS=0
FAIL=0
SKIP=0
SERVER_PID=""

cleanup() {
  if [ -n "$SERVER_PID" ]; then
    kill "$SERVER_PID" 2>/dev/null
    wait "$SERVER_PID" 2>/dev/null
  fi
  if [ -n "$PYTHON" ]; then
    "$PYTHON" -c 'import shutil,sys; shutil.rmtree(sys.argv[1], ignore_errors=True)' "$WORK_DIR" 2>/dev/null
  fi
}
trap cleanup EXIT

# ---------------------------------------------------------------- 令牌构造

b64url() {
  openssl base64 -A | tr '+/' '-_' | tr -d '='
}

# sign_token <sid> <role> <cau>
sign_token() {
  local sid="$1" role="$2" cau="$3" now exp header payload signing signature
  now=$(date +%s)
  exp=$((now + 3600))
  header='{"alg":"HS256","typ":"JWT"}'
  payload=$(printf '{"sid":"%s","role":"%s","cau":"%s","iss":"student-verifier","sub":"%s","jti":"itest-%s","iat":%s,"nbf":%s,"exp":%s}' \
    "$sid" "$role" "$cau" "$sid" "$now" "$now" $((now - 30)) "$exp")
  signing=$(printf '%s' "$header" | b64url).$(printf '%s' "$payload" | b64url)
  signature=$(printf '%s' "$signing" | openssl dgst -sha256 -hmac "$TEST_SECRET" -binary | b64url)
  printf '%s.%s' "$signing" "$signature"
}

# ---------------------------------------------------------------- 断言

# check <名称> <期望状态> <方法> <路径> [请求体] [令牌] [跳过原因]
check() {
  local name="$1" expect="$2" method="$3" path="$4"
  local body="${5:-}" token="${6:-}" skip_reason="${7:-}"
  local code snippet status

  if [ -n "$skip_reason" ]; then
    printf '%s\tSKIP\t-\t%s\n' "$name" "$skip_reason" >>"$RESULTS"
    SKIP=$((SKIP + 1))
    printf 'SKIP  %-52s %s\n' "$name" "$skip_reason"
    return 0
  fi

  local args=(-s -o "$BODY" -D "$HEADERS" -w '%{http_code}' -m 30 -X "$method" "$BASE$path")
  if [ -n "$body" ]; then
    args+=(-H 'Content-Type: application/json' --data-binary "$body")
  fi
  if [ -n "$token" ]; then
    args+=(-H "Authorization: Bearer $token")
  fi

  code=$(curl "${args[@]}" 2>/dev/null)
  snippet=$(head -c 160 "$BODY" 2>/dev/null | tr -d '\r\n')

  status=FAIL
  case " $expect " in
    *" $code "*) status=PASS ;;
  esac

  printf '%s\t%s\t%s\t%s\n' "$name" "$status" "$code" "$snippet" >>"$RESULTS"
  if [ "$status" = PASS ]; then
    PASS=$((PASS + 1))
    printf 'PASS  %-52s %s\n' "$name" "$code"
  else
    FAIL=$((FAIL + 1))
    printf 'FAIL  %-52s %s  期望 %s\n' "$name" "$code" "$expect"
    printf '      %s\n' "$snippet"
  fi
  return 0
}

header_value() {
  awk -v key="$1" 'index(tolower($0), tolower(key) ":")==1 {sub(/^[^:]*:[ ]*/, ""); gsub(/\r/, ""); print; exit}' "$HEADERS"
}

# json_field 按斜杠分层取值，配置键自身带点，因此不能用点号做分隔符。
json_field() {
  if [ -n "$PYTHON" ]; then
    "$PYTHON" -c 'import json,sys
try:
    data=json.load(open(sys.argv[1], encoding="utf-8"))
except Exception:
    print(""); raise SystemExit
cur=data
for part in sys.argv[2].split("/"):
    if isinstance(cur, list) and part.isdigit() and len(cur) > int(part):
        cur = cur[int(part)]
    elif isinstance(cur, dict):
        cur = cur.get(part)
    else:
        cur = None
    if cur is None:
        print(""); raise SystemExit
print(cur if not isinstance(cur, (dict, list)) else json.dumps(cur, ensure_ascii=False))' "$BODY" "$1"
  fi
}

# ---------------------------------------------------------------- 启动服务

BIN=""
for candidate in "./bin/student-verifier.exe" "./bin/student-verifier"; do
  if [ -x "$candidate" ] || [ -f "$candidate" ]; then
    BIN="$candidate"
    break
  fi
done
if [ -z "$BIN" ]; then
  echo "未找到可执行文件，先执行 go build"
  BIN="./bin/student-verifier.exe"
  go build -o "$BIN" . || { echo "构建失败"; exit 1; }
fi

export APP_ENV=development
export PORT="$PORT"
export PUBLIC_BASE_URL="$BASE"
export SQLITE_PATH="$DB"
export LOG_LEVEL=info
export SESSION_SECRET="$TEST_SECRET"
export ADMIN_STUDENT_IDS="$TEST_ADMIN"

"$BIN" >"$LOG" 2>&1 &
SERVER_PID=$!

ready=0
for _ in $(seq 1 60); do
  if curl -s -o /dev/null "$BASE/healthz"; then
    ready=1
    break
  fi
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then
    break
  fi
  sleep 0.5
done

if [ "$ready" != 1 ]; then
  echo "服务启动失败，日志如下："
  cat "$LOG"
  exit 1
fi

echo "服务已启动：$BASE  进程 $SERVER_PID"
echo "数据库：$DB"
echo

ADMIN_TOKEN=$(sign_token "$TEST_ADMIN" admin "$TEST_ADMIN")
STUDENT_TOKEN=$(sign_token "$TEST_STUDENT" student "$TEST_STUDENT")
PENDING_TOKEN=$(sign_token "" pending "$TEST_PENDING_USER")

# ---------------------------------------------------------------- A 基础

echo "== A 基础与中间件 =="
check "健康检查返回版本与数据库状态" "200" GET "/healthz"
VERSION=$(json_field "data/version")
check "根路径返回内嵌前端页面" "200" GET "/"
CT=$(header_value "Content-Type")
if [ "$CT" = "text/html; charset=utf-8" ]; then
  printf 'PASS  %-52s %s\n' "前端页面 Content-Type 正确" "$CT"
  PASS=$((PASS + 1))
  printf '%s\tPASS\t200\t%s\n' "前端页面 Content-Type 正确" "$CT" >>"$RESULTS"
else
  printf 'FAIL  %-52s %s\n' "前端页面 Content-Type 正确" "$CT"
  FAIL=$((FAIL + 1))
  printf '%s\tFAIL\t-\t%s\n' "前端页面 Content-Type 正确" "$CT" >>"$RESULTS"
fi
check "未知路由返回 not_found" "404" GET "/api/not-exist"
check "OPTIONS 预检返回 204" "204" OPTIONS "/api/user/profile"
check "安全响应头 nosniff" "200" GET "/healthz"
XCTO=$(header_value "X-Content-Type-Options")
if [ "$XCTO" = "nosniff" ]; then
  printf 'PASS  %-52s %s\n' "X-Content-Type-Options 已设置" "$XCTO"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "X-Content-Type-Options 已设置" "$XCTO"
  FAIL=$((FAIL + 1))
fi
check "请求 ID 回写响应头" "200" GET "/healthz"
RID=$(header_value "X-Request-Id")
if [ -n "$RID" ]; then
  printf 'PASS  %-52s %s\n' "X-Request-Id 已回写" "$RID"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "X-Request-Id 已回写" "缺失"
  FAIL=$((FAIL + 1))
fi
echo

# ---------------------------------------------------------------- B 鉴权

echo "== B 会话与鉴权 =="
check "未带令牌访问档案返回 401" "401" GET "/api/user/profile"
check "伪造令牌返回 401" "401" GET "/api/user/profile" "" "abc.def.ghi"
check "学生令牌档案不存在返回 404" "404" GET "/api/user/profile" "" "$STUDENT_TOKEN"
check "待补认证会话档案返回 200" "200" GET "/api/user/profile" "" "$PENDING_TOKEN"
PENDING_FLAG=$(json_field "data/pending")
if [ "$PENDING_FLAG" = "True" ] || [ "$PENDING_FLAG" = "true" ]; then
  printf 'PASS  %-52s %s\n' "待补认证会话标记 pending=true" "$PENDING_FLAG"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "待补认证会话标记 pending=true" "$PENDING_FLAG"
  FAIL=$((FAIL + 1))
fi
echo

# ---------------------------------------------------------------- C 管理员

echo "== C 管理员配置 =="
check "管理员接口无令牌返回 401" "401" GET "/api/admin/overview"
check "学生令牌访问管理员接口返回 403" "403" GET "/api/admin/overview" "" "$STUDENT_TOKEN"
check "管理员概览返回 200" "200" GET "/api/admin/overview" "" "$ADMIN_TOKEN"
check "读取运行期配置返回 200" "200" GET "/api/admin/settings" "" "$ADMIN_TOKEN"
MASKED=""
if [ -n "$PYTHON" ]; then
  MASKED=$("$PYTHON" -c 'import json,sys
try:
    data = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception:
    print(""); raise SystemExit
for item in data.get("data", {}).get("items", []):
    if item.get("key") == "smtp.password":
        print(item.get("value", "")); break' "$BODY")
fi
if [ "$MASKED" = "******" ]; then
  printf 'PASS  %-52s %s\n' "SMTP 授权码接口层脱敏" "$MASKED"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "SMTP 授权码接口层脱敏" "$MASKED"
  FAIL=$((FAIL + 1))
fi
check "配置项说明返回 200" "200" GET "/api/admin/settings/catalog" "" "$ADMIN_TOKEN"
check "未知配置键返回 400" "400" PUT "/api/admin/settings" '{"items":{"sys.unknown":"1"}}' "$ADMIN_TOKEN"
check "非法配置值返回 400" "400" PUT "/api/admin/settings" '{"items":{"smtp.port":"99999"}}' "$ADMIN_TOKEN"
check "空配置项返回 400" "400" PUT "/api/admin/settings" '{"items":{}}' "$ADMIN_TOKEN"
check "开启 Mock 发信返回 200" "200" PUT "/api/admin/settings" '{"items":{"smtp.mock_enabled":"true"}}' "$ADMIN_TOKEN"
check "SMTP 测试发信（Mock）返回 200" "200" POST "/api/admin/settings/smtp-test" '{"to":"noreply@njust.store"}' "$ADMIN_TOKEN"
MOCK_FLAG=$(json_field "data/mock")
if [ "$MOCK_FLAG" = "True" ] || [ "$MOCK_FLAG" = "true" ]; then
  printf 'PASS  %-52s %s\n' "SMTP 测试确认走 Mock 模式" "$MOCK_FLAG"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "SMTP 测试确认走 Mock 模式" "$MOCK_FLAG"
  FAIL=$((FAIL + 1))
fi
check "SMTP 测试收件人格式错误返回 400" "400" POST "/api/admin/settings/smtp-test" '{"to":"not-an-email"}' "$ADMIN_TOKEN"
echo

# ---------------------------------------------------------------- D 邮箱验证码

echo "== D 教育邮箱验证码与补认证绑定 =="
check "待补认证会话缺学号返回 400" "400" POST "/api/verify/email/send" '{}' "$PENDING_TOKEN"
check "学号与邮箱不一致返回 400" "400" POST "/api/verify/email/send" \
  "$(printf '{"studentId":"%s","email":"other@njust.edu.cn"}' "$TEST_STUDENT")" "$PENDING_TOKEN"
check "非教育邮箱返回 400" "400" POST "/api/verify/email/send" \
  "$(printf '{"studentId":"%s","email":"%s@example.com"}' "$TEST_STUDENT" "$TEST_STUDENT")" "$PENDING_TOKEN"
check "待补认证会话发码返回 200" "200" POST "/api/verify/email/send" \
  "$(printf '{"studentId":"%s"}' "$TEST_STUDENT")" "$PENDING_TOKEN"
check "冷却期内重复发码返回 429" "429" POST "/api/verify/email/send" \
  "$(printf '{"studentId":"%s"}' "$TEST_STUDENT")" "$PENDING_TOKEN"
RETRY_AFTER=$(header_value "Retry-After")
if [ -n "$RETRY_AFTER" ]; then
  printf 'PASS  %-52s %s\n' "限流响应带 Retry-After" "$RETRY_AFTER"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "限流响应带 Retry-After" "缺失"
  FAIL=$((FAIL + 1))
fi

# 把测试库中的验证码哈希改写为已知验证码 123456，模拟用户收到邮件。
if [ -z "$PYTHON" ]; then
  check "改写测试库验证码" "0" GET "/healthz" "" "" "缺少 python，无法构造已知验证码"
else
  PATCHED=$("$PYTHON" - "$DB" "$TEST_STUDENT" <<'PY'
import hashlib, sqlite3, sys
db, sid = sys.argv[1], sys.argv[2]
code = "123456"
digest = hashlib.sha256(f"{code}|{sid}|email_verify".encode()).hexdigest()
conn = sqlite3.connect(db, timeout=15)
cur = conn.execute(
    "UPDATE email_verifications SET code_hash=? WHERE student_id=? AND consumed_at IS NULL",
    (digest, sid),
)
conn.commit()
print(cur.rowcount)
conn.close()
PY
)
  if [ "${PATCHED:-0}" -ge 1 ]; then
    printf 'PASS  %-52s 影响 %s 行\n' "构造已知验证码 123456" "$PATCHED"
    PASS=$((PASS + 1))
  else
    printf 'FAIL  %-52s %s\n' "构造已知验证码 123456" "未命中记录"
    FAIL=$((FAIL + 1))
  fi
fi

check "验证码位数错误返回 400" "400" POST "/api/verify/email/confirm" \
  '{"code":"12345"}' "$PENDING_TOKEN"
check "验证码错误返回 400" "400" POST "/api/verify/email/confirm" \
  "$(printf '{"code":"000000","studentId":"%s"}' "$TEST_STUDENT")" "$PENDING_TOKEN"
check "正确验证码完成绑定返回 200" "200" POST "/api/verify/email/confirm" \
  "$(printf '{"code":"123456","studentId":"%s"}' "$TEST_STUDENT")" "$PENDING_TOKEN"
UPGRADED_TOKEN=$(json_field "data/token")
UPGRADED_PENDING=$(json_field "data/pending")
if [ -n "$UPGRADED_TOKEN" ] && [ -z "$UPGRADED_PENDING" ]; then
  printf 'PASS  %-52s %s\n' "绑定成功返回升级后的令牌" "长度 ${#UPGRADED_TOKEN}"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "绑定成功返回升级后的令牌" "缺失"
  FAIL=$((FAIL + 1))
fi
check "使用升级令牌读取档案返回 200" "200" GET "/api/user/profile" "" "$UPGRADED_TOKEN"
BOUND_EMAIL=$(json_field "data/student/emailVerified")
if [ "$BOUND_EMAIL" = "True" ] || [ "$BOUND_EMAIL" = "true" ]; then
  printf 'PASS  %-52s %s\n' "档案标记邮箱已验证" "$BOUND_EMAIL"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "档案标记邮箱已验证" "$BOUND_EMAIL"
  FAIL=$((FAIL + 1))
fi
check "验证码重复使用返回 400" "400" POST "/api/verify/email/confirm" \
  "$(printf '{"code":"123456","studentId":"%s"}' "$TEST_STUDENT")" "$PENDING_TOKEN"
check "已绑定会话学号不一致返回 400" "400" POST "/api/verify/email/send" \
  '{"studentId":"202399999"}' "$UPGRADED_TOKEN"
echo

# ---------------------------------------------------------------- E 学校票据

echo "== E 校园票据核销 =="
check "直登空请求体返回 400" "400" POST "/api/auth/campus-login" '{}'
check "直登未知字段返回 400" "400" POST "/api/auth/campus-login" '{"ticket":"T","service":"https://x","extra":1}'
check "直登 service 非白名单返回 400" "400" POST "/api/auth/campus-login" \
  '{"ticket":"ST-itest","service":"https://evil.example.com/callback"}'
check "直登 rawUrl 缺 ticket 返回 400" "400" POST "/api/auth/campus-login" \
  '{"rawUrl":"https://bkjw.njust.edu.cn/login"}'
check "直登 rawUrl 协议非法返回 400" "400" POST "/api/auth/campus-login" \
  '{"rawUrl":"ftp://bkjw.njust.edu.cn/login?ticket=ST-itest"}'
check "直登 ticket 与 rawUrl 冲突返回 400" "400" POST "/api/auth/campus-login" \
  '{"ticket":"OTHER","rawUrl":"https://bkjw.njust.edu.cn/login?ticket=ST-itest"}'
if [ -n "$PYTHON" ]; then
  "$PYTHON" -c 'import sys; open(sys.argv[1], "w", encoding="utf-8").write("{\"ticket\":\"" + "a" * 1100000 + "\",\"service\":\"https://bkjw.njust.edu.cn\"}")' "$WORK_DIR/oversize.json"
  check "直登请求体超限返回 400" "400" POST "/api/auth/campus-login" "@$WORK_DIR/oversize.json"
else
  check "直登请求体超限返回 400" "400" POST "/api/auth/campus-login" "" "" "缺少 python，无法生成超限请求体"
fi
check "直登无效票据（真实学校系统）" "401 502" POST "/api/auth/campus-login" \
  '{"rawUrl":"https://bkjw.njust.edu.cn/login?ticket=ST-itest-invalid"}'
check "补认证无效票据（真实学校系统）" "401 502" POST "/api/verify/school/ticket" \
  '{"ticket":"ST-itest-invalid","service":"https://bkjw.njust.edu.cn/login"}' "$UPGRADED_TOKEN"
check "补认证空请求体返回 400" "400" POST "/api/verify/school/ticket" '{}' "$UPGRADED_TOKEN"
check "补认证未登录返回 401" "401" POST "/api/verify/school/ticket" '{}'
echo

# ---------------------------------------------------------------- F OAuth

echo "== F 账号中心 OAuth =="
check "生成授权地址返回 200" "200" GET "/api/auth/login-url"
AUTH_URL=$(json_field "data/authorizeUrl")
AUTH_OK=1
case "$AUTH_URL" in
  *"/login/oauth/authorize?"*) ;;
  *) AUTH_OK=0 ;;
esac
case "$AUTH_URL" in
  *"client_id="*) ;;
  *) AUTH_OK=0 ;;
esac
case "$AUTH_URL" in
  *"redirect_uri="*) ;;
  *) AUTH_OK=0 ;;
esac
case "$AUTH_URL" in
  *"state="*) ;;
  *) AUTH_OK=0 ;;
esac
if [ "$AUTH_OK" = 1 ]; then
  printf 'PASS  %-52s %s\n' "授权地址包含 client_id 与 state" "已生成"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "授权地址包含 client_id 与 state" "$AUTH_URL"
  FAIL=$((FAIL + 1))
fi
STATE=$(printf '%s' "$AUTH_URL" | sed -n 's/.*[?&]state=\([^&]*\).*/\1/p')
check "回调 state 非法返回 302" "302" GET "/api/auth/callback?state=forged-state&code=abc"
check "回调缺少参数返回 302" "302" GET "/api/auth/callback"
check "回调 state 合法但 code 无效（真实账号中心）" "302" GET "/api/auth/callback?state=$STATE&code=itest-invalid-code"
LOCATION=$(header_value "Location")
case "$LOCATION" in
  *"oauthError="*)
    printf 'PASS  %-52s %s\n' "回调失败跳转带 oauthError" "已带"
    PASS=$((PASS + 1)) ;;
  *)
    printf 'FAIL  %-52s %s\n' "回调失败跳转带 oauthError" "$LOCATION"
    FAIL=$((FAIL + 1)) ;;
esac
check "换取码无效返回 400" "400" POST "/api/auth/oauth-exchange" '{"code":"itest-bogus"}'
check "换取码缺失返回 400" "400" POST "/api/auth/oauth-exchange" '{}'
echo

# ---------------------------------------------------------------- G 密码

echo "== G 站内密码 =="
check "待补认证会话设密返回 403" "403" POST "/api/user/set-password" \
  '{"password":"Abcd1234","confirmPassword":"Abcd1234"}' "$PENDING_TOKEN"
check "两次密码不一致返回 400" "400" POST "/api/user/set-password" \
  '{"password":"Abcd1234","confirmPassword":"Abcd12345"}' "$UPGRADED_TOKEN"
check "纯数字密码返回 400" "400" POST "/api/user/set-password" \
  '{"password":"12345678","confirmPassword":"12345678"}' "$UPGRADED_TOKEN"
check "密码含空白返回 400" "400" POST "/api/user/set-password" \
  '{"password":"Abcd 1234","confirmPassword":"Abcd 1234"}' "$UPGRADED_TOKEN"
check "密码等于学号返回 400" "400" POST "/api/user/set-password" \
  "$(printf '{"password":"%s","confirmPassword":"%s"}' "$TEST_STUDENT" "$TEST_STUDENT")" "$UPGRADED_TOKEN"
check "写入账号中心密码" "0" GET "/healthz" "" "" "会写账号中心数据，按只读约束跳过"
echo

# ---------------------------------------------------------------- H 账号资料

echo "== H 账号资料与登录记录 =="
check "昵称接口无令牌返回 401" "401" POST "/api/user/nickname" '{"nickname":"张同学"}'
check "昵称空值返回 400" "400" POST "/api/user/nickname" '{"nickname":"   "}' "$STUDENT_TOKEN"
check "昵称超长返回 400" "400" POST "/api/user/nickname" \
  "$(printf '{"nickname":"%s"}' "$(printf 'a%.0s' {1..33})")" "$STUDENT_TOKEN"
check "昵称含控制字符返回 400" "400" POST "/api/user/nickname" \
  '{"nickname":"张\u0001同学"}' "$STUDENT_TOKEN"
check "昵称写回账号中心" "0" GET "/healthz" "" "" "会写账号中心数据，按只读约束跳过"
check "登录记录无令牌返回 401" "401" GET "/api/user/login-history"
check "登录记录返回 200" "200" GET "/api/user/login-history" "" "$STUDENT_TOKEN"
ITEMS=$(json_field "data/items")
case "$ITEMS" in
  \[*\])
    printf 'PASS  %-52s %s\n' "登录记录返回数组" "$ITEMS"
    PASS=$((PASS + 1))
    ;;
  *)
    printf 'FAIL  %-52s %s\n' "登录记录返回数组" "${ITEMS:-缺失}"
    FAIL=$((FAIL + 1))
    ;;
esac
check "档案返回账号资料外链" "200" GET "/api/user/profile" "" "$PENDING_TOKEN"
CENTER_URL=$(json_field "data/account/centerUrl")
if [ -n "$CENTER_URL" ]; then
  printf 'PASS  %-52s %s\n' "档案含账号中心外链" "$CENTER_URL"
  PASS=$((PASS + 1))
else
  printf 'FAIL  %-52s %s\n' "档案含账号中心外链" "缺失"
  FAIL=$((FAIL + 1))
fi
echo

# ---------------------------------------------------------------- I 数据与日志

echo "== I 数据落库与日志脱敏 =="
if [ -n "$PYTHON" ]; then
  SUMMARY=$("$PYTHON" - "$DB" <<'PY'
import sqlite3, sys
conn = sqlite3.connect(sys.argv[1], timeout=15)
rows = {}
for table in ("student_profiles", "campus_tickets", "email_verifications", "audit_logs", "system_settings"):
    rows[table] = conn.execute(f"SELECT COUNT(*) FROM {table}").fetchone()[0]
conn.close()
print(" ".join(f"{k}={v}" for k, v in rows.items()))
PY
)
  printf 'INFO  %s\n' "$SUMMARY"
  PROFILES=$(printf '%s' "$SUMMARY" | sed -n 's/.*student_profiles=\([0-9]*\).*/\1/p')
  if [ "${PROFILES:-0}" -ge 1 ]; then
    printf 'PASS  %-52s %s\n' "补认证绑定已写入 student_profiles" "$PROFILES 行"
    PASS=$((PASS + 1))
  else
    printf 'FAIL  %-52s %s\n' "补认证绑定已写入 student_profiles" "0 行"
    FAIL=$((FAIL + 1))
  fi
  LEAK=$("$PYTHON" - "$ROOT_DIR/env/.env" "$LOG" <<'PY'
import os, sys
env_path, log_path = sys.argv[1], sys.argv[2]
secrets = []
if os.path.exists(env_path):
    for line in open(env_path, encoding="utf-8"):
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, value = line.split("=", 1)
        value = value.strip().strip('"')
        if key in ("CASDOOR_CLIENT_SECRET", "SMTP_PASS", "SESSION_SECRET") and len(value) >= 8:
            secrets.append((key, value))
text = open(log_path, encoding="utf-8", errors="ignore").read() if os.path.exists(log_path) else ""
hits = [k for k, v in secrets if v in text]
print(",".join(hits) if hits else "none")
PY
)
  if [ "$LEAK" = "none" ]; then
    printf 'PASS  %-52s %s\n' "日志未出现密钥明文" "无命中"
    PASS=$((PASS + 1))
  else
    printf 'FAIL  %-52s %s\n' "日志未出现密钥明文" "$LEAK"
    FAIL=$((FAIL + 1))
  fi
else
  check "数据落库统计" "0" GET "/healthz" "" "" "缺少 python"
fi
echo

# ---------------------------------------------------------------- 汇总

TOTAL=$((PASS + FAIL))
echo "============================================================"
printf '通过 %d / 失败 %d / 跳过 %d，合计 %d 项\n' "$PASS" "$FAIL" "$SKIP" "$TOTAL"
if [ -n "$VERSION" ]; then
  printf '被测版本 %s\n' "$VERSION"
fi

if [ "$FAIL" -gt 0 ]; then
  echo
  echo "失败明细："
  awk -F'\t' '$2=="FAIL" {printf "  %s  状态 %s  %s\n", $1, $3, $4}' "$RESULTS"
  exit 1
fi

echo
echo "服务端日志尾部："
tail -n 5 "$LOG"
exit 0
