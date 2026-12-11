package cli

import (
	"context"
	"errors"
	"flag"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

// supervise 子命令：没有 systemd 的 Linux 主机（SteamOS 桌面、没开 systemd 的 WSL / chroot 等）上，
// 安装器把常驻服务交给一个轻量的「看护」（internal/agent/supervise）拉起并保活。
//
// 平时不需要手动运行它：install / upgrade / uninstall 与桌面登录自启都会替你调用；
// 想手动操作（看状态、重启、停掉）时用下面的子命令。运行逻辑在 supervise 包里，这里只负责参数、
// 找到「已安装服务」的清单、把结果写成人话。
//
// 退出码：0 成功；1 有一个或多个目标失败 / 没在运行（status）；2 用法错误。

func superviseUsage(env Env) {
	env.printf(`用法:
  %[1]s supervise <子命令> [选项]

没有 systemd 的 Linux 主机（SteamOS 桌面、没开 systemd 的 WSL 等）上，install 把 Agent 与会话守护进程交给「看护」运行：
看护是一个很小的后台进程，负责拉起服务、崩溃后按退避重新拉起、把日志写进文件。下面的子命令平时不用手动运行，
install / upgrade / uninstall 与桌面登录自启都会替你调用。

子命令:
  up       保证看护在运行：没在运行就启动；已在运行就重启它看护的程序，让新配置 / 新程序生效（--keep：原样保留）
  restart  等价于不带 --keep 的 up
  stop     停止看护与它看护的程序（先请它优雅退出，等不到再强制结束）
  status   查看看护与它看护的程序的状态（所有目标都在运行时退出码为 0）
  run      前台运行看护（内部命令：up 会把它启动到后台，不需要手动运行）；选项：--manifest <文件>

选项（up / restart / stop / status）:
  --manifest <文件>     看护清单（可重复）；不给就取已安装服务的清单（先 Agent 后会话守护进程；up 反过来，并且恒保留守护进程）
  --name <名字> --state-dir <目录>   stop / status：直接用名字与状态目录指定（清单已经被删掉时有用）
  --keep                up：已经在运行就原样保留（登录自启用，不打断正在跑的服务）
  --user                只看当前用户级的安装（不给 --manifest 时用来找已安装的服务）
`, env.Prog)
}

// superviseOpts 是 up / restart / stop / status 共用的选项。
type superviseOpts struct {
	manifests stringList
	name      string
	stateDir  string
	keep      bool
	user      bool
}

// bind 注册选项：withKeep 给 up，withName 给 stop / status。
func (o *superviseOpts) bind(fs *flag.FlagSet, withKeep, withName bool) {
	fs.Var(&o.manifests, "manifest", "看护清单文件（可重复）；不给就取已安装服务的清单")
	fs.BoolVar(&o.user, "user", false, "只看当前用户级的安装")
	if withKeep {
		fs.BoolVar(&o.keep, "keep", false, "已经在运行就原样保留")
	}
	if withName {
		fs.StringVar(&o.name, "name", "", "看护的名字（与 --state-dir 一起用）")
		fs.StringVar(&o.stateDir, "state-dir", "", "看护的状态目录（与 --name 一起用）")
	}
}

// cmdSupervise 是 supervise 子命令的入口。
func cmdSupervise(ctx context.Context, args []string, env Env) int {
	if len(args) == 0 {
		superviseUsage(env)
		return 2
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "-h", "--help", "help":
		superviseUsage(env)
		return 0
	case "run":
		return superviseRun(ctx, rest, env)
	case "up", "restart", "stop", "status":
		return superviseControl(verb, rest, env)
	}
	env.errorf("未知的 supervise 子命令 %q\n\n", verb)
	superviseUsage(env)
	return 2
}

func superviseRun(ctx context.Context, args []string, env Env) int {
	var manifest string
	fs := newFlagSet("supervise run", env)
	fs.StringVar(&manifest, "manifest", "", "看护清单文件")
	if err := parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			superviseUsage(env)
			return 0
		}
		env.errorf("参数错误: %v\n", err)
		return 2
	}
	if strings.TrimSpace(manifest) == "" {
		env.errorf("参数错误: 缺少 --manifest <文件>\n")
		return 2
	}
	// 升级器通道（#359）只在闸门打开的构建里启用；关着时 superviseUpdaterHooks 返回 nil，看护与以前完全一样。
	// Version 是写进状态文件的一条记录（#359 第二期）：之后 supervise status 拿它与当前程序比，看护比程序旧时给出提示。
	// 接力钩子（A2）同样只在闸门打开的构建里给；关着时 superviseRefreshHooks 返回 nil，看护不检查程序文件。
	if err := supervise.Run(ctx, manifest, supervise.Options{Updater: superviseUpdaterHooks(), Refresh: superviseRefreshHooks(), Version: programVersionTag(env)}); err != nil {
		env.errorf("%v\n", err)
		return 1
	}
	return 0
}

