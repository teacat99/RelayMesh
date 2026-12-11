package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// macOS（launchd）与 OpenWrt 系固件（procd）的 Web 一键升级（#338 / M5 切片 C）：本机一侧的「交接」。
//
// 这两种系统没有 systemd-run，做法与 Windows 一致（见 selfupgrade_win.go）：Agent 只负责下载与校验新版本，
// 交接时把执行参数补写进作业单（agent.UpdaterSpec 的 posix 部分），再**现建**一个一次性的服务单元去运行专用升级器
// `updater run`（updater_cmd.go），升级器认领作业之后才算交接成功。升级器自己的逻辑就是 `upgrade --auto-rollback`
// 那套事务（doUpgradeWith）——Linux、macOS、OpenWrt 共用一份实现，差别只在 svcManager 给出的重启命令与日志提示。
//
// 为什么不是 Agent 的子进程：升级要重启 Agent 的服务，launchd 会结束整个进程组、procd 会结束服务的所有进程，
// 子进程必然被一起结束。一次性单元是服务管理器眼里另一个独立的任务，不在 Agent 的进程树里。
//
// 一次性单元：
//   - launchd：plist 写在数据目录的升级目录里（不在 launchd 的自动加载目录，重启之后不会再被加载），
//     `launchctl bootstrap` 载入即运行一次（RunAtLoad，没有 KeepAlive）；升级器结束时删除 plist。
//     已载入的、已退出的任务留在 launchd 里无害，下一次交接前的 `bootout` 会清掉，重启后也会消失。
//   - procd：/etc/init.d/relaymesh-agent-updater，从不 enable（开机不会运行），`start` 运行一次，没有 respawn；升级器结束时删除脚本。
//
// 谁来执行：**已安装的（旧）程序**（理由同 selfupgrade.go）。已装的主机不需要重新 install：单元是交接时现建的。
// 升级器与 Agent 一样用已安装路径上的程序：Unix 上替换一个正在运行的程序文件是安全的（原子改名，运行中的进程保留旧文件），
// 所以不像 Windows 那样需要先复制一份升级器的映像。

// launchdSelfUpgradeStage 与 procdSelfUpgradeStage 是 macOS 与 OpenWrt Agent「Web 一键升级」能力的闸门，
// 构建时可以用 -ldflags -X 改写。两个平台各管各的（#343 / Q277 b：此前它们共用一个 posixSelfUpgradeStage，
// 没法只开 OpenWrt 而让 macOS 继续关着）。
//
// 交接与升级器已经实现，并用假的服务管理器与真实文件逐步验证过（成功、回滚、各步失败、被打断）：
//   - procd 默认 "on"：#343 在 OpenWrt 24.10 容器里做过真实进程验证（成功、还原、升级器被杀、新 Agent 已在跑之后再杀），
//     所有者已批准打开（Q277 b）；只在容器里验证过，没有真路由器的小闪存与开机流程，所以建议第一次在真路由器上升级时有人在场。
//     注意：这里只开「Web 一键升级」；OpenWrt 的静默自动升级仍只认 systemd，不在这个闸门里。
//   - launchd 默认 "off"：macOS 没有测试环境，只有理论报告（Q252）；有真机验证并经所有者批准之后再改成 "on"。
var (
	launchdSelfUpgradeStage = "off"
	procdSelfUpgradeStage   = "on"
)

const posixSelfUpgradeStageOn = "on"

// posixStageOf 返回某种服务管理器对应的能力闸门值；systemd、userland 等没有一次性单元交接路径的一律 "off"。
func posixStageOf(kind string) string {
	switch kind {
	case svcLaunchd:
		return launchdSelfUpgradeStage
	case svcProcd:
		return procdSelfUpgradeStage
	case svcUserland:
		return userlandSelfUpgradeStage
	}
	return ""
}

