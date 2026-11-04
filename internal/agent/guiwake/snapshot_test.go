package guiwake

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 快照上的判断函数都是纯函数：脚本只收集事实，「能不能动手」全由这里决定，所以逐个把边界锁住。

func TestJudgeState(t *testing.T) {
	sel := DefaultSelectors()
	send := &snapSubmit{Label: sel.SubmitSend, State: sel.SubmitActive}
	stop := &snapSubmit{Label: sel.SubmitStop}
	cases := []struct {
		name string
		row  string
		sub  *snapSubmit
		want string
	}{
		{"行文案=运行中", sel.StateRunning, send, termproto.GuiStateRunning},
		{"行文案=运行中且读不到按钮", sel.StateRunning, nil, termproto.GuiStateRunning},
		{"按钮=停止（行文案是已完成）", sel.StateDone, stop, termproto.GuiStateRunning},
		{"按钮=停止（行文案为空）", "", stop, termproto.GuiStateRunning},
		{"已完成且按钮=发送", sel.StateDone, send, termproto.GuiStateStopped},
		{"已完成但面板没挂载读不到按钮", sel.StateDone, nil, termproto.GuiStateUnknown},
		{"没见过的行文案", "Queued", send, termproto.GuiStateUnknown},
		{"行文案为空且按钮=发送", "", send, termproto.GuiStateUnknown},
		{"什么都读不到", "", nil, termproto.GuiStateUnknown},
		{"已完成但按钮文案没见过", sel.StateDone, &snapSubmit{Label: "Whatever"}, termproto.GuiStateStopped},
	}
	for _, c := range cases {
		if got := judgeState(sel, c.row, c.sub); got != c.want {
			t.Errorf("%s：得到 %q，想要 %q", c.name, got, c.want)
		}
	}
}

func TestJudgeState_UsesTheOwnersOverriddenWording(t *testing.T) {
	sel, err := DefaultSelectors().WithOverrides(map[string]string{"stateRunning": "进行中", "stateDone": "已完成", "submitStop": "停止"})
	if err != nil {
		t.Fatal(err)
	}
	if got := judgeState(sel, "进行中", nil); got != termproto.GuiStateRunning {
		t.Fatalf("自定义的运行文案应当生效：%q", got)
	}
	if got := judgeState(sel, "已完成", &snapSubmit{Label: sel.SubmitSend}); got != termproto.GuiStateStopped {
		t.Fatalf("自定义的完成文案应当生效：%q", got)
	}
	// 默认文案在自定义之后不再被认
	if got := judgeState(sel, "In progress", &snapSubmit{Label: sel.SubmitSend}); got != termproto.GuiStateUnknown {
		t.Fatalf("改了文案之后，旧文案不应再被识别：%q", got)
	}
}

func TestSubmitReady(t *testing.T) {
	sel := DefaultSelectors()
	good := snapSubmit{Label: sel.SubmitSend, State: sel.SubmitActive}
	if !submitReady(sel, &good) {
		t.Fatal("文案=发送、状态=可用、没禁用，应当可发送")
	}
	mut := func(f func(s *snapSubmit)) *snapSubmit { c := good; f(&c); return &c }
	for name, sub := range map[string]*snapSubmit{
		"没有按钮":    nil,
		"文案是停止":   mut(func(s *snapSubmit) { s.Label = sel.SubmitStop }),
		"文案为空":    mut(func(s *snapSubmit) { s.Label = "" }),
		"状态不是可用":  mut(func(s *snapSubmit) { s.State = "idle" }),
		"状态为空":    mut(func(s *snapSubmit) { s.State = "" }),
		"被禁用":     mut(func(s *snapSubmit) { s.Disabled = true }),
		"文案大小写不同": mut(func(s *snapSubmit) { s.Label = strings.ToUpper(sel.SubmitSend) }),
	} {
		if submitReady(sel, sub) {
			t.Errorf("%s：不应当判为可发送", name)
		}
	}
}

