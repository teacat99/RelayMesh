package io.relaymesh.agent

/**
 * 与一个特权宿主进程的一次会话（#372 阶段 2）：握手 → 启动 → 运行（心跳）→ 停止 / 结束。
 *
 * 全部状态只在 [PrivLoop] 线程上读写；进程的读写线程把事件转进来（[onStdout] 等只做 post）。
 * 时间（握手超时、心跳、静默检测、停止等待）全部走注入的循环，单测不靠真的等待。
 *
 * 关键的安全检查在握手：进程自报的 uid / 协议版本 / 提供者不对就拒绝，并立刻强制结束它（[ExecEvent.Hello.check]）。
 * 防孤儿由两端各负一半：这里每 [Options.pingEveryMs] 发一个 ping 续租约；进程那边读到标准输入 EOF 或租约到期会自己退出。
 */
class PrivSession(
    private val proc: PrivProcess,
    private val loop: PrivLoop,
    private val opts: Options,
    private val sink: Sink,
) : PrivProcess.Listener {

    data class Options(
        val provider: String,
        /** 实验模式（只有调试版）：接受不是 root 的 uid。正式构建永远是 false。 */
        val lab: Boolean,
        /** 握手成功后发给进程的 start 命令行（[ExecProtocol.startLine]）。 */
        val startLine: String,
        val helloTimeoutMs: Long = 10_000,
        val startTimeoutMs: Long = 20_000,
        val pingEveryMs: Long = 20_000,
        /** 超过这么久没收到进程的任何一行就认为它卡住了（进程每 5 秒至少发一次状态）。 */
        val silenceLimitMs: Long = 45_000,
        /** 发出 stop 之后最多等多久（进程自己最多等 Agent 8 秒再收尾）。 */
        val stopWaitMs: Long = 12_000,
    )

    enum class Phase { NEW, HANDSHAKE, STARTING, RUNNING, STOPPING, ENDED }

    /** 会话为什么结束。 */
    data class End(val kind: Kind, val reason: String, val status: AgentStatus? = null) {
        enum class Kind {
            /** 我们要求停止，进程停下了（含超时后被强制结束）。 */
            STOPPED,

            /** 进程自己说了 bye（租约到期、收到信号、启动失败……）。 */
            BYE,

            /** 握手没通过：不是 root、协议不兼容……拉起来的东西不可信，不是重试能解决的。 */
            REFUSED,

            /** 进程没说 bye 就没了、没有就绪、卡住、管道断了。 */
            FAILED,
        }

        /** 值得自动重试：进程自己崩了 / 卡住 / 租约到期。配置错误、被拒绝、协议不兼容重试也没用。 */
        val retryable: Boolean
            get() = when (kind) {
                Kind.STOPPED, Kind.REFUSED -> false
                Kind.FAILED -> true
                Kind.BYE -> bye?.let { it.reason != ExecProtocol.REASON_START_FAILED && it.reason != ExecProtocol.REASON_PROTOCOL && it.code != ExecProtocol.EXIT_FAILED } ?: true
            }

        /** 仅 [Kind.BYE]：进程说的 bye。 */
        var bye: ExecEvent.Bye? = null
            internal set
    }

    interface Sink {
        fun onPhase(phase: Phase)
        fun onHello(hello: ExecEvent.Hello)
        fun onStatus(status: AgentStatus)

        /** Agent 的日志行与进程的标准错误（前缀 [stderr]）。 */
        fun onLog(lines: List<String>)

        /** 进程的 warn / error，以及读不懂的行。 */
        fun onNotice(msg: String)
        fun onEnded(end: End)
    }

    private var phase = Phase.NEW
    private var lastRxAt = 0L
    private var asked = false
    private var unreadable = 0
    private val stderrTail = ArrayDeque<String>()

    private var helloTimer: PrivLoop.Cancelable? = null
    private var startTimer: PrivLoop.Cancelable? = null
    private var pingTimer: PrivLoop.Cancelable? = null
    private var stopTimer: PrivLoop.Cancelable? = null

    val currentPhase: Phase get() = phase

    /** 开始会话（在循环线程上调用）：开始读进程的管道，并等它的 hello。 */
    fun begin() {
        check(phase == Phase.NEW) { "会话只能开始一次" }
        enter(Phase.HANDSHAKE)
        lastRxAt = loop.now()
        helloTimer = loop.postDelayed(opts.helloTimeoutMs) {
            fail("特权宿主没有在 ${opts.helloTimeoutMs / 1000} 秒内就绪（没有收到 hello）：${opts.provider} 可能没有真的拉起它")
        }
        proc.attach(this)
    }

    /** 请求停止（在循环线程上调用）。发 stop 命令、等 bye；超时就强制结束。 */
    fun stop() {
        when (phase) {
            Phase.NEW, Phase.HANDSHAKE -> {
                asked = true
                finish(End(End.Kind.STOPPED, "已停止（尚未就绪）"))
            }
            Phase.STARTING, Phase.RUNNING -> {
                asked = true
                cancelTimers()
                enter(Phase.STOPPING)
                if (!proc.writeLine(ExecProtocol.STOP_LINE)) {
                    finish(End(End.Kind.STOPPED, "已停止（管道已断）"))
                    return
                }
                stopTimer = loop.postDelayed(opts.stopWaitMs) { finish(End(End.Kind.STOPPED, "停止命令发出 ${opts.stopWaitMs / 1000} 秒后进程仍在，已强制结束")) }
            }
            Phase.STOPPING, Phase.ENDED -> Unit
        }
    }

    // ------------------------------------------------------------------ 进程的读写线程回调（转进循环）

    override fun onStdout(line: String) = loop.post { handleLine(line) }
    override fun onStderr(line: String) = loop.post { handleStderr(line) }
    override fun onExit(code: Int) = loop.post { handleExit(code) }

    // ------------------------------------------------------------------ 循环线程上的处理

    private fun handleLine(line: String) {
        if (phase == Phase.ENDED || phase == Phase.NEW) return
        lastRxAt = loop.now()
        when (val ev = ExecProtocol.parseEvent(line)) {
            is ExecEvent.Hello -> onHelloEvent(ev)
            is ExecEvent.Started -> onStarted()
            is ExecEvent.StatusEvent -> if (phase != Phase.HANDSHAKE) sink.onStatus(ev.status)
            is ExecEvent.Log -> {
                val lines = if (ev.dropped > 0) listOf("（日志环溢出，错过 ${ev.dropped} 行）") + ev.lines else ev.lines
                if (lines.isNotEmpty()) sink.onLog(lines)
            }
            is ExecEvent.Pong -> Unit
            is ExecEvent.Warn -> sink.onNotice(ev.msg)
            is ExecEvent.Error -> sink.onNotice(ev.msg)
            is ExecEvent.Bye -> onBye(ev)
            is ExecEvent.Unreadable -> {
                unreadable++
                if (unreadable <= MAX_UNREADABLE_REPORTS) sink.onNotice("读不懂特权宿主的一行输出（${ev.why}）：${ev.raw.take(80)}")
            }
        }
    }

    private fun onHelloEvent(h: ExecEvent.Hello) {
        if (phase != Phase.HANDSHAKE) {
            sink.onNotice("特权宿主重复发送了 hello（已忽略）")
            return
        }
        helloTimer?.cancel()
        val bad = h.check(opts.provider, opts.lab)
        if (bad != null) {
            finish(End(End.Kind.REFUSED, bad))
            return
        }
        sink.onHello(h)
        enter(Phase.STARTING)
        if (!proc.writeLine(opts.startLine)) {
            fail("无法向特权宿主写入启动命令：管道已断")
            return
        }
        startTimer = loop.postDelayed(opts.startTimeoutMs) { fail("特权宿主没有在 ${opts.startTimeoutMs / 1000} 秒内完成启动（没有收到 started）") }
    }

    private fun onStarted() {
        if (phase != Phase.STARTING) return
        startTimer?.cancel()
        enter(Phase.RUNNING)
        schedulePing()
    }

    private fun onBye(b: ExecEvent.Bye) {
        val said = describeBye(b)
        val end = End(if (asked) End.Kind.STOPPED else End.Kind.BYE, said, b.status).also { it.bye = b }
        finish(end)
    }

    private fun handleStderr(line: String) {
        if (phase == Phase.ENDED) return
        stderrTail.addLast(line)
        while (stderrTail.size > STDERR_TAIL) stderrTail.removeFirst()
        sink.onLog(listOf("[stderr] $line"))
    }

    private fun handleExit(code: Int) {
        if (phase == Phase.ENDED) return
        if (asked) {
            finish(End(End.Kind.STOPPED, "已停止"))
        } else {
            fail("特权宿主进程意外退出（退出码 $code）")
        }
    }

    private fun schedulePing() {
        pingTimer = loop.postDelayed(opts.pingEveryMs) { tickPing() }
    }

    private fun tickPing() {
        if (phase != Phase.RUNNING) return
        val quiet = loop.now() - lastRxAt
        if (quiet > opts.silenceLimitMs) {
            fail("特权宿主 ${quiet / 1000} 秒没有任何输出，已强制结束")
            return
        }
        if (!proc.writeLine(ExecProtocol.PING_LINE)) {
            fail("无法向特权宿主写入心跳：管道已断")
            return
        }
        schedulePing()
    }

    // ------------------------------------------------------------------ 收尾

    private fun fail(reason: String) {
        val tail = stderrTail.takeLast(3).joinToString(" / ").take(300)
        finish(End(End.Kind.FAILED, if (tail.isEmpty()) reason else "$reason（标准错误：$tail）"))
    }

    private fun enter(p: Phase) {
        phase = p
        sink.onPhase(p)
    }

    private fun cancelTimers() {
        helloTimer?.cancel()
        startTimer?.cancel()
        pingTimer?.cancel()
        stopTimer?.cancel()
    }

    /** 结束会话（幂等）：取消全部定时器、强制结束进程（已经退出的无副作用）、通知。 */
    private fun finish(end: End) {
        if (phase == Phase.ENDED) return
        cancelTimers()
        phase = Phase.ENDED
        proc.destroy()
        sink.onPhase(Phase.ENDED)
        sink.onEnded(end)
    }

    companion object {
        private const val STDERR_TAIL = 20
        private const val MAX_UNREADABLE_REPORTS = 5

        /** bye 的中文说法（给设置页与日志看）。 */
        fun describeBye(b: ExecEvent.Bye): String {
            val why = when (b.reason) {
                ExecProtocol.REASON_STOP -> "收到停止命令"
                ExecProtocol.REASON_EOF -> "标准输入已关闭"
                ExecProtocol.REASON_SIGNAL -> "收到终止信号"
                ExecProtocol.REASON_PEER_GONE -> "标准输出写失败"
                ExecProtocol.REASON_LEASE -> "租约到期（App 太久没有续约）"
                ExecProtocol.REASON_START_TIMEOUT -> "启动命令迟迟没到"
                ExecProtocol.REASON_START_FAILED -> "启动失败"
                ExecProtocol.REASON_PROTOCOL -> "协议被破坏"
                else -> b.reason.ifEmpty { "未知原因" }
            }
            val exit = b.status?.exit.orEmpty()
            return "特权宿主退出：$why（退出码 ${b.code}）" + if (exit.isNotEmpty() && b.reason != ExecProtocol.REASON_STOP) "；$exit" else ""
        }
    }
}
