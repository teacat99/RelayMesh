package io.relaymesh.agent

import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * 设置页「诊断」一节的文字（#428 / #427）：纯函数，不碰 Android 与时钟，可单测。
 *
 * 把「后台掉了」这类问题要看的东西排在一起：电池优化与通知（决定系统让不让在后台恢复）、两个宿主的现状、保活巡检的结论、
 * 系统有没有拦过后台拉起、进程上次是被谁结束的。「复制诊断信息」把它连同设备日志一起交给开发者。
 *
 * 不写密钥、令牌、口令，也不写连接地址与证书指纹：诊断信息会被贴到聊天里，只放状态与原因。
 */
object DiagText {
    /** 保活的累计情况（[KeepAlive.summary] 从 SharedPreferences 读出来的快照）。 */
    data class KeepAliveInfo(
        /** 巡检总次数。 */
        val ticks: Long = 0L,
        val lastTickMs: Long = 0L,
        /** 上一次巡检的来源：定时任务 / 闹钟 / 界面 / 更新安装。 */
        val lastSource: String = "",
        /** 上一次巡检的结论（[KeepAlivePolicy.Plan.why]）。 */
        val lastWhy: String = "",
        /** 连续「需要拉起」的次数（0 = 上次巡检时一切正常）。 */
        val failures: Int = 0,
        /** 下一次巡检的计划时刻（毫秒时间戳）；0 = 没排。 */
        val nextCheckMs: Long = 0L,
        /** 系统拦住后台拉起的累计次数与最近一次。 */
        val blockedCount: Int = 0,
        val blockedAtMs: Long = 0L,
        val blockedWhy: String = "",
    )

    data class Input(
        val nowMs: Long,
        val appVersion: String,
        val libVersion: String,
        /** 如「Android 14（API 34）vivo V2xxx」。 */
        val device: String,
        /** 不受电池优化限制（在白名单里）：Android 12+ 允许后台启动前台服务的关键例外之一。 */
        val batteryUnrestricted: Boolean,
        val notificationsEnabled: Boolean,
        /** 用户启用过普通连接（[AgentSettings.wanted]）。 */
        val nativeWanted: Boolean,
        /** 普通连接此刻的状态文字（[StatusText.title]）。 */
        val nativeState: String,
        val privEnabled: Boolean,
        /** 特权主机此刻的阶段文字（[PrivText.title]）。 */
        val privPhase: String,
        /** 特权主机上一次失败要用户处理（[PrivPrefs.needsUser]）。 */
        val privNeedsUser: Boolean,
        val keepAlive: KeepAliveInfo,
    )

    /** 「3 分钟前」。0 或负数表示从未；时钟被往回调整时当作「刚刚」。 */
    fun ago(nowMs: Long, thenMs: Long): String {
        if (thenMs <= 0L) return "从未"
        val s = (nowMs - thenMs) / 1000
        return when {
            s < 10 -> "刚刚"
            s < 60 -> "$s 秒前"
            s < 3600 -> "${s / 60} 分钟前"
            s < 86400 -> "${s / 3600} 小时前"
            else -> "${s / 86400} 天前"
        }
    }

    /** 「约 12 分钟后」。已经过了点说明系统把闹钟 / 定时任务往后推了（休眠、省电策略都会这样）。 */
    fun until(nowMs: Long, atMs: Long): String {
        if (atMs <= 0L) return "没有排定"
        val s = (atMs - nowMs) / 1000
        return when {
            s <= 0 -> "已到点还没触发（系统可能把它推迟了）"
            s < 60 -> "约 $s 秒后"
            s < 3600 -> "约 ${s / 60} 分钟后"
            else -> "约 ${s / 3600} 小时后"
        }
    }

    /** 诊断区的摘要（多行）。 */
    fun summary(i: Input): String {
        val k = i.keepAlive
        val sb = StringBuilder()
        sb.append("应用 ${i.appVersion} · 原生库 ${i.libVersion}\n")
        sb.append("设备 ${i.device}\n")
        sb.append(
            if (i.batteryUnrestricted) "电池优化：不受限制（后台可以自动恢复连接）\n"
            else "电池优化：受限制——系统可能在后台停掉连接，也不允许在后台自动恢复，请点上面的「加入电池优化白名单」\n",
        )
        sb.append(if (i.notificationsEnabled) "通知：已允许\n" else "通知：已关闭（常驻通知与「点一下恢复」提示都不会显示）\n")
        sb.append("普通连接：${if (i.nativeWanted) "已启用" else "未启用"} · ${i.nativeState}\n")
        sb.append("特权主机：${if (i.privEnabled) "已启用" else "未启用"} · ${i.privPhase}")
        if (i.privEnabled && i.privNeedsUser) sb.append(" · 上次失败需要你处理，后台不再自动重试（重新点「启用」或重启手机后才再试）")
        sb.append('\n')

        if (k.ticks == 0L) {
            sb.append("后台巡检：这个进程还没有巡检过（下一次 ${until(i.nowMs, k.nextCheckMs)}）")
        } else {
            sb.append("后台巡检：共 ${k.ticks} 次；上次 ${ago(i.nowMs, k.lastTickMs)}（${k.lastSource.ifEmpty { "未知来源" }}）：${k.lastWhy.ifEmpty { "无结论" }}")
            if (k.failures > 0) sb.append("；连续 ${k.failures} 次需要拉起")
            sb.append("；下一次 ${until(i.nowMs, k.nextCheckMs)}")
        }
        if (k.blockedCount > 0) {
            sb.append("\n系统拦住过后台拉起 ${k.blockedCount} 次；最近一次 ${ago(i.nowMs, k.blockedAtMs)}：${k.blockedWhy.ifEmpty { "原因未记录" }}")
        }
        return sb.toString()
    }

    /** 进程退出记录一节：不支持（Android 11 以下）与「还没有」要分开说。 */
    fun exitSection(supported: Boolean, lines: List<String>): String = when {
        !supported -> "（这台设备的 Android 版本低于 11，系统不记录进程是被谁结束的）"
        lines.isEmpty() -> "（系统里还没有这个 App 的进程退出记录）"
        else -> lines.joinToString("\n")
    }

    /** 「复制诊断信息」的全文：摘要 + 进程退出记录 + 设备日志。 */
    fun full(i: Input, exitSupported: Boolean, exitLines: List<String>, logTail: String): String {
        val stamp = SimpleDateFormat("yyyy-MM-dd HH:mm:ss", Locale.US).format(Date(i.nowMs))
        return buildString {
            append("=== RelayMesh Android 诊断信息（$stamp）===\n")
            append(summary(i))
            append("\n\n=== 进程退出记录（新 → 旧）===\n")
            append(exitSection(exitSupported, exitLines))
            append("\n\n=== 设备日志（旧 → 新）===\n")
            append(logTail.ifBlank { "（空）" })
            append('\n')
        }
    }
}
