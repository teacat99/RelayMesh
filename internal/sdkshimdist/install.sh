#!/bin/sh
# RelayMesh Cursor SDK 垫片（relaymesh-sdk-agent）一键安装 / 更新（POSIX，Linux 与 macOS）
# 由 Hub 在 GET /sdk/cursor/install.sh 提供；不含任何凭据，也不会读取、写入或打印你的 Cursor API Key。
#
# 做三件事：
#   1. 从下面「下载来源」取与本机系统、CPU 对应的垫片，并用同一来源的 checksums.txt 核对 SHA-256
#      （没有对应条目、哈希不符都直接拒绝，不会换源重试）；
#   2. 新垫片先在原目录里试跑一次（relaymesh-sdk-agent version），能运行才用原子替换装到 ~/.local/bin/relaymesh-sdk-agent；
#      旧版留作 relaymesh-sdk-agent.prev（想退回就把它改回原名）；内容与已装的完全一样时不替换，也不动 .prev；
#   3. 默认接着运行「relaymesh-sdk-agent bridge install」安装 Cursor SDK 桥（命令行里除 --no-bridge 之外的参数都会原样交给它）；
#      只想装 / 更新垫片，就加 --no-bridge。
#
# 下载来源（垫片不随公开发行物分发，GitHub Release 里没有它，所以这里没有「回退到 GitHub」）：
#   - 设置了 RELAYMESH_DOWNLOAD_BASE（自建镜像，其下要有同名垫片文件与 checksums.txt）→ 只用它；
#   - 否则只用本 Hub 的 /sdk/cursor/bin/。本 Hub 没有垫片就明说，并给出自建镜像与本地构建两条路。
#
# 环境变量：
#   RELAYMESH_SDK_INSTALL_BASE   本 Hub 的根地址（必填，例如 https://hub.example.com；从 SDK 页复制的命令会自动带上）
#   RELAYMESH_DOWNLOAD_BASE      自建镜像的根地址（可选）
#   RELAYMESH_SDK_BIN_DIR        安装目录（默认 $HOME/.local/bin；预设里的「可执行文件」要能在 PATH 里找到它，或写完整路径）
set -eu

BIN_DIR="${RELAYMESH_SDK_BIN_DIR:-$HOME/.local/bin}"
BASE="${RELAYMESH_SDK_INSTALL_BASE:-}"
MIRROR="${RELAYMESH_DOWNLOAD_BASE:-}"

if [ -z "$BASE" ] && [ -z "$MIRROR" ]; then
  echo "请设置 RELAYMESH_SDK_INSTALL_BASE 为本 Hub 的根地址（例如 https://hub.example.com）。" >&2
  echo "或在 RelayMesh 的 SDK 页复制完整的安装命令。" >&2
  exit 1
fi

# 把 --no-bridge 拿掉，其余参数（含带空格的值）原样留给 bridge install。
NO_BRIDGE=0
n=$#
while [ "$n" -gt 0 ]; do
  a="$1"
  shift
  n=$((n - 1))
  if [ "$a" = "--no-bridge" ]; then
    NO_BRIDGE=1
  else
    set -- "$@" "$a"
  fi
done

case "$(uname -s)" in
  Linux*)  OS=linux ;;
  Darwin*) OS=darwin ;;
  MINGW*|MSYS*|CYGWIN*) echo "垫片与 Cursor SDK 桥都不支持 Windows，请在 Linux 或 macOS 主机上安装。" >&2; exit 1 ;;
  *) echo "不支持的操作系统：$(uname -s)（垫片只有 Linux 与 macOS 版）" >&2; exit 1 ;;
esac

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "不支持的 CPU 架构：$(uname -m)（垫片只有 amd64 与 arm64 版）" >&2; exit 1 ;;
esac

NAME="relaymesh-sdk-agent-${OS}-${ARCH}"

if command -v curl >/dev/null 2>&1; then
  # fetch <地址> <输出文件>：成功返回 0，失败返回非 0。
  fetch() { curl -fsSL --connect-timeout 15 "$1" -o "$2"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q -T 15 -O "$2" "$1"; }
else
  echo "需要 curl 或 wget。" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  sha256_of() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null 2>&1; then
  sha256_of() { shasum -a 256 "$1" | awk '{print $1}'; }
else
  echo "需要 sha256sum 或 shasum。" >&2
  exit 1
fi

mkdir -p "$BIN_DIR" 2>/dev/null || {
  echo "无法创建安装目录 ${BIN_DIR}。可设置 RELAYMESH_SDK_BIN_DIR 指向一个你能写入的目录。" >&2
  exit 1
}
# 新垫片下载到安装目录里的隐藏临时文件：与最终位置同一个文件系统，最后一步才是原子的 mv。
TMP="$(mktemp "$BIN_DIR/.relaymesh-sdk-agent.XXXXXX" 2>/dev/null)" || {
  echo "无法写入安装目录 ${BIN_DIR}（权限不足或磁盘已满）。可设置 RELAYMESH_SDK_BIN_DIR 指向一个你能写入的目录。" >&2
  exit 1
}
SUMS="$(mktemp "${TMPDIR:-/tmp}/relaymesh-sdk-sums.XXXXXX")" || {
  rm -f "$TMP"
  echo "无法创建临时文件。" >&2
  exit 1
}
trap 'rm -f "$TMP" "$SUMS" "${DEST:-$BIN_DIR/relaymesh-sdk-agent}.prev.tmp"' EXIT
trap 'exit 1' HUP INT TERM

