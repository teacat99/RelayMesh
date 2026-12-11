package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

type interactiveFeedbackArgs struct {
	ProjectDirectory string `json:"project_directory"`
	Summary          string `json:"summary"`
	Content          string `json:"content,omitempty"`
	Detail           string `json:"detail,omitempty"`
	Title            string `json:"title,omitempty"`
	WorkflowID       string `json:"workflow_id,omitempty"`
	Phase            string `json:"phase,omitempty"`
	// Commit 是交付锚点：仓库最新提交，通常是 `git log -1 --format='%h %s'` 的输出（可选）。
	Commit string `json:"commit,omitempty"`
	// Wait：异步对话生效时，显式 false 发布不阻塞的进度通知；没写（缺省 / null）时，全局开关「异步下默认不阻塞」开着
	// 也发布通知（#369 / E1）；其余情况（显式 true、认不出的值、异步没生效、开关关着）都按普通汇报阻塞等待。
	// 用原始 JSON 接收，只认明确的 false 写法与「没写」，宁可多等也不误放行。
	Wait json.RawMessage `json:"wait,omitempty"`
	// Level 是进度通知的强调级别（#275）：只认 "key"（重点）与 "normal"（普通，等于没传），且只对 wait:false 发布的通知有意义。
	// 同样用原始 JSON 接收并宽松解析：写错了不报错，按普通处理并在回执里说明——宁可少强调，也不因为一次手滑拒掉整条汇报。
	Level json.RawMessage `json:"level,omitempty"`

	// keyLevel 是 handleInteractiveFeedback 解析 Level 之后的结果（不来自 JSON）：要把这条通知发布成「重点」。
	// chat(action:"send") 等其它走 createNotice 的入口不设它，也就永远是普通通知。
	keyLevel bool
}

type continueFeedbackArgs struct {
	SessionID  string `json:"session_id,omitempty"`
	WorkflowID string `json:"workflow_id,omitempty"`
}

func (s *Server) handleInteractiveFeedback(ctx context.Context, raw json.RawMessage) (any, error) {
	var args interactiveFeedbackArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	// 智能选取最完整详尽的正文内容（防止客户端将正文传进 content/detail 而将简述传进 summary 导致正文被丢弃）
	chosen := strings.TrimSpace(args.Summary)
	if len(strings.TrimSpace(args.Content)) > len(chosen) {
		chosen = strings.TrimSpace(args.Content)
	}
	if len(strings.TrimSpace(args.Detail)) > len(chosen) {
		chosen = strings.TrimSpace(args.Detail)
	}

	// 智能防御升级 (D-156 & D-164)：检测大模型是否误将 Markdown 正文放入 title，而将标题放入 summary
	trimmedTitle := strings.TrimSpace(args.Title)
	hasMarkdownSyntax := strings.Contains(trimmedTitle, "\n") ||
		strings.Contains(trimmedTitle, "###") ||
		strings.Contains(trimmedTitle, "##") ||
		strings.Contains(trimmedTitle, "# ") ||
		strings.Contains(trimmedTitle, "```") ||
		strings.Contains(trimmedTitle, "- ") ||
		strings.Contains(trimmedTitle, "1. ") ||
		strings.Contains(trimmedTitle, "* ")
	isTitleLongerThanSummary := len([]rune(trimmedTitle)) > len([]rune(chosen))

	if hasMarkdownSyntax || (isTitleLongerThanSummary && len([]rune(trimmedTitle)) > 30) {
		// 100% 判定为误将正文放进了 title，执行无感对调
		newTitle := chosen
		chosen = trimmedTitle
		args.Title = newTitle
	}

	// 如果对调后（或者原始传入）title 依然为空，尝试从 chosen 正文提取第一行纯文本作为 title（上限 30 字）
	if strings.TrimSpace(args.Title) == "" && chosen != "" {
		lines := strings.Split(chosen, "\n")
		for _, line := range lines {
			cleaned := strings.TrimSpace(strings.TrimLeft(line, "#-*123456789. `"))
			if cleaned != "" {
				runes := []rune(cleaned)
				if len(runes) > 30 {
					cleaned = string(runes[:30]) + "..."
				}
				args.Title = cleaned
				break
			}
		}
	}

	args.Summary = chosen

	if strings.TrimSpace(args.Summary) == "" {
		return nil, store.NewInvalidInputError("summary is required and cannot be empty")
	}

	// 交付锚点：留空表示没有；填了但解析不了只给软告警，绝不阻断交付。
	anchorHash, anchorSubject, anchorOK := ParseAnchor(args.Commit)
	anchorWarn := strings.TrimSpace(args.Commit) != "" && !anchorOK

	// level（#275）：重点级只对 wait:false 发布的通知有意义；写错的值按普通处理并在回执头说明。
	wantKey, levelUnknown := parseNoticeLevel(args.Level)
	args.keyLevel = wantKey
	levelNote := ""
	if levelUnknown != "" {
		levelNote = levelUnknownNote(levelUnknown)
	}

	// wait:false（异步对话）：生效就发布不阻塞的通知并立即返回；不生效就照常阻塞，并在回执头说明为什么没放行。
	waitNote := ""
	if explicitFalse(args.Wait) {
		if wf := strings.TrimSpace(args.WorkflowID); wf == "" {
			waitNote = "wait_ignored: wait:false 需要显式传 workflow_id（异步对话是按工作流开启的），本次已按普通汇报处理（会等待用户回复）。"
		} else {
			info, mErr := s.store.WorkflowModeInfo(ctx, wf, time.Now())
			if mErr == nil && info.State.Effective {
				return s.publishNotice(ctx, args, anchorHash, anchorSubject, anchorOK, anchorWarn, levelNote, "")
			}
			waitNote = waitIgnoredNote(info.State)
		}
	} else if waitUnset(args.Wait) {
		// 没写 wait（#369 / E1）：异步对话生效、且全局开关「异步下默认不阻塞」开着，就按不阻塞的通知发布，回执头写明
		// 这是默认值；其余（同步、异步没生效、没有 workflow_id、开关关着）完全照旧阻塞，不多一个字。
		if wf := strings.TrimSpace(args.WorkflowID); wf != "" && s.store.AsyncDefaultNonBlocking(ctx) {
			info, mErr := s.store.WorkflowModeInfo(ctx, wf, time.Now())
			if mErr == nil && info.State.Effective {
				return s.publishNotice(ctx, args, anchorHash, anchorSubject, anchorOK, anchorWarn, levelNote, waitDefaultNote())
			}
		}
	}
	// 走到这里就是普通的阻塞汇报：想发重点通知的，说明这次没有生效（没有等同于「发了一条重点」的误会）。
	if wantKey {
		levelNote = keyLevelIgnoredNote()
	}

	timeoutSec := s.cfg.FeedbackTimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 120
	}

	credCtx := CredentialFromContext(ctx)
	credHostName := ""
	var credID uint
	if credCtx != nil {
		credHostName = credCtx.HostName
		credID = credCtx.CredentialID
	}

	session, err := s.store.CreateFeedbackSession(ctx, store.CreateSessionInput{
		WorkflowID:         args.WorkflowID,
		CredentialID:       credID,
		EnvHostName:        s.cfg.HostName,
		CredentialHostName: credHostName,
		ProjectDirectory:   args.ProjectDirectory,
		Title:              args.Title,
		Summary:            args.Summary,
		TimeoutSeconds:     timeoutSec,
		GitCommit:          anchorHash,
		GitSubject:         anchorSubject,
	})
	if err != nil {
		return nil, err
	}
	// 编号上原来的已归档会话被整体移走了（#322）：网页那边重取，回执头里写明。
	s.notifyReleased(session.Released)

	// 回执里的 anchor_saved / anchor_warning 行（没有传 commit 时为空，回执与以前逐字节一致）；
	// wait_ignored 行只在 wait:false 没放行时才有；level_ignored 行只在传了 level 但这次不是通知时才有；
	// workflow_released 行只在这次汇报把编号上已归档的旧会话移走时才有。
	anchorNote := joinHeaderNotes(s.anchorNoteFor(ctx, session, anchorHash, anchorSubject, anchorOK, anchorWarn), waitNote, levelNote, releasedNote(session.Released))

	s.applyReportedPhase(ctx, session.WorkflowID, args.Phase)

	// 只要 session 状态已经为 completed（例如命中了提前暂存的 QueuedFeedback 秒回），直接格式化返回，无需进入挂起等待
	if session.Status == "completed" {
		s.markConsumedAndBroadcast(ctx, session)
		return injectHeaderLine(s.formatFeedbackResultWithCtx(ctx, session), anchorNote), nil
	}

	// 获取业务层动态配置的真实挂起等待时长
	waitSec := s.cfg.FeedbackTimeoutSeconds
	if s.cfg.FeedbackTimeoutSeconds > 0 && s.cfg.FeedbackTimeoutSeconds <= 5 {
		// 测试或显式覆盖模式：优先遵循显式指定的短等待时长
		waitSec = s.cfg.FeedbackTimeoutSeconds
	} else if sec, ok := session.HoldSeconds(); ok {
		// 秒级挂起倒计时（#121）：0 = 秒回，至少挂 1 秒再发空回执
		waitSec = max(sec, 1)
	} else if session.WaitCountdownMinutes > 0 {
		waitSec = session.WaitCountdownMinutes * 60
	} else if session.TimeoutSeconds > 0 {
		waitSec = session.TimeoutSeconds
	}
	if waitSec <= 0 {
		waitSec = 120
	}

	s.notifySessionUpdate(session.ID)
	// 浏览器里的声音 / 系统通知只在网页开着时才响；这里再把「有人在等你」推到网页之外（ntfy 等）。
	// 命中提前追加而秒回的请求不会走到这里——那种情况下人早已说过话，没有什么要提醒的。
	s.notifyNewRequest(session)

	// Wait for user feedback or timeout
	result, err := s.waitForFeedback(ctx, session.ID, waitSec)
	if err != nil {
		return result, err
	}
	return injectHeaderLine(result, anchorNote), nil
}

