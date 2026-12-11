package io.relaymesh.agent

import io.relaymesh.agent.KeepAlivePolicy.Input
import io.relaymesh.agent.KeepAlivePolicy.Native
import io.relaymesh.agent.KeepAlivePolicy.Priv
import io.relaymesh.agent.KeepAlivePolicy.State
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class KeepAlivePolicyTest {
    private val min = 60_000L
    private val t0 = 1_000_000_000L

    private val nativeUp = Native(wanted = true, configValid = true, libAvailable = true, running = true)
    private val nativeDown = nativeUp.copy(running = false)
    private val nativeOff = Native(wanted = false, configValid = true, libAvailable = true, running = false)
    private val privOff = Priv(enabled = false, needsUser = false, active = false)
    private val privDown = Priv(enabled = true, needsUser = false, active = false)

    private fun input(
        n: Native = nativeUp,
        p: Priv = privOff,
        state: State = State(),
        now: Long = t0,
        interactive: Boolean = false,
    ) = Input(nowMs = now, native = n, priv = p, state = state, interactive = interactive)

    @Test
    fun theBackoffLadderGrowsAndStopsAtOneHour() {
        assertEquals(0L, KeepAlivePolicy.backoffMs(0))
        assertEquals(1 * min, KeepAlivePolicy.backoffMs(1))
        assertEquals(5 * min, KeepAlivePolicy.backoffMs(2))
        assertEquals(15 * min, KeepAlivePolicy.backoffMs(3))
        assertEquals(30 * min, KeepAlivePolicy.backoffMs(4))
        assertEquals(60 * min, KeepAlivePolicy.backoffMs(5))
        assertEquals(60 * min, KeepAlivePolicy.backoffMs(50))
        assertEquals(0L, KeepAlivePolicy.backoffMs(-3))
    }

    @Test
    fun everythingHealthyDoesNothingAndClearsTheBackoff() {
        val p = KeepAlivePolicy.plan(input(state = State(failures = 4, lastAttemptMs = t0 - 5 * min)))
        assertFalse(p.acts)
        assertEquals(State(), p.state)
        assertEquals(KeepAlivePolicy.STEADY_MS, p.nextCheckMs)
    }

    @Test
    fun nothingIsStartedWhenTheUserNeverEnabledAnything() {
        val p = KeepAlivePolicy.plan(input(n = nativeOff, p = privOff))
        assertFalse(p.acts)
        assertEquals(KeepAlivePolicy.STEADY_MS, p.nextCheckMs)
    }

    @Test
    fun aDeadNativeHostThatTheUserWantsIsRestartedAndVerifiedSoon() {
        val p = KeepAlivePolicy.plan(input(n = nativeDown))
        assertTrue(p.startNative)
        assertFalse(p.startPriv)
        assertEquals(State(failures = 1, lastAttemptMs = t0), p.state)
        assertEquals(KeepAlivePolicy.VERIFY_MS, p.nextCheckMs)
    }

    @Test
    fun nativeIsLeftAloneWhenTheConfigIsInvalidOrTheLibraryIsMissing() {
        assertFalse(KeepAlivePolicy.plan(input(n = nativeDown.copy(configValid = false))).acts)
        assertFalse(KeepAlivePolicy.plan(input(n = nativeDown.copy(libAvailable = false))).acts)
    }

    @Test
    fun aPrivilegedHostThatIsEnabledButIdleIsStartedButBusyOrNeedsUserIsNot() {
        val p = KeepAlivePolicy.plan(input(n = nativeOff, p = privDown))
        assertTrue(p.startPriv)
        assertFalse(p.startNative)

        // 监督者在忙（探测 / 运行 / 等重试）：它自己会处理，不重复拉起
        assertFalse(KeepAlivePolicy.plan(input(n = nativeOff, p = privDown.copy(active = true))).acts)
        // 上次失败是要用户处理的（没装 su、被拒绝）：不自动重试，免得反复弹 root 授权框
        assertFalse(KeepAlivePolicy.plan(input(n = nativeOff, p = privDown.copy(needsUser = true))).acts)
    }

    @Test
    fun bothHostsAreStartedTogetherWhenBothAreDown() {
        val p = KeepAlivePolicy.plan(input(n = nativeDown, p = privDown))
        assertTrue(p.startNative)
        assertTrue(p.startPriv)
        assertEquals(1, p.state.failures)
    }

    @Test
    fun consecutiveFailuresBackOffAlongTheLadderAndReportHowLongToWait() {
        // 第 2 次失败之后要隔 5 分钟：2 分钟后巡检不动手，并告诉调用方还要等 3 分钟
        val st = State(failures = 2, lastAttemptMs = t0)
        val early = KeepAlivePolicy.plan(input(n = nativeDown, state = st, now = t0 + 2 * min))
        assertFalse(early.acts)
        assertEquals(st, early.state)
        assertEquals(3 * min, early.nextCheckMs)

        // 到点之后再拉起一次：失败计数 +1，下一次要隔 15 分钟
        val due = KeepAlivePolicy.plan(input(n = nativeDown, state = st, now = t0 + 5 * min))
        assertTrue(due.acts)
        assertEquals(State(failures = 3, lastAttemptMs = t0 + 5 * min), due.state)
        assertEquals(15 * min, due.nextCheckMs)
    }

    @Test
    fun aRecoveredHostResetsTheLadderSoTheNextOutageStartsFromTheShortWait() {
        val recovered = KeepAlivePolicy.plan(input(n = nativeUp, state = State(failures = 5, lastAttemptMs = t0)))
        assertEquals(State(), recovered.state)
        val again = KeepAlivePolicy.plan(input(n = nativeDown, state = recovered.state, now = t0 + 10))
        assertTrue(again.acts)
        assertEquals(1, again.state.failures)
    }

    @Test
    fun whenTheUserIsLookingAtTheAppTheBackoffDoesNotApplyButTheMinimumGapStill() {
        val st = State(failures = 5, lastAttemptMs = t0)
        val tooSoon = KeepAlivePolicy.plan(input(n = nativeDown, state = st, now = t0 + 5_000, interactive = true))
        assertFalse(tooSoon.acts)
        assertTrue(tooSoon.nextCheckMs >= KeepAlivePolicy.MIN_GAP_MS)

        val ok = KeepAlivePolicy.plan(input(n = nativeDown, state = st, now = t0 + KeepAlivePolicy.MIN_GAP_MS, interactive = true))
        assertTrue(ok.acts)
    }

    @Test
    fun afterAttemptTheSystemBlockedTheUserOpeningTheAppRetriesAtOnce() {
        // 被系统拒绝的那次什么都没启动：点了「点一下恢复」的通知打开 App，不该再干等 30 秒
        val blocked = State(failures = 1, lastAttemptMs = t0, lastBlocked = true)
        val now = t0 + 3_000
        assertTrue(KeepAlivePolicy.plan(input(n = nativeDown, state = blocked, now = now, interactive = true)).acts)
        // 后台的巡检仍按阶梯退避，不会因此变得频繁
        assertFalse(KeepAlivePolicy.plan(input(n = nativeDown, state = blocked, now = now, interactive = false)).acts)
        // 上一次是真的拉起过的（没被拒绝）：仍然要隔 MIN_GAP（防止反复切到前台时重复折腾）
        val started = blocked.copy(lastBlocked = false)
        assertFalse(KeepAlivePolicy.plan(input(n = nativeDown, state = started, now = now, interactive = true)).acts)
    }

    @Test
    fun aNewAttemptStartsWithTheBlockedFlagCleared() {
        // 标记由调用方在「这次又被拒绝」时重新写上；策略给出的新状态从未被拒绝开始
        val p = KeepAlivePolicy.plan(input(n = nativeDown, state = State(failures = 1, lastAttemptMs = t0 - 10 * min, lastBlocked = true)))
        assertTrue(p.acts)
        assertFalse(p.state.lastBlocked)
        assertEquals(2, p.state.failures)
    }

    @Test
    fun aClockThatWentBackwardsDoesNotFreezeTheKeepAlive() {
        // 开机后时间线重置 / 用户改了时间：上次拉起的时间比现在还晚，不能一直「退避中」
        val st = State(failures = 3, lastAttemptMs = t0 + 10 * min)
        val p = KeepAlivePolicy.plan(input(n = nativeDown, state = st, now = t0))
        assertTrue(p.acts)
    }

    @Test
    fun nextCheckIsNeverShorterThanTheMinimumGap() {
        val st = State(failures = 1, lastAttemptMs = t0)
        val p = KeepAlivePolicy.plan(input(n = nativeDown, state = st, now = t0 + min - 1_000))
        assertFalse(p.acts)
        assertTrue(p.nextCheckMs >= KeepAlivePolicy.MIN_GAP_MS)
    }

    @Test
    fun theReasonSaysWhyNothingHappened() {
        assertTrue(KeepAlivePolicy.plan(input(n = nativeOff, p = privOff)).why.contains("未启用"))
        assertTrue(KeepAlivePolicy.plan(input(n = nativeDown.copy(configValid = false))).why.contains("配置无效"))
        assertTrue(KeepAlivePolicy.plan(input(n = nativeOff, p = privDown.copy(needsUser = true))).why.contains("需要用户处理"))
        val backoff = KeepAlivePolicy.plan(input(n = nativeDown, state = State(failures = 2, lastAttemptMs = t0), now = t0 + 1_000))
        assertTrue(backoff.why.contains("退避"))
    }
}
