//go:build linux

package guiwake

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 只读勘察的集成测试：目标始终是 testdata/fake-agents.html 里的「假 Cursor Agents 页面」（共用的无头 Chrome），绝不碰真实的 Cursor。
// 页面的 cfg.picker 提供「新会话工具栏」：Environment 菜单、Folder 列表（带搜索框、可滚动选项与「Add folder…」入口）与 Attach file 按钮。

// surveyBase 是每个用例的默认页面：两个会话，选中第一个，带新会话工具栏。
func surveyBase(extra map[string]any) map[string]any {
	cfg := map[string]any{"convs": convsCfg(idA, idB), "selected": idA, "picker": map[string]any{"folders": 8}}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func (s *scene) surveyOpts(mod func(*SurveyOptions)) SurveyOptions {
	o := SurveyOptions{
		Endpoint: fmt.Sprintf("http://127.0.0.1:%d", s.env.port), Repo: testRepo, Yes: true, Expand: SurveyExpandAuto, Timeout: 6 * time.Second,
	}
	if mod != nil {
		mod(&o)
	}
	return o
}

func (s *scene) survey(o SurveyOptions, sio SurveyIO) (*SurveyReport, int) {
	s.t.Helper()
	if sio.Log == nil {
		sio.Log = func(string) {}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	return RunSurvey(ctx, o, sio)
}

func (s *scene) noHelperLeft() {
	s.t.Helper()
	var typ string
	s.eval("typeof window.__rmSurvey", &typ)
	if typ != "undefined" {
		s.t.Errorf("页面里的辅助对象应已删除，实际 typeof = %s", typ)
	}
}

// 报告里不能出现的东西：真实的仓库分组名、会话编号、目录路径、会话行的标题文字（normal 遮盖）。
func assertNoSurveyLeaks(t *testing.T, rep *SurveyReport) {
	t.Helper()
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"relaymesh-private", "11111111-1111-4111", "22222222-2222-4222", "/home/user/projects", "conversation "} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("报告里不该出现 %q：%s", bad, raw)
		}
	}
}

func (s *scene) targetIDs() []string {
	s.t.Helper()
	list, err := newEndpoint(s.env.port).list(context.Background())
	if err != nil {
		s.t.Fatalf("读调试目标失败：%v", err)
	}
	var ids []string
	for _, tg := range list {
		ids = append(ids, tg.ID)
	}
	return ids
}

