package terminal

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「智能体发起的运行」的四项频率限额可以在界面里改（#385）：Hub 全局设置，改动需要刚刚解锁并写审计，
// 对下一次调用立刻生效；每项都有上下限，没有「不限」这一档。

const agentRunLimitsPath = "/api/v1/terminal/prefs/agent-run-limits"

// agentRunPrefsOf 取状态里的 prefs.agent_run。
func agentRunPrefsOf(t *testing.T, e *testEnv) map[string]any {
	t.Helper()
	m, _ := prefsOf(t, e)["agent_run"].(map[string]any)
	if m == nil {
		t.Fatalf("prefs 应带 agent_run: %v", prefsOf(t, e))
	}
	return m
}

func subMap(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	s, _ := m[key].(map[string]any)
	if s == nil {
		t.Fatalf("应带 %s: %v", key, m)
	}
	return s
}

func putAgentRunLimits(t *testing.T, e *testEnv, hdr []string, body map[string]any) apiResult {
	t.Helper()
	res := e.call("PUT", agentRunLimitsPath, body, hdr...)
	if res.Status != http.StatusOK {
		t.Fatalf("PUT %v: %d %s", body, res.Status, res.Raw)
	}
	return res
}

func limitsOf(m map[string]any) [4]any {
	return [4]any{m["max_concurrent"], m["max_per_hour"], m["max_per_day"], m["preset_gap_seconds"]}
}

// ---------- 纯函数：设置叠在内置默认之上 ----------

func TestAgentRunLimitsFromLayersSettingsOverDefaults(t *testing.T) {
	def := DefaultAgentRunLimits
	if got := agentRunLimitsFrom(store.TerminalPrefs{}); got != def {
		t.Fatalf("没设置过应是内置默认: %+v", got)
	}
	with := func(f func(*AgentRunLimits)) AgentRunLimits { l := def; f(&l); return l }
	cases := []struct {
		name string
		p    store.TerminalPrefs
		want AgentRunLimits
	}{
		{"只设同时进行", store.TerminalPrefs{AgentRunMaxConcurrent: store.IntPtr(2)}, with(func(l *AgentRunLimits) { l.MaxConcurrent = 2 })},
		{"只设每小时", store.TerminalPrefs{AgentRunMaxPerHour: store.IntPtr(7)}, with(func(l *AgentRunLimits) { l.MaxPerHour = 7 })},
		{"只设每天合计", store.TerminalPrefs{AgentRunMaxPerDay: store.IntPtr(250)}, with(func(l *AgentRunLimits) { l.MaxPerDay = 250 })},
		{"只设预设间隔（秒换成时长）", store.TerminalPrefs{AgentRunPresetGapSeconds: store.IntPtr(90)}, with(func(l *AgentRunLimits) { l.PresetGap = 90 * time.Second })},
		{"四项都设", store.TerminalPrefs{
			AgentRunMaxConcurrent: store.IntPtr(2), AgentRunMaxPerHour: store.IntPtr(7),
			AgentRunMaxPerDay: store.IntPtr(40), AgentRunPresetGapSeconds: store.IntPtr(600),
		}, AgentRunLimits{MaxConcurrent: 2, MaxPerHour: 7, MaxPerDay: 40, PresetGap: 10 * time.Minute}},
	}
	for _, c := range cases {
		if got := agentRunLimitsFrom(c.p); got != c.want {
			t.Errorf("%s: 得到 %+v，期望 %+v", c.name, got, c.want)
		}
	}
	// 别的偏好不影响它。
	if got := agentRunLimitsFrom(store.TerminalPrefs{FixedCols: 100, RecordDays: store.IntPtr(3), AgentAutoUpgrade: true}); got != def {
		t.Fatalf("别的偏好不该改动限额: %+v", got)
	}
}

// ---------- REST ----------