// superviseControl 解析 up / restart / stop / status 的选项，找到目标，逐个执行。
func superviseControl(verb string, args []string, env Env) int {
	var o superviseOpts
	fs := newFlagSet("supervise "+verb, env)
	o.bind(fs, verb == "up", verb == "stop" || verb == "status")
	if err := parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			superviseUsage(env)
			return 0
		}
		env.errorf("参数错误: %v\n", err)
		return 2
	}
	s, err := realSys()
	if err != nil {
		env.errorf("%v\n", err)
		return 1
	}
	return superviseControlWith(env, s, verb, o)
}

// superviseTarget 是要操作的一个看护。
type superviseTarget struct {
	ref supervise.Ref
	// manifest 是清单路径；用 --name / --state-dir 指定时为空（up 需要清单，stop / status 不需要）。
	manifest string
	// keep 为真时 up 原样保留已在运行的看护（会话守护进程恒为真：重启它会结束里面的全部会话）。
	keep bool
}

func (t superviseTarget) label() string { return t.ref.Name }

// superviseTargets 决定这次要操作哪些看护。显式给了 --manifest / --name 就只操作它们；
// 否则取已安装服务的清单：stop / status 先 Agent 后会话守护进程，up 反过来（守护进程先就位、并且恒保留）。
func superviseTargets(s sysOps, verb string, o superviseOpts) ([]superviseTarget, error) {
	switch {
	case len(o.manifests) > 0 && (o.name != "" || o.stateDir != ""):
		return nil, errors.New("--manifest 与 --name / --state-dir 不能同时给")
	case len(o.manifests) > 0:
		var out []superviseTarget
		for _, p := range o.manifests {
			abs, err := filepath.Abs(p)
			if err != nil {
				return nil, err
			}
			m, err := supervise.ReadManifest(abs)
			if err != nil {
				return nil, err
			}
			out = append(out, superviseTarget{ref: m.Ref(), manifest: abs, keep: o.keep})
		}
		return out, nil
	case o.name != "" || o.stateDir != "":
		if verb == "up" || verb == "restart" {
			return nil, errors.New("up / restart 需要清单文件（--manifest）：看护要按清单里的命令行启动")
		}
		ref := supervise.Ref{Name: o.name, StateDir: o.stateDir}
		if err := ref.Validate(); err != nil {
			return nil, err
		}
		return []superviseTarget{{ref: ref}}, nil
	}
	return installedSuperviseTargets(s, verb, o)
}

