package agent

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 启动恢复收尾后立刻向 Hub 报终态（#343 F5）。实测（OpenWrt 容器、Windows 虚拟机）里，升级进程被杀之后由 Agent 自己接手收尾，
// 但终态只写进了本机的结果文件，Hub 要到 Agent 下一次握手才知道：作业一直「卡住」，并以「已有升级在进行」挡住新的升级最长 1 小时。
// 现在收尾为 rolled_back / interrupted / failed 时，Agent 立刻把终态步骤报给 Hub；成功不是步骤，不报。

func (f *txnFixture) wantReports(want ...string) {
	f.t.Helper()
	if len(f.reports) != len(want) {
		f.t.Fatalf("立刻上报的终态 = %q，想要 %d 条: %q", f.reports, len(want), want)
	}
	for i, w := range want {
		to, rest, _ := strings.Cut(f.reports[i], "|")
		step, detail, _ := strings.Cut(rest, "|")
		if to != fxNew || step != w || strings.TrimSpace(detail) == "" {
			f.t.Fatalf("第 %d 条上报 = %q，想要 目标 %s、步骤 %s、带说明", i+1, f.reports[i], fxNew, w)
		}
	}
}

func TestRecoveryReportsEveryUnsuccessfulTerminalStateAtOnce(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(f *txnFixture) string // 返回运行中的版本
		want    string                     // 期望上报的终态步骤
		wantErr error
	}{
		{"替换之前被打断：已安装的程序没动", func(f *txnFixture) string {
			f.journal(TxnBackedUp)
			return fxOld
		}, termproto.UpgradeStepInterrupted, nil},
		{"旧版本在跑而磁盘是新版本：还原", func(f *txnFixture) string {
			f.journal(TxnRestarted)
			f.disk[fxBin] = "new"
			return fxOld
		}, termproto.UpgradeStepRolledBack, nil},
		{"旧版本在跑、磁盘已经是旧版本：关账", func(f *txnFixture) string {
			f.journal(TxnRollingBack)
			return fxOld
		}, termproto.UpgradeStepRolledBack, nil},
		{"磁盘既不是旧也不是新：交给人", func(f *txnFixture) string {
			f.journal(TxnRestarted)
			f.disk[fxBin] = "hand-edited"
			return fxOld
		}, termproto.UpgradeStepFailed, nil},
		{"运行的版本对不上：交给人", func(f *txnFixture) string {
			f.journal(TxnRestarted)
			f.disk[fxBin] = "new"
			return "v9.9.9"
		}, termproto.UpgradeStepFailed, nil},
		{"还原被打断、备份损坏：失败", func(f *txnFixture) string {
			f.journal(TxnRollingBack)
			f.disk[fxBin] = "new"
			f.disk[fxPrev] = "tampered"
			return fxNew
		}, termproto.UpgradeStepFailed, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTxnFixture(t)
			version := tc.setup(f)
			f.ownerAlive = false
			r := f.recovery(version)
			if _, err := r.Step(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Step err = %v，想要 %v", err, tc.wantErr)
			}
			f.wantReports(tc.want)
			if got := f.read(); got.State != tc.want {
				t.Fatalf("事务状态 %s 与上报的步骤 %s 应是同一个名字", got.State, tc.want)
			}
			// 终态之后不会再报第二遍。
			if _, err := r.Step(); err != nil {
				t.Fatal(err)
			}
			f.wantReports(tc.want)
		})
	}
}

func TestRecoveryDoesNotReportASuccess(t *testing.T) {
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	f.disk[fxBin] = "new"
	f.ownerAlive = false
	f.marker = &OnlineMarker{Version: fxNew}
	if _, err := f.recovery(fxNew).Step(); err != nil {
		t.Fatal(err)
	}
	if got := f.read(); got.State != TxnConfirmed {
		t.Fatalf("状态 = %s", got.State)
	}
	if len(f.reports) != 0 {
		t.Fatalf("成功不是步骤（以新版本自己的握手为准），不该上报: %q", f.reports)
	}
}

