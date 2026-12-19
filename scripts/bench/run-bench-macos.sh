#!/usr/bin/env bash
# macOS Exhaustive Real-World Bench Suite (Bash 3.2-safe, Zero-Trace Isolated HOME)
# Runs natively on macOS (Apple Silicon arm64 & Intel amd64) with zero PowerShell or Homebrew deps.
#
# Usage:
#   bash scripts/bench/run-bench-macos.sh --profile smoke
#   bash scripts/bench/run-bench-macos.sh --profile full
#   bash scripts/bench/run-bench-macos.sh --profile full --live-codex-app
#   bash scripts/bench/run-bench-macos.sh --profile smoke --skip-build

set -uo pipefail

PROFILE="full"
SKIP_BUILD="0"
LIVE_CODEX_APP="0"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --profile)
      shift
      PROFILE="${1:-full}"
      ;;
    --profile=*)
      PROFILE="${1#--profile=}"
      ;;
    --skip-build)
      SKIP_BUILD="1"
      ;;
    --live-codex-app)
      LIVE_CODEX_APP="1"
      ;;
    -h|--help)
      echo "Usage: bash scripts/bench/run-bench-macos.sh [--profile smoke|full] [--skip-build] [--live-codex-app]"
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 2
      ;;
  esac
  shift
done

if [ "$PROFILE" != "smoke" ] && [ "$PROFILE" != "full" ]; then
  echo "Invalid --profile '$PROFILE' (expected smoke or full)" >&2
  exit 2
fi

if [ "$(uname -s)" != "Darwin" ]; then
  echo "Warning: run-bench-macos.sh is designed for macOS (Darwin); current OS is $(uname -s)." >&2
fi

RAW_ARCH="$(uname -m)"
case "$RAW_ARCH" in
  arm64|aarch64) GOARCH_TARGET="arm64" ;;
  x86_64|amd64)  GOARCH_TARGET="amd64" ;;
  *)
    echo "Unsupported macOS architecture: $RAW_ARCH" >&2
    exit 1
    ;;
esac

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_DIR="$(cd "$SCRIPT_DIR/../.." && pwd -P)"
PAYLOAD_DIR="$SCRIPT_DIR/payload/darwin-$GOARCH_TARGET"
RUN_ID="run-$(date +"%Y%m%d-%H%M%S")-macos-$PROFILE"
OUT_DIR="$SCRIPT_DIR/runs/$RUN_ID"
RESULTS_FILE="$OUT_DIR/results.jsonl"
ARTIFACTS_DIR="$OUT_DIR/artifacts/macos"
mkdir -p "$PAYLOAD_DIR" "$OUT_DIR" "$ARTIFACTS_DIR"

ORIG_HOME="${HOME:-}"
ORIG_PATH="${PATH:-}"

# Capture real host fingerprint BEFORE running anything so we can assert ZERO host mutation at exit.
HOST_FP_BEFORE_FILE="$ARTIFACTS_DIR/host-fp-before.txt"
HOST_FP_AFTER_FILE="$ARTIFACTS_DIR/host-fp-after.txt"
HOST_FP_DIFF_FILE="$ARTIFACTS_DIR/host-fp.diff"
host_fingerprint() {
  local snap_file="${1:-}"
  local out=""
  local p=""
  for p in \
    "$ORIG_HOME/.codex" \
    "$ORIG_HOME/.claude" \
    "$ORIG_HOME/.claude.json" \
    "$ORIG_HOME/.gemini" \
    "$ORIG_HOME/.zshrc"; do
    if [ -f "$p" ]; then
      out="$out
$p:$(shasum -a 256 "$p" 2>/dev/null | awk '{print $1}')"
    elif [ -d "$p" ]; then
      out="$out
$p:$(find "$p" -maxdepth 3 -type f -exec shasum -a 256 {} + 2>/dev/null | sort)"
    else
      out="$out
$p:ABSENT"
    fi
  done
  for p in \
    "$ORIG_HOME/Applications/Codex.app" \
    "$ORIG_HOME/Applications/ChatGPT.app" \
    "$ORIG_HOME/Library/Application Support/agent-onboard" \
    "/Applications/Codex.app" \
    "/Applications/ChatGPT.app"; do
    if [ -e "$p" ] || [ -L "$p" ]; then
      out="$out
$p:$(stat -f '%m:%z:%p' "$p" 2>/dev/null || echo exists)"
      if [ -f "$p/Contents/Info.plist" ]; then
        out="$out:$(shasum -a 256 "$p/Contents/Info.plist" 2>/dev/null | awk '{print $1}')"
      elif [ -d "$p" ]; then
        out="$out:count=$(ls -A "$p" 2>/dev/null | wc -l | tr -d ' ')"
      fi
    else
      out="$out
$p:ABSENT"
    fi
  done
  if [ -n "$snap_file" ]; then
    printf '%s\n' "$out" > "$snap_file"
  fi
  printf '%s' "$out" | shasum -a 256 | awk '{print $1}'
}

HOST_FP_BEFORE="$(host_fingerprint "$HOST_FP_BEFORE_FILE")"

# Strictly isolated temporary root (canonicalized via pwd -P to avoid /tmp -> /private/tmp drift).
# Created before any build/bootstrap step so temporary Go toolchains/caches are always cleaned up on exit.
RAW_ISOLATED="$(mktemp -d "${TMPDIR:-/tmp}/ao-macos-bench.XXXXXX")" || exit 1
ISOLATED_ROOT="$(cd "$RAW_ISOLATED" && pwd -P)" || exit 1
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
  [ -n "${MOCK_PID:-}" ] && kill "$MOCK_PID" 2>/dev/null || true
  [ -n "${PROXY_PID:-}" ] && kill "$PROXY_PID" 2>/dev/null || true
  if [ -n "${ISOLATED_ROOT:-}" ]; then
    chmod -R u+rwx "$ISOLATED_ROOT" 2>/dev/null || true
    rm -rf "$ISOLATED_ROOT" 2>/dev/null || true
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

has_prebuilt_binaries() {
  local b=""
  for b in agent-onboard agent-onboard-old agent-onboard-new bench-helper; do
    if [ ! -s "$PAYLOAD_DIR/$b" ]; then
      return 1
    fi
  done
  return 0
}

has_fresh_prebuilt_binaries() {
  has_prebuilt_binaries || return 1
  if [ "$REPO_DIR/go.mod" -nt "$PAYLOAD_DIR/agent-onboard" ]; then
    return 1
  fi
  local newer_src=""
  newer_src="$(find "$REPO_DIR/cmd" "$REPO_DIR/internal" "$SCRIPT_DIR/helper" -name '*.go' -newer "$PAYLOAD_DIR/agent-onboard" 2>/dev/null || true)"
  [ -z "$newer_src" ]
}

find_go_bin() {
  if command -v go >/dev/null 2>&1; then
    command -v go
    return 0
  fi
  local cand=""
  for cand in \
    "/usr/local/go/bin/go" \
    "/opt/homebrew/bin/go" \
    "/usr/local/bin/go" \
    "$ORIG_HOME/go/bin/go" \
    "$ORIG_HOME/.local/go/bin/go"; do
    if [ -x "$cand" ]; then
      printf '%s\n' "$cand"
      return 0
    fi
  done
  return 1
}

BOOTSTRAPPED_GO_ROOT=""
BOOTSTRAPPED_GO_BIN=""

