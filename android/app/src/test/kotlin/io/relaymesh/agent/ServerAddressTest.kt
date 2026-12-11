package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ServerAddressTest {
    private fun ok(raw: String): ServerAddress.Parsed {
        val r = ServerAddress.check(raw)
        assertNull("不应报错：$raw → ${r.error}", r.error)
        return r.parsed ?: throw AssertionError("没有解析结果：$raw")
    }

    private fun bad(raw: String): String {
        val r = ServerAddress.check(raw)
        assertNull("应当拒绝：$raw", r.parsed)
        return r.error ?: throw AssertionError("拒绝了但没有说明：$raw")
    }

    @Test
    fun acceptsTheUsualHttpsForms() {
        assertEquals(ServerAddress.Parsed("https", "192.168.1.20", 18776, ""), ok("https://192.168.1.20:18776"))
        assertEquals(ServerAddress.Parsed("https", "relay.example.com", null, ""), ok("https://relay.example.com"))
        assertEquals(ServerAddress.Parsed("wss", "relay.example.com", 443, ""), ok("wss://relay.example.com:443"))
    }

    @Test
    fun aMissingSchemeMeansHttpsJustLikeTheLibrary() {
        assertEquals(ServerAddress.Parsed("https", "192.168.1.20", 18776, ""), ok("192.168.1.20:18776"))
        assertEquals(ServerAddress.Parsed("https", "relay.example.com", null, ""), ok("relay.example.com"))
    }

    @Test
    fun trimsWhitespaceLowercasesTheSchemeButKeepsHostAndPath() {
        val p = ok("  HTTPS://Relay.Example.com/prefix  ")
        assertEquals("https", p.scheme)
        assertEquals("Relay.Example.com", p.host)
        assertEquals("/prefix", p.path)
    }

    @Test
    fun understandsIpv6Literals() {
        assertEquals(ServerAddress.Parsed("https", "::1", 18776, ""), ok("[::1]:18776"))
        assertEquals(ServerAddress.Parsed("https", "fe80::1", null, ""), ok("https://[fe80::1]"))
    }

    @Test
    fun cleartextIsFlaggedSoTheUiCanDemandInsecure() {
        assertTrue(ok("http://10.0.2.2:18793").cleartext)
        assertTrue(ok("ws://10.0.2.2:18793").cleartext)
        assertFalse(ok("https://10.0.2.2:18793").cleartext)
        assertFalse(ok("wss://10.0.2.2:18793").cleartext)
    }

    @Test
    fun hostNamesWithUnderscoresAndQueriesAreLeftToTheLibrary() {
        assertEquals("my_server.local", ok("my_server.local:1234").host)
        assertEquals("?x=1", ok("https://relay.example.com?x=1").path)
    }

    @Test
    fun onlyTheInstallTicketPrefixIsRefusedNotEveryPathThatStartsWithI() {
        assertEquals("/index", ok("https://relay.example.com:18776/index").path)
        assertEquals("/i", ok("https://relay.example.com:18776/i").path)
        assertTrue(bad("https://relay.example.com:18776/i/x").contains("票据"))
    }

    @Test
    fun anUnparsableAddressIsEchoedUpTo60CharactersAndThenCut() {
        val r60 = "1http://" + "a".repeat(52) // 恰好 60 个字符：原样回显
        val r61 = "1http://" + "a".repeat(53) // 61 个字符：只回显前 60 个再加省略号
        assertTrue(bad(r60).endsWith("：$r60"))
        assertTrue(bad(r61).endsWith("：" + r61.take(60) + "…"))
    }

    @Test
    fun aPortTextOfMoreThanFiveCharactersIsRefusedEvenWithLeadingZeros() {
        assertEquals(80, ok("https://relay.example.com:00080").port)
        assertTrue(bad("https://relay.example.com:000080").contains("端口"))
        // 超长的数字串不能让 toInt 抛异常
        assertTrue(bad("https://relay.example.com:99999999999999999999").contains("端口"))
    }

    @Test
    fun rejectsWhatCannotBeAServerAddress() {
        for (raw in listOf(
            "", "   ", "ftp://host", "ssh://host", "https://", "https:///path", "https://ho st",
            "https://host:0", "https://host:65536", "https://host:123456", "https://host:abc", "https://host:",
            "https://[::1", "https://[::1]x", "https://a:b:c", "1http://host",
        )) {
            assertFalse("应当有说明：$raw", bad(raw).isEmpty())
        }
    }

    @Test
    fun errorsAreSpecificEnoughToActOn() {
        assertTrue(bad("").contains("请填写"))
        assertTrue(bad("ftp://host").contains("不支持的协议"))
        assertTrue(bad("https://host:99999").contains("端口"))
        assertTrue(bad("https://[::1").contains("方括号"))
        assertTrue(bad("https://a:b:c").contains("IPv6"))
    }

    @Test
    fun credentialsInTheAddressAreRefusedWithoutEchoingThem() {
        val msg = bad("https://admin:hunter2@relay.example.com")
        assertTrue(msg.contains("账号或密码"))
        assertFalse(msg.contains("hunter2"))
        assertFalse(msg.contains("admin"))
    }

    @Test
    fun anInstallTicketUrlIsNotAServerAddress() {
        val msg = bad("https://relay.example.com:18776/i/AbCdEf0123456789/install.sh")
        assertTrue(msg.contains("票据"))
        // 提示里不回显票据本身
        assertFalse(msg.contains("AbCdEf0123456789"))
    }
}

class PinsTest {
    private val hex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    private val want = "sha256:$hex"

    private fun colons(s: String, sep: String) = s.chunked(2).joinToString(sep)

    @Test
    fun normalizesEveryNotationTheGoSideAccepts() {
        val inputs = listOf(
            hex,
            want,
            "SHA256:" + hex.uppercase(),
            "  $hex  ",
            colons(hex, ":"),
            "sha256:" + colons(hex, ":"),
            colons(hex.uppercase(), ":"),
            colons(hex, "-"),
            colons(hex, " "),
        )
        for (raw in inputs) assertEquals(raw, want, Pins.normalize(raw))
    }

    @Test
    fun rejectsWhatTheGoSideRejects() {
        val inputs = listOf("", "sha256:", "abc", hex.take(62), hex + "00", "zz".repeat(32), "sha256:sha256:$hex", "md5:$hex")
        for (raw in inputs) assertNull(raw, Pins.normalize(raw))
    }

    @Test
    fun resultAlwaysHasTheCanonicalShape() {
        val p = Pins.normalize(colons(hex.uppercase(), ":"))
        assertNotNull(p)
        assertTrue(Regex("^sha256:[0-9a-f]{64}$").matches(p!!))
    }
}
