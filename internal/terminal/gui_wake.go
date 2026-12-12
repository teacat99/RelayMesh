package terminal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sessionprompt"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// GUI 客户端接管式唤醒（#295，设计见 .cursor/planning/2026-10-30-295-gui-wake-design.md）：
// 把「唤醒词」输进装着 Cursor 的那台主机上 Cursor「Agents」窗口里的某个会话（续聊 resume），或在指定仓库下新开一个会话（new）。
//
// 它与 CLI 唤醒（launcher_run.go）是同一件事换了传输层：同一套文字（store.RenderWake）、同一套对话守卫
// （conversationStateGuard / liveAgentError）、同一个对话编号落点（RecordAgentEvent）、同一套闸门（总闸、暂停、主机模型访问、执行模式）。
// 界面操作本身由主机上的 Agent 在本机同意文件的授权下完成（internal/agent/guiwake）；Hub 只下发固定动作，不下发脚本。
//
// 边界：
//   - 只在人点了「运行」时发生（run 需要刚刚解锁）；preview / probe 是只读的，登录即可；
//   - 点了发送却没有取到证据（unknown）永不重试、永不回退到 CLI（避免把同一个会话叫醒两次）；只有「点发送之前就失败」（not_sent）才允许回退；
//   - 速率：同一工作流同一动作两次尝试至少隔 60 秒、同一主机同时只做 1 个、同一工作流 24 小时最多 20 次（默认；设置 → ExecMesh →
//     「运行频率限额」里可调，1~100，#385）、unknown 之后冷却 5 分钟——计数来自终端审计，Hub 重启不清零；
//   - 审计与聊天里的系统行都不含唤醒词的文字。

// 审计事件名。
const (
	EvGuiWakeRun     = "gui_wake_run"     // 一次 GUI 唤醒尝试（开始与结束各一条；不含文字内容）
	EvGuiWakeProbe   = "gui_wake_probe"   // 一次只读探查
	EvGuiWakeTargets = "gui_wake_targets" // 目标配置被修改
)

// GUI 唤醒在 Hub 一侧的错误码（Agent 一侧的码见 termproto.GuiErr*；闸门类的码沿用 termexec.Code*，与 CLI 唤醒一致）。
const (
	guiCodeNoWorkflow   = "no_workflow"
	guiCodeBadAction    = "bad_action"
	guiCodeBadRequest   = "bad_request"
	guiCodeNoTarget     = "no_target"
	guiCodeHostMissing  = "host_not_found"
	guiCodeNoRepo       = "no_repo"
	guiCodePlainNew     = "plain_new_unsupported"
	guiCodeNoConv       = "no_conversation" // 与 CLI 唤醒同一个码
	guiCodeBadConv      = "bad_conversation"
	guiCodeTextInvalid  = "text_invalid"
	guiCodeCooldown     = "cooldown"
	guiCodeInterval     = "rate_interval"
	guiCodeDaily        = "daily_limit"
	guiCodeBusy         = "busy"
	guiCodeHostBusy     = "host_busy"
	guiCodeProbeLimited = "rate_limited"
	guiCodeInternal     = "internal_error"
)

// 速率与冷却（设计 §3.9）。变量而非常量，仅为让测试能缩短等待。
var (
	guiWakeMinInterval     = 60 * time.Second // 同一工作流同一动作两次尝试之间至少隔这么久
	guiWakeUnknownCooldown = 5 * time.Minute  // 结果不确定之后，这个工作流冷却多久
	guiProbeMinInterval    = 2 * time.Second  // 同一台主机两次探查之间至少隔这么久
)

const (
	// guiWakeDailyMax 是同一工作流 24 小时内最多尝试几次的内置默认；真正生效的数字界面上可调，见 Hub.guiWakeDailyLimit（#385）。
	guiWakeDailyMax = store.DefaultGuiWakeDaily
	// guiAuditScan 是核对速率时最多回看多少条审计（存储层一次最多给 500 条）。每次尝试写 2 条（开始与结束），所以约够数 250 次尝试；
	// 回看满了就说明数不清每个工作流的次数——limitError 对此按「无法核对就不动手」处理，而不是悄悄少数。
	guiAuditScan = 500
	// guiPlainText 是 plain 文字来源发的那句话（只对续聊开放）。
	guiPlainText = "继续"
)

// GuiWakeRequest 是 preview 与 run 共用的请求。
type GuiWakeRequest struct {
	WorkflowID string `json:"workflow_id"`
	// Action 是 resume（续聊旧会话）或 new（在目标仓库下新开会话）。
	Action string `json:"action"`
	// Fallback 为真时：点发送之前就失败（not_sent）的话，回退到这个工作流的 CLI 唤醒（会话页「运行」的那条路径）。只对 run 有意义。
	Fallback bool `json:"fallback,omitempty"`
}

// GuiWakeIssue 是此刻点「运行」会被拒绝的一个原因（预览里列出，真正运行时服务端再判断一次，口径相同）。
type GuiWakeIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// GuiWakeTargetView 是解析出来的目标：唤醒词会被输进哪台主机上的 Cursor。
type GuiWakeTargetView struct {
	Host     string `json:"host"`
	HostName string `json:"host_name,omitempty"`
	Online   bool   `json:"online"`
	Repo     string `json:"repo,omitempty"`
	TextMode string `json:"text_mode"`
	// Source 是目标从哪来：目标编号，或 default（默认目标）。
	Source string `json:"source"`
}

// GuiWakeFallbackView 是回退用的 CLI 唤醒预设（会话页「运行」按钮会提供的那一个）。
type GuiWakeFallbackView struct {
	Available  bool   `json:"available"`
	PresetID   string `json:"preset_id,omitempty"`
	PresetName string `json:"preset_name,omitempty"`
}

