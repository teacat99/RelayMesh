package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.util.TimeZone

/** 设备端持久日志的滚动文件与一行日志的格式（#427 / #428）：写进去的不丢、总量有上限、读出来按时间顺序。 */
class RollingLogTest {
    @get:Rule
    val tmp = TemporaryFolder()

    private fun log(maxBytes: Long = 4096L): Pair<RollingLog, File> {
        val f = File(tmp.root, "logs/device.log")
        return RollingLog(f, maxBytes) to f
    }

    @Test
    fun emptyWhenNothingWrittenYet() {
        val (l, f) = log()
        assertEquals("", l.tail(10))
        assertFalse("读空日志不应创建文件", f.exists())
    }

    @Test
    fun appendCreatesTheDirectoryAndKeepsEveryLineInOrder() {
        val (l, f) = log()
        l.append("一")
        l.append("二")
        l.append("三")
        assertTrue(f.isFile)
        assertEquals("一\n二\n三", l.tail(10))
    }

    @Test
    fun tailReturnsOnlyTheLastLines() {
        val (l, _) = log()
        for (i in 1..20) l.append("行$i")
        assertEquals("行18\n行19\n行20", l.tail(3))
        assertEquals("", l.tail(0))
    }

    @Test
    fun rollsOverToTheOldFileAndTailReadsBothInOrder() {
        // 每行约 105 字节，上限 1024：写到第 10 行附近就会滚动
        val (l, f) = log(1024L)
        val pad = "x".repeat(100)
        for (i in 1..30) l.append("%02d$pad".format(i))
        assertTrue("滚动后应当有旧文件", File(f.path + ".1").isFile)
        val lines = l.tail(1000).split('\n')
        assertEquals("30", lines.last().take(2))
        // 顺序必须是严格递增的：旧文件在前、当前文件在后，没有重复也没有乱序
        val nums = lines.map { it.take(2).toInt() }
        assertEquals(nums.sorted(), nums)
        assertEquals(nums.distinct(), nums)
        // 总量有上限：当前文件不超过上限 + 一行，旧文件同理，所以最多保留两份
        assertTrue(f.length() < 1024L + 200)
        assertTrue(File(f.path + ".1").length() < 1024L + 200)
    }

    @Test
    fun theOldFileIsReplacedNotAccumulated() {
        val (l, f) = log(1024L)
        val pad = "y".repeat(100)
        for (i in 1..200) l.append("%03d$pad".format(i))
        val oldFile = File(f.path + ".1")
        assertTrue(oldFile.isFile)
        // 200 行 × 约 105 字节远超两份上限：只剩最近的部分
        val total = f.length() + oldFile.length()
        assertTrue("总量应当不超过两份上限（再加每份一行的余量）：$total", total < 2 * 1024L + 400)
        assertEquals("200", l.tail(1).take(3))
    }

    @Test
    fun tailDropsWholeOldLinesWhenTooLong() {
        val (l, _) = log(1_000_000L)
        for (i in 1..10) l.append("L$i-" + "z".repeat(200))
        val out = l.tail(100, maxChars = 700)
        assertTrue(out.length <= 700)
        // 丢的是最早的整行：第一行必须是完整的一行
        val first = out.split('\n').first()
        assertTrue(first, first.startsWith("L") && first.endsWith("z".repeat(200)))
        assertTrue(out.endsWith("L10-" + "z".repeat(200)))
    }

    @Test
    fun clearRemovesBothFiles() {
        val (l, f) = log(1024L)
        for (i in 1..30) l.append("%02d".format(i) + "w".repeat(100))
        assertTrue(File(f.path + ".1").exists())
        l.clear()
        assertFalse(f.exists())
        assertFalse(File(f.path + ".1").exists())
        assertEquals("", l.tail(10))
        l.append("清除后还能继续写")
        assertEquals("清除后还能继续写", l.tail(10))
    }

    @Test
    fun blankLinesAreNotReturned() {
        val (l, _) = log()
        l.append("a")
        l.append("")
        l.append("b")
        assertEquals("a\nb", l.tail(10))
    }

    @Test(expected = IllegalArgumentException::class)
    fun aTinyLimitIsRejected() {
        RollingLog(File(tmp.root, "x.log"), 100L)
    }

    @Test
    fun concurrentWritersDoNotLoseOrInterleaveLines() {
        val (l, _) = log(1_000_000L)
        val threads = (0 until 4).map { t ->
            Thread { for (i in 0 until 100) l.append("t$t-$i") }
        }
        threads.forEach { it.start() }
        threads.forEach { it.join() }
        val lines = l.tail(1000).split('\n')
        assertEquals(400, lines.size)
        assertEquals("每一行都是完整的 t<线程>-<序号>", 400, lines.count { Regex("t[0-3]-\\d+").matches(it) })
    }
}

class DeviceLogFormatTest {
    private val utc: TimeZone = TimeZone.getTimeZone("UTC")
    private var saved: TimeZone = TimeZone.getDefault()

    @org.junit.Before
    fun pinTimeZone() {
        saved = TimeZone.getDefault()
        TimeZone.setDefault(utc)
    }

    @org.junit.After
    fun restoreTimeZone() {
        TimeZone.setDefault(saved)
    }

    // 2026-12-10 09:30:15.042 UTC
    private val t = 1_796_895_015_042L

    @Test
    fun lineHasTimestampLevelTagAndMessage() {
        assertEquals("12-10 09:30:15.042 I/KeepAlive: 巡检（闹钟）：Native 运行中", DeviceLogFormat.line(t, 'I', "KeepAlive", "巡检（闹钟）：Native 运行中"))
    }

    @Test
    fun throwableIsSummarisedOnTheSameLine() {
        val s = DeviceLogFormat.line(t, 'W', "App", "读取失败", IllegalStateException("boom"))
        assertEquals("12-10 09:30:15.042 W/App: 读取失败 | IllegalStateException: boom", s)
    }

    @Test
    fun aThrowableWithoutAMessageStillShowsItsType() {
        val s = DeviceLogFormat.line(t, 'E', "App", "x", RuntimeException())
        assertTrue(s, s.endsWith("x | RuntimeException: "))
    }

    @Test
    fun newlinesAreFlattenedSoOneEntryIsOneLine() {
        val s = DeviceLogFormat.line(t, 'I', "T", "a\nb\r\nc\rd")
        assertFalse(s.contains('\n'))
        assertFalse(s.contains('\r'))
        assertTrue(s, s.endsWith("a b ⏎ c d"))
    }

    @Test
    fun aVeryLongMessageIsTruncatedWithAMarker() {
        val s = DeviceLogFormat.line(t, 'I', "T", "q".repeat(5000))
        val body = s.substringAfter(": ")
        assertTrue(body.endsWith("…(截断)"))
        assertEquals(DeviceLogFormat.MAX_MSG + "…(截断)".length, body.length)
    }
}