func (s *scene) closeTarget(id string) {
	if r, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/close/%s", s.env.port, id)); err == nil {
		_ = r.Body.Close()
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestSurveyFullFlow(t *testing.T) {
	s := newScene(t, surveyBase(nil))
	rep, code := s.survey(s.surveyOpts(nil), SurveyIO{})
	if code != 0 {
		t.Fatalf("code=%d anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	if rep.Result != SurveyResultOK {
		t.Errorf("result=%s", rep.Result)
	}
	if rep.Preflight["ok"] != true || rep.Preflight["rows"] != 2 {
		t.Errorf("预检：%+v", rep.Preflight)
	}
	if tg, _ := rep.Preflight["targetGroup"].(map[string]any); tg["found"] != 1 || tg["newAgents"] != 1 {
		t.Errorf("目标分组：%+v", rep.Preflight["targetGroup"])
	}
	if rep.NewComposer["found"] != true {
		t.Fatalf("新输入框：%+v", rep.NewComposer)
	}
	skel, _ := json.Marshal(rep.NewComposer["skeleton"])
	if !strings.Contains(string(skel), `"hp":"listbox"`) || !strings.Contains(string(skel), `"hp":"menu"`) {
		t.Errorf("骨架里应有两个带 aria-haspopup 的控件：%s", skel)
	}
	if len(rep.Candidates) != 2 {
		t.Fatalf("候选控件应有 2 个，实际 %d", len(rep.Candidates))
	}
	if raw, _ := json.Marshal(rep.Candidates); strings.Contains(string(raw), `"raw"`) {
		t.Errorf("候选里不该带原文：%s", raw)
	}
	if len(rep.Expansions) != 2 {
		t.Fatalf("展开记录应有 2 条，实际 %d", len(rep.Expansions))
	}
	envEx, dirEx := rep.Expansions[0], rep.Expansions[1]
	if envEx.Opened == nil || !*envEx.Opened || envEx.Popup == nil || envEx.Popup.Options != 2 || envEx.ClosedBy == nil || *envEx.ClosedBy != "toggle" {
		t.Errorf("Environment 菜单：%+v popup=%+v", envEx, envEx.Popup)
	}
	if dirEx.Opened == nil || !*dirEx.Opened || dirEx.Popup == nil {
		t.Fatalf("Folder 列表没展开：%+v", dirEx)
	}
	if dirEx.Popup.Options != 9 { // 8 个目录 + 「Add folder…」
		t.Errorf("Folder 弹层选项数 %d，期望 9", dirEx.Popup.Options)
	}
	if !dirEx.Popup.HasSearch || dirEx.Popup.ScrollContainers < 1 {
		t.Errorf("Folder 弹层应有搜索框与滚动容器：%+v", dirEx.Popup)
	}
	hasAdd := false
	for _, e := range dirEx.Popup.Entries {
		if e.Kind == "add" {
			hasAdd = true
		}
	}
	if !hasAdd {
		t.Errorf("应识别出「添加」类入口：%+v", dirEx.Popup.Entries)
	}
	if dirEx.ClosedBy == nil || *dirEx.ClosedBy != "toggle" || len(dirEx.NewTargets) != 0 {
		t.Errorf("Folder 收起方式 / 新目标：%v %v", dirEx.ClosedBy, dirEx.NewTargets)
	}
	if rep.AddProbe != nil {
		t.Errorf("没开 ProbeAddEntry 就不该有 addProbe：%+v", rep.AddProbe)
	}
	h1 := false
	for _, h := range rep.Hints {
		if strings.Contains(h, "H1") {
			h1 = true
		}
	}
	if !h1 {
		t.Errorf("应给出 H1 的线索：%v", rep.Hints)
	}
	if rep.Restore["selectionRestored"] != true || rep.Restore["sameRowSet"] != true || rep.Restore["leftoverComposer"] != false {
		t.Errorf("恢复：%+v", rep.Restore)
	}
	if len(rep.Anomalies) != 0 {
		t.Errorf("不该有异常：%+v", rep.Anomalies)
	}
	assertNoSurveyLeaks(t, rep)

	st := s.state()
	if st.Selected == nil || *st.Selected != idA {
		t.Errorf("页面应选回原来的会话：%v", st.Selected)
	}
	if len(st.Sent) != 0 || st.Inputs != 0 || st.NewComposer != nil {
		t.Errorf("不该发出消息、不该有任何输入、新输入框应已消失：sent=%v inputs=%d newComposer=%v", st.Sent, st.Inputs, st.NewComposer)
	}
	if st.Picker.Popup != nil || st.Picker.Attach != 0 || st.Picker.Add != 0 || st.Picker.Option != 0 || st.Picker.Folder != "Pick a folder" {
		t.Errorf("不该点任何选项 / 添加入口 / 附件：%+v", st.Picker)
	}
	s.noHelperLeft()
}

func TestSurveyExpandNone(t *testing.T) {
	s := newScene(t, surveyBase(nil))
	rep, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.Expand = SurveyExpandNone }), SurveyIO{})
	if code != 0 {
		t.Fatalf("code=%d anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	if len(rep.Candidates) != 2 || len(rep.Expansions) != 0 || rep.NewComposer["found"] != true || rep.Restore["selectionRestored"] != true {
		t.Errorf("candidates=%d expansions=%d newComposer=%+v restore=%+v", len(rep.Candidates), len(rep.Expansions), rep.NewComposer, rep.Restore)
	}
	st := s.state()
	if st.Picker.Popup != nil || st.Picker.Option+st.Picker.Add+st.Picker.Attach != 0 {
		t.Errorf("不该展开任何控件：%+v", st.Picker)
	}
}