func (s *Server) handleContinueFeedbackSession(ctx context.Context, raw json.RawMessage) (any, error) {
	var args continueFeedbackArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	targetSessionID := strings.TrimSpace(args.SessionID)
	// 若未显式传入 session_id 但指定了 workflow_id，自动查找该工作流最新会话（优先 pending 轮次）
	if targetSessionID == "" && strings.TrimSpace(args.WorkflowID) != "" {
		latestSess, err := s.store.GetLatestWorkflowFeedbackSession(ctx, strings.TrimSpace(args.WorkflowID))
		if err != nil {
			return nil, err
		}
		targetSessionID = latestSess.ID
	}

	if targetSessionID == "" {
		return nil, store.NewInvalidInputError("session_id or workflow_id is required")
	}

	// 1. 先检查该会话是否已经被用户提前提交了反馈 (状态为 completed)
	sess, err := s.store.GetFeedbackSession(ctx, targetSessionID)
	if err != nil {
		return nil, err
	}

	// D-159: 检查 targetSession 是否为历史非最新轮次，若有更新轮次，自动纠偏至最新轮次
	if sess.WorkflowID != "" {
		latestSess, lErr := s.store.GetLatestWorkflowFeedbackSession(ctx, sess.WorkflowID)
		if lErr == nil && latestSess != nil && latestSess.ID != sess.ID {
			sess = latestSess
			targetSessionID = latestSess.ID
		}
	}
	if sess.Kind == model.FeedbackKindNotice {
		return nil, store.NewConflictError(fmt.Sprintf("session %q 是不阻塞的进度通知，没有什么可等待的。想读用户的追加请调用 workflow_context(action: \"inbox\")；需要等用户回复请用显式写 wait:true 的 interactive_feedback。", sess.ID), 0)
	}
	if sess.Status == "completed" {
		if sess.ConsumedByAI {
			// 若该会话已经由 AI 提取消费过，检查该工作流是否存在新的 pending 活跃轮次
			wID := sess.WorkflowID
			if wID == "" {
				wID = strings.TrimSpace(args.WorkflowID)
			}
			if wID != "" {
				latestSess, err := s.store.GetLatestWorkflowFeedbackSession(ctx, wID)
				if err == nil && latestSess != nil && latestSess.ID != sess.ID && latestSess.Status == "pending" {
					// 存在更新的活跃 pending 会话，切换至最新会话继续挂起等待
					sess = latestSess
					targetSessionID = latestSess.ID
				} else {
					return nil, store.NewConflictError(fmt.Sprintf("session %q has already been completed and consumed by AI. No pending feedback in workflow %q. To start a new feedback turn, please use interactive_feedback.", sess.ID, wID), 0)
				}
			} else {
				return nil, store.NewConflictError(fmt.Sprintf("session %q has already been completed and consumed by AI. To start a new feedback turn, please use interactive_feedback.", sess.ID), 0)
			}
		} else {
			s.markConsumedAndBroadcast(ctx, sess)
			return s.formatFeedbackResultWithCtx(ctx, sess), nil
		}
	}
	if sess.Status == "cancelled" {
		return s.formatCancelledResultWithCtx(ctx, sess), nil
	}

	// 获取业务层动态配置的真实挂起等待时长
	waitSec := s.cfg.FeedbackTimeoutSeconds
	if s.cfg.FeedbackTimeoutSeconds > 0 && s.cfg.FeedbackTimeoutSeconds <= 5 {
		// 测试或显式覆盖模式：优先遵循显式指定的短等待时长
		waitSec = s.cfg.FeedbackTimeoutSeconds
	} else if sec, ok := sess.HoldSeconds(); ok {
		// 秒级挂起倒计时（#121）：0 = 秒回，至少挂 1 秒再发空回执
		waitSec = max(sec, 1)
	} else if sess.WaitCountdownMinutes > 0 {
		waitSec = sess.WaitCountdownMinutes * 60
	} else if sess.TimeoutSeconds > 0 {
		waitSec = sess.TimeoutSeconds
	}
	if waitSec <= 0 {
		waitSec = 120
	}

	session, err := s.store.KeepaliveFeedbackSession(ctx, targetSessionID, waitSec)
	if err != nil {
		return nil, err
	}

	s.notifySessionUpdate(session.ID)
	// 挂起前已经记了一次空等（次数 +1、时长累加）：被排空提前叫醒时要把这次记账退掉（#307）
	return s.holdFeedback(ctx, session.ID, waitSec, waitSec)
}