// GuiWakePreview 是只读预览：会唤醒哪台主机、哪个会话、会输入什么文字，以及现在能不能运行、不能的原因。
type GuiWakePreview struct {
	WorkflowID     string             `json:"workflow_id"`
	Action         string             `json:"action"`
	Target         *GuiWakeTargetView `json:"target,omitempty"`
	ConversationID string             `json:"conversation_id,omitempty"`
	// Text 是将要输入到 Cursor 会话里的唤醒词（它会作为一条用户消息出现在真实的对话里）；TextLayer 是它取自哪一层模板。
	Text      string         `json:"text,omitempty"`
	TextLayer string         `json:"text_layer,omitempty"`
	TextChars int            `json:"text_chars"`
	Issues    []GuiWakeIssue `json:"issues"`
	Warnings  []string       `json:"warnings"`
	CanRun    bool           `json:"can_run"`
	// Fallback 只在这个工作流有可用的 CLI 唤醒预设时给出。
	Fallback *GuiWakeFallbackView `json:"fallback,omitempty"`
}

// GuiWakeFallbackResult 是回退到 CLI 唤醒的结果。
type GuiWakeFallbackResult struct {
	Attempted  bool   `json:"attempted"`
	OK         bool   `json:"ok"`
	PresetID   string `json:"preset_id,omitempty"`
	PresetName string `json:"preset_name,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
}

// GuiWakeResult 是一次已经交给主机的 GUI 动作的结果（run 与 probe 共用）。
//
// Outcome：sent（点了发送且有证据）/ not_sent（点发送之前就失败，什么都没发生）/ unknown（点了发送但没有证据，
// 或主机没有在期限内应答：可能已经发出，要人去窗口里核对）/ read（只读的探查）。
type GuiWakeResult struct {
	Action  string `json:"action"`
	Host    string `json:"host"`
	Outcome string `json:"outcome"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	// Advice 是没有发出去（not_sent）的结果「你要做什么」：一句话，按错误码查表（termproto.GuiAdvice，网页与命令行共用同一份文字）。
	// 已发送、结果不确定（那里有更长的专门说法：不要重试）与只读成功的结果没有这一项。
	Advice         string   `json:"advice,omitempty"`
	ConversationID string   `json:"conversation_id,omitempty"`
	State          string   `json:"state,omitempty"`
	Evidence       []string `json:"evidence,omitempty"`
	// Notes 是给人看的提醒（输入框里可能留着草稿、窗口里选中的会话没有还原……），由证据短词翻译而来。
	Notes []string `json:"notes,omitempty"`
	Ms    int64    `json:"ms,omitempty"`
	// Probe 是 Agent 带回的窗口快照（不含标题与聊天内容）：probe 的结果本身，或失败动作用于校准的那一份。
	Probe *termproto.GuiProbe `json:"probe,omitempty"`
	// Readiness 只在探查时给了 repo 才有：按这次拿到的窗口快照判断「此刻在这个仓库下新建会话，会不会在点发送之前就被拒绝」（#320 阶段 1）。
	// 它不点任何东西，也不能保证新会话落在你想要的目录、分支与环境上。
	Readiness *termproto.NewReadiness `json:"readiness,omitempty"`
	Fallback  *GuiWakeFallbackResult  `json:"fallback,omitempty"`
}

// guiActor 是谁触发了动作（审计用）。
type guiActor struct {
	Name string
	IP   string
}

// guiWakeService 是 GUI 唤醒的服务端：目标解析、检查、下发、记录。
type guiWakeService struct {
	h *Hub

	mu        sync.Mutex
	wfBusy    map[string]bool      // 正在做 GUI 唤醒的工作流
	hostBusy  map[string]bool      // 正在做 GUI 动作的主机
	lastProbe map[string]time.Time // 主机最近一次探查
}

func newGuiWakeService(h *Hub) *guiWakeService {
	return &guiWakeService{h: h, wfBusy: make(map[string]bool), hostBusy: make(map[string]bool), lastProbe: make(map[string]time.Time)}
}

// ---------- 检查 ----------

// guiWakeInspect 是对一次请求的完整检查结果：预览直接展示它，运行在没有问题时才继续。
type guiWakeInspect struct {
	req       GuiWakeRequest
	target    store.ResolvedGuiTarget
	hasTarget bool
	host      *model.TerminalHost
	agent     *agentConn
	conv      string
	text      string
	layer     store.WakeLayer
	warnings  []string
	errs      []*wakeError
	fallback  *GuiWakeFallbackView
}

func (in *guiWakeInspect) add(status int, code, msg string) {
	in.errs = append(in.errs, newWakeError(status, code, msg))
}

// inspect 检查一次请求：解析目标、套上所有前置条件。任何一项不满足都记进 errs，但会尽量继续往下解析，
// 好让预览把能确定的部分都显示出来。它不产生任何副作用。errs[0] 是运行时会被报告的那个原因。
// withFallback 为真时顺带找出回退用的 CLI 唤醒预设（预览要展示；运行只在真的要回退时才找）。
func (s *guiWakeService) inspect(ctx context.Context, req GuiWakeRequest, now time.Time, withFallback bool) *guiWakeInspect {
	in := &guiWakeInspect{}
	req.WorkflowID = strings.TrimSpace(req.WorkflowID)
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	in.req = req
	switch {
	case req.WorkflowID == "":
		in.add(http.StatusBadRequest, guiCodeNoWorkflow, "缺少工作流编号")
		return in
	case utf8.RuneCountInString(req.WorkflowID) > store.MaxGuiWakeWorkflowRunes:
		in.add(http.StatusBadRequest, guiCodeBadRequest, "工作流编号太长")
		return in
	case req.Action != termproto.GuiOpResume && req.Action != termproto.GuiOpNew:
		in.add(http.StatusBadRequest, guiCodeBadAction, "action 只能是 resume（续聊旧会话）或 new（新开会话）")
		return in
	}
	if e := s.h.exec.g1(ctx); e != nil {
		in.add(http.StatusConflict, e.Code, e.Message)
		return in
	}

	cfg, err := s.h.store.GetGuiWakeConfig(ctx)
	if err != nil {
		log.Printf("[terminal] 读取 GUI 唤醒目标失败: %v", err)
		in.add(http.StatusInternalServerError, guiCodeInternal, "读取 GUI 唤醒目标失败")
		return in
	}
	if t, ok := cfg.Resolve(req.WorkflowID); ok {
		in.target, in.hasTarget = t, true
		s.checkHost(ctx, in)
	} else {
		in.add(http.StatusConflict, guiCodeNoTarget,
			"这个工作流还没有配置 GUI 唤醒的目标（装着 Cursor 的主机与仓库）：用 PUT /api/v1/terminal/gui-wake/targets 配置，或配置一个默认目标")
	}
	s.checkConversation(ctx, in, now)
	s.renderText(ctx, in)
	if in.hasTarget && in.host != nil {
		s.checkLimits(ctx, in, now)
	}
	if withFallback {
		s.findFallback(ctx, in, now)
	}
	return in
}

