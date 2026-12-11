package store

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/capsule"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 恢复胶囊主动提醒（#348）在存储层的两块：
//   - CapsuleFacts：现算一个工作流的事实（最近一份胶囊、自基线以来的轮数、交付锚点与阶段有没有在保存之后变过），交给 capsule.Decide；
//   - CapsuleTracker：每个工作流的提醒状态（冷却、稍后提醒）。状态本身在内存里，由这里负责「启动时装回来、改动后防抖落盘、关库前落盘」。
//
// 事实只读，且全部走已有索引（idx_fs_wf_created、idx_wc_wf_rev、workflow_phase_states 主键）：回执头每次都可能要算它，不能给热路径加全表扫描。

const (
	// CapsuleStateKey 是提醒状态在 system_settings 里的键，值是 JSON（工作流编号 → capsule.State）。
	// 与通知偏好分开存：状态每次提醒都会变，偏好是用户的设置，不能让前者的写入去冲后者。只新增键、不改表结构。
	CapsuleStateKey = "capsule.state"

	// 提醒状态落盘的防抖时间：状态改动之后等这么久再写一次（期间的多次改动合并成一次写）。
	capsuleFlushDelayDefault = 3 * time.Second
)

// capsuleFlushDelay 是防抖时间；测试里缩短它，生产里恒为默认值。
var capsuleFlushDelay = capsuleFlushDelayDefault

// capsuleMem 是 Store 里恢复胶囊提醒状态的内存部分。
type capsuleMem struct {
	once sync.Once
	// tracker 在 once 里装好之后才非 nil；用原子指针，免得 Close / 落盘协程读它时与第一次装载竞争。
	tracker atomic.Pointer[capsule.Tracker]

	mu     sync.Mutex // 保护 timer 与 closed
	timer  *time.Timer
	closed bool

	persistMu sync.Mutex // 一次只有一个落盘在写，免得旧快照盖掉新快照
}

// CapsuleTracker 返回这个库的提醒状态（第一次调用时从 system_settings 装回上次落盘的内容）。
// 装不回来（库里的值坏了、读失败）就从空状态开始：多提醒一次比少提醒或起不来都好。
func (s *Store) CapsuleTracker() *capsule.Tracker {
	s.capsuleMem.once.Do(func() {
		t := capsule.NewTracker()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var rec model.SystemSetting
		switch err := s.db.WithContext(ctx).Where("key = ?", CapsuleStateKey).First(&rec).Error; {
		case err == nil:
			var m map[string]capsule.State
			if json.Unmarshal([]byte(rec.Value), &m) == nil {
				t.Load(m, time.Now())
			} else {
				log.Printf("[capsule] 提醒状态的存档损坏，按空状态开始")
			}
		case !errors.Is(err, gorm.ErrRecordNotFound):
			log.Printf("[capsule] 读取提醒状态失败，按空状态开始：%v", err)
		}
		t.SetOnDirty(s.scheduleCapsuleFlush)
		s.capsuleMem.tracker.Store(t)
	})
	return s.capsuleMem.tracker.Load()
}

// scheduleCapsuleFlush 安排一次防抖落盘：已经有一次在等就什么都不做；库已关闭也不做（Close 自己会落盘）。
func (s *Store) scheduleCapsuleFlush() {
	m := &s.capsuleMem
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.timer != nil {
		return
	}
	m.timer = time.AfterFunc(capsuleFlushDelay, func() {
		m.mu.Lock()
		m.timer = nil
		closed := m.closed
		m.mu.Unlock()
		if closed {
			return
		}
		if err := s.persistCapsuleState(); err != nil {
			// 写失败：把状态重新标成「脏」，下一轮防抖再试（关库时还会再写一次）。
			log.Printf("[capsule] 保存提醒状态失败，稍后重试：%v", err)
			if t := s.capsuleMem.tracker.Load(); t != nil {
				t.MarkDirty()
			}
		}
	})
}

// persistCapsuleState 把提醒状态写进 system_settings；没有改动时什么都不做。
func (s *Store) persistCapsuleState() error {
	m := &s.capsuleMem
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	t := m.tracker.Load()
	if t == nil || !t.Dirty() {
		return nil
	}
	now := time.Now()
	raw, err := json.Marshal(t.Snapshot(now)) // Snapshot 会清掉脏标记；写失败时由调用方重新标记
	if err != nil {
		t.MarkDirty()
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = s.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Save(&model.SystemSetting{Key: CapsuleStateKey, Value: string(raw), UpdatedAt: now}).Error
	})
	if err != nil {
		t.MarkDirty()
	}
	return err
}