func (s *Server) handleGetSystemInfo(ctx context.Context, raw json.RawMessage) (any, error) {
	info := map[string]any{
		"os":           runtime.GOOS,
		"arch":         runtime.GOARCH,
		"num_cpu":      runtime.NumCPU(),
		"go_version":   runtime.Version(),
		"server_name":  "RelayMesh Feedback & Task Hub",
		"version":      s.cfg.Version,
		"project_id":   s.cfg.ProjectID,
		"current_time": time.Now().Format(time.RFC3339),
	}
	bytes, _ := json.MarshalIndent(info, "", "  ")
	return string(bytes), nil
}

// waitSecond 是一个「等待秒」的真实时长：生产恒为 1 秒；只有测试会把 waitUnit 调小（见 Server.waitUnit）。
func (s *Server) waitSecond() time.Duration {
	if s.waitUnit > 0 {
		return s.waitUnit
	}
	return time.Second
}

func (s *Server) waitForFeedback(ctx context.Context, sessionID string, timeoutSec int) (any, error) {
	return s.holdFeedback(ctx, sessionID, timeoutSec, 0)
}

// holdFeedback 是反馈长轮询（挂起等待用户回复）的实体。refundOnDrainSec > 0 表示这次挂起是 continue_feedback_session 发起的
// （它在挂起前已经记了一次空等）：被排空叫醒时按这个时长把那次记账退掉，见 drain.go 的 drainOutcome。
func (s *Server) holdFeedback(ctx context.Context, sessionID string, timeoutSec int, refundOnDrainSec int) (any, error) {
	// 服务端挂起等待时长由业务层（WaitCountdownMinutes / TimeoutSeconds）动态配置严格驱动
	effectiveWaitSec := timeoutSec
	if effectiveWaitSec <= 0 {
		effectiveWaitSec = 120
	}

	// Hub 已经在排空（正在退出）：不挂了，直接给重启回执（#307）。
	if s.Draining() {
		res, delivered, err := s.drainOutcome(ctx, sessionID, refundOnDrainSec)
		if err != nil {
			return nil, err
		}
		if !delivered {
			s.RecordKeepaliveResponse(sessionID)
		}
		s.notifySessionUpdate(sessionID)
		return res, nil
	}

	// Register waiter channel
	waitCh := s.registerSessionWaiter(sessionID, effectiveWaitSec)
	drainCh := s.drain.done()
	// delivered：这次挂起以「把用户的回复（或取消）交给了智能体」收场。此时不能再记「空回执」时刻——
	// 那是智能体没拿到回复就离开时才有的状态（空回执 / 客户端断开）。
	delivered := false
	defer func() {
		s.unregisterSessionWaiter(sessionID, waitCh)
		if !delivered {
			s.RecordKeepaliveResponse(sessionID)
		}
		s.notifySessionUpdate(sessionID)
	}()

	// 先登记等待者、再复查库里的状态：会话从创建到登记等待者之间有一小段空窗，用户若恰好在这段时间里提交（或取消），
	// NotifySessionCompleted 找不到等待者，通知落了空，之后不会有第二次。不复查，这次挂起就要白等到期限、
	// 到期才重读库交付一份早已躺在库里的回复。压测里 8 路高输出叠在 Hub 上时，这个空窗被拉长到能稳定撞上。
	if cur, gErr := s.store.GetFeedbackSession(ctx, sessionID); gErr == nil && cur != nil {
		switch cur.Status {
		case "completed":
			delivered = true
			s.markConsumedAndBroadcast(ctx, cur)
			return s.formatFeedbackResultWithCtx(ctx, cur), nil
		case "cancelled":
			delivered = true
			return s.formatCancelledResultWithCtx(ctx, cur), nil
		}
	}

	s.notifySessionUpdate(sessionID)

	waitDuration := time.Duration(effectiveWaitSec) * s.waitSecond()
	if waitDuration < s.waitSecond() {
		waitDuration = s.waitSecond()
	}

	timer := time.NewTimer(waitDuration)
	defer timer.Stop()

	// Poll or wait on channel
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()

		case <-drainCh:
			// Hub 正在退出：叫醒这次挂起（#307）。用户的回复若刚好到了就交付回复，否则给一份重启回执。
			res, wasDelivered, err := s.drainOutcome(ctx, sessionID, refundOnDrainSec)
			if err != nil {
				return nil, err
			}
			delivered = wasDelivered
			return res, nil

		case <-timer.C:
			// 用户点了「+1 分钟」或正在输入：这次挂起还没到真正的期限，接着挂（#121）
			if left := s.holdRemaining(sessionID, waitCh); left > 0 {
				timer.Reset(left)
				continue
			}
			// Timeout reached, return keepalive prompt
			sess, err := s.store.GetFeedbackSession(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			if sess.Status == "completed" {
				delivered = true
				s.markConsumedAndBroadcast(ctx, sess)
				return s.formatFeedbackResultWithCtx(ctx, sess), nil
			}
			s.RecordKeepaliveResponse(sessionID)
			s.notifySessionUpdate(sessionID)
			return s.formatKeepaliveResult(ctx, sess), nil

		case updatedSess := <-waitCh:
			if updatedSess != nil && updatedSess.Status == "completed" {
				delivered = true
				s.markConsumedAndBroadcast(ctx, updatedSess)
				return s.formatFeedbackResultWithCtx(ctx, updatedSess), nil
			}
			if updatedSess != nil && updatedSess.Status == "cancelled" {
				delivered = true
				return s.formatCancelledResultWithCtx(ctx, updatedSess), nil
			}
		}
	}
}

func (s *Server) markConsumedAndBroadcast(ctx context.Context, sess *model.FeedbackSession) {
	if sess == nil {
		return
	}
	now := time.Now()
	_ = s.store.MarkSessionConsumedByAI(ctx, sess.ID, now)
	sess.ConsumedByAI = true
	sess.ConsumedAt = &now
	s.forgetKeepalive(sess.ID) // 回复已被取走，「等待」计时到此结束，转为「执行」

	// 阶段重置守卫（D-107）已随五段式一起取消：以前阶段停在「完成」时，用户的下一条反馈被消费后会自动
	// 回到「评估」。三段式里没有终点阶段（收尾与汇报都在「开发」内完成），话题切换由智能体按开发阶段
	// 提示词的约定把阶段切回「讨论」，不再由服务端猜测。

	if s.onUpdate != nil {
		s.onUpdate("session_updated", sess)
	}
}

