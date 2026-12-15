#!/bin/sh
# agent-onboard macOS & Linux rootless CLI bootstrap script (POSIX sh, 7-bit ASCII, LF, mawk-safe).
set -eu

CHANNEL='stable'
REPO='dingjiai/agent-onboard'
PRIMARY_BASE='https://get.dingjiai.com'

NO_LAUNCH=0
case "${AGENT_ONBOARD_NO_LAUNCH:-0}" in 1|true) NO_LAUNCH=1 ;; esac
for arg in "$@"; do case "$arg" in --no-launch) NO_LAUNCH=1 ;; esac; done

say() { printf '%s\n' "$*"; }
err() { printf 'Error: %s\n' "$*" >&2; exit 1; }

case "$(uname -s 2>/dev/null || echo unknown)" in
  Darwin) OS='darwin' ;;
  Linux)  OS='linux' ;;
  *) err "Unsupported OS. Only macOS (darwin) and Linux are supported." ;;
esac
case "$(uname -m 2>/dev/null || echo unknown)" in
  x86_64|amd64)  ARCH='amd64' ;;
  arm64|aarch64) ARCH='arm64' ;;
  *) err "Unsupported architecture. Only 64-bit amd64 and arm64 are supported." ;;
esac

PLATFORM="${OS}/${ARCH}"
BIN_ASSET="agent-onboard-${OS}-${ARCH}"
if [ -n "${AGENT_ONBOARD_HOME:-}" ]; then
  APP_HOME="$AGENT_ONBOARD_HOME"
elif [ "$OS" = "darwin" ]; then
  APP_HOME="${HOME}/Library/Application Support/agent-onboard"
else
  APP_HOME="${XDG_CONFIG_HOME:-${HOME}/.config}/agent-onboard"
fi
BIN_DIR="${APP_HOME}/bin"
BIN_PATH="${BIN_DIR}/agent-onboard"

is_safe_url() {
  case "$1" in
    https://*) return 0 ;;
    http://127.0.0.1|http://127.0.0.1:*|http://127.0.0.1/*|http://localhost|http://localhost:*|http://localhost/*|http://\[::1\]|http://\[::1\]:*|http://\[::1\]/*)
      [ "$ALLOW_LOCAL_HTTP" = "1" ] && return 0 ;;
  esac
  return 1
}

ALLOW_LOCAL_HTTP=0
CUSTOM_MIRROR=$(printf '%s' "${AGENT_ONBOARD_MIRROR:-}" | sed 's:/*$::')
if [ -n "$CUSTOM_MIRROR" ]; then
  ALLOW_LOCAL_HTTP=1
  is_safe_url "$CUSTOM_MIRROR" || err "Rejected insecure AGENT_ONBOARD_MIRROR '$CUSTOM_MIRROR' (https:// required)."
  case "$CUSTOM_MIRROR" in https://*) ALLOW_LOCAL_HTTP=0 ;; esac
  MANIFEST_URLS="${CUSTOM_MIRROR}/manifest.json"
else
  MANIFEST_URLS="${PRIMARY_BASE}/manifest.json"
  [ "$CHANNEL" = "stable" ] && MANIFEST_URLS="${MANIFEST_URLS} https://github.com/${REPO}/releases/latest/download/manifest.json"
fi

http_get() {
  is_safe_url "$1" || return 1
  if command -v curl >/dev/null 2>&1; then
    case "$1" in
      https://*) curl -fsSL --connect-timeout 15 --max-time 120 --proto '=https' --proto-redir '=https' -o "$2" "$1" ;;
      *)         curl -fsSL --connect-timeout 15 --max-time 120 -o "$2" "$1" ;;
    esac
  elif command -v wget >/dev/null 2>&1; then
    case "$1" in
      https://*)
        if wget --help 2>&1 | grep -q -- '--https-only'; then
          wget -q --https-only --timeout=30 -O "$2" "$1"
        else
          wget -q --timeout=30 -O "$2" "$1"
        fi ;;
      *) wget -q --timeout=30 -O "$2" "$1" ;;
    esac
  else
    err "Neither curl nor wget is installed."
  fi
}

calc_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1" | awk '{print tolower($1)}'
  elif command -v openssl >/dev/null 2>&1; then openssl dgst -sha256 "$1" | awk '{print tolower($NF)}'
  else err "No SHA-256 tool found (need sha256sum, shasum, or openssl)."
  fi
}

