package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 异步对话模式在 MCP 层的落点（判定与文案在 internal/asyncmode，存储在 internal/store/workflow_mode.go）：
//   - 回执头里的 mode: / async: / auth: 行（只对开启过异步的工作流出现，INV-2）；
//   - 模式变化后下一次任意工具回执里补一段说明（只提醒一次），让智能体在工作中途就知道升级 / 降级了；
//   - interactive_feedback 的 wait:false：异步生效时发布不阻塞的 notice，否则忽略 wait:false、照常阻塞并说明原因；
//     没写 wait 时（#369 / E1）异步生效且全局开关「异步下默认不阻塞」开着，同样发布 notice（回执头 wait_default: 行说明）；
//     显式 wait:true 与同步（或异步没生效）的行为都不变。

// waitFlowsInstructionsSection 是 MCP 指引里「等待用户回复的两种流程」一节（#121 / #123）。
// 真正的时长与步骤一直由回执给出（同步的等待回执、【收尾宽限】；异步的 async: 契约、wrapup: 行），这一节只在 initialize 时
// 把两种流程的词汇与分界讲清楚：回执出现什么行、该怎么等、什么时候才能收尾。
// 它不放进用户可编辑的全局指引（与任务清单、收件箱、引用链接几节一样追加在后面，且固定在最末尾），只有能调用 interactive_feedback 的令牌才收到。
//
// #373：同步那一条只留指针——标记词（等待回执 / 用户反馈 / 反馈超时）、该用什么等（AwaitShell 计时器，再 continue_feedback_session）
// 与「时长和轮数以回执为准」；同步回执自己带着完整的等待指令（WaitPollPrompt 与收尾宽限），这里不再复述它的细节。
// 同步专属的词汇只出现在这一条里，而且开头就标明「同步 1:1（回执头没有 mode: async）」；可编辑的默认指引（第 1~9 条）里不再出现。
// #376：异步那一条里的回复窗口已退役，改写成 wrapup: 收尾判定——不再按时间等，按事实（任务、收件箱、答复）收尾。
const waitFlowsInstructionsSection = `

13. 等待用户回复的两种流程（时长与步骤一律以回执为准，由服务端按用户设置算好，不要自行改）：
   - 同步 1:1（回执头没有 mode: async）：interactive_feedback 阻塞等用户，久等没有回复会返回 === 等待回执 ===，照回执里的等待指令办（用计时器 AwaitShell 等待，结束后立即调用 continue_feedback_session；时长与轮数以回执为准，末尾的【收尾宽限】写明这是第几轮空等）；只有 === 用户反馈 === 才是用户的权威输入，出现 === 反馈超时 === 才进入收尾；
   - 异步对话（回执头 mode: async，并带 async: 契约行）：不要为问话停下来等。发消息用 chat(action:"send") 或 interactive_feedback，二者等价且都不阻塞——异步生效时 interactive_feedback 不写 wait 就是不阻塞（写 wait:false 效果相同；只有确实要阻塞等用户回复才显式写 wait:true）；重点消息两边都用 level:"key"。需要用户拍板的事发 async_ask 确认卡，不要靠通知请求批准。用户的答复由 hook 送达并放进收件箱（workflow_context action:"inbox"；chat(action:"read") 已包含收件箱的内容）。不用为等回复而计时等待：回执里的 wrapup: 行说明现在能不能收尾——「可以收尾」就发最终汇报并结束，不必再等用户；「还不能收尾」会点名挡着的未完成任务、没读的收件箱与没接上的答复，并写明出路（完成 / 评审 / 暂缓的定义见第 10 条，一律以 wrapup: 行里的说法为准）。你直接结束一轮时，编辑器的 stop hook 会按同一判定最多追问两次，用户也可以在网页上点「本次放行」；
   - 还有待办 / 进行中 / 验证中的任务时，一般就不是收尾的时候（异步以 wrapup: 行为准）：继续做，或先发确认卡再把等用户拍板的任务置「评审」，不要因为暂时等不到答复就收尾；
   - 无论哪种流程：等待只能用 AwaitShell 计时器，禁止 shell sleep，也不要用 chat 正文代替等待；不要把回执或自己生成的文字当成用户反馈。`

