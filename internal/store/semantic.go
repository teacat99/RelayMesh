package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 语义检索（#266 步骤 2b）的存储层：运行设置、勾选的项目、候选条目的对账、回源取文本、向量块的读写、命中的回源校验。
//
// 切块 / 量化 / 凭据隐去 / 流水线都在 internal/semantic；这里只管数据库，并与词法检索共用「条目与范围」的口径：
//   - 条目的文本来自词法索引同一批 build*Rows（所以「什么算一条内容的正文」只有一份定义）；
//   - 范围用 resolveSearchScope / searchScopeSets.allows（项目成员、群的归属、归档），语义命中只会比词法命中更少，不会更多。
//
// 群消息单条太短，语义很弱：按「会话 + 段号」成段（每段 SemanticChatSegment 条消息），一段是一个条目，ref = "<会话 ID>/<段号>"。

// SemanticChatSegment 是一段群消息的条数。消息发出后不可改，所以写满的段版本戳恒定，只有最后一段随新消息变化。
const SemanticChatSegment = 200

// SemanticRunKey 是语义检索运行设置在 system_settings 里的键（值是 JSON，见 SemanticRun）。
const SemanticRunKey = "search_semantic_run"

// SemanticRun 是语义检索的运行设置：总开关、暂停、允许外发的内容类型。
// 勾选的项目在 embed_projects 表里，不在这里。默认全部关闭（总开关关、没有项目），类型默认五类都发（Q145）。
type SemanticRun struct {
	Enabled bool `json:"enabled"`
	Paused  bool `json:"paused"`
	// PauseReason 非空表示是「自动暂停」（外呼失败等需要人处理的原因，已打码，可直接展示）；空 = 用户自己暂停的。
	PauseReason string   `json:"pause_reason,omitempty"`
	Kinds       []string `json:"kinds"`
}

// DefaultSemanticRun 是从未保存过设置时的值：总开关关，类型是最初的五类（见 semanticDefaultKinds；「用户追加」要自己勾选）。
func DefaultSemanticRun() SemanticRun {
	return SemanticRun{Kinds: append([]string(nil), semanticDefaultKinds...)}
}

// NormalizeSemanticKinds 只留合法类型，按 SearchKinds 的顺序去重；不认识的类型返回错误。
func NormalizeSemanticKinds(kinds []string) ([]string, error) {
	want := map[string]bool{}
	for _, k := range kinds {
		k = strings.TrimSpace(k)
		valid := false
		for _, v := range SearchKinds {
			if v == k {
				valid = true
			}
		}
		if !valid {
			return nil, NewInvalidInputError("不认识的内容类型：" + k)
		}
		want[k] = true
	}
	out := make([]string, 0, len(want))
	for _, k := range SearchKinds {
		if want[k] {
			out = append(out, k)
		}
	}
	return out, nil
}

func decodeSemanticRun(raw string) SemanticRun {
	run := DefaultSemanticRun()
	if strings.TrimSpace(raw) == "" {
		return run
	}
	var got SemanticRun
	got.Kinds = nil
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		return run
	}
	run.Enabled, run.Paused, run.PauseReason = got.Enabled, got.Paused, got.PauseReason
	if !run.Paused {
		run.PauseReason = ""
	}
	if got.Kinds != nil {
		if k, err := NormalizeSemanticKinds(got.Kinds); err == nil {
			run.Kinds = k
		}
	}
	return run
}

// GetSemanticRun 读运行设置；从未保存过返回默认值。
func (s *Store) GetSemanticRun(ctx context.Context) (SemanticRun, error) {
	var rec model.SystemSetting
	err := s.db.WithContext(ctx).Where("key = ?", SemanticRunKey).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return DefaultSemanticRun(), nil
		}
		return SemanticRun{}, err
	}
	return decodeSemanticRun(rec.Value), nil
}

// UpdateSemanticRun 在一个事务里「读—改—写」；mutate 返回的新值经类型规整后写入，validate 不通过就不写。
func (s *Store) UpdateSemanticRun(ctx context.Context, mutate func(SemanticRun) SemanticRun, validate func(SemanticRun) error) (SemanticRun, error) {
	var out SemanticRun
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		cur := DefaultSemanticRun()
		var rec model.SystemSetting
		if err := tx.Where("key = ?", SemanticRunKey).First(&rec).Error; err == nil {
			cur = decodeSemanticRun(rec.Value)
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		next := mutate(cur)
		kinds, err := NormalizeSemanticKinds(next.Kinds)
		if err != nil {
			return err
		}
		next.Kinds = kinds
		if validate != nil {
			if err := validate(next); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if err := tx.Save(&model.SystemSetting{Key: SemanticRunKey, Value: string(raw), UpdatedAt: time.Now()}).Error; err != nil {
			return err
		}
		out = next
		return nil
	})
	return out, err
}

