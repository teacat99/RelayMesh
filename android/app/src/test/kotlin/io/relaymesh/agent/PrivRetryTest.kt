package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Test
import java.io.IOException

/**
 * 失败的分类（#428）：不可用 / 失败时，「过一阵子自动再试」有没有意义——要用户处理的（没有 su、被拒绝、配置不对、不是 root）归 [PrivRetry.USER]，
 * 保活不在后台反复重试（免得一次次弹出 root 管理器的授权框）；多半暂时的（探测出错或超时、落地出错、连续异常退出、拉起不了）归 [PrivRetry.LATER]，
 * 保活按退避阶梯隔一阵子再拉起；其余阶段恒为 [PrivRetry.NONE]，不会残留上一次失败的结论。
 */
class PrivRetryTest {
    private val loop = ManualLoop()
    private val channel = FakeChannel()
    private var lander = FakeLander(LandResult.Ready("/data/local/tmp/relaymesh-su/bin/v/agentexec", "copied"))
    private var startLineResult: () -> String = { START }

    private val sup by lazy {
        PrivSupervisor(PrivHost(channel, lander, PrivPaths.forProvider("su")), loop, InlineWorker, { startLineResult() }, onChange = { })
    }

    private fun go(boot: Boolean = false) {
        sup.start(boot)
        loop.runPending()
    }

    private fun phase() = sup.snapshot.phase

    private fun retry() = sup.snapshot.retry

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

    // ------------------------------------------------------------ 要用户处理

    @Test
    fun noSuNeedsTheUser() {
        channel.probeResult = ProbeResult.NotInstalled
        go()
        assertEquals(PrivPhase.UNAVAILABLE, phase())
        assertEquals(PrivRetry.USER, retry())
    }

    @Test
    fun deniedRootNeedsTheUser() {
        channel.probeResult = ProbeResult.Denied("用户拒绝")
        go()
        assertEquals(PrivPhase.UNAVAILABLE, phase())
        assertEquals(PrivRetry.USER, retry())
    }

    @Test
    fun invalidConfigNeedsTheUser() {
        startLineResult = { throw IllegalStateException("配置不完整：服务端地址为空") }
        go()
        assertEquals(PrivPhase.FAILED, phase())
        assertEquals(PrivRetry.USER, retry())
    }

    @Test
    fun unsafeExecutablePathNeedsTheUser() {
        lander = FakeLander(LandResult.Ready("/data/local/tmp/a b/agentexec"))
        go()
        assertEquals(PrivPhase.FAILED, phase())
        assertEquals(PrivRetry.USER, retry())
    }

    @Test
    fun aHostThatIsNotRootNeedsTheUser() {
        go()
        channel.spawned.single().out(FakeProcess.hello(uid = 2000))
        loop.runPending()
        assertEquals(PrivPhase.FAILED, phase())
        assertEquals(PrivRetry.USER, retry())
    }

    @Test
    fun aHostThatCannotStartNeedsTheUser() {
        go()
        val p = channel.spawned.single()
        p.out(FakeProcess.hello())
        loop.runPending()
        p.out("""{"ev":"error","msg":"配置不是合法的 JSON"}""")
        p.out(FakeProcess.bye(ExecProtocol.REASON_START_FAILED, 3))
        loop.runPending()
        assertEquals(PrivPhase.FAILED, phase())
        assertEquals(PrivRetry.USER, retry())
    }

    // ------------------------------------------------------------ 多半暂时的

    @Test
    fun aProbeErrorOrTimeoutIsWorthRetryingLater() {
        channel.probeResult = ProbeResult.Failed("等待 su 授权超过 30 秒")
        go()
        assertEquals(PrivPhase.UNAVAILABLE, phase())
        assertEquals(PrivRetry.LATER, retry())
    }

    @Test
    fun aFailedLandingIsWorthRetryingLater() {
        lander = FakeLander(LandResult.Failed("复制后校验失败（摘要不一致）"))
        go()
        assertEquals(PrivPhase.FAILED, phase())
        assertEquals(PrivRetry.LATER, retry())
    }

    @Test
    fun givingUpAfterSpawnErrorsIsWorthRetryingLater() {
        channel.spawnError = IOException("su: broken pipe")
        go()
        for (ms in listOf(5_000L, 15_000L, 45_000L)) {
            assertEquals(PrivPhase.RETRY_WAIT, phase())
            loop.advance(ms)
            loop.runPending()
        }
        assertEquals(PrivPhase.FAILED, phase())
        assertEquals(PrivRetry.LATER, retry())
    }

    @Test
    fun quickCrashesThatExhaustTheRetriesAreWorthRetryingLater() {
        var p = toRunning()
        for (delay in listOf(5_000L, 15_000L, 45_000L)) {
            p.exit(1)
            loop.runPending()
            assertEquals(PrivPhase.RETRY_WAIT, phase())
            loop.advance(delay)
            loop.runPending()
            p = channel.spawned.last()
            p.out(FakeProcess.hello())
            loop.runPending()
            p.out(FakeProcess.STARTED)
            loop.runPending()
        }
        p.exit(1)
        loop.runPending()
        assertEquals(PrivPhase.FAILED, phase())
        assertEquals(PrivRetry.LATER, retry())
    }

    // ------------------------------------------------------------ 不残留

    @Test
    fun otherPhasesNeverCarryAFailureVerdict() {
        assertEquals(PrivRetry.NONE, retry())
        val p = toRunning()
        assertEquals(PrivRetry.NONE, retry())
        p.exit(139)
        loop.runPending()
        assertEquals(PrivPhase.RETRY_WAIT, phase())
        assertEquals("等重试时还不算失败", PrivRetry.NONE, retry())
    }

    @Test
    fun startingAgainClearsTheOldVerdict() {
        channel.probeResult = ProbeResult.NotInstalled
        go()
        assertEquals(PrivRetry.USER, retry())

        // 用户装好了 su、重新点「启用」：新一轮从探测开始，旧的结论不能留着
        channel.probeResult = ProbeResult.Available(0)
        go()
        assertEquals(PrivPhase.STARTING, phase())
        assertEquals(PrivRetry.NONE, retry())
    }

    @Test
    fun theNewVerdictReplacesTheOldOne() {
        // 监督者在第一次使用时才创建，落地结果要在那之前编排好：第一轮停在探测，第二轮才走到落地
        lander = FakeLander(LandResult.Failed("磁盘满"))
        channel.probeResult = ProbeResult.NotInstalled
        go()
        assertEquals(PrivRetry.USER, retry())

        channel.probeResult = ProbeResult.Available(0)
        go()
        assertEquals(PrivPhase.FAILED, phase())
        assertEquals("这次是落地失败，不再是上一次的「要用户处理」", PrivRetry.LATER, retry())
    }

    private companion object {
        private val START = ExecProtocol.startLine("""{"server":"https://a.example.com","provider":"su"}""")
    }
}
