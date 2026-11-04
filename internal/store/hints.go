package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 相关线索（#303 D，Q191 a）的落库与读取。
//
// 线索挂在「用户的消息」上：用户直接回复一轮汇报，挂在那一轮会话的 reply_hints；用户在智能体工作期间追加的消息，
// 挂在这条追加（queued_feedbacks.hints），之后被并进某一轮「秒回」时再带进那一轮的 reply_hints（见 inbox.go consumeInboxTx）。
// 这里只写 / 读线索本身，不改动消息的任何其它列：用 UpdateColumns 只动线索两列、不刷新 updated_at，
// 所以不会影响会话排序、列表刷新或「谁最近更新」之类的判断。线索晚到也照写——网页要如实显示「读取时还没算好」。

func laterOf(a *time.Time, b time.Time) time.Time {
	if a != nil && a.After(b) {
		return *a
	}
	return b
}

// SetQueuedFeedbackHints 把算好的线索并入一条追加（同一条只留相似度高的那份，至多 MaxHintsMax 条）。
// 追加已经不在了（被清理）或已被撤回：线索无处可挂，静默返回。追加若已被并进某一轮的「秒回」（origin_ref = s:<会话编号>），
// 同时并入那一轮的回复线索——网页上看到的是那一轮的气泡。
func (s *Store) SetQueuedFeedbackHints(ctx context.Context, queuedID uint, hints model.Hints, at time.Time) error {
	if len(hints) == 0 || queuedID == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		var q model.QueuedFeedback
		if err := tx.Select("id", "status", "origin_ref", "hints", "hints_at").Where("id = ?", queuedID).First(&q).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if q.Status == "revoked" {
			return nil
		}
		merged := model.MergeHints(MaxHintsMax, q.Hints, hints)
		if err := tx.Model(&model.QueuedFeedback{}).Where("id = ?", queuedID).
			UpdateColumns(map[string]any{"hints": merged, "hints_at": laterOf(q.HintsAt, at)}).Error; err != nil {
			return err
		}
		if sid := strings.TrimPrefix(q.OriginRef, "s:"); sid != q.OriginRef && sid != "" {
			return setSessionReplyHintsTx(tx, sid, hints, at)
		}
		return nil
	})
}

// SetSessionReplyHints 把算好的线索并入一轮会话的用户回复。这一轮没有回复（还在等用户答 / 回复被撤回了）或已经不在：静默返回。
func (s *Store) SetSessionReplyHints(ctx context.Context, sessionID string, hints model.Hints, at time.Time) error {
	if len(hints) == 0 || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return s.WithTx(ctx, func(tx *gorm.DB) error { return setSessionReplyHintsTx(tx, sessionID, hints, at) })
}

func setSessionReplyHintsTx(tx *gorm.DB, sessionID string, hints model.Hints, at time.Time) error {
	var sess model.FeedbackSession
	if err := tx.Select("id", "status", "response_text", "reply_hints", "reply_hints_at").Where("id = ?", sessionID).First(&sess).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	// 还在等用户回复（含回复被撤回后回到待回复），或回复里没有文字：没有可挂线索的消息。
	if sess.Status == "pending" || strings.TrimSpace(sess.ResponseText) == "" {
		return nil
	}
	merged := model.MergeHints(MaxHintsMax, sess.ReplyHints, hints)
	return tx.Model(&model.FeedbackSession{}).Where("id = ?", sessionID).
		UpdateColumns(map[string]any{"reply_hints": merged, "reply_hints_at": laterOf(sess.ReplyHintsAt, at)}).Error
}

// UserHints 是一条用户消息上的线索，连同它是什么时候发出的。
type UserHints struct {
	Hints   model.Hints
	HintsAt *time.Time
	// MessageAt 是这条消息发出的时间（回复取 responded_at，没有就取会话创建时间；追加取创建时间）。
	MessageAt time.Time
}

// LatestUserHints 返回工作流里「最近一条用户消息」上的线索：在最近一轮有文字回复的会话与最近一条没被撤回的追加里，取发出得更晚的那条
// （同时则取会话——被并进秒回的追加线索已经并在那一轮上）。最近一条消息没有线索就返回 nil，不会退回去拿更早的消息的线索：
// 线索只对应「那条消息」，拿旧消息的线索来配新消息是误导。get_session_history 的末尾用它给智能体一个「接下来可能要看」的指向。
func (s *Store) LatestUserHints(ctx context.Context, workflowID string) (*UserHints, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil, nil
	}
	db := s.db.WithContext(ctx)

	var sess model.FeedbackSession
	sessErr := db.Select("id", "created_at", "responded_at", "reply_hints", "reply_hints_at").
		Where("workflow_id = ? AND status <> 'pending' AND response_text <> ''", wf).
		Order("COALESCE(responded_at, created_at) DESC, created_at DESC").Limit(1).Take(&sess).Error
	if sessErr != nil && !errors.Is(sessErr, gorm.ErrRecordNotFound) {
		return nil, sessErr
	}
	hasSess := sessErr == nil

	var q model.QueuedFeedback
	qErr := db.Select("id", "created_at", "hints", "hints_at").
		Where("workflow_id = ? AND status <> 'revoked' AND (kind IS NULL OR kind = '' OR kind = 'append') AND response_text <> ''", wf).
		Order("created_at DESC, id DESC").Limit(1).Take(&q).Error
	if qErr != nil && !errors.Is(qErr, gorm.ErrRecordNotFound) {
		return nil, qErr
	}
	hasQ := qErr == nil

	sessAt := sess.CreatedAt
	if sess.RespondedAt != nil {
		sessAt = *sess.RespondedAt
	}
	switch {
	case hasSess && (!hasQ || !q.CreatedAt.After(sessAt)):
		if len(sess.ReplyHints) == 0 {
			return nil, nil
		}
		return &UserHints{Hints: sess.ReplyHints, HintsAt: sess.ReplyHintsAt, MessageAt: sessAt}, nil
	case hasQ:
		if len(q.Hints) == 0 {
			return nil, nil
		}
		return &UserHints{Hints: q.Hints, HintsAt: q.HintsAt, MessageAt: q.CreatedAt}, nil
	}
	return nil, nil
}
