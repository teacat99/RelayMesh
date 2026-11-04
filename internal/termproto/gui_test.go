package termproto

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	guiTestConv = "8c673d8b-aa89-420a-99e0-1b7d162a0a78"
	guiTestIdem = "a1b2c3d4e5f60718"
	guiTestRepo = "repo:github.com/teacat99/relaymesh-private"
)

func TestGuiReqProblem(t *testing.T) {
	resume := func(mod func(*GuiReq)) GuiReq {
		r := GuiReq{T: TGuiReq, Req: 1, Op: GuiOpResume, Idem: guiTestIdem, Conv: guiTestConv, Text: "继续"}
		if mod != nil {
			mod(&r)
		}
		return r
	}
	newReq := func(mod func(*GuiReq)) GuiReq {
		r := GuiReq{T: TGuiReq, Req: 2, Op: GuiOpNew, Idem: guiTestIdem, Repo: guiTestRepo, Text: "开始"}
		if mod != nil {
			mod(&r)
		}
		return r
	}
	probe := func(mod func(*GuiReq)) GuiReq {
		r := GuiReq{T: TGuiReq, Req: 3, Op: GuiOpProbe}
		if mod != nil {
			mod(&r)
		}
		return r
	}
	cases := []struct {
		name string
		req  GuiReq
		want string // 期望的问题描述包含的片段；空 = 合法
	}{
		{"probe 最小", probe(nil), ""},
		{"probe 限定到一行", probe(func(r *GuiReq) { r.Conv = guiTestConv }), ""},
		{"probe 带幂等键", probe(func(r *GuiReq) { r.Idem = guiTestIdem }), ""},
		{"probe 不得带仓库", probe(func(r *GuiReq) { r.Repo = guiTestRepo }), "probe takes no"},
		{"probe 不得带文字", probe(func(r *GuiReq) { r.Text = "x" }), "probe takes no"},
		{"resume 合法", resume(nil), ""},
		{"resume 可带仓库核对", resume(func(r *GuiReq) { r.Repo = guiTestRepo }), ""},
		{"resume 缺幂等键", resume(func(r *GuiReq) { r.Idem = "" }), "missing idem"},
		{"resume 缺会话编号", resume(func(r *GuiReq) { r.Conv = "" }), "missing conv"},
		{"resume 缺文字", resume(func(r *GuiReq) { r.Text = "" }), "text: empty"},
		{"resume 全空白文字", resume(func(r *GuiReq) { r.Text = " \u3000 " }), "text: empty"},
		{"resume 编号必须是小写 UUID", resume(func(r *GuiReq) { r.Conv = strings.ToUpper(guiTestConv) }), "bad conv"},
		{"resume 编号不是 UUID", resume(func(r *GuiReq) { r.Conv = "not-a-uuid" }), "bad conv"},
		{"new 合法", newReq(nil), ""},
		{"new 缺仓库", newReq(func(r *GuiReq) { r.Repo = "" }), "missing repo"},
		{"new 不得带会话编号", newReq(func(r *GuiReq) { r.Conv = guiTestConv }), "new takes no conv"},
		{"new 缺幂等键", newReq(func(r *GuiReq) { r.Idem = "" }), "missing idem"},
		{"仓库必须以 repo: 开头", newReq(func(r *GuiReq) { r.Repo = "github.com/a/b" }), "repo: must start"},
		{"仓库只有前缀", newReq(func(r *GuiReq) { r.Repo = "repo:" }), "repo: must start"},
		{"仓库含空格", newReq(func(r *GuiReq) { r.Repo = "repo:github.com/a b" }), "repo: whitespace"},
		{"仓库含控制字符", newReq(func(r *GuiReq) { r.Repo = "repo:github.com/a\x00b" }), "repo: whitespace"},
		{"仓库含零宽字符", newReq(func(r *GuiReq) { r.Repo = "repo:github.com/a\u200bb" }), "repo: whitespace"},
		{"仓库过长", newReq(func(r *GuiReq) { r.Repo = "repo:" + strings.Repeat("a", MaxGuiRepoBytes) }), "repo: too long"},
		{"仓库恰好上限", newReq(func(r *GuiReq) { r.Repo = "repo:" + strings.Repeat("a", MaxGuiRepoBytes-len("repo:")) }), ""},
		{"幂等键太短", resume(func(r *GuiReq) { r.Idem = "abc" }), "bad idem"},
		{"幂等键太长", resume(func(r *GuiReq) { r.Idem = strings.Repeat("a", GuiIdemMax+1) }), "bad idem"},
		{"幂等键含非法字符", resume(func(r *GuiReq) { r.Idem = "a1b2c3d4e5f6071!" }), "bad idem"},
		{"幂等键恰好下限与上限", resume(func(r *GuiReq) { r.Idem = strings.Repeat("a", GuiIdemMin) }), ""},
		{"幂等键恰好上限", resume(func(r *GuiReq) { r.Idem = strings.Repeat("A", GuiIdemMax) }), ""},
		{"文字含换行", resume(func(r *GuiReq) { r.Text = "第一行\n第二行" }), "control character"},
		{"文字含制表", resume(func(r *GuiReq) { r.Text = "a\tb" }), "control character"},
		{"文字含 ESC", resume(func(r *GuiReq) { r.Text = "a\x1bb" }), "control character"},
		{"文字含 C1 控制符", resume(func(r *GuiReq) { r.Text = "a\u0085b" }), "control character"},
		{"文字含双向覆盖符", resume(func(r *GuiReq) { r.Text = "a\u202eb" }), "format character"},
		{"文字含零宽空格", resume(func(r *GuiReq) { r.Text = "a\u200bb" }), "format character"},
		{"文字含行分隔符", resume(func(r *GuiReq) { r.Text = "a\u2028b" }), "line separator"},
		{"文字非法 UTF-8", resume(func(r *GuiReq) { r.Text = "a\xffb" }), "invalid utf-8"},
		{"文字恰好上限（中文按字符数）", resume(func(r *GuiReq) { r.Text = strings.Repeat("续", MaxGuiText) }), ""},
		{"文字超过上限", resume(func(r *GuiReq) { r.Text = strings.Repeat("续", MaxGuiText+1) }), "text: too long"},
		{"未知动作", GuiReq{T: TGuiReq, Op: "click"}, "unknown gui operation"},
		{"空动作", GuiReq{T: TGuiReq}, "unknown gui operation"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.req.Problem()
			if c.want == "" {
				if got != "" {
					t.Fatalf("应当合法，实际: %q", got)
				}
				return
			}
			if got == "" || !strings.Contains(got, c.want) {
				t.Fatalf("期望问题含 %q，实际 %q", c.want, got)
			}
		})
	}
}

