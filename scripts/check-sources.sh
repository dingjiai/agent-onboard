#!/usr/bin/env bash
# agent-onboard upstream mirror and dependency source health checker (Linux / macOS).
# Reads mirror pools and pinned versions directly from internal/catalog/catalog.go (SSOT).
#
# Usage:
#   bash scripts/check-sources.sh

set -euo pipefail

TIMEOUT_SEC="${TIMEOUT_SEC:-12}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
CATALOG_GO="$REPO_ROOT/internal/catalog/catalog.go"
AGY_GO="$REPO_ROOT/internal/install/antigravity.go"
UPD_GO="$REPO_ROOT/internal/selfupdate/update.go"
UA="agent-onboard/1.0"

extract_const() {
  local file="$1" name="$2"
  sed -nE "s/^[[:space:]]*${name}[[:space:]]*=[[:space:]]*\"([^\"]+)\".*/\1/p" "$file" | head -n 1
}

extract_slice() {
  local file="$1" name="$2"
  awk -v target="$name" '
    $0 ~ target "[[:space:]]*=[[:space:]]*\\[\\]string\\{" { in_block=1; next }
    in_block && /\}/ { in_block=0; exit }
    in_block {
      while (match($0, /"[^"]+"/)) {
        val = substr($0, RSTART+1, RLENGTH-2)
        print val
        $0 = substr($0, RSTART+RLENGTH)
      }
    }
  ' "$file"
}

NODE_VER="$(extract_const "$CATALOG_GO" "PinnedNodeLTSBaseline")"
GIT_TAG="$(extract_const "$CATALOG_GO" "PinnedGitTag")"
GIT_VER="$(extract_const "$CATALOG_GO" "PinnedGitVersion")"
PWSH_TAG="$(extract_const "$CATALOG_GO" "PinnedPwshTag")"
PWSH_VER="$(extract_const "$CATALOG_GO" "PinnedPwshVersion")"
AGY_BASE="$(extract_const "$AGY_GO" "DefaultAntigravityManifestBase")"

TOTAL=0
FAIL=0
WARN=0

now_ms() {
  local raw
  raw="$(date +%s%3N 2>/dev/null || true)"
  case "$raw" in
    ''|*[!0-9]*)
      if command -v perl >/dev/null 2>&1; then
        perl -MTime::HiRes=time -e 'printf "%.0f\n", time*1000'
      else
        echo $(( $(date +%s) * 1000 ))
      fi
      ;;
    *)
      echo "$raw"
      ;;
  esac
}

probe_url() {
  local group="$1" name="$2" url="$3" mode="$4" optional="${5:-0}"
  TOTAL=$((TOTAL + 1))
  local t0 t1 ms code rc=0
  t0="$(now_ms)"
  set +e
  if [ "$mode" = "range" ]; then
    code="$(curl -sS -L -A "$UA" -r 0-63 --connect-timeout "$TIMEOUT_SEC" --max-time $((TIMEOUT_SEC + 6)) -o /dev/null -w '%{http_code}' "$url" 2>/dev/null)"
  else
    code="$(curl -sS -L -A "$UA" --connect-timeout "$TIMEOUT_SEC" --max-time $((TIMEOUT_SEC + 6)) -o /dev/null -w '%{http_code}' "$url" 2>/dev/null)"
  fi
  rc=$?
  set -e
  t1="$(now_ms)"
  ms=$((t1 - t0))
  [ -z "$code" ] && code="000"

  local status="PASS"
  if [ "$rc" -ne 0 ] || [ "$code" -lt 200 ] || [ "$code" -ge 300 ]; then
    if [ "$optional" = "1" ]; then
      status="WARN"
      WARN=$((WARN + 1))
    else
      status="FAIL"
      FAIL=$((FAIL + 1))
    fi
  fi
  printf '[%-4s] [%-11s] HTTP=%-3s %5dms  %s\n' "$status" "$group" "$code" "$ms" "$name"
}

echo "Probing upstream sources from catalog.go (Node=$NODE_VER, Git=$GIT_TAG, Pwsh=$PWSH_TAG, UA=$UA)..."
echo

while IFS= read -r u; do
  [ -z "$u" ] && continue
  b="${u%/}"
  probe_url "selfupdate" "$b" "$b/manifest.json" "get" 0
done < <(extract_slice "$UPD_GO" "DefaultUpdateBases")

while IFS= read -r u; do
  [ -z "$u" ] && continue
  b="${u%/}"
  probe_url "npm-ping" "$b" "$b/-/ping" "get" 0
  probe_url "npm-pkg" "$b (@openai/codex)" "$b/@openai/codex/latest" "get" 0
done < <(extract_slice "$CATALOG_GO" "DefaultNpmRegistries")

while IFS= read -r u; do
  [ -z "$u" ] && continue
  b="${u%/}"
  probe_url "node-index" "$b" "$b/index.json" "range" 0
  probe_url "node-tgz" "$b (v$NODE_VER)" "$b/v$NODE_VER/node-v$NODE_VER-linux-x64.tar.gz" "range" 0
done < <(extract_slice "$CATALOG_GO" "DefaultNodeMirrors")

while IFS= read -r u; do
  [ -z "$u" ] && continue
  b="${u%/}"
  probe_url "git-bin" "$b ($GIT_TAG)" "$b/$GIT_TAG/PortableGit-$GIT_VER-64-bit.7z.exe" "range" 0
done < <(extract_slice "$CATALOG_GO" "DefaultGitMirrors")

while IFS= read -r u; do
  [ -z "$u" ] && continue
  b="${u%/}"
  probe_url "pwsh-bin" "$b ($PWSH_TAG)" "$b/$PWSH_TAG/PowerShell-$PWSH_VER-win-x64.zip" "range" 0
done < <(extract_slice "$CATALOG_GO" "DefaultPwshMirrors")

while IFS= read -r u; do
  [ -z "$u" ] && continue
  b="${u%/}"
  opt=1
  if [ "$b" = "${AGY_BASE%/}" ]; then
    opt=0
  fi
  for plat in windows_amd64 linux_amd64 darwin_arm64; do
    probe_url "antigravity" "$b ($plat)" "$b/${plat}.json" "get" "$opt"
  done
done < <(extract_slice "$CATALOG_GO" "DefaultAntigravityMirrors")
probe_url "codex-app" "openai-msix" "https://persistent.oaistatic.com/codex-app-prod/ChatGPT-x64.msix" "range" 1
probe_url "codex-app" "openai-mac-appcast" "https://persistent.oaistatic.com/codex-app-prod/appcast.xml" "get" 1
probe_url "codex-app" "openai-mac-dmg" "https://persistent.oaistatic.com/codex-app-prod/Codex.dmg" "range" 1

echo
echo "Summary: total=$TOTAL pass=$((TOTAL - FAIL - WARN)) fail=$FAIL warn=$WARN"
[ "$FAIL" -eq 0 ]
