package guiwake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Cursor「Agents」窗口的只读勘察（任务 #324；#320 方案 §3.2 的勘察协议）。
//
// 它回答一个问题：点了仓库分组里的「New Agent」之后，新会话输入框周围到底有什么——有没有应用内的目录 / 环境 / 分支选择器、
// 弹层里有多少项、有没有搜索框和「添加 / 打开文件夹」入口，点那个入口会不会出现新的窗口或调试目标。
// 这些在 #295 / #320 的设计稿里一直是「完全未知」，没有证据之前不该为「目录没添加 / 被挤出快捷选择」这类情况设计自动化，所以先勘察。
//
// 它只做这几件事：
//   - 只读预检（不点任何东西）：连得上、恰好一个「Cursor Agents」页面、侧栏唯一、目标仓库分组与 New Agent 按钮唯一且可用、
//     没有对话框、任何输入框里都没有草稿、没有残留的新会话输入框、至多一个选中行。任何一项不满足就停手（退出码 2），什么都不点。
//   - 点一次目标分组的「New Agent」（只会多出一个空的新会话输入框）；记录输入框周围的 DOM 骨架（只记标签、角色、aria-label、
//     可见短文字、data-* 名与值）。
//   - 找出「可展开」的控件（aria-haspopup / combobox / aria-expanded），逐个只展开、不选择：数选项、看有没有搜索框、滚动容器、
//     「添加 / 打开」类入口，并对比展开前后的调试目标；然后再点一次触发控件收起，收不起来就停手。
//   - 收尾：把窗口恢复成勘察之前的样子（重新选回原来选中的会话行，空的新会话输入框随之消失），核对行数与选中状态与勘察前一致。
//
// 它绝不做：输入任何文字（不调用 Input.insertText）、按任何键（只有鼠标点击与只读求值：guiwake 包的设计边界是「不按键」）、点发送、点选项（只展开）、点「添加 / 打开文件夹」（除非显式 ProbeAddEntry）、
// 连回环以外的地址、写除报告以外的任何文件（报告由调用方写）、读写 Agent 的数据目录与同意文件。
//
// 页面里执行的脚本是源码里的常量（survey_script.go）：只读（getBoundingClientRect / getComputedStyle / elementFromPoint），
// 不派发事件、不改节点，只在 window.__rmSurvey 上挂一个辅助对象，收尾时删除。选择器、排除词与入口词以 JSON 字面量传进去，只是数据。
// 第一版是 Node 脚本（scripts/gui-survey，已由这个实现取代并删除，git 历史里可查）；页面脚本、流程与退出码原样移植，
// 为的是不再需要 Node：主机上已经有 relaymesh-agent，直接 `relaymesh-agent gui-wake survey` 即可。

const (
	// 不会被自动展开的控件（附件 / 语音 / 发送 / 关闭 / 删除之类：它们不是选择器，点了可能真的做事或打开系统对话框）。
	surveyExcludeLabel = `(attach|upload|file|image|photo|paste|voice|mic|dictat|record|send|submit|stop|close|delete|remove|archive|cancel|clear|trash|share|copy|附件|上传|图片|语音|录音|发送|停止|关闭|删除|移除|归档|取消|清除|分享|复制)`
	// 弹层里「添加 / 打开」一类入口的文字特征（只标记，除非 ProbeAddEntry 否则不点）。
	surveyAddEntryText  = `(add|open|browse|choose|select folder|new folder|import|添加|打开|浏览|选择.{0,6}(文件夹|目录)|文件夹|目录)`
	surveyMoreEntryText = `(show more|show all|load more|more\.\.\.|更多|展开全部|查看全部)`
)

// 展开控件的方式。
const (
	SurveyExpandAsk  = "ask"  // 每个都问
	SurveyExpandAuto = "auto" // 自动展开所有非排除项
	SurveyExpandNone = "none" // 只记骨架，不展开
)

// 报告里的遮盖程度。
const (
	SurveyRedactNormal = "normal" // 路径 / 网址 / 邮箱形态 / 含长数字或 UUID / 超过 24 个字符的文字只留长度与形态
	SurveyRedactAll    = "all"    // 全部文字只留长度
	SurveyRedactNone   = "none"   // 原文
)

// 勘察结果（SurveyReport.Result）。
const (
	SurveyResultOK            = "ok"
	SurveyResultAnomalies     = "ok_with_anomalies"
	SurveyResultError         = "error"
	SurveyResultRefused       = "refused"
	SurveyResultPreflightOnly = "preflight_only"
	SurveyResultCancelled     = "cancelled"
)

// SurveyOptions 是一次勘察的参数。零值之外的字段都经 Validate 校验。
type SurveyOptions struct {
	// Endpoint 是 Cursor 的调试端点，只接受 http://127.0.0.1:<端口>（与 gui-wake 的同意文件同一套规则）。空 = http://127.0.0.1:9222。
	Endpoint string
	// Repo 是目标仓库分组（与侧栏分组的 data-agent-drop-section-id 一致，不区分大小写）。空 = 只做预检（不点任何东西）。
	Repo string
	// Yes 为真：预检通过后不再询问，直接点「New Agent」。非交互运行（没有 Ask）必须加它才会点。
	Yes bool
	// Expand：ask / auto / none；空 = 有 Ask 时 ask，否则 none。
	Expand string
	// AlsoExpand 是额外展开 aria-label / 文字匹配这个正则的控件（即使默认被排除）；Go 正则，不区分大小写。
	AlsoExpand string
	// ProbeAddEntry：展开弹层后点其中「添加 / 打开」一类入口，对比调试目标的变化（可能弹出系统对话框，需要人手动取消）。
	ProbeAddEntry bool
	// Redact：normal（默认）/ all / none。
	Redact string
	// PageTitle 是「Agents」页面标题里要包含的文字，默认 Cursor Agents。
	PageTitle string
	// Timeout 是单项等待上限，默认 8 秒。
	Timeout time.Duration
}

