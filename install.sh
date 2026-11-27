#!/usr/bin/env bash
set -euo pipefail

REPO="${ASTRBOT_MCP_REPO:-Astrhub/astrbot-mcp-go}"
TAG="${ASTRBOT_MCP_VERSION:-latest}"
INSTALL_DIR="${ASTRBOT_MCP_INSTALL_DIR:-$HOME/.astrbot-mcp/bin}"
INSTALL_DIR_SET=0
if [ -n "${ASTRBOT_MCP_INSTALL_DIR:-}" ]; then
  INSTALL_DIR_SET=1
fi
CONFIGURE="auto"
if [ -n "${ASTRBOT_MCP_CONFIG_DIR:-}" ] || [ -n "${ASTRBOT_DIR:-}" ] || [ -n "${ASTRBOT_URL:-}" ] || [ -n "${ASTRBOT_AUTO_START:-}" ] || [ -n "${ASTRBOT_CAPABILITY_MODE:-}" ]; then
  CONFIGURE="yes"
fi
CONFIG_DIR="${ASTRBOT_MCP_CONFIG_DIR:-$HOME/.astrbot-mcp}"
GLOBAL_DIR="${ASTRBOT_MCP_GLOBAL_DIR:-$HOME/.local/bin}"
ASTRBOT_DIR="${ASTRBOT_DIR:-}"
ASTRBOT_URL="${ASTRBOT_URL:-http://127.0.0.1:6185}"
AUTO_START="${ASTRBOT_AUTO_START:-manual}"
CAP_MODE="${ASTRBOT_CAPABILITY_MODE:-audit}"
LANG_CODE="${ASTRBOT_MCP_LANG:-}"
if [ -z "$LANG_CODE" ]; then
  case "${LANG:-}" in
    zh_*) LANG_CODE="zh-CN" ;;
    *) LANG_CODE="en-US" ;;
  esac
fi
REGISTER="ask"
YES=0
RELEASE_BASE_URL="${ASTRBOT_MCP_RELEASE_BASE_URL:-https://github.com/$REPO/releases}"
TMP_BIN=""
REGISTER_FAILED=0

usage() {
  cat <<'EOF'
Usage: install.sh [options]

Install or update astrbot-mcp from GitHub Releases. Interactive mode offers
language, install directory, optional environment configuration, and optional
global MCP registration. Existing installations use the CLI's native upgrade.

Options:
  --version TAG          Install a specific tag (default: latest)
  --install-dir PATH     Set the executable directory
  --lang zh-CN|en-US     Set the interactive language
  --configure            Configure .astrbot-mcp without being asked
  --no-config            Skip environment configuration
  --config-dir PATH      Set the .astrbot-mcp directory (implies --configure)
  --astrbot-dir PATH     Set ASTRBOT_DIR (implies --configure)
  --url URL              Set ASTRBOT_URL (implies --configure)
  --auto-start POLICY    Set manual, lazy, or eager (implies --configure)
  --mode MODE            Set audit, dev, or full (implies --configure)
  --register all|none   Register the global astrbot-mcp command (default with --yes: all)
  --global-dir PATH     Override the global command directory
  --yes, -y              Skip all prompts; defaults to no config and registers the global command
  --repo OWNER/NAME      Override the GitHub repository
  -h, --help             Show this help
EOF
}

fail() {
  printf 'install error: %s\n' "$1" >&2
  exit 1
}

need() {
  command -v "$1" >/dev/null 2>&1 || fail "required command not found: $1"
}

prompt_text() {
  local variable="$1"
  local zh="$2"
  local en="$3"
  local default="$4"
  local label value
  if [ "$YES" -eq 1 ]; then
    printf -v "$variable" '%s' "$default"
    return
  fi
  if [ "$LANG_CODE" = "zh-CN" ]; then
    label="$zh"
  else
    label="$en"
  fi
  if [ -n "$default" ]; then
    label="$label [$default]"
  fi
  printf '%s: ' "$label" > /dev/tty
  IFS= read -r value < /dev/tty || value=""
  if [ -z "$value" ]; then
    value="$default"
  fi
  printf -v "$variable" '%s' "$value"
}

