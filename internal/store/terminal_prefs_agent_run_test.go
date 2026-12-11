package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「智能体发起的运行」的四项频率限额（#385）：全是可空整数——nil = 没在界面里设置过、用内置默认；
// 每项都有下限（至少 1）与上限，没有「不限」这一档。

// agentRunField 描述四项限额之一：取值范围、内置默认、在 TerminalPrefs 里的读写口与 JSON 键。
type agentRunField struct {
	name          string
	key           string
	min, max, def int
	get           func(TerminalPrefs) *int
	set           func(*TerminalPrefs, *int)
}

func agentRunFields() []agentRunField {
	return []agentRunField{
		{"同时进行", "agent_run_max_concurrent", MinAgentRunConcurrent, MaxAgentRunConcurrent, DefaultAgentRunConcurrent,
			func(p TerminalPrefs) *int { return p.AgentRunMaxConcurrent }, func(p *TerminalPrefs, v *int) { p.AgentRunMaxConcurrent = v }},
		{"每小时", "agent_run_max_per_hour", MinAgentRunPerHour, MaxAgentRunPerHour, DefaultAgentRunPerHour,
			func(p TerminalPrefs) *int { return p.AgentRunMaxPerHour }, func(p *TerminalPrefs, v *int) { p.AgentRunMaxPerHour = v }},
		{"每天合计", "agent_run_max_per_day", MinAgentRunPerDay, MaxAgentRunPerDay, DefaultAgentRunPerDay,
			func(p TerminalPrefs) *int { return p.AgentRunMaxPerDay }, func(p *TerminalPrefs, v *int) { p.AgentRunMaxPerDay = v }},
		{"预设间隔", "agent_run_preset_gap_seconds", MinAgentRunPresetGapSeconds, MaxAgentRunPresetGapSeconds, DefaultAgentRunPresetGapSeconds,
			func(p TerminalPrefs) *int { return p.AgentRunPresetGapSeconds }, func(p *TerminalPrefs, v *int) { p.AgentRunPresetGapSeconds = v }},
		// 同一小节里追加的两项（Q325 选 b）：规矩与前四项完全一样，所以放进同一张表，下面所有逐项检查自动覆盖它们。
		{"GUI 唤醒每日次数", "gui_wake_daily_max", MinGuiWakeDaily, MaxGuiWakeDaily, DefaultGuiWakeDaily,
			func(p TerminalPrefs) *int { return p.GuiWakeDailyMax }, func(p *TerminalPrefs, v *int) { p.GuiWakeDailyMax = v }},
		{"自动续跑次数", "auto_resume_max", MinAutoResumeMax, MaxAutoResumeMax, DefaultAutoResumeMax,
			func(p TerminalPrefs) *int { return p.AutoResumeMax }, func(p *TerminalPrefs, v *int) { p.AutoResumeMax = v }},
	}
}

func TestAgentRunLimitBoundsHaveNoUnlimitedAndDefaultsFitInside(t *testing.T) {
	for _, f := range agentRunFields() {
		if f.min < 1 {
			t.Errorf("%s：下限必须至少是 1（没有「不限」这一档），得到 %d", f.name, f.min)
		}
		if !(f.min < f.max) {
			t.Errorf("%s：上限应大于下限: %d~%d", f.name, f.min, f.max)
		}
		if f.def < f.min || f.def > f.max {
			t.Errorf("%s：内置默认 %d 必须落在 %d~%d 之内（否则「恢复默认」会得到一个界面不让填的值）", f.name, f.def, f.min, f.max)
		}
	}
}

// 数字本身写死在这里：设置页的说明、docs（README / terminal-operations §8.12 / credentials-and-permissions）、CHANGELOG 与方案卡 Q325 写的都是这几个数。
// 上面那条用常量自己检查自己，常量被改了它照样过；这一条把它们钉住——要改数字，就得同时改这里、文档与前端兜底。
func TestAgentRunLimitBoundsAreTheDocumentedNumbers(t *testing.T) {
	documented := map[string][3]int{ // 下限、上限、内置默认
		"agent_run_max_concurrent":     {1, 10, 5},
		"agent_run_max_per_hour":       {1, 60, 20},
		"agent_run_max_per_day":        {1, 300, 100},
		"agent_run_preset_gap_seconds": {30, 3600, 120},
		"gui_wake_daily_max":           {1, 100, 20}, // Q325 选 b 追加：此前写死的 20 次
		"auto_resume_max":              {1, 10, 3},   // Q325 选 b 追加：此前写死的 3 次
	}
	fields := agentRunFields()
	if len(fields) != len(documented) {
		t.Fatalf("字段数应是 %d，得到 %d", len(documented), len(fields))
	}
	for _, f := range fields {
		w, ok := documented[f.key]
		if !ok {
			t.Fatalf("%s 不在文档记载的六项里", f.key)
		}
		if f.min != w[0] || f.max != w[1] || f.def != w[2] {
			t.Errorf("%s：下限 %d 上限 %d 默认 %d，文档记载的是 %d / %d / %d", f.name, f.min, f.max, f.def, w[0], w[1], w[2])
		}
	}
}