// authProfileOf 把存储里的档位换成回执文案需要的信息；没有档位（不应出现）时给一个保守的空档位。
func authProfileOf(p *model.AuthProfile) asyncmode.Profile {
	if p == nil {
		return asyncmode.FallbackProfile()
	}
	return asyncmode.Profile{Name: p.Name, Level: p.Level, Rules: p.Rules}
}

// modeHeaderLines 返回某个工作流回执头里 mode 相关的行与 auth 行。
// 同时记下「这个状态已经告诉过智能体了」，免得紧接着的工具回执再重复一遍。
func (s *Server) modeHeaderLines(ctx context.Context, workflowID string) (mode []string, auth string) {
	info, err := s.store.WorkflowModeInfo(ctx, workflowID, time.Now())
	if err != nil || !info.State.Ever {
		return nil, ""
	}
	s.markModeTold(ctx, info)
	mode, auth = asyncmode.ReceiptLines(info.State, authProfileOf(info.Profile))
	// 异步生效：把「现在能不能收尾、为什么」写进每条回执（#376 取代了回复窗口的 window: 行），智能体不用自己判断。
	if line := s.wrapupLineFor(ctx, info); line != "" {
		mode = append(mode, line)
	}
	return mode, auth
}

// wrapupLineFor 返回异步生效的工作流此刻的 wrapup: 行；同步（或异步没生效）为空串。
// 出错一律返回空串：它是软提示，不能拖垮回执。判定本身在 store.WrapupStatusOf / asyncmode.Wrapup。
func (s *Server) wrapupLineFor(ctx context.Context, info store.ModeInfo) string {
	if !info.State.Effective {
		return ""
	}
	st, err := s.store.WrapupStatusOf(ctx, info.Row, time.Now())
	if err != nil {
		return ""
	}
	return asyncmode.WrapupLine(st.Wrapup)
}

// afterTaskChange 任务清单变了（智能体经 task_board / workflow_context 改了任务）：异步生效时通知网页刷新收尾判定，
// 让「最后一个任务做完 → 徽标变成可以收尾」在这一刻发生，而不是等到下次有人读取。
func (s *Server) afterTaskChange(ctx context.Context, raw json.RawMessage) {
	var a struct {
		WorkflowID string `json:"workflow_id"`
	}
	if json.Unmarshal(raw, &a) != nil || strings.TrimSpace(a.WorkflowID) == "" || s.onUpdate == nil {
		return
	}
	if s.store.IsAsyncEffective(ctx, a.WorkflowID, time.Now()) {
		s.onUpdate("workflow_mode_updated", map[string]string{"workflow_id": a.WorkflowID})
	}
}

func (s *Server) markModeTold(ctx context.Context, info store.ModeInfo) {
	sig := info.Signature()
	if sig == "" || sig == info.Row.ToldSig {
		return
	}
	_ = s.store.MarkModeTold(ctx, info.WorkflowID, sig)
}

// modeNoticeBlock 在模式状态变化后、智能体还没被告知时，给出一段与回执头里一致的说明；其余时候返回空串。
// 它作为独立的文本块追加在工具回执后面（和 inbox: / hook: 提示一样），不会碰坏 JSON 回执。
func (s *Server) modeNoticeBlock(ctx context.Context, workflowID string) string {
	info, err := s.store.WorkflowModeInfo(ctx, workflowID, time.Now())
	if err != nil || !info.State.Ever {
		return ""
	}
	sig := info.Signature()
	if sig == info.Row.ToldSig {
		return ""
	}
	// 文字由 asyncmode.NoticeText 写：设置页「异步对话」一组的只读预览用的是同一个函数（#374），页面与回执不会各写一份。
	text := asyncmode.NoticeText(info.State, authProfileOf(info.Profile))
	if text == "" {
		return ""
	}
	s.markModeTold(ctx, info)
	return text
}

