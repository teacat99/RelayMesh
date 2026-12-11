<script setup lang="ts">
import { computed, ref } from 'vue'
import { Check, Copy, Download, Hourglass, KeyRound, Smartphone, TriangleAlert } from 'lucide-vue-next'
import { toast } from 'vue-sonner'
import type { InstallSourceView } from '../../api/terminal'
import { APK_ARCH_HINT, APK_INSTALL_HINT, APK_TROUBLE_HINT, chooseApkSource, formatApkSize } from '../../lib/terminal/androidApk'
import { buildAndroidConnect } from '../../lib/terminal/androidConnect'
import { copyText } from '../../lib/terminal/clipboard'
import type { CertMode } from '../../lib/terminal/installCommand'

// 接入 Android 手机 / 平板（#355 一期，#414 / #415 并入「接入主机」的目标系统选项）。
// 手机上没有 shell，也不会去执行一条安装命令：装好 App、填「服务端地址」（自签名证书时再填证书指纹）即可。
// 这里给三样东西：① 安装包（APK）从哪里下载——证书受信任且服务端自带就走服务端，否则走 GitHub（规则见 lib/terminal/androidApk.ts）；
// ② 一行可以粘贴到 App 里的接入信息（--server / --pin / --insecure，App 只解析这三项）；③ 接入的步骤。
// 地址 / 端口 / 证书方式沿用上面「接入主机」里填的那一组（手机与别的主机访问的是同一个服务端），这里不再重复一套输入。
const props = defineProps<{
  cert: CertMode
  host: string
  /** 端口的原始输入；空串表示协议的默认端口。 */
  port: string
  /** 内置 HTTPS 的证书指纹（sha256:<64 位十六进制>）；服务端没有启用内置 HTTPS 时为空串。 */
  pin: string
  /** 实时的发现窗口状态（票据随窗口失效）。 */
  windowActive: boolean
  /** 发现窗口的剩余时间文案（窗口常开时为空）。 */
  remaining: string
  alwaysOpen: boolean
  install: InstallSourceView | null
}>()

const connect = computed(() => buildAndroidConnect({ cert: props.cert, host: props.host, port: props.port, pin: props.pin }))
const apk = computed(() =>
  chooseApkSource({ cert: props.cert, serverUrl: connect.value.serverUrl, install: props.install, windowActive: props.windowActive }),
)

// 复制：同一时间只有一个按钮显示「已复制」。
const copiedKey = ref('')
async function copy(key: string, text: string, what: string) {
  if (!text) return
  if (await copyText(text)) {
    copiedKey.value = key
    setTimeout(() => {
      if (copiedKey.value === key) copiedKey.value = ''
    }, 1600)
  } else {
    toast.error(`复制失败，请手动选中${what}复制`)
  }
}

const iconBtn =
  'shrink-0 p-1.5 rounded-sm text-muted-foreground hover:text-foreground hover:bg-background cursor-pointer transition-colors'
</script>

