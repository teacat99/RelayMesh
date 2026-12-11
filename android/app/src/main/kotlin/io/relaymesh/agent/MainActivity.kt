package io.relaymesh.agent

import android.Manifest
import android.app.Activity
import android.app.AlertDialog
import android.app.NotificationManager
import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.PowerManager
import android.provider.Settings
import android.view.View
import android.widget.Button
import android.widget.EditText
import android.widget.Switch
import android.widget.TextView
import android.widget.Toast
import java.io.File

/**
 * 设置页：服务端地址 / 证书指纹 / 本机开关 / 启停 / 状态 / 日志。
 *
 * 配置只在 Agent 启动时生效，所以运行中配置被锁定（先停止再改）；状态与日志每秒从库里读一次快照（不阻塞）。
 * 控件的 id 同时是模拟器端到端（scripts/e2e-terminal/e2e/android-host.mjs，一键脚本 scripts/android/e2e-emulator.sh）经 uiautomator 操作它们的依据。
 */
class MainActivity : Activity() {
    private val handler = Handler(Looper.getMainLooper())

    private lateinit var textVersion: TextView
    private lateinit var textNativeError: TextView
    private lateinit var textStatus: TextView
    private lateinit var textStatusDetail: TextView
    private lateinit var textMachine: TextView
    private lateinit var btnCopyMachine: Button
    private lateinit var editServer: EditText
    private lateinit var editPins: EditText
    private lateinit var switchInsecure: Switch
    private lateinit var btnPaste: Button
    private lateinit var switchDenyModel: Switch
    private lateinit var switchNoRecord: Switch
    private lateinit var switchNoGateway: Switch
    private lateinit var editMaxSessions: EditText
    private lateinit var switchBoot: Switch
    private lateinit var textBattery: TextView
    private lateinit var btnBattery: Button
    private lateinit var textProblems: TextView
    private lateinit var btnToggle: Button
    private lateinit var textToggleHint: TextView
    private lateinit var textLogs: TextView
    private lateinit var btnCopyLogs: Button
    private lateinit var btnResetIdentity: Button

    // 特权主机（root，#372 阶段 2）
    private lateinit var textPrivStatus: TextView
    private lateinit var textPrivDetail: TextView
    private lateinit var textPrivMachine: TextView
    private lateinit var btnPrivCopyMachine: Button
    private lateinit var switchPrivEnable: Switch
    private lateinit var switchPrivModel: Switch
    private lateinit var textPrivHint: TextView
    private lateinit var textPrivLogs: TextView
    private lateinit var btnPrivClear: Button

    // 诊断（#428 / #427）
    private lateinit var textDiagSummary: TextView
    private lateinit var textDiagExits: TextView
    private lateinit var textDiagLog: TextView
    private lateinit var btnCopyDiag: Button
    private lateinit var btnClearDiag: Button
    private lateinit var switchLogShare: Switch
    private lateinit var textLogShareLast: TextView

    /** 进程退出记录要跨进程问系统，不必每秒取：回到前台时取一次。 */
    private var exitLines: List<String> = emptyList()

    /** 诊断区每 [DIAG_EVERY_TICKS] 次刷新才重读一遍（要读设备日志文件）；0 = 下一次刷新就读。 */
    private var diagCountdown = 0

    /** 程序化地改开关时不触发监听：开关只反映已保存的状态，刷新每秒都会对一遍。 */
    private var updatingPriv = false
    private var updatingLogShare = false
    private var privPendingStart = false

    private var lastStatus = AgentStatus(AgentStatus.STOPPED)
    private var pendingStart = false

