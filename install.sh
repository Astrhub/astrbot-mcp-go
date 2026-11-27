#!/usr/bin/env bash
set -euo pipefail

REPO="${ASTRBOT_MCP_REPO:-Astrhub/astrbot-mcp-go}"
TAG="${ASTRBOT_MCP_VERSION:-latest}"
INSTALL_DIR="${ASTRBOT_MCP_INSTALL_DIR:-$HOME/.astrbot-mcp/bin}"
INSTALL_DIR_SET=0
RELEASE_BASE_URL="${ASTRBOT_MCP_RELEASE_BASE_URL:-https://github.com/$REPO/releases}"
TMP_BIN=""

usage() {
  cat <<'EOF'
Usage: install.sh [--version TAG] [--install-dir PATH] [--repo OWNER/NAME]

Install or update astrbot-mcp from GitHub Releases. The default version is
latest and the default install directory is ~/.astrbot-mcp/bin. Existing
installations are updated through the CLI's native upgrade command.

Examples:
  install.sh --version v1.0.0
  install.sh --version v1.0.0 --install-dir /usr/local/bin
EOF
}

fail() {
  printf 'install error: %s\n' "$1" >&2
  exit 1
}

need() {
  command -v "$1" >/dev/null 2>&1 || fail "required command not found: $1"
}

finish() {
  local action="$1"
  local installed_version
  installed_version="$("$INSTALL_DIR/astrbot-mcp" version)"
  if [ "$TAG" != "latest" ] && [ "$installed_version" != "$TAG" ]; then
    fail "installed version $installed_version does not match requested tag $TAG"
  fi
  printf '%s astrbot-mcp %s at %s\n' "$action" "$installed_version" "$INSTALL_DIR/astrbot-mcp"
  case ":$PATH:" in
    *":$INSTALL_DIR:"*) ;;
    *) printf 'Add it to PATH: export PATH="%s:$PATH"\n' "$INSTALL_DIR" ;;
  esac
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      [ "$#" -ge 2 ] || fail "--version requires a tag"
      TAG="$2"
      shift 2
      ;;
    --install-dir)
      [ "$#" -ge 2 ] || fail "--install-dir requires a path"
      INSTALL_DIR="$2"
      INSTALL_DIR_SET=1
      shift 2
      ;;
    --repo)
      [ "$#" -ge 2 ] || fail "--repo requires OWNER/NAME"
      REPO="$2"
      RELEASE_BASE_URL="${ASTRBOT_MCP_RELEASE_BASE_URL:-https://github.com/$REPO/releases}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      fail "unknown argument: $1"
      ;;
  esac
done

need curl
need tar
case "$(uname -s)" in
  Linux) GOOS="linux" ;;
  Darwin) GOOS="darwin" ;;
  *) fail "install.sh supports Linux and macOS; download a Windows archive from GitHub Releases" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) GOARCH="amd64" ;;
  arm64|aarch64) GOARCH="arm64" ;;
  *) fail "unsupported CPU architecture: $(uname -m)" ;;
esac

if [ "$TAG" != "latest" ] && [[ "$TAG" != v* ]]; then
  TAG="v$TAG"
fi
case "$TAG" in
  ''|*[!A-Za-z0-9._-]*) fail "invalid release tag: $TAG" ;;
esac

if [ "$INSTALL_DIR_SET" -eq 0 ] && command -v astrbot-mcp >/dev/null 2>&1; then
  INSTALL_DIR="$(dirname "$(command -v astrbot-mcp)")"
fi
if [ -x "$INSTALL_DIR/astrbot-mcp" ]; then
  if [ "$TAG" = "latest" ]; then
    "$INSTALL_DIR/astrbot-mcp" upgrade --repo "$REPO"
  else
    "$INSTALL_DIR/astrbot-mcp" upgrade --repo "$REPO" --version "$TAG"
  fi
  finish "Updated"
  exit 0
fi

if [ "$TAG" = "latest" ]; then
  TAG="$(curl -fsSL --retry 3 "https://api.github.com/repos/$REPO/releases/latest" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
  [ -n "$TAG" ] || fail "could not resolve the latest release tag"
fi

ARCHIVE="astrbot-mcp_${TAG}_${GOOS}_${GOARCH}.tar.gz"
CHECKSUMS="astrbot-mcp_${TAG}_SHA256SUMS.txt"
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/astrbot-mcp-install.XXXXXX")"
cleanup() {
  rm -rf -- "$WORK_DIR"
  if [ -n "$TMP_BIN" ]; then
    rm -f -- "$TMP_BIN"
  fi
}
trap cleanup EXIT INT TERM

curl -fsSL --retry 3 "$RELEASE_BASE_URL/download/$TAG/$ARCHIVE" -o "$WORK_DIR/$ARCHIVE"
curl -fsSL --retry 3 "$RELEASE_BASE_URL/download/$TAG/$CHECKSUMS" -o "$WORK_DIR/$CHECKSUMS"

EXPECTED="$(awk -v file="$ARCHIVE" '$2 == file {print $1}' "$WORK_DIR/$CHECKSUMS" | head -n 1)"
[ -n "$EXPECTED" ] || fail "checksum entry not found for $ARCHIVE"
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "$WORK_DIR/$ARCHIVE")"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL="$(shasum -a 256 "$WORK_DIR/$ARCHIVE")"
else
  fail "sha256sum or shasum is required"
fi
ACTUAL="${ACTUAL%% *}"
EXPECTED="$(printf '%s' "$EXPECTED" | tr 'A-F' 'a-f')"
ACTUAL="$(printf '%s' "$ACTUAL" | tr 'A-F' 'a-f')"
[ "$ACTUAL" = "$EXPECTED" ] || fail "SHA256 mismatch for $ARCHIVE"

tar -xzf "$WORK_DIR/$ARCHIVE" -C "$WORK_DIR"
[ -f "$WORK_DIR/astrbot-mcp" ] || fail "archive did not contain astrbot-mcp"
mkdir -p "$INSTALL_DIR"
TMP_BIN="$INSTALL_DIR/.astrbot-mcp.tmp.$$"
cp "$WORK_DIR/astrbot-mcp" "$TMP_BIN"
chmod 0755 "$TMP_BIN"
mv -f "$TMP_BIN" "$INSTALL_DIR/astrbot-mcp"
TMP_BIN=""
finish "Installed"