func TestAgentRunLimitsPrefNeedsUnlockAndRejectsBadValues(t *testing.T) {
	e := newTestEnv(t)
	login := []string{"Authorization", humanAuth(testUser)}
	if res := e.call("PUT", agentRunLimitsPath, map[string]any{"max_per_day": 150}, login...); res.Status != http.StatusForbidden || res.str("code") != "unlock_required" {
		t.Fatalf("没有解锁不应能修改: %d %s", res.Status, res.Raw)
	}
	if res := e.call("PUT", agentRunLimitsPath, map[string]any{"max_per_day": 150}); res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden {
		t.Fatalf("没有登录更不行: %d %s", res.Status, res.Raw)
	}
	hdr := e.admin()
	bad := []map[string]any{
		{},
		{"max_concurrent": 0},
		{"max_concurrent": -1},
		{"max_concurrent": store.MaxAgentRunConcurrent + 1},
		{"max_per_hour": 0},
		{"max_per_hour": store.MaxAgentRunPerHour + 1},
		{"max_per_day": 0},
		{"max_per_day": -100},
		{"max_per_day": store.MaxAgentRunPerDay + 1},
		{"preset_gap_seconds": 0},
		{"preset_gap_seconds": store.MinAgentRunPresetGapSeconds - 1},
		{"preset_gap_seconds": store.MaxAgentRunPresetGapSeconds + 1},
		{"max_concurrent": "5"},
		{"max_per_hour": 1.5},
		{"max_per_day": true},
		{"preset_gap_seconds": "abc"},
		{"gui_wake_daily_max": 0},
		{"gui_wake_daily_max": -20},
		{"gui_wake_daily_max": store.MaxGuiWakeDaily + 1},
		{"gui_wake_daily_max": "20"},
		{"auto_resume_max": 0},
		{"auto_resume_max": -3},
		{"auto_resume_max": store.MaxAutoResumeMax + 1},
		{"auto_resume_max": 2.5},
		// 一项合法、一项不合法：整体拒绝，合法的那项也不能生效。
		{"max_concurrent": 3, "max_per_day": 0},
		{"max_per_hour": 10, "preset_gap_seconds": 5},
		{"gui_wake_daily_max": 30, "auto_resume_max": 0},
		{"max_concurrent": 3, "auto_resume_max": store.MaxAutoResumeMax + 1},
	}
	for _, body := range bad {
		res := e.call("PUT", agentRunLimitsPath, body, hdr...)
		if res.Status != http.StatusBadRequest || res.str("code") != "bad_prefs" {
			t.Fatalf("%v 应 400 bad_prefs: %d %s", body, res.Status, res.Raw)
		}
		if strings.TrimSpace(res.str("error")) == "" {
			t.Fatalf("%v：拒绝要带一句话的原因: %s", body, res.Raw)
		}
	}
	// 错误信息写明合法范围 / 是哪个字段不对。
	res := e.call("PUT", agentRunLimitsPath, map[string]any{"max_concurrent": 99}, hdr...)
	if !strings.Contains(res.str("error"), "1~10") {
		t.Fatalf("越界的原因应写明合法范围 1~10: %s", res.Raw)
	}
	for _, key := range []string{"max_concurrent", "max_per_hour", "max_per_day", "preset_gap_seconds", "gui_wake_daily_max", "auto_resume_max"} {
		res = e.call("PUT", agentRunLimitsPath, map[string]any{key: "abc"}, hdr...)
		if res.Status != http.StatusBadRequest || !strings.Contains(res.str("error"), key) {
			t.Fatalf("%s 类型不对的原因应点名字段: %d %s", key, res.Status, res.Raw)
		}
	}

	v := agentRunPrefsOf(t, e)
	if got := limitsOf(v); got != [4]any{nil, nil, nil, nil} {
		t.Fatalf("被拒绝的修改不应生效: %v", got)
	}
	if n := len(e.auditEvents(EvAgentRunLimits)); n != 0 {
		t.Fatalf("被拒绝的修改不应写审计: %d", n)
	}
}