func formatSessionHeader(sess *model.FeedbackSession) string {
	wID := sess.WorkflowID
	if wID == "" {
		wID = "wf-" + strings.TrimPrefix(sess.ID, "sess-")
	}
	return fmt.Sprintf("session_id: %s, workflow_id: %s\n【法定工作流】workflow_id: %q (下轮调用 interactive_feedback 必须原样传递，严禁篡改或新建)", sess.ID, wID, wID)
}

func (s *Server) formatSessionHeaderWithContext(ctx context.Context, sess *model.FeedbackSession) string {
	header := formatSessionHeader(sess)
	globalSettings, _ := s.store.GetGlobalAppSettings(ctx)
	if globalSettings != nil && strings.TrimSpace(globalSettings.UserMemory) != "" {
		header += "\ncontext: " + strings.TrimSpace(globalSettings.UserMemory)
	}

	wID := sess.WorkflowID
	if wID == "" {
		wID = "wf-" + strings.TrimPrefix(sess.ID, "sess-")
	}

	currentPhase, phaseItems, _ := s.store.GetWorkflowPhaseWithDefaults(ctx, wID)
	store.BackfillPhasePrompts(phaseItems)
	// 异步对话：只对开启过异步的工作流有 mode / async / auth 行，其余工作流的回执与以前逐字节一致（INV-2）。
	modeLines, authLine := s.modeHeaderLines(ctx, wID)
	if currentPhase != "" {
		header += "\ncurrent_phase: " + currentPhase
	}
	for _, line := range modeLines {
		header += "\n" + line
	}
	if authLine != "" {
		// 异步生效时，授权档位取代阶段提示词：由授权档位而不是「讨论 / 方案 / 开发」决定能做什么。
		header += "\n" + authLine
	} else if currentPhase != "" {
		for _, p := range phaseItems {
			if p.ID == currentPhase && strings.TrimSpace(p.Prompt) != "" {
				header += "\nphase_prompt: " + strings.TrimSpace(p.Prompt)
				break
			}
		}
	}

	// 追踪块（#330 R1）：久未更新的进行中任务、待收口的父任务、在等用户的确认卡（track: 行）。
	// 放在常驻规则之前，让压缩过上下文的智能体每次汇报都先看到；只对异步生效的工作流出现，其余回执逐字节一致（INV-2）。
	for _, line := range s.trackingLines(ctx, wID, time.Now(), false) {
		header += "\n" + line
	}

	// 重点消息的确认回执（#377）：用户确认过智能体发的重点消息、智能体还没被告知时，多一行 ack:（只出现一次，批量确认合成一行）。
	// 紧跟追踪块；同步会话与没有新确认时不输出，回执逐字节不变（INV-2）。
	if line := s.keyAckLine(ctx, wID, time.Now()); line != "" {
		header += "\n" + line
	}

	// 会话常驻提示词（#232）：用户在 Web 里为这个会话写的规则；没配置过的工作流不输出，回执与以前逐字节一致。
	if line := s.residentHeaderLine(ctx, wID); line != "" {
		header += "\n" + line
	}

	if cp, _ := s.store.GetLatestCheckpoint(ctx, wID); cp != nil {
		var content model.CheckpointContent
		if json.Unmarshal([]byte(cp.ContentJSON), &content) == nil {
			cpHint := fmt.Sprintf("rev=%d", cp.Revision)
			if content.Objective != "" {
				obj := content.Objective
				if len([]rune(obj)) > 80 {
					obj = string([]rune(obj)[:80]) + "..."
				}
				cpHint += " obj=" + obj
			}
			if content.CurrentStage != nil {
				cpHint += " stage=" + content.CurrentStage.ID + "/" + content.CurrentStage.Status
			}
			if len(content.NextActions) > 0 {
				next := content.NextActions[0]
				if len([]rune(next)) > 60 {
					next = string([]rune(next)[:60]) + "..."
				}
				cpHint += " next=" + next
			}
			header += "\ncheckpoint: " + cpHint
		}
	}

	// 恢复胶囊的主动提醒（#348）：该保存新胶囊了才多一行 capsule:；没到点 / 被静默 / 在冷却时不输出，回执逐字节不变。
	if line := s.capsuleHeaderLine(ctx, wID, time.Now()); line != "" {
		header += "\n" + line
	}

	// 任务清单概况：有清单时回显各状态数量与最近的任务；没有清单时就是那句「请用 task_board」的提醒。
	if line := s.taskDigestHeader(ctx, wID); line != "" {
		header += "\n" + line
	}

	// 队列里的下一个（#378）：异步会话里、名下有可开工的待办时才多一行 next:；同步会话与没有候选时不输出，回执逐字节不变。
	if line := s.nextTaskHeaderLine(ctx, wID); line != "" {
		header += "\n" + line
	}

	// 共享任务板上该你处理的协作待办（待接取 / 被退回 / 待验收 / 被拒绝 / 久无人接）；没有待办时不输出，回执逐字节不变。
	if line := s.boardDigestHeader(ctx, wID); line != "" {
		header += "\n" + line
	}

	// 分支会话关系（#236）：这个工作流是别人的分支、或有活动分支时，告诉它角色与怎么沟通；没有关系时不输出，回执逐字节不变。
	if line := s.branchHeaderLine(ctx, wID); line != "" {
		header += "\n" + line
	}

	// 交付锚点：回显本工作流最近一次带锚点的交付，上下文被重置后的模型据此判断要不要核对提交历史。
	// 工作流里没有任何锚点时不输出该行，回执与以前逐字节一致。
	if anchored, _ := s.store.GetLatestAnchoredSession(ctx, wID, ""); anchored != nil {
		header += "\n" + formatAnchorLine(anchored, time.Now())
	}

	activeNorms, _ := s.store.ListActiveUserNorms(ctx)
	if len(activeNorms) > 0 {
		const maxInjectedLen = 2000
		var summaries []string
		totalLen := 0
		for _, n := range activeNorms {
			entry := n.Name + ": " + n.Summary
			if totalLen+len(entry) > maxInjectedLen {
				summaries = append(summaries, "... (truncated, use manage_skills to view all)")
				break
			}
			summaries = append(summaries, entry)
			totalLen += len(entry)
		}
		header += "\nactive_skills: " + strings.Join(summaries, " | ")
	}

	recentWfs := s.buildRecentWorkflowsHint(ctx, sess)
	if recentWfs != "" {
		header += "\nrecent_workflows: " + recentWfs
	}

	return header
}