// appendModeNotice 在工具回执末尾补上 modeNoticeBlock。interactive_feedback / continue_feedback_session 的回执头
// 已经带了完整的 mode 行（并已记为告知），不重复；出错的回执不附。
func (s *Server) appendModeNotice(ctx context.Context, tool, wf string, res toolCallResult) toolCallResult {
	if res.IsError {
		return res
	}
	switch tool {
	case "interactive_feedback", "continue_feedback_session":
		return res
	}
	if block := s.modeNoticeBlock(ctx, wf); block != "" {
		res.Content = append(res.Content, mcpContentItem{Type: "text", Text: block})
	}
	return res
}

// waitIgnoredNote 是 wait:false 没有生效（工作流不在有效的异步模式）时，写进回执头的一行说明。
func waitIgnoredNote(st asyncmode.State) string {
	reason := "这个工作流没有开启异步对话"
	if st.Ever {
		reason = asyncmode.ReasonText(st.Reason)
	}
	return "wait_ignored: wait:false 只在异步对话生效时才不阻塞；" + reason + "，本次已按普通汇报处理（会等待用户回复）。"
}

// noticeRatePerHour 是每个工作流每小时最多发布的进度通知条数：一个失控的循环不该把时间线刷成一面墙。
const noticeRatePerHour = 60

// waitUnset 在 wait 根本没写（缺省或 null）时为真。只有这种情况才会套用「异步下默认不阻塞」（#369 / E1）：
// 写了但认不出来的值（"maybe"、空串、1……）仍按旧办法阻塞——宁可多等，也不把一次手滑当成「不用等」。
func waitUnset(raw json.RawMessage) bool {
	t := strings.TrimSpace(string(raw))
	return t == "" || t == "null"
}

// waitDefaultNote 是「没写 wait、异步对话生效、按默认不阻塞发布」之后写进回执头的一行说明（#369 / E1）。
// 它同时把最要紧的一条风险说在前面：通知不能被批准，需要批准的事不要靠它。
func waitDefaultNote() string {
	return "wait_default: 这个工作流的异步对话已生效，这次没写 wait，已按默认不阻塞发布（等同于 wait:false）；要阻塞等用户回复请显式写 wait:true；" +
		"需要用户批准的事（部署、推送、删数据、改凭据）不要靠通知，改发 L2 确认卡（async_ask，risk:\"L2\"），批准前不执行。"
}

// explicitFalse 只在 wait 明确写成 false（false / "false" / 0 / "0" / "no"）时为真；
// 缺省、null、true、空串、乱写都不算——缺省与 null 由 waitUnset 单独处理（异步生效时套用默认值），
// 其余（true、空串、乱写）一律按「照常等待」：宁可多等，也不误放行成不阻塞。
func explicitFalse(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	switch strings.ToLower(strings.Trim(strings.TrimSpace(string(raw)), `"`)) {
	case "false", "0", "no":
		return true
	}
	return false
}

// parseNoticeLevel 解析 interactive_feedback 的 level（#275）：key = 重点通知；normal、缺省、null、空串 = 普通。
// 大小写与首尾空白不敏感；其它写法（包括非字符串）都按普通处理，并把收到的原样（截短、去控制字符）交给调用方写进回执——
// 宁可少强调，也不把一次手滑当成「重点」。
func parseNoticeLevel(raw json.RawMessage) (key bool, unknown string) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false, ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, shortenForReceipt(trimmed)
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", model.FeedbackNoticeLevelNormal:
		return false, ""
	case model.FeedbackNoticeLevelKey:
		return true, ""
	}
	return false, shortenForReceipt(s)
}

// shortenForReceipt 把调用方传来的任意文本压成适合回显的一小段：去掉换行等控制字符，最多 24 个字。
func shortenForReceipt(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		b.WriteRune(r)
	}
	out := []rune(strings.TrimSpace(b.String()))
	if len(out) > 24 {
		return string(out[:24]) + "…"
	}
	return string(out)
}

// levelUnknownNote 是 level 写成了不认识的值时的回执头说明（本次按普通通知 / 汇报处理）。
func levelUnknownNote(got string) string {
	return fmt.Sprintf("level_ignored: level 只认 \"normal\" 或 \"key\"，收到的是 %q，本次按普通处理。", got)
}

