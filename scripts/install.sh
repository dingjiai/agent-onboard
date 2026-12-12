#!/bin/sh
# agent-onboard macOS & Linux rootless CLI bootstrap script
# Pure POSIX sh (7-bit ASCII, no BOM, LF, zero bashisms).
set -eu

CHANNEL='stable'
REPO='dingjiai/agent-onboard'
PRIMARY_BASE='https://get.dingjiai.com'

NO_LAUNCH=0
if [ "${AGENT_ONBOARD_NO_LAUNCH:-0}" = "1" ] || [ "${AGENT_ONBOARD_NO_LAUNCH:-}" = "true" ]; then
  NO_LAUNCH=1
fi

for arg in "$@"; do
  case "$arg" in
    --no-launch) NO_LAUNCH=1 ;;
    --force) ;;
  esac
done

say() { printf '%s\n' "$*"; }
err() { printf 'Error: %s\n' "$*" >&2; exit 1; }

UNAME_S=$(uname -s 2>/dev/null || echo unknown)
UNAME_M=$(uname -m 2>/dev/null || echo unknown)

case "$UNAME_S" in
  Darwin) OS='darwin' ;;
  Linux)  OS='linux' ;;
  *) err "Unsupported OS '$UNAME_S'. Only macOS (darwin) and Linux are supported by install.sh." ;;
esac

case "$UNAME_M" in
  x86_64|amd64)  ARCH='amd64' ;;
  arm64|aarch64) ARCH='arm64' ;;
  *) err "Unsupported architecture '$UNAME_M'. Only 64-bit amd64 and arm64 are supported." ;;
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

is_loopback_http() {
  case "$1" in
    http://127.0.0.1:*|http://127.0.0.1/*|http://127.0.0.1) return 0 ;;
    http://localhost:*|http://localhost/*|http://localhost) return 0 ;;
    http://\[::1\]:*|http://\[::1\]/*|http://\[::1\]) return 0 ;;
    *) return 1 ;;
  esac
}

ALLOW_LOCAL_HTTP=0
CUSTOM_MIRROR="${AGENT_ONBOARD_MIRROR:-}"
CUSTOM_MIRROR=$(printf '%s' "$CUSTOM_MIRROR" | sed 's:/*$::')
if [ -n "$CUSTOM_MIRROR" ]; then
  case "$CUSTOM_MIRROR" in
    https://*) ;;
    *)
      if is_loopback_http "$CUSTOM_MIRROR"; then
        ALLOW_LOCAL_HTTP=1
      else
        err "Rejected insecure AGENT_ONBOARD_MIRROR '$CUSTOM_MIRROR' (https:// required)."
      fi
      ;;
  esac
  MANIFEST_URLS="${CUSTOM_MIRROR}/manifest.json"
else
  MANIFEST_URLS="${PRIMARY_BASE}/manifest.json"
  if [ "$CHANNEL" = "stable" ]; then
    MANIFEST_URLS="${MANIFEST_URLS} https://github.com/${REPO}/releases/latest/download/manifest.json"
  fi
fi

validate_url() {
  case "$1" in
    https://*) return 0 ;;
    *)
      if [ "$ALLOW_LOCAL_HTTP" = "1" ] && is_loopback_http "$1"; then
        return 0
      fi
      return 1
      ;;
  esac
}

http_get() {
  url="$1"
  out="$2"
  validate_url "$url" || return 1
  if command -v curl >/dev/null 2>&1; then
    case "$url" in
      https://*)
        curl -fsSL --connect-timeout 15 --max-time 120 --proto '=https' --proto-redir '=https' -o "$out" "$url"
        ;;
      *)
        curl -fsSL --connect-timeout 15 --max-time 120 -o "$out" "$url"
        ;;
    esac
    return $?
  elif command -v wget >/dev/null 2>&1; then
    wget -q --timeout=30 -O "$out" "$url"
    return $?
  else
    err "Neither curl nor wget is installed."
  fi
}