// 没有 Ask、没有 --expand：默认是 none（非交互不展开）。
func TestSurveyDefaultExpandIsNoneWithoutAsk(t *testing.T) {
	s := newScene(t, surveyBase(nil))
	rep, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.Expand = "" }), SurveyIO{})
	if code != 0 || len(rep.Expansions) != 0 || rep.Mode["expand"] != SurveyExpandNone {
		t.Fatalf("code=%d expansions=%d mode=%v", code, len(rep.Expansions), rep.Mode["expand"])
	}
	if st := s.state(); st.Picker.Popup != nil {
		t.Errorf("不该展开：%+v", st.Picker)
	}
}

func TestSurveyProbeAddEntry(t *testing.T) {
	s := newScene(t, surveyBase(map[string]any{"picker": map[string]any{"folders": 3, "addOpens": "window"}}))
	before := s.targetIDs()
	rep, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.ProbeAddEntry = true }), SurveyIO{})
	for _, id := range s.targetIDs() {
		if !contains(before, id) {
			defer s.closeTarget(id) // 点了「Add folder…」会 window.open 出一个新页面：测完关掉（只关自己开出来的）
		}
	}
	if code != 0 {
		t.Fatalf("code=%d anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	if rep.AddProbe == nil {
		t.Fatal("应有 addProbe")
	}
	nt, _ := rep.AddProbe["newTargets"].([]SurveyTargetBrief)
	if len(nt) != 1 || nt[0].Type != "page" || nt[0].URL != "about" {
		t.Errorf("新目标：%+v", rep.AddProbe["newTargets"])
	}
	if rep.AddProbe["leftOpen"] != 1 || rep.AddProbe["pageResponsive"] != true {
		t.Errorf("addProbe：%+v", rep.AddProbe)
	}
	h2 := false
	for _, h := range rep.Hints {
		if strings.Contains(h, "H2") {
			h2 = true
		}
	}
	if !h2 {
		t.Errorf("应有 H2 的线索：%v", rep.Hints)
	}
	for _, e := range rep.Expansions {
		if len(e.NewTargets) != 0 {
			t.Errorf("新目标只算在「添加」探测上，不重复报给展开：%+v", e.NewTargets)
		}
	}
	st := s.state()
	if st.Picker.Add != 1 || st.Picker.Option != 0 || st.Picker.Attach != 0 || st.Selected == nil || *st.Selected != idA {
		t.Errorf("只该点一次「添加」入口，不选任何选项：%+v selected=%v", st.Picker, st.Selected)
	}
}

