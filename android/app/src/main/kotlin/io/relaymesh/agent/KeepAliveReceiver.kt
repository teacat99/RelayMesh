package io.relaymesh.agent

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

/**
 * 保活闹钟的接收器（#428）：[KeepAlive] 每次巡检后都会重新安排下一次闹钟，形成一条链；
 * 进程被杀时闹钟仍在系统里，到点会把进程带回来并在这里巡检一次（巡检本身会再排下一次）。
 */
class KeepAliveReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != KeepAlive.ACTION_TICK) return
        try {
            KeepAlive.tick(context, "闹钟")
        } catch (e: Exception) {
            DeviceLog.e("KeepAlive", "闹钟里的巡检出错", e)
        }
    }
}
