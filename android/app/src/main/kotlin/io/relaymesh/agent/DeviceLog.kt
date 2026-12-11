package io.relaymesh.agent

import android.content.Context
import android.util.Log
import java.io.File
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * 设备端的持久日志（#427 / #428）：App 进程的生命周期、保活巡检的决定、宿主被系统拒绝启动的原因、特权宿主的状态变化，
 * 以及上一次进程是被谁结束的（[ExitHistory]）。
 *
 * 为什么要有它：Go 库的 `agent.log` 只记连接层的事；而「后台被杀、重启不起来、授权后又要重新授权」这类问题发生时
 * 进程已经没了，logcat 也早被滚掉。这份日志写进 App 私有目录（`files/logs/device.log`，最多约 2 × 192 KiB），
 * 每次追加都落盘，进程被杀之前写的内容不会丢；用户可以在设置页复制，也可以打开「允许 Hub 读取设备日志」
 * 让 Hub 经 Agent 取回（见 docs/terminal-operations.md 的 Android 一节）。
 *
 * 不写密钥、令牌、口令、接入配置里的任何秘密（连接地址与证书指纹也不写）；只写状态与原因。
 */
object DeviceLog {
    private const val DIR = "logs"
    private const val FILE = "device.log"
    private const val MAX_BYTES = 192 * 1024L

    @Volatile
    private var store: RollingLog? = null

    @Volatile
    private var path: File? = null

    /**
     * 设备日志文件的位置（App 私有目录）。[init] 与 [AgentEnv.runtimeEnv] 共用这一处，保证写日志的和 Go 库（Hub 读取）指的是同一个文件；
     * 不依赖是否已 [init]，所以进程刚起来、还没初始化时也能算出来。
     */
    fun logFile(ctx: Context): File = File(File(ctx.applicationContext.filesDir, DIR), FILE)

    /** 在 [RelayMeshApp] 里调用一次；没调用时（单测、别的进程）只写 logcat。 */
    fun init(ctx: Context) {
        if (store != null) return
        val f = logFile(ctx)
        path = f
        store = RollingLog(f, MAX_BYTES)
    }

    /** 日志文件（Go 库按路径只读它，用于 Hub 读取）；没初始化返回 null。 */
    fun file(): File? = path

    fun i(tag: String, msg: String) = write('I', tag, msg, null)

    fun w(tag: String, msg: String, t: Throwable? = null) = write('W', tag, msg, t)

    fun e(tag: String, msg: String, t: Throwable? = null) = write('E', tag, msg, t)

    /** 最近的若干行（旧 → 新）。 */
    fun tail(maxLines: Int): String = try {
        store?.tail(maxLines).orEmpty()
    } catch (_: Exception) {
        ""
    }

    fun clear() {
        try {
            store?.clear()
        } catch (_: Exception) {
        }
    }

    private fun write(level: Char, tag: String, msg: String, t: Throwable?) {
        when (level) {
            'E' -> Log.e(tag, msg, t)
            'W' -> Log.w(tag, msg, t)
            else -> Log.i(tag, msg)
        }
        val s = store ?: return
        try {
            s.append(DeviceLogFormat.line(System.currentTimeMillis(), level, tag, msg, t))
        } catch (_: Exception) {
            // 写不进去（磁盘满、目录没了）：日志是辅助，不能让它拖垮主流程
        }
    }
}

/** 一行日志的格式（纯函数，可单测）：`MM-dd HH:mm:ss.SSS L/标签: 内容`，保证单行、有长度上限。 */
object DeviceLogFormat {
    const val MAX_MSG = 1200

    fun line(nowMs: Long, level: Char, tag: String, msg: String, t: Throwable? = null): String {
        val ts = SimpleDateFormat("MM-dd HH:mm:ss.SSS", Locale.US).format(Date(nowMs))
        var body = msg
        if (t != null) body += " | ${t.javaClass.simpleName}: ${t.message.orEmpty()}"
        body = body.replace("\r\n", " ⏎ ").replace('\n', ' ').replace('\r', ' ')
        if (body.length > MAX_MSG) body = body.substring(0, MAX_MSG) + "…(截断)"
        return "$ts $level/$tag: $body"
    }
}