// ---- 勾选的项目 ----

// SemanticProjectIDs 返回勾选了语义检索的项目 ID（升序）。
func (s *Store) SemanticProjectIDs(ctx context.Context) ([]uint, error) {
	var ids []uint
	if err := s.db.WithContext(ctx).Model(&model.EmbedProject{}).Order("project_id ASC").Pluck("project_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// PruneSemanticProjects 去掉已经不存在的项目的勾选（项目被删除后留下的悬空记录），返回被去掉的 ID。
func (s *Store) PruneSemanticProjects(ctx context.Context) ([]uint, error) {
	var gone []uint
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Model(&model.EmbedProject{}).
			Where("project_id NOT IN (?)", tx.Model(&model.Project{}).Select("id")).
			Pluck("project_id", &gone).Error; err != nil {
			return err
		}
		if len(gone) == 0 {
			return nil
		}
		return tx.Where("project_id IN ?", gone).Delete(&model.EmbedProject{}).Error
	})
	return gone, err
}

// SetSemanticProjectIDs 把勾选的项目整体换成 ids（去重）；每个 ID 都必须是存在的项目。返回新增与移除的 ID。
func (s *Store) SetSemanticProjectIDs(ctx context.Context, ids []uint) (added, removed []uint, err error) {
	want := map[uint]bool{}
	for _, id := range ids {
		if id == 0 {
			return nil, nil, NewInvalidInputError("项目 ID 不合法")
		}
		want[id] = true
	}
	err = s.WithTx(ctx, func(tx *gorm.DB) error {
		for id := range want {
			var n int64
			if err := tx.Model(&model.Project{}).Where("id = ?", id).Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				return NewInvalidInputError("项目不存在：" + strconv.FormatUint(uint64(id), 10))
			}
		}
		var cur []uint
		if err := tx.Model(&model.EmbedProject{}).Pluck("project_id", &cur).Error; err != nil {
			return err
		}
		have := map[uint]bool{}
		for _, id := range cur {
			have[id] = true
			if !want[id] {
				removed = append(removed, id)
			}
		}
		for id := range want {
			if !have[id] {
				added = append(added, id)
			}
		}
		if len(removed) > 0 {
			if err := tx.Where("project_id IN ?", removed).Delete(&model.EmbedProject{}).Error; err != nil {
				return err
			}
		}
		now := time.Now()
		for _, id := range added {
			if err := tx.Create(&model.EmbedProject{ProjectID: id, EnabledAt: now}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	sort.Slice(added, func(i, j int) bool { return added[i] < added[j] })
	sort.Slice(removed, func(i, j int) bool { return removed[i] < removed[j] })
	return added, removed, err
}

// ---- 对账：哪些条目在范围内 ----

// SemanticKey 是「类型 + ref」。
type SemanticKey struct{ Kind, Ref string }

// SemanticSourceInfo 是一个在范围内的候选条目：版本戳、归属快照、体积。
type SemanticSourceInfo struct {
	FP             string
	WorkflowID     string
	ProjectID      uint
	ConversationID string
	Chars          int64 // 标题 + 正文的大致字符数（SQL 里 length 求和，用来估算 token）
	// Owners 是这个条目属于哪些项目（升序）：设置页据此把条目按项目统计。
	// 它只用于统计展示，不参与同意范围的判断（范围由 SemanticEligible 的入参与 ProjectID / WorkflowID / ConversationID 决定）。
	// 文档的归属是它的项目；任务是板所属的项目与所在工作流的成员项目；确认项与会话汇报是工作流的成员项目；群消息段是群的成员项目。
	Owners []uint
}

// SemanticSet 是 类型 → ref → 信息。
type SemanticSet map[string]map[string]SemanticSourceInfo

// Count 返回条目总数。
func (set SemanticSet) Count() int {
	n := 0
	for _, m := range set {
		n += len(m)
	}
	return n
}

type semElig struct {
	Ref            string
	FP             string
	WorkflowID     string
	ProjectID      uint
	BoardKey       string
	ConversationID string
	Chars          int64
}

func isAppNotFound(err error) bool {
	var ae *AppError
	return errors.As(err, &ae) && ae.Kind == ErrNotFound
}

// semanticOwners 记下每个工作流、每个群分别属于哪些项目（升序）。
type semanticOwners struct {
	wfs, groups map[string][]uint
}

// semanticScopeUnion 是若干项目的范围之并：项目 ID、成员工作流、成员群。不存在的项目被跳过（并返回出来，调用方可清理）。
// 同时记下工作流与群各属于哪些项目（owners），给设置页按项目统计用。
func (s *Store) semanticScopeUnion(ctx context.Context, projectIDs []uint) (pids []uint, wfs, groups []string, missing []uint, owners semanticOwners, err error) {
	owners = semanticOwners{wfs: map[string][]uint{}, groups: map[string][]uint{}}
	wfSet, grSet := map[string]bool{}, map[string]bool{}
	seen := map[uint]bool{}
	for _, pid := range projectIDs {
		if seen[pid] {
			continue
		}
		seen[pid] = true
		sc, e := s.resolveSearchScope(ctx, SearchQuery{ProjectID: pid})
		if e != nil {
			if isAppNotFound(e) {
				missing = append(missing, pid)
				continue
			}
			return nil, nil, nil, nil, semanticOwners{}, e
		}
		pids = append(pids, pid)
		for w := range sc.workflows {
			wfSet[w] = true
			owners.wfs[w] = append(owners.wfs[w], pid)
		}
		for g := range sc.groups {
			grSet[g] = true
			owners.groups[g] = append(owners.groups[g], pid)
		}
	}
	for w := range wfSet {
		wfs = append(wfs, w)
	}
	for g := range grSet {
		groups = append(groups, g)
	}
	sort.Strings(wfs)
	sort.Strings(groups)
	for _, m := range []map[string][]uint{owners.wfs, owners.groups} {
		for k, ids := range m {
			sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
			m[k] = ids
		}
	}
	return pids, wfs, groups, missing, owners, nil
}

// ownersOf 汇总一个候选条目属于哪些项目（升序、去重）。
func (o semanticOwners) ownersOf(kind string, info SemanticSourceInfo) []uint {
	set := map[uint]bool{}
	add := func(ids ...uint) {
		for _, id := range ids {
			if id > 0 {
				set[id] = true
			}
		}
	}
	switch kind {
	case SearchKindDoc:
		add(info.ProjectID)
	case SearchKindTask:
		add(info.ProjectID)
		add(o.wfs[info.WorkflowID]...)
	case SearchKindConfirm, SearchKindSession, SearchKindMessage:
		add(o.wfs[info.WorkflowID]...)
	case SearchKindChat:
		add(o.groups[info.ConversationID]...)
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]uint, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// SemanticEligible 列出「已勾选项目的范围 ∩ 允许类型」内的全部候选条目（不含已归档的内容）。
// 这是同意范围（V2）的唯一来源：流水线只会处理这里出现的条目。
func (s *Store) SemanticEligible(ctx context.Context, kinds []string, projectIDs []uint) (SemanticSet, error) {
	out := SemanticSet{}
	if len(kinds) == 0 || len(projectIDs) == 0 {
		return out, nil
	}
	pids, wfs, groups, _, owners, err := s.semanticScopeUnion(ctx, projectIDs)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, k := range kinds {
		want[k] = true
	}
	for _, kind := range SearchKinds {
		if !want[kind] {
			continue
		}
		var set map[string]SemanticSourceInfo
		switch kind {
		case SearchKindDoc:
			set, err = s.eligibleDocs(ctx, pids)
		case SearchKindTask:
			set, err = s.eligibleTasks(ctx, pids, wfs)
		case SearchKindConfirm:
			set, err = s.eligibleByWorkflow(ctx, SearchKindConfirm, wfs, "", "(length(IFNULL(d.title,''))+length(IFNULL(d.body,''))+length(IFNULL(d.options_json,''))+length(IFNULL(d.answer_json,'')))")
		case SearchKindSession:
			set, err = s.eligibleByWorkflow(ctx, SearchKindSession, wfs, "d.status <> 'archived'", "(length(IFNULL(d.title,''))+length(IFNULL(d.summary,''))+length(IFNULL(d.response_text,''))+length(IFNULL(d.user_messages,'')))")
		case SearchKindMessage:
			set, err = s.eligibleByWorkflow(ctx, SearchKindMessage, wfs, "", "(length(IFNULL(d.response_text,''))+length(IFNULL(d.user_messages,'')))")
		case SearchKindChat:
			set, err = s.eligibleChat(ctx, groups)
		}
		if err != nil {
			return nil, err
		}
		if len(set) > 0 {
			for ref, info := range set {
				info.Owners = owners.ownersOf(kind, info)
				set[ref] = info
			}
			out[kind] = set
		}
	}
	return out, nil
}

func (s *Store) eligibleDocs(ctx context.Context, pids []uint) (map[string]SemanticSourceInfo, error) {
	out := map[string]SemanticSourceInfo{}
	if len(pids) == 0 {
		return out, nil
	}
	src := searchSourceOf(SearchKindDoc)
	var rows []semElig
	err := s.db.WithContext(ctx).Table(src.table+" AS d").
		Select(src.refExpr()+" AS ref, ("+src.fp+") AS fp, d.workflow_id AS workflow_id, d.project_id AS project_id, "+
			"(length(IFNULL(d.title,''))+length(IFNULL(d.body,''))+length(IFNULL(d.path,''))) AS chars").
		Where(src.live).Where("d.status <> ?", model.DocStatusArchived).Where("d.project_id IN ?", pids).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.Ref] = SemanticSourceInfo{FP: r.FP, WorkflowID: r.WorkflowID, ProjectID: r.ProjectID, Chars: r.Chars}
	}
	return out, nil
}

func (s *Store) eligibleTasks(ctx context.Context, pids []uint, wfs []string) (map[string]SemanticSourceInfo, error) {
	out := map[string]SemanticSourceInfo{}
	src := searchSourceOf(SearchKindTask)
	sel := src.refExpr() + " AS ref, (" + src.fp + ") AS fp, d.workflow_id AS workflow_id, IFNULL(d.board_key,'') AS board_key, " +
		"(length(IFNULL(d.title,''))+length(IFNULL(d.labels,''))+length(IFNULL(d.description,''))+length(IFNULL(d.progress,''))+length(IFNULL(d.conclusion,''))) AS chars"
	add := func(rows []semElig) {
		for _, r := range rows {
			var pid uint
			if p, _, ok := ParseBoardKey(r.BoardKey); ok && p > 0 {
				pid = p
			}
			out[r.Ref] = SemanticSourceInfo{FP: r.FP, WorkflowID: r.WorkflowID, ProjectID: pid, Chars: r.Chars}
		}
	}
	for _, chunk := range archiveChunks(wfs) {
		var rows []semElig
		if err := s.db.WithContext(ctx).Table(src.table+" AS d").Select(sel).Where("d.workflow_id IN ?", chunk).Scan(&rows).Error; err != nil {
			return nil, err
		}
		add(rows)
	}
	if len(pids) > 0 {
		keys := make([]string, 0, len(pids))
		for _, p := range pids {
			keys = append(keys, ProjectBoardKey(p))
		}
		var rows []semElig
		if err := s.db.WithContext(ctx).Table(src.table+" AS d").Select(sel).Where("d.board_key IN ?", keys).Scan(&rows).Error; err != nil {
			return nil, err
		}
		add(rows)
	}
	return out, nil
}

func (s *Store) eligibleByWorkflow(ctx context.Context, kind string, wfs []string, extraWhere, charsExpr string) (map[string]SemanticSourceInfo, error) {
	out := map[string]SemanticSourceInfo{}
	src := searchSourceOf(kind)
	for _, chunk := range archiveChunks(wfs) {
		var rows []semElig
		q := s.db.WithContext(ctx).Table(src.table+" AS d").
			Select(src.refExpr()+" AS ref, ("+src.fp+") AS fp, d.workflow_id AS workflow_id, "+charsExpr+" AS chars").
			Where("d.workflow_id IN ?", chunk)
		if src.live != "" {
			q = q.Where(src.live)
		}
		if extraWhere != "" {
			q = q.Where(extraWhere)
		}
		if err := q.Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.Ref] = SemanticSourceInfo{FP: r.FP, WorkflowID: r.WorkflowID, Chars: r.Chars}
		}
	}
	return out, nil
}

