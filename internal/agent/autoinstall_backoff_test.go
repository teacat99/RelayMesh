package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 静默升级的失败退避（#359 第二期 B2）。要钉住的几件事：
//   - 配了 AutoFailureBackoff 的平台，同一个版本上一次尝试之后没隔够，就只检查、不请求、不下载，精确地睡到隔够为止；
//   - 顺延不是失败，不占「同一版本最多试两次」的预算；隔够之后照常再试，第二次失败照样被「已暂停」接住；
//   - 退避只认「同一个版本」的「最近一次」尝试；没配（0）的平台一切照旧；记录里的时间在未来时最多按一个完整的退避算；
//   - 顺序：已暂停优先于退避，退避优先于时间段；
//   - 退避这个状态写进检查结果文件之后读得回来（读不回来会被当成脏数据清掉）。

// badSignatureGrant 让每一次批准都带一个对不上的发布签名：下载之后验签失败，也就是「一次失败的尝试」。
func (s *silentHarness) badSignatureGrant() {
	s.grant = func(req termproto.AutoUpgradeRequest) (termproto.AutoUpgradeGrant, bool) {
		g := s.goodGrant(req)
		g.Sig = "rmsig1:0123456789abcdef:" + strings.Repeat("A", 86)
		return g, true
	}
}

func (s *silentHarness) clearFrames() {
	s.mu.Lock()
	s.frames = nil
	s.mu.Unlock()
}

func TestSilentUpgradeBacksOffAfterAFailedAttemptWithoutBurningTheBudget(t *testing.T) {
	s := newSilentHarness(t)
	s.h.cfg.AutoFailureBackoff = 6 * time.Hour
	s.badSignatureGrant()
	// 钟停在整秒、尝试也按这个钟记：隔多久就是多久，不受测试自己跑得快慢的影响。
	s.h.clock.Store(time.Date(2026, 7, 15, 12, 0, 0, 0, time.Local).UnixNano())
	s.h.cfg.AutoAttempted = func(version string) error {
		return RecordAutoAttempt(s.dataDir, version, time.Unix(0, s.h.clock.Load()))
	}

	s.cycle() // 第一次尝试：下载之后验签失败
	first := ReadAutoAttempts(s.dataDir)
	if first.Count != 1 || first.At != time.Unix(0, s.h.clock.Load()).Unix() {
		t.Fatalf("第一次尝试应记下次数与时间: %+v", first)
	}
	hits := s.h.hits.Load()
	s.wantNeverRanAnything()
	s.clearFrames()

	// 紧接着的周期：只检查，不再请求、不再下载；记录里说明原因与要等多久，并且精确地睡到隔够为止。
	wait, exact := s.cycle()
	s.wantFrames("check")
	if s.h.hits.Load() != hits {
		t.Fatal("退避期间不应再下载")
	}
	if n := s.lastNote(); n.Install != autoInstallBackoff ||
		!strings.Contains(n.Detail, upgradeTestVersion) || !strings.Contains(n.Detail, "没有成功") ||
		!strings.Contains(n.Detail, "要隔 6h0m0s 才再试，约 6h0m0s 后") || !strings.Contains(n.Detail, "不计入尝试次数") {
		t.Fatalf("应说明上一次没有成功、要隔多久、不占预算: %+v", n)
	}
	if wait != 6*time.Hour || !exact {
		t.Fatalf("应精确地睡到隔够: wait=%v exact=%v", wait, exact)
	}
	if a := ReadAutoAttempts(s.dataDir); a != first {
		t.Fatalf("顺延不能占用尝试预算: %+v → %+v", first, a)
	}
	s.wantNeverRanAnything()

	// 刚好隔够：照常再试一次——这是第二次，也是最后一次。
	s.h.clock.Add(int64(6 * time.Hour))
	s.clearFrames()
	s.cycle()
	s.wantFrames("check", "request", "status:downloading/", "status:failed/signature")
	if a := ReadAutoAttempts(s.dataDir); a.Count != 2 || !a.Paused(upgradeTestVersion) {
		t.Fatalf("隔够之后的第二次失败应记满: %+v", a)
	}

	// 记满之后由「已暂停」接手，不再退避也不再尝试。
	s.clearFrames()
	s.cycle()
	s.wantFrames("check")
	if n := s.lastNote(); n.Install != autoInstallPaused {
		t.Fatalf("记满之后应是已暂停: %+v", n)
	}
}