// checkHost 解析目标主机并依次套上闸门：主机存在 → 模型访问 → 暂停 → 在线 → Agent 能力（版本、本机一票否决、本机开关、允许的动作）→ 执行模式。
func (s *guiWakeService) checkHost(ctx context.Context, in *guiWakeInspect) {
	rec, err := s.h.store.GetTerminalHost(ctx, in.target.Host)
	if err != nil {
		log.Printf("[terminal] 读取 GUI 唤醒的目标主机失败: %v", err)
		in.add(http.StatusInternalServerError, guiCodeInternal, "读取目标主机失败")
		return
	}
	if rec == nil || rec.Status != termproto.HostStatusEnabled {
		in.add(http.StatusNotFound, guiCodeHostMissing, "目标主机不存在或没有启用（Web → ExecMesh → 主机）")
		return
	}
	in.host = rec
	in.agent = s.h.onlineAgent(rec.MachineCode)
	a := in.agent
	switch {
	case !rec.AllowModel:
		in.add(http.StatusConflict, termexec.CodeHostOff, blockMessage(termexec.CodeHostOff))
	case s.h.exec.isPaused() || rec.ModelPaused:
		in.add(http.StatusConflict, termexec.CodePaused, blockMessage(termexec.CodePaused))
	case rec.IsSSH():
		in.add(http.StatusConflict, termexec.CodeHostLegacy, "SSH 主机上没有 Cursor 客户端可以唤醒：GUI 唤醒只支持装了 Agent 的主机")
	case a == nil || !a.isEnabled():
		in.add(http.StatusConflict, termexec.CodeHostOffline, blockMessage(termexec.CodeHostOffline))
	default:
		if e := guiCapabilityError(a, in.req.Action); e != nil {
			in.errs = append(in.errs, e)
		}
	}
	switch effectiveMode(rec.ExecMode, "") {
	case model.TerminalModeReadonly:
		in.add(http.StatusConflict, termexec.CodeReadonly, blockMessage(termexec.CodeReadonly))
	case model.TerminalModeApprove:
		in.add(http.StatusConflict, termexec.CodeModeDenied,
			"这台主机的执行模式是「需批准」：GUI 唤醒暂不支持逐次批准（不会静默放行，也不会假装排队）。把执行模式改成 auto 之后才能用")
	}
}

// guiCapabilityError 按 Agent 在握手里的自报判断它能不能做这个动作；自报只是提示，真正的拒绝与否以主机本机的同意文件为准。
func guiCapabilityError(a *agentConn, action string) *wakeError {
	supported, denied, mode, ops := a.guiSupport()
	switch {
	case !supported:
		return newWakeError(http.StatusConflict, termexec.CodeHostLegacy,
			"这台主机上的 Agent 不支持 GUI 唤醒（版本较旧，或会话守护进程不可用）：升级这台主机上的 Agent 之后再试")
	case denied:
		return newWakeError(http.StatusConflict, termexec.CodeHostDenied, "这台主机在本机策略（--deny-model-exec）下拒绝了一切模型访问，包括 GUI 唤醒")
	case mode != termproto.GuiWakeOn:
		return newWakeError(http.StatusConflict, termproto.GuiErrDisabled,
			"这台主机的所有者还没有在本机开启 GUI 唤醒：要在那台主机上运行 relaymesh-agent gui-wake enable（只有主机所有者能开，Hub 与网页都改不了）")
	}
	for _, op := range ops {
		if op == action {
			return nil
		}
	}
	return newWakeError(http.StatusConflict, termproto.GuiErrOpNotAllowed,
		fmt.Sprintf("这台主机的所有者没有允许「%s」这个动作（本机同意文件的 allow 里没有它）", action))
}

// checkConversation 套上对话一侧的守卫（与 CLI 唤醒同一套）：续聊要有对话编号且对话没在运行；新会话要有仓库且工作流里没有智能体在运行。
func (s *guiWakeService) checkConversation(ctx context.Context, in *guiWakeInspect, now time.Time) {
	wf := in.req.WorkflowID
	views, err := s.h.store.ListAgentSessions(ctx, store.AgentSessionFilter{WorkflowID: wf, Limit: 20}, now)
	if err != nil {
		log.Printf("[terminal] GUI 唤醒读取智能体会话失败: %v", err)
	}
	if in.req.Action == termproto.GuiOpNew {
		if in.hasTarget && in.target.Repo == "" {
			in.add(http.StatusConflict, guiCodeNoRepo, "新开会话要知道在哪个仓库下新建：给这个目标配置 repo（形如 repo:github.com/owner/name）")
		}
		if in.hasTarget && in.target.TextMode == store.GuiTextPlain {
			in.add(http.StatusConflict, guiCodePlainNew, "新会话的初始提示词必须带工作流编号才接得进 RelayMesh，不能用 plain：把这个目标的 text_mode 改成 template")
		}
		if e := liveAgentError(views); e != nil {
			in.add(e.Status, e.Code, e.Message)
		}
		in.warnings = append(in.warnings, "新开会话会真的在 Cursor 里创建一个会话并产生模型用量")
		return
	}

	var cur *store.AgentSessionView
	for i := range views {
		if views[i].ConversationID != "" {
			cur = &views[i]
			break
		}
	}
	conv := ""
	if cur != nil {
		conv = cur.ConversationID
	} else {
		conv = s.h.store.AgentLinkOf(ctx, wf).ConversationID
	}
	if conv == "" {
		in.add(http.StatusConflict, guiCodeNoConv,
			"还不知道要接着哪个对话（hook 没汇报过这个工作流的对话编号）：先让智能体在这个工作流里跑一次，或改用 new 新开会话")
		return
	}
	low := strings.ToLower(conv)
	if !termproto.ValidGuiConv(low) {
		in.add(http.StatusConflict, guiCodeBadConv, "这个工作流记着的对话编号不是 Cursor 窗口里会话编号的格式（UUID）：GUI 唤醒只能续聊 UUID 编号的会话")
		return
	}
	in.conv = low
	warnings, werr := conversationStateGuard(cur)
	if werr != nil {
		in.add(werr.Status, werr.Code, werr.Message)
	}
	in.warnings = append(in.warnings, warnings...)
	if cur != nil && cur.ClientKind == "cli" {
		in.warnings = append(in.warnings, "这个对话是从 Cursor CLI 汇报的：Cursor 窗口的侧栏里多半没有它，找不到时会报 no_such_conversation（没有任何副作用）")
	}
}

