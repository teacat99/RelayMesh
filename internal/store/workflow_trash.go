package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 会话回收站（#292）：把一条已归档的会话（整个工作流）搬进回收站，保留期内可以原样恢复，期满后台彻底清理。
// 为什么是「快照 + 删原行」而不是打删除标记，见 model.WorkflowTrash 的注释。
//
// 不变量：
//   - 搬进回收站与删原行在同一个事务里：要么整条会话都在回收站里（原表一行不剩），要么什么都没动；
//   - 只有「全部轮次都已归档」的会话才能删，而且不能还在某个群聊里、不能有进行中的分支、不能有待答复的确认卡；
//   - 必须手动输入会话名（服务端核对，不信任界面）；
//   - 恢复时每一行都原样放回（含零值：带 default 标签的列用 GORM 的 Create 会把零值悄悄换成默认值，所以走 insertExact）；
//   - 快照是逐行的 JSON Lines（gzip）：删除与恢复都不需要把整条会话一次装进内存。

const (
	// DefaultTrashRetentionDays 是回收站默认的保留天数；环境变量 TrashRetentionEnv（1–MaxTrashRetentionDays）可以改。
	DefaultTrashRetentionDays = 30
	MaxTrashRetentionDays     = 365
	TrashRetentionEnv         = "RELAYMESH_TRASH_RETENTION_DAYS"

	trashFormatVersion = 1
	// trashBatchRows 是读原表时一批取多少行：轮次里可能带截图，不能一次全取。
	trashBatchRows = 200

	// trashCustomTitleKey 是「用户改过的会话名」在系统设置里的键前缀（见 web_workflow.go）。
	trashCustomTitleKey = "wf_custom_title:"

	trashArchivedStatus = "archived"
)

// trashMaxPayloadBytes 是单条快照压缩后的上限：它在内存里组装好再写进一个 BLOB 列，太大的会话要先导出或拆分。
// 是变量只为让测试能临时调小；运行时从不改它。
var trashMaxPayloadBytes = 256 << 20

// 快照里的记录类型。
const (
	trashRecMeta       = "meta"
	trashRecSession    = "session"
	trashRecQueued     = "queued"
	trashRecPhase      = "phase"
	trashRecCheckpoint = "checkpoint"
	trashRecNote       = "note"
	trashRecDraft      = "draft"
	trashRecDraftImage = "draft_image"
	trashRecTitle      = "title"
	// trashRecHost 是用户为这个工作流固定的主机覆盖（#299，wf_host_override:<工作流>）。旧版本读到它会按「不认识的记录类型」忽略。
	trashRecHost = "host_override"
)

