package termproto

import (
	"fmt"
	"strings"
)

// 新建会话（new）的就绪度：只读地回答「此刻点新建，会不会在点发送之前就被 Agent 拒绝」（#320 阶段 1）。
//
// 判断完全基于 probe 的快照，不点任何东西；每一项与 Agent 里 new 流程的一条前置检查一一对应，顺序也一样，
// 所以第一个红灯的错误码就是 new 此刻会返回的错误码（guiwake 包里有一份对照测试，防止两边漂移）。
// 它**不能**保证新会话落在你想要的目录、分支与环境上：点 New Agent 之后的界面没有给我们任何可核对的信息，这一点由界面如实写明。

// 就绪度每一项的结论。
const (
	ReadyOK      = "ok"      // 通过
	ReadyFail    = "fail"    // new 此刻会在点发送之前被拒绝（Code 是它会返回的错误码）
	ReadyUnknown = "unknown" // 这份快照回答不了：Agent 较旧、不报这一项，或前面一项没过而这一项无从看起
)

// 就绪度的项编号（稳定；前端按它配说明）。顺序就是 new 流程检查的顺序。
const (
	ReadyEndpoint        = "endpoint"         // Cursor 的调试端口连得上
	ReadyPage            = "page"             // 恰好有一个「Cursor Agents」窗口
	ReadySidebar         = "sidebar"          // 侧栏容器恰好 1 个
	ReadyRepoGroup       = "repo_group"       // 侧栏里该仓库分组恰好出现 1 次
	ReadyNewButton       = "new_button"       // 该分组里恰好 1 个可用的 New Agent 按钮
	ReadyDialog          = "dialog"           // 窗口里没有未关闭的对话框
	ReadySelection       = "selection"        // 没有多行同时处于选中状态
	ReadyForegroundDraft = "foreground_draft" // 当前正在看的会话的输入框里没有草稿
	ReadyOrphanEditor    = "orphan_editor"    // 界面上没有残留的、归属不明的新会话输入框
)

// ReadyItem 是就绪度的一项。
type ReadyItem struct {
	ID     string `json:"id"`
	Label  string `json:"label,omitempty"` // 这一项要满足的条件，给人看（红绿灯旁边的字）
	State  string `json:"state"`
	Code   string `json:"code,omitempty"`   // State=fail 时 new 会返回的错误码
	Detail string `json:"detail,omitempty"` // 一句话事实（个数），不含标题与聊天内容
	// Advice 是 State=fail 时「你要做什么」（来自 GuiAdvice(Code)）。文字只在 termproto 里写一份，网页与命令行共用。
	Advice string `json:"advice,omitempty"`
}

// readyLabels 是每一项要满足的条件（用「……」的肯定句写，红灯时读起来就是「这一条没满足」）。
var readyLabels = map[string]string{
	ReadyEndpoint:        "Cursor 的调试端口连得上",
	ReadyPage:            "恰好有一个「Cursor Agents」窗口",
	ReadySidebar:         "侧栏容器唯一",
	ReadyRepoGroup:       "侧栏里有这个仓库分组",
	ReadyNewButton:       "分组里有一个可用的「New Agent」按钮",
	ReadyDialog:          "没有对话框挡着",
	ReadySelection:       "没有多行同时处于选中状态",
	ReadyForegroundDraft: "你正在看的会话输入框里没有草稿",
	ReadyOrphanEditor:    "界面上没有残留的新会话输入框",
}

// ReadyLabel 返回就绪度某一项的条件文字；不认识的项编号返回空串。
func ReadyLabel(id string) string { return readyLabels[id] }

// NewReadiness 是一次就绪度评估的结果。
type NewReadiness struct {
	Repo  string `json:"repo"`
	Ready bool   `json:"ready"` // 每一项都是 ok
	// Code 非空表示这次探查本身没成功，一项也没法评估（如本机没开 GUI 唤醒）；此时 Items 全是 unknown，Advice 是对应的「你要做什么」。
	Code   string      `json:"code,omitempty"`
	Advice string      `json:"advice,omitempty"`
	Level  int         `json:"level"`             // 快照里 Agent 报告的详细程度（0 = 旧 Agent，个别项只能是 unknown）
	Rows   int         `json:"rows,omitempty"`    // 侧栏里的会话行总数
	Run    int         `json:"running,omitempty"` // 其中在运行的个数（Level 1 起才有）
	Items  []ReadyItem `json:"items"`
}

// FirstFail 返回第一个红灯；没有红灯返回 nil。
func (r NewReadiness) FirstFail() *ReadyItem {
	for i := range r.Items {
		if r.Items[i].State == ReadyFail {
			return &r.Items[i]
		}
	}
	return nil
}