if [ -n "$MIRROR" ]; then
  FROM="自建镜像 ${MIRROR%/}"
  PREFIX="${MIRROR%/}"
else
  FROM="本 Hub"
  PREFIX="${BASE%/}/sdk/cursor/bin"
fi

# 下载失败：说清楚试过哪里、为什么可能失败、还能怎么装，然后退出。
die_download() {
  if [ -n "$MIRROR" ]; then
    echo "从 $FROM 下载 ${NAME} 失败（镜像里要有 ${NAME} 与 checksums.txt）。" >&2
  else
    echo "从 $FROM 下载 ${NAME} 失败：这个 Hub 没有垫片可分发（部署里没有 agent-dist 目录，或目录里没有垫片），也可能是地址不可达、被限流，或没有适合你系统与 CPU 的版本。" >&2
  fi
  echo "垫片不随公开发行物分发，所以这里不会改去 GitHub 下载。可以：" >&2
  echo "  1. 请 Hub 的维护者重新部署：scripts/deploy-direct.sh 会把垫片放进镜像的 agent-dist；" >&2
  echo "  2. 自建镜像：把 ${NAME} 与 checksums.txt 放在同一个目录，设置 RELAYMESH_DOWNLOAD_BASE 指向它后重新运行本命令；" >&2
  echo "  3. 在源码目录里自行构建并安装：go build -o ${BIN_DIR}/relaymesh-sdk-agent ./cmd/relaymesh-sdk-agent，然后运行 relaymesh-sdk-agent bridge install。" >&2
  exit 1
}

fetch "$PREFIX/checksums.txt" "$SUMS" && fetch "$PREFIX/${NAME}" "$TMP" || die_download

WANT="$(awk -v n="$NAME" '$2 == n || $2 == "*" n { print $1; exit }' "$SUMS" | tr 'A-F' 'a-f')"
if [ -z "$WANT" ]; then
  echo "校验文件里没有 ${NAME}（来源：${FROM}）。${MIRROR:+自建镜像的 checksums.txt 要包含垫片文件。}" >&2
  exit 1
fi
case "$WANT" in
  *[!0-9a-f]*) echo "校验文件里 ${NAME} 的哈希不是合法的 SHA-256（来源：${FROM}）。" >&2; exit 1 ;;
esac
if [ "${#WANT}" -ne 64 ]; then
  echo "校验文件里 ${NAME} 的哈希长度不对（来源：${FROM}）。" >&2
  exit 1
fi
GOT="$(sha256_of "$TMP" | tr 'A-F' 'a-f')"
if [ "$GOT" != "$WANT" ]; then
  echo "SHA256 校验失败（来源：${FROM}），没有安装任何东西。" >&2
  exit 1
fi
[ "$FROM" = "本 Hub" ] || echo "已从 ${FROM} 下载 ${NAME}，SHA256 校验通过。" >&2

# 先试跑：校验只证明「下的就是 Hub 发的」，试跑才证明「这个文件在本机能运行」（系统 / CPU 不对、安装目录挂了 noexec 都会在这里暴露）。
chmod 755 "$TMP"
if ! CHECK_OUT="$("$TMP" version </dev/null 2>&1)"; then
  echo "新下载的垫片在本机无法运行，没有替换现有文件：" >&2
  printf '%s\n' "$CHECK_OUT" | head -n 5 >&2
  exit 1
fi
VERSION_LINE="$(printf '%s\n' "$CHECK_OUT" | head -n 1)"

DEST="$BIN_DIR/relaymesh-sdk-agent"
if [ -f "$DEST" ] && cmp -s "$TMP" "$DEST"; then
  echo "垫片已是这个版本：${DEST}（${VERSION_LINE}）。" >&2
  rm -f "$TMP"
else
  if [ -e "$DEST" ]; then
    # 旧版留作 .prev：先硬链接（原子、不占空间），做不到再复制；这一步失败就不替换，现有垫片保持原样。
    rm -f "$DEST.prev" "$DEST.prev.tmp"
    if ! ln "$DEST" "$DEST.prev.tmp" 2>/dev/null; then
      cp -p "$DEST" "$DEST.prev.tmp" || {
        echo "无法备份现有垫片到 ${DEST}.prev，没有替换。" >&2
        exit 1
      }
    fi
    mv -f "$DEST.prev.tmp" "$DEST.prev"
  fi
  mv -f "$TMP" "$DEST"
  echo "已安装垫片 ${DEST}（${VERSION_LINE}）。" >&2
  [ ! -e "$DEST.prev" ] || echo "旧版保留为 ${DEST}.prev；想退回就把它改回 relaymesh-sdk-agent。" >&2
fi

case ":${PATH:-}:" in
  *":${BIN_DIR}:"*) ;;
  *) echo "提示：${BIN_DIR} 不在 PATH 里；Hub 的运行预设里，「可执行文件」请填完整路径 ${DEST}。" >&2 ;;
esac

rm -f "$SUMS"
if [ "$NO_BRIDGE" = "1" ]; then
  echo "已按 --no-bridge 跳过桥的安装；需要时运行：${DEST} bridge install" >&2
  exit 0
fi
# exec 之后 EXIT 钩子不会再跑，上面已经把临时文件清掉。
exec "$DEST" bridge install "$@"