func TestSurveyPopupNeverClosesStopsAndRestores(t *testing.T) {
	s := newScene(t, surveyBase(map[string]any{"picker": map[string]any{"folders": 3, "neverClose": true}}))
	rep, code := s.survey(s.surveyOpts(nil), SurveyIO{})
	if code != 1 {
		t.Fatalf("code=%d，期望 1：anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	found := false
	for _, a := range rep.Anomalies {
		if a.Code == "popup_not_closed" {
			found = true
		}
	}
	if !found {
		t.Errorf("应有 popup_not_closed：%+v", rep.Anomalies)
	}
	if len(rep.Expansions) != 1 {
		t.Errorf("第一个收不起来就不再展开第二个：%d", len(rep.Expansions))
	}
	if rep.Restore["selectionRestored"] != true {
		t.Errorf("恢复：%+v", rep.Restore)
	}
	st := s.state()
	if st.Selected == nil || *st.Selected != idA || st.Picker.Popup != nil || st.NewComposer != nil {
		t.Errorf("窗口应恢复原样：selected=%v popup=%v newComposer=%v", st.Selected, st.Picker.Popup, st.NewComposer)
	}
	s.noHelperLeft()
}

// 弹层盖住了触发控件（模拟模态弹层）：再点触发控件点不到——不硬点别处，停手、如实报告，并通过点回原来的会话行把窗口恢复原样。
func TestSurveyTriggerCoveredStopsWithoutBlindClicksAndRestores(t *testing.T) {
	s := newScene(t, surveyBase(map[string]any{"picker": map[string]any{"folders": 3, "coverTrigger": true}}))
	rep, code := s.survey(s.surveyOpts(nil), SurveyIO{})
	if code != 1 {
		t.Fatalf("code=%d，期望 1：anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	found := false
	for _, a := range rep.Anomalies {
		if a.Code == "popup_not_closed" && strings.Contains(a.Detail, "点不到") {
			found = true
		}
	}
	if !found {
		t.Errorf("应报 popup_not_closed 并写明触发控件点不到：%+v", rep.Anomalies)
	}
	if len(rep.Expansions) != 1 || rep.Expansions[0].ClosedBy == nil || *rep.Expansions[0].ClosedBy != "none" {
		t.Errorf("只展开了第一个，且没收起来：%+v", rep.Expansions)
	}
	if rep.Restore["selectionRestored"] != true || rep.Restore["leftoverComposer"] != false {
		t.Errorf("恢复：%+v", rep.Restore)
	}
	st := s.state()
	if st.Selected == nil || *st.Selected != idA || st.Picker.Popup != nil || st.NewComposer != nil || st.Picker.Option+st.Picker.Add+st.Picker.Attach != 0 {
		t.Errorf("窗口应恢复原样，且没有点任何选项：%+v selected=%v newComposer=%v", st.Picker, st.Selected, st.NewComposer)
	}
	s.noHelperLeft()
}

func TestSurveyNoSelectionLeavesComposerAndSaysSo(t *testing.T) {
	s := newScene(t, surveyBase(map[string]any{"selected": nil}))
	rep, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.Expand = SurveyExpandNone }), SurveyIO{})
	if code != 1 {
		t.Fatalf("code=%d，期望 1：anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	found := false
	for _, a := range rep.Anomalies {
		if a.Code == "leftover_composer" {
			found = true
		}
	}
	if !found || rep.Restore["leftoverComposer"] != true {
		t.Errorf("应如实报 leftover_composer：%+v restore=%+v", rep.Anomalies, rep.Restore)
	}
	if s.state().NewComposer == nil {
		t.Error("勘察前没有选中的会话，空的新输入框没法自动收，页面里应还在")
	}
	s.reset(surveyBase(nil)) // 收拾现场
}

func TestSurveyAskMode(t *testing.T) {
	s := newScene(t, surveyBase(nil))
	var asked []string
	answers := []bool{true, true, false} // 开头的确认 → 是；第一个控件 → 是；第二个控件 → 否
	rep, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.Yes, o.Expand = false, SurveyExpandAsk }), SurveyIO{Ask: func(q string) bool {
		asked = append(asked, q)
		a := answers[0]
		answers = answers[1:]
		return a
	}})
	if code != 0 {
		t.Fatalf("code=%d anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	if len(asked) != 3 || !strings.Contains(asked[0], "New Agent") || !strings.Contains(asked[1], "Environment") || !strings.Contains(asked[2], "Folder") {
		t.Fatalf("询问里应给出控件的 aria-label：%q", asked)
	}
	if len(rep.Expansions) != 2 || !rep.Expansions[0].Confirmed || rep.Expansions[1].Confirmed || rep.Expansions[1].Opened != nil {
		t.Errorf("展开记录：%+v", rep.Expansions)
	}
	assertNoSurveyLeaks(t, rep)
	if s.state().Picker.Popup != nil {
		t.Error("弹层应已收起")
	}

	// 开头的确认回答「否」：什么都不点
	s.reset(surveyBase(nil))
	no, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.Yes = false }), SurveyIO{Ask: func(string) bool { return false }})
	if no.Result != SurveyResultCancelled || code != 0 {
		t.Errorf("result=%s code=%d", no.Result, code)
	}
	st := s.state()
	if st.NewComposer != nil || st.Selected == nil || *st.Selected != idA {
		t.Errorf("开头回答「否」：什么都不该点：newComposer=%v selected=%v", st.NewComposer, st.Selected)
	}
}

// 没加 Yes 且没有可问的人（Ask 为 nil，例如被脚本或 ExecMesh 运行）：只做预检，什么都不点。
func TestSurveyPreflightOnlyWithoutYesAndAsk(t *testing.T) {
	s := newScene(t, surveyBase(nil))
	rep, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.Yes = false }), SurveyIO{})
	if code != 0 || rep.Result != SurveyResultPreflightOnly {
		t.Fatalf("code=%d result=%s", code, rep.Result)
	}
	if rep.Preflight["ok"] != true || rep.NewComposer != nil || len(rep.Expansions) != 0 {
		t.Errorf("预检应通过、且什么都没点：%+v", rep)
	}
	if s.state().NewComposer != nil {
		t.Error("不该点 New Agent")
	}
	s.noHelperLeft()
}