func TestSilentUpgradeBackoffOnlyAppliesToTheLastAttemptAtTheSameVersion(t *testing.T) {
	now := time.Date(2026, 7, 15, 12, 0, 0, 0, time.Local)
	same := func(at time.Time) AutoAttempts {
		return AutoAttempts{Version: upgradeTestVersion, Count: 1, At: at.Unix()}
	}
	for _, tc := range []struct {
		name    string
		backoff time.Duration
		rec     AutoAttempts
		wait    time.Duration // 0：不退避，应当发出请求
		exact   bool
		detail  []string // 退避时检查结果里的说明应包含的内容
	}{
		{"同一个版本刚试过", 6 * time.Hour, same(now.Add(-time.Hour)), 5 * time.Hour, true,
			[]string{upgradeTestVersion, "（2026-07-15 11:00:00）", "要隔 6h0m0s 才再试，约 5h0m0s 后"}},
		{"没有配置退避（0）", 0, same(now.Add(-time.Minute)), 0, false, nil},
		{"负数当作没有配置", -time.Hour, same(now.Add(-time.Minute)), 0, false, nil},
		{"记录的是另一个版本", 6 * time.Hour, AutoAttempts{Version: "9.9.8", Count: 1, At: now.Add(-time.Minute).Unix()}, 0, false, nil},
		{"记录里没有次数", 6 * time.Hour, AutoAttempts{Version: upgradeTestVersion, Count: 0, At: now.Unix()}, 0, false, nil},
		{"刚好隔够", 6 * time.Hour, same(now.Add(-6 * time.Hour)), 0, false, nil},
		{"差一秒隔够", 6 * time.Hour, same(now.Add(-6*time.Hour + time.Second)), time.Second, true,
			[]string{"要隔 6h0m0s 才再试，约 1s 后"}},
		{"记录的时间在未来（时钟被拨回过）：最多按一个完整的退避算", 6 * time.Hour, same(now.Add(48 * time.Hour)), 6 * time.Hour, true,
			[]string{"要隔 6h0m0s 才再试，约 6h0m0s 后"}},
		{"还要等得比检查周期还久：先回来刷新检查", 12 * time.Hour, same(now.Add(-time.Hour)), 6 * time.Hour, false,
			[]string{"要隔 12h0m0s 才再试，约 11h0m0s 后"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSilentHarness(t)
			s.h.clock.Store(now.UnixNano())
			s.h.cfg.AutoFailureBackoff = tc.backoff
			s.h.cfg.AutoAttempts = func() AutoAttempts { return tc.rec }
			wait, exact := s.cycle()
			if tc.wait == 0 {
				s.wantFrames("check", "request", "status:downloading/", "status:handoff/")
				if n := s.lastNote(); n.Install == autoInstallBackoff {
					t.Fatalf("不该退避: %+v", n)
				}
				return
			}
			s.wantFrames("check")
			s.wantNeverRanAnything()
			n := s.lastNote()
			if n.Install != autoInstallBackoff {
				t.Fatalf("应当退避: %+v", n)
			}
			for _, want := range tc.detail {
				if !strings.Contains(n.Detail, want) {
					t.Fatalf("说明里应有 %q: %q", want, n.Detail)
				}
			}
			if wait != tc.wait || exact != tc.exact {
				t.Fatalf("睡多久不对: wait=%v exact=%v，期望 %v exact=%v", wait, exact, tc.wait, tc.exact)
			}
		})
	}
}