    private val tick = object : Runnable {
        override fun run() {
            refresh()
            handler.postDelayed(this, TICK_MS)
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)
        bindViews()

        // 旋转屏幕重建时，输入框的内容由系统恢复；只有首次创建才从保存的配置填充，免得覆盖用户还没保存的修改。
        if (savedInstanceState == null) fill(AgentPrefs.load(this))

        textVersion.text = versionLine()
        if (!AgentNative.available) {
            textNativeError.text = "原生库没有加载成功，Agent 无法运行：${AgentNative.loadError}。这通常说明这台设备的 CPU 架构不在安装包里。"
            textNativeError.visibility = View.VISIBLE
        }

        btnToggle.setOnClickListener { onToggle() }
        btnPaste.setOnClickListener { onPaste() }
        btnCopyMachine.setOnClickListener { copy("机器码", textMachine.text.toString()) }
        btnCopyLogs.setOnClickListener { copy("Agent 日志", textLogs.text.toString()) }
        btnBattery.setOnClickListener { requestIgnoreBatteryOptimizations() }
        btnResetIdentity.setOnClickListener { confirmResetIdentity() }
        switchBoot.setOnCheckedChangeListener { _, checked ->
            AgentPrefs.save(this, AgentPrefs.load(this).copy(startOnBoot = checked))
        }
        switchPrivEnable.setOnCheckedChangeListener { _, checked -> if (!updatingPriv) onPrivEnableToggled(checked) }
        switchPrivModel.setOnCheckedChangeListener { _, checked -> if (!updatingPriv) onPrivModelToggled(checked) }
        btnPrivCopyMachine.setOnClickListener { copy("特权主机机器码", textPrivMachine.text.toString()) }
        btnPrivClear.setOnClickListener { confirmPrivClear() }
        btnCopyDiag.setOnClickListener { copy("诊断信息", DiagText.full(diagInput(), ExitHistory.supported(), exitLines, DeviceLog.tail(COPY_LOG_LINES))) }
        switchLogShare.setOnCheckedChangeListener { _, checked -> if (!updatingLogShare) onLogShareToggled(checked) }
        btnClearDiag.setOnClickListener {
            DeviceLog.clear()
            diagCountdown = 0
            refreshDiag()
            toast(getString(R.string.toast_diag_cleared))
        }
    }

    override fun onResume() {
        super.onResume()
        // 用户打开了 App：启用过的宿主不在运行就立刻拉起来（前台允许启动前台服务，也不受后台退避限制），并撤掉「点一下恢复」通知
        try {
            KeepAlive.onAppVisible(this)
        } catch (e: Exception) {
            DeviceLog.e("MainActivity", "回到前台时的保活巡检出错", e)
        }
        exitLines = ExitHistory.recentLines(this)
        diagCountdown = 0
        handler.removeCallbacks(tick)
        tick.run()
    }