func (s *Server) buildRecentWorkflowsHint(ctx context.Context, currentSess *model.FeedbackSession) string {
	projDir := ""
	hostName := ""
	if currentSess != nil {
		projDir = strings.TrimSpace(currentSess.ProjectDirectory)
		hostName = strings.TrimSpace(currentSess.HostName)
	}
	credCtx := CredentialFromContext(ctx)
	if hostName == "" && credCtx != nil {
		hostName = strings.TrimSpace(credCtx.HostName)
	}

	// D-165: 若未提供明确的项目工作区绝对路径，严禁跨项目回显工作流（保持静默）
	if projDir == "" || projDir == "." {
		return ""
	}

	// 进度通知在 SQL 里就排除：先取 100 条再过滤的话，每发一条通知就挤掉一轮更早的汇报（#109）
	allSessions, err := s.store.ListFeedbackRoundSessions(ctx, projDir, "", 100)
	if err != nil || len(allSessions) == 0 {
		return ""
	}

	type wfBrief struct {
		ID           string
		Title        string
		LastActive   time.Time
		SessionCount int
		HasPending   bool
	}

	wfMap := make(map[string]*wfBrief)
	var wfOrder []string

	for _, sess := range allSessions {
		if sess.Status == "archived" || sess.Kind == model.FeedbackKindNotice {
			continue // 进度通知不是「轮」，不计入也不影响最近活跃
		}
		if hostName != "" && sess.HostName != "" && sess.HostName != hostName {
			continue
		}
		key := sess.WorkflowID
		if key == "" {
			continue
		}
		wf, exists := wfMap[key]
		if !exists {
			wf = &wfBrief{ID: key, Title: sess.Title, LastActive: sess.UpdatedAt}
			wfMap[key] = wf
			wfOrder = append(wfOrder, key)
		}
		wf.SessionCount++
		if sess.UpdatedAt.After(wf.LastActive) {
			wf.LastActive = sess.UpdatedAt
		}
		if sess.Status == "pending" {
			wf.HasPending = true
		}
		if wf.Title == "" && sess.Title != "" {
			wf.Title = sess.Title
		}
	}

	if len(wfOrder) == 0 {
		return ""
	}

	const maxWorkflows = 5
	var parts []string
	for i, key := range wfOrder {
		if i >= maxWorkflows {
			break
		}
		wf := wfMap[key]
		status := "idle"
		if wf.HasPending {
			status = "active"
		}
		part := fmt.Sprintf("%s(%s, %d轮, %s)",
			wf.ID, status, wf.SessionCount,
			wf.LastActive.Format("15:04"))
		parts = append(parts, part)
	}
	return strings.Join(parts, " | ")
}

func (s *Server) formatFeedbackResultWithCtx(ctx context.Context, sess *model.FeedbackSession) string {
	header := s.formatSessionHeaderWithContext(ctx, sess)
	text := sess.ResponseText
	if text == "" {
		text = "(用户已确认，未附加文字)"
	}
	res := fmt.Sprintf("%s\n=== 用户反馈 ===\n%s", header, text)
	// 用户写了【回复 …】/【恢复 …】的引用时，紧跟着说明引用的是哪一条（#106）。
	if block := s.quotedRefsBlock(ctx, sess.WorkflowID, sess.ResponseText); block != "" {
		res += "\n" + block
	}
	// 相关线索（#303 D）：这条回复上已经算好的、读它的这个智能体有权看到的线索；没算好的不带，也不等。
	if block := s.hintsBlock(ctx, hintDelivery{
		WorkflowID: sess.WorkflowID, HostName: sess.HostName, ProjectDirectory: sess.ProjectDirectory,
		Hints: sess.ReplyHints, HintsAt: sess.ReplyHintsAt,
	}); block != "" {
		res += "\n" + block
	}

	if len(sess.Images) > 0 {
		credCtx := CredentialFromContext(ctx)
		isStdio := credCtx != nil && credCtx.Source == "local_stdio"
		res += "\n" + s.formatSessionImagesBlock(sess, credCtx, isStdio)
	}
	return res
}

func (s *Server) formatSessionImagesBlock(sess *model.FeedbackSession, credCtx *CredentialContext, isStdio bool) string {
	if len(sess.Images) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 附件图片 (共 %d 张) ===\n", len(sess.Images)))
	// 用户在输入框里粘贴 / 上传图片时，界面会同步在文字里插入「【图 N】」标记（N 为缩略图序号）。
	// 标记写法与下面的「【图 N】(编号 #N)」完全一致，这里明确告诉 AI 两者一一对应，不必靠猜。
	if strings.Contains(sess.ResponseText, "【图") {
		sb.WriteString("（正文里的「【图 N】」标记指向下面列出的第 N 张图片）\n")
	}

	// 1. 如果是 stdio 模式，或者项目本地路径在当前机器可访问可写，尝试将图片落地到本地 .cursor/tmp/images/ 供 AI 使用 Read 工具直读
	canWriteLocal := false
	var localImgDir string
	if sess.ProjectDirectory != "" {
		if fi, err := os.Stat(sess.ProjectDirectory); err == nil && fi.IsDir() {
			localImgDir = filepath.Join(sess.ProjectDirectory, ".cursor", "tmp", "images")
			if err := os.MkdirAll(localImgDir, 0755); err == nil {
				canWriteLocal = true
			}
		}
	}

	// 2. 如果是 HTTP 模式且无法本地写盘，组装在线下载链接
	baseURL := ""
	if credCtx != nil && credCtx.BaseURL != "" {
		baseURL = credCtx.BaseURL
	} else if s.cfg.HostName != "" {
		baseURL = fmt.Sprintf("http://%s:%d", s.cfg.HostName, s.cfg.Port)
	} else {
		baseURL = fmt.Sprintf("http://127.0.0.1:%d", s.cfg.Port)
	}

	for i, img := range sess.Images {
		imgNum := i + 1
		imgName := img.Name
		if imgName == "" {
			imgName = fmt.Sprintf("image_%d.%s", imgNum, img.Format)
		}
		ext := strings.ToLower(strings.TrimSpace(img.Format))
		if ext == "" {
			ext = "png"
		}

		sb.WriteString(fmt.Sprintf("- 【图 %d】(编号 #%d): %s\n", imgNum, imgNum, imgName))

		savedPath := ""
		if canWriteLocal {
			raw := strings.TrimSpace(img.Data)
			if commaIdx := strings.Index(raw, ","); commaIdx != -1 {
				raw = raw[commaIdx+1:]
			}
			decoded, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				decoded, err = base64.RawStdEncoding.DecodeString(raw)
			}
			if err == nil {
				filename := fmt.Sprintf("%s_%d.%s", sess.ID, imgNum, ext)
				targetPath := filepath.Join(localImgDir, filename)
				if err := os.WriteFile(targetPath, decoded, 0644); err == nil {
					savedPath = targetPath
				}
			}
		}

		if savedPath != "" {
			// D-160: 只要本地文件已落盘成功（无论 stdio 还是本地 HTTP 服务），直接输出本地文件路径指引 Cursor Read 工具秒级内嵌直读（体验最优）
			sb.WriteString(fmt.Sprintf("  本地文件路径: %s (请使用 Read 工具直接读取查看)\n", savedPath))
		} else {
			// URL / HTTP 远程无本地落盘模式：回执明确提供标准规范 MCP 调用语法，备选提供下载直链
			// 链接里的 ?hash= 就是取图凭据（图片接口是匿名的，见 api.GetSessionImage），所以哈希没存时按正文现算。
			// 不再把调用者的 MCP 令牌拼进链接：图片接口从来不看它，拼进去只会让令牌出现在模型上下文、会话记录与访问日志里（#366）。
			relURL := model.BuildSessionImageRelativeURL(sess.ID, i, img.ContentHash())
			downloadURL := baseURL + relURL
			sb.WriteString(fmt.Sprintf("  优先MCP看图: CallDynamicTool({ namespace: \"user-relaymesh\", toolName: \"get_session_image\", arguments: { session_id: \"%s\", image_index: %d } })\n", sess.ID, i))
			sb.WriteString(fmt.Sprintf("  备用下载直链: %s\n", downloadURL))
		}
	}

	return strings.TrimRight(sb.String(), "\n")
}

