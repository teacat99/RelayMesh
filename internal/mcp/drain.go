package mcp

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 排空（#307）：Hub 要退出（热更新 / 重启 / 停机）时，正挂在 interactive_feedback / continue_feedback_session 里的等待
// 一次最长挂 120 秒（可配置得更久），等不到它们自然收尾。以前的做法是 http.Server.Shutdown 等 5 秒后强行断开，
// 智能体那头看到的是传输错误（fetch failed / 连接被重置），而不是一份「请稍后再来」的回执，还要靠它自己猜出了什么事。
//
// 现在退出的第一步是「排空」：打开排空闸，所有正挂着的等待立刻醒来，各自返回一份带着重启说明的等待回执
// （=== 等待回执 ===：等 20 秒再 continue_feedback_session），回执写完才继续关闭监听；排空开始之后才进来的等待同样直接拿到这份回执。
// 会话与用户的回复都在库里，不会因为重启丢；醒来的那一刻如果用户的回复刚好到了，交付的是回复，不是回执。
//
// 范围：只管反馈类的长轮询（waitForFeedback，唯一会挂很久的 MCP 调用）。终端类调用的 wait_seconds（默认 30、最长 120 秒）不在这里。
// stdio 模式的主进程另有「3 秒后断开、让转发进程接管」的设计（run_stdio.go），也不经过这里。

const (
	// DefaultDrainWait 是退出时等挂着的等待写完回执的上限；回执只要读一次库、写一个响应，通常几十毫秒就够。
	DefaultDrainWait = 2 * time.Second

	// drainRetryWait 是回执里让智能体先等多久再 continue_feedback_session：重启一般几秒内完成，多留一些余量。
	drainRetryWait = 20 * time.Second
	// drainRetryPoll / drainMaxRetries：continue 仍连不上（服务还没起来）时的重试间隔与次数。
	drainRetryPoll  = 10 * time.Second
	drainMaxRetries = 6
)

// drainGate 是一道只会打开一次的「排空闸」。零值可用。
type drainGate struct {
	mu    sync.Mutex
	ch    chan struct{}
	begun bool
}

func (g *drainGate) chanLocked() chan struct{} {
	if g.ch == nil {
		g.ch = make(chan struct{})
	}
	return g.ch
}

// done 返回在排空开始时关闭的通道。
func (g *drainGate) done() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.chanLocked()
}

// begin 打开闸；返回 true 表示这次调用是打开它的那一次。
func (g *drainGate) begin() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	ch := g.chanLocked()
	if g.begun {
		return false
	}
	g.begun = true
	close(ch)
	return true
}

func (g *drainGate) active() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.begun
}

// BeginDrain 开始排空：此后每一个挂着的反馈等待立刻醒来并返回重启回执，新来的等待也直接得到回执。幂等；
// 返回 true 表示这次调用打开了闸。
func (s *Server) BeginDrain() bool { return s.drain.begin() }

// Draining 报告排空是否已经开始。
func (s *Server) Draining() bool { return s.drain.active() }

// HeldWaits 返回此刻挂着的反馈等待个数（interactive_feedback / continue_feedback_session 里的长轮询）。
func (s *Server) HeldWaits() int {
	s.waitersMu.Lock()
	defer s.waitersMu.Unlock()
	n := 0
	for _, list := range s.waiters {
		n += len(list)
	}
	return n
}

// DrainReport 是一次排空的结果。
type DrainReport struct {
	// Held 是开始排空时挂着的等待个数。
	Held int
	// Left 是等到上限仍没收尾的个数（0 = 全部已经写完回执）。
	Left int
	// Waited 是从开始排空到全部收尾（或放弃等待）用了多久。
	Waited time.Duration
}

// Drain 打开排空闸，再最多等 maxWait（同时受 ctx 约束）让挂着的等待各自写完回执返回。
// 返回时即使还有没收尾的也不再等：交给后面的 http.Server.Shutdown / 强制关闭处理。可重复调用。
func (s *Server) Drain(ctx context.Context, maxWait time.Duration) DrainReport {
	start := time.Now()
	rep := DrainReport{Held: s.HeldWaits()}
	s.drain.begin()

	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if rep.Left = s.HeldWaits(); rep.Left == 0 {
			break
		}
		select {
		case <-ctx.Done():
			rep.Waited = time.Since(start)
			return rep
		case <-timer.C:
			rep.Waited = time.Since(start)
			return rep
		case <-tick.C:
		}
	}
	rep.Waited = time.Since(start)
	return rep
}