// renderText 渲染要输入的唤醒词：template 是现有唤醒词模板（与 CLI 唤醒同一套文字与变量），plain 只是一句「继续」。
// 渲染结果折成一行并核对形状（长度、控制字符）：Agent 还会再校验一次。store 渲染续聊 / 新开时本来就压过一行，
// 这里不依赖那条约定：文字进真实窗口之前，Hub 一侧自己保证它是单行（有意的双重保险）。
func (s *guiWakeService) renderText(ctx context.Context, in *guiWakeInspect) {
	mode := store.GuiTextTemplate
	if in.hasTarget {
		mode = in.target.TextMode
	}
	switch {
	case mode == store.GuiTextPlain && in.req.Action == termproto.GuiOpResume:
		in.text, in.layer = guiPlainText, "plain"
	case mode == store.GuiTextPlain:
		return // new + plain 已在 checkConversation 里报过
	default:
		kind := sessionprompt.KindResume
		if in.req.Action == termproto.GuiOpNew {
			kind = sessionprompt.KindNew
		}
		res := renderLauncherWake(ctx, s.h.store, launcherWake{Kind: kind, WorkflowID: in.req.WorkflowID, NoLimitNote: true})
		in.text, in.layer = sessionprompt.OneLine(res.Text), res.Layer
	}
	if p := termproto.GuiTextProblem(in.text); p != "" {
		in.add(http.StatusConflict, guiCodeTextInvalid, fmt.Sprintf("渲染出来的唤醒词不能直接输入（%s）：到唤醒词模板里把它改短、去掉特殊字符", p))
	}
}

// checkLimits 套上占用、速率与冷却（预览里是只读的参考；运行时占位之后还会再核对一次速率）。
//
// 占用排在前面：一次正在进行的尝试已经写了开始记录、还没写结束记录，从审计上看和「Hub 在动作中途重启过」一模一样，
// 会被算成「结果不确定」而报冷却。内存里的占用标记能区分这两种情形，所以先报它——否则人在动作进行中再点一次，
// 看到的是「上一次结果不确定，要冷却」这种会让人以为已经出事了的话。
func (s *guiWakeService) checkLimits(ctx context.Context, in *guiWakeInspect, now time.Time) {
	s.mu.Lock()
	wfBusy, hostBusy := s.wfBusy[in.req.WorkflowID], s.hostBusy[in.host.MachineCode]
	s.mu.Unlock()
	switch {
	case wfBusy:
		in.add(http.StatusConflict, guiCodeBusy, "这个工作流正在进行一次 GUI 唤醒，请等它结束")
	case hostBusy:
		in.add(http.StatusConflict, guiCodeHostBusy, "这台主机正在做另一个 GUI 动作（同一台主机同一时刻只做一个）")
	}
	if wfBusy {
		return // 进行中的这一次自己就是原因；它写下的开始记录不该再被当成历史去算速率
	}
	if e := s.limitError(ctx, in.req.WorkflowID, in.req.Action, now); e != nil {
		in.errs = append(in.errs, e)
	}
}

// findFallback 找回退用的 CLI 唤醒预设：会话页「运行」按钮会提供的第一个能运行的预设。
func (s *guiWakeService) findFallback(ctx context.Context, in *guiWakeInspect, now time.Time) {
	v, err := s.h.guardian.sessionLaunchers(ctx, in.req.WorkflowID, now)
	if err != nil {
		return
	}
	for _, p := range v.Presets {
		if p.CanRun {
			in.fallback = &GuiWakeFallbackView{Available: true, PresetID: p.ID, PresetName: p.Name}
			return
		}
	}
}

// ---------- 速率与冷却：计数来自终端审计（重启不清零） ----------

// guiWFKey 是工作流在审计明细里的短标识：固定长度、不含空白，长工作流编号也不会把明细撑爆。
func guiWFKey(wf string) string {
	sum := sha256.Sum256([]byte(wf))
	return hex.EncodeToString(sum[:6])
}

// guiAuditFields 把我们自己写的审计明细（空白分隔的 key=value）拆开。name= 放在最后、可能被截断，不参与任何判断。
func guiAuditFields(detail string) map[string]string {
	out := make(map[string]string)
	for _, tok := range strings.Fields(detail) {
		if k, v, ok := strings.Cut(tok, "="); ok {
			out[k] = v
		}
	}
	return out
}

// guiDetail 拼审计明细。固定长度的键在前，工作流名（便于人看）在最后。
func guiDetail(phase, action, idem, wf string, kv ...string) string {
	parts := []string{"phase=" + phase, "action=" + action, "idem=" + idem[:min(len(idem), 8)], "wf=" + guiWFKey(wf)}
	parts = append(parts, kv...)
	parts = append(parts, "name="+url.QueryEscape(termproto.SanitizeText(wf, 48)))
	return strings.Join(parts, " ")
}

type guiLedger struct {
	dayStarts   int       // 24 小时内这个工作流开始了几次
	lastStart   time.Time // 这个工作流同一动作最近一次开始
	lastUnknown time.Time // 这个工作流最近一次「结果不确定」（含开始了却没有结束记录的：Hub 在动作中途重启过）
	// truncated 为真：回看的审计条数已经到了 guiAuditScan 的上限，较早的记录被挤出了范围，dayStarts 可能少数了。
	// 最近的记录一定在范围内，所以 lastStart / lastUnknown 仍然可信，只有「24 小时次数」不可信。
	truncated bool
}