// keyLevelIgnoredNote 是传了 level:"key" 却没有发成通知（异步对话没生效，或显式写了 wait:true）时的回执头说明。
func keyLevelIgnoredNote() string {
	return "level_ignored: level:\"key\"（重点通知）只对不阻塞的进度通知有意义（异步对话生效时不写 wait 或写 wait:false）；本次是普通汇报，已忽略。"
}

// keyNoticeNote 是 level:"key" 的通知发布之后的回执头说明：发成了重点，或因为限速降成了普通。
func keyNoticeNote(sess *model.FeedbackSession) string {
	if sess != nil && sess.NoticeLevel == model.FeedbackNoticeLevelKey {
		return "level: key（重点通知）已发布。网页上用户要滑动确认「已收到」；确认是静默回执——不进收件箱、不计未读、不影响等待与收尾，不必等它，也不要因为没被确认而重发；用户确认后，你的下一条回执里会有一行 ack:（只出现一次，只表示已读到，不等于批准）。"
	}
	return fmt.Sprintf("level_downgraded: 这个工作流一小时内的重点通知已达上限（每小时最多 %d 条），本条已按普通通知发布；请把要强调的内容合并成一条，过一会儿再用 level:\"key\"。", model.KeyNoticeLimitPerHour)
}

// joinHeaderNotes 把回执头里要追加的几行（锚点、wait_ignored……）拼起来，跳过空行。
func joinHeaderNotes(notes ...string) string {
	var out []string
	for _, n := range notes {
		if n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, "\n")
}

// anchorNoteFor 生成回执里的 anchor_saved / anchor_warning 行；没有传 commit 时为空串。
func (s *Server) anchorNoteFor(ctx context.Context, sess *model.FeedbackSession, hash, subject string, ok, warn bool) string {
	switch {
	case ok:
		previous, _ := s.store.GetLatestAnchoredSession(ctx, sess.WorkflowID, sess.ID)
		return formatAnchorSaved(hash, previous)
	case warn:
		return anchorWarning
	}
	return ""
}

// applyReportedPhase 落库智能体随汇报报告的阶段并广播。旧五段式的阶段 id 仍被接受，
// 落库与广播都用换算后的新 id（界面按新 id 高亮阶段）。
func (s *Server) applyReportedPhase(ctx context.Context, workflowID, rawPhase string) {
	if rawPhase == "" || workflowID == "" {
		return
	}
	phase := model.CanonicalPhaseID(rawPhase)
	if err := s.store.SetWorkflowPhase(ctx, workflowID, phase, false); err == nil && s.onUpdate != nil {
		s.onUpdate("phase_changed", map[string]string{
			"workflow_id": workflowID,
			"phase":       phase,
		})
	}
}

// publishNotice 发布一条不阻塞的进度 / 回答气泡并立即返回。调用方已确认这个工作流处于有效的异步模式。
//
// levelNote 是 level 写成了不认识的值时的回执头说明（已由调用方生成）；想发重点通知（args.keyLevel）时改由发布结果决定：
// 发成了重点，或因为限速降成了普通。两者互斥——不认识的值不会同时是「重点」。
// waitNote 只在「没写 wait、按异步下的默认值发布」时有值（waitDefaultNote）；显式 wait:false 为空串，回执与以前逐字节一致。
func (s *Server) publishNotice(ctx context.Context, args interactiveFeedbackArgs, anchorHash, anchorSubject string, anchorOK, anchorWarn bool, levelNote, waitNote string) (any, error) {
	session, err := s.createNotice(ctx, args, anchorHash, anchorSubject)
	if err != nil {
		return nil, err
	}
	anchorNote := s.anchorNoteFor(ctx, session, anchorHash, anchorSubject, anchorOK, anchorWarn)
	if args.keyLevel {
		levelNote = keyNoticeNote(session)
	}
	return injectHeaderLine(s.formatNoticeResult(ctx, session), joinHeaderNotes(anchorNote, waitNote, levelNote, releasedNote(session.Released))), nil
}

