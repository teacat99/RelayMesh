#!/usr/bin/env bash
# 被 source 的小库（不单独运行）：找 Android build-tools 与 java（#417）。sign-apk.sh 与 apk-info.sh 共用，
# 免得「SDK 放在哪、java 从哪来」的规则在两个脚本里各写一遍、将来改一处漏一处。
#
#   . "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib-sdk.sh"
#   android_find_tools [apksigner] [zipalign] [aapt2]     # 不带参数 = 三个都要
#
# 调用方需要先定义 die()（找不到工具时用它报错退出）。成功后设置 SDK、APKSIGNER、ZIPALIGN、AAPT2
# （只设置被要求的那几个），并且——当要求了 apksigner（它是个 java 启动脚本）时——保证 PATH 里有 java。
#
# 可调整（自测用）：RM_APKSIGNER / RM_ZIPALIGN / RM_AAPT2 直接指定工具，给了就不再去找 build-tools；
# 否则从 ANDROID_SDK_ROOT（或 ANDROID_HOME，再退到 $HOME/android-sdk）的最新 build-tools 里找；
# 设了 RM_ANDROID_BUILD_TOOLS（如 34.0.0）就只用这一个版本的 build-tools，不存在就报错、不悄悄换别的：
# GitHub 的运行器预装了好几个版本（v2.3.0-rc.1 时最新是 37.0.0），「取最新」会让发布流水线用上本机从没试过的那一版，
# 所以公开库的发布工作流把它钉在自己用 sdkmanager 装的那一版上；
# java 取 PATH 里的，再退到 $SDK/jdk、JAVA_HOME。
#
#   android_cert_fpr < <apksigner verify --verbose --print-certs 的输出>
#   从 apksigner 复核输出里取签名证书的 SHA-256 指纹（小写十六进制，一行）。取不到、或者不止一种指纹时什么都不打印，调用方照旧报错。
#   apksigner 的输出写法随 build-tools 版本变过：34.x 是「Signer #1 certificate SHA-256 digest: <hex>」，37.0.0 起是
#   「V3.0 Signer: certificate SHA-256 digest: <hex>」（v3.1 / v3.2 签名还会带 minSdkVersion 范围），所以按「含 Signer 的行里的
#   certificate SHA-256 digest」取，不认具体前缀（rc.1 在 GitHub 运行器上就败在这里：只认前一种写法，取到空）。
#   只有一种指纹才算数：多个签名者给出不同指纹说明包里不止一把钥匙，不能悄悄取第一个当作「是哪把钥匙签的」。

android_cert_fpr() {
  local fprs
  fprs="$(sed -n 's/^.*[Ss]igner.*certificate SHA-256 digest: *\([0-9a-fA-F]\{64\}\) *$/\1/p' | tr 'A-F' 'a-f' | sort -u)"
  if [ -n "$fprs" ] && [ "$(wc -l <<<"$fprs")" -eq 1 ]; then printf '%s\n' "$fprs"; fi
  return 0
}

android_find_tools() {
  local want=("$@") t bt="" need_bt=0
  [ "${#want[@]}" -gt 0 ] || want=(apksigner zipalign aapt2)

  SDK="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-$HOME/android-sdk}}"
  APKSIGNER="${RM_APKSIGNER:-}"
  ZIPALIGN="${RM_ZIPALIGN:-}"
  AAPT2="${RM_AAPT2:-}"

  for t in "${want[@]}"; do
    case "$t" in
      apksigner) [ -n "$APKSIGNER" ] || need_bt=1 ;;
      zipalign) [ -n "$ZIPALIGN" ] || need_bt=1 ;;
      aapt2) [ -n "$AAPT2" ] || need_bt=1 ;;
      *) die "android_find_tools：不认识的工具名 $t" ;;
    esac
  done
  if [ "$need_bt" = 1 ]; then
    if [ -n "${RM_ANDROID_BUILD_TOOLS:-}" ]; then
      bt="$SDK/build-tools/$RM_ANDROID_BUILD_TOOLS"
      [ -d "$bt" ] || die "RM_ANDROID_BUILD_TOOLS=$RM_ANDROID_BUILD_TOOLS 指定的 build-tools 不存在：$bt"
    else
      # 目录不存在时 ls 返回非 0：调用方开着 set -e -o pipefail，不加 || true 会在这里无声地退出，下面的报错就看不到了。
      bt="$(ls -d "$SDK"/build-tools/*/ 2>/dev/null | sort -V | tail -1 | sed 's#/$##' || true)"
      [ -n "$bt" ] || die "找不到 Android build-tools（ANDROID_SDK_ROOT=$SDK）"
    fi
    [ -n "$APKSIGNER" ] || APKSIGNER="$bt/apksigner"
    [ -n "$ZIPALIGN" ] || ZIPALIGN="$bt/zipalign"
    [ -n "$AAPT2" ] || AAPT2="$bt/aapt2"
  fi

  local path
  for t in "${want[@]}"; do
    case "$t" in
      apksigner) path="$APKSIGNER" ;;
      zipalign) path="$ZIPALIGN" ;;
      aapt2) path="$AAPT2" ;;
    esac
    [ -x "$path" ] || die "找不到工具：$path"
  done

  case " ${want[*]} " in
    *" apksigner "*)
      if ! command -v java >/dev/null 2>&1; then
        local cand
        for cand in "$SDK/jdk" "${JAVA_HOME:-}"; do
          if [ -n "$cand" ] && [ -x "$cand/bin/java" ]; then export JAVA_HOME="$cand" PATH="$cand/bin:$PATH"; break; fi
        done
      fi
      command -v java >/dev/null 2>&1 || die "找不到 java（apksigner 需要）：设置 JAVA_HOME，或把 JDK 放在 $SDK/jdk"
      ;;
  esac
}
