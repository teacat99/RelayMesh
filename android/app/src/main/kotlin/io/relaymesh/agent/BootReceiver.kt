package io.relaymesh.agent

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

/**
 * 系统广播的入口：开机完成、本 App 被更新。两个宿主各自独立判断，互不影响。
 *
 * 开机（BOOT_COMPLETED，用户首次解锁之后）：
 * - Native 宿主（阶段 1）：用户开了「开机自启」、之前启用过连接（wanted）、配置仍然有效时才启动。
 * - 特权宿主（阶段 2，#372）：用户启用过（[PrivSettings.enabled]）就启动；su 守护在开机早期可能还没就绪，所以带 boot 标志（探测多试几次）。
 * 只收 BOOT_COMPLETED：数据目录在凭据加密存储里，解锁前读不了，所以不处理 LOCKED_BOOT_COMPLETED。
 * 不同厂商的 ROM 可能另有「自启动管理」开关挡住这条广播——这是真机项，见 docs/terminal-operations.md 的 Android 一节。
 *
 * 本 App 被更新（MY_PACKAGE_REPLACED，#428）：更新安装会结束进程，之前运行的宿主随之停了；系统把这条广播列在「允许后台启动前台服务」的例外里，
 * 所以这里直接巡检一次，把用户启用过的宿主拉回来——「更新完要再打开 App 点一遍启用」就不再需要。
 *
 * 两条路径都顺手确认保活的定时任务与闹钟排着（[KeepAlive.arm]）。
 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            Intent.ACTION_BOOT_COMPLETED -> onBoot(context)
            Intent.ACTION_MY_PACKAGE_REPLACED -> {
                DeviceLog.i(TAG, "App 已更新到 ${BuildConfig.VERSION_NAME}：巡检并恢复启用过的宿主")
                KeepAlive.tick(context, "更新安装")
            }
        }
    }

    private fun onBoot(context: Context) {
        DeviceLog.i(TAG, "收到开机广播")
        // 开机后新的一轮：「开机自启」这个开关的判断依据（KeepAlive 里的开机计数）从这里重新开始
        val s = AgentPrefs.load(context)
        if (s.startOnBoot && s.wanted && s.validate().isEmpty()) {
            try {
                AgentService.start(context)
            } catch (e: RuntimeException) {
                // Android 12+ 的后台启动前台服务限制（ForegroundServiceStartNotAllowedException）：记下原因，用户打开 App 时能看到
                AgentPrefs.setLastError(context, "开机自启被系统拒绝：请打开 App 手动启用连接")
                KeepAlive.noteBlocked(context, "Native（开机）", e)
            }
        } else {
            DeviceLog.i(TAG, "Native 宿主开机不自启（开机自启=${s.startOnBoot}，已启用=${s.wanted}，配置有效=${s.validate().isEmpty()}）")
        }

        if (PrivPrefs.load(context).enabled) {
            // 开机是新的一次机会：上次「要用户处理」的失败（比如 su 还没就绪时被判不可用）不再挡着
            PrivPrefs.setNeedsUser(context, false)
            try {
                PrivService.start(context, boot = true)
            } catch (e: RuntimeException) {
                PrivPrefs.setLastError(context, "开机自启被系统拒绝：请打开 App 手动启用特权宿主")
                KeepAlive.noteBlocked(context, "特权（开机）", e)
            }
        }
        KeepAlive.arm(context)
    }

    private companion object {
        const val TAG = "BootReceiver"
    }
}
