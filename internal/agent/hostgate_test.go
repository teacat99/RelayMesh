package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 主机状态（关机 / 重启）对升级的约束，以及 Agent 常驻的升级恢复。要钉住的几件事：
//   - Web 上亲手点的升级只在「关机 / 重启迫在眉睫」时拒绝，刚开机不算拦路的理由；
//   - 静默自动升级连「刚开机」也顺延，而且顺延发生在向 Hub 要批准、记尝试之前——不占用「同一版本最多试两次」的预算；
//   - 配了升级恢复的 Agent 把没收尾的升级还原之后，Run 返回 ErrUpgradeRestart，进程由此退出让服务管理器重新拉起。

func busyHost(kind, detail string) func(context.Context) (HostSignal, bool) {
	return func(context.Context) (HostSignal, bool) { return HostSignal{Kind: kind, Detail: detail}, true }
}

func TestWebUpgradeIsRefusedWhenShutdownIsImminentAndWorksAfterwards(t *testing.T) {
	h := newUpgradeHarness(t, []byte("payload"), nil)
	var imminent atomic.Bool
	imminent.Store(true)
	h.cfg.HostImminent = func(context.Context) (HostSignal, bool) {
		if imminent.Load() {
			return HostSignal{Kind: HostShuttingDown, Detail: "系统正在关机或重启（systemd 状态：stopping）"}, true
		}
		return HostSignal{}, false
	}

	got := h.run(h.frame())
	if len(got) != 1 || got[0].Stage != termproto.UpgradeStageRefused || got[0].Code != termproto.UpgradeCodeBusy ||
		!strings.Contains(got[0].Detail, "stopping") || !strings.Contains(got[0].Detail, "顺延") {
		t.Fatalf("撞上关机应当以 busy 拒绝并说明原因: %+v", got)
	}
	if h.hits.Load() != 0 || len(h.calls()) != 0 || len(h.stageFiles()) != 0 {
		t.Fatalf("拒绝发生在下载之前：hits=%d calls=%v files=%v", h.hits.Load(), h.calls(), h.stageFiles())
	}

	// 关机的事过去了（或没发生）：同一个请求能正常走完——拒绝没有占用「进行中」名额。
	imminent.Store(false)
	got = h.run(h.frame())
	if last := got[len(got)-1]; last.Stage != termproto.UpgradeStageHandoff {
		t.Fatalf("主机恢复后应当能交接: %+v", got)
	}
	if calls := h.waitCalls(1); len(calls) != 1 {
		t.Fatalf("应交接一次: %+v", calls)
	}
}

func TestWebUpgradeIgnoresJustBootedBecauseTheAdminChoseTheMoment(t *testing.T) {
	h := newUpgradeHarness(t, []byte("payload"), nil)
	h.cfg.HostBusy = busyHost(HostJustBooted, "系统刚开机 30s")                                       // 静默升级会因此顺延
	h.cfg.HostImminent = func(context.Context) (HostSignal, bool) { return HostSignal{}, false } // 但关机并不迫在眉睫
	got := h.run(h.frame())
	if last := got[len(got)-1]; last.Stage != termproto.UpgradeStageHandoff {
		t.Fatalf("管理员亲手点的升级不该被「刚开机」拦住: %+v", got)
	}
	h.waitCalls(1)
}