const (
	// 一次性单元的名字：launchd 的标签、procd 的服务名（也是 init 脚本的文件名）。
	launchdUpdaterLabel = launchdLabel + ".updater"
	procdUpdaterName    = procdAgentName + "-updater"

	// posixUpdaterClaimWait 是交接后等升级器认领作业的上限：升级器是现起的进程，通常一两秒内就认领；
	// 等不到说明单元没能真的跑起来。
	posixUpdaterClaimWait = 30 * time.Second
	posixUpdaterClaimPoll = 500 * time.Millisecond
	// posixUpdaterLogName 是升级器的日志文件名（在数据目录里）。
	posixUpdaterLogName = agent.UpdaterLogName // 卸载时按这个名字清理（agent.RemoveUpgradeArtifacts），所以名字只在 agent 包里定义一处
)

// posixFacts 是判断「这个进程是不是装成服务运行的 Agent」所需的系统事实，注入以便测试。
type posixFacts struct {
	getenv func(string) string
	// ppid 是父进程号：procd 直接启动服务进程，父进程是 init（1）；前台运行的父进程是 shell。
	ppid func() int
	// now 是时钟（认领等待用）；nil 用真实时钟。
	now func() time.Time
}

// posixSelfUpgrader 返回 macOS / OpenWrt 上的 agent.Options.SelfUpgrade：闸门没打开、不是这两种服务管理器、
// 或当前进程不是已安装的、被服务管理器拉起的 Agent（前台运行、从下载目录直接运行等）时返回 nil，此时 Agent 不声明升级能力。
func posixSelfUpgrader(s sysOps, facts posixFacts, env Env, cfg resolved, stage string) *agent.SelfUpgrade {
	if stage != posixSelfUpgradeStageOn {
		return nil
	}
	mgr := s.manager()
	if mgr == nil {
		return nil
	}
	switch mgr.kind() {
	case svcLaunchd:
		// launchd 给它拉起的每个任务设置 XPC_SERVICE_NAME（值是任务的标签）；从终端前台运行的没有。
		if facts.getenv == nil || facts.getenv("XPC_SERVICE_NAME") != launchdLabel {
			return nil
		}
	case svcProcd:
		// 服务进程由 procd 直接启动，父进程是 init。
		if facts.ppid == nil || facts.ppid() != 1 {
			return nil
		}
	case svcUserland:
		// 用户态看护没有一次性单元：升级器由看护按请求拉起（selfupgrade_userland.go），不走下面的单元交接。
		return userlandSelfUpgrader(s, facts, env, cfg)
	default:
		return nil // Linux 的 systemd 有自己的交接路径（systemd-run，见 linuxSelfUpgrader）
	}
	// root 取系统级的范围，普通用户取用户级的（macOS 的 gui/<uid> 域）；procd 只有系统级，非 root 在这里拿不到范围。
	scope, err := s.scopeFor(false)
	if err != nil {
		return nil
	}
	if _, err := os.Stat(s.p(scope.unitPath)); err != nil {
		return nil
	}
	bin := filepath.Join(scope.binDir, installedName(env))
	if !sameFile(s.p(bin), s.exe) {
		return nil
	}

	clock := facts.now
	if clock == nil {
		clock = time.Now
	}
	l := posixLauncher{s: s, mgr: mgr, env: env, scope: scope, dataDir: cfg.dataDir, bin: bin, clock: clock}
	su := selfUpgradeBase(cfg.dataDir, clock, s.host)
	// 升级器被打断（关机、被杀）而 Agent 一直活着，或新版本起来后升级器已不在时，由 Agent 接手没有人负责的事务。
	su.Recover = &agent.TxnRecovery{DataDir: cfg.dataDir}
	su.Handoff = func(_ context.Context, newBinary, version string) error {
		return l.handoff(newBinary, version)
	}
	su.Rehearse = func(ctx context.Context, newBinary, version string, logf func(string, ...any)) error {
		return rehearseNewBinary(ctx, selfOps{run: s.run}, cfg, newBinary, version, logf)
	}
	return su
}

