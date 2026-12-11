package terminal

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「运行频率限额」小节里追加的两项（#385，用户在 Q325 选了 b）：GUI 唤醒「同一个工作流 24 小时内最多几次」（默认 20）与
// 自动续跑「同一个预设 24 小时内最多几次」（默认 3）。规矩与前四项一样：Hub 全局、刚解锁才能改、写审计、有上下限、
// 没有「不限」这一档、对下一次判断立刻生效。

func wakeResumeOf(m map[string]any) [2]any {
	return [2]any{m["gui_wake_daily_max"], m["auto_resume_max"]}
}

// ---------- REST：三态、视图、上下限、重启 ----------

func TestWakeResumeLimitsAreThreeStateAndShownInTheView(t *testing.T) {
	e := newTestEnv(t)
	hdr := e.admin()
	def := [2]any{float64(20), float64(3)}

	v := agentRunPrefsOf(t, e)
	if got := wakeResumeOf(v); got != [2]any{nil, nil} {
		t.Fatalf("没设置过两项都应是 null: %v", got)
	}
	if got := wakeResumeOf(subMap(t, v, "wake_resume_effective")); got != def {
		t.Fatalf("没设置过生效值应是 20 / 3: %v", got)
	}
	if got := wakeResumeOf(subMap(t, v, "wake_resume_defaults")); got != def {
		t.Fatalf("内置默认应是 20 / 3: %v", got)
	}

	// 只给一项：另一项和前四项都不动（三态里的「没写」）。
	res := putAgentRunLimits(t, e, hdr, map[string]any{"gui_wake_daily_max": 50})
	v = subMap(t, bodyMap(t, res, "prefs"), "agent_run")
	if got := wakeResumeOf(v); got != [2]any{float64(50), nil} {
		t.Fatalf("只应设置 GUI 唤醒每日次数: %v", got)
	}
	if got := wakeResumeOf(subMap(t, v, "wake_resume_effective")); got != [2]any{float64(50), float64(3)} {
		t.Fatalf("生效值应只有 GUI 唤醒变了: %v", got)
	}
	if got := wakeResumeOf(subMap(t, v, "wake_resume_defaults")); got != def {
		t.Fatalf("内置默认不随设置变化: %v", got)
	}
	if got := limitsOf(v); got != [4]any{nil, nil, nil, nil} {
		t.Fatalf("前四项不该被带动: %v", got)
	}

	putAgentRunLimits(t, e, hdr, map[string]any{"auto_resume_max": 7})
	v = agentRunPrefsOf(t, e)
	if got := wakeResumeOf(v); got != [2]any{float64(50), float64(7)} {
		t.Fatalf("两项各自保持: %v", got)
	}
	if got := wakeResumeOf(subMap(t, v, "wake_resume_effective")); got != [2]any{float64(50), float64(7)} {
		t.Fatalf("生效值: %v", got)
	}

	// 回执里写给智能体看的那四个数字不混进这两项（它们不是「智能体发起的运行」）。
	eff := subMap(t, v, "effective")
	for _, k := range []string{"gui_wake_daily_max", "auto_resume_max"} {
		if _, has := eff[k]; has {
			t.Fatalf("effective（回执里给智能体看的四个数字）不该带 %s: %v", k, eff)
		}
	}
	if got := limitsOf(eff); got != [4]any{float64(5), float64(20), float64(100), float64(120)} {
		t.Fatalf("四项的生效值不受影响: %v", got)
	}

	// null 恢复这一项的内置默认，另一项不动。
	putAgentRunLimits(t, e, hdr, map[string]any{"gui_wake_daily_max": nil})
	v = agentRunPrefsOf(t, e)
	if got := wakeResumeOf(v); got != [2]any{nil, float64(7)} {
		t.Fatalf("只应恢复 GUI 唤醒: %v", got)
	}
	if got := wakeResumeOf(subMap(t, v, "wake_resume_effective")); got != [2]any{float64(20), float64(7)} {
		t.Fatalf("恢复后 GUI 唤醒的生效值应回到 20: %v", got)
	}
	putAgentRunLimits(t, e, hdr, map[string]any{"auto_resume_max": nil})
	if got := wakeResumeOf(agentRunPrefsOf(t, e)); got != [2]any{nil, nil} {
		t.Fatalf("全部恢复默认: %v", got)
	}
}

