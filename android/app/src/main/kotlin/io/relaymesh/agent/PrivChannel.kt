package io.relaymesh.agent

import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/**
 * 特权通道（#372 阶段 2）：App 借助某种提供者（现在是 su，之后是 Shizuku）以更高的身份执行命令、拉起特权宿主进程。
 *
 * 通道本身只做三件事——探测能不能用、跑一条一次性命令（落地用）、拉起一条长驻命令（特权宿主）。
 * 协议、租约、重启这些都在上面一层（[PrivSession]、[PrivSupervisor]），所以换提供者只需要换通道，上层不动，
 * 单测也用假通道、假进程就能覆盖全部状态变化。
 */
interface PrivChannel {
    /** 权限提供者名（[PrivProvider]）。 */
    val provider: String

    /** 探测通道是否可用（会真的执行一条无副作用的命令；root 管理器可能因此弹出授权对话框，所以超时给得长）。阻塞，不要在主线程调用。 */
    fun probe(timeoutMs: Long): ProbeResult

    /** 以特权身份执行一条一次性 shell 命令并等它结束（落地、清理用）。阻塞。拉不起进程时抛 [IOException]。 */
    fun run(command: String, timeoutMs: Long): CommandResult

    /** 以特权身份拉起一条长驻命令（特权宿主）。返回的进程还没有开始读写，要先 [PrivProcess.attach]。拉不起进程时抛 [IOException]。 */
    fun spawn(command: String): PrivProcess
}

/** 探测结果。 */
sealed class ProbeResult {
    /** 通道可用，且给出的身份是 [uid]（su 通道只有 0 才算可用）。 */
    data class Available(val uid: Int) : ProbeResult()

    /** 设备上没有 su。 */
    object NotInstalled : ProbeResult() {
        override fun toString() = "NotInstalled"
    }

    /** 有，但不给这个 App：用户拒绝、没有授权、或 su 给出的不是 root。 */
    data class Denied(val detail: String) : ProbeResult()

    /** 其他失败：超时（授权对话框没人点）、su 守护没就绪、输出读不懂。 */
    data class Failed(val detail: String) : ProbeResult()
}

/** 一次性命令的结果。 */
data class CommandResult(val exit: Int, val stdout: String, val stderr: String, val timedOut: Boolean) {
    val ok: Boolean get() = !timedOut && exit == 0
}

/**
 * 一个被拉起的特权进程：只有标准输入输出三根管道。
 * 读写发生在各自的线程里，回调也在那些线程上——使用者（[PrivSession]）负责把它们转到自己的串行执行器上。
 */
interface PrivProcess {
    interface Listener {
        /** 标准输出的一行（协议行）。 */
        fun onStdout(line: String)

        /** 标准错误的一行（诊断文字）。 */
        fun onStderr(line: String)

        /** 进程已经结束，标准输出与标准错误都读完了。每个进程恰好调用一次。 */
        fun onExit(code: Int)
    }

    /** 开始读管道并回调。只能调用一次。 */
    fun attach(listener: Listener)

    /** 向标准输入写一行；管道已断返回 false。 */
    fun writeLine(line: String): Boolean

    /** 强制结束进程（su 客户端被杀后，特权宿主会读到标准输入 EOF 而自行退出）。可重复调用。 */
    fun destroy()
}

/** 拉起一个本地进程。su 通道用它，测试用假的。 */
fun interface ProcessSpawner {
    /** 拉不起（找不到可执行文件、没有权限）抛 [IOException]。 */
    fun spawn(argv: List<String>): PrivProcess
}

/** 真实的进程拉起：java.lang.Process + 三个读写线程。 */
object JavaProcessSpawner : ProcessSpawner {
    override fun spawn(argv: List<String>): PrivProcess = JavaPrivProcess(ProcessBuilder(argv).redirectErrorStream(false).start())
}

private class JavaPrivProcess(private val p: Process) : PrivProcess {
    private val stdin: OutputStream = p.outputStream
    private val lock = Any()

