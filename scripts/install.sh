#!/bin/sh
# agent-onboard macOS & Linux rootless CLI bootstrap script (POSIX sh, 7-bit ASCII, LF, mawk-safe).
set -eu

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
  _u="$1"
  _u_allow="${2:-$ALLOW_LOCAL_HTTP}"
  case "$_u" in
    ""|*[[:space:]]*|*[[:cntrl:]]*) return 1 ;;
  esac
  case "$_u" in
    https://*)
      _u_scheme='https'
      _u_rest="${_u#https://}"
      ;;
    http://*)
      [ "$_u_allow" = "1" ] || return 1
      _u_scheme='http'
      _u_rest="${_u#http://}"
      ;;
    *)
      return 1
      ;;
  esac
  _u_auth="${_u_rest%%[/?#]*}"
  case "$_u_auth" in
    ""|*@*|*\\*) return 1 ;;
  esac
  _u_host=""
  _u_port=""
  case "$_u_auth" in
    \[*\]:*)
      _u_host="${_u_auth%%\]:*}]"
      _u_port="${_u_auth#*\]:}"
      ;;
    \[*\])
      _u_host="$_u_auth"
      ;;
    \[*)
      return 1
      ;;
    *:*)
      _u_host="${_u_auth%%:*}"
      _u_port="${_u_auth#*:}"
      ;;
    *)
      _u_host="$_u_auth"
      ;;
  esac
  [ -n "$_u_host" ] || return 1
  if [ -n "$_u_port" ]; then
    case "$_u_port" in
      0*|*[!0-9]*) return 1 ;;
    esac
    [ "${#_u_port}" -le 5 ] && [ "$_u_port" -le 65535 ] || return 1
  elif [ "$_u_auth" != "$_u_host" ]; then
    return 1
  fi
  if [ "$_u_scheme" = "http" ]; then
    case "$_u_host" in
      127.0.0.1|localhost|\[::1\]) return 0 ;;
      *) return 1 ;;
    esac
  fi
  case "$_u_host" in
    \[*\])
      _u_inner="${_u_host#\[}"
      _u_inner="${_u_inner%\]}"
      case "$_u_inner" in
        ""|*\[*|*\]*|*[!0-9A-Fa-f:.]*) return 1 ;;
      esac
      ;;
    *)
      case "$_u_host" in
        *\[*|*\]*|*:*) return 1 ;;
      esac
      ;;
  esac
  return 0
}

is_stable_semver() {
  printf '%s\n' "$1" | LC_ALL=C awk '/^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/{ok=1} END{exit !(NR==1 && ok)}'
}

check_not_downgrade() {
  _c_remote="$1"
  _c_inst="$2"
  # Returns 0 if remote >= installed, 1 if downgrade, 2 if installed is not valid SemVer 2.0.0.
  LC_ALL=C awk -v r="$_c_remote" -v i="$_c_inst" '
    function cmp_num(a, b) {
      if (length(a) < length(b)) return -1
      if (length(a) > length(b)) return 1
      if (a < b) return -1
      if (a > b) return 1
      return 0
    }
    function valid_pre(s,    parts, n, k, id) {
      if (s == "") return 1
      n = split(s, parts, ".")
      for (k = 1; k <= n; k++) {
        id = parts[k]
        if (id == "" || id !~ /^[0-9A-Za-z-]+$/) return 0
        if (id ~ /^[0-9]+$/ && length(id) > 1 && substr(id, 1, 1) == "0") return 0
      }
      return 1
    }
    function valid_bld(s,    parts, n, k, id) {
      if (s == "") return 1
      n = split(s, parts, ".")
      for (k = 1; k <= n; k++) {
        id = parts[k]
        if (id == "" || id !~ /^[0-9A-Za-z-]+$/) return 0
      }
      return 1
    }
    BEGIN {
      if (i !~ /^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$/) exit 2
      sub(/^v/, "", r)
      sub(/^v/, "", i)
      bld = ""
      p = index(i, "+")
      if (p > 0) { bld = substr(i, p + 1); i = substr(i, 1, p - 1) }
      pre = ""
      p = index(i, "-")
      if (p > 0) { pre = substr(i, p + 1); i = substr(i, 1, p - 1) }
      if (!valid_pre(pre) || !valid_bld(bld)) exit 2
      split(r, ra, ".")
      split(i, ia, ".")
      for (k = 1; k <= 3; k++) {
        c = cmp_num(ra[k], ia[k])
        if (c < 0) exit 1
        if (c > 0) exit 0
      }
      # remote is strictly stable (no prerelease), so equal M.m.p is always >= installed.
      exit 0
    }
  '
}

ALLOW_LOCAL_HTTP=0
RAW_MIRROR="${AGENT_ONBOARD_MIRROR:-}"
case "$RAW_MIRROR" in
  *[[:space:]]*|*[[:cntrl:]]*) err "Rejected insecure AGENT_ONBOARD_MIRROR '$RAW_MIRROR' (https:// required)." ;;
esac
CUSTOM_MIRROR=$(printf '%s' "$RAW_MIRROR" | sed 's:/*$::')
if [ -n "$CUSTOM_MIRROR" ]; then
  if is_safe_url "$CUSTOM_MIRROR" 0; then
    ALLOW_LOCAL_HTTP=0
  elif is_safe_url "$CUSTOM_MIRROR" 1; then
    ALLOW_LOCAL_HTTP=1
  else
    err "Rejected insecure AGENT_ONBOARD_MIRROR '$CUSTOM_MIRROR' (https:// required)."
  fi
fi

