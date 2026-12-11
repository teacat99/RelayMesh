package io.relaymesh.agent

import android.app.AlarmManager
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.job.JobInfo
import android.app.job.JobScheduler
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.os.SystemClock
import android.provider.Settings

/**
 * 后台保活的执行层（#428）：决策在 [KeepAlivePolicy]（纯函数），这里只做 Android 的事——
 * 排定巡检（JobScheduler 定时任务 + AlarmManager 闹钟链）、读宿主现状、拉起宿主、把结果写进 [DeviceLog]。
 *
 * 目标是「启用一次就一直用」：用户启用过 Native / 特权宿主而它不在运行时，由巡检把它拉回来。
 * 参考了 ntfy 的做法：定时任务（重启 / 更新后仍在）+ 每次巡检后重新安排的闹钟 + 划掉最近任务 / 服务被销毁时的「很快再看一眼」，
 * 再加上进程被拉起（开机、更新安装、打开 App）时立刻巡检。
 *
 * **系统的限制没法绕过**：Android 12+ 不允许应用在后台启动前台服务，例外只有「App 在前台可见」「开机 / 更新广播」「用户点了通知」
 * 与「用户把 App 加入电池优化白名单」。所以：
 *  - 巡检要拉起宿主却被系统拒绝时，记下原因，并发一条可点的通知「点一下恢复」（点通知会打开 App，那是被允许的）；
 *  - App 一回到前台就巡检并自动恢复；
 *  - 设置页的诊断区把「电池优化白名单」写在最前面——它是后台自动恢复最关键的一个开关。
 * 被「强制停止」的应用在用户再次打开之前不会收到任何广播与闹钟，这是 Android 的规定，也无法恢复。
 */
object KeepAlive {
    private const val TAG = "KeepAlive"
    const val ACTION_TICK = "io.relaymesh.agent.KEEPALIVE_TICK"
    private const val JOB_ID = 428
    private const val PREFS = "keepalive"
    private const val NOTICE_ID = 5
    private const val NOTICE_CHANNEL = "keepalive_notice"

    private const val K_FAILURES = "failures"
    private const val K_LAST_ATTEMPT = "last_attempt"
    private const val K_LAST_BLOCKED = "last_blocked"
    private const val K_NEXT_CHECK = "next_check"
    private const val K_LAST_TICK = "last_tick"
    private const val K_LAST_SRC = "last_src"
    private const val K_LAST_WHY = "last_why"
    private const val K_TICKS = "ticks"
    private const val K_BLOCKED = "blocked_count"
    private const val K_BLOCKED_AT = "blocked_at"
    private const val K_BLOCKED_WHY = "blocked_why"
    private const val K_NATIVE_BOOT = "native_boot"
    private const val K_LOGGED_WHY = "logged_why"
    private const val K_LOGGED_AT = "logged_at"

    /** 「一切正常」这类没有动作的巡检结论，同样的内容最多每小时写一次日志。 */
    private const val QUIET_LOG_MS = 60 * 60_000L

    private fun prefs(ctx: Context) = ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    // ------------------------------------------------------------------ 排定

    /** 进程启动时调用（[RelayMeshApp]）：确保定时任务与闹钟都排着；不在这里拉起宿主（进程可能是被后台广播拉起的）。 */
    fun arm(ctx: Context) {
        val app = ctx.applicationContext
        try {
            scheduleJob(app)
            val now = System.currentTimeMillis()
            val next = prefs(app).getLong(K_NEXT_CHECK, 0L)
            val delay = if (next > now) next - now else KeepAlivePolicy.STEADY_MS
            scheduleAlarm(app, delay)
        } catch (e: Exception) {
            DeviceLog.w(TAG, "排定保活巡检失败", e)
        }
    }

    /** 过一小会儿再巡检一次：划掉最近任务、服务被销毁时调用——进程要是真被杀了，闹钟会把它带回来。 */
    fun scheduleSoon(ctx: Context, delayMs: Long, why: String) {
        val app = ctx.applicationContext
        try {
            scheduleAlarm(app, delayMs.coerceAtLeast(3_000L))
            DeviceLog.i(TAG, "$why：${delayMs / 1000} 秒后再巡检一次")
        } catch (e: Exception) {
            DeviceLog.w(TAG, "$why：排定巡检失败", e)
        }
    }

    private fun scheduleJob(app: Context) {
        val js = app.getSystemService(JobScheduler::class.java) ?: return
        val period = KeepAlivePolicy.STEADY_MS
        val pending = js.getPendingJob(JOB_ID)
        if (pending != null && pending.isPeriodic && pending.intervalMillis == period && pending.isPersisted) return
        val info = JobInfo.Builder(JOB_ID, ComponentName(app, KeepAliveJobService::class.java))
            .setPeriodic(period)
            .setPersisted(true)
            .build()
        val r = js.schedule(info)
        if (r != JobScheduler.RESULT_SUCCESS) DeviceLog.w(TAG, "定时任务没有排上（结果 $r）")
    }

