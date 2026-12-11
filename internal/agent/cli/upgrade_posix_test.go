//go:build !windows

// 自动回滚升级在 launchd（macOS）与 procd（OpenWrt）上的测试（#338 / M5 切片 C）。
//
// systemd 上的同一套行为由 upgrade_auto_test.go 守护；这里钉住的是「泛化之后」的三件事：
//   - 还原旧程序之后重新拉起服务，用的是各服务管理器自己的命令（而不是写死 systemctl）；
//   - 出问题时指给管理员的日志命令也是各自的（journalctl / 日志文件 / logread）；
//   - 回滚这条安全网在三种服务管理器上一样可靠：新版本没连上就必须把旧程序放回去并确认旧版本回来了。

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// posixRig 是一台已经装好服务的假主机（launchd 或 procd）加上一次待执行的自动升级。
type posixRig struct {
	name    string
	h       *fakeHost
	env     Env
	dataDir string
	staged  string
	bin     string // 已安装程序在假根目录里的路径
	opts    upgradeOptions
	// isRestart 判断一条命令是不是「重启 Agent」的最后一步（服务真正被重新拉起的那一条）。
	isRestart func(line string) bool
	// restartCmds 是一次完整重启要执行的命令序列（升级重启与还原重启都是它）。
	restartCmds []string
	// logHint 是升级失败时应当指给管理员的日志命令的前缀。
	logHint string
	// sim 是 procd 主机的模拟器（launchd 为 nil）：查 procd 里登记着哪些服务条目。
	sim *procdSim
}

// openPosixGate 打开 macOS 与 OpenWrt 的能力闸门（关着的平台上，事务式升级不放行），用例结束自动恢复。
func openPosixGate(t *testing.T) {
	t.Helper()
	setPosixGates(t, posixSelfUpgradeStageOn, posixSelfUpgradeStageOn)
}

func newPosixRig(t *testing.T, kind string) *posixRig {
	t.Helper()
	openPosixGate(t)
	r := &posixRig{name: kind, bin: sysAgentBin}
	switch kind {
	case svcLaunchd:
		r.h, r.env = installedHost(t, "darwin", 0, common{})
		plist := "/Library/LaunchDaemons/" + launchdLabel + ".plist"
		r.restartCmds = []string{
			"launchctl bootout system/" + launchdLabel,
			"launchctl bootstrap system " + plist,
			"launchctl enable system/" + launchdLabel,
			"launchctl kickstart -k system/" + launchdLabel,
		}
		r.isRestart = func(line string) bool { return strings.HasPrefix(line, "launchctl kickstart -k system/"+launchdLabel) }
		r.logHint = "tail -n 50 /"
	case svcProcd:
		h, sim := newProcdHost(t, 0)
		c, cfg := procdConfig(t, common{})
		r.env = testEnv(t)
		if _, err := doInstall(r.env, c, cfg, h.sys); err != nil {
			t.Fatal(err)
		}
		h.cmds = nil
		r.h, r.sim = h, sim
		r.restartCmds = []string{procdAgentScript + " restart"}
		r.isRestart = func(line string) bool { return line == procdAgentScript+" restart" }
		r.logHint = "logread -e relaymesh-agent"
	default:
		t.Fatalf("未知的服务管理器 %q", kind)
	}
	r.stageNewBinary(t)
	return r
}

