package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AgentSettingsTest {
    private val pin1 = "sha256:" + "3f9ac21b7d40e8a6".repeat(4)
    private val pin2Openssl = "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF"

    private val env = RuntimeEnv(
        dataDir = "/data/user/0/io.relaymesh.agent/files/agent",
        homeDir = "/data/user/0/io.relaymesh.agent/files/agent/home",
        tmpDir = "/data/user/0/io.relaymesh.agent/cache/tmp",
        logFile = "/data/user/0/io.relaymesh.agent/files/agent/agent.log",
        deviceLogFile = "/data/user/0/io.relaymesh.agent/files/logs/device.log",
        deviceName = "Pixel 7",
        deviceInfo = "Android 14 (API 34)",
    )

    private fun parsed(json: String) = JsonLite.parseObject(json)

    // ------------------------------------------------------------ 与 Go 的契约

    @Test
    fun minimalSettingsProduceTheGoldenConfigTheGoLibraryAccepts() {
        val settings = AgentSettings(server = "  https://relay.example.com  ")
        assertEquals(parsed(Fixtures.text("config_kotlin_minimal.json")), parsed(settings.toNativeJson(env)))
    }

    @Test
    fun fullSettingsProduceTheGoldenConfigTheGoLibraryAccepts() {
        val settings = AgentSettings(
            server = "http://10.0.2.2:18793",
            // 同一个指纹的三种写法 + 另一个 OpenSSL 写法的指纹：必须规范化并去重
            pins = listOf(pin1, "SHA256:" + "3F9AC21B7D40E8A6".repeat(4), "3f9ac21b7d40e8a6".repeat(4), pin2Openssl),
            insecure = true,
            denyModelExec = true,
            noRecord = true,
            noSshGateway = true,
            maxSessions = 2,
        )
        val named = env.copy(deviceName = "小明的 \"Pixel\" \uD83D\uDE00")
        assertEquals(parsed(Fixtures.text("config_kotlin_full.json")), parsed(settings.toNativeJson(named)))
    }

    @Test
    fun shellOnlyPreferencesNeverReachTheLibrary() {
        val json = parsed(AgentSettings(server = "https://a.example.com", startOnBoot = true, wanted = true).toNativeJson(env))
        assertFalse(json.keys.any { it.contains("boot") || it.contains("wanted") })
        assertEquals(parsed(Fixtures.text("config_kotlin_minimal.json")).keys - setOf("server"), json.keys - setOf("server"))
    }

    @Test
    fun falseSwitchesAndEmptyListsAreOmitted() {
        val keys = parsed(AgentSettings(server = "https://a.example.com").toNativeJson(env)).keys
        for (k in listOf("pins", "insecure", "deny_model_exec", "no_record", "no_ssh_gateway")) assertFalse(k, keys.contains(k))
    }

    @Test
    fun emptyDeviceFieldsAndLogFilesAreOmittedSoTheLibraryUsesItsDefaults() {
        val keys = parsed(AgentSettings(server = "https://a.example.com").toNativeJson(env.copy(deviceName = "", deviceInfo = "", logFile = "", deviceLogFile = ""))).keys
        for (k in listOf("device_name", "device_info", "log_file", "device_log_file")) assertFalse(k, keys.contains(k))
        assertTrue(keys.containsAll(listOf("server", "data_dir", "home_dir", "tmp_dir", "max_sessions", "provider")))
    }

    // ------------------------------------------------------------ 预检

    @Test
    fun defaultsAreConservative() {
        val s = AgentSettings()
        assertEquals(4, s.maxSessions)
        assertFalse(s.insecure || s.denyModelExec || s.noRecord || s.noSshGateway || s.startOnBoot || s.wanted)
        assertTrue(s.pins.isEmpty())
    }

    @Test
    fun aGoodConfigurationHasNoProblems() {
        assertTrue(AgentSettings(server = "https://relay.example.com:18776", pins = listOf(pin1)).validate().isEmpty())
        assertTrue(AgentSettings(server = "relay.example.com").validate().isEmpty())
        assertTrue(AgentSettings(server = "http://10.0.2.2:18793", insecure = true).validate().isEmpty())
    }

    @Test
    fun anEmptyOrBrokenServerIsReported() {
        assertTrue(AgentSettings(server = "").validate().single().contains("请填写"))
        assertTrue(AgentSettings(server = "ftp://x").validate().single().contains("不支持的协议"))
    }

    @Test
    fun cleartextNeedsTheExplicitSwitch() {
        val problems = AgentSettings(server = "http://10.0.2.2:18793").validate()
        assertTrue(problems.single().contains("允许明文连接"))
        assertTrue(AgentSettings(server = "ws://10.0.2.2:18793").validate().single().contains("允许明文连接"))
    }

    @Test
    fun aBadPinIsReportedWithoutTheWholeValue() {
        val long = "z".repeat(100)
        val problems = AgentSettings(server = "https://a.example.com", pins = listOf("sha256:ab", long)).validate()
        assertEquals(2, problems.size)
        assertTrue(problems.all { it.contains("证书指纹格式不对") })
        assertFalse(problems[1].contains(long)) // 过长的输入只截取开头
    }

    @Test
    fun theBadPinHintIsCutExactlyAfter24Characters() {
        // 恰好 24 个字符原样显示；25 个字符显示前 24 个再加省略号
        val p24 = "q".repeat(24)
        val p25 = "q".repeat(25)
        val problems = AgentSettings(server = "https://a.example.com", pins = listOf(p24, p25)).validate()
        assertEquals(2, problems.size)
        assertTrue(problems[0], problems[0].endsWith("：$p24"))
        assertTrue(problems[1], problems[1].endsWith("：$p24…"))
    }

    @Test
    fun theSessionLimitHasBounds() {
        assertTrue(AgentSettings(server = "https://a.example.com", maxSessions = 0).validate().single().contains("1–32"))
        assertTrue(AgentSettings(server = "https://a.example.com", maxSessions = 33).validate().single().contains("1–32"))
        assertTrue(AgentSettings(server = "https://a.example.com", maxSessions = 1).validate().isEmpty())
        assertTrue(AgentSettings(server = "https://a.example.com", maxSessions = 32).validate().isEmpty())
    }

    @Test
    fun problemsAccumulate() {
        val problems = AgentSettings(server = "", pins = listOf("x"), maxSessions = 99).validate()
        assertEquals(3, problems.size)
    }
}
