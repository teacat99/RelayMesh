package io.relaymesh.agent

/** 库运行所需的、由系统 / 外壳决定而非用户填写的东西：目录、日志文件、设备信息。 */
data class RuntimeEnv(
    /** Agent 数据目录（身份密钥、记录、凭据库）。绝对路径。 */
    val dataDir: String,
    /** 会话的 HOME。 */
    val homeDir: String,
    /** TMPDIR：Go 在 Android 上默认的临时目录是 /data/local/tmp，App 身份写不进去。 */
    val tmpDir: String,
    /** Agent 输出同步追加的日志文件（库自己限制大小）。 */
    val logFile: String,
    /**
     * App 的设备日志文件（[DeviceLog]）：库在 Hub 读取设备日志时只读它（读不读由 [DeviceLogShare] 的开关决定）。
     * 空表示不提供这个来源——特权宿主跑在别的身份下、读不到 App 私有目录，传空。
     */
    val deviceLogFile: String,
    /** 设备名（当作主机名，管理员在 Web 上靠它辨认）。 */
    val deviceName: String,
    /** 系统描述，如「Android 14 (API 34)」。 */
    val deviceInfo: String,
)

/**
 * 用户在设置页里填的配置（持久化在 SharedPreferences）。
 *
 * 配置只在 Agent 启动时生效：要改就先停止再启动（进行中的终端会话会中断，沿用 embedded 的既有语义）。
 * 「禁止模型执行」「不记录终端内容」只能在这里设置，Hub 没有任何接口能改（本机一票否决）。
 */
data class AgentSettings(
    val server: String = "",
    /** 固定的服务端证书指纹（自签名证书时必填；非交互环境不会弹「是否信任」的询问）。 */
    val pins: List<String> = emptyList(),
    /** 允许明文 http / ws（仅限完全受控的内网）。 */
    val insecure: Boolean = false,
    val denyModelExec: Boolean = false,
    val noRecord: Boolean = false,
    val noSshGateway: Boolean = false,
    /** 本机同时会话数上限。会话的 shell 是 App 的子进程，Android 12+ 的「幻影进程」清理对全机后代进程总数有上限，所以默认保守。 */
    val maxSessions: Int = DEFAULT_MAX_SESSIONS,
    /** 开机后自动启动（只有用户启用过连接才有意义，见 [wanted]）。 */
    val startOnBoot: Boolean = false,
    /** 用户希望 Agent 在运行：点「启用连接」置 true，点「停止」或 Agent 自己失败退出置 false。被系统杀掉后重启 / 开机自启时据此决定要不要拉起。 */
    val wanted: Boolean = false,
) {
    /** 全部配置问题（中文，一条一句）；空表示可以启动。 */
    fun validate(): List<String> {
        val problems = ArrayList<String>()
        val check = ServerAddress.check(server)
        val parsed = check.parsed
        if (parsed == null) {
            problems += check.error ?: "服务端地址不合法"
        } else if (parsed.cleartext && !insecure) {
            problems += "明文地址（http / ws）需要同时勾选「允许明文连接」：它不加密、也不校验服务端身份，只应在完全受控的内网里使用"
        }
        for (p in pins) {
            if (Pins.normalize(p) == null) problems += "证书指纹格式不对（${Pins.FORMAT_HINT}）：${p.take(24)}${if (p.length > 24) "…" else ""}"
        }
        if (maxSessions !in MIN_SESSIONS..MAX_SESSIONS) problems += "同时会话数上限应在 $MIN_SESSIONS–$MAX_SESSIONS 之间"
        return problems
    }

    /**
     * 传给原生库的配置 JSON（键名与 Go 的 mobile.Config 一致；库会拒绝未知键）。
     * 与 Go 共用样例做契约测试：internal/agent/mobile/testdata/config_kotlin_*.json。
     *
     * [provider] 是权限提供者：App 自己进程里的库用 "native"；特权宿主（#372 阶段 2）用 "su"，start 命令里的配置同样走这份契约
     * （样例 exec_cmd_start_su.json）。
     */
    fun toNativeJson(env: RuntimeEnv, provider: String = "native"): String {
        val f = ArrayList<Pair<String, Any?>>()
        f += "server" to server.trim()
        val normalized = pins.mapNotNull { Pins.normalize(it) }.distinct()
        if (normalized.isNotEmpty()) f += "pins" to normalized
        if (insecure) f += "insecure" to true
        f += "data_dir" to env.dataDir
        f += "home_dir" to env.homeDir
        f += "tmp_dir" to env.tmpDir
        if (denyModelExec) f += "deny_model_exec" to true
        if (noRecord) f += "no_record" to true
        if (noSshGateway) f += "no_ssh_gateway" to true
        f += "max_sessions" to maxSessions
        if (env.deviceName.isNotEmpty()) f += "device_name" to env.deviceName
        if (env.deviceInfo.isNotEmpty()) f += "device_info" to env.deviceInfo
        f += "provider" to provider
        if (env.logFile.isNotEmpty()) f += "log_file" to env.logFile
        if (env.deviceLogFile.isNotEmpty()) f += "device_log_file" to env.deviceLogFile
        return JsonLite.stringify(f)
    }

    companion object {
        const val DEFAULT_MAX_SESSIONS = 4
        const val MIN_SESSIONS = 1
        const val MAX_SESSIONS = 32
    }
}