func (s *guiWakeService) ledger(ctx context.Context, wf, action string, now time.Time) (guiLedger, error) {
	rows, err := s.h.store.ListTerminalAuditSince(ctx, EvGuiWakeRun, "", now.Add(-24*time.Hour), guiAuditScan)
	if err != nil {
		return guiLedger{}, err
	}
	type attempt struct {
		started, ended, unknown bool
		action                  string
		startAt, endAt          time.Time
	}
	key := guiWFKey(wf)
	attempts := make(map[string]*attempt)
	for _, r := range rows {
		f := guiAuditFields(r.Detail)
		if f["wf"] != key || f["idem"] == "" {
			continue
		}
		a := attempts[f["idem"]]
		if a == nil {
			a = &attempt{}
			attempts[f["idem"]] = a
		}
		switch f["phase"] {
		case "start":
			a.started, a.action, a.startAt = true, f["action"], r.CreatedAt
		case "end":
			a.ended, a.unknown, a.endAt = true, f["outcome"] == termproto.GuiOutcomeUnknown, r.CreatedAt
		}
	}
	l := guiLedger{truncated: len(rows) >= guiAuditScan}
	for _, a := range attempts {
		if !a.started {
			continue // 只剩结束记录（开始记录已被清理）：不算
		}
		l.dayStarts++
		if a.action == action && a.startAt.After(l.lastStart) {
			l.lastStart = a.startAt
		}
		at := a.endAt
		if !a.ended {
			at = a.startAt
		}
		if (a.unknown || !a.ended) && at.After(l.lastUnknown) {
			l.lastUnknown = at
		}
	}
	return l, nil
}

// limitError 判断速率、冷却与每日上限；读不到审计时按拒绝处理（无法核对就不动手）。
func (s *guiWakeService) limitError(ctx context.Context, wf, action string, now time.Time) *wakeError {
	l, err := s.ledger(ctx, wf, action, now)
	if err != nil {
		log.Printf("[terminal] GUI 唤醒读取审计失败: %v", err)
		return newWakeError(http.StatusInternalServerError, guiCodeInternal, "读取审计记录失败，无法核对速率限制，所以没有动手")
	}
	dailyMax := s.h.guiWakeDailyLimit(ctx) // 每次现读：界面上改了，对下一次唤醒立刻生效
	switch {
	case !l.lastUnknown.IsZero() && now.Sub(l.lastUnknown) < guiWakeUnknownCooldown:
		left := guiWakeUnknownCooldown - now.Sub(l.lastUnknown)
		return newWakeError(http.StatusTooManyRequests, guiCodeCooldown,
			fmt.Sprintf("上一次 GUI 唤醒的结果不确定（可能已经发出）：先到 Cursor 窗口里确认；为避免把同一个会话叫醒两次，还要冷却 %s", guiLeft(left)))
	case !l.lastStart.IsZero() && now.Sub(l.lastStart) < guiWakeMinInterval:
		return newWakeError(http.StatusTooManyRequests, guiCodeInterval,
			fmt.Sprintf("同一个工作流的同一个动作两次尝试至少隔 %s，还要等 %s", guiLeft(guiWakeMinInterval), guiLeft(guiWakeMinInterval-now.Sub(l.lastStart))))
	case l.dayStarts >= dailyMax:
		return newWakeError(http.StatusTooManyRequests, guiCodeDaily,
			fmt.Sprintf("这个工作流 24 小时内已经 GUI 唤醒了 %d 次，达到上限", dailyMax))
	case l.truncated:
		// 数不清就不动手（与「读不到审计」同一条原则）：全部工作流合计的审计记录已经满了回看上限，这个工作流较早的次数可能没算进来。
		return newWakeError(http.StatusTooManyRequests, guiCodeDaily,
			fmt.Sprintf("最近 24 小时的 GUI 唤醒记录太多（已满 %d 条的回看上限），数不清这个工作流用了几次，所以暂时没有动手；等较早的记录滚出 24 小时后再试", guiAuditScan))
	}
	return nil
}

// guiLeft 把剩余时间写成给人看的「N 秒 / N 分钟」（向上取整，至少 1 秒）。
func guiLeft(d time.Duration) string {
	secs := int((d + time.Second - 1) / time.Second)
	switch {
	case secs < 1:
		secs = 1
	case secs >= 120:
		return fmt.Sprintf("%d 分钟", (secs+59)/60)
	}
	return fmt.Sprintf("%d 秒", secs)
}

// acquire 占住这个工作流与这台主机：同一工作流同一时刻只做一次，同一台主机同一时刻只做一个 GUI 动作。
func (s *guiWakeService) acquire(wf, host string) (func(), *wakeError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.wfBusy[wf]:
		return nil, newWakeError(http.StatusConflict, guiCodeBusy, "这个工作流正在进行一次 GUI 唤醒，请等它结束")
	case s.hostBusy[host]:
		return nil, newWakeError(http.StatusConflict, guiCodeHostBusy, "这台主机正在做另一个 GUI 动作（同一台主机同一时刻只做一个）")
	}
	s.wfBusy[wf], s.hostBusy[host] = true, true
	return func() {
		s.mu.Lock()
		delete(s.wfBusy, wf)
		delete(s.hostBusy, host)
		s.mu.Unlock()
	}, nil
}

// begin 在检查（inspect）通过之后占住这个工作流与这台主机，并在占住之后再核对一次速率：
// 检查与占位之间，同一个工作流的上一次尝试可能刚结束（写下了它的开始与结束记录）。失败时已经释放占用。
func (s *guiWakeService) begin(ctx context.Context, in *guiWakeInspect, now time.Time) (release func(), werr *wakeError) {
	release, werr = s.acquire(in.req.WorkflowID, in.host.MachineCode)
	if werr != nil {
		return nil, werr
	}
	if e := s.limitError(ctx, in.req.WorkflowID, in.req.Action, now); e != nil {
		release()
		return nil, e
	}
	return release, nil
}

// ---------- 预览 ----------