// TrashRetentionDays 返回当前生效的保留天数。
func TrashRetentionDays() int {
	if v := strings.TrimSpace(os.Getenv(TrashRetentionEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= MaxTrashRetentionDays {
			return n
		}
	}
	return DefaultTrashRetentionDays
}

// TrashPreview 是「删除这条会话会发生什么」：确认框据此展示范围与拦截原因。
type TrashPreview struct {
	WorkflowID string `json:"workflow_id"`
	// ConfirmName 是确认框要求手动输入的名字（自定义名 > 最近一轮的标题 > 工作流编号）；服务端删除时按它核对。
	ConfirmName string `json:"confirm_name"`
	Rounds      int    `json:"rounds"`
	Queued      int    `json:"queued"`
	Images      int    `json:"images"`
	// Bytes 是这条会话正文与截图的大致体积（原始文本长度之和，只是估计）。
	Bytes int64 `json:"bytes"`
	// Blockers 非空表示现在不能删，每条都是写给人看的原因与解决办法。
	Blockers      []string `json:"blockers"`
	RetentionDays int      `json:"retention_days"`
}

// PreviewWorkflowTrash 只读：算出删除这条会话的范围，并检查有没有拦着不让删的原因。
func (s *Store) PreviewWorkflowTrash(ctx context.Context, workflowID string) (*TrashPreview, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil, NewInvalidInputError("缺少会话编号")
	}
	db := s.db.WithContext(ctx)
	var agg struct {
		Rounds int64
		Bytes  int64
		Images int64
	}
	// 截图张数用 SQLite 的 JSON 函数数（轮次表里 images 是一列 JSON 数组）；json_valid 兜住历史上写坏的值。
	if err := db.Raw(`SELECT COUNT(*) AS rounds,
		COALESCE(SUM(IFNULL(length(summary),0)+IFNULL(length(response_text),0)+IFNULL(length(user_messages),0)+IFNULL(length(images),0)),0) AS bytes,
		COALESCE(SUM(CASE WHEN json_valid(images) THEN json_array_length(images) ELSE 0 END),0) AS images
		FROM feedback_sessions WHERE workflow_id = ?`, wf).Scan(&agg).Error; err != nil {
		return nil, err
	}
	if agg.Rounds == 0 {
		return nil, NewNotFoundError(fmt.Sprintf("没有找到会话 %q", wf))
	}
	var qagg struct {
		Queued int64
		Bytes  int64
		Images int64
	}
	if err := db.Raw(`SELECT COUNT(*) AS queued,
		COALESCE(SUM(IFNULL(length(response_text),0)+IFNULL(length(user_messages),0)+IFNULL(length(images),0)),0) AS bytes,
		COALESCE(SUM(CASE WHEN json_valid(images) THEN json_array_length(images) ELSE 0 END),0) AS images
		FROM queued_feedbacks WHERE workflow_id = ?`, wf).Scan(&qagg).Error; err != nil {
		return nil, err
	}
	blockers, err := trashBlockers(db, wf)
	if err != nil {
		return nil, err
	}
	name, err := trashConfirmName(db, wf)
	if err != nil {
		return nil, err
	}
	return &TrashPreview{
		WorkflowID: wf, ConfirmName: name,
		Rounds: int(agg.Rounds), Queued: int(qagg.Queued), Images: int(agg.Images + qagg.Images),
		Bytes: agg.Bytes + qagg.Bytes, Blockers: blockers, RetentionDays: TrashRetentionDays(),
	}, nil
}

// trashBlockers 列出现在不能删这条会话的原因（空 = 可以删）。
func trashBlockers(db *gorm.DB, wf string) ([]string, error) {
	var out []string

	var notArchived int64
	if err := db.Model(&model.FeedbackSession{}).Where("workflow_id = ? AND status <> ?", wf, trashArchivedStatus).Count(&notArchived).Error; err != nil {
		return nil, err
	}
	if notArchived > 0 {
		out = append(out, fmt.Sprintf("还有 %d 轮没有归档：先把整条会话归档，再删除", notArchived))
	}

	bindings, err := workflowBindingBlockers(db, wf, "删除")
	if err != nil {
		return nil, err
	}
	return append(out, bindings...), nil
}

