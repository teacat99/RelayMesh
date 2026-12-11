//go:build !windows

package cli

// 用户态看护（没有 systemd 的 Linux，比如 Android 上的 proot）的 Web 一键升级：cli 一侧的闸门、交接与自查（#359 第一期）。
// 看护进程本身（请求文件的校验、侧子进程、补跑、退避……）由 supervise 包用真实进程测试；升级器一侧的补跑在
// selfupgrade_userland_rerun_test.go。这里要钉住的几件事：
//   - 闸门默认关：关着时看护不启用通道、Agent 不声明能力、各处的说明与以前一致；
//   - 升级器的命令行只能由看护清单推出，请求里不带命令行；
//   - Agent 只有「已安装的、由看护直接拉起、看护亮了能力」时才声明升级能力（旧看护收到请求会直接退出，所以不能赌）；
//   - 交接 = 先校验、再补写执行参数、再请求看护、再等认领；任何一步不成就什么都没有发生，已安装的程序一个字节不动；
//   - web-upgrade on 的自查如实说出看护没在运行 / 是旧版本，不让所有者以为开了。

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

// setUserlandGate 设置用户态看护升级器通道的闸门，用例结束时恢复。
func setUserlandGate(t *testing.T, v string) {
	t.Helper()
	restore := userlandSelfUpgradeStage
	t.Cleanup(func() { userlandSelfUpgradeStage = restore })
	userlandSelfUpgradeStage = v
}

// ulRequest 是一次对看护的调用（自查或请求）。
type ulRequest struct {
	ref  supervise.Ref
	job  string
	ppid int
}

// ulSeam 替换与看护通信的两个动作并记录调用：真实实现要有真正的看护进程。
type ulSeam struct {
	readyErr   error
	readyCalls []ulRequest
	requests   []ulRequest
	requestErr error
	// onRequest 模拟看护收到请求之后发生的事（升级器认领作业、请求文件落盘……）。
	onRequest func(ref supervise.Ref, job string)
}

func installUlSeam(t *testing.T) *ulSeam {
	t.Helper()
	s := &ulSeam{}
	oldReady, oldRequest := userlandUpdaterReady, userlandUpdaterRequest
	t.Cleanup(func() { userlandUpdaterReady, userlandUpdaterRequest = oldReady, oldRequest })
	userlandUpdaterReady = func(ref supervise.Ref, parent int) error {
		s.readyCalls = append(s.readyCalls, ulRequest{ref: ref, ppid: parent})
		return s.readyErr
	}
	userlandUpdaterRequest = func(ref supervise.Ref, job string, parent int, _ time.Time) error {
		s.requests = append(s.requests, ulRequest{ref: ref, job: job, ppid: parent})
		if s.requestErr != nil {
			return s.requestErr
		}
		if s.onRequest != nil {
			s.onRequest(ref, job)
		}
		return nil
	}
	return s
}

// ulRig 是一台装好了服务的无 systemd 假主机（系统级或用户级）、一份暂存好的新程序、一份指向假 Hub 的作业单，
// 以及假时钟（等认领时 sleep 推进它，等 30 秒不会真的等）与假进程表。
type ulRig struct {
	t        *testing.T
	h        *fakeHost
	sim      *ulSim
	env      Env
	cfg      resolved
	seam     *ulSeam
	hub      *reportHub
	user     bool
	bin      string // 已安装程序在假主机上的逻辑路径
	manifest string // Agent 的看护清单（逻辑路径）
	ref      supervise.Ref
	stage    string
	jobID    string
	staged   string
	now      time.Time
	ppid     int
	environ  map[string]string // 看护写进 Agent 子进程的环境
	live     map[int]bool      // 假进程表：哪些进程号「还活着」
	facts    posixFacts
}

