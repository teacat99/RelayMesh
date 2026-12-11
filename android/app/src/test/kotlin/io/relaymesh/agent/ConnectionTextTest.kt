package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ConnectionTextTest {
    private val hex = "3f9ac21b7d40e8a6".repeat(4)
    private val pin = "sha256:$hex"
    private val ticket = "AbCdEf0123456789"

    @Test
    fun theWebCardLineGivesServerAndPin() {
        val r = ConnectionText.parse("--server https://192.168.1.20:18776 --pin $pin")
        assertEquals("https://192.168.1.20:18776", r.server)
        assertEquals(listOf(pin), r.pins)
        assertFalse(r.insecure)
        assertTrue(r.problems.isEmpty())
        assertTrue(r.found)
    }

    @Test
    fun aWholeInstallCommandYieldsOnlyWhatThePhoneNeedsAndNeverTheTicket() {
        val text = """
            curl -fsSL 'https://hub.example.com:18776/i/$ticket/install.sh' | sudo sh -s -- \
              --server https://hub.example.com:18776 \
              --pin $pin --ssh-allow 10.0.0.0/8 --auto-upgrade silent
        """.trimIndent()
        val r = ConnectionText.parse(text)
        assertEquals("https://hub.example.com:18776", r.server)
        assertEquals(listOf(pin), r.pins)
        assertFalse(r.insecure)
        assertTrue(r.problems.toString(), r.problems.isEmpty())
        // 票据只在被忽略的部分：结果的任何地方都不能出现
        assertFalse(r.toString().contains(ticket))
    }

    @Test
    fun equalsSignAndQuotedForms() {
        val a = ConnectionText.parse("--server=https://a.example.com:1 --pin=$pin")
        assertEquals("https://a.example.com:1", a.server)
        assertEquals(listOf(pin), a.pins)
        val b = ConnectionText.parse("--server 'https://a.example.com:1' --pin \"$pin\"")
        assertEquals("https://a.example.com:1", b.server)
        assertEquals(listOf(pin), b.pins)
    }

    @Test
    fun pinsAreNormalizedDedupedAndKeepTheirOrder() {
        val other = "sha256:" + "00112233445566778899aabbccddeeff".repeat(2)
        val colonStyle = hex.chunked(2).joinToString(":").uppercase()
        val r = ConnectionText.parse("--pin $hex --pin $other --pin $pin --pin $colonStyle")
        assertEquals(listOf(pin, other), r.pins)
        assertTrue(r.problems.isEmpty())
        assertNull(r.server)
        assertTrue(r.found) // 只有指纹也算找到了内容：服务端地址可以手填
    }

    @Test
    fun insecureCleartextCommand() {
        val r = ConnectionText.parse("--server http://10.0.2.2:18793 --insecure")
        assertEquals("http://10.0.2.2:18793", r.server)
        assertTrue(r.insecure)
        assertTrue(r.pins.isEmpty())
        assertTrue(r.problems.isEmpty())
    }

    @Test
    fun aBareAddressIsTakenAsTheServer() {
        assertEquals("https://hub.example.com:18776", ConnectionText.parse("  https://hub.example.com:18776\n").server)
        assertEquals("hub.example.com:18776", ConnectionText.parse("hub.example.com:18776").server)
    }

    @Test
    fun aBareTicketUrlIsRefusedNotStored() {
        val r = ConnectionText.parse("https://hub.example.com:18776/i/$ticket/install.sh")
        assertNull(r.server)
        assertFalse(r.found)
        assertTrue(r.problems.toString(), r.problems.single().contains("票据"))
        assertFalse(r.toString().contains(ticket))
    }

    @Test
    fun aTicketUrlGivenAsServerIsRefusedButTheRestIsKept() {
        val r = ConnectionText.parse("--server https://hub.example.com:18776/i/$ticket/ --pin $pin")
        assertNull(r.server)
        assertEquals(listOf(pin), r.pins)
        assertTrue(r.found)
        assertTrue(r.problems.single().contains("票据"))
        assertFalse(r.toString().contains(ticket))
    }

    @Test
    fun textWithoutAnythingUsefulSaysSo() {
        // 单独一个以 - 开头的词（--help、-x）不是地址，也不能被当成「缺值的 --server」
        for (text in listOf("", "   \n ", "hello world", "curl -fsSL https://example.com | sh", "--help", "-x")) {
            val r = ConnectionText.parse(text)
            assertFalse(text, r.found)
            assertEquals(text, listOf("没有在这段文字里找到 --server 服务端地址"), r.problems)
        }
    }

    @Test
    fun missingValuesAreReportedAndDoNotSwallowTheNextOption() {
        val a = ConnectionText.parse("--server")
        assertTrue(a.problems.single().contains("--server 后面没有地址"))
        val b = ConnectionText.parse("--server --insecure")
        assertTrue(b.insecure)
        assertTrue(b.problems.single().contains("--server 后面没有地址"))
        val c = ConnectionText.parse("--pin")
        assertTrue(c.problems.single().contains("--pin 后面没有指纹"))
        val d = ConnectionText.parse("--pin --insecure --server https://a.example.com")
        assertTrue(d.insecure)
        assertEquals("https://a.example.com", d.server)
        assertTrue(d.problems.single().contains("--pin 后面没有指纹"))
    }

    @Test
    fun anInsecureFlagAloneIsStillSomethingToFill() {
        // 只有 --insecure（没有地址）：界面仍要勾上它，也不该提示「没找到服务端地址」（地址是另一个输入框的事）
        val r = ConnectionText.parse("--insecure")
        assertTrue(r.found)
        assertTrue(r.insecure)
        assertNull(r.server)
        assertTrue(r.problems.toString(), r.problems.isEmpty())
    }

    @Test
    fun aQuotedAddressWithStraySpacesIsTrimmed() {
        val r = ConnectionText.parse("--server ' https://a.example.com '")
        assertEquals("https://a.example.com", r.server)
        assertTrue(r.problems.isEmpty())
    }

    @Test
    fun pinsKeepTheOrderTheyWerePasted() {
        val pins = listOf("f", "e", "d", "c", "b", "a", "9", "8").map { "sha256:" + it.repeat(64) }
        val r = ConnectionText.parse(pins.joinToString(" ") { "--pin $it" })
        assertEquals(pins, r.pins)
    }

    @Test
    fun anEmptyValueCountsAsMissingToo() {
        // 带等号却什么都没写（--server= / --pin=），或者贴了一对空引号：都是「缺值」，不能当成「地址 / 指纹格式不对」
        for (text in listOf("--server=", "--server ''", "--server \"\"")) {
            val r = ConnectionText.parse(text)
            assertNull(text, r.server)
            assertEquals(text, listOf("--server 后面没有地址"), r.problems)
        }
        for (text in listOf("--pin=", "--pin ''", "--pin \"\"")) {
            val r = ConnectionText.parse("--server https://a.example.com $text")
            assertEquals(text, "https://a.example.com", r.server)
            assertTrue(text, r.pins.isEmpty())
            assertEquals(text, listOf("--pin 后面没有指纹"), r.problems)
        }
    }

    @Test
    fun aBadPinIsReportedButTheServerIsKept() {
        val r = ConnectionText.parse("--server https://a.example.com --pin sha256:ab")
        assertEquals("https://a.example.com", r.server)
        assertTrue(r.pins.isEmpty())
        assertTrue(r.problems.single().contains("证书指纹格式不对"))
    }

    @Test
    fun tokenizeHandlesQuotesEmptyWordsAndLineContinuations() {
        assertEquals(listOf("a", "", "b c", "d"), ConnectionText.tokenize("a '' \"b c\" \\\n d"))
        assertEquals(listOf("--x", "y"), ConnectionText.tokenize("--x\ty\n"))
        assertTrue(ConnectionText.tokenize("  \n\t ").isEmpty())
        // 引号没有闭合：到结尾为止都算这个词，不抛异常
        assertEquals(listOf("--server", "https://a b"), ConnectionText.tokenize("--server 'https://a b"))
    }

    @Test
    fun theResultKeepsOnlyTheFourParsedFieldsNeverTheOriginalText() {
        // 粘贴来的原文可能含安装票据：结果类型里不能有地方保存它（以后加字段要先过这个测试）
        val fields = ConnectionText.Result::class.java.declaredFields.map { it.name }.toSet()
        assertEquals(setOf("server", "pins", "insecure", "problems"), fields)
    }
}