// stageNewBinary 建好数据目录，把新版本的程序放进它的升级目录（Agent 下载暂存的位置），并备好一次自动升级的选项。
func (r *posixRig) stageNewBinary(t *testing.T) {
	t.Helper()
	r.dataDir = t.TempDir()
	r.staged = agent.StagedBinaryPath(r.dataDir)
	if err := os.MkdirAll(filepath.Dir(r.staged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.staged, []byte(newAgentBody), 0o700); err != nil {
		t.Fatal(err)
	}
	r.opts = upgradeOptions{from: r.staged, autoRollback: true, expect: "1.8.0", dataDir: r.dataDir, timeout: 5 * time.Second, removeSource: true}
}

// onRestart 登记「每成功重启一次服务（第 n 次）要发生什么」，用来模拟新进程起来之后是否连上了服务端。
func (r *posixRig) onRestart(f func(n int)) {
	n := 0
	r.h.hook = func(line string) {
		if r.isRestart(line) {
			n++
			f(n)
		}
	}
}

func (r *posixRig) markOnline(t *testing.T, version string) {
	t.Helper()
	if err := agent.WriteOnlineMarker(r.dataDir, version, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func (r *posixRig) run() (upgradeResult, error) { return doUpgradeWith(r.env, r.h.sys, r.opts) }

func (r *posixRig) note(t *testing.T) termproto.UpgradeNote {
	t.Helper()
	n := agent.ReadUpgradeNote(r.dataDir)
	if n == nil {
		t.Fatal("升级进程应留下结果文件")
	}
	return *n
}

// failRestart 让第 nth 次「重启 Agent 的最后一步」命令失败（其余命令照常执行）；失败的命令同样记进命令序列。
func (r *posixRig) failRestart(nth int) {
	inner := r.h.sys.run
	count := 0
	r.h.sys.run = func(name string, args ...string) (string, error) {
		line := strings.TrimSpace(name + " " + strings.Join(args, " "))
		if r.isRestart(line) {
			count++
			if count == nth {
				r.h.cmds = append(r.h.cmds, line)
				return "boom", errors.New("exit status 1")
			}
		}
		return inner(name, args...)
	}
}

func forEachPosixManager(t *testing.T, f func(t *testing.T, r *posixRig)) {
	for _, kind := range []string{svcLaunchd, svcProcd} {
		t.Run(kind, func(t *testing.T) { f(t, newPosixRig(t, kind)) })
	}
}

// 事务式升级在 launchd / procd 上还没有真机验证：能力闸门关着（默认构建）时，手动 --auto-rollback 也不开放，
// 什么都不碰；不带 --auto-rollback 的手动升级一直是这样工作的，不受闸门影响。systemd 没有这个拦阻（upgrade_auto_test.go）。
func TestAutoRollbackOnLaunchdAndProcdIsRefusedWhileTheGateIsOff(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		launchdSelfUpgradeStage, procdSelfUpgradeStage = "off", "off" // 装置为了跑引擎把它们打开了；用例结束时由装置的清理恢复
		r.opts.removeSource = false                                   // 下面还要继续用这份暂存的新程序
		_, err := r.run()
		if err == nil || !strings.Contains(err.Error(), "--auto-rollback") || !strings.Contains(err.Error(), "还没有在真机上验证") {
			t.Fatalf("闸门关着时应拒绝，并说明原因: %v", err)
		}
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("已安装的程序应原封不动: %q", got)
		}
		if len(r.h.cmds) != 0 {
			t.Fatalf("拒绝之前不该执行任何命令: %v", r.h.cmds)
		}
		if r.h.exists(r.bin + ".prev") {
			t.Fatal("拒绝之前不该留下旧程序的备份")
		}
		if n := agent.ReadUpgradeNote(r.dataDir); n != nil {
			t.Fatalf("没有开始升级就不该留下结果文件: %+v", n)
		}

		// 不带 --auto-rollback 的手动升级不受闸门影响。
		r.opts = upgradeOptions{from: r.staged}
		if _, err := r.run(); err != nil {
			t.Fatalf("手动升级不受闸门影响: %v", err)
		}
		if got := r.h.read(t, r.bin); got != newAgentBody {
			t.Fatalf("手动升级应把程序换成新版本: %q", got)
		}

		// 闸门打开（验证构建）之后，同一条命令放行（新装置自己打开闸门）。
		r2 := newPosixRig(t, r.name)
		r2.markOnline(t, "1.8.0")
		r2.onRestart(func(int) { r2.markOnline(t, "1.8.0") })
		res, err := r2.run()
		if err != nil || !res.Confirmed {
			t.Fatalf("闸门打开后应放行: res=%+v err=%v", res, err)
		}
	})
}