func newUlRig(t *testing.T, user bool) *ulRig {
	t.Helper()
	setUserlandGate(t, posixSelfUpgradeStageOn)
	euid, bin, manifest, state := 0, ulSystemBin, ulSystemAgent, ulSystemState
	if user {
		euid, bin, manifest, state = 1000, ulUserBin, ulUserAgent, ulUserState
	}
	h, sim := newUserlandHost(t, euid)
	_, _, cfg := ulInstall(t, h, common{user: user})
	env := testEnv(t) // 安装时的输出不带进后面的断言
	r := &ulRig{
		t: t, h: h, sim: sim, env: env, cfg: cfg, seam: installUlSeam(t), hub: newReportHub(t), user: user,
		bin: bin, manifest: manifest, jobID: reportTestID, now: time.Now(), ppid: 4242, live: map[int]bool{},
	}
	r.ref = supervise.Ref{Name: supervise.NameAgent, StateDir: h.sys.p(state)}
	r.stage = agent.UpgradeDir(cfg.dataDir)
	r.environ = map[string]string{supervise.EnvStateDir: r.ref.StateDir, supervise.EnvName: supervise.NameAgent}
	h.sys.exe = h.sys.p(bin) // 当前运行的就是已安装的那份程序
	h.sys.txnEnv = agent.TxnEnv{
		BootID:   func() string { return "b" },
		Now:      func() time.Time { return r.now },
		PidAlive: func(pid int) bool { return r.live[pid] },
	}
	h.sys.sleep = func(d time.Duration) { r.now = r.now.Add(d) }
	r.facts = posixFacts{
		getenv: func(k string) string { return r.environ[k] },
		ppid:   func() int { return r.ppid },
		now:    func() time.Time { return r.now },
	}
	r.staged = agent.StagedBinaryPath(cfg.dataDir)
	if err := os.MkdirAll(filepath.Dir(r.staged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.staged, []byte(newAgentBody), 0o700); err != nil {
		t.Fatal(err)
	}
	r.writeJob()
	h.cmds = nil
	return r
}

func (r *ulRig) writeJob() {
	r.t.Helper()
	j := agent.NewUpgradeJob(r.jobID, reportTestTicket, r.hub.srv.URL, agent.TrustOptions{Insecure: true}, "1.7.0-test", "1.8.0", r.now)
	if err := agent.WriteUpgradeJob(r.stage, j); err != nil {
		r.t.Fatal(err)
	}
}

// claim 模拟升级器启动后认领作业（认领者是本测试进程）。
func (r *ulRig) claim() {
	r.t.Helper()
	if _, err := agent.ClaimUpgradeJob(r.stage, r.jobID, r.h.sys.txnEnv); err != nil {
		r.t.Fatal(err)
	}
}

// foreignClaim 写一份别的进程的认领（pid 是否「活着」由 r.live 决定）；必须在写作业单之后调用（写作业单会清掉旧认领）。
func (r *ulRig) foreignClaim(id string, pid int) {
	r.t.Helper()
	data, err := json.Marshal(agent.UpgradeClaim{ID: id, PID: pid, At: r.now.Unix()})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(agent.UpgradeClaimPath(r.stage), append(data, '\n'), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// writeRequestFile 模拟看护收到请求前、请求文件在状态目录里的样子。
func (r *ulRig) writeRequestFile() {
	r.t.Helper()
	if err := os.MkdirAll(r.ref.StateDir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(r.ref.RequestPath(), []byte(`{"v":1}`), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *ulRig) upgrader() *agent.SelfUpgrade {
	return userlandSelfUpgrader(r.h.sys, r.facts, r.env, r.cfg)
}

func (r *ulRig) mustUpgrader() *agent.SelfUpgrade {
	r.t.Helper()
	su := r.upgrader()
	if su == nil {
		r.t.Fatal("前提：已安装的、由看护拉起的 Agent 在看护亮了能力时应声明升级能力")
	}
	return su
}

func (r *ulRig) handoffTo(version string) error {
	r.t.Helper()
	return r.mustUpgrader().Handoff(context.Background(), r.staged, version)
}

func (r *ulRig) handoff() error {
	r.t.Helper()
	return r.handoffTo("1.8.0")
}

// wantUntouched 断言交接没有留下任何东西：已安装的程序与暂存的新程序都原样，没有执行过任何命令。
func (r *ulRig) wantUntouched() {
	r.t.Helper()
	if got := r.h.read(r.t, r.bin); got != oldAgentBody {
		r.t.Fatalf("已安装的程序应原封不动，实际 %q", got)
	}
	if !fileExists(r.staged) {
		r.t.Fatal("交接失败时暂存的新程序要留着（Agent 会按自己的流程清理）")
	}
	if len(r.h.cmds) != 0 {
		r.t.Fatalf("交接方不该自己执行任何命令，实际 %v", r.h.cmds)
	}
}

func forEachUlScope(t *testing.T, f func(t *testing.T, r *ulRig)) {
	t.Helper()
	for _, user := range []bool{false, true} {
		name := "系统级安装"
		if user {
			name = "用户级安装"
		}
		t.Run(name, func(t *testing.T) { f(t, newUlRig(t, user)) })
	}
}

// ---------- 命令行与钩子 ----------

func TestUserlandUpdaterArgvIsDerivedFromTheManifestOnly(t *testing.T) {
	const dd = "/data/agent"
	logFile := filepath.Join(dd, posixUpdaterLogName)
	mf := func(name, dir string, argv ...string) supervise.Manifest {
		return supervise.Manifest{Name: name, Argv: argv, DataDir: dir}
	}
	good := []struct {
		name string
		m    supervise.Manifest
		want []string
	}{
		{"Agent 单独的程序：<程序> run …", mf(supervise.NameAgent, dd, "/usr/local/bin/relaymesh-agent", "run", "--server", "https://hub.example.com"),
			[]string{"/usr/local/bin/relaymesh-agent", "updater", "run", "--data-dir", dd, "--log-file", logFile}},
		{"主程序的 agent 形态：<程序> agent run …", mf(supervise.NameAgent, dd, "/usr/bin/relaymesh", "agent", "run"),
			[]string{"/usr/bin/relaymesh", "agent", "updater", "run", "--data-dir", dd, "--log-file", logFile}},
		{"清单里其余的参数一概不带进升级器", mf(supervise.NameAgent, dd, "/opt/ra", "run", "--holder", "external", "--insecure", "--token", "x"),
			[]string{"/opt/ra", "updater", "run", "--data-dir", dd, "--log-file", logFile}},
	}
	for _, c := range good {
		t.Run(c.name, func(t *testing.T) {
			got, ok := userlandUpdaterArgv(c.m)
			if !ok || !slices.Equal(got, c.want) {
				t.Fatalf("命令行 = %q（ok=%v），应是 %q", got, ok, c.want)
			}
		})
	}
	bad := map[string]supervise.Manifest{
		"会话守护的看护不接受升级请求":        mf(supervise.NameHolder, dd, "/usr/local/bin/relaymesh-agent", "holder", "run"),
		"会话守护的看护，命令行恰好形如 agent": mf(supervise.NameHolder, dd, "/usr/local/bin/relaymesh-agent", "run"),
		"数据目录是相对路径":             mf(supervise.NameAgent, "data", "/usr/local/bin/relaymesh-agent", "run"),
		"没有数据目录":                mf(supervise.NameAgent, "", "/usr/local/bin/relaymesh-agent", "run"),
		"程序是相对路径":               mf(supervise.NameAgent, dd, "relaymesh-agent", "run"),
		"命令行只有程序":               mf(supervise.NameAgent, dd, "/usr/local/bin/relaymesh-agent"),
		"没有命令行":                 mf(supervise.NameAgent, dd),
		"不是 run 子命令":            mf(supervise.NameAgent, dd, "/usr/local/bin/relaymesh-agent", "version"),
		"agent 之后不是 run":        mf(supervise.NameAgent, dd, "/usr/bin/relaymesh", "agent", "status"),
		"agent 之后什么都没有":         mf(supervise.NameAgent, dd, "/usr/bin/relaymesh", "agent"),
	}
	for name, m := range bad {
		t.Run("拒绝："+name, func(t *testing.T) {
			if got, ok := userlandUpdaterArgv(m); ok || got != nil {
				t.Fatalf("不该给出命令行，得到 %q", got)
			}
		})
	}

	t.Run("真实安装出来的清单", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		_, _, cfg := ulInstall(t, h, common{})
		got, ok := userlandUpdaterArgv(ulManifest(t, h, ulSystemAgent))
		want := []string{ulSystemBin, "updater", "run", "--data-dir", cfg.dataDir, "--log-file", filepath.Join(cfg.dataDir, posixUpdaterLogName)}
		if !ok || !slices.Equal(got, want) {
			t.Fatalf("命令行 = %q（ok=%v），应是 %q", got, ok, want)
		}
		if _, ok := userlandUpdaterArgv(ulManifest(t, h, ulSystemHolder)); ok {
			t.Fatal("会话守护进程的清单不能推出升级器命令行")
		}
	})
}

func TestSuperviseUpdaterHooksFollowTheGate(t *testing.T) {
	t.Run("闸门关着（默认）：看护不启用升级器通道，行为与以前完全一样", func(t *testing.T) {
		if userlandSelfUpgradeStage != "off" {
			t.Fatalf("默认构建的闸门必须是 off，实际 %q", userlandSelfUpgradeStage)
		}
		if h := superviseUpdaterHooks(); h != nil {
			t.Fatalf("闸门关着时不该有钩子: %+v", h)
		}
	})

	t.Run("闸门打开：钩子按清单推命令行，并如实报告有没有没收尾的事务", func(t *testing.T) {
		setUserlandGate(t, posixSelfUpgradeStageOn)
		hooks := superviseUpdaterHooks()
		if hooks == nil || hooks.Argv == nil || hooks.Pending == nil {
			t.Fatalf("闸门打开时应给出钩子: %+v", hooks)
		}
		m := supervise.Manifest{Name: supervise.NameAgent, Argv: []string{"/usr/local/bin/relaymesh-agent", "run"}, DataDir: "/data/agent"}
		a, aok := hooks.Argv(m)
		b, bok := userlandUpdaterArgv(m)
		if aok != bok || !slices.Equal(a, b) {
			t.Fatalf("钩子的命令行必须就是 userlandUpdaterArgv 的结果: %q vs %q", a, b)
		}
		if hooks.MaxRuntime <= userlandRerunBudget {
			t.Fatalf("看护对升级器的硬上限（%s）必须比补跑的预算（%s）长，否则补跑到一半被掐掉", hooks.MaxRuntime, userlandRerunBudget)
		}

		dir := t.TempDir()
		if hooks.Pending(dir) {
			t.Fatal("没有事务时不该说有没收尾的事务")
		}
		l, err := agent.BeginUpgradeTxn(dir, agent.UpgradeTxn{From: "1.7.0", To: "1.8.0", BinPath: "/x/bin", PrevPath: "/x/bin.prev"},
			time.Minute, time.Minute, agent.TxnEnv{BootID: func() string { return "b" }})
		if err != nil {
			t.Fatal(err)
		}
		if !hooks.Pending(dir) {
			t.Fatal("事务没收尾时应报告有（看护据此补跑升级器）")
		}
		if err := l.Advance(agent.TxnConfirmed, "ok"); err != nil {
			t.Fatal(err)
		}
		if hooks.Pending(dir) {
			t.Fatal("事务已经是终态，不该再补跑")
		}
	})
}

// ---------- Agent 的升级能力 ----------

func TestUserlandSelfUpgraderOnlyForAnInstalledSupervisedAgentWithTheCapability(t *testing.T) {
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		su := r.upgrader()
		if su == nil || su.Handoff == nil || su.Rehearse == nil || su.Recover == nil {
			t.Fatalf("前提：已安装、由看护直接拉起、看护亮了能力的 Agent 应声明升级能力，且带交接 / 预演 / 恢复三件套: %+v", su)
		}
		if su.AutoRemote != nil {
			t.Fatal("用户态看护这一期不支持自动升级，不该提供远程设置模式的通道")
		}
		// 能力是拿 Agent 自己的看护标识与它的父进程号去问的：旧看护认不得请求，必须先问清楚。
		want := []ulRequest{{ref: r.ref, ppid: r.ppid}}
		if !reflect.DeepEqual(r.seam.readyCalls, want) {
			t.Fatalf("向看护确认能力的调用 = %+v，应是 %+v", r.seam.readyCalls, want)
		}
	})

	cases := []struct {
		name   string
		mutate func(r *ulRig)
	}{
		{"前台运行：没有看护写下的环境", func(r *ulRig) { r.environ = map[string]string{} }},
		{"环境里没有看护的名字", func(r *ulRig) { delete(r.environ, supervise.EnvName) }},
		{"环境里没有状态目录", func(r *ulRig) { delete(r.environ, supervise.EnvStateDir) }},
		{"是会话守护进程的看护", func(r *ulRig) { r.environ[supervise.EnvName] = supervise.NameHolder }},
		{"状态目录对不上任何安装位置", func(r *ulRig) { r.environ[supervise.EnvStateDir] = r.t.TempDir() }},
		{"清单不在了", func(r *ulRig) {
			if err := os.Remove(r.h.sys.p(r.manifest)); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"运行的不是已安装的那份程序", func(r *ulRig) { r.h.sys.exe = otherBinary(r.t) }},
		{"父进程是 init（被收养了，看护已经不在）", func(r *ulRig) { r.ppid = 1 }},
		{"取不到父进程号", func(r *ulRig) { r.ppid = 0 }},
		{"看护没有在运行", func(r *ulRig) { r.seam.readyErr = supervise.ErrNotRunning }},
		{"看护是旧版本（没有亮出能力）", func(r *ulRig) { r.seam.readyErr = supervise.ErrNoUpdaterCap }},
		{"看护不是 Agent 的父进程", func(r *ulRig) { r.seam.readyErr = errors.New("看护不是你的父进程") }},
		{"调用方没有给环境查询", func(r *ulRig) { r.facts.getenv = nil }},
		{"调用方没有给父进程查询", func(r *ulRig) { r.facts.ppid = nil }},
	}
	for _, c := range cases {
		t.Run("不声明："+c.name, func(t *testing.T) {
			r := newUlRig(t, false)
			c.mutate(r)
			if su := r.upgrader(); su != nil {
				t.Fatal("不满足前提时不能声明升级能力")
			}
		})
	}
}

func TestPosixSelfUpgraderDispatchesToTheUserlandUpgraderOnlyWhenTheGateIsOpen(t *testing.T) {
	r := newUlRig(t, false)
	if su := posixSelfUpgrader(r.h.sys, r.facts, r.env, r.cfg, posixStageOf(svcUserland)); su == nil {
		t.Fatal("闸门打开时，条件满足的用户态看护 Agent 应声明升级能力")
	}
	setUserlandGate(t, "off")
	if su := posixSelfUpgrader(r.h.sys, r.facts, r.env, r.cfg, posixStageOf(svcUserland)); su != nil {
		t.Fatal("闸门关着时，哪怕条件都满足也不能声明升级能力")
	}
}

// ---------- 交接 ----------

func TestUserlandHandoffWritesTheSpecRequestsTheSupervisorAndWaitsForTheClaim(t *testing.T) {
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		r.seam.onRequest = func(supervise.Ref, string) { r.claim() }
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		// 请求：一次，对的是这个看护，带作业标识与看护的进程号，不带任何命令行。
		if want := []ulRequest{{ref: r.ref, job: r.jobID, ppid: r.ppid}}; !reflect.DeepEqual(r.seam.requests, want) {
			t.Fatalf("对看护的请求 = %+v，应是 %+v", r.seam.requests, want)
		}
		// 作业单里补写了升级器的执行参数：升级器据此找到暂存的新程序、数据目录与安装范围。
		job, ok := agent.ReadUpgradeJob(r.stage, r.now)
		if !ok || job.Updater == nil || job.Updater.Posix == nil || job.Updater.Win != nil {
			t.Fatalf("作业单里应补写 posix 小节: %v %+v", ok, job.Updater)
		}
		wantPosix := agent.PosixUpdaterSpec{Manager: agent.PosixManagerUserland, Job: userlandUpdaterJob, JobFile: r.ref.RequestPath()}
		if *job.Updater.Posix != wantPosix {
			t.Fatalf("posix 小节 = %+v，应是 %+v", *job.Updater.Posix, wantPosix)
		}
		sp := job.Updater
		if sp.Staged != r.staged || !sp.RemoveSource || sp.DataDir != r.cfg.dataDir || sp.User != r.user {
			t.Fatalf("执行参数不对: %+v", sp)
		}
		// 交接方自己不换程序、不执行命令：升级由看护拉起的升级器做。
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("交接不该改动已安装的程序: %q", got)
		}
		if !fileExists(r.staged) {
			t.Fatal("暂存的新程序要留给升级器")
		}
		if len(r.h.cmds) != 0 {
			t.Fatalf("交接方不该执行命令: %v", r.h.cmds)
		}
	})
}