func readySnap(id string) *snapshot {
	return &snapshot{
		Sidebars: 1,
		Rows:     []snapRow{{ID: id, Selected: true, Trigger: true}},
		Shells:   []snapShell{{ID: id, Visible: true, Editors: 1}},
		Editors:  []snapEditor{{ID: id, Shell: id, Visible: true}},
	}
}

func TestTargetReady(t *testing.T) {
	if !readySnap(idA).targetReady(idA) {
		t.Fatal("行已选中、面板与输入框编号都对得上，应当就绪")
	}
	cases := map[string]func(s *snapshot){
		"行没有选中":      func(s *snapshot) { s.Rows[0].Selected = false },
		"没有这一行":      func(s *snapshot) { s.Rows = nil },
		"同编号的行有两个":   func(s *snapshot) { s.Rows = append(s.Rows, snapRow{ID: idA, Selected: true}) },
		"会话面板没挂载":    func(s *snapshot) { s.Shells = nil },
		"会话面板有两个":    func(s *snapshot) { s.Shells = append(s.Shells, snapShell{ID: idA, Editors: 1}) },
		"面板里没有输入框":   func(s *snapshot) { s.Shells[0].Editors = 0 },
		"面板里有两个输入框":  func(s *snapshot) { s.Shells[0].Editors = 2 },
		"输入框不可见":     func(s *snapshot) { s.Editors[0].Visible = false },
		"输入框编号对不上":   func(s *snapshot) { s.Editors[0].ID = idB },
		"同编号的输入框有两个": func(s *snapshot) { s.Editors = append(s.Editors, snapEditor{ID: idA, Visible: true}) },
	}
	for name, mut := range cases {
		s := readySnap(idA)
		mut(s)
		if s.targetReady(idA) {
			t.Errorf("%s：不应当判为就绪", name)
		}
	}
	if readySnap(idA).targetReady(idB) {
		t.Error("问的是另一个编号时不应就绪")
	}
}

func TestForegroundDraft(t *testing.T) {
	mk := func(rows []snapRow, eds ...snapEditor) *snapshot { return &snapshot{Rows: rows, Editors: eds} }
	selB := []snapRow{{ID: idB, Selected: true}}
	cases := []struct {
		name string
		s    *snapshot
		want bool
	}{
		{"前台是别的会话且有草稿", mk(selB, snapEditor{ID: idB, Draft: true}), true},
		{"前台是别的会话但没有草稿", mk(selB, snapEditor{ID: idB}), false},
		{"前台就是目标本身（草稿由我们的前缀判断另行处理）", mk([]snapRow{{ID: idA, Selected: true}}, snapEditor{ID: idA, Draft: true}), false},
		{"前台会话的输入框读不到：按没有草稿", mk(selB), false},
		{"没有选中的行", mk([]snapRow{{ID: idB}}, snapEditor{ID: idB, Draft: true}), false},
		{"别的会话有草稿但它不在前台", mk([]snapRow{{ID: idA, Selected: true}, {ID: idB}}, snapEditor{ID: idB, Draft: true}), false},
		{"选中了两行，其中一行有草稿", mk([]snapRow{{ID: idA, Selected: true}, {ID: idB, Selected: true}}, snapEditor{ID: idB, Draft: true}), true},
	}
	for _, c := range cases {
		if got := c.s.foregroundDraft(idA); got != c.want {
			t.Errorf("%s：得到 %v，想要 %v", c.name, got, c.want)
		}
	}
}

func TestNewEditorCandidates(t *testing.T) {
	s := &snapshot{Editors: []snapEditor{
		{ID: idA, Visible: true},  // 已有的：排除
		{ID: "", Visible: true},   // 没有编号属性的新输入框：候选
		{ID: idC, Visible: true},  // 编号不在 before 里：候选
		{ID: idB, Visible: false}, // 不可见：排除
		{ID: "", Visible: false},  // 不可见：排除
	}}
	got := s.newEditorCandidates(map[string]bool{idA: true})
	if len(got) != 2 || got[0].ID != "" || got[1].ID != idC {
		t.Fatalf("候选不对：%+v", got)
	}
}

