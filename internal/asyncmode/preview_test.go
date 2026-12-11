package asyncmode

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var previewNow = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

func previewProfiles() []PreviewProfile {
	return []PreviewProfile{
		{ID: 1, Default: true, Profile: Profile{Name: "标准授权", Level: "L1", Rules: "可推私有库、热更生产；其余不可逆操作先发确认卡"}},
		{ID: 2, Profile: Profile{Name: "谨慎", Level: "L0", Rules: "只读分析，写入先问"}},
	}
}

var effectiveState = State{Enabled: true, Ever: true, Effective: true}

// 预览的头部就是真回执头：mode: async、async: 契约、默认档位的 auth: 行，一个字都不多不少。
func TestPreviewHeaderIsTheRealReceiptHead(t *testing.T) {
	profs := previewProfiles()
	p := BuildPreview(profs, previewNow)

	mode, auth := ReceiptLines(effectiveState, profs[0].Profile)
	want := strings.Join(append(append([]string{}, mode...), auth), "\n")
	if p.Header != want {
		t.Fatalf("预览头部与真回执头不一致：\n预览：%q\n回执：%q", p.Header, want)
	}
	for _, part := range []string{"mode: async\n", Contract, AuthLine(profs[0].Profile)} {
		if !strings.Contains(p.Header, part) {
			t.Fatalf("预览头部应包含 %q", part)
		}
	}
	if !strings.HasSuffix(p.Header, AuthLine(profs[0].Profile)) {
		t.Fatalf("auth: 行应在头部末尾：%q", p.Header)
	}
}

// 头部里的 auth: 行跟着默认档位走：标了默认的第一档；没标的取最靠前的；列表为空用保守档位。
func TestPreviewHeaderFollowsTheDefaultTier(t *testing.T) {
	a := PreviewProfile{ID: 1, Profile: Profile{Name: "甲", Level: "L1", Rules: "规则甲"}}
	b := PreviewProfile{ID: 2, Profile: Profile{Name: "乙", Level: "L0", Rules: "规则乙"}}
	c := PreviewProfile{ID: 3, Profile: Profile{Name: "丙", Level: "L1", Rules: "规则丙"}}

	cases := []struct {
		name     string
		in       []PreviewProfile
		wantName string
		wantFlag []bool
	}{
		{"标了第二档", []PreviewProfile{a, withDefault(b), c}, "乙", []bool{false, true, false}},
		{"没有标默认：取最靠前的一档", []PreviewProfile{a, b, c}, "甲", []bool{true, false, false}},
		{"标了两个：第一个标默认的算", []PreviewProfile{a, withDefault(b), withDefault(c)}, "乙", []bool{false, true, false}},
		{"只有一档", []PreviewProfile{c}, "丙", []bool{true}},
	}
	for _, tc := range cases {
		p := BuildPreview(tc.in, previewNow)
		var def *PreviewProfile
		for i := range tc.in {
			if tc.in[i].Profile.Name == tc.wantName {
				def = &tc.in[i]
			}
		}
		if !strings.HasSuffix(p.Header, AuthLine(def.Profile)) {
			t.Errorf("%s：头部应以默认档位（%s）的 auth: 行结尾，实际 %q", tc.name, tc.wantName, p.Header)
		}
		var flags []bool
		for _, tier := range p.Tiers {
			flags = append(flags, tier.Default)
		}
		if !reflect.DeepEqual(flags, tc.wantFlag) {
			t.Errorf("%s：默认标记应为 %v，实际 %v（恰有一档是默认档）", tc.name, tc.wantFlag, flags)
		}
	}

	empty := BuildPreview(nil, previewNow)
	if !strings.HasSuffix(empty.Header, AuthLine(FallbackProfile())) {
		t.Fatalf("没有档位时头部应用保守档位的 auth: 行：%q", empty.Header)
	}
	if empty.Tiers == nil || len(empty.Tiers) != 0 {
		t.Fatalf("没有档位时 tiers 应是空切片（不是 nil）：%#v", empty.Tiers)
	}
}

