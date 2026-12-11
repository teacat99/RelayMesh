package io.relaymesh.agent

/**
 * 服务端地址与证书指纹的预检。
 *
 * 规则取自 Go 的 agent.ParseServer / agent.NormalizePin 的子集：目的是在点「启用连接」之前就给出清楚的中文提示，
 * 而不是等库启动后才在日志里失败。最终以 Go 为准——这里放行的，库仍会再校验一遍。
 */
object ServerAddress {
    data class Parsed(val scheme: String, val host: String, val port: Int?, val path: String) {
        /** 明文（http / ws）：不加密也不校验服务端身份，库要求同时显式允许。 */
        val cleartext: Boolean get() = scheme == "http" || scheme == "ws"
    }

    data class Result(val parsed: Parsed?, val error: String?)

    private val URL_RE = Regex("^([A-Za-z][A-Za-z0-9+.-]*)://([^/?#]*)([/?#].*)?$")

    /** 检查用户填的服务端地址。和库一样允许省略协议（按 https 处理）。 */
    fun check(raw: String): Result {
        var s = raw.trim()
        if (s.isEmpty()) return fail("请填写服务端地址，例如 https://192.168.1.20:18776")
        if (!s.contains("://")) s = "https://$s"
        val m = URL_RE.matchEntire(s) ?: return fail("服务端地址无法解析：${shorten(raw)}")
        val scheme = m.groupValues[1].lowercase()
        if (scheme !in setOf("https", "wss", "http", "ws")) {
            return fail("不支持的协议 \"$scheme\"：请使用 https（或在完全受控的内网里使用 http 并勾选「允许明文连接」）")
        }
        val authority = m.groupValues[2]
        if (authority.isEmpty()) return fail("服务端地址缺少主机名")
        if (authority.contains('@')) return fail("服务端地址不能内嵌账号或密码")

        val host: String
        var portText = ""
        if (authority.startsWith("[")) {
            val end = authority.indexOf(']')
            if (end < 0) return fail("IPv6 地址缺少右方括号")
            host = authority.substring(1, end)
            val rest = authority.substring(end + 1)
            if (rest.isNotEmpty()) {
                if (!rest.startsWith(":")) return fail("服务端地址的主机部分写法不对")
                portText = rest.substring(1)
            }
        } else {
            val colons = authority.count { it == ':' }
            if (colons > 1) return fail("服务端地址的主机部分写法不对（IPv6 地址要用方括号括起来）")
            if (colons == 1) {
                host = authority.substringBefore(':')
                portText = authority.substringAfter(':')
            } else {
                host = authority
            }
        }
        if (host.isEmpty() || host.any { it.isWhitespace() }) return fail("服务端地址缺少主机名")

        var port: Int? = null
        if (portText.isNotEmpty() || authority.endsWith(":")) {
            val n = if (portText.isNotEmpty() && portText.all { it in '0'..'9' } && portText.length <= 5) portText.toInt() else -1
            if (n !in 1..65535) return fail("端口应是 1–65535 之间的数字")
            port = n
        }

        val path = m.groupValues[3]
        if (path.startsWith("/i/")) {
            // 安装票据的网址是 /i/<票据>/…：它不是服务端地址，更不能把票据存进手机。
            return fail("这看起来是安装票据的网址（/i/…），不是服务端地址：请填 https://主机:端口")
        }
        return Result(Parsed(scheme, host, port, path), null)
    }

    private fun fail(msg: String) = Result(null, msg)

    private fun shorten(s: String): String = if (s.length > 60) s.substring(0, 60) + "…" else s
}

/** 证书指纹的规范化。 */
object Pins {
    /**
     * 与 Go 的 agent.NormalizePin 一致：接受 "sha256:AB:CD…" / "AB:CD…" / 纯十六进制，
     * 统一成 "sha256:<64 位小写十六进制>"；不合法返回 null。
     */
    fun normalize(raw: String): String? {
        var s = raw.trim().lowercase()
        if (s.startsWith("sha256:")) s = s.removePrefix("sha256:")
        s = s.replace(":", "").replace(" ", "").replace("-", "")
        if (s.length != 64 || !s.all { it in '0'..'9' || it in 'a'..'f' }) return null
        return "sha256:$s"
    }

    const val FORMAT_HINT = "应为 sha256: 加 64 位十六进制字符"
}