func TestAgentRunLimitsPrefIsThreeStateAuditedOnlyOnChangeAndRestorable(t *testing.T) {
	e := newTestEnv(t)
	hdr := e.admin()

	// 没设置过：覆盖值都是 null，生效值 = 内置默认。
	v := agentRunPrefsOf(t, e)
	if got := limitsOf(v); got != [4]any{nil, nil, nil, nil} {
		t.Fatalf("没设置过四项都应是 null: %v", got)
	}
	def := [4]any{float64(5), float64(20), float64(100), float64(120)}
	if got := limitsOf(subMap(t, v, "effective")); got != def {
		t.Fatalf("没设置过生效值应是 5 / 20 / 100 / 120 秒: %v", got)
	}
	if got := limitsOf(subMap(t, v, "defaults")); got != def {
		t.Fatalf("内置默认应是 5 / 20 / 100 / 120 秒: %v", got)
	}

	// 只给一项：别的项不动（三态里的「没写」）。
	res := putAgentRunLimits(t, e, hdr, map[string]any{"max_per_day": 150})
	pv := bodyMap(t, res, "prefs")
	v = subMap(t, pv, "agent_run")
	if got := limitsOf(v); got != [4]any{nil, nil, float64(150), nil} {
		t.Fatalf("只应设置每天合计: %v", got)
	}
	if got := limitsOf(subMap(t, v, "effective")); got != [4]any{float64(5), float64(20), float64(150), float64(120)} {
		t.Fatalf("生效值应只有每天合计变了: %v", got)
	}
	if got := limitsOf(subMap(t, v, "defaults")); got != def {
		t.Fatalf("内置默认不随设置变化: %v", got)
	}
	want := "max_concurrent=default max_per_hour=default max_per_day=150 preset_gap_seconds=default gui_wake_daily_max=default auto_resume_max=default"
	if d := auditDetails(e, EvAgentRunLimits); len(d) != 1 || d[0] != want {
		t.Fatalf("应写一条审计 %q: %v", want, d)
	}
	if l := e.auditEvents(EvAgentRunLimits); l[0].Actor == "" {
		t.Fatalf("审计要记是谁改的: %+v", l[0])
	}

	// 原样再提交一次：没有变化，不写审计。
	putAgentRunLimits(t, e, hdr, map[string]any{"max_per_day": 150})
	if n := len(e.auditEvents(EvAgentRunLimits)); n != 1 {
		t.Fatalf("没有变化不应再写审计: %d", n)
	}

	// 再改两项：之前设置的每天合计保持。
	putAgentRunLimits(t, e, hdr, map[string]any{"max_concurrent": 3, "preset_gap_seconds": 600})
	v = agentRunPrefsOf(t, e)
	if got := limitsOf(v); got != [4]any{float64(3), nil, float64(150), float64(600)} {
		t.Fatalf("三项应各自保持: %v", got)
	}
	if got := limitsOf(subMap(t, v, "effective")); got != [4]any{float64(3), float64(20), float64(150), float64(600)} {
		t.Fatalf("生效值: %v", got)
	}
	want = "max_concurrent=3 max_per_hour=default max_per_day=150 preset_gap_seconds=600 gui_wake_daily_max=default auto_resume_max=default"
	// 审计列表是新的在前：最新一条是这次的，第二条仍是上一次的。
	if d := auditDetails(e, EvAgentRunLimits); len(d) != 2 || d[0] != want ||
		d[1] != "max_concurrent=default max_per_hour=default max_per_day=150 preset_gap_seconds=default gui_wake_daily_max=default auto_resume_max=default" {
		t.Fatalf("应有两条审计，最新一条是 %q: %v", want, d)
	}

	// null = 恢复这一项的内置默认，别的项不动。
	putAgentRunLimits(t, e, hdr, map[string]any{"max_per_day": nil})
	v = agentRunPrefsOf(t, e)
	if got := limitsOf(v); got != [4]any{float64(3), nil, nil, float64(600)} {
		t.Fatalf("只应恢复每天合计: %v", got)
	}
	if got := limitsOf(subMap(t, v, "effective")); got != [4]any{float64(3), float64(20), float64(100), float64(600)} {
		t.Fatalf("恢复后生效值应回到默认 100: %v", got)
	}
	if n := len(e.auditEvents(EvAgentRunLimits)); n != 3 {
		t.Fatalf("恢复默认是一次变化，要写审计: %d", n)
	}

	// 全部恢复；再恢复一次没有变化，不写审计。
	allNull := map[string]any{"max_concurrent": nil, "max_per_hour": nil, "max_per_day": nil, "preset_gap_seconds": nil, "gui_wake_daily_max": nil, "auto_resume_max": nil}
	putAgentRunLimits(t, e, hdr, allNull)
	if got := limitsOf(agentRunPrefsOf(t, e)); got != [4]any{nil, nil, nil, nil} {
		t.Fatalf("全部恢复默认: %v", got)
	}
	if n := len(e.auditEvents(EvAgentRunLimits)); n != 4 {
		t.Fatalf("全部恢复要写审计: %d", n)
	}
	putAgentRunLimits(t, e, hdr, allNull)
	if n := len(e.auditEvents(EvAgentRunLimits)); n != 4 {
		t.Fatalf("已经是默认再恢复一次不应写审计: %d", n)
	}
}