type semChatSeg struct {
	ConversationID string
	Seg            int64
	N              int64
	Mx             int64
	Bl             int64
}

func (s *Store) eligibleChat(ctx context.Context, groups []string) (map[string]SemanticSourceInfo, error) {
	out := map[string]SemanticSourceInfo{}
	for _, chunk := range archiveChunks(groups) {
		var active []string
		if err := s.db.WithContext(ctx).Model(&model.Conversation{}).
			Where("id IN ? AND archived_at IS NULL", chunk).Pluck("id", &active).Error; err != nil {
			return nil, err
		}
		if len(active) == 0 {
			continue
		}
		var segs []semChatSeg
		err := s.db.WithContext(ctx).Table("chat_messages AS d").
			Select("d.conversation_id AS conversation_id, d.seq / ? AS seg, COUNT(*) AS n, MAX(d.seq) AS mx, SUM(length(d.body)) AS bl", SemanticChatSegment).
			Where("d.kind = ? AND d.body <> '' AND d.conversation_id IN ?", model.ChatKindText, active).
			Group("d.conversation_id, d.seq / " + strconv.Itoa(SemanticChatSegment)).
			Scan(&segs).Error
		if err != nil {
			return nil, err
		}
		for _, g := range segs {
			ref := g.ConversationID + "/" + strconv.FormatInt(g.Seg, 10)
			out[ref] = SemanticSourceInfo{
				FP:             fmt.Sprintf("%d|%d|%d", g.N, g.Mx, g.Bl),
				ConversationID: g.ConversationID,
				Chars:          g.Bl + g.N*8, // 每条消息还要加「发送者：」前缀
			}
		}
	}
	return out, nil
}