func withDefault(p PreviewProfile) PreviewProfile {
	p.Default = true
	return p
}

// 每一档的 line 就是回执里的 auth: 行；名称与等级按回执的口径整理（去空白、等级缺省 L1）。
func TestPreviewTiersAreTheAuthLines(t *testing.T) {
	profs := []PreviewProfile{
		{ID: 7, Default: true, Profile: Profile{Name: "  标准  ", Level: "", Rules: "  先问再做  "}},
		{ID: 9, Profile: Profile{Name: "谨慎", Level: "L0", Rules: "只读分析"}},
	}
	p := BuildPreview(profs, previewNow)
	if len(p.Tiers) != 2 {
		t.Fatalf("应有 2 档：%#v", p.Tiers)
	}
	for i, tier := range p.Tiers {
		if tier.ID != profs[i].ID {
			t.Errorf("第 %d 档编号 %d，期望 %d（顺序同档位列表）", i, tier.ID, profs[i].ID)
		}
		if tier.Line != AuthLine(profs[i].Profile) {
			t.Errorf("第 %d 档的 line 应是 AuthLine 的原文：%q vs %q", i, tier.Line, AuthLine(profs[i].Profile))
		}
		if tier.Truncated {
			t.Errorf("短规则不该标截断：%#v", tier)
		}
	}
	if p.Tiers[0].Name != "标准" || p.Tiers[0].Level != "L1" {
		t.Errorf("名称去空白、等级缺省 L1：%#v", p.Tiers[0])
	}
	if p.AuthLineMax != AuthLineMax {
		t.Errorf("auth_line_max 应是 %d：%d", AuthLineMax, p.AuthLineMax)
	}
}

// 「被截断」由同一处判断：刚好放得下不算，多一个字才算；规则本来就以省略号结尾也不算截断。
func TestPreviewTruncatedFlagIsExact(t *testing.T) {
	name, level := "档", "L1"
	room := AuthLineMax - utf8.RuneCountInString("auth: "+name+" ["+level+"] ")
	rules := func(n int) string { return strings.Repeat("字", n) }

	tier := func(r string) PreviewTier {
		p := BuildPreview([]PreviewProfile{{ID: 1, Default: true, Profile: Profile{Name: name, Level: level, Rules: r}}}, previewNow)
		return p.Tiers[0]
	}
	if got := tier(rules(room)); got.Truncated || utf8.RuneCountInString(got.Line) != AuthLineMax {
		t.Errorf("刚好放得下不该截断：truncated=%v 长度=%d", got.Truncated, utf8.RuneCountInString(got.Line))
	}
	over := tier(rules(room + 1))
	if !over.Truncated || utf8.RuneCountInString(over.Line) != AuthLineMax || !strings.HasSuffix(over.Line, "…") {
		t.Errorf("多一个字就该截断并以省略号收尾：truncated=%v 长度=%d", over.Truncated, utf8.RuneCountInString(over.Line))
	}
	if got := tier("等等等…"); got.Truncated {
		t.Errorf("规则本来就以省略号结尾、没超长，不算截断：%#v", got)
	}
	if got := tier(rules(room-1) + "…"); got.Truncated || !strings.HasSuffix(got.Line, "…") {
		t.Errorf("恰好用满、末尾是自己写的省略号：不算截断：%#v", got)
	}
}

