package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** 会话：握手 → 启动 → 心跳 → 停止 / 结束。时间全部由 [ManualLoop] 推进，没有真的等待。 */
class PrivSessionTest {
    private val loop = ManualLoop()
    private val proc = FakeProcess()
    private val sink = RecordingSink()
    private val startLine = ExecProtocol.startLine("""{"server":"https://a.example.com"}""")

    private fun session(lab: Boolean = false, opts: (PrivSession.Options) -> PrivSession.Options = { it }) =
        PrivSession(proc, loop, opts(PrivSession.Options(provider = "su", lab = lab, startLine = startLine)), sink)

    /** 进程侧写一行，再让循环处理。 */
    private fun out(line: String) {
        proc.out(line)
        loop.runPending()
    }

    private fun running(s: PrivSession = session()): PrivSession {
        s.begin()
        out(FakeProcess.hello())
        out(FakeProcess.STARTED)
        assertEquals(PrivSession.Phase.RUNNING, s.currentPhase)
        return s
    }

    // ------------------------------------------------------------ 握手与启动

    @Test
    fun handshakeSendsTheStartLineAndRunsAfterStarted() {
        val s = session()
        s.begin()
        assertEquals(PrivSession.Phase.HANDSHAKE, s.currentPhase)
        assertTrue("hello 之前不能发任何命令", proc.written.isEmpty())

        out(FakeProcess.hello(pid = 777))
        assertEquals(listOf(startLine), proc.written)
        assertEquals(777, sink.hello!!.pid)
        assertEquals(PrivSession.Phase.STARTING, s.currentPhase)

        out(FakeProcess.STARTED)
        assertEquals(listOf(PrivSession.Phase.HANDSHAKE, PrivSession.Phase.STARTING, PrivSession.Phase.RUNNING), sink.phases)
        assertTrue(sink.ended.isEmpty())
    }

    @Test
    fun nonRootProcessIsRefusedKilledAndNeverGetsTheConfig() {
        val s = session()
        s.begin()
        out(FakeProcess.hello(uid = 2000))
        val end = sink.ended.single()
        assertEquals(PrivSession.End.Kind.REFUSED, end.kind)
        assertTrue(end.reason, end.reason.contains("uid=2000"))
        assertFalse("被拒绝的进程不重试", end.retryable)
        assertTrue("被拒绝的进程必须被强制结束", proc.destroyed >= 1)
        assertTrue("配置（含服务端地址与指纹）不能发给不可信的进程", proc.written.isEmpty())
        assertNull("被拒绝的 hello 不能当成可信身份上报", sink.hello)
    }

    @Test
    fun protocolMismatchIsRefused() {
        session().begin()
        out(FakeProcess.hello(proto = 2))
        assertEquals(PrivSession.End.Kind.REFUSED, sink.ended.single().kind)
        assertTrue(proc.written.isEmpty())
    }

    @Test
    fun labModeAcceptsAnAppUidButNotAWrongProtocol() {
        val s = session(lab = true)
        s.begin()
        out(FakeProcess.hello(uid = 10186))
        assertEquals(PrivSession.Phase.STARTING, s.currentPhase)
        assertEquals(listOf(startLine), proc.written)
    }

    @Test
    fun noHelloWithinTimeoutFails() {
        val s = session()
        s.begin()
        loop.advance(9_999)
        assertTrue(sink.ended.isEmpty())
        loop.advance(2)
        val end = sink.ended.single()
        assertEquals(PrivSession.End.Kind.FAILED, end.kind)
        assertTrue(end.reason, end.reason.contains("hello"))
        assertTrue(end.retryable)
        assertTrue(proc.destroyed >= 1)
    }

    @Test
    fun noStartedWithinTimeoutFails() {
        val s = session()
        s.begin()
        out(FakeProcess.hello())
        loop.advance(20_001)
        assertTrue(sink.ended.single().reason.contains("started"))
    }

    @Test
    fun duplicateHelloIsIgnoredWithANotice() {
        session().begin()
        out(FakeProcess.hello())
        out(FakeProcess.hello(uid = 0))
        assertEquals(1, proc.written.size)
        assertTrue(sink.notices.any { it.contains("重复") })
    }

    // ------------------------------------------------------------ 运行：心跳、状态、日志

