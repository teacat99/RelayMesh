package termproto

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// readyProbe 造一份「一切正常」的 Level 1 快照：目标分组有一个可用的 New Agent 按钮，所有自检都过。
func readyProbe() *GuiProbe {
	return &GuiProbe{
		Reachable: true, Pages: 1, Level: GuiProbeLevel, RowsTotal: 3, Running: 1, ReposTotal: 1,
		Checks: []GuiCheck{
			{Name: "sidebar", Want: "=1", Got: 1, OK: true},
			{Name: "selected", Want: "<=1", Got: 0, OK: true},
			{Name: "orphan_editors", Want: "=0", Got: 0, OK: true},
			{Name: "foreground_draft", Want: "=0", Got: 0, OK: true},
		},
		Repos: []GuiProbeRepo{{Repo: guiTestRepo, Rows: 3, NewAgents: 1, NewEnabled: 1}},
	}
}

func setCheck(p *GuiProbe, name string, got int) {
	for i := range p.Checks {
		if p.Checks[i].Name == name {
			p.Checks[i].Got = got
			return
		}
	}
	p.Checks = append(p.Checks, GuiCheck{Name: name, Got: got})
}

func dropCheck(p *GuiProbe, name string) {
	out := p.Checks[:0]
	for _, c := range p.Checks {
		if c.Name != name {
			out = append(out, c)
		}
	}
	p.Checks = out
}

func itemOf(t *testing.T, r NewReadiness, id string) ReadyItem {
	t.Helper()
	for _, it := range r.Items {
		if it.ID == id {
			return it
		}
	}
	t.Fatalf("结果里没有项 %q: %+v", id, r.Items)
	return ReadyItem{}
}

func TestEvaluateNewReadinessAllGreen(t *testing.T) {
	r := EvaluateNewReadiness(readyProbe(), "", guiTestRepo)
	if !r.Ready || r.Code != "" || r.FirstFail() != nil {
		t.Fatalf("一切正常应就绪: %+v", r)
	}
	if len(r.Items) != len(readyOrder) {
		t.Fatalf("项数 = %d，应有 %d", len(r.Items), len(readyOrder))
	}
	for i, it := range r.Items {
		if it.ID != readyOrder[i] || it.State != ReadyOK {
			t.Errorf("第 %d 项应是 %s/ok: %+v", i, readyOrder[i], it)
		}
	}
	if r.Level != GuiProbeLevel || r.Rows != 3 || r.Run != 1 {
		t.Errorf("事实没带上: level=%d rows=%d running=%d", r.Level, r.Rows, r.Run)
	}
	// 分组编号大小写不敏感（与 Agent 里 repoGroups 的 EqualFold 一致）
	if up := EvaluateNewReadiness(readyProbe(), "", strings.ToUpper(guiTestRepo)); !up.Ready {
		t.Errorf("分组编号应按大小写不敏感匹配: %+v", up)
	}
}