// readyOrder 是各项的先后顺序，也是评估的先后顺序。
var readyOrder = []string{
	ReadyEndpoint, ReadyPage, ReadySidebar, ReadyRepoGroup, ReadyNewButton,
	ReadyDialog, ReadySelection, ReadyForegroundDraft, ReadyOrphanEditor,
}

// EvaluateNewReadiness 评估在 repo（侧栏分组编号，如 repo:github.com/owner/name）下新建会话此刻能不能成。
//
// p 是 probe 的快照（可以是失败的动作带回来的那一份）；code 是这次探查失败时 Agent 回的错误码（成功传空）。
// p 为空且 code 非空：整次评估记为「探查没成功」，一项也不评估。repo 为空是调用方的错误，同样按 bad_request 记。
func EvaluateNewReadiness(p *GuiProbe, code, repo string) NewReadiness {
	r := NewReadiness{Repo: repo}
	allUnknown := func(why string) NewReadiness {
		r.Code, r.Advice = why, GuiAdvice(why)
		r.Items = make([]ReadyItem, 0, len(readyOrder))
		for _, id := range readyOrder {
			r.Items = append(r.Items, ReadyItem{ID: id, Label: readyLabels[id], State: ReadyUnknown})
		}
		return r
	}
	if repo == "" {
		return allUnknown(GuiErrBadRequest)
	}
	if p == nil {
		if code == "" {
			code = GuiErrCDP
		}
		return allUnknown(code)
	}
	r.Level = p.Level
	r.Rows = p.RowsTotal
	if p.Level >= 1 {
		r.Run = p.Running
	}

	items := map[string]ReadyItem{}
	set := func(id, state, code, detail string) {
		items[id] = ReadyItem{ID: id, State: state, Code: code, Detail: detail}
	}
	checkGot := func(name string) (int, bool) {
		for _, c := range p.Checks {
			if c.Name == name {
				return c.Got, true
			}
		}
		return 0, false
	}

	// 1. 端点与页面：任何一项没过，后面的都无从看起。
	pageOK := false
	switch {
	case !p.Reachable:
		set(ReadyEndpoint, ReadyFail, GuiErrNoEndpoint, "Cursor 的调试端口连不上")
	case p.Pages == 1:
		set(ReadyEndpoint, ReadyOK, "", "")
		set(ReadyPage, ReadyOK, "", "")
		pageOK = true
	case p.Pages == 0:
		set(ReadyEndpoint, ReadyOK, "", "")
		set(ReadyPage, ReadyFail, GuiErrNoPage, "端点上没有「Cursor Agents」窗口")
	default:
		set(ReadyEndpoint, ReadyOK, "", "")
		set(ReadyPage, ReadyFail, GuiErrAmbiguousPage, fmt.Sprintf("有 %d 个「Cursor Agents」窗口（应为 1）", p.Pages))
	}

	if pageOK {
		// 2. 侧栏
		sidebarOK := false
		if got, ok := checkGot("sidebar"); !ok {
			set(ReadySidebar, ReadyUnknown, "", "快照里没有侧栏自检")
		} else if got != 1 {
			set(ReadySidebar, ReadyFail, GuiErrSelectorMissing, fmt.Sprintf("侧栏容器匹配了 %d 个（应为 1）", got))
		} else {
			set(ReadySidebar, ReadyOK, "", "")
			sidebarOK = true
		}

		// 3. 仓库分组与 New Agent 按钮
		if sidebarOK {
			evalRepoGroup(p, repo, set)
		}

		// 4. 对话框、选中、草稿：这几项只看窗口整体，不依赖前面的分组结论（new 流程里它们排在分组之后，
		//    第一个红灯的次序由 readyOrder 保证；这里照实评估每一项，让用户一次看全）。
		if p.Blockers > 0 {
			set(ReadyDialog, ReadyFail, GuiErrBlockedDialog, fmt.Sprintf("窗口里有 %d 个对话框 / 确认框", p.Blockers))
		} else {
			set(ReadyDialog, ReadyOK, "", "")
		}
		if got, ok := checkGot("selected"); !ok {
			set(ReadySelection, ReadyUnknown, "", "快照里没有选中行自检")
		} else if got > 1 {
			set(ReadySelection, ReadyFail, GuiErrSelectorAmbiguous, fmt.Sprintf("侧栏里有 %d 行同时处于选中状态", got))
		} else {
			set(ReadySelection, ReadyOK, "", "")
		}
		evalForegroundDraft(p, checkGot, set)
		if got, ok := checkGot("orphan_editors"); !ok {
			set(ReadyOrphanEditor, ReadyUnknown, "", "这台主机的 Agent 较旧，不报这一项")
		} else if got > 0 {
			set(ReadyOrphanEditor, ReadyFail, GuiErrDraftPresent, "界面上已经有一个新会话输入框，无法确认它属于哪个仓库")
		} else {
			set(ReadyOrphanEditor, ReadyOK, "", "")
		}
	}

	r.Ready = true
	r.Items = make([]ReadyItem, 0, len(readyOrder))
	for _, id := range readyOrder {
		it, ok := items[id]
		if !ok {
			it = ReadyItem{ID: id, State: ReadyUnknown}
		}
		it.Label = readyLabels[id]
		if it.State == ReadyFail {
			it.Advice = GuiAdvice(it.Code)
		}
		if it.State != ReadyOK {
			r.Ready = false
		}
		r.Items = append(r.Items, it)
	}
	return r
}