// 降级说明是回执里 mode: sync 那一行的原文，原因文字与回执共用 ReasonText；同步行里没有 auth: 与契约。
func TestPreviewDegradedAreTheRealReceiptHeads(t *testing.T) {
	p := BuildPreview(previewProfiles(), previewNow)
	wantReasons := []Reason{ReasonNoHook, ReasonHookStale, ReasonDisabled}
	if len(p.Degraded) != len(wantReasons) {
		t.Fatalf("应有 %d 种降级：%#v", len(wantReasons), p.Degraded)
	}
	for i, r := range wantReasons {
		d := p.Degraded[i]
		mode, auth := ReceiptLines(State{Enabled: r != ReasonDisabled, Ever: true, Reason: r}, Profile{})
		if d.Reason != string(r) {
			t.Errorf("第 %d 种原因应是 %s：%s", i, r, d.Reason)
		}
		if d.Text != ReasonText(r) || d.Text == "" {
			t.Errorf("%s：原因文字应取 ReasonText：%q", r, d.Text)
		}
		if len(mode) != 1 || auth != "" || d.Line != mode[0] {
			t.Errorf("%s：line 应是回执里那一行原文：%q vs %q", r, d.Line, mode)
		}
		if !strings.HasPrefix(d.Line, "mode: sync（") || !strings.Contains(d.Line, d.Text) {
			t.Errorf("%s：应写成 mode: sync（原因）：%q", r, d.Line)
		}
		if strings.Contains(d.Line, "auth:") || strings.Contains(d.Line, "async:") {
			t.Errorf("%s：同步行里不该有 auth: 与契约：%q", r, d.Line)
		}
	}
}

// 示例是真 WrapupLine / PlanStopFollowup 写的句子，只有状态（哪几个任务、几条未读）是演示值。
func TestPreviewSamplesAreTheRealWrapupSentences(t *testing.T) {
	p := BuildPreview(previewProfiles(), previewNow)
	ids := make([]string, 0, len(p.Samples))
	byID := map[string]PreviewSample{}
	for _, s := range p.Samples {
		ids = append(ids, s.ID)
		byID[s.ID] = s
		if s.Title == "" || s.Line == "" {
			t.Errorf("示例应有标题与内容：%#v", s)
		}
		if strings.HasPrefix(s.ID, "wrapup-") && !strings.HasPrefix(s.Line, "wrapup: ") {
			t.Errorf("wrapup 示例应是 wrapup: 行：%#v", s)
		}
		if strings.HasPrefix(s.ID, "stop-followup-") && strings.HasPrefix(s.Line, "wrapup: ") {
			t.Errorf("追问示例是 stop hook 的消息，不是回执行：%#v", s)
		}
	}
	wantIDs := []string{"wrapup-blocked", "wrapup-unread", "wrapup-ready", "wrapup-released", "stop-followup-1", "stop-followup-2"}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("示例顺序与编号：%v，期望 %v", ids, wantIDs)
	}

	gate := []GateTask{{Seq: 12, State: "doing", Title: "示例任务"}, {Seq: 15, State: "todo", Title: "示例任务"}}
	blocked := Wrapup{Strict: true, Tasks: gate, Total: 2}
	want := map[string]string{
		"wrapup-blocked":  WrapupLine(blocked),
		"wrapup-unread":   WrapupLine(Wrapup{Strict: true, Unread: 2, UnreadAnswers: 1}),
		"wrapup-ready":    WrapupLine(Wrapup{Strict: true}),
		"wrapup-released": WrapupLine(Wrapup{Strict: true, Released: true, Tasks: gate, Total: 2}),
		"stop-followup-1": PlanStopFollowup(blocked, 0, "").Message,
		"stop-followup-2": PlanStopFollowup(blocked, 1, "").Message,
	}
	for id, line := range want {
		if byID[id].Line != line {
			t.Errorf("%s：应与真函数的原文一致：\n%q\n%q", id, byID[id].Line, line)
		}
	}
	// 各有各的特征，免得几条写成一样的。
	for id, needles := range map[string][]string{
		"wrapup-blocked":  {"还不能收尾", "2 个未完成任务挡着（#12 #15）"},
		"wrapup-unread":   {"还不能收尾", "2 条未读（含 1 条确认卡答复）"},
		"wrapup-ready":    {"可以收尾", "没有挡着收尾的任务"},
		"wrapup-released": {"可以收尾", "本次放行", "#12 #15"},
		"stop-followup-1": {"在你准备结束这一轮之前", "#12 进行中「示例任务」"},
		"stop-followup-2": {"最后一次提醒", "不会再追问"},
	} {
		for _, n := range needles {
			if !strings.Contains(byID[id].Line, n) {
				t.Errorf("%s 应包含 %q：%q", id, n, byID[id].Line)
			}
		}
	}
	seen := map[string]string{}
	for id, line := range want {
		if other, dup := seen[line]; dup {
			t.Errorf("%s 与 %s 的示例不该一样", id, other)
		}
		seen[line] = id
	}
}