// ---- 条目与向量块的读写 ----

// SemanticEntries 返回库里全部已处理条目（不含向量），类型 → ref → 条目。
func (s *Store) SemanticEntries(ctx context.Context) (map[string]map[string]model.EmbedEntry, error) {
	var rows []model.EmbedEntry
	if err := s.db.WithContext(ctx).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]map[string]model.EmbedEntry{}
	for _, e := range rows {
		m := out[e.Kind]
		if m == nil {
			m = map[string]model.EmbedEntry{}
			out[e.Kind] = m
		}
		m[e.Ref] = e
	}
	return out, nil
}

// SemanticDeleteEntries 删除条目及其全部向量块（在一个事务里）。
func (s *Store) SemanticDeleteEntries(ctx context.Context, keys []SemanticKey) error {
	if len(keys) == 0 {
		return nil
	}
	byKind := map[string][]string{}
	for _, k := range keys {
		byKind[k.Kind] = append(byKind[k.Kind], k.Ref)
	}
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		for kind, refs := range byKind {
			for _, chunk := range archiveChunks(refs) {
				if err := tx.Where("kind = ? AND ref IN ?", kind, chunk).Delete(&model.EmbedChunk{}).Error; err != nil {
					return err
				}
				if err := tx.Where("kind = ? AND ref IN ?", kind, chunk).Delete(&model.EmbedEntry{}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// SemanticClear 删除全部条目与向量块（不动勾选的项目与运行设置），返回删掉的条目数与块数。
func (s *Store) SemanticClear(ctx context.Context) (entries, chunks int64, err error) {
	err = s.WithTx(ctx, func(tx *gorm.DB) error {
		r := tx.Where("1 = 1").Delete(&model.EmbedChunk{})
		if r.Error != nil {
			return r.Error
		}
		chunks = r.RowsAffected
		r = tx.Where("1 = 1").Delete(&model.EmbedEntry{})
		if r.Error != nil {
			return r.Error
		}
		entries = r.RowsAffected
		return nil
	})
	return entries, chunks, err
}

// SemanticChunkVectors 返回一个条目现有的块，按块哈希索引：重新切块后，哈希相同的块直接复用向量，不再外发。
func (s *Store) SemanticChunkVectors(ctx context.Context, kind, ref string) (map[string]model.EmbedChunk, error) {
	var rows []model.EmbedChunk
	if err := s.db.WithContext(ctx).Where("kind = ? AND ref = ?", kind, ref).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]model.EmbedChunk, len(rows))
	for _, c := range rows {
		out[c.Hash] = c
	}
	return out, nil
}

// SemanticPut 在一个事务里换掉一个条目的全部向量块并写入条目（chunks 可以为空，比如 skipped）。
func (s *Store) SemanticPut(ctx context.Context, e model.EmbedEntry, chunks []model.EmbedChunk) error {
	if e.Kind == "" || e.Ref == "" {
		return NewInvalidInputError("条目缺少类型或 ref")
	}
	e.Chunks = len(chunks)
	e.UpdatedAt = time.Now()
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("kind = ? AND ref = ?", e.Kind, e.Ref).Delete(&model.EmbedChunk{}).Error; err != nil {
			return err
		}
		if len(chunks) > 0 {
			rows := make([]model.EmbedChunk, len(chunks))
			for i, c := range chunks {
				c.ID, c.Kind, c.Ref = 0, e.Kind, e.Ref
				rows[i] = c
			}
			if err := tx.CreateInBatches(&rows, 100).Error; err != nil {
				return err
			}
		}
		return tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&e).Error
	})
}

