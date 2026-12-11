package io.relaymesh.agent

import java.io.IOException

/** 手动推进的循环：时间只在 [advance] 里前进，任务按到期时刻（同刻按排入顺序）执行。 */
class ManualLoop : PrivLoop {
    private class Task(val at: Long, val seq: Int, val run: () -> Unit) {
        var cancelled = false
    }

    private var now = 0L
    private var seq = 0
    private val tasks = ArrayList<Task>()

    override fun now(): Long = now

    override fun post(task: () -> Unit) {
        tasks += Task(now, seq++, task)
    }

    override fun postDelayed(delayMs: Long, task: () -> Unit): PrivLoop.Cancelable {
        val t = Task(now + delayMs, seq++, task)
        tasks += t
        return PrivLoop.Cancelable { t.cancelled = true }
    }

    /** 执行当前时刻已到期的全部任务（含执行中新排入的），时间不前进。 */
    fun runPending() {
        while (true) {
            val t = next(now) ?: return
            tasks.remove(t)
            if (!t.cancelled) t.run()
        }
    }

    /** 时间前进 ms：到期的任务依次执行，每个任务执行时的 now 就是它的到期时刻。 */
    fun advance(ms: Long) {
        val target = now + ms
        while (true) {
            val t = next(target) ?: break
            tasks.remove(t)
            if (t.at > now) now = t.at
            if (!t.cancelled) t.run()
        }
        now = target
    }

    /** 还没执行、也没取消的任务数（用来断言「定时器都取消干净了」）。 */
    fun pending(): Int = tasks.count { !it.cancelled }

    private fun next(limit: Long): Task? = tasks.filter { it.at <= limit }.minWithOrNull(compareBy({ it.at }, { it.seq }))
}

/** 在调用线程里同步执行：探测与落地的结果仍然经 [ManualLoop.post] 回到循环，由测试用 runPending 推进。 */
object InlineWorker : PrivWorker {
    override fun run(task: () -> Unit) = task()
}

/** 假的特权进程：测试代替进程写出各种行、退出，并记录 App 写给它的命令与是否被强制结束。 */
class FakeProcess : PrivProcess {
    var listener: PrivProcess.Listener? = null
    val written = ArrayList<String>()
    var destroyed = 0
    var failWrites = false

    override fun attach(listener: PrivProcess.Listener) {
        check(this.listener == null) { "attach 只能调用一次" }
        this.listener = listener
    }

    override fun writeLine(line: String): Boolean {
        if (failWrites) return false
        written += line
        return true
    }

    override fun destroy() {
        destroyed++
    }

    fun out(line: String) = listener!!.onStdout(line)
    fun err(line: String) = listener!!.onStderr(line)
    fun exit(code: Int) = listener!!.onExit(code)

    companion object {
        fun hello(uid: Int = 0, proto: Int = ExecProtocol.PROTO, provider: String = "su", pid: Int = 4242) =
            """{"ev":"hello","proto":$proto,"version":"v-test","rev":"abc123","provider":"$provider","uid":$uid,"pid":$pid}"""

        const val STARTED = """{"ev":"started"}"""
        const val PONG = """{"ev":"pong"}"""

        fun status(state: String, extra: String = "") = """{"ev":"status","status":{"state":"$state"$extra}}"""

        fun bye(reason: String, code: Int) = """{"ev":"bye","reason":"$reason","code":$code}"""
    }
}

/** 假的通道：探测结果、一次性命令的结果、拉起的进程都由测试编排，并记录被调用的命令。 */
class FakeChannel(override val provider: String = PrivProvider.SU) : PrivChannel {
    var probeResult: ProbeResult = ProbeResult.Available(0)
    val probeResults = ArrayDeque<ProbeResult>() // 非空时按顺序用掉，用完回到 probeResult
    var probeCalls = 0

    val runCommands = ArrayList<String>()
    var runResult = CommandResult(0, "", "", false)
    var runError: IOException? = null

    val spawnCommands = ArrayList<String>()
    val spawned = ArrayList<FakeProcess>()
    var spawnError: IOException? = null

    override fun probe(timeoutMs: Long): ProbeResult {
        probeCalls++
        return probeResults.removeFirstOrNull() ?: probeResult
    }

    override fun run(command: String, timeoutMs: Long): CommandResult {
        runCommands += command
        runError?.let { throw it }
        return runResult
    }

    override fun spawn(command: String): PrivProcess {
        spawnCommands += command
        spawnError?.let { throw it }
        return FakeProcess().also { spawned += it }
    }
}

/** 假的落地：返回编排好的结果（按顺序用掉，用完保持最后一个）。 */
class FakeLander(vararg results: LandResult) : PrivLander {
    private val queue = ArrayDeque(results.toList())
    var calls = 0

    override fun land(): LandResult {
        calls++
        return if (queue.size > 1) queue.removeFirst() else queue.first()
    }
}

/** 记录会话回调。 */
class RecordingSink : PrivSession.Sink {
    val phases = ArrayList<PrivSession.Phase>()
    var hello: ExecEvent.Hello? = null
    val statuses = ArrayList<AgentStatus>()
    val logs = ArrayList<String>()
    val notices = ArrayList<String>()
    val ended = ArrayList<PrivSession.End>()

    override fun onPhase(phase: PrivSession.Phase) {
        phases += phase
    }

    override fun onHello(hello: ExecEvent.Hello) {
        this.hello = hello
    }

    override fun onStatus(status: AgentStatus) {
        statuses += status
    }

    override fun onLog(lines: List<String>) {
        logs += lines
    }

    override fun onNotice(msg: String) {
        notices += msg
    }

    override fun onEnded(end: PrivSession.End) {
        ended += end
    }
}
