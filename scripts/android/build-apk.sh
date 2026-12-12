#!/usr/bin/env bash
# 构建 Android 原生 Agent 的 APK（#355 阶段 1）。
#
#   bash scripts/android/build-apk.sh [选项]
#
#   --abis a,b       打进 APK 的 ABI（默认 arm64-v8a,x86_64；x86_64 只为模拟器）
#   --release        构建 release（没有「可调试」标记）。设了签名环境变量（下面的 RM_ANDROID_KEYSTORE 等，或私钥 + 证书那一组
#                    RM_ANDROID_KEY_PK8 / RM_ANDROID_CERT_PEM）就由 sign-apk.sh 签名、产物叫 app-release.apk；
#                    没设就保持未签名（app-release-unsigned.apk，装不上）
#   --require-signing  与 --release 合用：没有签名环境变量就失败（CI 用，免得悄悄发出一个装不上的包）
#   --skip-lib       不重编 Go 原生库，沿用 android/app/src/main/jniLibs 里已有的
#   --skip-tests     不跑 Kotlin 单元测试
#   --tests-only     只跑 Kotlin 单元测试（不编库、不出 APK）
#
# 步骤：内存检查 → build-agent-lib.sh 编各 ABI 的 c-shared 库与特权宿主可执行文件（libagentexec.so，#372）→ Gradle（testDebugUnitTest + assemble）
#       → 核对 APK 里每个 ABI 都带两个库、清单是 extractNativeLibs=true → 打印 APK 路径与 sha256。
#
# 环境（本机约定见 .cursor/rules/env.mdc 与 #355 设计文档）：
#   ANDROID_SDK_ROOT / ANDROID_HOME    SDK 位置；都没设时读 $RM_ANDROID_ENV（默认 $HOME/android-sdk/env.sh）
#   JAVA_HOME                          必须是带 javac / jlink 的 JDK 17；默认取 $ANDROID_SDK_ROOT/jdk
#   GRADLE_USER_HOME / ANDROID_USER_HOME  默认放在 SDK 目录下，不污染 $HOME
#   RELAYMESH_VERSION / RM_VERSION_CODE   versionName / versionCode（默认 dev-日期-提交 / 构建时刻的 Unix 分钟数）。
#                                      versionCode 只要求「同一把密钥签出的包单调递增」：用时间而不是提交总数，是为了让私有部署与公开 Release
#                                      两条渠道（提交历史不同、CI 里还是浅克隆）出的包能互相覆盖安装，不会因为提交数对不上被 Android 拒绝降级
#   RM_ANDROID_KEYSTORE / RM_ANDROID_KEY_ALIAS / RM_ANDROID_KEYSTORE_PASS / RM_ANDROID_KEY_PASS
#                                      release 签名材料（密钥库那一种），只从环境变量读（口令不进命令行、不打印；细节见 scripts/android/sign-apk.sh）。
#   RM_ANDROID_KEY_PK8 / RM_ANDROID_CERT_PEM（可选 RM_ANDROID_KEY_PASS）
#                                      另一种给法：PKCS#8 DER 私钥文件 + 证书文件，与密钥库那一种二选一（#425 的生产包就是这样签的）。
#                                      发布密钥由用户生成并保管，不进仓库（.gitignore 已排除 *.jks / *.keystore）；
#                                      没有正式密钥之前的过渡包用本机的调试密钥库签 release 构建（见 docs/terminal-operations.md §12.2）
#   RM_SKIP_MEM_CHECK=1                跳过内存检查（只在确认过机器状态时用）
#   RM_GRADLE_RETRIES=N                Gradle 失败后最多再试 N 次（默认 0 = 不重试，与以前一样）。只在失败摘要像「依赖源限流 / 网络抖动」时才重试
#                                      （HTTP 408 / 429 / 5xx、读写或连接超时、连接被重置、域名解析失败，以及 Gradle 不写原因的「插件解析失败」等）：
#                                      编译错误、测试失败、依赖真的不存在（404）重试也没用，一律不重试，原样以 Gradle 的退出码失败。
#                                      CI 里设 2：共享出口 IP 被 Maven Central 等依赖源限流时，隔几分钟就好
#   RM_GRADLE_RETRY_DELAY=秒           重试前等待的基数（默认 120）：第 k 次失败后等 k × 基数 秒，默认两次重试分别等 2 分钟、4 分钟
#
# 内存纪律（env.mdc）：这是重任务。开工前看可用内存与内存压力；脚本把自己的 oom_score_adj 调到 800（子进程继承），
# Gradle 用 --no-daemon、堆上限 1.5 GB（android/gradle.properties），万一 OOM 先杀它。
set -euo pipefail
echo 800 > /proc/self/oom_score_adj 2>/dev/null || true

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