func TestWakeResumeLimitsNeedUnlockAndRejectBadValues(t *testing.T) {
	e := newTestEnv(t)
	login := []string{"Authorization", humanAuth(testUser)}
	for _, body := range []map[string]any{{"gui_wake_daily_max": 30}, {"auto_resume_max": 5}} {
		if res := e.call("PUT", agentRunLimitsPath, body, login...); res.Status != http.StatusForbidden || res.str("code") != "unlock_required" {
			t.Fatalf("%v 没有解锁不应能修改: %d %s", body, res.Status, res.Raw)
		}
	}
	hdr := e.admin()
	// 越界与类型不对：整体拒绝；写明合法范围与字段名。
	for _, c := range []struct {
		key    string
		bad    []any
		bounds string
	}{
		{"gui_wake_daily_max", []any{0, -1, store.MaxGuiWakeDaily + 1, "20", 20.5, true}, "1~100"},
		{"auto_resume_max", []any{0, -1, store.MaxAutoResumeMax + 1, "3", 2.5, false}, "1~10"},
	} {
		for _, bad := range c.bad {
			res := e.call("PUT", agentRunLimitsPath, map[string]any{c.key: bad}, hdr...)
			if res.Status != http.StatusBadRequest || res.str("code") != "bad_prefs" {
				t.Fatalf("%s=%v 应 400 bad_prefs: %d %s", c.key, bad, res.Status, res.Raw)
			}
			if _, isNum := bad.(int); isNum && !strings.Contains(res.str("error"), c.bounds) {
				t.Fatalf("%s=%v：原因应写明合法范围 %s: %s", c.key, bad, c.bounds, res.Raw)
			}
		}
	}
	// 一项合法、一项不合法：整体不生效（合法的那项也不能写进去）。
	res := e.call("PUT", agentRunLimitsPath, map[string]any{"gui_wake_daily_max": 30, "auto_resume_max": 0}, hdr...)
	if res.Status != http.StatusBadRequest {
		t.Fatalf("一合法一不合法应整体拒绝: %d %s", res.Status, res.Raw)
	}
	if got := wakeResumeOf(agentRunPrefsOf(t, e)); got != [2]any{nil, nil} {
		t.Fatalf("被拒绝的修改不应生效: %v", got)
	}
	if n := len(e.auditEvents(EvAgentRunLimits)); n != 0 {
		t.Fatalf("被拒绝的修改不应写审计: %d", n)
	}
	// 「没有要修改的项」的提示里要点名这两项（否则只给这两项的人看不到它们存在）。
	res = e.call("PUT", agentRunLimitsPath, map[string]any{}, hdr...)
	if res.Status != http.StatusBadRequest || !strings.Contains(res.str("error"), "gui_wake_daily_max") || !strings.Contains(res.str("error"), "auto_resume_max") {
		t.Fatalf("空请求的提示应点名全部六项: %d %s", res.Status, res.Raw)
	}
}

func TestWakeResumeLimitBoundsAreExposedAndEnforced(t *testing.T) {
	e := newTestEnv(t)
	lim := subMap(t, prefsOf(t, e), "limits")
	for key, want := range map[string]int{
		"gui_wake_daily_min": store.MinGuiWakeDaily, "gui_wake_daily_max": store.MaxGuiWakeDaily,
		"auto_resume_count_min": store.MinAutoResumeMax, "auto_resume_count_max": store.MaxAutoResumeMax,
	} {
		if lim[key] != float64(want) {
			t.Errorf("limits.%s 应是 %d，得到 %v", key, want, lim[key])
		}
	}
	hdr := e.admin()
	for _, c := range []struct {
		body map[string]any
		ok   bool
	}{
		{map[string]any{"gui_wake_daily_max": store.MaxGuiWakeDaily}, true},
		{map[string]any{"gui_wake_daily_max": store.MaxGuiWakeDaily + 1}, false},
		{map[string]any{"gui_wake_daily_max": store.MinGuiWakeDaily}, true},
		{map[string]any{"gui_wake_daily_max": store.MinGuiWakeDaily - 1}, false},
		{map[string]any{"auto_resume_max": store.MaxAutoResumeMax}, true},
		{map[string]any{"auto_resume_max": store.MaxAutoResumeMax + 1}, false},
		{map[string]any{"auto_resume_max": store.MinAutoResumeMax}, true},
		{map[string]any{"auto_resume_max": store.MinAutoResumeMax - 1}, false},
	} {
		res := e.call("PUT", agentRunLimitsPath, c.body, hdr...)
		if (res.Status == http.StatusOK) != c.ok {
			t.Fatalf("%v：期望可保存=%v，得到 %d %s", c.body, c.ok, res.Status, res.Raw)
		}
	}
}