// SurveyIO 是勘察与外界的交互：日志与询问。Ask 为 nil 表示没有可以问的人（非交互）。
type SurveyIO struct {
	Log func(string)
	Ask func(question string) bool
}

func (o SurveyOptions) withDefaults() SurveyOptions {
	if strings.TrimSpace(o.Endpoint) == "" {
		o.Endpoint = "http://127.0.0.1:9222"
	}
	if o.Redact == "" {
		o.Redact = SurveyRedactNormal
	}
	if o.PageTitle == "" {
		o.PageTitle = "Cursor Agents"
	}
	if o.Timeout == 0 {
		o.Timeout = 8 * time.Second
	}
	o.Repo = strings.TrimSpace(o.Repo)
	return o
}

// Validate 校验参数（对填过默认值的选项）：写错了就报错，不悄悄忽略。
func (o SurveyOptions) Validate() error {
	o = o.withDefaults()
	switch o.Expand {
	case "", SurveyExpandAsk, SurveyExpandAuto, SurveyExpandNone:
	default:
		return errors.New("expand 只能是 ask / auto / none")
	}
	switch o.Redact {
	case SurveyRedactNormal, SurveyRedactAll, SurveyRedactNone:
	default:
		return errors.New("redact 只能是 normal / all / none")
	}
	if o.Timeout < time.Second {
		return errors.New("timeout 要不小于 1 秒")
	}
	if o.AlsoExpand != "" {
		if _, err := regexp.Compile("(?i)" + o.AlsoExpand); err != nil {
			return errors.New("also-expand 不是合法的正则")
		}
	}
	return nil
}

// ---- 报告 ----

// SurveyReport 是勘察报告（写成 JSON）。页面里来的东西（骨架、文字）已按 Redact 在页面里处理过。
type SurveyReport struct {
	Tool        string             `json:"tool"`
	Version     int                `json:"version"`
	Started     string             `json:"started"`
	Finished    string             `json:"finished"`
	DurationMs  int64              `json:"durationMs"`
	Host        map[string]string  `json:"host"`
	Endpoint    string             `json:"endpoint"`
	Browser     string             `json:"browser"`
	Mode        map[string]any     `json:"mode"`
	Preflight   map[string]any     `json:"preflight"`
	Steps       []SurveyStep       `json:"steps"`
	NewComposer map[string]any     `json:"newComposer"`
	Candidates  []SurveyCandidate  `json:"candidates"`
	Expansions  []*SurveyExpansion `json:"expansions"`
	AddProbe    map[string]any     `json:"addProbe"`
	Restore     map[string]any     `json:"restore"`
	Hints       []string           `json:"hints"`
	Anomalies   []SurveyAnomaly    `json:"anomalies"`
	Result      string             `json:"result"`
	Error       string             `json:"error,omitempty"`
}

// SurveyStep 是流程里的一步。
type SurveyStep struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Ms     int64  `json:"ms"`
	Detail any    `json:"detail,omitempty"`
	Error  string `json:"error,omitempty"`
}

// SurveyAnomaly 是一个异常：与预期不符的事，勘察会据此停手或在报告里写明。
type SurveyAnomaly struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// SurveyCandidate 是新输入框周围一个「可展开」的控件。A / Tx 在 Redact 之后可能是 {m, n} 形态而不是字符串。
type SurveyCandidate struct {
	I        int    `json:"i"`
	T        string `json:"t"`
	R        string `json:"r"`
	A        any    `json:"a"`
	Tx       any    `json:"tx"`
	Hp       string `json:"hp"`
	Ex       string `json:"ex"`
	Excluded bool   `json:"excluded"`
	Dis      bool   `json:"dis"`
	Rc       []int  `json:"rc"`
}

// SurveyEntry 是弹层里一个「添加 / 打开」或「更多」类入口（只标记，默认不点）。
type SurveyEntry struct {
	I    int    `json:"i"`
	Kind string `json:"kind"`
	T    string `json:"t"`
	R    string `json:"r"`
	Tx   any    `json:"tx"`
}

// SurveyPopup 是展开一个控件之后新出现的那一块（弹层）的概况。
type SurveyPopup struct {
	Roots            int               `json:"roots"`
	Options          int               `json:"options"`
	HasSearch        bool              `json:"hasSearch"`
	ScrollContainers int               `json:"scrollContainers"`
	Entries          []SurveyEntry     `json:"entries"`
	Skel             []json.RawMessage `json:"skel,omitempty"`
}

// SurveyTargetBrief 是一个新出现的调试目标：只留类型与网址形态，不留标题与路径。
type SurveyTargetBrief struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// SurveyExpansion 是对一个控件的展开记录。没确认（ask 里回答了否）的只有 I / Control / Confirmed。
type SurveyExpansion struct {
	I          int                 `json:"i"`
	Control    SurveyCandidate     `json:"control"`
	Confirmed  bool                `json:"confirmed"`
	Opened     *bool               `json:"opened,omitempty"`
	ClosedBy   *string             `json:"closedBy,omitempty"`
	NewTargets []SurveyTargetBrief `json:"newTargets,omitempty"`
	Popup      *SurveyPopup        `json:"popup,omitempty"`
	Error      string              `json:"error,omitempty"`
}

// ---- 页面里来的结果 ----

type svRow struct {
	H        string `json:"h"`
	Selected bool   `json:"selected"`
	State    string `json:"state"`
}

type svRepo struct {
	H          string `json:"h"`
	Name       string `json:"name"`
	Rows       int    `json:"rows"`
	NewAgents  int    `json:"newAgents"`
	NewEnabled int    `json:"newEnabled"`
}

