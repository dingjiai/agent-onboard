#!/bin/sh
# agent-onboard macOS & Linux rootless CLI bootstrap script (POSIX sh, 7-bit ASCII, LF, mawk-safe).
set -eu

CHANNEL='stable'
REPO='dingjiai/agent-onboard'
PRIMARY_BASE='https://get.dingjiai.com'

NO_LAUNCH=0
case "${AGENT_ONBOARD_NO_LAUNCH:-0}" in 1|true) NO_LAUNCH=1 ;; esac
for arg in "$@"; do case "$arg" in --no-launch) NO_LAUNCH=1 ;; --force) ;; esac; done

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
    wget -q --timeout=30 -O "$2" "$1"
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
cleanup() { [ -n "$PART_FILE" ] && rm -f "$PART_FILE"; rm -rf "$TMP_DIR"; }
trap cleanup EXIT INT TERM

say "Installing agent-onboard CLI (${PLATFORM})..."
MANIFEST_FILE="${TMP_DIR}/manifest.json"
MANIFEST_OK=0
for murl in $MANIFEST_URLS; do
  http_get "$murl" "$MANIFEST_FILE" 2>/dev/null && { MANIFEST_OK=1; break; }
done
[ "$MANIFEST_OK" = "1" ] || err "Failed to fetch manifest.json from all sources."

PARSED=$(tr '{},' '\n\n\n' < "$MANIFEST_FILE" | awk -v plat="\"${PLATFORM}\"" '
  ver == "" && match($0, /"version"[ \t]*:[ \t]*"[^"]+"/) {
    s = substr($0, RSTART, RLENGTH); sub(/^"version"[ \t]*:[ \t]*"/, "", s); sub(/"$/, "", s); ver = s
  }
  !found && index($0, plat) > 0 { found = 1; next }
  found && url == "" && match($0, /"url"[ \t]*:[ \t]*"[^"]+"/) {
    s = substr($0, RSTART, RLENGTH); sub(/^"url"[ \t]*:[ \t]*"/, "", s); sub(/"$/, "", s); url = s
  }
  found && sha == "" && match($0, /"sha256"[ \t]*:[ \t]*"[0-9a-fA-F]+"/) {
    s = substr($0, RSTART, RLENGTH); sub(/^"sha256"[ \t]*:[ \t]*"/, "", s); sub(/"$/, "", s); sha = tolower(s)
  }
  found && url != "" && sha != "" { exit }
  END { printf "%s\n%s\n%s\n", ver, url, sha }
')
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
mv -f "$PART_FILE" "$BIN_PATH"
PART_FILE=""
[ "$OS" = "darwin" ] && command -v xattr >/dev/null 2>&1 && xattr -d com.apple.quarantine "$BIN_PATH" 2>/dev/null || true

ESCAPED_DIR=$(printf '%s' "$BIN_DIR" | sed 's/\\/\\\\/g; s/"/\\"/g; s/\$/\\$/g; s/`/\\`/g')
FENCE_BEGIN='# >>> agent-onboard >>>'
FENCE_END='# <<< agent-onboard <<<'

update_rc_file() {
  rc="$1"
  if [ -f "$rc" ] && grep -Fqx "$FENCE_BEGIN" "$rc" 2>/dev/null && grep -Fqx "$FENCE_END" "$rc" 2>/dev/null; then
    existing=$(awk -v b="$FENCE_BEGIN" -v e="$FENCE_END" '
      $0 == b { inside=1; next } $0 == e { exit }
      inside && /^export PATH=".*"$/ {
        s = $0; sub(/^export PATH="/, "", s); sub(/"$/, "", s); sub(/:\$PATH$/, "", s); sub(/:\$\{PATH\}$/, "", s); print s; exit
      }
    ' "$rc")
    case ":${existing}:" in *":${ESCAPED_DIR}:"*) return 0 ;; esac
    new_inner="${ESCAPED_DIR}${existing:+:${existing}}"
    AWK_FENCE_LINE="export PATH=\"${new_inner}:\$PATH\"" awk -v b="$FENCE_BEGIN" -v e="$FENCE_END" '
      $0 == b { print; print ENVIRON["AWK_FENCE_LINE"]; skip=1; next }
      $0 == e { skip=0; print; next }
      !skip { print }
    ' "$rc" > "${TMP_DIR}/rc.tmp"
    mv -f "${TMP_DIR}/rc.tmp" "$rc"
  else
    [ -f "$rc" ] && printf '\n' >> "$rc"
    printf '%s\nexport PATH="%s:$PATH"\n%s\n' "$FENCE_BEGIN" "$ESCAPED_DIR" "$FENCE_END" >> "$rc"
  fi
}

if [ "$OS" = "darwin" ]; then
  PRIMARY_RCS=".zshrc"; OPT_RCS=".bash_profile .bashrc"
elif [ "$(basename "${SHELL:-sh}")" = "zsh" ]; then
  PRIMARY_RCS=".zshrc .profile"; OPT_RCS=".bashrc"
else
  PRIMARY_RCS=".bashrc .profile"; OPT_RCS=".zshrc"
fi
for f in $PRIMARY_RCS; do update_rc_file "${HOME}/${f}"; done
for f in $OPT_RCS; do [ -f "${HOME}/${f}" ] && update_rc_file "${HOME}/${f}"; done

export PATH="${BIN_DIR}:${PATH}"
say "Installed agent-onboard ${VERSION} -> ${BIN_PATH}"
if [ "$NO_LAUNCH" = "0" ] && [ -r /dev/tty ] && [ -w /dev/tty ]; then
  exec "$BIN_PATH" </dev/tty
fi
say "Run 'agent-onboard' in a new terminal (or source your shell profile) to get started."