func TestUserlandHandoffWithoutAClaimWithdrawsTheRequest(t *testing.T) {
	r := newUlRig(t, false)
	start := r.now
	r.seam.onRequest = func(supervise.Ref, string) { r.writeRequestFile() } // 看护收到了，但升级器没有真的起来
	err := r.handoff()
	if err == nil {
		t.Fatal("等不到升级器认领时必须失败")
	}
	for _, want := range []string{"30 秒", "请求已撤销", "没有被改动", r.ref.LogPath(), posixUpdaterLogName} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误说明里应有 %q: %v", want, err)
		}
	}
	if fileExists(r.ref.RequestPath()) {
		t.Fatal("等不到认领时要撤掉请求文件，否则看护之后可能自己把升级器拉起来、而交接方早已报了失败")
	}
	if _, ok := agent.ReadUpgradeClaim(r.stage); ok {
		t.Fatal("没有升级器认领，不该有认领文件")
	}
	if waited := r.now.Sub(start); waited < posixUpdaterClaimWait {
		t.Fatalf("应当等满 %s 才放弃，实际只等了 %s", posixUpdaterClaimWait, waited)
	}
	r.wantUntouched()
}

func TestUserlandHandoffKeepsAnUpdaterThatClaimedAtTheLastMoment(t *testing.T) {
	r := newUlRig(t, false)
	start := r.now
	claimed := false
	// 认领恰好落在「最后一次查看认领」与「判断超时」之间：这时升级器已经在干活，不能把请求当成失败撤掉。
	r.facts.now = func() time.Time {
		if !claimed && r.now.Sub(start) >= posixUpdaterClaimWait {
			claimed = true
			r.claim()
		}
		return r.now
	}
	r.seam.onRequest = func(supervise.Ref, string) { r.writeRequestFile() }
	if err := r.handoff(); err != nil {
		t.Fatalf("超时瞬间才认领的升级器已经在干活，不能当成失败: %v", err)
	}
	if !claimed {
		t.Fatal("前提：认领应在超时的那一刻写下")
	}
	if c, ok := agent.ReadUpgradeClaim(r.stage); !ok || c.ID != r.jobID {
		t.Fatalf("认领必须保留: %+v %v", c, ok)
	}
}