calc_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print tolower($1)}'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha256 "$1" | awk '{print tolower($NF)}'
  else
    err "No SHA-256 tool found (need sha256sum, shasum, or openssl)."
  fi
}

TMP_DIR=$(mktemp -d 2>/dev/null || mktemp -d -t agent-onboard)
cleanup() { rm -rf "$TMP_DIR"; }
trap cleanup EXIT INT TERM

say "Installing agent-onboard CLI (${PLATFORM})..."
MANIFEST_FILE="${TMP_DIR}/manifest.json"
MANIFEST_OK=0
for murl in $MANIFEST_URLS; do
  if http_get "$murl" "$MANIFEST_FILE" 2>/dev/null; then
    MANIFEST_OK=1
    break
  fi
done
[ "$MANIFEST_OK" = "1" ] || err "Failed to fetch manifest.json from all sources."

# Extract version, artifact url, and sha256 for target platform using pure POSIX awk.
PARSED=$(awk -v plat="$PLATFORM" '
  BEGIN { in_plat=0; depth=0; ver=""; url=""; sha=""; }
  {
    line = $0
    if (ver == "" && match(line, /"version"[[:space:]]*:[[:space:]]*"[^"]+"/)) {
      s = substr(line, RSTART, RLENGTH)
      sub(/^"version"[[:space:]]*:[[:space:]]*"/, "", s)
      sub(/"$/, "", s)
      ver = s
    }
    if (!in_plat && index(line, "\"" plat "\"") > 0) {
      in_plat = 1
      depth = 0
    }
    if (in_plat) {
      tmp = line
      while (index(tmp, "{") > 0) { depth++; sub(/\{/, "", tmp) }
      if (url == "" && match(line, /"url"[[:space:]]*:[[:space:]]*"[^"]+"/)) {
        s = substr(line, RSTART, RLENGTH)
        sub(/^"url"[[:space:]]*:[[:space:]]*"/, "", s)
        sub(/"$/, "", s)
        url = s
      }
      if (sha == "" && match(line, /"sha256"[[:space:]]*:[[:space:]]*"[0-9a-fA-F]{64}"/)) {
        s = substr(line, RSTART, RLENGTH)
        sub(/^"sha256"[[:space:]]*:[[:space:]]*"/, "", s)
        sub(/"$/, "", s)
        sha = tolower(s)
      }
      tmp = line
      while (index(tmp, "}") > 0) { depth--; sub(/\}/, "", tmp) }
      if (depth <= 0 && (url != "" || sha != "")) { in_plat = 0 }
    }
  }
  END { printf "%s\n%s\n%s\n", ver, url, sha }
' "$MANIFEST_FILE")

VERSION=$(printf '%s\n' "$PARSED" | sed -n '1p')
ART_URL=$(printf '%s\n' "$PARSED" | sed -n '2p')
EXPECTED_SHA=$(printf '%s\n' "$PARSED" | sed -n '3p')

[ -n "$ART_URL" ] || err "No download URL found for ${PLATFORM} in manifest.json."
case "$EXPECTED_SHA" in
  [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) ;;
  *) err "Invalid SHA-256 digest '${EXPECTED_SHA}' for ${PLATFORM} in manifest.json." ;;
esac

mkdir -p "$BIN_DIR"
PART_FILE="${BIN_DIR}/.agent-onboard.$$.part"
trap 'rm -f "$PART_FILE"; cleanup' EXIT INT TERM

DL_OK=0
if http_get "$ART_URL" "$PART_FILE" 2>/dev/null; then
  DL_OK=1
else
  case "$ART_URL" in
    https://github.com/*) ;;
    *)
      if [ -n "$VERSION" ] && [ -z "$CUSTOM_MIRROR" ]; then
        GH_URL="https://github.com/${REPO}/releases/download/${VERSION}/${BIN_ASSET}"
        say "Primary download failed, falling back to GitHub Releases..."
        if http_get "$GH_URL" "$PART_FILE" 2>/dev/null; then
          DL_OK=1
        fi
      fi
      ;;
  esac
fi
[ "$DL_OK" = "1" ] || err "Failed to download ${BIN_ASSET}."

ACTUAL_SHA=$(calc_sha256 "$PART_FILE")
[ "$ACTUAL_SHA" = "$EXPECTED_SHA" ] || err "SHA-256 mismatch: expected ${EXPECTED_SHA}, got ${ACTUAL_SHA}."

chmod 0755 "$PART_FILE"
mv -f "$PART_FILE" "$BIN_PATH"
if [ "$OS" = "darwin" ] && command -v xattr >/dev/null 2>&1; then
  xattr -d com.apple.quarantine "$BIN_PATH" 2>/dev/null || true
fi

# Idempotently upsert BIN_DIR into managed PATH fence without clobbering existing managed dirs.
ESCAPED_DIR=$(printf '%s' "$BIN_DIR" | sed 's/\\/\\\\/g; s/"/\\"/g; s/\$/\\$/g; s/`/\\`/g')
FENCE_BEGIN='# >>> agent-onboard >>>'
FENCE_END='# <<< agent-onboard <<<'

update_rc_file() {
  rc="$1"
  if [ -f "$rc" ] && grep -Fqx "$FENCE_BEGIN" "$rc" 2>/dev/null && grep -Fqx "$FENCE_END" "$rc" 2>/dev/null; then
    existing_inner=$(awk -v b="$FENCE_BEGIN" -v e="$FENCE_END" '
      $0 == b { inside=1; next }
      $0 == e { inside=0; exit }
      inside && /^export PATH=".*"$/ {
        s = $0
        sub(/^export PATH="/, "", s)
        sub(/"$/, "", s)
        sub(/:\$PATH$/, "", s)
        sub(/:\$\{PATH\}$/, "", s)
        print s
        exit
      }
    ' "$rc")
    case ":${existing_inner}:" in
      *":${ESCAPED_DIR}:"*) return 0 ;;
    esac
    if [ -n "$existing_inner" ]; then
      new_inner="${ESCAPED_DIR}:${existing_inner}"
    else
      new_inner="${ESCAPED_DIR}"
    fi
    tmp_rc="${TMP_DIR}/rc.tmp"
    awk -v b="$FENCE_BEGIN" -v e="$FENCE_END" -v line="export PATH=\"${new_inner}:\$PATH\"" '
      $0 == b { print; print line; skip=1; next }
      $0 == e { skip=0; print; next }
      !skip { print }
    ' "$rc" > "$tmp_rc"
    mv -f "$tmp_rc" "$rc"
  else
    [ -f "$rc" ] && printf '\n' >> "$rc"
    printf '%s\nexport PATH="%s:$PATH"\n%s\n' "$FENCE_BEGIN" "$ESCAPED_DIR" "$FENCE_END" >> "$rc"
  fi
}

SHELL_NAME=$(basename "${SHELL:-sh}")
if [ "$OS" = "darwin" ]; then
  update_rc_file "${HOME}/.zshrc"
  [ -f "${HOME}/.bash_profile" ] && update_rc_file "${HOME}/.bash_profile"
  [ -f "${HOME}/.bashrc" ] && update_rc_file "${HOME}/.bashrc"
else
  if [ "$SHELL_NAME" = "zsh" ]; then
    update_rc_file "${HOME}/.zshrc"
    update_rc_file "${HOME}/.profile"
    [ -f "${HOME}/.bashrc" ] && update_rc_file "${HOME}/.bashrc"
  else
    update_rc_file "${HOME}/.bashrc"
    update_rc_file "${HOME}/.profile"
    [ -f "${HOME}/.zshrc" ] && update_rc_file "${HOME}/.zshrc"
  fi
fi

export PATH="${BIN_DIR}:${PATH}"
say "Installed agent-onboard ${VERSION} -> ${BIN_PATH}"

if [ "$NO_LAUNCH" = "0" ] && [ -r /dev/tty ] && [ -w /dev/tty ]; then
  exec "$BIN_PATH" </dev/tty
fi
say "Run 'agent-onboard' in a new terminal (or source your shell profile) to get started."