// Preview 是只读预览：不碰 Agent、不产生记录。
func (s *guiWakeService) Preview(ctx context.Context, req GuiWakeRequest) GuiWakePreview {
	in := s.inspect(ctx, req, s.h.now(), true)
	p := GuiWakePreview{
		WorkflowID: in.req.WorkflowID, Action: in.req.Action, ConversationID: in.conv, Text: in.text, TextLayer: string(in.layer),
		TextChars: utf8.RuneCountInString(in.text), Issues: []GuiWakeIssue{}, Warnings: append([]string{}, in.warnings...), Fallback: in.fallback,
	}
	if in.hasTarget {
		v := &GuiWakeTargetView{Host: in.target.Host, Repo: in.target.Repo, TextMode: in.target.TextMode, Source: in.target.Source}
		if in.host != nil {
			v.HostName = hostDisplayName(*in.host)
		}
		v.Online = in.agent != nil && in.agent.isEnabled()
		p.Target = v
	}
	for _, e := range in.errs {
		p.Issues = append(p.Issues, GuiWakeIssue{Code: e.Code, Message: e.Message})
	}
	if in.text != "" {
		p.Warnings = append(p.Warnings, "唤醒词会作为一条用户消息出现在 Cursor 的真实对话里")
	}
	p.CanRun = len(p.Issues) == 0
	return p
}

// ---------- 运行 ----------

// Run 提交一次 GUI 唤醒。前置检查不通过时返回 *wakeError（什么都没发生，HTTP 层按它的状态码回）；
// 一旦请求交给了主机，不论结果如何都返回 GuiWakeResult（Outcome 说明发生了什么）。
func (s *guiWakeService) Run(ctx context.Context, req GuiWakeRequest, who guiActor) (*GuiWakeResult, error) {
	now := s.h.now()
	in := s.inspect(ctx, req, now, false)
	if len(in.errs) > 0 {
		return nil, in.errs[0]
	}
	wf, action, host := in.req.WorkflowID, in.req.Action, in.host.MachineCode
	release, werr := s.begin(ctx, in, now)
	if werr != nil {
		return nil, werr
	}
	defer release()

	// 从这里起不再受调用方取消的影响：HTTP 请求断开不能让我们丢掉主机的应答（那样就成了「做了却不知道」）。
	dctx := context.WithoutCancel(ctx)
	idem := randHex(12)
	greq := termproto.GuiReq{Op: action, Idem: idem, Repo: in.target.Repo, Text: in.text}
	if action == termproto.GuiOpResume {
		greq.Conv = in.conv
	}
	s.h.audit.record(dctx, auditEvent{
		Event: EvGuiWakeRun, Result: ResultOK, Actor: who.Name, IP: who.IP, MachineCode: host, ActorKind: ActorHuman,
		Detail: guiDetail("start", action, idem, wf, "conv="+shortConv(in.conv), "text_chars="+fmt.Sprint(utf8.RuneCountInString(in.text))),
	})

	res := s.dispatch(dctx, in.agent, greq)
	out := guiResultOf(action, host, res)
	if action == termproto.GuiOpNew && res.Outcome == termproto.GuiOutcomeSent && res.Conv != "" {
		s.learnConversation(dctx, wf, res.Conv)
	}
	if res.Outcome == termproto.GuiOutcomeNotSent && res.SafeToFallback() && in.req.Fallback {
		out.Fallback = s.runFallback(dctx, wf, in, who)
	}
	s.recordOutcome(dctx, in, out, idem, who)
	return out, nil
}

// dispatch 把请求交给主机并把传输层问题归一成一个 GuiRes：
// 请求帧没写出去 → not_sent（可以回退）；写出之后才出的问题（超时、断线、取消）→ unknown（主机可能已经动手，绝不重试 / 回退）。
func (s *guiWakeService) dispatch(ctx context.Context, a *agentConn, req termproto.GuiReq) termproto.GuiRes {
	res, sent, err := a.guiCall(ctx, req, guiCallTimeout)
	if err == nil {
		return normalizeGuiRes(req.Op, res)
	}
	code, msg := guiTransportCode(err)
	if !sent {
		return termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: code, Msg: msg}
	}
	return termproto.GuiRes{Outcome: termproto.GuiOutcomeUnknown, Code: termproto.GuiErrOutcomeUnknown,
		Msg: msg + "：请求已经交给主机，动作可能已经执行，请到 Cursor 窗口里确认；不会自动重试，也不会回退到 CLI"}
}

// normalizeGuiRes 核对应答与请求的动作是否自洽：Agent 的应答是不可信输入（Sanitized 只管形状）。
// 续聊 / 新建不会有「只读」的结果——出现了就当作结果不确定（保守：绝不当作 not_sent，那会让 Hub 回退并把同一个会话叫醒两次）。
// 探查不会点任何东西：只读以外的结果都当作一次失败的探查。
func normalizeGuiRes(op string, res termproto.GuiRes) termproto.GuiRes {
	switch {
	case op == termproto.GuiOpProbe && res.Outcome != termproto.GuiOutcomeRead:
		res.Outcome, res.OK = termproto.GuiOutcomeNotSent, false
		if res.Code == "" {
			res.Code = termproto.GuiErrCDP
		}
	case op != termproto.GuiOpProbe && res.Outcome == termproto.GuiOutcomeRead:
		res.Outcome, res.OK, res.Code = termproto.GuiOutcomeUnknown, false, termproto.GuiErrOutcomeUnknown
		res.Msg = "主机的应答与请求的动作对不上"
	}
	return res
}

// guiTransportCode 把传输层问题归入稳定的错误码与说明。
func guiTransportCode(err error) (code, msg string) {
	switch {
	case errors.Is(err, errGuiTimeout), errors.Is(err, context.DeadlineExceeded):
		return termproto.GuiErrTimeout, "主机没有在期限内应答"
	case errors.Is(err, errGuiTooMany):
		return termproto.GuiErrBusy, "对这台主机的 GUI 请求过多"
	case errors.Is(err, errAgentClosed), errors.Is(err, errAgentNotActive):
		return termexec.CodeHostOffline, "主机当前不在线"
	case errors.Is(err, errGuiTooBig), errors.Is(err, errGuiProtocol):
		return termproto.GuiErrBadRequest, "请求不符合协议"
	case errors.Is(err, context.Canceled):
		return guiCodeInternal, "请求已取消"
	}
	return guiCodeInternal, "与主机通信失败"
}

// guiResultOf 把 Agent 的应答翻成对外的结果。
func guiResultOf(action, host string, res termproto.GuiRes) *GuiWakeResult {
	return &GuiWakeResult{
		Action: action, Host: host, Outcome: res.Outcome, Code: res.Code, Message: res.Msg, Advice: guiAdviceFor(res), ConversationID: res.Conv, State: res.State,
		Evidence: res.Evidence, Notes: guiNotes(res.Evidence), Ms: res.Ms, Probe: res.Probe,
	}
}

