package io.relaymesh.agent

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.graphics.drawable.Icon
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import java.util.concurrent.Executors

/**
 * 常驻的前台服务：Agent 的连接就在这个进程里（Go 的 c-shared 库，经 [AgentNative] 调用）。
 *
 * 职责很窄：按设置页保存的配置启动 / 停止库、把库的状态同步到常驻通知、在库自己失败退出时收尾。
 * 连接、重连、会话、权限边界全都在库里（现成的 Agent，行为与桌面端一致），这里不重复实现。
 *
 * 线程：库的启动与停止在单线程执行器里串行（停止可能要等几秒，不能占主线程）；状态轮询在主线程，读的是库里受锁保护的快照，不阻塞。
 * 「代」（[generation]）：每次收到启动 / 停止命令加一；异步收尾的动作只在自己仍是最新一代时才退出服务，
 * 这样「刚点停止又马上点启动」不会被上一次停止的收尾误杀。
 *
 * 「用户希望它在运行」（[AgentSettings.wanted]）是持久的：点「启用连接」置 true；点「停止」、或库自己硬失败退出（地址写错、身份损坏这类
 * 重试也没用的错误；网络类的失败库内部会一直重试，不会走到这里）置 false。系统杀掉进程后的粘性重启与开机自启都据此决定要不要拉起。
 *
 * 保活（#428）：**系统不允许后台启动前台服务**（Android 12+ 的粘性重启常撞上这条）不算「失败」，不清掉 wanted——否则被杀一次就再也起不来，
 * 要用户手动再点一遍。此时记下原因、发「点一下恢复」的通知，并由 [KeepAlive] 的巡检在 App 回到前台 / 系统允许时自动拉起。
 * 服务被销毁、最近任务被划掉时也让 [KeepAlive] 很快再巡检一次。
 */
class AgentService : Service() {
    private val handler = Handler(Looper.getMainLooper())
    private val worker = Executors.newSingleThreadExecutor()

    /** 已经调用过 startForeground（之后才能更新通知，否则会留下一条不会随服务消失的通知）。主线程读写。 */
    private var foreground = false
    private var lastText: String? = null

    /** 库已被要求启动、正在被轮询。主线程读写。 */
    private var polling = false

    /** 命令的代号，主线程读写。 */
    private var generation = 0

    @Volatile
    private var stopRequested = false

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        ensureChannel(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val gen = ++generation
        if (intent?.action == ACTION_STOP) {
            DeviceLog.i(TAG, "收到停止命令")
            stopAgentAndExit(gen)
            return START_NOT_STICKY
        }
        val sticky = intent == null
        DeviceLog.i(TAG, if (sticky) "系统粘性重启了服务" else "收到启动命令")

        // startForegroundService() 之后系统只给几秒钟：先进前台，再去启动库。
        if (!enterForeground(getString(R.string.notif_starting))) {
            // 不清 wanted（见类注释）：这不是配置错误，系统一允许（App 回到前台、巡检、通知点击）就能再拉起。
            AgentPrefs.setLastError(this, "系统暂时不允许在后台启动前台服务，打开 App 后会自动恢复")
            KeepAlive.noteBlocked(this, "Native", null)
            stopSelf()
            return START_NOT_STICKY
        }

        val settings = AgentPrefs.load(this)
        if (sticky && !settings.wanted) {
            // 系统在杀掉进程后重启了本服务，而用户并没有要求它运行（比如已经手动停止过）：不拉起。
            DeviceLog.i(TAG, "粘性重启但用户没有启用连接：不拉起")
            leaveForeground()
            stopSelf()
            return START_NOT_STICKY
        }

        stopRequested = false
        polling = false
        KeepAlive.markNativeRun(this)
        AgentPrefs.setLastError(this, "")
        worker.execute { startAgent(settings, gen) }
        return START_STICKY
    }

    /** 用户从最近任务里划掉 App：不少 ROM 会连带结束进程。已启用就让 [KeepAlive] 很快再巡检一次（闹钟在进程被杀后仍然有效）。 */
    override fun onTaskRemoved(rootIntent: Intent?) {
        super.onTaskRemoved(rootIntent)
        if (AgentPrefs.load(this).wanted && !stopRequested) {
            DeviceLog.i(TAG, "最近任务被划掉，连接仍启用：很快再巡检")
            KeepAlive.scheduleSoon(this, KEEPALIVE_SOON_MS, "最近任务被划掉")
        }
    }

    override fun onDestroy() {
        handler.removeCallbacksAndMessages(null)
        val wanted = AgentPrefs.load(this).wanted
        DeviceLog.i(TAG, "服务销毁（用户停止=$stopRequested，仍启用=$wanted）")
        // 被系统销毁（而不是用户主动停止）时让库体面地停下，不留一个没人管的连接。
        if (!stopRequested && AgentNative.available && AgentStatus.parse(AgentNative.status()).running) {
            worker.execute { AgentNative.stop(DESTROY_STOP_WAIT_MS) }
        }
        // 用户仍希望它运行：别等下一个 15 分钟的周期，很快再巡检一次
        if (!stopRequested && wanted) KeepAlive.scheduleSoon(this, KEEPALIVE_SOON_MS, "服务被销毁")
        worker.shutdown()
        super.onDestroy()
    }

    // ------------------------------------------------------------------ 启动