<template>
  <div class="rounded-sm border border-border/80 px-3 py-3 space-y-3" data-testid="android-panel">
    <div class="flex items-center gap-2 text-xs font-medium text-foreground">
      <Smartphone class="w-3.5 h-3.5 text-muted-foreground" />
      <span>接入 Android 手机 / 平板</span>
      <span class="ml-auto text-[10px] font-normal text-muted-foreground">App · 侧载安装</span>
    </div>

    <!-- ① 安装包 -->
    <section class="space-y-2" data-testid="android-apk">
      <p class="text-[11px] font-medium text-foreground">① 在手机上安装 RelayMesh Agent App（一期以侧载 APK 提供，暂不上架应用商店）</p>

      <!-- 服务端来源：证书受信任且服务端自带 APK -->
      <template v-if="apk.kind === 'hub'">
        <div
          v-if="apk.waiting"
          class="rounded-sm border border-dashed border-border/80 px-3 py-2.5 text-[11px] leading-relaxed text-muted-foreground flex gap-2"
          role="status"
          :data-testid="`android-apk-waiting-${apk.waiting}`"
        >
          <Hourglass class="w-3.5 h-3.5 mt-0.5 shrink-0" />
          <span>{{ apk.note }}</span>
        </div>
        <ul v-else class="space-y-2" data-testid="android-apk-hub">
          <li v-for="d in apk.downloads" :key="d.name" class="rounded-sm border border-border/70 px-2.5 py-2 space-y-1.5" :data-testid="`android-apk-${d.name}`">
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <a
                :href="d.url"
                download
                rel="noopener noreferrer"
                class="inline-flex items-center gap-1.5 h-7 px-2.5 rounded-sm border text-[11px] font-medium transition-colors"
                :class="d.recommended ? 'bg-primary text-primary-foreground border-primary hover:opacity-90' : 'border-border/80 text-foreground hover:bg-muted'"
                data-testid="android-apk-link"
              >
                <Download class="w-3.5 h-3.5" />
                下载{{ d.label }}
              </a>
              <span v-if="d.recommended" class="text-[10px] text-primary">推荐</span>
              <span v-if="d.size" class="text-[11px] text-muted-foreground" data-testid="android-apk-size">{{ formatApkSize(d.size) }}</span>
              <button
                type="button"
                :class="[iconBtn, 'ml-auto']"
                :aria-label="copiedKey === d.name ? '已复制' : `复制${d.label}的下载地址`"
                data-testid="android-apk-copy-url"
                @click="copy(d.name, d.url, '下载地址')"
              >
                <Check v-if="copiedKey === d.name" class="w-3.5 h-3.5 text-emerald-500" />
                <Copy v-else class="w-3.5 h-3.5" />
              </button>
            </div>
            <p class="text-[11px] leading-relaxed text-muted-foreground">{{ d.hint }}。</p>
            <p v-if="d.sha256" class="flex items-start gap-1 text-[11px] leading-relaxed text-muted-foreground">
              <span class="shrink-0">SHA-256</span>
              <code class="font-mono break-all select-all" data-testid="android-apk-sha256">{{ d.sha256 }}</code>
              <button
                type="button"
                :class="[iconBtn, '!p-1']"
                :aria-label="copiedKey === `${d.name}:sha` ? '已复制' : '复制 SHA-256'"
                @click="copy(`${d.name}:sha`, d.sha256, '校验和')"
              >
                <Check v-if="copiedKey === `${d.name}:sha`" class="w-3 h-3 text-emerald-500" />
                <Copy v-else class="w-3 h-3" />
              </button>
            </p>
          </li>
        </ul>
        <p v-if="!apk.waiting" class="text-[11px] leading-relaxed text-muted-foreground flex gap-1.5" data-testid="android-apk-hub-note">
          <KeyRound class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span>
            {{ apk.note }}<template v-if="alwaysOpen">（窗口常开，票据在服务端重启前不变）</template
            ><template v-else-if="remaining">（窗口剩余 {{ remaining }}）</template>
          </span>
        </p>
      </template>

      <!-- GitHub 来源 -->
      <template v-else>
        <ul class="space-y-2" data-testid="android-apk-github">
          <li v-for="d in apk.downloads" :key="d.name" class="rounded-sm border border-border/70 px-2.5 py-2 space-y-1.5" :data-testid="`android-apk-${d.name}`">
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <a
                :href="d.url"
                target="_blank"
                rel="noopener noreferrer"
                class="inline-flex items-center gap-1.5 h-7 px-2.5 rounded-sm border text-[11px] font-medium transition-colors"
                :class="d.recommended ? 'bg-primary text-primary-foreground border-primary hover:opacity-90' : 'border-border/80 text-foreground hover:bg-muted'"
                data-testid="android-apk-link"
              >
                <Download class="w-3.5 h-3.5" />
                从 GitHub 下载{{ d.label }}
              </a>
              <span v-if="d.recommended" class="text-[10px] text-primary">推荐</span>
              <button
                type="button"
                :class="[iconBtn, 'ml-auto']"
                :aria-label="copiedKey === d.name ? '已复制' : `复制${d.label}的下载地址`"
                data-testid="android-apk-copy-url"
                @click="copy(d.name, d.url, '下载地址')"
              >
                <Check v-if="copiedKey === d.name" class="w-3.5 h-3.5 text-emerald-500" />
                <Copy v-else class="w-3.5 h-3.5" />
              </button>
            </div>
            <p class="text-[11px] leading-relaxed text-muted-foreground">{{ d.hint }}。</p>
          </li>
        </ul>
        <p class="text-[11px] leading-relaxed text-muted-foreground flex gap-1.5" data-testid="android-apk-github-note">
          <TriangleAlert class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span>
            {{ apk.note }}若 Release 里没有 APK 文件，说明这个版本还没有发布 Android 安装包。
          </span>
        </p>
      </template>

      <p class="text-[11px] leading-relaxed text-muted-foreground" data-testid="android-apk-hints">
        {{ APK_ARCH_HINT }}{{ APK_INSTALL_HINT }}{{ APK_TROUBLE_HINT }}
      </p>
    </section>

    <!-- ② 发现窗口 -->
    <p class="text-[11px] leading-relaxed text-muted-foreground">
      <span class="font-medium text-foreground">② 开启上面的发现窗口：</span>手机上的 Agent 只会在窗口开启期间作为新主机出现；连接时不需要安装命令，也不需要安装票据（票据只保护从服务端下载安装脚本、程序与安装包）。
      <span v-if="!windowActive" class="text-amber-600 dark:text-amber-400" data-testid="android-connect-window-closed">（现在窗口还没有开启）</span>
    </p>

    <!-- ③ 接入信息 -->
    <section class="space-y-1.5">
      <p class="text-[11px] leading-relaxed text-muted-foreground">
        <span class="font-medium text-foreground">③ 接入信息：</span>在 App 里点「粘贴接入信息」并粘贴下面这一行（也可以手填服务端地址与证书指纹），再点「启用连接」。
      </p>
      <div v-if="connect.ok" class="relative">
        <pre
          class="rounded-sm border border-border/80 bg-muted/60 px-3 py-2.5 pr-10 text-[11px] leading-relaxed font-mono text-foreground whitespace-pre-wrap break-all select-all max-h-32 overflow-auto"
          data-testid="android-connect-text"
        >{{ connect.text }}</pre>
        <button
          type="button"
          class="absolute top-1.5 right-1.5 p-1.5 rounded-sm text-muted-foreground hover:text-foreground hover:bg-background cursor-pointer transition-colors"
          :aria-label="copiedKey === 'connect' ? '已复制' : '复制接入信息'"
          data-testid="android-connect-copy"
          @click="copy('connect', connect.text, '接入信息')"
        >
          <Check v-if="copiedKey === 'connect'" class="w-3.5 h-3.5 text-emerald-500" />
          <Copy v-else class="w-3.5 h-3.5" />
        </button>
      </div>
      <ul v-if="connect.errors.length" class="space-y-1" role="alert">
        <li v-for="e in connect.errors" :key="e" class="text-[11px] leading-relaxed text-destructive flex gap-1.5">
          <TriangleAlert class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span>{{ e }}</span>
        </li>
      </ul>
      <ul v-if="connect.ok && connect.warnings.length" class="space-y-1">
        <li v-for="w in connect.warnings" :key="w" class="text-[11px] leading-relaxed text-amber-600 dark:text-amber-400 flex gap-1.5">
          <TriangleAlert class="w-3.5 h-3.5 shrink-0 mt-px" />
          <span>{{ w }}</span>
        </li>
      </ul>
    </section>

    <!-- ④ 启用 -->
    <p class="text-[11px] leading-relaxed text-muted-foreground">
      <span class="font-medium text-foreground">④ 启用：</span>回到上面的「待启用的主机」，核对手机上显示的机器码与列表里的完全一致，再点「启用」。手机会带「Android」标签。
    </p>

    <p class="text-[11px] leading-relaxed text-muted-foreground">
      Android 上的 Agent 是 App 的一部分，没有升级窗口，也不会被提示「可升级」：升级就是在手机上安装新版 App。
      手机掉线多半是系统停了 App 的后台连接，请把它加入电池优化白名单，并保持常驻通知可见。
    </p>
  </div>
</template>