// SemanticTouchEntry 只更新条目的版本戳与归属快照（源行变了、文本没变：不外发、向量原样保留）。
// e.ChunkCap > 0 时一并记下「这个条目已经按这个单条上限处理过」（0 = 不动这一列）：
// 补后半部分被服务拒绝时靠它避免每一轮对账都重试。
func (s *Store) SemanticTouchEntry(ctx context.Context, e model.EmbedEntry) error {
	upd := map[string]any{
		"fp": e.FP, "workflow_id": e.WorkflowID, "project_id": e.ProjectID,
		"conversation_id": e.ConversationID, "updated_at": time.Now(),
	}
	if e.ChunkCap > 0 {
		upd["chunk_cap"] = e.ChunkCap
	}
	return s.db.WithContext(ctx).Model(&model.EmbedEntry{}).Where("kind = ? AND ref = ?", e.Kind, e.Ref).
		Updates(upd).Error
}

// SemanticStats 是向量库的体量。
type SemanticStats struct {
	Entries   int64 `json:"entries"`   // 已嵌入的条目（state=ok）
	Skipped   int64 `json:"skipped"`   // 判定为不嵌入的条目（内容太短）
	Failed    int64 `json:"failed"`    // 服务拒绝嵌入的条目（sig 以 failed| 开头）
	Chunks    int64 `json:"chunks"`    // 向量块总数
	StaleSig  int64 `json:"stale_sig"` // 签名与当前不同的条目（需要重建）
	VecBytes  int64 `json:"vec_bytes"` // 向量数据体积（按「块数 × 维度」折算，不含索引与行开销）
	Truncated int64 `json:"truncated"` // 超长被截断的条目
}