func TestEvaluateNewReadinessEachRedLight(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(p *GuiProbe)
		item   string
		code   string
	}{
		{"端点连不上", func(p *GuiProbe) { p.Reachable = false }, ReadyEndpoint, GuiErrNoEndpoint},
		{"没有窗口", func(p *GuiProbe) { p.Pages = 0 }, ReadyPage, GuiErrNoPage},
		{"窗口不止一个", func(p *GuiProbe) { p.Pages = 2 }, ReadyPage, GuiErrAmbiguousPage},
		{"侧栏匹配 0 个", func(p *GuiProbe) { setCheck(p, "sidebar", 0) }, ReadySidebar, GuiErrSelectorMissing},
		{"侧栏匹配 2 个", func(p *GuiProbe) { setCheck(p, "sidebar", 2) }, ReadySidebar, GuiErrSelectorMissing},
		{"分组不存在", func(p *GuiProbe) { p.Repos = nil; p.ReposTotal = 0 }, ReadyRepoGroup, GuiErrRepoNotFound},
		{"分组出现两次", func(p *GuiProbe) {
			p.Repos = append(p.Repos, p.Repos[0])
			p.ReposTotal = 2
		}, ReadyRepoGroup, GuiErrRepoNotFound},
		{"没有 New Agent 按钮", func(p *GuiProbe) { p.Repos[0].NewAgents, p.Repos[0].NewEnabled = 0, 0 }, ReadyNewButton, GuiErrNewAgentMissing},
		{"New Agent 按钮不止一个", func(p *GuiProbe) { p.Repos[0].NewAgents, p.Repos[0].NewEnabled = 2, 2 }, ReadyNewButton, GuiErrNewAgentAmbiguous},
		{"New Agent 按钮被禁用", func(p *GuiProbe) { p.Repos[0].NewEnabled = 0 }, ReadyNewButton, GuiErrNewAgentDisabled},
		{"有对话框", func(p *GuiProbe) { p.Blockers = 1 }, ReadyDialog, GuiErrBlockedDialog},
		{"多行同时选中", func(p *GuiProbe) { setCheck(p, "selected", 2) }, ReadySelection, GuiErrSelectorAmbiguous},
		{"前台有草稿", func(p *GuiProbe) { setCheck(p, "foreground_draft", 1) }, ReadyForegroundDraft, GuiErrForegroundDraft},
		{"残留新会话输入框", func(p *GuiProbe) { setCheck(p, "orphan_editors", 1) }, ReadyOrphanEditor, GuiErrDraftPresent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := readyProbe()
			tc.mutate(p)
			r := EvaluateNewReadiness(p, "", guiTestRepo)
			if r.Ready {
				t.Fatalf("有红灯不应就绪: %+v", r)
			}
			ff := r.FirstFail()
			if ff == nil || ff.ID != tc.item || ff.Code != tc.code {
				t.Fatalf("第一个红灯应是 %s/%s，实际 %+v", tc.item, tc.code, ff)
			}
			if !ValidGuiErr(ff.Code) {
				t.Errorf("红灯带的错误码 %q 不是协议里的错误码", ff.Code)
			}
			if ff.Detail == "" {
				t.Errorf("红灯要带一句事实: %+v", ff)
			}
		})
	}
}

// 前一项没过，后面依赖它的项只能是未知，不能误报成通过或失败。
func TestEvaluateNewReadinessDependentItemsUnknown(t *testing.T) {
	p := readyProbe()
	p.Reachable = false
	r := EvaluateNewReadiness(p, "", guiTestRepo)
	for _, id := range readyOrder[1:] {
		if st := itemOf(t, r, id).State; st != ReadyUnknown {
			t.Errorf("端点不通时 %s 应是 unknown，实际 %s", id, st)
		}
	}

	p = readyProbe()
	setCheck(p, "sidebar", 0)
	r = EvaluateNewReadiness(p, "", guiTestRepo)
	if st := itemOf(t, r, ReadyRepoGroup).State; st != ReadyUnknown {
		t.Errorf("侧栏不对时分组应是 unknown: %s", st)
	}
	if st := itemOf(t, r, ReadyNewButton).State; st != ReadyUnknown {
		t.Errorf("侧栏不对时按钮应是 unknown: %s", st)
	}

	p = readyProbe()
	p.Repos = nil
	p.ReposTotal = 0
	r = EvaluateNewReadiness(p, "", guiTestRepo)
	if st := itemOf(t, r, ReadyNewButton).State; st != ReadyUnknown {
		t.Errorf("分组不存在时按钮应是 unknown: %s", st)
	}
	// 对话框、选中、草稿只看窗口整体：分组不存在不影响它们的评估，用户能一次看全
	if st := itemOf(t, r, ReadyDialog).State; st != ReadyOK {
		t.Errorf("分组不存在时对话框一项照常评估: %s", st)
	}
}

// 多个红灯同时存在时，第一个红灯的次序就是 new 流程检查的次序。
func TestEvaluateNewReadinessFirstFailFollowsNewFlowOrder(t *testing.T) {
	p := readyProbe()
	p.Blockers = 2
	setCheck(p, "foreground_draft", 1)
	setCheck(p, "orphan_editors", 1)
	r := EvaluateNewReadiness(p, "", guiTestRepo)
	if ff := r.FirstFail(); ff == nil || ff.ID != ReadyDialog {
		t.Fatalf("对话框应排在草稿之前: %+v", ff)
	}
	// 三个红灯都要列出来
	n := 0
	for _, it := range r.Items {
		if it.State == ReadyFail {
			n++
		}
	}
	if n != 3 {
		t.Errorf("应列出 3 个红灯，实际 %d: %+v", n, r.Items)
	}
}