// evalRepoGroup 评估 repo_group 与 new_button 两项（侧栏已经确认只有一个）。
func evalRepoGroup(p *GuiProbe, repo string, set func(id, state, code, detail string)) {
	var groups []GuiProbeRepo
	for _, g := range p.Repos {
		if strings.EqualFold(g.Repo, repo) {
			groups = append(groups, g)
		}
	}
	// 摘要里的分组最多带前 MaxGuiProbeRepos 个：被截断时「没找到」或「只找到一个」都不能当作结论。
	if p.Level >= 1 && p.ReposTotal > len(p.Repos) {
		set(ReadyRepoGroup, ReadyUnknown, "", fmt.Sprintf("侧栏里有 %d 个仓库分组，摘要只带了前 %d 个", p.ReposTotal, len(p.Repos)))
		set(ReadyNewButton, ReadyUnknown, "", "")
		return
	}
	if len(groups) != 1 {
		set(ReadyRepoGroup, ReadyFail, GuiErrRepoNotFound, fmt.Sprintf("侧栏里该仓库分组出现了 %d 次（应为 1）", len(groups)))
		set(ReadyNewButton, ReadyUnknown, "", "")
		return
	}
	g := groups[0]
	set(ReadyRepoGroup, ReadyOK, "", fmt.Sprintf("分组里有 %d 个会话", g.Rows))
	switch {
	case g.NewAgents == 0:
		set(ReadyNewButton, ReadyFail, GuiErrNewAgentMissing, "该仓库分组里没有 New Agent 按钮")
	case g.NewAgents > 1:
		set(ReadyNewButton, ReadyFail, GuiErrNewAgentAmbiguous, fmt.Sprintf("该仓库分组里有 %d 个 New Agent 按钮", g.NewAgents))
	case p.Level < 1:
		set(ReadyNewButton, ReadyUnknown, "", "这台主机的 Agent 较旧，不报 New Agent 按钮是否可用")
	case g.NewEnabled == 0:
		set(ReadyNewButton, ReadyFail, GuiErrNewAgentDisabled, "该仓库分组里的 New Agent 按钮当前不可用")
	default:
		set(ReadyNewButton, ReadyOK, "", "")
	}
}

// evalForegroundDraft 评估 foreground_draft：Agent 报了自检就用它；旧 Agent 没有，就用「选中行 + 输入框摘要」推出同一个结论
// （Agent 里 foregroundDraft 的口径：选中行的输入框有草稿才算；读不到输入框按没有草稿）。摘要被截断时推不出，记为未知。
func evalForegroundDraft(p *GuiProbe, checkGot func(string) (int, bool), set func(id, state, code, detail string)) {
	const detail = "你正在前台的会话输入框里写东西，不抢焦点"
	if got, ok := checkGot("foreground_draft"); ok {
		if got > 0 {
			set(ReadyForegroundDraft, ReadyFail, GuiErrForegroundDraft, detail)
		} else {
			set(ReadyForegroundDraft, ReadyOK, "", "")
		}
		return
	}
	if p.Selected == "" {
		if got, ok := checkGot("selected"); ok && got > 1 {
			set(ReadyForegroundDraft, ReadyUnknown, "", "")
			return
		}
		set(ReadyForegroundDraft, ReadyOK, "", "")
		return
	}
	for _, c := range p.Composers {
		if c.Conv == p.Selected && c.Draft {
			set(ReadyForegroundDraft, ReadyFail, GuiErrForegroundDraft, detail)
			return
		}
	}
	if len(p.Composers) >= MaxGuiProbeComposers {
		set(ReadyForegroundDraft, ReadyUnknown, "", "输入框摘要被截断，看不全")
		return
	}
	set(ReadyForegroundDraft, ReadyOK, "", "")
}
