package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AgentStatusTest {
    private val machine = "RM-3F9A-C21B-7D40-E8A6"
    private val escapes = "服务端关闭连接 <code=1008> & \"quote\" \\ \uD83D\uDE00"
    private val exitText = "Agent 退出，退出码 2：--pin \"sha256:ab\" 无效"

    /** 与 Go 侧 contract_test.go 的 statusGoldenCases 一一对应；两边任何一边改了都会在这里或那里失败。 */
    private val expected = mapOf(
        "status_stopped_never.json" to AgentStatus(state = "stopped"),
        "status_starting.json" to AgentStatus(state = "starting", machine = machine, since = 1700000000000),
        "status_connecting.json" to AgentStatus(state = "connecting", machine = machine, since = 1700000001000),
        "status_pending.json" to AgentStatus(state = "pending", machine = machine, since = 1700000002000),
        "status_online.json" to AgentStatus(state = "online", machine = machine, since = 1700000003000),
        "status_retrying.json" to AgentStatus(
            state = "retrying",
            detail = "dial tcp 10.0.2.2:18793: connect: connection refused",
            retryMs = 8000,
            machine = machine,
            since = 1700000004000,
        ),
        "status_retrying_escapes.json" to AgentStatus(
            state = "retrying",
            detail = escapes,
            code = 1008,
            retryMs = 15000,
            machine = machine,
            since = 1700000005000,
        ),
        "status_stopping.json" to AgentStatus(state = "stopping", machine = machine, since = 1700000006000),
        "status_stopped_exit.json" to AgentStatus(
            state = "stopped",
            detail = exitText,
            machine = machine,
            since = 1700000007000,
            exit = exitText,
        ),
    )

    @Test
    fun everyFixtureTheGoLibraryProducesParsesToTheExpectedStatus() {
        for ((file, want) in expected) {
            assertEquals(file, want, AgentStatus.parse(Fixtures.text(file)))
        }
    }

    @Test
    fun noFixtureIsLeftUnchecked() {
        // Go 侧新增了样例而这里没有登记，就必须在这里补期望，不能悄悄漏掉
        assertEquals(expected.keys.sorted(), Fixtures.names("status_"))
    }

    @Test
    fun runningIsEverythingButStopped() {
        for ((file, st) in expected) {
            assertEquals(file, st.state != "stopped", st.running)
        }
        assertFalse(AgentStatus(state = AgentStatus.STOPPED).running)
        assertTrue(AgentStatus(state = AgentStatus.STOPPING).running)
    }

    @Test
    fun parseToleratesNewFieldsAndNesting() {
        val st = AgentStatus.parse("{\"state\":\"online\",\"since\":5,\"future\":{\"a\":[1,2,{\"b\":null}]},\"extra\":\"x\"}")
        assertEquals(AgentStatus(state = "online", since = 5), st)
    }

    @Test
    fun parseIgnoresFieldsOfTheWrongType() {
        val st = AgentStatus.parse("{\"state\":\"retrying\",\"detail\":5,\"code\":\"x\",\"retry_ms\":1.5,\"since\":\"later\",\"machine\":[1]}")
        assertEquals(AgentStatus(state = "retrying"), st)
    }

    @Test
    fun parseNeverThrowsAndSaysWhyItCouldNotRead() {
        for (text in listOf("", "not json", "[]", "null", "{}", "{\"state\":5}", "{\"state\":", "{\"detail\":\"x\"}")) {
            val st = AgentStatus.parse(text)
            assertEquals(text, "stopped", st.state)
            assertTrue(text, st.detail.startsWith("无法读取 Agent 状态"))
        }
    }
}
