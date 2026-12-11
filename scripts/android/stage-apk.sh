#!/usr/bin/env bash
# 把构建好的 Android 安装包放进 Hub 的 Agent 分发目录，让「接入主机 → Android」能给出「从服务端下载」的链接（#414 / #415）。
#
#   bash scripts/android/stage-apk.sh --dist <agent-dist 目录> <apk> [<apk> …]
#   bash scripts/android/stage-apk.sh --check <apk> [<apk> …]          # 只检查并打印，不复制
#
# 文件名由 APK 里实际带的 ABI 决定，不由调用者决定——名字写错就等于对用户说谎（把只支持模拟器的包叫成「通用包」）：
#   arm64-v8a + x86_64  → relaymesh-agent-android-universal.apk   （推荐：手机与模拟器都能装，约 20 MB）
#   只有 arm64-v8a      → relaymesh-agent-android-arm64.apk       （只给 64 位 ARM 手机，约 10 MB）
#   其它组合（只有 x86_64、带 armeabi-v7a / x86 等）一律拒绝：32 位 ARM 暂不支持（Q366），只有 x86_64 的包只供模拟器自测、不分发。
# 这两个名字就是 Hub 白名单里的名字（internal/installer/android_dist.go），改动时两边一起改（有测试核对）。
#
# 校验和、大小、ABI 由 Hub 在 /api/v1/terminal/status 的 install.android 里直接给出，页面展示给用户核对；
# APK 不进 Agent 的 checksums.txt（那份清单只服务安装脚本）。复制是原子的（先写同目录的临时文件再改名），Hub 不会读到写了一半的包。
#
# 本脚本不碰签名、也不验证签名：签名由 sign-apk.sh（build-apk.sh --release 会调用它）完成，分发前的核对（签名能通过 apksigner、
# 不是可调试构建）由 apk-info.sh 做；部署时 layer-apk.sh 把分发目录里的包叠进镜像之前会再核对一遍，不合格的包会让部署中止。
# 用哪个密钥签、放不放生产分发目录是你的决定（见 docs/terminal-operations.md §12.2「构建、签名与放进 Hub」）。
set -euo pipefail

UNIVERSAL="relaymesh-agent-android-universal.apk"
ARM64="relaymesh-agent-android-arm64.apk"

die() { echo "stage-apk: $*" >&2; exit 1; }

DIST=""
CHECK=0
APKS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --dist) DIST="${2:?--dist 需要一个目录}"; shift 2 ;;
    --check) CHECK=1; shift ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d'; exit 0 ;;
    --*) die "未知选项：$1（--help 查看用法）" ;;
    *) APKS+=("$1"); shift ;;
  esac
done

[ "${#APKS[@]}" -gt 0 ] || die "至少给一个 APK（--help 查看用法）"
if [ "$CHECK" -eq 0 ]; then
  [ -n "$DIST" ] || die "要用 --dist 指定 Agent 分发目录（只想检查就用 --check）"
  [ -d "$DIST" ] || die "分发目录不存在：$DIST"
else
  [ -z "$DIST" ] || die "--check 与 --dist 不能同时用"
fi
command -v unzip >/dev/null || die "需要 unzip"
command -v sha256sum >/dev/null || die "需要 sha256sum"

# 先把每个包都检查完、算好目标名，全部没问题才开始复制：不会出现「复制了一半又报错」。
declare -A TARGET_OF=()
NAMES=()
for apk in "${APKS[@]}"; do
  [ -f "$apk" ] || die "不是文件：$apk"
  unzip -tq "$apk" >/dev/null 2>&1 || die "不是有效的 APK（zip 校验失败）：$apk"
  abis="$(unzip -Z1 "$apk" | sed -n 's#^lib/\([^/][^/]*\)/.*#\1#p' | sort -u | paste -sd, -)"
  case "$abis" in
    "arm64-v8a,x86_64") name="$UNIVERSAL" ;;
    "arm64-v8a") name="$ARM64" ;;
    "") die "APK 里没有任何原生库（lib/<abi>/）：$apk" ;;
    *) die "这个 APK 的 ABI 组合不能分发：${abis}（只接受 arm64-v8a,x86_64 或只有 arm64-v8a；32 位 ARM 暂不支持，只有 x86_64 的包只供模拟器自测）：$apk" ;;
  esac
  [ -z "${TARGET_OF[$name]:-}" ] || die "两个 APK 的目标名字相同（${name}）：${TARGET_OF[$name]} 与 $apk"
  TARGET_OF[$name]="$apk"
  NAMES+=("$name")
done

for name in "${NAMES[@]}"; do
  apk="${TARGET_OF[$name]}"
  size="$(stat -c %s "$apk")"
  sum="$(sha256sum "$apk" | cut -d' ' -f1)"
  abis="$(unzip -Z1 "$apk" | sed -n 's#^lib/\([^/][^/]*\)/.*#\1#p' | sort -u | paste -sd, -)"
  if [ "$CHECK" -eq 1 ]; then
    echo "$name  ${size} 字节  ABI=${abis}  sha256=${sum}  （来自 $apk，未复制）"
    continue
  fi
  dest="$DIST/$name"
  old=""
  [ -f "$dest" ] && old="$(sha256sum "$dest" | cut -d' ' -f1)"
  tmp="$(mktemp "$DIST/.stage-apk.XXXXXX")"
  trap 'rm -f "$tmp"' EXIT
  cp -- "$apk" "$tmp"
  chmod 0644 "$tmp"
  mv -f -- "$tmp" "$dest"
  trap - EXIT
  if [ -n "$old" ] && [ "$old" != "$sum" ]; then
    echo "$name  ${size} 字节  ABI=${abis}  sha256=${sum}  （已替换旧文件 sha256=${old:0:12}…）"
  elif [ -n "$old" ]; then
    echo "$name  ${size} 字节  ABI=${abis}  sha256=${sum}  （内容相同，已刷新）"
  else
    echo "$name  ${size} 字节  ABI=${abis}  sha256=${sum}"
  fi
done
