package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.IOException

class SuChannelTest {
    /** 一个按剧本演完就结束的进程：attach 时依次回调输出，再回调退出。 */
    private class Scripted(
        private val stdout: List<String> = emptyList(),
        private val stderr: List<String> = emptyList(),
        private val exit: Int = 0,
    ) : PrivProcess {
        var destroyed = false
        override fun attach(listener: PrivProcess.Listener) {
            stdout.forEach(listener::onStdout)
            stderr.forEach(listener::onStderr)
            listener.onExit(exit)
        }

        override fun writeLine(line: String) = true
        override fun destroy() {
            destroyed = true
        }
    }

    /** 永远不结束的进程（授权对话框没人点）。 */
    private class Hanging : PrivProcess {
        var destroyed = false
        override fun attach(listener: PrivProcess.Listener) {}
        override fun writeLine(line: String) = true
        override fun destroy() {
            destroyed = true
        }
    }

    private class Recorder(private val make: () -> PrivProcess) : ProcessSpawner {
        val argvs = ArrayList<List<String>>()
        var last: PrivProcess? = null
        override fun spawn(argv: List<String>): PrivProcess {
            argvs += argv
            return make().also { last = it }
        }
    }

    private fun channel(make: () -> PrivProcess) = Recorder(make).let { it to SuChannel(it) }

    // ------------------------------------------------------------ probe

    @Test
    fun rootIdIsAvailable() {
        val (rec, ch) = channel { Scripted(stdout = listOf("uid=0(root) gid=0(root) groups=0(root) context=u:r:magisk:s0")) }
        assertEquals(ProbeResult.Available(0), ch.probe(1000))
        assertEquals(listOf("su", "-c", "id"), rec.argvs.single())
    }

    @Test
    fun suThatRunsAsAnotherUserIsDeniedNotAvailable() {
        val (_, ch) = channel { Scripted(stdout = listOf("uid=2000(shell) gid=2000(shell) groups=2000(shell)")) }
        val r = ch.probe(1000)
        assertTrue(r.toString(), r is ProbeResult.Denied && r.detail.contains("uid=2000"))
    }

    @Test
    fun nonZeroExitWithDenialWordsIsDenied() {
        for (said in listOf("su: Permission denied", "uid 10186 not allowed to su", "Request rejected by user")) {
            val (_, ch) = channel { Scripted(stderr = listOf(said), exit = 1) }
            assertTrue("$said → ${ch.probe(1000)}", ch.probe(1000) is ProbeResult.Denied)
        }
    }

    @Test
    fun nonZeroExitWithoutDenialWordsIsFailedAndKeepsTheExitCode() {
        val (_, ch) = channel { Scripted(stderr = listOf("daemon not running"), exit = 7) }
        val r = ch.probe(1000)
        assertTrue(r.toString(), r is ProbeResult.Failed && r.detail.contains("退出码 7") && r.detail.contains("daemon not running"))
    }

    @Test
    fun unreadableOutputIsFailedNotAvailable() {
        val (_, ch) = channel { Scripted(stdout = listOf("hello")) }
        assertTrue(ch.probe(1000) is ProbeResult.Failed)
    }

    @Test
    fun missingSuBinaryMeansNotInstalled() {
        val ch = SuChannel(ProcessSpawner { throw IOException("Cannot run program \"su\": error=2, No such file or directory") })
        assertEquals(ProbeResult.NotInstalled, ch.probe(1000))
    }

    @Test
    fun suNotExecutableByThisAppIsDenied() {
        val ch = SuChannel(ProcessSpawner { throw IOException("Cannot run program \"su\": error=13, Permission denied") })
        assertTrue(ch.probe(1000) is ProbeResult.Denied)
        assertTrue(SuChannel(ProcessSpawner { throw IOException("boom") }).probe(1000) is ProbeResult.Failed)
    }

    @Test
    fun hangingSuTimesOutAndTheProcessIsKilled() {
        val hang = Hanging()
        val ch = SuChannel(ProcessSpawner { hang })
        val r = ch.probe(50)
        assertTrue(r.toString(), r is ProbeResult.Failed && r.detail.contains("授权"))
        assertTrue("超时后必须结束 su 进程", hang.destroyed)
    }