func TestWakeResumeLimitsSurviveHubRestartAndFallBackToTheBuiltInDefaults(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	if got := e.hub.guiWakeDailyLimit(ctx); got != 20 {
		t.Fatalf("没设置过 GUI 唤醒每日次数应是内置默认 20: %d", got)
	}
	if got := e.hub.autoResumeLimit(ctx); got != 3 {
		t.Fatalf("没设置过自动续跑次数应是内置默认 3: %d", got)
	}
	putAgentRunLimits(t, e, e.admin(), map[string]any{"gui_wake_daily_max": 33, "auto_resume_max": 6})

	// 模拟 Hub 重启：丢掉内存副本，必须从库里读回。
	e.hub.prefs.mu.Lock()
	e.hub.prefs.loaded, e.hub.prefs.v = false, store.TerminalPrefs{}
	e.hub.prefs.mu.Unlock()
	if got := e.hub.guiWakeDailyLimit(ctx); got != 33 {
		t.Fatalf("重启后 GUI 唤醒每日次数应仍是 33: %d", got)
	}
	if got := e.hub.autoResumeLimit(ctx); got != 6 {
		t.Fatalf("重启后自动续跑次数应仍是 6: %d", got)
	}
	if got := wakeResumeOf(agentRunPrefsOf(t, e)); got != [2]any{float64(33), float64(6)} {
		t.Fatalf("状态应从库里读回: %v", got)
	}
}

// ---------- GUI 唤醒：每日上限对下一次唤醒立刻生效 ----------

// seedGuiAttempts 给工作流 wf 种 n 次已经完成的尝试（开始与结束各一条），时间散在 30 分钟～24 小时之内，彼此隔得足够远。
func (g *guiFixture) seedGuiAttempts(t *testing.T, wf string, n int, prefix string) {
	t.Helper()
	now := g.env.clock.Now()
	for i := 0; i < n; i++ {
		at := now.Add(-30*time.Minute - time.Duration(i)*5*time.Minute)
		idem := fmt.Sprintf("%.4s%04d", prefix, i) // 审计里只留幂等键的前 8 个字符：前缀 4 位 + 序号 4 位才不会撞
		g.seedAudit(t, at, wf, "resume", "start", idem)
		g.seedAudit(t, at.Add(time.Second), wf, "resume", "end", idem, "outcome=sent")
	}
}