// 请求的线格式是 Hub 与 Agent 之间的契约：字段名与省略规则变了，新旧版本就对不上。
func TestGuiReqGoldenJSON(t *testing.T) {
	raw, err := json.Marshal(GuiReq{T: TGuiReq, Req: 7, Op: GuiOpResume, Idem: guiTestIdem, Conv: guiTestConv, Text: "继续"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"t":"gui_req","req":7,"op":"resume","idem":"a1b2c3d4e5f60718","conv":"8c673d8b-aa89-420a-99e0-1b7d162a0a78","text":"继续"}`
	if string(raw) != want {
		t.Fatalf("线格式变了:\n got %s\nwant %s", raw, want)
	}
	raw, _ = json.Marshal(GuiReq{T: TGuiReq, Req: 8, Op: GuiOpProbe})
	if want = `{"t":"gui_req","req":8,"op":"probe"}`; string(raw) != want {
		t.Fatalf("probe 线格式变了:\n got %s\nwant %s", raw, want)
	}
}

func TestCanonGuiOps(t *testing.T) {
	cases := map[string]string{
		"":                              "",
		"probe":                         "probe",
		"new,resume,probe":              "probe,resume,new",
		" resume , probe ":              "probe,resume",
		"probe,probe,probe":             "probe",
		"click,resume,drop,,":           "resume",
		"PROBE":                         "",
		"probe;resume":                  "",
		"\x00probe,resume\u200b,new":    "new",
		"resume,new,probe,extra,resume": "probe,resume,new",
	}
	for in, want := range cases {
		if got := CanonGuiOps(in); got != want {
			t.Errorf("CanonGuiOps(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestMetaGuiWakeSanitized(t *testing.T) {
	// 旧版 Agent：没有这两个字段，净化后仍然是空（= 不支持）。
	var old Meta
	if err := json.Unmarshal([]byte(`{"host":"h","os":"o","arch":"a","ver":"v","priv":"user","kind":"persistent"}`), &old); err != nil {
		t.Fatal(err)
	}
	if got := old.Sanitized(); got.GuiWake != "" || got.GuiWakeOps != "" {
		t.Fatalf("旧版 Agent 不应被当作支持: %+v", got)
	}
	cases := []struct {
		name      string
		in        Meta
		wantWake  string
		wantOps   string
		wantEmpty bool
	}{
		{"开启", Meta{GuiWake: GuiWakeOn, GuiWakeOps: "new,resume,probe"}, GuiWakeOn, "probe,resume,new", false},
		{"支持但没开", Meta{GuiWake: GuiWakeOff, GuiWakeOps: "probe"}, GuiWakeOff, "probe", false},
		{"乱写的取值回落为不支持", Meta{GuiWake: "yes", GuiWakeOps: "probe"}, "", "", true},
		{"不支持时不带动作清单", Meta{GuiWake: "", GuiWakeOps: "probe,resume"}, "", "", true},
		{"动作清单里的未知项被丢弃", Meta{GuiWake: GuiWakeOn, GuiWakeOps: "click,resume"}, GuiWakeOn, "resume", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.in.Sanitized()
			if got.GuiWake != c.wantWake || got.GuiWakeOps != c.wantOps {
				t.Fatalf("GuiWake=%q Ops=%q，期望 %q / %q", got.GuiWake, got.GuiWakeOps, c.wantWake, c.wantOps)
			}
		})
	}
	// 新字段全部 omitempty：不支持的 Agent 的 hello 与旧版逐字节一致。
	raw, _ := json.Marshal(Meta{Host: "h"})
	if strings.Contains(string(raw), "gui_wake") {
		t.Fatalf("空值不应出现在线格式里: %s", raw)
	}
}

func TestGuiResSanitizedOutcome(t *testing.T) {
	cases := []struct {
		name         string
		in           GuiRes
		wantOutcome  string
		wantOK       bool
		wantCode     string
		wantFallback bool
	}{
		{"sent 且 OK", GuiRes{Outcome: GuiOutcomeSent, OK: true}, GuiOutcomeSent, true, "", false},
		{"sent 但自报 OK=false，以 Outcome 为准", GuiRes{Outcome: GuiOutcomeSent, OK: false}, GuiOutcomeSent, true, "", false},
		{"sent 只允许 new_id_ambiguous 一个提示码", GuiRes{Outcome: GuiOutcomeSent, Code: GuiErrNewIDAmbiguous}, GuiOutcomeSent, true, GuiErrNewIDAmbiguous, false},
		{"sent 带别的错误码被丢弃", GuiRes{Outcome: GuiOutcomeSent, Code: GuiErrTimeout}, GuiOutcomeSent, true, "", false},
		{"not_sent 保留已知错误码，且可回退", GuiRes{Outcome: GuiOutcomeNotSent, Code: GuiErrConversationBusy}, GuiOutcomeNotSent, false, GuiErrConversationBusy, true},
		{"not_sent 自报 OK=true 不被采信", GuiRes{Outcome: GuiOutcomeNotSent, OK: true, Code: GuiErrNoPage}, GuiOutcomeNotSent, false, GuiErrNoPage, true},
		{"not_sent 带未知错误码落到 cdp_error，仍可回退", GuiRes{Outcome: GuiOutcomeNotSent, Code: "from_the_future"}, GuiOutcomeNotSent, false, GuiErrCDP, true},
		{"not_sent 没有错误码也落到 cdp_error", GuiRes{Outcome: GuiOutcomeNotSent}, GuiOutcomeNotSent, false, GuiErrCDP, true},
		{"unknown 保留已知错误码，不回退", GuiRes{Outcome: GuiOutcomeUnknown, Code: GuiErrNewIDUnresolved}, GuiOutcomeUnknown, false, GuiErrNewIDUnresolved, false},
		{"unknown 没有错误码落到 outcome_unknown", GuiRes{Outcome: GuiOutcomeUnknown}, GuiOutcomeUnknown, false, GuiErrOutcomeUnknown, false},
		{"unknown 带未知错误码落到 outcome_unknown", GuiRes{Outcome: GuiOutcomeUnknown, Code: "from_the_future"}, GuiOutcomeUnknown, false, GuiErrOutcomeUnknown, false},
		{"duplicate 永不回退", GuiRes{Outcome: GuiOutcomeNotSent, Code: GuiErrDuplicate}, GuiOutcomeNotSent, false, GuiErrDuplicate, false},
		{"read 成功", GuiRes{Outcome: GuiOutcomeRead, OK: true}, GuiOutcomeRead, true, "", false},
		{"read 的错误码被丢弃", GuiRes{Outcome: GuiOutcomeRead, Code: GuiErrNoPage}, GuiOutcomeRead, true, "", false},
		// 最重要的几条：Agent 的应答不可信时一律按 unknown 处理，绝不能被读成「没发出去」。
		{"Outcome 为空按 unknown", GuiRes{OK: true}, GuiOutcomeUnknown, false, GuiErrOutcomeUnknown, false},
		{"Outcome 是乱写的按 unknown", GuiRes{Outcome: "NOT_SENT", Code: GuiErrNoPage}, GuiOutcomeUnknown, false, GuiErrOutcomeUnknown, false},
		{"Outcome 带空白按 unknown", GuiRes{Outcome: " not_sent"}, GuiOutcomeUnknown, false, GuiErrOutcomeUnknown, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in.T, c.in.Req = "whatever", 42
			got := c.in.Sanitized()
			if got.T != TGuiRes || got.Req != 42 {
				t.Fatalf("T/Req 不对: %+v", got)
			}
			if got.Outcome != c.wantOutcome || got.OK != c.wantOK || got.Code != c.wantCode {
				t.Fatalf("Outcome=%q OK=%v Code=%q，期望 %q / %v / %q", got.Outcome, got.OK, got.Code, c.wantOutcome, c.wantOK, c.wantCode)
			}
			if got.SafeToFallback() != c.wantFallback {
				t.Fatalf("SafeToFallback=%v，期望 %v", got.SafeToFallback(), c.wantFallback)
			}
			// 净化是幂等的：再净化一次不变。
			if again := got.Sanitized(); !equalJSON(t, got, again) {
				t.Fatalf("Sanitized 不幂等:\n%+v\n%+v", got, again)
			}
		})
	}
}

func equalJSON(t *testing.T, a, b any) bool {
	t.Helper()
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	if err1 != nil || err2 != nil {
		t.Fatalf("marshal: %v %v", err1, err2)
	}
	return string(x) == string(y)
}

func TestGuiResSanitizedFields(t *testing.T) {
	in := GuiRes{
		Outcome:  GuiOutcomeSent,
		Msg:      "  已发送\u202e\x1b[31m 红色\n换行  ",
		Conv:     "NOT-A-UUID",
		State:    "sleeping",
		Evidence: []string{"draft_cleared", "", "  ", "bubble\x00+1", strings.Repeat("长", 500)},
		Ms:       -5,
	}
	got := in.Sanitized()
	if strings.ContainsAny(got.Msg, "\x1b\n\u202e") || !strings.HasPrefix(got.Msg, "已发送") {
		t.Errorf("Msg 没有净化: %q", got.Msg)
	}
	if got.Conv != "" {
		t.Errorf("非法会话编号应被丢弃: %q", got.Conv)
	}
	if got.State != "" {
		t.Errorf("未知状态应被丢弃: %q", got.State)
	}
	if len(got.Evidence) != 3 || got.Evidence[0] != "draft_cleared" || got.Evidence[1] != "bubble+1" {
		t.Errorf("证据净化不对: %q", got.Evidence)
	}
	if n := len([]rune(got.Evidence[2])); n != MaxGuiEvidenceRunes {
		t.Errorf("单条证据应截到 %d 个字符，实际 %d", MaxGuiEvidenceRunes, n)
	}
	if got.Ms != 0 {
		t.Errorf("负耗时应归零: %d", got.Ms)
	}

	many := GuiRes{Outcome: GuiOutcomeSent, Conv: guiTestConv, State: GuiStateRunning, Ms: 1 << 40}
	for i := 0; i < 50; i++ {
		many.Evidence = append(many.Evidence, "e")
	}
	got = many.Sanitized()
	if len(got.Evidence) != MaxGuiEvidence {
		t.Errorf("证据条数应封顶 %d，实际 %d", MaxGuiEvidence, len(got.Evidence))
	}
	if got.Conv != guiTestConv || got.State != GuiStateRunning {
		t.Errorf("合法的会话编号与状态应保留: %+v", got)
	}
	if got.Ms != maxGuiMs {
		t.Errorf("耗时应夹在 %d: %d", maxGuiMs, got.Ms)
	}
}

func TestGuiProbeSanitized(t *testing.T) {
	probe := &GuiProbe{
		Reachable: true,
		Browser:   "Chrome/148.0.7778.280\x00",
		Pages:     -3,
		Selectors: "v1",
		Selected:  "not a valid id!",
		Blockers:  1 << 40,
		Checks:    []GuiCheck{{Name: "", Want: "=1", Got: 1, OK: true}, {Name: "sidebar", Want: "=1", Got: 1, OK: true}},
		Rows: []GuiProbeRow{
			{ID: guiTestConv, Repo: guiTestRepo, State: "In progress\u202e", Selected: true, Mounted: true},
			{ID: "bad id", State: "Completed"},
			{ID: "", State: "Completed"},
			{ID: strings.Repeat("a", 65)},
		},
		Repos:     []GuiProbeRepo{{Repo: "", Rows: 1}, {Repo: guiTestRepo, Rows: -1, NewAgents: 1}},
		Composers: []GuiProbeComposer{{Conv: guiTestConv, Draft: true, Submit: "Send message", SubmitState: "active"}},
	}
	got := GuiRes{Outcome: GuiOutcomeRead, Probe: probe}.Sanitized().Probe
	if got == nil {
		t.Fatal("probe 丢了")
	}
	if got.Pages != 0 || got.Blockers != maxGuiCount || got.Selected != "" {
		t.Errorf("计数与编号净化不对: pages=%d blockers=%d selected=%q", got.Pages, got.Blockers, got.Selected)
	}
	if strings.ContainsRune(got.Browser, 0) {
		t.Errorf("Browser 没有净化: %q", got.Browser)
	}
	if len(got.Checks) != 1 || got.Checks[0].Name != "sidebar" {
		t.Errorf("空名字的自检应丢弃: %+v", got.Checks)
	}
	if len(got.Rows) != 1 || got.Rows[0].ID != guiTestConv || strings.Contains(got.Rows[0].State, "\u202e") || !got.Rows[0].Selected || !got.Rows[0].Mounted {
		t.Errorf("行净化不对: %+v", got.Rows)
	}
	if got.RowsTotal != 1 {
		t.Errorf("RowsTotal 至少等于保留的行数: %d", got.RowsTotal)
	}
	if len(got.Repos) != 1 || got.Repos[0].Rows != 0 || got.Repos[0].NewAgents != 1 {
		t.Errorf("仓库分组净化不对: %+v", got.Repos)
	}
	if len(got.Composers) != 1 || !got.Composers[0].Draft || got.Composers[0].Submit != "Send message" {
		t.Errorf("输入框摘要不对: %+v", got.Composers)
	}

	// 失败的动作也可以带快照（用于校准）。
	failed := GuiRes{Outcome: GuiOutcomeNotSent, Code: GuiErrAmbiguousPage, Probe: &GuiProbe{Reachable: true, Pages: 2}}.Sanitized()
	if failed.Probe == nil || failed.Probe.Pages != 2 {
		t.Errorf("失败应答应保留快照: %+v", failed.Probe)
	}
}

func TestGuiProbeCaps(t *testing.T) {
	p := &GuiProbe{Reachable: true, Pages: 1}
	for i := 0; i < 3*MaxGuiProbeRows; i++ {
		p.Rows = append(p.Rows, GuiProbeRow{ID: guiTestConv, State: "Completed"})
	}
	for i := 0; i < 3*MaxGuiProbeRepos; i++ {
		p.Repos = append(p.Repos, GuiProbeRepo{Repo: guiTestRepo})
	}
	for i := 0; i < 3*MaxGuiProbeChecks; i++ {
		p.Checks = append(p.Checks, GuiCheck{Name: "x", Want: "=1", Got: 1, OK: true})
	}
	for i := 0; i < 3*MaxGuiProbeComposers; i++ {
		p.Composers = append(p.Composers, GuiProbeComposer{Conv: guiTestConv})
	}
	p.RowsTotal = 3 * MaxGuiProbeRows
	got := GuiRes{Outcome: GuiOutcomeRead, Probe: p}.Sanitized().Probe
	if len(got.Rows) != MaxGuiProbeRows || len(got.Repos) != MaxGuiProbeRepos || len(got.Checks) != MaxGuiProbeChecks || len(got.Composers) != MaxGuiProbeComposers {
		t.Fatalf("条目数应封顶: rows=%d repos=%d checks=%d composers=%d", len(got.Rows), len(got.Repos), len(got.Checks), len(got.Composers))
	}
	if got.RowsTotal != 3*MaxGuiProbeRows {
		t.Errorf("RowsTotal 要保留真实总数，让读的人看出被截断了: %d", got.RowsTotal)
	}
}

// 最坏情形：每个字段都写满、全是三字节字符。序列化后必须低于 Hub 读取端的帧上限，否则 Hub 会直接断开这条 Agent 连接。
func TestGuiResWorstCaseFitsControlFrame(t *testing.T) {
	long := strings.Repeat("长", 1000)
	p := &GuiProbe{Reachable: true, Pages: 1, Browser: long, Selectors: long, Selected: guiTestConv, RowsTotal: 5000}
	for i := 0; i < 5*MaxGuiProbeRows; i++ {
		p.Rows = append(p.Rows, GuiProbeRow{ID: strings.Repeat("a", 64), Repo: "repo:" + strings.Repeat("长", 190), State: long, Selected: true, Mounted: true})
	}
	for i := 0; i < 5*MaxGuiProbeRepos; i++ {
		p.Repos = append(p.Repos, GuiProbeRepo{Repo: "repo:" + strings.Repeat("长", 190), Rows: maxGuiCount, NewAgents: maxGuiCount})
	}
	for i := 0; i < 5*MaxGuiProbeChecks; i++ {
		p.Checks = append(p.Checks, GuiCheck{Name: long, Want: long, Got: maxGuiCount, OK: true})
	}
	for i := 0; i < 5*MaxGuiProbeComposers; i++ {
		p.Composers = append(p.Composers, GuiProbeComposer{Conv: strings.Repeat("a", 64), Draft: true, Submit: long, SubmitState: long})
	}
	res := GuiRes{Outcome: GuiOutcomeRead, Msg: long, Conv: guiTestConv, State: GuiStateStopped, Ms: maxGuiMs, Probe: p}
	for i := 0; i < 5*MaxGuiEvidence; i++ {
		res.Evidence = append(res.Evidence, long)
	}
	got := res.Sanitized()
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > MaxGuiResBytes {
		t.Fatalf("净化后的应答 %d 字节，超过 MaxGuiResBytes=%d", len(raw), MaxGuiResBytes)
	}
	if MaxGuiResBytes >= MaxControlFrame {
		t.Fatalf("MaxGuiResBytes(%d) 必须小于 MaxControlFrame(%d)", MaxGuiResBytes, MaxControlFrame)
	}
	if got.Outcome != GuiOutcomeRead || !got.OK {
		t.Errorf("削减不能改变结果语义: %+v", got)
	}
	if got.Probe != nil && got.Probe.RowsTotal != 5000 {
		t.Errorf("削减后 RowsTotal 仍要保留真实总数: %d", got.Probe.RowsTotal)
	}

	// 一个把 Msg 写成巨型文本、并带满证据的 sent 应答：同样必须收敛，且 sent 不变。
	huge := GuiRes{Outcome: GuiOutcomeSent, Msg: strings.Repeat("长", 100000)}
	for i := 0; i < 1000; i++ {
		huge.Evidence = append(huge.Evidence, long)
	}
	g2 := huge.Sanitized()
	raw, _ = json.Marshal(g2)
	if len(raw) > MaxGuiResBytes || g2.Outcome != GuiOutcomeSent {
		t.Fatalf("巨型应答没有收敛: %d 字节, outcome=%q", len(raw), g2.Outcome)
	}
}

// 错误码集合是协议的一部分：新增或改名都要同步设计稿与 Hub 的展示，所以锁死数量与互不重复。
func TestGuiErrCodesStable(t *testing.T) {
	want := []string{
		GuiErrBadRequest, GuiErrDisabled, GuiErrOpNotAllowed, GuiErrDenied, GuiErrBusy,
		GuiErrBadEndpoint, GuiErrNoEndpoint, GuiErrNoPage, GuiErrAmbiguousPage,
		GuiErrSelectorInvalid, GuiErrSelectorMissing, GuiErrSelectorAmbiguous,
		GuiErrNoSuchConversation, GuiErrRepoMismatch, GuiErrRepoNotFound, GuiErrNotSelected, GuiErrShellNotMounted,
		GuiErrConversationBusy, GuiErrConversationStateUnknown, GuiErrDraftPresent, GuiErrForegroundDraft, GuiErrBlockedDialog,
		GuiErrFocusFailed, GuiErrInputFailed, GuiErrSendDisabled,
		GuiErrNewAgentMissing, GuiErrNewAgentAmbiguous, GuiErrNewAgentDisabled, GuiErrNewComposerMissing,
		GuiErrNewIDUnresolved, GuiErrNewIDAmbiguous,
		GuiErrLocalIO, GuiErrOutcomeUnknown, GuiErrDuplicate, GuiErrTimeout, GuiErrCDP,
	}
	seen := map[string]bool{}
	for _, c := range want {
		if c == "" || seen[c] {
			t.Fatalf("错误码为空或重复: %q", c)
		}
		seen[c] = true
		if !ValidGuiErr(c) {
			t.Errorf("%q 应在已知集合里", c)
		}
	}
	if len(guiErrCodes) != len(want) {
		t.Fatalf("已知集合有 %d 个，常量清单有 %d 个——两处要同步", len(guiErrCodes), len(want))
	}
	if ValidGuiErr("") || ValidGuiErr("nope") {
		t.Error("空串与未知码不应被认为合法")
	}
}

func TestGuiOpsAndTypes(t *testing.T) {
	if TGuiReq != "gui_req" || TGuiRes != "gui_res" {
		t.Fatalf("帧类型名是线格式的一部分: %q %q", TGuiReq, TGuiRes)
	}
	for _, op := range GuiOps {
		if !ValidGuiOp(op) {
			t.Errorf("%q 应合法", op)
		}
	}
	if ValidGuiOp("") || ValidGuiOp("Resume") || ValidGuiOp("click") {
		t.Error("未知动作不应合法")
	}
	if got := strings.Join(GuiOps, ","); got != "probe,resume,new" {
		t.Fatalf("规范顺序变了: %s", got)
	}
}