bootstrap_portable_go() {
  local go_ver="1.23.8"
  local tarball="go${go_ver}.darwin-${GOARCH_TARGET}.tar.gz"
  local expected_sha=""
  case "$GOARCH_TARGET" in
    arm64) expected_sha="d4f53dcaecd67d9d2926eab7c3d674030111c2491e68025848f6839e04a4d3d1" ;;
    amd64) expected_sha="4a0f0a5eb539013c1f4d989e0864aed45973c0a9d4b655ff9fd56013e74c1303" ;;
    *) return 1 ;;
  esac
  local boot_dir="$ISOLATED_ROOT/go-bootstrap"
  local tar_path="$boot_dir/$tarball"
  mkdir -p "$boot_dir"
  local base_url=""
  local downloaded="0"
  echo "[1/3] Go toolchain not found; downloading portable Go ${go_ver} (darwin/${GOARCH_TARGET}) into temp sandbox (zero host install, auto-deleted on exit) ..."
  for base_url in \
    "https://golang.google.cn/dl" \
    "https://mirrors.aliyun.com/golang" \
    "https://go.dev/dl"; do
    echo "      Trying ${base_url}/${tarball} ..."
    rm -f "$tar_path"
    if curl -fSL --connect-timeout 15 --max-time 300 --progress-bar "${base_url}/${tarball}" -o "$tar_path"; then
      local got_sha=""
      got_sha="$(shasum -a 256 "$tar_path" 2>/dev/null | awk '{print $1}')"
      if [ "$got_sha" = "$expected_sha" ]; then
        downloaded="1"
        break
      fi
      echo "      Warning: SHA256 mismatch from ${base_url} (got ${got_sha:-none}), trying next mirror..." >&2
      rm -f "$tar_path"
    fi
  done
  if [ "$downloaded" != "1" ]; then
    echo "Error: failed to download verified Go ${go_ver} archive from all mirrors." >&2
    return 1
  fi
  echo "      Extracting portable Go ${go_ver} ..."
  tar -xzf "$tar_path" -C "$boot_dir" || return 1
  rm -f "$tar_path"
  BOOTSTRAPPED_GO_ROOT="$boot_dir/go"
  BOOTSTRAPPED_GO_BIN="$BOOTSTRAPPED_GO_ROOT/bin/go"
  [ -x "$BOOTSTRAPPED_GO_BIN" ]
}

build_darwin_binaries() {
  local go_bin="$1"
  local isolate_env="${2:-0}"
  echo "[1/3] Building native darwin/$GOARCH_TARGET binaries into $PAYLOAD_DIR ..."
  (
    if [ "$isolate_env" = "1" ]; then
      mkdir -p "$ISOLATED_ROOT/go-home" "$ISOLATED_ROOT/go-env/gopath" "$ISOLATED_ROOT/go-env/gocache" "$ISOLATED_ROOT/go-env/gomodcache" "$ISOLATED_ROOT/tmp"
      export HOME="$ISOLATED_ROOT/go-home"
      export GOROOT="$BOOTSTRAPPED_GO_ROOT"
      export GOPATH="$ISOLATED_ROOT/go-env/gopath"
      export GOCACHE="$ISOLATED_ROOT/go-env/gocache"
      export GOMODCACHE="$ISOLATED_ROOT/go-env/gomodcache"
      export GOENV="$ISOLATED_ROOT/go-env/env"
      export GOTMPDIR="$ISOLATED_ROOT/tmp"
      export GOTELEMETRY="off"
      export GOTOOLCHAIN="local"
      export GOPROXY="${GOPROXY:-https://goproxy.cn,https://proxy.golang.org,direct}"
      export GOSUMDB="${GOSUMDB:-sum.golang.google.cn}"
    fi
    export CGO_ENABLED=0
    export GOOS=darwin
    export GOARCH="$GOARCH_TARGET"
    cd "$REPO_DIR" || exit 1
    "$go_bin" build -buildvcs=false -ldflags "-s -w -X 'main.version=0.2.25-bench'" -o "$PAYLOAD_DIR/agent-onboard" ./cmd/agent-onboard || exit 1
    "$go_bin" build -buildvcs=false -ldflags "-s -w -X 'main.version=0.2.10'" -o "$PAYLOAD_DIR/agent-onboard-old" ./cmd/agent-onboard || exit 1
    "$go_bin" build -buildvcs=false -ldflags "-s -w -X 'main.version=0.2.99'" -o "$PAYLOAD_DIR/agent-onboard-new" ./cmd/agent-onboard || exit 1
    cd "$SCRIPT_DIR/helper" || exit 1
    "$go_bin" build -buildvcs=false -ldflags "-s -w" -o "$PAYLOAD_DIR/bench-helper" . || exit 1
  ) || return 1
  if [ "$isolate_env" = "1" ]; then
    chmod -R u+rwx "$ISOLATED_ROOT/go-bootstrap" "$ISOLATED_ROOT/go-env" "$ISOLATED_ROOT/go-home" 2>/dev/null || true
    rm -rf "$ISOLATED_ROOT/go-bootstrap" "$ISOLATED_ROOT/go-env" "$ISOLATED_ROOT/go-home" 2>/dev/null || true
  fi
}

# Build native darwin candidate binaries using host Go toolchain (before restricting PATH),
# reuse fresh prebuilt payloads when Go is absent, or bootstrap a temporary portable Go inside $ISOLATED_ROOT.
if [ "$SKIP_BUILD" != "1" ]; then
  GO_BIN="$(find_go_bin || true)"
  if [ -n "$GO_BIN" ]; then
    build_darwin_binaries "$GO_BIN" 0 || exit 1
  elif has_fresh_prebuilt_binaries; then
    echo "[1/3] Go toolchain not found; reusing up-to-date prebuilt darwin/$GOARCH_TARGET binaries from $PAYLOAD_DIR ..."
  else
    bootstrap_portable_go || exit 1
    build_darwin_binaries "$BOOTSTRAPPED_GO_BIN" 1 || exit 1
  fi
fi

for req_bin in agent-onboard agent-onboard-old agent-onboard-new bench-helper; do
  if [ ! -s "$PAYLOAD_DIR/$req_bin" ]; then
    echo "Error: missing binary $PAYLOAD_DIR/$req_bin" >&2
    exit 1
  fi
done

BIN_DIR="$ISOLATED_ROOT/bin"
mkdir -p "$BIN_DIR"
cp "$PAYLOAD_DIR/agent-onboard" "$BIN_DIR/agent-onboard"
cp "$PAYLOAD_DIR/agent-onboard-old" "$BIN_DIR/agent-onboard-old"
cp "$PAYLOAD_DIR/agent-onboard-new" "$BIN_DIR/agent-onboard-new"
cp "$PAYLOAD_DIR/bench-helper" "$BIN_DIR/bench-helper"
chmod +x "$BIN_DIR/agent-onboard" "$BIN_DIR/agent-onboard-old" "$BIN_DIR/agent-onboard-new" "$BIN_DIR/bench-helper"
if command -v xattr >/dev/null 2>&1; then
  xattr -d com.apple.quarantine "$BIN_DIR/agent-onboard" "$BIN_DIR/agent-onboard-old" "$BIN_DIR/agent-onboard-new" "$BIN_DIR/bench-helper" 2>/dev/null || true
fi

EXE="$BIN_DIR/agent-onboard"
HELPER="$BIN_DIR/bench-helper"

export HOME="$ISOLATED_ROOT/home"
export TMPDIR="$ISOLATED_ROOT/tmp"
export SHELL="/bin/zsh"
export AGENT_ONBOARD_CLI="1"
export AGENT_ONBOARD_MACOS_APPS_DIR="$ISOLATED_ROOT/sys-apps"
unset CODEX_HOME CLAUDE_CONFIG_DIR AGENT_ONBOARD_HOME AGENT_ONBOARD_CODEX_APP_URL AGENT_ONBOARD_API_KEY OPENAI_API_KEY ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN CLAUDE_CODE_OAUTH_TOKEN GEMINI_API_KEY HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy NO_PROXY no_proxy