    override fun onPause() {
        handler.removeCallbacks(tick)
        // 离开页面不丢用户填了一半的内容；运行中配置是锁定的，保存的就是正在用的那份，不覆盖。
        if (!lastStatus.running) AgentPrefs.save(this, readSettings())
        super.onPause()
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQ_NOTIFICATIONS) {
            // 通知权限被拒绝也照常启动：前台服务照样运行，只是常驻通知不显示（系统「正在运行的应用」里仍能看到并停止）。
            if (pendingStart) {
                pendingStart = false
                startAgent()
            }
            if (privPendingStart) {
                privPendingStart = false
                startPriv()
            }
        }
    }

    // ------------------------------------------------------------------ 视图与配置

    private fun bindViews() {
        textVersion = findViewById(R.id.text_version)
        textNativeError = findViewById(R.id.text_native_error)
        textStatus = findViewById(R.id.text_status)
        textStatusDetail = findViewById(R.id.text_status_detail)
        textMachine = findViewById(R.id.text_machine)
        btnCopyMachine = findViewById(R.id.btn_copy_machine)
        editServer = findViewById(R.id.edit_server)
        editPins = findViewById(R.id.edit_pins)
        switchInsecure = findViewById(R.id.switch_insecure)
        btnPaste = findViewById(R.id.btn_paste)
        switchDenyModel = findViewById(R.id.switch_deny_model)
        switchNoRecord = findViewById(R.id.switch_no_record)
        switchNoGateway = findViewById(R.id.switch_no_gateway)
        editMaxSessions = findViewById(R.id.edit_max_sessions)
        switchBoot = findViewById(R.id.switch_boot)
        textBattery = findViewById(R.id.text_battery)
        btnBattery = findViewById(R.id.btn_battery)
        textProblems = findViewById(R.id.text_problems)
        btnToggle = findViewById(R.id.btn_toggle)
        textToggleHint = findViewById(R.id.text_toggle_hint)
        textLogs = findViewById(R.id.text_logs)
        btnCopyLogs = findViewById(R.id.btn_copy_logs)
        btnResetIdentity = findViewById(R.id.btn_reset_identity)
        textPrivStatus = findViewById(R.id.text_priv_status)
        textPrivDetail = findViewById(R.id.text_priv_detail)
        textPrivMachine = findViewById(R.id.text_priv_machine)
        btnPrivCopyMachine = findViewById(R.id.btn_priv_copy_machine)
        switchPrivEnable = findViewById(R.id.switch_priv_enable)
        switchPrivModel = findViewById(R.id.switch_priv_model)
        textPrivHint = findViewById(R.id.text_priv_hint)
        textPrivLogs = findViewById(R.id.text_priv_logs)
        btnPrivClear = findViewById(R.id.btn_priv_clear)
        textDiagSummary = findViewById(R.id.text_diag_summary)
        textDiagExits = findViewById(R.id.text_diag_exits)
        textDiagLog = findViewById(R.id.text_diag_log)
        btnCopyDiag = findViewById(R.id.btn_copy_diag)
        btnClearDiag = findViewById(R.id.btn_clear_diag)
        switchLogShare = findViewById(R.id.switch_log_share)
        textLogShareLast = findViewById(R.id.text_log_share_last)
    }

    private fun fill(s: AgentSettings) {
        editServer.setText(s.server)
        editPins.setText(s.pins.joinToString(" "))
        switchInsecure.isChecked = s.insecure
        switchDenyModel.isChecked = s.denyModelExec
        switchNoRecord.isChecked = s.noRecord
        switchNoGateway.isChecked = s.noSshGateway
        editMaxSessions.setText(s.maxSessions.toString())
        switchBoot.isChecked = s.startOnBoot
    }

    /** 读出界面上的配置；「用户希望运行」不由界面决定，沿用已保存的值。 */
    private fun readSettings(): AgentSettings {
        return AgentPrefs.load(this).copy(
            server = editServer.text.toString().trim(),
            pins = editPins.text.toString().split(' ', '\n', '\t', ',').map { it.trim() }.filter { it.isNotEmpty() },
            insecure = switchInsecure.isChecked,
            denyModelExec = switchDenyModel.isChecked,
            noRecord = switchNoRecord.isChecked,
            noSshGateway = switchNoGateway.isChecked,
            maxSessions = editMaxSessions.text.toString().trim().toIntOrNull() ?: AgentSettings.DEFAULT_MAX_SESSIONS,
            startOnBoot = switchBoot.isChecked,
        )
    }

    private fun setEditable(editable: Boolean) {
        for (v in listOf<View>(editServer, editPins, editMaxSessions, switchInsecure, switchDenyModel, switchNoRecord, switchNoGateway, btnPaste)) {
            v.isEnabled = editable
        }
    }

    private fun versionLine(): String {
        val lib = if (AgentNative.available) AgentNative.version() else "（未加载）"
        return "App ${BuildConfig.VERSION_NAME} · 原生库 $lib"
    }

    // ------------------------------------------------------------------ 刷新

    private fun currentStatus(): AgentStatus =
        if (AgentNative.available) AgentStatus.parse(AgentNative.status()) else AgentStatus(AgentStatus.STOPPED)

    private fun refresh() {
        val st = currentStatus()
        lastStatus = st
        val now = System.currentTimeMillis()

        var detail = StatusText.detail(st, now)
        if (st.state == AgentStatus.STOPPED && detail.isEmpty()) detail = AgentPrefs.lastError(this)
        textStatus.setIfChanged(StatusText.title(st))
        textStatus.setTextColor(getColor(stateColor(st, detail)))
        textStatusDetail.setIfChanged(detail)
        textStatusDetail.visibility = if (detail.isEmpty()) View.GONE else View.VISIBLE

        var code = st.machine
        if (code.isEmpty() && AgentNative.available) code = AgentNative.machineCode(AgentEnv.dataDir(this).absolutePath)
        val hasCode = code.isNotEmpty() && !code.startsWith("error:")
        textMachine.setIfChanged(if (code.isEmpty()) getString(R.string.machine_none) else if (hasCode) code.uppercase() else code)
        btnCopyMachine.isEnabled = hasCode

        setEditable(!st.running)
        btnToggle.setIfChanged(getString(if (st.running) R.string.btn_stop else R.string.btn_start))
        btnToggle.isEnabled = AgentNative.available && st.state != AgentStatus.STARTING && st.state != AgentStatus.STOPPING
        textToggleHint.setIfChanged(getString(if (st.running) R.string.hint_running else R.string.hint_toggle))
        btnResetIdentity.isEnabled = AgentNative.available && !st.running

        refreshBattery()
        val logs = if (AgentNative.available) AgentNative.logs(LOG_LINES) else ""
        textLogs.setIfChanged(logs.ifEmpty { getString(R.string.logs_empty) })
        refreshPriv()
        refreshLogShare()
        if (diagCountdown-- <= 0) {
            diagCountdown = DIAG_EVERY_TICKS
            refreshDiag()
        }
    }

    /** 诊断区的输入：都是现读的现状，没有缓存（保活的累计情况在 SharedPreferences 里，读起来很轻）。 */
    private fun diagInput(): DiagText.Input {
        val agent = AgentPrefs.load(this)
        val priv = PrivPrefs.load(this)
        return DiagText.Input(
            nowMs = System.currentTimeMillis(),
            appVersion = BuildConfig.VERSION_NAME,
            libVersion = if (AgentNative.available) AgentNative.version() else "（未加载）",
            device = "Android ${Build.VERSION.RELEASE}（API ${Build.VERSION.SDK_INT}）${Build.MANUFACTURER} ${Build.MODEL}",
            batteryUnrestricted = getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(packageName),
            notificationsEnabled = getSystemService(NotificationManager::class.java).areNotificationsEnabled(),
            nativeWanted = agent.wanted,
            nativeState = StatusText.title(lastStatus),
            privEnabled = priv.enabled,
            privPhase = PrivText.title(PrivRuntime.snapshot()),
            privNeedsUser = PrivPrefs.needsUser(this),
            keepAlive = KeepAlive.summary(this),
        )
    }

    private fun refreshDiag() {
        textDiagSummary.setIfChanged(DiagText.summary(diagInput()))
        textDiagExits.setIfChanged(getString(R.string.diag_exits_title) + "\n" + DiagText.exitSection(ExitHistory.supported(), exitLines))
        textDiagLog.setIfChanged(DeviceLog.tail(DIAG_LOG_LINES).ifEmpty { getString(R.string.diag_log_empty) })
    }

    /**
     * 「允许 Hub 读取设备日志」：开关与「最近一次读取」都以数据目录里的文件为准（Agent 读的就是它们），每秒对一遍，
     * 所以别处改了（例如重置身份）也会反映到界面上。
     */
    private fun refreshLogShare() {
        val dir = AgentEnv.dataDir(this)
        val on = DeviceLogShare.isOn(dir)
        if (switchLogShare.isChecked != on) {
            updatingLogShare = true
            switchLogShare.isChecked = on
            updatingLogShare = false
        }
        textLogShareLast.setIfChanged(DeviceLogShare.lastText(DeviceLogShare.lastRead(dir), System.currentTimeMillis()))
    }

    private fun onLogShareToggled(checked: Boolean) {
        val ok = DeviceLogShare.set(AgentEnv.dataDir(this), checked)
        if (ok) {
            DeviceLog.i("MainActivity", if (checked) "已允许 Hub 读取设备日志" else "已关闭 Hub 读取设备日志")
        } else {
            toast(getString(R.string.toast_log_share_failed))
        }
        refreshLogShare() // 没存成功就把开关恢复成文件里的真实状态
    }

    /** 特权主机一节：状态来自进程级监督者的快照（不阻塞）；开关只反映已保存的设置。 */
    private fun refreshPriv() {
        val s = PrivRuntime.snapshot()
        val priv = PrivPrefs.load(this)
        textPrivStatus.setIfChanged(PrivText.title(s))
        textPrivStatus.setTextColor(getColor(privColor(s)))
        var detail = PrivText.detail(s, System.currentTimeMillis())
        if (s.phase == PrivPhase.OFF && detail.isEmpty()) detail = PrivPrefs.lastError(this)
        textPrivDetail.setIfChanged(detail)
        textPrivDetail.visibility = if (detail.isEmpty()) View.GONE else View.VISIBLE

        val code = s.status?.machine.orEmpty()
        textPrivMachine.setIfChanged(if (code.isEmpty()) getString(R.string.priv_machine_none) else code.uppercase())
        btnPrivCopyMachine.isEnabled = code.isNotEmpty()

        updatingPriv = true
        switchPrivEnable.isChecked = priv.enabled
        switchPrivModel.isChecked = priv.allowModelExec
        updatingPriv = false

        // 配置只在启动时生效：宿主在忙（探测 / 运行 / 重试）时锁定「允许模型执行」与清除
        val busy = s.phase.active
        switchPrivModel.isEnabled = !busy
        btnPrivClear.isEnabled = !busy
        textPrivHint.setIfChanged(getString(if (busy) R.string.priv_hint_running else R.string.priv_hint_idle))
        textPrivLogs.setIfChanged(s.log.takeLast(PRIV_LOG_LINES).joinToString("\n").ifEmpty { getString(R.string.logs_empty) })
    }

    private fun privColor(s: PrivSnapshot): Int = when (s.phase) {
        PrivPhase.RUNNING -> when (s.status?.state) {
            AgentStatus.ONLINE -> R.color.state_online
            AgentStatus.RETRYING -> R.color.state_error
            else -> R.color.state_pending
        }
        PrivPhase.OFF -> R.color.state_idle
        PrivPhase.UNAVAILABLE, PrivPhase.FAILED, PrivPhase.RETRY_WAIT -> R.color.state_error
        else -> R.color.state_pending
    }

    private fun stateColor(st: AgentStatus, detail: String): Int = when (st.state) {
        AgentStatus.ONLINE -> R.color.state_online
        AgentStatus.RETRYING -> R.color.state_error
        AgentStatus.STOPPED -> if (detail.isNotEmpty() && detail != "已停止") R.color.state_error else R.color.state_idle
        else -> R.color.state_pending
    }

    private fun refreshBattery() {
        val ok = getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(packageName)
        textBattery.setIfChanged(getString(if (ok) R.string.battery_ok else R.string.battery_limited))
        btnBattery.visibility = if (ok) View.GONE else View.VISIBLE
    }

    /** 文字没变就不重设：每秒刷新时重设会清掉用户在可选文字里的选区。 */
    private fun TextView.setIfChanged(s: String) {
        if (text.toString() != s) text = s
    }

    // ------------------------------------------------------------------ 动作

    private fun onToggle() {
        if (lastStatus.running) {
            confirmStop()
            return
        }
        val settings = readSettings()
        val problems = settings.validate()
        showProblems(problems)
        if (problems.isNotEmpty()) return

        AgentPrefs.save(this, settings.copy(wanted = true))
        AgentPrefs.setLastError(this, "")
        if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            pendingStart = true
            requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQ_NOTIFICATIONS)
            return
        }
        startAgent()
    }

    private fun startAgent() {
        try {
            AgentService.start(this)
        } catch (e: IllegalStateException) {
            toast("系统不允许现在启动前台服务：${e.message}")
        }
    }

    // ------------------------------------------------------------------ 特权主机（root）

    private fun setPrivSwitch(on: Boolean) {
        updatingPriv = true
        switchPrivEnable.isChecked = on
        updatingPriv = false
    }

    private fun onPrivEnableToggled(checked: Boolean) {
        if (!checked) {
            PrivPrefs.setEnabled(this, false)
            PrivService.stop(this)
            return
        }
        // 开关只反映已保存的状态：先还原，确认之后才真的启用
        setPrivSwitch(false)
        if (!File(applicationInfo.nativeLibraryDir, "libagentexec.so").exists()) {
            toast(getString(R.string.toast_priv_missing))
            return
        }
        AlertDialog.Builder(this)
            .setTitle(R.string.priv_enable_title)
            .setMessage(R.string.priv_enable_message)
            .setPositiveButton(R.string.priv_enable_confirm) { _, _ -> enablePriv() }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    private fun enablePriv() {
        // 连接配置是特权主机读的同一份：界面上改了还没保存的先保存（运行中界面是锁定的，保存的就是正在用的那份）
        if (!lastStatus.running) AgentPrefs.save(this, readSettings())
        val problems = AgentPrefs.load(this).validate()
        showProblems(problems)
        if (problems.isNotEmpty()) {
            toast(getString(R.string.toast_priv_config_first))
            return
        }
        PrivPrefs.setEnabled(this, true)
        PrivPrefs.setLastError(this, "")
        if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            privPendingStart = true
            requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQ_NOTIFICATIONS)
            return
        }
        startPriv()
    }

    private fun startPriv() {
        try {
            PrivService.start(this)
        } catch (e: IllegalStateException) {
            toast("系统不允许现在启动前台服务：${e.message}")
        }
    }

    private fun onPrivModelToggled(checked: Boolean) {
        val cur = PrivPrefs.load(this)
        if (!checked) {
            PrivPrefs.save(this, cur.copy(allowModelExec = false))
            return
        }
        updatingPriv = true
        switchPrivModel.isChecked = false // 同上：确认之后才真的保存
        updatingPriv = false
        AlertDialog.Builder(this)
            .setTitle(R.string.priv_model_title)
            .setMessage(R.string.priv_model_message)
            .setPositiveButton(R.string.priv_model_confirm) { _, _ -> PrivPrefs.save(this, PrivPrefs.load(this).copy(allowModelExec = true)) }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    private fun confirmPrivClear() {
        AlertDialog.Builder(this)
            .setTitle(R.string.priv_clear_title)
            .setMessage(R.string.priv_clear_message)
            .setPositiveButton(R.string.priv_clear_confirm) { _, _ ->
                // 要经 su 执行，可能等 root 管理器的授权：不能占主线程
                Thread {
                    val msg = PrivRuntime.clearData(this)
                    runOnUiThread { toast(msg) }
                }.start()
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    private fun showProblems(problems: List<String>) {
        textProblems.text = problems.joinToString("\n") { "• $it" }
        textProblems.visibility = if (problems.isEmpty()) View.GONE else View.VISIBLE
    }

    private fun confirmStop() {
        AlertDialog.Builder(this)
            .setTitle(R.string.stop_title)
            .setMessage(R.string.stop_message)
            .setPositiveButton(R.string.stop_confirm) { _, _ -> AgentService.stop(this) }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    /** 读剪贴板里的接入信息，只取服务端地址 / 证书指纹 / 是否明文；见 [ConnectionText]。粘贴的原文不保存。 */
    private fun onPaste() {
        val cm = getSystemService(ClipboardManager::class.java)
        val clip = cm.primaryClip
        val text = if (clip != null && clip.itemCount > 0) clip.getItemAt(0).coerceToText(this)?.toString().orEmpty() else ""
        if (text.isBlank()) {
            toast(getString(R.string.toast_clip_empty))
            return
        }
        val r = ConnectionText.parse(text)
        if (!r.found) {
            toast(r.problems.firstOrNull() ?: "没有找到接入信息")
            return
        }
        val server = r.server
        if (server != null) {
            // 一次粘贴是一份完整的连接描述：旧的指纹与明文开关不能留着，否则会拿旧指纹去连新服务端
            editServer.setText(server)
            editPins.setText(r.pins.joinToString(" "))
            switchInsecure.isChecked = r.insecure
        } else {
            if (r.pins.isNotEmpty()) editPins.setText(r.pins.joinToString(" "))
            if (r.insecure) switchInsecure.isChecked = true
        }
        showProblems(r.problems)
        toast(if (r.problems.isEmpty()) "已填入接入信息" else "已填入能识别的部分，其余见下方提示")
    }

    private fun copy(label: String, text: String) {
        if (text.isBlank()) return
        getSystemService(ClipboardManager::class.java).setPrimaryClip(ClipData.newPlainText(label, text))
        // Android 13+ 系统自己会提示已复制
        if (Build.VERSION.SDK_INT < 33) toast(getString(R.string.toast_copied))
    }

    private fun requestIgnoreBatteryOptimizations() {
        try {
            startActivity(Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:$packageName")))
        } catch (e: ActivityNotFoundException) {
            try {
                startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
            } catch (e2: ActivityNotFoundException) {
                toast("这台设备没有电池优化设置页，请在系统设置里手动把本 App 设为「不受限制」")
            }
        }
    }

    private fun confirmResetIdentity() {
        AlertDialog.Builder(this)
            .setTitle(R.string.reset_title)
            .setMessage(R.string.reset_message)
            .setPositiveButton(R.string.reset_confirm) { _, _ ->
                val r = AgentNative.resetIdentity(AgentEnv.dataDir(this).absolutePath)
                // 撤销授权也要收回「允许 Hub 读取设备日志」：新身份从默认（不允许）开始
                DeviceLogShare.set(AgentEnv.dataDir(this), false)
                refreshLogShare()
                toast(if (r.startsWith("error:")) r else "已生成新的机器码：$r")
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    private fun toast(msg: String) = Toast.makeText(this, msg, Toast.LENGTH_LONG).show()

    private companion object {
        const val TICK_MS = 1000L
        const val LOG_LINES = 60
        const val PRIV_LOG_LINES = 30
        const val REQ_NOTIFICATIONS = 1

        /** 诊断区显示的设备日志行数；「复制诊断信息」带更多（给开发者看全貌）。 */
        const val DIAG_LOG_LINES = 40
        const val COPY_LOG_LINES = 400

        /** 诊断区的刷新间隔（按 [TICK_MS] 的次数）：要读设备日志文件，不必每秒一次。 */
        const val DIAG_EVERY_TICKS = 4
    }
}