// workflowBindingBlockers 列出「别的东西还指着这个编号」的几种情形：删除这条会话（回收站）与把它的编号腾给新会话（#322）都要先过这一关，
// 否则那些东西会悄悄变成指向另一条会话。then 是处理完之后要做的事（「删除」「开新会话」），只用来写提示。
//   - 仍在（未归档的）群聊里的成员：成员关系还指着它；
//   - 进行中的分支关系（它是分支，或它有分支）；
//   - 待答复的确认卡：答复会送到「这个编号」的当前会话，而不是当初提问的那一条。
func workflowBindingBlockers(db *gorm.DB, wf, then string) ([]string, error) {
	var out []string

	var groupTitles []string
	if err := db.Model(&model.ConversationMember{}).
		Joins("JOIN conversations ON conversations.id = conversation_members.conversation_id").
		Where("conversation_members.member_kind = ? AND conversation_members.member_ref = ? AND conversation_members.left_at IS NULL AND conversations.archived_at IS NULL",
			model.MemberKindWorkflow, wf).
		Order("conversations.title").
		Pluck("conversations.title", &groupTitles).Error; err != nil {
		return nil, err
	}
	if len(groupTitles) > 0 {
		out = append(out, "仍是群聊"+quoteTitles(groupTitles, 3)+"的成员：先在群聊里把它移出，再"+then)
	}

	var branches int64
	if err := db.Model(&model.WorkflowBranch{}).
		Where("status = ? AND (branch_workflow_id = ? OR parent_workflow_id = ?)", model.BranchStatusActive, wf, wf).
		Count(&branches).Error; err != nil {
		return nil, err
	}
	if branches > 0 {
		out = append(out, fmt.Sprintf("还有 %d 个进行中的分支关系：先关闭分支，再%s", branches, then))
	}

	var pending int64
	if err := db.Model(&model.ConfirmItem{}).Where("workflow_id = ? AND status = ?", wf, model.ConfirmStatusPending).Count(&pending).Error; err != nil {
		return nil, err
	}
	if pending > 0 {
		out = append(out, fmt.Sprintf("还有 %d 张待答复的确认卡：先在会话页答复或撤回，再%s", pending, then))
	}
	return out, nil
}

// quoteTitles 把几个名字写成「甲」「乙」等（最多列 limit 个）。
func quoteTitles(titles []string, limit int) string {
	var b strings.Builder
	for i, t := range titles {
		if i >= limit {
			fmt.Fprintf(&b, " 等 %d 个", len(titles))
			break
		}
		b.WriteString("「" + t + "」")
	}
	return b.String()
}

// trashConfirmName 是删除确认要求输入的名字：用户改过的会话名 > 最近一轮的标题 > 工作流编号。
func trashConfirmName(db *gorm.DB, wf string) (string, error) {
	var set model.SystemSetting
	switch err := db.Where("key = ?", trashCustomTitleKey+wf).Take(&set).Error; {
	case err == nil:
		if t := strings.TrimSpace(set.Value); t != "" {
			return t, nil
		}
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return "", err
	}
	var titles []string
	if err := db.Model(&model.FeedbackSession{}).
		Where("workflow_id = ? AND TRIM(title) <> ''", wf).
		Order("created_at DESC").Limit(1).Pluck("title", &titles).Error; err != nil {
		return "", err
	}
	if len(titles) > 0 {
		if t := strings.TrimSpace(titles[0]); t != "" {
			return t, nil
		}
	}
	return wf, nil
}

// ---------------------------------------------------------------------------
// 快照的写与读
// ---------------------------------------------------------------------------

// trashWriter 把记录逐条压进内存里的 gzip 流。
type trashWriter struct {
	buf bytes.Buffer
	gz  *gzip.Writer
	enc *json.Encoder
	// what 是写进「太大」提示里的对象（「这条会话」「这个群聊」）：会话与群聊回收站共用这个写入器。
	what string
}

func newTrashWriter() *trashWriter { return newTrashWriterFor("这条会话") }

func newTrashWriterFor(what string) *trashWriter {
	w := &trashWriter{what: what}
	w.gz = gzip.NewWriter(&w.buf)
	w.enc = json.NewEncoder(w.gz)
	w.enc.SetEscapeHTML(false)
	return w
}

func (w *trashWriter) put(kind string, v any) error {
	if err := w.enc.Encode(struct {
		T string `json:"t"`
		D any    `json:"d"`
	}{T: kind, D: v}); err != nil {
		return err
	}
	if w.buf.Len() > trashMaxPayloadBytes {
		return NewInvalidInputError(fmt.Sprintf("%s太大（压缩后超过 %d MB），放不进回收站；没有删除任何内容", w.what, trashMaxPayloadBytes>>20))
	}
	return nil
}

func (w *trashWriter) finish() ([]byte, error) {
	if err := w.gz.Close(); err != nil {
		return nil, err
	}
	return w.buf.Bytes(), nil
}

