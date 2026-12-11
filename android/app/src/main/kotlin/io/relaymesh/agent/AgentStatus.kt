package io.relaymesh.agent

/**
 * 库给出的 Agent 状态快照（Go 的 mobile.Status 的 JSON）。
 *
 * 状态名：connecting / pending / online / retrying 与 Go 的 agent.State 同名同义；stopped / starting / stopping 是库门面自己的。
 * 与 Go 共用样例做契约测试：internal/agent/mobile/testdata/status_*.json。
 */
data class AgentStatus(
    val state: String,
    /** 补充说明：retrying 时是失败原因；stopped 时是上一次运行为什么结束。 */
    val detail: String = "",
    /** retrying 时服务端的关闭码（没有则 0）。 */
    val code: Int = 0,
    /** retrying 时下次重试前的等待毫秒数（从 [since] 起算）。 */
    val retryMs: Long = 0,
    /** 本机机器码（身份已生成时才有）：管理员在 Web 上核对它再启用。 */
    val machine: String = "",
    /** 进入当前状态的时刻（Unix 毫秒）。 */
    val since: Long = 0,
    /** 最近一次运行结束的原因（从未运行过为空）。 */
    val exit: String = "",
) {
    /** Agent 是否在运行（含启动中 / 停止中：这两个状态下配置不能改，也不能再点启动）。 */
    val running: Boolean get() = state != STOPPED

    companion object {
        const val STOPPED = "stopped"
        const val STARTING = "starting"
        const val STOPPING = "stopping"
        const val CONNECTING = "connecting"
        const val PENDING = "pending"
        const val ONLINE = "online"
        const val RETRYING = "retrying"

        /** 解析库返回的状态 JSON；永远不抛异常：读不懂时给出「已停止」并在说明里写明原因。 */
        fun parse(json: String): AgentStatus {
            return try {
                fromMap(JsonLite.parseObject(json))
            } catch (e: IllegalArgumentException) {
                AgentStatus(state = STOPPED, detail = "无法读取 Agent 状态：${e.message}")
            }
        }

        /** 从已解析的 JSON 对象取出状态（exec 协议的 status / bye 事件里嵌着同一个对象）；缺少 state 抛 [IllegalArgumentException]。 */
        fun fromMap(m: Map<String, Any?>): AgentStatus {
            val state = m["state"] as? String ?: throw IllegalArgumentException("缺少 state")
            return AgentStatus(
                state = state,
                detail = m["detail"] as? String ?: "",
                code = (m["code"] as? Long)?.toInt() ?: 0,
                retryMs = m["retry_ms"] as? Long ?: 0L,
                machine = m["machine"] as? String ?: "",
                since = m["since"] as? Long ?: 0L,
                exit = m["exit"] as? String ?: "",
            )
        }
    }
}

/** 状态在界面与通知里的中文说法（纯函数，便于单测）。 */
object StatusText {
    /** 一个词的状态名，用在设置页的大字与通知标题里。 */
    fun title(st: AgentStatus): String = when (st.state) {
        AgentStatus.STOPPED -> "未运行"
        AgentStatus.STARTING -> "正在启动"
        AgentStatus.CONNECTING -> "正在连接服务端"
        AgentStatus.PENDING -> "已连上，等待启用"
        AgentStatus.ONLINE -> "在线"
        AgentStatus.RETRYING -> "连接失败，正在重试"
        AgentStatus.STOPPING -> "正在停止"
        else -> st.state
    }

    /** 设置页状态下面的补充说明；没有可说的返回空串。nowMs 用来算「已持续」「几秒后重试」。 */
    fun detail(st: AgentStatus, nowMs: Long): String = when (st.state) {
        AgentStatus.STOPPED -> st.exit.ifEmpty { st.detail }
        AgentStatus.PENDING -> "请在 Web 的「接入主机」里核对下面的机器码，逐位一致再点「启用」"
        AgentStatus.ONLINE -> if (st.since > 0) "已持续 ${elapsed(nowMs - st.since)}" else ""
        AgentStatus.RETRYING -> {
            val why = st.detail.ifEmpty { "原因未知" }
            val left = retryLeftMs(st, nowMs)
            if (left > 0) "$why（约 ${(left + 999) / 1000} 秒后重试）" else why
        }
        else -> ""
    }

    /**
     * 前台服务通知的一句话。刻意不含会每秒变化的内容（已持续时间、倒计时），
     * 这样只有状态真的变了才会更新通知，不会刷屏。
     */
    fun notification(st: AgentStatus): String = when (st.state) {
        AgentStatus.ONLINE -> "在线"
        AgentStatus.PENDING -> if (st.machine.isNotEmpty()) "已连上，等待在 Web 上启用 · 机器码 ${st.machine}" else "已连上，等待在 Web 上启用"
        AgentStatus.RETRYING -> "连接失败，正在重试" + if (st.detail.isNotEmpty()) "：${st.detail.take(80)}" else ""
        AgentStatus.STOPPED -> st.exit.ifEmpty { "已停止" }
        else -> title(st)
    }

    /** 距离下次重试还剩多少毫秒（不在 retrying 或已到点为 0）。 */
    fun retryLeftMs(st: AgentStatus, nowMs: Long): Long {
        if (st.state != AgentStatus.RETRYING || st.retryMs <= 0 || st.since <= 0) return 0
        return (st.since + st.retryMs - nowMs).coerceAtLeast(0)
    }

    /** 时长的中文写法：45 秒 / 3 分钟 / 2 小时 5 分钟 / 3 天 4 小时。负数按 0。 */
    fun elapsed(ms: Long): String {
        val sec = (ms.coerceAtLeast(0)) / 1000
        return when {
            sec < 60 -> "$sec 秒"
            sec < 3600 -> "${sec / 60} 分钟"
            sec < 86400 -> {
                val h = sec / 3600
                val m = (sec % 3600) / 60
                if (m == 0L) "$h 小时" else "$h 小时 $m 分钟"
            }
            else -> {
                val d = sec / 86400
                val h = (sec % 86400) / 3600
                if (h == 0L) "$d 天" else "$d 天 $h 小时"
            }
        }
    }
}
