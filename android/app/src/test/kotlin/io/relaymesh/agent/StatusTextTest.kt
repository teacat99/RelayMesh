package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class StatusTextTest {
    private fun st(state: String, detail: String = "", retryMs: Long = 0, machine: String = "", since: Long = 0, exit: String = "") =
        AgentStatus(state = state, detail = detail, retryMs = retryMs, machine = machine, since = since, exit = exit)

    @Test
    fun titleCoversEveryStateAndEchoesUnknownOnes() {
        val want = mapOf(
            "stopped" to "未运行",
            "starting" to "正在启动",
            "connecting" to "正在连接服务端",
            "pending" to "已连上，等待启用",
            "online" to "在线",
            "retrying" to "连接失败，正在重试",
            "stopping" to "正在停止",
        )
        for ((state, title) in want) assertEquals(state, title, StatusText.title(st(state)))
        // 以后库加了新状态，界面至少如实显示它的名字，而不是空白
        assertEquals("paused", StatusText.title(st("paused")))
    }

    @Test
    fun pendingTellsTheAdminToCompareTheMachineCode() {
        val d = StatusText.detail(st("pending", machine = "RM-1"), 0)
        assertTrue(d, d.contains("机器码") && d.contains("启用"))
    }

    @Test
    fun onlineShowsHowLongItHasBeenUp() {
        assertEquals("已持续 2 分钟", StatusText.detail(st("online", since = 1_000_000), 1_125_000L))
        assertEquals("", StatusText.detail(st("online", since = 0), 5_000L))
    }

    @Test
    fun retryingCountsDownAndRoundsUp() {
        val s = st("retrying", detail = "连接被拒绝", retryMs = 8000, since = 10_000)
        assertEquals("连接被拒绝（约 6 秒后重试）", StatusText.detail(s, 12_500))
        assertEquals("连接被拒绝（约 8 秒后重试）", StatusText.detail(s, 10_000))
        assertEquals("连接被拒绝（约 1 秒后重试）", StatusText.detail(s, 17_999))
        // 已到点：不再显示倒计时
        assertEquals("连接被拒绝", StatusText.detail(s, 18_000))
        assertEquals("连接被拒绝", StatusText.detail(s, 99_000))
        assertEquals("原因未知（约 8 秒后重试）", StatusText.detail(st("retrying", retryMs = 8000, since = 10_000), 10_000))
    }

    @Test
    fun stoppedShowsWhyTheLastRunEnded() {
        assertEquals("退出码 2", StatusText.detail(st("stopped", detail = "旧的", exit = "退出码 2"), 0))
        assertEquals("无法读取 Agent 状态：x", StatusText.detail(st("stopped", detail = "无法读取 Agent 状态：x"), 0))
        assertEquals("", StatusText.detail(st("stopped"), 0))
        for (s in listOf("starting", "connecting", "stopping")) assertEquals(s, "", StatusText.detail(st(s), 0))
    }

    @Test
    fun retryLeftMsIsZeroUnlessWaitingForARetry() {
        assertEquals(5_500L, StatusText.retryLeftMs(st("retrying", retryMs = 8000, since = 10_000), 12_500L))
        assertEquals(0L, StatusText.retryLeftMs(st("retrying", retryMs = 8000, since = 10_000), 18_000L))
        // 早就过点了：剩余时间是 0，不是负数
        assertEquals(0L, StatusText.retryLeftMs(st("retrying", retryMs = 8000, since = 10_000), 25_000L))
        // 没有给出重试间隔（0）就不倒数——哪怕手机时钟比「开始时刻」还早（时钟被调过），也不会算出一个正数
        assertEquals(0L, StatusText.retryLeftMs(st("retrying", retryMs = 0, since = 10_000), 10_000L))
        assertEquals(0L, StatusText.retryLeftMs(st("retrying", retryMs = 0, since = 10_000), 4_000L))
        // 开始时刻是 0 表示「不知道」：不倒数（现在时刻取得很小，边界才分得出来）
        assertEquals(0L, StatusText.retryLeftMs(st("retrying", retryMs = 8000, since = 0), 10_000L))
        assertEquals(0L, StatusText.retryLeftMs(st("retrying", retryMs = 8000, since = 0), 1_000L))
        assertEquals(0L, StatusText.retryLeftMs(st("online", retryMs = 8000, since = 10_000), 10_000L))
    }

    @Test
    fun notificationNeverContainsAnythingThatChangesEverySecond() {
        // 通知文字相同就不会重发通知：在线时无论持续多久都是同一句
        assertEquals(StatusText.notification(st("online", since = 1)), StatusText.notification(st("online", since = 999_999)))
        assertEquals("在线", StatusText.notification(st("online", since = 1)))
        // 重试中的倒计时同样不进通知
        val a = StatusText.notification(st("retrying", detail = "拒绝", retryMs = 8000, since = 1_000))
        val b = StatusText.notification(st("retrying", detail = "拒绝", retryMs = 8000, since = 2_000))
        assertEquals(a, b)
        assertFalse(a.contains("秒后"))
    }

    @Test
    fun notificationCarriesWhatTheUserNeedsToAct() {
        assertEquals("已连上，等待在 Web 上启用 · 机器码 RM-3F9A", StatusText.notification(st("pending", machine = "RM-3F9A")))
        assertEquals("已连上，等待在 Web 上启用", StatusText.notification(st("pending")))
        assertEquals("连接失败，正在重试：连接被拒绝", StatusText.notification(st("retrying", detail = "连接被拒绝")))
        assertEquals("连接失败，正在重试", StatusText.notification(st("retrying")))
        assertEquals("已停止", StatusText.notification(st("stopped")))
        assertEquals("Agent 退出，退出码 2", StatusText.notification(st("stopped", exit = "Agent 退出，退出码 2")))
        assertEquals("正在启动", StatusText.notification(st("starting")))
        assertEquals("正在停止", StatusText.notification(st("stopping")))
    }

    @Test
    fun notificationTruncatesLongRetryReasons() {
        val long = "x".repeat(300)
        val n = StatusText.notification(st("retrying", detail = long))
        assertEquals("连接失败，正在重试：" + "x".repeat(80), n)
    }

    @Test
    fun elapsedUsesTheLargestUsefulUnits() {
        val cases = listOf(
            -5_000L to "0 秒",
            0L to "0 秒",
            45_000L to "45 秒",
            59_999L to "59 秒",
            60_000L to "1 分钟",
            3_599_000L to "59 分钟",
            3_600_000L to "1 小时",
            7_500_000L to "2 小时 5 分钟",
            86_399_000L to "23 小时 59 分钟",
            86_400_000L to "1 天",
            90_000_000L to "1 天 1 小时",
            3 * 86_400_000L + 4 * 3_600_000L to "3 天 4 小时",
        )
        for ((ms, text) in cases) assertEquals("$ms ms", text, StatusText.elapsed(ms))
    }
}
