package io.relaymesh.agent

import java.io.IOException

/** 一个特权宿主的组成：用哪个通道、怎么落地、各目录放哪、拉起命令怎么写。生产用 su + 复制落地；调试版的实验用直接执行。 */
class PrivHost(
    val channel: PrivChannel,
    val lander: PrivLander,
    val paths: PrivPaths,
    /** 实验模式（只有调试版）：接受不是 root 的身份。 */
    val lab: Boolean = false,
) {
    /** 经通道拉起特权宿主的命令：用 exec 替换掉 shell，少一层进程。路径已被落地阶段校验为安全字符，这里仍然加引号。 */
    fun spawnCommand(exe: String): String = "exec ${ShellQuote.quote(ShellQuote.safePath(exe))} --provider ${channel.provider}"
}

enum class PrivPhase {
    /** 没有要求运行。 */
    OFF,

    /** 正在探测通道（可能在等 root 管理器的授权）。 */
    PROBING,

    /** 正在把可执行文件落到私有目录。 */
    LANDING,

    /** 进程已拉起，握手 / 启动中。 */
    STARTING,

    /** 特权宿主在运行（Agent 的连接状态看 [PrivSnapshot.status]）。 */
    RUNNING,

    /** 刚才失败了，等一会儿自动重试。 */
    RETRY_WAIT,

    /** 正在停止。 */
    STOPPING,

    /** 通道不可用（没装 su / 被拒绝 / 探测失败）：不会自动重试，等用户处理后再点启用。 */
    UNAVAILABLE,

    /** 失败且不会自动重试（配置不对、被拒绝、连续失败太多次）。 */
    FAILED,
    ;

    /** 监督者正在做事（探测 / 落地 / 运行 / 等重试 / 停止中）：此时再要求启动是空操作，前台服务也要保持。 */
    val active: Boolean get() = this != OFF && this != UNAVAILABLE && this != FAILED
}

/**
 * 进入 [PrivPhase.UNAVAILABLE] / [PrivPhase.FAILED] 之后，「过一阵子自动再试」有没有意义（#428 保活据此决定要不要在后台重新拉起）。
 * 不在这两个阶段时恒为 [NONE]。
 */
enum class PrivRetry {
    /** 没有失败（或不适用）。 */
    NONE,

    /**
     * 要用户先处理才可能成功：设备上没有 su、root 管理器拒绝了授权、配置不完整、可执行路径不安全、宿主判定为不可重试。
     * 在后台自动重试没有用，还会反复弹出 root 管理器的授权框，所以保活不碰它；用户重新点「启用」或重启手机后才再试。
     */
    USER,

    /** 多半是暂时的：探测出错 / 超时、落地出错、宿主连续异常退出。保活巡检可以按退避阶梯隔一阵子再拉起一次。 */
    LATER,
}

/** 监督者对外的状态快照：不可变，随时可以读。 */
data class PrivSnapshot(
    val phase: PrivPhase = PrivPhase.OFF,
    /** 一句话说明（不可用 / 失败的原因、重试倒计时、落地结果……）。 */
    val detail: String = "",
    /** [PrivPhase.UNAVAILABLE] / [PrivPhase.FAILED] 时：自动再试有没有意义（见 [PrivRetry]）；其余阶段恒为 [PrivRetry.NONE]。 */
    val retry: PrivRetry = PrivRetry.NONE,
    /** Agent 的连接状态（进程就绪之后才有）。 */
    val status: AgentStatus? = null,
    /** 进程的自报身份（uid、版本、pid）。 */
    val hello: ExecEvent.Hello? = null,
    /** [PrivPhase.RETRY_WAIT]：下次尝试的时间（[PrivSupervisor.nowMs] 的时间轴）。 */
    val retryAtMs: Long = 0,
    /** 最近的日志（Agent 日志与进程标准错误），最多 [PrivSupervisor.LOG_CAP] 行。 */
    val log: List<String> = emptyList(),
)

/** 监督者的时间参数。 */
data class PrivTiming(
    /** 一次探测最多等多久：root 管理器的授权对话框要给用户时间点。 */
    val probeTimeoutMs: Long = 30_000,
    /** 开机启动时探测的次数与间隔：su 守护在开机早期可能还没就绪（计划的 ≤3 次、间隔 20 秒）。 */
    val bootProbeAttempts: Int = 3,
    val bootProbeGapMs: Long = 20_000,
    /** 连续失败后的重试间隔（用到最后一项后不再增长）。 */
    val backoffMs: List<Long> = listOf(5_000, 15_000, 45_000),
    /** 连续这么多次「没跑稳就失败」之后停止自动重试。 */
    val maxQuickFailures: Int = 3,
    /** 运行超过这么久才算「跑稳了」（之后再失败，连续失败计数从头算）。 */
    val stableRunMs: Long = 60_000,
    val session: (PrivSession.Options) -> PrivSession.Options = { it },
)