// guiAdviceFor 给「点发送之前就失败」的结果配上「你要做什么」。结果不确定的说法已经写满在结果里（不要重试、去窗口里核对），不再重复。
func guiAdviceFor(res termproto.GuiRes) string {
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Code == "" {
		return ""
	}
	return termproto.GuiAdvice(res.Code)
}

// guiNotes 把证据短词里值得提醒人的几条翻成句子（证据本身也原样返回）。
func guiNotes(evidence []string) []string {
	var notes []string
	seen := make(map[string]bool)
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			notes = append(notes, s)
		}
	}
	for _, e := range evidence {
		switch {
		case e == "draft_left" || e == "cleanup_failed":
			add("Cursor 窗口的输入框里可能还留着唤醒词的草稿（没能清掉）：请到窗口里看一眼，手动清掉")
		case e == "restore_skipped":
			add("唤醒期间你切换了窗口里选中的会话，所以没有把选中的会话还原")
		case e == "restore_failed":
			add("唤醒之后没能把窗口里原来选中的会话还原")
		case e == "repo_differs":
			add("新会话出现在了另一个仓库分组下：请到窗口里确认它是不是你要的那个")
		}
	}
	return notes
}

// learnConversation 把 new 新开的会话记成这个工作流的对话编号（与 CLI 新开对话「从输出里学编号」同一处落点，之后的续聊都接着它）。
// 编号的形状由 RecordAgentEvent 核对（形状不对的它直接不记），这里不再重复一遍。
func (s *guiWakeService) learnConversation(ctx context.Context, wf, conv string) {
	s.h.store.RecordAgentEvent(ctx, wf, store.AgentEvent{ConversationID: conv}, s.h.now())
}

// runFallback 回退到这个工作流的 CLI 唤醒：与会话页「运行」按钮同一条路径（runLauncherWith），全部原有闸门照常。
// 只在「点发送之前就失败」时被调用；这里再核对一次预设现在还能不能运行。
func (s *guiWakeService) runFallback(ctx context.Context, wf string, in *guiWakeInspect, who guiActor) *GuiWakeFallbackResult {
	now := s.h.now()
	v, err := s.h.guardian.sessionLaunchers(ctx, wf, now)
	if err != nil {
		return &GuiWakeFallbackResult{Code: guiCodeInternal, Message: "读取 CLI 唤醒预设失败，没有回退"}
	}
	var pick *SessionLauncherView
	for i := range v.Presets {
		if v.Presets[i].CanRun {
			pick = &v.Presets[i]
			break
		}
	}
	if pick == nil {
		return &GuiWakeFallbackResult{Code: "no_fallback_preset", Message: "这个工作流没有现在能运行的 CLI 唤醒预设，没有回退"}
	}
	plan, preset, err := s.h.guardian.runLauncherWith(ctx, pick.ID, now, launcherRunOpts{})
	fb := &GuiWakeFallbackResult{Attempted: true, PresetID: pick.ID, PresetName: pick.Name}
	if err != nil {
		var we *wakeError
		if errors.As(err, &we) {
			fb.Code, fb.Message = we.Code, we.Message
		} else {
			log.Printf("[terminal] GUI 唤醒回退到预设 %s 失败: %v", pick.ID, err)
			fb.Code, fb.Message = guiCodeInternal, "回退到 CLI 唤醒失败"
		}
		return fb
	}
	fb.OK, fb.RunID = true, plan.RunID
	s.h.audit.record(ctx, auditEvent{
		Event: EvLauncherRun, Actor: who.Name, IP: who.IP, MachineCode: preset.Host, RunID: plan.RunID, ActorKind: ActorHuman,
		Detail: launcherRunDetail(preset.ID, plan.Posture, plan.Engine, plan.KeyHub, strings.TrimSpace("via=gui_fallback "+extraArgsAudit(preset.Run))),
	})
	return fb
}

// recordOutcome 写结束审计与聊天里的系统行（都不含唤醒词的文字）。
func (s *guiWakeService) recordOutcome(ctx context.Context, in *guiWakeInspect, out *GuiWakeResult, idem string, who guiActor) {
	wf, host := in.req.WorkflowID, in.host.MachineCode
	result := ResultOK
	if out.Outcome != termproto.GuiOutcomeSent {
		result = ResultFail
	}
	fallback := "none"
	if out.Fallback != nil {
		fallback = "failed"
		if out.Fallback.OK {
			fallback = "ok"
		} else if !out.Fallback.Attempted {
			fallback = "unavailable"
		}
	}
	s.h.audit.record(ctx, auditEvent{
		Event: EvGuiWakeRun, Result: result, Actor: who.Name, IP: who.IP, MachineCode: host, ActorKind: ActorHuman,
		Detail: guiDetail("end", in.req.Action, idem, wf, "outcome="+out.Outcome, "code="+out.Code, "conv="+shortConv(out.ConversationID), "fallback="+fallback),
	})
	meta, _ := json.Marshal(map[string]any{"mode": "gui_wake", "action": in.req.Action, "outcome": out.Outcome, "code": out.Code, "host": host})
	s.h.guardian.addWakeLine(ctx, wf, "human", "web", guiLineText(in, out), string(meta), s.h.now())
}