// 旧 Agent（Level 0）不报按钮是否可用与残留输入框：这两项只能是未知，不能当作通过。
func TestEvaluateNewReadinessOldAgent(t *testing.T) {
	p := readyProbe()
	p.Level, p.Running, p.ReposTotal = 0, 0, 0
	p.Repos[0].NewEnabled = 0 // 旧 Agent 没有这个字段，0 不代表「被禁用」
	dropCheck(p, "orphan_editors")
	dropCheck(p, "foreground_draft")
	r := EvaluateNewReadiness(p, "", guiTestRepo)
	if r.Ready {
		t.Fatalf("旧 Agent 有未知项，不能算就绪: %+v", r)
	}
	if it := itemOf(t, r, ReadyNewButton); it.State != ReadyUnknown {
		t.Errorf("旧 Agent 的按钮可用性应是 unknown（不是 fail）: %+v", it)
	}
	if it := itemOf(t, r, ReadyOrphanEditor); it.State != ReadyUnknown {
		t.Errorf("旧 Agent 的残留输入框应是 unknown: %+v", it)
	}
	if it := itemOf(t, r, ReadyForegroundDraft); it.State != ReadyOK {
		t.Errorf("旧 Agent 没有选中行时前台草稿可由快照推出为 ok: %+v", it)
	}
	if r.FirstFail() != nil {
		t.Errorf("旧 Agent 不该冒出红灯: %+v", r.FirstFail())
	}
	if r.Run != 0 {
		t.Errorf("旧 Agent 不报 running: %d", r.Run)
	}

	// 旧 Agent 仍能报出「没有 / 不止一个按钮」这两种确定的红灯
	p.Repos[0].NewAgents = 0
	if ff := EvaluateNewReadiness(p, "", guiTestRepo).FirstFail(); ff == nil || ff.Code != GuiErrNewAgentMissing {
		t.Errorf("旧 Agent 也能判断没有按钮: %+v", ff)
	}
}

// 旧 Agent 没有 foreground_draft 自检时，用「选中行 + 输入框摘要」推出同一个结论。
func TestEvaluateNewReadinessForegroundDraftFromComposers(t *testing.T) {
	base := func() *GuiProbe {
		p := readyProbe()
		dropCheck(p, "foreground_draft")
		p.Selected = guiTestConv
		return p
	}
	p := base()
	p.Composers = []GuiProbeComposer{{Conv: guiTestConv, Draft: true}}
	if it := itemOf(t, EvaluateNewReadiness(p, "", guiTestRepo), ReadyForegroundDraft); it.State != ReadyFail || it.Code != GuiErrForegroundDraft {
		t.Errorf("选中行的输入框有草稿应是红灯: %+v", it)
	}
	p = base()
	p.Composers = []GuiProbeComposer{{Conv: guiTestConv}, {Conv: "other", Draft: true}}
	if it := itemOf(t, EvaluateNewReadiness(p, "", guiTestRepo), ReadyForegroundDraft); it.State != ReadyOK {
		t.Errorf("别的会话有草稿不算前台草稿: %+v", it)
	}
	p = base() // 选中行的面板没挂载：按没有草稿处理（与 Agent 一致）
	if it := itemOf(t, EvaluateNewReadiness(p, "", guiTestRepo), ReadyForegroundDraft); it.State != ReadyOK {
		t.Errorf("读不到输入框按没有草稿: %+v", it)
	}
	p = base() // 摘要被截断：看不全，不下结论
	for i := 0; i < MaxGuiProbeComposers; i++ {
		p.Composers = append(p.Composers, GuiProbeComposer{Conv: "x"})
	}
	if it := itemOf(t, EvaluateNewReadiness(p, "", guiTestRepo), ReadyForegroundDraft); it.State != ReadyUnknown {
		t.Errorf("摘要被截断且没找到选中行的输入框应是 unknown: %+v", it)
	}
}