APP_DIR="$HOME/Library/Application Support/agent-onboard"
mkdir -p "$HOME/Applications" "$HOME/Library/Application Support" "$TMPDIR" "$AGENT_ONBOARD_MACOS_APPS_DIR"

# Build allowlisted SYSBIN_DIR containing ONLY stock macOS system tools:
# - Excludes /opt/homebrew/bin, /usr/local/bin, host node/npm/codex/claude/agy
# - Excludes /usr/bin/open (prevents LaunchServices/Dock/cfprefsd pollution)
# - Stubs `security` to exit 44 (errSecItemNotFound) so real macOS Login Keychain is NEVER probed
SYSBIN_DIR="$ISOLATED_ROOT/sysbin"
mkdir -p "$SYSBIN_DIR"
SYS_PROBE_PATH="/usr/bin:/bin:/usr/sbin:/sbin"
for _tool in \
  bash sh zsh tar gzip gunzip curl perl python3 grep awk sed mktemp chmod rm cp mv mkdir cat \
  find sort shasum du date sleep env kill dirname basename uname readlink tr head tail wc \
  ln which id ps pgrep cut tee true false test printf echo stty touch stat ls df pwd whoami \
  hostname xargs mkfifo tput clear getconf ditto codesign plutil sw_vers sysctl xcode-select; do
  _resolved="$(PATH="$SYS_PROBE_PATH" type -P "$_tool" 2>/dev/null || true)"
  if [ -n "$_resolved" ] && [ -x "$_resolved" ]; then
    ln -sf "$_resolved" "$SYSBIN_DIR/$_tool"
  fi
done
cat > "$SYSBIN_DIR/security" <<'STUBEOF'
#!/bin/sh
exit 44
STUBEOF
chmod +x "$SYSBIN_DIR/security"

export PATH="$SYSBIN_DIR"

now_ms() {
  "$HELPER" now-ms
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
  local snap_file="${1:-}"
  local out=""
  local p=""
  local chunk=""
  for p in "$HOME/.codex" "$HOME/.claude" "$HOME/.claude.json" "$HOME/.gemini/antigravity-cli" "$HOME/.gemini/config"; do
    if [ -e "$p" ]; then
      chunk="$(find "$p" -type f ! -path '*/.codex/tmp/*' -exec shasum -a 256 {} + 2>/dev/null | sort)"
      if [ -n "$chunk" ]; then
        out="${out}${chunk}
"
      fi
    fi
  done
  if [ -n "$snap_file" ]; then
    printf '%s' "$out" > "$snap_file"
  fi
  printf '%s' "$out" | shasum -a 256 | awk '{print $1}'
}

app_dir_mb() {
  if [ -d "$APP_DIR" ]; then
    du -sk "$APP_DIR" 2>/dev/null | awk '{printf "%.2f", $1/1024}'
  else
    printf '0'
  fi
}

zshrc_fingerprint() {
  if [ -f "$HOME/.zshrc" ]; then
    shasum -a 256 "$HOME/.zshrc" 2>/dev/null | awk '{print $1}'
  else
    printf 'ABSENT'
  fi
}

reset_app_state() {
  local keep_cfg="${1:-0}"
  chmod -R u+rwx "$APP_DIR" "$HOME/Applications" "$AGENT_ONBOARD_MACOS_APPS_DIR" 2>/dev/null || true
  rm -rf "$APP_DIR" "$HOME/Applications/Codex.app" "$HOME/Applications/ChatGPT.app" "$AGENT_ONBOARD_MACOS_APPS_DIR/Codex.app" "$AGENT_ONBOARD_MACOS_APPS_DIR/ChatGPT.app" 2>/dev/null || true
  if [ "$keep_cfg" != "1" ]; then
    rm -rf "$HOME/.codex" "$HOME/.claude" "$HOME/.claude.json" "$HOME/.gemini" 2>/dev/null || true
  fi
}

record_result() {
  local case_id="$1" suite="$2" round="$3" dim="$4" target="$5" mirror="$6" netprof="$7"
  local status="$8" dur_ms="$9" exit_code="${10}" summary="${11}" err_snip="${12}" art="${13}" leak_ok="${14}"
  local disk_delta_mb="${15:-0}" cfg_diff="${16:-}" path_diff="${17:-}"
  TOTAL_CNT=$((TOTAL_CNT + 1))
  case "$status" in
    PASS) PASS_CNT=$((PASS_CNT + 1)) ;;
    FAIL) FAIL_CNT=$((FAIL_CNT + 1)) ;;
    WARN) WARN_CNT=$((WARN_CNT + 1)) ;;
    SKIP) SKIP_CNT=$((SKIP_CNT + 1)) ;;
  esac
  local ts
  ts="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
  local cache_mb="0"
  if [ -d "$APP_DIR/cache/npm-cache" ]; then
    cache_mb="$(du -sm "$APP_DIR/cache/npm-cache" 2>/dev/null | awk '{print $1}')"
    cache_mb="${cache_mb:-0}"
  fi
  printf '{"timestamp":"%s","platform":"macos-darwin","furnace":"macos-%s","case_id":"%s","suite":"%s","round":%s,"dimension":"%s","target":"%s","mirror":"%s","network_profile":"%s","status":"%s","duration_ms":%s,"exit_code":%s,"disk_delta_mb":%s,"npm_cache_mb":%s,"config_diff":"%s","path_diff":"%s","leak_check_pass":%s,"summary":"%s","error_snippet":"%s","artifact_path":"%s"}\n' \
    "$ts" "$GOARCH_TARGET" "$(json_escape "$case_id")" "$(json_escape "$suite")" "$round" "$(json_escape "$dim")" \
    "$(json_escape "$target")" "$(json_escape "$mirror")" "$(json_escape "$netprof")" \
    "$status" "$dur_ms" "$exit_code" "$disk_delta_mb" "$cache_mb" "$(json_escape "$cfg_diff")" "$(json_escape "$path_diff")" "$leak_ok" \
    "$(json_escape "$summary")" "$(json_escape "$err_snip")" "$(json_escape "$art")" \
    >> "$RESULTS_FILE"
  echo "  [$status] [macos-$GOARCH_TARGET] $case_id (${dur_ms}ms) $summary"
}

check_secret_leak() {
  local file="$1"
  local sec=""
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
  local fp_before fp_after disk_before disk_after disk_delta path_before path_after cfg_diff="" path_diff=""
  local t0 t1 dur rc=0 status="PASS" err_snip="" art="" leak_ok="true"
  local tmp_log="$ISOLATED_ROOT/last.log"
  local cfg_before_file="$ISOLATED_ROOT/cfg-before.txt"
  local cfg_after_file="$ISOLATED_ROOT/cfg-after.txt"
  fp_before="$(config_fingerprint "$cfg_before_file")"
  disk_before="$(app_dir_mb)"
  path_before="$(zshrc_fingerprint)"
  t0="$(now_ms)"
  "$@" >"$tmp_log" 2>&1
  rc=$?
  t1="$(now_ms)"
  dur=$((t1 - t0))
  fp_after="$(config_fingerprint "$cfg_after_file")"
  disk_after="$(app_dir_mb)"
  disk_delta="$(awk -v a="$disk_after" -v b="$disk_before" 'BEGIN{printf "%.2f", a-b}')"
  path_after="$(zshrc_fingerprint)"
  if [ "$fp_before" != "$fp_after" ]; then
    cfg_diff="$(diff -u "$cfg_before_file" "$cfg_after_file" 2>/dev/null | grep -E '^[+-][^+-]' | head -n 6 | tr '\n' ';' || printf 'changed')"
  fi
  if [ "$path_before" != "$path_after" ]; then
    path_diff="zshrc:$path_before->$path_after"
  fi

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

  record_result "$case_id" "macos" "$round" "$dim" "$target" "$mirror" "$netprof" "$status" "$dur" "$rc" "exit=$rc" "$err_snip" "$art" "$leak_ok" "$disk_delta" "$cfg_diff" "$path_diff"
}