// installedSuperviseTargets 取已安装服务的清单（要求这台主机用的是看护这种服务管理器）。
func installedSuperviseTargets(s sysOps, verb string, o superviseOpts) ([]superviseTarget, error) {
	// 先看这台主机用的是不是看护：别的主机上「没有装服务」之类的报错会把使用者带偏。
	if mgr := s.manager(); mgr == nil || mgr.kind() != svcUserland {
		return nil, errors.New("这台主机的常驻服务不是由看护管理的（systemd / procd / launchd 有各自的管理命令）；" +
			"supervise 子命令只用于没有 systemd 的 Linux 主机上的安装")
	}
	scope, err := s.installedScope(o.user)
	if err != nil {
		// 看状态是只读的：普通用户也该看到系统级安装的看护清单与（读得到的）状态，而不是被「需要管理员权限」挡在门外（#370 F2）。
		sc, ok := s.systemScope()
		if verb != "status" || !errors.Is(err, errUpgradeNeedRoot) || !ok {
			return nil, err
		}
		scope = sc
	}
	var agentT, holderT *superviseTarget
	for _, one := range []struct {
		path   string
		holder bool
	}{{scope.unitPath, false}, {scope.holderUnitPath, true}} {
		if one.path == "" || !s.exists(one.path) {
			continue
		}
		m, err := supervise.ReadManifest(s.p(one.path))
		if err != nil {
			return nil, err
		}
		t := superviseTarget{ref: m.Ref(), manifest: s.p(one.path), keep: one.holder || o.keep}
		if one.holder {
			holderT = &t
		} else {
			agentT = &t
		}
	}
	var out []superviseTarget
	if verb == "up" || verb == "restart" {
		if holderT != nil {
			out = append(out, *holderT)
		}
		if agentT != nil {
			out = append(out, *agentT)
		}
	} else {
		if agentT != nil {
			out = append(out, *agentT)
		}
		if holderT != nil {
			out = append(out, *holderT)
		}
	}
	if len(out) == 0 {
		return nil, errNothingToUpgrade
	}
	return out, nil
}