/**
 * 特权宿主的监督者（#372 阶段 2）：想让它运行时依次 探测 → 落地 → 拉起 → 会话；会话意外结束且值得重试就退避重试。
 *
 * 全部状态只在 [PrivLoop] 线程上读写；会阻塞的活（探测、落地）交给 [PrivWorker]，结果带着「代」回到循环线程，
 * 用户在途中点了停止 / 再启动，过期的结果会被丢弃。对外只有 [start]、[stop]、[snapshot] 与变化回调，随便哪个线程都可以调。
 */
class PrivSupervisor(
    private val host: PrivHost,
    private val loop: PrivLoop,
    private val worker: PrivWorker,
    /** 生成 start 命令行；配置不全 / 不合法抛 [IllegalStateException]（中文说明）。在循环线程上调用。 */
    private val startLine: () -> String,
    private val timing: PrivTiming = PrivTiming(),
    private val onChange: (PrivSnapshot) -> Unit = {},
) {
    @Volatile
    private var snap = PrivSnapshot()

    val snapshot: PrivSnapshot get() = snap

    /** 与 [PrivSnapshot.retryAtMs] 同一条时间轴。 */
    fun nowMs(): Long = loop.now()

    // 以下字段只在循环线程上读写
    private var wanted = false
    private var generation = 0
    private var session: PrivSession? = null
    private var timer: PrivLoop.Cancelable? = null
    private var quickFailures = 0
    private var runStartedAt = 0L

    /** 旧会话还在停止时又要求启动：等它结束后再启动（值是 boot 标志）。 */
    private var pendingStart: Boolean? = null

    /** 要求运行。boot 为真时（开机自启）探测会多试几次。已经在运行 / 进行中则无动作。 */
    fun start(boot: Boolean = false) = loop.post { doStart(boot) }

    /** 要求停止（并取消一切进行中的探测 / 落地 / 重试）。 */
    fun stop() = loop.post { doStop() }

    // ------------------------------------------------------------------ 启动路径

    private fun doStart(boot: Boolean) {
        if (wanted && snap.phase.active) return
        if (session != null) {
            // 旧会话还在停止：不能与它抢（它结束时会把状态置回「未运行」），等它结束后再来
            pendingStart = boot
            return
        }
        wanted = true
        generation++
        quickFailures = 0
        timer?.cancel()
        probe(if (boot) timing.bootProbeAttempts.coerceAtLeast(1) else 1)
    }

    private fun probe(attemptsLeft: Int) {
        val gen = generation
        publish(phase = PrivPhase.PROBING, detail = "正在探测 ${host.channel.provider}（root 管理器可能会弹出授权对话框，请点允许）…", clearRun = true)
        worker.run {
            val r = try {
                host.channel.probe(timing.probeTimeoutMs)
            } catch (e: Exception) {
                ProbeResult.Failed("探测时出错：${e.message}")
            }
            loop.post { if (gen == generation) onProbe(r, attemptsLeft) }
        }
    }

    private fun onProbe(r: ProbeResult, attemptsLeft: Int) {
        if (r is ProbeResult.Available) {
            land()
            return
        }
        val why = describe(r)
        if (attemptsLeft > 1) {
            // 开机路径：su 守护可能还没就绪，隔一会儿再试
            val gen = generation
            publish(phase = PrivPhase.PROBING, detail = "$why；${timing.bootProbeGapMs / 1000} 秒后重试（还剩 ${attemptsLeft - 1} 次）")
            timer = loop.postDelayed(timing.bootProbeGapMs) { if (gen == generation && wanted) probe(attemptsLeft - 1) }
        } else {
            wanted = false
            // 没有 su / 被拒绝：要用户处理；探测出错或超时（比如授权框没人点）：多半是暂时的，保活可以隔一阵再试
            val retry = if (r is ProbeResult.NotInstalled || r is ProbeResult.Denied) PrivRetry.USER else PrivRetry.LATER
            publish(phase = PrivPhase.UNAVAILABLE, detail = why, retry = retry)
        }
    }

    private fun land() {
        val gen = generation
        publish(phase = PrivPhase.LANDING, detail = "正在把特权宿主放到私有目录并校验…", clearRun = true)
        worker.run {
            val r = try {
                host.lander.land()
            } catch (e: Exception) {
                LandResult.Failed("落地时出错：${e.message}")
            }
            loop.post { if (gen == generation) onLanded(r) }
        }
    }

    private fun onLanded(r: LandResult) {
        when (r) {
            is LandResult.Failed -> {
                wanted = false
                publish(phase = PrivPhase.FAILED, detail = r.reason, retry = PrivRetry.LATER)
            }
            is LandResult.Ready -> spawn(r.exe)
        }
    }

    private fun spawn(exe: String) {
        val line = try {
            startLine()
        } catch (e: IllegalStateException) {
            wanted = false
            publish(phase = PrivPhase.FAILED, detail = e.message ?: "配置不完整", retry = PrivRetry.USER)
            return
        }
        runStartedAt = loop.now()
        val proc = try {
            host.channel.spawn(host.spawnCommand(exe))
        } catch (e: IOException) {
            onSessionEnded(PrivSession.End(PrivSession.End.Kind.FAILED, "无法拉起特权宿主：${e.message}"))
            return
        } catch (e: IllegalArgumentException) {
            wanted = false
            publish(phase = PrivPhase.FAILED, detail = e.message ?: "可执行路径不安全", retry = PrivRetry.USER)
            return
        }
        publish(phase = PrivPhase.STARTING, detail = "特权宿主已拉起，等待就绪…")
        val opts = timing.session(PrivSession.Options(provider = host.channel.provider, lab = host.lab, startLine = line))
        val s = PrivSession(proc, loop, opts, SessionSink())
        session = s
        s.begin()
    }

    // ------------------------------------------------------------------ 会话事件

    private inner class SessionSink : PrivSession.Sink {
        override fun onPhase(phase: PrivSession.Phase) {
            if (phase == PrivSession.Phase.RUNNING) publish(phase = PrivPhase.RUNNING, detail = "")
            if (phase == PrivSession.Phase.STOPPING) publish(phase = PrivPhase.STOPPING, detail = "正在停止特权宿主…")
        }

        override fun onHello(hello: ExecEvent.Hello) = publish(hello = hello)
        override fun onStatus(status: AgentStatus) = publish(status = status)
        override fun onLog(lines: List<String>) = appendLog(lines)
        override fun onNotice(msg: String) = appendLog(listOf("[宿主] $msg"))
        override fun onEnded(end: PrivSession.End) = onSessionEnded(end)
    }

    private fun onSessionEnded(end: PrivSession.End) {
        session = null
        appendLog(listOf("[会话结束] ${end.reason}"))
        if (!wanted || end.kind == PrivSession.End.Kind.STOPPED) {
            wanted = false
            publish(phase = PrivPhase.OFF, detail = end.reason, status = end.status ?: snap.status)
            pendingStart?.let {
                pendingStart = null
                doStart(it)
            }
            return
        }
        if (!end.retryable) {
            wanted = false
            publish(phase = PrivPhase.FAILED, detail = end.reason, status = end.status ?: snap.status, retry = PrivRetry.USER)
            return
        }
        if (loop.now() - runStartedAt >= timing.stableRunMs) quickFailures = 0
        quickFailures++
        if (quickFailures > timing.maxQuickFailures) {
            wanted = false
            publish(
                phase = PrivPhase.FAILED,
                detail = "${end.reason}；已连续失败 ${quickFailures - 1} 次，停止自动重试，请检查后手动启用",
                retry = PrivRetry.LATER,
            )
            return
        }
        val delay = timing.backoffMs[minOf(quickFailures - 1, timing.backoffMs.size - 1)]
        val gen = generation
        publish(phase = PrivPhase.RETRY_WAIT, detail = "${end.reason}；${delay / 1000} 秒后自动重试", retryAtMs = loop.now() + delay, status = end.status ?: snap.status)
        timer = loop.postDelayed(delay) { if (gen == generation && wanted) land() }
    }

    // ------------------------------------------------------------------ 停止路径

    private fun doStop() {
        wanted = false
        pendingStart = null
        generation++
        timer?.cancel()
        val s = session
        if (s != null) {
            publish(phase = PrivPhase.STOPPING, detail = "正在停止特权宿主…")
            s.stop()
            return
        }
        if (snap.phase != PrivPhase.OFF) publish(phase = PrivPhase.OFF, detail = "")
    }

    // ------------------------------------------------------------------ 快照

    private fun describe(r: ProbeResult): String = when (r) {
        is ProbeResult.Available -> "可用"
        is ProbeResult.NotInstalled -> "设备上没有 ${host.channel.provider}：这台设备没有 root，或 root 管理器没有安装"
        is ProbeResult.Denied -> "${host.channel.provider} 没有授权给这个 App：${r.detail}"
        is ProbeResult.Failed -> r.detail
    }

    private fun appendLog(lines: List<String>) {
        if (lines.isEmpty()) return
        val merged = (snap.log + lines)
        publish(log = if (merged.size > LOG_CAP) merged.takeLast(LOG_CAP) else merged)
    }

    /**
     * 只改传入的字段并通知；clearRun 为真时清掉上一次运行的身份与状态（新一轮探测开始）。
     * [retry] 只在 UNAVAILABLE / FAILED 阶段有意义：进入其它阶段时一律回到 [PrivRetry.NONE]，所以不会有「上一次失败的结论」残留。
     */
    private fun publish(
        phase: PrivPhase = snap.phase,
        detail: String = snap.detail,
        status: AgentStatus? = snap.status,
        hello: ExecEvent.Hello? = snap.hello,
        retryAtMs: Long = snap.retryAtMs,
        log: List<String> = snap.log,
        clearRun: Boolean = false,
        retry: PrivRetry = snap.retry,
    ) {
        val next = snap.copy(
            phase = phase,
            detail = detail,
            retry = if (phase == PrivPhase.UNAVAILABLE || phase == PrivPhase.FAILED) retry else PrivRetry.NONE,
            status = if (clearRun) null else status,
            hello = if (clearRun) null else hello,
            retryAtMs = if (phase == PrivPhase.RETRY_WAIT) retryAtMs else 0,
            log = log,
        )
        snap = next
        onChange(next)
    }

    companion object {
        const val LOG_CAP = 200
    }
}