# Start local macOS Mock API on an ephemeral loopback port (avoids host port conflicts)
READY_FILE="$ISOLATED_ROOT/mock.ready"
"$HELPER" mock-api -addr 127.0.0.1:0 -bin-darwin "$BIN_DIR/agent-onboard-new" -darwin-arch "$GOARCH_TARGET" -ready-file "$READY_FILE" >"$ISOLATED_ROOT/mock.log" 2>&1 &
MOCK_PID=$!
_i=0
while [ "$_i" -lt 50 ]; do
  [ -s "$READY_FILE" ] && break
  sleep 0.1
  _i=$((_i + 1))
done
if [ ! -s "$READY_FILE" ]; then
  echo "Error: mock-api failed to start; see $ISOLATED_ROOT/mock.log" >&2
  exit 1
fi
MOCK_HTTP="http://$(cat "$READY_FILE")"

echo "[2/3] === macOS Bench Suite Starting (Arch=$GOARCH_TARGET, Profile=$PROFILE, HOME=$HOME) ==="

# 1. Delivery script syntax checks (sh / bash 3.2 / zsh)
run_case "mac-install-sh-syntax" "delivery" "install.sh" "" "direct" 1 1 1 sh -n "$REPO_DIR/scripts/install.sh"
run_case "mac-install-sh-bash-syntax" "delivery" "install.sh" "" "direct" 1 1 1 bash -n "$REPO_DIR/scripts/install.sh"
run_case "mac-bench-sh-bash-syntax" "delivery" "run-bench-macos.sh" "" "direct" 1 1 1 bash -n "$SCRIPT_DIR/run-bench-macos.sh"
run_case "mac-check-sources-syntax" "delivery" "check-sources.sh" "" "direct" 1 1 1 bash -n "$REPO_DIR/scripts/check-sources.sh"
if [ "$PROFILE" = "full" ]; then
  run_case "mac-check-sources-live" "delivery" "check-sources.sh" "" "direct" 1 1 1 "$HELPER" run-timeout -sec 60 -- bash "$REPO_DIR/scripts/check-sources.sh"
fi

# 2. CLI security guards & clean doctor
run_case "mac-cli-version" "cli-guard" "" "" "direct" 1 1 1 "$EXE" version
run_case "mac-cli-reject-secret-k" "cli-guard" "" "" "direct" 1 1 0 "$EXE" configure --agent codex -k "$SECRET_CODEX"
run_case "mac-cli-reject-all-uninstall" "cli-guard" "" "" "direct" 1 1 0 "$EXE" uninstall --all --yes
run_case "mac-cli-reject-restore" "cli-guard" "" "" "direct" 1 1 0 "$EXE" configure --target codex-cli --restore --yes
run_case "mac-cli-reject-workspace" "cli-guard" "" "" "direct" 1 1 0 "$EXE" workspace --target codex-cli
run_case "mac-doctor-clean-json" "inspect" "" "" "direct" 1 1 1 "$EXE" doctor --json

# 3. macOS Codex App first-class lifecycle (arm64 full mock + amd64 rejection check)
if [ "$GOARCH_TARGET" = "arm64" ]; then
  # Seed a fake ChatGPT Classic (com.openai.chat) in isolated sys-apps; it MUST never be detected, touched, or removed!
  CLASSIC_APP="$AGENT_ONBOARD_MACOS_APPS_DIR/ChatGPT.app"
  mkdir -p "$CLASSIC_APP/Contents/MacOS"
  printf '#!/bin/sh\nexit 0\n' > "$CLASSIC_APP/Contents/MacOS/ChatGPT"
  chmod +x "$CLASSIC_APP/Contents/MacOS/ChatGPT"
  cat > "$CLASSIC_APP/Contents/Info.plist" <<'PLISTEOF'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>com.openai.chat</string>
  <key>CFBundleExecutable</key><string>ChatGPT</string>
  <key>CFBundleShortVersionString</key><string>1.2026.999</string>
  <key>CFBundleVersion</key><string>999</string>
