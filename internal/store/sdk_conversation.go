package store

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// SDK 引擎的对话记忆（#396，用户 #20712）。
//
// AgentLink（agent_link.go）记的是「编辑器 / CLI 里的智能体最近汇报的对话」：编号来自 hook，各种引擎混在一起，最后汇报的赢。
// 而 SDK 只认自己建的对话——把编辑器的对话交给它 --resume，得到的只会是 not_found（预设选了「新会话 · 记下编号」却报
// 「找不到要续接的 SDK 会话」就是这么来的）。所以 SDK 引擎另有一份记忆：只记 Hub 发起的 SDK 运行从输出的 init 事件里学到的对话，
// 预设运行的「新会话 · 记下编号」与「指定会话（没固定编号）」都只看它，不看 hook 汇报的对话。
//
// 与 AgentLink 一样落在 system_settings（Hub 重启后仍在），键按工作流编号的哈希取（工作流编号可能很长，键最长 64）；
// 一个工作流只记一个对话，后一次覆盖前一次。

const sdkConvKeyPrefix = "sdk_conv:"

func sdkConvKey(workflowID string) string {
	sum := sha1.Sum([]byte(workflowID))
	return sdkConvKeyPrefix + hex.EncodeToString(sum[:8])
}

type sdkConvDoc struct {
	WorkflowID     string `json:"workflow_id"`
	ConversationID string `json:"conversation_id"`
}

func (d sdkConvDoc) raw() (string, bool) {
	b, err := json.Marshal(d)
	return string(b), err == nil
}

// RecordSDKConversation 记下 SDK 运行为这个工作流学到的对话编号。工作流为空、编号格式不对（形状与 hook 汇报的一样：
// 字母数字、下划线、连字符，最长 64 位）就不记，返回 false。
func (s *Store) RecordSDKConversation(ctx context.Context, workflowID, conv string, at time.Time) bool {
	workflowID, conv = strings.TrimSpace(workflowID), strings.TrimSpace(conv)
	if workflowID == "" || !agentConvRe.MatchString(conv) {
		return false
	}
	raw, ok := sdkConvDoc{WorkflowID: workflowID, ConversationID: conv}.raw()
	if !ok {
		return false
	}
	return s.db.WithContext(ctx).Save(&model.SystemSetting{Key: sdkConvKey(workflowID), Value: raw, UpdatedAt: at}).Error == nil
}

// SDKConversationOf 返回这个工作流记着的 SDK 对话编号；没有（或库暂时读不了）就是空串。
func (s *Store) SDKConversationOf(ctx context.Context, workflowID string) string {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return ""
	}
	var rec model.SystemSetting
	if err := s.db.WithContext(ctx).Where("key = ?", sdkConvKey(workflowID)).First(&rec).Error; err != nil {
		return ""
	}
	var doc sdkConvDoc
	if json.Unmarshal([]byte(rec.Value), &doc) != nil || doc.WorkflowID != workflowID || !agentConvRe.MatchString(doc.ConversationID) {
		return ""
	}
	return doc.ConversationID
}

// ForgetSDKConversation 忘掉这个工作流记着的 SDK 对话——但只在它正好是 conv 时才忘（比较并删除，一条语句完成）：
// 运行失败到记录结果之间，别的运行可能已经学到了新的对话，不能把新的也删了。删掉了返回 true。
func (s *Store) ForgetSDKConversation(ctx context.Context, workflowID, conv string) bool {
	workflowID, conv = strings.TrimSpace(workflowID), strings.TrimSpace(conv)
	if workflowID == "" || conv == "" {
		return false
	}
	raw, ok := sdkConvDoc{WorkflowID: workflowID, ConversationID: conv}.raw()
	if !ok {
		return false
	}
	res := s.db.WithContext(ctx).Where("key = ? AND value = ?", sdkConvKey(workflowID), raw).Delete(&model.SystemSetting{})
	return res.Error == nil && res.RowsAffected > 0
}