type trashMeta struct {
	Version    int       `json:"v"`
	WorkflowID string    `json:"workflow_id"`
	Title      string    `json:"title"`
	TrashedAt  time.Time `json:"trashed_at"`
}

// TrashInput 是移进回收站的参数。
type TrashInput struct {
	WorkflowID string
	// ConfirmName 是用户手动输入的会话名；必须与 PreviewWorkflowTrash 给出的 ConfirmName 一致。
	ConfirmName string
	// Now 留空取当前时间（测试用来固定时间）。
	Now time.Time
}

// TrashWorkflow 把一条已归档的会话整个搬进回收站（见本文件开头的不变量）。返回的条目不含快照正文。
func (s *Store) TrashWorkflow(ctx context.Context, in TrashInput) (*model.WorkflowTrash, error) {
	wf := strings.TrimSpace(in.WorkflowID)
	if wf == "" {
		return nil, NewInvalidInputError("缺少会话编号")
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	var entry model.WorkflowTrash
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var rounds int64
		if err := tx.Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Count(&rounds).Error; err != nil {
			return err
		}
		if rounds == 0 {
			return NewNotFoundError(fmt.Sprintf("没有找到会话 %q", wf))
		}
		blockers, err := trashBlockers(tx, wf)
		if err != nil {
			return err
		}
		if len(blockers) > 0 {
			return NewConflictError("现在不能删除这条会话："+strings.Join(blockers, "；"), 0)
		}
		name, err := trashConfirmName(tx, wf)
		if err != nil {
			return err
		}
		if strings.TrimSpace(in.ConfirmName) != name {
			return NewInvalidInputError("输入的会话名与要删除的会话不一致，没有删除任何内容")
		}

		w := newTrashWriter()
		if err := w.put(trashRecMeta, trashMeta{Version: trashFormatVersion, WorkflowID: wf, Title: name, TrashedAt: now}); err != nil {
			return err
		}
		entry = model.WorkflowTrash{WorkflowID: wf, Title: name, FormatVersion: trashFormatVersion, TrashedAt: now}

		// 最近一轮的主机与项目目录，给「最近删除」列表展示用。
		var latest model.FeedbackSession
		if err := tx.Select("project_directory", "host_name").Where("workflow_id = ?", wf).Order("created_at DESC").Take(&latest).Error; err != nil {
			return err
		}
		entry.ProjectDirectory, entry.HostName = latest.ProjectDirectory, latest.HostName

		var batch []model.FeedbackSession
		if err := tx.Where("workflow_id = ?", wf).FindInBatches(&batch, trashBatchRows, func(_ *gorm.DB, _ int) error {
			for i := range batch {
				entry.Rounds++
				entry.Images += len(batch[i].Images)
				if err := w.put(trashRecSession, &batch[i]); err != nil {
					return err
				}
			}
			return nil
		}).Error; err != nil {
			return err
		}

		var queued []model.QueuedFeedback
		if err := tx.Where("workflow_id = ?", wf).FindInBatches(&queued, trashBatchRows, func(_ *gorm.DB, _ int) error {
			for i := range queued {
				entry.Queued++
				entry.Images += len(queued[i].Images)
				if err := w.put(trashRecQueued, &queued[i]); err != nil {
					return err
				}
			}
			return nil
		}).Error; err != nil {
			return err
		}

		var phase model.WorkflowPhaseState
		switch err := tx.Where("workflow_id = ?", wf).Take(&phase).Error; {
		case err == nil:
			if err := w.put(trashRecPhase, &phase); err != nil {
				return err
			}
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return err
		}
		var checkpoints []model.WorkflowCheckpoint
		if err := tx.Where("workflow_id = ?", wf).Order("id").Find(&checkpoints).Error; err != nil {
			return err
		}
		for i := range checkpoints {
			if err := w.put(trashRecCheckpoint, &checkpoints[i]); err != nil {
				return err
			}
		}
		var notes []model.WorkflowNote
		if err := tx.Where("workflow_id = ?", wf).Order("id").Find(&notes).Error; err != nil {
			return err
		}
		for i := range notes {
			if err := w.put(trashRecNote, &notes[i]); err != nil {
				return err
			}
		}
		var draft model.WorkflowDraft
		switch err := tx.Where("workflow_id = ?", wf).Take(&draft).Error; {
		case err == nil:
			if err := w.put(trashRecDraft, &draft); err != nil {
				return err
			}
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return err
		}
		var draftImages []model.DraftImage
		if err := tx.Where("workflow_id = ?", wf).Find(&draftImages).Error; err != nil {
			return err
		}
		for i := range draftImages {
			if err := w.put(trashRecDraftImage, &draftImages[i]); err != nil {
				return err
			}
		}
		var title model.SystemSetting
		switch err := tx.Where("key = ?", trashCustomTitleKey+wf).Take(&title).Error; {
		case err == nil:
			if err := w.put(trashRecTitle, &title); err != nil {
				return err
			}
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return err
		}
		var hostOverride model.SystemSetting
		switch err := tx.Where("key = ?", WorkflowHostOverridePrefix+wf).Take(&hostOverride).Error; {
		case err == nil:
			if err := w.put(trashRecHost, &hostOverride); err != nil {
				return err
			}
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return err
		}

		payload, err := w.finish()
		if err != nil {
			return err
		}
		if len(payload) > trashMaxPayloadBytes {
			return NewInvalidInputError(fmt.Sprintf("这条会话太大（压缩后超过 %d MB），放不进回收站；没有删除任何内容", trashMaxPayloadBytes>>20))
		}
		entry.SizeBytes = int64(len(payload))
		entry.ExpiresAt = now.Add(time.Duration(TrashRetentionDays()) * 24 * time.Hour)
		entry.Payload = payload
		if err := tx.Create(&entry).Error; err != nil {
			return err
		}

		// 原表里删干净：与 DeleteFeedbackSession 在「工作流清空」时清理的那几张一致，再加上追加指令。
		for _, m := range workflowSessionTables() {
			if err := tx.Where("workflow_id = ?", wf).Delete(m).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("key = ?", WorkflowHostOverridePrefix+wf).Delete(&model.SystemSetting{}).Error; err != nil {
			return err
		}
		return tx.Where("key = ?", trashCustomTitleKey+wf).Delete(&model.SystemSetting{}).Error
	})
	if err != nil {
		return nil, err
	}
	entry.Payload = nil
	return &entry, nil
}