func (s *Server) formatCancelledResultWithCtx(ctx context.Context, sess *model.FeedbackSession) string {
	header := s.formatSessionHeaderWithContext(ctx, sess)
	return fmt.Sprintf("%s\n=== 取消反馈 ===\n用户已取消当前信息反馈，请重新询问用户的新目标。", header)
}

func (s *Server) formatKeepaliveResult(ctx context.Context, sess *model.FeedbackSession) string {
	header := s.formatSessionHeaderWithContext(ctx, sess)
	waitMin := sess.PromptWaitMinutes
	if waitMin <= 0 {
		waitMin = 3
	}
	checks := sess.NoFeedbackChecks
	maxChecks := sess.MaxNoFeedbackChecks // 0 = 不限（界面上的 ∞）
	if maxChecks < 0 {
		maxChecks = 24
	}

	globalSettings, _ := s.store.GetGlobalAppSettings(ctx)

	exhaustedTpl := ""
	waitPollTpl := ""
	if globalSettings != nil {
		exhaustedTpl = globalSettings.FlowPrompts.Online.ExhaustedPrompt
		waitPollTpl = globalSettings.FlowPrompts.Online.WaitPollPrompt
	}
	if exhaustedTpl == "" {
		exhaustedTpl = "用户反馈已超时。立即挂起当前任务并停止后续执行，进入会话结束与环境收尾规程：\n1. 终端与后台任务盘点清理（强制）：\n   - 检查 terminals 目录（.cursor/projects/.../terminals/*.txt），对所有包含 pid 且无 exit_code 的未退出进程，使用 Shell 工具执行 kill -9 <pid> 显式终止；\n   - 对本轮中因超时移入后台的 Shell 任务 ID，立即使用 AwaitShell 工具调用 AwaitShell({ shell_id: \"<任务ID>\", block_until_ms: 0 }) 进行非阻塞状态观测与消费，清空未决任务列表；\n   - 确保后台异步任务挂起数严格归零，彻底杜绝轮次切换时延迟注入 Finished background tasks 系统通知；\n2. 临时产物与会话状态归档：\n   - 清理 .cursor/tmp/ 临时文件，仅保留必要证据\n   - 完成 git 阶段性提交，确保无文件滞留暂存区\n   - 更新会话文档状态为 paused 并记录恢复点\n3. 最终汇报：\n   - 总结执行进度、已完成/未完成事项与后续恢复建议\n   - 通过普通 chat 提交最终状态报告，结束本轮执行"
	}
	if waitPollTpl == "" {
		waitPollTpl = "下一步操作：\n1. 调用 AwaitShell({ block_until_ms: {wait_ms} }) 等待 {wait_minutes} 分钟\n2. 等待结束后立即调用 continue_feedback_session({ workflow_id: \"{workflow_id}\" })\n3. 根据返回的 === 标记 === 判断下一步\n\n等待期间禁止：chat 正文输出、其他工具调用、阶段整理。\n禁止将本回执或 Agent 生成的文字当作用户反馈。\n所有沟通均通过 RelayMesh MCP 工具。"
	}

	expandVars := func(tpl string) string {
		r := strings.NewReplacer(
			"{wait_minutes}", fmt.Sprintf("%d", waitMin),
			"{wait_ms}", fmt.Sprintf("%d", waitMin*60000),
			"{session_id}", sess.ID,
			"{workflow_id}", sess.WorkflowID,
			"{max_checks}", maxChecksText(maxChecks),
			"{total_hours}", totalHoursText(maxChecks, waitMin),
		)
		return r.Replace(tpl)
	}

	if maxChecks > 0 && checks >= maxChecks {
		return fmt.Sprintf("%s\n=== 反馈超时 ===\n%s", header, expandVars(exhaustedTpl))
	}

	return fmt.Sprintf("%s\n=== 等待回执 ===\n%s%s", header, expandVars(waitPollTpl), closingGraceNote(checks, maxChecks, waitMin))
}

func maxChecksText(maxChecks int) string {
	if maxChecks <= 0 {
		return "不限"
	}
	return fmt.Sprintf("%d", maxChecks)
}

func totalHoursText(maxChecks, waitMin int) string {
	if maxChecks <= 0 {
		return "不限"
	}
	return fmt.Sprintf("%.1f", float64(maxChecks*waitMin)/60.0)
}

// closingGraceNote 是附在每次空回执后的「收尾宽限」说明（#121）：把「何时才算可以结束」和「必须用计时器等待」写死，
// 不依赖用户可编辑的模板，避免模板被改掉后智能体又退回到「发完总结就结束」。
func closingGraceNote(checks, maxChecks, waitMin int) string {
	limit := "不限"
	if maxChecks > 0 {
		limit = fmt.Sprintf("%d", maxChecks)
	}
	return fmt.Sprintf("\n\n【收尾宽限】这是第 %d 轮等待（共 %s 轮；用满即进入超时收尾）。"+
		"用户最后一次发言之后，必须连续用满上限次数的空回执都没有收到新消息，才可以进入收尾；中途一旦收到用户消息，次数清零、继续工作。"+
		"等待只能用计时器工具 AwaitShell({ block_until_ms: %d })，禁止用 shell sleep、禁止输出 chat 正文代替等待；"+
		"计时结束后立刻调用 continue_feedback_session。若用户在 Web 点了「+1 分钟」或正在输入，服务端会自动继续挂着，不会发空回执，那时只管继续等待。",
		checks+1, limit, waitMin*60000)
}

type listSessionsArgs struct {
	Status           string `json:"status"`
	WorkflowID       string `json:"workflow_id"`
	ProjectDirectory string `json:"project_directory"`
	HostName         string `json:"host_name"`
	GroupBy          string `json:"group_by"`
	Limit            int    `json:"limit"`
}

