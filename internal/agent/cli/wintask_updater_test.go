//go:build !windows

package cli

// Windows 事务式升级引擎（#338 / M5 切片 B）。用假的 winOps（schtasks / 进程表）加真实的文件与真实的 SHA-256，
// 在任何平台上把整条流程跑一遍。要钉住的几件事：
//   - 顺序：能失败的事（备份、生成新程序的无窗口版本、写事务日志）都排在停 Agent 之前；停了 Agent 之后任何失败都要把
//     Agent 重新起来；只有两种终局——新版本确认上线，或旧版本还原并确认重新上线（还原失败 / 旧版本也起不来是 failed）；
//   - 换上去的是新程序的「无窗口版本」，事务日志里的 NewSHA 就是它的 SHA-256，控制台版跟着换，会话守护进程的映像不碰；
//   - 成败都不留垃圾：.new 临时文件、暂存的新程序；.prev 备份留下（手动换回用）；
//   - 进度：事务每前进一步汇报一次，成功本身不汇报。

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

const (
	winOldTag = "OLD-AGENT-BUILD"
	winNewTag = "NEW-AGENT-BUILD"

	winOldVersion = "1.7.0-test"
	winNewVersion = "1.8.0"
)

// winImage 造一个最小的 PE 映像（子系统 sub），尾部带版本标签：假系统「运行」它时靠标签认出是哪个版本。
func winImage(sub uint16, tag string) []byte {
	return append(makePE(0x20b, sub), []byte("\x00"+tag)...)
}

func tagOf(data []byte) string {
	switch {
	case bytes.Contains(data, []byte(winOldTag)):
		return winOldTag
	case bytes.Contains(data, []byte(winNewTag)):
		return winNewTag
	}
	return ""
}

func versionOfTag(tag string) string {
	switch tag {
	case winOldTag:
		return winOldVersion
	case winNewTag:
		return winNewVersion
	}
	return ""
}

func subsystemOf(t *testing.T, data []byte) uint16 {
	t.Helper()
	cp := append([]byte(nil), data...)
	sub, err := patchPESubsystem(cp, peSubsystemGUI)
	if err != nil {
		t.Fatalf("不是合法的 PE 映像: %v", err)
	}
	return sub
}

// winRig 是一台假的 Windows 主机：Agent 的计划任务、进程表、已安装的映像、数据目录。
type winRig struct {
	t *testing.T

	binDir, dataDir, stage                  string
	agentImg, consoleImg, holderImg, updImg string
	staged                                  string
	task, updTask                           string

	env    Env
	w      winOps
	host   *agent.HostProbe
	txnEnv agent.TxnEnv
	job    agent.UpgradeJob
	rep    *agent.UpgradeReporter
	// timeout 是等上线的上限（假时钟下是轮询次数，不会真的等）。
	timeout time.Duration

	// 假系统的状态与行为开关。
	running     bool
	runs, ends  int
	cmds        []string
	endFails    bool
	endNoKill   bool
	runFails    map[int]bool // 第 n 次 /Run 报错
	runIgnored  map[int]bool // 第 n 次 /Run 报成功但什么也没起来
	connectsAs  map[string]bool
	hook        func(ev string, n int)
	runningTags []string // 每次 /Run 起来的是哪个版本（按映像内容）
}

