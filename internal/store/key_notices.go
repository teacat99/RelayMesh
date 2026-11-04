package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「重点」级进度通知（#275）的存储侧。
//
// 重点通知就是 kind = notice 且 notice_level = key 的会话行：智能体用 interactive_feedback(wait:false, level:"key") 发布，
// 网页上要用户滑动确认「已收到」（acked_at）。确认只是网页侧的记录——
//   - 不进收件箱、不唤醒任何等待者、不改变回复窗口与收尾门：智能体对确认一无所知，也不该依赖它；
//   - 不改 updated_at：确认不是内容变化，不该顶替侧栏的「最近活动」排序；
//   - 幂等：重复确认原样返回，不改写第一次确认的时间。
//
// 库里不写 normal：没有强调的通知 notice_level 是空串，旧会话与旧版本保持原样。

// unackedKeyNoticeSQL 是「还没确认的重点通知」的行条件：归档的会话不算（归档的工作流不该再催用户确认）。
const unackedKeyNoticeSQL = "kind = '" + model.FeedbackKindNotice + "' AND notice_level = '" + model.FeedbackNoticeLevelKey + "' AND acked_at IS NULL AND status <> 'archived'"

// AckKeyNotice 记下用户在网页上确认了一条重点通知；返回确认之后的会话行，以及这一次是不是真的改了（false = 之前已经确认过）。
//
// 只对 kind = notice 且 notice_level = key 的行有效，其余返回 InvalidInput（那条消息没有什么可确认的）；会话不存在返回 NotFound。
func (s *Store) AckKeyNotice(ctx context.Context, sessionID string, at time.Time) (*model.FeedbackSession, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	var out model.FeedbackSession
	changed := false
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("id = ?", sessionID).First(&out).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return NewNotFoundError(fmt.Sprintf("session %q not found", sessionID))
			}
			return err
		}
		if out.Kind != model.FeedbackKindNotice || out.NoticeLevel != model.FeedbackNoticeLevelKey {
			return NewInvalidInputError(fmt.Sprintf("session %q 不是重点通知，没有什么可确认的", sessionID))
		}
		if out.AckedAt != nil {
			return nil // 幂等：保留第一次确认的时间
		}
		// UpdateColumn 不碰 updated_at；再带上 acked_at IS NULL，保证并发的两次确认只有一次生效、时间不被改写。
		res := tx.Model(&model.FeedbackSession{}).
			Where("id = ? AND acked_at IS NULL", sessionID).
			UpdateColumn("acked_at", at)
		if res.Error != nil {
			return res.Error
		}
		changed = res.RowsAffected > 0
		return tx.Where("id = ?", sessionID).First(&out).Error
	})
	if err != nil {
		return nil, false, err
	}
	return &out, changed, nil
}

// CountUnackedKeyNoticesByWorkflow 按工作流统计还没确认的重点通知条数（不含已归档的会话）；没有的工作流不出现在结果里。
// 侧栏会话卡的「重点」徽标要的是整个工作流的总数，而不是列表窗口里恰好带出的行数。
func (s *Store) CountUnackedKeyNoticesByWorkflow(ctx context.Context, workflowIDs []string) (map[string]int, error) {
	out := make(map[string]int)
	// 分批：SQLite 的绑定参数个数有上限（与 CountFeedbackSessionsByWorkflow 同一做法）。
	const batch = 400
	for start := 0; start < len(workflowIDs); start += batch {
		end := start + batch
		if end > len(workflowIDs) {
			end = len(workflowIDs)
		}
		var rows []struct {
			WorkflowID string
			N          int64
		}
		err := s.db.WithContext(ctx).Model(&model.FeedbackSession{}).
			Select("workflow_id AS workflow_id, COUNT(*) AS n").
			Where("workflow_id IN ? AND "+unackedKeyNoticeSQL, workflowIDs[start:end]).
			Group("workflow_id").Scan(&rows).Error
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.WorkflowID] = int(r.N)
		}
	}
	return out, nil
}

// CountUnackedKeyNotices 是单个工作流的 CountUnackedKeyNoticesByWorkflow：事件载荷与单条会话接口顺带给出。
func (s *Store) CountUnackedKeyNotices(ctx context.Context, workflowID string) (int, error) {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return 0, nil
	}
	m, err := s.CountUnackedKeyNoticesByWorkflow(ctx, []string{workflowID})
	if err != nil {
		return 0, err
	}
	return m[workflowID], nil
}