// semanticSigDims 取出签名「模型|维度」里的维度；格式不对返回 0。
func semanticSigDims(sig string) int64 {
	i := strings.LastIndex(sig, "|")
	if i < 0 {
		return 0
	}
	n, err := strconv.ParseInt(sig[i+1:], 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// SemanticStats 统计向量库；sig 是当前签名（model|dims）。
//
// 设置页每隔几秒、全局搜索每次打开都会调它，所以不碰向量表本身的数据页：
//   - 块总数用 COUNT(*)，SQLite 走覆盖索引（实测 10 万块约 1 ms）；
//   - 体积不用 SUM(length(vec))（要扫全表，10 万块、约 140 MB 时实测约 80 ms，还会把系统页缓存冲掉），
//     改为按签名汇总条目表里的块数，再乘签名里的维度（int8 向量每块正好 dims 字节）；条目表比向量表小两三个数量级。
func (s *Store) SemanticStats(ctx context.Context, sig string) (SemanticStats, error) {
	var st SemanticStats
	db := s.db.WithContext(ctx)

	var okRows []struct {
		Sig       string
		Entries   int64
		Chunks    int64
		Truncated int64
	}
	if err := db.Model(&model.EmbedEntry{}).
		Select("sig, COUNT(*) AS entries, IFNULL(SUM(chunks),0) AS chunks, IFNULL(SUM(CASE WHEN truncated THEN 1 ELSE 0 END),0) AS truncated").
		Where("state = ?", "ok").Group("sig").Scan(&okRows).Error; err != nil {
		return st, err
	}
	for _, r := range okRows {
		st.Entries += r.Entries
		st.Truncated += r.Truncated
		if r.Sig != sig {
			st.StaleSig += r.Entries
		}
		st.VecBytes += r.Chunks * semanticSigDims(r.Sig)
	}

	var skipRows []struct {
		Failed int
		N      int64
	}
	if err := db.Model(&model.EmbedEntry{}).
		Select("CASE WHEN sig LIKE 'failed|%' THEN 1 ELSE 0 END AS failed, COUNT(*) AS n").
		Where("state = ?", "skipped").Group("failed").Scan(&skipRows).Error; err != nil {
		return st, err
	}
	for _, r := range skipRows {
		if r.Failed == 1 {
			st.Failed += r.N
		} else {
			st.Skipped += r.N
		}
	}

	if err := db.Model(&model.EmbedChunk{}).Count(&st.Chunks).Error; err != nil {
		return st, err
	}
	return st, nil
}

// SemanticScan 把某个签名下全部「ok」条目及其向量块按条目分页读出来交给 fn（用于加载内存索引）。
// 每页只取一小批条目与它们的块，页与页之间释放数据库连接（SQLite 只有一条连接，一次性游标会把整个 Hub 的读写都挡住）；
// 内存占用与页大小成正比，而不是与向量库大小成正比。没有向量块的条目（异常残留）被跳过。
func (s *Store) SemanticScan(ctx context.Context, sig string, fn func(e model.EmbedEntry, chunks []model.EmbedChunk) error) error {
	const page = 100
	var lastKind, lastRef string
	first := true
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		q := s.db.WithContext(ctx).Where("state = ? AND sig = ?", "ok", sig)
		if !first {
			q = q.Where("(kind > ? OR (kind = ? AND ref > ?))", lastKind, lastKind, lastRef)
		}
		var entries []model.EmbedEntry
		if err := q.Order("kind ASC, ref ASC").Limit(page).Find(&entries).Error; err != nil {
			return err
		}
		if len(entries) == 0 {
			return nil
		}
		first = false
		lastKind, lastRef = entries[len(entries)-1].Kind, entries[len(entries)-1].Ref

		byKind := map[string][]string{}
		for _, e := range entries {
			byKind[e.Kind] = append(byKind[e.Kind], e.Ref)
		}
		grouped := map[SemanticKey][]model.EmbedChunk{}
		for kind, refs := range byKind {
			var cs []model.EmbedChunk
			if err := s.db.WithContext(ctx).Where("kind = ? AND ref IN ?", kind, refs).Order("seq ASC").Find(&cs).Error; err != nil {
				return err
			}
			for _, c := range cs {
				k := SemanticKey{c.Kind, c.Ref}
				grouped[k] = append(grouped[k], c)
			}
		}
		for _, e := range entries {
			cs := grouped[SemanticKey{e.Kind, e.Ref}]
			if len(cs) == 0 {
				continue
			}
			if err := fn(e, cs); err != nil {
				return err
			}
		}
		if len(entries) < page {
			return nil
		}
	}
}

// ---- 回源取文本 ----

// SemanticMessage 是一段群消息里的一条消息。
type SemanticMessage struct {
	ID        uint
	Seq       int64
	Sender    string
	Body      string
	CreatedAt time.Time
}

// SemanticText 是一个条目回源后的最新原文与归属，嵌入与回源校验共用。
type SemanticText struct {
	Kind, Ref, FP string

	// EmbedTitle 是嵌入时放在每块最前面的标题行（文档含路径与标签，会话汇报可能为空）；
	// Body 是正文。群消息段没有正文，用 Messages（按 Seq 升序）。
	EmbedTitle string
	Body       string
	Messages   []SemanticMessage

	// 归属与展示字段（与词法检索的命中同口径）。
	WorkflowID     string
	ProjectID      uint
	ConversationID string
	Seq            int64
	Path           string
	Status         string
	Sub            string
	DisplayTitle   string // 群消息段是群名
	Archived       bool
	UpdatedAt      time.Time
}

func (t *SemanticText) key() string { return searchRowKey(t.Kind, t.Ref) }

// ParseSemanticChatRef 拆开群消息段的 ref："<会话 ID>/<段号>"。
func ParseSemanticChatRef(ref string) (conversationID string, seg int64, ok bool) {
	i := strings.LastIndex(ref, "/")
	if i <= 0 || i == len(ref)-1 {
		return "", 0, false
	}
	n, err := strconv.ParseInt(ref[i+1:], 10, 64)
	if err != nil || n < 0 {
		return "", 0, false
	}
	return ref[:i], n, true
}

// SemanticLoad 回源读取一批条目的最新原文；找不到（已删除 / 不在了）的 ref 不出现在结果里。
func (s *Store) SemanticLoad(ctx context.Context, kind string, refs []string) ([]SemanticText, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if kind == SearchKindChat {
		return s.loadChatSegments(ctx, refs)
	}
	src := searchSourceOf(kind)
	if src == nil {
		return nil, NewInvalidInputError("不认识的内容类型：" + kind)
	}
	var out []SemanticText
	for _, chunk := range archiveChunks(refs) {
		rows, err := src.build(ctx, s.db, src, chunk)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, SemanticText{
				Kind: r.Kind, Ref: r.Ref, FP: r.FP,
				EmbedTitle: r.Title, Body: r.Body,
				WorkflowID: r.WorkflowID, ProjectID: r.ProjectID, ConversationID: r.ConversationID,
				Seq: r.Seq, Path: r.Path, Status: r.Status, Sub: r.Sub,
				DisplayTitle: r.DisplayTitle, Archived: r.Archived, UpdatedAt: r.UpdatedAt,
			})
		}
	}
	return out, nil
}