func TestGuiWakeDailyLimitFollowsTheSettingOnTheNextCall(t *testing.T) {
	g := newGuiFixture(t)
	hdr := g.env.admin()
	g.seedGuiAttempts(t, guiWF, 3, "seed")

	// 默认上限 20：已经 3 次，放行；这一次也算进去。
	g.mustRun(t, guiWF, "resume", false)
	count := g.gs.count()

	// 调到 4（已经 4 次）：下一次立刻被拦，预览也一样；拒绝信息写设置的数字；主机没有收到第二个请求。
	putAgentRunLimits(t, g.env, hdr, map[string]any{"gui_wake_daily_max": 4})
	g.env.clock.Advance(guiWakeMinInterval + time.Second)
	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeDaily, http.StatusTooManyRequests)
	if msg := err.(*wakeError).Message; !strings.Contains(msg, "已经 GUI 唤醒了 4 次") {
		t.Fatalf("拒绝信息应写设置的上限 4: %q", msg)
	}
	if pv := g.preview(guiWF, "resume"); pv.CanRun || len(pv.Issues) == 0 || pv.Issues[0].Code != guiCodeDaily {
		t.Fatalf("预览也该说达到每日上限: %+v", pv.Issues)
	}
	if g.gs.count() != count {
		t.Fatal("超过每日上限不该再碰主机")
	}

	// 调大立刻放行；调小到比已经用的还小也是拦（写新的数字）。
	putAgentRunLimits(t, g.env, hdr, map[string]any{"gui_wake_daily_max": 5})
	g.mustRun(t, guiWF, "resume", false)
	g.env.clock.Advance(guiWakeMinInterval + time.Second)
	putAgentRunLimits(t, g.env, hdr, map[string]any{"gui_wake_daily_max": 2})
	_, err = g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeDaily, http.StatusTooManyRequests)
	if msg := err.(*wakeError).Message; !strings.Contains(msg, "已经 GUI 唤醒了 2 次") {
		t.Fatalf("上限调到 2 之后的拒绝信息应写 2: %q", msg)
	}

	// 恢复默认 20：又可以了。
	putAgentRunLimits(t, g.env, hdr, map[string]any{"gui_wake_daily_max": nil})
	g.mustRun(t, guiWF, "resume", false)
}

// 回看的审计条数到了上限（每次尝试 2 条，500 条 ≈ 250 次尝试）：较早的次数可能被挤出范围，数不清就不动手，而不是悄悄少数。
// 恰好 499 条（没满）放行，恰好 500 条（满了）拒绝。
func TestGuiWakeLedgerFailsClosedWhenTheScanIsFull(t *testing.T) {
	setup := func(t *testing.T, otherRows int) *guiFixture {
		g := newGuiFixture(t)
		// 这个工作流较早的 3 次先写进去（编号最小，回看满了最先被挤出去的就是它们），再让别的工作流把回看范围灌到 otherRows 条。
		g.seedGuiAttempts(t, guiWF, 3, "mine")
		g.seedGuiAttempts(t, "wf-other", otherRows/2, "othr")
		if otherRows%2 == 1 {
			g.seedAudit(t, g.env.clock.Now().Add(-2*time.Hour), "wf-other", "resume", "start", "dangle01")
		}
		return g
	}

	t.Run("499 条没满：照常数，3 次 < 默认 20，放行", func(t *testing.T) {
		g := setup(t, guiAuditScan-1-6) // 3 次 = 6 条是这个工作流的
		g.mustRun(t, guiWF, "resume", false)
	})

	t.Run("500 条满了：数不清就不动手，也不碰主机，预览也这么说", func(t *testing.T) {
		g := setup(t, guiAuditScan-6)
		_, err := g.run(guiWF, "resume", false)
		wantGuiRefusal(t, err, guiCodeDaily, http.StatusTooManyRequests)
		if msg := err.(*wakeError).Message; !strings.Contains(msg, "回看上限") || !strings.Contains(msg, "数不清") {
			t.Fatalf("应说明是回看满了数不清: %q", msg)
		}
		if g.gs.count() != 0 {
			t.Fatal("数不清每日次数时不该碰主机")
		}
		if pv := g.preview(guiWF, "resume"); pv.CanRun || len(pv.Issues) == 0 || pv.Issues[0].Code != guiCodeDaily {
			t.Fatalf("预览也该拒绝: %+v", pv.Issues)
		}
	})

	t.Run("这个工作流的次数被挤出了回看范围：调小上限也绕不过去", func(t *testing.T) {
		g := setup(t, guiAuditScan+40) // 比 500 还多：它自己的 3 次已经被挤出范围
		putAgentRunLimits(t, g.env, g.env.admin(), map[string]any{"gui_wake_daily_max": 3})
		_, err := g.run(guiWF, "resume", false)
		wantGuiRefusal(t, err, guiCodeDaily, http.StatusTooManyRequests)
		if g.gs.count() != 0 {
			t.Fatal("不该碰主机")
		}
	})
}

// ---------- 自动续跑：上限对下一次判断立刻生效 ----------