// 同样的输入同样的输出；预览不引用调用方的切片；时间只影响演示值，不改变句子的结构。
func TestPreviewIsDeterministicAndDoesNotAliasInput(t *testing.T) {
	profs := previewProfiles()
	a := BuildPreview(profs, previewNow)
	b := BuildPreview(profs, previewNow)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("同样的输入应得到同样的预览")
	}
	profs[0].Profile.Rules = "被改了"
	profs[1].Default = true
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("事后改入参不该影响已生成的预览")
	}
	later := BuildPreview(previewProfiles(), previewNow.Add(48*time.Hour))
	if !reflect.DeepEqual(a, later) {
		t.Fatalf("预览只用相对时间（hook 新鲜度）：换一个「现在」不该改变内容")
	}
}

// 前端靠这些字段名：键集合变了要有意为之。
func TestPreviewJSONShape(t *testing.T) {
	raw, err := json.Marshal(BuildPreview(previewProfiles(), previewNow))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if got, want := keysOf(top), []string{"auth_line_max", "degraded", "header", "samples", "tiers"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("预览的键：%v，期望 %v", got, want)
	}
	check := func(field string, want []string) {
		t.Helper()
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(top[field], &rows); err != nil || len(rows) == 0 {
			t.Fatalf("%s 应是非空数组：%s %v", field, top[field], err)
		}
		if got := keysOf(rows[0]); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s 每项的键：%v，期望 %v", field, got, want)
		}
	}
	check("tiers", []string{"default", "id", "level", "line", "name", "truncated"})
	check("degraded", []string{"line", "reason", "text"})
	check("samples", []string{"id", "line", "title"})

	emptyRaw, _ := json.Marshal(BuildPreview(nil, previewNow))
	if !strings.Contains(string(emptyRaw), `"tiers":[]`) {
		t.Fatalf("没有档位时 tiers 应序列化成 []：%s", emptyRaw)
	}
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// NoticeText：没开启过异步为空；同步降级只有一行；异步生效是 mode、契约、auth 三段。
func TestNoticeText(t *testing.T) {
	p := Profile{Name: "标准", Level: "L1", Rules: "先问再做"}
	if got := NoticeText(State{}, p); got != "" {
		t.Fatalf("从没开启过异步的工作流没有说明（与升级之前逐字一致）：%q", got)
	}
	sync := NoticeText(State{Enabled: true, Ever: true, Reason: ReasonNoHook}, p)
	if strings.Contains(sync, "\n") || !strings.HasPrefix(sync, "mode: sync（") {
		t.Fatalf("同步降级只有一行 mode: sync：%q", sync)
	}
	got := NoticeText(effectiveState, p)
	parts := strings.Split(got, "\n")
	if parts[0] != "mode: async" || parts[len(parts)-1] != AuthLine(p) || !strings.Contains(got, Contract) {
		t.Fatalf("异步生效应是 mode、契约、auth 三段：%q", got)
	}
}

func TestFallbackProfileLine(t *testing.T) {
	if got := AuthLine(FallbackProfile()); !strings.HasPrefix(got, "auth: 默认 [L1]") {
		t.Fatalf("保守档位应写成 auth: 默认 [L1]：%q", got)
	}
}
