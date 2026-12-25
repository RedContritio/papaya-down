#!/bin/bash
# Go 版 papaya-down 端到端冒烟测试（不依赖外网）：
# 验证双通道（Unix socket 免口令 + TCP 端口独立口令）、BasePath 前缀、multipart 导入站点包、目录枚举/校验与优雅退出。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORK="$(mktemp -d /tmp/papaya-down-smoke.XXXXXX)"
BIN="${WORK}/papaya-down"
SOCK="${WORK}/app.sock"
CFG="${WORK}/config.yaml"
PORT="${SMOKE_PORT:-45789}"
TOKEN="smoke-secret-token"
PID=""
STOP_DEADLINE=0

terminate_server() {
  if [ "${STOP_DEADLINE}" -eq 0 ]; then
    STOP_DEADLINE=$((SECONDS + 10))
    kill -TERM "${PID}"
  fi
}

wait_for_exit() {
  while kill -0 "${PID}" 2>/dev/null; do
    [ "${SECONDS}" -lt "${STOP_DEADLINE}" ] || return 1
    sleep 0.1
  done
}

cleanup() {
  if [ -n "${PID}" ]; then
    if kill -0 "${PID}" 2>/dev/null; then
      terminate_server 2>/dev/null || true
      if ! wait_for_exit; then
        kill -KILL "${PID}" 2>/dev/null || true
      fi
    fi
    wait "${PID}" 2>/dev/null || true
  fi
  rm -rf "${WORK}"
}
trap cleanup EXIT

pass() { printf '\033[0;32m[PASS]\033[0m %s\n' "$*"; }
fail() { printf '\033[0;31m[FAIL]\033[0m %s\n' "$*" >&2; exit 1; }

echo "[smoke] building papaya-down (embedweb)..."
(cd "${ROOT}" && go build -tags embedweb -o "${BIN}" ./cmd/papaya-down)

echo "[smoke] starting dual-channel server..."
"${BIN}" serve \
  --config "${CFG}" \
  --socket "${SOCK}" \
  --base-path /app/papaya-down \
  --host 127.0.0.1 \
  --port "${PORT}" \
  --token "${TOKEN}" \
  --no-open >"${WORK}/server.log" 2>&1 &
PID=$!

for _ in $(seq 1 40); do
  if [ -S "${SOCK}" ] && curl -sf "http://127.0.0.1:${PORT}/healthz" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
[ -S "${SOCK}" ] || fail "Unix socket not created"
pass "dual-channel server started (socket + TCP)"

# 1. Unix socket 免口令 + BasePath 重定向/透传
CODE="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' --unix-socket "${SOCK}" "http://localhost/app/papaya-down")"
[ "${CODE}" = "301" ] || fail "expected 301 on bare prefix, got ${CODE}"
CODE="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' --unix-socket "${SOCK}" "http://localhost/app/papaya-down/api/v1/bootstrap")"
[ "${CODE}" = "200" ] || fail "expected 200 on socket bootstrap without token, got ${CODE}"
pass "Unix socket gateway passwordless + bare prefix 301"

# 2. TCP 通道静态页可访问，API 未带口令返回 401，错误口令返回 401，正确口令登录写派生 Cookie 后返回 200
CODE="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${PORT}/")"
[ "${CODE}" = "200" ] || fail "expected 200 on TCP root SPA, got ${CODE}"
CODE="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${PORT}/api/v1/bootstrap")"
[ "${CODE}" = "401" ] || fail "expected 401 on TCP bootstrap without token, got ${CODE}"
CODE="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' -d '{"token":"wrong"}' "http://127.0.0.1:${PORT}/api/v1/auth/login")"
[ "${CODE}" = "401" ] || fail "expected 401 on wrong login token, got ${CODE}"
COOKIE_JAR="${WORK}/cookies.txt"
CODE="$(curl -s --max-time 5 -c "${COOKIE_JAR}" -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' -d "{\"token\":\"${TOKEN}\"}" "http://127.0.0.1:${PORT}/api/v1/auth/login")"
[ "${CODE}" = "200" ] || fail "expected 200 on valid login token, got ${CODE}"
grep -q $'\tpapaya_down_token\t' "${COOKIE_JAR}" || fail "expected papaya_down_token session cookie"
grep -q "${TOKEN}" "${COOKIE_JAR}" && fail "cookie must not store raw password"
CODE="$(curl -s --max-time 5 -b "${COOKIE_JAR}" -o /dev/null -w '%{http_code}' "http://127.0.0.1:${PORT}/api/v1/bootstrap")"
[ "${CODE}" = "200" ] || fail "expected 200 on TCP bootstrap with session cookie, got ${CODE}"
CODE="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' -H "Authorization: Bearer ${TOKEN}" "http://127.0.0.1:${PORT}/api/v1/bootstrap")"
[ "${CODE}" = "200" ] || fail "expected 200 on TCP bootstrap with Bearer token, got ${CODE}"
pass "TCP channel auth isolation (SPA 200 / API 401 -> login HMAC cookie & Bearer 200)"

# 3. 跨平台 multipart 上传站点包
SAMPLE_YAML="${WORK}/demo.yaml"
cat >"${SAMPLE_YAML}" <<'YAML'
id: demo
name: 冒烟测试站
group: test
search:
  strategy: maccms
  base: https://example.com
resolve:
  strategy: maccms
YAML
RES="$(curl -sf --max-time 5 -H "Authorization: Bearer ${TOKEN}" -F "file=@${SAMPLE_YAML}" "http://127.0.0.1:${PORT}/api/v1/sites/import")"
echo "${RES}" | grep -q '"id":"demo"' || fail "multipart import did not register demo site: ${RES}"
pass "multipart site pack import"

# 4. 目录枚举与校验 API
LIST="$(curl -sf --max-time 5 -H "Authorization: Bearer ${TOKEN}" -H 'Content-Type: application/json' -d "{\"path\":\"${WORK}\"}" "http://127.0.0.1:${PORT}/api/v1/path/list")"
echo "${LIST}" | grep -q '"entries":' || fail "path/list unexpected response: ${LIST}"
CHK="$(curl -sf --max-time 5 -H "Authorization: Bearer ${TOKEN}" -H 'Content-Type: application/json' -d "{\"path\":\"${WORK}/dl\"}" "http://127.0.0.1:${PORT}/api/v1/path/check")"
echo "${CHK}" | grep -q '"ok":true' || fail "path/check failed: ${CHK}"
pass "path/list & path/check APIs"

# 5. 优雅退出并验证退出码与 socket 清理
terminate_server
wait_for_exit || fail "server did not exit within 10 seconds of SIGTERM"
rc=0
wait "${PID}" || rc=$?
PID=""
[ "${rc}" -eq 0 ] || fail "server exited non-zero on SIGTERM"
[ ! -e "${SOCK}" ] || fail "socket file was not cleaned up on shutdown"
pass "graceful shutdown exited 0 and cleaned up socket"

echo "[smoke] ALL CHECKS PASSED"