func TestUserlandHandoffReportsARequestFailureWithoutWaiting(t *testing.T) {
	r := newUlRig(t, false)
	start := r.now
	r.seam.requestErr = supervise.ErrNotRunning
	err := r.handoff()
	if !errors.Is(err, supervise.ErrNotRunning) || !strings.Contains(err.Error(), "没有被改动") {
		t.Fatalf("应带着原因说明失败，且说明程序没动: %v", err)
	}
	if r.now != start {
		t.Fatalf("请求都没送出去，不该再等认领（等了 %s）", r.now.Sub(start))
	}
	r.wantUntouched()
}

func TestUserlandHandoffRefusesBeforeTouchingAnything(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(r *ulRig)
		version string
		want    string
	}{
		{"没有作业单", func(r *ulRig) {
			if err := os.Remove(agent.UpgradeJobPath(r.stage)); err != nil {
				r.t.Fatal(err)
			}
		}, "1.8.0", "没有有效的升级作业单"},
		{"作业单已过期", func(r *ulRig) {
			j := agent.NewUpgradeJob(r.jobID, reportTestTicket, r.hub.srv.URL, agent.TrustOptions{Insecure: true}, "1.7.0-test", "1.8.0", r.now.Add(-2*agent.UpgradeJobTTL))
			if err := agent.WriteUpgradeJob(r.stage, j); err != nil {
				r.t.Fatal(err)
			}
		}, "1.8.0", "没有有效的升级作业单"},
		{"作业单的目标版本与要升级的版本不一致", func(*ulRig) {}, "1.9.0", "不一致"},
		{"已经有一个认领者还活着的升级器", func(r *ulRig) {
			r.foreignClaim("another-job", 424242)
			r.live[424242] = true
		}, "1.8.0", "424242"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newUlRig(t, false)
			c.setup(r)
			err := r.handoffTo(c.version)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("应拒绝并说明 %q，得到 %v", c.want, err)
			}
			if len(r.seam.requests) != 0 {
				t.Fatalf("校验没过就不能请求看护: %+v", r.seam.requests)
			}
			if job, ok := agent.ReadUpgradeJob(r.stage, r.now); ok && job.Updater != nil {
				t.Fatalf("校验没过就不能往作业单里补写执行参数: %+v", job.Updater)
			}
			r.wantUntouched()
		})
	}
}

