package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 群聊回收站（#321，Q209 选 a）：把一个已归档的群整个搬进回收站，保留期内可以原样恢复，期满后台彻底清理。
// 做法与会话回收站（#292，workflow_trash.go）同构：快照（逐行 JSON Lines + gzip）+ 在同一个事务里删原行。
//
// 不变量：
//   - 搬进回收站与删原行在同一个事务里：要么整个群都在回收站里（原表一行不剩），要么什么都没动；
//   - 只有**已归档**的群能删；必须手动输入群名（服务端核对，不信任界面）；
//   - 项目、会话（工作流）、任务、确认项**从不被删**：群只是引用它们，删群只是这些引用随群一起消失；
//   - 群级授权（principal = 这个群）在同一个事务里被**撤销**（写 revoked_at），清单记进回收站条目；
//     恢复**不会**把它们还回去——回收站恢复不能悄悄把权限还给任何人，要不要重新授权由用户在项目的授权页决定；
//   - 成员收件箱里还没读的「群聊 @ 提醒」（kind = chat_mention、status = pending）被撤回：群没了，提醒无处可读；
//     已经读过的提醒行保持原样（恢复之后消息上的「已读」标记还在）；
//   - 恢复时每一行都原样放回（含零值与序号 / 编号，所以翻页不乱、提醒行对得上消息）；群恢复后**仍是已归档**状态；
//   - 全文 / 语义索引是派生数据：删除时随原行一起清掉（对账会清孤儿），恢复后重新标脏、重建。
//
// 单个群的消息总量有上限（成员 ≤ 12、每人每小时 ≤ 120 条、单条 ≤ 8 KiB），快照用 trashMaxPayloadBytes 兜底，超出时提示「太大」且不删任何内容。

const (
	groupTrashFormatVersion = 1

	groupTrashRecMeta         = "meta"
	groupTrashRecConversation = "conversation"
	groupTrashRecMember       = "member"
	groupTrashRecMessage      = "message"
	groupTrashRecRead         = "read"
)

// GroupTrashGrant 是被撤销（或将被撤销）的一条群级授权的元数据：所属项目、范围、角色与有效期。不含任何正文。
type GroupTrashGrant struct {
	ID          uint       `json:"id"`
	ProjectID   uint       `json:"project_id"`
	ProjectName string     `json:"project_name,omitempty"`
	ScopeKind   string     `json:"scope_kind"`
	ScopeRef    string     `json:"scope_ref"`
	Role        string     `json:"role"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

// GroupTrashPreview 是「删除这个群会发生什么」：确认框据此展示范围与拦截原因。
type GroupTrashPreview struct {
	GroupID string `json:"group_id"`
	// ConfirmName 是确认框要求手动输入的名字（群名）；服务端删除时按它核对。
	ConfirmName string `json:"confirm_name"`
	Archived    bool   `json:"archived"`
	// ProjectID / ProjectName 是群绑定的项目（绑定随群行消失，项目本身不变）。
	ProjectID   string `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	// Messages 含系统行；Members 含「你」与已离开的；ActiveMembers 是仍在群里的工作流成员。
	Messages      int `json:"messages"`
	Members       int `json:"members"`
	ActiveMembers int `json:"active_members"`
	// Bytes 是消息正文的大致体积（长度之和，只是估计）。
	Bytes int64 `json:"bytes"`
	// Grants 是现在对这个群有效、删除时会被撤销的群级授权。
	Grants []GroupTrashGrant `json:"grants"`
	// UnreadMentions 是成员收件箱里还没读的「群聊 @ 提醒」条数（删除时被撤回）。
	UnreadMentions int `json:"unread_mentions"`
	// Blockers 非空表示现在不能删，每条都是写给人看的原因与解决办法。
	Blockers      []string `json:"blockers"`
	RetentionDays int      `json:"retention_days"`
}

// groupTrashBlockers 列出现在不能删这个群的原因（空 = 可以删）。
func groupTrashBlockers(conv *model.Conversation) []string {
	out := []string{}
	if conv.ArchivedAt == nil {
		out = append(out, "群聊还没有归档：先在群聊的成员面板里把它归档，再删除")
	}
	return out
}