// createNotice 建一条 notice 会话并做好所有副作用（限流、阶段、网页刷新、通知闸），返回这条会话。
// interactive_feedback(wait:false) 与 chat(action:"send") 共用这一份，两条路径的行为不会分叉。
func (s *Server) createNotice(ctx context.Context, args interactiveFeedbackArgs, anchorHash, anchorSubject string) (*model.FeedbackSession, error) {
	wf := strings.TrimSpace(args.WorkflowID)
	n, err := s.store.CountRecentNotices(ctx, wf, time.Now().Add(-time.Hour))
	if err != nil {
		return nil, err
	}
	if n >= noticeRatePerHour {
		return nil, store.NewConflictError(fmt.Sprintf("这个工作流一小时内已发布 %d 条进度通知，达到上限；请把多条进度合并成一条再发布，或改用显式写 wait:true 的 interactive_feedback 汇报（会阻塞等用户回复）。", n), 0)
	}

	credCtx := CredentialFromContext(ctx)
	credHostName := ""
	var credID uint
	if credCtx != nil {
		credHostName = credCtx.HostName
		credID = credCtx.CredentialID
	}
	level := ""
	if args.keyLevel {
		level = model.FeedbackNoticeLevelKey
	}
	session, err := s.store.CreateNoticeSession(ctx, store.CreateSessionInput{
		WorkflowID:         wf,
		CredentialID:       credID,
		EnvHostName:        s.cfg.HostName,
		CredentialHostName: credHostName,
		ProjectDirectory:   args.ProjectDirectory,
		Title:              args.Title,
		Summary:            args.Summary,
		GitCommit:          anchorHash,
		GitSubject:         anchorSubject,
		// 重点级（#275）：限速在事务里判定，超限时存下来的 NoticeLevel 是空串（降为普通）。
		NoticeLevel:     level,
		KeyNoticeLimit:  model.KeyNoticeLimitPerHour,
		KeyNoticeWindow: time.Hour,
	})
	if err != nil {
		return nil, err
	}
	// 编号上原来的已归档会话被整体移走了（#322）：网页那边重取（回执头里的说明由调用方带上）。
	s.notifyReleased(session.Released)
	s.applyReportedPhase(ctx, session.WorkflowID, args.Phase)

	// 网页刷新照旧；另外把它作为 agent_text 交给通知闸（设计稿 07 §4）。没有人「在等」，所以不走 notifyNewRequest——
	// 它受免打扰与会话静音约束，不像「有人在等你」那样穿透。
	s.notifySessionUpdate(session.ID)
	s.notifyKeyNoticeCount(ctx, session)
	s.notifyNotice(session)
	return session, nil
}

// notifyKeyNoticeCount 在发布了一条重点通知之后，把这个工作流「待确认的重点通知」总数推给网页（侧栏徽标据此校准，#275）。
// 普通通知不发：它不影响这个数。
func (s *Server) notifyKeyNoticeCount(ctx context.Context, sess *model.FeedbackSession) {
	if s.onUpdate == nil || sess == nil || sess.NoticeLevel != model.FeedbackNoticeLevelKey {
		return
	}
	n, err := s.store.CountUnackedKeyNotices(ctx, sess.WorkflowID)
	if err != nil {
		return // 只是侧栏徽标的校准；失败了下一次列表刷新会补上
	}
	s.onUpdate("key_notice_updated", map[string]any{"workflow_id": sess.WorkflowID, "unacked_key_notices": n})
}

// formatNoticeResult 是 wait:false 发布成功的回执：与普通回执同样的头（含 mode / auth 行），随后一句说明。
func (s *Server) formatNoticeResult(ctx context.Context, sess *model.FeedbackSession) string {
	header := s.formatSessionHeaderWithContext(ctx, sess)
	return header + "\n=== 已发布（不阻塞）===\n" +
		"这条内容已作为进度通知发布到 Web 会话页（session_id: " + sess.ID + "），没有等待回复，请继续你的工作。\n" +
		"用户的追加与答复由 hook 在工具调用之间送达；回执末尾出现 inbox: 行，或想主动确认时，调用 workflow_context(action: \"inbox\", workflow_id: \"" + sess.WorkflowID + "\") 读取。"
}

// addKindField 只给 notice 带出 kind：常规汇报的条目与以前逐字节一致（INV-2）。
func addKindField(item map[string]any, sess *model.FeedbackSession) {
	if sess.Kind == model.FeedbackKindNotice {
		item["kind"] = model.FeedbackKindNotice
	}
}
