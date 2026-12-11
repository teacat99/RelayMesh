package mcp

import (
	"context"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/capsule"
)

// capsuleHeaderLine 是恢复胶囊的主动提醒行（#348）：该保存新胶囊时，回执头里多出一行 `capsule: …`，
// 点明为什么现在该存、怎么存；保存之后（胶囊比提醒新）本提示自动消失。
//
// 取舍：
//   - 没到点、被静默、该渠道关了、还在冷却里——都返回空串，回执逐字节不变（金样 sync_receipts.golden 守着）；
//   - 软失败：读偏好、算事实出任何错都当作没有——提醒是锦上添花，不能让它拖累或拦住一次回执；
//   - 只在真的要出声时才记「已提醒智能体」（MarkAgent）：冷却从这一刻起算，这条回执要是没被读到，
//     顶多等一个冷却周期（默认 30 分钟）再提醒一次，不会永远丢；
//   - 与 `checkpoint:` 行（最近胶囊的摘要）不同，它不看工作流是否开过异步：用户在设置里按全局默认（默认开）
//     或按工作流打开 / 关闭，智能体渠道关掉后同步与异步会话都不再有这一行。
func (s *Server) capsuleHeaderLine(ctx context.Context, workflowID string, now time.Time) string {
	wf := strings.TrimSpace(workflowID)
	if wf == "" || s.store == nil {
		return ""
	}
	prefs, err := s.store.GetNotifyPrefs(ctx)
	if err != nil {
		return ""
	}
	cfg := prefs.CapsuleFor(wf)
	if !cfg.Enabled || !cfg.AgentOn {
		return "" // 总开关或智能体渠道关着：连事实都不用算
	}
	facts, err := s.store.CapsuleFacts(ctx, wf)
	if err != nil {
		return ""
	}
	tracker := s.store.CapsuleTracker()
	d := capsule.Decide(cfg, facts, tracker.Get(wf), now)
	if !d.Agent {
		return ""
	}
	tracker.MarkAgent(wf, now)
	return capsule.Line(capsule.AgentText(facts, d, now))
}
