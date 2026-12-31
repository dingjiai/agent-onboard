#!/usr/bin/env bash
# WSL / Linux Exhaustive Bench Suite (Zero-Trace Isolated HOME)
# Usage: bash w1-wsl-linux.sh <in_dir> <repo_ro_dir> <out_dir> <profile:smoke|full>
set -uo pipefail

IN_DIR="${1:?in_dir required}"
REPO_DIR="${2:?repo_dir required}"
OUT_DIR="${3:?out_dir required}"
PROFILE="${4:-full}"

RESULTS_FILE="$OUT_DIR/results-wsl.jsonl"
ARTIFACTS_DIR="$OUT_DIR/artifacts/wsl"
mkdir -p "$OUT_DIR" "$ARTIFACTS_DIR"

# Strictly isolated temporary HOME so real WSL user files are NEVER touched.
ISOLATED_ROOT="$(mktemp -d /tmp/ao-wsl-bench.XXXXXX)"
MOCK_PID=""
PROXY_PID=""
PASS_CNT=0
FAIL_CNT=0
WARN_CNT=0
SKIP_CNT=0
TOTAL_CNT=0

SECRET_CODEX="sk-bench-secret-codex-998877665544332211"
SECRET_CLAUDE="sk-ant-bench-secret-claude-1122334455667788"
SECRET_GEMINI="AIzaBenchSecretGeminiKey9988776655443322"
SECRET_PROXY="BenchProxySecretPass2026"

cleanup() {
  [ -n "$MOCK_PID" ] && kill "$MOCK_PID" 2>/dev/null || true
  [ -n "$PROXY_PID" ] && kill "$PROXY_PID" 2>/dev/null || true
  rm -rf "$ISOLATED_ROOT" 2>/dev/null || true
}
trap cleanup EXIT

# Copy Linux binaries into fast native Linux filesystem (/tmp) for native exec permissions & speed
BIN_DIR="$ISOLATED_ROOT/bin"
mkdir -p "$BIN_DIR"
cp "$IN_DIR/agent-onboard-linux" "$BIN_DIR/agent-onboard"
cp "$IN_DIR/agent-onboard-linux-old" "$BIN_DIR/agent-onboard-old"
cp "$IN_DIR/agent-onboard-linux-new" "$BIN_DIR/agent-onboard-new"
cp "$IN_DIR/bench-helper-linux" "$BIN_DIR/bench-helper"
chmod +x "$BIN_DIR/agent-onboard" "$BIN_DIR/agent-onboard-old" "$BIN_DIR/agent-onboard-new" "$BIN_DIR/bench-helper"

EXE="$BIN_DIR/agent-onboard"
HELPER="$BIN_DIR/bench-helper"

