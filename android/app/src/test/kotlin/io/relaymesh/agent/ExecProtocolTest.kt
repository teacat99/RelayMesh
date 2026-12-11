package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** exec 协议 v1 的 Kotlin 一侧：与 Go 共用 internal/agent/mobile/testdata/exec_*.json 做契约测试。 */
class ExecProtocolTest {
    private fun event(name: String) = ExecProtocol.parseEvent(Fixtures.text(name))

    // ------------------------------------------------------------ 与 Go 的契约：进程 → App

    @Test
    fun helloFixture() {
        assertEquals(ExecEvent.Hello(proto = 1, version = "v2.2.0-dev-20261204-demo", rev = "9cbd7ba1483a", provider = "su", uid = 0, pid = 4242), event("exec_event_hello.json"))
    }

    @Test
    fun startedAndPongFixtures() {
        assertEquals(ExecEvent.Started, event("exec_event_started.json"))
        assertEquals(ExecEvent.Pong, event("exec_event_pong.json"))
    }

    @Test
    fun statusFixtureCarriesTheSameObjectTheNativeLibraryReports() {
        val e = event("exec_event_status_online.json") as ExecEvent.StatusEvent
        assertEquals(AgentStatus(state = "online", machine = "RM-3F9A-C21B-7D40-E8A6", since = 1700000003000), e.status)
        // 与 AgentStatus.parse 对同一份 JSON 的读法一致：嵌在事件里的就是同一个契约对象
        assertEquals(AgentStatus.parse(Fixtures.text("status_online.json")).state, e.status.state)
    }

    @Test
    fun logFixtureKeepsEscapesQuotesAndEmoji() {
        val e = event("exec_event_log.json") as ExecEvent.Log
        assertEquals(listOf("agent 已连上", "服务端关闭连接 <code=1008> & \"quote\" \\ \uD83D\uDE00"), e.lines)
        assertEquals(42L, e.next)
        assertEquals(3L, e.dropped)
    }

    @Test
    fun warnAndErrorFixtures() {
        assertEquals(ExecEvent.Warn("不认识的命令 \"dance\"（已忽略）"), event("exec_event_warn.json"))
        assertEquals(ExecEvent.Error("配置不是合法的 JSON: json: unknown field \"bogus\""), event("exec_event_error.json"))
    }

    @Test
    fun byeFixturesIncludingExitCodeZero() {
        val stop = event("exec_event_bye_stop.json") as ExecEvent.Bye
        assertEquals("stop", stop.reason)
        assertEquals(0, stop.code) // 退出码 0 在 JSON 里是显式写出的，不能被当成「没有」
        assertEquals("stopped", stop.status!!.state)
        assertEquals("已停止", stop.status!!.exit)

        val failed = event("exec_event_bye_start_failed.json") as ExecEvent.Bye
        assertEquals(ExecProtocol.REASON_START_FAILED, failed.reason)
        assertEquals(ExecProtocol.EXIT_FAILED, failed.code)
        assertNull(failed.status)
    }

    @Test
    fun everyGoEventFixtureIsReadable() {
        val names = Fixtures.names("exec_event_")
        assertTrue("至少要有 9 个 Go 事件样例，实际 ${names.size}：样例没进测试资源？", names.size >= 9)
        for (n in names) {
            val e = event(n)
            assertFalse("$n 被当成读不懂的行：$e", e is ExecEvent.Unreadable)
        }
    }

    // ------------------------------------------------------------ 与 Go 的契约：App → 进程

    @Test
    fun pingAndStopLinesMatchTheGoldenCommands() {
        assertEquals(JsonLite.parseObject(Fixtures.text("exec_cmd_ping.json")), JsonLite.parseObject(ExecProtocol.PING_LINE))
        assertEquals(JsonLite.parseObject(Fixtures.text("exec_cmd_stop.json")), JsonLite.parseObject(ExecProtocol.STOP_LINE))
    }

    @Test
    fun startLineNestsTheConfigObject() {
        val line = ExecProtocol.startLine("""{"server":"https://a.example.com","provider":"su"}""")
        val m = JsonLite.parseObject(line)
        assertEquals("start", m["cmd"])
        @Suppress("UNCHECKED_CAST")
        val config = m["config"] as Map<String, Any?>
        assertEquals("https://a.example.com", config["server"])
        assertFalse("命令必须是单行（一行一个 JSON）", line.contains('\n'))
    }

    // ------------------------------------------------------------ 读不懂的行不会让通道崩

    @Test
    fun garbageIsReportedNotThrown() {
        val bad = listOf(
            "", "not json", "[]", "{}", """{"ev":42}""", """{"ev":"dance"}""",
            """{"ev":"hello","proto":1}""", // 缺 uid：不能当成 root（uid 0）
            """{"ev":"status"}""", """{"ev":"status","status":{}}""",
            """{"ev":"log","lines":[1,2]}""", """{"ev":"hello","proto":1,"uid":99999999999}""",
        )
        for (line in bad) {
            val e = ExecProtocol.parseEvent(line)
            assertTrue("「$line」应是读不懂的行，实际 $e", e is ExecEvent.Unreadable)
            assertEquals(line, (e as ExecEvent.Unreadable).raw)
            assertTrue(e.why.isNotEmpty())
        }
    }

    @Test
    fun byeWithoutCodeCountsAsFailureNotAsCleanStop() {
        val e = ExecProtocol.parseEvent("""{"ev":"bye","reason":"stop"}""") as ExecEvent.Bye
        assertEquals(ExecProtocol.EXIT_FAILED, e.code)
    }

    @Test
    fun logWithoutLinesIsEmptyNotAnError() {
        assertEquals(ExecEvent.Log(emptyList(), 0, 0), ExecProtocol.parseEvent("""{"ev":"log"}"""))
    }

    // ------------------------------------------------------------ hello 的信任检查

    private fun hello(proto: Int = 1, provider: String = "su", uid: Int = 0) = ExecEvent.Hello(proto, "v", "r", provider, uid, 1)

    @Test
    fun rootSuHostIsAccepted() {
        assertNull(hello().check(PrivProvider.SU))
    }

    @Test
    fun nonRootSuHostIsRefusedAndTheReasonNamesTheUid() {
        val why = hello(uid = 2000).check(PrivProvider.SU)
        assertNotNull(why)
        assertTrue(why!!, why.contains("uid=2000") && why.contains("不是 root"))
        assertNotNull(hello(uid = 10186).check(PrivProvider.SU))
    }

    @Test
    fun protocolMismatchIsRefusedEvenForLab() {
        assertNotNull(hello(proto = 2).check(PrivProvider.SU))
        assertNotNull(hello(proto = 0).check(PrivProvider.SU, lab = true))
    }

    @Test
    fun providerMismatchIsRefused() {
        assertNotNull(hello(provider = "shizuku").check(PrivProvider.SU))
        assertNotNull(hello(provider = "").check(PrivProvider.SU, lab = true))
    }

    @Test
    fun labModeOnlyRelaxesTheRootRequirement() {
        assertNull(hello(uid = 10186).check(PrivProvider.SU, lab = true))
        assertNotNull(hello(uid = 10186).check(PrivProvider.SU, lab = false))
    }

    @Test
    fun shizukuHostIsNotRequiredToBeRoot() {
        // Shizuku 的 shell 身份 uid 是 2000：将来的 Shizuku 通道不能套用 root 要求（这里先把规则钉住）
        assertNull(hello(provider = "shizuku", uid = 2000).check(PrivProvider.SHIZUKU))
    }
}