</dict></plist>
PLISTEOF

  # 3a. Reject malicious archives (com.openai.chat, S_IFLNK zip-slip, non-loopback redirect downgrade)
  run_case "mac-codex-app-reject-chatgpt-classic-zip" "codex-app" "codex-app" "mock-sparkle" "direct" 1 1 0 \
    env AGENT_ONBOARD_CODEX_APP_URL="$MOCK_HTTP/codex-app/appcast.xml?version=26.1.0&build=100&bundle_id=com.openai.chat" "$EXE" install --target codex-app
  run_case "mac-codex-app-reject-symlink-zipslip" "codex-app" "codex-app" "mock-sparkle" "direct" 1 1 0 \
    env AGENT_ONBOARD_CODEX_APP_URL="$MOCK_HTTP/codex-app/appcast.xml?version=26.1.0&build=100&zip_slip=1" "$EXE" install --target codex-app
  run_case "mac-codex-app-reject-redirect-http" "codex-app" "codex-app" "mock-sparkle" "direct" 1 1 0 \
    env AGENT_ONBOARD_CODEX_APP_URL="$MOCK_HTTP/codex-app/appcast.xml?version=26.1.0&build=100&redirect_http=1" "$EXE" install --target codex-app

  # 3b. Install ChatGPT.app (com.openai.codex) -> normalized to ~/Applications/Codex.app, zero ~/.codex writes
  run_case "mac-codex-app-install-v1" "codex-app" "codex-app" "mock-sparkle" "direct" 1 1 1 \
    env AGENT_ONBOARD_CODEX_APP_URL="$MOCK_HTTP/codex-app/appcast.xml?version=26.1.0&build=100" "$EXE" install --target codex-app
  if [ -d "$HOME/Applications/Codex.app" ] && [ -L "$HOME/Applications/Codex.app/Contents/Frameworks/Helper.framework/Versions/Current" ] && [ -d "$CLASSIC_APP" ]; then
    record_result "mac-codex-app-verify-bundle-and-classic-intact" "macos" 1 "codex-app" "codex-app" "mock-sparkle" "direct" "PASS" 1 0 "normalized Codex.app installed, symlink preserved, ChatGPT Classic untouched" "" "" "true"
  else
    record_result "mac-codex-app-verify-bundle-and-classic-intact" "macos" 1 "codex-app" "codex-app" "mock-sparkle" "direct" "FAIL" 1 1 "bundle layout or ChatGPT Classic protection check failed" "missing Codex.app/symlink/classic" "" "true"
  fi

  # 3b-2. Offline Apple TN3127 codesign -R check MUST reject unsigned mock Codex.app
  if command -v codesign >/dev/null 2>&1 && [ -d "$HOME/Applications/Codex.app" ]; then
    run_case "mac-codex-app-codesign-reject-unsigned" "codex-app" "codex-app" "" "direct" 1 1 0 \
      codesign --verify --deep --strict '-R=anchor apple generic and identifier "com.openai.codex" and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "2DC432GLL2"' -- "$HOME/Applications/Codex.app"
  fi

  # 3b-3. Binary plist (bplist00) Info.plist detection check via plutil
  if command -v plutil >/dev/null 2>&1 && [ -f "$HOME/Applications/Codex.app/Contents/Info.plist" ]; then
    if plutil -convert binary1 "$HOME/Applications/Codex.app/Contents/Info.plist" 2>/dev/null; then
      run_case "mac-codex-app-bplist-probe" "codex-app" "codex-app" "" "direct" 1 1 1 \
        bash -c '"$1" doctor --json | grep -q "\"codex-app\"" && "$1" doctor --json | grep -q "26.1.0"' _ "$EXE"
      plutil -convert xml1 "$HOME/Applications/Codex.app/Contents/Info.plist" 2>/dev/null || true
    else
      record_result "mac-codex-app-bplist-probe" "macos" 1 "codex-app" "codex-app" "" "direct" "FAIL" 1 1 "plutil -convert binary1 failed" "plutil conversion error" "" "true"
    fi
  fi

  # 3c. Idempotent re-install skip & atomic upgrade 26.1.0 -> 26.2.0
  run_case "mac-codex-app-idempotent-skip" "codex-app" "codex-app" "mock-sparkle" "direct" 1 1 1 \
    env AGENT_ONBOARD_CODEX_APP_URL="$MOCK_HTTP/codex-app/appcast.xml?version=26.1.0&build=100" "$EXE" install --target codex-app
  run_case "mac-codex-app-upgrade-v2" "codex-app" "codex-app" "mock-sparkle" "direct" 1 1 1 \
    env AGENT_ONBOARD_CODEX_APP_URL="$MOCK_HTTP/codex-app/appcast.xml?version=26.2.0&build=200" "$EXE" install --target codex-app
  _old_residue="$(find "$HOME/Applications" -maxdepth 1 \( -name 'Codex.app.old*' -o -name '.Codex.app.old*' \) 2>/dev/null || true)"
  if [ -z "$_old_residue" ]; then
    record_result "mac-codex-app-upgrade-no-old-residue" "macos" 1 "codex-app" "codex-app" "mock-sparkle" "direct" "PASS" 1 0 "zero .old residue after atomic swap" "" "" "true"
  else
    record_result "mac-codex-app-upgrade-no-old-residue" "macos" 1 "codex-app" "codex-app" "mock-sparkle" "direct" "FAIL" 1 1 "found stale backup: $_old_residue" "stale .old" "" "true"
  fi

  # 3d. Managed uninstall removes Codex.app while keeping ChatGPT Classic untouched
  run_case "mac-codex-app-uninstall-managed" "codex-app" "codex-app" "" "direct" 1 1 1 "$EXE" uninstall --target codex-app --yes
  if [ ! -e "$HOME/Applications/Codex.app" ] && [ -d "$CLASSIC_APP" ]; then
    record_result "mac-codex-app-uninstall-verified" "macos" 1 "codex-app" "codex-app" "" "direct" "PASS" 1 0 "Codex.app removed & ChatGPT Classic untouched" "" "" "true"
  else
    record_result "mac-codex-app-uninstall-verified" "macos" 1 "codex-app" "codex-app" "" "direct" "FAIL" 1 1 "Codex.app residue or ChatGPT Classic affected" "uninstall mismatch" "" "true"
  fi
  rm -rf "$CLASSIC_APP"

  # 3e. External /Applications/ChatGPT.app (com.openai.codex) with read-only inner dir refuses overwrite AND partial delete
  EXT_APP="$AGENT_ONBOARD_MACOS_APPS_DIR/ChatGPT.app"
  mkdir -p "$EXT_APP/Contents/MacOS" "$EXT_APP/Contents/LockedSubdir"
  printf '#!/bin/sh\nexit 0\n' > "$EXT_APP/Contents/MacOS/ChatGPT"
  chmod +x "$EXT_APP/Contents/MacOS/ChatGPT"
  printf 'locked-file\n' > "$EXT_APP/Contents/LockedSubdir/keep.txt"
  cat > "$EXT_APP/Contents/Info.plist" <<'PLISTEOF'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>com.openai.codex</string>
  <key>CFBundleExecutable</key><string>ChatGPT</string>
  <key>CFBundleShortVersionString</key><string>26.1.0</string>
  <key>CFBundleVersion</key><string>100</string>
</dict></plist>
PLISTEOF
  chmod 555 "$EXT_APP/Contents/LockedSubdir"
  run_case "mac-codex-app-external-refuse-overwrite" "codex-app" "codex-app" "mock-sparkle" "direct" 1 1 0 \
    env AGENT_ONBOARD_CODEX_APP_URL="$MOCK_HTTP/codex-app/appcast.xml?version=26.2.0&build=200" "$EXE" install --target codex-app
  run_case "mac-codex-app-external-readonly-refuse-partial-delete" "codex-app" "codex-app" "" "direct" 1 1 0 "$EXE" uninstall --target codex-app --yes
  if [ -f "$EXT_APP/Contents/LockedSubdir/keep.txt" ] && [ -f "$EXT_APP/Contents/Info.plist" ]; then
    record_result "mac-codex-app-external-readonly-intact" "macos" 1 "codex-app" "codex-app" "" "direct" "PASS" 1 0 "external bundle untouched when inner dir read-only" "" "" "true"
  else
    record_result "mac-codex-app-external-readonly-intact" "macos" 1 "codex-app" "codex-app" "" "direct" "FAIL" 1 1 "partial deletion damaged read-only external bundle" "partial delete" "" "true"
  fi
  chmod -R u+rwx "$EXT_APP"
  rm -rf "$EXT_APP"

  # 3f. Optional live OpenAI CDN end-to-end test (downloads ~712MB official zip, verifies Apple codesign + TeamID, uninstalls cleanly)
  if [ "$LIVE_CODEX_APP" = "1" ]; then
    run_case "mac-codex-app-live-install" "codex-app-live" "codex-app" "openai-cdn" "direct" 1 1 1 \
      "$HELPER" run-timeout -sec 600 -- "$EXE" install --target codex-app
    if [ -d "$HOME/Applications/Codex.app" ]; then
      run_case "mac-codex-app-live-codesign-verify" "codex-app-live" "codex-app" "openai-cdn" "direct" 1 1 1 \
        codesign --verify --deep --strict --verbose=2 "$HOME/Applications/Codex.app"
      run_case "mac-codex-app-live-uninstall" "codex-app-live" "codex-app" "" "direct" 1 1 1 \
        "$EXE" uninstall --target codex-app --yes
    fi
  fi
else
  # Intel Mac (amd64): codex-app must fail fast with Apple Silicon guidance
  run_case "mac-codex-app-intel-rejected" "codex-app" "codex-app" "" "direct" 1 1 0 "$EXE" install --target codex-app
fi

# 4. Install all 3 cross-platform CLI targets (assert ZERO user config writes)
run_case "mac-install-codex-cli" "install" "codex-cli" "all-open-race" "direct" 1 1 1 "$EXE" install --target codex-cli
run_case "mac-install-claude-cli" "install" "claude-cli" "all-open-race" "direct" 1 1 1 "$EXE" install --target claude-cli
run_case "mac-install-antigravity-cli" "install" "antigravity-cli" "google-cloudrun" "direct" 1 1 1 \
  "$HELPER" run-timeout -sec 300 -- "$EXE" install --target antigravity-cli