// ListWorkflowTrash 按删除时间倒序列出回收站（不读快照正文）。
func (s *Store) ListWorkflowTrash(ctx context.Context) ([]model.WorkflowTrash, error) {
	var out []model.WorkflowTrash
	if err := s.db.WithContext(ctx).Omit("payload").Order("trashed_at DESC, id DESC").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// TrashRestoreResult 是恢复的结果。
type TrashRestoreResult struct {
	WorkflowID string `json:"workflow_id"`
	Title      string `json:"title"`
	Rounds     int    `json:"rounds"`
	Queued     int    `json:"queued"`
	// Merged 为真表示恢复时这个工作流编号已经有新的会话了（例如删除之后智能体又用同一个编号开了新会话）：
	// 老轮次按原来的时间并回去；已有的阶段状态、草稿、会话名一律保留（不被快照覆盖）。
	Merged bool `json:"merged"`
}

// trashRecIn 是读快照时的一条记录。
type trashRecIn struct {
	T string          `json:"t"`
	D json.RawMessage `json:"d"`
}

// RestoreWorkflowTrash 把回收站里的一条原样放回去（轮次保持归档状态，仍在归档库里），并删掉回收站条目。
func (s *Store) RestoreWorkflowTrash(ctx context.Context, id uint) (*TrashRestoreResult, error) {
	var res TrashRestoreResult
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var entry model.WorkflowTrash
		if err := tx.Where("id = ?", id).Take(&entry).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return NewNotFoundError("回收站里没有这一条（可能已经恢复，或保留期满被清理了）")
			}
			return err
		}
		if entry.FormatVersion != trashFormatVersion {
			return NewInvalidInputError(fmt.Sprintf("这一条的快照格式（v%d）当前版本不认识，没有恢复", entry.FormatVersion))
		}
		wf := entry.WorkflowID
		gz, err := gzip.NewReader(bytes.NewReader(entry.Payload))
		if err != nil {
			return NewInvalidInputError("这一条的快照已损坏，没有恢复")
		}
		defer gz.Close()

		var existing int64
		if err := tx.Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Count(&existing).Error; err != nil {
			return err
		}
		res = TrashRestoreResult{WorkflowID: wf, Title: entry.Title, Merged: existing > 0}

		dec := json.NewDecoder(gz)
		sawMeta := false
		for {
			var rec trashRecIn
			if err := dec.Decode(&rec); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return NewInvalidInputError("这一条的快照已损坏，没有恢复")
			}
			if rec.T == trashRecMeta {
				var m trashMeta
				if err := json.Unmarshal(rec.D, &m); err != nil || m.WorkflowID != wf || m.Version != trashFormatVersion {
					return NewInvalidInputError("这一条的快照与回收站记录对不上，没有恢复")
				}
				sawMeta = true
				continue
			}
			if !sawMeta {
				return NewInvalidInputError("这一条的快照缺少开头信息，没有恢复")
			}
			if err := restoreTrashRecord(tx, wf, &rec, &res); err != nil {
				return err
			}
		}
		if !sawMeta {
			return NewInvalidInputError("这一条的快照是空的，没有恢复")
		}
		return tx.Delete(&model.WorkflowTrash{}, entry.ID).Error
	})
	if err != nil {
		return nil, err
	}
	s.markSessionsForReindex()
	return &res, nil
}