func TestUserlandHandoffIgnoresAClaimWhoseOwnerIsGone(t *testing.T) {
	r := newUlRig(t, false)
	r.foreignClaim("old-job", 424243) // 认领者早已不在（假进程表里没有它）
	r.seam.onRequest = func(supervise.Ref, string) { r.claim() }
	if err := r.handoff(); err != nil {
		t.Fatalf("没人负责的旧认领不该挡住新的交接: %v", err)
	}
	if c, ok := agent.ReadUpgradeClaim(r.stage); !ok || c.ID != r.jobID {
		t.Fatalf("新升级器应接手认领: %+v %v", c, ok)
	}
}

// 作业单里的请求文件名由 agent 包校验、由 supervise 包决定：两边各写了一份字面量，必须钉住它们一致，
// 否则交接补写的参数会被升级器当成不合规而拒绝（或者更糟：校验放过了别的文件）。
func TestUserlandRequestFileNameIsPinnedBetweenTheAgentAndSupervisePackages(t *testing.T) {
	got := filepath.Base(supervise.Ref{Name: supervise.NameAgent, StateDir: "/state"}.RequestPath())
	if got != agent.PosixUserlandRequestBase {
		t.Fatalf("看护的请求文件名 %q 与作业单校验用的 %q 不一致", got, agent.PosixUserlandRequestBase)
	}
	if userlandUpdaterJob == "" || expectedPosixJob(agent.PosixManagerUserland) != userlandUpdaterJob {
		t.Fatalf("作业单里的单元名要与升级器核对用的一致: %q vs %q", userlandUpdaterJob, expectedPosixJob(agent.PosixManagerUserland))
	}
}

// ---------- 闸门关着：一切与以前一致 ----------