// sameFile 报告两条路径是不是同一个文件（顺着符号链接）；任何一个取不到信息都算不是。
func sameFile(a, b string) bool {
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ia, ib)
}

// posixLauncher 做 launchd / procd 上的交接。
type posixLauncher struct {
	s       sysOps
	mgr     svcManager
	env     Env
	scope   serviceScope
	dataDir string
	// bin 是已安装程序的路径（升级器运行的就是它）。
	bin   string
	clock func() time.Time
}

// posixUnit 是交接时现建的一次性服务单元。
type posixUnit struct {
	spec    agent.PosixUpdaterSpec
	content string
	mode    os.FileMode
	// path 是单元文件实际写入的位置（procd 的在测试里带根前缀）。
	path string
	// start 启动单元；stop 撤销它（失败都忽略）。
	start, stop []svcCmd
	// drop 把单元从服务管理器的登记里注销（失败都忽略）。procd 里「脚本删了」不等于「服务没了」：
	// 一次性服务退出之后，procd 仍留着一个没有实例的条目（重启前一直在），而脚本一删就再也没法 `stop` 它，
	// 只有 `ubus call service delete` 能清。launchd 的 stop（bootout）已经把任务卸掉，不需要。
	// 注销会让服务管理器结束单元里的进程：交接方撤销时、卸载时用没问题；升级器自己只能在一切收尾之后的最后一步用（见 Dispose）。
	drop []svcCmd
}

// unit 按服务管理器拼出一次性单元：升级器运行已安装的程序，命令行与 Windows 的升级器一致，
// 数据目录与日志文件显式给出（升级器的环境与 Agent 服务不同，不能靠它重新推导）。
func (l posixLauncher) unit() (posixUnit, error) {
	argv := append([]string{l.bin}, l.env.ServiceArgs...)
	argv = append(argv, "updater", "run", "--data-dir", l.dataDir, "--log-file", filepath.Join(l.dataDir, posixUpdaterLogName))
	switch l.mgr.kind() {
	case svcLaunchd:
		content, err := renderLaunchdUpdaterPlist(launchdUpdaterLabel, argv)
		if err != nil {
			return posixUnit{}, err
		}
		file := filepath.Join(agent.UpgradeDir(l.dataDir), launchdUpdaterLabel+".plist")
		domain, target := launchdDomainTarget(l.s, l.scope, launchdUpdaterLabel)
		return posixUnit{
			spec:    agent.PosixUpdaterSpec{Manager: agent.PosixManagerLaunchd, Job: launchdUpdaterLabel, JobFile: file},
			content: content,
			mode:    0o644,
			path:    file,
			start: []svcCmd{
				// 上一次交接留下的、已退出的任务还载入在 launchd 里，不先卸掉 bootstrap 会失败；没有载入时报错属正常。
				{argv: []string{"launchctl", "bootout", target}, tag: "updater-bootout", ignoreErr: true},
				{argv: []string{"launchctl", "bootstrap", domain, file}, tag: "updater-bootstrap"},
			},
			stop: []svcCmd{{argv: []string{"launchctl", "bootout", target}, tag: "updater-bootout", ignoreErr: true}},
		}, nil
	case svcProcd:
		script := procdInitScript(procdUpdaterName)
		content, err := renderProcdScript(procdSpec{
			description: "RelayMesh Agent 升级器（Web 一键升级时现建，运行一次）",
			argv:        argv,
			start:       99,
			stop:        1,
			oneShot:     true,
		})
		if err != nil {
			return posixUnit{}, err
		}
		return posixUnit{
			spec:    agent.PosixUpdaterSpec{Manager: agent.PosixManagerProcd, Job: procdUpdaterName, JobFile: script},
			content: content,
			mode:    l.mgr.fileMode(),
			path:    l.s.p(script),
			start:   []svcCmd{{argv: []string{script, "start"}, tag: "updater-start"}},
			stop:    []svcCmd{{argv: []string{script, "stop"}, tag: "updater-stop", ignoreErr: true}},
			drop:    []svcCmd{procdUpdaterDropCmd()},
		}, nil
	}
	return posixUnit{}, fmt.Errorf("不认识的服务管理器 %q", l.mgr.kind())
}

