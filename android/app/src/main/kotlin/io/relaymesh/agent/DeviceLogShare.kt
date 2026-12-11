package io.relaymesh.agent

import java.io.File

/**
 * 「允许 Hub 读取设备日志」的开关，以及「Hub 最近一次读取」的记录（#427 第二增量）。纯 java.io，不依赖 Android，可单测。
 *
 * 与 Go 库（internal/agent/device_log.go）约定了两个文件，都放在 Agent 数据目录里：
 *  - `device-log-share`：开关。App 写：内容 `on` 表示允许，没有这个文件就是不允许（默认）。Agent 在每次 Hub 请求时重读它，
 *    所以随时可改、立即生效，也不需要重启连接；Hub 没有任何接口能改它——允不允许只在这台手机上决定。
 *  - `device-log-last`：Agent 每次交出日志之前记下的 JSON `{"at":毫秒时间戳,"src":"device"|"agent"}`，设置页据此显示「Hub 最近一次读取」。
 *
 * 允许之后，Hub 的管理员也只能读最近几行、只读，内容送出前会把密钥、令牌这类敏感串打码，每次读取都进 Hub 的审计（不含内容）。
 */
object DeviceLogShare {
    /** 开关文件名；必须与 Go 的 `agent.DeviceLogSharePath` 一致。 */
    const val SHARE_FILE = "device-log-share"

    /** 「最近一次读取」记录的文件名；必须与 Go 的 `agent.DeviceLogLastPath` 一致。 */
    const val LAST_FILE = "device-log-last"

    private const val ON = "on"
    private const val MAX_READ_BYTES = 4096L

    /** Hub 最近一次读取：时刻（毫秒时间戳）与来源（"device" 设备日志 / "agent" Agent 日志）。 */
    data class LastRead(val atMs: Long, val src: String)

    /** 现在是否允许：开关文件存在、是普通文件、内容（去掉首尾空白）是 `on`。 */
    fun isOn(dataDir: File): Boolean {
        val f = File(dataDir, SHARE_FILE)
        if (!f.isFile || f.length() > MAX_READ_BYTES) return false
        return try {
            f.readText(Charsets.UTF_8).trim() == ON
        } catch (_: Exception) {
            false
        }
    }

    /**
     * 打开或关闭。打开 = 先写临时文件再改名（Agent 读到的要么没有要么是完整的 `on`）；关闭 = 删掉文件。
     * 返回这次操作之后的状态是否就是想要的（磁盘满、目录不可写时为 false，调用方据此提示并把界面开关恢复）。
     */
    fun set(dataDir: File, on: Boolean): Boolean {
        val f = File(dataDir, SHARE_FILE)
        if (!on) {
            f.delete()
            return !f.exists()
        }
        return try {
            dataDir.mkdirs()
            val tmp = File(dataDir, "$SHARE_FILE.tmp")
            tmp.writeText(ON, Charsets.UTF_8)
            if (!tmp.renameTo(f)) {
                tmp.delete()
                false
            } else {
                isOn(dataDir)
            }
        } catch (_: Exception) {
            false
        }
    }

    /** 读「最近一次读取」的记录；没有、读不了、格式不对、时刻不合理都返回 null。 */
    fun lastRead(dataDir: File): LastRead? {
        val f = File(dataDir, LAST_FILE)
        if (!f.isFile || f.length() > MAX_READ_BYTES) return null
        return try {
            parseLast(f.readText(Charsets.UTF_8))
        } catch (_: Exception) {
            null
        }
    }

    /** 解析记录的 JSON（纯函数）：`at` 必须是正的毫秒时间戳，`src` 没有就当空串；格式不对返回 null。 */
    fun parseLast(json: String): LastRead? {
        val o = try {
            JsonLite.parseObject(json)
        } catch (_: IllegalArgumentException) {
            return null
        }
        val at = when (val v = o["at"]) {
            is Long -> v
            is Double -> v.toLong()
            else -> return null
        }
        if (at <= 0L) return null
        return LastRead(at, o["src"] as? String ?: "")
    }

    /** 来源在界面上的叫法；不认识的来源只说「日志」，不把原文贴到界面上。 */
    fun srcLabel(src: String): String = when (src) {
        "device" -> "设备日志"
        "agent" -> "Agent 日志"
        else -> "日志"
    }

    /** 设置页那一行：「Hub 最近一次读取：3 分钟前（设备日志）」。 */
    fun lastText(last: LastRead?, nowMs: Long): String =
        if (last == null) "Hub 最近一次读取：还没有" else "Hub 最近一次读取：${DiagText.ago(nowMs, last.atMs)}（${srcLabel(last.src)}）"
}
