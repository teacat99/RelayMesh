package guiwake

import (
	"fmt"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 页面快照（scriptSnapshot 的返回值）与基于它的全部判断。脚本只收集事实，判断都在这里。

type snapSubmit struct {
	Label    string `json:"label"`
	State    string `json:"state"`
	Disabled bool   `json:"disabled"`
	Via      string `json:"via"`
}

type snapEditor struct {
	ID      string      `json:"id"`
	Shell   string      `json:"shell"`
	Visible bool        `json:"visible"`
	Draft   bool        `json:"draft"`
	Ours    bool        `json:"ours"` // 内容以我们输入的文字前缀开头（只在传了前缀时有意义）
	Submit  *snapSubmit `json:"submit"`
}

type snapRow struct {
	ID       string `json:"id"`
	Repo     string `json:"repo"`
	State    string `json:"state"`
	Selected bool   `json:"selected"`
	Trigger  bool   `json:"trigger"`
}

type snapRepo struct {
	Repo       string `json:"repo"`
	Rows       int    `json:"rows"`
	NewAgents  int    `json:"newAgents"`
	NewEnabled int    `json:"newEnabled"`
}

type snapShell struct {
	ID         string `json:"id"`
	Visible    bool   `json:"visible"`
	Editors    int    `json:"editors"`
	Bubbles    int    `json:"bubbles"`
	LastStarts bool   `json:"lastStarts"`
}

type snapshot struct {
	// Error / Name：页面里发现选择器写法不对（selector_invalid）。
	Error string `json:"error"`
	Name  string `json:"name"`

	Sidebars int          `json:"sidebars"`
	Rows     []snapRow    `json:"rows"`
	Repos    []snapRepo   `json:"repos"`
	Shells   []snapShell  `json:"shells"`
	Editors  []snapEditor `json:"editors"`
	Blockers int          `json:"blockers"`
	DupIDs   []string     `json:"dupIds"`
}

// rowsFor 返回编号等于 id 的行。
func (s *snapshot) rowsFor(id string) []snapRow {
	var out []snapRow
	for _, r := range s.Rows {
		if r.ID == id {
			out = append(out, r)
		}
	}
	return out
}

func (s *snapshot) selectedRows() []snapRow {
	var out []snapRow
	for _, r := range s.Rows {
		if r.Selected {
			out = append(out, r)
		}
	}
	return out
}

func (s *snapshot) hasRow(id string) bool { return len(s.rowsFor(id)) > 0 }

func (s *snapshot) rowIDs() []string {
	ids := make([]string, 0, len(s.Rows))
	for _, r := range s.Rows {
		ids = append(ids, r.ID)
	}
	return ids
}

func (s *snapshot) shellsFor(id string) []snapShell {
	var out []snapShell
	for _, sh := range s.Shells {
		if sh.ID == id {
			out = append(out, sh)
		}
	}
	return out
}

// editorsFor 返回输入框编号属性等于 id 的输入框。
func (s *snapshot) editorsFor(id string) []snapEditor {
	var out []snapEditor
	for _, e := range s.Editors {
		if e.ID == id {
			out = append(out, e)
		}
	}
	return out
}

// targetReady：目标行已选中，并且恰好有 1 个编号对得上的会话面板、其中恰好 1 个编号对得上的可见输入框。
func (s *snapshot) targetReady(id string) bool {
	rows := s.rowsFor(id)
	if len(rows) != 1 || !rows[0].Selected {
		return false
	}
	shells := s.shellsFor(id)
	if len(shells) != 1 || shells[0].Editors != 1 {
		return false
	}
	eds := s.editorsFor(id)
	return len(eds) == 1 && eds[0].Visible
}

// anyOurs 报告有没有任何输入框的内容以我们输入的文字前缀开头。
func (s *snapshot) anyOurs() bool {
	for _, e := range s.Editors {
		if e.Ours {
			return true
		}
	}
	return false
}

// foregroundDraft 报告当前选中的那一行（若不是 except）的输入框是否有草稿：人可能正在那里打字。
// 读不到那个输入框（面板没挂载）时按「没有草稿」处理——没有别的信息可用，而选中的会话其面板本应挂载。
func (s *snapshot) foregroundDraft(except string) bool {
	for _, r := range s.selectedRows() {
		if r.ID == except {
			continue
		}
		for _, e := range s.editorsFor(r.ID) {
			if e.Draft {
				return true
			}
		}
	}
	return false
}

// judgeState 是保守的状态判定（设计稿 §5.3）：
//
//	running：行状态文案 = 运行文案，或提交按钮文案 = 停止文案；
//	stopped：行状态文案 = 已完成文案，且读到了提交按钮并且它不是停止文案；
//	其余（文案没见过、面板没挂载读不到按钮）：unknown——不当作已停止。
func judgeState(sel Selectors, rowState string, sub *snapSubmit) string {
	if rowState == sel.StateRunning || (sub != nil && sub.Label == sel.SubmitStop) {
		return termproto.GuiStateRunning
	}
	if rowState == sel.StateDone && sub != nil && sub.Label != sel.SubmitStop {
		return termproto.GuiStateStopped
	}
	return termproto.GuiStateUnknown
}

// submitReady：提交按钮处于「可发送」——文案 = 发送、data-state = 可用、没有被禁用。
func submitReady(sel Selectors, sub *snapSubmit) bool {
	return sub != nil && sub.Label == sel.SubmitSend && sub.State == sel.SubmitActive && !sub.Disabled
}

// newEditorCandidates 返回「新输入框」判据 A 的候选：可见、编号属性为空或不在 before 集合里的输入框。
func (s *snapshot) newEditorCandidates(before map[string]bool) []snapEditor {
	var out []snapEditor
	for _, e := range s.Editors {
		if e.Visible && (e.ID == "" || !before[e.ID]) {
			out = append(out, e)
		}
	}
	return out
}

// newRows 返回不在 before 集合里的行。
func (s *snapshot) newRows(before map[string]bool) []snapRow {
	var out []snapRow
	for _, r := range s.Rows {
		if !before[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

func (s *snapshot) repoGroups(repo string) []snapRepo {
	var out []snapRepo
	for _, r := range s.Repos {
		if strings.EqualFold(r.Repo, repo) {
			out = append(out, r)
		}
	}
	return out
}

// orphanEditors 返回可见的、编号属性为空的输入框个数：界面上残留的新会话输入框，无法确认它属于哪个仓库。
func (s *snapshot) orphanEditors() int {
	n := 0
	for _, e := range s.Editors {
		if e.ID == "" && e.Visible {
			n++
		}
	}
	return n
}

// probeOf 把快照整理成 Hub 能看的只读摘要（不含标题与聊天内容）。conv 非空时只保留那一行与它的输入框。
func probeOf(s *snapshot, sel Selectors, pages int, browser, conv string) *termproto.GuiProbe {
	p := &termproto.GuiProbe{
		Reachable: true, Browser: browser, Pages: pages, Selectors: sel.Version, Blockers: s.Blockers,
		Level: termproto.GuiProbeLevel, ReposTotal: len(s.Repos),
	}
	if cur := s.selectedRows(); len(cur) == 1 {
		p.Selected = cur[0].ID
	}
	for _, r := range s.Rows {
		if r.State == sel.StateRunning {
			p.Running++
		}
	}
	mounted := map[string]bool{}
	for _, sh := range s.Shells {
		mounted[sh.ID] = true
	}
	p.RowsTotal = len(s.Rows)
	for _, r := range s.Rows {
		if conv != "" && r.ID != conv {
			continue
		}
		p.Rows = append(p.Rows, termproto.GuiProbeRow{ID: r.ID, Repo: r.Repo, State: r.State, Selected: r.Selected, Mounted: mounted[r.ID]})
	}
	for _, r := range s.Repos {
		p.Repos = append(p.Repos, termproto.GuiProbeRepo{Repo: r.Repo, Rows: r.Rows, NewAgents: r.NewAgents, NewEnabled: r.NewEnabled})
	}
	for _, e := range s.Editors {
		id := e.ID
		if id == "" {
			id = e.Shell
		}
		if conv != "" && id != conv {
			continue
		}
		c := termproto.GuiProbeComposer{Conv: id, Draft: e.Draft}
		if e.Submit != nil {
			c.Submit, c.SubmitState = e.Submit.Label, e.Submit.State
		}
		p.Composers = append(p.Composers, c)
	}

	count := func(n int, pred func(i int) bool) int {
		c := 0
		for i := 0; i < n; i++ {
			if pred(i) {
				c++
			}
		}
		return c
	}
	newAgents := 0
	for _, r := range s.Repos {
		newAgents += r.NewAgents
	}
	withState := count(len(s.Rows), func(i int) bool { return s.Rows[i].State != "" })
	withTrigger := count(len(s.Rows), func(i int) bool { return s.Rows[i].Trigger })
	withSubmit := count(len(s.Editors), func(i int) bool { return s.Editors[i].Submit != nil })
	check := func(name, want string, got int, ok bool) {
		p.Checks = append(p.Checks, termproto.GuiCheck{Name: name, Want: want, Got: got, OK: ok})
	}
	check("page", "=1", pages, pages == 1)
	check("sidebar", "=1", s.Sidebars, s.Sidebars == 1)
	check("rows", ">=0", len(s.Rows), true)
	check("row_ids_unique", "=0", len(s.DupIDs), len(s.DupIDs) == 0)
	check("row_trigger", fmt.Sprintf("=%d", len(s.Rows)), withTrigger, withTrigger == len(s.Rows))
	check("row_state", fmt.Sprintf("=%d", len(s.Rows)), withState, withState == len(s.Rows))
	check("selected", "<=1", len(s.selectedRows()), len(s.selectedRows()) <= 1)
	check("new_agent", ">=0", newAgents, true)
	check("shells", ">=0", len(s.Shells), true)
	check("editors", ">=0", len(s.Editors), true)
	check("submit", fmt.Sprintf("=%d", len(s.Editors)), withSubmit, withSubmit == len(s.Editors))
	check("blockers", "=0", s.Blockers, s.Blockers == 0)
	// 新建会话就绪度要用的两项事实（Level 1）：与 newPrecheck 的口径一致，由 Agent 在完整快照上算好再报，
	// 不让 Hub 去猜（输入框摘要有条数上限，截断后推不出）。
	orphans := s.orphanEditors()
	check("orphan_editors", "=0", orphans, orphans == 0)
	fgDraft := 0
	if s.foregroundDraft("") {
		fgDraft = 1
	}
	check("foreground_draft", "=0", fgDraft, fgDraft == 0)
	return p
}
