package io.relaymesh.agent

/**
 * 原生库（Go 的 c-shared：librelaymesh_agent.so）的 JNI 声明。
 *
 * 类名与方法名必须与 cmd/relaymesh-agent-android/main.go 里的导出名一一对应
 * （Java_io_relaymesh_agent_AgentNative_<方法>），所以这里是 object + @JvmStatic（对应 Go 侧的 jclass 参数），
 * release 也不开混淆。字符串走 UTF-16，错误一律以文本返回，空串表示成功。
 */
object AgentNative {
    /** 加载失败的原因（如这台设备的 CPU 架构不在 APK 里）；null 表示库可用。加载失败不崩溃：界面据此提示并禁用启动。 */
    val loadError: String? = try {
        System.loadLibrary("relaymesh_agent")
        null
    } catch (e: UnsatisfiedLinkError) {
        e.message ?: "无法加载原生库"
    }

    val available: Boolean get() = loadError == null

    /** 启动 Agent（非阻塞）：传入配置 JSON（见 [AgentSettings.toNativeJson]）；返回空串表示已开始启动，否则是错误说明。 */
    @JvmStatic external fun start(configJson: String): String

    /** 停止并最多等 ms 毫秒；返回空串表示已停止（或本来就没在运行）。 */
    @JvmStatic external fun stop(ms: Int): String

    /** 当前状态的 JSON（见 [AgentStatus.parse]）；不阻塞。 */
    @JvmStatic external fun status(): String

    /** 最近 n 行日志（n <= 0 为全部），换行连接。 */
    @JvmStatic external fun logs(n: Int): String

    /** dataDir 下已有身份的机器码；还没有身份返回空串，读取失败返回「error: …」。不会创建身份。 */
    @JvmStatic external fun machineCode(dataDir: String): String

    /** 丢弃 dataDir 下的身份并生成新的（撤销授权），返回新的机器码；失败返回「error: …」。运行中会拒绝。 */
    @JvmStatic external fun resetIdentity(dataDir: String): String

    /** 库的版本与代码指纹（「<版本> <指纹>」）。 */
    @JvmStatic external fun version(): String
}