// markSessionsForReindex 让全文检索索引尽快重新核对「会话」与「用户追加」这两类：恢复回来的轮次与收件箱行是按列以 map 插入的，
// GORM 回调认不出主键，不会自己把它们标成待索引（不处理的话要等周期性对账，最多十分钟后才搜得到）。
func (s *Store) markSessionsForReindex() {
	if e := s.search; e != nil && e.enabled.Load() {
		e.markDirty(SearchKindSession, nil, true)
		e.markDirty(SearchKindMessage, nil, true)
	}
}

// restoreTrashRecord 把快照里的一条记录放回原表。每条记录的工作流编号都必须与回收站条目一致，
// 快照里夹带别的工作流的行一律拒绝（不让损坏或被篡改的快照写进别人的会话）。
func restoreTrashRecord(tx *gorm.DB, wf string, rec *trashRecIn, res *TrashRestoreResult) error {
	switch rec.T {
	case trashRecSession:
		var v model.FeedbackSession
		if err := json.Unmarshal(rec.D, &v); err != nil || v.WorkflowID != wf {
			return NewInvalidInputError("这一条的快照里有对不上的轮次，没有恢复")
		}
		if err := insertExact(tx, &v, false, false); err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint failed") {
				return NewConflictError("库里已经有同编号的轮次，无法恢复这一条", 0)
			}
			return err
		}
		res.Rounds++
	case trashRecQueued:
		var v model.QueuedFeedback
		if err := json.Unmarshal(rec.D, &v); err != nil || v.WorkflowID != wf {
			return NewInvalidInputError("这一条的快照里有对不上的追加指令，没有恢复")
		}
		if err := insertExact(tx, &v, true, false); err != nil { // 编号交给库重新分配：库里自增编号可能已被别的行占了
			return err
		}
		res.Queued++
	case trashRecPhase:
		var v model.WorkflowPhaseState
		if err := json.Unmarshal(rec.D, &v); err != nil || v.WorkflowID != wf {
			return NewInvalidInputError("这一条的快照里有对不上的阶段状态，没有恢复")
		}
		return insertExact(tx, &v, false, true) // 已有同编号的（新会话产生的）保留，不覆盖
	case trashRecCheckpoint:
		var v model.WorkflowCheckpoint
		if err := json.Unmarshal(rec.D, &v); err != nil || v.WorkflowID != wf {
			return NewInvalidInputError("这一条的快照里有对不上的检查点，没有恢复")
		}
		return insertExact(tx, &v, true, false)
	case trashRecNote:
		var v model.WorkflowNote
		if err := json.Unmarshal(rec.D, &v); err != nil || v.WorkflowID != wf {
			return NewInvalidInputError("这一条的快照里有对不上的备忘，没有恢复")
		}
		return insertExact(tx, &v, true, false)
	case trashRecDraft:
		var v model.WorkflowDraft
		if err := json.Unmarshal(rec.D, &v); err != nil || v.WorkflowID != wf {
			return NewInvalidInputError("这一条的快照里有对不上的草稿，没有恢复")
		}
		return insertExact(tx, &v, false, true)
	case trashRecDraftImage:
		var v model.DraftImage
		if err := json.Unmarshal(rec.D, &v); err != nil || v.WorkflowID != wf {
			return NewInvalidInputError("这一条的快照里有对不上的草稿图片，没有恢复")
		}
		return insertExact(tx, &v, false, true)
	case trashRecTitle:
		var v model.SystemSetting
		if err := json.Unmarshal(rec.D, &v); err != nil || v.Key != trashCustomTitleKey+wf {
			return NewInvalidInputError("这一条的快照里有对不上的会话名，没有恢复")
		}
		return insertExact(tx, &v, false, true)
	case trashRecHost:
		var v model.SystemSetting
		if err := json.Unmarshal(rec.D, &v); err != nil || v.Key != WorkflowHostOverridePrefix+wf {
			return NewInvalidInputError("这一条的快照里有对不上的主机设置，没有恢复")
		}
		return insertExact(tx, &v, false, true) // 已有的（新会话里重新设的）保留，不覆盖
	default:
		// 不认识的记录类型：忽略（新版本写的快照被旧版本读到时，多出来的类型不应让恢复整体失败）。
	}
	return nil
}

