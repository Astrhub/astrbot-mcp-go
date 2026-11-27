#!/bin/sh
# Install or update astrbot-mcp without interactive prompts.
set -eu

REPO="${ASTRBOT_MCP_REPO:-Astrhub/astrbot-mcp-go}"
TAG="${ASTRBOT_MCP_VERSION:-latest}"
RELEASE_BASE_URL="${ASTRBOT_MCP_RELEASE_BASE_URL:-}"
NO_MODIFY_PATH="${ASTRBOT_MCP_NO_MODIFY_PATH:-0}"
CONFIGURE="no"
CONFIG_DIR="${ASTRBOT_MCP_CONFIG_DIR:-$HOME/.astrbot-mcp}"
if [ -n "${ASTRBOT_MCP_CONFIG_DIR:-}" ] || [ -n "${ASTRBOT_DIR:-}" ] || [ -n "${ASTRBOT_URL:-}" ] || [ -n "${ASTRBOT_AUTO_START:-}" ] || [ -n "${ASTRBOT_CAPABILITY_MODE:-}" ]; then
  CONFIGURE="yes"
fi
ASTRBOT_DIR="${ASTRBOT_DIR:-}"
ASTRBOT_URL="${ASTRBOT_URL:-http://127.0.0.1:6185}"
AUTO_START="${ASTRBOT_AUTO_START:-manual}"
CAP_MODE="${ASTRBOT_CAPABILITY_MODE:-audit}"

if [ -n "${ASTRBOT_MCP_INSTALL_DIR:-}" ]; then
  INSTALL_DIR="$ASTRBOT_MCP_INSTALL_DIR"
elif [ -n "${XDG_BIN_HOME:-}" ]; then
  INSTALL_DIR="$XDG_BIN_HOME"
else
  INSTALL_DIR="$HOME/.local/bin"
fi

usage() {
  cat <<'EOF'
Usage: install.sh [options]

Install the latest astrbot-mcp release to XDG_BIN_HOME or ~/.local/bin.
Existing installations use the CLI's native upgrade command. No prompts are
shown; --yes is accepted for compatibility.

Options:
  -b, --install-dir PATH   Override the installation directory
  -v, --version TAG        Install a specific tag (default: latest)
      --repo OWNER/NAME    Override the GitHub repository
      --configure          Write optional .astrbot-mcp configuration
      --no-config          Do not write configuration (default)
      --config-dir PATH    Configuration directory (implies --configure)
      --astrbot-dir PATH   AstrBot source directory (implies --configure)
      --url URL            AstrBot URL (implies --configure)
      --auto-start POLICY  manual, lazy, or eager (implies --configure)
      --mode MODE          audit, dev, or full (implies --configure)
      --no-modify-path     Do not print PATH setup instructions
  -y, --yes                Accepted for unattended-install compatibility
  -h, --help               Show this help
EOF
}

err() {
  printf 'ERROR: %s\n' "$1" >&2
  exit 1
}

need() {
  command -v "$1" >/dev/null 2>&1 || err "required command not found: $1"
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    -b|--install-dir)
      [ "$#" -ge 2 ] || err "$1 requires a path"
      INSTALL_DIR="$2"
      shift 2
      ;;
    -v|--version)
      [ "$#" -ge 2 ] || err "$1 requires a tag"
      TAG="$2"
      shift 2
      ;;
    --repo)
      [ "$#" -ge 2 ] || err "--repo requires OWNER/NAME"
      REPO="$2"
      shift 2
      ;;
    --configure)
      CONFIGURE="yes"
      shift
      ;;
    --no-config)
      CONFIGURE="no"
      shift
      ;;
    --config-dir)
      [ "$#" -ge 2 ] || err "--config-dir requires a path"
      CONFIG_DIR="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --astrbot-dir)
      [ "$#" -ge 2 ] || err "--astrbot-dir requires a path"
      ASTRBOT_DIR="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --url)
      [ "$#" -ge 2 ] || err "--url requires a URL"
      ASTRBOT_URL="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --auto-start)
      [ "$#" -ge 2 ] || err "--auto-start requires a policy"
      AUTO_START="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --mode)
      [ "$#" -ge 2 ] || err "--mode requires a capability mode"
      CAP_MODE="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --no-modify-path)
      NO_MODIFY_PATH=1
      shift
      ;;
    -y|--yes)
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      err "unknown argument: $1 (use --help)"
      ;;
  esac
done

if [ -z "$RELEASE_BASE_URL" ]; then
  RELEASE_BASE_URL="https://github.com/$REPO/releases"
fi
case "$TAG" in
  latest) ;;
  ''|*[!A-Za-z0-9._-]*) err "invalid release tag: $TAG" ;;
  v*) ;;
  *) TAG="v$TAG" ;;
esac
case "$AUTO_START" in
  manual|lazy|eager) ;;
  *) err "invalid auto-start policy: $AUTO_START" ;;
esac
case "$CAP_MODE" in
  audit|dev|full) ;;
  *) err "invalid capability mode: $CAP_MODE" ;;
esac
case "$(uname -s)" in
  Linux) GOOS="linux" ;;
  Darwin) GOOS="darwin" ;;
  *) err "install.sh supports Linux and macOS; use install.ps1 on Windows" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) GOARCH="amd64" ;;
  arm64|aarch64) GOARCH="arm64" ;;
  *) err "unsupported CPU architecture: $(uname -m)" ;;
