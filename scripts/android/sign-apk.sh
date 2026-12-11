#!/usr/bin/env bash
# 给 Android 安装包（APK）加发布签名（#415 P2，用户 Q368 a）。
#
#   bash scripts/android/sign-apk.sh [--allow-debuggable] <输入.apk> <输出.apk>
#
# 签名材料只从环境变量读，不接受命令行参数（命令行会进进程列表与 shell 历史）。有两种给法，二选一（两种同时给就报错，退出 2）：
#
#   ① 密钥库（.jks / .keystore / .p12）：
#   RM_ANDROID_KEYSTORE        密钥库文件的路径
#   RM_ANDROID_KEY_ALIAS       密钥别名
#   RM_ANDROID_KEYSTORE_PASS   密钥库口令
#   RM_ANDROID_KEY_PASS        密钥口令（可选；不设就等于密钥库口令。PKCS12 密钥库里两者本来就必须相同）
#
#   ② 私钥 + 证书（apksigner 的 --key / --cert；把 .p12 里的钥匙导出成两个文件时用，#425 的生产包就是这样签的）：
#   RM_ANDROID_KEY_PK8         私钥文件的路径，必须是 PKCS#8 DER 格式（用 openssl 导出：`openssl pkcs8 -topk8 -nocrypt -outform DER`）
#   RM_ANDROID_CERT_PEM        签名证书文件的路径（X.509，PEM 或 DER 都行）
#   RM_ANDROID_KEY_PASS        私钥口令（可选；只有私钥文件本身是加密的才需要，没加密就别设）。注意 apksigner 只读得懂旧式（PBES1）加密的 PKCS#8：
#                              加密导出要用 `openssl pkcs8 -topk8 -v1 PBE-SHA1-3DES -outform DER`；openssl 默认的 AES（PBES2）加密它读不了
#                              （报 "PBES2 SecretKeyFactory not available"）。不加密、靠文件权限保护最省事
#   私钥文件的权限若让组 / 其他用户也读得到，会打印一条警告（建议 chmod 600）；私钥与证书对不上、私钥不是 PKCS#8 DER、
#   加密了却没给口令，apksigner 都会失败（本脚本让它的标准输入接 /dev/null，所以不会停在终端上等人输入口令）。
#
# 口令以 `env:变量名` 的方式交给 apksigner，不出现在它的命令行里；本脚本从不打印、复制或记录口令、密钥库与私钥的内容，
# 只打印签名证书的 SHA-256 指纹（公开信息，用来核对「是哪把钥匙签的」）。
#
# 做法：先核对输入（是 APK、不是可调试构建）→ 没对齐就先 zipalign（apksigner 要求签名前对齐）→ apksigner 签名 →
#       用 apksigner 复核（含证书指纹）→ 原子地落到输出路径。任何一步失败都不留输出文件（旧的同名输出也会先删掉，
#       免得一份过期的已签名包被当成这次的产物）。输入文件原样不动。
#
#   --allow-debuggable   允许给带「可调试」标记的包签名（默认拒绝：可调试包只供开发自测，不应该用发布密钥签、更不应该分发）
#
# 工具（apksigner / zipalign / aapt2 / java）的找法与可调整的变量见 lib-sdk.sh（自测用 RM_APKSIGNER / RM_ZIPALIGN / RM_AAPT2）。
#
# 退出码：0 = 已签名并复核；1 = 失败（没有输出文件）；2 = 用法 / 环境变量错误。
set -euo pipefail

die() { echo "sign-apk: $*" >&2; exit 1; }
usage_err() { echo "sign-apk: $*" >&2; echo "用法见 bash scripts/android/sign-apk.sh --help" >&2; exit 2; }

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
[ "${#ARGS[@]}" -eq 2 ] || usage_err "需要两个参数：<输入.apk> <输出.apk>"
IN="${ARGS[0]}"
OUT="${ARGS[1]}"