    override fun attach(listener: PrivProcess.Listener) {
        val out = Thread({ LineReader.read(p.inputStream, listener::onStdout) }, "priv-stdout").apply { isDaemon = true }
        val err = Thread({ LineReader.read(p.errorStream, listener::onStderr) }, "priv-stderr").apply { isDaemon = true }
        out.start()
        err.start()
        Thread({
            val code = try {
                p.waitFor()
            } catch (e: InterruptedException) {
                -1
            }
            // 进程退出后管道里可能还有没读完的输出：等两个读线程收尾（有上限，管道被孙进程占着时不能永远等）
            out.join(2000)
            err.join(2000)
            listener.onExit(code)
        }, "priv-wait").apply { isDaemon = true }.start()
    }

    override fun writeLine(line: String): Boolean = synchronized(lock) {
        try {
            stdin.write((line + "\n").toByteArray(Charsets.UTF_8))
            stdin.flush()
            true
        } catch (e: IOException) {
            false
        }
    }

    override fun destroy() {
        try {
            stdin.close()
        } catch (_: IOException) {
        }
        p.destroyForcibly()
    }
}

/**
 * 按行读一个流，单行有长度上限：特权宿主是我们自己的进程，一行不会超过约 100 KiB，
 * 但「读到无换行的巨量输出」不能把 App 的内存撑爆——超长的行只保留开头并加一个标记，其余丢弃到下一个换行。
 */
object LineReader {
    const val MAX_LINE_CHARS = 1 shl 20
    const val TRUNCATED = "…（该行过长，已截断）"

    fun read(stream: InputStream, sink: (String) -> Unit) {
        val reader = stream.bufferedReader(Charsets.UTF_8)
        val sb = StringBuilder()
        var truncated = false
        try {
            while (true) {
                val c = reader.read()
                if (c < 0) break
                if (c == '\n'.code) {
                    emit(sb, truncated, sink)
                    sb.setLength(0)
                    truncated = false
                } else if (c != '\r'.code) {
                    if (sb.length < MAX_LINE_CHARS) sb.append(c.toChar()) else truncated = true
                }
            }
            if (sb.isNotEmpty()) emit(sb, truncated, sink) // 最后一行没有换行
        } catch (_: IOException) {
            // 进程被杀、管道断了：当作读完
        }
    }

    private fun emit(sb: StringBuilder, truncated: Boolean, sink: (String) -> Unit) {
        sink(if (truncated) sb.toString() + TRUNCATED else sb.toString())
    }
}

/**
 * su 通道：`su -c <命令>`。Magisk、KernelSU、SuperSU、AOSP 的 su 都认这个写法。
 *
 * 探测用 `id`：只有退出码 0 且输出里 uid=0 才算可用——su 在某些环境里会「成功」地以别的身份运行（例如被限制的 su），
 * 那不是 root，不能拿来当特权宿主。
 */
