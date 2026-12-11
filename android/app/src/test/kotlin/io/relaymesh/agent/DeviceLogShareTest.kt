package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File

/**
 * 「允许 Hub 读取设备日志」的开关文件与「最近一次读取」记录（#427 第二增量）。
 * 两个文件名与内容约定要和 Go 库（internal/agent/device_log.go 与 device_log_test.go）逐字一致，所以这里把约定写成字面量。
 */
class DeviceLogShareTest {
    @get:Rule
    val tmp = TemporaryFolder()

    private fun dir() = File(tmp.root, "files/agent")

    // ------------------------------------------------------------ 约定

    @Test
    fun theFileNamesAreTheOnesTheGoLibraryReads() {
        assertEquals("device-log-share", DeviceLogShare.SHARE_FILE)
        assertEquals("device-log-last", DeviceLogShare.LAST_FILE)
    }

    // ------------------------------------------------------------ 开关

    @Test
    fun offByDefault() {
        assertFalse("目录都还没有", DeviceLogShare.isOn(dir()))
        dir().mkdirs()
        assertFalse("没有开关文件", DeviceLogShare.isOn(dir()))
    }

    @Test
    fun turningOnWritesExactlyOnAndTurningOffRemovesTheFile() {
        assertTrue(DeviceLogShare.set(dir(), true))
        assertEquals("on", File(dir(), "device-log-share").readText())
        assertTrue(DeviceLogShare.isOn(dir()))
        assertFalse("不留临时文件", File(dir(), "device-log-share.tmp").exists())

        assertTrue(DeviceLogShare.set(dir(), false))
        assertFalse(File(dir(), "device-log-share").exists())
        assertFalse(DeviceLogShare.isOn(dir()))
    }

    @Test
    fun turningOnTwiceAndOffTwiceIsHarmless() {
        assertTrue(DeviceLogShare.set(dir(), true))
        assertTrue(DeviceLogShare.set(dir(), true))
        assertTrue(DeviceLogShare.isOn(dir()))
        assertTrue(DeviceLogShare.set(dir(), false))
        assertTrue("本来就没有也算关成功", DeviceLogShare.set(dir(), false))
        assertFalse(DeviceLogShare.isOn(dir()))
    }

    @Test
    fun onlyTheWordOnCountsAndSurroundingWhitespaceIsIgnored() {
        dir().mkdirs()
        val f = File(dir(), "device-log-share")
        for ((text, want) in listOf("on" to true, "on\n" to true, "  on \r\n" to true, "ON" to false, "off" to false, "" to false, "on please" to false, "1" to false)) {
            f.writeText(text)
            assertEquals("内容 ${text.replace("\n", "\\n")}", want, DeviceLogShare.isOn(dir()))
        }
    }

    @Test
    fun aDirectoryOrAnOversizedFileIsNeverTreatedAsOn() {
        dir().mkdirs()
        File(dir(), "device-log-share").mkdirs()
        assertFalse(DeviceLogShare.isOn(dir()))
        File(dir(), "device-log-share").delete()
        File(dir(), "device-log-share").writeText("on" + " ".repeat(5000))
        assertFalse(DeviceLogShare.isOn(dir()))
    }

    @Test
    fun failingToWriteIsReportedSoTheSwitchCanBeRestored() {
        // 数据目录的位置被一个普通文件占着：建不了目录、写不了开关
        File(tmp.root, "files").mkdirs()
        File(tmp.root, "files/agent").writeText("not a directory")
        assertFalse(DeviceLogShare.set(dir(), true))
        assertFalse(DeviceLogShare.isOn(dir()))
    }

    // ------------------------------------------------------------ 最近一次读取

    @Test
    fun readsWhatTheGoAgentWrites() {
        // 与 Go 的 noteRead 写出的形状一致：{"at":毫秒,"src":"device"|"agent"}
        dir().mkdirs()
        File(dir(), "device-log-last").writeText("""{"at":1760000000123,"src":"device"}""")
        assertEquals(DeviceLogShare.LastRead(1760000000123L, "device"), DeviceLogShare.lastRead(dir()))
        File(dir(), "device-log-last").writeText("""{"at":1760000000999,"src":"agent"}""" + "\n")
        assertEquals(DeviceLogShare.LastRead(1760000000999L, "agent"), DeviceLogShare.lastRead(dir()))
    }

    @Test
    fun missingOrBrokenRecordsAreIgnored() {
        assertNull("没有目录", DeviceLogShare.lastRead(dir()))
        dir().mkdirs()
        assertNull("没有文件", DeviceLogShare.lastRead(dir()))
        val f = File(dir(), "device-log-last")
        for (bad in listOf("", "not json", "[]", """{"src":"device"}""", """{"at":"1"}""", """{"at":0,"src":"device"}""", """{"at":-5,"src":"device"}""", """{"at":"""")) {
            f.writeText(bad)
            assertNull("坏记录 $bad", DeviceLogShare.lastRead(dir()))
        }
        f.writeText("""{"at":1760000000000,"src":"device","pad":"""" + "x".repeat(5000) + """"}""")
        assertNull("过大的记录不读", DeviceLogShare.lastRead(dir()))
    }

    @Test
    fun aRecordWithoutASourceStillShowsTheTime() {
        assertEquals(DeviceLogShare.LastRead(1760000000000L, ""), DeviceLogShare.parseLast("""{"at":1760000000000}"""))
        assertEquals(DeviceLogShare.LastRead(1760000000000L, ""), DeviceLogShare.parseLast("""{"at":1760000000000,"src":7}"""))
        assertEquals(DeviceLogShare.LastRead(1760000000000L, "device"), DeviceLogShare.parseLast("""{"at":1.76E12,"src":"device"}"""))
    }

    // ------------------------------------------------------------ 界面文字

    @Test
    fun theLastReadLineNamesTheSourceAndHowLongAgo() {
        val now = 1_760_000_600_000L
        assertEquals("Hub 最近一次读取：还没有", DeviceLogShare.lastText(null, now))
        assertEquals("Hub 最近一次读取：刚刚（设备日志）", DeviceLogShare.lastText(DeviceLogShare.LastRead(now - 3_000, "device"), now))
        assertEquals("Hub 最近一次读取：3 分钟前（Agent 日志）", DeviceLogShare.lastText(DeviceLogShare.LastRead(now - 180_000, "agent"), now))
        assertEquals("Hub 最近一次读取：2 小时前（日志）", DeviceLogShare.lastText(DeviceLogShare.LastRead(now - 7_200_000, "somethingelse"), now))
    }
}
