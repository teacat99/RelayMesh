package io.relaymesh.agent

import java.io.File

/**
 * 与 Go 共用的契约样例（internal/agent/mobile/testdata，由 app/build.gradle.kts 加进测试资源）。
 * 样例按 UTF-8 读：里面有中文与 emoji。
 */
object Fixtures {
    fun text(name: String): String {
        val stream = Fixtures::class.java.classLoader!!.getResourceAsStream(name)
            ?: throw AssertionError("找不到契约样例 $name：internal/agent/mobile/testdata 没有进测试资源？")
        return stream.use { it.readBytes() }.toString(Charsets.UTF_8).trimEnd()
    }

    /** 测试资源目录里所有以 prefix 开头的样例文件名（排序）。 */
    fun names(prefix: String): List<String> {
        val anchor = Fixtures::class.java.classLoader!!.getResource("status_online.json")
            ?: throw AssertionError("找不到契约样例目录")
        val dir = File(anchor.toURI()).parentFile!!
        return dir.list { _, n -> n.startsWith(prefix) && n.endsWith(".json") }!!.sorted()
    }
}