func (s *Store) loadChatSegments(ctx context.Context, refs []string) ([]SemanticText, error) {
	var out []SemanticText
	convCache := map[string]model.Conversation{}
	for _, ref := range refs {
		conv, seg, ok := ParseSemanticChatRef(ref)
		if !ok {
			continue
		}
		c, cached := convCache[conv]
		if !cached {
			var rows []model.Conversation
			if err := s.db.WithContext(ctx).Select("id", "title", "archived_at").Where("id = ?", conv).Find(&rows).Error; err != nil {
				return nil, err
			}
			if len(rows) == 0 {
				convCache[conv] = model.Conversation{}
				continue
			}
			c = rows[0]
			convCache[conv] = c
		}
		if c.ID == "" {
			continue // 群不存在了
		}
		var msgs []model.ChatMessage
		lo, hi := seg*SemanticChatSegment, (seg+1)*SemanticChatSegment
		if err := s.db.WithContext(ctx).
			Where("conversation_id = ? AND kind = ? AND body <> '' AND seq >= ? AND seq < ?", conv, model.ChatKindText, lo, hi).
			Order("seq ASC").Find(&msgs).Error; err != nil {
			return nil, err
		}
		if len(msgs) == 0 {
			continue
		}
		t := SemanticText{
			Kind: SearchKindChat, Ref: ref, EmbedTitle: "",
			ConversationID: conv, DisplayTitle: c.Title, Archived: c.ArchivedAt != nil,
		}
		var bl int64
		for _, m := range msgs {
			t.Messages = append(t.Messages, SemanticMessage{ID: m.ID, Seq: m.Seq, Sender: m.SenderRef, Body: m.Body, CreatedAt: m.CreatedAt})
			bl += int64(utf8.RuneCountInString(m.Body)) // 与 SQL 里 length()（字符数）同口径，否则对账会永远认为变了
			t.UpdatedAt = m.CreatedAt
		}
		last := msgs[len(msgs)-1]
		t.FP = fmt.Sprintf("%d|%d|%d", len(msgs), last.Seq, bl)
		out = append(out, t)
	}
	return out, nil
}