// PreviewGroupTrash 只读：算出删除这个群的范围，并检查有没有拦着不让删的原因。
func (s *Store) PreviewGroupTrash(ctx context.Context, groupID string) (*GroupTrashPreview, error) {
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return nil, NewInvalidInputError("缺少群编号")
	}
	conv, err := s.GetGroup(ctx, gid)
	if err != nil {
		return nil, err
	}
	db := s.db.WithContext(ctx)
	p := &GroupTrashPreview{
		GroupID: conv.ID, ConfirmName: strings.TrimSpace(conv.Title), Archived: conv.ArchivedAt != nil,
		ProjectID: conv.ProjectID, Blockers: groupTrashBlockers(conv), RetentionDays: TrashRetentionDays(),
	}
	var agg struct {
		N     int64
		Bytes int64
	}
	if err := db.Raw(`SELECT COUNT(*) AS n, COALESCE(SUM(IFNULL(length(body),0)),0) AS bytes FROM chat_messages WHERE conversation_id = ?`, gid).Scan(&agg).Error; err != nil {
		return nil, err
	}
	p.Messages, p.Bytes = int(agg.N), agg.Bytes

	var members []model.ConversationMember
	if err := db.Select("member_kind", "left_at").Where("conversation_id = ?", gid).Find(&members).Error; err != nil {
		return nil, err
	}
	p.Members = len(members)
	for _, m := range members {
		if m.MemberKind == model.MemberKindWorkflow && m.LeftAt == nil {
			p.ActiveMembers++
		}
	}
	_, p.Grants, err = groupGrantsForTrash(db, gid, time.Now())
	if err != nil {
		return nil, err
	}
	var unread int64
	if err := db.Model(&model.QueuedFeedback{}).
		Where("kind = ? AND conversation_id = ? AND status = 'pending'", model.InboxKindChatMention, gid).Count(&unread).Error; err != nil {
		return nil, err
	}
	p.UnreadMentions = int(unread)
	p.ProjectName = projectNameOfBinding(db, conv.ProjectID)
	return p, nil
}

// projectNameOfBinding 把群绑定的项目字段（项目编号的十进制字符串）解析成项目名；不是编号或项目不存在时返回空串。
func projectNameOfBinding(db *gorm.DB, binding string) string {
	n, err := strconv.ParseUint(strings.TrimSpace(binding), 10, 32)
	if err != nil || n == 0 {
		return ""
	}
	var p model.Project
	if err := db.Select("id", "name").Where("id = ?", n).Take(&p).Error; err != nil {
		return ""
	}
	return p.Name
}

// groupGrantsForTrash 找出以这个群为主体、还没撤销的授权：all 是全部（删除时都要撤销，含已过期但没写撤销的），
// effective 是其中此刻仍然有效的（给确认框与恢复提示列清单）。
func groupGrantsForTrash(db *gorm.DB, gid string, now time.Time) (all []model.ACLGrant, effective []GroupTrashGrant, err error) {
	if err = db.Where("principal_kind = ? AND principal_ref = ? AND revoked_at IS NULL", model.PrincipalGroup, gid).
		Order("id").Find(&all).Error; err != nil {
		return nil, nil, err
	}
	effective = []GroupTrashGrant{}
	names := map[uint]string{}
	for _, g := range all {
		if g.ExpiresAt != nil && !g.ExpiresAt.After(now) {
			continue
		}
		name, ok := names[g.ProjectID]
		if !ok {
			var p model.Project
			if e := db.Select("id", "name").Where("id = ?", g.ProjectID).Take(&p).Error; e == nil {
				name = p.Name
			}
			names[g.ProjectID] = name
		}
		effective = append(effective, GroupTrashGrant{
			ID: g.ID, ProjectID: g.ProjectID, ProjectName: name,
			ScopeKind: g.ScopeKind, ScopeRef: g.ScopeRef, Role: g.Role, ExpiresAt: g.ExpiresAt,
		})
	}
	return all, effective, nil
}

type groupTrashMeta struct {
	Version   int       `json:"v"`
	GroupID   string    `json:"group_id"`
	Title     string    `json:"title"`
	TrashedAt time.Time `json:"trashed_at"`
}

// GroupTrashInput 是把一个群移进回收站的参数。
type GroupTrashInput struct {
	GroupID string
	// ConfirmName 是用户手动输入的群名；必须与 PreviewGroupTrash 给出的 ConfirmName 一致。
	ConfirmName string
	// Now 留空取当前时间（测试用来固定时间）。
	Now time.Time
}

// GroupTrashResult 是移进回收站的结果。
type GroupTrashResult struct {
	// Entry 是回收站条目（不含快照正文）。
	Entry *model.GroupTrash
	// Grants 是被撤销的、此刻有效的群级授权（API 层据此给授权所属的项目各记一条 revoke 审计）。
	Grants []GroupTrashGrant
	// RetractedMentions 是被撤回的未读「群聊 @ 提醒」条数。
	RetractedMentions int
}

