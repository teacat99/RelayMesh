package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.IOException

/** 监督者：探测 → 落地 → 拉起 → 会话；重试与退避；过期结果失效。全部用假通道、假进程、手动推进的时间。 */
class PrivSupervisorTest {
    private val loop = ManualLoop()
    private val channel = FakeChannel()
    private var lander = FakeLander(LandResult.Ready("/data/local/tmp/relaymesh-su/bin/v/agentexec", "copied"))
    private var startLineResult: () -> String = { START }
    private val snaps = ArrayList<PrivSnapshot>()

    private val sup by lazy {
        PrivSupervisor(PrivHost(channel, lander, PrivPaths.forProvider("su")), loop, InlineWorker, { startLineResult() }, onChange = { snaps += it })
    }

    private fun phase() = sup.snapshot.phase

    private fun go(boot: Boolean = false) {
        sup.start(boot)
        loop.runPending()
    }

    /** 走到进程已拉起、握手完成、RUNNING。 */
    private fun toRunning(): FakeProcess {
        go()
        val p = channel.spawned.last()
        p.out(FakeProcess.hello())
        loop.runPending()
        p.out(FakeProcess.STARTED)
        loop.runPending()
        assertEquals(PrivPhase.RUNNING, phase())
        return p
    }

    // ------------------------------------------------------------ 正常路径

    @Test
    fun happyPathProbesLandsSpawnsAndRuns() {
        val p = toRunning()
        assertEquals(1, channel.probeCalls)
        assertEquals(1, lander.calls)
        assertEquals("exec '/data/local/tmp/relaymesh-su/bin/v/agentexec' --provider su", channel.spawnCommands.single())
        assertEquals(listOf(START), p.written)
        assertEquals(0, sup.snapshot.hello!!.uid)
        assertEquals(
            listOf(PrivPhase.PROBING, PrivPhase.LANDING, PrivPhase.STARTING),
            snaps.map { it.phase }.distinct().take(3),
        )
    }