func TestSilentUpgradeDefersWhileTheHostIsBusyWithoutBurningTheBudget(t *testing.T) {
	s := newSilentHarness(t)
	var busy atomic.Bool
	busy.Store(true)
	s.h.cfg.HostBusy = func(context.Context) (HostSignal, bool) {
		if busy.Load() {
			return HostSignal{Kind: HostShuttingDown, Detail: "系统正在关机或重启（systemd 状态：stopping）"}, true
		}
		return HostSignal{}, false
	}

	// 连着顺延三次：既不向 Hub 要批准，也不记尝试，更不下载。三次已经超过「同一版本最多试两次」。
	for i := 0; i < 3; i++ {
		wait, exact := s.cycle()
		if wait != 15*time.Minute || exact {
			t.Fatalf("第 %d 次：顺延应按重试间隔再来: %v exact=%v", i, wait, exact)
		}
	}
	s.wantFrames("check", "check", "check")
	if n := s.lastNote(); n.Install != autoInstallHostBusy || !strings.Contains(n.Detail, "stopping") || !strings.Contains(n.Detail, "不计入尝试次数") {
		t.Fatalf("检查结果应记着顺延及原因: %+v", n)
	}
	if a := ReadAutoAttempts(s.dataDir); a.Count != 0 || a.Unreadable || a.Paused(upgradeTestVersion) {
		t.Fatalf("顺延不能占用尝试预算: %+v", a)
	}
	s.wantNeverRanAnything()

	// 主机稳定下来：照常走完整条链路，这才记第一次尝试。
	busy.Store(false)
	s.cycle()
	s.wantFrames("check", "check", "check", "check", "request", "status:downloading/", "status:handoff/")
	if a := ReadAutoAttempts(s.dataDir); a.Count != 1 {
		t.Fatalf("真正开始升级才记尝试，应是 1 次: %+v", a)
	}
	if calls := s.h.waitCalls(1); len(calls) != 1 {
		t.Fatalf("应交接一次: %+v", calls)
	}
}

func TestSilentUpgradeWaitsForTheWindowBeforeLookingAtTheHost(t *testing.T) {
	// 时间段没到时先等时间段，不必去探测主机（也不该因为主机忙而改变等待时长）。
	s := newSilentHarness(t)
	var probed atomic.Int32
	s.h.cfg.HostBusy = func(context.Context) (HostSignal, bool) {
		probed.Add(1)
		return HostSignal{Kind: HostShuttingDown, Detail: "x"}, true
	}
	s.setWindow("03:00-05:00", 2, 0)
	s.cycle()
	if n := s.lastNote(); n.Install != autoInstallWaitingWindow {
		t.Fatalf("应先等时间段: %+v", n)
	}
	if probed.Load() != 0 {
		t.Fatalf("时间段没到就不该探测主机，探测了 %d 次", probed.Load())
	}
}

func TestSilentUpgradeGuardAlsoChecksTheHostForTheDirectPath(t *testing.T) {
	// 即使绕过 install（直接走 upgrader 的链路），自动升级的放行条件里同样带着主机检查——
	// 防止以后有人换了入口却漏掉这道闸。
	s := newSilentHarness(t)
	s.h.cfg.HostBusy = busyHost(HostShutdownJob, "systemd 里有关机 / 重启作业在排队（reboot.target）")
	g := s.c.autoGuard(termproto.AutoUpgradeGrant{Version: upgradeTestVersion})
	if g.hostBusy == nil {
		t.Fatal("自动升级的放行条件应带主机检查")
	}
	if sig, busy := g.hostBusy(context.Background()); !busy || sig.Kind != HostShutdownJob {
		t.Fatalf("主机检查应原样透传: %+v %v", sig, busy)
	}
	if web := s.h.u.webGuard(); web.hostBusy != nil {
		t.Fatal("Web 升级没配 HostImminent 时不应有主机检查")
	}
}

func TestAutoCheckNoteKeepsTheHostBusyInstallState(t *testing.T) {
	if !knownAutoInstall(autoInstallHostBusy) {
		t.Fatal("host_busy 必须是认识的静默升级状态，否则读回来时会被当成脏数据清掉")
	}
	dir := t.TempDir()
	n := AutoCheckNote{
		Status: termproto.AutoOfferAvailable, Latest: upgradeTestVersion, Current: "1.0.0", At: time.Now().Unix(),
		Install: autoInstallHostBusy, Detail: "暂缓升级：系统正在关机",
	}
	if err := WriteAutoCheckNote(dir, n); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadAutoCheckNote(dir)
	if !ok || got.Install != autoInstallHostBusy || got.Detail != n.Detail {
		t.Fatalf("读回的检查结果丢了顺延状态: %+v ok=%v", got, ok)
	}
}

