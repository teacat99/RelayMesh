//go:build !windows

package cli

// 专用升级器的命令与主流程（#338 / M5 切片 B）。要钉住的几件事：
//   - 升级器只认作业单：没有作业单、已过期、没有升级器参数、数据目录对不上，一律拒绝执行，什么都不动；
//   - 先认领再动手；认领者还活着就退出（不重复执行）；
//   - 无论成败都收尾（Finish）并撤掉认领；
//   - 作业单里有票据时，上报器交给引擎，进度汇报与 Linux 的升级进程是同一套。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

type fakeUpdaterDriver struct {
	txnEnv   agent.TxnEnv
	runErr   error
	runs     int
	finishes int
	gotJob   agent.UpgradeJob
	gotRep   *agent.UpgradeReporter
	// duringRun 在 Run 里执行（检查「执行期间认领还在」之类）。
	duringRun func()
	// disposes 是最后一步（Dispose）被调用的次数；atDispose 在其中执行（检查「那一刻认领已撤、收尾已做」之类）。
	disposes  int
	atDispose func()
}

func (d *fakeUpdaterDriver) TxnEnv() agent.TxnEnv { return d.txnEnv }
func (d *fakeUpdaterDriver) Run(_ context.Context, job agent.UpgradeJob, rep *agent.UpgradeReporter) error {
	d.runs++
	d.gotJob, d.gotRep = job, rep
	if d.duringRun != nil {
		d.duringRun()
	}
	return d.runErr
}
func (d *fakeUpdaterDriver) Finish(agent.UpgradeJob) { d.finishes++ }
func (d *fakeUpdaterDriver) Dispose() {
	d.disposes++
	if d.atDispose != nil {
		d.atDispose()
	}
}