// 四项里任何一项单独变化都要写审计（不能只在「某几项变了」时才写）：每项各用一个新环境，单独设置、原样重复、改成别的值、恢复默认。
func TestAgentRunLimitsAuditFiresForEachFieldAlone(t *testing.T) {
	others := func(key string, set string) string {
		parts := []string{}
		for _, k := range []string{"max_concurrent", "max_per_hour", "max_per_day", "preset_gap_seconds", "gui_wake_daily_max", "auto_resume_max"} {
			if k == key {
				parts = append(parts, k+"="+set)
			} else {
				parts = append(parts, k+"=default")
			}
		}
		return strings.Join(parts, " ")
	}
	cases := []struct {
		key           string
		first, second int
	}{
		{"max_concurrent", 3, 4},
		{"max_per_hour", 7, 8},
		{"max_per_day", 150, 160},
		{"preset_gap_seconds", 600, 900},
		{"gui_wake_daily_max", 30, 40},
		{"auto_resume_max", 5, 6},
	}
	for _, c := range cases {
		e := newTestEnv(t)
		hdr := e.admin()
		audits := func() int { return len(e.auditEvents(EvAgentRunLimits)) }

		putAgentRunLimits(t, e, hdr, map[string]any{c.key: c.first})
		if d := auditDetails(e, EvAgentRunLimits); audits() != 1 || d[0] != others(c.key, fmt.Sprint(c.first)) {
			t.Fatalf("%s：单独设置应写一条审计 %q: %v", c.key, others(c.key, fmt.Sprint(c.first)), d)
		}
		putAgentRunLimits(t, e, hdr, map[string]any{c.key: c.first})
		if audits() != 1 {
			t.Fatalf("%s：原样重复不应再写审计: %d", c.key, audits())
		}
		putAgentRunLimits(t, e, hdr, map[string]any{c.key: c.second})
		if d := auditDetails(e, EvAgentRunLimits); audits() != 2 || d[0] != others(c.key, fmt.Sprint(c.second)) {
			t.Fatalf("%s：改成别的值应再写一条 %q: %v", c.key, others(c.key, fmt.Sprint(c.second)), d)
		}
		putAgentRunLimits(t, e, hdr, map[string]any{c.key: nil})
		if d := auditDetails(e, EvAgentRunLimits); audits() != 3 || d[0] != others(c.key, "default") {
			t.Fatalf("%s：恢复默认应再写一条 %q: %v", c.key, others(c.key, "default"), d)
		}
	}
}

// 审计事件名是界面（审计页的白话说明）与文档共用的字面量：改了它，旧审计记录与说明都对不上。
func TestAgentRunLimitsAuditEventNameIsTheOneTheUIKnows(t *testing.T) {
	if EvAgentRunLimits != "agent_run_limits" {
		t.Fatalf("审计事件名应是 agent_run_limits（前端 format.ts 与 docs 都按它认）: %q", EvAgentRunLimits)
	}
}

// 没有守卫（没开终端功能）的 Hub 照样能给出内置默认数字：状态接口读它，不能因此崩溃。
func TestAgentRunLimitsViewWithoutGuardFallsBackToDefaults(t *testing.T) {
	want := DefaultAgentRunLimits.view()
	var nilHub *Hub
	if got := nilHub.AgentRunLimitsView(context.Background()); got != want {
		t.Fatalf("nil Hub 应给内置默认: %+v", got)
	}
	if got := (&Hub{}).AgentRunLimitsView(context.Background()); got != want {
		t.Fatalf("没有守卫的 Hub 应给内置默认: %+v", got)
	}
}