    private fun scheduleAlarm(app: Context, delayMs: Long) {
        val am = app.getSystemService(AlarmManager::class.java) ?: return
        val pi = PendingIntent.getBroadcast(
            app, 0,
            Intent(app, KeepAliveReceiver::class.java).setAction(ACTION_TICK),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        // 不精确但允许在 Doze 里触发：不需要「精确闹钟」权限；系统可能把它推迟几分钟，保活不需要秒级
        am.setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, SystemClock.elapsedRealtime() + delayMs, pi)
        prefs(app).edit().putLong(K_NEXT_CHECK, System.currentTimeMillis() + delayMs).apply()
    }

    // ------------------------------------------------------------------ 巡检

    /**
     * App 回到前台：立即巡检（不受退避限制），并撤掉「点一下恢复」的通知。
     * 顺手再确认一次定时任务与闹钟都排着（只在缺了的时候才会真的重排）：系统在清除数据、强制停止、用户切换这些时候会取消任务，
     * 而进程在那之后可能很久都不会重新创建。
     */
    fun onAppVisible(ctx: Context) {
        cancelNotice(ctx.applicationContext)
        arm(ctx)
        tick(ctx, "界面", interactive = true)
    }

    /**
     * 巡检一次：读现状 → 决策 → 拉起 → 排下一次。可以在任何线程调用（定时任务、广播接收器、界面）；同一时刻只有一个在跑。
     * 返回决策（测试与界面用）。
     */
    @Synchronized
    fun tick(ctx: Context, source: String, interactive: Boolean = false): KeepAlivePolicy.Plan {
        val app = ctx.applicationContext
        val now = System.currentTimeMillis()
        val p = prefs(app)

        val agent = AgentPrefs.load(app)
        val priv = PrivPrefs.load(app)
        val configValid = agent.validate().isEmpty()

        // Native 宿主：「想要运行」= 用户启用过；没开「开机自启」的用户重启手机后，要等他自己再打开才算想要（尊重那个开关）
        val nativeWanted = agent.wanted && (agent.startOnBoot || sameBootAsNativeRun(app))
        var libAvailable = true
        var nativeRunning = false
        if (nativeWanted && configValid) {
            libAvailable = AgentNative.available
            if (libAvailable) nativeRunning = AgentStatus.parse(AgentNative.status()).running
            if (nativeRunning) markNativeRun(app)
        }
        val snap = PrivRuntime.snapshot()

        val state = KeepAlivePolicy.State(p.getInt(K_FAILURES, 0), p.getLong(K_LAST_ATTEMPT, 0L), p.getBoolean(K_LAST_BLOCKED, false))
        val plan = KeepAlivePolicy.plan(
            KeepAlivePolicy.Input(
                nowMs = now,
                native = KeepAlivePolicy.Native(nativeWanted, configValid, libAvailable, nativeRunning),
                priv = KeepAlivePolicy.Priv(priv.enabled, PrivPrefs.needsUser(app), snap.phase.active),
                state = state,
                interactive = interactive,
            ),
        )
        p.edit()
            .putInt(K_FAILURES, plan.state.failures)
            .putLong(K_LAST_ATTEMPT, plan.state.lastAttemptMs)
            .putBoolean(K_LAST_BLOCKED, plan.state.lastBlocked)
            .putLong(K_LAST_TICK, now)
            .putString(K_LAST_SRC, source)
            .putString(K_LAST_WHY, plan.why)
            .putLong(K_TICKS, p.getLong(K_TICKS, 0L) + 1)
            .apply()

        logDecision(app, source, plan, now)

        var blocked = false
        if (plan.startNative && !startHost(app, "Native") { AgentService.start(app) }) blocked = true
        if (plan.startPriv && !startHost(app, "特权") { PrivService.start(app, boot = !interactive) }) blocked = true
        if (plan.acts && !blocked) cancelNotice(app) // 拉起成功：之前发过的「点一下恢复」不再需要
        if (!plan.acts) cancelNoticeIfHealthy(app, nativeWanted, nativeRunning, priv.enabled, snap.phase.active)

        try {
            scheduleAlarm(app, plan.nextCheckMs)
        } catch (e: Exception) {
            DeviceLog.w(TAG, "排定下一次巡检失败", e)
        }
        return plan
    }

    private fun logDecision(app: Context, source: String, plan: KeepAlivePolicy.Plan, now: Long) {
        val p = prefs(app)
        val quiet = !plan.acts
        if (quiet && p.getString(K_LOGGED_WHY, "") == plan.why && now - p.getLong(K_LOGGED_AT, 0L) < QUIET_LOG_MS) return
        DeviceLog.i(TAG, "巡检（$source）：${plan.why}")
        p.edit().putString(K_LOGGED_WHY, plan.why).putLong(K_LOGGED_AT, now).apply()
    }