func TestUserlandGateOffKeepsTheOldBehaviour(t *testing.T) {
	h, _ := newUserlandHost(t, 0)
	_, env, cfg := ulInstall(t, h, common{})
	facts := posixFacts{
		getenv: func(k string) string {
			return map[string]string{supervise.EnvStateDir: h.sys.p(ulSystemState), supervise.EnvName: supervise.NameAgent}[k]
		},
		ppid: func() int { return 4242 },
	}
	h.sys.exe = h.sys.p(ulSystemBin)
	if got := posixStageOf(svcUserland); got != "off" {
		t.Fatalf("闸门默认应是 off，实际 %q", got)
	}
	if su := posixSelfUpgrader(h.sys, facts, env, cfg, posixStageOf(svcUserland)); su != nil {
		t.Fatal("闸门关着时 Agent 不能声明升级能力")
	}
	if hooks := superviseUpdaterHooks(); hooks != nil {
		t.Fatal("闸门关着时看护不启用升级器通道")
	}
	if err := (userlandMgr{}).selfUpgradeBlocker(); !errors.Is(err, errUserlandNoSelf) {
		t.Fatalf("闸门关着时的说明应是原来的平台限制: %v", err)
	}
	if err := webUpgradeHostError(h.sys, false); !errors.Is(err, errUserlandNoSelf) {
		t.Fatalf("web-upgrade on 应给原来的说明: %v", err)
	}
	if err := autoUpgradePlatformError(h.sys, ""); !errors.Is(err, errUserlandNoSelf) || !isPlatformNoSelf(err) {
		t.Fatalf("自动升级应给原来的说明: %v", err)
	}
	if _, err := updaterDriverFor(env, h.sys); err == nil || !strings.Contains(err.Error(), "没有专用升级器") {
		t.Fatalf("闸门关着时 updater run 不该选出驱动: %v", err)
	}
}

// ---------- 闸门打开：web-upgrade on 与自动升级 ----------

func TestUserlandWebUpgradeOnNeedsAReadySupervisor(t *testing.T) {
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		check := func(readyErr error) error {
			r.seam.readyErr = readyErr
			return webUpgradeHostError(r.h.sys, r.user)
		}
		if err := check(nil); err != nil {
			t.Fatalf("看护在运行并亮了能力：应允许: %v", err)
		}
		// 自查问的是这个安装位置的 Agent 看护；不限定父进程（web-upgrade on 是另一个进程在问）。
		last := r.seam.readyCalls[len(r.seam.readyCalls)-1]
		if last.ref != r.ref || last.ppid != 0 {
			t.Fatalf("自查对象 = %+v，应是 %+v 且不限定父进程", last, ulRequest{ref: r.ref})
		}
		if err := check(supervise.ErrNotRunning); !errors.Is(err, errUserlandSupDown) {
			t.Fatalf("看护没在运行：应说明要先启动看护: %v", err)
		}
		if err := check(supervise.ErrNoUpdaterCap); !errors.Is(err, errUserlandSupOld) {
			t.Fatalf("旧看护：应说明要重启看护: %v", err)
		}
		boom := errors.New("boom")
		if err := check(boom); !errors.Is(err, boom) {
			t.Fatalf("其他错误要带着原因: %v", err)
		}
		for _, want := range []string{"supervise up", "supervise status"} {
			if !strings.Contains(errUserlandSupDown.Error()+errUserlandSupOld.Error(), want) {
				t.Errorf("说明里应有可照做的命令 %q", want)
			}
		}
		// 旧看护的说明不能直接教人执行不带选项的 supervise stop：它会连会话守护一起停，里面的终端会话随之结束；
		// 要指向 supervise status 给出的、只动 Agent 看护的命令，并把这个后果讲清楚。
		for _, want := range []string{"会话守护", "只动 Agent 的看护"} {
			if !strings.Contains(errUserlandSupOld.Error(), want) {
				t.Errorf("旧看护的说明应讲清不能不带选项地 stop（%q）: %v", want, errUserlandSupOld)
			}
		}
		if strings.Contains(errUserlandSupOld.Error(), "先执行 relaymesh-agent supervise stop") {
			t.Errorf("旧看护的说明不该再把不带选项的 supervise stop 当办法: %v", errUserlandSupOld)
		}
	})

	t.Run("没有装成常驻服务：沿用原来的说明，不去问看护", func(t *testing.T) {
		setUserlandGate(t, posixSelfUpgradeStageOn)
		seam := installUlSeam(t)
		h, _ := newUserlandHost(t, 0)
		if err := webUpgradeHostError(h.sys, false); !errors.Is(err, errNotInstalledResident) {
			t.Fatalf("没装服务时应是 errNotInstalledResident: %v", err)
		}
		if len(seam.readyCalls) != 0 {
			t.Fatal("没装服务就没有看护可问")
		}
	})
}

func TestUserlandWebUpgradeSwitchIsOnlyWrittenWhenTheSupervisorIsReady(t *testing.T) {
	r := newUlRig(t, false)
	r.seam.readyErr = supervise.ErrNoUpdaterCap
	if _, err := doWebUpgrade(r.h.sys, "on", r.cfg.dataDir, false); !errors.Is(err, errUserlandSupOld) {
		t.Fatalf("旧看护时 web-upgrade on 应失败: %v", err)
	}
	if agent.WebUpgradeAllowed(r.cfg.dataDir) {
		t.Fatal("没能确认看护可用时不能写开关文件：不能让所有者以为开了")
	}
	r.seam.readyErr = nil
	res, err := doWebUpgrade(r.h.sys, "on", r.cfg.dataDir, false)
	if err != nil || !res.Allowed || !agent.WebUpgradeAllowed(r.cfg.dataDir) {
		t.Fatalf("看护就绪时应写下开关: %+v %v", res, err)
	}
}

