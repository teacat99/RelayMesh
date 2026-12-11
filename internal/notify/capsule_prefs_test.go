package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/capsule"
)

// 恢复胶囊主动提醒（#348）的偏好：全局配置 capsule 与单个工作流的覆盖 capsule_overrides。
// 口径与追踪行 / 指派久无人接一致：零值就是出厂默认、旧库里没有这些字段读出来就是默认、出厂默认不写进 JSON。

func ip(v int) *int   { return &v }
func bp(v bool) *bool { return &v }

func TestCapsulePrefsZeroValueIsFactoryDefaults(t *testing.T) {
	var zero Prefs
	if got := zero.CapsuleSettings(); !equalSettings(got, capsule.Defaults()) {
		t.Fatalf("零值应是出厂默认：%+v", got)
	}
	if got := zero.CapsuleFor("wf-1"); !equalSettings(got, capsule.Defaults()) {
		t.Fatalf("没有覆盖的工作流应是全局（出厂默认）：%+v", got)
	}
	// 规整不会凭空造出配置：没改过的偏好规整之后仍然是 nil / 空（出厂默认跟着版本走，不会被冻结在旧默认上）。
	n := zero.Normalize(t0)
	if n.Capsule != nil || len(n.CapsuleOverrides) != 0 {
		t.Fatalf("零值规整后不该多出恢复胶囊配置：%+v %+v", n.Capsule, n.CapsuleOverrides)
	}
}

