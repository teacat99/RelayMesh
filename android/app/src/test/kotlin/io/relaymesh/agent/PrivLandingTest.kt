package io.relaymesh.agent

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.io.File
import java.io.IOException

class PrivLandingTest {
    /** App 与端到端脚本读的是同一份模板文件（assets/priv/land.sh）；单测在模块目录下运行。 */
    private val template: String = File("src/main/assets/priv/land.sh").readText()

    private val sha = "ab".repeat(32)
    private val paths = PrivPaths.forProvider("su")
    private val src = "/data/app/~~x==/io.relaymesh.agent-y==/lib/arm64/libagentexec.so"

    private fun lander(ch: FakeChannel, digest: () -> String = { sha }, timeoutMs: Long = 1000) =
        CopyLander(ch, paths, "dev-20261204-ab12", src, template, sha256 = { digest() }, timeoutMs = timeoutMs)

    // ------------------------------------------------------------ 路径布局

    @Test
    fun pathsKeepBinaryAndDataSeparateUnderOneRoot() {
        assertEquals("/data/local/tmp/relaymesh-su", paths.root)
        assertEquals("/data/local/tmp/relaymesh-su/bin/dev-20261204-ab12/agentexec", paths.exe("dev-20261204-ab12"))
        // 数据目录的布局与 Go 侧样例（exec_cmd_start_su.json）一致
        assertEquals("/data/local/tmp/relaymesh-su/agent", paths.dataDir)
        assertEquals("/data/local/tmp/relaymesh-su/agent/home", paths.homeDir)
        assertEquals("/data/local/tmp/relaymesh-su/agent/tmp", paths.tmpDir)
        assertFalse("数据目录不能落在 bin 之下，否则清理旧版本会删掉身份", paths.dataDir.startsWith(paths.binRoot))
    }

    @Test
    fun versionIsSanitizedForTheDirectoryName() {
        assertEquals("v2.2.0-dev_x", PrivPaths.sanitizeVersion("v2.2.0-dev x"))
        assertEquals("unknown", PrivPaths.sanitizeVersion(""))
        assertEquals("unknown", PrivPaths.sanitizeVersion(".."))
        assertEquals("a_b_c", PrivPaths.sanitizeVersion("a/b\\c"))
        assertEquals(64, PrivPaths.sanitizeVersion("x".repeat(200)).length)
    }

    // ------------------------------------------------------------ 脚本模板与渲染

    @Test
    fun templateOnlyUsesTheFourKnownPlaceholders() {
        val found = Regex("@[A-Z]+@").findAll(template).map { it.value }.toSet()
        assertEquals(setOf("@BIN@", "@DIR@", "@SRC@", "@SHA@"), found)
    }

    @Test
    fun renderSubstitutesEveryPlaceholderAndLeavesNoneBehind() {
        val s = CopyLander.render(template, paths.binRoot, paths.binDir("v1"), src, sha)
        assertFalse(Regex("@(BIN|DIR|SRC|SHA)@").containsMatchIn(s))
        assertTrue(s.contains("'${paths.binDir("v1")}/agentexec'"))
        assertTrue(s.contains("'$sha'"))
        assertTrue(s.contains("cp '$src'"))
    }

    @Test
    fun renderIsSinglePassSoValuesAreNeverRescanned() {
        // 路径里允许出现 @：如果一个值里恰好有占位符的写法，也不能被再次替换
        val tricky = "/data/local/tmp/@SHA@/x"
        val s = CopyLander.render(template, "/data/local/tmp/relaymesh-su/bin", "/data/local/tmp/relaymesh-su/bin/v", tricky, sha)
        assertTrue(s.contains("cp '$tricky'"))
    }

    @Test
    fun renderRejectsUnsafeValues() {
        val ok = { CopyLander.render(template, paths.binRoot, paths.binDir("v"), src, sha) }
        ok()
        for (bad in listOf("/a b", "/a'b", "/a;rm -rf /", "relative", "/a/../b", "/a\$(id)")) {
            for (slot in 0..2) {
                try {
                    CopyLander.render(
                        template,
                        if (slot == 0) bad else paths.binRoot,
                        if (slot == 1) bad else paths.binDir("v"),
                        if (slot == 2) bad else src,
                        sha,
                    )
                    fail("应拒绝（槽位 $slot）：$bad")
                } catch (e: IllegalArgumentException) {
                    // 期望
                }
            }
        }
        for (badSha in listOf("", "AB".repeat(32), "ab".repeat(31), "ab".repeat(33), "g".repeat(64), "'; rm -rf / #" + "a".repeat(52))) {
            try {
                CopyLander.render(template, paths.binRoot, paths.binDir("v"), src, badSha)
                fail("应拒绝摘要：$badSha")
            } catch (e: IllegalArgumentException) {
                // 期望
            }
        }
    }

    // ------------------------------------------------------------ 落地

    @Test
    fun copiedIsReadyAndRunsExactlyTheRenderedScriptThroughTheChannel() {
        val ch = FakeChannel().apply { runResult = CommandResult(0, "landed:copied\n", "", false) }
        val r = lander(ch).land()
        assertEquals(LandResult.Ready(paths.exe("dev-20261204-ab12"), "copied"), r)
        assertEquals(CopyLander.render(template, paths.binRoot, paths.binDir("dev-20261204-ab12"), src, sha), ch.runCommands.single())
    }

    @Test
    fun reuseIsReadyToo() {
        val ch = FakeChannel().apply { runResult = CommandResult(0, "landed:reuse\n", "", false) }
        assertEquals("reuse", (lander(ch).land() as LandResult.Ready).note)
    }