func TestTerminalPrefsAgentRunFieldsDefaultToUnsetAndRoundTrip(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	got, err := st.GetTerminalPrefs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range agentRunFields() {
		if f.get(got) != nil {
			t.Fatalf("%s：从未设置时应是 nil（用内置默认）: %v", f.name, *f.get(got))
		}
	}

	// 一次设置四项，读回的值逐项相同，且互不串位（四个值各不相同）。
	want := map[string]int{}
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		for i, f := range agentRunFields() {
			v := f.min + i
			want[f.key] = v
			f.set(p, IntPtr(v))
		}
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalPrefs(ctx)
	for _, f := range agentRunFields() {
		if v := f.get(got); v == nil || *v != want[f.key] {
			t.Fatalf("%s：应读回 %d，得到 %v", f.name, want[f.key], v)
		}
	}

	// 逐项改回 nil = 恢复默认；别的项不受影响。
	fields := agentRunFields()
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { fields[1].set(p, nil) }); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalPrefs(ctx)
	for i, f := range fields {
		v := f.get(got)
		if i == 1 {
			if v != nil {
				t.Fatalf("%s：恢复默认后应是 nil: %v", f.name, *v)
			}
			continue
		}
		if v == nil || *v != want[f.key] {
			t.Fatalf("%s：恢复别的项不应影响它: %v", f.name, v)
		}
	}
}

func TestTerminalPrefsAgentRunFieldsDoNotDisturbOtherPrefsAndViceVersa(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		p.FixedCols, p.RecordMaxLines, p.RecordDays, p.RunDays = 120, 20000, IntPtr(30), IntPtr(9)
		p.RecordEncrypt, p.AgentAutoUpgrade = BoolPtr(true), true
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		p.AgentRunMaxPerDay = IntPtr(150)
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetTerminalPrefs(ctx)
	if got.FixedCols != 120 || got.RecordMaxLines != 20000 || got.RecordDays == nil || *got.RecordDays != 30 ||
		got.RunDays == nil || *got.RunDays != 9 || got.RecordEncrypt == nil || !*got.RecordEncrypt || !got.AgentAutoUpgrade ||
		got.AgentRunMaxPerDay == nil || *got.AgentRunMaxPerDay != 150 {
		t.Fatalf("两类设置互不覆盖: %+v", got)
	}
	// 反过来：改别的设置不能把四项限额冲掉。
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.RecordDays, p.FixedCols = IntPtr(5), 0 }); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalPrefs(ctx)
	if got.AgentRunMaxPerDay == nil || *got.AgentRunMaxPerDay != 150 {
		t.Fatalf("改别的设置不应冲掉智能体运行的限额: %+v", got)
	}
}