func (s *Server) handleListSessions(ctx context.Context, raw json.RawMessage) (any, error) {
	var args listSessionsArgs
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &args)
	}

	limit := args.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	status := args.Status
	if status == "all" {
		status = ""
	}

	projDir := strings.TrimSpace(args.ProjectDirectory)
	hostName := strings.TrimSpace(args.HostName)
	wfID := strings.TrimSpace(args.WorkflowID)

	credCtx := CredentialFromContext(ctx)
	if hostName == "" && credCtx != nil && credCtx.HostName != "" {
		hostName = strings.TrimSpace(credCtx.HostName)
	}

	// D-165: 双重边界强隔离校验
	// 凡未显式指定特定 workflow_id 的列表查询，必须提供 project_directory，
	// 严禁模型在未提供工作区绝对路径时漫游全库，杜绝泄漏跨项目与跨主机的无关会话。
	if wfID == "" && (projDir == "" || projDir == ".") {
		return nil, store.NewInvalidInputError("project_directory (absolute workspace path) is required when workflow_id is not specified. Provide your current workspace directory (e.g. '/path/to/project') to scope sessions to your project.")
	}

	var sessions []model.FeedbackSession
	if wfID != "" {
		var err error
		sessions, err = s.store.GetSessionsByWorkflow(ctx, wfID, 100)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		sessions, err = s.store.ListFeedbackSessions(ctx, projDir, status, 0)
		if err != nil {
			return nil, err
		}
	}

	var filtered []model.FeedbackSession
	for _, sess := range sessions {
		if wfID != "" && sess.WorkflowID != wfID {
			continue
		}
		if projDir != "" && sess.ProjectDirectory != projDir {
			continue
		}
		if hostName != "" && sess.HostName != "" && sess.HostName != hostName {
			continue
		}
		if status != "" && sess.Status != status {
			continue
		}
		filtered = append(filtered, sess)
	}

	if strings.TrimSpace(args.GroupBy) == "workflow" {
		return s.groupSessionsByWorkflow(filtered, limit), nil
	}

	var result []map[string]any
	for i, sess := range filtered {
		if i >= limit {
			break
		}
		item := map[string]any{
			"session_id":        sess.ID,
			"workflow_id":       sess.WorkflowID,
			"title":             sess.Title,
			"status":            sess.Status,
			"consumed_by_ai":    sess.ConsumedByAI,
			"created_at":        sess.CreatedAt,
			"updated_at":        sess.UpdatedAt,
			"host_name":         sess.HostName,
			"project_directory": sess.ProjectDirectory,
		}
		addAnchorFields(item, &sess)
		addReplyTimeFields(item, &sess)
		addKindField(item, &sess)
		result = append(result, item)
	}

	return map[string]any{
		"total":    len(result),
		"sessions": result,
	}, nil
}

// addReplyTimeFields 把「用户何时回复」与「智能体何时取走」告诉智能体：updated_at 会在取走时被刷新，
// 单看它分不清用户是什么时候说的话（历史会话没有这两列，不输出）。
func addReplyTimeFields(item map[string]any, sess *model.FeedbackSession) {
	if sess.RespondedAt != nil {
		item["responded_at"] = *sess.RespondedAt
	}
	if sess.ConsumedAt != nil {
		item["consumed_at"] = *sess.ConsumedAt
	}
}

func (s *Server) groupSessionsByWorkflow(sessions []model.FeedbackSession, limit int) map[string]any {
	type wfInfo struct {
		WorkflowID       string    `json:"workflow_id"`
		Title            string    `json:"title"`
		HostName         string    `json:"host_name"`
		ProjectDirectory string    `json:"project_directory"`
		SessionCount     int       `json:"session_count"`
		LastActiveAt     time.Time `json:"last_active_at"`
		LatestStatus     string    `json:"latest_status"`
		HasPending       bool      `json:"has_pending"`
	}

	wfMap := make(map[string]*wfInfo)
	var wfOrder []string

	for _, sess := range sessions {
		if sess.Kind == model.FeedbackKindNotice {
			continue // 进度通知不是「轮」
		}
		key := sess.WorkflowID
		if key == "" {
			key = sess.ID
		}
		wf, exists := wfMap[key]
		if !exists {
			wf = &wfInfo{
				WorkflowID:       key,
				Title:            sess.Title,
				HostName:         sess.HostName,
				ProjectDirectory: sess.ProjectDirectory,
				LatestStatus:     sess.Status,
				LastActiveAt:     sess.UpdatedAt,
			}
			wfMap[key] = wf
			wfOrder = append(wfOrder, key)
		}
		wf.SessionCount++
		if sess.UpdatedAt.After(wf.LastActiveAt) {
			wf.LastActiveAt = sess.UpdatedAt
			wf.LatestStatus = sess.Status
		}
		if sess.Status == "pending" {
			wf.HasPending = true
		}
		if wf.Title == "" && sess.Title != "" {
			wf.Title = sess.Title
		}
	}

	var workflows []map[string]any
	for _, key := range wfOrder {
		if len(workflows) >= limit {
			break
		}
		wf := wfMap[key]
		workflows = append(workflows, map[string]any{
			"workflow_id":       wf.WorkflowID,
			"title":             wf.Title,
			"host_name":         wf.HostName,
			"project_directory": wf.ProjectDirectory,
			"session_count":     wf.SessionCount,
			"last_active_at":    wf.LastActiveAt,
			"latest_status":     wf.LatestStatus,
			"has_pending":       wf.HasPending,
		})
	}

	return map[string]any{
		"total":     len(workflows),
		"workflows": workflows,
	}
}