// 上下限随状态一起返回（界面据此校验输入）；值必须与 store 里真正用来校验的常量一致。
func TestAgentRunLimitsBoundsAreExposedToTheUI(t *testing.T) {
	e := newTestEnv(t)
	lim := subMap(t, prefsOf(t, e), "limits")
	for key, want := range map[string]int{
		"agent_run_concurrent_min": store.MinAgentRunConcurrent, "agent_run_concurrent_max": store.MaxAgentRunConcurrent,
		"agent_run_per_hour_min": store.MinAgentRunPerHour, "agent_run_per_hour_max": store.MaxAgentRunPerHour,
		"agent_run_per_day_min": store.MinAgentRunPerDay, "agent_run_per_day_max": store.MaxAgentRunPerDay,
		"agent_run_gap_seconds_min": store.MinAgentRunPresetGapSeconds, "agent_run_gap_seconds_max": store.MaxAgentRunPresetGapSeconds,
	} {
		if lim[key] != float64(want) {
			t.Errorf("limits.%s 应是 %d，得到 %v", key, want, lim[key])
		}
	}
	// 界面上限正好能存、再大一格不能存：暴露出去的范围与服务端校验同一份。
	hdr := e.admin()
	for _, c := range []struct {
		body map[string]any
		ok   bool
	}{
		{map[string]any{"max_concurrent": store.MaxAgentRunConcurrent}, true},
		{map[string]any{"max_concurrent": store.MaxAgentRunConcurrent + 1}, false},
		{map[string]any{"preset_gap_seconds": store.MinAgentRunPresetGapSeconds}, true},
		{map[string]any{"preset_gap_seconds": store.MinAgentRunPresetGapSeconds - 1}, false},
		{map[string]any{"max_per_hour": store.MaxAgentRunPerHour, "max_per_day": store.MaxAgentRunPerDay}, true},
	} {
		res := e.call("PUT", agentRunLimitsPath, c.body, hdr...)
		if (res.Status == http.StatusOK) != c.ok {
			t.Fatalf("%v：期望可保存=%v，得到 %d %s", c.body, c.ok, res.Status, res.Raw)
		}
	}
}

func TestAgentRunLimitsPrefSurvivesHubRestart(t *testing.T) {
	e := newTestEnv(t)
	hdr := e.admin()
	putAgentRunLimits(t, e, hdr, map[string]any{"max_concurrent": 2, "max_per_hour": 7, "max_per_day": 40, "preset_gap_seconds": 45})

	// 模拟 Hub 重启：丢掉内存副本，必须从库里读回。
	e.hub.prefs.mu.Lock()
	e.hub.prefs.loaded, e.hub.prefs.v = false, store.TerminalPrefs{}
	e.hub.prefs.mu.Unlock()

	want := AgentRunLimitsView{MaxConcurrent: 2, MaxPerHour: 7, MaxPerDay: 40, PresetGapSeconds: 45}
	if got := e.hub.AgentRunLimitsView(context.Background()); got != want {
		t.Fatalf("重启后护栏应仍是设置的值 %+v，得到 %+v", want, got)
	}
	if got := limitsOf(agentRunPrefsOf(t, e)); got != [4]any{float64(2), float64(7), float64(40), float64(45)} {
		t.Fatalf("状态应从库里读回: %v", got)
	}
}

// ---------- 对下一次调用立刻生效 ----------

func (fx *agentFx) putLimits(t *testing.T, body map[string]any) {
	t.Helper()
	putAgentRunLimits(t, fx.env, fx.adm, body)
}

// extraPresets 再造 n 个同项目的子会话预设（p-x1…），用来在同一个管理 Agent 名下多次运行而不被「同一预设的间隔」挡住。
func (fx *agentFx) extraPresets(t *testing.T, n int) []string {
	t.Helper()
	var ids []string
	for i := 1; i <= n; i++ {
		wf, id := fmt.Sprintf("wf-x%d", i), fmt.Sprintf("p-x%d", i)
		fx.place(t, wf, "/code/p")
		fx.saveLauncher(t, id, fmt.Sprintf("X-%d", i), map[string]any{"workflow_id": wf, "conversation_id": fmt.Sprintf("chat-x%d", i)})
		ids = append(ids, id)
	}
	return ids
}