func TestSilentUpgradePausedComesBeforeBackoffAndBackoffComesBeforeTheWindow(t *testing.T) {
	// 已记满：即使还在退避期里，也是「已暂停」——它给出路（出现新版本、重新 enable），退避只是个等待。
	s := newSilentHarness(t)
	s.h.cfg.AutoFailureBackoff = 6 * time.Hour
	s.h.cfg.AutoAttempts = func() AutoAttempts {
		return AutoAttempts{Version: upgradeTestVersion, Count: maxAutoAttempts, At: s.h.clock.Load() / int64(time.Second)}
	}
	s.cycle()
	if n := s.lastNote(); n.Install != autoInstallPaused {
		t.Fatalf("记满了应是已暂停，而不是退避: %+v", n)
	}

	// 退避期里碰上时间段还没开：先说退避——「同一个时间段里不连环重试」，下一次尝试要落在隔够之后的第一个允许时间。
	s = newSilentHarness(t)
	s.setWindow("03:00-05:00", 2, 0) // 现在 02:00，一小时后开
	s.h.cfg.AutoFailureBackoff = 6 * time.Hour
	s.h.cfg.AutoAttempts = func() AutoAttempts {
		return AutoAttempts{Version: upgradeTestVersion, Count: 1, At: s.h.clock.Load()/int64(time.Second) - 3600}
	}
	wait, exact := s.cycle()
	s.wantFrames("check")
	if n := s.lastNote(); n.Install != autoInstallBackoff {
		t.Fatalf("退避期里应先说退避: %+v", n)
	}
	if wait != 5*time.Hour || !exact {
		t.Fatalf("应睡到隔够（5 小时），而不是睡到时间段开始（1 小时）: wait=%v exact=%v", wait, exact)
	}
}

// 看护此刻接不了升级器的活（用户态看护的就绪检查，见 cli 包）：与「主机在关机」一样是顺延——
// 不向 Hub 要批准、不记尝试、不下载，所以不占「同一版本最多试两次」的预算；看护恢复之后照常走完整条链路。
func TestSilentUpgradeDefersWhileTheSupervisorCannotTakeTheJobWithoutBurningTheBudget(t *testing.T) {
	s := newSilentHarness(t)
	ready := false
	s.h.cfg.HostBusy = func(context.Context) (HostSignal, bool) {
		if !ready {
			return HostSignal{Kind: HostSupervisorNotReady, Detail: "看护此刻接不了升级器的活（看护没有在运行）"}, true
		}
		return HostSignal{}, false
	}
	for i := 0; i < 3; i++ { // 三次已经超过「同一版本最多试两次」
		wait, exact := s.cycle()
		if wait != 15*time.Minute || exact {
			t.Fatalf("第 %d 次：顺延应按重试间隔再来: %v exact=%v", i, wait, exact)
		}
	}
	s.wantFrames("check", "check", "check")
	if n := s.lastNote(); n.Install != autoInstallHostBusy || !strings.Contains(n.Detail, "看护此刻接不了升级器的活") || !strings.Contains(n.Detail, "不计入尝试次数") {
		t.Fatalf("检查结果应记着顺延及原因: %+v", n)
	}
	if a := ReadAutoAttempts(s.dataDir); a.Count != 0 || a.Unreadable {
		t.Fatalf("顺延不能占用尝试预算: %+v", a)
	}
	s.wantNeverRanAnything()

	ready = true
	s.cycle()
	s.wantFrames("check", "check", "check", "check", "request", "status:downloading/", "status:handoff/")
	if a := ReadAutoAttempts(s.dataDir); a.Count != 1 {
		t.Fatalf("看护恢复之后才记第一次尝试: %+v", a)
	}
}

func TestAutoCheckNoteKeepsTheBackoffInstallState(t *testing.T) {
	if !knownAutoInstall(autoInstallBackoff) {
		t.Fatal("backoff 必须是认识的静默升级状态，否则读回来时会被当成脏数据清掉")
	}
	dir := t.TempDir()
	n := AutoCheckNote{
		Status: termproto.AutoOfferAvailable, Latest: upgradeTestVersion, Current: "1.0.0", At: time.Now().Unix(),
		Install: autoInstallBackoff, Detail: "上一次升级尝试没有成功，要隔 6h0m0s 才再试",
	}
	if err := WriteAutoCheckNote(dir, n); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadAutoCheckNote(dir)
	if !ok || got.Install != autoInstallBackoff || got.Detail != n.Detail {
		t.Fatalf("读回的检查结果丢了退避状态: %+v ok=%v", got, ok)
	}
}