    @Test
    fun digestMismatchAfterCopyFailsWithAClearReason() {
        val ch = FakeChannel().apply { runResult = CommandResult(3, "", "landed:digest-mismatch\n", false) }
        val r = lander(ch).land()
        assertTrue(r.toString(), r is LandResult.Failed && r.reason.contains("校验失败") && r.reason.contains("摘要"))
    }

    @Test
    fun successExitWithoutTheLandedMarkerIsNotTrusted() {
        // su 吃掉了输出、或脚本被别的东西替换：没有 landed: 标记就不能当成功
        val ch = FakeChannel().apply { runResult = CommandResult(0, "", "", false) }
        assertTrue(lander(ch).land() is LandResult.Failed)
    }

    @Test
    fun otherFailuresKeepTheExitCodeAndLastStderrLine() {
        val ch = FakeChannel().apply { runResult = CommandResult(1, "", "cp: no space\nmore\n", false) }
        val r = lander(ch).land() as LandResult.Failed
        assertTrue(r.reason, r.reason.contains("退出码 1") && r.reason.contains("more"))
    }

    @Test
    fun timeoutAndIoErrorsAreFailures() {
        val t = FakeChannel().apply { runResult = CommandResult(-1, "", "", true) }
        assertTrue((lander(t).land() as LandResult.Failed).reason.contains("没有结束"))
        val io = FakeChannel().apply { runError = IOException("su died") }
        assertTrue((lander(io).land() as LandResult.Failed).reason.contains("su died"))
    }

    @Test
    fun unreadableSourceFailsBeforeAnyPrivilegedCommandRuns() {
        val ch = FakeChannel()
        val r = CopyLander(ch, paths, "v", src, template, sha256 = { throw IOException("no such file") }).land()
        assertTrue(r is LandResult.Failed)
        assertTrue("读不到源文件时不应该去执行任何特权命令", ch.runCommands.isEmpty())
    }

    @Test
    fun unsafeSourcePathNeverReachesTheShell() {
        val ch = FakeChannel()
        val r = CopyLander(ch, paths, "v", "/data/app/x y/libagentexec.so", template, sha256 = { sha }).land()
        assertTrue(r is LandResult.Failed)
        assertTrue(ch.runCommands.isEmpty())
    }

    // ------------------------------------------------------------ 清除

    @Test
    fun clearRemovesTheWholeRootAndOnlyThat() {
        val ch = FakeChannel()
        CopyLander.clear(ch, paths)
        assertEquals("rm -rf '/data/local/tmp/relaymesh-su'", ch.runCommands.single())
    }

    @Test
    fun clearRefusesAnythingOutsideTheExpectedRoot() {
        for (root in listOf("/", "/data", "/data/local/tmp", "/data/local/tmp/relaymesh-", "/data/local/tmp/relaymesh-su/..", "/sdcard", "/data/local/tmp/other")) {
            val ch = FakeChannel()
            try {
                CopyLander.clear(ch, PrivPaths(root))
                fail("应拒绝清除 $root")
            } catch (e: IllegalArgumentException) {
                assertTrue(ch.runCommands.isEmpty())
            }
        }
    }

    // ------------------------------------------------------------ 脚本在真实 shell 里的行为（宿主机的 sh）

    @Test
    fun renderedScriptActuallyCopiesVerifiesReusesAndPrunesInARealShell() {
        val sh = File("/bin/sh")
        if (!sh.canExecute() || !File("/usr/bin/sha256sum").canExecute()) return // 没有 sha256sum 的环境跳过（真机上的 sh 由端到端覆盖）
        val tmp = java.nio.file.Files.createTempDirectory("rm-land").toFile().canonicalFile
        try {
            val srcFile = File(tmp, "libagentexec.so").apply { writeText("payload-v1") }
            val digest = Sha256.ofFile(srcFile.path)
            val bin = File(tmp, "relaymesh-su/bin")
            val dir = File(bin, "v2")
            File(bin, "v1").mkdirs()
            File(bin, "v1/agentexec").writeText("old")
            val script = CopyLander.render(template, bin.path, dir.path, srcFile.path, digest)

            fun run(s: String): Pair<Int, String> {
                val p = ProcessBuilder("/bin/sh", "-c", s).redirectErrorStream(true).start()
                val out = p.inputStream.bufferedReader().readText()
                return p.waitFor() to out
            }

            val (c1, o1) = run(script)
            assertEquals(o1, 0, c1)
            assertTrue(o1, o1.contains("landed:copied"))
            assertEquals("payload-v1", File(dir, "agentexec").readText())
            assertFalse("别的版本应被清掉", File(bin, "v1").exists())
            assertFalse("临时文件不能留下", File(dir, "agentexec.new").exists())

            val (c2, o2) = run(script)
            assertEquals(o2, 0, c2)
            assertTrue(o2, o2.contains("landed:reuse"))

            // 目标被篡改后重新落地：摘要不符就重新复制
            File(dir, "agentexec").writeText("tampered")
            val (c3, o3) = run(script)
            assertEquals(o3, 0, c3)
            assertEquals("payload-v1", File(dir, "agentexec").readText())

            // 源文件在复制与校验之间变了（摘要对不上）：退出码 3，不留下半成品，也不覆盖已有的
            File(dir, "agentexec").delete()
            val (c4, o4) = run(CopyLander.render(template, bin.path, dir.path, srcFile.path, "0".repeat(64)))
            assertEquals(o4, 3, c4)
            assertTrue(o4, o4.contains("digest-mismatch"))
            assertFalse(File(dir, "agentexec").exists())
            assertFalse(File(dir, "agentexec.new").exists())
        } finally {
            tmp.deleteRecursively()
        }
    }
}