// guiLineText 是聊天里的系统行：谁、哪台主机、什么结果。不含唤醒词，也不含窗口里的标题与内容。
func guiLineText(in *guiWakeInspect, out *GuiWakeResult) string {
	host := out.Host
	if in.host != nil {
		if n := hostDisplayName(*in.host); n != "" {
			host = n
		}
	}
	verb := "续聊"
	if in.req.Action == termproto.GuiOpNew {
		verb = "新开会话"
	}
	var b strings.Builder
	switch out.Outcome {
	case termproto.GuiOutcomeSent:
		fmt.Fprintf(&b, "你通过「%s」上的 Cursor 窗口唤醒了这个工作流（%s", host, verb)
		if out.ConversationID != "" {
			fmt.Fprintf(&b, "，对话 %s", shortConv(out.ConversationID))
		}
		b.WriteString("）")
		if in.req.Action == termproto.GuiOpNew {
			if out.ConversationID != "" {
				b.WriteString("：之后的唤醒都会接着这个对话，不会再新开")
			} else {
				b.WriteString("：没能确定新会话的编号，请到窗口里确认；编号对不上之前，下一次唤醒请不要再用 new")
			}
		}
	case termproto.GuiOutcomeUnknown:
		fmt.Fprintf(&b, "通过「%s」上的 Cursor 窗口唤醒（%s）的结果不确定：可能已经发出，请到窗口里确认。不会自动重试，也不会回退到 CLI；这个工作流冷却 %s",
			host, verb, guiLeft(guiWakeUnknownCooldown))
	default:
		fmt.Fprintf(&b, "通过「%s」上的 Cursor 窗口唤醒（%s）没有发出（%s）", host, verb, out.Code)
		switch fb := out.Fallback; {
		case fb == nil:
		case fb.OK:
			fmt.Fprintf(&b, "，已回退到 CLI 唤醒（预设「%s」）", fb.PresetName)
		case fb.Attempted:
			fmt.Fprintf(&b, "，回退到 CLI 唤醒也失败了（%s）", fb.Code)
		default:
			b.WriteString("，没有可用的 CLI 唤醒预设，没有回退")
		}
	}
	for _, n := range out.Notes {
		b.WriteString("。")
		b.WriteString(n)
	}
	return b.String()
}

// ---------- 探查 ----------

// Probe 让主机上的 Agent 读一遍 Cursor 窗口的快照（页面个数、选择器自检、侧栏会话行、输入框摘要；不含标题与聊天内容）。
// 只读，用来校准选择器、核对会话编号。前置条件比 run 少：不要求模型访问与执行模式（它不动模型，也不点任何东西），
// 但要求总闸、主机在线、Agent 具备能力、本机没有一票否决、主机所有者开启了 GUI 唤醒并允许 probe。
func (s *guiWakeService) Probe(ctx context.Context, host, conv string, who guiActor) (*GuiWakeResult, error) {
	return s.ProbeFor(ctx, host, conv, "", who)
}

// ProbeFor 是 Probe 的完整形式：repo 非空时，在窗口快照的基础上再给出「在这个仓库下新建会话」的就绪度（Readiness）。
// repo 只在 Hub 这一侧用来评估，**不会发给 Agent**（协议规定 probe 请求不带 repo）；就绪度要看整个窗口，所以不能与 conv 同时给。
func (s *guiWakeService) ProbeFor(ctx context.Context, host, conv, repo string, who guiActor) (*GuiWakeResult, error) {
	host, conv, repo = strings.TrimSpace(host), strings.ToLower(strings.TrimSpace(conv)), strings.TrimSpace(repo)
	switch {
	case !termproto.ValidMachineCode(host):
		return nil, newWakeError(http.StatusBadRequest, guiCodeBadRequest, "host 要填装着 Cursor 的那台主机的机器码")
	case conv != "" && !termproto.ValidGuiConv(conv):
		return nil, newWakeError(http.StatusBadRequest, guiCodeBadRequest, "conv 要填 Cursor 会话编号（小写 UUID）")
	case repo != "" && termproto.GuiRepoProblem(repo) != "":
		return nil, newWakeError(http.StatusBadRequest, guiCodeBadRequest, "repo 写法不对："+termproto.GuiRepoProblem(repo))
	case repo != "" && conv != "":
		return nil, newWakeError(http.StatusBadRequest, guiCodeBadRequest, "repo 与 conv 不能同时给：就绪度要看整个窗口，不是某一个会话")
	}
	if e := s.h.exec.g1(ctx); e != nil {
		return nil, newWakeError(http.StatusConflict, e.Code, e.Message)
	}
	rec, err := s.h.store.GetTerminalHost(ctx, host)
	if err != nil {
		log.Printf("[terminal] 读取 GUI 探查的目标主机失败: %v", err)
		return nil, newWakeError(http.StatusInternalServerError, guiCodeInternal, "读取目标主机失败")
	}
	if rec == nil || rec.Status != termproto.HostStatusEnabled {
		return nil, newWakeError(http.StatusNotFound, guiCodeHostMissing, "目标主机不存在或没有启用（Web → ExecMesh → 主机）")
	}
	a := s.h.onlineAgent(host)
	switch {
	case rec.IsSSH():
		return nil, newWakeError(http.StatusConflict, termexec.CodeHostLegacy, "SSH 主机上没有 Cursor 客户端：GUI 唤醒只支持装了 Agent 的主机")
	case a == nil || !a.isEnabled():
		return nil, newWakeError(http.StatusConflict, termexec.CodeHostOffline, blockMessage(termexec.CodeHostOffline))
	}
	if e := guiCapabilityError(a, termproto.GuiOpProbe); e != nil {
		return nil, e
	}
	now := s.h.now()
	s.mu.Lock()
	if last, ok := s.lastProbe[host]; ok && now.Sub(last) < guiProbeMinInterval {
		s.mu.Unlock()
		return nil, newWakeError(http.StatusTooManyRequests, guiCodeProbeLimited, "探查太频繁，请稍后再试")
	}
	if s.hostBusy[host] {
		s.mu.Unlock()
		return nil, newWakeError(http.StatusConflict, guiCodeHostBusy, "这台主机正在做另一个 GUI 动作（同一台主机同一时刻只做一个）")
	}
	s.lastProbe[host], s.hostBusy[host] = now, true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.hostBusy, host)
		s.mu.Unlock()
	}()

	dctx := context.WithoutCancel(ctx)
	res := s.dispatch(dctx, a, termproto.GuiReq{Op: termproto.GuiOpProbe, Conv: conv})
	out := guiResultOf(termproto.GuiOpProbe, host, res)
	if repo != "" {
		r := termproto.EvaluateNewReadiness(res.Probe, res.Code, repo)
		out.Readiness = &r
	}
	result := ResultOK
	if !res.OK {
		result = ResultFail
	}
	s.h.audit.recordLimited(dctx, host, auditEvent{
		Event: EvGuiWakeProbe, Result: result, Actor: who.Name, IP: who.IP, MachineCode: host, ActorKind: ActorHuman,
		Detail: "outcome=" + out.Outcome + " code=" + out.Code,
	})
	return out, nil
}