func TestTerminalPrefsAgentRunValidation(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	keep := map[string]int{}
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		for _, f := range agentRunFields() {
			keep[f.key] = f.def
			f.set(p, IntPtr(f.def))
		}
	}); err != nil {
		t.Fatal(err)
	}

	for _, f := range agentRunFields() {
		for name, v := range map[string]int{
			"为 0（没有「不限」这一档）": 0,
			"为负":             -1,
			"低于下限":           f.min - 1,
			"高于上限":           f.max + 1,
		} {
			_, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { f.set(p, IntPtr(v)) })
			if !errors.Is(err, ErrInvalidTerminalPrefs) {
				t.Fatalf("%s %s（%d）应被拒绝，得到 %v", f.name, name, v, err)
			}
			// 错误信息面向用户：写明合法范围。
			if !strings.Contains(err.Error(), strconv.Itoa(f.min)+"~"+strconv.Itoa(f.max)) {
				t.Fatalf("%s %s：错误信息应写明合法范围 %d~%d: %v", f.name, name, f.min, f.max, err)
			}
		}
		// 边界值与默认值都合法。
		for _, v := range []int{f.min, f.def, f.max} {
			if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { f.set(p, IntPtr(v)) }); err != nil {
				t.Fatalf("%s：%d 应合法: %v", f.name, v, err)
			}
		}
		// 合法性检查之后把它放回默认，不影响后面的字段。
		if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { f.set(p, IntPtr(f.def)) }); err != nil {
			t.Fatal(err)
		}
	}

	// 一项合法、一项不合法：整体拒绝，合法的那项也不能写进去。
	fields := agentRunFields()
	_, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		fields[0].set(p, IntPtr(fields[0].min))
		fields[2].set(p, IntPtr(0))
	})
	if !errors.Is(err, ErrInvalidTerminalPrefs) {
		t.Fatalf("一合法一不合法应整体拒绝: %v", err)
	}
	got, _ := st.GetTerminalPrefs(ctx)
	for _, f := range fields {
		if v := f.get(got); v == nil || *v != keep[f.key] {
			t.Fatalf("%s：被拒绝的修改不应改动已保存的值: %v", f.name, v)
		}
	}
}