// handoff 把升级交给升级器：写好执行参数 → 现建一次性单元并启动 → 等它认领作业。
// 返回 nil 表示升级器已经接手（Agent 随后会被它重启成新版本）；返回错误表示什么都没有发生：已安装的程序一个字节没动，
// 这次交接留下的东西（单元、单元文件）都已撤掉。
func (l posixLauncher) handoff(newBinary, version string) error {
	stage := agent.UpgradeDir(l.dataDir)
	job, ok := agent.ReadUpgradeJob(stage, l.clock())
	if !ok {
		return errors.New("没有有效的升级作业单，无法交接给升级器")
	}
	if job.ToVersion != version {
		return fmt.Errorf("作业单里的目标版本（%s）与要升级的版本（%s）不一致，不交接", job.ToVersion, version)
	}
	// 同一时刻只能有一个升级器：Windows 靠「运行中的映像换不掉」保证，这里靠认领文件——认领者还活着就不再起第二个，
	// 否则两个升级器会互相覆盖事务日志与程序文件。
	if c, held := agent.UpgradeClaimHeld(stage, l.s.txnEnv); held {
		return fmt.Errorf("已经有一个升级器（进程 %d，作业 %s）在处理升级，不再起第二个", c.PID, c.ID)
	}

	u, err := l.unit()
	if err != nil {
		return fmt.Errorf("无法生成升级器的服务单元: %w", err)
	}
	spec := agent.UpdaterSpec{Staged: newBinary, RemoveSource: true, DataDir: l.dataDir, User: l.scope.user, Posix: &u.spec}
	if err := agent.AttachUpdaterSpec(stage, spec, l.clock()); err != nil {
		return fmt.Errorf("无法把升级器的执行参数写进作业单: %w", err)
	}

	// 上一次交接遗留的同名单元文件先清掉，再写本次的（也顺带不会顺着遗留的符号链接写到别处）。
	// 单元文件所在的目录一定已经在：升级目录里有作业单，OpenWrt 上的 /etc/init.d 是系统自带的。
	_ = os.Remove(u.path)
	if err := os.WriteFile(u.path, []byte(u.content), u.mode); err != nil {
		return fmt.Errorf("无法写入升级器的服务单元 %s: %w", u.path, err)
	}
	if err := os.Chmod(u.path, u.mode); err != nil { // umask 可能收紧了权限；procd 的脚本必须可执行
		_ = os.Remove(u.path)
		return fmt.Errorf("无法设置升级器服务单元的权限: %w", err)
	}
	undo := func() {
		for _, c := range append(append([]svcCmd{}, u.stop...), u.drop...) {
			_, _ = l.s.run(c.argv[0], c.argv[1:]...)
		}
		_ = os.Remove(u.path) // 别留下一个永远不会被运行的单元
	}
	for _, c := range u.start {
		out, err := l.s.run(c.argv[0], c.argv[1:]...)
		if err != nil && !c.ignoreErr {
			undo()
			return fmt.Errorf("启动升级器失败（%s）: %v %s", strings.Join(c.argv, " "), err, strings.TrimSpace(out))
		}
	}

	// 触发命令成功不等于升级器真的起来了：等它认领作业。等不到就撤销，旧程序一个字节没动。
	if !agent.WaitUpgradeClaim(stage, job.ID, posixUpdaterClaimWait, posixUpdaterClaimPoll, l.clock, l.s.wait) {
		if c, ok := agent.ReadUpgradeClaim(stage); ok && c.ID == job.ID {
			return nil // 恰好在超时的瞬间认领了：不能把一个已经在干活的升级器掐掉
		}
		undo()
		return fmt.Errorf("升级器没有在 %d 秒内接手作业（单元已撤销，已安装的程序没有被改动）：可查看数据目录里的 %s",
			int(posixUpdaterClaimWait/time.Second), posixUpdaterLogName)
	}
	return nil
}

