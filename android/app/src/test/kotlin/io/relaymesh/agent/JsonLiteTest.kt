package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class JsonLiteTest {
    @Test
    fun quoteEscapesWhatJsonRequires() {
        assertEquals("\"a\\\"b\\\\c\"", JsonLite.quote("a\"b\\c"))
        assertEquals("\"x\\ny\\rz\\t\\b\\f\"", JsonLite.quote("x\ny\rz\t\b\u000c"))
        assertEquals("\"\\u0001\\u001f\"", JsonLite.quote("\u0001\u001f"))
        // 中文与 emoji（代理对）原样放行：JSON 允许，Go 也按 UTF-8 解码
        assertEquals("\"小明 \uD83D\uDE00\"", JsonLite.quote("小明 \uD83D\uDE00"))
    }

    @Test
    fun stringifyKeepsOrderAndSupportsTheContractTypes() {
        val s = JsonLite.stringify(
            listOf("a" to "x", "b" to true, "c" to 7, "d" to 8_000_000_000L, "e" to listOf("p", "q"), "f" to null),
        )
        assertEquals("{\"a\":\"x\",\"b\":true,\"c\":7,\"d\":8000000000,\"e\":[\"p\",\"q\"],\"f\":null}", s)
        assertEquals("{}", JsonLite.stringify(emptyList()))
    }

    @Test
    fun stringifyRejectsUnsupportedValues() {
        assertThrows(IllegalArgumentException::class.java) { JsonLite.stringify(listOf("x" to 1.5)) }
        assertThrows(IllegalArgumentException::class.java) { JsonLite.stringify(listOf("x" to listOf(1))) }
    }

    @Test
    fun parseHandlesNestingAndTypes() {
        val m = JsonLite.parseObject(" { \"s\" : \"v\", \"n\": -12, \"f\": 1.5, \"e\": 1e3, \"t\": true, \"z\": null, \"a\": [1, \"x\", [true]], \"o\": {\"k\": {}} } ")
        assertEquals("v", m["s"])
        assertEquals(-12L, m["n"])
        assertEquals(1.5, m["f"])
        assertEquals(1000.0, m["e"])
        assertEquals(true, m["t"])
        assertTrue(m.containsKey("z"))
        assertNull(m["z"])
        assertEquals(listOf(1L, "x", listOf(true)), m["a"])
        assertEquals(mapOf("k" to emptyMap<String, Any?>()), m["o"])
    }

    @Test
    fun parseUnescapesWhatGoWrites() {
        // Go 的 encoding/json 会把 < > & 写成 \u003c \u003e \u0026
        assertEquals("<code=1> & \"q\" \\ /", JsonLite.parseObject("{\"d\":\"\\u003ccode=1\\u003e \\u0026 \\\"q\\\" \\\\ \\/\"}")["d"])
        // 代理对按两个 \u 写出，拼回来必须是一个合法的 emoji
        assertEquals("\uD83D\uDE00", JsonLite.parseObject("{\"d\":\"\\ud83d\\ude00\"}")["d"])
        assertEquals("\n\r\t\b\u000c", JsonLite.parseObject("{\"d\":\"\\n\\r\\t\\b\\f\"}")["d"])
    }

    @Test
    fun parseNumbersPickLongOrDouble() {
        assertEquals(0L, JsonLite.parse("0"))
        assertEquals(1700000000000L, JsonLite.parse("1700000000000"))
        assertEquals(Long.MAX_VALUE, JsonLite.parse("9223372036854775807"))
        // 放不进 Long 的整数退化为 Double，而不是抛异常
        assertTrue(JsonLite.parse("9223372036854775808") is Double)
        assertEquals(-0.5, JsonLite.parse("-0.5"))
    }

    @Test
    fun parseRejectsMalformedInput() {
        val bad = listOf(
            "", "{", "{\"a\"}", "{\"a\":}", "{\"a\":1,}", "[1,]", "{\"a\":1} x", "01", "-", "1.", "1e", "\"abc", "\"\\x\"",
            "\"\\u12\"", "\"\\u+123\"", "\"tab\there\"", "tru", "{'a':1}", "{a:1}", "[1 2]",
        )
        for (text in bad) {
            assertThrows("应当拒绝：$text", IllegalArgumentException::class.java) { JsonLite.parse(text) }
        }
        assertThrows(IllegalArgumentException::class.java) { JsonLite.parseObject("[1]") }
    }

    @Test
    fun parseCapsNestingDepth() {
        val deep = "[".repeat(100) + "]".repeat(100)
        assertThrows(IllegalArgumentException::class.java) { JsonLite.parse(deep) }
        val ok = "[".repeat(10) + "]".repeat(10)
        assertFalse(JsonLite.parse(ok) == null)
        // 边界：最里面一层在深度 32（共 33 层）还能解析，再深一层（34 层）就拒绝
        assertFalse(JsonLite.parse("[".repeat(33) + "]".repeat(33)) == null)
        assertThrows(IllegalArgumentException::class.java) { JsonLite.parse("[".repeat(34) + "]".repeat(34)) }
    }

    @Test
    fun parseSkipsEveryKindOfJsonWhitespace() {
        // JSON 的空白是空格、制表符、回车、换行四种；各出现在每一个可以有空白的位置
        val ws = " \t\r\n"
        val m = JsonLite.parseObject("$ws{$ws\"a\"$ws:$ws[$ws" + "1$ws,$ws" + "2$ws]$ws}$ws")
        assertEquals(listOf(1L, 2L), m["a"])
        for (c in listOf(" ", "\t", "\r", "\n")) {
            assertEquals(listOf(1L), JsonLite.parseObject("{${c}\"a\"${c}:${c}[${c}1${c}]${c}}")["a"])
        }
    }

    @Test
    fun roundTripKeepsHardStrings() {
        val hard = "设备 \"A\\B\" <&> \n\t\u0001 \uD83D\uDE00 end"
        val back = JsonLite.parseObject(JsonLite.stringify(listOf("k" to hard)))["k"]
        assertEquals(hard, back)
    }
}