prompt_bool() {
  local variable="$1"
  local zh="$2"
  local en="$3"
  local default="${4:-no}"
  local answer answer_lower
  prompt_text answer "$zh" "$en" "$default"
  answer_lower="$(printf '%s' "$answer" | tr 'A-Z' 'a-z')"
  case "$answer_lower" in
    y|yes|是) printf -v "$variable" '%s' "yes" ;;
    *) printf -v "$variable" '%s' "no" ;;
  esac
}

finish() {
  local action="$1"
  local installed_version
  installed_version="$("$INSTALL_DIR/astrbot-mcp" version)"
  if [ "$TAG" != "latest" ] && [ "$installed_version" != "$TAG" ]; then
    fail "installed version $installed_version does not match requested tag $TAG"
  fi
  if [ "$LANG_CODE" = "zh-CN" ]; then
    case "$action" in
      Installed) action="安装完成" ;;
      Updated) action="更新完成" ;;
    esac
    printf '%s：astrbot-mcp %s，位置：%s\n' "$action" "$installed_version" "$INSTALL_DIR/astrbot-mcp"
  else
    printf '%s astrbot-mcp %s at %s\n' "$action" "$installed_version" "$INSTALL_DIR/astrbot-mcp"
  fi
  path_dir="$INSTALL_DIR"
  if [ "$REGISTER" = "all" ] && [ "$REGISTER_FAILED" -eq 0 ]; then
    path_dir="$GLOBAL_DIR"
  fi
  case ":$PATH:" in
    *":$path_dir:"*) ;;
    *) printf 'Add it to PATH: export PATH="%s:$PATH"\n' "$path_dir" ;;
  esac
}

configure_install() {
  if [ "$CONFIGURE" != "yes" ]; then
    return
  fi
  init_args=(init --dir "$CONFIG_DIR" --url "$ASTRBOT_URL" --mode "$CAP_MODE" --auto-start "$AUTO_START")
  if [ -n "$ASTRBOT_DIR" ]; then
    init_args+=(--astrbot-dir "$ASTRBOT_DIR")
  fi
  "$INSTALL_DIR/astrbot-mcp" "${init_args[@]}"
}

register_global_command() {
  if [ "$REGISTER" = "none" ]; then
    return
  fi
  global_target="$GLOBAL_DIR/astrbot-mcp"
  if [ -e "$global_target" ] || [ -L "$global_target" ]; then
    if [ "$LANG_CODE" = "zh-CN" ]; then
      printf '全局命令已存在，未覆盖：%s\n' "$global_target" >&2
    else
      printf 'Global command already exists; it was not overwritten: %s\n' "$global_target" >&2
    fi
    REGISTER_FAILED=1
    return
  fi
  if ! mkdir -p "$GLOBAL_DIR" || ! ln -s "$INSTALL_DIR/astrbot-mcp" "$global_target"; then
    printf 'Failed to register the global command at %s.\n' "$global_target" >&2
    REGISTER_FAILED=1
  fi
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
    --lang)
      [ "$#" -ge 2 ] || fail "--lang requires zh-CN or en-US"
      LANG_CODE="$2"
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
      [ "$#" -ge 2 ] || fail "--config-dir requires a path"
      CONFIG_DIR="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --astrbot-dir)
      [ "$#" -ge 2 ] || fail "--astrbot-dir requires a path"
      ASTRBOT_DIR="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --url)
      [ "$#" -ge 2 ] || fail "--url requires a URL"
      ASTRBOT_URL="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --auto-start)
      [ "$#" -ge 2 ] || fail "--auto-start requires manual, lazy, or eager"
      AUTO_START="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --mode)
      [ "$#" -ge 2 ] || fail "--mode requires audit, dev, or full"
      CAP_MODE="$2"
      CONFIGURE="yes"
      shift 2
      ;;
    --global-dir)
      [ "$#" -ge 2 ] || fail "--global-dir requires a path"
      GLOBAL_DIR="$2"
      shift 2
      ;;
    --register)
      [ "$#" -ge 2 ] || fail "--register requires all, none, or a comma-separated client list"
      REGISTER="$2"
      shift 2
      ;;
    --yes|-y)
      YES=1
      shift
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