// 预检拒绝：一律什么都不点（退出码 2）。
func TestSurveyPreflightRefusals(t *testing.T) {
	cases := []struct {
		name   string
		cfg    map[string]any
		mod    func(*SurveyOptions)
		reason string
	}{
		{"有对话框挡着", surveyBase(map[string]any{"blocker": true}), nil, "blocked_dialog"},
		{"某个输入框里有草稿", surveyBase(map[string]any{"drafts": map[string]any{idA: "half typed"}}), nil, "draft_present"},
		{"目标仓库分组不存在", surveyBase(nil), func(o *SurveyOptions) { o.Repo = "repo:github.com/other/none" }, "repo_not_found"},
		{"New Agent 按钮不可用", surveyBase(map[string]any{"newAgentDisabled": true}), nil, "new_agent_disabled"},
		{"分组里有两个 New Agent 按钮", surveyBase(map[string]any{"newAgentButtons": 2}), nil, "new_agent_ambiguous"},
		{"侧栏容器不止一个", surveyBase(map[string]any{"sidebars": 2}), nil, "sidebar_count_2"},
		{"没给 --repo", surveyBase(nil), func(o *SurveyOptions) { o.Repo = "" }, "no_repo_given"},
		{"有两个仓库分组同名（大小写不同也算同一个）", surveyBase(map[string]any{"repos": []string{testRepo, strings.ToUpper(testRepo)}}), nil, "repo_ambiguous"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScene(t, c.cfg)
			rep, code := s.survey(s.surveyOpts(c.mod), SurveyIO{})
			if code != 2 || rep.Result != SurveyResultRefused {
				t.Fatalf("code=%d result=%s reasons=%v", code, rep.Result, rep.Preflight["reasons"])
			}
			if reasons, _ := rep.Preflight["reasons"].([]string); !contains(reasons, c.reason) {
				t.Fatalf("%s ∉ %v", c.reason, rep.Preflight["reasons"])
			}
			if len(rep.Expansions) != 0 || rep.NewComposer != nil {
				t.Error("拒绝之后不该有勘察内容")
			}
			st := s.state()
			if st.NewComposer != nil || st.Inputs != 0 || len(st.Sent) != 0 {
				t.Errorf("什么都不该点：%+v", st)
			}
			if st.Selected == nil || *st.Selected != idA {
				t.Errorf("选中的会话不该变：%v", st.Selected)
			}
			s.noHelperLeft() // 拒绝之后也要把页面里的辅助对象删掉
		})
	}
}

// 遮盖：all 只留结构（文字全是 {m,n}）；none 记原文。
func TestSurveyRedaction(t *testing.T) {
	s := newScene(t, surveyBase(nil))
	all, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.Redact = SurveyRedactAll }), SurveyIO{})
	if code != 0 {
		t.Fatalf("all：code=%d anomalies=%+v error=%q", code, all.Anomalies, all.Error)
	}
	rawAll, _ := json.Marshal(all)
	if strings.Contains(string(rawAll), `"tx":"Local"`) || strings.Contains(string(rawAll), `"a":"Folder"`) {
		t.Errorf("all：不该有任何明文标签：%s", rawAll)
	}
	if !strings.Contains(string(rawAll), `"m":"text"`) {
		t.Errorf("all：文字应只留 {m,n} 形态：%s", rawAll)
	}
	assertNoSurveyLeaks(t, all)

	s.reset(surveyBase(nil))
	none, code := s.survey(s.surveyOpts(func(o *SurveyOptions) { o.Redact = SurveyRedactNone }), SurveyIO{})
	if code != 0 {
		t.Fatalf("none：code=%d anomalies=%+v error=%q", code, none.Anomalies, none.Error)
	}
	rawNone, _ := json.Marshal(none)
	if !strings.Contains(string(rawNone), "/home/user/projects/p1") || !strings.Contains(string(rawNone), `"a":"Folder"`) {
		t.Errorf("none：应记原文：%s", rawNone)
	}
}

