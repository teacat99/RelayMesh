package io.relaymesh.agent

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ApplicationInfo
import android.content.pm.ServiceInfo
import android.graphics.drawable.Icon
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper

/**
 * 特权宿主的前台服务（#372 阶段 2）：让 App 进程活着（特权宿主进程的标准输入输出管道连在 App 进程上，
 * App 进程没了，宿主会读到 EOF 而自行退出），并把监督者的状态显示成常驻通知。
 *
 * 真正的逻辑都在 [PrivSupervisor]（进程级单例，见 [PrivRuntime]）；这里只做 Android 生命周期的事：
 * 进前台、更新通知、监督者回到「不再需要」的状态时退出。与 [AgentService]（Native 宿主）互不依赖——两个宿主各有各的服务与通知。
 *
 * 「用户希望它运行」（[PrivSettings.enabled]）是持久的：点「启用」置 true；点「停用」置 false。
 * 系统杀掉进程后的粘性重启与开机自启都据此决定要不要拉起；通道不可用 / 失败时服务退出但不清除它，下次开机仍会再试。
 *
 * 保活（#428）：失败分两种（[PrivRetry]）——要用户处理的（没有 su、被拒绝、配置不对）记下 [PrivPrefs.needsUser]，保活不在后台反复重试；
 * 多半暂时的（探测超时、落地出错、连续异常退出）交给 [KeepAlive] 的巡检按退避阶梯隔一阵子再拉起。
 * 系统不允许后台启动前台服务时同样不放弃：记下并发「点一下恢复」通知。服务被销毁、最近任务被划掉时让 [KeepAlive] 很快再巡检一次。
 */
class PrivService : Service() {
    private val handler = Handler(Looper.getMainLooper())

    /** 已经调用过 startForeground（之后才能更新通知）。主线程读写。 */
    private var foreground = false
    private var lastText: String? = null

    /** 用户点了停用：监督者回到未运行时服务就退出。主线程读写。 */
    private var stopRequested = false

    /** 上一次写进设备日志的阶段：只在变化时写。主线程读写。 */
    private var loggedPhase: PrivPhase? = null