TMP_DIR=$(mktemp -d 2>/dev/null || mktemp -d -t agent-onboard)
PART_FILE=""
RC_TMP_FILE=""
cleanup() {
  [ -n "$PART_FILE" ] && rm -f "$PART_FILE"
  [ -n "$RC_TMP_FILE" ] && rm -f "$RC_TMP_FILE"
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT INT TERM

say "Installing agent-onboard CLI (${PLATFORM})..."
MANIFEST_FILE="${TMP_DIR}/manifest.json"
MANIFEST_OK=0
for murl in $MANIFEST_URLS; do
  http_get "$murl" "$MANIFEST_FILE" 2>/dev/null && { MANIFEST_OK=1; break; }
done
[ "$MANIFEST_OK" = "1" ] || err "Failed to fetch manifest.json from all sources."

if command -v python3 >/dev/null 2>&1; then
  PARSED=$(python3 - "$MANIFEST_FILE" "$PLATFORM" <<'PYEOF'
import json, sys
try:
    with open(sys.argv[1], 'r', encoding='utf-8') as f:
        d = json.load(f)
    ver = d.get('version') or ''
    t = (d.get('artifacts') or {}).get(sys.argv[2]) or {}
    url = t.get('url') or ''
    sha = (t.get('sha256') or '').lower()
    print(ver)
    print(url)
    print(sha)
except Exception:
    print('')
    print('')
    print('')
PYEOF
  )
elif command -v jq >/dev/null 2>&1; then
  PARSED=$(jq -r --arg p "$PLATFORM" '
    [(.version // ""), (.artifacts[$p].url // ""), ((.artifacts[$p].sha256 // "") | ascii_downcase)] | join("\n")
  ' "$MANIFEST_FILE" 2>/dev/null || printf '\n\n\n')
else
  PARSED=$(awk -v plat="$PLATFORM" '
    {
      n = length($0)
      for (i = 1; i <= n; i++) {
        c = substr($0, i, 1)
        if (in_str) {
          if (esc) { str = str c; esc = 0 }
          else if (c == "\\") { esc = 1 }
          else if (c == "\"") {
            in_str = 0
            if (expect_val) {
              if (depth == 1 && key == "version" && ver == "") ver = str
              else if (in_plat && depth == plat_depth) {
                if (key == "url" && url == "") url = str
                else if (key == "sha256" && sha == "") sha = tolower(str)
              }
              expect_val = 0; key = ""
            } else {
              key = str
            }
          } else { str = str c }
        } else {
          if (c == "\"") { in_str = 1; esc = 0; str = "" }
          else if (c == ":") { expect_val = 1 }
          else if (c == "{") {
            depth++
            if (expect_val) {
              if (!in_artifacts && depth == 2 && key == "artifacts") { in_artifacts = 1; artifacts_depth = depth }
              else if (in_artifacts && !in_plat && depth == artifacts_depth + 1 && key == plat) { in_plat = 1; plat_depth = depth }
              expect_val = 0; key = ""
            }
          } else if (c == "}") {
            if (in_plat && depth == plat_depth) in_plat = 0
            if (in_artifacts && depth == artifacts_depth) in_artifacts = 0
            depth--; expect_val = 0; key = ""
          } else if (c == "," || c == "[" || c == "]") {
            expect_val = 0; key = ""
          } else if (c != " " && c != "\t" && c != "\r" && c != "\n") {
            if (expect_val) { expect_val = 0; key = "" }
          }
        }
      }
    }
    END { printf "%s\n%s\n%s\n", ver, url, sha }
  ' "$MANIFEST_FILE")
fi
VERSION=$(printf '%s\n' "$PARSED" | sed -n '1p')
ART_URL=$(printf '%s\n' "$PARSED" | sed -n '2p')
EXPECTED_SHA=$(printf '%s\n' "$PARSED" | sed -n '3p')

[ -n "$ART_URL" ] || err "No download URL found for ${PLATFORM} in manifest.json."
[ "${#EXPECTED_SHA}" -eq 64 ] && [ -z "$(printf '%s' "$EXPECTED_SHA" | tr -d '0-9a-f')" ] || err "Invalid SHA-256 digest '${EXPECTED_SHA}' for ${PLATFORM}."

mkdir -p "$BIN_DIR"
PART_FILE="${BIN_DIR}/.agent-onboard.$$.part"
DL_OK=0
if http_get "$ART_URL" "$PART_FILE" 2>/dev/null; then
  DL_OK=1
else
  case "$ART_URL" in
    https://github.com/*) ;;
    *)
      if [ -n "$VERSION" ] && [ -z "$CUSTOM_MIRROR" ]; then
        say "Primary download failed, falling back to GitHub Releases..."
        http_get "https://github.com/${REPO}/releases/download/${VERSION}/${BIN_ASSET}" "$PART_FILE" 2>/dev/null && DL_OK=1
      fi ;;
  esac
fi
[ "$DL_OK" = "1" ] || err "Failed to download ${BIN_ASSET}."

ACTUAL_SHA=$(calc_sha256 "$PART_FILE")
[ "$ACTUAL_SHA" = "$EXPECTED_SHA" ] || err "SHA-256 mismatch: expected ${EXPECTED_SHA}, got ${ACTUAL_SHA}."

chmod 0755 "$PART_FILE"
if [ -L "$BIN_PATH" ]; then rm -f "$BIN_PATH"; elif [ -d "$BIN_PATH" ]; then err "Refusing to overwrite directory: ${BIN_PATH}"; fi
mv -f "$PART_FILE" "$BIN_PATH"
PART_FILE=""
[ "$OS" = "darwin" ] && command -v xattr >/dev/null 2>&1 && xattr -d com.apple.quarantine "$BIN_PATH" 2>/dev/null || true

ESCAPED_DIR=$(printf '%s' "$BIN_DIR" | sed 's/\\/\\\\/g; s/"/\\"/g; s/\$/\\$/g; s/`/\\`/g')
FENCE_BEGIN='# >>> agent-onboard >>>'
FENCE_END='# <<< agent-onboard <<<'

resolve_rc_target() {
  cur="$1"; hops=0
  while [ -L "$cur" ] && [ "$hops" -lt 16 ]; do
    link=$(readlink "$cur" 2>/dev/null || true)
    [ -n "$link" ] || break
    case "$link" in /*) cur="$link" ;; *) cur="$(dirname "$cur")/${link}" ;; esac
    hops=$((hops + 1))
  done
  printf '%s' "$cur"
}

update_rc_file() {
  target=$(resolve_rc_target "$1")
  if [ -L "$target" ] || { [ -e "$target" ] && [ ! -f "$target" ]; }; then return 0; fi
  target_dir=$(dirname "$target")
  mkdir -p "$target_dir" 2>/dev/null || return 0
  [ -w "$target_dir" ] || return 0
  RC_TMP_FILE="${target}.agent-onboard.$$.tmp"
  was_ro=0; src_file="/dev/null"
  if [ -f "$target" ]; then
    cp -p "$target" "$RC_TMP_FILE" 2>/dev/null || : > "$RC_TMP_FILE"
    if [ ! -w "$RC_TMP_FILE" ]; then was_ro=1; chmod u+w "$RC_TMP_FILE" 2>/dev/null || true; fi
    src_file="$target"
  else
    : > "$RC_TMP_FILE"; chmod 0644 "$RC_TMP_FILE" 2>/dev/null || true
  fi
  AWK_ESCAPED_DIR="$ESCAPED_DIR" awk -v b="$FENCE_BEGIN" -v e="$FENCE_END" '
    {
      sub(/\r$/, "")
      if ($0 == b) {
        if (in_f) { for (i = 1; i <= np; i++) k[++nk] = p[i] }
        in_f = 1; np = 0; closed = 0; next
      }
      if ($0 == e) {
        if (in_f) {
          for (i = 1; i <= np && ex == ""; i++) {
            ln = p[i]
            if (ln ~ /^[ \t]*export PATH=".*"[ \t]*$/) {
              sub(/^[ \t]*export PATH="/, "", ln); sub(/"[ \t]*$/, "", ln)
              sub(/:\$PATH$/, "", ln); sub(/:\$\{PATH\}$/, "", ln)
              if (ln != "$PATH" && ln != "${PATH}") ex = ln
            }
          }
          in_f = 0; np = 0; closed = 1
        }
        next
      }
      if (in_f) { p[++np] = $0; next }
      if (closed && $0 == "" && nk > 0 && k[nk] == "") { closed = 0; next }
      closed = 0; k[++nk] = $0
    }
    END {
      if (in_f) { for (i = 1; i <= np; i++) k[++nk] = p[i] }
      while (nk > 0 && k[nk] == "") nk--
      s = 1; while (s <= nk && k[s] == "") s++
      for (i = s; i <= nk; i++) print k[i]
      if (s <= nk) print ""
      d = ENVIRON["AWK_ESCAPED_DIR"]
      inner = (ex == "") ? d : (index(":" ex ":", ":" d ":") > 0 ? ex : d ":" ex)
      printf "%s\nexport PATH=\"%s:$PATH\"\n%s\n", b, inner, e
    }
  ' "$src_file" > "$RC_TMP_FILE"
  [ "$was_ro" = "1" ] && chmod a-w "$RC_TMP_FILE" 2>/dev/null || true
  if [ -f "$target" ] && cmp -s "$RC_TMP_FILE" "$target" 2>/dev/null; then
    rm -f "$RC_TMP_FILE"; RC_TMP_FILE=""; return 0
  fi
  mv -f "$RC_TMP_FILE" "$target"
  RC_TMP_FILE=""
}

if [ "$OS" = "darwin" ]; then
  PRIMARY_RCS=".zshrc"; OPT_RCS=".bash_profile .bashrc .profile"
elif [ "$(basename "${SHELL:-sh}")" = "zsh" ]; then
  PRIMARY_RCS=".zshrc .profile"; OPT_RCS=".bashrc .bash_profile"
else
  PRIMARY_RCS=".bashrc .profile"; OPT_RCS=".zshrc .bash_profile"
fi
for f in $PRIMARY_RCS; do update_rc_file "${HOME}/${f}"; done
for f in $OPT_RCS; do
  if [ -f "${HOME}/${f}" ]; then
    update_rc_file "${HOME}/${f}"
  fi
done

export PATH="${BIN_DIR}:${PATH}"
say "Installed agent-onboard ${VERSION} -> ${BIN_PATH}"
if [ "$NO_LAUNCH" = "0" ] && [ -r /dev/tty ] && [ -w /dev/tty ]; then
  exec "$BIN_PATH" </dev/tty
fi
say "Run 'agent-onboard' in a new terminal (or source your shell profile) to get started."
