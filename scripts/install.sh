#!/usr/bin/env sh
# One-line macOS / Linux installer for codex-downgrade-watch
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/SongZcode/codex-downgrade-watch/main/scripts/install.sh | sh
# Optional env vars:
#   CDW_AUTOSTART=1  # also register launchd / systemd user login autostart

set -eu

REPO="SongZcode/codex-downgrade-watch"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

case "$OS" in
  darwin) OS="darwin" ;;
  linux)  OS="linux" ;;
  *)
    echo "不支持的系统: $OS（Windows 请使用 install.ps1）" >&2
    exit 1
    ;;
esac

case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "不支持的 CPU 架构: $ARCH" >&2
    exit 1
    ;;
esac

ASSET="codex-downgrade-watch-${OS}-${ARCH}"
BASE_URL="https://github.com/${REPO}/releases/latest/download"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

BIN_PATH="${TMP_DIR}/${ASSET}"
SUMS_PATH="${TMP_DIR}/SHA256SUMS.txt"

echo "正在下载最新版 codex-downgrade-watch (${ASSET})..."
curl -fsSL "${BASE_URL}/${ASSET}" -o "$BIN_PATH"

if ! curl -fsSL "${BASE_URL}/SHA256SUMS.txt" -o "$SUMS_PATH"; then
  echo "无法获取 SHA256SUMS.txt 进行完整性校验，已中止安装。" >&2
  exit 1
fi
WANT_HASH="$(awk -v f="$ASSET" '$2 == f || $2 == "*"f {print tolower($1); exit}' "$SUMS_PATH")"
if [ -z "$WANT_HASH" ]; then
  echo "SHA256SUMS.txt 未包含 ${ASSET} 的校验值，已中止安装。" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  GOT_HASH="$(sha256sum "$BIN_PATH" | awk '{print tolower($1)}')"
elif command -v shasum >/dev/null 2>&1; then
  GOT_HASH="$(shasum -a 256 "$BIN_PATH" | awk '{print tolower($1)}')"
else
  echo "系统缺少 sha256sum / shasum，无法校验安装包完整性，已中止安装。" >&2
  exit 1
fi
if [ "$GOT_HASH" != "$WANT_HASH" ]; then
  echo "SHA256 校验失败（预期 ${WANT_HASH}，实际 ${GOT_HASH}），已中止安装。" >&2
  exit 1
fi
echo "SHA256 校验通过 (${GOT_HASH%"${GOT_HASH#????????????}"}...) "

chmod +x "$BIN_PATH"

if [ "$OS" = "darwin" ] && command -v xattr >/dev/null 2>&1; then
  xattr -dr com.apple.quarantine "$BIN_PATH" 2>/dev/null || true
fi

echo "正在安装并接入本机 Codex..."
if [ "${CDW_AUTOSTART:-0}" = "1" ] || [ "${CDW_AUTOSTART:-}" = "true" ]; then
  "$BIN_PATH" install --daemon --autostart
else
  "$BIN_PATH" install --daemon
fi

echo ""
echo "✅ 安装完成！请重启 Codex，降智期间每条回复都提醒，恢复正常后只提醒一次。"
echo "   随时运行 codex-downgrade-watch ui 打开状态看板，或 codex-downgrade-watch doctor 自检。"
