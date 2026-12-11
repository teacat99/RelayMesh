package io.relaymesh.agent

import android.app.job.JobParameters
import android.app.job.JobService

/**
 * 定时保活任务（#428）：系统按周期（约 15 分钟，休眠时可能更久）拉起它；`setPersisted(true)` 让它在重启手机后仍然排着。
 * 每次触发只做一次 [KeepAlive.tick]——启用过的宿主不在运行就拉起来；工作都是同步做完的，所以返回 false（没有后台工作要等）。
 */
class KeepAliveJobService : JobService() {
    override fun onStartJob(params: JobParameters?): Boolean {
        try {
            KeepAlive.tick(this, "定时任务")
        } catch (e: Exception) {
            DeviceLog.e("KeepAlive", "定时任务里的巡检出错", e)
        }
        return false
    }

    /** 被系统中途叫停：周期任务由系统按周期再触发，不需要重新排期。 */
    override fun onStopJob(params: JobParameters?): Boolean = false
}
