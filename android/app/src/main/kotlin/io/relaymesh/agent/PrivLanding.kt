package io.relaymesh.agent

import java.io.File
import java.io.IOException
import java.security.MessageDigest

/**
 * 特权宿主的目录布局。root 目录里有两块：bin/<版本>/agentexec（可执行文件，按版本分目录）与 agent/（数据：身份密钥、记录、凭据库）。
 * 数据目录与 App 自己的 Native 宿主完全分开——特权宿主是另一个身份、另一个机器码，在 Hub 上单独启用。
 */
data class PrivPaths(val root: String) {
    val binRoot: String get() = "$root/bin"
    val dataDir: String get() = "$root/agent"
    val homeDir: String get() = "$dataDir/home"
    val tmpDir: String get() = "$dataDir/tmp"

    fun binDir(version: String): String = "$binRoot/${sanitizeVersion(version)}"
    fun exe(version: String): String = "${binDir(version)}/agentexec"

    companion object {
        /** 正式的落点：/data/local/tmp 下以提供者命名的私有目录（特权身份创建，权限 0700）。 */
        fun forProvider(provider: String): PrivPaths = PrivPaths("/data/local/tmp/relaymesh-$provider")

        /** 版本号拼进目录名：只留安全字符，空的 / 全是点的给固定名字。 */
        fun sanitizeVersion(version: String): String {
            val s = version.replace(Regex("[^A-Za-z0-9._-]"), "_").take(64)
            return if (s.isEmpty() || s.all { it == '.' }) "unknown" else s
        }
    }
}

/** 落地的结果。 */
sealed class LandResult {
    /** 特权身份可以执行的路径已就绪。note 是给日志看的说明（复制了 / 复用了）。 */
    data class Ready(val exe: String, val note: String = "") : LandResult()

    data class Failed(val reason: String) : LandResult()
}

/** 把特权宿主可执行文件放到特权身份能执行、别的 App 改不了的位置。阻塞，在 worker 线程调用。 */
interface PrivLander {
    fun land(): LandResult
}

/**
 * 经通道把 libagentexec.so 复制到私有目录并校验摘要（脚本模板见 assets/priv/land.sh）。
 *
 * 为什么要复制：App 的 nativeLibraryDir 属于 App 自己（卸载时才清理，系统升级后路径还可能变），而特权身份执行的东西必须是
 * 「别的 App 改不了」的——复制到只有 root 能进的 0700 目录，再按摘要核对，执行的就是验证过的那份字节。
 */
class CopyLander(
    private val channel: PrivChannel,
    private val paths: PrivPaths,
    private val version: String,
    /** 随 APK 解出来的源文件（nativeLibraryDir 下的 libagentexec.so）。 */
    private val srcPath: String,
    /** 脚本模板文本（assets/priv/land.sh）。 */
    private val template: String,
    private val sha256: (String) -> String = Sha256::ofFile,
    private val timeoutMs: Long = 60_000,
) : PrivLander {
    override fun land(): LandResult {
        val digest = try {
            sha256(srcPath)
        } catch (e: IOException) {
            return LandResult.Failed("读不到随 App 的特权宿主文件（$srcPath）：${e.message}")
        }
        val script = try {
            render(template, paths.binRoot, paths.binDir(version), srcPath, digest)
        } catch (e: IllegalArgumentException) {
            return LandResult.Failed(e.message ?: "无法生成落地脚本")
        }
        val r = try {
            channel.run(script, timeoutMs)
        } catch (e: IOException) {
            return LandResult.Failed("无法经 ${channel.provider} 运行落地命令：${e.message}")
        }
        if (r.timedOut) return LandResult.Failed("落地命令超过 ${timeoutMs / 1000} 秒没有结束")
        val said = r.stdout.lines().firstOrNull { it.startsWith("landed:") }
        if (r.exit == 0 && said != null) return LandResult.Ready(paths.exe(version), said.removePrefix("landed:"))
        val tail = (r.stderr.ifBlank { r.stdout }).trim().lines().lastOrNull().orEmpty().take(160)
        return LandResult.Failed(
            if (r.exit == 3) "复制到 ${paths.binDir(version)} 之后校验失败（摘要不一致）：${tail.ifEmpty { "文件可能在复制时被改动" }}"
            else "落地失败（退出码 ${r.exit}）${if (tail.isNotEmpty()) "：$tail" else ""}"
        )
    }

    companion object {
        private val PLACEHOLDER = Regex("@(BIN|DIR|SRC|SHA)@")
        private val SHA_HEX = Regex("[0-9a-f]{64}")

        /** 渲染落地脚本：全部值先校验，一次替换。任何一个值不安全都抛 [IllegalArgumentException]。 */
        fun render(template: String, bin: String, dir: String, src: String, sha: String): String {
            require(SHA_HEX.matches(sha)) { "摘要不是 64 位小写十六进制" }
            val values = mapOf(
                "BIN" to ShellQuote.safePath(bin),
                "DIR" to ShellQuote.safePath(dir),
                "SRC" to ShellQuote.safePath(src),
                "SHA" to sha,
            )
            return PLACEHOLDER.replace(template) { values.getValue(it.groupValues[1]) }
        }

        /**
         * 清除特权宿主的全部数据（可执行文件、身份密钥、记录）。调用方必须先停掉宿主。
         * 身份密钥一并删除意味着机器码会变：下次启用要在 Hub 上重新批准。
         */
        fun clear(channel: PrivChannel, paths: PrivPaths, timeoutMs: Long = 30_000): CommandResult {
            require(Regex("/data/local/tmp/relaymesh-[a-z]+").matches(paths.root)) { "拒绝清除不在预期位置的目录：${paths.root}" }
            return channel.run("rm -rf ${ShellQuote.quote(paths.root)}", timeoutMs)
        }
    }
}

/** 实验用（只有调试版）：不落地，直接用源文件所在的路径（模拟器上没有 su，App 用自己的身份跑，验证整条管线）。 */
class DirectLander(private val srcPath: String) : PrivLander {
    override fun land(): LandResult = if (File(srcPath).canExecute()) LandResult.Ready(srcPath, "direct") else LandResult.Failed("$srcPath 不存在或不可执行")
}

object Sha256 {
    /** 文件的 sha256（小写十六进制）。 */
    fun ofFile(path: String): String {
        val md = MessageDigest.getInstance("SHA-256")
        File(path).inputStream().use { s ->
            val buf = ByteArray(64 * 1024)
            while (true) {
                val n = s.read(buf)
                if (n < 0) break
                md.update(buf, 0, n)
            }
        }
        return md.digest().joinToString("") { "%02x".format(it) }
    }
}