func newWinRig(t *testing.T) *winRig {
	t.Helper()
	root := t.TempDir()
	r := &winRig{
		t: t, binDir: filepath.Join(root, "Program Files", "RelayMesh Agent"), dataDir: filepath.Join(root, "ProgramData", "Agent"),
		task: "RelayMeshAgent", updTask: "RelayMeshAgent-Updater", timeout: 3 * time.Second,
		running:    true,
		runFails:   map[int]bool{},
		runIgnored: map[int]bool{},
		connectsAs: map[string]bool{winOldTag: true, winNewTag: true},
	}
	r.stage = agent.UpgradeDir(r.dataDir)
	r.agentImg = filepath.Join(r.binDir, "relaymesh-agentw.exe")
	r.consoleImg = filepath.Join(r.binDir, "relaymesh-agent.exe")
	r.holderImg = filepath.Join(r.binDir, "relaymesh-agent-holderw.exe")
	r.updImg = filepath.Join(r.binDir, "relaymesh-agent-updaterw.exe")
	r.staged = filepath.Join(r.stage, "relaymesh-agent.new")
	for path, data := range map[string][]byte{
		r.agentImg:   winImage(peSubsystemGUI, winOldTag),
		r.consoleImg: winImage(peSubsystemCUI, winOldTag),
		r.holderImg:  winImage(peSubsystemGUI, winOldTag),
		r.updImg:     winImage(peSubsystemGUI, winOldTag),
		r.staged:     winImage(peSubsystemCUI, winNewTag),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	r.env = Env{Stdout: &syncBuffer{}, Stderr: &syncBuffer{}, Version: winOldVersion, Prog: "relaymesh-agent"}
	r.host = healthyProbe()
	r.txnEnv = agent.TxnEnv{Now: time.Now}
	r.w = winOps{
		exe:     r.updImg,
		tempDir: filepath.Join(root, "tmp"),
		sleep:   func(time.Duration) {},
		now:     time.Now,
		run:     r.runCmd,
		procs:   r.procs,
	}
	now := time.Now()
	r.job = agent.NewUpgradeJob(reportTestID, reportTestTicket, "https://hub.example.com", agent.TrustOptions{Insecure: true}, winOldVersion, winNewVersion, now)
	r.job.Updater = &agent.UpdaterSpec{
		Staged: r.staged, RemoveSource: true, DataDir: r.dataDir,
		Win: &agent.WinUpdaterSpec{
			AgentImage: r.agentImg, ConsoleImage: r.consoleImg,
			AgentTask: r.task, UpdaterTask: r.updTask, UpdaterImage: r.updImg,
		},
	}
	return r
}

func (r *winRig) procs(image string) []int {
	if r.running && samePath(image, r.agentImg) {
		return []int{4242}
	}
	return nil
}

func (r *winRig) runCmd(name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	r.cmds = append(r.cmds, line)
	if name != "schtasks" || len(args) < 3 || args[1] != "/TN" {
		return "", errors.New("假系统不认识的命令: " + line)
	}
	switch args[0] {
	case "/End":
		r.ends++
		if r.hook != nil {
			r.hook("end", r.ends)
		}
		if r.endFails {
			return "ERROR: 拒绝访问", errors.New("exit status 1")
		}
		if !r.endNoKill {
			r.running = false
		}
		return "", nil
	case "/Run":
		r.runs++
		if r.hook != nil {
			r.hook("run", r.runs)
		}
		if r.runFails[r.runs] {
			return "ERROR: 系统找不到指定的文件", errors.New("exit status 1")
		}
		if r.runIgnored[r.runs] || r.running {
			return "", nil
		}
		data, err := os.ReadFile(r.agentImg)
		if err != nil {
			return "ERROR: 无法启动", errors.New("exit status 1")
		}
		r.running = true
		tag := tagOf(data)
		r.runningTags = append(r.runningTags, tag)
		if r.connectsAs[tag] {
			if err := agent.WriteOnlineMarker(r.dataDir, versionOfTag(tag), time.Now()); err != nil {
				r.t.Fatal(err)
			}
		}
		return "", nil
	}
	return "", nil
}

func (r *winRig) update() (winUpdateResult, error) {
	return doUpgradeWindowsTxn(context.Background(), winUpdate{
		env: r.env, w: r.w, host: r.host, txnEnv: r.txnEnv, job: r.job, rep: r.rep, timeout: r.timeout,
	})
}

func (r *winRig) txn() agent.UpgradeTxn {
	r.t.Helper()
	tx, ok, err := agent.ReadUpgradeTxn(r.dataDir)
	if err != nil || !ok {
		r.t.Fatalf("应当有事务日志: ok=%v err=%v", ok, err)
	}
	return tx
}

func (r *winRig) note() termproto.UpgradeNote {
	r.t.Helper()
	n := agent.ReadUpgradeNote(r.dataDir)
	if n == nil {
		r.t.Fatal("应当留下升级结果")
	}
	return *n
}

func (r *winRig) tagAt(path string) string {
	r.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatalf("读 %s: %v", path, err)
	}
	return tagOf(data)
}

