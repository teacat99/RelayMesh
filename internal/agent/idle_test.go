package agent

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
	"github.com/teacat99/RelayMesh/v2/internal/agent/ptyhost"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 空闲升级（#335 M2）。要钉住的几件事：
//   - 判定在本机做，「无法确认」一律算不空闲；有模型命令不空闲；会话与 Agent 同生共死时有运行中的会话不空闲；
//     会话由守护进程持有时放宽为「没人在看且最近没人操作」；
//   - 要「连续」空闲满设定的时长才放行，中途一次不空闲就重新计时，两次采样隔得太久不能算连续；
//   - 等待期间不向 Hub 要批准、不下载、不占尝试预算；顺延满期限后只提示、绝不强行升级，换了版本重新开始；
//   - 与时间段同时成立才升级；所有者用 --idle off 关掉就回到只看时间段的旧行为，而且不再去看主机。

// ---------- 纯函数：判定与采样 ----------

func TestWorkSampleBusy(t *testing.T) {
	now := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	quiet := 10 * time.Minute
	cases := []struct {
		name string
		w    WorkSample
		want string // 空 = 空闲；否则是应当出现在原因里的片段
	}{
		{"无法确认", WorkSample{Why: "守护进程连不上"}, "无法确认"},
		{"无法确认且没有原因", WorkSample{}, "无法确认"},
		{"无法确认时其余字段都不作数", WorkSample{Known: false, Persistent: true, Running: 0}, "无法确认"},
		{"有模型命令", WorkSample{Known: true, Persistent: true, Runs: 2}, "2 个模型命令"},
		{"同生共死时有运行中的会话", WorkSample{Known: true, Running: 3}, "3 个运行中的会话"},
		{"同生共死时没有会话", WorkSample{Known: true}, ""},
		{"守护进程持有时有人在看", WorkSample{Known: true, Persistent: true, Running: 2, Attached: 1}, "1 个会话此刻有人在看"},
		{"守护进程持有时刚有人操作过", WorkSample{Known: true, Persistent: true, Running: 1, LastActive: now.Add(-3 * time.Minute)}, "最近 10 分钟内还有人"},
		{"守护进程持有时操作过但已经够久", WorkSample{Known: true, Persistent: true, Running: 1, LastActive: now.Add(-10 * time.Minute)}, ""},
		{"守护进程持有时有会话但没人碰", WorkSample{Known: true, Persistent: true, Running: 4}, ""},
		{"守护进程持有时没有会话", WorkSample{Known: true, Persistent: true}, ""},
		// 模型命令不分持久与否：有 AI 正在操作这台主机。
		{"持久也要等模型命令", WorkSample{Known: true, Persistent: true, Runs: 1, Running: 0}, "模型命令"},
	}
	for _, c := range cases {
		got := c.w.busy(now, quiet)
		switch {
		case c.want == "" && got != "":
			t.Errorf("%s: 应当空闲，却得到原因 %q", c.name, got)
		case c.want != "" && !strings.Contains(got, c.want):
			t.Errorf("%s: 原因 = %q，应包含 %q", c.name, got, c.want)
		}
	}
}

func TestSampleFromStatus(t *testing.T) {
	base := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	runs := 2
	st := holder.IPCStatusReply{
		Hello: holder.IPCHello{Persistent: true},
		Runs:  &runs,
		Sessions: []termproto.SessionInfo{
			{SID: "a", State: termproto.SessionRunning, Attached: 2, Active: base.Add(-5 * time.Minute).Unix()},
			{SID: "b", State: termproto.SessionRunning, Active: base.Add(-1 * time.Minute).Unix()},
			// 已退出的会话不会被升级打断：它的附着数与活动时间都不能算数。
			{SID: "c", State: termproto.SessionExited, Attached: 5, Active: base.Unix()},
		},
	}
	w := sampleFromStatus(st)
	if !w.Known || !w.Persistent || w.Running != 2 || w.Attached != 1 || w.Runs != 2 {
		t.Fatalf("采样不对: %+v", w)
	}
	if !w.LastActive.Equal(base.Add(-1 * time.Minute)) {
		t.Fatalf("应取运行中会话里最近的一次交互，得到 %v", w.LastActive)
	}

	// 较旧的守护进程不报告模型命令数：按 0 算，而不是当成「无法确认」。
	old := sampleFromStatus(holder.IPCStatusReply{Sessions: []termproto.SessionInfo{{State: termproto.SessionRunning}}})
	if !old.Known || old.Runs != 0 || old.Running != 1 || old.Persistent {
		t.Fatalf("旧守护进程的采样不对: %+v", old)
	}
	if !old.LastActive.IsZero() {
		t.Fatalf("没有交互时间时不应编造一个: %v", old.LastActive)
	}
}