// ---------- 升级器一侧（updater run） ----------

// posixUpdaterDriver 是 launchd / procd 升级器的驱动：执行作业单里的升级，结束时删掉自己的单元文件。
type posixUpdaterDriver struct {
	env Env
	s   sysOps
}

func (d posixUpdaterDriver) TxnEnv() agent.TxnEnv { return d.s.txnEnv }

// expectedPosixJob 是某个服务管理器的一次性单元应有的名字；作业单里的名字与它不一致就不信（不去动不认识的单元）。
func expectedPosixJob(manager string) string {
	switch manager {
	case agent.PosixManagerLaunchd:
		return launchdUpdaterLabel
	case agent.PosixManagerProcd:
		return procdUpdaterName
	case agent.PosixManagerUserland:
		return userlandUpdaterJob
	}
	return ""
}

// posixSpecOf 取出作业单里的 posix 部分，并确认它与这台主机、与约定的单元名一致。
func (d posixUpdaterDriver) posixSpecOf(job agent.UpgradeJob) (agent.UpdaterSpec, *agent.PosixUpdaterSpec, error) {
	spec := job.Updater
	if spec == nil || spec.Posix == nil {
		return agent.UpdaterSpec{}, nil, errors.New("作业单里没有 launchd / procd 升级器的参数")
	}
	mgr := d.s.manager()
	if mgr == nil || mgr.kind() != spec.Posix.Manager {
		return agent.UpdaterSpec{}, nil, fmt.Errorf("作业单是为 %s 准备的，这台主机的服务管理器不是它", spec.Posix.Manager)
	}
	if want := expectedPosixJob(spec.Posix.Manager); spec.Posix.Job != want {
		return agent.UpdaterSpec{}, nil, fmt.Errorf("作业单里的一次性单元名 %q 不是约定的 %q", spec.Posix.Job, want)
	}
	return *spec, spec.Posix, nil
}

// Run 执行升级：与 `upgrade --auto-rollback` 是同一套事务（doUpgradeWith），进度由调用方创建的上报器上报。
func (d posixUpdaterDriver) Run(_ context.Context, job agent.UpgradeJob, rep *agent.UpgradeReporter) error {
	spec, _, err := d.posixSpecOf(job)
	if err != nil {
		return err
	}
	o := upgradeOptions{
		wantUser:     spec.User,
		from:         spec.Staged,
		autoRollback: true,
		expect:       job.ToVersion,
		dataDir:      spec.DataDir,
		removeSource: spec.RemoveSource,
		reporter:     rep,
	}
	res, err := doUpgradeWith(d.env, d.s, o) // 选项的搭配与默认值由它自己校验
	if err != nil {
		return err
	}
	for _, n := range res.Notes {
		d.env.printf("提示：%s\n", n)
	}
	if len(res.Commands) > 0 {
		d.env.printf("执行过的命令：\n  %s\n", strings.Join(res.Commands, "\n  "))
	}
	return nil
}