type svEditor struct {
	IDEmpty bool `json:"idEmpty"`
	Draft   bool `json:"draft"`
	Visible bool `json:"visible"`
}

type svOverview struct {
	Sidebars int        `json:"sidebars"`
	Rows     []svRow    `json:"rows"`
	Repos    []svRepo   `json:"repos"`
	Editors  []svEditor `json:"editors"`
	// Blockers 是「人眼可见、会挡住点击」口径的对话框个数（预检 / 收尾核对按它判断）；BlockersLoose 是旧口径（与 Agent 现行脚本一致：
	// 有宽高、非 display:none / visibility:hidden、自身 opacity>0）；BlockerList 是最多 6 个命中元素的外形（#331，不含文字内容）。
	Blockers      int              `json:"blockers"`
	BlockersLoose int              `json:"blockersLoose"`
	BlockerList   []map[string]any `json:"blockerList"`
	Win           []int            `json:"win"`
}

type svSel struct {
	N  int    `json:"n"`
	ID string `json:"id"`
}

type svPoint struct {
	OK   bool    `json:"ok"`
	Code string  `json:"code"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
}

type svRegion struct {
	N        int             `json:"n"`
	Levels   int             `json:"levels"`
	Shell    bool            `json:"shell"`
	Elements int             `json:"elements"`
	Skel     json.RawMessage `json:"skel"`
}

type svCand struct {
	SurveyCandidate
	Raw struct {
		A  string `json:"a"`
		Tx string `json:"tx"`
	} `json:"raw"`
}

// surveyStop 是流程里「停手」的错误：restoreOnly 表示不算意外（异常已记，只需要把窗口恢复原样）。
type surveyStop struct {
	msg         string
	restoreOnly bool
}

func (e *surveyStop) Error() string { return e.msg }

type surveyEarly struct {
	result string
	code   int
}

// targetBrief 只留类型与「网址形态」，不留标题与路径。
func targetBrief(t Target) SurveyTargetBrief {
	shape := "other"
	switch u := t.URL; {
	case strings.HasPrefix(u, "about:"):
		shape = "about"
	case strings.HasPrefix(u, "vscode-file:"):
		shape = "vscode-file"
	case strings.HasPrefix(u, "http://"), strings.HasPrefix(u, "https://"):
		shape = "http"
	case strings.HasPrefix(u, "devtools:"):
		shape = "devtools"
	}
	return SurveyTargetBrief{Type: t.Type, URL: shape}
}

// sleepCtx 睡一会儿，ctx 结束就提前返回。
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// waitUntil 每隔 interval 调一次 fn，直到它返回 true、出错、超时或 ctx 结束；返回最后一次的结果。
func waitUntil(ctx context.Context, timeout, interval time.Duration, fn func() (bool, error)) (bool, error) {
	end := time.Now().Add(timeout)
	for {
		ok, err := fn()
		if err != nil || ok {
			return ok, err
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return false, nil
		}
		sleepCtx(ctx, interval)
	}
}

// logRepoGroups 把窗口里的仓库分组写到控制台（运行的人自己的屏幕）：分组名是真实的，**只在这里出现，不进报告**。
func logRepoGroups(logf func(string, ...any), repos []svRepo) {
	if len(repos) == 0 {
		logf("窗口里没有读到仓库分组。")
		return
	}
	logf("窗口里的仓库分组（--repo 照这个写；只显示在这里，不进报告）：")
	for _, g := range repos {
		logf("  %s（会话行 %d 条，New Agent 按钮 %d 个）", g.Name, g.Rows, g.NewAgents)
	}
}

// RunSurvey 做一次勘察，返回报告与退出码：
//
//	0 勘察完成且窗口已恢复（或没点任何东西就结束：预检后回答了「否」、没有交互且没加 Yes）；
//	1 勘察完成但有异常（见报告 Anomalies）；
//	2 预检不通过或参数 / 端点有问题：什么都没点；
//	3 意外错误（已尽力恢复，报告里有 Error）。
//
// ctx 结束时会停止后续动作，但收尾（把窗口恢复原样）仍会用一个独立的、有上限的 ctx 跑完。
func RunSurvey(ctx context.Context, opts SurveyOptions, sio SurveyIO) (*SurveyReport, int) {
	opts = opts.withDefaults()
	log := sio.Log
	if log == nil {
		log = func(string) {}
	}
	logf := func(format string, a ...any) { log(fmt.Sprintf(format, a...)) }
	t0 := time.Now()
	rep := &SurveyReport{
		Tool: "gui-survey", Version: 1, Started: t0.UTC().Format(time.RFC3339), Endpoint: opts.Endpoint,
		Host: map[string]string{"platform": runtime.GOOS, "arch": runtime.GOARCH, "go": runtime.Version()},
		Mode: map[string]any{
			"yes": opts.Yes, "expand": opts.Expand, "redact": opts.Redact, "probeAddEntry": opts.ProbeAddEntry,
			"repoGiven": opts.Repo != "", "alsoExpand": opts.AlsoExpand != "",
		},
		Steps: []SurveyStep{}, Candidates: []SurveyCandidate{}, Expansions: []*SurveyExpansion{}, Hints: []string{}, Anomalies: []SurveyAnomaly{},
		Result: "not_started",
	}
	anomaly := func(code, detail string) {
		rep.Anomalies = append(rep.Anomalies, SurveyAnomaly{Code: code, Detail: detail})
		if detail != "" {
			logf("  ！异常：%s（%s）", code, detail)
		} else {
			logf("  ！异常：%s", code)
		}
	}
	finish := func(result string) *SurveyReport {
		rep.Result = result
		rep.Finished = time.Now().UTC().Format(time.RFC3339)
		rep.DurationMs = time.Since(t0).Milliseconds()
		return rep
	}
	step := func(name string, fn func() (any, error)) (any, error) {
		s := time.Now()
		detail, err := fn()
		if err != nil {
			rep.Steps = append(rep.Steps, SurveyStep{Name: name, OK: false, Ms: time.Since(s).Milliseconds(), Error: err.Error()})
			return nil, err
		}
		rep.Steps = append(rep.Steps, SurveyStep{Name: name, OK: true, Ms: time.Since(s).Milliseconds(), Detail: detail})
		return detail, nil
	}
	refuse := func(reasons []string, format string, a ...any) (*SurveyReport, int) {
		if rep.Preflight == nil {
			rep.Preflight = map[string]any{}
		}
		rep.Preflight["ok"], rep.Preflight["reasons"] = false, reasons
		logf(format, a...)
		return finish(SurveyResultRefused), 2
	}

	if err := opts.Validate(); err != nil {
		return refuse([]string{"bad_options"}, "拒绝：参数有问题：%v。", err)
	}
	port, err := ParseEndpoint(opts.Endpoint)
	if err != nil {
		return refuse([]string{"endpoint_not_loopback"}, "拒绝：调试端口只允许 http://127.0.0.1:<端口>（%v）。", err)
	}
	ep := newEndpoint(port)

	// 1. 找页面
	version, err := ep.version(ctx)
	if err != nil {
		rep.Preflight = map[string]any{"error": err.Error()}
		return refuse([]string{"unreachable"}, "拒绝：连不上调试端口 %s（%v）。Cursor 要用 --remote-debugging-port 启动。", opts.Endpoint, err)
	}
	rep.Browser = version
	all, err := ep.list(ctx)
	if err != nil {
		rep.Preflight = map[string]any{"error": err.Error()}
		return refuse([]string{"unreachable"}, "拒绝：读不到调试端口上的页面列表（%v）。", err)
	}
	var pages, hits []Target
	for _, t := range all {
		if t.Type != "page" {
			continue
		}
		pages = append(pages, t)
		if strings.Contains(t.Title, opts.PageTitle) {
			hits = append(hits, t)
		}
	}
	rep.Preflight = map[string]any{"pages": len(pages), "matchingPages": len(hits)}
	if len(hits) != 1 {
		reason := "no_page"
		if len(hits) > 1 {
			reason = "ambiguous_page"
		}
		return refuse([]string{reason}, "拒绝：调试端口上标题含「%s」的页面有 %d 个（需要恰好 1 个；页面共 %d 个）。", opts.PageTitle, len(hits), len(pages))
	}
	page := hits[0]
	if err := ep.checkWSURL(page.WebSocketDebuggerURL); err != nil {
		return refuse([]string{"ws_not_loopback"}, "拒绝：%v。", err)
	}
	conn, err := dialCDP(ctx, page.WebSocketDebuggerURL, opts.Timeout)
	if err != nil {
		return refuse([]string{"ws_failed"}, "拒绝：连接页面失败（%v）。", err)
	}

	var (
		installed   bool
		clicked     bool // 只要点过任何东西，收尾就要恢复
		baselineSel svSel
		baseOv      svOverview
		code        int
	)
	// H 调页面里辅助对象的一个方法：参数以 JSON 字面量出现，结果解到 out。
	H := func(c context.Context, fn string, out any, args ...any) error {
		parts := make([]string, len(args))
		for i, a := range args {
			b, err := json.Marshal(a)
			if err != nil {
				return err
			}
			parts[i] = string(b)
		}
		return conn.evaluate(c, "window.__rmSurvey."+fn+"("+strings.Join(parts, ",")+")", out)
	}
	click := func(x, y float64) error {
		clicked = true
		return conn.click(ctx, x, y)
	}
	pointOf := func(c context.Context, kind string, arg any) (svPoint, error) {
		var p svPoint
		err := H(c, "pointOf", &p, kind, arg)
		return p, err
	}
	overview := func(c context.Context) (svOverview, error) {
		var ov svOverview
		err := H(c, "overview", &ov)
		return ov, err
	}
	selected := func(c context.Context) (svSel, error) {
		var s svSel
		err := H(c, "selectedRowId", &s)
		return s, err
	}
	popupOpen := func() (bool, error) {
		var open bool
		err := H(ctx, "popupOpen", &open)
		return open, err
	}
	cleanup := func(c context.Context) { _ = H(c, "cleanup", nil) }

	var early *surveyEarly
	runErr := func() error {
		// 2. 装辅助对象（只读）
		if _, err := step("install_helper", func() (any, error) {
			sel := DefaultSelectors()
			sel.Shell = "[data-agent-panel-conversation-shell]" // 新会话的面板不一定带编号属性，勘察不依赖它
			cfg, err := json.Marshal(map[string]any{
				"sel": sel, "redact": opts.Redact, "excludeLabel": surveyExcludeLabel,
				"addEntryText": surveyAddEntryText, "moreEntryText": surveyMoreEntryText,
			})
			if err != nil {
				return nil, err
			}
			var ok bool
			if err := conn.evaluate(ctx, "("+surveyHelperJS+")("+string(cfg)+")", &ok); err != nil {
				return nil, err
			}
			installed = true
			return nil, nil
		}); err != nil {
			return err
		}

		// 3. 预检（不点任何东西）
		wantRepo := strings.ToLower(opts.Repo)
		ov, err := overview(ctx) // 含真实的仓库分组名：只在内存里用，不进报告
		if err != nil {
			return err
		}
		_, _ = step("preflight", func() (any, error) {
			return map[string]any{"sidebars": ov.Sidebars, "rows": len(ov.Rows), "repos": len(ov.Repos), "editors": len(ov.Editors), "blockers": ov.Blockers, "blockersLoose": ov.BlockersLoose}, nil
		})
		baseOv = ov
		if baselineSel, err = selected(ctx); err != nil {
			return err
		}
		var grp []svRepo
		if wantRepo != "" {
			for _, g := range ov.Repos {
				if g.Name == wantRepo {
					grp = append(grp, g)
				}
			}
		}
		reasons := []string{}
		if ov.Sidebars != 1 {
			reasons = append(reasons, fmt.Sprintf("sidebar_count_%d", ov.Sidebars))
		}
		if ov.Blockers > 0 {
			reasons = append(reasons, "blocked_dialog")
		}
		draftEditors, composerEditors := 0, 0
		for _, e := range ov.Editors {
			if e.Draft {
				draftEditors++
			}
			if e.IDEmpty && e.Visible {
				composerEditors++
			}
		}
		if draftEditors > 0 {
			reasons = append(reasons, "draft_present")
		}
		if composerEditors > 0 {
			reasons = append(reasons, "stale_new_composer")
		}
		if baselineSel.N > 1 {
			reasons = append(reasons, "multiple_selected")
		}
		if wantRepo != "" {
			switch {
			case len(grp) != 1:
				if len(grp) == 0 {
					reasons = append(reasons, "repo_not_found")
				} else {
					reasons = append(reasons, "repo_ambiguous")
				}
			case grp[0].NewAgents != 1:
				if grp[0].NewAgents == 0 {
					reasons = append(reasons, "new_agent_missing")
				} else {
					reasons = append(reasons, "new_agent_ambiguous")
				}
			case grp[0].NewEnabled != 1:
				reasons = append(reasons, "new_agent_disabled")
			}
		} else {
			reasons = append(reasons, "no_repo_given")
		}
		running := 0
		for _, r := range ov.Rows {
			if strings.Contains(strings.ToLower(r.State), "progress") {
				running++
			}
		}
		pf := rep.Preflight
		pf["ok"], pf["reasons"] = len(reasons) == 0, reasons
		pf["sidebars"], pf["rows"], pf["runningRows"], pf["selectedRows"], pf["repoGroups"] = ov.Sidebars, len(ov.Rows), running, baselineSel.N, len(ov.Repos)
		if wantRepo != "" {
			tg := map[string]any{"found": len(grp), "newAgents": 0, "newEnabled": 0}
			if len(grp) > 0 {
				tg["newAgents"], tg["newEnabled"] = grp[0].NewAgents, grp[0].NewEnabled
			}
			pf["targetGroup"] = tg
		} else {
			pf["targetGroup"] = nil
		}
		pf["blockers"], pf["editors"], pf["draftEditors"], pf["newComposerEditors"], pf["window"] = ov.Blockers, len(ov.Editors), draftEditors, composerEditors, ov.Win
		pf["blockersLoose"] = ov.BlockersLoose
		if len(ov.BlockerList) > 0 {
			pf["blockerList"] = ov.BlockerList // 命中 role=dialog 选择器的元素外形（#331）：看不见的也在里面，n=0 并带 why
		}
		target := ""
		if wantRepo != "" {
			target = fmt.Sprintf("，目标分组 %d 个", len(grp))
		}
		logf("预检：侧栏 %d 个，会话行 %d 条（其中运行中 %d 条），仓库分组 %d 个%s，对话框 %s，有草稿的输入框 %d 个。",
			ov.Sidebars, len(ov.Rows), running, len(ov.Repos), target, blockerText(ov.Blockers, ov.BlockersLoose), draftEditors)
		if wantRepo == "" || len(grp) != 1 {
			logRepoGroups(logf, ov.Repos) // 没给 --repo、或给的不存在 / 不唯一：把窗口里有的分组列出来，运行的人好照着写
		}
		if len(reasons) > 0 {
			logf("预检不通过（%s）：什么都没点。", strings.Join(reasons, "、"))
			early = &surveyEarly{SurveyResultRefused, 2}
			return nil
		}

		// 4. 点之前的确认
		if !opts.Yes {
			if sio.Ask == nil {
				log("预检通过。这不是交互终端，没有加 --yes：到此为止，什么都没点。")
				early = &surveyEarly{SurveyResultPreflightOnly, 0}
				return nil
			}
			if !sio.Ask("预检通过。接下来会在窗口里点一次目标分组的「New Agent」（不输入、不发送），做完会把窗口恢复原样。继续吗？(y/N) ") {
				log("已取消：什么都没点。")
				early = &surveyEarly{SurveyResultCancelled, 0}
				return nil
			}
		}

		// 5. 点 New Agent
		before, err := ep.list(ctx) // 勘察前就有的调试目标；之后出现的才算「新的」
		if err != nil {
			return err
		}
		known := map[string]bool{}
		for _, t := range before {
			known[t.ID] = true
		}
		freshTargets := func() ([]SurveyTargetBrief, error) {
			now, err := ep.list(ctx)
			if err != nil {
				return nil, err
			}
			out := []SurveyTargetBrief{}
			for _, t := range now {
				if known[t.ID] {
					continue
				}
				out = append(out, targetBrief(t))
				known[t.ID] = true // 记下来：同一个新目标不重复报给后面的控件
			}
			return out, nil
		}
		if _, err := step("click_new_agent", func() (any, error) {
			p, err := pointOf(ctx, "newAgent", wantRepo)
			if err != nil {
				return nil, err
			}
			if !p.OK {
				return nil, fmt.Errorf("取点失败：%s", p.Code)
			}
			if err := click(p.X, p.Y); err != nil {
				return nil, err
			}
			return map[string]any{"point": "ok"}, nil
		}); err != nil {
			return err
		}
		var region svRegion
		found, err := waitUntil(ctx, opts.Timeout, 150*time.Millisecond, func() (bool, error) {
			var r svRegion
			if err := H(ctx, "region", &r); err != nil {
				return false, err
			}
			if r.N == 1 {
				region = r
				return true, nil
			}
			return false, nil
		})
		if err != nil {
			return err
		}
		if !found {
			var last svRegion
			_ = H(ctx, "region", &last)
			anomaly("composer_not_found", fmt.Sprintf("新输入框个数 %d", last.N))
			rep.NewComposer = map[string]any{"found": false, "count": last.N}
			return &surveyStop{msg: "没有出现恰好 1 个新会话输入框", restoreOnly: true}
		}
		rep.NewComposer = map[string]any{"found": true, "levels": region.Levels, "shell": region.Shell, "elements": region.Elements, "skeleton": region.Skel}
		logf("新输入框已出现：周围区域含 %d 个元素（骨架已记录）。", region.Elements)

		// 6. 候选控件
		var rawCands []svCand
		if err := H(ctx, "candidates", &rawCands); err != nil {
			return err
		}
		for _, c := range rawCands {
			rep.Candidates = append(rep.Candidates, c.SurveyCandidate) // 原文只用来匹配 AlsoExpand，不进报告
		}
		var also *regexp.Regexp
		if opts.AlsoExpand != "" {
			also = regexp.MustCompile("(?i)" + opts.AlsoExpand) // Validate 已确认合法
		}
		matchesAlso := func(i int) bool {
			return also != nil && (also.MatchString(rawCands[i].Raw.A) || also.MatchString(rawCands[i].Raw.Tx))
		}
		var todo []svCand
		for i, c := range rawCands {
			if !c.Dis && (!c.Excluded || matchesAlso(i)) {
				todo = append(todo, c)
			}
		}
		logf("可展开的控件：%d 个（其中 %d 个被排除或不可用）。", len(rawCands), len(rawCands)-len(todo))
		mode := opts.Expand
		if mode == "" {
			mode = SurveyExpandNone
			if sio.Ask != nil {
				mode = SurveyExpandAsk
			}
		}
		rep.Mode["expand"] = mode

		// 7. 逐个只展开、不选择
		if mode == SurveyExpandNone {
			return nil
		}
		for _, c := range todo {
			if c.I < 0 || c.I >= len(rawCands) { // 页面给的下标总是它在候选数组里的位置；不信任页面返回的数据，越界就跳过
				continue
			}
			raw := rawCands[c.I].Raw
			if mode == SurveyExpandAsk && sio.Ask != nil {
				desc := c.T
				if raw.A != "" {
					desc += fmt.Sprintf(" aria-label「%s」", truncateRunes(raw.A, 40))
				}
				if raw.Tx != "" {
					desc += fmt.Sprintf(" 文字「%s」", truncateRunes(raw.Tx, 40))
				}
				if !sio.Ask(fmt.Sprintf("展开这个控件吗：%s？（只展开、不选择）(y/N) ", desc)) {
					rep.Expansions = append(rep.Expansions, &SurveyExpansion{I: c.I, Control: c.SurveyCandidate, Confirmed: false})
					continue
				}
			}
			opened, closedBy := false, ""
			ex := &SurveyExpansion{I: c.I, Control: c.SurveyCandidate, Confirmed: true, Opened: &opened, ClosedBy: &closedBy}
			rep.Expansions = append(rep.Expansions, ex)
			if err := H(ctx, "markVisible", nil); err != nil {
				return err
			}
			p, err := pointOf(ctx, "cand", c.I)
			if err != nil {
				return err
			}
			if !p.OK {
				ex.Error = "取点失败：" + p.Code
				continue
			}
			if err := click(p.X, p.Y); err != nil {
				return err
			}
			var info *SurveyPopup
			if _, err := waitUntil(ctx, 1500*time.Millisecond, 150*time.Millisecond, func() (bool, error) {
				var r SurveyPopup
				if err := H(ctx, "popupSince", &r); err != nil {
					return false, err
				}
				if r.Roots > 0 {
					info = &r
					return true, nil
				}
				return false, nil
			}); err != nil {
				return err
			}
			var cs struct {
				Ex string `json:"ex"`
			}
			if err := H(ctx, "controlState", &cs, c.I); err != nil {
				return err
			}
			opened = info != nil || cs.Ex == "true"
			if info != nil {
				ex.Popup = info
			}
			fresh, err := freshTargets()
			if err != nil {
				return err
			}
			ex.NewTargets = fresh
			if len(fresh) > 0 {
				anomaly("new_target_appeared", fmt.Sprintf("展开第 %d 个控件后出现 %d 个新的调试目标", c.I, len(fresh)))
			}

			// 可选：点「添加 / 打开」入口（默认关）
			if opts.ProbeAddEntry && info != nil && rep.AddProbe == nil {
				var add *SurveyEntry
				for i := range info.Entries {
					if info.Entries[i].Kind == "add" {
						add = &info.Entries[i]
						break
					}
				}
				if add != nil {
					q, err := pointOf(ctx, "entry", add.I)
					if err != nil {
						return err
					}
					if !q.OK {
						rep.AddProbe = map[string]any{"control": c.I, "error": "取点失败：" + q.Code}
					} else {
						if err := click(q.X, q.Y); err != nil {
							return err
						}
						sleepCtx(ctx, 1500*time.Millisecond)
						nt, err := freshTargets()
						if err != nil {
							return err
						}
						responsive := true
						var two int
						if err := conn.evaluate(ctx, "1+1", &two); err != nil {
							responsive = false
						}
						rep.AddProbe = map[string]any{
							"control": c.I, "entry": map[string]any{"kind": add.Kind, "t": add.T, "r": add.R, "tx": add.Tx},
							"newTargets": nt, "pageResponsive": responsive, "leftOpen": len(nt),
						}
						hint := ""
						if len(nt) > 0 {
							hint = "（请手动关掉它）"
						}
						state := "仍可响应"
						if !responsive {
							state = "没有响应（如果弹出了系统对话框，请手动取消它）"
						}
						logf("点了「添加 / 打开」类入口：新的调试目标 %d 个%s，页面%s。", len(nt), hint, state)
						if !responsive {
							back, _ := waitUntil(ctx, 60*time.Second, time.Second, func() (bool, error) {
								var n int
								return conn.evaluate(ctx, "1+1", &n) == nil, nil
							})
							if !back {
								anomaly("page_unresponsive", "")
								return errors.New("页面一直没有恢复响应")
							}
						}
					}
				}
			}

			// 收起：再点一次触发控件（全程不按任何键——guiwake 包的设计边界是「不按键」，只有鼠标点击与只读求值）；收不起来就停手
			if opened {
				why := ""
				p2, err := pointOf(ctx, "cand", c.I)
				if err != nil {
					return err
				}
				if p2.OK {
					if err := click(p2.X, p2.Y); err != nil {
						return err
					}
				} else {
					why = "触发控件点不到：" + p2.Code
				}
				closed, err := waitUntil(ctx, 800*time.Millisecond, 100*time.Millisecond, func() (bool, error) {
					o, err := popupOpen()
					return !o, err
				})
				if err != nil {
					return err
				}
				if closed {
					closedBy = "toggle"
				} else {
					closedBy = "none"
					if why == "" {
						why = "再点一次触发控件没有收起"
					}
					anomaly("popup_not_closed", fmt.Sprintf("第 %d 个控件展开后收不起来（%s）", c.I, why))
					return &surveyStop{msg: "弹层收不起来，停手", restoreOnly: true}
				}
			}
		}
		return nil
	}()

	// 收尾用独立的 ctx：即使上面是被中断的（ctx 已结束），也要把页面里的辅助对象删掉、把窗口还原。
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 40*time.Second)
	defer rcancel()
	if early != nil {
		cleanup(rctx)
		conn.close()
		return finish(early.result), early.code
	}
	if runErr == nil {
		rep.Hints = surveyHints(rep)
		if len(rep.Anomalies) > 0 {
			code = 1
		}
	} else {
		var stop *surveyStop
		if errors.As(runErr, &stop) && stop.restoreOnly {
			code = 1
		} else {
			code = 3
			rep.Error = runErr.Error()
			logf("出错：%v（会尽力把窗口恢复原样）", runErr)
		}
	}

	// 8. 收尾：恢复窗口（只要点过任何东西）
	rep.Restore = map[string]any{"attempted": false}
	if installed {
		code = surveyRestore(rctx, rep, conn, H, pointOf, overview, selected, &baseOv, baselineSel, clicked, opts.Timeout, code, anomaly)
		cleanup(rctx)
	}
	conn.close()
	if code == 0 {
		log("完成：窗口已恢复原样。")
	} else {
		logf("结束（退出码 %d）：请看报告里的 anomalies。", code)
	}
	result := SurveyResultOK
	switch code {
	case 1:
		result = SurveyResultAnomalies
	case 3, 2:
		result = SurveyResultError
	}
	return finish(result), code
}

// surveyRestore 是收尾：重新选回原来选中的会话行（空的新输入框随之消失），再核对行数 / 选中状态 / 残留的输入框，
// 不一致就记异常。返回更新后的退出码。
func surveyRestore(
	ctx context.Context, rep *SurveyReport, conn *cdpConn,
	H func(context.Context, string, any, ...any) error,
	pointOf func(context.Context, string, any) (svPoint, error),
	overview func(context.Context) (svOverview, error),
	selected func(context.Context) (svSel, error),
	baseOv *svOverview, baselineSel svSel, clicked bool, timeout time.Duration, code int, anomaly func(string, string),
) int {
	fail := func(err error) int {
		rep.Restore["error"] = err.Error()
		anomaly("restore_error", err.Error())
		if code < 3 {
			return 3
		}
		return code
	}
	if clicked {
		rep.Restore["attempted"] = true
		// 不按任何键：直接点回原来选中的会话行——它会把空的新输入框和任何还开着的弹层一起收掉。点不到（被盖住）就如实报告，不硬点别处。
		if baselineSel.N == 1 {
			for attempt := 0; attempt < 3; attempt++ {
				now, err := selected(ctx)
				if err != nil {
					return fail(err)
				}
				o, err := overview(ctx)
				if err != nil {
					return fail(err)
				}
				composer := false
				for _, e := range o.Editors {
					if e.IDEmpty && e.Visible {
						composer = true
					}
				}
				if now.N == 1 && now.ID == baselineSel.ID && !composer {
					break
				}
				p, err := pointOf(ctx, "row", baselineSel.ID)
				if err != nil {
					return fail(err)
				}
				if !p.OK {
					anomaly("restore_click_failed", p.Code)
					break
				}
				if err := conn.click(ctx, p.X, p.Y); err != nil {
					return fail(err)
				}
				sleepCtx(ctx, 400*time.Millisecond)
			}
			_, err := waitUntil(ctx, timeout, 150*time.Millisecond, func() (bool, error) {
				o, err := overview(ctx)
				if err != nil {
					return false, err
				}
				s, err := selected(ctx)
				if err != nil {
					return false, err
				}
				for _, e := range o.Editors {
					if e.IDEmpty && e.Visible {
						return false, nil
					}
				}
				return s.N == 1 && s.ID == baselineSel.ID, nil
			})
			if err != nil {
				return fail(err)
			}
		}
	}
	o2, err := overview(ctx)
	if err != nil {
		return fail(err)
	}
	s2, err := selected(ctx)
	if err != nil {
		return fail(err)
	}
	hashes := func(rows []svRow) string {
		hs := make([]string, len(rows))
		for i, r := range rows {
			hs[i] = r.H
		}
		sort.Strings(hs)
		return strings.Join(hs, ",")
	}
	sameRows := hashes(o2.Rows) == hashes(baseOv.Rows)
	composerLeft, drafts := false, 0
	for _, e := range o2.Editors {
		if e.IDEmpty && e.Visible {
			composerLeft = true
		}
		if e.Draft {
			drafts++
		}
	}
	var selRestored any
	if baselineSel.N == 1 {
		selRestored = s2.N == 1 && s2.ID == baselineSel.ID
	} else if s2.N == 0 {
		selRestored = true
	}
	rep.Restore = map[string]any{
		"attempted": clicked, "rowsBefore": len(baseOv.Rows), "rowsAfter": len(o2.Rows), "sameRowSet": sameRows,
		"selectionRestored": selRestored, "leftoverComposer": composerLeft, "draftEditors": drafts, "blockers": o2.Blockers,
		"blockersLoose": o2.BlockersLoose,
	}
	if len(o2.BlockerList) > 0 {
		rep.Restore["blockerList"] = o2.BlockerList
	}
	if clicked {
		if !sameRows {
			anomaly("rows_changed", fmt.Sprintf("勘察前 %d 行，现在 %d 行", len(baseOv.Rows), len(o2.Rows)))
		}
		if baselineSel.N == 1 && selRestored != true {
			anomaly("selection_not_restored", "")
		}
		if composerLeft {
			detail := ""
			if baselineSel.N == 0 {
				detail = "勘察前没有选中的会话，空的新会话输入框需要你手动关掉"
			}
			anomaly("leftover_composer", detail)
		}
		if drafts > 0 {
			anomaly("draft_present_after", "")
		}
		if o2.Blockers > 0 {
			anomaly("blocker_after", fmt.Sprintf("人眼可见的对话框 %d 个（旧口径 %d 个），外形见 restore.blockerList", o2.Blockers, o2.BlockersLoose))
		}
		if len(rep.Anomalies) > 0 && code == 0 {
			code = 1
		}
	}
	return code
}

// surveyHints 是报告里的「线索」：只是给阅读报告的人一个起点，不是结论。H1–H4 见 #320 方案 §3.2。
func surveyHints(rep *SurveyReport) []string {
	hints := []string{}
	if len(rep.Candidates) == 0 {
		hints = append(hints, "没有找到带 aria-haspopup / combobox / aria-expanded 的控件：可能是 H3（目录由所点分组决定）或这个版本的控件没有这些属性，看新输入框的骨架。")
	}
	for _, e := range rep.Expansions {
		if e.Opened == nil || !*e.Opened || e.Popup == nil {
			continue
		}
		p := e.Popup
		var bits []string
		if p.Options > 0 {
			bits = append(bits, fmt.Sprintf("%d 个选项", p.Options))
		}
		if p.HasSearch {
			bits = append(bits, "带搜索框")
		}
		if p.ScrollContainers > 0 {
			bits = append(bits, "有滚动容器")
		}
		add := 0
		for _, x := range p.Entries {
			if x.Kind == "add" {
				add++
			}
		}
		if add > 0 {
			bits = append(bits, fmt.Sprintf("%d 个「添加 / 打开」类入口", add))
		}
		what := strings.Join(bits, "、")
		if what == "" {
			what = "没有识别出选项"
		}
		hints = append(hints, fmt.Sprintf("第 %d 个控件展开后是应用内弹层：%s（H1 的迹象）。", e.I, what))
	}
	if ap := rep.AddProbe; ap != nil {
		if nt, ok := ap["newTargets"].([]SurveyTargetBrief); ok {
			if len(nt) > 0 {
				hints = append(hints, "点「添加 / 打开」入口后出现了新的调试目标：这条路径可能是新窗口（H2 的迹象）。")
			} else {
				hints = append(hints, "点「添加 / 打开」入口后没有新的调试目标：要么是应用内的输入、要么是系统对话框（CDP 看不到），请你在窗口里确认当时发生了什么。")
			}
		}
	}
	if n := hiddenBlockers(rep); n > 0 {
		hints = append(hints, fmt.Sprintf("按旧口径（与 Agent 现行脚本一致）数到 %d 个人眼看不到的 role=dialog 元素：真实唤醒在这种状态下会把它当成「有对话框挡着」而拒绝。外形见 preflight / restore 的 blockerList（每项 n=0 并带 why：no_box / transparent / aria_hidden / outside_window / covered_or_clipped）；确认它是什么之后，再决定要不要收紧 Agent 的判断（升级真实 Agent 要另行批准）。", n))
	}
	return hints
}

// blockerText 是日志里「对话框」一项：人眼可见口径的个数；旧口径数到的更多时，把多出来的（看不见的）也写出来。
func blockerText(strict, loose int) string {
	if loose > strict {
		return fmt.Sprintf("%d 个（另有 %d 个按旧口径数到、但人眼看不到的 role=dialog 元素，外形见报告 blockerList）", strict, loose-strict)
	}
	return fmt.Sprintf("%d 个", strict)
}

// hiddenBlockers 返回预检与收尾核对里「旧口径比人眼可见口径多数到」的最大个数（没有这两项或没有差别时为 0）。
func hiddenBlockers(rep *SurveyReport) int {
	best := 0
	for _, m := range []map[string]any{rep.Preflight, rep.Restore} {
		strict, ok1 := m["blockers"].(int)
		loose, ok2 := m["blockersLoose"].(int)
		if ok1 && ok2 && loose-strict > best {
			best = loose - strict
		}
	}
	return best
}