export HOME="$ISOLATED_ROOT/home"
export XDG_CONFIG_HOME="$HOME/.config"
export XDG_DATA_HOME="$HOME/.local/share"
export XDG_CACHE_HOME="$HOME/.cache"
export AGENT_ONBOARD_CLI="1"
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_CACHE_HOME"
# Build an isolated sysbin directory containing ONLY allowlisted POSIX/system tools
# (excluding Windows /mnt/<drive> interop, host /usr/bin/node, npm, npx, and host CLIs)
# so managed Node.js and CLI install/uninstall paths are exercised cleanly.
SYSBIN_DIR="$ISOLATED_ROOT/sysbin"
mkdir -p "$SYSBIN_DIR"
CLEAN_PATH=""
IFS=':' read -r -a _path_parts <<< "$PATH"
for _p in "${_path_parts[@]}"; do
  case "$_p" in
    /mnt/[a-zA-Z]/*|/mnt/[a-zA-Z]|"") continue ;;
  esac
  CLEAN_PATH="${CLEAN_PATH:+$CLEAN_PATH:}$_p"
done
_probe_path="${CLEAN_PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}"
for _tool in \
  bash sh tar gzip gunzip xz curl python3 grep awk sed mktemp chmod rm cp mv mkdir cat \
  find sort sha256sum du date sleep env kill seq dirname basename uname readlink tr \
  head tail wc ln which id ps cut tee true false test '[' printf timeout stty realpath \
  touch stat ls df pwd whoami hostname xargs mkfifo tput clear getconf; do
  _resolved="$(PATH="$_probe_path" type -P "$_tool" 2>/dev/null || true)"
  if [ -n "$_resolved" ] && [ -x "$_resolved" ]; then
    ln -sf "$_resolved" "$SYSBIN_DIR/$_tool"
  fi
done
export PATH="$SYSBIN_DIR"
BASE_PATH="$PATH"

now_ms() {
  date +%s%3N 2>/dev/null || echo $(( $(date +%s) * 1000 ))
}

json_escape() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//$'\n'/\\n}"
  s="${s//$'\r'/}"
  s="${s//$'\t'/\\t}"
  printf '%s' "$s"
}

config_fingerprint() {
  local out=""
  for p in "$HOME/.codex" "$HOME/.claude" "$HOME/.claude.json" "$HOME/.gemini/antigravity-cli" "$HOME/.gemini/config"; do
    if [ -e "$p" ]; then
      out+="$(find "$p" -type f ! -path '*/.codex/tmp/*' -exec sha256sum {} + 2>/dev/null | sort)"
    fi
  done
  printf '%s' "$out" | sha256sum | awk '{print $1}'
}

reset_app_state() {
  local keep_cfg="${1:-0}"
  rm -rf "$HOME/.config/agent-onboard" "$HOME/.local/share/agent-onboard" "$HOME/.cache/agent-onboard" 2>/dev/null || true
  if [ "$keep_cfg" != "1" ]; then
    rm -rf "$HOME/.codex" "$HOME/.claude" "$HOME/.claude.json" "$HOME/.gemini" 2>/dev/null || true
  fi
}

app_disk_kb() {
  local total=0 kb=""
  for d in "$HOME/.config/agent-onboard" "$HOME/.local/share/agent-onboard" "$HOME/.cache/agent-onboard"; do
    if [ -d "$d" ]; then
      kb="$(du -sk "$d" 2>/dev/null | awk '{print $1}' || true)"
      if [ -n "$kb" ]; then total=$((total + kb)); fi
    fi
  done
  printf '%s' "$total"
}

record_result() {
  local case_id="$1" suite="$2" round="$3" dim="$4" target="$5" mirror="$6" netprof="$7"
  local status="$8" dur_ms="$9" exit_code="${10}" summary="${11}" err_snip="${12}" art="${13}" leak_ok="${14}"
  local disk_delta_mb="${15:-0}"
  TOTAL_CNT=$((TOTAL_CNT + 1))
  case "$status" in
    PASS) PASS_CNT=$((PASS_CNT + 1)) ;;
    FAIL) FAIL_CNT=$((FAIL_CNT + 1)) ;;
    WARN) WARN_CNT=$((WARN_CNT + 1)) ;;
    SKIP) SKIP_CNT=$((SKIP_CNT + 1)) ;;
  esac
  local ts
  ts="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
  local app_dir="$HOME/.config/agent-onboard"
  local cache_mb="0"
  if [ -d "$app_dir/cache/npm-cache" ]; then
    cache_mb="$(du -sm "$app_dir/cache/npm-cache" 2>/dev/null | awk '{print $1}')"
  fi
  printf '{"timestamp":"%s","platform":"wsl-linux","furnace":"wsl","case_id":"%s","suite":"%s","round":%s,"dimension":"%s","target":"%s","mirror":"%s","network_profile":"%s","status":"%s","duration_ms":%s,"exit_code":%s,"disk_delta_mb":%s,"npm_cache_mb":%s,"config_diff":"","path_diff":"","leak_check_pass":%s,"summary":"%s","error_snippet":"%s","artifact_path":"%s"}\n' \
    "$ts" "$(json_escape "$case_id")" "$(json_escape "$suite")" "$round" "$(json_escape "$dim")" \
    "$(json_escape "$target")" "$(json_escape "$mirror")" "$(json_escape "$netprof")" \
    "$status" "$dur_ms" "$exit_code" "$disk_delta_mb" "$cache_mb" "$leak_ok" \
    "$(json_escape "$summary")" "$(json_escape "$err_snip")" "$(json_escape "$art")" \
    >> "$RESULTS_FILE"
  echo "  [$status] [wsl] $case_id (${dur_ms}ms) $summary"
}

check_secret_leak() {
  local file="$1"
  for sec in "$SECRET_CODEX" "$SECRET_CLAUDE" "$SECRET_GEMINI" "$SECRET_PROXY"; do
    if grep -qF "$sec" "$file" 2>/dev/null; then
      return 1
    fi
  done
  return 0
}

run_case() {
  local case_id="$1" dim="$2" target="$3" mirror="$4" netprof="$5" round="$6" zero_cfg="$7" expect_zero="$8"
  shift 8
  local fp_before fp_after kb_before kb_after disk_delta t0 t1 dur rc=0 status="PASS" err_snip="" art="" leak_ok="true"
  local tmp_log="$ISOLATED_ROOT/last.log"
  fp_before="$(config_fingerprint)"
  kb_before="$(app_disk_kb)"
  t0="$(now_ms)"
  set +e
  "$@" >"$tmp_log" 2>&1
  rc=$?
  set -e
  t1="$(now_ms)"
  dur=$((t1 - t0))
  fp_after="$(config_fingerprint)"
  kb_after="$(app_disk_kb)"
  disk_delta="$(LC_ALL=C awk -v a="$kb_after" -v b="$kb_before" 'BEGIN { printf "%.3f", (a - b) / 1024.0 }')"

  if [ "$expect_zero" = "1" ] && [ "$rc" -ne 0 ]; then
    status="FAIL"
    err_snip="exit=$rc"
  elif [ "$expect_zero" = "0" ] && [ "$rc" -eq 0 ]; then
    status="FAIL"
    err_snip="expected non-zero exit, got 0"
  fi

  if [ "$zero_cfg" = "1" ] && [ "$fp_before" != "$fp_after" ]; then
    status="FAIL"
    err_snip="INVARIANT VIOLATION: user config touched; $err_snip"
  fi

  if ! check_secret_leak "$tmp_log"; then
    status="FAIL"
    leak_ok="false"
    err_snip="SECRET LEAK DETECTED IN OUTPUT"
  fi

  if [ "$status" != "PASS" ]; then
    art="$ARTIFACTS_DIR/${case_id}.log"
    cp "$tmp_log" "$art" 2>/dev/null || true
  fi

  record_result "$case_id" "wsl" "$round" "$dim" "$target" "$mirror" "$netprof" "$status" "$dur" "$rc" "exit=$rc" "$err_snip" "$art" "$leak_ok" "$disk_delta"
}

# Start local Linux Mock API (HTTP + HTTPS)
READY_FILE="$ISOLATED_ROOT/mock.ready"
CA_PEM="$ISOLATED_ROOT/mock-ca.pem"
"$HELPER" mock-api -addr 127.0.0.1:18180 -https-addr 127.0.0.1:18543 -ca-out "$CA_PEM" -bin-linux "$BIN_DIR/agent-onboard-new" -ready-file "$READY_FILE" >"$ISOLATED_ROOT/mock.log" 2>&1 &
MOCK_PID=$!
for _ in $(seq 1 50); do
  [ -f "$READY_FILE" ] && [ -f "$CA_PEM" ] && break
  sleep 0.1
done
MOCK_HTTP="http://127.0.0.1:18180"
MOCK_HTTPS="https://127.0.0.1:18543"

echo "=== WSL Linux Bench Suite Starting (Profile=$PROFILE, HOME=$HOME) ==="

# 1. scripts/install.sh syntax & RC safety checks
run_case "wsl-install-sh-syntax" "delivery" "install.sh" "" "direct" 1 1 1 sh -n "$REPO_DIR/scripts/install.sh"
run_case "wsl-install-sh-bash-syntax" "delivery" "install.sh" "" "direct" 1 1 1 bash -n "$REPO_DIR/scripts/install.sh"

# 2. CLI guards & doctor
run_case "wsl-cli-version" "cli-guard" "" "" "direct" 1 1 1 "$EXE" version
run_case "wsl-cli-reject-secret-k" "cli-guard" "" "" "direct" 1 1 0 "$EXE" configure --agent codex -k "$SECRET_CODEX"
run_case "wsl-cli-reject-all-uninstall" "cli-guard" "" "" "direct" 1 1 0 "$EXE" uninstall --all --yes
run_case "wsl-cli-reject-restore" "cli-guard" "" "" "direct" 1 1 0 "$EXE" configure --target codex-cli --restore --yes
run_case "wsl-cli-reject-workspace" "cli-guard" "" "" "direct" 1 1 0 "$EXE" workspace --target codex-cli
run_case "wsl-cli-reject-ver-unsupported" "cli-guard" "" "" "direct" 1 1 0 "$EXE" install --target antigravity-cli --version 1.0.0
run_case "wsl-cli-reject-ver-invalid" "cli-guard" "" "" "direct" 1 1 0 "$EXE" install --target codex-cli --version "bad/ver"
run_case "wsl-doctor-clean-json" "inspect" "" "" "direct" 1 1 1 "$EXE" doctor --json

# 3. Install all 3 Linux targets (assert ZERO user config writes!)
run_case "wsl-install-codex-cli" "install" "codex-cli" "all-open-race" "direct" 1 1 1 "$EXE" install --target codex-cli
run_case "wsl-install-claude-cli" "install" "claude-cli" "all-open-race" "direct" 1 1 1 "$EXE" install --target claude-cli
run_case "wsl-install-antigravity-cli" "install" "antigravity-cli" "r2-mirror-pool" "direct" 1 1 1 timeout 600 "$EXE" install --target antigravity-cli

# 3b/3c. Historical pinned-version downgrade + real upgrade lifecycle (zero config writes)
VERSION_CHECK_CMD='
exe="$1"; mode="$2"; target="$3"; ver="$4"
check_ver() {
  local doc_out
  doc_out="$("$exe" doctor --json --target "$target")" || { printf "%s\n" "$doc_out"; return 1; }
  python3 -c '\''import json,re,sys
a=json.loads(sys.argv[1]).get("report",{}).get("agents",{}).get(sys.argv[2],{})
v=str(a.get("version","")).strip(); pat=r"(?<![0-9.])"+re.escape(sys.argv[4])+r"(?![0-9.])"
ok=bool(a.get("installed")) and (bool(re.search(pat,v)) if sys.argv[3]=="eq" else (bool(re.search(r"\d+\.\d+\.\d+",v)) and not bool(re.search(pat,v))))
sys.exit(0 if ok else 1)'\'' "$doc_out" "$target" "$1" "$ver" || { printf "ver check (%s %s) failed:\n%s\n" "$1" "$ver" "$doc_out"; return 1; }
}
if [ "$mode" = "pin" ]; then
  "$exe" install --target "$target" --version "$ver" || exit $?
  check_ver eq
else
  check_ver eq || { echo "pre-upgrade expected $ver"; exit 1; }
  "$exe" install --target "$target" || exit $?
  check_ver ne
fi
'
run_case "wsl-install-codex-cli-pinned-version" "install-version" "codex-cli" "" "direct" 1 1 1 \
  timeout 600 bash -c "$VERSION_CHECK_CMD" _ "$EXE" pin codex-cli 0.179.0
run_case "wsl-install-claude-cli-pinned-version" "install-version" "claude-cli" "" "direct" 1 1 1 \
  timeout 600 bash -c "$VERSION_CHECK_CMD" _ "$EXE" pin claude-cli 2.1.352
run_case "wsl-upgrade-codex-cli-to-latest" "install-version" "codex-cli" "" "direct" 1 1 1 \
  timeout 600 bash -c "$VERSION_CHECK_CMD" _ "$EXE" upgrade codex-cli 0.179.0

# 4. Offline verbatim configure & pure in-memory verify across all 3 protocols
run_case "wsl-configure-codex" "configure" "codex-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" configure --target codex-cli --yes --base-url "$MOCK_HTTP/mode/ok/v1" --model gpt-5.4
run_case "wsl-configure-claude" "configure" "claude-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CLAUDE" "$EXE" configure --target claude-cli --yes --base-url "$MOCK_HTTP/mode/ok" --model claude-sonnet-4-5 --auth-mode x_api_key
run_case "wsl-configure-agy" "configure" "antigravity-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_GEMINI" "$EXE" configure --target antigravity-cli --yes --base-url "$MOCK_HTTP/mode/ok" --model gemini-2.5-pro

run_case "wsl-verify-codex-200" "verify" "codex-cli" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/ok/v1" --model gpt-5.4
run_case "wsl-verify-codex-stream-only" "verify" "codex-cli" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/stream-only/v1" --model gpt-5.4
run_case "wsl-verify-codex-402" "verify" "codex-cli" "" "direct" 1 1 0 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/err402/v1" --model gpt-5.4
run_case "wsl-verify-codex-429" "verify" "codex-cli" "" "direct" 1 1 0 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/err429/v1" --model gpt-5.4
run_case "wsl-verify-claude-dual-bearer" "verify" "claude-cli" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_CLAUDE" "$EXE" verify --target claude-cli --base-url "$MOCK_HTTP/mode/bearer-only" --model claude-sonnet-4-5 --auth-mode x_api_key
run_case "wsl-verify-agy-200" "verify" "antigravity-cli" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_GEMINI" "$EXE" verify --target antigravity-cli --base-url "$MOCK_HTTP/mode/ok" --model gemini-2.5-pro

# 5. OAuth lossless switch
mkdir -p "$HOME/.codex"
printf '{"tokens":{"access_token":"wsl-oauth-token"}}\n' > "$HOME/.codex/auth.json"
run_case "wsl-login-codex-oauth-switch" "login" "codex-cli" "" "direct" 1 0 1 "$EXE" login --target codex-cli

# 6. Linux HTTPS self-update security tests (using SSL_CERT_FILE for ephemeral loopback CA)
UPD_DIR="$ISOLATED_ROOT/upd"
mkdir -p "$UPD_DIR"
cp "$BIN_DIR/agent-onboard-old" "$UPD_DIR/ao-up"
chmod +x "$UPD_DIR/ao-up"
run_case "wsl-update-reject-http" "selfupdate" "self" "" "direct" 1 1 0 "$UPD_DIR/ao-up" update --check --manifest "http://example.invalid/manifest.json"
run_case "wsl-update-https-upgrade" "selfupdate" "self" "" "direct" 1 1 1 env SSL_CERT_FILE="$CA_PEM" "$UPD_DIR/ao-up" update --manifest "$MOCK_HTTPS/update/manifest/0.2.99"
run_case "wsl-update-anti-downgrade" "selfupdate" "self" "" "direct" 1 1 1 env SSL_CERT_FILE="$CA_PEM" "$UPD_DIR/ao-up" update --manifest "$MOCK_HTTPS/update/manifest/0.2.10"
cp "$BIN_DIR/agent-onboard-old" "$UPD_DIR/ao-tamper"
chmod +x "$UPD_DIR/ao-tamper"
run_case "wsl-update-sha256-tamper-reject" "selfupdate" "self" "" "direct" 1 1 0 env SSL_CERT_FILE="$CA_PEM" "$UPD_DIR/ao-tamper" update --manifest "$MOCK_HTTPS/update/manifest/0.2.99?tamper=1"
run_case "wsl-update-redirect-downgrade-reject" "selfupdate" "self" "" "direct" 1 1 0 env SSL_CERT_FILE="$CA_PEM" "$UPD_DIR/ao-tamper" update --manifest "$MOCK_HTTPS/update/manifest/0.2.99?redirect_http=1"

# 7. Linux RC file edge case (no trailing newline + custom exports preserved on uninstall)
printf 'export MY_CUSTOM_VAR="keep_me"' > "$HOME/.bashrc"
run_case "wsl-rc-no-trailing-newline-install" "dirty-system" "codex-cli" "" "direct" 1 0 1 timeout 120 "$EXE" install --target codex-cli --version 0.179.0
if grep -q '^export MY_CUSTOM_VAR="keep_me"$' "$HOME/.bashrc" && grep -q 'agent-onboard' "$HOME/.bashrc"; then
  record_result "wsl-rc-custom-export-preserved" "wsl" 1 "dirty-system" "bashrc" "" "direct" "PASS" 1 0 "custom export intact on its own line and managed PATH appended" "" "" "true"
else
  record_result "wsl-rc-custom-export-preserved" "wsl" 1 "dirty-system" "bashrc" "" "direct" "FAIL" 1 1 "custom export corrupted or managed PATH not appended!" "bashrc check failed" "" "true"
fi

# 8. Linux Interactive Citizen-Menu PTY test (zero-arg TTY render + clean quit + zero config write)
if command -v python3 >/dev/null 2>&1; then
  fp_pty_before="$(config_fingerprint)"
  t0="$(now_ms)"
  set +e
  python3 - "$EXE" "$ISOLATED_ROOT" <<'PYEOF' >"$ISOLATED_ROOT/pty.log" 2>&1
import os, pty, select, subprocess, sys, time
exe = sys.argv[1]
root = sys.argv[2]

env = os.environ.copy()
pty_home = os.path.join(root, "pty-home")
os.makedirs(os.path.join(pty_home, ".config"), exist_ok=True)
env["HOME"] = pty_home
env["XDG_CONFIG_HOME"] = os.path.join(pty_home, ".config")
env["AGENT_ONBOARD_CLI"] = "1"
master, slave = pty.openpty()
p = subprocess.Popen([exe], stdin=slave, stdout=slave, stderr=slave, env=env, close_fds=True, start_new_session=True)
os.close(slave)
buf = b""
menu_ready = False
deadline = time.time() + 15
while time.time() < deadline:
    r, _, _ = select.select([master], [], [], 0.2)
    if r:
        try:
            chunk = os.read(master, 4096)
            if not chunk:
                break
            buf += chunk
            if b"Select [0-" in buf or "请选择 [0-".encode("utf-8") in buf:
                menu_ready = True
                os.write(master, b"0\n")
                break
        except OSError:
            break
    if p.poll() is not None:
        break
if not menu_ready and p.poll() is None:
    os.write(master, b"\x03")
try:
    exit_code = p.wait(timeout=5)
except subprocess.TimeoutExpired:
    p.terminate()
    exit_code = p.wait(timeout=5)
while True:
    r, _, _ = select.select([master], [], [], 0.1)
    if not r:
        break
    try:
        chunk = os.read(master, 4096)
        if not chunk:
            break
        buf += chunk
    except OSError:
        break
os.close(master)
print("PTY_EXIT:", exit_code)
print("PTY_OUTPUT:", buf.decode("utf-8", "replace"))
cfg_touched = any(os.path.exists(os.path.join(pty_home, rel)) for rel in (".codex", ".claude", ".claude.json", ".gemini"))
sys.exit(0 if (menu_ready and exit_code == 0 and not cfg_touched) else 1)
PYEOF
  rc=$?
  set -e
  t1="$(now_ms)"
  fp_pty_after="$(config_fingerprint)"
  if [ "$rc" -eq 0 ] && [ "$fp_pty_before" = "$fp_pty_after" ]; then
    record_result "wsl-pty-interactive-menu-quit" "wsl" 1 "linux-pty" "menu" "" "direct" "PASS" $((t1-t0)) 0 "PTY citizen menu render + clean exit (zero config write)" "" "" "true"
  else
    cp "$ISOLATED_ROOT/pty.log" "$ARTIFACTS_DIR/wsl-pty-interactive-menu-quit.log"
    record_result "wsl-pty-interactive-menu-quit" "wsl" 1 "linux-pty" "menu" "" "direct" "FAIL" $((t1-t0)) "$rc" "PTY menu test failed" "exit=$rc" "$ARTIFACTS_DIR/wsl-pty-interactive-menu-quit.log" "true"
  fi
else
  record_result "wsl-pty-interactive-menu-quit" "wsl" 1 "linux-pty" "menu" "" "direct" "SKIP" 0 0 "python3 not available in WSL" "" "" "true"
fi

# 9. Single-mirror isolation on Linux via fault-proxy (zero sudo needed!)
MIRROR_ROUNDS=1
SOAK_ROUNDS=2
if [ "$PROFILE" = "full" ]; then
  MIRROR_ROUNDS=4
  SOAK_ROUNDS=8
fi

stop_proxy() {
  if [ -n "$PROXY_PID" ]; then
    kill "$PROXY_PID" 2>/dev/null || true
    wait "$PROXY_PID" 2>/dev/null || true
    PROXY_PID=""
  fi
}

start_proxy() {
  local port="$1"; shift
  stop_proxy
  local rfile="$ISOLATED_ROOT/proxy-$port.ready"
  local logfile="$ISOLATED_ROOT/proxy-$port.log"
  rm -f "$rfile"
  "$HELPER" fault-proxy -addr "127.0.0.1:$port" -ready-file "$rfile" "$@" >"$logfile" 2>&1 &
  PROXY_PID=$!
  for _ in $(seq 1 40); do
    if [ -s "$rfile" ]; then
      return 0
    fi
    if ! kill -0 "$PROXY_PID" 2>/dev/null; then
      wait "$PROXY_PID" 2>/dev/null || true
      PROXY_PID=""
      break
    fi
    sleep 0.1
  done
  echo "ERROR: fault-proxy failed to start on 127.0.0.1:$port" >&2
  [ -f "$logfile" ] && cat "$logfile" >&2
  stop_proxy
  return 1
}

NODE_HOSTS=("nodejs.org" "npmmirror.com" "mirrors.cloud.tencent.com" "mirrors.tuna.tsinghua.edu.cn")
NPM_HOSTS=("registry.npmjs.org" "registry.npmmirror.com" "mirrors.cloud.tencent.com")

for round in $(seq 1 "$MIRROR_ROUNDS"); do
  for nh in "${NODE_HOSTS[@]}"; do
    reset_app_state 0
    block_list=""
    for h in "${NODE_HOSTS[@]}"; do
      [ "$h" = "$nh" ] && continue
      block_list="${block_list:+$block_list,}$h"
    done
    if start_proxy 18910 -block-hosts "$block_list"; then
      run_case "wsl-r${round}-node-${nh}" "mirror-node" "node+codex-cli" "$nh" "single-mirror" "$round" 1 1 \
        env HTTP_PROXY="http://127.0.0.1:18910" HTTPS_PROXY="http://127.0.0.1:18910" timeout 360 "$EXE" install --target codex-cli
    else
      record_result "wsl-r${round}-node-${nh}" "wsl" "$round" "mirror-node" "node+codex-cli" "$nh" "single-mirror" "FAIL" 0 -1 "fault-proxy failed to start on 18910" "proxy startup failure" "$ISOLATED_ROOT/proxy-18910.log" "true"
    fi
  done

  for npmh in "${NPM_HOSTS[@]}"; do
    "$EXE" uninstall --target codex-cli --yes >/dev/null 2>&1 || true
    block_list=""
    for h in "${NPM_HOSTS[@]}"; do
      [ "$h" = "$npmh" ] && continue
      block_list="${block_list:+$block_list,}$h"
    done
    if start_proxy 18911 -block-hosts "$block_list"; then
      run_case "wsl-r${round}-npm-${npmh}-codex" "mirror-npm" "codex-cli" "$npmh" "single-mirror" "$round" 1 1 \
        env HTTP_PROXY="http://127.0.0.1:18911" HTTPS_PROXY="http://127.0.0.1:18911" timeout 360 "$EXE" install --target codex-cli
    else
      record_result "wsl-r${round}-npm-${npmh}-codex" "wsl" "$round" "mirror-npm" "codex-cli" "$npmh" "single-mirror" "FAIL" 0 -1 "fault-proxy failed to start on 18911" "proxy startup failure" "$ISOLATED_ROOT/proxy-18911.log" "true"
    fi
  done
done

# 10. Linux Network Chaos: Dead proxy fast failure + Flaky throttle/drop resume
stop_proxy
run_case "wsl-deadproxy-update-check" "network-proxy" "self" "" "dead-proxy-refused" 1 1 0 \
  env HTTP_PROXY="http://127.0.0.1:17890" HTTPS_PROXY="http://127.0.0.1:17890" "$EXE" update --check

reset_app_state 0
if start_proxy 18912 -latency-ms 500 -throttle-kbps 600 -drop-first-kb 512 -drop-count 1; then
  run_case "wsl-flaky-drop-install-codex" "network-flaky" "codex-cli" "domestic-race" "latency500ms-600kbps-drop1" 1 1 1 \
    env HTTP_PROXY="http://127.0.0.1:18912" HTTPS_PROXY="http://127.0.0.1:18912" timeout 600 "$EXE" install --target codex-cli
else
  record_result "wsl-flaky-drop-install-codex" "wsl" 1 "network-flaky" "codex-cli" "domestic-race" "latency500ms-600kbps-drop1" "FAIL" 0 -1 "fault-proxy failed to start on 18912" "proxy startup failure" "$ISOLATED_ROOT/proxy-18912.log" "true"
fi
stop_proxy

# 11. Dirty Linux environments: corrupt JSON/TOML backup-and-repair, Chinese + spaces path
mkdir -p "$HOME/.claude" "$HOME/.codex"
printf '{broken json truncated' > "$HOME/.claude/settings.json"
printf '[broken toml\n' > "$HOME/.codex/config.toml"
run_case "wsl-dirty-corrupt-claude-repair" "dirty-config" "claude-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CLAUDE" "$EXE" configure --target claude-cli --yes --base-url "$MOCK_HTTP/mode/ok" --model claude-sonnet-4-5
if [ -f "$HOME/.claude/settings.json.corrupt" ] && [ ! -d "$HOME/.claude/backup-agent-onboard" ]; then
  record_result "wsl-dirty-corrupt-claude-bak" "wsl" 1 "dirty-config" "claude-cli" "" "direct" "PASS" 1 0 "corrupt settings.json backed up in-place & no backup dir" "" "" "true"
else
  record_result "wsl-dirty-corrupt-claude-bak" "wsl" 1 "dirty-config" "claude-cli" "" "direct" "FAIL" 1 1 "missing settings.json.corrupt or unexpected backup dir" "backup check failed" "" "true"
fi
run_case "wsl-dirty-corrupt-codex-repair" "dirty-config" "codex-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" configure --target codex-cli --yes --base-url "$MOCK_HTTP/mode/ok/v1" --model gpt-5.4
if [ -f "$HOME/.codex/config.toml.corrupt" ] && [ ! -d "$HOME/.codex/backup-agent-onboard" ]; then
  record_result "wsl-dirty-corrupt-codex-bak" "wsl" 1 "dirty-config" "codex-cli" "" "direct" "PASS" 1 0 "corrupt config.toml backed up in-place & no backup dir" "" "" "true"
else
  record_result "wsl-dirty-corrupt-codex-bak" "wsl" 1 "dirty-config" "codex-cli" "" "direct" "FAIL" 1 1 "missing config.toml.corrupt or unexpected backup dir" "backup check failed" "" "true"
fi

CN_DIR="$ISOLATED_ROOT/测试 空间 (v1)"
mkdir -p "$CN_DIR"
cp "$EXE" "$CN_DIR/agent-onboard"
chmod +x "$CN_DIR/agent-onboard"
run_case "wsl-chinese-space-path-doctor" "dirty-system" "" "" "direct" 1 1 1 "$CN_DIR/agent-onboard" doctor --json

# 12. Multi-round Linux lifecycle soak
for round in $(seq 1 "$SOAK_ROUNDS"); do
  reset_app_state 0
  run_case "wsl-soak-r${round}-install-uninstall" "soak" "codex+claude" "all-open-race" "direct" "$round" 1 1 bash -c '
    set -e
    "$1" install --target codex-cli
    "$1" install --target claude-cli
    "$1" uninstall --target codex-cli --yes
    "$1" uninstall --target claude-cli --yes
    if [ -d "$HOME/.config/agent-onboard/runtimes/node" ]; then
      "$1" uninstall --target node --yes
    fi
  ' _ "$EXE"
done

# 13. Self uninstall (standalone copy + sibling preservation)
SELF_DIR="$ISOLATED_ROOT/self-test"
mkdir -p "$SELF_DIR"
cp "$EXE" "$SELF_DIR/agent-onboard"
chmod +x "$SELF_DIR/agent-onboard"
echo "keep-me" > "$SELF_DIR/sibling.txt"
run_case "wsl-uninstall-self-standalone" "uninstall" "self" "" "direct" 1 1 1 "$SELF_DIR/agent-onboard" uninstall --target self --yes
if [ ! -e "$SELF_DIR/agent-onboard" ] && [ -f "$SELF_DIR/sibling.txt" ]; then
  record_result "wsl-uninstall-self-verify-files" "wsl" 1 "uninstall" "self" "" "direct" "PASS" 1 0 "binary removed & sibling kept" "" "" "true"
else
  record_result "wsl-uninstall-self-verify-files" "wsl" 1 "uninstall" "self" "" "direct" "FAIL" 1 1 "self uninstall file state wrong" "exe or sibling mismatch" "" "true"
fi

# 14. Global redaction audit across Linux logs & artifacts
run_case "wsl-global-redaction-audit" "security" "" "" "direct" 1 1 1 \
  "$HELPER" scan-secrets -root "$ARTIFACTS_DIR" -needles "$SECRET_CODEX,$SECRET_CLAUDE,$SECRET_GEMINI,$SECRET_PROXY"

# Write done flag
cat > "$OUT_DIR/done-wsl.json" <<EOF
{
  "furnace": "wsl",
  "status": "COMPLETED",
  "finished_at": "$(date -u +"%Y-%m-%dT%H:%M:%SZ")",
  "total": $TOTAL_CNT,
  "pass": $PASS_CNT,
  "fail": $FAIL_CNT,
  "warn": $WARN_CNT,
  "skip": $SKIP_CNT
}
EOF
echo "=== WSL Linux Bench Finished: PASS=$PASS_CNT FAIL=$FAIL_CNT WARN=$WARN_CNT SKIP=$SKIP_CNT ==="