func TestAutoUpgradeConfirmsTheNewVersionOnLaunchdAndProcd(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		// 一份来自上一次升级的旧标记不能被当成这次的：升级进程在替换之前先把它清掉。
		r.markOnline(t, "1.8.0")
		r.onRestart(func(int) { r.markOnline(t, "1.8.0") })

		res, err := r.run()
		if err != nil {
			t.Fatal(err)
		}
		if got := r.h.read(t, r.bin); got != newAgentBody {
			t.Fatalf("可执行文件应换成新版本: %q", got)
		}
		if got := r.h.read(t, r.bin+".prev"); got != oldAgentBody {
			t.Fatalf("旧版本应保留为 .prev: %q", got)
		}
		if !res.Confirmed || res.PrevPath != r.bin+".prev" {
			t.Fatalf("结果不对: %+v", res)
		}
		// 只重启 Agent 一次；等上线靠标记，不靠反复查服务状态；守护进程不动。
		if got, want := strings.Join(r.h.cmds, "\n"), strings.Join(r.restartCmds, "\n"); got != want {
			t.Fatalf("命令序列不对:\n%s\n期望:\n%s", got, want)
		}
		for _, c := range r.h.cmds {
			if strings.Contains(c, "holder") {
				t.Fatalf("不应触碰守护进程: %s", c)
			}
		}
		if n := r.note(t); n.Outcome != termproto.UpgradeOutcomeOK || n.To != "1.8.0" {
			t.Fatalf("结果文件不对: %+v", n)
		}
		if _, err := os.Stat(r.staged); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("暂存的新程序用完应删除")
		}
	})
}

func TestAutoUpgradeRollsBackThroughTheServiceManagerOnLaunchdAndProcd(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		r.opts.timeout = 3 * time.Second
		r.onRestart(func(n int) {
			if n == 2 { // 第二次重启发生在还原之后：起来的是旧版本，它会连上
				r.markOnline(t, r.env.Version)
			}
		})

		res, err := r.run()
		if err == nil {
			t.Fatal("回滚不是成功，应返回错误让进程以非零退出")
		}
		for _, want := range []string{"新版本 1.8.0 没有在 3 秒内连上服务端", "已还原为旧版本并确认它重新连上了服务端"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("错误里应有 %q: %v", want, err)
			}
		}
		if res.Confirmed {
			t.Fatal("回滚不能标记为已确认")
		}
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("应还原为旧程序: %q", got)
		}
		// 升级重启一遍、还原重启一遍：都是这个服务管理器自己的命令，没有任何 systemctl。
		want := strings.Join(append(append([]string{}, r.restartCmds...), r.restartCmds...), "\n")
		if got := strings.Join(r.h.cmds, "\n"); got != want {
			t.Fatalf("命令序列不对:\n%s\n期望:\n%s", got, want)
		}
		if got := strings.Join(res.Commands, "\n"); got != want {
			t.Fatalf("结果里的命令记录应与实际执行的一致:\n%s", got)
		}
		if strings.Contains(strings.Join(r.h.cmds, "\n"), "systemctl") {
			t.Fatal("非 systemd 主机上不应出现 systemctl")
		}
		n := r.note(t)
		if n.Outcome != termproto.UpgradeOutcomeRolledBack || !strings.Contains(n.Detail, "已还原为旧版本 "+r.env.Version) {
			t.Fatalf("结果应说明已回滚及原因: %+v", n)
		}
	})
}

func TestAutoUpgradeRollsBackWhenTheServiceManagerRefusesToRestartOnLaunchdAndProcd(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		r.failRestart(1) // 替换之后第一次重启就被拒绝（例如主机正在关机）
		r.onRestart(func(int) { r.markOnline(t, r.env.Version) })

		_, err := r.run()
		if err == nil || !strings.Contains(err.Error(), "替换后无法重启服务") || !strings.Contains(err.Error(), "已还原为旧版本并确认它重新连上了服务端") {
			t.Fatalf("重启被拒应走还原，并说明原因: %v", err)
		}
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("应还原为旧程序: %q", got)
		}
		want := strings.Join(append(append([]string{}, r.restartCmds...), r.restartCmds...), "\n")
		if got := strings.Join(r.h.cmds, "\n"); got != want {
			t.Fatalf("命令序列不对:\n%s", got)
		}
		if n := r.note(t); n.Outcome != termproto.UpgradeOutcomeRolledBack || !strings.Contains(n.Detail, "替换后无法重启服务") {
			t.Fatalf("结果应说明回滚原因: %+v", n)
		}
	})
}