    @Test
    fun pingsEveryTwentySecondsWhileRunning() {
        running()
        proc.written.clear()
        loop.advance(19_999)
        assertTrue("20 秒之前不发心跳", proc.written.isEmpty())
        // 进程每收到一个 ping 回一个 pong：回应不断，就一直是每 20 秒一个，不会被判成卡住
        repeat(5) {
            loop.advance(if (it == 0) 1 else 20_000)
            out(FakeProcess.PONG)
        }
        assertEquals(List(5) { ExecProtocol.PING_LINE }, proc.written)
        assertTrue(sink.ended.isEmpty())
    }

    @Test
    fun noPingBeforeStartedBecauseTheLeaseOnlyStartsAfterStart() {
        session().begin()
        out(FakeProcess.hello())
        proc.written.clear()
        loop.advance(19_000)
        assertTrue(proc.written.isEmpty())
    }

    @Test
    fun statusAndLogEventsAreForwarded() {
        running()
        out(FakeProcess.status("online", ""","machine":"RM-3F9A""""))
        assertEquals("online", sink.statuses.last().state)
        assertEquals("RM-3F9A", sink.statuses.last().machine)
        out("""{"ev":"log","lines":["a","b"],"next":2}""")
        assertEquals(listOf("a", "b"), sink.logs)
        out("""{"ev":"log","lines":["c"],"next":9,"dropped":6}""")
        assertEquals(listOf("a", "b", "（日志环溢出，错过 6 行）", "c"), sink.logs)
    }

    @Test
    fun warnErrorAndUnreadableLinesBecomeNoticesWithoutEndingTheSession() {
        val s = running()
        out("""{"ev":"warn","msg":"w"}""")
        out("""{"ev":"error","msg":"e"}""")
        out("garbage")
        assertEquals(PrivSession.Phase.RUNNING, s.currentPhase)
        assertEquals(3, sink.notices.size)
        assertTrue(sink.notices[2].contains("读不懂"))
    }

    @Test
    fun unreadableNoticesAreRateLimited() {
        running()
        repeat(50) { out("garbage $it") }
        assertEquals(5, sink.notices.size)
    }

    @Test
    fun silenceBeyondTheLimitKillsAHungProcess() {
        running()
        // 每 5 秒来一个状态（正常心跳）：不算卡住
        repeat(12) {
            loop.advance(5_000)
            out(FakeProcess.status("online"))
        }
        assertTrue(sink.ended.isEmpty())
        // 之后什么都不来了：超过 45 秒无输出，下一个心跳检查就判定卡住
        loop.advance(46_000 + 20_000)
        val end = sink.ended.single()
        assertEquals(PrivSession.End.Kind.FAILED, end.kind)
        assertTrue(end.reason, end.reason.contains("没有任何输出"))
        assertTrue(proc.destroyed >= 1)
    }

    @Test
    fun failedPingWriteMeansThePipeIsGone() {
        running()
        proc.failWrites = true
        loop.advance(20_001)
        assertTrue(sink.ended.single().reason.contains("心跳"))
    }

    @Test
    fun stderrIsLoggedAndTheLastLinesJoinTheFailureReason() {
        running()
        proc.err("panic: boom")
        proc.err("goroutine 1 [running]")
        loop.runPending()
        assertTrue(sink.logs.contains("[stderr] panic: boom"))
        proc.exit(139)
        loop.runPending()
        val end = sink.ended.single()
        assertEquals(PrivSession.End.Kind.FAILED, end.kind)
        assertTrue(end.reason, end.reason.contains("退出码 139") && end.reason.contains("panic: boom"))
        assertTrue(end.retryable)
    }

    // ------------------------------------------------------------ 结束

    @Test
    fun byeLeaseIsRetryableButStartFailedIsNot() {
        running()
        out(FakeProcess.bye(ExecProtocol.REASON_LEASE, ExecProtocol.EXIT_LEASE))
        val lease = sink.ended.single()
        assertEquals(PrivSession.End.Kind.BYE, lease.kind)
        assertTrue(lease.retryable)
        assertTrue(lease.reason, lease.reason.contains("租约"))
    }

    @Test
    fun byeStartFailedAndProtocolAreNotRetryable() {
        for ((reason, code) in listOf(ExecProtocol.REASON_START_FAILED to 3, ExecProtocol.REASON_PROTOCOL to 3, "anything" to 3)) {
            val l = ManualLoop()
            val p = FakeProcess()
            val k = RecordingSink()
            val s = PrivSession(p, l, PrivSession.Options("su", false, startLine), k)
            s.begin()
            p.out(FakeProcess.hello())
            l.runPending()
            p.out(FakeProcess.bye(reason, code))
            l.runPending()
            assertFalse("$reason 不应重试", k.ended.single().retryable)
        }
    }

    @Test
    fun processExitWithoutByeIsAFailure() {
        running()
        proc.exit(1)
        loop.runPending()
        val end = sink.ended.single()
        assertEquals(PrivSession.End.Kind.FAILED, end.kind)
        assertTrue(end.reason.contains("意外退出"))
    }

    @Test
    fun endingCancelsEveryTimer() {
        running()
        out(FakeProcess.bye(ExecProtocol.REASON_LEASE, 2))
        assertEquals("结束后不能留下定时器（否则会在已结束的会话上误触发）", 0, loop.pending())
        loop.advance(600_000)
        assertEquals(1, sink.ended.size)
    }

    @Test
    fun linesAfterTheEndAreIgnored() {
        running()
        out(FakeProcess.bye(ExecProtocol.REASON_LEASE, 2))
        out(FakeProcess.status("online"))
        proc.exit(0)
        loop.runPending()
        assertEquals(1, sink.ended.size)
    }

    // ------------------------------------------------------------ 停止

    @Test
    fun gracefulStopSendsStopAndEndsOnBye() {
        val s = running()
        proc.written.clear()
        s.stop()
        assertEquals(listOf(ExecProtocol.STOP_LINE), proc.written)
        assertEquals(PrivSession.Phase.STOPPING, s.currentPhase)
        out("""{"ev":"bye","reason":"stop","code":0,"status":{"state":"stopped","exit":"已停止"}}""")
        val end = sink.ended.single()
        assertEquals(PrivSession.End.Kind.STOPPED, end.kind)
        assertFalse(end.retryable)
        assertEquals("stopped", end.status!!.state)
    }

    @Test
    fun stopStopsPinging() {
        val s = running()
        s.stop()
        proc.written.clear()
        loop.advance(11_000)
        assertTrue("停止中不再发心跳", proc.written.none { it == ExecProtocol.PING_LINE })
    }

    @Test
    fun stopThatIsNotAnsweredIsForcedAfterTheWait() {
        val s = running()
        s.stop()
        loop.advance(11_999)
        assertTrue(sink.ended.isEmpty())
        loop.advance(2)
        val end = sink.ended.single()
        assertEquals(PrivSession.End.Kind.STOPPED, end.kind)
        assertTrue(end.reason, end.reason.contains("强制"))
        assertTrue(proc.destroyed >= 1)
    }

    @Test
    fun stopWhileHandshakingEndsImmediately() {
        val s = session()
        s.begin()
        s.stop()
        assertEquals(PrivSession.End.Kind.STOPPED, sink.ended.single().kind)
        assertTrue(proc.written.isEmpty())
        assertEquals(0, loop.pending())
    }

    @Test
    fun stopIsIdempotent() {
        val s = running()
        s.stop()
        s.stop()
        assertEquals(1, proc.written.count { it == ExecProtocol.STOP_LINE })
        out(FakeProcess.bye(ExecProtocol.REASON_STOP, 0))
        s.stop()
        assertEquals(1, sink.ended.size)
    }

    @Test
    fun processExitDuringRequestedStopCountsAsStopped() {
        val s = running()
        s.stop()
        proc.exit(0)
        loop.runPending()
        assertEquals(PrivSession.End.Kind.STOPPED, sink.ended.single().kind)
    }

    @Test
    fun stopWithBrokenPipeDoesNotWait() {
        val s = running()
        proc.failWrites = true
        s.stop()
        assertEquals(PrivSession.End.Kind.STOPPED, sink.ended.single().kind)
        assertEquals(0, loop.pending())
    }

    @Test
    fun describeByeNamesTheReasonInChinese() {
        val text = PrivSession.describeBye(ExecEvent.Bye("lease", 2, null))
        assertTrue(text, text.contains("租约到期") && text.contains("退出码 2"))
        assertNotNull(PrivSession.describeBye(ExecEvent.Bye("", 9, null)))
    }
}