// TrashGroup 把一个已归档的群整个搬进回收站（见本文件开头的不变量）。
func (s *Store) TrashGroup(ctx context.Context, in GroupTrashInput) (*GroupTrashResult, error) {
	gid := strings.TrimSpace(in.GroupID)
	if gid == "" {
		return nil, NewInvalidInputError("缺少群编号")
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	var res GroupTrashResult
	var entry model.GroupTrash
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		conv, err := loadGroupTx(tx, gid)
		if err != nil {
			return err
		}
		if blockers := groupTrashBlockers(conv); len(blockers) > 0 {
			return NewConflictError("现在不能删除这个群聊："+strings.Join(blockers, "；"), 0)
		}
		name := strings.TrimSpace(conv.Title)
		if strings.TrimSpace(in.ConfirmName) != name {
			return NewInvalidInputError("输入的群名与要删除的群聊不一致，没有删除任何内容")
		}

		w := newTrashWriterFor("这个群聊")
		if err := w.put(groupTrashRecMeta, groupTrashMeta{Version: groupTrashFormatVersion, GroupID: gid, Title: name, TrashedAt: now}); err != nil {
			return err
		}
		entry = model.GroupTrash{GroupID: gid, Title: name, ProjectID: conv.ProjectID, FormatVersion: groupTrashFormatVersion, TrashedAt: now}
		if err := w.put(groupTrashRecConversation, conv); err != nil {
			return err
		}

		var members []model.ConversationMember
		if err := tx.Where("conversation_id = ?", gid).Order("id").Find(&members).Error; err != nil {
			return err
		}
		for i := range members {
			entry.Members++
			if members[i].MemberKind == model.MemberKindWorkflow && members[i].LeftAt == nil {
				entry.ActiveMembers++
			}
			if err := w.put(groupTrashRecMember, &members[i]); err != nil {
				return err
			}
		}

		var batch []model.ChatMessage
		if err := tx.Where("conversation_id = ?", gid).FindInBatches(&batch, trashBatchRows, func(_ *gorm.DB, _ int) error {
			for i := range batch {
				entry.Messages++
				if err := w.put(groupTrashRecMessage, &batch[i]); err != nil {
					return err
				}
			}
			return nil
		}).Error; err != nil {
			return err
		}

		var reads []model.ConversationRead
		if err := tx.Where("conversation_id = ?", gid).Order("id").Find(&reads).Error; err != nil {
			return err
		}
		for i := range reads {
			if err := w.put(groupTrashRecRead, &reads[i]); err != nil {
				return err
			}
		}

		grantRows, grants, err := groupGrantsForTrash(tx, gid, now)
		if err != nil {
			return err
		}
		entry.GrantCount = len(grants)
		if len(grants) > 0 {
			raw, err := json.Marshal(grants)
			if err != nil {
				return err
			}
			entry.RevokedGrants = string(raw)
		}

		payload, err := w.finish()
		if err != nil {
			return err
		}
		if len(payload) > trashMaxPayloadBytes {
			return NewInvalidInputError(fmt.Sprintf("这个群聊太大（压缩后超过 %d MB），放不进回收站；没有删除任何内容", trashMaxPayloadBytes>>20))
		}
		entry.SizeBytes = int64(len(payload))
		entry.ExpiresAt = now.Add(time.Duration(TrashRetentionDays()) * 24 * time.Hour)
		entry.Payload = payload
		if err := tx.Create(&entry).Error; err != nil {
			return err
		}

		// 原表里删干净：消息、成员、已读位置、群本身。
		for _, m := range []any{&model.ChatMessage{}, &model.ConversationMember{}, &model.ConversationRead{}} {
			if err := tx.Where("conversation_id = ?", gid).Delete(m).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("id = ?", gid).Delete(&model.Conversation{}).Error; err != nil {
			return err
		}

		// 撤销以这个群为主体的授权（含已过期但没写撤销的）：清单已经在条目里了。
		if len(grantRows) > 0 {
			ids := make([]uint, 0, len(grantRows))
			for _, g := range grantRows {
				ids = append(ids, g.ID)
			}
			if err := tx.Model(&model.ACLGrant{}).Where("id IN ? AND revoked_at IS NULL", ids).Update("revoked_at", now).Error; err != nil {
				return err
			}
		}

		// 撤回成员收件箱里还没读的「群聊 @ 提醒」：与用户撤回追加同一套语义（见 RevokeQueuedFeedback）——
		// 智能体完全不知道的直接作废，已经读到 / 被提醒过的记下撤回时间，下一次读收件箱时告诉它忽略。
		r := tx.Model(&model.QueuedFeedback{}).
			Where("kind = ? AND conversation_id = ? AND status = 'pending'", model.InboxKindChatMention, gid).
			Updates(map[string]any{
				"status":       "revoked",
				"updated_at":   now,
				"retracted_at": gorm.Expr("CASE WHEN delivered_at IS NOT NULL OR notified_count > 0 OR receipt_hint_at IS NOT NULL THEN ? ELSE retracted_at END", now),
			})
		if r.Error != nil {
			return r.Error
		}
		res.RetractedMentions = int(r.RowsAffected)
		res.Grants = grants
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.markChatForReindex()
	entry.Payload = nil
	res.Entry = &entry
	return &res, nil
}

// markChatForReindex 让全文检索索引尽快重新核对「群消息」这一类：删除是按条件批量删的、恢复是按列以 map 插入的，
// GORM 回调都认不出具体的行（恢复的行不会自己被标成待索引），不处理的话要等周期性对账，最多十分钟后才变。
func (s *Store) markChatForReindex() {
	if e := s.search; e != nil && e.enabled.Load() {
		e.markDirty(SearchKindChat, nil, true)
	}
}

// ListGroupTrash 按删除时间倒序列出群聊回收站（不读快照正文）。
func (s *Store) ListGroupTrash(ctx context.Context) ([]model.GroupTrash, error) {
	var out []model.GroupTrash
	if err := s.db.WithContext(ctx).Omit("payload").Order("trashed_at DESC, id DESC").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// GroupTrashRestoreResult 是恢复的结果。
type GroupTrashRestoreResult struct {
	GroupID  string `json:"group_id"`
	Title    string `json:"title"`
	Messages int    `json:"messages"`
	Members  int    `json:"members"`
	// LeftMembers 是恢复时「工作流已经不存在」、因此放回时记为已离开的成员数（不制造幽灵在线成员）。
	LeftMembers int `json:"left_members"`
	// ProjectCleared 为真表示删除时绑定的项目现在已经不存在，恢复时清空了绑定（ClearedProjectID 是原来的绑定）。
	ProjectCleared   bool   `json:"project_cleared"`
	ClearedProjectID string `json:"cleared_project_id,omitempty"`
	// RevokedGrants 是删除时被撤销的群级授权清单：**恢复不会把它们还回去**，由用户决定要不要重新授权。
	RevokedGrants []GroupTrashGrant `json:"revoked_grants"`
}

// workflowAliveTx 判断一个工作流现在还在不在：有会话轮次，或者有智能体状态记录，就算在。
// 会话进了会话回收站（#292）或被彻底清掉之后两者都没有。
func workflowAliveTx(tx *gorm.DB, wf string) (bool, error) {
	var n int64
	if err := tx.Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Count(&n).Error; err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	if err := tx.Model(&model.AgentSession{}).Where("workflow_id = ?", wf).Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// RestoreGroupTrash 把回收站里的一个群原样放回去（群恢复后仍是已归档状态），并删掉回收站条目。
// 授权不会被恢复；成员工作流已不存在的放回时记为已离开；绑定的项目已不存在的清空绑定。
func (s *Store) RestoreGroupTrash(ctx context.Context, id uint) (*GroupTrashRestoreResult, error) {
	var res GroupTrashRestoreResult
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var entry model.GroupTrash
		if err := tx.Where("id = ?", id).Take(&entry).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return NewNotFoundError("回收站里没有这一条（可能已经恢复，或保留期满被清理了）")
			}
			return err
		}
		if entry.FormatVersion != groupTrashFormatVersion {
			return NewInvalidInputError(fmt.Sprintf("这一条的快照格式（v%d）当前版本不认识，没有恢复", entry.FormatVersion))
		}
		gid := entry.GroupID
		gz, err := gzip.NewReader(bytes.NewReader(entry.Payload))
		if err != nil {
			return NewInvalidInputError("这一条的快照已损坏，没有恢复")
		}
		defer gz.Close()

		var existing int64
		if err := tx.Model(&model.Conversation{}).Where("id = ?", gid).Count(&existing).Error; err != nil {
			return err
		}
		if existing > 0 {
			return NewConflictError("库里已经有同编号的群聊，无法恢复这一条", 0)
		}
		res = GroupTrashRestoreResult{GroupID: gid, Title: entry.Title, RevokedGrants: []GroupTrashGrant{}}
		if entry.RevokedGrants != "" {
			if err := json.Unmarshal([]byte(entry.RevokedGrants), &res.RevokedGrants); err != nil {
				return NewInvalidInputError("这一条的授权清单已损坏，没有恢复")
			}
		}

		now := time.Now()
		dec := json.NewDecoder(gz)
		sawMeta, sawConv := false, false
		for {
			var rec trashRecIn
			if err := dec.Decode(&rec); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return NewInvalidInputError("这一条的快照已损坏，没有恢复")
			}
			if rec.T == groupTrashRecMeta {
				var m groupTrashMeta
				if err := json.Unmarshal(rec.D, &m); err != nil || m.GroupID != gid || m.Version != groupTrashFormatVersion {
					return NewInvalidInputError("这一条的快照与回收站记录对不上，没有恢复")
				}
				sawMeta = true
				continue
			}
			if !sawMeta {
				return NewInvalidInputError("这一条的快照缺少开头信息，没有恢复")
			}
			switch rec.T {
			case groupTrashRecConversation:
				var v model.Conversation
				if err := json.Unmarshal(rec.D, &v); err != nil || v.ID != gid {
					return NewInvalidInputError("这一条的快照里有对不上的群聊，没有恢复")
				}
				if n, perr := strconv.ParseUint(strings.TrimSpace(v.ProjectID), 10, 32); perr == nil && n > 0 {
					var pc int64
					if err := tx.Model(&model.Project{}).Where("id = ?", n).Count(&pc).Error; err != nil {
						return err
					}
					if pc == 0 {
						res.ProjectCleared, res.ClearedProjectID = true, v.ProjectID
						v.ProjectID = ""
					}
				}
				if err := insertExact(tx, &v, false, false); err != nil {
					return err
				}
				sawConv = true
			case groupTrashRecMember:
				var v model.ConversationMember
				if err := json.Unmarshal(rec.D, &v); err != nil || v.ConversationID != gid {
					return NewInvalidInputError("这一条的快照里有对不上的成员，没有恢复")
				}
				if v.MemberKind == model.MemberKindWorkflow && v.LeftAt == nil {
					alive, err := workflowAliveTx(tx, v.MemberRef)
					if err != nil {
						return err
					}
					if !alive {
						t := now
						v.LeftAt = &t
						res.LeftMembers++
					}
				}
				if err := insertExact(tx, &v, true, false); err != nil {
					return err
				}
				res.Members++
			case groupTrashRecMessage:
				var v model.ChatMessage
				if err := json.Unmarshal(rec.D, &v); err != nil || v.ConversationID != gid {
					return NewInvalidInputError("这一条的快照里有对不上的消息，没有恢复")
				}
				if err := insertExact(tx, &v, false, false); err != nil {
					if strings.Contains(err.Error(), "UNIQUE constraint failed") {
						return NewConflictError("库里已经有同编号的群消息，无法恢复这一条", 0)
					}
					return err
				}
				res.Messages++
			case groupTrashRecRead:
				var v model.ConversationRead
				if err := json.Unmarshal(rec.D, &v); err != nil || v.ConversationID != gid {
					return NewInvalidInputError("这一条的快照里有对不上的已读位置，没有恢复")
				}
				if err := insertExact(tx, &v, true, true); err != nil {
					return err
				}
			default:
				// 不认识的记录类型：忽略（新版本写的快照被旧版本读到时，多出来的类型不应让恢复整体失败）。
			}
		}
		if !sawMeta {
			return NewInvalidInputError("这一条的快照是空的，没有恢复")
		}
		if !sawConv {
			return NewInvalidInputError("这一条的快照里没有群聊本身，没有恢复")
		}
		return tx.Delete(&model.GroupTrash{}, entry.ID).Error
	})
	if err != nil {
		return nil, err
	}
	s.markChatForReindex()
	return &res, nil
}

// PurgeExpiredGroupTrash 彻底清理保留期已满的群聊条目，返回被清理的条目（不含快照正文，供记审计）。
func (s *Store) PurgeExpiredGroupTrash(ctx context.Context, now time.Time) ([]model.GroupTrash, error) {
	var gone []model.GroupTrash
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Omit("payload").Where("expires_at <= ?", now).Order("id").Find(&gone).Error; err != nil {
			return err
		}
		if len(gone) == 0 {
			return nil
		}
		ids := make([]uint, 0, len(gone))
		for _, g := range gone {
			ids = append(ids, g.ID)
		}
		return tx.Where("id IN ?", ids).Delete(&model.GroupTrash{}).Error
	})
	if err != nil {
		return nil, err
	}
	return gone, nil
}