func TestAutoUpgradeSaysSoWhenTheRestoredVersionDoesNotComeBackOnLaunchdAndProcd(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		r.opts.timeout = 2 * time.Second // 旧版本也不会上线：没有任何标记被写下

		_, err := r.run()
		if err == nil || !strings.Contains(err.Error(), "已还原旧版本，但它也没有在 60 秒内连上服务端") {
			t.Fatalf("旧版本也没回来必须如实说，而不是假装还原成功: %v", err)
		}
		if !strings.Contains(err.Error(), r.logHint) {
			t.Fatalf("应指向这个服务管理器自己的日志命令 %q: %v", r.logHint, err)
		}
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("磁盘上应已是旧程序: %q", got)
		}
		if n := r.note(t); n.Outcome != termproto.UpgradeOutcomeFailed || !strings.Contains(n.Detail, "它也没有连上服务端") {
			t.Fatalf("结果应标失败并说明: %+v", n)
		}
	})
}

func TestAutoUpgradeReportsWhenTheRestoredServiceCannotBeRestartedOnLaunchdAndProcd(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		r.opts.timeout = 2 * time.Second
		r.failRestart(2) // 还原之后的重启也被拒绝

		_, err := r.run()
		if err == nil || !strings.Contains(err.Error(), "旧版本已还原，但重启服务失败") {
			t.Fatalf("还原后重启失败要如实说: %v", err)
		}
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("磁盘上应已是旧程序（服务下次启动起来的就是旧版本）: %q", got)
		}
		if n := r.note(t); n.Outcome != termproto.UpgradeOutcomeFailed || !strings.Contains(n.Detail, "重启服务失败") {
			t.Fatalf("结果应标失败并说明: %+v", n)
		}
	})
}

// 用户级的 launchd 任务在 gui/<uid> 域里：升级重启与还原重启都必须用这个域，而不是 system。
func TestAutoUpgradeOnUserLevelLaunchdUsesTheUserDomain(t *testing.T) {
	openPosixGate(t)
	h, env := installedHost(t, "darwin", 501, common{user: true})
	dataDir := t.TempDir()
	staged := agent.StagedBinaryPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(staged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte(newAgentBody), 0o700); err != nil {
		t.Fatal(err)
	}
	h.hook = func(line string) {
		if strings.HasPrefix(line, "launchctl kickstart -k gui/501/") {
			_ = agent.WriteOnlineMarker(dataDir, "1.8.0", time.Now())
		}
	}
	res, err := doUpgradeWith(env, h.sys, upgradeOptions{
		wantUser: true, from: staged, autoRollback: true, expect: "1.8.0", dataDir: dataDir, timeout: 5 * time.Second, removeSource: true,
	})
	if err != nil || !res.Confirmed || !res.User {
		t.Fatalf("用户级升级应成功: %+v %v", res, err)
	}
	for _, c := range h.cmds {
		if !strings.HasPrefix(c, "launchctl ") || strings.Contains(c, " system") {
			t.Fatalf("用户级任务不应碰 system 域: %s", c)
		}
	}
	if len(h.cmds) != 4 || !strings.HasPrefix(h.cmds[0], "launchctl bootout gui/501/"+launchdLabel) {
		t.Fatalf("命令序列不对: %v", h.cmds)
	}
}