// updaterJobFixture 写好一份带升级器参数的作业单（startedAt 是交接时刻），返回数据目录。
func updaterJobFixture(t *testing.T, hubURL string, startedAt time.Time) (dataDir string) {
	t.Helper()
	root := t.TempDir()
	dataDir = filepath.Join(root, "data")
	stage := agent.UpgradeDir(dataDir)
	j := agent.NewUpgradeJob(reportTestID, reportTestTicket, hubURL, agent.TrustOptions{Insecure: true}, "1.7.0-test", "1.8.0", startedAt)
	if err := agent.WriteUpgradeJob(stage, j); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	spec := agent.UpdaterSpec{
		Staged: filepath.Join(stage, "relaymesh-agent.new"), DataDir: dataDir,
		Win: &agent.WinUpdaterSpec{
			AgentImage: filepath.Join(bin, "relaymesh-agentw.exe"), ConsoleImage: filepath.Join(bin, "relaymesh-agent.exe"),
			AgentTask: "RelayMeshAgent", UpdaterTask: "RelayMeshAgent-Updater", UpdaterImage: filepath.Join(bin, "relaymesh-agent-updaterw.exe"),
		},
	}
	if err := agent.AttachUpdaterSpec(stage, spec, startedAt); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func TestRunUpdaterClaimsRunsAndCleansUp(t *testing.T) {
	hub := newReportHub(t)
	dataDir := updaterJobFixture(t, hub.srv.URL, time.Now())
	stage := agent.UpgradeDir(dataDir)
	d := &fakeUpdaterDriver{txnEnv: agent.TxnEnv{BootID: func() string { return "b" }}}
	d.duringRun = func() {
		if c, ok := agent.ReadUpgradeClaim(stage); !ok || c.ID != reportTestID || c.PID != os.Getpid() {
			t.Errorf("执行期间应已认领作业: %v %+v", ok, c)
		}
	}
	var atDispose struct {
		claimHeld bool
		finishes  int
	}
	d.atDispose = func() {
		_, atDispose.claimHeld = agent.ReadUpgradeClaim(stage)
		atDispose.finishes = d.finishes
	}
	env := testEnv(t)
	if code := runUpdater(context.Background(), env, dataDir, d); code != 0 {
		t.Fatalf("成功应退出 0，实际 %d：%s", code, errOut(env))
	}
	if d.runs != 1 || d.finishes != 1 {
		t.Fatalf("应执行并收尾各一次: runs=%d finishes=%d", d.runs, d.finishes)
	}
	if d.disposes != 1 || atDispose.claimHeld || atDispose.finishes != 1 {
		t.Fatalf("最后一步应只发生一次，且在认领撤掉、收尾做完之后: disposes=%d %+v", d.disposes, atDispose)
	}
	if d.gotJob.ID != reportTestID || d.gotJob.Updater == nil || d.gotJob.Updater.Win == nil {
		t.Fatalf("应把作业单交给驱动: %+v", d.gotJob)
	}
	if d.gotRep == nil || d.gotRep.JobID() != reportTestID {
		t.Fatal("作业单里有票据，应把上报器交给驱动")
	}
	if _, ok := agent.ReadUpgradeClaim(stage); ok {
		t.Fatal("结束后应撤掉认领")
	}
	if !strings.Contains(out(env), "升级完成") {
		t.Fatalf("应输出结果: %q", out(env))
	}
}

func TestRunUpdaterStillFinishesAndReleasesTheClaimWhenTheUpgradeFails(t *testing.T) {
	dataDir := updaterJobFixture(t, "https://hub.example.com", time.Now())
	d := &fakeUpdaterDriver{runErr: errors.New("新版本没有连上，已还原")}
	env := testEnv(t)
	if code := runUpdater(context.Background(), env, dataDir, d); code != 1 {
		t.Fatalf("失败应退出 1，实际 %d", code)
	}
	if d.finishes != 1 {
		t.Fatal("失败也要收尾（删任务、挪开映像）")
	}
	if d.disposes != 1 {
		t.Fatalf("失败也要走最后一步（回滚之后 procd 里同样留着条目）: disposes=%d", d.disposes)
	}
	if _, ok := agent.ReadUpgradeClaim(agent.UpgradeDir(dataDir)); ok {
		t.Fatal("失败也要撤掉认领")
	}
	if !strings.Contains(errOut(env), "新版本没有连上，已还原") {
		t.Fatalf("应输出原因: %q", errOut(env))
	}
}

func TestRunUpdaterRefusesWithoutAUsableJob(t *testing.T) {
	t.Run("没有作业单", func(t *testing.T) {
		d := &fakeUpdaterDriver{}
		if code := runUpdater(context.Background(), testEnv(t), filepath.Join(t.TempDir(), "data"), d); code != 1 || d.runs != 0 || d.finishes != 0 || d.disposes != 0 {
			t.Fatalf("应拒绝且什么都不动: code=%d runs=%d finishes=%d disposes=%d", code, d.runs, d.finishes, d.disposes)
		}
	})
	t.Run("作业单里没有升级器参数", func(t *testing.T) {
		dataDir := filepath.Join(t.TempDir(), "data")
		j := agent.NewUpgradeJob(reportTestID, reportTestTicket, "https://hub.example.com", agent.TrustOptions{}, "1", "2", time.Now())
		if err := agent.WriteUpgradeJob(agent.UpgradeDir(dataDir), j); err != nil {
			t.Fatal(err)
		}
		d := &fakeUpdaterDriver{}
		if code := runUpdater(context.Background(), testEnv(t), dataDir, d); code != 1 || d.runs != 0 {
			t.Fatalf("没有参数应拒绝: code=%d runs=%d", code, d.runs)
		}
	})
	t.Run("作业单已过期", func(t *testing.T) {
		// 一小时前交接的作业：有效期（15 分钟）早已过去，票据不该再被用来做任何事。
		dataDir := updaterJobFixture(t, "https://hub.example.com", time.Now().Add(-time.Hour))
		d := &fakeUpdaterDriver{}
		if code := runUpdater(context.Background(), testEnv(t), dataDir, d); code != 1 || d.runs != 0 || d.finishes != 0 || d.disposes != 0 {
			t.Fatalf("过期应拒绝: code=%d runs=%d finishes=%d disposes=%d", code, d.runs, d.finishes, d.disposes)
		}
	})
	t.Run("数据目录与作业单对不上", func(t *testing.T) {
		dataDir := updaterJobFixture(t, "https://hub.example.com", time.Now())
		d := &fakeUpdaterDriver{}
		env := testEnv(t)
		// 同一个升级目录结构，但换了一个数据目录名：命令行与作业单不一致。
		other := dataDir + "-other"
		if err := os.Rename(dataDir, other); err != nil {
			t.Fatal(err)
		}
		if code := runUpdater(context.Background(), env, other, d); code != 1 || d.runs != 0 {
			t.Fatalf("对不上应拒绝: code=%d runs=%d", code, d.runs)
		}
		if !strings.Contains(errOut(env), "不一致") {
			t.Fatalf("应说明原因: %q", errOut(env))
		}
	})
}

func TestRunUpdaterExitsQuietlyWhenAnotherUpdaterOwnsTheJob(t *testing.T) {
	dataDir := updaterJobFixture(t, "https://hub.example.com", time.Now())
	stage := agent.UpgradeDir(dataDir)
	other := agent.UpgradeClaim{ID: reportTestID, PID: 424242, BootID: "b", At: 1}
	if err := os.WriteFile(agent.UpgradeClaimPath(stage), []byte(`{"id":"`+reportTestID+`","pid":424242,"boot_id":"b","at":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &fakeUpdaterDriver{txnEnv: agent.TxnEnv{
		PidAlive: func(pid int) bool { return pid == 424242 },
		BootID:   func() string { return "b" },
	}}
	if code := runUpdater(context.Background(), testEnv(t), dataDir, d); code != 0 {
		t.Fatalf("别人在处理时应安静退出（0），实际 %d", code)
	}
	if d.runs != 0 || d.finishes != 0 {
		t.Fatal("不能重复执行，也不能替别人收尾")
	}
	if d.disposes != 0 {
		t.Fatal("没抢到认领的升级器不能走最后一步：它会注销别人正在用的单元，把正在升级的那个升级器结束掉")
	}
	if got, ok := agent.ReadUpgradeClaim(stage); !ok || got != other {
		t.Fatalf("不能动别人的认领: %v %+v", ok, got)
	}
}

func TestCmdUpdaterArguments(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		code int
		msg  string
	}{
		"没有子命令":        {nil, 2, "updater run"},
		"不认识的子命令":      {[]string{"start"}, 2, "updater run"},
		"缺 --data-dir": {[]string{"run"}, 2, "--data-dir"},
		"不认识的选项":       {[]string{"run", "--nope"}, 2, "参数错误"},
	} {
		t.Run(name, func(t *testing.T) {
			env := testEnv(t)
			env.Getenv = func(string) string { return "" }
			if code := cmdUpdater(context.Background(), tc.args, env); code != tc.code {
				t.Fatalf("退出码 = %d，期望 %d", code, tc.code)
			}
			if !strings.Contains(errOut(env), tc.msg) {
				t.Fatalf("错误输出应含 %q: %q", tc.msg, errOut(env))
			}
		})
	}
}

func TestCmdUpdaterOnASystemWithoutAnUpdaterSaysSo(t *testing.T) {
	skipUnlessLinux(t, "只有 Linux 没有专用升级器（macOS 与 Windows 有）")
	env := testEnv(t)
	env.Getenv = func(string) string { return "" }
	if code := cmdUpdater(context.Background(), []string{"run", "--data-dir", t.TempDir()}, env); code != 1 {
		t.Fatalf("Linux 没有专用升级器，应退出 1: %d", code)
	}
	if !strings.Contains(errOut(env), "没有专用升级器") {
		t.Fatalf("应说明: %q", errOut(env))
	}
}

func TestCmdUpdaterWritesItsLogToTheLogFile(t *testing.T) {
	env := testEnv(t)
	env.Getenv = func(string) string { return "" }
	logFile := filepath.Join(t.TempDir(), "updater.log")
	if code := cmdUpdater(context.Background(), []string{"run", "--data-dir", t.TempDir(), "--log-file", logFile}, env); code != 1 {
		t.Fatalf("退出码 = %d", code)
	}
	// Linux 没有专用升级器，说「没有专用升级器」；macOS 有升级器、但这里没有作业单，说「没有可执行的升级作业」。
	// 两种都是命令自己的输出，要验证的是它们都进了日志文件。
	want := "没有专用升级器"
	if runtime.GOOS != "linux" {
		want = "没有可执行的升级作业"
	}
	data, err := os.ReadFile(logFile)
	if err != nil || !strings.Contains(string(data), want) {
		t.Fatalf("没有控制台时输出应进日志文件: %v %q", err, data)
	}
}

// ---------- Windows 驱动 ----------

func TestWinUpdaterDriverRunsTheEngineAndFinishesByRemovingItsTaskAndImage(t *testing.T) {
	r := newWinRig(t)
	d := winUpdaterDriver{env: r.env, w: r.w, host: r.host, txnEnv: r.txnEnv, timeout: r.timeout}
	if err := d.Run(context.Background(), r.job, nil); err != nil {
		t.Fatalf("引擎应成功: %v", err)
	}
	if got := r.tagAt(r.agentImg); got != winNewTag {
		t.Fatalf("驱动应真的执行了升级: %q", got)
	}
	if !strings.Contains(out(r.env), "执行过的命令") {
		t.Fatalf("应记下执行过的命令: %q", out(r.env))
	}
	r.cmds = nil
	d.Finish(r.job)
	if len(r.cmds) != 1 || r.cmds[0] != "schtasks /Delete /TN "+r.updTask+" /F" {
		t.Fatalf("收尾应删掉升级器自己的任务（且只删它）: %v", r.cmds)
	}
	if fileExists(r.updImg) {
		t.Fatal("升级器的映像没在运行时应直接删掉")
	}
	if got := r.tagAt(r.agentImg); got != winNewTag {
		t.Fatal("收尾不能动已安装的映像")
	}
}

func TestFinishWinUpdaterMovesARunningImageAsideAndSchedulesItsRemoval(t *testing.T) {
	r := newWinRig(t)
	var scheduled []string
	r.w.removeFile = func(path string) (bool, bool) { return false, true } // 正在运行：删不掉，只能改名
	r.w.deferCleanup = func(paths, dirs []string) error { scheduled = append(scheduled, paths...); return nil }
	notes := finishWinUpdater(r.w, *r.job.Updater.Win)
	if len(notes) != 0 {
		t.Fatalf("安排好退出后清理就没有要说的: %v", notes)
	}
	if len(scheduled) != 1 || scheduled[0] != r.updImg+".old" {
		t.Fatalf("应安排退出后删除改名后的映像: %v", scheduled)
	}
}

func TestFinishWinUpdaterSaysSoWhenItCannotCleanUp(t *testing.T) {
	r := newWinRig(t)
	r.w.removeFile = func(string) (bool, bool) { return false, true }
	r.w.deferCleanup = nil
	r.w.run = func(name string, args ...string) (string, error) {
		return "ERROR: 拒绝访问", errors.New("exit status 1")
	}
	notes := finishWinUpdater(r.w, *r.job.Updater.Win)
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "删除升级器的一次性计划任务失败") || !strings.Contains(joined, ".old") {
		t.Fatalf("两件事都做不成时应各给一条提示: %v", notes)
	}
}
