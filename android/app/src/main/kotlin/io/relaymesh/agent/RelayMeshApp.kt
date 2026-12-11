package io.relaymesh.agent

import android.app.Application
import android.os.Build
import android.os.Process

/**
 * 进程入口（#428 / #427）：每次 App 进程被创建——不管是用户打开、开机广播、保活闹钟、粘性重启还是更新安装——都先到这里。
 * 做三件事：初始化设备端持久日志；把「自上次以来进程是怎么结束的」记进日志（[ExitHistory]）；确认保活的定时任务与闹钟都排着。
 * 这里**不**拉起宿主：进程可能是被后台广播拉起的，此时前台服务可能不允许启动；拉起由各个入口（服务、接收器、界面）各自按场景处理。
 */
class RelayMeshApp : Application() {
    override fun onCreate() {
        super.onCreate()
        DeviceLog.init(this)
        DeviceLog.i(
            "App",
            "进程启动 pid=${Process.myPid()} 版本 ${BuildConfig.VERSION_NAME} Android ${Build.VERSION.RELEASE}（API ${Build.VERSION.SDK_INT}）${Build.MANUFACTURER} ${Build.MODEL}",
        )
        try {
            ExitHistory.record(this)
        } catch (e: Exception) {
            DeviceLog.w("App", "记录进程退出历史失败", e)
        }
        KeepAlive.arm(this)
    }
}