    @Test
    fun statusAndLogsReachTheSnapshot() {
        val p = toRunning()
        p.out(FakeProcess.status("online", ""","machine":"RM-1""""))
        p.out("""{"ev":"log","lines":["hello agent"],"next":1}""")
        loop.runPending()
        assertEquals("online", sup.snapshot.status!!.state)
        assertTrue(sup.snapshot.log.contains("hello agent"))
    }

    @Test
    fun logIsCapped() {
        val p = toRunning()
        p.out("""{"ev":"log","lines":[${(1..500).joinToString(",") { "\"l$it\"" }}],"next":500}""")
        loop.runPending()
        val log = sup.snapshot.log
        assertEquals(PrivSupervisor.LOG_CAP, log.size)
        assertEquals("l500", log.last())
    }

    @Test
    fun startWhileActiveIsANoOp() {
        toRunning()
        go()
        assertEquals(1, channel.spawned.size)
        assertEquals(1, channel.probeCalls)
    }

    // ------------------------------------------------------------ 通道不可用

    @Test
    fun notInstalledIsUnavailableAndSaysWhy() {
        channel.probeResult = ProbeResult.NotInstalled
        go()
        assertEquals(PrivPhase.UNAVAILABLE, phase())
        assertTrue(sup.snapshot.detail, sup.snapshot.detail.contains("没有 su"))
        assertEquals(0, lander.calls)
        assertTrue(channel.spawned.isEmpty())
        assertEquals("不可用时没有后台定时器", 0, loop.pending())
    }

    @Test
    fun deniedAndFailedAreUnavailableWithTheirOwnText() {
        channel.probeResult = ProbeResult.Denied("用户拒绝")
        go()
        assertTrue(sup.snapshot.detail.contains("用户拒绝"))
        channel.probeResult = ProbeResult.Failed("等待 su 授权超过 30 秒")
        go()
        assertEquals(PrivPhase.UNAVAILABLE, phase())
        assertTrue(sup.snapshot.detail.contains("等待 su 授权"))
    }

    @Test
    fun userStartedProbeIsNotRetriedAutomatically() {
        channel.probeResult = ProbeResult.Failed("x")
        go()
        loop.advance(600_000)
        assertEquals(1, channel.probeCalls)
    }

    @Test
    fun bootProbeRetriesThreeTimesTwentySecondsApart() {
        channel.probeResults += listOf(ProbeResult.Failed("su 守护没就绪"), ProbeResult.NotInstalled)
        channel.probeResult = ProbeResult.Available(0)
        go(boot = true)
        assertEquals(PrivPhase.PROBING, phase())
        assertTrue(sup.snapshot.detail, sup.snapshot.detail.contains("20 秒后重试"))
        loop.advance(19_999)
        assertEquals(1, channel.probeCalls)
        loop.advance(1)
        loop.runPending()
        assertEquals(2, channel.probeCalls)
        loop.advance(20_000)
        loop.runPending()
        assertEquals("第三次探测成功就继续落地与拉起", 3, channel.probeCalls)
        assertEquals(1, channel.spawned.size)
    }

    @Test
    fun bootProbeGivesUpAfterThreeAttempts() {
        channel.probeResult = ProbeResult.NotInstalled
        go(boot = true)
        loop.advance(20_000)
        loop.runPending()
        loop.advance(20_000)
        loop.runPending()
        assertEquals(3, channel.probeCalls)
        assertEquals(PrivPhase.UNAVAILABLE, phase())
        loop.advance(600_000)
        assertEquals(3, channel.probeCalls)
    }

    // ------------------------------------------------------------ 落地 / 配置 / 拉起失败

    @Test
    fun landFailureIsFailedAndNotRetried() {
        lander = FakeLander(LandResult.Failed("复制后校验失败（摘要不一致）"))
        go()
        assertEquals(PrivPhase.FAILED, phase())
        assertTrue(sup.snapshot.detail.contains("校验失败"))
        assertTrue(channel.spawned.isEmpty())
        loop.advance(600_000)
        assertEquals(1, lander.calls)
    }

    @Test
    fun invalidConfigIsFailedBeforeAnythingIsSpawned() {
        startLineResult = { throw IllegalStateException("配置不完整：服务端地址为空") }
        go()
        assertEquals(PrivPhase.FAILED, phase())
        assertTrue(sup.snapshot.detail.contains("服务端地址为空"))
        assertTrue(channel.spawned.isEmpty())
    }

    @Test
    fun unsafeExecutablePathIsRefusedAtSpawn() {
        lander = FakeLander(LandResult.Ready("/data/local/tmp/a b/agentexec"))
        go()
        assertEquals(PrivPhase.FAILED, phase())
        assertTrue(channel.spawnCommands.isEmpty())
    }

    @Test
    fun spawnIoErrorIsRetriedWithBackoffThenGivesUp() {
        channel.spawnError = IOException("su: broken pipe")
        go()
        assertEquals(PrivPhase.RETRY_WAIT, phase())
        assertTrue(sup.snapshot.detail.contains("5 秒后自动重试"))
        loop.advance(5_000)
        loop.runPending()
        assertEquals(PrivPhase.RETRY_WAIT, phase())
        assertTrue(sup.snapshot.detail.contains("15 秒"))
        loop.advance(15_000)
        loop.runPending()
        assertTrue(sup.snapshot.detail.contains("45 秒"))
        loop.advance(45_000)
        loop.runPending()
        assertEquals(PrivPhase.FAILED, phase())
        assertTrue(sup.snapshot.detail, sup.snapshot.detail.contains("停止自动重试"))
        assertEquals("1 次首次尝试 + 3 次重试", 4, channel.spawnCommands.size)
        loop.advance(3_600_000)
        assertEquals(4, channel.spawnCommands.size)
    }

    // ------------------------------------------------------------ 会话结束后的重试

    @Test
    fun crashedHostIsRestartedAfterBackoffWithoutReprobing() {
        val p = toRunning()
        p.exit(139)
        loop.runPending()
        assertEquals(PrivPhase.RETRY_WAIT, phase())
        assertTrue(sup.snapshot.retryAtMs > sup.nowMs())
        loop.advance(5_000)
        loop.runPending()
        assertEquals(2, channel.spawned.size)
        assertEquals("重试只重新落地与拉起，不再重新探测 su", 1, channel.probeCalls)
        assertEquals(2, lander.calls)
        assertEquals(0L, sup.snapshot.retryAtMs)
        assertNull("上一轮的身份与状态在重试开始时清掉", sup.snapshot.hello)
    }

    @Test
    fun aStableRunResetsTheFailureCounter() {
        var p = toRunning()
        repeat(6) { n ->
            // 跑稳：进程回应每个 ping（否则会被当成卡住），一共跑 80 秒，超过 60 秒的稳定线
            repeat(4) {
                loop.advance(20_000)
                p.out(FakeProcess.PONG)
                loop.runPending()
            }
            assertEquals(PrivPhase.RUNNING, phase())
            p.exit(1)
            loop.runPending()
            assertEquals("第 ${n + 1} 次崩溃仍在重试", PrivPhase.RETRY_WAIT, phase())
            assertTrue("跑稳之后再崩，退避回到最短：${sup.snapshot.detail}", sup.snapshot.detail.contains("5 秒后"))
            loop.advance(5_000)
            loop.runPending()
            p = channel.spawned.last()
            p.out(FakeProcess.hello())
            loop.runPending()
            p.out(FakeProcess.STARTED)
            loop.runPending()
            assertEquals(PrivPhase.RUNNING, phase())
        }
    }

    @Test
    fun quickCrashesBackOffThenStop() {
        var p = toRunning()
        for ((expected, delay) in listOf("5 秒后" to 5_000L, "15 秒后" to 15_000L, "45 秒后" to 45_000L)) {
            p.exit(1)
            loop.runPending()
            assertEquals(PrivPhase.RETRY_WAIT, phase())
            assertTrue(sup.snapshot.detail, sup.snapshot.detail.contains(expected))
            loop.advance(delay - 1)
            assertEquals("退避没到点不能提前重启", PrivPhase.RETRY_WAIT, phase())
            loop.advance(1)
            loop.runPending()
            p = channel.spawned.last()
            p.out(FakeProcess.hello())
            loop.runPending()
            p.out(FakeProcess.STARTED)
            loop.runPending()
            assertEquals(PrivPhase.RUNNING, phase())
        }
        p.exit(1)
        loop.runPending()
        assertEquals(PrivPhase.FAILED, phase())
        assertTrue(sup.snapshot.detail.contains("停止自动重试"))
    }

    @Test
    fun refusedHostIsFailedNotRetried() {
        go()
        channel.spawned.single().out(FakeProcess.hello(uid = 2000))
        loop.runPending()
        assertEquals(PrivPhase.FAILED, phase())
        assertTrue(sup.snapshot.detail.contains("不是 root"))
        loop.advance(600_000)
        assertEquals(1, channel.spawned.size)
        assertTrue(channel.spawned.single().written.isEmpty())
    }

    @Test
    fun startFailedByeIsFailedNotRetried() {
        go()
        val p = channel.spawned.single()
        p.out(FakeProcess.hello())
        loop.runPending()
        p.out("""{"ev":"error","msg":"配置不是合法的 JSON"}""")
        p.out(FakeProcess.bye(ExecProtocol.REASON_START_FAILED, 3))
        loop.runPending()
        assertEquals(PrivPhase.FAILED, phase())
        assertTrue(sup.snapshot.log.any { it.contains("配置不是合法的 JSON") })
        loop.advance(600_000)
        assertEquals(1, channel.spawned.size)
    }

    @Test
    fun leaseByeIsRestarted() {
        val p = toRunning()
        p.out(FakeProcess.bye(ExecProtocol.REASON_LEASE, ExecProtocol.EXIT_LEASE))
        loop.runPending()
        assertEquals(PrivPhase.RETRY_WAIT, phase())
        loop.advance(5_000)
        loop.runPending()
        assertEquals(2, channel.spawned.size)
    }

    // ------------------------------------------------------------ 停止

    @Test
    fun stopFromRunningIsGracefulAndEndsOff() {
        val p = toRunning()
        sup.stop()
        loop.runPending()
        assertEquals(PrivPhase.STOPPING, phase())
        assertEquals(ExecProtocol.STOP_LINE, p.written.last())
        p.out("""{"ev":"bye","reason":"stop","code":0,"status":{"state":"stopped","exit":"已停止"}}""")
        loop.runPending()
        assertEquals(PrivPhase.OFF, phase())
        assertEquals("stopped", sup.snapshot.status!!.state)
        loop.advance(3_600_000)
        assertEquals("停止后不自动重启", 1, channel.spawned.size)
        assertEquals(0, loop.pending())
    }

    @Test
    fun stopDuringRetryWaitCancelsTheRetry() {
        val p = toRunning()
        p.exit(1)
        loop.runPending()
        assertEquals(PrivPhase.RETRY_WAIT, phase())
        sup.stop()
        loop.runPending()
        assertEquals(PrivPhase.OFF, phase())
        loop.advance(3_600_000)
        assertEquals(1, channel.spawned.size)
    }

    @Test
    fun stopDuringProbeInvalidatesTheLateResult() {
        // 探测在 worker 上阻塞期间用户点了停止：之后到达的「可用」结果必须被丢弃，不能拉起宿主
        val parked = ArrayList<() -> Unit>()
        val s = PrivSupervisor(PrivHost(channel, lander, PrivPaths.forProvider("su")), loop, PrivWorker { parked += it }, { START }, onChange = { snaps += it })
        s.start()
        loop.runPending()
        assertEquals(PrivPhase.PROBING, s.snapshot.phase)
        s.stop()
        loop.runPending()
        assertEquals(PrivPhase.OFF, s.snapshot.phase)
        parked.single().invoke() // 探测现在才返回 Available
        loop.runPending()
        assertEquals(PrivPhase.OFF, s.snapshot.phase)
        assertEquals(0, lander.calls)
        assertTrue(channel.spawned.isEmpty())
    }

    @Test
    fun stopDuringLandingInvalidatesTheLateResult() {
        val parked = ArrayList<() -> Unit>()
        var first = true
        val worker = PrivWorker { task ->
            if (first) {
                first = false
                task()
            } else {
                parked += task
            }
        }
        val s = PrivSupervisor(PrivHost(channel, lander, PrivPaths.forProvider("su")), loop, worker, { START }, onChange = { snaps += it })
        s.start()
        loop.runPending() // 探测同步完成 → 进入落地（被挂起）
        assertEquals(PrivPhase.LANDING, s.snapshot.phase)
        s.stop()
        loop.runPending()
        parked.single().invoke()
        loop.runPending()
        assertEquals(PrivPhase.OFF, s.snapshot.phase)
        assertTrue(channel.spawned.isEmpty())
    }

    @Test
    fun startWhileTheOldSessionIsStillStoppingWaitsForItThenStarts() {
        val p = toRunning()
        sup.stop()
        loop.runPending()
        assertEquals(PrivPhase.STOPPING, phase())
        go() // 旧会话还没结束又点了启用
        assertEquals("不能与还在停止的旧会话抢", 1, channel.spawned.size)
        p.out(FakeProcess.bye(ExecProtocol.REASON_STOP, 0))
        loop.runPending()
        assertEquals("旧会话结束后按排队的要求重新启动", 2, channel.spawned.size)
        assertEquals(2, channel.probeCalls)
        assertNotNull(sup.snapshot)
    }

    @Test
    fun stopThenStartAgainAfterOffWorks() {
        val p = toRunning()
        sup.stop()
        loop.runPending()
        p.out(FakeProcess.bye(ExecProtocol.REASON_STOP, 0))
        loop.runPending()
        assertEquals(PrivPhase.OFF, phase())
        toRunningAgain()
        assertEquals(2, channel.spawned.size)
    }

    private fun toRunningAgain() {
        go()
        val p = channel.spawned.last()
        p.out(FakeProcess.hello())
        loop.runPending()
        p.out(FakeProcess.STARTED)
        loop.runPending()
        assertEquals(PrivPhase.RUNNING, phase())
    }

    @Test
    fun retryAfterAFailedLandingStartsFromTheBeginningWhenAskedAgain() {
        lander = FakeLander(LandResult.Failed("磁盘已满"), LandResult.Ready("/data/local/tmp/relaymesh-su/bin/v/agentexec"))
        go()
        assertEquals(PrivPhase.FAILED, phase())
        toRunningAgain()
        assertEquals(2, lander.calls)
    }

    @Test
    fun snapshotIsImmutableAndEveryChangeIsReported() {
        toRunning()
        assertTrue(snaps.size >= 4)
        val first = snaps.first()
        assertEquals(PrivPhase.PROBING, first.phase)
        assertFalse(first === sup.snapshot)
    }

    companion object {
        private val START = ExecProtocol.startLine("""{"server":"https://a.example.com","provider":"su"}""")
    }
}
