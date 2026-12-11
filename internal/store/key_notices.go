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
// 网页上要用户滑动确认「已收到」（acked_at）。确认是一条「静默回执」（#377，D-568）——
//   - 不进收件箱、不计未读、不唤醒任何等待者、不改变回复窗口与收尾门：智能体不该依赖它，更不能把它当作批准或回复；
//   - 智能体只在异步会话的下一次回执（回执头 / 收件箱 / chat read）里被告知一次（ack: 行），「已告知」记在 ack_told_at 上，
//     见本文件下半部分的 ClaimKeyNoticeAcks；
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

// ---------- 确认回执：告知智能体一次（#377）----------

// KeyAckTellWindow 是确认的「新鲜期」：用户确认之后过了这么久智能体还没来取，就不再告知了——
// 一天前的确认不是消息，翻出来只会让智能体困惑。升级之前就已确认的存量行（ack_told_at 为空）同样被它挡在外面，
// 所以升级不需要对旧库做数据回填。
const KeyAckTellWindow = 24 * time.Hour

// keyAckClaimMax 是一次最多认领的确认条数：每个工作流每小时最多发 3 条重点通知，新鲜期内至多 72 条，这里留足余量。
// 超过的留给下一次认领（不会丢，也不会重复）。
const keyAckClaimMax = 200

// untoldKeyAckSQL 是「用户已确认、智能体还没被告知」的行条件。
// 它与部分索引 idx_fs_key_ack_untold（read_indexes.go）的条件逐字一致：SQLite 只有在查询里出现同样的字面条件时才会选部分索引。
const untoldKeyAckSQL = "kind = '" + model.FeedbackKindNotice + "' AND notice_level = '" + model.FeedbackNoticeLevelKey + "' AND acked_at IS NOT NULL AND ack_told_at IS NULL"

// HasUntoldKeyNoticeAcks 报告这个工作流有没有新鲜的、还没告知智能体的确认。
//
// 异步会话的每条回执都要问一遍这个问题，而答案几乎总是「没有」，所以它是一次走部分索引的只读探测：
// 索引只含「已确认且未告知」的行，整个库里通常只有零星几行，不开写事务、不读行本体。查询出错按「没有」处理（软提示，不拖垮回执）。
func (s *Store) HasUntoldKeyNoticeAcks(ctx context.Context, workflowID string, now time.Time) bool {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return false
	}
	var id string
	err := s.db.WithContext(ctx).Model(&model.FeedbackSession{}).
		Select("id").
		Where("workflow_id = ? AND "+untoldKeyAckSQL+" AND acked_at >= ?", workflowID, now.Add(-KeyAckTellWindow)).
		Limit(1).Scan(&id).Error
	return err == nil && id != ""
}

// ClaimKeyNoticeAcks 认领这个工作流里新鲜的、还没告知智能体的确认：按确认时间从早到晚返回这些会话行
// （AckToldAt 已是这次认领的时间），同时把它们记成「已告知」。没有可认领的返回 nil，且不开写事务。
//
// 每条确认只会被认领一次：认领在写事务里逐行 UPDATE … WHERE ack_told_at IS NULL，并发的两次调用瓜分的是互不相交的行。
// 不碰 updated_at（与确认本身同理：这不是内容变化）。
// 调用方要先确认这个工作流是异步生效的再来认领——认领就是「已告知」，同步会话里没有 ack: 行可以承载它。
func (s *Store) ClaimKeyNoticeAcks(ctx context.Context, workflowID string, now time.Time) ([]model.FeedbackSession, error) {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" || !s.HasUntoldKeyNoticeAcks(ctx, workflowID, now) {
		return nil, nil
	}
	var claimed []model.FeedbackSession
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var rows []model.FeedbackSession
		if err := tx.Where("workflow_id = ? AND "+untoldKeyAckSQL+" AND acked_at >= ?", workflowID, now.Add(-KeyAckTellWindow)).
			Order("acked_at, id").Limit(keyAckClaimMax).Find(&rows).Error; err != nil {
			return err
		}
		for i := range rows {
			res := tx.Model(&model.FeedbackSession{}).
				Where("id = ? AND ack_told_at IS NULL", rows[i].ID).
				UpdateColumn("ack_told_at", now)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				told := now
				rows[i].AckToldAt = &told
				claimed = append(claimed, rows[i])
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}