// 排除词：名字像「分享 / 删除 / 发送 / 关闭」的控件默认不展开（可能真的做事），AlsoExpand 明确匹配了才展开。
func TestSurveyExcludedControlsOnlyWithAlsoExpand(t *testing.T) {
	cfg := surveyBase(map[string]any{"picker": map[string]any{"folders": 3, "shareMenu": true}})
	s := newScene(t, cfg)
	rep, code := s.survey(s.surveyOpts(nil), SurveyIO{})
	if code != 0 {
		t.Fatalf("code=%d anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	if len(rep.Candidates) != 3 || !rep.Candidates[2].Excluded || rep.Candidates[0].Excluded || rep.Candidates[1].Excluded {
		t.Fatalf("候选：应有 3 个，只有 Share 被排除：%+v", rep.Candidates)
	}
	if len(rep.Expansions) != 2 || s.state().Picker.Share != 0 {
		t.Errorf("默认不展开被排除的控件：expansions=%d share=%d", len(rep.Expansions), s.state().Picker.Share)
	}

	s.reset(cfg)
	rep, code = s.survey(s.surveyOpts(func(o *SurveyOptions) { o.AlsoExpand = "^share$" }), SurveyIO{})
	if code != 0 {
		t.Fatalf("also：code=%d anomalies=%+v error=%q", code, rep.Anomalies, rep.Error)
	}
	st := s.state()
	if len(rep.Expansions) != 3 || st.Picker.Share != 1 || st.Picker.Option != 0 || st.Picker.Popup != nil {
		t.Errorf("匹配了才展开，且只展开不选择：expansions=%d picker=%+v", len(rep.Expansions), st.Picker)
	}
	if last := rep.Expansions[2]; last.Opened == nil || !*last.Opened || last.ClosedBy == nil || *last.ClosedBy != "toggle" {
		t.Errorf("Share 菜单应展开后再点一次触发控件收起：%+v", last)
	}
}

// 两个标题都含「Cursor Agents」的页面：不知道该连哪个，拒绝（退出码 2）。
func TestSurveyRefusesAmbiguousPage(t *testing.T) {
	s := newScene(t, surveyBase(nil))
	newScene(t, surveyBase(nil)) // 第二个同样标题的页面
	rep, code := s.survey(s.surveyOpts(nil), SurveyIO{})
	if code != 2 || rep.Result != SurveyResultRefused {
		t.Fatalf("code=%d result=%s", code, rep.Result)
	}
	if reasons, _ := rep.Preflight["reasons"].([]string); len(reasons) != 1 || reasons[0] != "ambiguous_page" {
		t.Errorf("reasons=%v", rep.Preflight["reasons"])
	}
	if s.state().NewComposer != nil {
		t.Error("什么都不该点")
	}
}

// 勘察中途被中断（Ctrl+C）：后续动作停止，但收尾仍用独立的 ctx 把窗口恢复原样、删掉页面里的辅助对象。
func TestSurveyInterruptedStillRestores(t *testing.T) {
	s := newScene(t, surveyBase(nil))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var fired atomic.Bool
	rep, code := RunSurvey(ctx, s.surveyOpts(nil), SurveyIO{Log: func(line string) {
		if strings.HasPrefix(line, "新输入框已出现") && fired.CompareAndSwap(false, true) {
			cancel() // 新输入框已经出现、窗口已经被点过：此刻中断
		}
	}})
	if !fired.Load() {
		t.Fatal("没走到点 New Agent 之后")
	}
	if code != 3 || rep.Result != SurveyResultError || rep.Error == "" {
		t.Fatalf("被中断应报意外错误（退出码 3）：code=%d result=%s error=%q", code, rep.Result, rep.Error)
	}
	if rep.Restore["attempted"] != true || rep.Restore["selectionRestored"] != true || rep.Restore["leftoverComposer"] != false {
		t.Errorf("恢复：%+v", rep.Restore)
	}
	st := s.state()
	if st.NewComposer != nil || st.Selected == nil || *st.Selected != idA || st.Inputs != 0 || len(st.Sent) != 0 {
		t.Errorf("窗口应恢复原样：%+v", st)
	}
	s.noHelperLeft()
}

// 没给 --repo（或给的不存在）：控制台里列出窗口里有的仓库分组，运行的人好照着写；报告里不出现它们。
func TestSurveyListsRepoGroupsOnConsoleOnly(t *testing.T) {
	for name, mod := range map[string]func(*SurveyOptions){
		"没给 --repo": func(o *SurveyOptions) { o.Repo = "" },
		"给的不存在":     func(o *SurveyOptions) { o.Repo = "repo:github.com/other/none" },
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, surveyBase(nil))
			var lines []string
			rep, code := s.survey(s.surveyOpts(mod), SurveyIO{Log: func(l string) { lines = append(lines, l) }})
			if code != 2 {
				t.Fatalf("code=%d", code)
			}
			joined := strings.Join(lines, "\n")
			if !strings.Contains(joined, "窗口里的仓库分组") || !strings.Contains(joined, testRepo) {
				t.Errorf("控制台应列出窗口里的仓库分组：\n%s", joined)
			}
			assertNoSurveyLeaks(t, rep) // 报告里没有仓库名
		})
	}
}