# 5. Offline verbatim configure & pure in-memory verify across all protocols + codex-app shared scope
run_case "mac-configure-codex" "configure" "codex-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" configure --target codex-cli --yes --base-url "$MOCK_HTTP/mode/ok/v1" --model gpt-5.4
run_case "mac-configure-codex-app" "configure" "codex-app" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" configure --target codex-app --yes --base-url "$MOCK_HTTP/mode/ok/v1" --model gpt-5.4
run_case "mac-configure-claude" "configure" "claude-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CLAUDE" "$EXE" configure --target claude-cli --yes --base-url "$MOCK_HTTP/mode/ok" --model claude-sonnet-4-5 --auth-mode x_api_key
run_case "mac-configure-agy" "configure" "antigravity-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_GEMINI" "$EXE" configure --target antigravity-cli --yes --base-url "$MOCK_HTTP/mode/ok" --model gemini-2.5-pro

run_case "mac-verify-codex-200" "verify" "codex-cli" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/ok/v1" --model gpt-5.4
run_case "mac-verify-codex-app-200" "verify" "codex-app" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-app --base-url "$MOCK_HTTP/mode/ok/v1" --model gpt-5.4
run_case "mac-verify-codex-stream-only" "verify" "codex-cli" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/stream-only/v1" --model gpt-5.4
run_case "mac-verify-codex-402" "verify" "codex-cli" "" "direct" 1 1 0 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/err402/v1" --model gpt-5.4
run_case "mac-verify-codex-429" "verify" "codex-cli" "" "direct" 1 1 0 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/err429/v1" --model gpt-5.4
run_case "mac-verify-claude-dual-bearer" "verify" "claude-cli" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_CLAUDE" "$EXE" verify --target claude-cli --base-url "$MOCK_HTTP/mode/bearer-only" --model claude-sonnet-4-5 --auth-mode x_api_key
run_case "mac-verify-agy-200" "verify" "antigravity-cli" "" "direct" 1 1 1 env AGENT_ONBOARD_API_KEY="$SECRET_GEMINI" "$EXE" verify --target antigravity-cli --base-url "$MOCK_HTTP/mode/ok" --model gemini-2.5-pro
if [ "$PROFILE" = "full" ]; then
  run_case "mac-verify-codex-401" "verify" "codex-cli" "" "direct" 1 1 0 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/err401/v1" --model gpt-5.4
  run_case "mac-verify-codex-403" "verify" "codex-cli" "" "direct" 1 1 0 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/err403/v1" --model gpt-5.4
  run_case "mac-verify-codex-500" "verify" "codex-cli" "" "direct" 1 1 0 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/err500/v1" --model gpt-5.4
  run_case "mac-verify-codex-http200-err" "verify" "codex-cli" "" "direct" 1 1 0 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" verify --target codex-cli --base-url "$MOCK_HTTP/mode/http200-err/v1" --model gpt-5.4
fi

# 6. OAuth lossless switch (codex-cli & codex-app --prepare-only)
mkdir -p "$HOME/.codex"
printf '{"tokens":{"access_token":"mac-oauth-token"}}\n' > "$HOME/.codex/auth.json"
run_case "mac-login-codex-oauth-switch" "login" "codex-cli" "" "direct" 1 0 1 "$EXE" login --target codex-cli
run_case "mac-login-codex-app-prepare-only" "login" "codex-app" "" "direct" 1 0 1 "$EXE" login --target codex-app --prepare-only

# 7. macOS self-update security tests (loopback HTTP because Go x509 ignores SSL_CERT_FILE on darwin; zero Keychain mutation)
UPD_DIR="$ISOLATED_ROOT/upd"
mkdir -p "$UPD_DIR"
cp "$BIN_DIR/agent-onboard-old" "$UPD_DIR/ao-up"
chmod +x "$UPD_DIR/ao-up"
run_case "mac-update-reject-http" "selfupdate" "self" "" "direct" 1 1 0 "$UPD_DIR/ao-up" update --check --manifest "http://example.invalid/manifest.json"
run_case "mac-update-loopback-upgrade" "selfupdate" "self" "" "direct" 1 1 1 "$UPD_DIR/ao-up" update --manifest "$MOCK_HTTP/update/manifest/0.2.99"
run_case "mac-update-anti-downgrade" "selfupdate" "self" "" "direct" 1 1 1 "$UPD_DIR/ao-up" update --manifest "$MOCK_HTTP/update/manifest/0.2.10"
cp "$BIN_DIR/agent-onboard-old" "$UPD_DIR/ao-tamper"
chmod +x "$UPD_DIR/ao-tamper"
run_case "mac-update-sha256-tamper-reject" "selfupdate" "self" "" "direct" 1 1 0 "$UPD_DIR/ao-tamper" update --manifest "$MOCK_HTTP/update/manifest/0.2.99?tamper=1"
run_case "mac-update-redirect-downgrade-reject" "selfupdate" "self" "" "direct" 1 1 0 "$UPD_DIR/ao-tamper" update --manifest "$MOCK_HTTP/update/manifest/0.2.99?redirect_http=1"

# 8. macOS ~/.zshrc edge case (no trailing newline + custom export preserved)
printf 'export MY_MAC_CUSTOM_VAR="keep_me"' > "$HOME/.zshrc"
run_case "mac-zshrc-no-trailing-newline-install" "dirty-system" "codex-cli" "" "direct" 1 0 1 "$EXE" install --target codex-cli
if grep -q 'export MY_MAC_CUSTOM_VAR="keep_me"' "$HOME/.zshrc"; then
  record_result "mac-zshrc-custom-export-preserved" "macos" 1 "dirty-system" "zshrc" "" "direct" "PASS" 1 0 "custom export intact without swallowed line" "" "" "true"
else
  record_result "mac-zshrc-custom-export-preserved" "macos" 1 "dirty-system" "zshrc" "" "direct" "FAIL" 1 1 "custom export corrupted!" "missing export in .zshrc" "" "true"
fi

# 9. macOS Interactive Citizen-Menu PTY test (asserts 4 citizens on arm64, 3 on amd64, clean quit, zero config writes)
# Gate on xcode-select -p so Apple's /usr/bin/python3 stub never triggers an interactive CLT install GUI popup.
if xcode-select -p >/dev/null 2>&1 && python3 -c 'import pty' >/dev/null 2>&1; then
  fp_pty_before="$(config_fingerprint)"
  t0="$(now_ms)"
  python3 - "$EXE" "$ISOLATED_ROOT" "$GOARCH_TARGET" <<'PYEOF' >"$ISOLATED_ROOT/pty.log" 2>&1
import os, pty, select, subprocess, sys, time
exe, root, arch = sys.argv[1], sys.argv[2], sys.argv[3]

env = os.environ.copy()
pty_home = os.path.join(root, "pty-home")
os.makedirs(os.path.join(pty_home, "Library", "Application Support"), exist_ok=True)
env["HOME"] = pty_home
env["AGENT_ONBOARD_CLI"] = "1"
env["AGENT_ONBOARD_MACOS_APPS_DIR"] = os.path.join(root, "pty-sys-apps")
os.makedirs(env["AGENT_ONBOARD_MACOS_APPS_DIR"], exist_ok=True)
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
text = buf.decode("utf-8", "replace")
print("PTY_EXIT:", exit_code)
print("PTY_OUTPUT:", text)
has_app = "Codex App" in text
arch_ok = has_app if arch == "arm64" else (not has_app)
cfg_touched = any(os.path.exists(os.path.join(pty_home, rel)) for rel in (".codex", ".claude", ".claude.json", ".gemini"))
sys.exit(0 if (menu_ready and exit_code == 0 and arch_ok and not cfg_touched) else 1)
PYEOF
  rc=$?
  t1="$(now_ms)"
  fp_pty_after="$(config_fingerprint)"
  if [ "$rc" -eq 0 ] && [ "$fp_pty_before" = "$fp_pty_after" ]; then
    record_result "mac-pty-interactive-menu-quit" "macos" 1 "macos-pty" "menu" "" "direct" "PASS" $((t1-t0)) 0 "PTY citizen menu arch-parity + clean exit (zero config write)" "" "" "true"
  else
    cp "$ISOLATED_ROOT/pty.log" "$ARTIFACTS_DIR/mac-pty-interactive-menu-quit.log"
    record_result "mac-pty-interactive-menu-quit" "macos" 1 "macos-pty" "menu" "" "direct" "FAIL" $((t1-t0)) "$rc" "PTY menu test failed" "exit=$rc" "$ARTIFACTS_DIR/mac-pty-interactive-menu-quit.log" "true"
  fi