// superviseControlWith 是 up / restart / stop / status 的实现（sysOps 可注入，测试用）。
func superviseControlWith(env Env, s sysOps, verb string, o superviseOpts) int {
	if verb == "restart" {
		o.keep = false
	}
	targets, err := superviseTargets(s, verb, o)
	if err != nil {
		env.errorf("%v\n", err)
		return 1
	}
	failed := 0
	for _, t := range targets {
		var ok bool
		switch verb {
		case "up", "restart":
			ok = superviseUpOne(env, s, t)
		case "stop":
			ok = superviseStopOne(env, t)
		case "status":
			ok = superviseStatusOne(env, t)
		}
		if !ok {
			failed++
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func superviseUpOne(env Env, s sysOps, t superviseTarget) bool {
	res, pid, err := supervise.Up(t.manifest, t.keep, supervise.StartOptions{Exe: s.exe, Args: env.ServiceArgs})
	if err != nil {
		env.errorf("❌ %s：%v\n", t.label(), err)
		return false
	}
	switch res {
	case supervise.UpStarted:
		env.printf("✅ %s：已启动（看护 pid %d）\n", t.label(), pid)
	case supervise.UpRestarted:
		env.printf("✅ %s：已重新拉起（看护 pid %d）\n", t.label(), pid)
	default:
		env.printf("✅ %s：已经在运行，保持不动\n", t.label())
	}
	return true
}

func superviseStopOne(env Env, t superviseTarget) bool {
	switch err := supervise.Stop(t.ref, supervise.DefaultStopWait); {
	case err == nil:
		env.printf("✅ %s：已停止\n", t.label())
	case errors.Is(err, supervise.ErrNotRunning):
		env.printf("%s：本来就没在运行\n", t.label())
	default:
		env.errorf("❌ %s：%v\n", t.label(), err)
		return false
	}
	return true
}

func superviseStatusOne(env Env, t superviseTarget) bool {
	st := supervise.Check(t.ref)
	env.printf("%s：%s\n", t.label(), st.Describe(time.Now()))
	if st.Running {
		env.printf("  日志: %s\n", t.ref.LogPath())
		reportSuperviseStale(env, t, st)
		reportSuperviseHandoff(env, st)
		reportSuperviseUpdater(env, t, st)
	}
	reportSuperviseIdentity(env, t)
	return st.Running && st.ChildAlive
}

// programVersionTag 是这个程序的版本标识（版本号加代码指纹）：看护启动时写进状态文件，status 再拿当前程序的标识去比。
// 不知道自己是哪个版本（测试里、非发布构建）时返回空串：写不出可比较的记录，也不会在 status 里乱提示。
func programVersionTag(env Env) string {
	v := strings.TrimSpace(env.Version)
	if v == "" {
		return ""
	}
	if rev := strings.TrimSpace(env.Rev); rev != "" {
		v += " (rev " + rev + ")"
	}
	return v
}

// reportSuperviseStale 说明看护进程是不是比当前程序旧（#359 第二期，没有闸门）：看护用的是它启动时的程序，升级换了程序文件之后
// 它仍是旧的，要 stop 再 up 才会换——此前没有任何地方告诉所有者这一点。只是提示，不改变任何行为。
// 状态文件里没有版本（比这个功能还早的看护）也算「旧」：当前程序一定带着这个功能。
func reportSuperviseStale(env Env, t superviseTarget, st supervise.Status) {
	cur := programVersionTag(env)
	if cur == "" || st.Version == cur {
		return
	}
	running := st.Version
	if running == "" {
		running = "没有记录版本（比这个功能还早）"
	}
	env.printf("  看护程序: %s；当前程序是 %s\n", running, cur)
	if st.HasCap(supervise.CapRefresh) {
		reportSuperviseWillRefresh(env, t)
		return
	}
	cmds := superviseSwapCommands(env, t)
	if t.ref.Name == supervise.NameAgent {
		if cmds == "" {
			env.printf("  提示: 看护进程用的是它启动时的程序，比当前程序旧；不换也不影响 Agent 的运行。想让它换成当前程序，需要先停掉再按清单重新拉起（不带选项的 %s supervise stop 会连会话守护一起停，里面的终端会话会结束）\n", env.Prog)
			return
		}
		env.printf("  提示: 看护进程用的是它启动时的程序，比当前程序旧；不换也不影响 Agent 的运行。想让它换成当前程序（Agent 会离线几秒），执行下面两条——只动 Agent 的看护，会话守护与里面的终端会话不受影响：%s\n", cmds)
		return
	}
	if cmds == "" {
		env.printf("  提示: 看护进程用的是它启动时的程序，比当前程序旧；不换也不影响运行。会话守护换成新程序要先停掉它，正在运行的终端会话会随之结束，挑没有会话的时候再换\n")
		return
	}
	env.printf("  提示: 看护进程用的是它启动时的程序，比当前程序旧；不换也不影响运行。会话守护换成新程序要先停掉它，正在运行的终端会话会随之结束，挑没有会话的时候再执行下面两条：%s\n", cmds)
}

// reportSuperviseWillRefresh 说明会接力的看护比当前程序旧时的打算：到下一个重启点它自己会换成当前程序（#359 第二期 A2），
// 所有者不必再手工停掉重来；想马上换，只需要让 Agent 重启一次。
func reportSuperviseWillRefresh(env Env, t superviseTarget) {
	if t.ref.Name != supervise.NameAgent {
		env.printf("  提示: 这个看护会自己接力：会话守护进程下一次退出被重拉的时候，它会自动换成当前程序，期间不会打断正在运行的终端会话；不换也不影响运行\n")
		return
	}
	const text = "  提示: 这个看护会自己接力：Agent 下一次重启时（升级之后、崩溃重拉、或手动重启一次），它会自动换成当前程序，不需要手工停掉再拉起；不换也不影响 Agent 的运行"
	if t.manifest == "" {
		env.printf("%s\n", text)
		return
	}
	restart := shellJoin([]string{env.Prog, "supervise", "restart", "--manifest", t.manifest})
	env.printf("%s。想马上换（Agent 会离线几秒），执行下面这条：%s\n", text, cmdLine(restart))
}

// reportSuperviseHandoff 说出看护最近一次接力（或接力判断）的结局；没有记录就不说。
func reportSuperviseHandoff(env Env, st supervise.Status) {
	if st.LastHandoff == "" {
		return
	}
	when := ""
	if !st.LastHandoffAt.IsZero() {
		when = "（" + supervise.FormatDuration(time.Since(st.LastHandoffAt)) + "前）"
	}
	env.printf("  接力: %s%s\n", st.LastHandoff, when)
}

// superviseSwapCommands 是「只让这一个看护换成当前程序」的两条命令（先停、再按清单拉起），已带上换行与缩进，要放在整句话的最后。
// 不带选项的 supervise stop 会连会话守护的看护一起停（里面的终端会话随之结束），所以这里按名字与状态目录只停这一个，
// 再按它自己的清单只拉起它。用 --name / --state-dir 指定的目标没有清单，给不出 up 的命令，返回空串。
func superviseSwapCommands(env Env, t superviseTarget) string {
	if t.manifest == "" {
		return ""
	}
	stop := shellJoin([]string{env.Prog, "supervise", "stop", "--name", t.ref.Name, "--state-dir", t.ref.StateDir})
	up := shellJoin([]string{env.Prog, "supervise", "up", "--manifest", t.manifest})
	return cmdLine(stop) + cmdLine(up)
}

// reportSuperviseUpdater 说明这个看护的升级器通道（#359）：只在闸门打开的构建里、只对 Agent 的看护说。
// 看护用的是它启动时的程序，所以旧看护「没有通道」要如实说出来，并告诉使用者怎么让它换成新程序。
func reportSuperviseUpdater(env Env, t superviseTarget, st supervise.Status) {
	if userlandSelfUpgradeStage != posixSelfUpgradeStageOn || t.ref.Name != supervise.NameAgent {
		return
	}
	switch {
	case st.UpdaterPID > 0:
		env.printf("  升级器: 正在运行（pid %d）\n", st.UpdaterPID)
	case st.HasCap(supervise.CapUpdater):
		text := "可用（Web 一键升级时由看护拉起升级器）"
		if st.UpdaterLastExit != "" {
			text += "；上一次升级器的结局：" + st.UpdaterLastExit
		}
		env.printf("  升级器通道: %s\n", text)
	default:
		if cmds := superviseSwapCommands(env, t); cmds != "" {
			// 只动 Agent 的看护：不带选项的 supervise stop 会连会话守护一起停（里面的终端会话随之结束）。
			env.printf("  升级器通道: 这个看护是旧版本（或没有启用），不认升级请求；要用 Web 一键升级，让看护换成当前程序（Agent 会离线几秒），执行下面两条——只动 Agent 的看护，会话守护与里面的终端会话不受影响：%s\n", cmds)
			break
		}
		// 用 --name / --state-dir 指定的目标没有清单：只给出「只停这一个」的命令，拉起要用它的清单。
		env.printf("  升级器通道: 这个看护是旧版本（或没有启用），不认升级请求；要用 Web 一键升级，让看护换成当前程序（Agent 会离线几秒），执行下面两条（第二条把 <清单文件> 换成这个看护的清单）——只动这一个看护，不带选项的 supervise stop 会连会话守护一起停：%s\n",
			cmdLine(shellJoin([]string{env.Prog, "supervise", "stop", "--name", t.ref.Name, "--state-dir", t.ref.StateDir}))+cmdLine(env.Prog+" supervise up --manifest <清单文件>"))
	}
}

// reportSuperviseIdentity 写出这个看护的清单里写明的数据目录，Agent 那份再带上其中的机器码（只读，不创建身份）：
// 服务用哪个身份，以清单写明的目录为准，不取决于谁在运行这条命令（#370 F2）。用 --name / --state-dir 指定、没有清单的目标不写。
func reportSuperviseIdentity(env Env, t superviseTarget) {
	if t.manifest == "" {
		return
	}
	m, err := supervise.ReadManifest(t.manifest)
	if err != nil || m.DataDir == "" {
		return
	}
	env.printf("  数据目录: %s\n", m.DataDir)
	if t.ref.Name != supervise.NameAgent {
		return
	}
	code, _, err := peekMachineCode(m.DataDir)
	switch {
	case err == nil:
		env.printf("  机器码: %s\n", code)
	case errors.Is(err, agent.ErrNoIdentity):
		env.printf("  机器码: 这个目录里还没有身份\n")
	default:
		env.printf("  机器码: %s\n", describeIdentityErr(err))
	}
}

// superviseCmdArgv 拼出「调用本程序的 supervise 子命令」的命令行：prefix 是服务单元里的前缀参数（主程序的 agent 形态里是 ["agent"]）。
func superviseCmdArgv(bin string, prefix []string, verb string, extra ...string) []string {
	argv := append([]string{bin}, prefix...)
	argv = append(argv, "supervise", verb)
	return append(argv, extra...)
}
