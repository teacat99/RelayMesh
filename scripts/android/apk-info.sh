#!/usr/bin/env bash
# 读一个 Android 安装包（APK）的关键事实，并核对它「配得上分发」（#417）：是有效的 zip、带能通过 apksigner 复核的签名、
# 不是可调试（debug）构建。
#
#   bash scripts/android/apk-info.sh [--allow-debuggable] <apk>
#
# 全部通过（退出码 0）时，在标准输出打印 key=value 行（脚本好解析，人也好读）：
#   file  size  sha256  package  version_code  version_name  min_sdk  target_sdk
#   abis（lib/ 下的 ABI，逗号分隔，与 stage-apk.sh 决定分发名用的是同一个来源）
#   debuggable（0/1）  signers（签名者个数，只接受 1）  signature_schemes（如 v2,v3）
#   cert_sha256（签名证书的 SHA-256 指纹：公开信息，用来核对「是哪把钥匙签的」）
# 任何一项不过（退出码 1）：只在标准错误说明原因，标准输出什么都不打——调用方不会拿到「半截」信息：
#   不是有效的 APK、没有签名 / 签名不通过 / 包被改过、签名者不是 1 个、带「可调试」标记（除非 --allow-debuggable）。
# 退出码 2 = 用法错误。
#
# 工具（apksigner / aapt2 / java）的找法见 lib-sdk.sh。本脚本不读、不碰任何密钥材料，只验证。
set -euo pipefail

die() { echo "apk-info: $*" >&2; exit 1; }
usage_err() { echo "apk-info: $*" >&2; echo "用法见 bash scripts/android/apk-info.sh --help" >&2; exit 2; }

ALLOW_DEBUGGABLE=0
ARGS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --allow-debuggable) ALLOW_DEBUGGABLE=1; shift ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d'; exit 0 ;;
    --) shift; ARGS+=("$@"); break ;;
    -*) usage_err "未知选项：$1" ;;
    *) ARGS+=("$1"); shift ;;
  esac
done
[ "${#ARGS[@]}" -eq 1 ] || usage_err "需要一个参数：<apk>"
APK="${ARGS[0]}"
[ -f "$APK" ] || die "不是文件：$APK"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib-sdk.sh
. "$SCRIPT_DIR/lib-sdk.sh"
android_find_tools apksigner aapt2

unzip -tq "$APK" >/dev/null 2>&1 || die "不是有效的 APK（zip 校验失败）：$APK"
BADGING="$("$AAPT2" dump badging "$APK" 2>&1)" || die "aapt2 读不了这个 APK：$APK"
PKG="$(sed -n "s/^package: name='\([^']*\)'.*/\1/p" <<<"$BADGING" | head -1)"
[ -n "$PKG" ] || die "读不出包名（不是 Android 应用包？）：$APK"
VCODE="$(sed -n "s/^package: .* versionCode='\([^']*\)'.*/\1/p" <<<"$BADGING" | head -1)"
VNAME="$(sed -n "s/^package: .* versionName='\([^']*\)'.*/\1/p" <<<"$BADGING" | head -1)"
# 最低 SDK：aapt2 34.x 写成 sdkVersion:'26'，37.0.0 起写成 minSdkVersion:'26'，两种都认
MINSDK="$(sed -n "s/^\(sdkVersion\|minSdkVersion\):'\([^']*\)'.*/\2/p" <<<"$BADGING" | head -1)"
TARGETSDK="$(sed -n "s/^targetSdkVersion:'\([^']*\)'.*/\1/p" <<<"$BADGING" | head -1)"
ABIS="$(unzip -Z1 "$APK" | sed -n 's#^lib/\([^/][^/]*\)/.*#\1#p' | sort -u | paste -sd, -)"

DEBUGGABLE=0
if grep -q '^application-debuggable' <<<"$BADGING"; then DEBUGGABLE=1; fi
if [ "$DEBUGGABLE" = 1 ] && [ "$ALLOW_DEBUGGABLE" != 1 ]; then
  die "这个包带「可调试」标记（debug 构建），不分发：$APK（要用 release 构建；确实要看可调试包的信息时加 --allow-debuggable）"
fi

VERIFY="$("$APKSIGNER" verify --verbose --print-certs "$APK" 2>&1)" \
  || die "没有通过 apksigner 复核（没有签名、签名不对或包被改过）：$APK；apksigner 说：$(head -3 <<<"$VERIFY" | paste -sd' ' -)"
grep -q '^Verifies' <<<"$VERIFY" || die "apksigner 没有给出 Verifies，不当作已签名：$APK"
SIGNERS="$(sed -n 's/^Number of signers: //p' <<<"$VERIFY" | head -1)"
[ "$SIGNERS" = 1 ] || die "签名者个数是 '${SIGNERS:-?}'，只接受 1 个：$APK"
FPR="$(android_cert_fpr <<<"$VERIFY")"
[ -n "$FPR" ] || die "取不到唯一的签名证书 SHA-256 指纹：$APK；apksigner 的复核输出（只含公开的证书信息）：$(head -c 1500 <<<"$VERIFY" | paste -sd'|' -)"
SCHEMES="$(sed -n 's/^Verified using v\([0-9.]*\) scheme.*: true$/v\1/p' <<<"$VERIFY" | paste -sd, -)"

printf 'file=%s\n' "$APK"
printf 'size=%s\n' "$(stat -c %s "$APK")"
printf 'sha256=%s\n' "$(sha256sum "$APK" | cut -d' ' -f1)"
printf 'package=%s\n' "$PKG"
printf 'version_code=%s\n' "$VCODE"
printf 'version_name=%s\n' "$VNAME"
printf 'min_sdk=%s\n' "$MINSDK"
printf 'target_sdk=%s\n' "$TARGETSDK"
printf 'abis=%s\n' "$ABIS"
printf 'debuggable=%s\n' "$DEBUGGABLE"
printf 'signers=%s\n' "$SIGNERS"
printf 'signature_schemes=%s\n' "$SCHEMES"
printf 'cert_sha256=%s\n' "$FPR"