func (r *winRig) sha(path string) string {
	r.t.Helper()
	s, err := agent.FileSHA256(path)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// wantNothingChanged 断言已安装的映像一个字节都没动（比较标签与子系统）。
func (r *winRig) wantNothingChanged() {
	r.t.Helper()
	if got := r.tagAt(r.agentImg); got != winOldTag {
		r.t.Fatalf("无窗口版应还是旧版本，实际 %q", got)
	}
	if got := r.tagAt(r.consoleImg); got != winOldTag {
		r.t.Fatalf("控制台版应还是旧版本，实际 %q", got)
	}
	if got := r.tagAt(r.holderImg); got != winOldTag {
		r.t.Fatalf("守护进程映像不该被碰: %q", got)
	}
	if !r.running {
		r.t.Fatal("放弃升级后旧 Agent 应在运行")
	}
}

func (r *winRig) wantNoLeftovers() {
	r.t.Helper()
	if fileExists(r.agentImg + ".new") {
		r.t.Fatal("不应残留 .new 临时文件")
	}
	if left, _ := filepath.Glob(filepath.Join(r.binDir, ".tmp-*")); len(left) != 0 {
		r.t.Fatalf("不应残留写到一半的临时文件: %v", left)
	}
	if fileExists(r.staged) {
		r.t.Fatal("暂存的新程序用完即删")
	}
}

func (r *winRig) countCmd(prefix string) int {
	n := 0
	for _, c := range r.cmds {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// ---------- 成功 ----------

func TestWinUpgradeTxnSwapsBothImagesAndConfirms(t *testing.T) {
	r := newWinRig(t)
	oldGUI := r.sha(r.agentImg)
	var tagAtEnd, tagAtRun string
	r.hook = func(ev string, n int) {
		switch ev {
		case "end":
			tagAtEnd = r.tagAt(r.agentImg)
		case "run":
			tagAtRun = r.tagAt(r.agentImg)
		}
	}
	res, err := r.update()
	if err != nil || !res.Confirmed {
		t.Fatalf("应确认上线: confirmed=%v err=%v", res.Confirmed, err)
	}
	if tagAtEnd != winOldTag || tagAtRun != winNewTag {
		t.Fatalf("顺序不对：停 Agent 时映像应还是旧的（%q），启动时应已是新的（%q）", tagAtEnd, tagAtRun)
	}
	// 无窗口版换成新程序的 GUI 副本，控制台版换成新程序本身。
	if got := r.tagAt(r.agentImg); got != winNewTag || subsystemOf(t, mustRead(t, r.agentImg)) != peSubsystemGUI {
		t.Fatalf("无窗口版应是新版本且保持图形界面子系统: tag=%q", got)
	}
	if got := r.tagAt(r.consoleImg); got != winNewTag || subsystemOf(t, mustRead(t, r.consoleImg)) != peSubsystemCUI {
		t.Fatalf("控制台版应是新版本且保持控制台子系统: tag=%q", got)
	}
	if got := r.tagAt(r.holderImg); got != winOldTag {
		t.Fatalf("会话守护进程的映像不该被碰（里面有正在运行的会话）: %q", got)
	}
	// 备份留下，是旧程序的原样副本。
	if r.sha(r.agentImg+prevSuffix) != oldGUI || r.tagAt(r.consoleImg+prevSuffix) != winOldTag {
		t.Fatal(".prev 备份应是旧程序的原样副本")
	}
	// 事务日志：终态 confirmed，SHA 是真实文件的 SHA（NewSHA 是无窗口版，不是暂存原件）。
	tx := r.txn()
	if tx.State != agent.TxnConfirmed || !tx.Terminal() || tx.From != winOldVersion || tx.To != winNewVersion {
		t.Fatalf("事务日志不对: %+v", tx)
	}
	if tx.PrevSHA != oldGUI || tx.NewSHA != r.sha(r.agentImg) {
		t.Fatalf("日志里的 SHA-256 不对: %+v", tx)
	}
	if tx.BinPath != r.agentImg || tx.PrevPath != r.agentImg+prevSuffix || tx.OwnerPID != os.Getpid() {
		t.Fatalf("日志里的路径 / 负责人不对: %+v", tx)
	}
	if n := r.note(); n.Outcome != termproto.UpgradeOutcomeOK || n.From != winOldVersion || n.To != winNewVersion {
		t.Fatalf("升级结果不对: %+v", n)
	}
	if m, ok := agent.ReadOnlineMarker(r.dataDir); !ok || m.Version != winNewVersion {
		t.Fatalf("上线标记应是新版本: %+v", m)
	}
	// 命令：停一次、启动一次，只动 Agent 的任务。
	if r.ends != 1 || r.runs != 1 {
		t.Fatalf("应停一次、启动一次: ends=%d runs=%d cmds=%v", r.ends, r.runs, r.cmds)
	}
	for _, c := range r.cmds {
		if !strings.HasSuffix(c, "/TN "+r.task) {
			t.Fatalf("只能动 Agent 的任务，却执行了: %s", c)
		}
	}
	r.wantNoLeftovers()
	if !r.running || r.runningTags[len(r.runningTags)-1] != winNewTag {
		t.Fatal("最终应是新版本在运行")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestWinUpgradeTxnWorksWithoutAConsoleImage(t *testing.T) {
	r := newWinRig(t)
	if err := os.Remove(r.consoleImg); err != nil {
		t.Fatal(err)
	}
	res, err := r.update()
	if err != nil || !res.Confirmed {
		t.Fatalf("没有控制台版也应能升级: %v", err)
	}
	if fileExists(r.consoleImg) || fileExists(r.consoleImg+prevSuffix) {
		t.Fatal("原本没有的控制台版不该被凭空造出来")
	}
}

func TestWinUpgradeTxnKeepsTheStagedFileWhenNotAskedToRemoveIt(t *testing.T) {
	r := newWinRig(t)
	r.job.Updater.RemoveSource = false
	if _, err := r.update(); err != nil {
		t.Fatal(err)
	}
	if !fileExists(r.staged) {
		t.Fatal("没有要求删除暂存文件时不该删")
	}
}

func TestWinUpgradeTxnRetriesTheTaskStartWhenTheFirstRunIsIgnored(t *testing.T) {
	r := newWinRig(t)
	r.runIgnored[1] = true // 刚 /End 的任务，任务计划程序有时会忽略马上到来的 /Run
	res, err := r.update()
	if err != nil || !res.Confirmed {
		t.Fatalf("第二次启动成功后应确认上线: %v", err)
	}
	if r.runs != 2 {
		t.Fatalf("应启动两次: %d", r.runs)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "第 2 次成功") {
		t.Fatalf("应记下重试: %v", res.Notes)
	}
}

func TestWinUpgradeTxnToleratesAConsoleImageThatCannotBeReplaced(t *testing.T) {
	r := newWinRig(t)
	// 有人正开着控制台版：它被占用，换不上。计划任务运行的无窗口版不受影响，升级照常完成，只留一条提示。
	r.hook = func(ev string, n int) {
		if ev == "end" {
			if err := os.Remove(r.consoleImg); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(r.consoleImg, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	res, err := r.update()
	if err != nil || !res.Confirmed {
		t.Fatalf("控制台版换不上不应让升级失败: %v", err)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "控制台版程序") {
		t.Fatalf("应留一条提示: %v", res.Notes)
	}
	if got := r.tagAt(r.agentImg); got != winNewTag {
		t.Fatalf("无窗口版应已是新版本: %q", got)
	}
}

// ---------- 回滚 ----------

func TestWinUpgradeTxnRollsBackWhenTheNewVersionNeverConnects(t *testing.T) {
	r := newWinRig(t)
	oldGUI, oldConsole := r.sha(r.agentImg), r.sha(r.consoleImg)
	r.connectsAs[winNewTag] = false
	res, err := r.update()
	if err == nil || res.Confirmed {
		t.Fatalf("新版本连不上应回滚并返回错误: confirmed=%v err=%v", res.Confirmed, err)
	}
	if !strings.Contains(err.Error(), "没有在 3 秒内连上服务端") || !strings.Contains(err.Error(), "已还原为旧版本并确认它重新连上了服务端") {
		t.Fatalf("错误应写清原因与结果: %v", err)
	}
	if r.sha(r.agentImg) != oldGUI || r.sha(r.consoleImg) != oldConsole {
		t.Fatal("两个映像都应还原成旧程序的原样")
	}
	tx := r.txn()
	if tx.State != agent.TxnRolledBack || !strings.Contains(tx.Reason, "确认它重新连上了服务端") {
		t.Fatalf("应收在 rolled_back: %+v", tx)
	}
	if n := r.note(); n.Outcome != termproto.UpgradeOutcomeRolledBack || !strings.Contains(n.Detail, "已还原为旧版本 "+winOldVersion) {
		t.Fatalf("升级结果不对: %+v", n)
	}
	if m, ok := agent.ReadOnlineMarker(r.dataDir); !ok || m.Version != winOldVersion {
		t.Fatalf("最终上线标记应是旧版本: %+v", m)
	}
	if r.ends != 2 || r.runs != 2 {
		t.Fatalf("应是 停 → 启 → 停 → 启: ends=%d runs=%d", r.ends, r.runs)
	}
	if !r.running || r.runningTags[len(r.runningTags)-1] != winOldTag {
		t.Fatal("最终应是旧版本在运行")
	}
	r.wantNoLeftovers()
}

func TestWinUpgradeTxnFailsHonestlyWhenTheRolledBackVersionStaysOffline(t *testing.T) {
	r := newWinRig(t)
	r.connectsAs[winNewTag] = false
	r.connectsAs[winOldTag] = false
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "它也没有在 60 秒内连上服务端") {
		t.Fatalf("旧版本也没连上应如实说: %v", err)
	}
	if tx := r.txn(); tx.State != agent.TxnFailed {
		t.Fatalf("应收在 failed: %+v", tx)
	}
	if n := r.note(); n.Outcome != termproto.UpgradeOutcomeFailed {
		t.Fatalf("结果应是 failed: %+v", n)
	}
	if got := r.tagAt(r.agentImg); got != winOldTag {
		t.Fatalf("映像仍应是还原后的旧版本: %q", got)
	}
}

func TestWinUpgradeTxnRollsBackWhenTheTaskCannotBeStartedAfterTheSwap(t *testing.T) {
	r := newWinRig(t)
	r.runFails[1] = true // 换上之后第一次 /Run 就失败（任务被删、权限被收回……）
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "替换后无法启动计划任务") || !strings.Contains(err.Error(), "已还原为旧版本") {
		t.Fatalf("应回滚并说清原因: %v", err)
	}
	if got := r.tagAt(r.agentImg); got != winOldTag {
		t.Fatalf("应还原成旧版本: %q", got)
	}
	if tx := r.txn(); tx.State != agent.TxnRolledBack {
		t.Fatalf("应收在 rolled_back: %+v", tx)
	}
	if !r.running {
		t.Fatal("还原后应把旧版本启动起来")
	}
}

func TestWinUpgradeTxnDefersToAShutdownThatHappensBetweenTheSwapAndTheStart(t *testing.T) {
	r := newWinRig(t)
	r.runFails[1] = true
	// 换上之后、启动之前主机进入关机：启动被拒绝是主机的事，不是新版本的错，要退还尝试次数。
	if err := agent.RecordAutoAttempt(r.dataDir, winNewVersion, time.Now()); err != nil {
		t.Fatal(err)
	}
	calls := 0
	probe := healthyProbe()
	healthy := probe.Run
	probe.Run = func(ctx context.Context, name string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "is-system-running" {
			calls++
			if calls >= 2 { // 第一次是升级开始前的检查（健康），第二次是启动失败之后
				return "stopping\n", errors.New("exit status 1")
			}
		}
		return healthy(ctx, name, args...)
	}
	r.host = probe
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "主机正在关机或即将重启") {
		t.Fatalf("应说明是主机在关机: %v", err)
	}
	if att := agent.ReadAutoAttempts(r.dataDir); att.Count != 0 {
		t.Fatalf("关机造成的失败不该占用尝试次数: %+v", att)
	}
}

func TestWinUpgradeTxnCannotRollBackWhenTheNewAgentWillNotStop(t *testing.T) {
	r := newWinRig(t)
	r.connectsAs[winNewTag] = false
	r.hook = func(ev string, n int) {
		if ev == "end" && n == 2 { // 回滚时停不掉新版本
			r.endNoKill = true
		}
	}
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "无法停掉新版本的 Agent") || !strings.Contains(err.Error(), r.agentImg+prevSuffix) {
		t.Fatalf("应说清停不掉、旧程序在哪: %v", err)
	}
	if tx := r.txn(); tx.State != agent.TxnFailed {
		t.Fatalf("应收在 failed: %+v", tx)
	}
	if got := r.tagAt(r.agentImg); got != winNewTag {
		t.Fatalf("没停掉就不能动映像: %q", got)
	}
	if n := r.note(); n.Outcome != termproto.UpgradeOutcomeFailed {
		t.Fatalf("结果应是 failed: %+v", n)
	}
}

func TestWinUpgradeTxnReportsWhenTheBackupIsGoneAtRollbackTime(t *testing.T) {
	r := newWinRig(t)
	r.connectsAs[winNewTag] = false
	r.hook = func(ev string, n int) {
		if ev == "run" && n == 1 {
			_ = os.Remove(r.agentImg + prevSuffix)
		}
	}
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "还原旧版本也失败了") {
		t.Fatalf("备份没了应如实说: %v", err)
	}
	if tx := r.txn(); tx.State != agent.TxnFailed {
		t.Fatalf("应收在 failed: %+v", tx)
	}
}

// ---------- 动手之前放弃 ----------

func TestWinUpgradeTxnAbortsBeforeTouchingAnythingWhenTheBackupCannotBeMade(t *testing.T) {
	for name, block := range map[string]func(r *winRig){
		"无窗口版的备份写不下": func(r *winRig) { blockWithDir(t, r.agentImg+prevSuffix) },
		"控制台版的备份写不下": func(r *winRig) { blockWithDir(t, r.consoleImg+prevSuffix) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newWinRig(t)
			block(r)
			_, err := r.update()
			if err == nil || !strings.Contains(err.Error(), "没有改动任何东西") {
				t.Fatalf("应放弃并说明没动任何东西: %v", err)
			}
			r.wantNothingChanged()
			if r.ends != 0 || r.runs != 0 {
				t.Fatalf("放弃时不能停 / 启 Agent: ends=%d runs=%d", r.ends, r.runs)
			}
			if tx := r.txn(); tx.State != agent.TxnInterrupted {
				t.Fatalf("应收在 interrupted: %+v", tx)
			}
			if n := r.note(); n.Outcome != termproto.UpgradeOutcomeFailed {
				t.Fatalf("结果应是 failed: %+v", n)
			}
			if fileExists(r.agentImg + ".new") {
				t.Fatal("不应残留 .new")
			}
		})
	}
}

func blockWithDir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestWinUpgradeTxnAbortsWhenTheStagedProgramIsNotAValidPE(t *testing.T) {
	r := newWinRig(t)
	if err := os.WriteFile(r.staged, []byte("not a program"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "无法生成新程序的无窗口版本") || !strings.Contains(err.Error(), "没有改动任何东西") {
		t.Fatalf("应放弃: %v", err)
	}
	r.wantNothingChanged()
	if tx := r.txn(); tx.State != agent.TxnInterrupted {
		t.Fatalf("应收在 interrupted: %+v", tx)
	}
	if fileExists(r.staged) {
		t.Fatal("暂存文件不论成败都要删")
	}
}

func TestWinUpgradeTxnRefusesWithoutAnyChangeWhenThereIsNothingToSwapIn(t *testing.T) {
	t.Run("暂存的新程序不存在", func(t *testing.T) {
		r := newWinRig(t)
		_ = os.Remove(r.staged)
		if _, err := r.update(); err == nil || !strings.Contains(err.Error(), "找不到要换上的新程序") {
			t.Fatalf("应拒绝: %v", err)
		}
		r.wantNothingChanged()
		if _, ok, _ := agent.ReadUpgradeTxn(r.dataDir); ok {
			t.Fatal("还没开始就不该建账")
		}
	})
	t.Run("新程序就是已安装的程序", func(t *testing.T) {
		r := newWinRig(t)
		_ = os.Remove(r.staged)
		if err := os.Link(r.consoleImg, r.staged); err != nil {
			t.Fatal(err)
		}
		r.job.Updater.RemoveSource = false
		if _, err := r.update(); err == nil || !strings.Contains(err.Error(), "就是已安装的程序本身") {
			t.Fatalf("应拒绝: %v", err)
		}
		r.wantNothingChanged()
		if !fileExists(r.staged) || !fileExists(r.consoleImg) {
			t.Fatal("拒绝时不能删文件")
		}
	})
	t.Run("已安装的无窗口版不存在", func(t *testing.T) {
		r := newWinRig(t)
		_ = os.Remove(r.agentImg)
		if _, err := r.update(); err == nil || !strings.Contains(err.Error(), "找不到已安装的无窗口版程序") {
			t.Fatalf("应拒绝: %v", err)
		}
	})
	t.Run("作业单里没有 Windows 参数", func(t *testing.T) {
		r := newWinRig(t)
		r.job.Updater = nil
		if _, err := r.update(); err == nil {
			t.Fatal("没有参数应拒绝")
		}
		r.job.Updater = &agent.UpdaterSpec{Staged: r.staged, DataDir: r.dataDir}
		if _, err := r.update(); err == nil {
			t.Fatal("没有 Windows 小节应拒绝")
		}
		r.wantNothingChanged()
	})
	t.Run("目标版本号不合规", func(t *testing.T) {
		r := newWinRig(t)
		r.job.ToVersion = "../etc"
		if _, err := r.update(); err == nil {
			t.Fatal("版本号不合规应拒绝")
		}
		r.wantNothingChanged()
	})
}

func TestWinUpgradeTxnDefersWhenTheHostIsAboutToShutDown(t *testing.T) {
	r := newWinRig(t)
	r.host = stoppingProbe()
	if err := agent.RecordAutoAttempt(r.dataDir, winNewVersion, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "主机正在关机或即将重启，本次升级已顺延（没有改动任何东西）") {
		t.Fatalf("应顺延: %v", err)
	}
	r.wantNothingChanged()
	if r.ends != 0 {
		t.Fatal("顺延时不能动 Agent")
	}
	if att := agent.ReadAutoAttempts(r.dataDir); att.Count != 0 {
		t.Fatalf("顺延要退还尝试次数: %+v", att)
	}
	if _, ok, _ := agent.ReadUpgradeTxn(r.dataDir); ok {
		t.Fatal("顺延时还没建账")
	}
}

func TestWinUpgradeTxnRefusesToStartWhileAnotherUpgradeIsInProgress(t *testing.T) {
	r := newWinRig(t)
	// 另一次升级的事务还没收尾，负责的进程（本测试进程）活着。
	if _, err := agent.BeginUpgradeTxn(r.dataDir, agent.UpgradeTxn{From: "1", To: "2", BinPath: r.agentImg, PrevPath: r.agentImg + prevSuffix},
		time.Minute, time.Minute, r.txnEnv); err != nil {
		t.Fatal(err)
	}
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "无法建立升级事务日志") {
		t.Fatalf("应拒绝: %v", err)
	}
	r.wantNothingChanged()
	if r.ends != 0 {
		t.Fatal("不能动 Agent")
	}
}

// ---------- 停了 Agent 之后的失败 ----------

func TestWinUpgradeTxnRestartsTheOldAgentWhenItWillNotStop(t *testing.T) {
	r := newWinRig(t)
	r.endNoKill = true // /End 没杀掉进程
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "无法停掉旧的 Agent") || !strings.Contains(err.Error(), "旧版本没有被改动") {
		t.Fatalf("应放弃: %v", err)
	}
	r.wantNothingChanged()
	if tx := r.txn(); tx.State != agent.TxnInterrupted {
		t.Fatalf("应收在 interrupted: %+v", tx)
	}
	if r.runs < 1 {
		t.Fatal("放弃后要尽力把旧 Agent 起来（它没被杀掉时是无害的重复启动）")
	}
	r.wantNoLeftovers()
}

func TestWinUpgradeTxnRestartsTheOldAgentWhenTheSwapFails(t *testing.T) {
	r := newWinRig(t)
	// Agent 停了之后、换上之前，目标位置被一个非空目录占了：改名失败。
	r.hook = func(ev string, n int) {
		if ev == "end" {
			if err := os.Remove(r.agentImg); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(r.agentImg, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "替换") || !strings.Contains(err.Error(), "旧版本没有被改动") {
		t.Fatalf("应放弃: %v", err)
	}
	if tx := r.txn(); tx.State != agent.TxnInterrupted {
		t.Fatalf("应收在 interrupted: %+v", tx)
	}
	if r.runs < 1 {
		t.Fatal("换不上要把旧 Agent 重新起来")
	}
	if fileExists(r.agentImg + ".new") {
		t.Fatal("不应残留 .new")
	}
	if got := r.tagAt(r.consoleImg); got != winOldTag {
		t.Fatal("没换上无窗口版时控制台版不该动")
	}
}

// ---------- 汇报 ----------

func TestWinUpgradeTxnReportsEveryStepButNotTheSuccessItself(t *testing.T) {
	hub := newReportHub(t)
	r := newWinRig(t)
	r.attachReporter(t, hub)
	if _, err := r.update(); err != nil {
		t.Fatal(err)
	}
	r.rep.Close(5 * time.Second)
	hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4")
	if fileExists(agent.UpgradeJobPath(r.stage)) {
		t.Fatal("成功后作业单应被清掉")
	}
}

func TestWinUpgradeTxnReportsTheRollbackAndItsReason(t *testing.T) {
	hub := newReportHub(t)
	r := newWinRig(t)
	r.attachReporter(t, hub)
	r.connectsAs[winNewTag] = false
	if _, err := r.update(); err == nil {
		t.Fatal("应回滚")
	}
	r.rep.Close(5 * time.Second)
	hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4", "rolling_back:5", "rolled_back:6")
	if d := hub.detailOf("rolling_back"); !strings.Contains(d, "没有在 3 秒内连上服务端") {
		t.Fatalf("回滚的汇报应带原因: %q", d)
	}
}

func TestWinUpgradeTxnReportsAnAbortBeforeTheSwapAsInterrupted(t *testing.T) {
	hub := newReportHub(t)
	r := newWinRig(t)
	r.attachReporter(t, hub)
	blockWithDir(t, r.agentImg+prevSuffix)
	if _, err := r.update(); err == nil {
		t.Fatal("应放弃")
	}
	r.rep.Close(5 * time.Second)
	hub.wantSteps("prepared:1", "interrupted:2")
}

func TestWinUpgradeTxnIsUnaffectedWhenTheHubIsDown(t *testing.T) {
	hub := newReportHub(t)
	r := newWinRig(t)
	r.attachReporter(t, hub)
	hub.status.Store(503)
	res, err := r.update()
	if err != nil || !res.Confirmed {
		t.Fatalf("汇报只是观测，Hub 不可达不能影响升级: %v", err)
	}
	r.rep.Close(5 * time.Second)
}

func (r *winRig) attachReporter(t *testing.T, hub *reportHub) {
	t.Helper()
	j := agent.NewUpgradeJob(reportTestID, reportTestTicket, hub.srv.URL, agent.TrustOptions{Insecure: true}, winOldVersion, winNewVersion, time.Now())
	if err := agent.WriteUpgradeJob(r.stage, j); err != nil {
		t.Fatal(err)
	}
	r.rep = agent.NewUpgradeReporter(r.stage, agent.ReporterOptions{})
	if r.rep == nil {
		t.Fatal("应有上报器")
	}
}

// ---------- 遗留文件 ----------

func TestWinUpgradeTxnCleansWhatEarlierRunsLeftBehind(t *testing.T) {
	r := newWinRig(t)
	// 上一次 Agent 侧恢复（改名挪开）留下的 .old；一个很久以前被杀时留下的临时文件；一个刚刚才写下的临时文件。
	staleOld := r.agentImg + ".old"
	staleTmp := filepath.Join(r.binDir, agent.TempPrefix(r.agentImg)+"stale")
	freshTmp := filepath.Join(r.binDir, agent.TempPrefix(r.agentImg)+"fresh")
	for _, p := range []string{staleOld, staleTmp, freshTmp} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(staleTmp, old, old); err != nil {
		t.Fatal(err)
	}
	if res, err := r.update(); err != nil || !res.Confirmed {
		t.Fatalf("应确认上线: %v", err)
	}
	if fileExists(staleOld) {
		t.Error("停掉 Agent 之后应清掉上次遗留的 .old")
	}
	if fileExists(staleTmp) {
		t.Error("很久以前写到一半的临时文件应被清掉")
	}
	if !fileExists(freshTmp) {
		t.Error("刚写下的临时文件可能属于正在写的另一个进程，不能删")
	}
}

// ---------- 上线标记只认「升级之后、目标版本」 ----------

func TestWinUpgradeTxnIgnoresAnOnlineMarkerLeftOverFromBefore(t *testing.T) {
	r := newWinRig(t)
	r.connectsAs[winNewTag] = false
	// 上一次尝试留下的、目标版本的上线标记：不能让这次升级「确认」一个根本没连上服务端的新版本。
	if err := agent.WriteOnlineMarker(r.dataDir, winNewVersion, time.Now()); err != nil {
		t.Fatal(err)
	}
	res, err := r.update()
	if err == nil || res.Confirmed {
		t.Fatalf("陈旧的上线标记不能算新版本已连上: confirmed=%v err=%v", res.Confirmed, err)
	}
	if got := r.txn().State; got != agent.TxnRolledBack {
		t.Fatalf("应回滚: %s", got)
	}
}

func TestWinUpgradeTxnOnlyAcceptsTheTargetVersionAsTheNewAgentComingOnline(t *testing.T) {
	r := newWinRig(t)
	r.connectsAs[winNewTag] = false
	// 新版本启动的那一刻，旧进程的残余写下了旧版本的上线标记：别的版本的标记不算「新版本已连上」。
	r.hook = func(ev string, n int) {
		if ev == "run" && n == 1 {
			if err := agent.WriteOnlineMarker(r.dataDir, winOldVersion, time.Now()); err != nil {
				t.Error(err)
			}
		}
	}
	res, err := r.update()
	if err == nil || res.Confirmed {
		t.Fatalf("旧版本的标记不能算新版本已连上: confirmed=%v err=%v", res.Confirmed, err)
	}
	if !strings.Contains(err.Error(), "没有在 3 秒内连上服务端") {
		t.Fatalf("应按「新版本没连上」回滚: %v", err)
	}
	if got := r.txn().State; got != agent.TxnRolledBack {
		t.Fatalf("应回滚: %s", got)
	}
}

func TestWinUpgradeTxnDoesNotTakeAnotherVersionsMarkerForTheOldAgentBackOnline(t *testing.T) {
	r := newWinRig(t)
	r.connectsAs[winNewTag] = false
	r.connectsAs[winOldTag] = false
	// 还原后启动旧版本的那一刻，写下的是新版本的上线标记（新版本的残余）：不能算「旧版本回来了」。
	r.hook = func(ev string, n int) {
		if ev == "run" && n == 2 {
			if err := agent.WriteOnlineMarker(r.dataDir, winNewVersion, time.Now()); err != nil {
				t.Error(err)
			}
		}
	}
	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "它也没有在 60 秒内连上服务端") {
		t.Fatalf("旧版本没连上应如实说，而不是把新版本的标记当成旧版本回来了: %v", err)
	}
	if got := r.txn().State; got != agent.TxnFailed {
		t.Fatalf("应收在 failed: %s", got)
	}
}

// ---------- 起步就拒绝时，Hub 与结果文件都要知道 ----------

func TestWinUpgradeTxnTellsTheHubAndLeavesAResultWhenItRefusesToStart(t *testing.T) {
	hub := newReportHub(t)
	r := newWinRig(t)
	r.attachReporter(t, hub)
	_ = os.Remove(r.staged)
	if _, err := r.update(); err == nil || !strings.Contains(err.Error(), "找不到要换上的新程序") {
		t.Fatalf("应拒绝: %v", err)
	}
	r.rep.Close(5 * time.Second)
	hub.wantSteps("interrupted:1") // 还没建账，所以只有这一条；Hub 不必干等超时
	if d := hub.detailOf("interrupted"); !strings.Contains(d, "找不到要换上的新程序") {
		t.Fatalf("汇报应带原因: %q", d)
	}
	if n := r.note(); n.Outcome != termproto.UpgradeOutcomeFailed || !strings.Contains(n.Detail, "找不到要换上的新程序") {
		t.Fatalf("应给 Hub 留下失败的结果: %+v", n)
	}
	r.wantNothingChanged()
}