func TestDescribeSpan(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second:                      "30 秒",
		59*time.Second + 600*time.Millisecond: "1 分钟", // 先取整到秒：不会写成「60 秒」
		time.Minute:                           "1 分钟",
		10 * time.Minute:                      "10 分钟",
		90 * time.Second:                      "2 分钟", // 一分钟以上按分钟取整
		5*time.Minute + 20*time.Second:        "5 分钟",
		time.Hour:                             "1 小时",
		2 * time.Hour:                         "2 小时",
		time.Hour + 30*time.Minute:            "1 小时 30 分钟",
	} {
		if got := describeSpan(d); got != want {
			t.Errorf("describeSpan(%v) = %q，期望 %q", d, got, want)
		}
	}
}

func TestIdleRecheckInterval(t *testing.T) {
	var zero autoCheckTiming
	for idleFor, want := range map[time.Duration]time.Duration{
		10 * time.Minute: 5 * time.Minute,  // 默认值：每 5 分钟复查
		time.Minute:      30 * time.Second, // 太短的空闲时长也不要复查得过于频繁
		time.Second:      30 * time.Second,
		2 * time.Hour:    5 * time.Minute, // 再长也不超过 5 分钟：别让「刚好空闲了」的时机白白错过
		20 * time.Minute: 5 * time.Minute,
		8 * time.Minute:  4 * time.Minute,
	} {
		if got := zero.idleRecheck(idleFor); got != want {
			t.Errorf("idleRecheck(%v) = %v，期望 %v", idleFor, got, want)
		}
	}
	if got := (autoCheckTiming{IdleRecheck: 7 * time.Second}).idleRecheck(time.Hour); got != 7*time.Second {
		t.Errorf("显式给出的间隔应当优先（测试用）: %v", got)
	}
}

// ---------- 连续空闲与顺延的记账 ----------

func TestIdleTrackerNeedsConsecutiveIdleSamples(t *testing.T) {
	var tr idleTracker
	t0 := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	const gap = 15 * time.Minute

	if d := tr.observe(t0, true, gap); d != 0 {
		t.Fatalf("第一次空闲采样只是起点: %v", d)
	}
	if d := tr.observe(t0.Add(5*time.Minute), true, gap); d != 5*time.Minute {
		t.Fatalf("连续空闲应累计: %v", d)
	}
	if d := tr.observe(t0.Add(10*time.Minute), true, gap); d != 10*time.Minute {
		t.Fatalf("连续空闲应累计: %v", d)
	}
	// 中途一次不空闲：清零，之后从头算。
	if d := tr.observe(t0.Add(15*time.Minute), false, gap); d != 0 {
		t.Fatalf("不空闲时为 0: %v", d)
	}
	if d := tr.observe(t0.Add(20*time.Minute), true, gap); d != 0 {
		t.Fatalf("不空闲之后的第一次空闲采样是新的起点: %v", d)
	}
	if d := tr.observe(t0.Add(25*time.Minute), true, gap); d != 5*time.Minute {
		t.Fatalf("应从新的起点累计: %v", d)
	}
	// 两次采样隔得太久（中间发生过什么没有证据）：不能算连续。
	if d := tr.observe(t0.Add(25*time.Minute+gap+time.Second), true, gap); d != 0 {
		t.Fatalf("采样间隔超过上限应重新起算: %v", d)
	}
	// 正好等于上限还算连续。
	at := t0.Add(25*time.Minute + gap + time.Second)
	if d := tr.observe(at.Add(gap), true, gap); d != gap {
		t.Fatalf("间隔等于上限仍算连续: %v", d)
	}
	// 时钟被拨回去：同样不能算连续，也不能得出负数。
	if d := tr.observe(at, true, gap); d != 0 {
		t.Fatalf("时钟回拨应重新起算: %v", d)
	}
}

