#!/usr/bin/env bash
# 构建 Android 原生 Agent 的 c-shared 库（#355 阶段 1，R1′：进程内 + 很薄的 JNI）。
#
#   bash scripts/android/build-agent-lib.sh [abi…]        # 默认 arm64-v8a x86_64
#   ANDROID_NDK_HOME=… RELAYMESH_VERSION=… bash scripts/android/build-agent-lib.sh arm64-v8a
#
# 产物（都是生成物，目录已在 .gitignore 里，不入库）：
#   android/app/src/main/jniLibs/<abi>/librelaymesh_agent.so   阶段 1：进程内的 Agent（c-shared，由 System.loadLibrary 加载）
#   android/app/src/main/jniLibs/<abi>/libagentexec.so         阶段 2（#372）：特权宿主的可执行文件（PIE 可执行，不是共享库）——
#                                                              叫 lib*.so 只是为了让 AGP 把它放进 APK 的 lib/<abi>/，安装时（extractNativeLibs=true）
#                                                              解到 nativeLibraryDir，再由特权通道复制到 /data/local/tmp 下执行（见 stage2 方案 §3.5）。
# 只能是 GOOS=android + cgo（NDK 的 clang）：静态 GOOS=linux 构建在 App 身份下没有 DNS / 系统根证书，还会因 faccessat2 被 seccomp 杀掉（评估 §10）。
# NDK 版本以 android/ndk-version.txt 为准（r26d = 26.3.11579264）；ANDROID_NDK_HOME 优先，否则取 $ANDROID_SDK_ROOT/ndk/<该版本>。
#
# 内存纪律（env.mdc）：这是重任务，脚本开头把自己的 oom_score_adj 调高，万一 OOM 先杀它。
set -euo pipefail
echo 800 > /proc/self/oom_score_adj 2>/dev/null || true

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

API="${ANDROID_API:-26}" # = minSdk：链接时只能用这个 API 级别以内的 bionic 符号，保证老设备也能加载
ABIS=("$@")
[ "${#ABIS[@]}" -gt 0 ] || ABIS=(arm64-v8a x86_64)

NDK_VER="$(tr -d '[:space:]' < android/ndk-version.txt)"
NDK="${ANDROID_NDK_HOME:-${ANDROID_SDK_ROOT:-${ANDROID_HOME:-}}/ndk/$NDK_VER}"
BIN="$NDK/toolchains/llvm/prebuilt/linux-x86_64/bin"
[ -x "$BIN/clang" ] || { echo "找不到 NDK 的 clang：$BIN（设置 ANDROID_NDK_HOME，或安装 ndk;$NDK_VER）" >&2; exit 1; }

REV="$(go run ./cmd/agentrev)"
VERSION="${RELAYMESH_VERSION:-dev-$(date +%Y%m%d)-$(git rev-parse --short HEAD 2>/dev/null || echo nogit)}"
LD="-s -w -X main.version=$VERSION -X main.rev=$REV -extldflags=-Wl,-z,max-page-size=16384"

# 16 KB 页对齐（Android 15+ 的要求；这里提前满足）：所有 LOAD 段的对齐必须 ≥ 0x4000。
check_align() {
  command -v readelf >/dev/null 2>&1 || return 0
  local bad
  bad="$(readelf -lW "$1" | awk '$1=="LOAD" {print $NF}' | while read -r a; do [ $((a)) -ge $((0x4000)) ] || echo "$a"; done)"
  [ -z "$bad" ] || { echo "$1：LOAD 段对齐不足 16 KB：$bad" >&2; exit 1; }
}

# 特权宿主必须是位置无关的可执行文件（ELF 类型 DYN + 动态链接器 /system/bin/linker*）：Android 5 起拒绝执行非 PIE 的可执行文件。
check_exec_elf() {
  command -v readelf >/dev/null 2>&1 || return 0
  local typ interp
  typ="$(readelf -hW "$1" | awk -F: '/Type:/ {gsub(/^[ \t]+/, "", $2); print $2}')"
  case "$typ" in DYN*) ;; *) echo "$1：ELF 类型是「$typ」，特权宿主必须是 PIE 可执行文件（DYN）" >&2; exit 1 ;; esac
  interp="$(readelf -lW "$1" | sed -n 's/.*Requesting program interpreter: \(.*\)\].*/\1/p')"
  case "$interp" in /system/bin/linker*) ;; *) echo "$1：动态链接器是「$interp」，应为 /system/bin/linker*（GOOS=android + cgo）" >&2; exit 1 ;; esac
}

for abi in "${ABIS[@]}"; do
  case "$abi" in
    arm64-v8a) goarch=arm64; triple=aarch64-linux-android ;;
    x86_64)    goarch=amd64; triple=x86_64-linux-android ;;
    *) echo "不支持的 ABI：$abi（只有 arm64-v8a 与 x86_64；x86_64 仅为模拟器）" >&2; exit 2 ;;
  esac
  out="android/app/src/main/jniLibs/$abi"
  mkdir -p "$out"
  echo "== $abi：go build -buildmode=c-shared（API $API，版本 $VERSION，指纹 $REV）"
  CGO_ENABLED=1 GOOS=android GOARCH="$goarch" CC="$BIN/${triple}${API}-clang" \
    go build -trimpath -buildmode=c-shared -ldflags "$LD" -o "$out/librelaymesh_agent.so" ./cmd/relaymesh-agent-android
  rm -f "$out/librelaymesh_agent.h" # c-shared 顺带生成的头文件，用不上
  check_align "$out/librelaymesh_agent.so"
  ls -l "$out/librelaymesh_agent.so"

  echo "== $abi：go build -buildmode=pie（特权宿主可执行文件 libagentexec.so）"
  CGO_ENABLED=1 GOOS=android GOARCH="$goarch" CC="$BIN/${triple}${API}-clang" \
    go build -trimpath -buildmode=pie -ldflags "$LD" -o "$out/libagentexec.so" ./cmd/relaymesh-agent-android-exec
  chmod 0755 "$out/libagentexec.so"
  check_align "$out/libagentexec.so"
  check_exec_elf "$out/libagentexec.so"
  ls -l "$out/libagentexec.so"
done