# ---------------------------------------------------------------- 环境变量（先查齐，再动任何文件）
KS_VARS=(RM_ANDROID_KEYSTORE RM_ANDROID_KEY_ALIAS RM_ANDROID_KEYSTORE_PASS)
PEM_VARS=(RM_ANDROID_KEY_PK8 RM_ANDROID_CERT_PEM)
ks_any=0
pem_any=0
for v in "${KS_VARS[@]}"; do [ -z "${!v:-}" ] || ks_any=1; done
for v in "${PEM_VARS[@]}"; do [ -z "${!v:-}" ] || pem_any=1; done
[ "$ks_any$pem_any" != "11" ] || usage_err "密钥库（${KS_VARS[*]}）与私钥 + 证书（${PEM_VARS[*]}）两种签名材料同时给了：只能二选一"
if [ "$pem_any" = 1 ]; then
  MODE=pem
  need_vars=("${PEM_VARS[@]}")
else
  MODE=ks
  need_vars=("${KS_VARS[@]}")
fi
missing=()
for v in "${need_vars[@]}"; do
  [ -n "${!v:-}" ] || missing+=("$v")
done
if [ "${#missing[@]}" -ne 0 ]; then
  hint="口令只从环境变量读；不接受命令行参数"
  [ "$MODE" = pem ] || hint="$hint；也可以改给私钥 + 证书：${PEM_VARS[*]}"
  usage_err "没有设置环境变量：${missing[*]}（$hint）"
fi
if [ "$MODE" = ks ]; then
  [ -f "$RM_ANDROID_KEYSTORE" ] && [ -r "$RM_ANDROID_KEYSTORE" ] || die "密钥库文件不存在或不可读：$RM_ANDROID_KEYSTORE"
