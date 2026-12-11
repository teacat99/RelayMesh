package io.relaymesh.agent

import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.util.TimeZone

/** 进程退出记录的文字化（#428）：把系统给的数字讲成人话——「被谁结束的」是排查后台保活最需要的证据。 */
class ExitTextTest {
    private var saved: TimeZone = TimeZone.getDefault()

    @Before
    fun pinTimeZone() {
        saved = TimeZone.getDefault()
        TimeZone.setDefault(TimeZone.getTimeZone("UTC"))
    }

    @After
    fun restoreTimeZone() {
        TimeZone.setDefault(saved)
    }

    // 2026-12-10 09:30:15 UTC
    private val t = 1_796_895_015_000L

    private fun rec(
        reason: Int = 2,
        importance: Int = 125,
        status: Int = 0,
        rssKb: Long = 0,
        description: String = "",
    ) = ExitText.Record(t, 4242, "io.relaymesh.agent", reason, status, importance, description, rssKb)

    @Test
    fun reasonsAreNamedInPlainChinese() {
        assertEquals("进程自己退出", ExitText.reasonName(1))
        assertTrue(ExitText.reasonName(2).startsWith("被信号结束"))
        assertEquals("内存不足被系统结束", ExitText.reasonName(3))
        assertEquals("Java 崩溃", ExitText.reasonName(4))
        assertEquals("原生代码崩溃", ExitText.reasonName(5))
        assertEquals("无响应（ANR）", ExitText.reasonName(6))
        assertTrue(ExitText.reasonName(10).startsWith("用户请求结束"))
        assertEquals("用户在系统里停止了应用", ExitText.reasonName(11))
        assertEquals("应用被更新", ExitText.reasonName(16))
    }

    @Test
    fun unknownReasonsAreSaidSo() {
        assertEquals("未知原因", ExitText.reasonName(0))
        assertEquals("未知原因", ExitText.reasonName(99))
        assertEquals("未知原因", ExitText.reasonName(-1))
    }

    @Test
    fun importanceFollowsThePublicConstants() {
        // IMPORTANCE_FOREGROUND=100, FOREGROUND_SERVICE=125, TOP_SLEEPING=150, VISIBLE=200, PERCEPTIBLE=230, SERVICE=300, CANT_SAVE_STATE=350, CACHED=400, GONE=1000
        assertEquals("前台", ExitText.importanceName(100))
        assertEquals("前台服务", ExitText.importanceName(125))
        assertEquals("顶部休眠", ExitText.importanceName(150))
        assertEquals("可见", ExitText.importanceName(200))
        assertEquals("可感知", ExitText.importanceName(230))
        assertEquals("后台服务", ExitText.importanceName(300))
        assertEquals("后台（不能保存状态）", ExitText.importanceName(350))
        assertEquals("缓存（后台）", ExitText.importanceName(400))
        assertEquals("已退出", ExitText.importanceName(1000))
    }

    @Test
    fun importanceBoundariesFallIntoTheNextBucketJustAbove() {
        assertEquals("前台服务", ExitText.importanceName(101))
        assertEquals("顶部休眠", ExitText.importanceName(126))
        assertEquals("可见", ExitText.importanceName(151))
        assertEquals("可感知", ExitText.importanceName(201))
        assertEquals("后台服务", ExitText.importanceName(231))
        assertEquals("后台（不能保存状态）", ExitText.importanceName(301))
        assertEquals("缓存（后台）", ExitText.importanceName(351))
        assertEquals("已退出", ExitText.importanceName(401))
    }

    @Test
    fun lineSaysWhoWhenAndHowImportantTheProcessWas() {
        val s = ExitText.line(rec(reason = 3, importance = 400))
        assertEquals(
            "12-10 09:30:15 进程 io.relaymesh.agent（pid 4242）：内存不足被系统结束（3）；结束时的重要性：缓存（后台）（400）",
            s,
        )
    }

    @Test
    fun optionalPartsOnlyAppearWhenTheyCarryInformation() {
        val bare = ExitText.line(rec())
        assertFalse(bare, bare.contains("状态码"))
        assertFalse(bare, bare.contains("内存"))
        assertFalse(bare, bare.contains("说明"))

        val full = ExitText.line(rec(status = 9, rssKb = 123_456, description = "  vendor killed  "))
        assertTrue(full, full.contains("；状态码 9"))
        assertTrue(full, full.contains("；内存 120 MB"))
        assertTrue(full, full.endsWith("；说明：vendor killed"))
    }