class SuChannel(
    private val spawner: ProcessSpawner = JavaProcessSpawner,
    /** su 可执行文件（默认走 PATH 里的 su）。 */
    private val su: String = "su",
) : PrivChannel {
    override val provider: String get() = PrivProvider.SU

    override fun probe(timeoutMs: Long): ProbeResult {
        val r = try {
            run("id", timeoutMs)
        } catch (e: IOException) {
            return classifySpawnError(e)
        }
        return classifyProbe(r, timeoutMs)
    }

    override fun run(command: String, timeoutMs: Long): CommandResult {
        val proc = spawner.spawn(listOf(su, "-c", command))
        val collector = Collector()
        proc.attach(collector)
        if (!collector.await(timeoutMs)) {
            proc.destroy()
            return CommandResult(-1, collector.stdout(), collector.stderr(), timedOut = true)
        }
        return CommandResult(collector.exit, collector.stdout(), collector.stderr(), timedOut = false)
    }

    override fun spawn(command: String): PrivProcess = spawner.spawn(listOf(su, "-c", command))

    /** 收集一次性命令的输出（上限与 [LineReader] 一致，再多的输出也只留前 64 KiB，够诊断用）。 */
    private class Collector : PrivProcess.Listener {
        private val out = StringBuilder()
        private val err = StringBuilder()
        private val done = CountDownLatch(1)

        @Volatile
        var exit: Int = -1

        override fun onStdout(line: String) = synchronized(out) { append(out, line) }
        override fun onStderr(line: String) = synchronized(err) { append(err, line) }
        override fun onExit(code: Int) {
            exit = code
            done.countDown()
        }

        fun await(timeoutMs: Long): Boolean = done.await(timeoutMs, TimeUnit.MILLISECONDS)
        fun stdout(): String = synchronized(out) { out.toString() }
        fun stderr(): String = synchronized(err) { err.toString() }

        private fun append(sb: StringBuilder, line: String) {
            if (sb.length < MAX_COLLECT) sb.append(line).append('\n')
        }
    }

    companion object {
        private const val MAX_COLLECT = 64 * 1024
        private val UID = Regex("""uid=(\d+)""")

        /** 拉不起 su 进程的原因分类：找不到 → 没装；没有执行权限 → 不给这个 App；其他 → 失败。 */
        fun classifySpawnError(e: IOException): ProbeResult {
            val msg = e.message.orEmpty()
            return when {
                msg.contains("error=2") || msg.contains("No such file", ignoreCase = true) -> ProbeResult.NotInstalled
                msg.contains("error=13") || msg.contains("Permission denied", ignoreCase = true) -> ProbeResult.Denied("设备上有 su，但这个 App 没有执行它的权限")
                else -> ProbeResult.Failed("无法运行 su：$msg")
            }
        }

        fun classifyProbe(r: CommandResult, timeoutMs: Long): ProbeResult {
            if (r.timedOut) {
                return ProbeResult.Failed("等待 su 授权超过 ${timeoutMs / 1000} 秒：root 管理器的授权对话框可能没有点，请在其中允许后重试")
            }
            val said = (r.stderr + r.stdout).trim()
            if (r.exit != 0) {
                val deniedWords = listOf("denied", "not allowed", "permission", "rejected", "拒绝", "unauthorized")
                val denied = deniedWords.any { said.contains(it, ignoreCase = true) }
                val tail = said.lines().lastOrNull().orEmpty().take(120)
                return if (denied) ProbeResult.Denied(tail.ifEmpty { "su 拒绝了这个 App" })
                else ProbeResult.Failed("su 退出码 ${r.exit}" + if (tail.isNotEmpty()) "：$tail" else "")
            }
            val uid = UID.find(r.stdout)?.groupValues?.get(1)?.toIntOrNull()
                ?: return ProbeResult.Failed("su 的输出读不懂（期望 id 命令的 uid=…）：${said.take(120)}")
            return if (uid == 0) ProbeResult.Available(0) else ProbeResult.Denied("su 运行了，但给出的身份不是 root（uid=$uid）")
        }
    }
}

/** 拼进 shell 命令的字符串的安全处理：路径只接受不需要转义的字符，其他一律拒绝，而不是靠转义去赌。 */
object ShellQuote {
    private val SAFE_PATH = Regex("""/[A-Za-z0-9/._=~+:@%,-]*""")

    /** 单引号引起来（内部的单引号写成 '\''）。 */
    fun quote(s: String): String = "'" + s.replace("'", "'\\''") + "'"

    /** 绝对路径且只含安全字符、不含 `..` 段；否则抛 [IllegalArgumentException]。返回原值，便于链式使用。 */
    fun safePath(path: String): String {
        require(SAFE_PATH.matches(path)) { "路径含不支持的字符（只接受字母数字与 / . _ = ~ + : @ % , -）：${path.take(60)}" }
        require(path.split('/').none { it == ".." }) { "路径不能含 ..：${path.take(60)}" }
        return path
    }
}