// drainOutcome 是排空叫醒（或排空期间才到达的）一个等待之后的收场：先再看一眼库——用户的回复 / 取消若刚好到了，
// 交付的是它们（delivered = true），回执只发给「确实什么都没等到」的会话。
// refundSec > 0 表示这次挂起是 continue_feedback_session 发起的，它在挂起前已经记了一次空等（次数 +1、时长累加）：
// 这一轮被排空提前结束、用户没有来得及发言，要把这次记账退掉，免得一次重启白白用掉一次收尾宽限。
func (s *Server) drainOutcome(ctx context.Context, sessionID string, refundSec int) (result string, delivered bool, err error) {
	sess, err := s.store.GetFeedbackSession(ctx, sessionID)
	if err != nil {
		return "", false, err
	}
	switch sess.Status {
	case "completed":
		s.markConsumedAndBroadcast(ctx, sess)
		return s.formatFeedbackResultWithCtx(ctx, sess), true, nil
	case "cancelled":
		return s.formatCancelledResultWithCtx(ctx, sess), true, nil
	}
	if refundSec > 0 {
		// 退账失败不影响回执：最坏是这一轮多记了一次空等，不值得让智能体拿到一个错误。
		if rerr := s.store.RefundKeepaliveFeedbackSession(ctx, sessionID, refundSec); rerr == nil {
			if cur, gerr := s.store.GetFeedbackSession(ctx, sessionID); gerr == nil {
				sess = cur
			}
		}
	}
	return s.formatDrainResult(ctx, sess), false, nil
}

// formatDrainResult 拼排空回执。标记仍是 === 等待回执 ===，智能体按既有约定「计时器等待 → continue_feedback_session」即可；
// 正文不依赖用户可编辑的提示词模板（与 closingGraceNote 同理）：模板里的等待时长是「分钟」，这里要的是 20 秒。
func (s *Server) formatDrainResult(ctx context.Context, sess *model.FeedbackSession) string {
	header := s.formatSessionHeaderWithContext(ctx, sess)
	return fmt.Sprintf("%s\n=== 等待回执 ===\n%s", header, drainReceiptBody(sess))
}

func drainReceiptBody(sess *model.FeedbackSession) string {
	target := fmt.Sprintf(`session_id: "%s"`, sess.ID)
	if wf := strings.TrimSpace(sess.WorkflowID); wf != "" {
		target = fmt.Sprintf(`workflow_id: "%s"`, wf)
	}
	return fmt.Sprintf("【服务更新】RelayMesh 正在更新 / 重启，这一轮等待被服务端提前结束：这不是空回执，也不是出错。"+
		"会话与用户的回复都已保存在库里，不会丢；这一轮不计入「收尾宽限」的轮数，不要因为收到它就进入收尾。\n\n"+
		"下一步操作：\n"+
		"1. 调用 AwaitShell({ block_until_ms: %d }) 等待 %d 秒（给服务重启留时间）\n"+
		"2. 等待结束后立即调用 continue_feedback_session({ %s })\n"+
		"3. 如果这次调用报连接失败 / 超时（服务还没起来），再 AwaitShell({ block_until_ms: %d }) 等 %d 秒后重试，最多重试 %d 次，仍然失败再向用户说明\n"+
		"4. 根据返回的 === 标记 === 判断下一步\n\n"+
		"等待期间禁止：chat 正文输出、其他工具调用、阶段整理。禁止用 shell sleep 代替 AwaitShell。"+
		"禁止将本回执或 Agent 生成的文字当作用户反馈。所有沟通均通过 RelayMesh MCP 工具。",
		drainRetryWait.Milliseconds(), int(drainRetryWait/time.Second), target,
		drainRetryPoll.Milliseconds(), int(drainRetryPoll/time.Second), drainMaxRetries)
}
