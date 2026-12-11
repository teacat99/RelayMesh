package io.relaymesh.agent

/**
 * 「粘贴接入信息」：从 Web「接入主机」面板生成的文字里，只取出手机需要的三项——服务端地址（--server）、
 * 证书指纹（--pin，可多个）、是否明文（--insecure）。
 *
 * 粘贴来的可能是 Web 里「接入 Android 手机」那一行，也可能是整条安装命令；别的一概忽略。
 * 它**不执行**任何东西，也**不保存**粘贴的原文：安装命令里的票据（/i/<票据>/…）只存在于被忽略的部分，
 * 地址若恰好是票据网址会被拒绝（见 [ServerAddress.check]）。
 */
object ConnectionText {
    data class Result(
        /** 解析出的服务端地址（原样，已去掉两端空白）；没找到或不合法时为 null。 */
        val server: String?,
        /** 规范化后的指纹（sha256:…），按出现顺序、去重。 */
        val pins: List<String>,
        val insecure: Boolean,
        /** 解析中遇到的问题；不影响已经解析出的部分。 */
        val problems: List<String>,
    ) {
        /** 是否解析出了任何可以填进界面的内容。 */
        val found: Boolean get() = server != null || pins.isNotEmpty() || insecure
    }

    fun parse(text: String): Result {
        val tokens = tokenize(text)
        var server: String? = null
        val pins = LinkedHashSet<String>()
        var insecure = false
        val problems = ArrayList<String>()

        fun takeServer(value: String?) {
            if (value.isNullOrEmpty() || value.startsWith("--")) {
                problems += "--server 后面没有地址"
                return
            }
            val check = ServerAddress.check(value)
            if (check.error != null) problems += check.error else server = value.trim()
        }

        fun takePin(value: String?) {
            if (value.isNullOrEmpty() || value.startsWith("--")) {
                problems += "--pin 后面没有指纹"
                return
            }
            val pin = Pins.normalize(value)
            if (pin == null) problems += "证书指纹格式不对（${Pins.FORMAT_HINT}）：${value.take(24)}${if (value.length > 24) "…" else ""}" else pins.add(pin)
        }

        var i = 0
        while (i < tokens.size) {
            val t = tokens[i]
            when {
                t == "--server" -> {
                    val v = tokens.getOrNull(i + 1)
                    takeServer(v)
                    if (v != null && !v.startsWith("--")) i++ // 后面紧跟另一个选项时，它不是值，不能吞掉
                }
                t.startsWith("--server=") -> takeServer(t.removePrefix("--server="))
                t == "--pin" -> {
                    val v = tokens.getOrNull(i + 1)
                    takePin(v)
                    if (v != null && !v.startsWith("--")) i++
                }
                t.startsWith("--pin=") -> takePin(t.removePrefix("--pin="))
                t == "--insecure" -> insecure = true
            }
            i++
        }

        // 只贴了一个地址（没有任何 --选项）：当作服务端地址。
        if (server == null && problems.isEmpty() && tokens.size == 1 && !tokens[0].startsWith("-")) {
            takeServer(tokens[0])
        }
        if (server == null && pins.isEmpty() && !insecure && problems.isEmpty()) {
            problems += "没有在这段文字里找到 --server 服务端地址"
        }
        return Result(server, pins.toList(), insecure, problems)
    }

    /** 按空白切分，支持成对的单 / 双引号；单独的 `\`（命令续行符）丢弃。 */
    internal fun tokenize(text: String): List<String> {
        val out = ArrayList<String>()
        val cur = StringBuilder()
        var quote: Char? = null
        var has = false // 当前词是否已有内容（空引号 '' 也算一个词）
        for (c in text) {
            val q = quote
            when {
                q != null -> if (c == q) quote = null else cur.append(c)
                c == '\'' || c == '"' -> {
                    quote = c
                    has = true
                }
                c.isWhitespace() -> if (has) {
                    out.add(cur.toString())
                    cur.setLength(0)
                    has = false
                }
                else -> {
                    cur.append(c)
                    has = true
                }
            }
        }
        if (has) out.add(cur.toString())
        return out.filter { it != "\\" }
    }
}
