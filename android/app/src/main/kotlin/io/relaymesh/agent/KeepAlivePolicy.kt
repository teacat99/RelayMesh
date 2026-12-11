package io.relaymesh.agent

/**
 * 后台保活的决策（#428）：纯函数，不碰 Android 与时钟，便于单测。
 *
 * 背景：App 被系统（或厂商 ROM 的「后台管理」）结束进程后，常驻的前台服务不一定会被拉回来——粘性重启（START_STICKY）在不少 ROM 上不可靠，
 * 滑掉最近任务、更新安装、系统清理内存都可能让连接停在「未运行」，直到用户再打开 App 手动点一遍。
 * 目标是「启用一次就一直用」：用户启用过（[Native.wanted] / [Priv.enabled]）而宿主不在运行时，由巡检把它拉回来。
 *
 * 巡检从几个互相独立的入口触发（任何一个活着就够）：定时任务（JobScheduler，开机后仍在）、闹钟链（AlarmManager，每次巡检后重新安排）、
 * 进程被拉起（开机 / 更新安装 / 用户打开 App）。每次巡检调用 [plan] 决定要不要拉起、多久之后再看。
 *
 * 退避：被系统拒绝（后台不允许启动前台服务）或拉起后仍然起不来时，连续失败越多隔得越久（1 / 5 / 15 / 30 / 60 分钟），
 * 避免在一个起不来的环境里每分钟都折腾一次；宿主恢复正常（巡检时发现不需要拉起）就清零。用户亲自打开 App（[Input.interactive]）不受退避限制。
 */
object KeepAlivePolicy {
    /** 连续失败后两次拉起之间的最短间隔；用到最后一项后不再增长。 */
    val LADDER_MS = longArrayOf(60_000L, 5 * 60_000L, 15 * 60_000L, 30 * 60_000L, 60 * 60_000L)

    /** 一切正常时的巡检间隔（也是定时任务的周期，JobScheduler 的周期下限就是 15 分钟）。 */
    const val STEADY_MS = 15 * 60_000L

    /** 任何情形下两次「拉起」之间的最短间隔：防止闹钟与定时任务同时到点时重复折腾。 */
    const val MIN_GAP_MS = 30_000L

    /** 拉起之后多久再看一眼它有没有起来。 */
    const val VERIFY_MS = 60_000L

    /** 第 [failures] 次连续失败之后，下一次拉起至少要隔多久。0 次失败 = 不用等。 */
    fun backoffMs(failures: Int): Long = if (failures <= 0) 0L else LADDER_MS[minOf(failures, LADDER_MS.size) - 1]

    /** Native 宿主（App 进程内的 Go 库）的输入。 */
    data class Native(
        /** 用户希望它在运行（点过「启用连接」且没有停止过）。 */
        val wanted: Boolean,
        /** 配置现在仍然有效（地址、指纹等）；无效时拉起也只会失败。 */
        val configValid: Boolean,
        /** 原生库能加载（CPU 架构不对时没有意义）。 */
        val libAvailable: Boolean,
        /** 库当前在运行（含正在重连——那是库自己的事）。 */
        val running: Boolean,
    )

    /** 特权宿主（root）的输入。 */
    data class Priv(
        /** 用户启用了特权宿主。 */
        val enabled: Boolean,
        /** 上一次失败是「要用户处理」的（没装 su、被拒绝、配置不对）：不自动重试，免得反复弹出 root 管理器的授权框。用户重新启用时清掉。 */
        val needsUser: Boolean,
        /** 监督者在忙（探测 / 落地 / 运行 / 等重试 / 停止中）：它自己会处理。 */
        val active: Boolean,
    )

    /** 持久化的退避状态。 */
    data class State(
        /** 连续「需要拉起」的巡检次数（拉起之后仍没起来就一直累加；恢复正常清零）。 */
        val failures: Int = 0,
        /** 上一次拉起的时间（毫秒，与 [Input.nowMs] 同一条时间轴）；0 = 从未。 */
        val lastAttemptMs: Long = 0L,
        /**
         * 上一次拉起被系统拒绝（后台不允许启动前台服务）。那一次其实什么都没有启动，所以用户一打开 App（点了「点一下恢复」的通知也是）
         * 就应当立刻再试，不必再等 [MIN_GAP_MS]；后台巡检仍按阶梯退避。
         */
        val lastBlocked: Boolean = false,
    )

    data class Input(
        val nowMs: Long,
        val native: Native,
        val priv: Priv,
        val state: State = State(),
        /** 用户正看着 App（前台可见）：不受退避限制，但仍受 [MIN_GAP_MS] 限制（上一次是被系统拒绝的除外，见 [State.lastBlocked]）。 */
        val interactive: Boolean = false,
    )

    data class Plan(
        val startNative: Boolean,
        val startPriv: Boolean,
        /** 多久之后再巡检一次（毫秒，≥ [MIN_GAP_MS]）。 */
        val nextCheckMs: Long,
        /** 新的退避状态：由调用方持久化。 */
        val state: State,
        /** 一句话说明这次为什么这样决定（写进设备日志，排查「为什么没拉起」靠它）。 */
        val why: String,
    ) {
        val acts: Boolean get() = startNative || startPriv
    }

    fun plan(i: Input): Plan {
        val needNative = i.native.wanted && i.native.configValid && i.native.libAvailable && !i.native.running
        val needPriv = i.priv.enabled && !i.priv.needsUser && !i.priv.active
        if (!needNative && !needPriv) {
            // 都正常（或本来就不需要）：退避清零，按常规节奏再看
            return Plan(false, false, STEADY_MS, State(), healthyWhy(i))
        }

        val since = i.nowMs - i.state.lastAttemptMs
        val wait = when {
            i.interactive && i.state.lastBlocked -> 0L
            i.interactive -> MIN_GAP_MS
            else -> maxOf(MIN_GAP_MS, backoffMs(i.state.failures))
        }
        if (i.state.lastAttemptMs > 0 && since in 0 until wait) {
            // 还没到下一次拉起的时间：原样保留状态，等到点再看
            val remain = (wait - since).coerceAtLeast(MIN_GAP_MS)
            return Plan(false, false, remain, i.state, "需要拉起但退避中（连续 ${i.state.failures} 次，还需等 ${remain / 1000} 秒）")
        }

        val failures = i.state.failures + 1
        val next = State(failures = failures, lastAttemptMs = i.nowMs)
        // 拉起之后 1 分钟看一眼；还没起来就按阶梯拉长
        val check = maxOf(VERIFY_MS, backoffMs(failures))
        val what = listOfNotNull(if (needNative) "Native" else null, if (needPriv) "特权" else null).joinToString("+")
        return Plan(needNative, needPriv, check, next, "拉起 $what（连续第 $failures 次）")
    }

    private fun healthyWhy(i: Input): String {
        val parts = ArrayList<String>()
        if (!i.native.wanted) parts += "Native 未启用"
        else if (!i.native.configValid) parts += "Native 配置无效"
        else if (!i.native.libAvailable) parts += "原生库不可用"
        else parts += "Native 运行中"
        if (!i.priv.enabled) parts += "特权未启用"
        else if (i.priv.needsUser) parts += "特权需要用户处理"
        else parts += "特权在忙或运行中"
        return parts.joinToString("；")
    }
}