func TestAgentRunLimitSettingsTakeEffectOnTheNextCall(t *testing.T) {
	now := time.Now()

	t.Run("每小时：调小立刻拦、调大立刻放、恢复默认回到 20", func(t *testing.T) {
		fx := newAgentFx(t)
		fx.completeWith("")
		extra := fx.extraPresets(t, 2)
		fx.putLimits(t, map[string]any{"max_per_hour": 1})
		if _, err := fx.run(fx.actor, "p-child"); err != nil {
			t.Fatalf("每小时 1 次：第一次应放行: %v", err)
		}
		e := wantAgentCode(t, errOf(fx.run(fx.actor, "p-child2")), "agent_run_hourly")
		if !strings.Contains(e.Message, "每小时最多 1 次") {
			t.Fatalf("拒绝信息应写设置的上限: %q", e.Message)
		}
		fx.putLimits(t, map[string]any{"max_per_hour": 2}) // 不重启：下一次调用就按新数字
		if _, err := fx.run(fx.actor, "p-child2"); err != nil {
			t.Fatalf("调到 2 次之后应立刻放行: %v", err)
		}
		e = wantAgentCode(t, errOf(fx.run(fx.actor, extra[0])), "agent_run_hourly")
		if !strings.Contains(e.Message, "每小时最多 2 次") {
			t.Fatalf("已经 2 次了，第三次应被拦并写 2 次: %q", e.Message)
		}
		fx.putLimits(t, map[string]any{"max_per_hour": nil}) // 恢复默认 20
		if _, err := fx.run(fx.actor, extra[0]); err != nil {
			t.Fatalf("恢复默认 20 次之后应放行: %v", err)
		}
	})

	t.Run("预设间隔：秒数换算正确，调大立刻拦、恢复默认是 2 分钟", func(t *testing.T) {
		fx := newAgentFx(t)
		fx.completeWith("")
		fx.putLimits(t, map[string]any{"preset_gap_seconds": 30})
		if _, err := fx.run(fx.actor, "p-child"); err != nil {
			t.Fatal(err)
		}
		e := wantAgentCode(t, errOf(fx.run(fx.actor, "p-child")), "agent_run_preset_gap")
		if !strings.Contains(e.Message, "至少隔 30 秒") {
			t.Fatalf("间隔应写 30 秒: %q", e.Message)
		}
		fx.putLimits(t, map[string]any{"preset_gap_seconds": 3600})
		e = wantAgentCode(t, errOf(fx.run(fx.actor, "p-child")), "agent_run_preset_gap")
		if !strings.Contains(e.Message, "至少隔 60 分钟") {
			t.Fatalf("间隔应写 60 分钟: %q", e.Message)
		}
		fx.putLimits(t, map[string]any{"preset_gap_seconds": nil})
		e = wantAgentCode(t, errOf(fx.run(fx.actor, "p-child")), "agent_run_preset_gap")
		if !strings.Contains(e.Message, "至少隔 2 分钟") {
			t.Fatalf("恢复默认应是 2 分钟: %q", e.Message)
		}
	})

	t.Run("同时在跑：只数调用方自己发起、此刻还在进行的", func(t *testing.T) {
		fx := newAgentFx(t)
		fx.completeWith("")
		act1 := fx.seedRun(t, launcherRunCaller, "launcher-x1", model.RunRunning, now.Add(-5*time.Minute), nil)
		act2 := fx.seedRun(t, launcherRunCaller, "launcher-x2", model.RunRunning, now.Add(-4*time.Minute), nil)
		fx.ledgerRow(t, "agent:7", now.Add(-3*time.Hour), "zz1", act1)
		fx.ledgerRow(t, "agent:7", now.Add(-3*time.Hour), "zz2", act2)
		fx.putLimits(t, map[string]any{"max_concurrent": 2})
		e := wantAgentCode(t, errOf(fx.run(fx.actor, "p-child")), "agent_run_concurrency")
		if !strings.Contains(e.Message, "同时最多 2 条") {
			t.Fatalf("应写设置的上限 2: %q", e.Message)
		}
		fx.putLimits(t, map[string]any{"max_concurrent": 3})
		if _, err := fx.run(fx.actor, "p-child"); err != nil {
			t.Fatalf("在跑 2 条、上限调到 3 之后应放行: %v", err)
		}
	})

	t.Run("每天合计：所有 Agent 加在一起", func(t *testing.T) {
		fx := newAgentFx(t)
		fx.completeWith("")
		for i := 0; i < 4; i++ { // 别的 Agent 的记录，早于一小时、在 24 小时之内
			fx.ledgerRow(t, "agent:99", now.Add(-time.Duration(2+i)*time.Hour), fmt.Sprintf("zz%d", i), "")
		}
		fx.putLimits(t, map[string]any{"max_per_day": 4})
		e := wantAgentCode(t, errOf(fx.run(fx.actor, "p-child")), "agent_run_daily_cap")
		if !strings.Contains(e.Message, "每天 4 次") {
			t.Fatalf("应写设置的上限 4: %q", e.Message)
		}
		if fx.sim.runCount() != 0 {
			t.Fatal("被熔断的请求不该到达主机")
		}
		fx.putLimits(t, map[string]any{"max_per_day": 5})
		if _, err := fx.run(fx.actor, "p-child"); err != nil {
			t.Fatalf("调到 5 之后应放行: %v", err)
		}
		e = wantAgentCode(t, errOf(fx.run(fx.actor, "p-child2")), "agent_run_daily_cap")
		if !strings.Contains(e.Message, "每天 5 次") {
			t.Fatalf("第 5 次成功之后第 6 次应被拦并写 5: %q", e.Message)
		}
		fx.putLimits(t, map[string]any{"max_per_day": nil}) // 恢复默认 100
		if _, err := fx.run(fx.actor, "p-child2"); err != nil {
			t.Fatalf("恢复默认 100 之后应放行: %v", err)
		}
	})
}