// Finish 删掉本次交接留下的单元文件（launchd 的 plist、procd 的 init 脚本）；无论升级成败都会调用。
// 用户态看护没有单元文件：请求文件在看护拉起升级器时就已消费，这里什么都不删——此时认领可能已经撤掉，
// 下一次交接也许刚把新的请求写进同一个路径，删它只会让那次交接白等。
// 它不对服务管理器发任何命令：升级器正运行在那个单元里，launchd 的 bootout、procd 的 service delete 都会结束它自己，
// 而这时认领文件、上报队列、结果文件都还没收拾完。launchd 留着已退出的任务无害，下一次交接前会清掉；
// procd 的服务条目由 Dispose 在一切做完之后的最后一步注销。
func (d posixUpdaterDriver) Finish(job agent.UpgradeJob) {
	_, p, err := d.posixSpecOf(job)
	if err != nil || p.Manager == agent.PosixManagerUserland {
		return // 不认识的单元不动；用户态看护没有单元文件
	}
	_ = os.Remove(posixUnitPath(d.s, *p))
}

// procdUpdaterDropCmd 把一次性升级器从 procd 的登记里注销：单元文件删掉之后，procd 里仍留着一个没有实例的
// 「relaymesh-agent-updater」条目（实测：升级成功之后 `ubus call service list` 还能看到它，一直到重启）。
func procdUpdaterDropCmd() svcCmd {
	return svcCmd{
		argv:      []string{"ubus", "call", "service", "delete", procdServiceJSON(procdUpdaterName)},
		tag:       "updater-drop",
		ignoreErr: true,
	}
}

// Dispose 是升级器的最后一步：runUpdater 在认领撤掉、上报送完、单元文件删掉之后调用。procd 上它把一次性服务从 procd
// 注销。注销会让 procd 结束服务的实例，也就是本进程，所以这条命令之前要先把话说完、之后什么也不做；
// 它之前的一切都已落盘（没有抢到认领的升级器不会走到这里，免得误注销别人正在用的单元）。
func (d posixUpdaterDriver) Dispose() {
	mgr := d.s.manager()
	if mgr == nil || mgr.kind() != svcProcd {
		return
	}
	c := procdUpdaterDropCmd()
	d.env.printf("升级器收尾完成，向 procd 注销一次性服务 %s\n", procdUpdaterName)
	_, _ = d.s.run(c.argv[0], c.argv[1:]...)
}

// posixUnitPath 是单元文件实际所在的位置：procd 的脚本在 /etc/init.d（测试里带根前缀），launchd 的 plist 在数据目录里。
func posixUnitPath(s sysOps, p agent.PosixUpdaterSpec) string {
	if p.Manager == agent.PosixManagerProcd {
		return s.p(p.JobFile)
	}
	return p.JobFile
}

// removePosixUpdaterResidue 卸载时清掉升级器遗留的一次性单元文件与 procd 里的服务条目（交接中途失败、升级器被强行打断时才会有）。
func removePosixUpdaterResidue(s sysOps, dataDir string) []string {
	units := []agent.PosixUpdaterSpec{
		{Manager: agent.PosixManagerProcd, Job: procdUpdaterName, JobFile: procdInitScript(procdUpdaterName)},
	}
	if dataDir != "" { // 数据目录没有确定时不拼相对路径，免得删到当前目录里的东西
		units = append(units, agent.PosixUpdaterSpec{
			Manager: agent.PosixManagerLaunchd, Job: launchdUpdaterLabel,
			JobFile: filepath.Join(agent.UpgradeDir(dataDir), launchdUpdaterLabel+".plist"),
		})
	}
	var removed []string
	for _, p := range units {
		if os.Remove(posixUnitPath(s, p)) == nil {
			removed = append(removed, p.JobFile)
		}
	}
	// procd：升级器被打断、或交接撤销时没来得及注销的服务条目（脚本没了就再没法 stop 它）。卸载进程不在那个单元里，可以放心注销；
	// 条目确实在时命令才成功，所以成功才列出，没有这个条目（或根本没有 ubus）就什么都不说。
	if mgr := s.manager(); mgr != nil && mgr.kind() == svcProcd {
		c := procdUpdaterDropCmd()
		if _, err := s.run(c.argv[0], c.argv[1:]...); err == nil {
			removed = append(removed, "procd 服务条目 "+procdUpdaterName)
		}
	}
	return removed
}