func TestIdleTrackerDeferralBookkeeping(t *testing.T) {
	var tr idleTracker
	t0 := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	const max = 48 * time.Hour

	if tr.expired("v2", t0, max) {
		t.Fatal("从未顺延过不可能已到期")
	}
	if first := tr.noteDeferred("v2", t0); !first.Equal(t0) {
		t.Fatalf("第一次顺延就是起点: %v", first)
	}
	// 之后再顺延，起点不变。
	if first := tr.noteDeferred("v2", t0.Add(time.Hour)); !first.Equal(t0) {
		t.Fatalf("同一个版本的起点不应后移: %v", first)
	}
	if tr.expired("v2", t0.Add(max-time.Second), max) {
		t.Fatal("没到期限不应到期")
	}
	if !tr.expired("v2", t0.Add(max), max) {
		t.Fatal("正好到期限就算到期")
	}
	// 换了版本：老的期限不适用于新版本，重新开始。
	if tr.expired("v3", t0.Add(10*max), max) {
		t.Fatal("没为这个版本顺延过，不能算到期")
	}
	if first := tr.noteDeferred("v3", t0.Add(10*max)); !first.Equal(t0.Add(10 * max)) {
		t.Fatalf("换了版本应重新计期: %v", first)
	}
	if tr.expired("v3", t0.Add(10*max+time.Hour), max) {
		t.Fatal("新版本刚开始等")
	}
	// 放行之后清掉记录。
	tr.clearDeferred()
	if tr.expired("v3", t0.Add(100*max), max) {
		t.Fatal("放行之后不应还留着期限")
	}
}

// ---------- 设置与同意文件 ----------

func TestAutoSettingsIdleDefaultsAndOverrides(t *testing.T) {
	off := false
	on := true
	cases := []struct {
		name     string
		cfg      AutoUpgradeConfig
		idle     bool
		idleFor  time.Duration
		maxDefer time.Duration
		problem  bool
	}{
		{"旧的同意文件（没有这几项）读出来是默认值", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent}, true, 10 * time.Minute, 7 * 24 * time.Hour, false},
		{"明说开启", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, Idle: &on}, true, 10 * time.Minute, 7 * 24 * time.Hour, false},
		{"明说关闭", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, Idle: &off}, false, 10 * time.Minute, 7 * 24 * time.Hour, false},
		{"自定义时长与期限", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, IdleMinutes: 30, MaxDeferDays: 3}, true, 30 * time.Minute, 3 * 24 * time.Hour, false},
		{"上限", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, IdleMinutes: 1440, MaxDeferDays: 90}, true, 24 * time.Hour, 90 * 24 * time.Hour, false},
		{"下限", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, IdleMinutes: 1, MaxDeferDays: 1}, true, time.Minute, 24 * time.Hour, false},
		{"空闲时长为负", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, IdleMinutes: -1}, true, 10 * time.Minute, 7 * 24 * time.Hour, true},
		{"空闲时长太大", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, IdleMinutes: 1441}, true, 10 * time.Minute, 7 * 24 * time.Hour, true},
		{"顺延天数为负", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, MaxDeferDays: -2}, true, 10 * time.Minute, 7 * 24 * time.Hour, true},
		{"顺延天数太大", AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, MaxDeferDays: 91}, true, 10 * time.Minute, 7 * 24 * time.Hour, true},
	}
	for _, c := range cases {
		s := c.cfg.Settings()
		if s.Idle != c.idle || s.IdleFor != c.idleFor || s.MaxDefer != c.maxDefer {
			t.Errorf("%s: idle=%v for=%v defer=%v，期望 idle=%v for=%v defer=%v", c.name, s.Idle, s.IdleFor, s.MaxDefer, c.idle, c.idleFor, c.maxDefer)
		}
		if (s.Problem != "") != c.problem {
			t.Errorf("%s: Problem = %q，期望有问题 = %v", c.name, s.Problem, c.problem)
		}
	}
}