func TestPlanAutoResumeHonoursTheEffectiveMax(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	started := func(n int) *store.GuardPresetState {
		ps := &store.GuardPresetState{}
		for i := 0; i < n; i++ {
			ps.AutoResumes = append(ps.AutoResumes, store.AutoResumeRecord{
				FromRun: fmt.Sprintf("f%d", i), RunID: fmt.Sprintf("r%d", i), State: store.AutoResumeStarted,
				StartedAt: now.Add(-time.Duration(20-i) * time.Minute * 30),
			})
		}
		return ps
	}
	plan := func(ps *store.GuardPresetState, maxRuns int) (store.AutoResumeRecord, bool) {
		return planAutoResume(ps, failedRec("manual-9", 3*time.Hour), retriableExit, now, nil, autoResumeOKDefault, maxRuns)
	}

	// 上限 1：还没续跑过 → 排期（第 1 次）；已经续跑 1 次 → 放弃，原因写明次数与上限，并告诉人去哪里调。
	if r, _ := plan(started(0), 1); r.State != store.AutoResumePending || r.Attempt != 1 {
		t.Fatalf("上限 1、还没续跑过应排期: %+v", r)
	}
	r, _ := plan(started(1), 1)
	if r.State != store.AutoResumeGaveUp || !strings.Contains(r.Why, "24 小时内已经自动续跑 1 次") ||
		!strings.Contains(r.Why, "上限 1 次") || !strings.Contains(r.Why, "可在设置里调") {
		t.Fatalf("上限 1、已续跑 1 次应放弃并写明次数、上限与去哪里调: %+v", r)
	}
	// 同样已续跑 2 次：上限 2 放弃，上限 3 排期（第 3 次）。
	if r, _ := plan(started(2), 2); r.State != store.AutoResumeGaveUp {
		t.Fatalf("上限 2、已续跑 2 次应放弃: %+v", r)
	}
	if r, _ := plan(started(2), 3); r.State != store.AutoResumePending || r.Attempt != 3 {
		t.Fatalf("上限 3、已续跑 2 次应排期（第 3 次）: %+v", r)
	}
	// 上限调小到比已经用的次数还小：照样放弃，原因里的次数是真实用掉的次数（不是上限）。
	r, _ = plan(started(5), 2)
	if r.State != store.AutoResumeGaveUp || !strings.Contains(r.Why, "已经自动续跑 5 次") || !strings.Contains(r.Why, "上限 2 次") {
		t.Fatalf("已续跑 5 次、上限 2 次：原因应两个数都写: %+v", r)
	}
	// 上限 10（最大）：续跑了 9 次还能排（第 10 次），续跑了 10 次才放弃。
	if r, _ := plan(started(9), store.MaxAutoResumeMax); r.State != store.AutoResumePending || r.Attempt != 10 {
		t.Fatalf("上限 10、已续跑 9 次应排期（第 10 次）: %+v", r)
	}
	if r, _ := plan(started(10), store.MaxAutoResumeMax); r.State != store.AutoResumeGaveUp {
		t.Fatalf("上限 10、已续跑 10 次应放弃: %+v", r)
	}
	// 没传（<= 0）按内置默认 3 处理：不会变成「一次都不续」，也不会变成「不限」。
	for _, zero := range []int{0, -1} {
		if r, _ := plan(started(2), zero); r.State != store.AutoResumePending || r.Attempt != 3 {
			t.Fatalf("上限 %d 应按默认 3：已续跑 2 次排期: %+v", zero, r)
		}
		if r, _ := plan(started(3), zero); r.State != store.AutoResumeGaveUp {
			t.Fatalf("上限 %d 应按默认 3：已续跑 3 次放弃: %+v", zero, r)
		}
	}
}

func TestAutoResumeBudgetWhyNamesBothNumbers(t *testing.T) {
	got := autoResumeBudgetWhy(10*time.Minute, 5, 4)
	for _, want := range []string{"24 小时内已经自动续跑 5 次", "达到上限", "上限 4 次", "可在设置里调", "连续跑满 10 分钟，就算成功"} {
		if !strings.Contains(got, want) {
			t.Errorf("原因里应有 %q: %s", want, got)
		}
	}
}