// 分组摘要被截断（侧栏里的分组多于 MaxGuiProbeRepos）：没找到不能当作「分组不存在」。
func TestEvaluateNewReadinessTruncatedRepos(t *testing.T) {
	p := readyProbe()
	p.Repos = nil
	for i := 0; i < MaxGuiProbeRepos; i++ {
		p.Repos = append(p.Repos, GuiProbeRepo{Repo: "repo:github.com/o/other", NewAgents: 1, NewEnabled: 1})
	}
	p.ReposTotal = MaxGuiProbeRepos + 7
	r := EvaluateNewReadiness(p, "", guiTestRepo)
	if it := itemOf(t, r, ReadyRepoGroup); it.State != ReadyUnknown || it.Detail == "" {
		t.Errorf("分组被截断时应是 unknown 并说明原因: %+v", it)
	}
	if r.Ready || r.FirstFail() != nil {
		t.Errorf("被截断时既不就绪也不该冒红灯: %+v", r)
	}
}

func TestEvaluateNewReadinessProbeFailed(t *testing.T) {
	r := EvaluateNewReadiness(nil, GuiErrDisabled, guiTestRepo)
	if r.Ready || r.Code != GuiErrDisabled || len(r.Items) != len(readyOrder) {
		t.Fatalf("探查没成功应整体标记: %+v", r)
	}
	for _, it := range r.Items {
		if it.State != ReadyUnknown {
			t.Errorf("探查没成功时每一项都是 unknown: %+v", it)
		}
	}
	if r := EvaluateNewReadiness(nil, "", guiTestRepo); r.Code != GuiErrCDP {
		t.Errorf("没有快照也没有错误码按 cdp_error: %+v", r)
	}
	if r := EvaluateNewReadiness(readyProbe(), "", ""); r.Code != GuiErrBadRequest || r.Ready {
		t.Errorf("没有仓库分组是调用方的错误: %+v", r)
	}
	// 失败的动作带回的快照也能用：窗口不止一个时，快照里的页面个数就是红灯的依据
	failed := &GuiProbe{Reachable: true, Pages: 2}
	if ff := EvaluateNewReadiness(failed, GuiErrAmbiguousPage, guiTestRepo).FirstFail(); ff == nil || ff.ID != ReadyPage {
		t.Errorf("带快照的失败应用快照评估: %+v", ff)
	}
}

func TestEvaluateNewReadinessJSONShape(t *testing.T) {
	raw, err := json.Marshal(EvaluateNewReadiness(readyProbe(), "", guiTestRepo))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"repo", "ready", "level", "items"} {
		if _, ok := m[k]; !ok {
			t.Errorf("JSON 里缺 %q: %s", k, raw)
		}
	}
	if strings.Contains(string(raw), `"code"`) {
		t.Errorf("全绿时不该出现 code 字段: %s", raw)
	}
}