else
  record_result "mac-pty-interactive-menu-quit" "macos" 1 "macos-pty" "menu" "" "direct" "SKIP" 0 0 "python3 not available" "" "" "true"
fi

# 10. Single-mirror isolation via fault-proxy (zero sudo)
MIRROR_ROUNDS=1
SOAK_ROUNDS=2
if [ "$PROFILE" = "full" ]; then
  MIRROR_ROUNDS=4
  SOAK_ROUNDS=8
fi

PROXY_ADDR=""
start_proxy() {
  [ -n "$PROXY_PID" ] && kill "$PROXY_PID" 2>/dev/null || true
  PROXY_PID=""
  PROXY_ADDR=""
  local rfile="$ISOLATED_ROOT/proxy.ready"
  rm -f "$rfile"
  "$HELPER" fault-proxy -addr "127.0.0.1:0" -ready-file "$rfile" "$@" >"$ISOLATED_ROOT/proxy.log" 2>&1 &
  PROXY_PID=$!
  local _j=0
  while [ "$_j" -lt 40 ]; do
    [ -s "$rfile" ] && break
    sleep 0.1
    _j=$((_j + 1))
  done
  if [ ! -s "$rfile" ]; then
    echo "Error: fault-proxy failed to start; see $ISOLATED_ROOT/proxy.log" >&2
    exit 1
  fi
  PROXY_ADDR="$(cat "$rfile")"
}

NODE_HOSTS="nodejs.org npmmirror.com mirrors.cloud.tencent.com mirrors.tuna.tsinghua.edu.cn"
NPM_HOSTS="registry.npmjs.org registry.npmmirror.com mirrors.cloud.tencent.com"

round=1
while [ "$round" -le "$MIRROR_ROUNDS" ]; do
  for nh in $NODE_HOSTS; do
    reset_app_state 0
    block_list=""
    for h in $NODE_HOSTS $NPM_HOSTS; do
      [ "$h" = "$nh" ] && continue
      block_list="${block_list:+$block_list,}$h"
    done
    start_proxy -block-hosts "$block_list"
    node_before_mb="$(app_dir_mb)"
    node_t0="$(now_ms)"
    node_log="$ARTIFACTS_DIR/mac-r${round}-node-${nh}.log"
    node_cfg_before_file="$ISOLATED_ROOT/cfg-before.txt"
    node_cfg_after_file="$ISOLATED_ROOT/cfg-after.txt"
    node_fp_before="$(config_fingerprint "$node_cfg_before_file")"
    env HTTP_PROXY="http://$PROXY_ADDR" HTTPS_PROXY="http://$PROXY_ADDR" "$HELPER" run-timeout -sec 240 -- "$EXE" install --target codex-cli >"$node_log" 2>&1
    node_rc=$?
    node_dur=$(( $(now_ms) - node_t0 ))
    node_fp_after="$(config_fingerprint "$node_cfg_after_file")"
    node_cfg_diff=""
    if [ "$node_fp_before" != "$node_fp_after" ]; then
      node_cfg_diff="$(diff -u "$node_cfg_before_file" "$node_cfg_after_file" 2>/dev/null | grep -E '^[+-][^+-]' | head -n 6 | tr '\n' ';' || printf 'changed')"
    fi
    node_after_mb="$(app_dir_mb)"
    node_delta="$(awk -v a="$node_after_mb" -v b="$node_before_mb" 'BEGIN{printf "%.2f", a-b}')"
    if [ "$node_fp_before" != "$node_fp_after" ]; then
      record_result "mac-r${round}-node-${nh}" "macos" "$round" "mirror-node" "node" "$nh" "single-mirror" "FAIL" "$node_dur" "$node_rc" "node run mutated user config" "INVARIANT VIOLATION: user config touched" "$node_log" "true" "$node_delta" "$node_cfg_diff" ""
    elif [ -x "$APP_DIR/runtimes/node/bin/node" ]; then
      rm -f "$node_log"
      record_result "mac-r${round}-node-${nh}" "macos" "$round" "mirror-node" "node" "$nh" "single-mirror" "PASS" "$node_dur" "$node_rc" "node downloaded via $nh (npm blocked)" "" "" "true" "$node_delta" "" ""
    else
      record_result "mac-r${round}-node-${nh}" "macos" "$round" "mirror-node" "node" "$nh" "single-mirror" "FAIL" "$node_dur" "$node_rc" "node missing after $nh download" "exit=$node_rc" "$node_log" "true" "$node_delta" "" ""
    fi
  done

  # Ensure Node is installed once (unblocked) before timing single npm mirrors.
  if [ ! -x "$APP_DIR/runtimes/node/bin/node" ]; then
    reset_app_state 0
  fi
  for npmh in $NPM_HOSTS; do
    "$EXE" uninstall --target codex-cli --yes >/dev/null 2>&1 || true
    block_list=""
    for h in $NPM_HOSTS; do
      [ "$h" = "$npmh" ] && continue
      block_list="${block_list:+$block_list,}$h"
    done
    start_proxy -block-hosts "$block_list"
    run_case "mac-r${round}-npm-${npmh}-codex" "mirror-npm" "codex-cli" "$npmh" "single-mirror" "$round" 1 1 \
      env HTTP_PROXY="http://$PROXY_ADDR" HTTPS_PROXY="http://$PROXY_ADDR" "$HELPER" run-timeout -sec 240 -- "$EXE" install --target codex-cli
  done
  round=$((round + 1))
done

# 11. Network Chaos: Dead proxy fast-fail (guaranteed closed ephemeral port) + flaky drop/throttle resume
start_proxy
DEAD_PROXY_ADDR="$PROXY_ADDR"
[ -n "$PROXY_PID" ] && kill "$PROXY_PID" 2>/dev/null || true
wait "$PROXY_PID" 2>/dev/null || true
PROXY_PID=""
run_case "mac-deadproxy-update-check" "network-proxy" "self" "" "dead-proxy-refused" 1 1 0 \
  env HTTP_PROXY="http://$DEAD_PROXY_ADDR" HTTPS_PROXY="http://$DEAD_PROXY_ADDR" "$EXE" update --check

reset_app_state 0
start_proxy -latency-ms 500 -throttle-kbps 600 -drop-first-kb 512 -drop-count 1
run_case "mac-flaky-drop-install-codex" "network-flaky" "codex-cli" "domestic-race" "latency500ms-600kbps-drop1" 1 1 1 \
  env HTTP_PROXY="http://$PROXY_ADDR" HTTPS_PROXY="http://$PROXY_ADDR" "$HELPER" run-timeout -sec 600 -- "$EXE" install --target codex-cli
[ -n "$PROXY_PID" ] && kill "$PROXY_PID" 2>/dev/null || true
PROXY_PID=""

