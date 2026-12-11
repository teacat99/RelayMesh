package io.relaymesh.agent

/**
 * 与 Go 原生库交换数据用的最小 JSON 读写。
 *
 * 只服务于「外壳 ⇄ 库」这一份固定契约：库返回的状态是 Go 的 encoding/json 生成的小对象，传给库的配置是外壳生成的扁平对象。
 * 所以不引入第三方 JSON 库（运行时零依赖），也不用 Android 自带的 org.json（它在 JVM 单测里只是空桩，测不了）。
 * 两个方向都有与 Go 共用的样例文件做契约测试（internal/agent/mobile/testdata）。
 *
 * 解析器按 RFC 8259 的结构解析一般 JSON（对象 / 数组 / 字符串 / 数字 / 布尔 / null），库以后给状态加字段、
 * 加嵌套结构，旧外壳也不会因此读不了；数字：没有小数点与指数且放得进 Long 的给 [Long]，其余给 [Double]。
 */
object JsonLite {
    /** 嵌套深度上限：输入来自自己的库，这里只是防止异常输入把栈撑爆。 */
    private const val MAX_DEPTH = 32

    // ---------------------------------------------------------------- 写

    /** 把字符串写成 JSON 字符串字面量（带引号）。 */
    fun quote(s: String): String {
        val sb = StringBuilder(s.length + 2)
        sb.append('"')
        for (c in s) {
            when {
                c == '"' -> sb.append("\\\"")
                c == '\\' -> sb.append("\\\\")
                c == '\n' -> sb.append("\\n")
                c == '\r' -> sb.append("\\r")
                c == '\t' -> sb.append("\\t")
                c == '\b' -> sb.append("\\b")
                c == '\u000c' -> sb.append("\\f")
                c < ' ' -> {
                    val hex = Integer.toHexString(c.code)
                    sb.append("\\u").append("0".repeat(4 - hex.length)).append(hex)
                }
                else -> sb.append(c)
            }
        }
        sb.append('"')
        return sb.toString()
    }

    /** 按给定顺序写一个扁平对象。值只能是 null / String / Boolean / Int / Long / 字符串列表。 */
    fun stringify(fields: List<Pair<String, Any?>>): String {
        val sb = StringBuilder("{")
        fields.forEachIndexed { i, (key, value) ->
            if (i > 0) sb.append(',')
            sb.append(quote(key)).append(':').append(encode(value))
        }
        return sb.append('}').toString()
    }

    private fun encode(v: Any?): String = when (v) {
        null -> "null"
        is String -> quote(v)
        is Boolean -> v.toString()
        is Int -> v.toString()
        is Long -> v.toString()
        is List<*> -> v.joinToString(",", "[", "]") { item ->
            require(item is String) { "列表里只能放字符串，收到 ${item?.javaClass?.simpleName}" }
            quote(item)
        }
        else -> throw IllegalArgumentException("不支持的值类型 ${v.javaClass.simpleName}")
    }

    // ---------------------------------------------------------------- 读

    /** 解析一个 JSON 文档；格式不对抛 [IllegalArgumentException]。 */
    fun parse(text: String): Any? {
        val p = Parser(text)
        p.skipSpace()
        val v = p.readValue(0)
        p.skipSpace()
        require(p.atEnd()) { "JSON 末尾有多余内容（位置 ${p.pos}）" }
        return v
    }

    /** 解析一个 JSON 对象；顶层不是对象抛 [IllegalArgumentException]。 */
    @Suppress("UNCHECKED_CAST")
    fun parseObject(text: String): Map<String, Any?> {
        val v = parse(text)
        require(v is Map<*, *>) { "JSON 顶层不是对象" }
        return v as Map<String, Any?>
    }

    private class Parser(private val s: String) {
        var pos = 0

        fun atEnd() = pos >= s.length

        fun skipSpace() {
            while (pos < s.length && (s[pos] == ' ' || s[pos] == '\t' || s[pos] == '\n' || s[pos] == '\r')) pos++
        }

        private fun fail(msg: String): Nothing = throw IllegalArgumentException("$msg（位置 $pos）")