// ---------------------------------------------------------------- 对话框的计数口径（#331）
//
// 背景：#324 在真实窗口里点 New Agent 之后，旧口径（有宽高、非 display:none / visibility:hidden、元素自身 opacity>0）数到 1 个 role=dialog，
// 用户却什么都没看到。现在预检与收尾核对按「人眼可见、会挡住点击」的口径数；旧口径的个数（与 Agent 现行脚本一致）与每个命中元素的外形一并写进报告，
// 报告里不含文字内容。

func jsonStrings(v any) []string {
	var out []string
	if arr, ok := v.([]any); ok {
		for _, x := range arr {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// 看不见的 role=dialog 元素：旧口径数、新口径不数；每个元素只被它自己那一条信号排除；勘察照常通过。
func TestSurveyBlockerIgnoresInvisibleDialogs(t *testing.T) {
	ghosts := []string{"offscreen", "transparentParent", "ariaHiddenParent", "tiny", "clippedParent", "behind", "pointerNone"}
	s := newScene(t, surveyBase(map[string]any{"ghosts": ghosts}))
	rep, code := s.survey(s.surveyOpts(nil), SurveyIO{})
	if code != 0 || rep.Result != SurveyResultOK {
		t.Fatalf("看不见的元素不该挡住勘察：code=%d result=%s anomalies=%+v reasons=%v error=%q", code, rep.Result, rep.Anomalies, rep.Preflight["reasons"], rep.Error)
	}
	if rep.Preflight["blockers"] != 0 || rep.Preflight["blockersLoose"] != 7 {
		t.Fatalf("预检：人眼可见 0 个、旧口径 7 个，实际 %v / %v", rep.Preflight["blockers"], rep.Preflight["blockersLoose"])
	}
	list, _ := rep.Preflight["blockerList"].([]map[string]any)
	if len(list) != 6 { // 外形清单最多 6 个
		t.Fatalf("外形清单应截到 6 个，实际 %d", len(list))
	}
	want := map[string]string{
		"ghost-offscreen": "outside_window", "ghost-transparentParent": "transparent", "ghost-ariaHiddenParent": "aria_hidden",
		"ghost-tiny": "outside_window", "ghost-clippedParent": "covered_or_clipped", "ghost-behind": "covered_or_clipped",
	}
	for _, e := range list {
		cls := jsonStrings(e["c"])
		if len(cls) == 0 {
			t.Errorf("外形里应带类名：%+v", e)
			continue
		}
		why := jsonStrings(e["why"])
		if e["n"] != float64(0) || len(why) != 1 || why[0] != want[cls[0]] {
			t.Errorf("%s：期望 n=0、why=[%s]，实际 n=%v why=%v", cls[0], want[cls[0]], e["n"], why)
		}
		if e["r"] != "dialog" || e["al"] != float64(5) {
			t.Errorf("%s：role / aria-label 长度不对：%+v", cls[0], e)
		}
	}
	if rep.Restore["blockers"] != 0 || rep.Restore["blockersLoose"] != 7 {
		t.Errorf("收尾核对：%v / %v", rep.Restore["blockers"], rep.Restore["blockersLoose"])
	}
	hint := false
	for _, h := range rep.Hints {
		if strings.Contains(h, "旧口径") && strings.Contains(h, "7 个") {
			hint = true
		}
	}
	if !hint {
		t.Errorf("应给出「旧口径多数到 7 个看不见的元素」的线索：%v", rep.Hints)
	}
	if raw, _ := json.Marshal(rep); strings.Contains(string(raw), "GHOST-") {
		t.Errorf("报告里不能出现对话框的文字内容：%s", raw)
	}
	s.noHelperLeft()
}

// 真对话框照常数（预检拒绝、退出码 2）：整块的、淡入淡出中的半透明的都算；报告里只有外形，没有文字。
func TestSurveyBlockerCountsRealDialogs(t *testing.T) {
	cases := []struct {
		name string
		cfg  map[string]any
		text string
		op   float64
		tl   float64
	}{
		{"整块的对话框", map[string]any{"blocker": true}, "Are you sure?", 1, 13},
		{"淡入淡出中的半透明对话框", map[string]any{"fadingBlocker": true}, "Fading dialog", 0.5, 13},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScene(t, surveyBase(c.cfg))
			rep, code := s.survey(s.surveyOpts(nil), SurveyIO{})
			reasons, _ := rep.Preflight["reasons"].([]string)
			if code != 2 || rep.Result != SurveyResultRefused || !contains(reasons, "blocked_dialog") {
				t.Fatalf("code=%d result=%s reasons=%v", code, rep.Result, rep.Preflight["reasons"])
			}
			if rep.Preflight["blockers"] != 1 || rep.Preflight["blockersLoose"] != 1 {
				t.Fatalf("真对话框两个口径都该是 1：%v / %v", rep.Preflight["blockers"], rep.Preflight["blockersLoose"])
			}
			list, _ := rep.Preflight["blockerList"].([]map[string]any)
			if len(list) != 1 || list[0]["n"] != float64(1) || list[0]["why"] != nil {
				t.Fatalf("外形清单：%+v", list)
			}
			if list[0]["op"] != c.op || list[0]["tl"] != c.tl || list[0]["r"] != "dialog" {
				t.Errorf("外形：%+v（期望 op=%v tl=%v）", list[0], c.op, c.tl)
			}
			if raw, _ := json.Marshal(rep); strings.Contains(string(raw), c.text) {
				t.Errorf("报告里不能出现对话框的文字内容 %q：%s", c.text, raw)
			}
			if st := s.state(); st.NewComposer != nil || st.Inputs != 0 {
				t.Errorf("拒绝之后什么都不该点：%+v", st)
			}
			s.noHelperLeft()
		})
	}
}

// 收尾核对：点回原来的会话行之后弹出了真对话框 → blocker_after 异常（退出码 1），说明里有两个口径的个数，外形进 restore.blockerList。
func TestSurveyBlockerAfterRestoreIsAnomaly(t *testing.T) {
	s := newScene(t, surveyBase(map[string]any{"blockerAfterSelect": true}))
	rep, code := s.survey(s.surveyOpts(nil), SurveyIO{})
	if code != 1 || rep.Result != SurveyResultAnomalies {
		t.Fatalf("code=%d result=%s anomalies=%+v error=%q", code, rep.Result, rep.Anomalies, rep.Error)
	}
	var detail string
	for _, a := range rep.Anomalies {
		if a.Code == "blocker_after" {
			detail = a.Detail
		}
	}
	if !strings.Contains(detail, "人眼可见的对话框 1 个（旧口径 1 个）") {
		t.Errorf("blocker_after 的说明：%q（%+v）", detail, rep.Anomalies)
	}
	list, _ := rep.Restore["blockerList"].([]map[string]any)
	if len(list) != 1 || list[0]["n"] != float64(1) {
		t.Errorf("restore.blockerList：%+v", list)
	}
}