func TestGuiProbeNewFieldsSanitized(t *testing.T) {
	p := &GuiProbe{
		Reachable: true, Pages: 1, Level: 99, Running: -5, ReposTotal: 1 << 40,
		Repos: []GuiProbeRepo{{Repo: guiTestRepo, Rows: 1, NewAgents: 1, NewEnabled: 1 << 40}},
		Proc: &GuiProc{
			State: "bogus", Procs: -1, UptimeSec: 1 << 60, CPUNow: math.NaN(), CPUAvg: math.Inf(1), WindowSec: -1,
			Samples: 1 << 40, RSSMB: -3, Note: "备注\x00\u202e",
		},
	}
	got := GuiRes{Outcome: GuiOutcomeRead, Probe: p}.Sanitized().Probe
	if got.Level != GuiProbeLevel {
		t.Errorf("Level 夹到 Hub 认得的最高值: %d", got.Level)
	}
	if got.Running != 0 || got.ReposTotal != maxGuiCount {
		t.Errorf("计数净化不对: running=%d repos_total=%d", got.Running, got.ReposTotal)
	}
	if got.Repos[0].NewEnabled != maxGuiCount {
		t.Errorf("NewEnabled 要夹住: %d", got.Repos[0].NewEnabled)
	}
	pr := got.Proc
	if pr == nil || pr.State != GuiProcError {
		t.Fatalf("未知的进程状态按 error 处理: %+v", pr)
	}
	if pr.Procs != 0 || pr.UptimeSec != maxGuiProcUptime || pr.CPUNow != 0 || pr.CPUAvg != 0 || pr.WindowSec != 0 || pr.Samples != maxGuiProcCount || pr.RSSMB != 0 {
		t.Errorf("进程指标夹取不对: %+v", pr)
	}
	if strings.ContainsAny(pr.Note, "\x00\u202e") {
		t.Errorf("备注没有净化: %q", pr.Note)
	}
	// 序列化必须成功：NaN / Inf 进不了 JSON，净化要把它们清掉
	if _, err := json.Marshal(got); err != nil {
		t.Fatalf("净化后的快照应能序列化: %v", err)
	}

	// 旧 Agent（Level 0）不报 ReposTotal：不要凭空编一个
	old := GuiRes{Outcome: GuiOutcomeRead, Probe: &GuiProbe{Reachable: true, Pages: 1, Repos: []GuiProbeRepo{{Repo: guiTestRepo}}}}.Sanitized().Probe
	if old.Level != 0 || old.ReposTotal != 0 || old.Proc != nil {
		t.Errorf("旧 Agent 的快照不应多出新字段: %+v", old)
	}
	// Level 1 的 ReposTotal 至少等于保留的分组数
	lv1 := GuiRes{Outcome: GuiOutcomeRead, Probe: &GuiProbe{Reachable: true, Pages: 1, Level: 1, Repos: []GuiProbeRepo{{Repo: guiTestRepo}}}}.Sanitized().Probe
	if lv1.ReposTotal != 1 {
		t.Errorf("ReposTotal 至少等于保留的分组数: %d", lv1.ReposTotal)
	}
}

func TestGuiProcKnownStatesKept(t *testing.T) {
	for _, st := range []string{GuiProcRunning, GuiProcWarming, GuiProcNotFound, GuiProcAmbiguous, GuiProcUnsupported, GuiProcError} {
		got := (&GuiProc{State: st, CPUNow: 12.34, CPUAvg: 56.78, Procs: 3, RSSMB: 100}).sanitized()
		if got.State != st {
			t.Errorf("已知状态 %q 应原样保留: %q", st, got.State)
		}
		if got.CPUNow != 12.3 || got.CPUAvg != 56.8 {
			t.Errorf("CPU 保留一位小数: now=%v avg=%v", got.CPUNow, got.CPUAvg)
		}
	}
	if (*GuiProc)(nil).sanitized() != nil {
		t.Error("nil 的进程指标净化后仍是 nil")
	}
}

// 最坏情形加上进程指标：仍必须低于 Hub 读取端的帧上限。
func TestGuiResWorstCaseWithProcFitsControlFrame(t *testing.T) {
	long := strings.Repeat("长", 1000)
	p := readyProbe()
	p.Browser, p.Selectors = long, long
	p.Proc = &GuiProc{State: GuiProcRunning, Note: long, Procs: maxGuiCount, UptimeSec: maxGuiProcUptime, CPUNow: 1e9, CPUAvg: 1e9, RSSMB: 1 << 40}
	for i := 0; i < 5*MaxGuiProbeRows; i++ {
		p.Rows = append(p.Rows, GuiProbeRow{ID: strings.Repeat("a", 64), Repo: "repo:" + strings.Repeat("长", 190), State: long, Selected: true, Mounted: true})
	}
	got := GuiRes{Outcome: GuiOutcomeRead, Probe: p}.Sanitized()
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > MaxGuiResBytes {
		t.Fatalf("净化后的应答 %d 字节，超过 MaxGuiResBytes=%d", len(raw), MaxGuiResBytes)
	}
	if got.Probe == nil || got.Probe.Proc == nil {
		t.Fatalf("削减行摘要时不该先丢掉进程指标: %+v", got.Probe)
	}
}