func TestUserlandGateOnAllowsOnlyTheWebOneClickUpgrade(t *testing.T) {
	r := newUlRig(t, false)
	if err := (userlandMgr{}).selfUpgradeBlocker(); err != nil {
		t.Fatalf("闸门打开时 Web 一键升级不该被平台限制拦住: %v", err)
	}
	// Q295 批准的只是「Web 一键升级」：静默 / 只提示的自动升级仍不支持，并且说明里不能让人以为是暂时的开关问题。
	err := autoUpgradePlatformError(r.h.sys, "")
	if !errors.Is(err, errUserlandNoAuto) || !isPlatformNoSelf(err) {
		t.Fatalf("自动升级应给「暂不支持自动升级」的说明: %v", err)
	}
	for _, want := range []string{"web-upgrade on", "Web 一键升级", "relaymesh-agent upgrade"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("说明里应指给所有者可行的办法 %q: %v", want, err)
		}
	}
}

// ---------- updater run 选哪个驱动 ----------

func TestUpdaterDriverForFollowsTheServiceManagerAndTheGate(t *testing.T) {
	env := testEnv(t)
	t.Run("用户态看护 + 闸门打开：带补跑的驱动", func(t *testing.T) {
		setUserlandGate(t, posixSelfUpgradeStageOn)
		h, _ := newUserlandHost(t, 0)
		drv, err := updaterDriverFor(env, h.sys)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := drv.(userlandUpdaterDriver); !ok {
			t.Fatalf("应是 userlandUpdaterDriver，得到 %T", drv)
		}
		if _, ok := drv.(updaterRerunner); !ok {
			t.Fatal("用户态看护的驱动必须有补跑能力（升级器被杀、看护启动时事务没收尾）")
		}
	})
	t.Run("用户态看护 + 闸门关着：没有升级器", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		if _, err := updaterDriverFor(env, h.sys); err == nil {
			t.Fatal("闸门关着时不该选出驱动")
		}
	})
	t.Run("systemd：靠 systemd-run，没有专用升级器", func(t *testing.T) {
		setUserlandGate(t, posixSelfUpgradeStageOn)
		h := newFakeHost(t, "linux", 0)
		if _, err := updaterDriverFor(env, h.sys); err == nil {
			t.Fatal("systemd 主机没有专用升级器")
		}
	})
	t.Run("macOS（launchd）：不带补跑的 posix 驱动，与以前一样", func(t *testing.T) {
		h := newFakeHost(t, "darwin", 0)
		drv, err := updaterDriverFor(env, h.sys)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := drv.(posixUpdaterDriver); !ok {
			t.Fatalf("应是 posixUpdaterDriver，得到 %T", drv)
		}
		if _, ok := drv.(updaterRerunner); ok {
			t.Fatal("launchd 的驱动不该有补跑")
		}
	})
}

// ---------- 作业单与升级器的核对 ----------

func TestPosixUpdaterDriverChecksTheUserlandJobAgainstThisHost(t *testing.T) {
	r := newUlRig(t, false)
	r.seam.onRequest = func(supervise.Ref, string) { r.claim() }
	if err := r.handoff(); err != nil {
		t.Fatal(err)
	}
	job, ok := agent.ReadUpgradeJob(r.stage, r.now)
	if !ok {
		t.Fatal("前提：作业单应已补写")
	}
	d := posixUpdaterDriver{env: r.env, s: r.h.sys}
	if _, p, err := d.posixSpecOf(job); err != nil || p.Manager != agent.PosixManagerUserland {
		t.Fatalf("用户态看护的作业单应被接受: %v", err)
	}

	t.Run("单元名不是约定的", func(t *testing.T) {
		bad := job
		sp := *job.Updater
		pp := *sp.Posix
		pp.Job = "other"
		sp.Posix = &pp
		bad.Updater = &sp
		if _, _, err := d.posixSpecOf(bad); err == nil {
			t.Fatal("单元名不对的作业单不能信")
		}
	})
	t.Run("作业单是为别的服务管理器准备的", func(t *testing.T) {
		bad := job
		sp := *job.Updater
		pp := *sp.Posix
		pp.Manager = agent.PosixManagerProcd
		sp.Posix = &pp
		bad.Updater = &sp
		if _, _, err := d.posixSpecOf(bad); err == nil {
			t.Fatal("服务管理器对不上的作业单不能信")
		}
	})
	t.Run("Finish 不删请求文件（下一次交接可能刚把新请求写在同一个路径）", func(t *testing.T) {
		r.writeRequestFile()
		d.Finish(job)
		if !fileExists(r.ref.RequestPath()) {
			t.Fatal("用户态看护没有单元文件，Finish 不该删任何东西")
		}
	})
}

// ---------- 升级器真的执行一次升级（驱动 → 事务） ----------