func equalSettings(a, b capsule.Settings) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestCapsulePrefsJSONCompatibility(t *testing.T) {
	// 出厂默认不写进 JSON。
	raw, err := json.Marshal(Prefs{NtfyPreview: PreviewAuto})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "capsule") {
		t.Fatalf("默认值不该出现在 JSON 里：%s", raw)
	}
	// 旧库里没有这两个字段：读出来就是默认。
	var old Prefs
	if err := json.Unmarshal([]byte(`{"dnd":true,"ntfy_preview":"auto"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Capsule != nil || old.CapsuleOverrides != nil || !equalSettings(old.CapsuleSettings(), capsule.Defaults()) {
		t.Fatalf("没有恢复胶囊字段的旧偏好应落在默认上：%+v", old)
	}
	// 只写了一部分字段的配置（手改的、以后新增字段的版本之前写的）：缺的字段落在出厂默认上。
	var partial Prefs
	if err := json.Unmarshal([]byte(`{"capsule":{"interval_minutes":45,"user_on":true}}`), &partial); err != nil {
		t.Fatal(err)
	}
	got := partial.CapsuleSettings()
	want := capsule.Defaults()
	want.IntervalMinutes, want.UserOn = 45, true
	if !equalSettings(got, want) {
		t.Fatalf("缺的字段应落在默认上：%+v", got)
	}
	// 设置过的来回不丢。
	set := Prefs{NtfyPreview: PreviewAuto}
	c := capsule.Defaults()
	c.IntervalMinutes, c.NtfyOn, c.FixedOn, c.FixedTimes = 60, true, true, []string{"09:30", "17:00"}
	set.Capsule = &c
	set.CapsuleOverrides = map[string]capsule.Override{"wf-a": {Turns: ip(4), Enabled: bp(false)}}
	raw, _ = json.Marshal(set)
	var back Prefs
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !equalSettings(back.CapsuleSettings(), c) {
		t.Fatalf("全局配置往返丢了字段：%s → %+v", raw, back.Capsule)
	}
	if o := back.CapsuleOverrides["wf-a"]; o.Turns == nil || *o.Turns != 4 || o.Enabled == nil || *o.Enabled {
		t.Fatalf("覆盖往返丢了字段：%s → %+v", raw, back.CapsuleOverrides)
	}
}

func TestCapsulePrefsNormalize(t *testing.T) {
	bad := capsule.Defaults()
	bad.IntervalMinutes = 5 // 越界：收到 15
	bad.Turns = 9999        // 越界：收到 200
	bad.FixedTimes = []string{"10:00", "bogus", "10:00", "09:00"}
	bad.Timezone = "Mars/Olympus"
	p := Prefs{
		Capsule: &bad,
		CapsuleOverrides: map[string]capsule.Override{
			"wf-ok":    {IntervalMinutes: ip(1)},               // 越界数值收进范围，条目保留
			"wf-empty": {},                                     // 一项覆盖都没有：丢掉
			" padded ": {Enabled: bp(true)},                    // 键带空白：非法，丢掉
			"":         {Enabled: bp(true)},                    // 空键：丢掉
			"wf-ctl\n": {Enabled: bp(true)},                    // 含控制字符：丢掉
			"wf-keep":  {Enabled: bp(false), NtfyOn: bp(true)}, // 原样保留
		},
	}
	n := p.Normalize(t0)
	if n.Capsule == nil {
		t.Fatal("设置过的全局配置规整后不该丢")
	}
	c := *n.Capsule
	if c.IntervalMinutes != capsule.IntervalMinMinutes || c.Turns != capsule.TurnsMax {
		t.Errorf("数值应收进范围：%d %d", c.IntervalMinutes, c.Turns)
	}
	if fmt.Sprint(c.FixedTimes) != "[09:00 10:00]" {
		t.Errorf("定点时刻应去重、丢非法、升序：%v", c.FixedTimes)
	}
	if c.Timezone != "" {
		t.Errorf("未知时区应清空：%q", c.Timezone)
	}
	if len(n.CapsuleOverrides) != 2 {
		t.Fatalf("应只剩 wf-ok 与 wf-keep：%+v", n.CapsuleOverrides)
	}
	if o := n.CapsuleOverrides["wf-ok"]; o.IntervalMinutes == nil || *o.IntervalMinutes != capsule.IntervalMinMinutes {
		t.Errorf("覆盖里越界的间隔应收进范围：%+v", o)
	}
	if o := n.CapsuleOverrides["wf-keep"]; o.Enabled == nil || *o.Enabled || o.NtfyOn == nil || !*o.NtfyOn {
		t.Errorf("正常覆盖应原样保留：%+v", o)
	}
	// 规整是副本：改结果不影响输入。
	*n.CapsuleOverrides["wf-keep"].Enabled = true
	if *p.CapsuleOverrides["wf-keep"].Enabled {
		t.Error("规整后的覆盖与输入共享了指针")
	}
	n.Capsule.FixedTimes[0] = "23:59"
	if bad.FixedTimes[0] != "10:00" {
		t.Error("规整后的配置与输入共享了切片")
	}
}

func TestCapsulePrefsEffectiveForWorkflow(t *testing.T) {
	g := capsule.Defaults()
	g.IntervalOn, g.TurnsOn, g.UserOn = false, false, false
	p := Prefs{
		Capsule: &g,
		CapsuleOverrides: map[string]capsule.Override{
			"wf-a": {IntervalMinutes: ip(30), UserOn: bp(true)},
			"wf-b": {Enabled: bp(false)},
		},
	}.Normalize(t0)

	a := p.CapsuleFor("wf-a")
	if !a.IntervalOn || a.IntervalMinutes != 30 || !a.UserOn || a.TurnsOn {
		t.Errorf("wf-a 的覆盖没生效：%+v", a)
	}
	if b := p.CapsuleFor("wf-b"); b.Enabled {
		t.Errorf("wf-b 的总开关覆盖没生效：%+v", b)
	}
	// 没有覆盖的工作流跟着全局走；全局以后调整，它们跟着变。
	other := p.CapsuleFor("wf-other")
	if other.IntervalOn || other.UserOn || !other.Enabled {
		t.Errorf("无覆盖的工作流应等于全局：%+v", other)
	}
	// 全局本身不被覆盖污染。
	if gs := p.CapsuleSettings(); gs.IntervalOn || gs.UserOn {
		t.Errorf("覆盖改到了全局：%+v", gs)
	}
}

func TestCapsulePrefsValidateOverrideLimit(t *testing.T) {
	p := Prefs{NtfyPreview: PreviewAuto, CapsuleOverrides: map[string]capsule.Override{}}
	for i := 0; i < capsule.MaxOverrides; i++ {
		p.CapsuleOverrides[fmt.Sprintf("wf-%d", i)] = capsule.Override{Enabled: bp(false)}
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("恰好 %d 条应合法：%v", capsule.MaxOverrides, err)
	}
	p.CapsuleOverrides["wf-over"] = capsule.Override{Enabled: bp(false)}
	err := p.Validate()
	if err == nil || !errors.Is(err, ErrInvalidPrefs) {
		t.Fatalf("超过上限应返回 ErrInvalidPrefs：%v", err)
	}
}

func TestValidCapsuleWorkflowID(t *testing.T) {
	for id, want := range map[string]bool{
		"wf-1":                   true,
		"relaymesh-continuation": true,
		"项目-甲":                   true,
		"":                       false,
		" wf-1":                  false,
		"wf-1 ":                  false,
		"wf\x00":                 false,
		"wf\n1":                  false,
		strings.Repeat("a", 200): true,
		strings.Repeat("a", 201): false,
	} {
		if got := ValidCapsuleWorkflowID(id); got != want {
			t.Errorf("ValidCapsuleWorkflowID(%q) = %v，期望 %v", id, got, want)
		}
	}
}
