package io.relaymesh.agent

import java.io.File
import java.io.FileOutputStream

/**
 * 带滚动的追加式文本日志（纯 java.io，不依赖 Android，可单测）：当前文件写满 [maxBytes] 就改名成 `<名>.1`（覆盖旧的），所以总量不超过两倍上限。
 *
 * 线程安全：同一个实例里的追加与读取互斥。多个进程不会同时写同一个文件（App 只有一个进程）。
 * 每次追加都打开、写、关闭：日志量很小（保活巡检与状态变化，不是逐帧日志），换来的是进程被杀时已经写的内容不会丢（没有缓冲）。
 */
class RollingLog(private val file: File, private val maxBytes: Long) {
    private val lock = Any()
    private val old = File(file.path + ".1")

    init {
        require(maxBytes >= 1024) { "日志上限太小：$maxBytes" }
    }

    /** 追加一行（不带换行符；内部会补上）。失败时抛 [java.io.IOException]，由调用方决定是否忽略。 */
    fun append(line: String) {
        synchronized(lock) {
            file.parentFile?.mkdirs()
            if (file.length() >= maxBytes) {
                old.delete()
                file.renameTo(old)
            }
            FileOutputStream(file, true).use { it.write((line + "\n").toByteArray(Charsets.UTF_8)) }
        }
    }

    /**
     * 最近的 [maxLines] 行（先读旧文件再读当前文件，按时间顺序）；总长度超过 [maxChars] 时从尾部往前截，保证不是半行开头。
     * 文件不存在返回空串。
     */
    fun tail(maxLines: Int, maxChars: Int = 256 * 1024): String {
        synchronized(lock) {
            val lines = ArrayList<String>()
            for (f in listOf(old, file)) {
                if (f.isFile) lines.addAll(f.readText(Charsets.UTF_8).split('\n').filter { it.isNotEmpty() })
            }
            var picked = if (lines.size > maxLines) lines.subList(lines.size - maxLines, lines.size) else lines
            var out = picked.joinToString("\n")
            if (out.length > maxChars) {
                // 超长：丢掉最早的整行，直到放得下
                var drop = 0
                var len = out.length
                while (len > maxChars && drop < picked.size - 1) {
                    len -= picked[drop].length + 1
                    drop++
                }
                picked = picked.subList(drop, picked.size)
                out = picked.joinToString("\n")
            }
            return out
        }
    }

    /** 清空两个文件（用户在诊断里点「清除日志」）。 */
    fun clear() {
        synchronized(lock) {
            old.delete()
            file.delete()
        }
    }
}