// handleGetSessionHistory 读一个工作流的历史（workflow_id），或只读其中一条会话的全文（只给 session_id）。
// 工作流历史按「轮数 + 字符预算」从新往旧列，列不下的给游标翻页；详见 session_history.go（#303）。
func (s *Server) handleGetSessionHistory(ctx context.Context, raw json.RawMessage) (any, error) {
	var args getSessionHistoryArgs
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &args)
	}

	workflowID := strings.TrimSpace(args.WorkflowID)
	sessionID := strings.TrimSpace(args.SessionID)

	if workflowID == "" && sessionID == "" {
		return nil, store.NewInvalidInputError("workflow_id or session_id is required. To read conversation history, provide the specific workflow_id (or session_id).")
	}

	// 只给 session_id：点名读这一条，默认给全文；给了 workflow_id 就按工作流读（与旧版一致，此时 session_id 不起作用）。
	single := workflowID == ""
	p := parseHistoryParams(args, single)
	kindFilter, kindErr := parseHistoryKind(args.Kind) // 写错的 kind 一律报错；只读单条时它不起作用
	if kindErr != nil {
		return nil, kindErr
	}
	if !single {
		p.Filter = kindFilter
	}

	var one *model.FeedbackSession
	if single {
		sess, err := s.store.GetFeedbackSession(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		one = sess
		workflowID = sess.WorkflowID
	}

	// 用户追加有自己的预算（最多三分之一），剩下的才是汇报轮次的。
	appended := s.appendedMessagesForHistory(ctx, workflowID, p.Appended, p.MaxChars/historyAppendedBudgetDiv)
	budget := p.MaxChars - appended.Chars

	var (
		matched []map[string]any
		rounds  int
		notices int
		page    *historyPage
	)
	if single {
		item := sessionHistoryItem(one)
		page = &historyPage{}
		if historyRoundChars(one) > budget {
			fitRoundItem(item, one, budget)
			page.Truncated = 1
		}
		matched = []map[string]any{item}
		if one.Kind == model.FeedbackKindNotice {
			notices = 1
		} else {
			rounds = 1
		}
	} else {
		var err error
		page, err = s.readWorkflowHistory(ctx, workflowID, p, budget)
		if err != nil {
			return nil, err
		}
		matched, rounds, notices = page.Items, page.Rounds, page.Notices
	}

	// rounds 只数真正的汇报轮次；异步模式下发布的进度通知（kind: notice）单独计数，没有通知时不出现。
	result := map[string]any{
		"workflow_id": workflowID,
		"rounds":      rounds,
		"history":     matched,
	}
	if notices > 0 {
		result["notices"] = notices
	}
	if page.NextBefore != "" {
		if p.Filter != store.SessionsNotices {
			result["omitted_rounds"] = page.OmittedRounds
		}
		if p.Filter != store.SessionsRounds {
			result["omitted_notices"] = page.OmittedNotices
		}
		result["next_before"] = page.NextBefore
	}
	if page.NoticesOmitted > 0 {
		result["notices_omitted"] = page.NoticesOmitted
	}
	if note := historyNote(page, p); note != "" {
		result["history_note"] = note
	}
	if len(appended.Items) > 0 {
		result["appended_messages"] = appended.Items
		result["appended_messages_note"] = "用户在你工作期间追加的消息（只读列表）。经 hook / 回执提示行 / inbox 读到的追加不会出现在 history 的轮次里，所以单独列在这里；" +
			"state 为 queued 的是你还没读到的——请调用 workflow_context 的 inbox 读取并确认，不要只看这个列表。有图片时用 image_session_id 调 get_session_image 取图。" +
			"text_truncated 的或这里没列出的更早的追加，已读过的可以用 workflow_context(action: \"inbox_get\", id: <追加编号>) 打开全文（只读，不改状态），也可以用 search（kinds: [\"message\"]）按内容找。"
	}
	if appended.Omitted > 0 && len(appended.Items) > 0 {
		result["appended_omitted"] = appended.Omitted
		result["appended_omitted_note"] = fmt.Sprintf("还有 %d 条更早的追加没有列出（只列最近的 %d 条、且追加部分最多占字符预算的三分之一；调大 appended 可以多看，text_truncated: true 的是只给了开头一部分的长追加）。更早的、或被截断的已读追加，用 workflow_context(action: \"inbox_get\", id: <追加编号>) 打开全文，或用 search（kinds: [\"message\"]）按内容找；未读的追加不受影响，仍用 workflow_context 的 inbox 读取。",
			appended.Omitted, len(appended.Items))
	}
	// 撤回记录（#199）：你读过或被提醒过的追加后来被撤回了，只留编号与时间（不含正文），免得上下文压缩之后又按它行动。
	if workflowID != "" {
		if events, err := s.store.ListRetractionEvents(ctx, workflowID); err == nil && len(events) > 0 {
			result["appended_retractions"] = events
			result["appended_retractions_note"] = "用户撤回了这些你读过或被提醒过的追加（只读列表，只有编号与时间，没有正文）：请忽略它们，不要再按它们行动。read 为 false 的表示你只被提醒过、没有读到全文。"
		}
	}
	// 相关线索（#303 D）：工作流里最近一条用户消息上已经算好的线索。它不是历史的一部分，而是「接下来可能要看」的指向，
	// 上下文被压缩之后重读历史时最有用；只在按工作流读历史时给（点名读单条会话时不给），没算好或没有权限看的就没有这个字段。
	if !single && workflowID != "" {
		if uh, err := s.store.LatestUserHints(ctx, workflowID); err == nil && uh != nil {
			if block := s.hintsBlock(ctx, hintDelivery{WorkflowID: workflowID, Hints: uh.Hints, HintsAt: uh.HintsAt}); block != "" {
				result["related_hints"] = block
			}
		}
	}
	return result, nil
}

type getSessionImageArgs struct {
	SessionID  string `json:"session_id"`
	ImageIndex int    `json:"image_index"`
	OutputMode string `json:"output_mode"`
}

func (s *Server) handleGetSessionImage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args getSessionImageArgs
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &args)
	}

	sessionID := strings.TrimSpace(args.SessionID)
	if sessionID == "" {
		return nil, store.NewInvalidInputError("session_id is required")
	}

	var sess *model.FeedbackSession
	if queuedID, isInbox := store.ParseInboxSessionID(sessionID); isInbox {
		// 追加指令收件箱里的图片：inbox-<编号> 当作「会话编号」寻址（见 inbox.go）。
		q, err := s.store.GetQueuedFeedback(ctx, queuedID)
		if err != nil {
			return nil, err
		}
		if q == nil {
			return nil, store.NewNotFoundError(fmt.Sprintf("inbox message %d not found", queuedID))
		}
		sess = &model.FeedbackSession{ID: sessionID, ProjectDirectory: q.ProjectDirectory, Images: q.Images}
	} else {
		found, err := s.store.GetFeedbackSession(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if found == nil {
			return nil, store.NewNotFoundError(fmt.Sprintf("session %s not found", sessionID))
		}
		sess = found
	}

	if len(sess.Images) == 0 {
		return nil, store.NewNotFoundError(fmt.Sprintf("session %s contains no attached images", sessionID))
	}

	if args.ImageIndex < 0 || args.ImageIndex >= len(sess.Images) {
		return nil, store.NewInvalidInputError(fmt.Sprintf("image_index %d out of bounds (session has %d images, valid index: 0..%d)", args.ImageIndex, len(sess.Images), len(sess.Images)-1))
	}

	targetImg := sess.Images[args.ImageIndex]
	rawBase64 := strings.TrimSpace(targetImg.Data)
	if commaIdx := strings.Index(rawBase64, ","); commaIdx != -1 {
		rawBase64 = rawBase64[commaIdx+1:]
	}

	ext := strings.ToLower(strings.TrimSpace(targetImg.Format))
	if ext == "" {
		ext = "png"
	}
	mimeType := "image/png"
	switch ext {
	case "jpg", "jpeg":
		mimeType = "image/jpeg"
	case "png":
		mimeType = "image/png"
	case "webp":
		mimeType = "image/webp"
	case "gif":
		mimeType = "image/gif"
	case "svg":
		mimeType = "image/svg+xml"
	}

	imgName := targetImg.Name
	if imgName == "" {
		imgName = fmt.Sprintf("image_%d.%s", args.ImageIndex+1, ext)
	}

	outputMode := strings.ToLower(strings.TrimSpace(args.OutputMode))
	if outputMode == "base64" {
		decoded, _ := base64.StdEncoding.DecodeString(rawBase64)
		if len(decoded) == 0 {
			decoded, _ = base64.RawStdEncoding.DecodeString(rawBase64)
		}

		return map[string]any{
			"session_id":  sess.ID,
			"image_index": args.ImageIndex,
			"name":        imgName,
			"format":      ext,
			"mime_type":   mimeType,
			"size_bytes":  len(decoded),
			"base64_data": rawBase64,
		}, nil
	}

	// 默认原生视觉模式: 返回 MCP 标准 ImageContent
	return toolCallResult{
		Content: []mcpContentItem{
			{
				Type: "text",
				Text: fmt.Sprintf("=== 会话附件图片 #%d (%s) ===\n会话ID: %s\n文件名: %s\n格式: %s", args.ImageIndex+1, imgName, sess.ID, imgName, mimeType),
			},
			{
				Type:     "image",
				Data:     rawBase64,
				MIMEType: mimeType,
			},
		},
		IsError: false,
	}, nil
}
