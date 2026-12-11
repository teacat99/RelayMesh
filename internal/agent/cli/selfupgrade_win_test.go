//go:build !windows

package cli

// Windows 一键升级的交接（#338 / M5 切片 B）。要钉住的几件事：
//   - 交接 = 复制升级器映像 → 补写作业单 → 现建一次性任务（没有触发器、身份与 Agent 任务一致）→ 运行 → 等认领；
//   - 触发成功不等于升级器真的起来了：等不到认领就撤销（删任务、删映像），已安装的程序一个字节没动；
//   - 交接的每一步失败都要把前面留下的东西撤干净；
//   - 能力闸门默认关；只有已安装的无窗口版 Agent 才有能力；升级器被打断时 Agent 接手恢复，用「改名挪开」的还原。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// launchRig 是一台假的 Windows 主机，只关心交接：假的 schtasks 记录命令、读出任务定义，
// 并按需模拟「升级器被任务计划程序启动后认领作业」。
type launchRig struct {
	t *testing.T

	binDir, dataDir, stage string
	agentImg, consoleImg   string
	task                   string
	prog                   string // 已安装程序的名字（不含 w 与 .exe）
	scope                  winScope

	env  Env
	w    winOps
	now  time.Time // 假时钟：sleep 推进它，等 30 秒不会真的等
	cmds []string
	xml  string // 最近一次 /Create 的任务定义

	createFails bool
	runFails    bool
	claimOnRun  bool // /Run 升级器任务时模拟升级器认领作业
	lateClaim   bool // 认领发生在超时之后的最后一次确认里
	highest     bool // /Query /XML 返回「最高权限」的任务定义
	jobID       string
}

func newLaunchRig(t *testing.T, user bool) *launchRig { return newLaunchRigFor(t, user, nil) }