esac
need tar

configure_install() {
  [ "$CONFIGURE" = "yes" ] || return 0
  if [ -n "$ASTRBOT_DIR" ]; then
    "$INSTALL_DIR/astrbot-mcp" init --dir "$CONFIG_DIR" --url "$ASTRBOT_URL" --mode "$CAP_MODE" --auto-start "$AUTO_START" --astrbot-dir "$ASTRBOT_DIR"
  else
    "$INSTALL_DIR/astrbot-mcp" init --dir "$CONFIG_DIR" --url "$ASTRBOT_URL" --mode "$CAP_MODE" --auto-start "$AUTO_START"
  fi
}

finish_install() {
  action="$1"
  expected_version="$2"
  installed_version="$("$INSTALL_DIR/astrbot-mcp" version)"
  if [ "$expected_version" != "latest" ] && [ "$installed_version" != "$expected_version" ]; then
    err "installed version $installed_version does not match requested tag $expected_version"
  fi
  printf '%s astrbot-mcp %s at %s\n' "$action" "$installed_version" "$INSTALL_DIR/astrbot-mcp"
  if [ "$NO_MODIFY_PATH" != "1" ]; then
    case ":$PATH:" in
      *":$INSTALL_DIR:"*) ;;
      *) printf 'Add it to PATH: export PATH="%s:$PATH"\n' "$INSTALL_DIR" ;;
    esac
  fi
}

if [ -x "$INSTALL_DIR/astrbot-mcp" ]; then
  if [ "$TAG" = "latest" ]; then
    "$INSTALL_DIR/astrbot-mcp" upgrade --repo "$REPO"
  else
    "$INSTALL_DIR/astrbot-mcp" upgrade --repo "$REPO" --version "$TAG"
  fi
  configure_install
  finish_install "Updated" "$TAG"
  exit 0
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/astrbot-mcp-install.XXXXXX")"
TMP_BIN=""
cleanup() {
  rm -rf "$WORK_DIR"
  if [ -n "$TMP_BIN" ]; then
    rm -f "$TMP_BIN"
  fi
}
trap cleanup EXIT INT TERM

download() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 "$1" -o "$2"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$2" "$1"
  else
    err "curl or wget is required"
  fi
}

RELEASE_API_BASE="${ASTRBOT_MCP_RELEASE_API_URL:-https://api.github.com/repos/$REPO/releases}"
if [ "$TAG" = "latest" ]; then
  download "$RELEASE_API_BASE/latest" "$WORK_DIR/release.json"
  TAG="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$WORK_DIR/release.json" | head -n 1)"
  [ -n "$TAG" ] || err "could not resolve the latest release tag"
else
  download "$RELEASE_API_BASE/tags/$TAG" "$WORK_DIR/release.json"
fi

ARCHIVE="astrbot-mcp_${TAG}_${GOOS}_${GOARCH}.tar.gz"
EXPECTED="$(sed 's/[{},]/\n&\n/g' "$WORK_DIR/release.json" | awk -F'"' -v file="$ARCHIVE" '
  $0 == "{" { depth++ }
  $0 == "}" {
    if (depth == 2) {
      if (name == file && digest != "") { print digest; exit }
      name = ""; digest = ""
    }
    depth--
  }
  depth == 2 && $2 == "name" { name = $4 }
  depth == 2 && $2 == "digest" { d = $4; sub(/^[Ss][Hh][Aa]256:/, "", d); digest = d }
')"
case "$EXPECTED" in
  [0-9A-Fa-f][0-9A-Fa-f]*) [ "${#EXPECTED}" -eq 64 ] || err "invalid sha256 digest for $ARCHIVE" ;;
  *) err "sha256 digest not found for $ARCHIVE" ;;
esac
download "$RELEASE_BASE_URL/download/$TAG/$ARCHIVE" "$WORK_DIR/$ARCHIVE"
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "$WORK_DIR/$ARCHIVE")"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL="$(shasum -a 256 "$WORK_DIR/$ARCHIVE")"
elif command -v openssl >/dev/null 2>&1; then
  ACTUAL="$(openssl dgst -sha256 "$WORK_DIR/$ARCHIVE" | awk '{print $NF}')"
else
  err "sha256sum, shasum, or openssl is required"
fi
ACTUAL="${ACTUAL%% *}"
EXPECTED="$(printf '%s' "$EXPECTED" | tr 'A-F' 'a-f')"
ACTUAL="$(printf '%s' "$ACTUAL" | tr 'A-F' 'a-f')"
[ "$ACTUAL" = "$EXPECTED" ] || err "SHA256 mismatch for $ARCHIVE"

tar --no-same-owner -xzf "$WORK_DIR/$ARCHIVE" -C "$WORK_DIR"
[ -f "$WORK_DIR/astrbot-mcp" ] || err "archive did not contain astrbot-mcp"
mkdir -p "$INSTALL_DIR"
TMP_BIN="$INSTALL_DIR/.astrbot-mcp.tmp.$$"
cp "$WORK_DIR/astrbot-mcp" "$TMP_BIN"
chmod 0755 "$TMP_BIN"
mv -f "$TMP_BIN" "$INSTALL_DIR/astrbot-mcp"
TMP_BIN=""
configure_install
finish_install "Installed" "$TAG"