else
  [ -f "$RM_ANDROID_KEY_PK8" ] && [ -r "$RM_ANDROID_KEY_PK8" ] || die "私钥文件不存在或不可读：$RM_ANDROID_KEY_PK8"
  [ -f "$RM_ANDROID_CERT_PEM" ] && [ -r "$RM_ANDROID_CERT_PEM" ] || die "证书文件不存在或不可读：$RM_ANDROID_CERT_PEM"
  key_perm="$(stat -c %a -- "$RM_ANDROID_KEY_PK8" 2>/dev/null || echo 000)"
  if [ $((8#$key_perm & 8#077)) -ne 0 ]; then
    echo "sign-apk: 警告：私钥文件 $RM_ANDROID_KEY_PK8 的权限是 $key_perm，同组或其他用户也读得到；建议 chmod 600" >&2
  fi
fi
[ -f "$IN" ] || die "输入不是文件：$IN"
[ "$(readlink -f -- "$IN")" != "$(readlink -f -- "$OUT")" ] || die "输入与输出是同一个文件：$IN（签名不能原地覆盖输入）"

# 旧的同名输出先删：之后任何一步失败，都不能留下一份看起来像这次产物的过期文件。
rm -f -- "$OUT"

# ---------------------------------------------------------------- 工具（找法见 lib-sdk.sh）
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib-sdk.sh
. "$SCRIPT_DIR/lib-sdk.sh"
android_find_tools apksigner zipalign aapt2

# ---------------------------------------------------------------- 输入核对
unzip -tq "$IN" >/dev/null 2>&1 || die "不是有效的 APK（zip 校验失败）：$IN"
BADGING="$("$AAPT2" dump badging "$IN" 2>&1)" || die "aapt2 读不了这个 APK：$IN"
if grep -q '^application-debuggable' <<<"$BADGING" && [ "$ALLOW_DEBUGGABLE" != 1 ]; then
  die "这个包带「可调试」标记（debug 构建）：不用发布密钥签名、也不分发。要签 release 构建（build-apk.sh --release）；确实要签可调试包时加 --allow-debuggable：$IN"
fi

# ---------------------------------------------------------------- 对齐 + 签名
WORK="$(mktemp -d "${TMPDIR:-/tmp}/rm-sign-apk.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT
SRC="$IN"
if ! "$ZIPALIGN" -c 4 "$IN" >/dev/null 2>&1; then
  "$ZIPALIGN" -f -p 4 "$IN" "$WORK/aligned.apk" >/dev/null || die "zipalign 失败：$IN"
  SRC="$WORK/aligned.apk"
  echo "sign-apk: 输入没有按 4 字节对齐，已先 zipalign"
fi

# apksigner 的标准输入接 /dev/null：口令不对、私钥加密了却没给口令时它会直接失败，而不是停在终端上等人输入（无人值守也不会挂住）
if [ "$MODE" = ks ]; then
  KEYPASS_VAR="RM_ANDROID_KEY_PASS"
  [ -n "${RM_ANDROID_KEY_PASS:-}" ] || KEYPASS_VAR="RM_ANDROID_KEYSTORE_PASS"
  "$APKSIGNER" sign \
    --ks "$RM_ANDROID_KEYSTORE" \
    --ks-key-alias "$RM_ANDROID_KEY_ALIAS" \
    --ks-pass env:RM_ANDROID_KEYSTORE_PASS \
    --key-pass "env:$KEYPASS_VAR" \
    --out "$WORK/signed.apk" \
    "$SRC" </dev/null || die "apksigner 签名失败（口令、别名或密钥库不对？详情见上）"
else
  PEM_ARGS=(--key "$RM_ANDROID_KEY_PK8" --cert "$RM_ANDROID_CERT_PEM")
  [ -z "${RM_ANDROID_KEY_PASS:-}" ] || PEM_ARGS+=(--key-pass env:RM_ANDROID_KEY_PASS)
  "$APKSIGNER" sign \
    "${PEM_ARGS[@]}" \
    --out "$WORK/signed.apk" \
    "$SRC" </dev/null || die "apksigner 签名失败（私钥不是 PKCS#8 DER、加密了没设 RM_ANDROID_KEY_PASS、口令不对、私钥用了 AES（PBES2）加密——apksigner 只认 openssl pkcs8 -topk8 -v1 PBE-SHA1-3DES 的旧式加密，或私钥与证书对不上？详情见上）"
fi

# ---------------------------------------------------------------- 复核
VERIFY="$("$APKSIGNER" verify --verbose --print-certs "$WORK/signed.apk" 2>&1)" || die "刚签出的包没有通过 apksigner 复核（不应发生）：$VERIFY"
grep -q '^Verifies' <<<"$VERIFY" || die "apksigner 复核没有给出 Verifies（不应发生）"
FPR="$(android_cert_fpr <<<"$VERIFY")"
[ -n "$FPR" ] || die "取不到唯一的签名证书 SHA-256 指纹（不应发生）。apksigner 的复核输出（只含公开的证书信息）：$(head -c 1500 <<<"$VERIFY" | paste -sd'|' -)"
SCHEMES="$(sed -n 's/^Verified using v\([0-9.]*\) scheme.*: true$/v\1/p' <<<"$VERIFY" | paste -sd, -)"

# 落盘要原子：先写到输出目录里的临时文件，再改名（工作目录可能在别的文件系统上，直接 mv 会退化成「复制再删」）。
OUT_DIR="$(dirname -- "$OUT")"
mkdir -p -- "$OUT_DIR"
TMP_OUT="$(mktemp "$OUT_DIR/.sign-apk.XXXXXX")"
trap 'rm -rf "$WORK" "$TMP_OUT"' EXIT
cp -- "$WORK/signed.apk" "$TMP_OUT"
chmod 0644 "$TMP_OUT"
mv -f -- "$TMP_OUT" "$OUT"

echo "sign-apk: 已签名并复核 → $OUT"
echo "sign-apk: 大小 $(stat -c %s "$OUT") 字节  sha256=$(sha256sum "$OUT" | cut -d' ' -f1)"
echo "sign-apk: 签名方案 ${SCHEMES:-?}；签名证书 SHA-256 指纹 ${FPR}（公开信息，用来核对是哪把钥匙签的）"