    @Test
    fun aLongDescriptionIsCut() {
        val s = ExitText.line(rec(description = "d".repeat(500)))
        assertTrue(s, s.endsWith("；说明：" + "d".repeat(160)))
    }
}

/** 诊断区的文字（#428 / #427）：状态讲清楚、时间讲成「几分钟前」、不写任何秘密。 */
class DiagTextTest {
    private val now = 1_800_000_000_000L

    private fun input(
        battery: Boolean = true,
        notifications: Boolean = true,
        nativeWanted: Boolean = true,
        nativeState: String = "在线",
        privEnabled: Boolean = false,
        privPhase: String = "未运行",
        privNeedsUser: Boolean = false,
        ka: DiagText.KeepAliveInfo = DiagText.KeepAliveInfo(),
    ) = DiagText.Input(
        nowMs = now,
        appVersion = "dev-20261210-abc1234",
        libVersion = "v2.2.0",
        device = "Android 14（API 34）vivo V2301A",
        batteryUnrestricted = battery,
        notificationsEnabled = notifications,
        nativeWanted = nativeWanted,
        nativeState = nativeState,
        privEnabled = privEnabled,
        privPhase = privPhase,
        privNeedsUser = privNeedsUser,
        keepAlive = ka,
    )

    // ------------------------------------------------------------ 时间

    @Test
    fun agoIsReadableAtEveryScale() {
        assertEquals("从未", DiagText.ago(now, 0))
        assertEquals("从未", DiagText.ago(now, -5))
        assertEquals("刚刚", DiagText.ago(now, now - 3_000))
        assertEquals("30 秒前", DiagText.ago(now, now - 30_000))
        assertEquals("5 分钟前", DiagText.ago(now, now - 5 * 60_000))
        assertEquals("3 小时前", DiagText.ago(now, now - 3 * 3_600_000L))
        assertEquals("2 天前", DiagText.ago(now, now - 2 * 86_400_000L))
    }

    @Test
    fun aClockSetBackwardsReadsAsJustNow() {
        assertEquals("刚刚", DiagText.ago(now, now + 60_000))
    }

    @Test
    fun untilExplainsAnOverdueTimer() {
        assertEquals("没有排定", DiagText.until(now, 0))
        assertEquals("约 20 秒后", DiagText.until(now, now + 20_000))
        assertEquals("约 12 分钟后", DiagText.until(now, now + 12 * 60_000))
        assertEquals("约 2 小时后", DiagText.until(now, now + 2 * 3_600_000L))
        assertTrue(DiagText.until(now, now - 1).contains("推迟"))
    }

    // ------------------------------------------------------------ 摘要

    @Test
    fun healthySummaryNamesBothHostsAndTheLastTick() {
        val s = DiagText.summary(
            input(
                ka = DiagText.KeepAliveInfo(
                    ticks = 12,
                    lastTickMs = now - 5 * 60_000,
                    lastSource = "定时任务",
                    lastWhy = "Native 运行中；特权未启用",
                    nextCheckMs = now + 10 * 60_000,
                ),
            ),
        )
        assertTrue(s, s.contains("应用 dev-20261210-abc1234 · 原生库 v2.2.0"))
        assertTrue(s, s.contains("设备 Android 14（API 34）vivo V2301A"))
        assertTrue(s, s.contains("电池优化：不受限制"))
        assertTrue(s, s.contains("通知：已允许"))
        assertTrue(s, s.contains("普通连接：已启用 · 在线"))
        assertTrue(s, s.contains("特权主机：未启用 · 未运行"))
        assertTrue(s, s.contains("共 12 次；上次 5 分钟前（定时任务）：Native 运行中；特权未启用"))
        assertTrue(s, s.contains("下一次 约 10 分钟后"))
        assertFalse("没有拦截记录就不提", s.contains("拦住"))
        assertFalse("没有连续失败就不提", s.contains("连续"))
    }