// 调用方（专用升级器）已经创建了上报器时，doUpgradeWith 直接用它，不再创建第二个，也不负责关闭它：
// 升级进度队列只有一个写入者，生命周期由创建者管。
func TestAutoUpgradeUsesAnInjectedReporterAndLeavesItsLifetimeToTheCaller(t *testing.T) {
	r := newPosixRig(t, svcLaunchd)
	hub := newReportHub(t)
	stage := agent.UpgradeDir(r.dataDir)
	job := agent.NewUpgradeJob(reportTestID, reportTestTicket, hub.srv.URL, agent.TrustOptions{Insecure: true}, "1.7.0-test", "1.8.0", time.Now())
	if err := agent.WriteUpgradeJob(stage, job); err != nil {
		t.Fatal(err)
	}
	rep := agent.NewUpgradeReporter(stage, agent.ReporterOptions{})
	if rep == nil {
		t.Fatal("作业单有效，应能创建上报器")
	}
	r.opts.reporter = rep
	r.onRestart(func(int) { r.markOnline(t, "1.8.0") })

	if _, err := r.run(); err != nil {
		t.Fatal(err)
	}
	// 成功收尾时上报器被标记为终态，但 doUpgradeWith 没有关闭它：作业单仍在，等创建者来 Close。
	if _, err := os.Stat(agent.UpgradeJobPath(stage)); err != nil {
		t.Fatalf("注入的上报器应由调用方关闭，作业单此时还应在: %v", err)
	}
	rep.Close(5 * time.Second)
	if _, err := os.Stat(agent.UpgradeJobPath(stage)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("调用方关闭之后（成功已收尾）作业单应被清掉: %v", err)
	}
	// 步骤只经这一个上报器送出：序号连续、没有重复（成功不汇报）。
	hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4")
}

// 还原重启的命令与升级重启的命令分开定义：systemd 要先清掉启动频率限制，其余两个管理器沿用升级重启。
func TestRollbackRestartCommandsAndLogHintsPerServiceManager(t *testing.T) {
	cmdLines := func(cmds []svcCmd) []string {
		var out []string
		for _, c := range cmds {
			out = append(out, strings.Join(c.argv, " "))
		}
		return out
	}
	var s sysOps

	sys := systemdMgr{}
	got := sys.rollbackRestartCmds(s, serviceScope{})
	if want := []string{"systemctl reset-failed " + systemdUnitName, "systemctl restart " + systemdUnitName}; strings.Join(cmdLines(got), "|") != strings.Join(want, "|") {
		t.Fatalf("systemd 系统级: %v", cmdLines(got))
	}
	if !got[0].ignoreErr || got[1].ignoreErr {
		t.Fatalf("清失败状态可以失败（没有失败状态可清），重启不能失败: %+v", got)
	}
	got = sys.rollbackRestartCmds(s, serviceScope{user: true})
	if want := []string{"systemctl --user reset-failed " + systemdUnitName, "systemctl --user restart " + systemdUnitName}; strings.Join(cmdLines(got), "|") != strings.Join(want, "|") {
		t.Fatalf("systemd 用户级: %v", cmdLines(got))
	}
	if h := sys.logHint(serviceScope{}); h != "journalctl -u "+systemdUnitName+" -n 50" {
		t.Fatalf("systemd 日志提示: %q", h)
	}
	if h := sys.logHint(serviceScope{user: true}); h != "journalctl --user -u "+systemdUnitName+" -n 50" {
		t.Fatalf("systemd 用户级日志提示: %q", h)
	}

	hostSys := sysOps{goos: "darwin", euid: 0}
	scope := serviceScope{unitPath: "/Library/LaunchDaemons/" + launchdLabel + ".plist", logPath: "/var/log/relaymesh-agent.log"}
	l := launchdMgr{}
	if a, b := cmdLines(l.rollbackRestartCmds(hostSys, scope)), cmdLines(l.upgradeRestartCmds(hostSys, scope)); strings.Join(a, "|") != strings.Join(b, "|") || len(a) == 0 {
		t.Fatalf("launchd 还原重启应与升级重启相同: %v %v", a, b)
	}
	if h := l.logHint(scope); h != "tail -n 50 /var/log/relaymesh-agent.log" {
		t.Fatalf("launchd 日志提示: %q", h)
	}

	p := procdMgr{}
	if a, b := cmdLines(p.rollbackRestartCmds(hostSys, serviceScope{})), cmdLines(p.upgradeRestartCmds(hostSys, serviceScope{})); strings.Join(a, "|") != strings.Join(b, "|") || len(a) == 0 {
		t.Fatalf("procd 还原重启应与升级重启相同: %v %v", a, b)
	}
	if h := p.logHint(serviceScope{}); h != "logread -e relaymesh-agent" {
		t.Fatalf("procd 日志提示: %q", h)
	}
}
