package io.relaymesh.agent

/**
 * 特权宿主（libagentexec.so）的 exec 协议 v1（#372 阶段 2）。Go 侧的定义与注释见 internal/agent/mobile/exec.go。
 *
 * App 与特权进程之间只有标准输入输出这一根「线」，一行一个 JSON：
 * - App → 进程（标准输入）：start（带配置）、ping、stop；
 * - 进程 → App（标准输出）：hello、started、status、log、pong、warn、error、bye。
 *
 * 与 Go 共用样例做契约测试：internal/agent/mobile/testdata/exec_event_*.json、exec_cmd_*.json。
 * 解析永远不抛异常：读不懂的行变成 [ExecEvent.Unreadable]，由监督者决定怎么处理（不能因为一行坏数据就让整个通道崩掉）。
 */
object ExecProtocol {
    /** 协议版本：hello 里的 proto 必须等于它，否则 App 不启动这个进程。 */
    const val PROTO = 1

    // 进程的退出码（bye 里的 code 同值），见 Go 的 ExecExit*。
    const val EXIT_STOPPED = 0
    const val EXIT_LEASE = 2
    const val EXIT_FAILED = 3

    // bye 的 reason，见 Go 的 execReason*。
    const val REASON_STOP = "stop"
    const val REASON_EOF = "eof"
    const val REASON_SIGNAL = "signal"
    const val REASON_PEER_GONE = "peer-gone"
    const val REASON_LEASE = "lease"
    const val REASON_START_TIMEOUT = "start-timeout"
    const val REASON_START_FAILED = "start-failed"
    const val REASON_PROTOCOL = "protocol"

    const val PING_LINE = "{\"cmd\":\"ping\"}"
    const val STOP_LINE = "{\"cmd\":\"stop\"}"

    /** start 命令行；configJson 是一个完整的 JSON 对象（与 [AgentSettings.toNativeJson] 同一份契约）。 */
    fun startLine(configJson: String): String = "{\"cmd\":\"start\",\"config\":$configJson}"

    /** 解析进程输出的一行。 */
    fun parseEvent(line: String): ExecEvent {
        val m = try {
            JsonLite.parseObject(line)
        } catch (e: IllegalArgumentException) {
            return ExecEvent.Unreadable(line, "不是合法的 JSON 对象：${e.message}")
        }
        return try {
            when (val ev = m["ev"] as? String ?: return ExecEvent.Unreadable(line, "缺少 ev")) {
                "hello" -> ExecEvent.Hello(
                    proto = m.int("proto"),
                    version = m["version"] as? String ?: "",
                    rev = m["rev"] as? String ?: "",
                    provider = m["provider"] as? String ?: "",
                    uid = m.intOrNull("uid") ?: return ExecEvent.Unreadable(line, "hello 缺少 uid"),
                    pid = m.int("pid"),
                )
                "started" -> ExecEvent.Started
                "status" -> ExecEvent.StatusEvent(AgentStatus.fromMap(m.obj("status") ?: return ExecEvent.Unreadable(line, "status 缺少 status")))
                "log" -> ExecEvent.Log(
                    lines = (m["lines"] as? List<*>)?.map { it as? String ?: throw IllegalArgumentException("lines 里有非字符串") } ?: emptyList(),
                    next = (m["next"] as? Long) ?: 0L,
                    dropped = (m["dropped"] as? Long) ?: 0L,
                )
                "pong" -> ExecEvent.Pong
                "warn" -> ExecEvent.Warn(m["msg"] as? String ?: "")
                "error" -> ExecEvent.Error(m["msg"] as? String ?: "")
                "bye" -> ExecEvent.Bye(
                    reason = m["reason"] as? String ?: "",
                    // 退出码 0 要写出来（Go 侧用指针）；缺少时按「异常」处理，不能当成正常停止
                    code = m.intOrNull("code") ?: EXIT_FAILED,
                    status = m.obj("status")?.let { AgentStatus.fromMap(it) },
                )
                else -> ExecEvent.Unreadable(line, "不认识的事件 $ev")
            }
        } catch (e: IllegalArgumentException) {
            ExecEvent.Unreadable(line, e.message ?: "格式不对")
        }
    }

    private fun Map<String, Any?>.int(key: String): Int = intOrNull(key) ?: 0

    private fun Map<String, Any?>.intOrNull(key: String): Int? = (this[key] as? Long)?.takeIf { it in Int.MIN_VALUE..Int.MAX_VALUE }?.toInt()

    @Suppress("UNCHECKED_CAST")
    private fun Map<String, Any?>.obj(key: String): Map<String, Any?>? = this[key] as? Map<String, Any?>
}

/** 进程发给 App 的一行。 */
sealed class ExecEvent {
    /** 进程就绪（总是第一行）。uid 是进程的有效用户：su 通道必须是 0。 */
    data class Hello(val proto: Int, val version: String, val rev: String, val provider: String, val uid: Int, val pid: Int) : ExecEvent() {
        /**
         * 这个进程能不能被信任为 [expectProvider] 的特权宿主：返回不能的原因（中文，一句话），可以返回 null。
         * [lab] 只给调试版的实验用（模拟器上没有 su，用 App 自己的身份跑，验证整条管线）；正式构建永远传 false。
         */
        fun check(expectProvider: String, lab: Boolean = false): String? {
            if (proto != ExecProtocol.PROTO) return "特权宿主的协议版本是 $proto，这个 App 只认识 ${ExecProtocol.PROTO}：请把 App 更新到同一个版本"
            if (provider != expectProvider) return "拉起来的进程自称权限提供者是「$provider」，不是预期的「$expectProvider」"
            if (expectProvider == PrivProvider.SU && uid != 0 && !lab) return "拉起来的进程不是 root（uid=$uid）：su 没有真的给出 root，已拒绝启动"
            return null
        }
    }

    /** start 成功，Agent 已在启动。 */
    object Started : ExecEvent() {
        override fun toString() = "Started"
    }

    /** Agent 状态（变化时、以及每个心跳间隔至少一次）。 */
    data class StatusEvent(val status: AgentStatus) : ExecEvent()

    /** 新增的日志行；next 是这批之后的序号，dropped 是被日志环挤掉而错过的行数。 */
    data class Log(val lines: List<String>, val next: Long, val dropped: Long) : ExecEvent()

    /** 对 ping 的应答。 */
    object Pong : ExecEvent() {
        override fun toString() = "Pong"
    }

    /** 进程无法理解某条命令、停止超时等，继续运行。 */
    data class Warn(val msg: String) : ExecEvent()

    /** start 失败等；第一次 start 失败紧接着就是 bye。 */
    data class Error(val msg: String) : ExecEvent()

    /** 进程即将退出（总是最后一行）。 */
    data class Bye(val reason: String, val code: Int, val status: AgentStatus?) : ExecEvent()

    /** 读不懂的一行（不是 JSON、缺字段、不认识的事件）。 */
    data class Unreadable(val raw: String, val why: String) : ExecEvent()
}

/** 权限提供者。 */
object PrivProvider {
    const val SU = "su"
    const val SHIZUKU = "shizuku"
}