    /** 在 worker 线程里启动库（库的 start 本身不阻塞）。 */
    private fun startAgent(settings: AgentSettings, gen: Int) {
        val problems = settings.validate()
        if (problems.isNotEmpty()) {
            fail("配置不完整：${problems.first()}", gen)
            return
        }
        if (!AgentNative.available) {
            fail("无法加载原生库：${AgentNative.loadError}", gen)
            return
        }
        if (AgentStatus.parse(AgentNative.status()).running) {
            // 已经在运行（服务被重复启动）：不重启，只确保轮询在跑——重启会中断进行中的会话。
            DeviceLog.i(TAG, "原生库已在运行，不重启")
            handler.post { beginPolling(gen) }
            return
        }
        val err = AgentNative.start(settings.toNativeJson(AgentEnv.runtimeEnv(this)))
        if (err.isNotEmpty()) {
            fail("启动失败：$err", gen)
            return
        }
        DeviceLog.i(TAG, "原生库已启动")
        handler.post { beginPolling(gen) }
    }

    /** 启动没成功：记下「不再希望运行」与原因（通知被拒绝时设置页仍能看到），然后退出。可在任意线程调用。 */
    private fun fail(reason: String, gen: Int) {
        DeviceLog.e(TAG, "启动失败，不再要求运行：$reason")
        AgentPrefs.setWanted(this, false)
        AgentPrefs.setLastError(this, reason)
        handler.post {
            if (gen != generation) return@post
            showNotice(reason)
            leaveForeground()
            stopSelf()
        }
    }

    // ------------------------------------------------------------------ 轮询

    private val poll = object : Runnable {
        override fun run() {
            if (!polling || stopRequested) return
            onStatus(AgentStatus.parse(AgentNative.status()))
            if (polling && !stopRequested) handler.postDelayed(this, POLL_MS)
        }
    }

    private fun beginPolling(gen: Int) {
        if (gen != generation || stopRequested) return
        handler.removeCallbacks(poll) // 同一个 Runnable 重复 post 不会去重：先清掉旧的循环，免得轮询频率翻倍
        polling = true
        handler.post(poll)
    }

    private fun onStatus(st: AgentStatus) {
        if (st.state == AgentStatus.STOPPED) {
            // 我们要求它运行，它却自己停了：硬失败（见类注释）。库的最后一行日志已经在 st.exit 里。
            val text = StatusText.notification(st)
            DeviceLog.e(TAG, "库自己停了，不再要求运行：$text")
            polling = false
            AgentPrefs.setWanted(this, false)
            AgentPrefs.setLastError(this, text)
            showNotice(text)
            leaveForeground()
            stopSelf()
            return
        }
        updateNotification(StatusText.notification(st))
    }

    // ------------------------------------------------------------------ 停止

    private fun stopAgentAndExit(gen: Int) {
        stopRequested = true
        polling = false
        handler.removeCallbacks(poll)
        AgentPrefs.setWanted(this, false)
        updateNotification(getString(R.string.notif_stopping))
        worker.execute {
            if (AgentNative.available) AgentNative.stop(STOP_WAIT_MS)
            handler.post {
                if (gen != generation) return@post // 其间又来了新的启动命令：服务留给它
                leaveForeground()
                stopSelf()
            }
        }
    }

    // ------------------------------------------------------------------ 通知

    /** 进入前台（带通知）；被系统拒绝（如 Android 12+ 从后台启动）返回 false。 */
    private fun enterForeground(text: String): Boolean {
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

    /** 一条普通（可划掉）的通知：说明 Agent 为什么停了。通知权限被拒绝时静默无效。 */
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
            .setContentTitle(getString(if (ongoing) R.string.notif_title else R.string.notif_stopped_title))
            .setContentText(text)
            .setStyle(Notification.BigTextStyle().bigText(text))
            .setContentIntent(open)
            .setOnlyAlertOnce(true)
        if (ongoing) {
            val stop = PendingIntent.getService(
                this, 1,
                Intent(this, AgentService::class.java).setAction(ACTION_STOP),
                PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
            )
            val action = Notification.Action.Builder(
                Icon.createWithResource(this, R.drawable.ic_stat_agent),
                getString(R.string.notif_action_stop),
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
        const val ACTION_START = "io.relaymesh.agent.START"
        const val ACTION_STOP = "io.relaymesh.agent.STOP"

        private const val TAG = "AgentService"
        private const val CHANNEL_ID = "agent_status"
        private const val NOTIFICATION_ID = 1
        private const val NOTICE_ID = 2
        private const val POLL_MS = 2000L

        /** 服务被销毁 / 最近任务被划掉之后，多久再让保活巡检一次。 */
        private const val KEEPALIVE_SOON_MS = 5_000L
        private const val STOP_WAIT_MS = 8000
        private const val DESTROY_STOP_WAIT_MS = 2000

        /** 启动（或确保在运行）。要在前台，或在系统允许的场景（开机广播、通知动作）里调用。 */
        fun start(ctx: Context) {
            ctx.startForegroundService(Intent(ctx, AgentService::class.java).setAction(ACTION_START))
        }

        /** 请求停止（服务没在运行时会被临时拉起、什么也不做就退出）。 */
        fun stop(ctx: Context) {
            ctx.startService(Intent(ctx, AgentService::class.java).setAction(ACTION_STOP))
        }

        private fun ensureChannel(ctx: Context) {
            val nm = ctx.getSystemService(NotificationManager::class.java)
            if (nm.getNotificationChannel(CHANNEL_ID) != null) return
            val ch = NotificationChannel(CHANNEL_ID, ctx.getString(R.string.notif_channel_name), NotificationManager.IMPORTANCE_LOW)
            ch.description = ctx.getString(R.string.notif_channel_desc)
            ch.setShowBadge(false)
            nm.createNotificationChannel(ch)
        }
    }
}