// flushCapsuleOnClose 在关库前停掉防抖计时器并把还没落盘的状态写出去（尽力而为：失败只记日志，不挡关闭）。
func (s *Store) flushCapsuleOnClose() {
	m := &s.capsuleMem
	m.mu.Lock()
	m.closed = true
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.mu.Unlock()
	if err := s.persistCapsuleState(); err != nil {
		log.Printf("[capsule] 关闭前保存提醒状态失败（下次启动按上次存档继续）：%v", err)
	}
}

// CapsuleFacts 现算一个工作流的恢复胶囊事实。全部只读、走索引；出错时返回已经算出的部分与错误，调用方（软提示）当作没有即可。
//
// 口径：
//   - 胶囊 = 工作流最近一份检查点（版本、保存时间）。没有胶囊时，「距上一次保存」的起点是这个工作流最早一次汇报；
//   - TurnsSince = 基线之后的会话数（汇报轮次与不阻塞的进度气泡都算；有胶囊时严格晚于保存时间，没有胶囊时从最早一次汇报起算，含它自己）
//     加上本工作流自己发给主会话 / 分支的消息条数（BranchTurns，#404：这些消息躺在收件箱表里、不在汇报表里，原先一条都不算）；
//   - AgentActive = 基线之后 Agent 仍有 hook / MCP 动静（agent_sessions.last_event_at，#404）：有胶囊时要晚于保存时间 + capsule.EventSettle，
//     免得保存动作自己的动静（工具返回、stop 钩子）被当成「保存之后又有活动」。靠 chat、分支消息、任务板或 Hub 发起的后台运行干活、
//     很少走汇报的会话，TurnsSince 可以一直是 0，只有它能说明「智能体其实在干活」；
//   - AnchorMoved = 胶囊保存**之后**又有一次带锚点的交付，且它的提交与胶囊基准里的提交不同。必须是「保存之后」：
//     智能体保存时显式写了一个比最近交付锚点更新的提交，若只比较两者就会在刚保存完立刻判成「锚点变了」，提醒会停不下来；
//   - PhaseSwitched = 胶囊保存之后阶段真的换过（见 WorkflowPhaseState.PhaseChangedAt；重复设成同一阶段不算）；
//   - 两类事件都要晚于保存时间至少 capsule.EventSettle（10 分钟）：智能体常常先存胶囊、紧接着交付或切阶段，
//     这些视为同一时刻，不该一交付就被提醒「胶囊落后了」；早于这个间隔的事件不算。
func (s *Store) CapsuleFacts(ctx context.Context, workflowID string) (capsule.Facts, error) {
	var f capsule.Facts
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return f, nil
	}
	cp, err := s.GetLatestCheckpoint(ctx, workflowID)
	if err != nil {
		return f, err
	}
	var content model.CheckpointContent
	if cp != nil {
		f.HasCapsule, f.Revision, f.SavedAt = true, cp.Revision, cp.CreatedAt
		_ = json.Unmarshal([]byte(cp.ContentJSON), &content) // 内容坏了就当没有基准：只影响锚点事件
	}

	// 基线与轮数。
	base := f.SavedAt
	op := ">"
	if !f.HasCapsule {
		var first model.FeedbackSession
		err := s.db.WithContext(ctx).Select("id", "created_at").
			Where("workflow_id = ?", workflowID).Order("created_at ASC").Limit(1).Take(&first).Error
		switch {
		case err == nil:
			f.FirstActivityAt = first.CreatedAt
			base, op = first.CreatedAt, ">=" // 没有胶囊：最早那一次汇报本身也算一轮
		case errors.Is(err, gorm.ErrRecordNotFound):
			return f, nil // 一次活动都没有
		default:
			return f, err
		}
	}
	var n int64
	if err := s.db.WithContext(ctx).Model(&model.FeedbackSession{}).
		Where("workflow_id = ? AND created_at "+op+" ?", workflowID, base).Count(&n).Error; err != nil {
		return f, err
	}
	f.TurnsSince = int(n)

	// 主会话 ↔ 分支互发的消息：本工作流自己发出去的，按「轮」计入（#404）。
	bt, err := s.branchMessagesSent(ctx, workflowID, base, op)
	if err != nil {
		return f, err
	}
	f.BranchTurns = bt
	f.TurnsSince += bt

	// Agent 的 hook / MCP 动静（#404）：有胶囊时要晚于保存时间 + 沉淀时间，没有胶囊时从最早一次汇报起。
	activeSince, activeOp := base, op
	if f.HasCapsule {
		activeSince, activeOp = cp.CreatedAt.Add(capsule.EventSettle), ">"
	}
	if f.AgentActive, err = s.agentActiveSince(ctx, workflowID, activeSince, activeOp); err != nil {
		return f, err
	}

	if !f.HasCapsule {
		return f, nil
	}

	// 交付锚点：保存之后（过了沉淀时间）又有带锚点的交付、且提交与基准不同。
	settled := cp.CreatedAt.Add(capsule.EventSettle)
	if latest, err := s.GetLatestAnchoredSession(ctx, workflowID, ""); err != nil {
		return f, err
	} else if latest != nil && !latest.CreatedAt.Before(settled) {
		basis := strings.TrimSpace(content.Basis.GitCommit)
		if basis == "" || !capsule.SameCommit(latest.GitCommit, basis) {
			f.AnchorMoved = true
			f.AnchorFrom, f.AnchorTo = capsule.ShortCommit(basis), capsule.ShortCommit(latest.GitCommit)
		}
	}

	// 阶段：保存之后（过了沉淀时间）真的换过。
	if st, err := s.GetWorkflowPhase(ctx, workflowID); err != nil {
		return f, err
	} else if st != nil && st.PhaseChangedAt != nil && !st.PhaseChangedAt.Before(settled) {
		f.PhaseSwitched = true
		f.PhaseFrom = st.PrevPhaseID
		f.PhaseTo = model.CanonicalPhaseID(st.CurrentPhaseID)
	}
	return f, nil
}