// 每一项都带「条件文字」；红灯带「你要做什么」，绿灯与未知没有；两者来自 GuiAdvice，网页与命令行共用。
func TestReadyItemsCarryLabelsAndAdvice(t *testing.T) {
	seen := map[string]bool{}
	for _, id := range readyOrder {
		l := ReadyLabel(id)
		if l == "" || seen[l] {
			t.Errorf("项 %q 的条件文字缺失或与别的项重复：%q", id, l)
		}
		seen[l] = true
	}
	if ReadyLabel("no_such_item") != "" {
		t.Error("不认识的项没有文字")
	}

	// 全绿：每项有文字，没有建议
	r := EvaluateNewReadiness(readyProbe(), "", guiTestRepo)
	for _, it := range r.Items {
		if it.Label != ReadyLabel(it.ID) || it.Advice != "" {
			t.Errorf("绿灯：%+v", it)
		}
	}

	// 仓库分组不存在：红灯带建议，建议就是该错误码的建议；后面依赖它的项是未知，没有建议
	p := readyProbe()
	p.Repos, p.ReposTotal = nil, 0
	r = EvaluateNewReadiness(p, "", guiTestRepo)
	g := itemOf(t, r, ReadyRepoGroup)
	if g.State != ReadyFail || g.Code != GuiErrRepoNotFound || g.Advice != GuiAdvice(GuiErrRepoNotFound) || g.Advice == "" {
		t.Errorf("红灯：%+v", g)
	}
	if b := itemOf(t, r, ReadyNewButton); b.State != ReadyUnknown || b.Advice != "" || b.Label == "" {
		t.Errorf("未知：%+v", b)
	}

	// 每一个可能出红灯的项，建议都不为空
	for _, id := range readyOrder {
		for _, mut := range readyBreakers(id) {
			p := readyProbe()
			mut(p)
			it := itemOf(t, EvaluateNewReadiness(p, "", guiTestRepo), id)
			if it.State != ReadyFail {
				t.Errorf("项 %s 的这个改动没有让它变红：%+v", id, it)
				continue
			}
			if it.Advice == "" || it.Code == "" || it.Advice != GuiAdvice(it.Code) {
				t.Errorf("项 %s 的红灯没有建议：%+v", id, it)
			}
		}
	}

	// 探查本身没成功：整次评估带着该错误码的建议，每一项仍有条件文字
	r = EvaluateNewReadiness(nil, GuiErrDisabled, guiTestRepo)
	if r.Code != GuiErrDisabled || r.Advice != GuiAdvice(GuiErrDisabled) || r.Advice == "" {
		t.Errorf("探查没成功：%+v", r)
	}
	for _, it := range r.Items {
		if it.Label == "" || it.Advice != "" {
			t.Errorf("探查没成功时各项只有文字、没有逐项建议：%+v", it)
		}
	}
	// 调用方的错误（repo 为空）没有可做的事
	if r := EvaluateNewReadiness(readyProbe(), "", ""); r.Code != GuiErrBadRequest || r.Advice != "" {
		t.Errorf("repo 为空：%+v", r)
	}
}

// readyBreakers 给出能让某一项变红的几种快照改动（只用来检查每个红灯都带建议）。
func readyBreakers(id string) []func(*GuiProbe) {
	check := func(name string, got int) func(*GuiProbe) { return func(p *GuiProbe) { setCheck(p, name, got) } }
	switch id {
	case ReadyEndpoint:
		return []func(*GuiProbe){func(p *GuiProbe) { p.Reachable = false }}
	case ReadyPage:
		return []func(*GuiProbe){func(p *GuiProbe) { p.Pages = 0 }, func(p *GuiProbe) { p.Pages = 2 }}
	case ReadySidebar:
		return []func(*GuiProbe){check("sidebar", 0), check("sidebar", 2)}
	case ReadyRepoGroup:
		return []func(*GuiProbe){func(p *GuiProbe) { p.Repos, p.ReposTotal = nil, 0 }}
	case ReadyNewButton:
		return []func(*GuiProbe){
			func(p *GuiProbe) { p.Repos[0].NewAgents = 0 },
			func(p *GuiProbe) { p.Repos[0].NewAgents = 2 },
			func(p *GuiProbe) { p.Repos[0].NewEnabled = 0 },
		}
	case ReadyDialog:
		return []func(*GuiProbe){func(p *GuiProbe) { p.Blockers = 1 }}
	case ReadySelection:
		return []func(*GuiProbe){check("selected", 2)}
	case ReadyForegroundDraft:
		return []func(*GuiProbe){check("foreground_draft", 1)}
	case ReadyOrphanEditor:
		return []func(*GuiProbe){check("orphan_editors", 1)}
	}
	return nil
}
