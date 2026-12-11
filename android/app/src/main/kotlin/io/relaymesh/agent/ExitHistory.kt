package io.relaymesh.agent

import android.app.ActivityManager
import android.content.Context
import android.os.Build

/**
 * 上一次（以及更早几次）App 进程是怎么结束的（#428）：Android 11（API 30）起系统记录每个进程的退出原因，
 * 「被系统因内存不足结束」「被厂商后台管理用信号杀掉」「用户划掉 / 强制停止」「崩溃」在这里能分清——
 * 这正是「后台保活没做好」最需要的证据。API 30 以下没有这个记录，返回空。
 *
 * 只在进程启动时（[RelayMeshApp]）把「自上次记录之后新增的」写进 [DeviceLog]，每条只写一次；界面也可以随时取最近几条显示。
 */
object ExitHistory {
    private const val PREFS = "exit_history"
    private const val KEY_LAST_TS = "last_ts"
    private const val MAX = 8

    /** 把新增的退出记录写进设备日志，返回写了几条。 */
    fun record(ctx: Context): Int {
        if (Build.VERSION.SDK_INT < 30) return 0
        val app = ctx.applicationContext
        val prefs = app.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        val seen = prefs.getLong(KEY_LAST_TS, 0L)
        val infos = try {
            app.getSystemService(ActivityManager::class.java).getHistoricalProcessExitReasons(app.packageName, 0, MAX)
        } catch (e: Exception) {
            DeviceLog.w("ExitHistory", "读取进程退出记录失败", e)
            return 0
        }
        var newest = seen
        var n = 0
        // 系统返回的是新 → 旧；写日志按旧 → 新，这样日志里的次序与时间一致
        for (info in infos.sortedBy { it.timestamp }) {
            if (info.timestamp <= seen) continue
            DeviceLog.w("ExitHistory", ExitText.line(ExitText.Record.from(info)))
            if (info.timestamp > newest) newest = info.timestamp
            n++
        }
        if (newest != seen) prefs.edit().putLong(KEY_LAST_TS, newest).apply()
        return n
    }

    /** 本机的 Android 版本是否记录进程退出原因（API 30 起）；不支持时诊断区要明说，免得空着让人以为「没有被杀过」。 */
    fun supported(): Boolean = Build.VERSION.SDK_INT >= 30

    /** 最近几条（新 → 旧），给设置页的诊断区显示。 */
    fun recentLines(ctx: Context): List<String> {
        if (Build.VERSION.SDK_INT < 30) return emptyList()
        val app = ctx.applicationContext
        return try {
            app.getSystemService(ActivityManager::class.java).getHistoricalProcessExitReasons(app.packageName, 0, MAX)
                .map { ExitText.line(ExitText.Record.from(it)) }
        } catch (_: Exception) {
            emptyList()
        }
    }
}

/** 退出记录的文字化（纯函数，可单测；不依赖 [android.app.ApplicationExitInfo] 的类型）。 */
object ExitText {
    data class Record(
        val timestampMs: Long,
        val pid: Int,
        val processName: String,
        val reason: Int,
        val status: Int,
        val importance: Int,
        val description: String,
        val rssKb: Long,
    ) {
        companion object {
            @android.annotation.TargetApi(30)
            fun from(i: android.app.ApplicationExitInfo): Record = Record(
                timestampMs = i.timestamp,
                pid = i.pid,
                processName = i.processName,
                reason = i.reason,
                status = i.status,
                importance = i.importance,
                description = i.description.orEmpty(),
                rssKb = i.rss,
            )
        }
    }

    /** `ApplicationExitInfo.REASON_*` 的中文说明（常量值是公开 API，直接写数字，免得单测依赖 Android 类）。 */
    fun reasonName(reason: Int): String = when (reason) {
        1 -> "进程自己退出"
        2 -> "被信号结束（常见于厂商的后台管理 / 清理，或内核杀进程）"
        3 -> "内存不足被系统结束"
        4 -> "Java 崩溃"
        5 -> "原生代码崩溃"
        6 -> "无响应（ANR）"
        7 -> "初始化失败"
        8 -> "权限变更导致结束"
        9 -> "占用资源过多被系统结束"
        10 -> "用户请求结束（如强制停止、从最近任务划掉并被清理）"
        11 -> "用户在系统里停止了应用"
        12 -> "依赖的进程结束了"
        13 -> "其他原因"
        14 -> "被系统冻结后结束"
        15 -> "应用状态变更（如被停用）"
        16 -> "应用被更新"
        else -> "未知原因"
    }

    /**
     * `RunningAppProcessInfo.IMPORTANCE_*`：被结束那一刻进程的重要性（前台服务被杀与缓存进程被杀意义完全不同）。
     * 公开常量：FOREGROUND=100、FOREGROUND_SERVICE=125、TOP_SLEEPING=150、VISIBLE=200、PERCEPTIBLE=230、SERVICE=300、CANT_SAVE_STATE=350、CACHED=400、GONE=1000；
     * 这里按区间归类（厂商 ROM 偶尔会给出区间内的中间值）。
     */
    fun importanceName(importance: Int): String = when {
        importance <= 100 -> "前台"
        importance <= 125 -> "前台服务"
        importance <= 150 -> "顶部休眠"
        importance <= 200 -> "可见"
        importance <= 230 -> "可感知"
        importance <= 300 -> "后台服务"
        importance <= 350 -> "后台（不能保存状态）"
        importance <= 400 -> "缓存（后台）"
        else -> "已退出"
    }

    fun line(r: Record): String {
        val ts = java.text.SimpleDateFormat("MM-dd HH:mm:ss", java.util.Locale.US).format(java.util.Date(r.timestampMs))
        val sb = StringBuilder()
        sb.append("$ts 进程 ${r.processName}（pid ${r.pid}）：${reasonName(r.reason)}（${r.reason}）")
        sb.append("；结束时的重要性：${importanceName(r.importance)}（${r.importance}）")
        if (r.status != 0) sb.append("；状态码 ${r.status}")
        if (r.rssKb > 0) sb.append("；内存 ${r.rssKb / 1024} MB")
        if (r.description.isNotBlank()) sb.append("；说明：${r.description.trim().take(160)}")
        return sb.toString()
    }
}