// newLaunchRigFor 的 serviceArgs 非空表示 Agent 内嵌在别的程序里（已安装的程序叫 relaymesh，而不是 relaymesh-agent）。
func newLaunchRigFor(t *testing.T, user bool, serviceArgs []string) *launchRig {
	t.Helper()
	root := t.TempDir()
	prog := "relaymesh-agent"
	if len(serviceArgs) > 0 {
		prog = "relaymesh"
	}
	r := &launchRig{t: t, now: time.Unix(1_800_000_000, 0), claimOnRun: true, jobID: reportTestID}
	r.dataDir = filepath.Join(root, "data")
	r.stage = agent.UpgradeDir(r.dataDir)
	r.binDir = filepath.Join(root, "bin")
	r.task = "RelayMeshAgent"
	if user {
		r.task = "RelayMeshAgent-DESK_alice"
	}
	r.scope = winScope{user: user, taskName: r.task, binDir: r.binDir, dataDir: r.dataDir}
	r.prog = prog
	r.agentImg = filepath.Join(r.binDir, prog+"w.exe")
	r.consoleImg = filepath.Join(r.binDir, prog+".exe")
	for path, data := range map[string][]byte{
		r.agentImg:                          winImage(peSubsystemGUI, winOldTag),
		r.consoleImg:                        winImage(peSubsystemCUI, winOldTag),
		filepath.Join(r.stage, prog+".new"): winImage(peSubsystemCUI, winNewTag),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.env = testEnv(t)
	r.env.ServiceArgs = serviceArgs
	r.w = winOps{
		exe: r.agentImg, username: `DESK\alice`, tempDir: filepath.Join(root, "tmp"),
		sleep: func(d time.Duration) { r.now = r.now.Add(d) },
		now:   func() time.Time { return r.now },
		run:   r.run,
	}
	j := agent.NewUpgradeJob(r.jobID, reportTestTicket, "https://hub.example.com", agent.TrustOptions{Insecure: true}, winOldVersion, winNewVersion, r.now)
	if err := agent.WriteUpgradeJob(r.stage, j); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *launchRig) staged() string { return filepath.Join(r.stage, r.prog+".new") }

func (r *launchRig) updTask() string { return r.task + "-Updater" }

func (r *launchRig) updImg() string { return filepath.Join(r.binDir, r.prog+"-updaterw.exe") }

func (r *launchRig) run(name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	r.cmds = append(r.cmds, line)
	if name != "schtasks" || len(args) < 1 {
		return "", errors.New("假系统不认识的命令: " + line)
	}
	switch args[0] {
	case "/Query":
		if r.highest {
			return "<RunLevel>HighestAvailable</RunLevel>", nil
		}
		return "<RunLevel>LeastPrivilege</RunLevel>", nil
	case "/Create":
		data, err := os.ReadFile(args[4]) // schtasks /Create /TN <t> /XML <file> /F
		if err != nil {
			r.t.Fatalf("创建任务时应有任务定义文件: %v", err)
		}
		r.xml = decodeUTF16LE(data)
		if r.createFails {
			return "ERROR: 拒绝访问", errors.New("exit status 1")
		}
	case "/Run":
		if r.runFails {
			return "ERROR: 系统找不到指定的文件", errors.New("exit status 1")
		}
		if args[2] == r.updTask() && r.claimOnRun {
			if _, err := agent.ClaimUpgradeJob(r.stage, r.jobID, agent.TxnEnv{BootID: func() string { return "b" }}); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	return "", nil
}

func (r *launchRig) start() error {
	return r.w.startWinUpdater(r.env, r.scope, r.dataDir, r.staged(), winNewVersion)
}

func (r *launchRig) wantAgentUntouched() {
	r.t.Helper()
	for _, p := range []string{r.agentImg, r.consoleImg} {
		if got := tagOf(mustRead(r.t, p)); got != winOldTag {
			r.t.Fatalf("%s 应原封不动，实际 %q", p, got)
		}
	}
	if !fileExists(r.staged()) {
		r.t.Fatal("交接失败时暂存的新程序要留着（Agent 会按自己的流程清理）")
	}
}

func (r *launchRig) count(prefix string) int {
	n := 0
	for _, c := range r.cmds {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func TestStartWinUpdaterHandsTheJobOverAndWaitsForTheClaim(t *testing.T) {
	r := newLaunchRig(t, false)
	if err := r.start(); err != nil {
		t.Fatalf("升级器认领后交接应成功: %v", err)
	}
	// 升级器映像是已安装的无窗口版（旧程序）的原样副本。
	if r.sha(t, r.updImg()) != r.sha(t, r.agentImg) {
		t.Fatal("升级器映像应是已安装的旧程序的原样副本")
	}
	// 作业单里补写了执行参数。
	job, ok := agent.ReadUpgradeJob(r.stage, r.now)
	if !ok || job.Updater == nil || job.Updater.Win == nil {
		t.Fatal("作业单应带上升级器的执行参数")
	}
	u, ws := job.Updater, job.Updater.Win
	if u.Staged != r.staged() || u.DataDir != r.dataDir || !u.RemoveSource || u.User {
		t.Fatalf("执行参数不对: %+v", u)
	}
	if ws.AgentImage != r.agentImg || ws.ConsoleImage != r.consoleImg || ws.AgentTask != r.task ||
		ws.UpdaterTask != r.updTask() || ws.UpdaterImage != r.updImg() {
		t.Fatalf("Windows 参数不对: %+v", ws)
	}
	// 命令：先建任务再运行，只动升级器自己的任务；没有 /End（那是升级器的事）。
	if len(r.cmds) != 2 || !strings.HasPrefix(r.cmds[0], "schtasks /Create /TN "+r.updTask()+" /XML ") ||
		r.cmds[1] != "schtasks /Run /TN "+r.updTask() {
		t.Fatalf("应是 建任务 → 运行: %v", r.cmds)
	}
	if r.count("schtasks /End") != 0 || r.count("schtasks /Delete") != 0 {
		t.Fatalf("成功的交接不该停或删任务: %v", r.cmds)
	}
	r.wantAgentUntouched()
}

// 升级器任务只带「开机（用户级为登录）触发器」，没有看门狗的定时触发（#343 F4）：升级途中升级器被杀、主机又重启时，
// 靠它在开机后把升级器再拉起来跑恢复；平时升级器走完就把任务删了，触发器没有机会起作用。
func TestStartWinUpdaterCreatesAStartOnlyTaskWithTheAgentsIdentity(t *testing.T) {
	t.Run("系统级：SYSTEM，只有开机触发器", func(t *testing.T) {
		r := newLaunchRig(t, false)
		if err := r.start(); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"<UserId>S-1-5-18</UserId>", "<Command>" + r.updImg() + "</Command>", "updater run --data-dir " + r.dataDir, "--log-file " + filepath.Join(r.dataDir, "updater.log"), "<BootTrigger>"} {
			if !strings.Contains(r.xml, want) {
				t.Errorf("任务定义里应有 %q:\n%s", want, r.xml)
			}
		}
		for _, bad := range []string{"TimeTrigger", "LogonTrigger", "Repetition"} {
			if strings.Contains(r.xml, bad) {
				t.Errorf("升级器任务只该有开机触发器，不该有看门狗的定时触发等（%s）:\n%s", bad, r.xml)
			}
		}
	})
	t.Run("用户级：该用户 + 最低权限，只有登录触发器", func(t *testing.T) {
		r := newLaunchRig(t, true)
		if err := r.start(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(r.xml, `<UserId>DESK\alice</UserId>`) || !strings.Contains(r.xml, "<RunLevel>LeastPrivilege</RunLevel>") {
			t.Fatalf("用户级任务应以该用户的最低权限运行:\n%s", r.xml)
		}
		if !strings.Contains(r.xml, "<LogonTrigger>") {
			t.Fatalf("用户级升级器任务应带登录触发器:\n%s", r.xml)
		}
		for _, bad := range []string{"BootTrigger", "TimeTrigger", "Repetition"} {
			if strings.Contains(r.xml, bad) {
				t.Errorf("用户级升级器任务只该有登录触发器（%s）:\n%s", bad, r.xml)
			}
		}
		job, _ := agent.ReadUpgradeJob(r.stage, r.now)
		if !job.Updater.User {
			t.Fatal("用户级安装应记在参数里")
		}
	})
	t.Run("用户级最高权限：升级器同样以最高权限", func(t *testing.T) {
		r := newLaunchRig(t, true)
		r.highest = true
		if err := r.start(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(r.xml, "<RunLevel>HighestAvailable</RunLevel>") {
			t.Fatalf("最高权限的 Agent 任务对应的升级器也要最高权限（否则它停不掉、删不了 Agent 的任务）:\n%s", r.xml)
		}
	})
}

func TestStartWinUpdaterWithAServiceArgsPrefix(t *testing.T) {
	r := newLaunchRigFor(t, false, []string{"agent"}) // Agent 内嵌在别的程序里时，所有子命令都要带这个前缀
	if err := r.start(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.xml, "agent updater run --data-dir") {
		t.Fatalf("命令行应带前缀参数:\n%s", r.xml)
	}
	if !strings.Contains(r.xml, filepath.Join(r.binDir, "relaymesh-updaterw.exe")) {
		t.Fatalf("内嵌形态的升级器映像应是 relaymesh-updaterw.exe:\n%s", r.xml)
	}
}

func TestStartWinUpdaterUndoesEverythingWhenTheUpdaterNeverClaims(t *testing.T) {
	r := newLaunchRig(t, false)
	r.claimOnRun = false
	start := r.now
	err := r.start()
	if err == nil || !strings.Contains(err.Error(), "升级器没有在 30 秒内接手作业") || !strings.Contains(err.Error(), "没有被改动") {
		t.Fatalf("应报告升级器没起来: %v", err)
	}
	if waited := r.now.Sub(start); waited < 30*time.Second || waited > 31*time.Second {
		t.Fatalf("应等满 30 秒（假时钟）再放弃: %v", waited)
	}
	if fileExists(r.updImg()) {
		t.Fatal("撤销时要删掉升级器映像")
	}
	if r.count("schtasks /End /TN "+r.updTask()) != 1 || r.count("schtasks /Delete /TN "+r.updTask()+" /F") != 1 {
		t.Fatalf("撤销时要停掉并删掉升级器的任务: %v", r.cmds)
	}
	for _, c := range r.cmds {
		if strings.Contains(c, "/TN "+r.task+" ") || strings.HasSuffix(c, "/TN "+r.task) {
			t.Fatalf("交接失败时绝不能动 Agent 自己的任务: %s", c)
		}
	}
	r.wantAgentUntouched()
}

func TestStartWinUpdaterDoesNotKillAnUpdaterThatClaimedAtTheLastMoment(t *testing.T) {
	r := newLaunchRig(t, false)
	r.claimOnRun = false
	// 等待循环最后一次读认领之后、放弃之前，升级器认领了：不能把一个已经在干活的升级器掐掉。
	deadline := r.now.Add(winUpdaterClaimWait)
	claimed := false
	r.w.now = func() time.Time {
		if !claimed && !r.now.Before(deadline) {
			claimed = true
			if _, err := agent.ClaimUpgradeJob(r.stage, r.jobID, agent.TxnEnv{BootID: func() string { return "b" }}); err != nil {
				t.Fatal(err)
			}
		}
		return r.now
	}
	if err := r.start(); err != nil {
		t.Fatalf("临近超时才认领也应算成功: %v", err)
	}
	if !claimed {
		t.Fatal("测试前提：认领应发生在最后一次读取之后")
	}
	if r.count("schtasks /End") != 0 || r.count("schtasks /Delete") != 0 || !fileExists(r.updImg()) {
		t.Fatalf("不能撤销一个已经认领的升级器: %v", r.cmds)
	}
}

func TestStartWinUpdaterCleansUpWhenTheTaskCannotBeCreatedOrStarted(t *testing.T) {
	t.Run("建任务失败", func(t *testing.T) {
		r := newLaunchRig(t, false)
		r.createFails = true
		err := r.start()
		if err == nil || !strings.Contains(err.Error(), "创建计划任务失败") {
			t.Fatalf("应报错: %v", err)
		}
		if fileExists(r.updImg()) {
			t.Fatal("要删掉已经复制好的升级器映像")
		}
		if r.count("schtasks /Run") != 0 {
			t.Fatal("没建成就不该运行")
		}
		r.wantAgentUntouched()
	})
	t.Run("运行失败", func(t *testing.T) {
		r := newLaunchRig(t, false)
		r.runFails = true
		err := r.start()
		if err == nil || !strings.Contains(err.Error(), "启动升级器任务失败") {
			t.Fatalf("应报错: %v", err)
		}
		if fileExists(r.updImg()) {
			t.Fatal("要删掉升级器映像")
		}
		if r.count("schtasks /Delete /TN "+r.updTask()+" /F") != 1 {
			t.Fatalf("要删掉刚建的任务（别留一个永远不会被运行的任务）: %v", r.cmds)
		}
		r.wantAgentUntouched()
	})
}

func TestStartWinUpdaterRefusesWithoutTouchingAnythingWhenThereIsNoJobOrItIsForAnotherVersion(t *testing.T) {
	t.Run("没有作业单", func(t *testing.T) {
		r := newLaunchRig(t, false)
		agent.RemoveUpgradeJob(r.stage)
		if err := r.start(); err == nil || !strings.Contains(err.Error(), "没有有效的升级作业单") {
			t.Fatalf("应拒绝: %v", err)
		}
		if fileExists(r.updImg()) || len(r.cmds) != 0 {
			t.Fatalf("拒绝时什么都不该做: %v", r.cmds)
		}
	})
	t.Run("作业单是别的版本的", func(t *testing.T) {
		r := newLaunchRig(t, false)
		if err := r.w.startWinUpdater(r.env, r.scope, r.dataDir, r.staged(), "9.9.9"); err == nil || !strings.Contains(err.Error(), "不一致") {
			t.Fatalf("应拒绝: %v", err)
		}
		if fileExists(r.updImg()) || len(r.cmds) != 0 {
			t.Fatalf("拒绝时什么都不该做: %v", r.cmds)
		}
	})
}

func TestStartWinUpdaterFailsCleanlyWhenThePreviousUpdaterStillHoldsItsImage(t *testing.T) {
	r := newLaunchRig(t, false)
	// 上一次的升级器还在运行：它的映像换不掉（这里用非空目录占住目标来模拟）。
	blockWithDir(t, r.updImg())
	err := r.start()
	if err == nil || !strings.Contains(err.Error(), "无法准备升级器的映像") {
		t.Fatalf("应拒绝: %v", err)
	}
	if len(r.cmds) != 0 {
		t.Fatalf("没准备好映像就不该碰任务: %v", r.cmds)
	}
	job, _ := agent.ReadUpgradeJob(r.stage, r.now)
	if job.Updater != nil {
		t.Fatal("没交接成功就不该往作业单里补写参数")
	}
}

func TestStartWinUpdaterRefusesAnInvalidStagedPath(t *testing.T) {
	r := newLaunchRig(t, false)
	elsewhere := filepath.Join(t.TempDir(), "x.exe")
	if err := os.WriteFile(elsewhere, winImage(peSubsystemCUI, winNewTag), 0o755); err != nil {
		t.Fatal(err)
	}
	err := r.w.startWinUpdater(r.env, r.scope, r.dataDir, elsewhere, winNewVersion)
	if err == nil || !strings.Contains(err.Error(), "无法把升级器的执行参数写进作业单") {
		t.Fatalf("暂存文件不在升级目录里应拒绝: %v", err)
	}
	if fileExists(r.updImg()) || len(r.cmds) != 0 {
		t.Fatalf("拒绝时要撤掉已复制的映像、不碰任务: %v", r.cmds)
	}
}

// ---------- 能力闸门与 Agent 侧恢复 ----------

func (r *launchRig) cfg() resolved { return resolved{dataDir: r.dataDir} }

// installedSystemScope 把假主机布置成「Agent 已按系统级安装、当前进程就是已安装的无窗口版」：
// ProgramFiles / ProgramData 指向测试目录，已安装的映像放在 scopeOf(false) 推导出的位置。返回它的路径。
func (r *launchRig) installedSystemScope(t *testing.T) string {
	t.Helper()
	root := filepath.Dir(r.binDir)
	sysBin := filepath.Join(root, "pf", "RelayMesh Agent")
	if err := os.MkdirAll(sysBin, 0o755); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(sysBin, "relaymesh-agentw.exe")
	if err := os.WriteFile(installed, winImage(peSubsystemGUI, winOldTag), 0o755); err != nil {
		t.Fatal(err)
	}
	r.w.progFiles, r.w.programData = filepath.Join(root, "pf"), filepath.Join(root, "pd")
	r.w.exe = installed
	return installed
}

func TestWindowsSelfUpgraderIsOnByDefaultAndTheGateStillCloses(t *testing.T) {
	// 真机验证之后经所有者批准默认打开（#343 / Q277 a）；构建时用 -ldflags -X 改成 off 就能把能力收回来。
	if windowsSelfUpgradeStage != winSelfUpgradeStageOn {
		t.Fatalf("默认构建应声明 Windows 的一键升级能力，闸门应是 on，实际 %q", windowsSelfUpgradeStage)
	}
	r := newLaunchRig(t, false)
	r.installedSystemScope(t) // 其余条件都满足：能不能声明能力只取决于闸门
	probe := agent.DefaultHostProbe()
	if su := windowsSelfUpgrader(r.w, r.env, r.cfg(), windowsSelfUpgradeStage, nil, probe); su == nil {
		t.Fatal("默认闸门下，已安装的无窗口版应声明能力")
	}
	for _, closed := range []string{"off", "", "ON", "yes", "true"} {
		if su := windowsSelfUpgrader(r.w, r.env, r.cfg(), closed, nil, probe); su != nil {
			t.Errorf("闸门是 %q 时不能声明能力（只有恰好是 on 才算打开）", closed)
		}
	}
}

func TestWindowsSelfUpgraderOnlyForTheInstalledGUIAgent(t *testing.T) {
	r := newLaunchRig(t, false)
	installed := r.installedSystemScope(t)
	probe := agent.DefaultHostProbe()

	r.w.exe = filepath.Join(t.TempDir(), "relaymesh-agent.exe") // 从下载目录直接运行
	if su := windowsSelfUpgrader(r.w, r.env, r.cfg(), "on", nil, probe); su != nil {
		t.Fatal("不是已安装的无窗口版 Agent 时不该声明能力")
	}
	r.w.exe = filepath.Join(filepath.Dir(installed), "relaymesh-agent.exe") // 已安装的控制台版（手动运行）
	if su := windowsSelfUpgrader(r.w, r.env, r.cfg(), "on", nil, probe); su != nil {
		t.Fatal("计划任务运行的是无窗口版；手动运行的控制台版不该声明能力")
	}

	r.w.exe = installed
	su := windowsSelfUpgrader(r.w, r.env, r.cfg(), "on", nil, probe)
	if su == nil {
		t.Fatal("已安装的无窗口版 Agent 且闸门打开时应声明能力")
	}
	if su.Handoff == nil || su.Rehearse == nil || su.Recover == nil || su.Allowed == nil || su.HostImminent == nil || su.Connected == nil {
		t.Fatalf("能力的各个部件应齐全: %+v", su)
	}
	if su.StageDir != agent.UpgradeDir(r.dataDir) {
		t.Fatalf("下载目录应是数据目录的升级目录: %q", su.StageDir)
	}
	if su.Recover.Restore == nil {
		t.Fatal("Windows 上运行中的映像不能被覆盖，恢复必须用「改名挪开」的还原")
	}
	if su.Allowed() {
		t.Fatal("所有者没同意前，Web 升级应是关闭的（默认关闭）")
	}
}

func TestWindowsSelfUpgraderUserScopeAndHandoff(t *testing.T) {
	r := newLaunchRig(t, true)
	root := filepath.Dir(r.binDir)
	userBin := filepath.Join(root, "la", "Programs", "RelayMesh Agent")
	if err := os.MkdirAll(userBin, 0o755); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(userBin, "relaymesh-agentw.exe")
	if err := os.WriteFile(installed, winImage(peSubsystemGUI, winOldTag), 0o755); err != nil {
		t.Fatal(err)
	}
	r.w.localApp, r.w.exe = filepath.Join(root, "la"), installed
	su := windowsSelfUpgrader(r.w, r.env, r.cfg(), "on", nil, agent.DefaultHostProbe())
	if su == nil {
		t.Fatal("用户级安装的无窗口版 Agent 也应声明能力")
	}
	// 经由能力里的 Handoff 走一遍：升级器映像落在用户级安装目录里，任务名带用户后缀，身份是该用户。
	if err := su.Handoff(context.Background(), r.staged(), winNewVersion); err != nil {
		t.Fatalf("Handoff 应成功: %v", err)
	}
	if !fileExists(filepath.Join(userBin, "relaymesh-agent-updaterw.exe")) {
		t.Fatal("升级器映像应落在用户级安装目录里")
	}
	if r.count("schtasks /Run /TN RelayMeshAgent-DESK_alice-Updater") != 1 {
		t.Fatalf("应运行带用户后缀的升级器任务: %v", r.cmds)
	}
	if !strings.Contains(r.xml, `<UserId>DESK\alice</UserId>`) {
		t.Fatalf("用户级升级器任务应以该用户运行:\n%s", r.xml)
	}
	job, _ := agent.ReadUpgradeJob(r.stage, r.now)
	if job.Updater == nil || job.Updater.Win == nil || job.Updater.Win.AgentImage != installed || !job.Updater.User {
		t.Fatalf("作业单里的参数应指向用户级安装: %+v", job.Updater)
	}
}

func TestStartWinUpdaterIgnoresAStaleClaimFromAnEarlierJob(t *testing.T) {
	// 认领文件是 Agent 交接前就可能存在的陈旧文件时，不能当成这次交接成功（WriteUpgradeJob 在新作业时清掉旧认领）。
	r := newLaunchRig(t, false)
	if err := os.WriteFile(agent.UpgradeClaimPath(r.stage), []byte(`{"id":"`+r.jobID+`","pid":7,"at":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	j := agent.NewUpgradeJob(r.jobID, reportTestTicket, "https://hub.example.com", agent.TrustOptions{Insecure: true}, winOldVersion, winNewVersion, r.now)
	if err := agent.WriteUpgradeJob(r.stage, j); err != nil {
		t.Fatal(err)
	}
	r.claimOnRun = false
	if err := r.start(); err == nil {
		t.Fatal("陈旧的认领不能让交接成功")
	}
}

func (r *launchRig) sha(t *testing.T, path string) string {
	t.Helper()
	s, err := agent.FileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStartWinUpdaterClearsStaleOldFilesBeforeCopyingTheImage(t *testing.T) {
	r := newLaunchRig(t, false)
	// 上一次升级器（或卸载）因文件被占用而改名留下的 .old：复制新映像之前先清掉。
	stale := []string{r.updImg() + ".old", r.agentImg + ".old"}
	for _, p := range stale {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.start(); err != nil {
		t.Fatal(err)
	}
	for _, p := range stale {
		if fileExists(p) {
			t.Errorf("应清掉遗留的 %s", p)
		}
	}
}