// insertExact 把一个 GORM 模型原样插入，包括零值。直接用结构体 Create，带 default 标签的列遇到零值会被悄悄换成默认值
// （例如轮次里 wait_countdown_seconds = 0 会变成 -1），恢复就不是「原样」了；这里按列取值、以 map 插入绕开它。
// skipAutoPK 为真时不带自增主键（让库重新分配）；ignoreConflict 为真时主键冲突就跳过（已有的行优先）。
func insertExact(tx *gorm.DB, v any, skipAutoPK, ignoreConflict bool) error {
	stmt := &gorm.Statement{DB: tx}
	if err := stmt.Parse(v); err != nil {
		return err
	}
	rv := reflect.Indirect(reflect.ValueOf(v))
	cols := make(map[string]any, len(stmt.Schema.Fields))
	for _, f := range stmt.Schema.Fields {
		if f.DBName == "" || !f.Creatable {
			continue
		}
		if skipAutoPK && f.PrimaryKey && f.AutoIncrement {
			continue
		}
		val, _ := f.ValueOf(context.Background(), rv)
		cols[f.DBName] = val
	}
	q := tx.Table(stmt.Schema.Table)
	if ignoreConflict {
		q = q.Clauses(clause.OnConflict{DoNothing: true})
	}
	return q.Create(cols).Error
}

// PurgeExpiredWorkflowTrash 彻底清理保留期已满的条目，返回被清理的条目（不含快照正文，供记审计）。
func (s *Store) PurgeExpiredWorkflowTrash(ctx context.Context, now time.Time) ([]model.WorkflowTrash, error) {
	var gone []model.WorkflowTrash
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
		return tx.Where("id IN ?", ids).Delete(&model.WorkflowTrash{}).Error
	})
	if err != nil {
		return nil, err
	}
	return gone, nil
}
