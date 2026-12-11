package io.relaymesh.agent

import android.content.Context

/**
 * 特权宿主（root）的设置（#372 阶段 2）。连接配置（服务端、指纹、明文、不记录、SSH 网关、会话上限）沿用设置页里的那份，
 * 这里只放特权宿主自己的两项；存在单独的 SharedPreferences 里，与 Native 宿主的设置互不影响。
 *
 * 特权宿主是另一个身份、另一个机器码：在 Hub 上要单独启用，授予的权限也单独计算。
 */
data class PrivSettings(
    /** 用户启用了特权宿主：开机自启、被系统杀掉后的重启都据此拉起；点「停用」置 false。 */
    val enabled: Boolean = false,
    /**
     * 允许 AI 模型在特权宿主上执行命令。默认关闭：模型在特权宿主上执行命令等于让模型拥有 root，
     * 所以默认带 --deny-model-exec 的等价配置（deny_model_exec），且只能在本机这里改，Hub 没有任何接口能改。
     */
    val allowModelExec: Boolean = false,
)

object PrivConfig {
    /** 特权宿主在 Hub 上的显示名：同一台手机上有两个身份，管理员靠后缀区分。 */
    fun hostName(deviceName: String): String = "$deviceName (root)"

    /**
     * start 命令行。配置不合法抛 [IllegalStateException]（监督者原样展示为「配置不完整」）。
     * 模型执行：特权宿主默认禁止，只有 [PrivSettings.allowModelExec] 打开、并且 [base] 也没有禁止时才允许；
     * 其余沿用 [base]；数据目录、主目录、临时目录都在特权宿主自己的目录下。
     */
    fun startLine(base: AgentSettings, priv: PrivSettings, paths: PrivPaths, deviceName: String, deviceInfo: String, provider: String): String {
        val problems = base.validate()
        if (problems.isNotEmpty()) throw IllegalStateException("配置不完整：${problems.first()}")
        val env = RuntimeEnv(
            dataDir = paths.dataDir,
            homeDir = paths.homeDir,
            tmpDir = paths.tmpDir,
            logFile = "", // 日志经协议的 log 事件回到 App，不写文件
            deviceLogFile = "", // 特权宿主读不到 App 私有目录，也不提供「Hub 读取设备日志」（开关在 App 的数据目录里，管的是 App 内的 Agent）
            deviceName = deviceName,
            deviceInfo = deviceInfo,
        )
        // 禁止是两边取「或」：上面的「禁止模型执行」打开时特权宿主也禁止（更保守的一方说了算）；特权宿主自己的默认也是禁止。
        val deny = base.denyModelExec || !priv.allowModelExec
        return ExecProtocol.startLine(base.copy(denyModelExec = deny).toNativeJson(env, provider))
    }
}

/** 特权宿主设置的持久化（App 私有，不进备份，见 data_extraction_rules）。 */
object PrivPrefs {
    private const val FILE = "priv_settings"

    private fun prefs(ctx: Context) = ctx.getSharedPreferences(FILE, Context.MODE_PRIVATE)

    fun load(ctx: Context): PrivSettings {
        val p = prefs(ctx)
        return PrivSettings(enabled = p.getBoolean("enabled", false), allowModelExec = p.getBoolean("allow_model_exec", false))
    }

    fun save(ctx: Context, s: PrivSettings) {
        prefs(ctx).edit().putBoolean("enabled", s.enabled).putBoolean("allow_model_exec", s.allowModelExec).apply()
    }

    /**
     * 只改「启用」这一项。同步写盘：紧接着进程可能被杀。
     * 启用 / 停用都是用户的明确操作，所以顺带清掉「要用户处理」标记（[needsUser]）：用户已经处理过了，保活可以重新信任它。
     */
    fun setEnabled(ctx: Context, enabled: Boolean) {
        prefs(ctx).edit().putBoolean("enabled", enabled).putBoolean(NEEDS_USER, false).commit()
    }

    /**
     * 上一次失败是「要用户先处理」的（设备上没有 su、root 管理器拒绝授权、配置不对，见 [PrivRetry.USER]）：保活（[KeepAlive]）不在后台重试它，
     * 免得一次次弹出 root 管理器的授权框。用户重新点「启用」、重启手机后、或特权宿主又跑起来时清掉。
     */
    fun needsUser(ctx: Context): Boolean = prefs(ctx).getBoolean(NEEDS_USER, false)

    fun setNeedsUser(ctx: Context, needs: Boolean) {
        if (needsUser(ctx) == needs) return
        prefs(ctx).edit().putBoolean(NEEDS_USER, needs).apply()
    }

    private const val NEEDS_USER = "needs_user"

    /** 上一次没能启动 / 自己停下的原因（设置页在通知被关闭时仍能让用户看到）。 */
    fun lastError(ctx: Context): String = prefs(ctx).getString("last_error", "") ?: ""

    fun setLastError(ctx: Context, text: String) {
        prefs(ctx).edit().putString("last_error", text).commit()
    }
}

/** 特权宿主状态在界面与通知里的中文说法（纯函数，便于单测）。 */
object PrivText {
    /** 一个词的状态名，用在设置页的大字里。 */
    fun title(s: PrivSnapshot): String = when (s.phase) {
        PrivPhase.OFF -> "未运行"
        PrivPhase.PROBING -> "正在探测 su"
        PrivPhase.LANDING -> "正在准备特权宿主"
        PrivPhase.STARTING -> "正在启动"
        PrivPhase.RUNNING -> when (s.status?.state) {
            AgentStatus.ONLINE -> "在线（root）"
            AgentStatus.PENDING -> "已连上，等待启用"
            AgentStatus.RETRYING -> "连接失败，正在重试"
            AgentStatus.CONNECTING -> "正在连接服务端"
            AgentStatus.STOPPING -> "正在停止"
            else -> "已启动"
        }
        PrivPhase.RETRY_WAIT -> "意外中断，稍后重试"
        PrivPhase.STOPPING -> "正在停止"
        PrivPhase.UNAVAILABLE -> "不可用"
        PrivPhase.FAILED -> "失败"
    }

    /** 状态下面的补充说明；没有可说的返回空串。 */
    fun detail(s: PrivSnapshot, wallNowMs: Long): String =
        if (s.phase == PrivPhase.RUNNING) s.status?.let { StatusText.detail(it, wallNowMs) }.orEmpty() else s.detail

    /** 前台服务通知的一句话；不含会每秒变化的内容。 */
    fun notification(s: PrivSnapshot): String = when (s.phase) {
        PrivPhase.RUNNING -> s.status?.let { "特权宿主：" + StatusText.notification(it) } ?: "特权宿主：已启动"
        PrivPhase.UNAVAILABLE, PrivPhase.FAILED -> "特权宿主${title(s)}：${s.detail.take(80)}"
        else -> "特权宿主：" + title(s)
    }
}