        fun readValue(depth: Int): Any? {
            if (depth > MAX_DEPTH) fail("嵌套太深")
            if (atEnd()) fail("意外结束")
            return when (val c = s[pos]) {
                '{' -> readObject(depth)
                '[' -> readArray(depth)
                '"' -> readString()
                't' -> literal("true", true)
                'f' -> literal("false", false)
                'n' -> literal("null", null)
                else -> if (c == '-' || c in '0'..'9') readNumber() else fail("意外的字符 '$c'")
            }
        }

        private fun literal(word: String, v: Any?): Any? {
            if (!s.startsWith(word, pos)) fail("非法的字面量")
            pos += word.length
            return v
        }

        private fun readObject(depth: Int): Map<String, Any?> {
            pos++ // {
            val out = LinkedHashMap<String, Any?>()
            skipSpace()
            if (!atEnd() && s[pos] == '}') {
                pos++
                return out
            }
            while (true) {
                skipSpace()
                if (atEnd() || s[pos] != '"') fail("对象的键必须是字符串")
                val key = readString()
                skipSpace()
                if (atEnd() || s[pos] != ':') fail("缺少 ':'")
                pos++
                skipSpace()
                out[key] = readValue(depth + 1)
                skipSpace()
                if (atEnd()) fail("对象没有结束")
                when (s[pos]) {
                    ',' -> pos++
                    '}' -> {
                        pos++
                        return out
                    }
                    else -> fail("对象里期望 ',' 或 '}'")
                }
            }
        }

        private fun readArray(depth: Int): List<Any?> {
            pos++ // [
            val out = ArrayList<Any?>()
            skipSpace()
            if (!atEnd() && s[pos] == ']') {
                pos++
                return out
            }
            while (true) {
                skipSpace()
                out.add(readValue(depth + 1))
                skipSpace()
                if (atEnd()) fail("数组没有结束")
                when (s[pos]) {
                    ',' -> pos++
                    ']' -> {
                        pos++
                        return out
                    }
                    else -> fail("数组里期望 ',' 或 ']'")
                }
            }
        }

        private fun readString(): String {
            pos++ // 开头的引号
            val sb = StringBuilder()
            while (true) {
                if (atEnd()) fail("字符串没有结束")
                val c = s[pos++]
                when {
                    c == '"' -> return sb.toString()
                    c == '\\' -> {
                        if (atEnd()) fail("转义不完整")
                        when (val e = s[pos++]) {
                            '"' -> sb.append('"')
                            '\\' -> sb.append('\\')
                            '/' -> sb.append('/')
                            'b' -> sb.append('\b')
                            'f' -> sb.append('\u000c')
                            'n' -> sb.append('\n')
                            'r' -> sb.append('\r')
                            't' -> sb.append('\t')
                            'u' -> {
                                if (pos + 4 > s.length) fail("\\u 转义不完整")
                                val hex = s.substring(pos, pos + 4)
                                val code = hex.toIntOrNull(16)
                                if (code == null || hex.any { it == '+' || it == '-' }) fail("非法的 \\u 转义")
                                sb.append(code.toChar()) // 代理对按两个 \u 连续写出，原样拼回即是合法的 UTF-16
                                pos += 4
                            }
                            else -> fail("非法的转义 \\$e")
                        }
                    }
                    c < ' ' -> fail("字符串里有未转义的控制字符")
                    else -> sb.append(c)
                }
            }
        }

        private fun readNumber(): Any {
            val start = pos
            if (s[pos] == '-') pos++
            if (atEnd()) fail("数字不完整")
            if (s[pos] == '0') {
                pos++
            } else if (s[pos] in '1'..'9') {
                while (!atEnd() && s[pos] in '0'..'9') pos++
            } else {
                fail("非法的数字")
            }
            var integral = true
            if (!atEnd() && s[pos] == '.') {
                integral = false
                pos++
                val digits = pos
                while (!atEnd() && s[pos] in '0'..'9') pos++
                if (pos == digits) fail("小数点后缺少数字")
            }
            if (!atEnd() && (s[pos] == 'e' || s[pos] == 'E')) {
                integral = false
                pos++
                if (!atEnd() && (s[pos] == '+' || s[pos] == '-')) pos++
                val digits = pos
                while (!atEnd() && s[pos] in '0'..'9') pos++
                if (pos == digits) fail("指数缺少数字")
            }
            val text = s.substring(start, pos)
            if (integral) text.toLongOrNull()?.let { return it }
            return text.toDouble()
        }
    }
}