func TestUserlandUpdaterRunsTheTransactionAndRestartsOnlyTheAgent(t *testing.T) {
	r := newUlRig(t, false)
	r.seam.onRequest = func(supervise.Ref, string) { r.claim() }
	if err := r.handoff(); err != nil {
		t.Fatal(err)
	}
	job, ok := agent.ReadUpgradeJob(r.stage, r.now)
	if !ok {
		t.Fatal("前提：作业单应已补写")
	}
	spawnsBefore := map[string]int{"agent": r.sim.spawns["agent"], "holder": r.sim.spawns["holder"]}
	// 新版本被看护拉起之后连上了 Hub：重启命令一执行就写下上线标记。
	r.h.hook = func(line string) {
		if strings.Contains(line, " supervise up ") {
			if err := agent.WriteOnlineMarker(r.cfg.dataDir, "1.8.0", time.Now()); err != nil {
				r.t.Error(err)
			}
		}
	}
	d := userlandUpdaterDriver{posixUpdaterDriver: posixUpdaterDriver{env: r.env, s: r.h.sys}, clock: func() time.Time { return r.now }}
	rep := agent.NewUpgradeReporter(r.stage, agent.ReporterOptions{})
	if err := d.Run(context.Background(), job, rep); err != nil {
		t.Fatalf("升级失败: %v\n输出:\n%s\n%s", err, out(r.env), errOut(r.env))
	}
	rep.Close(time.Second)

	if got := r.h.read(t, r.bin); got != newAgentBody {
		t.Fatalf("已安装的程序应换成新版本: %q", got)
	}
	// 只重启 Agent：会话守护进程里有正在运行的会话，绝不能动。
	if r.sim.spawns["agent"] != spawnsBefore["agent"]+1 {
		t.Fatalf("Agent 应被重新拉起一次: 之前 %d 现在 %d", spawnsBefore["agent"], r.sim.spawns["agent"])
	}
	if r.sim.spawns["holder"] != spawnsBefore["holder"] || slices.Contains(r.sim.stopped, "holder") {
		t.Fatalf("会话守护进程不该被碰: spawns %d→%d stopped=%v", spawnsBefore["holder"], r.sim.spawns["holder"], r.sim.stopped)
	}
	for _, c := range r.h.cmds {
		if strings.Contains(c, ulSystemHolder) || strings.Contains(c, "holder") {
			t.Fatalf("升级不该对会话守护进程执行命令: %s", c)
		}
	}
	if txn, ok, _ := agent.ReadUpgradeTxn(r.cfg.dataDir); !ok || (txn.State != agent.TxnRestarted && txn.State != agent.TxnConfirmed) {
		t.Fatalf("成功的升级事务应停在 restarted / confirmed: %+v %v", txn, ok)
	}
}

// ---------- 安装结尾的说明、supervise status ----------

func TestUserlandInstallFooterFollowsTheGate(t *testing.T) {
	h, _ := newUserlandHost(t, 0)
	res := installResult{BinPath: ulSystemBin, DataDir: "/data/agent"}
	footer := func(shown bool) string {
		env := testEnv(t)
		r := res
		r.UpgradeUnsupportedShown = shown
		(userlandMgr{}).installFooter(env, r, h.sys.userlandSystemScope())
		return out(env)
	}
	const stillNo = "暂不支持自动升级和 Web 一键升级"

	t.Run("闸门关着：与以前一样", func(t *testing.T) {
		if text := footer(false); !strings.Contains(text, stillNo) || strings.Contains(text, "web-upgrade on") {
			t.Fatalf("闸门关着时应是原来的说明:\n%s", text)
		}
	})
	t.Run("闸门打开：说明 Web 一键升级怎么用，自动升级仍不支持，并提醒旧看护要换", func(t *testing.T) {
		setUserlandGate(t, posixSelfUpgradeStageOn)
		text := footer(false)
		for _, want := range []string{"支持 Web 一键升级", ulSystemBin + " web-upgrade on", "暂不支持自动升级", "supervise status", "会话守护"} {
			if !strings.Contains(text, want) {
				t.Errorf("说明里应有 %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, stillNo) {
			t.Fatalf("闸门打开后不该再说不支持 Web 一键升级:\n%s", text)
		}
	})
	t.Run("闸门打开且这次安装已经说过暂不支持自动升级：不重复", func(t *testing.T) {
		setUserlandGate(t, posixSelfUpgradeStageOn)
		text := footer(true)
		if !strings.Contains(text, "支持 Web 一键升级") || strings.Contains(text, "暂不支持自动升级") {
			t.Fatalf("说过一次就不再重复:\n%s", text)
		}
	})
}

func TestSuperviseStatusDescribesTheUpdaterChannelOnlyWhenTheGateIsOpen(t *testing.T) {
	target := superviseTarget{ref: supervise.Ref{Name: supervise.NameAgent, StateDir: "/state"}}
	holder := superviseTarget{ref: supervise.Ref{Name: supervise.NameHolder, StateDir: "/state"}}
	running := func(state supervise.State) supervise.Status {
		return supervise.Status{Running: true, ChildAlive: true, State: state}
	}
	describe := func(tg superviseTarget, st supervise.Status) string {
		env := testEnv(t)
		reportSuperviseUpdater(env, tg, st)
		return out(env)
	}

	if text := describe(target, running(supervise.State{})); text != "" {
		t.Fatalf("闸门关着时 status 不提升级器通道（与以前一致）: %q", text)
	}
	setUserlandGate(t, posixSelfUpgradeStageOn)
	if text := describe(holder, running(supervise.State{Caps: []string{supervise.CapUpdater}})); text != "" {
		t.Fatalf("会话守护进程的看护不接受升级请求，不该提: %q", text)
	}
	if text := describe(target, running(supervise.State{Caps: []string{supervise.CapUpdater}})); !strings.Contains(text, "可用") {
		t.Fatalf("亮了能力：应说通道可用: %q", text)
	}
	if text := describe(target, running(supervise.State{Caps: []string{supervise.CapUpdater}, UpdaterLastExit: "失败了"})); !strings.Contains(text, "失败了") {
		t.Fatalf("应带上最近一次升级器的结局: %q", text)
	}
	text := describe(target, running(supervise.State{}))
	for _, want := range []string{"旧版本", "supervise stop", "supervise up"} {
		if !strings.Contains(text, want) {
			t.Errorf("没亮能力的旧看护：说明里应有 %q: %q", want, text)
		}
	}
	if text := describe(target, running(supervise.State{UpdaterPID: 777, Caps: []string{supervise.CapUpdater}})); !strings.Contains(text, "777") {
		t.Fatalf("升级器正在运行时应给出它的进程号: %q", text)
	}
}