    private val onSnap: (PrivSnapshot) -> Unit = { s -> handler.post { onSnapshot(s) } }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        ensureChannel(this)
        PrivRuntime.addListener(onSnap)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            DeviceLog.i(TAG, "收到停用命令")
            stopRequested = true
            PrivPrefs.setEnabled(this, false)
            PrivRuntime.stop()
            onSnapshot(PrivRuntime.snapshot()) // 本来就没在运行的话，这里直接收尾
            return START_NOT_STICKY
        }
        DeviceLog.i(TAG, if (intent == null) "系统粘性重启了服务" else "收到启动命令（开机=${intent.getBooleanExtra(EXTRA_BOOT, false)}）")

        // startForegroundService() 之后系统只给几秒钟：先进前台，再去启动监督者。
        if (!enterForeground(getString(R.string.notif_priv_starting))) {
            // 不清「启用」（见类注释）：这不是配置错误，系统一允许（App 回到前台、巡检、通知点击）就能再拉起。
            PrivPrefs.setLastError(this, "系统暂时不允许在后台启动前台服务，打开 App 后会自动恢复")
            KeepAlive.noteBlocked(this, "特权", null)
            stopSelf()
            return START_NOT_STICKY
        }
        if (intent == null && !PrivPrefs.load(this).enabled) {
            // 系统在杀掉进程后重启了本服务，而用户并没有要求它运行（比如已经停用过）：不拉起。
            DeviceLog.i(TAG, "粘性重启但用户没有启用特权宿主：不拉起")
            leaveForeground()
            stopSelf()
            return START_NOT_STICKY
        }

        stopRequested = false
        PrivPrefs.setLastError(this, "")
        // 粘性重启（intent 为空）与开机自启一样：su 守护可能还没就绪，探测多试几次
        val boot = intent?.getBooleanExtra(EXTRA_BOOT, false) ?: true
        // 实验开关只有调试版才认：正式构建里任何人都不能借一个 extra 绕开 su
        val lab = isDebuggable() && intent?.getBooleanExtra(EXTRA_LAB, false) == true
        PrivRuntime.start(this, lab, boot)
        return START_STICKY
    }

    /** 用户从最近任务里划掉 App：不少 ROM 会连带结束进程。仍启用就让 [KeepAlive] 很快再巡检一次（闹钟在进程被杀后仍然有效）。 */
    override fun onTaskRemoved(rootIntent: Intent?) {
        super.onTaskRemoved(rootIntent)
        if (keepAliveWorthwhile()) {
            DeviceLog.i(TAG, "最近任务被划掉，特权宿主仍启用：很快再巡检")
            KeepAlive.scheduleSoon(this, KEEPALIVE_SOON_MS, "最近任务被划掉（特权）")
        }
    }

    override fun onDestroy() {
        PrivRuntime.removeListener(onSnap)
        handler.removeCallbacksAndMessages(null)
        DeviceLog.i(TAG, "服务销毁（用户停用=$stopRequested，仍启用=${PrivPrefs.load(this).enabled}）")
        // 被系统销毁（而不是用户停用）时让宿主体面地停下：不留一个没人管的 root 进程（它读到 EOF 也会退出，这里是更早、更干净的一步）。
        // 只在它确实还在忙的时候才动它：不可用 / 失败的状态要原样留给设置页显示原因。
        if (!stopRequested && PrivRuntime.snapshot().phase.active) PrivRuntime.stop()
        // 仍启用且没有「要用户处理」的失败：别等下一个 15 分钟的周期，很快再巡检一次（退避由巡检自己把关，不会反复折腾）
        if (keepAliveWorthwhile()) KeepAlive.scheduleSoon(this, KEEPALIVE_SOON_MS, "特权服务被销毁")
        super.onDestroy()
    }

    /** 值得让保活再看一眼：用户没有主动停用、仍然启用，并且上一次失败不是「要用户处理」的。 */
    private fun keepAliveWorthwhile(): Boolean = !stopRequested && PrivPrefs.load(this).enabled && !PrivPrefs.needsUser(this)

    // ------------------------------------------------------------------ 监督者状态 → 通知 / 生命周期

    private fun onSnapshot(s: PrivSnapshot) {
        if (s.phase != loggedPhase) {
            // 只在阶段变化时写设备日志：运行中状态每 2 秒更新一次，不刷屏
            loggedPhase = s.phase
            DeviceLog.i(TAG, "状态 → ${s.phase}${if (s.detail.isEmpty()) "" else "：" + s.detail.take(200)}")
        }
        val text = PrivText.notification(s)
        when (s.phase) {
            PrivPhase.OFF -> {
                if (stopRequested || !PrivPrefs.load(this).enabled) {
                    leaveForeground()
                    stopSelf()
                } else {
                    updateNotification(text)
                }
            }
            PrivPhase.UNAVAILABLE, PrivPhase.FAILED -> {
                // 记下原因（通知被拒绝时设置页仍能看到），留一条可划掉的说明，然后退出；「启用」仍然保持。
                // 要用户处理的失败：保活不在后台重试，下次开机 / 用户重新启用才再试；暂时性的失败：保活会按退避阶梯隔一阵子再拉起。
                val needsUser = s.retry == PrivRetry.USER
                PrivPrefs.setNeedsUser(this, needsUser)
                DeviceLog.w(TAG, if (needsUser) "失败，需要用户处理，保活不再自动重试" else "失败，保活会隔一阵子再试")
                PrivPrefs.setLastError(this, "${PrivText.title(s)}：${s.detail}")
                showNotice(text)
                leaveForeground()
                stopSelf()
            }
            else -> {
                if (s.phase == PrivPhase.RUNNING) PrivPrefs.setNeedsUser(this, false)
                updateNotification(text)
            }
        }
    }

    private fun isDebuggable(): Boolean = (applicationInfo.flags and ApplicationInfo.FLAG_DEBUGGABLE) != 0

    // ------------------------------------------------------------------ 通知

    /** 进入前台（带通知）；被系统拒绝（如 Android 12+ 从后台启动）返回 false。 */
    private fun enterForeground(text: String): Boolean {
        if (foreground) return true
        val n = buildNotification(text, ongoing = true)
        return try {
            if (Build.VERSION.SDK_INT >= 34) {
                startForeground(NOTIFICATION_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
            } else {
                startForeground(NOTIFICATION_ID, n)
            }
            foreground = true
            lastText = text
            true
        } catch (e: RuntimeException) {
            // ForegroundServiceStartNotAllowedException（IllegalStateException）/ SecurityException 等
            false
        }
    }

    private fun leaveForeground() {
        if (foreground) {
            stopForeground(STOP_FOREGROUND_REMOVE)
            foreground = false
        }
        lastText = null
        getSystemService(NotificationManager::class.java).cancel(NOTIFICATION_ID)
    }

    private fun updateNotification(text: String) {
        if (!foreground || text == lastText) return
        lastText = text
        getSystemService(NotificationManager::class.java).notify(NOTIFICATION_ID, buildNotification(text, ongoing = true))
    }

    /** 一条普通（可划掉）的通知：说明特权宿主为什么停了。通知权限被拒绝时静默无效。 */
    private fun showNotice(text: String) {
        getSystemService(NotificationManager::class.java).notify(NOTICE_ID, buildNotification(text, ongoing = false))
    }

    private fun buildNotification(text: String, ongoing: Boolean): Notification {
        val open = PendingIntent.getActivity(
            this, 0,
            Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val b = Notification.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_agent)
            .setContentTitle(getString(if (ongoing) R.string.notif_priv_title else R.string.notif_priv_stopped_title))
            .setContentText(text)
            .setStyle(Notification.BigTextStyle().bigText(text))
            .setContentIntent(open)
            .setOnlyAlertOnce(true)
        if (ongoing) {
            val stop = PendingIntent.getService(
                this, 2,
                Intent(this, PrivService::class.java).setAction(ACTION_STOP),
                PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
            )
            val action = Notification.Action.Builder(
                Icon.createWithResource(this, R.drawable.ic_stat_agent),
                getString(R.string.notif_priv_action_stop),
                stop,
            ).build()
            b.setOngoing(true).setCategory(Notification.CATEGORY_SERVICE).addAction(action)
            if (Build.VERSION.SDK_INT >= 31) b.setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE)
        } else {
            b.setAutoCancel(true)
        }
        return b.build()
    }

    companion object {
        const val ACTION_START = "io.relaymesh.agent.PRIV_START"
        const val ACTION_STOP = "io.relaymesh.agent.PRIV_STOP"

        /** 开机自启 / 粘性重启：探测多试几次。 */
        const val EXTRA_BOOT = "boot"

        /** 实验模式（只有调试版认）：不经 su，App 以自己的身份拉起特权宿主，验证整条管线。 */
        const val EXTRA_LAB = "lab"

        private const val TAG = "PrivService"
        private const val CHANNEL_ID = "priv_status"
        private const val NOTIFICATION_ID = 3
        private const val NOTICE_ID = 4

        /** 服务被销毁 / 最近任务被划掉之后，多久再让保活巡检一次。 */
        private const val KEEPALIVE_SOON_MS = 5_000L

        /** 启动（或确保在运行）。要在前台，或在系统允许的场景（开机广播、通知动作）里调用。 */
        fun start(ctx: Context, boot: Boolean = false) {
            ctx.startForegroundService(Intent(ctx, PrivService::class.java).setAction(ACTION_START).putExtra(EXTRA_BOOT, boot))
        }

        /** 请求停用（服务没在运行时会被临时拉起、什么也不做就退出）。 */
        fun stop(ctx: Context) {
            ctx.startService(Intent(ctx, PrivService::class.java).setAction(ACTION_STOP))
        }

        private fun ensureChannel(ctx: Context) {
            val nm = ctx.getSystemService(NotificationManager::class.java)
            if (nm.getNotificationChannel(CHANNEL_ID) != null) return
            val ch = NotificationChannel(CHANNEL_ID, ctx.getString(R.string.notif_priv_channel_name), NotificationManager.IMPORTANCE_LOW)
            ch.description = ctx.getString(R.string.notif_priv_channel_desc)
            ch.setShowBadge(false)
            nm.createNotificationChannel(ch)
        }
    }
}