func TestRecoveryDoesNotReportWhileTheOwnerIsStillWorkingOrTheNewVersionIsStillWaited(t *testing.T) {
	// 负责人还在、事务在前进：它自己会报。
	f := newTxnFixture(t)
	f.journal(TxnRestarted)
	if _, err := f.recovery(fxNew).Step(); err != nil {
		t.Fatal(err)
	}
	if len(f.reports) != 0 {
		t.Fatalf("负责人还在时不该抢着报: %q", f.reports)
	}

	// 新版本在跑、还没连上、窗口内：先等，不报；等不到时还原并退出，由重启后的旧版本收尾时报。
	f2 := newTxnFixture(t)
	f2.journal(TxnRestarted)
	f2.disk[fxBin] = "new"
	f2.ownerAlive = false
	r2 := f2.recovery(fxNew)
	if _, err := r2.Step(); err != nil || len(f2.reports) != 0 {
		t.Fatalf("窗口内应先等、不报: err=%v reports=%q", err, f2.reports)
	}
	f2.now = f2.now.Add(5*time.Minute + time.Second)
	if _, err := r2.Step(); !errors.Is(err, ErrUpgradeRestart) {
		t.Fatalf("err = %v，等不到上线应当还原并要求进程退出", err)
	}
	if len(f2.reports) != 0 {
		t.Fatalf("退出前日志停在 rolling_back、还没到终态，不该报: %q", f2.reports)
	}
	// 服务管理器拉起旧版本：它一启动就收尾，并立刻报 rolled_back（不用等握手）。
	if _, err := f2.recovery(fxOld).Step(); err != nil {
		t.Fatal(err)
	}
	f2.wantReports(termproto.UpgradeStepRolledBack)
}

// ---------- 上报本身：用假 Hub 走一遍作业单 → 队列 → 送达 ----------

func TestReportRecoveryStepDeliversTheTerminalStepAtOnceAndCleansUp(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	// 升级进程送出过前两步就没了。
	owner := NewUpgradeReporter(stage, ReporterOptions{})
	owner.Report(termproto.UpgradeStepPrepared, "")
	owner.Report(termproto.UpgradeStepSwapped, "")
	owner.Close(3 * time.Second)
	hub.wantSteps("prepared:1", "swapped:2")

	ReportRecoveryStep(stage, upgradeTestVersion, termproto.UpgradeStepRolledBack, "升级进程在重启服务之前中断，已把程序还原为旧版本", nil)
	hub.wantSteps("prepared:1", "swapped:2", "rolled_back:3")
	if fileExists(UpgradeJobPath(stage)) || fileExists(reportQueuePath(stage)) {
		t.Fatal("终态已送达，作业单（含票据）与队列应清掉")
	}
	hub.mu.Lock()
	last := hub.reports[len(hub.reports)-1]
	hub.mu.Unlock()
	if !strings.Contains(last.Detail, "已把程序还原为旧版本") {
		t.Fatalf("说明应随步骤送到 Hub: %+v", last)
	}
}

func TestReportRecoveryStepKeepsTheStepWhenTheHubIsDownAndFlushDeliversItLater(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	hub.status.Store(http.StatusServiceUnavailable)
	start := time.Now()
	ReportRecoveryStep(stage, upgradeTestVersion, termproto.UpgradeStepInterrupted, "升级进程在替换程序之前就中断了", nil)
	if d := time.Since(start); d > recoveryReportWait+2*time.Second {
		t.Fatalf("Hub 不可达时最多等 %v，实际等了 %v", recoveryReportWait, d)
	}
	hub.wantSteps()
	if q := readQueueFile(t, stage); len(q.Items) != 1 || q.Items[0].Step != termproto.UpgradeStepInterrupted {
		t.Fatalf("送不出去的终态应留在队列里: %+v", q)
	}
	if !fileExists(UpgradeJobPath(stage)) {
		t.Fatal("终态没送达，作业单应保留")
	}

	hub.status.Store(0) // Hub 恢复，Agent 下次连上时补报
	FlushUpgradeReports(stage, nil)
	hub.wantSteps("interrupted:1")
	if fileExists(UpgradeJobPath(stage)) {
		t.Fatal("补报送达终态后应清掉作业单")
	}
}