// ---- 范围与回源校验 ----

// SemanticScope 是一次查询解析好的可见范围，与词法检索同一套（项目成员、群的归属）。
type SemanticScope struct{ sc *searchScopeSets }

// SemanticScopeFor 解析范围：ProjectID 与 WorkflowID 都为空 = 全库（调用方必须自己确认调用者有全库权限）。
func (s *Store) SemanticScopeFor(ctx context.Context, q SearchQuery) (*SemanticScope, error) {
	sc, err := s.resolveSearchScope(ctx, q)
	if err != nil {
		return nil, err
	}
	return &SemanticScope{sc: sc}, nil
}

// SemanticScopeUnion 是若干已勾选项目的范围之并：流水线在外发前用它核对「这条内容此刻仍然属于某个已勾选的项目」（V2）。
// 没有项目（或项目都已不存在）时，范围什么都不放行。
func (s *Store) SemanticScopeUnion(ctx context.Context, projectIDs []uint) (*SemanticScope, error) {
	pids, wfs, groups, _, _, err := s.semanticScopeUnion(ctx, projectIDs)
	if err != nil {
		return nil, err
	}
	sc := &searchScopeSets{restrict: true, projects: map[uint]bool{}, workflows: map[string]bool{}, groups: map[string]bool{}}
	for _, p := range pids {
		sc.projects[p] = true
	}
	for _, w := range wfs {
		sc.workflows[w] = true
	}
	for _, g := range groups {
		sc.groups[g] = true
	}
	return &SemanticScope{sc: sc}, nil
}

// AllowsMeta 按「嵌入时记下的归属快照」判断一个条目在不在范围内（内存里先筛用；最终仍要回源再核）。
func (c *SemanticScope) AllowsMeta(kind, workflowID string, projectID uint, conversationID string) bool {
	return c.sc.allows(searchRow{Kind: kind, WorkflowID: workflowID, ProjectID: projectID, ConversationID: conversationID})
}

// SemanticVisible 回源读取候选条目的最新原文，按真实归属再核一遍范围、过滤已归档，只返回现在仍然可见的。
// 结果按 searchRowKey 风格的键（Kind + "\x00" + Ref，见 SemanticKeyOf）索引。
func (s *Store) SemanticVisible(ctx context.Context, scope *SemanticScope, cands []SemanticKey) (map[string]*SemanticText, error) {
	byKind := map[string][]string{}
	for _, c := range cands {
		byKind[c.Kind] = append(byKind[c.Kind], c.Ref)
	}
	out := map[string]*SemanticText{}
	for _, kind := range SearchKinds {
		refs := byKind[kind]
		if len(refs) == 0 {
			continue
		}
		texts, err := s.SemanticLoad(ctx, kind, refs)
		if err != nil {
			return nil, err
		}
		for i := range texts {
			t := texts[i]
			if t.Archived {
				continue
			}
			if !scope.sc.allows(searchRow{Kind: t.Kind, WorkflowID: t.WorkflowID, ProjectID: t.ProjectID, ConversationID: t.ConversationID}) {
				continue
			}
			out[t.key()] = &t
		}
	}
	return out, nil
}

// SemanticKeyOf 是 SemanticVisible 结果里用的键。
func SemanticKeyOf(kind, ref string) string { return searchRowKey(kind, ref) }