func TestAutoResumeViewShowsTheEffectiveMax(t *testing.T) {
	on := store.TerminalLauncher{ID: "p1", Name: "续聊", Run: &store.HeadlessRun{AutoResume: true}}
	for _, m := range []int{1, 3, 7, store.MaxAutoResumeMax} {
		if v := autoResumeViewOf(on, nil, failedRec("r", time.Minute), autoResumeOKDefault, m); v == nil || v.Max != m {
			t.Fatalf("视图里的「24 小时内最多几次」应是传进来的 %d: %+v", m, v)
		}
	}
}

// seedStartedResumes 给预设写 n 条「已经开跑」的自动续跑登记（都在 24 小时窗口之内，没有 Quick 标记，也没有认定成功）。
func seedStartedResumes(t *testing.T, f *execFixture, id string, n int) {
	t.Helper()
	now := f.env.clock.Now()
	if _, err := f.env.store.UpdateTerminalGuardState(context.Background(), now, func(d *store.GuardStateDoc) {
		ps := d.Preset(id)
		for i := 0; i < n; i++ {
			from := fmt.Sprintf("x%d", i+1)
			at := now.Add(-time.Duration(n-i) * time.Hour)
			ps.AutoResumes = append(ps.AutoResumes, store.AutoResumeRecord{
				FromRun: from, RunID: from + "-next", State: store.AutoResumeStarted, PlannedAt: at, StartedAt: at,
			})
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// 排期时还有名额，到点之前在设置里把上限调小到不够了：到点时按新的数字放弃（不是按排期那一刻的），并通知。
func TestAutoResumeLoweringTheMaxAfterSchedulingGivesUpAtDueTime(t *testing.T) {
	f, id := autoFixture(t, nil)
	ctx, g, clock := context.Background(), f.env.hub.guardian, f.env.clock
	var ev autoEvents
	f.env.hub.SetAutoResumeHook(ev.hook)
	seedStartedResumes(t, f, id, 2)

	f.failWith(autoRetriableErr)
	first, err := f.runAt(id)
	if err != nil {
		t.Fatal(err)
	}
	recs := f.waitAutoRecords(t, id, 3)
	r := recs[2]
	if r.FromRun != first.RunID || r.State != store.AutoResumePending || r.Attempt != 3 {
		t.Fatalf("默认上限 3、已续跑 2 次：应排期（第 3 次）: %+v", r)
	}

	putAgentRunLimits(t, f.env, f.adm, map[string]any{"auto_resume_max": 2})
	clock.Advance(r.Due.Sub(clock.Now()) + time.Second)
	g.autoResumeTick(ctx, clock.Now())

	last := f.autoPreset(t, id).AutoResumes[2]
	if last.State != store.AutoResumeGaveUp || !strings.Contains(last.Why, "24 小时内已经自动续跑 2 次") || !strings.Contains(last.Why, "上限 2 次") {
		t.Fatalf("到点时应按新的上限 2 放弃: %+v", last)
	}
	if f.sim.runCount() != 1 {
		t.Fatalf("放弃之后不该再续跑: %d", f.sim.runCount())
	}
	eventually(t, autoWait, "放弃通知", func() bool { return len(ev.list()) == 1 })
}

// 反过来：预算用完被放弃之后，在设置里把上限调大，下一次出事就又能排期（用的是新数字，次数接着算）。
func TestAutoResumeRaisingTheMaxLetsTheNextFailureBeScheduled(t *testing.T) {
	f, id := autoFixture(t, nil)
	seedStartedResumes(t, f, id, 3)

	f.failWith(autoRetriableErr)
	first, err := f.runAt(id)
	if err != nil {
		t.Fatal(err)
	}
	recs := f.waitAutoRecords(t, id, 4)
	if recs[3].FromRun != first.RunID || recs[3].State != store.AutoResumeGaveUp {
		t.Fatalf("默认上限 3、已续跑 3 次：应放弃: %+v", recs[3])
	}

	putAgentRunLimits(t, f.env, f.adm, map[string]any{"auto_resume_max": 4})
	second, err := f.runAt(id)
	if err != nil {
		t.Fatal(err)
	}
	recs = f.waitAutoRecords(t, id, 5)
	if r := recs[4]; r.FromRun != second.RunID || r.State != store.AutoResumePending || r.Attempt != 4 {
		t.Fatalf("上限调到 4 之后应排期（第 4 次）: %+v", r)
	}
	// 排期行里写的是新的上限：「第 4/4 次」。
	f.waitChat(t, "排期行写新的上限", func(x []string) bool { return chatHas(x, "第 4/4 次") })
}

// 启动页上显示的「24 小时内最多几次」与实际检查读的是同一个数。
func TestAutoResumeRunViewsShowTheEffectiveMax(t *testing.T) {
	f, id := autoFixture(t, nil)
	ctx, g := context.Background(), f.env.hub.guardian
	f.failWith(autoRetriableErr)
	if _, err := f.runAt(id); err != nil {
		t.Fatal(err)
	}
	f.waitAutoRecords(t, id, 1)

	maxOf := func() int {
		views, err := g.launcherRunViews(ctx, f.env.clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		v, ok := views[id]
		if !ok || v.Auto == nil {
			t.Fatalf("应有这个预设的运行现状: %+v", views)
		}
		return v.Auto.Max
	}
	if got := maxOf(); got != 3 {
		t.Fatalf("没设置过应显示默认 3: %d", got)
	}
	putAgentRunLimits(t, f.env, f.adm, map[string]any{"auto_resume_max": 6})
	if got := maxOf(); got != 6 {
		t.Fatalf("调到 6 之后应显示 6: %d", got)
	}
	putAgentRunLimits(t, f.env, f.adm, map[string]any{"auto_resume_max": nil})
	if got := maxOf(); got != 3 {
		t.Fatalf("恢复默认后应显示 3: %d", got)
	}
}

// 设置里把上限调到 5 之后真的续跑一次：运行记录末尾的标记、审计详情与聊天里的发起行写的都是「第 1/5 次」，不是内置默认的 3。
func TestAutoResumeLaunchedRunCarriesTheEffectiveMax(t *testing.T) {
	f, id := autoFixture(t, nil)
	ctx, g, clock := context.Background(), f.env.hub.guardian, f.env.clock
	putAgentRunLimits(t, f.env, f.adm, map[string]any{"auto_resume_max": 5})
	f.failWith(autoRetriableErr)

	first, err := f.runAt(id)
	if err != nil {
		t.Fatal(err)
	}
	r := f.waitAutoRecords(t, id, 1)[0]
	if r.FromRun != first.RunID || r.State != store.AutoResumePending || r.Attempt != 1 {
		t.Fatalf("应排期（第 1 次）: %+v", r)
	}
	f.waitChat(t, "排期行写新的上限", func(x []string) bool { return chatHas(x, "第 1/5 次") })

	f.completeWith(launcherResultOut)
	clock.Advance(r.Due.Sub(clock.Now()) + time.Second)
	g.autoResumeTick(ctx, clock.Now())
	eventually(t, autoWait, "假主机收到第二次运行", func() bool { return f.sim.runCount() == 2 })
	r = f.autoPreset(t, id).AutoResumes[0]
	if r.State != store.AutoResumeStarted || r.RunID == "" || r.Attempt != 1 {
		t.Fatalf("开跑后的登记不对: %+v", r)
	}

	second := f.dbRun(t, r.RunID)
	if !strings.HasSuffix(second.Description, "（自动续跑 1/5）") {
		t.Fatalf("运行记录末尾的标记应写新的上限 1/5: %q", second.Description)
	}
	f.waitChat(t, "发起行写新的上限", func(x []string) bool { return chatHas(x, "系统自动续跑了预设「续聊」（第 1/5 次") })

	var seen int
	for _, l := range f.audits(t) {
		if l.Event != EvLauncherAutoRun {
			continue
		}
		seen++
		if l.Detail != "preset="+id+" attempt=1/5" || l.RunID != second.RunID {
			t.Fatalf("审计详情应写新的上限 1/5: %+v", l)
		}
	}
	if seen != 1 {
		t.Fatalf("应有一条自动续跑审计: %d", seen)
	}
}
