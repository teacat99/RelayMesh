package io.relaymesh.agent

import android.content.Context
import android.content.SharedPreferences
import android.os.Build
import android.provider.Settings
import java.io.File

/** 目录与设备信息：库的运行环境里由系统决定的那部分。 */
object AgentEnv {
    /** Agent 数据目录：filesDir/agent（身份密钥 0600、记录、模型执行输出、凭据库）；App 卸载时由系统清掉。 */
    fun dataDir(ctx: Context): File = File(ctx.filesDir, "agent")

    fun runtimeEnv(ctx: Context): RuntimeEnv {
        val data = dataDir(ctx)
        return RuntimeEnv(
            dataDir = data.absolutePath,
            homeDir = File(data, "home").absolutePath,
            // TMPDIR 放在 cacheDir 下：Go 在 Android 上的默认临时目录 /data/local/tmp，App 身份写不进去
            tmpDir = File(ctx.cacheDir, "tmp").absolutePath,
            logFile = File(data, "agent.log").absolutePath,
            deviceLogFile = DeviceLog.logFile(ctx).absolutePath,
            deviceName = deviceName(ctx),
            deviceInfo = "Android ${Build.VERSION.RELEASE} (API ${Build.VERSION.SDK_INT})",
        )
    }

    /** 管理员在 Web 上靠它辨认主机：优先用户给手机起的名字，其次型号。 */
    private fun deviceName(ctx: Context): String {
        val named = try {
            Settings.Global.getString(ctx.contentResolver, Settings.Global.DEVICE_NAME)
        } catch (e: SecurityException) {
            null
        }
        val name = named?.trim().takeUnless { it.isNullOrEmpty() } ?: Build.MODEL.orEmpty().trim()
        return name.ifEmpty { "Android" }
    }
}

/** 设置页的配置持久化（SharedPreferences，App 私有；不进备份，见 data_extraction_rules）。 */
object AgentPrefs {
    private const val FILE = "agent_settings"

    private fun prefs(ctx: Context): SharedPreferences = ctx.getSharedPreferences(FILE, Context.MODE_PRIVATE)

    fun load(ctx: Context): AgentSettings {
        val p = prefs(ctx)
        return AgentSettings(
            server = p.getString("server", "") ?: "",
            pins = (p.getString("pins", "") ?: "").split(' ', '\n', ',').map { it.trim() }.filter { it.isNotEmpty() },
            insecure = p.getBoolean("insecure", false),
            denyModelExec = p.getBoolean("deny_model_exec", false),
            noRecord = p.getBoolean("no_record", false),
            noSshGateway = p.getBoolean("no_ssh_gateway", false),
            maxSessions = p.getInt("max_sessions", AgentSettings.DEFAULT_MAX_SESSIONS),
            startOnBoot = p.getBoolean("start_on_boot", false),
            wanted = p.getBoolean("wanted", false),
        )
    }

    fun save(ctx: Context, s: AgentSettings) {
        prefs(ctx).edit()
            .putString("server", s.server.trim())
            .putString("pins", s.pins.joinToString(" "))
            .putBoolean("insecure", s.insecure)
            .putBoolean("deny_model_exec", s.denyModelExec)
            .putBoolean("no_record", s.noRecord)
            .putBoolean("no_ssh_gateway", s.noSshGateway)
            .putInt("max_sessions", s.maxSessions)
            .putBoolean("start_on_boot", s.startOnBoot)
            .putBoolean("wanted", s.wanted)
            .apply()
    }

    /** 只改「用户希望 Agent 运行」这一项（服务在后台线程里改，不动别的配置）。同步写盘：紧接着进程可能被杀。 */
    fun setWanted(ctx: Context, wanted: Boolean) {
        prefs(ctx).edit().putBoolean("wanted", wanted).commit()
    }

    /** 上一次没能启动 / 自己停下的原因（设置页在通知被关闭时仍能让用户看到）；成功启动时清空。 */
    fun lastError(ctx: Context): String = prefs(ctx).getString("last_error", "") ?: ""

    fun setLastError(ctx: Context, text: String) {
        prefs(ctx).edit().putString("last_error", text).commit()
    }
}