    @Test
    fun restrictedBatteryAndClosedNotificationsAreCalledOut() {
        val s = DiagText.summary(input(battery = false, notifications = false))
        assertTrue(s, s.contains("电池优化：受限制"))
        assertTrue(s, s.contains("加入电池优化白名单"))
        assertTrue(s, s.contains("通知：已关闭"))
    }

    @Test
    fun aBlockedBackgroundStartIsShownWithItsReason() {
        val s = DiagText.summary(
            input(
                ka = DiagText.KeepAliveInfo(
                    ticks = 3,
                    lastTickMs = now - 60_000,
                    lastSource = "闹钟",
                    lastWhy = "拉起 Native（连续第 2 次）",
                    failures = 2,
                    nextCheckMs = now + 5 * 60_000,
                    blockedCount = 2,
                    blockedAtMs = now - 2 * 60_000,
                    blockedWhy = "Native：ForegroundServiceStartNotAllowedException：startForegroundService() not allowed",
                ),
            ),
        )
        assertTrue(s, s.contains("连续 2 次需要拉起"))
        assertTrue(s, s.contains("系统拦住过后台拉起 2 次；最近一次 2 分钟前：Native：ForegroundServiceStartNotAllowedException"))
    }

    @Test
    fun privNeedsUserIsExplainedOnlyWhenEnabled() {
        val on = DiagText.summary(input(privEnabled = true, privPhase = "不可用", privNeedsUser = true))
        assertTrue(on, on.contains("特权主机：已启用 · 不可用 · 上次失败需要你处理"))
        val off = DiagText.summary(input(privEnabled = false, privNeedsUser = true))
        assertFalse(off, off.contains("需要你处理"))
    }

    @Test
    fun neverTickedYetSaysSoAndWhenTheFirstOneIsDue() {
        val s = DiagText.summary(input(ka = DiagText.KeepAliveInfo(nextCheckMs = now + 15 * 60_000)))
        assertTrue(s, s.contains("后台巡检：这个进程还没有巡检过（下一次 约 15 分钟后）"))
    }

    @Test
    fun missingTickFieldsAreFilledWithPlaceholders() {
        val s = DiagText.summary(input(ka = DiagText.KeepAliveInfo(ticks = 1, lastTickMs = now - 1_000)))
        assertTrue(s, s.contains("（未知来源）：无结论"))
        assertTrue(s, s.contains("下一次 没有排定"))
    }

    // ------------------------------------------------------------ 退出记录与复制全文

    @Test
    fun exitSectionDistinguishesUnsupportedFromEmpty() {
        assertTrue(DiagText.exitSection(false, emptyList()).contains("低于 11"))
        assertTrue(DiagText.exitSection(true, emptyList()).contains("还没有"))
        assertEquals("a\nb", DiagText.exitSection(true, listOf("a", "b")))
    }

    @Test
    fun fullTextHasThreeSectionsAndTheLogTail() {
        val s = DiagText.full(input(), true, listOf("12-10 09:30:15 进程 x"), "12-10 09:30:16.000 I/App: 进程启动")
        assertTrue(s, s.startsWith("=== RelayMesh Android 诊断信息（"))
        assertTrue(s, s.contains("=== 进程退出记录（新 → 旧）===\n12-10 09:30:15 进程 x"))
        assertTrue(s, s.contains("=== 设备日志（旧 → 新）===\n12-10 09:30:16.000 I/App: 进程启动"))
        assertTrue(s, s.contains("普通连接：已启用"))
    }

    @Test
    fun anEmptyLogIsMarkedEmptyInTheCopy() {
        val s = DiagText.full(input(), false, emptyList(), "  \n")
        assertTrue(s, s.contains("=== 设备日志（旧 → 新）===\n（空）"))
        assertTrue(s, s.contains("低于 11"))
    }

    @Test
    fun theCopyNeverContainsConnectionDetails() {
        // 诊断信息会被贴到聊天里：输入里本来就没有地址、指纹、令牌，输出里也不应出现这些字样
        val s = DiagText.full(input(), true, emptyList(), "")
        for (word in listOf("https://", "http://", "sha256", "指纹", "token", "password", "口令")) {
            assertFalse("不应出现：$word", s.contains(word, ignoreCase = true))
        }
    }
}