if command -v curl >/dev/null 2>&1; then
  DL_TOOL='curl'
elif command -v wget >/dev/null 2>&1; then
  if wget --help 2>&1 | grep -q -- '--https-only'; then
    DL_TOOL='wget'
  elif [ "$ALLOW_LOCAL_HTTP" != "1" ]; then
    err "wget lacks --https-only support (e.g., BusyBox wget). Please install curl to enforce HTTPS redirects and retry."
  else
    DL_TOOL='wget-local-only'
  fi
else
  err "Neither curl nor wget is installed."
fi

http_get() {
  is_safe_url "$1" || return 1
  if [ "$DL_TOOL" = "curl" ]; then
    case "$1" in
      https://*) curl -g -fsSL --connect-timeout 15 --max-time 120 --proto '=https' --proto-redir '=https' -o "$2" -- "$1" ;;
      *)         curl -g -fsSL --connect-timeout 15 --max-time 120 --proto '=http,https' --proto-redir '=https' -o "$2" -- "$1" ;;
    esac
  else
    case "$1" in
      https://*)
        if [ "$DL_TOOL" = "wget" ]; then
          wget -q --https-only --timeout=30 -O "$2" -- "$1"
        else
          printf 'Error: wget lacks --https-only support; refusing https:// fetch. Please install curl.\n' >&2
          return 1
        fi ;;
      *) wget -q --timeout=30 -O "$2" -- "$1" ;;
    esac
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
if [ -n "$CUSTOM_MIRROR" ]; then
  http_get "${CUSTOM_MIRROR}/manifest.json" "$MANIFEST_FILE" 2>/dev/null && MANIFEST_OK=1
else
  for murl in "${PRIMARY_BASE}/manifest.json" "https://github.com/${REPO}/releases/latest/download/manifest.json"; do
    http_get "$murl" "$MANIFEST_FILE" 2>/dev/null && { MANIFEST_OK=1; break; }
  done
fi
[ "$MANIFEST_OK" = "1" ] || err "Failed to fetch manifest.json from all sources."

if command -v python3 >/dev/null 2>&1; then
  PARSED=$(python3 - "$MANIFEST_FILE" "$PLATFORM" <<'PYEOF'
import json, sys
try:
    with open(sys.argv[1], 'r', encoding='utf-8') as f:
        d = json.load(f)
    ver = d.get('version') if d.get('version') is not None else ''
    t = (d.get('artifacts') or {}).get(sys.argv[2]) or {}
    url = t.get('url') if t.get('url') is not None else ''
    sha = t.get('sha256') if t.get('sha256') is not None else ''
    if not all(isinstance(x, str) and '\n' not in x and '\r' not in x for x in (ver, url, sha)):
        raise ValueError('invalid manifest field')
    print(ver)
    print(url)
    print(sha.lower())
except Exception:
    print('')
    print('')
    print('')
PYEOF
  )
elif command -v jq >/dev/null 2>&1; then
  PARSED=$(jq -r --arg p "$PLATFORM" '
    (.version // "") as $v | (.artifacts[$p].url // "") as $u | (.artifacts[$p].sha256 // "") as $s |
    if ([$v, $u, $s] | all(type == "string" and (contains("\n") | not) and (contains("\r") | not)))
    then [$v, $u, ($s | ascii_downcase)] | join("\n")
    else "\n\n" end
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
LINE_COUNT=$(printf '%s\n' "$PARSED" | wc -l | tr -d '[:space:]')
[ "$LINE_COUNT" -eq 3 ] || err "Malformed manifest.json response (unexpected field count)."
VERSION=$(printf '%s\n' "$PARSED" | sed -n '1p')
ART_URL=$(printf '%s\n' "$PARSED" | sed -n '2p')
EXPECTED_SHA=$(printf '%s\n' "$PARSED" | sed -n '3p')

is_stable_semver "$VERSION" || err "Refusing invalid or non-stable manifest version '${VERSION}' (expected vMAJOR.MINOR.PATCH)."
[ -n "$ART_URL" ] || err "No download URL found for ${PLATFORM} in manifest.json."
[ "${#EXPECTED_SHA}" -eq 64 ] && [ -z "$(printf '%s' "$EXPECTED_SHA" | tr -d '0-9a-f')" ] || err "Invalid SHA-256 digest '${EXPECTED_SHA}' for ${PLATFORM}."

if [ -f "$BIN_PATH" ] && [ -x "$BIN_PATH" ]; then
  INSTALLED_VER=""
  if INSTALLED_OUT=$("$BIN_PATH" --version 2>/dev/null); then
    INSTALLED_VER=$(printf '%s\n' "$INSTALLED_OUT" | LC_ALL=C awk '/^agent-onboard[ \t]+[^ \t(]+/{sub(/\(.*/, "", $2); print $2; exit}')
  fi
  if [ -n "$INSTALLED_VER" ]; then
    case "$INSTALLED_VER" in
      dev|*-dev) ;;
      *)
        CMP_RC=0
        check_not_downgrade "$VERSION" "$INSTALLED_VER" || CMP_RC=$?
        if [ "$CMP_RC" -eq 1 ]; then
          err "Refusing to downgrade installed agent-onboard (${INSTALLED_VER}) to older manifest version '${VERSION}'."
        elif [ "$CMP_RC" -ne 0 ]; then
          err "Installed agent-onboard reported unrecognized version '${INSTALLED_VER}'; refusing overwrite."
        fi ;;
    esac
  fi
fi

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
  cleanup
  exec "$BIN_PATH" </dev/tty
fi
say "Run 'agent-onboard' in a new terminal (or source your shell profile) to get started."