func TestDecodeTerminalPrefsDropsOutOfRangeAgentRunLimitsToUnset(t *testing.T) {
	f := agentRunFields()
	type want struct{ concurrent, perHour, perDay, gap *int }
	cases := map[string]struct {
		raw string
		w   want
	}{
		"合法值原样保留": {`{"agent_run_max_concurrent":5,"agent_run_max_per_hour":20,"agent_run_max_per_day":100,"agent_run_preset_gap_seconds":120}`,
			want{IntPtr(5), IntPtr(20), IntPtr(100), IntPtr(120)}},
		"边界值合法": {`{"agent_run_max_concurrent":1,"agent_run_max_per_hour":60,"agent_run_max_per_day":300,"agent_run_preset_gap_seconds":30}`,
			want{IntPtr(1), IntPtr(60), IntPtr(300), IntPtr(30)}},
		"只写了一项":         {`{"agent_run_max_per_day":7}`, want{nil, nil, IntPtr(7), nil}},
		"0 不能被读成「不限」":   {`{"agent_run_max_concurrent":0,"agent_run_max_per_hour":0,"agent_run_max_per_day":0,"agent_run_preset_gap_seconds":0}`, want{}},
		"负数归未设置":        {`{"agent_run_max_concurrent":-1,"agent_run_preset_gap_seconds":-30}`, want{}},
		"超过上限归未设置":      {`{"agent_run_max_concurrent":11,"agent_run_max_per_hour":61,"agent_run_max_per_day":301,"agent_run_preset_gap_seconds":3601}`, want{}},
		"刚好低于下限归未设置":    {`{"agent_run_max_concurrent":1,"agent_run_preset_gap_seconds":29}`, want{IntPtr(1), nil, nil, nil}},
		"越界只影响自己，别的项保留": {`{"agent_run_max_concurrent":99,"agent_run_max_per_hour":8,"agent_run_max_per_day":0,"agent_run_preset_gap_seconds":600}`, want{nil, IntPtr(8), nil, IntPtr(600)}},
		"旧库没有这些字段":      {`{"fixed_cols":0,"record_max_lines":0,"agent_auto_upgrade":false}`, want{}},
		"损坏的 JSON":      {`{not json`, want{}},
	}
	eq := func(a, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
	for name, c := range cases {
		got := decodeTerminalPrefs(c.raw)
		if !eq(f[0].get(got), c.w.concurrent) || !eq(f[1].get(got), c.w.perHour) || !eq(f[2].get(got), c.w.perDay) || !eq(f[3].get(got), c.w.gap) {
			t.Errorf("%s: concurrent=%v perHour=%v perDay=%v gap=%v", name,
				f[0].get(got), f[1].get(got), f[2].get(got), f[3].get(got))
		}
	}
}

// 追加的两项（GUI 唤醒每日次数、自动续跑次数）：越界的同样归「未设置」——0 与负数不能被读成「不限」，越界也不会变成一个具体的值。
func TestDecodeTerminalPrefsDropsOutOfRangeWakeAndResumeLimitsToUnset(t *testing.T) {
	f := agentRunFields()
	gui, auto := f[4], f[5]
	if gui.key != "gui_wake_daily_max" || auto.key != "auto_resume_max" {
		t.Fatalf("表里第 5、6 项应是 GUI 唤醒与自动续跑: %s %s", gui.key, auto.key)
	}
	eq := func(a, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
	cases := map[string]struct {
		raw       string
		gui, auto *int
	}{
		"合法值原样保留":        {`{"gui_wake_daily_max":20,"auto_resume_max":3}`, IntPtr(20), IntPtr(3)},
		"边界值合法":          {`{"gui_wake_daily_max":100,"auto_resume_max":10}`, IntPtr(100), IntPtr(10)},
		"下边界合法":          {`{"gui_wake_daily_max":1,"auto_resume_max":1}`, IntPtr(1), IntPtr(1)},
		"只写了一项":          {`{"auto_resume_max":7}`, nil, IntPtr(7)},
		"0 不能被读成「不限」":    {`{"gui_wake_daily_max":0,"auto_resume_max":0}`, nil, nil},
		"负数归未设置":         {`{"gui_wake_daily_max":-1,"auto_resume_max":-3}`, nil, nil},
		"刚好超过上限归未设置":     {`{"gui_wake_daily_max":101,"auto_resume_max":11}`, nil, nil},
		"越界只影响自己":        {`{"gui_wake_daily_max":500,"auto_resume_max":4}`, nil, IntPtr(4)},
		"旧库没有这两个字段":      {`{"fixed_cols":0,"agent_run_max_per_day":50}`, nil, nil},
		"不是整数的值整个丢掉":     {`{"gui_wake_daily_max":"20","auto_resume_max":2.5}`, nil, nil},
		"损坏的 JSON 全部未设置": {`{not json`, nil, nil},
	}
	for name, c := range cases {
		got := decodeTerminalPrefs(c.raw)
		if !eq(gui.get(got), c.gui) || !eq(auto.get(got), c.auto) {
			t.Errorf("%s: gui=%v auto=%v，期望 gui=%v auto=%v", name, gui.get(got), auto.get(got), c.gui, c.auto)
		}
	}
}

// 没设置过的限额项不写进库里（omitempty）：没动过这几项的旧库，升级后存下的 JSON 与此前逐字节等价。
func TestUnsetAgentRunFieldsAreNotWrittenToTheDatabase(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.FixedCols = 100 }); err != nil {
		t.Fatal(err)
	}
	var rec model.SystemSetting
	if err := st.db.WithContext(ctx).Where("key = ?", TerminalPrefsKey).First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	for _, f := range agentRunFields() {
		if strings.Contains(rec.Value, f.key) {
			t.Fatalf("没设置过的 %s 不应写进库里: %s", f.key, rec.Value)
		}
	}
	// 设置过的写进去，且键名是约定好的那四个。
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		for _, f := range agentRunFields() {
			f.set(p, IntPtr(f.max))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.db.WithContext(ctx).Where("key = ?", TerminalPrefsKey).First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rec.Value), &raw); err != nil {
		t.Fatal(err)
	}
	for _, f := range agentRunFields() {
		if raw[f.key] != float64(f.max) {
			t.Fatalf("%s 应写成 %d: %s", f.key, f.max, rec.Value)
		}
	}
}

// 新版本写下的偏好，旧版本（没有这四个字段）读到时会忽略它们——回滚后退回内置默认，不会读坏别的项。
func TestAgentRunFieldsAreIgnoredByAnOlderReader(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		p.FixedCols, p.RecordMaxLines = 100, 30000
		for _, f := range agentRunFields() {
			f.set(p, IntPtr(f.min))
		}
	}); err != nil {
		t.Fatal(err)
	}
	var rec model.SystemSetting
	if err := st.db.WithContext(ctx).Where("key = ?", TerminalPrefsKey).First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	type olderPrefs struct {
		FixedCols      int `json:"fixed_cols"`
		RecordMaxLines int `json:"record_max_lines"`
	}
	var old olderPrefs
	if err := json.Unmarshal([]byte(rec.Value), &old); err != nil {
		t.Fatalf("旧版本读新写下的值不应出错: %v", err)
	}
	if old.FixedCols != 100 || old.RecordMaxLines != 30000 {
		t.Fatalf("旧字段应原样可读: %+v", old)
	}
}