func TestReportRecoveryStepIgnoresAJobOfAnotherUpgradeOrNoJob(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub) // 作业单的目标版本是 upgradeTestVersion
	ReportRecoveryStep(stage, "v0.0.1-other", termproto.UpgradeStepFailed, "别的升级", nil)
	if hub.requests.Load() != 0 || fileExists(reportQueuePath(stage)) {
		t.Fatal("作业单属于别次升级，不该把终态报到它头上")
	}
	if !fileExists(UpgradeJobPath(stage)) {
		t.Fatal("别次升级的作业单不该被动")
	}
	ReportRecoveryStep("", upgradeTestVersion, termproto.UpgradeStepFailed, "x", nil)
	ReportRecoveryStep(t.TempDir(), upgradeTestVersion, termproto.UpgradeStepFailed, "x", nil)
	if hub.requests.Load() != 0 {
		t.Fatal("没有作业单时什么都不该发")
	}
}

// ---------- 整条链路：Agent.Run 的启动恢复 → 作业单里的票据 → Hub ----------

// 旧版本在跑、磁盘上已是新版本、升级进程没了（事务停在 restarted）：Agent 启动恢复把程序还原成旧版本，
// 并且立刻把 rolled_back 报给 Hub——即使这时 Agent 自己还没连上 Hub（更不用说等下一次握手）。
func TestAgentRunReportsTheRecoveryOutcomeToTheHubWithoutWaitingForAHandshake(t *testing.T) {
	hub := newHubReports(t)
	dir := t.TempDir()
	bin, prev := filepath.Join(dir, "relaymesh-agent"), filepath.Join(dir, "relaymesh-agent.prev")
	for path, body := range map[string]string{bin: "new program", prev: "old program"} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	shaOld, err := sha256File(prev)
	if err != nil {
		t.Fatal(err)
	}
	shaNew, err := sha256File(bin)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	l, err := BeginUpgradeTxn(dataDir, UpgradeTxn{From: "1.0.0", To: upgradeTestVersion, BinPath: bin, PrevPath: prev, PrevSHA: shaOld, NewSHA: shaNew},
		time.Minute, time.Minute, TxnEnv{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Advance(TxnRestarted, ""); err != nil {
		t.Fatal(err)
	}
	stage := UpgradeDir(dataDir)
	job := NewUpgradeJob(upgradeTestID, upgradeTestTicket, hub.srv.URL, TrustOptions{Insecure: true}, "1.0.0", upgradeTestVersion, time.Now())
	if err := WriteUpgradeJob(stage, job); err != nil {
		t.Fatal(err)
	}

	target, err := ParseServer("http://127.0.0.1:1") // 没有人监听：Agent 自己根本连不上 Hub
	if err != nil {
		t.Fatal(err)
	}
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.Version = "1.0.0" // 此刻运行的是旧版本
		o.SelfUpgrade = &SelfUpgrade{StageDir: stage, Recover: &TxnRecovery{
			TxnEnv:   TxnEnv{PidAlive: func(int) bool { return false }}, // 负责的升级进程已经不在了
			DataDir:  dataDir,
			Poll:     5 * time.Millisecond,
			PollIdle: 5 * time.Millisecond,
		}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	deadline := time.Now().Add(10 * time.Second)
	for len(hub.steps()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("旧版本在跑时还原不需要退出进程，Run 应在 ctx 结束时干净返回: %v", err)
	}
	hub.wantSteps("rolled_back:1")
	if got, _ := os.ReadFile(bin); string(got) != "old program" {
		t.Fatalf("已安装的程序应已还原: %q", got)
	}
	if fileExists(UpgradeJobPath(stage)) {
		t.Fatal("终态已送达，作业单（含票据）应清掉")
	}
}