func TestAutoUpgradeFileIdleFieldsRoundTripAndOldFilesStillRead(t *testing.T) {
	dir := t.TempDir()
	off := false

	// 旧版本程序写下的文件没有这几项：照样能读，读出来是默认（开启）。
	if err := os.WriteFile(AutoUpgradePath(dir), []byte(`{"mode":"silent","at":1,"window":"03:00-05:00"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, ok := ReadAutoUpgrade(dir)
	if !ok || cfg.Idle != nil || cfg.IdleMinutes != 0 || cfg.MaxDeferDays != 0 {
		t.Fatalf("旧文件应原样读出、没有空闲设置: ok=%v %+v", ok, cfg)
	}
	if s := cfg.Settings(); !s.Idle || s.Problem != "" {
		t.Fatalf("旧文件按默认处理（开启空闲判断）: %+v", s)
	}

	// 写下去再读回来：三项都保持原样，包括明确写下的 false。
	want := AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, Window: "01:00-02:00", Idle: &off}
	if err := WriteAutoUpgrade(dir, want); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadAutoUpgrade(dir)
	if !ok || got.Idle == nil || *got.Idle || got.Window != "01:00-02:00" {
		t.Fatalf("idle=false 应保持: ok=%v %+v", ok, got)
	}
	want = AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, IdleMinutes: 20, MaxDeferDays: 5}
	if err := WriteAutoUpgrade(dir, want); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadAutoUpgrade(dir); got.IdleMinutes != 20 || got.MaxDeferDays != 5 || got.Idle != nil {
		t.Fatalf("自定义值应保持，没有明说的 idle 仍是 nil: %+v", got)
	}

	// 不合规的数值写不进去；提示模式不能带空闲升级的设置。
	if err := WriteAutoUpgrade(dir, AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent, IdleMinutes: 5000}); err == nil {
		t.Fatal("空闲时长超出范围应被拒绝")
	}
	for _, bad := range []AutoUpgradeConfig{
		{Mode: termproto.AutoUpgradeNotify, Idle: &off},
		{Mode: termproto.AutoUpgradeNotify, IdleMinutes: 5},
		{Mode: termproto.AutoUpgradeNotify, MaxDeferDays: 2},
	} {
		if err := WriteAutoUpgrade(dir, bad); err == nil {
			t.Fatalf("提示模式不该带空闲升级的设置: %+v", bad)
		}
	}
}

// ---------- 静默升级里的空闲关卡 ----------

// scriptedWork 是按剧本回答「主机现在在忙什么」的假观察者，并数着自己被问了几次。
type scriptedWork struct {
	mu     sync.Mutex
	sample WorkSample
	calls  int
}

func (w *scriptedWork) probe(context.Context) WorkSample {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return w.sample
}

func (w *scriptedWork) set(s WorkSample) {
	w.mu.Lock()
	w.sample = s
	w.mu.Unlock()
}

func (w *scriptedWork) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}

// 主机空闲时的观察：守护进程在线、没有任何东西在动。
var idleHost = WorkSample{Known: true, Persistent: true}

// enableIdle 在当前设置上打开空闲判断，并接上假观察者；默认主机是空闲的。
// 要与时间段同时用时，先调 setWindow（它会重置设置），再调这个。
func (s *silentHarness) enableIdle(idleFor, maxDefer time.Duration) *scriptedWork {
	s.t.Helper()
	w := &scriptedWork{sample: idleHost}
	set := s.settings.Load().(AutoSettings)
	set.Idle, set.IdleFor, set.MaxDefer = true, idleFor, maxDefer
	s.setSettings(set)
	s.c.work = w.probe
	return w
}

func (s *silentHarness) advance(d time.Duration) { s.h.clock.Add(int64(d)) }

func (s *silentHarness) resetFrames() {
	s.mu.Lock()
	s.frames = nil
	s.mu.Unlock()
}

func TestSilentIdleWaitsForConsecutiveIdleBeforeAskingTheHub(t *testing.T) {
	s := newSilentHarness(t)
	w := s.enableIdle(10*time.Minute, 7*24*time.Hour)

	// 第 1 次采样：空闲，但只是观察的起点。不要批准、不下载、不运行新程序，也不占尝试预算。
	wait, exact := s.cycle()
	s.wantFrames("check")
	s.wantNeverRanAnything()
	if wait != 5*time.Minute || exact {
		t.Fatalf("等空闲时按复查间隔回来（10 分钟的默认值是 5 分钟）: wait=%v exact=%v", wait, exact)
	}
	if n := s.lastNote(); n.Install != autoInstallWaitingIdle || !strings.Contains(n.Detail, "连续空闲满 10 分钟") || !strings.Contains(n.Detail, upgradeTestVersion) {
		t.Fatalf("应说明在观察是否连续空闲，并带上版本: %+v", n)
	}
	if a := ReadAutoAttempts(s.dataDir); a.Count != 0 {
		t.Fatalf("顺延不是失败，不能占用尝试预算: %+v", a)
	}

	// 5 分钟后：仍然不够。
	s.advance(5 * time.Minute)
	s.cycle()
	s.wantFrames("check", "check")
	s.wantNeverRanAnything()

	// 10 分钟：连续空闲满了，放行并走完整条链路。
	s.advance(5 * time.Minute)
	s.cycle()
	s.wantFrames("check", "check", "check", "request", "status:downloading/", "status:handoff/")
	if len(s.h.calls()) != 1 {
		t.Fatalf("连续空闲满之后应当升级: %+v", s.h.calls())
	}
	if w.count() != 3 {
		t.Fatalf("每个周期各看一次主机，得到 %d 次", w.count())
	}
	if a := ReadAutoAttempts(s.dataDir); a.Count != 1 {
		t.Fatalf("真正升级时才记一次尝试: %+v", a)
	}
}

func TestSilentIdleABusySampleRestartsTheClock(t *testing.T) {
	s := newSilentHarness(t)
	w := s.enableIdle(10*time.Minute, 7*24*time.Hour)

	s.cycle() // t0 空闲：起点
	s.advance(5 * time.Minute)
	s.cycle() // t0+5 空闲：已 5 分钟

	// t0+10 有模型命令：清零，并且在记录里说清楚原因。
	w.set(WorkSample{Known: true, Persistent: true, Runs: 1})
	s.advance(5 * time.Minute)
	s.cycle()
	if n := s.lastNote(); n.Install != autoInstallWaitingIdle || !strings.Contains(n.Detail, "1 个模型命令正在运行") {
		t.Fatalf("应说明是模型命令挡着: %+v", n)
	}

	// 之后重新空闲：要从头再连续满 10 分钟，而不是接着上一轮算。
	w.set(idleHost)
	s.advance(5 * time.Minute)
	s.cycle() // t0+15：新的起点
	s.advance(5 * time.Minute)
	s.cycle() // t0+20：5 分钟
	s.wantNeverRanAnything()
	s.advance(5 * time.Minute)
	s.cycle() // t0+25：满 10 分钟
	s.wantFrames("check", "check", "check", "check", "check", "check", "request", "status:downloading/", "status:handoff/")
	if len(s.h.calls()) != 1 {
		t.Fatalf("应当在重新连续空闲满之后才升级: %+v", s.h.calls())
	}
}

func TestSilentIdleExplainsWhyTheHostIsNotIdle(t *testing.T) {
	cases := []struct {
		name   string
		sample WorkSample
		want   string
	}{
		{"同生共死的会话在运行", WorkSample{Known: true, Running: 2}, "2 个运行中的会话"},
		{"有人在看", WorkSample{Known: true, Persistent: true, Running: 1, Attached: 1}, "有人在看"},
		{"无法确认", WorkSample{Why: "会话守护进程连不上：dial failed"}, "无法确认这台主机是否空闲（会话守护进程连不上：dial failed）"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newSilentHarness(t)
			w := s.enableIdle(10*time.Minute, 7*24*time.Hour)
			w.set(c.sample)
			wait, _ := s.cycle()
			s.wantFrames("check") // 不空闲：没有向 Hub 要批准
			s.wantNeverRanAnything()
			if wait != 5*time.Minute {
				t.Fatalf("不空闲时按复查间隔回来: %v", wait)
			}
			n := s.lastNote()
			if n.Install != autoInstallWaitingIdle || !strings.Contains(n.Detail, c.want) || !strings.Contains(n.Detail, "最长顺延 7 天") {
				t.Fatalf("应说明原因与期限: %+v", n)
			}
			if a := ReadAutoAttempts(s.dataDir); a.Count != 0 {
				t.Fatalf("顺延不占尝试预算: %+v", a)
			}
		})
	}
}

func TestSilentIdleWaitingDoesNotFloodTheLog(t *testing.T) {
	s := newSilentHarness(t)
	w := s.enableIdle(10*time.Minute, 7*24*time.Hour)
	w.set(WorkSample{Known: true, Persistent: true, Attached: 1})
	var mu sync.Mutex
	var lines []string
	s.c.logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(lines) }

	// 同一个原因连着等了两天（每 5 分钟一轮）：检查结论与等待原因各只写一行，不是每轮两行。
	for i := 0; i < 12; i++ {
		s.cycle()
		s.advance(5 * time.Minute)
	}
	if n := count(); n != 2 {
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("同一个原因不该每轮都写日志，得到 %d 行: %q", n, lines)
	}

	// 原因变了才再写一行。
	w.set(WorkSample{Known: true, Persistent: true, Runs: 1})
	s.cycle()
	if n := count(); n != 3 {
		t.Fatalf("原因变了应当多一行，得到 %d 行", n)
	}
	mu.Lock()
	last := lines[len(lines)-1]
	mu.Unlock()
	if !strings.Contains(last, "模型命令") {
		t.Fatalf("新的一行应当说明新的原因: %q", last)
	}
}

func TestSilentIdleWithNoWayToLookAtTheHostIsNotIdle(t *testing.T) {
	s := newSilentHarness(t)
	s.enableIdle(10*time.Minute, 7*24*time.Hour)
	s.c.work = nil // 这个 Agent 没有接上观察者：读不清楚就落在不升级的一侧
	for i := 0; i < 4; i++ {
		s.cycle()
		s.advance(5 * time.Minute)
	}
	s.wantNeverRanAnything()
	if n := s.lastNote(); n.Install != autoInstallWaitingIdle || !strings.Contains(n.Detail, "无法确认") {
		t.Fatalf("没有观察者应当算无法确认: %+v", n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) != 0 {
		t.Fatalf("无法确认主机是否空闲时不该向 Hub 要批准: %+v", s.requests)
	}
}

func TestSilentIdleOffNeverLooksAtTheHost(t *testing.T) {
	s := newSilentHarness(t)
	s.c.work = func(context.Context) WorkSample {
		t.Error("关掉空闲判断之后，一次都不该去看主机")
		return WorkSample{}
	}
	// 设置里没有开空闲判断（零值 = 旧行为）：第一个周期就升级。
	s.cycle()
	s.wantFrames("check", "request", "status:downloading/", "status:handoff/")
	if len(s.h.calls()) != 1 {
		t.Fatal("没开空闲判断时应当照旧直接升级")
	}
}

func TestSilentIdleStreakDoesNotSurviveALongGap(t *testing.T) {
	s := newSilentHarness(t)
	s.enableIdle(10*time.Minute, 7*24*time.Hour)

	s.cycle() // t0 起点
	// 之后很久没有采样（例如时间段关着、Agent 没在检查）：中间发生过什么没有证据，不能把空档算成空闲。
	s.advance(40 * time.Minute)
	s.cycle()
	s.wantNeverRanAnything()
	s.advance(5 * time.Minute)
	s.cycle()
	s.wantNeverRanAnything()
	s.advance(5 * time.Minute)
	s.cycle() // 从空档之后的新起点算起满 10 分钟
	if len(s.h.calls()) != 1 {
		t.Fatalf("应当在空档之后重新连续空闲满才升级: %+v", s.h.calls())
	}
}

func TestSilentIdleGivesUpAfterTheMaxDeferAndNeverForces(t *testing.T) {
	s := newSilentHarness(t)
	w := s.enableIdle(10*time.Minute, 2*24*time.Hour)
	w.set(WorkSample{Known: true, Persistent: true, Running: 1, Attached: 1}) // 一直有人在看

	s.cycle()
	if n := s.lastNote(); n.Install != autoInstallWaitingIdle {
		t.Fatalf("还没到期限应继续等: %+v", n)
	}
	s.advance(24 * time.Hour)
	s.cycle()
	if n := s.lastNote(); n.Install != autoInstallWaitingIdle {
		t.Fatalf("才过一天应继续等: %+v", n)
	}
	seen := w.count()

	// 满 2 天：不再等，不再为它看主机，回到常规检查周期；提示怎么办，但绝不强行升级。
	s.advance(24 * time.Hour)
	wait, exact := s.cycle()
	if n := s.lastNote(); n.Install != autoInstallIdleExpired || !strings.Contains(n.Detail, "2 天") ||
		!strings.Contains(n.Detail, "不会强行升级") || !strings.Contains(n.Detail, "auto-upgrade enable --idle off") {
		t.Fatalf("到期后应说明不再等、不强行升级，并给出出路: %+v", n)
	}
	if wait != 6*time.Hour || exact {
		t.Fatalf("到期后回到常规检查周期: wait=%v exact=%v", wait, exact)
	}
	if w.count() != seen {
		t.Fatal("到期之后不该再为这个版本去看主机")
	}

	// 就算主机这时候空了，也不会再为这个版本静默升级（只提示）。
	w.set(idleHost)
	for i := 0; i < 5; i++ {
		s.advance(6 * time.Hour)
		s.cycle()
	}
	s.wantNeverRanAnything()
	s.mu.Lock()
	if len(s.requests) != 0 {
		t.Fatalf("到期之后不该再向 Hub 要批准: %+v", s.requests)
	}
	s.mu.Unlock()
	if w.count() != seen {
		t.Fatal("到期之后一直不该去看主机")
	}

	// 出了更新的版本：重新开始等，并且重新开始看主机。
	s.offer = func() termproto.AutoUpgradeOffer {
		return termproto.AutoUpgradeOffer{Status: termproto.AutoOfferAvailable, Version: "9.9.10"}
	}
	s.cycle()
	if n := s.lastNote(); n.Install != autoInstallWaitingIdle || !strings.Contains(n.Detail, "9.9.10") {
		t.Fatalf("新版本应重新开始等: %+v", n)
	}
	if w.count() == seen {
		t.Fatal("新版本应重新开始看主机")
	}
}

func TestSilentIdleAndTheWindowBothHaveToHold(t *testing.T) {
	s := newSilentHarness(t)
	s.setWindow("03:00-05:00", 2, 0)
	w := s.enableIdle(10*time.Minute, 7*24*time.Hour)

	// 时间段还没开始：先睡到时间段，期间不看主机（便宜的判断在前）。
	wait, exact := s.cycle()
	if wait != time.Hour || !exact || w.count() != 0 {
		t.Fatalf("时间段之外不应采样: wait=%v exact=%v 采样=%d", wait, exact, w.count())
	}
	if n := s.lastNote(); n.Install != autoInstallWaitingWindow {
		t.Fatalf("应说明在等时间段: %+v", n)
	}

	// 时间段开始了，但还要再观察到连续空闲。
	s.advance(time.Hour + 5*time.Second)
	s.cycle()
	if n := s.lastNote(); n.Install != autoInstallWaitingIdle || w.count() != 1 {
		t.Fatalf("进了时间段还要等空闲: %+v 采样=%d", n, w.count())
	}
	s.advance(5 * time.Minute)
	s.cycle()
	s.advance(5 * time.Minute)
	s.cycle()
	if len(s.h.calls()) != 1 {
		t.Fatalf("时间段与空闲都成立才升级: %+v", s.h.calls())
	}
}

func TestSilentIdleLeavesTheAttemptBudgetAloneUntilItReallyUpgrades(t *testing.T) {
	s := newSilentHarness(t)
	w := s.enableIdle(10*time.Minute, 7*24*time.Hour)
	w.set(WorkSample{Known: true, Persistent: true, Attached: 1})

	// 在忙的主机上等了很多轮：一次尝试都不能记（否则「同一个版本最多试两次」会被空等耗光）。
	for i := 0; i < 20; i++ {
		s.cycle()
		s.advance(5 * time.Minute)
	}
	if a := ReadAutoAttempts(s.dataDir); a.Count != 0 || a.Paused(upgradeTestVersion) {
		t.Fatalf("空等不应占用尝试预算: %+v", a)
	}
	s.wantNeverRanAnything()
}

// ---------- 对着真的守护进程采样 ----------

func newIdleTestHost(t *testing.T, persistent bool) *holder.Host {
	t.Helper()
	h, err := holder.NewHost(holder.HostOptions{
		Manager: holder.ManagerOptions{
			Spawner: &ptyhost.FakeSpawner{},
			Shell: func(rows, cols uint16) (ptyhost.Spec, error) {
				return ptyhost.Spec{Path: "/bin/fakeshell", Rows: rows, Cols: cols}, nil
			},
		},
		Version:    "9.9-test",
		Persistent: persistent,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.Start()
	t.Cleanup(func() { h.Close(false) })
	return h
}

func TestWorkSampleAgainstAnEmbeddedHost(t *testing.T) {
	h := newIdleTestHost(t, false)
	a := &Agent{src: &embeddedSource{host: h, version: "9.9-test"}}
	ctx := context.Background()

	w := a.workSample(ctx)
	if !w.Known || w.Persistent || w.Running != 0 || w.Runs != 0 {
		t.Fatalf("内嵌模式下还没有会话: %+v", w)
	}
	if w.busy(time.Now(), 10*time.Minute) != "" {
		t.Fatal("没有会话的内嵌主机应当空闲")
	}

	if _, err := h.Manager().Open("build", 24, 80); err != nil {
		t.Fatal(err)
	}
	w = a.workSample(ctx)
	if !w.Known || w.Persistent || w.Running != 1 {
		t.Fatalf("应看到运行中的会话: %+v", w)
	}
	if why := w.busy(time.Now(), 10*time.Minute); !strings.Contains(why, "1 个运行中的会话") {
		t.Fatalf("会话与 Agent 同生共死时，运行中的会话让主机不空闲: %q", why)
	}
}

func TestWorkSampleAgainstAnExternalHolderDoesNotSupersedeTheController(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的 AF_UNIX 行为由专门的实机验证覆盖")
	}
	dir, err := os.MkdirTemp("", "rmi")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	h := newIdleTestHost(t, true)
	path := holder.SocketPath(dir)
	ln, err := holder.Listen(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = holder.ServeListener(ctx, ln, h, nil) }()
	defer func() { cancel(); <-done }()

	src := &socketSource{path: path, version: "9.9-test"}
	a := &Agent{src: src}

	// 先让一个控制端连着（真实运行时它就是 Agent 到 Hub 的那条中继连接）。
	cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer ccancel()
	ctrl, err := src.Dial(cctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Conn.Close()

	w := a.workSample(context.Background())
	if !w.Known || !w.Persistent || w.Running != 0 {
		t.Fatalf("外置守护进程还没有会话: %+v", w)
	}
	if _, err := h.Manager().Open("repl", 24, 80); err != nil {
		t.Fatal(err)
	}
	w = a.workSample(context.Background())
	if !w.Known || !w.Persistent || w.Running != 1 || w.Attached != 0 {
		t.Fatalf("应看到一个没人在看的会话: %+v", w)
	}

	// 采样只是管理端身份：原来的控制端不能被踢掉。
	rctx, rcancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer rcancel()
	for {
		typ, data, err := ctrl.Conn.Read(rctx)
		if err != nil {
			break // 超时：没有被踢，符合预期
		}
		if typ == holder.MsgText && strings.Contains(string(data), holder.TIPCBye) {
			t.Fatalf("采样不应取代已有的控制端: %s", data)
		}
	}
}

func TestWorkSampleWhenTheHolderCannotBeReached(t *testing.T) {
	dir, err := os.MkdirTemp("", "rmi")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	a := &Agent{src: &socketSource{path: holder.SocketPath(dir), version: "9.9-test"}}
	w := a.workSample(context.Background())
	if w.Known || !strings.Contains(w.Why, "连不上") {
		t.Fatalf("连不上守护进程应当是无法确认: %+v", w)
	}
	if why := w.busy(time.Now(), time.Minute); !strings.Contains(why, "无法确认") {
		t.Fatalf("无法确认就是不空闲: %q", why)
	}

	// 来源不支持管理端连接（或还没有确定来源）：同样是无法确认，不会 panic。
	if w := (&Agent{}).workSample(context.Background()); w.Known {
		t.Fatalf("没有来源不可能确认: %+v", w)
	}
}

func TestOneLineCollapsesAndTruncatesErrors(t *testing.T) {
	if got := oneLine(errString("a\n  b\t c")); got != "a b c" {
		t.Fatalf("oneLine = %q", got)
	}
	long := oneLine(errString(strings.Repeat("长", 500)))
	if r := []rune(long); len(r) != 121 || !strings.HasSuffix(long, "…") {
		t.Fatalf("应截成 120 个字加省略号: %d %q", len(r), long)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