func TestNewRowsAndRowIDs(t *testing.T) {
	s := &snapshot{Rows: []snapRow{{ID: idA}, {ID: idB}, {ID: idC}}}
	got := s.newRows(map[string]bool{idA: true, idB: true})
	if len(got) != 1 || got[0].ID != idC {
		t.Fatalf("新行不对：%+v", got)
	}
	if len(s.newRows(map[string]bool{idA: true, idB: true, idC: true})) != 0 {
		t.Fatal("全都在 before 里时不应有新行")
	}
	if ids := s.rowIDs(); strings.Join(ids, ",") != strings.Join([]string{idA, idB, idC}, ",") {
		t.Fatalf("rowIDs=%v", ids)
	}
	if !s.hasRow(idB) || s.hasRow("x") {
		t.Fatal("hasRow 不对")
	}
}

func TestRepoGroups_MatchIgnoringCase(t *testing.T) {
	s := &snapshot{Repos: []snapRepo{{Repo: "repo:github.com/Foo/Bar", Rows: 2}, {Repo: "repo:github.com/other/x"}}}
	if got := s.repoGroups("REPO:GITHUB.COM/foo/bar"); len(got) != 1 || got[0].Rows != 2 {
		t.Fatalf("应当忽略大小写匹配到一个分组：%+v", got)
	}
	if len(s.repoGroups("repo:github.com/foo")) != 0 {
		t.Fatal("前缀不算匹配")
	}
	s.Repos = append(s.Repos, snapRepo{Repo: "repo:github.com/foo/bar"})
	if len(s.repoGroups("repo:github.com/foo/bar")) != 2 {
		t.Fatal("同一个仓库出现两个分组时应当都返回（调用方据此判为有歧义）")
	}
}

func TestAnyOurs(t *testing.T) {
	if (&snapshot{Editors: []snapEditor{{ID: idA}, {ID: idB}}}).anyOurs() {
		t.Fatal("没有以我们的前缀开头的输入框")
	}
	if !(&snapshot{Editors: []snapEditor{{ID: idA}, {ID: idB, Ours: true}}}).anyOurs() {
		t.Fatal("有一个输入框以我们的前缀开头")
	}
}

func healthySnap() *snapshot {
	return &snapshot{
		Sidebars: 1,
		Rows: []snapRow{
			{ID: idA, Repo: "repo:x/a", State: "Completed", Selected: true, Trigger: true},
			{ID: idB, Repo: "repo:x/a", State: "In progress", Trigger: true},
		},
		Repos:   []snapRepo{{Repo: "repo:x/a", Rows: 2, NewAgents: 1, NewEnabled: 1}},
		Shells:  []snapShell{{ID: idA, Visible: true, Editors: 1, Bubbles: 4}},
		Editors: []snapEditor{{ID: idA, Shell: idA, Visible: true, Submit: &snapSubmit{Label: "Send message", State: "active"}}},
	}
}

func checkByName(p *termproto.GuiProbe, name string) *termproto.GuiCheck {
	for i := range p.Checks {
		if p.Checks[i].Name == name {
			return &p.Checks[i]
		}
	}
	return nil
}

func TestProbeOf_HealthySnapshotPassesEveryCheck(t *testing.T) {
	p := probeOf(healthySnap(), DefaultSelectors(), 1, "Chrome/148", "")
	if !p.Reachable || p.Browser != "Chrome/148" || p.Pages != 1 || p.Selectors != SelectorsVersion {
		t.Fatalf("基本信息不对：%+v", p)
	}
	for _, c := range p.Checks {
		if !c.OK {
			t.Errorf("健康的快照上自检 %s 不应失败：%+v", c.Name, c)
		}
	}
	for _, name := range []string{"page", "sidebar", "rows", "row_ids_unique", "row_trigger", "row_state", "selected", "new_agent", "shells", "editors", "submit", "blockers"} {
		if checkByName(p, name) == nil {
			t.Errorf("缺少自检项 %s", name)
		}
	}
	if p.Selected != idA || p.RowsTotal != 2 || len(p.Rows) != 2 {
		t.Fatalf("行信息不对：selected=%q total=%d rows=%d", p.Selected, p.RowsTotal, len(p.Rows))
	}
	for _, r := range p.Rows {
		if want := r.ID == idA; r.Mounted != want {
			t.Errorf("行 %s 的 Mounted=%v，想要 %v", r.ID, r.Mounted, want)
		}
	}
	if len(p.Repos) != 1 || p.Repos[0].Rows != 2 || p.Repos[0].NewAgents != 1 {
		t.Fatalf("仓库信息不对：%+v", p.Repos)
	}
	if len(p.Composers) != 1 || p.Composers[0].Conv != idA || p.Composers[0].Submit != "Send message" || p.Composers[0].SubmitState != "active" {
		t.Fatalf("输入区信息不对：%+v", p.Composers)
	}
}

