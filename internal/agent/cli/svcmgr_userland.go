package cli

import (
	"errors"
	"fmt"
	"os"
	osuser "os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

// userland 是「没有任何系统服务管理器」的 Linux 主机上的服务管理后端（#347）：类 SteamOS 的桌面（常见于 Android 上的
// chroot / proot）、没有开 systemd 的 WSL、手工搭的精简系统……安装器在这些主机上以前只能报错让使用者自己托管。
//
// 做法：把 Agent（以及会话守护进程）交给程序自带的轻量「看护」（internal/agent/supervise，子命令 supervise）运行——
// 崩溃 / 退出后按退避重新拉起、单实例靠文件锁、日志写进文件、自成会话（关掉终端不会把它带走）。
// 与 systemd / launchd / procd 的几处关键差别，决定了下面的实现：
//   - 没有「开机自启」这回事：桌面登录时靠 XDG autostart 文件（~/.config/autostart/relaymesh-agent.desktop）拉起；
//     没有桌面的环境只**打印**可复制的 rc.local / crontab 片段，不去改系统文件；
//   - 「服务配置」就是看护清单（JSON，见 supervise.Manifest），不是一份给别的程序读的单元文件；
//   - 看护只管拉起与保活，管不了「自己升级」：静默自动升级与 Web 一键升级都靠服务管理器把升级器放到 Agent 的进程树之外，
//     这里没有这种机制，所以如实告知不支持（selfUpgradeBlocker），手动升级照常可用。
const (
	// 清单文件名与 procd 的 init 脚本、systemd 的单元同名风格；服务名（agent / holder）则由 supervise 包规定。
	userlandAgentName   = "relaymesh-agent"
	userlandHolderName  = "relaymesh-holder"
	userlandDesktopFile = "relaymesh-agent.desktop"
	// userlandManagedKey 是自启文件里的记号：卸载时只清理带这个记号的文件，绝不删使用者自己写的同名文件。
	userlandManagedKey = "X-RelayMesh-Managed=true"
)

// userlandSystemScope 是 root 安装（系统级）的固定位置：清单放 /etc/relaymesh/supervise，看护的锁 / 状态 / 日志放
// /var/lib/relaymesh/supervise。桌面自启文件放在 root 自己的主目录里（root 登录桌面时拉起；DroidDeck 这类桌面本来就以 root 登录）。
func (s sysOps) userlandSystemScope() serviceScope {
	sc := serviceScope{
		binDir:         "/usr/local/bin",
		unitPath:       "/etc/relaymesh/supervise/" + userlandAgentName + ".json",
		holderUnitPath: "/etc/relaymesh/supervise/" + userlandHolderName + ".json",
		stateDir:       "/var/lib/relaymesh/supervise",
	}
	if home := s.rootHome(); home != "" {
		sc.autostartPath = filepath.Join(home, ".config", "autostart", userlandDesktopFile)
	}
	return sc
}

// userlandUserScope 是 --user 安装（当前用户级）的位置，遵循 XDG：清单在 $XDG_CONFIG_HOME，看护的文件在 $XDG_STATE_HOME。
func (s sysOps) userlandUserScope() (serviceScope, error) {
	if s.home == "" {
		return serviceScope{}, errors.New("无法确定当前用户的主目录")
	}
	cfg := s.xdgDir("XDG_CONFIG_HOME", ".config")
	state := s.xdgDir("XDG_STATE_HOME", filepath.Join(".local", "state"))
	return serviceScope{
		user:           true,
		binDir:         filepath.Join(s.home, ".local", "bin"),
		unitPath:       filepath.Join(cfg, "relaymesh", "supervise", userlandAgentName+".json"),
		holderUnitPath: filepath.Join(cfg, "relaymesh", "supervise", userlandHolderName+".json"),
		stateDir:       filepath.Join(state, "relaymesh", "supervise"),
		autostartPath:  filepath.Join(cfg, "autostart", userlandDesktopFile),
	}, nil
}

// xdgDir 取 XDG 目录：环境变量给了绝对路径就用它（XDG 规范要求忽略相对路径），否则是主目录下的默认位置。
// 测试（s.root 非空）里一律用默认位置，免得被开发机自己的环境变量带偏。
func (s sysOps) xdgDir(envName, fallback string) string {
	if v := os.Getenv(envName); s.root == "" && filepath.IsAbs(v) {
		return v
	}
	return filepath.Join(s.home, fallback)
}

// rootHome 是 root 的主目录：系统级安装的桌面自启文件放在那里，而不是「当前 $HOME」——
// sudo 有时会保留调用者的 HOME，把 root 装的自启文件写进普通用户的主目录，登录时就会以普通用户的身份去拉一个 root 的服务。
func (s sysOps) rootHome() string {
	if s.root != "" {
		return s.home
	}
	if u, err := osuser.LookupId("0"); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	return "/root"
}

// userlandMgr 管理没有系统服务管理器的 Linux 主机上由程序自带看护运行的服务。
type userlandMgr struct{}

func (userlandMgr) kind() string { return svcUserland }

// fileMode：看护清单是普通的 JSON 文件，不需要可执行。
func (userlandMgr) fileMode() os.FileMode { return 0o644 }

// defaultsToHolder：会话守护进程与 systemd 上一样默认独立运行——Agent 升级 / 重启时会话不受影响；
// 想让会话与 Agent 同进程可以显式 --holder embedded。
func (userlandMgr) defaultsToHolder() bool { return true }

// preflight 把「为什么没有走 systemd」明明白白告诉使用者：这是自动选用的后端，不是出错。
func (userlandMgr) preflight(env Env, _ sysOps, scope serviceScope, _ resolved) error {
	if !filepath.IsAbs(scope.stateDir) || !filepath.IsAbs(scope.unitPath) {
		return fmt.Errorf("无法确定看护的清单与状态目录（清单 %q，状态目录 %q）", scope.unitPath, scope.stateDir)
	}
	// 这一行在安装之前打印，只说「一定成立」的事：崩溃自动拉起。重新登录 / 开机后能不能自动恢复，取决于有没有桌面、
	// 自启文件有没有写成，那是安装结尾的页脚（installFooter）才知道的，这里不提前承诺（#358）。
	env.printf("这台主机没有在运行的 systemd，也不是 OpenWrt：改用程序自带的轻量看护运行常驻服务（崩溃自动拉起；重新登录 / 开机后能不能自动恢复，看安装结尾的说明）。\n")
	return nil
}

// render 生成看护清单：Agent 一份；withHolder 为真时再生成会话守护进程的一份。
func (userlandMgr) render(agentArgv, holderArgv []string, scope serviceScope, withHolder bool) (agentContent, holderContent string, err error) {
	dataDir := scope.dataDir
	if dataDir != "" {
		if dataDir, err = filepath.Abs(dataDir); err != nil {
			return "", "", fmt.Errorf("无法确定数据目录的绝对路径: %w", err)
		}
	}
	one := func(name string, argv []string) (string, error) {
		raw, err := (supervise.Manifest{
			Version:  supervise.ManifestVersion,
			Name:     name,
			Argv:     argv,
			DataDir:  dataDir,
			StateDir: scope.stateDir,
		}).Marshal()
		return string(raw), err
	}
	if agentContent, err = one(supervise.NameAgent, agentArgv); err != nil || !withHolder {
		return agentContent, "", err
	}
	holderContent, err = one(supervise.NameHolder, holderArgv)
	return agentContent, holderContent, err
}

// superviseArgv 拼出「调用已安装程序的 supervise 子命令」的命令行（需要 scope 已经用 withEnv 补过 binPath / svcArgs）。
func (scope serviceScope) superviseArgv(verb string, extra ...string) []string {
	return superviseCmdArgv(scope.binPath, scope.svcArgs, verb, extra...)
}

// installCmds：先保证会话守护进程在运行（已经在运行的原样保留——重启它会结束里面的全部会话），再让 Agent 的看护
// 启动、或重启它看护的程序，使新配置生效。
func (userlandMgr) installCmds(_ sysOps, scope serviceScope, withHolder bool) []svcCmd {
	var cmds []svcCmd
	if withHolder {
		cmds = append(cmds, svcCmd{argv: scope.superviseArgv("up", "--keep", "--manifest", scope.holderUnitPath), tag: "holder-up"})
	}
	return append(cmds, svcCmd{argv: scope.superviseArgv("up", "--manifest", scope.unitPath), tag: "agent-up"})
}

// rollback 把本次新装的看护停掉。调用方此时已经还原（或删掉）了清单，所以按名字与状态目录停，不再读清单；
// 此前就装着的服务保持调用方还原后的样子。
func (userlandMgr) rollback(s sysOps, scope serviceScope, rb rollbackInfo) {
	stop := func(name string) {
		argv := scope.superviseArgv("stop", "--name", name, "--state-dir", scope.stateDir)
		_, _ = s.run(argv[0], argv[1:]...)
	}
	if !rb.agentHad {
		stop(supervise.NameAgent)
	}
	if rb.withHolder && !rb.holderHad {
		stop(supervise.NameHolder)
	}
}

// uninstallCmds 先停 Agent 再停守护进程（守护进程停止时会话随之结束，那是卸载的预期结果）。清单还在，
// 状态目录以清单里写的为准（读不出来就用这个范围的默认位置），这样即使清单坏了也能把看护停掉。
func (userlandMgr) uninstallCmds(s sysOps, scope serviceScope, agentFound, holderFound bool) [][]string {
	stop := func(name, manifestPath string) []string {
		stateDir := scope.stateDir
		if m, err := supervise.ReadManifest(s.p(manifestPath)); err == nil {
			stateDir = m.StateDir
		}
		return scope.superviseArgv("stop", "--name", name, "--state-dir", stateDir)
	}
	var cmds [][]string
	if agentFound {
		cmds = append(cmds, stop(supervise.NameAgent, scope.unitPath))
	}
	if holderFound {
		cmds = append(cmds, stop(supervise.NameHolder, scope.holderUnitPath))
	}
	return cmds
}

func (userlandMgr) afterUninstallCmds(serviceScope) [][]string { return nil }

// upgradeRestartCmds：升级换了程序文件之后，让 Agent 的看护重启它看护的程序（看护每次拉起前都重新读清单与程序）；
// 看护没在运行（比如重启之后还没登录桌面）就顺手把它启动起来。守护进程不动，它里面有正在运行的会话。
func (userlandMgr) upgradeRestartCmds(_ sysOps, scope serviceScope) []svcCmd {
	return []svcCmd{{argv: scope.superviseArgv("up", "--manifest", scope.unitPath), tag: "agent-restart"}}
}

// rollbackRestartCmds：看护没有启动频率限制要清，还原之后的重启与升级时的重启是同一条命令。
func (m userlandMgr) rollbackRestartCmds(s sysOps, scope serviceScope) []svcCmd {
	return m.upgradeRestartCmds(s, scope)
}

func (userlandMgr) logHint(scope serviceScope) string {
	return "tail -n 100 -f " + shellQuote(userlandRef(sysOps{}, scope, supervise.NameAgent).LogPath())
}

func (m userlandMgr) afterUpgradeCheck(s sysOps, scope serviceScope) (state, note string) {
	s.settleWait()
	st := supervise.Check(userlandRef(s, scope, supervise.NameAgent))
	state = st.Describe(time.Now())
	if !st.Running || !st.ChildAlive {
		note = "重启后服务的状态是「" + state + "」，不是运行中：请查看日志：" + cmdLine(m.logHint(scope))
	}
	return state, note
}

func (userlandMgr) state(s sysOps, scope serviceScope, holder bool) string {
	name := supervise.NameAgent
	if holder {
		name = supervise.NameHolder
	}
	text := supervise.Check(userlandRef(s, scope, name)).Describe(time.Now())
	if holder || scope.autostartPath == "" {
		return text
	}
	if s.exists(scope.autostartPath) {
		return text + " · 已设桌面登录自启"
	}
	return text + " · 没有设桌面登录自启"
}

// userlandRef 是某个服务的看护标识。s 的根前缀（测试用）要加到状态目录上，因为状态文件真的写在那里。
func userlandRef(s sysOps, scope serviceScope, name string) supervise.Ref {
	return supervise.Ref{Name: name, StateDir: s.p(scope.stateDir)}
}

// selfUpgradeBlocker：用户态看护的升级器通道（#359）有能力闸门（userlandSelfUpgradeStage），关着时与以前一致（平台限制的说明）。
// 返回 nil 只代表「Web 一键升级」可用（还要看看护亮了能力，见 userlandWebUpgradeReady）；自动升级另有平台检查
// （autoUpgradePlatformError）与自己的闸门（userlandAutoUpgradeStage，#359 第二期），闸门关着时用户态看护上仍不支持。
func (userlandMgr) selfUpgradeBlocker() error {
	if userlandSelfUpgradeStage == posixSelfUpgradeStageOn {
		return nil
	}
	return errUserlandNoSelf
}

// ---------- 桌面登录自启 ----------

// userlandUpArgv 是「登录时保证看护在运行」的命令行：两份清单一并交给 up，--keep 让已经在跑的服务原样保留。
// 桌面自启文件与打印出来的 rc.local / crontab 片段用的是同一条。
func userlandUpArgv(scope serviceScope, withHolder bool) []string {
	extra := []string{"--keep"}
	if withHolder {
		extra = append(extra, "--manifest", scope.holderUnitPath)
	}
	extra = append(extra, "--manifest", scope.unitPath)
	return scope.superviseArgv("up", extra...)
}

// desktopExecQuote 按 Desktop Entry 规范引用 Exec 里的一个参数：含空白或特殊字符时整体放进双引号，
// 其中的 " ` $ \ 各加一个反斜杠；规范要求字符串值先做一遍反斜杠转义，所以每个反斜杠要写两次；% 要写成 %%。
func desktopExecQuote(arg string) string {
	arg = strings.ReplaceAll(arg, "%", "%%")
	// 反引号用字符字面量判断：用户可见字符串里不放反引号（见 hintstyle_test.go），这里的集合不是给人看的，但检查是按字面量值扫的。
	if arg != "" && !strings.ContainsAny(arg, " \t\n\"'\\><~|&;$*?#()") && !strings.ContainsRune(arg, '`') {
		return arg
	}
	var b strings.Builder
	b.WriteString(`"`)
	for _, r := range arg {
		switch r {
		case '"', '`', '$':
			b.WriteString(`\\`)
			b.WriteRune(r)
		case '\\':
			b.WriteString(`\\\\`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(`"`)
	return b.String()
}

// renderUserlandDesktop 生成桌面登录自启文件。
func renderUserlandDesktop(scope serviceScope, withHolder bool) (string, error) {
	argv := userlandUpArgv(scope, withHolder)
	for _, a := range argv {
		if strings.ContainsAny(a, "\r\n") {
			return "", fmt.Errorf("参数含有换行，无法写入桌面自启文件: %q", a)
		}
	}
	words := make([]string, len(argv))
	for i, a := range argv {
		words[i] = desktopExecQuote(a)
	}
	var b strings.Builder
	b.WriteString("[Desktop Entry]\n")
	b.WriteString("Type=Application\n")
	b.WriteString("Name=RelayMesh Agent\n")
	b.WriteString("Comment=RelayMesh 终端 Agent：登录桌面时保证它在后台运行（已经在运行的不会被打断）\n")
	b.WriteString("Exec=" + strings.Join(words, " ") + "\n")
	b.WriteString("Terminal=false\n")
	b.WriteString("NoDisplay=true\n")
	b.WriteString("X-GNOME-Autostart-enabled=true\n")
	b.WriteString(userlandManagedKey + "\n")
	return b.String(), nil
}

// afterInstall 在看护已经起来之后写桌面自启文件。写不下去不让安装失败（服务已经在运行），原因如实记进结果，由安装输出告诉使用者。
func (userlandMgr) afterInstall(s sysOps, scope serviceScope, res *installResult) {
	if scope.autostartPath == "" {
		return
	}
	content, err := renderUserlandDesktop(scope, res.WithHolder)
	if err == nil {
		err = os.MkdirAll(s.p(filepath.Dir(scope.autostartPath)), 0o755)
	}
	if err == nil {
		err = writeFileAtomic(s.p(scope.autostartPath), []byte(content), 0o644)
	}
	if err != nil {
		res.AutostartErr = err.Error()
		return
	}
	res.AutostartPath = scope.autostartPath
}

// afterUninstall 清理桌面自启文件（只清带我们记号的）、看护留在状态目录里的锁 / 状态 / 日志，以及清单删掉之后空出来的目录。
func (userlandMgr) afterUninstall(s sysOps, scope serviceScope) []string {
	var removed []string
	if scope.autostartPath != "" {
		if raw, err := os.ReadFile(s.p(scope.autostartPath)); err == nil && strings.Contains(string(raw), userlandManagedKey) {
			if os.Remove(s.p(scope.autostartPath)) == nil {
				removed = append(removed, scope.autostartPath)
			}
		}
	}
	for _, name := range []string{supervise.NameAgent, supervise.NameHolder} {
		ref := userlandRef(s, scope, name)
		for _, p := range ref.Paths() {
			if os.Remove(p) == nil {
				removed = append(removed, strings.TrimPrefix(p, s.root))
			}
		}
	}
	// 只删空目录：目录里若还有别的文件（别人放的、或看护还没退干净的）原样保留。
	for _, dir := range []string{
		scope.stateDir, filepath.Dir(scope.stateDir),
		filepath.Dir(scope.unitPath), filepath.Dir(filepath.Dir(scope.unitPath)),
	} {
		if dir != "" && dir != "/" && dir != "." && os.Remove(s.p(dir)) == nil {
			removed = append(removed, dir)
		}
	}
	return removed
}

// ---------- 安装之后给使用者看的说明 ----------

func (m userlandMgr) installFooter(env Env, res installResult, scope serviceScope) {
	scope = scope.withEnv(env)
	ref := userlandRef(sysOps{}, scope, supervise.NameAgent)
	env.printf("查看日志: %s\n", m.logHint(scope))
	env.printf("服务由程序自带的看护管理（崩溃会自动拉起）：查看状态 / 重启 / 停止用 %s supervise {status|restart|stop}\n", env.Prog)
	if res.WithHolder {
		env.printf("（Agent 与会话守护进程各有一个看护，日志分别是 %s 与 %s）\n", ref.LogPath(), userlandRef(sysOps{}, scope, supervise.NameHolder).LogPath())
	}
	env.printf("\n")
	switch {
	case res.AutostartPath != "":
		env.printf("桌面登录自启: %s（KDE / GNOME 等桌面登录时自动拉起；已经在运行的不会被打断）\n", res.AutostartPath)
	case res.AutostartErr != "":
		env.printf("⚠ 没能写入桌面登录自启文件（%s）：重新登录之后服务不会自动拉起，需要时手动执行 %s supervise up\n", res.AutostartErr, env.Prog)
	default:
		env.printf("没有找到主目录，没有写桌面登录自启文件：重新登录之后需要手动执行 %s supervise up\n", env.Prog)
	}
	android := userlandOnAndroid(sysOps{})
	up := shellJoin(userlandUpArgv(scope, res.WithHolder))
	if android {
		// Android 上的 Linux 环境（chroot / proot）通常没有 init、没有 cron 守护进程，也不跑 rc.local：这两种开机方式在这里可能根本不会执行。
		// 能确定有效的只有「启动这个 Linux 环境的那段脚本」，所以先给那条命令，再把 cron / rc.local 当作「可能有用」附上（措辞用「可能」，
		// 等确认了具体怎么启动这个环境再收紧，#358）。
		env.printf("这看起来是 Android 上的 Linux 环境：下面的 crontab / rc.local 在这类环境里可能不会运行（通常没有 cron 守护进程，也没有开机脚本）。\n")
		env.printf("要让服务在进入这个 Linux 环境时自动拉起，把这条命令放进启动这个环境的脚本里（我们不会替你改系统文件）——\n    %s\n", up)
		env.printf("仍想试试 cron / rc.local 的话：\n")
	} else {
		env.printf("没有桌面环境、或想在开机时就运行：把下面这条命令加进开机启动（我们不会替你改系统文件）——\n")
	}
	env.printf("  · crontab -e 里加一行：\n    @reboot %s\n", up)
	if !scope.user {
		env.printf("  · 或写进 /etc/rc.local（需要它可执行）：\n    %s\n", up)
	}
	if res.DataDir != "" {
		env.printf("\n数据目录: %s（身份文件在这里，重启不会丢）\n", res.DataDir)
	}
	switch {
	case userlandSelfUpgradeStage == posixSelfUpgradeStageOn:
		// 闸门打开（#359）：Web 一键升级可用（主机所有者先在本机允许，看护要是当前的程序）；自动升级看它自己的闸门（第二期，默认关）。
		if res.UpgradeUnsupportedShown {
			// 这次安装已经因为 --auto-upgrade 说过「暂不支持自动升级」（⚠ 那一行），不再重复。
			env.printf("支持 Web 一键升级：先在这台主机上执行 %s web-upgrade on 允许；升级时由看护拉起升级器，升级完会让看护重新拉起新版本；也可以手动运行 %s upgrade。\n", res.BinPath, res.BinPath)
		} else {
			env.printf("支持 Web 一键升级（先在这台主机上执行 %s web-upgrade on 允许；升级时由看护拉起升级器，升级完会让看护重新拉起新版本），%s；也可以手动运行 %s upgrade。\n",
				res.BinPath, userlandAutoFooterText(res.BinPath), res.BinPath)
		}
		env.printf("提示：看护进程用的是它启动时的程序。如果这台主机上原来已经有看护在运行（重新安装、升级之后常见），先执行 %s supervise status：看护比当前程序旧时它会给出两条命令，只让 Agent 的看护换成新程序（不带选项的 supervise stop 会连会话守护一起停，里面的终端会话会结束），Web 一键升级才可用（web-upgrade on 会替你检查）。\n", env.Prog)
	case res.UpgradeUnsupportedShown:
		// 这次安装已经因为 --auto-upgrade 说过「暂不支持自动升级和 Web 一键升级」（⚠ 那一行），这里不再重复，只讲怎么手动升级。
		env.printf("升级时在主机上重新执行 Web「升级窗口」给出的命令，或运行 %s upgrade（升级完会让看护重新拉起新版本）。\n", res.BinPath)
	default:
		env.printf("暂不支持自动升级和 Web 一键升级；升级时在主机上重新执行 Web「升级窗口」给出的命令，或运行 %s upgrade（升级完会让看护重新拉起新版本）。\n", res.BinPath)
	}
	if android {
		env.printf("提示：这看起来是 Android 上的 Linux 环境。Android 可能杀掉后台进程（Android 12 起的 phantom process killer）：" +
			"服务被系统杀掉后，要等看护下次被拉起（重新登录桌面，或手动 supervise up）才会恢复——这是宿主系统的限制，程序无法绕过。\n")
	}
	installFooterRuntimeSwap(env, sysOps{goos: "linux"}, res, scope)
}

// userlandOnAndroid 粗略判断是不是 Android 上的 Linux 环境（chroot / proot）：只用来决定要不要多打印一条提示，所以宁可漏判。
func userlandOnAndroid(s sysOps) bool {
	if os.Getenv("ANDROID_ROOT") != "" || os.Getenv("ANDROID_DATA") != "" || s.exists("/system/build.prop") {
		return true
	}
	raw, err := os.ReadFile(s.p("/proc/version"))
	return err == nil && strings.Contains(strings.ToLower(string(raw)), "android")
}

// shellJoin 把命令行拼成可以直接粘贴进 shell（或 crontab）的一行。
func shellJoin(argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		words[i] = shellQuote(a)
	}
	return strings.Join(words, " ")
}