ABIS="arm64-v8a,x86_64"
VARIANT="Debug"
REQUIRE_SIGNING=0
BUILD_LIB=1
RUN_TESTS=1
ASSEMBLE=1
while [ $# -gt 0 ]; do
  case "$1" in
    --abis) ABIS="${2:?--abis 需要一个值，如 arm64-v8a,x86_64}"; shift 2 ;;
    --release) VARIANT="Release"; shift ;;
    --require-signing) REQUIRE_SIGNING=1; shift ;;
    --skip-lib) BUILD_LIB=0; shift ;;
    --skip-tests) RUN_TESTS=0; shift ;;
    --tests-only) BUILD_LIB=0; ASSEMBLE=0; shift ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d'; exit 0 ;;
    *) echo "未知选项：$1（--help 查看用法）" >&2; exit 2 ;;
  esac
done

# Gradle 重试参数（见文件头）：放在最前面校验，写错了就立刻报，别等编完 Go 原生库才发现。10# 去掉前导 0，免得 08 被当成八进制
GRADLE_RETRIES="${RM_GRADLE_RETRIES:-0}"
GRADLE_RETRY_DELAY="${RM_GRADLE_RETRY_DELAY:-120}"
[[ "$GRADLE_RETRIES" =~ ^[0-9]{1,2}$ ]] || { echo "RM_GRADLE_RETRIES 必须是 0~99 的整数，实际是：$GRADLE_RETRIES" >&2; exit 2; }
[[ "$GRADLE_RETRY_DELAY" =~ ^[0-9]{1,4}$ ]] || { echo "RM_GRADLE_RETRY_DELAY 必须是 0~9999 的整数（秒），实际是：$GRADLE_RETRY_DELAY" >&2; exit 2; }
GRADLE_RETRIES=$((10#$GRADLE_RETRIES))
GRADLE_RETRY_DELAY=$((10#$GRADLE_RETRY_DELAY))

# ---------------------------------------------------------------- 环境
if [ -z "${ANDROID_SDK_ROOT:-}" ] && [ -z "${ANDROID_HOME:-}" ]; then
  ENV_FILE="${RM_ANDROID_ENV:-$HOME/android-sdk/env.sh}"
  _ld="${LD_LIBRARY_PATH-}"
  # shellcheck disable=SC1090
  [ -f "$ENV_FILE" ] && source "$ENV_FILE"
  # env.sh 为模拟器加了一串 LD_LIBRARY_PATH（Qt、libc++、PulseAudio）：构建不需要，也不让它们混进 Go / Gradle 的子进程。
  LD_LIBRARY_PATH="$_ld"
  [ -n "$LD_LIBRARY_PATH" ] || unset LD_LIBRARY_PATH
fi
SDK="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-}}"
[ -n "$SDK" ] && [ -d "$SDK/platforms" ] || { echo "找不到 Android SDK：设置 ANDROID_SDK_ROOT（或 RM_ANDROID_ENV 指向环境脚本）" >&2; exit 1; }
export ANDROID_SDK_ROOT="$SDK" ANDROID_HOME="$SDK"

# env.sh 里的 JAVA_HOME 可能只是 JRE（给 sdkmanager / 模拟器用）：Gradle + AGP 要完整的 JDK 17。
JDK=""
for cand in "$SDK/jdk" "${JAVA_HOME:-}"; do
  if [ -n "$cand" ] && [ -x "$cand/bin/javac" ] && [ -x "$cand/bin/jlink" ]; then JDK="$cand"; break; fi
done
[ -n "$JDK" ] || { echo "找不到 JDK 17（需要 javac 与 jlink）：把它放在 $SDK/jdk，或设置 JAVA_HOME" >&2; exit 1; }
export JAVA_HOME="$JDK" PATH="$JDK/bin:$PATH"
case "$("$JDK/bin/java" -version 2>&1 | head -1)" in
  *'"17.'*) ;;
  *) echo "需要 JDK 17，实际是：$("$JDK/bin/java" -version 2>&1 | head -1)" >&2; exit 1 ;;
esac

export GRADLE_USER_HOME="${GRADLE_USER_HOME:-$SDK/gradle-home}"
export ANDROID_USER_HOME="${ANDROID_USER_HOME:-$SDK/android-user}"
mkdir -p "$GRADLE_USER_HOME" "$ANDROID_USER_HOME"

# ---------------------------------------------------------------- 内存检查（env.mdc）
if [ "${RM_SKIP_MEM_CHECK:-0}" != 1 ]; then
  avail_kb="$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo)"
  psi="$(awk '/^some/ {for (i = 1; i <= NF; i++) if ($i ~ /^avg10=/) {sub("avg10=", "", $i); print $i}}' /proc/pressure/memory 2>/dev/null || echo 0)"
  echo "内存：MemAvailable=$((avail_kb / 1024)) MiB，memory pressure some avg10=${psi:-0}"
  if [ "${avail_kb:-0}" -lt 8388608 ]; then
    echo "可用内存低于 8 GB，先别开重任务（env.mdc 内存纪律）；确认过机器状态可设 RM_SKIP_MEM_CHECK=1" >&2
    exit 1
  fi
  if awk -v p="${psi:-0}" 'BEGIN { exit !(p > 10) }'; then
    echo "内存压力 some avg10=$psi 高于 10，先别开重任务；确认过机器状态可设 RM_SKIP_MEM_CHECK=1" >&2
    exit 1
  fi
fi

# ---------------------------------------------------------------- 版本
VERSION="${RELAYMESH_VERSION:-dev-$(date +%Y%m%d)-$(git rev-parse --short HEAD 2>/dev/null || echo nogit)}"
VCODE="${RM_VERSION_CODE:-$(( $(date +%s) / 60 ))}"

# ---------------------------------------------------------------- Go 原生库
if [ "$BUILD_LIB" = 1 ]; then
  # shellcheck disable=SC2046
  RELAYMESH_VERSION="$VERSION" bash scripts/android/build-agent-lib.sh $(echo "$ABIS" | tr ',' ' ')
else
  for abi in $(echo "$ABIS" | tr ',' ' '); do
    for lib in librelaymesh_agent.so libagentexec.so; do
      [ "$ASSEMBLE" = 0 ] || [ -f "android/app/src/main/jniLibs/$abi/$lib" ] \
        || { echo "--skip-lib 但没有 $abi 的 $lib：先去掉 --skip-lib" >&2; exit 1; }
    done
  done
fi

# ---------------------------------------------------------------- Gradle
TASKS=()
[ "$RUN_TESTS" = 1 ] && TASKS+=("test${VARIANT}UnitTest")
[ "$ASSEMBLE" = 1 ] && TASKS+=("assemble${VARIANT}")
[ "${#TASKS[@]}" -gt 0 ] || { echo "没有要执行的任务" >&2; exit 2; }

# 只有「依赖源限流 / 网络抖动」才值得重试：v2.3.1 的 Android 作业就是在配置阶段被 Maven Central 回了一百多个 429 而失败，隔几分钟重跑即过。
# 编译错误、测试失败、依赖真的不存在（404）重试也没用，只会拖慢失败，所以按失败摘要里的特征判断，不是一律重试。
# 只扫 Gradle 的失败摘要（"* What went wrong:" 到 "* Try:" 之间）：测试输出里碰巧带着 "Read timed out" 之类的字样，
# 不该让一个真正的测试失败被当成网络问题；Gradle 起不来的失败（wrapper 下载发行版时被限流）没有这一段，就扫整份日志——那时里面只有 wrapper 自己的几行。
# Gradle 的一个坑：plugins {} 块里的插件解析失败，不管真因是限流、断网还是插件真的不存在，摘要都只写
# "Plugin [id: …] was not found in any of the following sources … (could not resolve plugin artifact …)"，原因要加 --stacktrace 才看得到
# （用一个只回 429 的本地代理实测过）。没法区分，所以这一种也按「依赖源出了问题」处理：真是写错了插件版本的话，只是多等几分钟、退出码不变地失败。
GRADLE_TRANSIENT_RE='Received status code (408|429|5[0-9]{2}) from server|Server returned HTTP response code: (408|429|5[0-9]{2})|Too Many Requests|(Read|Connect) timed out|Connection (reset|timed out)|Remote host terminated the handshake|Premature end of Content-Length delimited message body|Unexpected end of file from server|SocketTimeoutException|UnknownHostException|Temporary failure in name resolution|Network is unreachable|could not resolve plugin artifact'
gradle_transient_hit() { # gradle_transient_hit <日志>：像是瞬时失败就打印命中的第一行（去掉缩进、截到 200 字符）并返回 0，否则返回 1
  local log="$1" scope="$GRADLE_TMP/scope.log" hit
  awk '/^\* What went wrong:/ { on = 1 } /^\* Try:/ { on = 0 } on' "$log" > "$scope"
  [ -s "$scope" ] || scope="$log"
  hit="$(grep -Eim1 "$GRADLE_TRANSIENT_RE" "$scope" | cut -c1-200 || true)"
  [ -n "$hit" ] || return 1
  printf '%s\n' "$hit" | sed -E 's/^[[:space:]>-]+//'
}

cd "$ROOT/android"
echo "== Gradle：${TASKS[*]}（ABI $ABIS，versionName $VERSION，versionCode $VCODE）"
GRADLE_TMP="$(mktemp -d "${TMPDIR:-/tmp}/rm-gradle.XXXXXX")"
trap 'rm -rf "$GRADLE_TMP"' EXIT
attempt=0
while :; do
  attempt=$((attempt + 1))
  rc=0
  # 一边显示一边留一份日志，失败时要看摘要判断值不值得重试。Gradle 的失败摘要写在 stderr，所以两路并在一起；
  # 管道的状态取 Gradle 自己的（PIPESTATUS[0]），不是 tee 的
  ./gradlew --no-daemon --console=plain "${TASKS[@]}" \
    "-PrmAbis=$ABIS" "-PrmVersion=$VERSION" "-PrmVersionCode=$VCODE" 2>&1 | tee "$GRADLE_TMP/gradle.log" || rc="${PIPESTATUS[0]}"
  [ "$rc" -ne 0 ] || break
  if [ "$attempt" -gt "$GRADLE_RETRIES" ]; then
    [ "$GRADLE_RETRIES" -eq 0 ] || echo "== Gradle 失败（退出码 $rc）：已重试 $GRADLE_RETRIES 次，仍未成功" >&2
    exit "$rc"
  fi
  if ! hit="$(gradle_transient_hit "$GRADLE_TMP/gradle.log")"; then
    echo "== Gradle 失败（退出码 $rc），失败摘要不像依赖源限流或网络问题，不重试" >&2
    exit "$rc"
  fi
  pause=$((GRADLE_RETRY_DELAY * attempt))
  echo "== Gradle 第 $attempt 次失败（退出码 $rc），像是依赖源限流或网络抖动：$hit" >&2
  echo "== ${pause} 秒后重试（第 $((attempt + 1)) / $((GRADLE_RETRIES + 1)) 次）" >&2
  [ "$pause" -eq 0 ] || sleep "$pause"
done

[ "$ASSEMBLE" = 1 ] || { echo "== 单元测试通过（未构建 APK）"; exit 0; }

# ---------------------------------------------------------------- 产物
lower="$(echo "$VARIANT" | tr 'A-Z' 'a-z')"
dir="app/build/outputs/apk/$lower"
SIGNED=0
if [ "$VARIANT" = "Release" ]; then
  # release 构建出来的是未签名的包（*-unsigned.apk）。有签名环境变量就交给 sign-apk.sh 签成 app-release.apk（口令不进命令行、
  # 不打印，只打印证书指纹）；没有就保持未签名。先删旧的 app-release.apk：这次没签成功，就不能留着上次的已签名包冒充这次的产物。
  unsigned="$(ls -1 "$dir"/*-unsigned.apk 2>/dev/null | head -1 || true)"
  [ -n "$unsigned" ] || { echo "没找到未签名的 release 包（$dir/*-unsigned.apk）" >&2; exit 1; }
  rm -f "$dir/app-release.apk"
  # 任何一组签名变量只要设了一个就交给 sign-apk.sh：它负责核对齐全、两种方式不能混用，缺什么会明说，不会悄悄发出未签名的包
  if [ -n "${RM_ANDROID_KEYSTORE:-}${RM_ANDROID_KEY_PK8:-}${RM_ANDROID_CERT_PEM:-}" ]; then
    bash "$ROOT/scripts/android/sign-apk.sh" "$unsigned" "$dir/app-release.apk"
    apk="$dir/app-release.apk"
    SIGNED=1
  elif [ "$REQUIRE_SIGNING" = 1 ]; then
    echo "指定了 --require-signing，但没有设置签名环境变量（RM_ANDROID_KEYSTORE / RM_ANDROID_KEY_ALIAS / RM_ANDROID_KEYSTORE_PASS，或 RM_ANDROID_KEY_PK8 / RM_ANDROID_CERT_PEM）" >&2
    exit 1
  else
    apk="$unsigned"
  fi
else
  [ "$REQUIRE_SIGNING" = 0 ] || { echo "--require-signing 只和 --release 一起用" >&2; exit 2; }
  apk="$(ls -1 "$dir"/*.apk 2>/dev/null | head -1 || true)"
fi
[ -n "$apk" ] || { echo "没找到 APK（$dir）" >&2; exit 1; }
echo "== APK：$ROOT/android/$apk"
ls -l "$apk"
sha256sum "$apk"
AAPT2="$(ls -1 "$SDK"/build-tools/*/aapt2 2>/dev/null | tail -1 || true)"
if [ -n "$AAPT2" ]; then
  "$AAPT2" dump badging "$apk" | grep -E "^(package:|sdkVersion:|minSdkVersion:|targetSdkVersion:|native-code:|application-debuggable)" || true
fi

# 核对 APK 内容（#372）：每个 ABI 都带两个库——特权宿主的可执行文件必须随包——并且合并后的清单要求安装时解压原生库，
# 否则特权通道在设备上找不到可复制的真实文件（只会在真机 / 模拟器上才暴露，所以在构建时就拦住）。
if command -v unzip >/dev/null 2>&1; then
  for abi in $(echo "$ABIS" | tr ',' ' '); do
    for lib in librelaymesh_agent.so libagentexec.so; do
      unzip -l "$apk" "lib/$abi/$lib" >/dev/null 2>&1 || { echo "APK 里缺少 lib/$abi/$lib" >&2; exit 1; }
    done
  done
  echo "== APK 内容核对：每个 ABI（$ABIS）都带 librelaymesh_agent.so 与 libagentexec.so"
fi
if [ -n "$AAPT2" ]; then
  "$AAPT2" dump xmltree --file AndroidManifest.xml "$apk" | grep -Eq 'extractNativeLibs.*=true' \
    || { echo "合并后的清单没有 extractNativeLibs=true：检查 app/build.gradle.kts 的 packaging.jniLibs.useLegacyPackaging" >&2; exit 1; }
  echo "== 清单核对：extractNativeLibs=true"
fi
if [ "$VARIANT" = "Release" ] && [ "$SIGNED" = 0 ]; then
  echo "注意：release 包未签名，不能直接安装；设置签名环境变量（RM_ANDROID_KEYSTORE 等，或 RM_ANDROID_KEY_PK8 + RM_ANDROID_CERT_PEM，见 scripts/android/sign-apk.sh）后重跑，或对它单独跑 sign-apk.sh。"
fi