func TestProbeOf_ConvFilterKeepsOnlyThatConversation(t *testing.T) {
	s := healthySnap()
	s.Editors = append(s.Editors, snapEditor{ID: "", Shell: idB, Visible: true}) // 新会话的输入框没有编号，用面板编号
	p := probeOf(s, DefaultSelectors(), 1, "", idB)
	if len(p.Rows) != 1 || p.Rows[0].ID != idB || p.RowsTotal != 2 {
		t.Fatalf("只应保留目标行（总数仍如实）：%+v total=%d", p.Rows, p.RowsTotal)
	}
	if len(p.Composers) != 1 || p.Composers[0].Conv != idB {
		t.Fatalf("输入区应按面板编号归属：%+v", p.Composers)
	}
	// p.Selected 是全局信息，不受过滤影响
	if p.Selected != idA {
		t.Fatalf("Selected=%q", p.Selected)
	}
}

func TestProbeOf_FlagsProblemsInTheChecks(t *testing.T) {
	cases := []struct {
		name  string
		check string
		mut   func(s *snapshot)
		pages int
	}{
		{"两个页面", "page", func(s *snapshot) {}, 2},
		{"没有侧栏", "sidebar", func(s *snapshot) { s.Sidebars = 0 }, 1},
		{"两个侧栏", "sidebar", func(s *snapshot) { s.Sidebars = 2 }, 1},
		{"行编号重复", "row_ids_unique", func(s *snapshot) { s.DupIDs = []string{idA} }, 1},
		{"行缺触发元素", "row_trigger", func(s *snapshot) { s.Rows[1].Trigger = false }, 1},
		{"行缺状态图标", "row_state", func(s *snapshot) { s.Rows[0].State = "" }, 1},
		{"选中了两行", "selected", func(s *snapshot) { s.Rows[1].Selected = true }, 1},
		{"输入区缺提交按钮", "submit", func(s *snapshot) { s.Editors[0].Submit = nil }, 1},
		{"有阻断元素", "blockers", func(s *snapshot) { s.Blockers = 1 }, 1},
	}
	for _, c := range cases {
		s := healthySnap()
		c.mut(s)
		p := probeOf(s, DefaultSelectors(), c.pages, "", "")
		ck := checkByName(p, c.check)
		if ck == nil || ck.OK {
			t.Errorf("%s：自检项 %s 应当失败，得到 %+v", c.name, c.check, ck)
		}
	}
	// 两行都选中时不把任何一行当作「当前会话」
	s := healthySnap()
	s.Rows[1].Selected = true
	if p := probeOf(s, DefaultSelectors(), 1, "", ""); p.Selected != "" {
		t.Fatalf("选中了两行时 Selected 应为空，得到 %q", p.Selected)
	}
}

func TestProbeOf_DoesNotCarryTitlesOrChatText(t *testing.T) {
	// 快照结构本身不含标题与消息文字；这里确认序列化结果里只有编号、仓库、状态、计数这类信息
	raw, err := json.Marshal(probeOf(healthySnap(), DefaultSelectors(), 1, "Chrome/148", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"title", "text", "content", "message_body", "prompt"} {
		if strings.Contains(strings.ToLower(string(raw)), `"`+banned+`"`) {
			t.Errorf("探测摘要里不应有字段 %q：%s", banned, raw)
		}
	}
}