// capsuleBranchPartnerCap 是统计「主分消息」时最多看多少个对端工作流（主会话 + 它的分支，含已结束的关系）：
// 关系再多也不能把回执头这条热路径拖慢，超出的对端不计。
const capsuleBranchPartnerCap = 100

// branchPartners 列出和这个工作流有（过）主会话 / 分支关系的对端工作流编号（去重、不含自己；已结束的关系也算，
// 基线之后的消息可能发生在关系结束之前）。
func (s *Store) branchPartners(ctx context.Context, wf string) ([]string, error) {
	var rels []model.WorkflowBranch
	if err := s.db.WithContext(ctx).Select("branch_workflow_id", "parent_workflow_id").
		Where("branch_workflow_id = ? OR parent_workflow_id = ?", wf, wf).
		Limit(capsuleBranchPartnerCap).Find(&rels).Error; err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rels))
	seen := make(map[string]struct{}, len(rels))
	for _, r := range rels {
		for _, id := range []string{r.BranchWorkflowID, r.ParentWorkflowID} {
			if id == "" || id == wf {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out, nil
}

// branchMessagesSent 数基线之后本工作流自己发给对端的主分消息条数（branch say：主会话 → 分支、分支 → 主会话；op 为 > 或 >=）。
// 消息躺在收件方的收件箱里（kind=branch，sender_ref 是发送方，actor 记着发送方的角色），所以从对端的收件箱数，走 (workflow_id, created_at) 索引。
// 只数发出的、不数收到的——和汇报一样，数的是智能体自己「做了一轮」，一个没在干活的分支收到一堆消息不该因此被提醒存胶囊。
// 这几类不算：用户在分支里的发言抄送给主会话的那种行（actor 是 human）、路由给主会话的请示在它收件箱里的那一行
// （origin_ref = c:Qn，对人来说是事件、不是消息）、已撤回的。
func (s *Store) branchMessagesSent(ctx context.Context, wf string, base time.Time, op string) (int, error) {
	partners, err := s.branchPartners(ctx, wf)
	if err != nil || len(partners) == 0 {
		return 0, err
	}
	actors := []string{
		model.MsgActor{Kind: model.ActorKindMain, Workflow: wf}.String(),
		model.MsgActor{Kind: model.ActorKindBranch, Workflow: wf}.String(),
	}
	var n int64
	err = s.db.WithContext(ctx).Model(&model.QueuedFeedback{}).
		Where("workflow_id IN ? AND kind = ? AND sender_ref = ? AND actor IN ? AND status <> 'revoked' AND created_at "+op+" ?"+notRoutedAskRow,
			partners, model.InboxKindBranch, wf, actors, base).
		Count(&n).Error
	return int(n), err
}

// agentActiveSince 报告这个工作流的 Agent 在 since 之后（op 为 > 或 >=）是否还有 hook / MCP 动静。
// 读 agent_sessions.last_event_at（走 workflow_id 索引，一个工作流只有寥寥几行）：库里的值最多落后一次思考心跳（30 秒），
// 对「几小时」量级的判断没有影响。
func (s *Store) agentActiveSince(ctx context.Context, wf string, since time.Time, op string) (bool, error) {
	var ids []uint
	err := s.db.WithContext(ctx).Model(&model.AgentSession{}).
		Where("workflow_id = ? AND last_event_at "+op+" ?", wf, since).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// ActiveWorkflowIDs 列出自 since 起有过会话（汇报轮次或进度气泡）的工作流，最近有动静的在前；已归档的不算。
// 提醒的后台扫描与设置页的实时清单都从这里取候选：走 idx_fs_created 对「最近一段时间」做范围扫描，
// 不会像按全表分组那样随历史会话越积越慢（回收站里的会话原行已删，自然不在其中）。
// 数量没满时，后面再补上「近期没有汇报、只有 Agent 动静」的会话（#404，见 agentOnlyActiveIDs），它们的判定同样要给用户看。
func (s *Store) ActiveWorkflowIDs(ctx context.Context, since time.Time, limit int) ([]string, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var rows []struct {
		WorkflowID string
		LastAt     string
	}
	err := s.db.WithContext(ctx).Model(&model.FeedbackSession{}).
		Select("workflow_id, MAX(created_at) AS last_at").
		Where("created_at >= ? AND workflow_id <> '' AND status <> ?", since, trashArchivedStatus).
		Group("workflow_id").
		Order("last_at DESC").
		Limit(limit).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		out = append(out, r.WorkflowID)
		seen[r.WorkflowID] = struct{}{}
	}
	// 近期没有汇报、只有 hook / MCP 动静的会话（靠 chat、分支消息、任务板或 Hub 发起的后台运行干活，#404）：同样是「最近活跃」的候选，
	// 排在有汇报的后面。
	if len(out) < limit {
		extra, err := s.agentOnlyActiveIDs(ctx, since, limit-len(out), seen)
		if err != nil {
			return nil, err
		}
		out = append(out, extra...)
	}
	return out, nil
}

// agentOnlyActiveIDs 列出自 since 起 Agent 有过动静、又不在 skip 里的工作流，最近有动静的在前，最多 limit 个。
// 只留「存在且没被归档」的（至少还有一行没归档的会话）：回收站里的会话原行已删、归档的行带着归档状态，
// 它们的 Agent 动静不该再拿来提醒。
func (s *Store) agentOnlyActiveIDs(ctx context.Context, since time.Time, limit int, skip map[string]struct{}) ([]string, error) {
	var rows []struct{ WorkflowID string }
	if err := s.db.WithContext(ctx).Model(&model.AgentSession{}).
		Select("workflow_id").
		Where("last_event_at >= ? AND workflow_id <> ''", since).
		Group("workflow_id").
		Order("MAX(last_event_at) DESC").
		Limit(500).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	cand := make([]string, 0, len(rows))
	for _, r := range rows {
		if _, dup := skip[r.WorkflowID]; !dup {
			cand = append(cand, r.WorkflowID)
		}
	}
	if len(cand) == 0 {
		return nil, nil
	}
	var live []string
	if err := s.db.WithContext(ctx).Model(&model.FeedbackSession{}).
		Where("workflow_id IN ? AND status <> ?", cand, trashArchivedStatus).
		Distinct().Pluck("workflow_id", &live).Error; err != nil {
		return nil, err
	}
	liveSet := make(map[string]struct{}, len(live))
	for _, id := range live {
		liveSet[id] = struct{}{}
	}
	out := make([]string, 0, limit)
	for _, id := range cand {
		if _, ok := liveSet[id]; !ok {
			continue
		}
		out = append(out, id)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