// ---------- Agent.Run 常驻的升级恢复 ----------

func TestAgentRunReturnsUpgradeRestartOnceRecoveryRestoredTheOldProgram(t *testing.T) {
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
	l, err := BeginUpgradeTxn(dataDir, UpgradeTxn{From: "1.0.0", To: "1.1.0", BinPath: bin, PrevPath: prev, PrevSHA: shaOld, NewSHA: shaNew},
		time.Minute, time.Minute, TxnEnv{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Advance(TxnRollingBack, "新版本没连上"); err != nil { // 上一轮还原做到一半、升级进程就没了
		t.Fatal(err)
	}

	target, err := ParseServer("http://127.0.0.1:1") // 没有人监听：连接立刻被拒，Agent 在重试循环里
	if err != nil {
		t.Fatal(err)
	}
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.Version = "1.1.0" // 此刻运行的就是那个没确认过的新版本
		o.SelfUpgrade = &SelfUpgrade{Recover: &TxnRecovery{
			TxnEnv:   TxnEnv{PidAlive: func(int) bool { return false }}, // 负责的升级进程已经不在了
			DataDir:  dataDir,
			Poll:     5 * time.Millisecond,
			PollIdle: 5 * time.Millisecond,
		}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	err = a.Run(ctx)
	if !errors.Is(err, ErrUpgradeRestart) {
		t.Fatalf("Run = %v，还原了旧程序之后应返回 ErrUpgradeRestart", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("还原应当立刻发生，却花了 %v", time.Since(start))
	}
	got, err := os.ReadFile(bin)
	if err != nil || string(got) != "old program" {
		t.Fatalf("已安装的程序应被还原成旧版本: %q %v", got, err)
	}
	if n := ReadUpgradeNote(dataDir); n == nil || n.Outcome != termproto.UpgradeOutcomeRolledBack || n.To != "1.1.0" {
		t.Fatalf("应给 Hub 留下回滚结果: %+v", n)
	}
}

func TestAgentRunWithRecoveryAndNothingToRecoverStopsCleanlyOnContext(t *testing.T) {
	target, err := ParseServer("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.Version = "1.0.0"
		o.SelfUpgrade = &SelfUpgrade{Recover: &TxnRecovery{DataDir: t.TempDir(), PollIdle: 5 * time.Millisecond}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := a.Run(ctx); err != nil {
		t.Fatalf("没有要恢复的事务时，ctx 结束 Run 就应当干净返回，实际 %v", err)
	}
}

func TestAgentRunDoesNotStartRecoveryForTemporaryIdentities(t *testing.T) {
	target, err := ParseServer("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := NewTemporaryIdentity()
	if err != nil {
		t.Fatal(err)
	}
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = id
		o.SelfUpgrade = &SelfUpgrade{Recover: &TxnRecovery{DataDir: t.TempDir()}}
	})
	if a.rec != nil {
		t.Fatal("临时身份没有安装过任何东西，不该有升级恢复")
	}
}

func TestNewFillsInTheRecoveryDefaultsWithoutMutatingTheCallersConfig(t *testing.T) {
	target, err := ParseServer("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &TxnRecovery{DataDir: t.TempDir()}
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.Version = "3.2.1"
		o.Logf = func(string, ...any) {}
		o.SelfUpgrade = &SelfUpgrade{Recover: cfg}
	})
	if a.rec == nil || a.rec.Version != "3.2.1" || a.rec.Logf == nil {
		t.Fatalf("应补上 Agent 自己的版本与日志函数: %+v", a.rec)
	}
	if cfg.Version != "" || cfg.Logf != nil {
		t.Fatalf("不得改动调用方给的配置: %+v", cfg)
	}
}
