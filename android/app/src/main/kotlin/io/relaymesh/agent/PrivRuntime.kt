package io.relaymesh.agent

import android.content.Context
import android.util.Log
import java.io.File
import java.util.concurrent.CopyOnWriteArrayList

/**
 * 特权宿主在 App 进程里的运行时（#372 阶段 2）：一个进程级的监督者，加上它的循环与 worker。
 * 前台服务（[PrivService]）负责让进程活着并显示通知，设置页读 [snapshot]；两者共用这一个监督者，所以界面与服务看到的状态一致。
 */
object PrivRuntime {
    private const val TAG = "PrivRuntime"

    @Volatile
    private var supervisor: PrivSupervisor? = null
    private var currentLab = false

    @Volatile
    private var host: PrivHost? = null
    private val listeners = CopyOnWriteArrayList<(PrivSnapshot) -> Unit>()

    /** 当前快照；监督者还没创建过就是「未运行」。 */
    fun snapshot(): PrivSnapshot = supervisor?.snapshot ?: PrivSnapshot()

    fun addListener(l: (PrivSnapshot) -> Unit) {
        listeners.add(l)
    }

    fun removeListener(l: (PrivSnapshot) -> Unit) {
        listeners.remove(l)
    }

    /**
     * 取（必要时创建）监督者。lab 只在调试版里才会为真（见 [PrivService]）；切换 lab 要求监督者当前是空闲的，
     * 否则沿用现有的——实验开关不能把一个运行中的宿主换掉。
     */
    @Synchronized
    fun supervisor(ctx: Context, lab: Boolean): PrivSupervisor {
        val existing = supervisor
        if (existing != null && (lab == currentLab || existing.snapshot.phase != PrivPhase.OFF)) return existing
        val app = ctx.applicationContext
        val h = buildHost(app, lab)
        val loop = ExecutorPrivLoop { Log.e(TAG, "监督者的循环里出现未处理的异常", it) }
        val s = PrivSupervisor(
            host = h,
            loop = loop,
            worker = ExecutorPrivWorker(),
            startLine = {
                val env = AgentEnv.runtimeEnv(app)
                PrivConfig.startLine(AgentPrefs.load(app), PrivPrefs.load(app), h.paths, PrivConfig.hostName(env.deviceName), env.deviceInfo, h.channel.provider)
            },
            onChange = { snap -> listeners.forEach { it(snap) } },
        )
        supervisor = s
        host = h
        currentLab = lab
        return s
    }

    /** 要求特权宿主运行（boot 为真时探测会多试几次，见 [PrivTiming]）。 */
    fun start(ctx: Context, lab: Boolean, boot: Boolean) {
        supervisor(ctx, lab).start(boot)
    }

    /** 要求停止；没有创建过监督者就什么也不做。 */
    fun stop() {
        supervisor?.stop()
    }

    /**
     * 清除特权宿主的全部数据（身份密钥、记录、可执行文件）。宿主必须是停止的。会阻塞（要经 su 执行），不要在主线程调用。
     * 返回给用户看的一句话。
     */
    fun clearData(ctx: Context): String {
        val phase = snapshot().phase
        if (phase != PrivPhase.OFF && phase != PrivPhase.UNAVAILABLE && phase != PrivPhase.FAILED) return "特权宿主还在运行，请先停用"
        val h = host ?: buildHost(ctx.applicationContext, lab = false)
        return try {
            val probe = h.channel.probe(30_000)
            if (probe !is ProbeResult.Available) return "su 现在不可用，无法清除：${(probe as? ProbeResult.Denied)?.detail ?: (probe as? ProbeResult.Failed)?.detail ?: "设备上没有 su"}"
            val r = CopyLander.clear(h.channel, h.paths)
            if (r.ok) "已清除特权宿主的数据；下次启用会生成新的机器码，需要在 Web 上重新启用" else "清除失败（退出码 ${r.exit}）：${r.stderr.trim().lines().lastOrNull().orEmpty().take(120)}"
        } catch (e: Exception) {
            "清除失败：${e.message}"
        }
    }

    private fun buildHost(app: Context, lab: Boolean): PrivHost {
        val exe = File(app.applicationInfo.nativeLibraryDir, "libagentexec.so").path
        if (lab) {
            // 实验用（只有调试版）：模拟器上没有 su 给 App 用，就让 App 以自己的身份经 sh 拉起特权宿主，验证探测之后的整条管线。
            val sh = SuChannel(su = "sh")
            val channel = object : PrivChannel by sh {
                override fun probe(timeoutMs: Long): ProbeResult = ProbeResult.Available(0)
            }
            return PrivHost(channel, DirectLander(exe), PrivPaths(File(app.filesDir, "priv-lab").path), lab = true)
        }
        val paths = PrivPaths.forProvider(PrivProvider.SU)
        val channel = SuChannel()
        val template = app.assets.open("priv/land.sh").bufferedReader(Charsets.UTF_8).use { it.readText() }
        return PrivHost(channel, CopyLander(channel, paths, BuildConfig.VERSION_NAME, exe, template), paths)
    }
}