# 12. Dirty macOS configs & Chinese + spaces binary path
mkdir -p "$HOME/.claude" "$HOME/.codex"
printf '{broken json truncated' > "$HOME/.claude/settings.json"
printf '[broken toml\n' > "$HOME/.codex/config.toml"
run_case "mac-dirty-corrupt-claude-repair" "dirty-config" "claude-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CLAUDE" "$EXE" configure --target claude-cli --yes --base-url "$MOCK_HTTP/mode/ok" --model claude-sonnet-4-5
if [ -f "$HOME/.claude/settings.json.corrupt" ] && [ ! -d "$HOME/.claude/backup-agent-onboard" ]; then
  record_result "mac-dirty-corrupt-claude-bak" "macos" 1 "dirty-config" "claude-cli" "" "direct" "PASS" 1 0 "corrupt settings.json rescued in-place & no backup dir" "" "" "true"
else
  record_result "mac-dirty-corrupt-claude-bak" "macos" 1 "dirty-config" "claude-cli" "" "direct" "FAIL" 1 1 "missing settings.json.corrupt or unexpected backup dir" "backup check failed" "" "true"
fi
run_case "mac-dirty-corrupt-codex-repair" "dirty-config" "codex-cli" "" "direct" 1 0 1 env AGENT_ONBOARD_API_KEY="$SECRET_CODEX" "$EXE" configure --target codex-cli --yes --base-url "$MOCK_HTTP/mode/ok/v1" --model gpt-5.4
if [ -f "$HOME/.codex/config.toml.corrupt" ] && [ ! -d "$HOME/.codex/backup-agent-onboard" ]; then
  record_result "mac-dirty-corrupt-codex-bak" "macos" 1 "dirty-config" "codex-cli" "" "direct" "PASS" 1 0 "corrupt config.toml rescued in-place & no backup dir" "" "" "true"
else
  record_result "mac-dirty-corrupt-codex-bak" "macos" 1 "dirty-config" "codex-cli" "" "direct" "FAIL" 1 1 "missing config.toml.corrupt or unexpected backup dir" "backup check failed" "" "true"
fi

CN_DIR="$ISOLATED_ROOT/测试 空间 (v1)"
mkdir -p "$CN_DIR"
cp "$EXE" "$CN_DIR/agent-onboard"
chmod +x "$CN_DIR/agent-onboard"
run_case "mac-chinese-space-path-doctor" "dirty-system" "" "" "direct" 1 1 1 "$CN_DIR/agent-onboard" doctor --json

# 13. Multi-round macOS lifecycle soak
round=1
while [ "$round" -le "$SOAK_ROUNDS" ]; do
  reset_app_state 0
  run_case "mac-soak-r${round}-install-uninstall" "soak" "codex+claude+app" "all-open-race" "direct" "$round" 1 1 bash -c '
    set -e
    if [ "$2" = "arm64" ]; then
      AGENT_ONBOARD_CODEX_APP_URL="$3/codex-app/appcast.xml?version=26.1.0&build=100" "$1" install --target codex-app
      "$1" uninstall --target codex-app --yes
    fi
    "$1" install --target codex-cli
    "$1" install --target claude-cli
    "$1" uninstall --target codex-cli --yes
    "$1" uninstall --target claude-cli --yes
    if [ -d "$HOME/Library/Application Support/agent-onboard/runtimes/node" ]; then
      "$1" uninstall --target node --yes
    fi
  ' _ "$EXE" "$GOARCH_TARGET" "$MOCK_HTTP"
  round=$((round + 1))
done

# 14. Self-uninstall (standalone copy + sibling preservation)
SELF_DIR="$ISOLATED_ROOT/self-test"
mkdir -p "$SELF_DIR"
cp "$EXE" "$SELF_DIR/agent-onboard"
chmod +x "$SELF_DIR/agent-onboard"
echo "keep-me" > "$SELF_DIR/sibling.txt"
run_case "mac-uninstall-self-standalone" "uninstall" "self" "" "direct" 1 1 1 "$SELF_DIR/agent-onboard" uninstall --target self --yes
if [ ! -e "$SELF_DIR/agent-onboard" ] && [ -f "$SELF_DIR/sibling.txt" ]; then
  record_result "mac-uninstall-self-verify-files" "macos" 1 "uninstall" "self" "" "direct" "PASS" 1 0 "binary removed & sibling kept" "" "" "true"
else
  record_result "mac-uninstall-self-verify-files" "macos" 1 "uninstall" "self" "" "direct" "FAIL" 1 1 "self uninstall file state wrong" "exe or sibling mismatch" "" "true"
fi

# 15. Global redaction audit (scans results.jsonl, artifacts, mock/proxy/pty logs, and state.json) & Host Non-Mutation Audit
AUDIT_LOGS_DIR="$ISOLATED_ROOT/audit-logs"
mkdir -p "$AUDIT_LOGS_DIR"
cp "$OUT_DIR/results.jsonl" "$AUDIT_LOGS_DIR/" 2>/dev/null || true
cp "$ARTIFACTS_DIR"/*.log "$AUDIT_LOGS_DIR/" 2>/dev/null || true
cp "$ISOLATED_ROOT"/*.log "$AUDIT_LOGS_DIR/" 2>/dev/null || true
cp "$APP_DIR/state.json" "$AUDIT_LOGS_DIR/" 2>/dev/null || true
run_case "mac-global-redaction-audit" "security" "" "" "direct" 1 1 1 \
  "$HELPER" scan-secrets -root "$AUDIT_LOGS_DIR" -needles "$SECRET_CODEX,$SECRET_CLAUDE,$SECRET_GEMINI,$SECRET_PROXY"

HOST_FP_AFTER="$(host_fingerprint "$HOST_FP_AFTER_FILE")"
if [ "$HOST_FP_BEFORE" = "$HOST_FP_AFTER" ]; then
  record_result "mac-host-non-mutation-audit" "macos" 1 "host-hygiene" "host" "" "direct" "PASS" 1 0 "zero mutations on real macOS host directories" "" "" "true"
else
  diff -u "$HOST_FP_BEFORE_FILE" "$HOST_FP_AFTER_FILE" > "$HOST_FP_DIFF_FILE" 2>/dev/null || true
  fp_diff_snip="$(grep -E '^[+-][^+-]' "$HOST_FP_DIFF_FILE" 2>/dev/null | head -n 6 | tr '\n' ';' || printf 'host fingerprint changed')"
  record_result "mac-host-non-mutation-audit" "macos" 1 "host-hygiene" "host" "" "direct" "FAIL" 1 1 "HOST MUTATION DETECTED!" "$fp_diff_snip" "$HOST_FP_DIFF_FILE" "true"
fi

# Write done flag & generate report.md + metrics.csv natively without PowerShell
cat > "$OUT_DIR/done-macos.json" <<EOF
{
  "furnace": "macos-$GOARCH_TARGET",
  "status": "COMPLETED",
  "finished_at": "$(date -u +"%Y-%m-%dT%H:%M:%SZ")",
  "total": $TOTAL_CNT,
  "pass": $PASS_CNT,
  "fail": $FAIL_CNT,
  "warn": $WARN_CNT,
  "skip": $SKIP_CNT
}
EOF

echo "[3/3] Generating metrics.csv and report.md ..."
"$HELPER" report -run-dir "$OUT_DIR"

echo "=== macOS Bench Finished: PASS=$PASS_CNT FAIL=$FAIL_CNT WARN=$WARN_CNT SKIP=$SKIP_CNT ==="
echo "Report: $OUT_DIR/report.md"
[ "$FAIL_CNT" -eq 0 ]
