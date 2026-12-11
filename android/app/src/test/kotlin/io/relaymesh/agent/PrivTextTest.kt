package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class PrivTextTest {
    private fun snap(phase: PrivPhase, detail: String = "", status: AgentStatus? = null) = PrivSnapshot(phase = phase, detail = detail, status = status)

    @Test
    fun everyPhaseHasATitle() {
        for (p in PrivPhase.values()) assertTrue("$p", PrivText.title(snap(p)).isNotEmpty())
    }

    @Test
    fun runningTitleFollowsTheAgentStatus() {
        assertEquals("在线（root）", PrivText.title(snap(PrivPhase.RUNNING, status = AgentStatus(AgentStatus.ONLINE))))
        assertEquals("已连上，等待启用", PrivText.title(snap(PrivPhase.RUNNING, status = AgentStatus(AgentStatus.PENDING))))
        assertEquals("连接失败，正在重试", PrivText.title(snap(PrivPhase.RUNNING, status = AgentStatus(AgentStatus.RETRYING))))
        assertEquals("已启动", PrivText.title(snap(PrivPhase.RUNNING)))
    }

    @Test
    fun detailForRunningComesFromTheAgentStatusOthersFromTheSnapshot() {
        val online = AgentStatus(AgentStatus.ONLINE, since = 1_000)
        assertEquals("已持续 5 秒", PrivText.detail(snap(PrivPhase.RUNNING, "ignored", online), wallNowMs = 6_000))
        assertEquals("没有 su", PrivText.detail(snap(PrivPhase.UNAVAILABLE, "没有 su"), wallNowMs = 0))
        assertEquals("", PrivText.detail(snap(PrivPhase.RUNNING), wallNowMs = 0))
    }

    @Test
    fun notificationNeverContainsPerSecondChangingText() {
        val online = AgentStatus(AgentStatus.ONLINE, since = 1_000)
        assertEquals(PrivText.notification(snap(PrivPhase.RUNNING, status = online)), PrivText.notification(snap(PrivPhase.RUNNING, status = online.copy(since = 9_999))))
        assertFalse(PrivText.notification(snap(PrivPhase.RUNNING, status = online)).contains("已持续"))
        assertTrue(PrivText.notification(snap(PrivPhase.RUNNING, status = online)).startsWith("特权宿主："))
    }

    @Test
    fun unavailableNotificationNamesTheReasonButIsBounded() {
        val text = PrivText.notification(snap(PrivPhase.UNAVAILABLE, "x".repeat(500)))
        assertTrue(text.contains("不可用"))
        assertTrue(text.length < 120)
    }

    @Test
    fun pendingNotificationCarriesTheMachineCodeSoTheAdminCanVerifyIt() {
        val st = AgentStatus(AgentStatus.PENDING, machine = "RM-3F9A-C21B-7D40-E8A6")
        assertTrue(PrivText.notification(snap(PrivPhase.RUNNING, status = st)).contains("RM-3F9A-C21B-7D40-E8A6"))
    }

    @Test
    fun activeMeansTheServiceMustStayAlive() {
        for (p in listOf(PrivPhase.PROBING, PrivPhase.LANDING, PrivPhase.STARTING, PrivPhase.RUNNING, PrivPhase.RETRY_WAIT, PrivPhase.STOPPING)) assertTrue("$p", p.active)
        for (p in listOf(PrivPhase.OFF, PrivPhase.UNAVAILABLE, PrivPhase.FAILED)) assertFalse("$p", p.active)
    }
}