// 回执 / preset_run list 里写给智能体看的数字，与设置页的生效值、护栏实际用的是同一份。
func TestAgentRunLimitsViewFollowsSettingsEverywhere(t *testing.T) {
	fx := newAgentFx(t)
	ctx := context.Background()
	if got, want := fx.env.hub.AgentRunLimitsView(ctx), (AgentRunLimitsView{MaxConcurrent: 5, MaxPerHour: 20, MaxPerDay: 100, PresetGapSeconds: 120}); got != want {
		t.Fatalf("没设置过应是内置默认: %+v", got)
	}
	fx.putLimits(t, map[string]any{"max_concurrent": 2, "max_per_hour": 7, "max_per_day": 40, "preset_gap_seconds": 45})
	want := AgentRunLimitsView{MaxConcurrent: 2, MaxPerHour: 7, MaxPerDay: 40, PresetGapSeconds: 45}
	if got := fx.env.hub.AgentRunLimitsView(ctx); got != want {
		t.Fatalf("回执里的数字应跟着设置: %+v", got)
	}
	lim := fx.env.hub.guardian.agentRunLimits(ctx)
	if lim.view() != want || lim != (AgentRunLimits{MaxConcurrent: 2, MaxPerHour: 7, MaxPerDay: 40, PresetGap: 45 * time.Second}) {
		t.Fatalf("护栏实际用的数字应与回执一致: %+v", lim)
	}
	led, err := fx.env.hub.guardian.loadAgentLedger(ctx, fx.actor, time.Now())
	if err != nil || led.lim != lim {
		t.Fatalf("账本用的限额应与护栏一致: %v %+v", err, led)
	}
	eff := subMap(t, agentRunPrefsOf(t, fx.env), "effective")
	if got := limitsOf(eff); got != [4]any{float64(2), float64(7), float64(40), float64(45)} {
		t.Fatalf("设置页的生效值: %v", got)
	}
}

// 测试覆盖（agentLimits）优先于界面设置：只有测试会设它，既有的账本测试靠它构造「只限一项」的场景。
func TestAgentRunLimitsTestOverrideBeatsSettings(t *testing.T) {
	fx := newAgentFx(t)
	fx.putLimits(t, map[string]any{"max_per_hour": 9})
	fx.limits(AgentRunLimits{MaxPerHour: 1})
	if got := fx.env.hub.guardian.agentRunLimits(context.Background()); got != (AgentRunLimits{MaxPerHour: 1}) {
		t.Fatalf("测试覆盖应优先: %+v", got)
	}
	fx.limits(AgentRunLimits{})
	if got := fx.env.hub.guardian.agentRunLimits(context.Background()); got.MaxPerHour != 9 {
		t.Fatalf("去掉覆盖后应回到界面设置: %+v", got)
	}
}