    private fun startHost(app: Context, name: String, start: () -> Unit): Boolean = try {
        start()
        true
    } catch (e: RuntimeException) {
        // Android 12+：ForegroundServiceStartNotAllowedException（IllegalStateException）；缺权限时 SecurityException
        noteBlocked(app, name, e)
        false
    }

    // ------------------------------------------------------------------ 被系统拒绝

    /** 记下「系统不让在后台拉起 [who]」并发一条可点的恢复通知。服务自己进前台被拒绝时也走这里。 */
    fun noteBlocked(ctx: Context, who: String, e: Throwable?) {
        val app = ctx.applicationContext
        val why = if (e == null) "系统不允许在后台启动前台服务" else "${e.javaClass.simpleName}：${e.message.orEmpty().take(160)}"
        val p = prefs(app)
        p.edit()
            .putInt(K_BLOCKED, p.getInt(K_BLOCKED, 0) + 1)
            .putBoolean(K_LAST_BLOCKED, true) // 这次什么都没启动：用户一打开 App 就立刻再试（见 KeepAlivePolicy.State.lastBlocked）
            .putLong(K_BLOCKED_AT, System.currentTimeMillis())
            .putString(K_BLOCKED_WHY, "$who：$why")
            .apply()
        DeviceLog.w(TAG, "系统拦住了后台拉起 $who：$why（打开 App 或点通知即可恢复）")
        showRecoveryNotice(app)
    }

    private fun showRecoveryNotice(app: Context) {
        val nm = app.getSystemService(NotificationManager::class.java) ?: return
        if (!nm.areNotificationsEnabled()) return
        if (nm.getNotificationChannel(NOTICE_CHANNEL) == null) {
            val ch = NotificationChannel(NOTICE_CHANNEL, app.getString(R.string.notif_keepalive_channel_name), NotificationManager.IMPORTANCE_LOW)
            ch.description = app.getString(R.string.notif_keepalive_channel_desc)
            ch.setShowBadge(false)
            nm.createNotificationChannel(ch)
        }
        val open = PendingIntent.getActivity(
            app, 5,
            Intent(app, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val text = app.getString(R.string.notif_keepalive_text)
        val n = Notification.Builder(app, NOTICE_CHANNEL)
            .setSmallIcon(R.drawable.ic_stat_agent)
            .setContentTitle(app.getString(R.string.notif_keepalive_title))
            .setContentText(text)
            .setStyle(Notification.BigTextStyle().bigText(text))
            .setContentIntent(open)
            .setAutoCancel(true)
            .setOnlyAlertOnce(true)
            .build()
        nm.notify(NOTICE_ID, n)
    }

    private fun cancelNotice(app: Context) {
        app.getSystemService(NotificationManager::class.java)?.cancel(NOTICE_ID)
    }

    /** 没有动作的巡检：宿主都在正常运行（或根本没启用）就撤掉恢复通知。 */
    private fun cancelNoticeIfHealthy(app: Context, nativeWanted: Boolean, nativeRunning: Boolean, privEnabled: Boolean, privActive: Boolean) {
        val nativeOk = !nativeWanted || nativeRunning
        val privOk = !privEnabled || privActive
        if (nativeOk && privOk) cancelNotice(app)
    }

    // ------------------------------------------------------------------ 开机 ID（尊重「开机自启」开关）

    private fun bootCount(app: Context): Int = try {
        Settings.Global.getInt(app.contentResolver, Settings.Global.BOOT_COUNT, -1)
    } catch (_: Exception) {
        -1
    }

    /** 记下「Native 宿主在这一次开机里运行过 / 被启动过」。 */
    fun markNativeRun(ctx: Context) {
        val app = ctx.applicationContext
        prefs(app).edit().putInt(K_NATIVE_BOOT, bootCount(app)).apply()
    }

    private fun sameBootAsNativeRun(app: Context): Boolean {
        val cur = bootCount(app)
        if (cur < 0) return true // 读不到开机计数：不拿它挡住保活
        return prefs(app).getInt(K_NATIVE_BOOT, -2) == cur
    }

    // ------------------------------------------------------------------ 给诊断区的摘要

    fun summary(ctx: Context): DiagText.KeepAliveInfo {
        val p = prefs(ctx.applicationContext)
        return DiagText.KeepAliveInfo(
            ticks = p.getLong(K_TICKS, 0L),
            lastTickMs = p.getLong(K_LAST_TICK, 0L),
            lastSource = p.getString(K_LAST_SRC, "") ?: "",
            lastWhy = p.getString(K_LAST_WHY, "") ?: "",
            failures = p.getInt(K_FAILURES, 0),
            nextCheckMs = p.getLong(K_NEXT_CHECK, 0L),
            blockedCount = p.getInt(K_BLOCKED, 0),
            blockedAtMs = p.getLong(K_BLOCKED_AT, 0L),
            blockedWhy = p.getString(K_BLOCKED_WHY, "") ?: "",
        )
    }
}