case "$LANG_CODE" in
  zh-CN|en-US) ;;
  *) fail "unsupported language: $LANG_CODE" ;;
esac
if [ "$YES" -eq 1 ]; then
  if [ "$CONFIGURE" = "auto" ]; then CONFIGURE="no"; fi
  if [ "$REGISTER" = "ask" ]; then REGISTER="all"; fi
fi

need curl
need tar
case "$(uname -s)" in
  Linux) GOOS="linux" ;;
  Darwin) GOOS="darwin" ;;
  *) fail "install.sh supports Linux and macOS; use install.ps1 on Windows" ;;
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
case "$AUTO_START" in
  manual|lazy|eager) ;;
  *) fail "invalid auto-start policy: $AUTO_START" ;;
esac
case "$CAP_MODE" in
  audit|dev|full) ;;
  *) fail "invalid capability mode: $CAP_MODE" ;;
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
  if [ "$REGISTER" = "ask" ] && [ "$CONFIGURE" = "auto" ]; then
    finish "Updated"
    exit 0
  fi
  configure_install
  register_global_command
  finish "Updated"
  if [ "$REGISTER_FAILED" -ne 0 ]; then
    exit 1
  fi
  exit 0
fi

if [ "$YES" -eq 0 ] && ! (exec 3</dev/tty) 2>/dev/null; then
  fail "interactive mode requires a terminal; use --yes for unattended installation"
fi
prompt_text LANG_CODE "请选择语言：zh-CN 或 en-US" "Choose language: zh-CN or en-US" "$LANG_CODE"
lang_normalized="$(printf '%s' "$LANG_CODE" | tr 'A-Z' 'a-z')"
case "$lang_normalized" in
  1|zh|zh-cn) LANG_CODE="zh-CN" ;;
  2|en|en-us) LANG_CODE="en-US" ;;
  *) fail "unsupported language: $LANG_CODE" ;;
esac
prompt_text INSTALL_DIR "请输入安装目录" "Installation directory" "$INSTALL_DIR"

if [ "$CONFIGURE" = "auto" ]; then
  prompt_bool CONFIGURE "是否配置环境变量？默认不配置" "Configure environment variables? Default: no" "no"
fi
if [ "$CONFIGURE" = "yes" ]; then
  prompt_text CONFIG_DIR "配置目录" "Configuration directory" "$CONFIG_DIR"
  prompt_text ASTRBOT_DIR "AstrBot 源码目录（可留空）" "AstrBot source directory (optional)" "$ASTRBOT_DIR"
  prompt_text ASTRBOT_URL "AstrBot 地址" "AstrBot URL" "$ASTRBOT_URL"
  prompt_text AUTO_START "自动启动策略：manual/lazy/eager" "Auto-start policy: manual/lazy/eager" "$AUTO_START"
  prompt_text CAP_MODE "权限档位：audit/dev/full" "Capability mode: audit/dev/full" "$CAP_MODE"
fi
case "$AUTO_START" in
  manual|lazy|eager) ;;
  *) fail "invalid auto-start policy: $AUTO_START" ;;
esac
case "$CAP_MODE" in
  audit|dev|full) ;;
  *) fail "invalid capability mode: $CAP_MODE" ;;
esac

if [ "$REGISTER" = "ask" ]; then
  prompt_bool REGISTER "是否注册全局命令？" "Register MCP globally?" "no"
  if [ "$REGISTER" = "yes" ]; then
    REGISTER="all"
  else
    REGISTER="none"
  fi
fi
case "$REGISTER" in
  all|none) ;;
  *) fail "--register must be all or none" ;;
esac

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

configure_install
register_global_command

finish "Installed"
if [ "$REGISTER_FAILED" -ne 0 ]; then
  exit 1
fi
