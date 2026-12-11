package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

class PrivConfigTest {
    private val pin = "sha256:" + "3f9ac21b7d40e8a6".repeat(4)
    private val paths = PrivPaths.forProvider("su")
    private val base = AgentSettings(server = "http://10.0.2.2:18793", pins = listOf(pin), insecure = true, noRecord = true, maxSessions = 2)

    private fun line(
        b: AgentSettings = base,
        priv: PrivSettings = PrivSettings(),
        name: String = "小明的 \"Pixel\" \uD83D\uDE00",
    ) = PrivConfig.startLine(b, priv, paths, name, "Android 14 (API 34)", PrivProvider.SU)

    @Suppress("UNCHECKED_CAST")
    private fun config(line: String): Map<String, Any?> = JsonLite.parseObject(line)["config"] as Map<String, Any?>

    @Test
    fun startLineMatchesTheGoldenCommandTheGoHostAccepts() {
        assertEquals(JsonLite.parseObject(Fixtures.text("exec_cmd_start_su.json")), JsonLite.parseObject(line()))
    }

    @Test
    fun modelExecIsDeniedByDefaultAndOnlyAnExplicitOptInLiftsIt() {
        assertEquals(true, config(line())["deny_model_exec"])
        assertFalse(config(line(priv = PrivSettings(allowModelExec = true))).containsKey("deny_model_exec"))
    }

    @Test
    fun theNativeDenySwitchStillWinsOverThePrivilegedOptIn() {
        val cfg = config(line(b = base.copy(denyModelExec = true), priv = PrivSettings(allowModelExec = true)))
        assertEquals("更保守的一方说了算", true, cfg["deny_model_exec"])
    }

    @Test
    fun dataLivesInThePrivilegedHostsOwnDirectoryNotTheAppsAndNeverWritesALogFile() {
        val cfg = config(line())
        assertEquals("/data/local/tmp/relaymesh-su/agent", cfg["data_dir"])
        assertEquals("/data/local/tmp/relaymesh-su/agent/home", cfg["home_dir"])
        assertEquals("/data/local/tmp/relaymesh-su/agent/tmp", cfg["tmp_dir"])
        assertFalse("日志经协议回到 App，不写文件", cfg.containsKey("log_file"))
        assertEquals("su", cfg["provider"])
    }

    @Test
    fun shellOnlyPreferencesNeverReachTheHost() {
        val keys = config(line(b = base.copy(startOnBoot = true, wanted = true))).keys
        assertFalse(keys.any { it.contains("boot") || it.contains("wanted") || it.contains("enabled") })
    }

    @Test
    fun invalidConnectionSettingsAreRefusedWithAChineseReason() {
        for (bad in listOf(base.copy(server = ""), base.copy(server = "http://a.example.com", insecure = false), base.copy(pins = listOf("nonsense")), base.copy(maxSessions = 99))) {
            try {
                line(b = bad)
                fail("应拒绝：$bad")
            } catch (e: IllegalStateException) {
                assertTrue(e.message, e.message!!.startsWith("配置不完整："))
            }
        }
    }

    @Test
    fun hostNameCarriesTheRootSuffixSoTheAdminCanTellTheTwoIdentitiesApart() {
        assertEquals("Pixel 7 (root)", PrivConfig.hostName("Pixel 7"))
    }

    @Test
    fun theExecutableIsLaunchedWithTheProviderFlag() {
        val host = PrivHost(FakeChannel(), FakeLander(LandResult.Failed("x")), paths)
        assertEquals("exec '/data/local/tmp/relaymesh-su/bin/v1/agentexec' --provider su", host.spawnCommand("/data/local/tmp/relaymesh-su/bin/v1/agentexec"))
    }
}