    // ------------------------------------------------------------ run / spawn

    @Test
    fun runCapturesOutputAndExitCode() {
        val (rec, ch) = channel { Scripted(stdout = listOf("a", "b"), stderr = listOf("warn"), exit = 3) }
        val r = ch.run("echo hi; exit 3", 1000)
        assertEquals(CommandResult(3, "a\nb\n", "warn\n", false), r)
        assertFalse(r.ok)
        assertEquals(listOf("su", "-c", "echo hi; exit 3"), rec.argvs.single())
    }

    @Test
    fun runOutputIsBounded() {
        val big = "x".repeat(10_000)
        val (_, ch) = channel { Scripted(stdout = List(100) { big }) }
        val r = ch.run("cat", 1000)
        assertTrue("输出应被限制在 64 KiB 附近：${r.stdout.length}", r.stdout.length < 64 * 1024 + 10_001 + 1)
        assertTrue(r.ok)
    }

    @Test
    fun spawnUsesSuDashC() {
        val (rec, ch) = channel { Hanging() }
        ch.spawn("exec '/data/local/tmp/x/agentexec' --provider su")
        assertEquals(listOf("su", "-c", "exec '/data/local/tmp/x/agentexec' --provider su"), rec.argvs.single())
    }

    @Test
    fun runPropagatesSpawnFailureAsIOException() {
        val ch = SuChannel(ProcessSpawner { throw IOException("nope") })
        try {
            ch.run("id", 100)
            fail("应抛 IOException")
        } catch (e: IOException) {
            assertEquals("nope", e.message)
        }
    }

    // ------------------------------------------------------------ ShellQuote

    @Test
    fun quoteHandlesEmbeddedSingleQuotes() {
        assertEquals("'abc'", ShellQuote.quote("abc"))
        assertEquals("'a'\\''b'", ShellQuote.quote("a'b"))
        assertEquals("'\$(rm -rf /)'", ShellQuote.quote("\$(rm -rf /)")) // 单引号内不展开
    }

    @Test
    fun safePathAcceptsOrdinaryAndroidPaths() {
        for (p in listOf(
            "/data/local/tmp/relaymesh-su/bin/dev-20261204/agentexec",
            "/data/app/~~AbC+d_-9==/io.relaymesh.agent-xYz==/lib/arm64/libagentexec.so",
        )) assertEquals(p, ShellQuote.safePath(p))
    }

    @Test
    fun safePathRejectsAnythingThatWouldNeedEscaping() {
        for (p in listOf("relative/path", "", "/a b", "/a'b", "/a\"b", "/a;b", "/a\$b", "/a`b", "/a\nb", "/a|b", "/a&b", "/a*b", "/a/../b", "/..", "/a\\b", "/a(b)")) {
            try {
                ShellQuote.safePath(p)
                fail("应拒绝：${p.replace("\n", "\\n")}")
            } catch (e: IllegalArgumentException) {
                assertNotNull(e.message)
            }
        }
    }

    // ------------------------------------------------------------ LineReader

    @Test
    fun lineReaderSplitsOnNewlinesAndDropsCarriageReturns() {
        val got = ArrayList<String>()
        LineReader.read(ByteArrayInputStream("a\r\nb\n\nc".toByteArray()), got::add)
        assertEquals(listOf("a", "b", "", "c"), got)
    }

    @Test
    fun lineReaderDecodesUtf8() {
        val got = ArrayList<String>()
        LineReader.read(ByteArrayInputStream("服务端 \uD83D\uDE00\n".toByteArray(Charsets.UTF_8)), got::add)
        assertEquals(listOf("服务端 \uD83D\uDE00"), got)
    }

    @Test
    fun lineReaderTruncatesRunawayLinesButKeepsReading() {
        val huge = "y".repeat(LineReader.MAX_LINE_CHARS + 5000)
        val got = ArrayList<String>()
        LineReader.read(ByteArrayInputStream("$huge\nnext\n".toByteArray()), got::add)
        assertEquals(2, got.size)
        assertTrue(got[0].endsWith(LineReader.TRUNCATED))
        assertEquals(LineReader.MAX_LINE_CHARS + LineReader.TRUNCATED.length, got[0].length)
        assertEquals("next", got[1])
    }
}
