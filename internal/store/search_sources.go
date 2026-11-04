package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 全文索引覆盖的六类内容（#266；「用户追加」是 #303 B 新增的一类）。
const (
	SearchKindDoc     = "doc"     // 项目文档（含路径、标签）
	SearchKindTask    = "task"    // 任务（标题、标签、说明、进度、结论）
	SearchKindConfirm = "confirm" // 确认项（标题、说明、选项、答复）
	SearchKindSession = "session" // 会话轮次（标题、汇报、答复、被「秒回」并进这一轮的用户追加）
	SearchKindMessage = "message" // 用户追加：收件箱里已被智能体读到的人工追加（含没有并进任何一轮的），见 searchMessageLive
	SearchKindChat    = "chat"    // 群消息
)

// SearchKinds 是全部类型，也是默认的查询范围与结果里的展示顺序。
var SearchKinds = []string{SearchKindDoc, SearchKindTask, SearchKindConfirm, SearchKindSession, SearchKindMessage, SearchKindChat}

// semanticDefaultKinds 是语义检索「允许外发的类型」在从未保存过设置时的默认值：最初的五类（Q145）。
// 「用户追加」是后来加的，默认不外发——要发，用户在设置里自己勾选（Q189）；已经保存过设置的实例里类型列表是显式的，不受这个默认值影响。
var semanticDefaultKinds = []string{SearchKindDoc, SearchKindTask, SearchKindConfirm, SearchKindSession, SearchKindChat}

// searchMaxIndexBytes 是单条内容进索引的上限：超出部分不入索引（回源校验与展示仍用完整原文）。
// 正常内容远低于它；这道上限只防「一条巨型文档把写索引的事务拖成几秒」。
const searchMaxIndexBytes = 1 << 20

// searchKindToken 是类型词条（写进 scope 列），查询用它把候选限定在某个类型。
func searchKindToken(kind string) string { return "k" + kind }

// searchHashToken 把一个任意字符串的主人（工作流 / 群）变成固定长度的字母数字词条：
// 词条里不能出现原文（可能含 FTS5 的特殊字符），截 12 个十六进制字符（48 位）足以让碰撞可以忽略；
// 即便碰撞，查询时还会按真实归属再核一遍（见 searchScopeSets.allows），不会因此越权。
func searchHashToken(prefix, id string) string {
	sum := sha256.Sum256([]byte(id))
	return prefix + hex.EncodeToString(sum[:6])
}

func searchWorkflowToken(workflowID string) string  { return searchHashToken("w", workflowID) }
func searchGroupToken(conversationID string) string { return searchHashToken("c", conversationID) }
func searchProjectToken(projectID uint) string {
	return "p" + strconv.FormatUint(uint64(projectID), 10)
}

// searchRow 是一行源数据变成索引条目所需的全部信息，加上查询时校验归属与展示用的字段。
// Title / Body 既是写进 FTS5 的文本，也是查询时回源校验（Plan.MatchesAll）与取片段用的原文。
type searchRow struct {
	Kind string
	Ref  string
	// FP 是源行的版本戳（SQL 表达式算出，对账时算的逐字相同）。
	FP     string
	Title  string
	Body   string
	Tokens []string // 范围词条（含类型词条）
	// Touched 决定新条目 rowid 的高位（越新越靠前）。
	Touched time.Time

	// 以下字段不入索引，只用于查询时的归属校验与结果展示。
	WorkflowID     string
	ProjectID      uint // 文档归属的项目；任务是所在项目板的项目
	ConversationID string
	Seq            int64
	Path           string
	Status         string
	Actor          string // 群消息的发送者
	Sub            string // 子类型：文档 / 任务 / 确认项的 kind，会话的 kind（notice 或空）
	DisplayTitle   string
	Archived       bool
	UpdatedAt      time.Time
}

// hash 是写进索引的文本的摘要：加载后摘要没变就不重写索引。
func (r searchRow) hash() string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(r.Title))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(r.Body))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.Join(r.Tokens, " ")))
	return strconv.FormatUint(h.Sum64(), 16)
}

// searchSource 描述一类内容怎么对账与加载。对账全部用 SQL 在库里做（三条集合查询：缺条目的、版本戳变了的、条目已无源行的），
// 不把整张表拉进内存，也不需要按主键顺序归并两个列表。
type searchSource struct {
	kind    string
	table   string
	pk      string // 主键列
	numeric bool   // 主键是整数（ref 是十进制文本）；否则是字符串
	// live 是源行「应该被索引」的条件（别名 d），如软删除过滤；空串 = 所有行。
	live string
	// fp 是版本戳 SQL 表达式（别名 d），必须是确定性的文本；空串 = 这类内容不可变，不做「变更」对账。
	fp string
	// cols 是加载时选的列（别名 d），空串 = d.*；会话要排除体积很大的 images。
	cols string
	// build 把加载到的行变成 searchRow。
	build func(ctx context.Context, db *gorm.DB, src *searchSource, refs []string) ([]searchRow, error)
}

// refExpr 是源行的 ref 的 SQL 写法（别名 d）。
func (src *searchSource) refExpr() string {
	if src.numeric {
		return "CAST(d." + src.pk + " AS TEXT)"
	}
	return "d." + src.pk
}

// entryPK 是条目 ref 对应源主键的 SQL 写法（别名 e），用于 ON d.pk = <entryPK>（走主键索引）。
func (src *searchSource) entryPK() string {
	if src.numeric {
		return "CAST(e.ref AS INTEGER)"
	}
	return "e.ref"
}

// cursorArg 把游标（上一批最后一个 ref）变成能与主键比较的参数；空串表示从头开始。
func (src *searchSource) cursorArg(after string) any {
	if !src.numeric {
		return after
	}
	if after == "" {
		return int64(0)
	}
	n, err := strconv.ParseInt(after, 10, 64)
	if err != nil {
		return int64(0)
	}
	return n
}

func (src *searchSource) selectCols() string {
	cols := src.cols
	if cols == "" {
		cols = "d.*"
	}
	if src.fp != "" {
		return cols + ", (" + src.fp + ") AS fp"
	}
	return cols + ", '' AS fp"
}

// fetch 把 refs 对应的存活源行读进 dest（元素是内嵌了源模型、再加一个 FP 字段的结构体切片）。
func (src *searchSource) fetch(ctx context.Context, db *gorm.DB, refs []string, dest any) error {
	q := db.WithContext(ctx).Table(src.table + " AS d").Select(src.selectCols())
	if src.numeric {
		ids := make([]int64, 0, len(refs))
		for _, r := range refs {
			if n, err := strconv.ParseInt(r, 10, 64); err == nil {
				ids = append(ids, n)
			}
		}
		if len(ids) == 0 {
			return nil
		}
		q = q.Where("d."+src.pk+" IN ?", ids)
	} else {
		if len(refs) == 0 {
			return nil
		}
		q = q.Where("d."+src.pk+" IN ?", refs)
	}
	if src.live != "" {
		q = q.Where(src.live)
	}
	return q.Find(dest).Error
}

// listMissing 按主键升序给出 after 之后、源行存活却没有条目的 ref。
func (src *searchSource) listMissing(ctx context.Context, db *gorm.DB, after string, limit int) ([]string, error) {
	sql := "SELECT " + src.refExpr() + " FROM " + src.table + " AS d " +
		"LEFT JOIN search_entries e ON e.kind = ? AND e.ref = " + src.refExpr() + " " +
		"WHERE d." + src.pk + " > ? AND e.id IS NULL"
	if src.live != "" {
		sql += " AND " + src.live
	}
	sql += " ORDER BY d." + src.pk + " LIMIT ?"
	var refs []string
	err := db.WithContext(ctx).Raw(sql, src.kind, src.cursorArg(after), limit).Scan(&refs).Error
	return refs, err
}

// listChanged 按主键升序给出 after 之后、版本戳与条目记录的不一致的 ref。
func (src *searchSource) listChanged(ctx context.Context, db *gorm.DB, after string, limit int) ([]string, error) {
	if src.fp == "" {
		return nil, nil
	}
	sql := "SELECT " + src.refExpr() + " FROM " + src.table + " AS d " +
		"JOIN search_entries e ON e.kind = ? AND e.ref = " + src.refExpr() + " " +
		"WHERE d." + src.pk + " > ? AND e.rev <> (" + src.fp + ")"
	if src.live != "" {
		sql += " AND " + src.live
	}
	sql += " ORDER BY d." + src.pk + " LIMIT ?"
	var refs []string
	err := db.WithContext(ctx).Raw(sql, src.kind, src.cursorArg(after), limit).Scan(&refs).Error
	return refs, err
}

// listOrphans 给出条目还在、源行却没有了（被删，或不再满足存活条件）的 ref。不需要游标：处理完条目就没了。
func (src *searchSource) listOrphans(ctx context.Context, db *gorm.DB, limit int) ([]string, error) {
	on := "d." + src.pk + " = " + src.entryPK()
	if src.live != "" {
		on += " AND " + src.live
	}
	sql := "SELECT e.ref FROM search_entries e LEFT JOIN " + src.table + " AS d ON " + on +
		" WHERE e.kind = ? AND d." + src.pk + " IS NULL LIMIT ?"
	var refs []string
	err := db.WithContext(ctx).Raw(sql, src.kind, limit).Scan(&refs).Error
	return refs, err
}

// countLive 是存活源行数（状态展示用）。
func (src *searchSource) countLive(ctx context.Context, db *gorm.DB) (int64, error) {
	q := db.WithContext(ctx).Table(src.table + " AS d")
	if src.live != "" {
		q = q.Where(src.live)
	}
	var n int64
	err := q.Count(&n).Error
	return n, err
}

// capIndexText 把过长的内容截到上限（按字符边界）。
func capIndexText(s string) string {
	if len(s) <= searchMaxIndexBytes {
		return s
	}
	cut := searchMaxIndexBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// searchSources 按 SearchKinds 的顺序给出六类内容的描述。
func searchSources() []*searchSource {
	return []*searchSource{
		{
			kind: SearchKindDoc, table: "project_docs", pk: "id", numeric: true,
			live: "d.deleted_at IS NULL",
			fp: "d.rev || '|' || IFNULL(d.updated_at,'') || '|' || length(IFNULL(d.body,'')) || '|' || d.status" +
				" || '|' || d.project_id || '|' || d.workflow_id",
			build: buildDocRows,
		},
		{
			kind: SearchKindTask, table: "work_items", pk: "id", numeric: true,
			fp: "IFNULL(d.updated_at,'') || '|' || length(IFNULL(d.title,'')) || '|' || length(IFNULL(d.description,''))" +
				" || '|' || length(IFNULL(d.progress,'')) || '|' || length(IFNULL(d.conclusion,''))" +
				" || '|' || length(IFNULL(d.labels,'')) || '|' || d.state || '|' || d.workflow_id || '|' || IFNULL(d.board_key,'')",
			build: buildTaskRows,
		},
		{
			kind: SearchKindConfirm, table: "confirm_items", pk: "id", numeric: true,
			fp: "IFNULL(d.updated_at,'') || '|' || d.status || '|' || length(IFNULL(d.title,'')) || '|' || length(IFNULL(d.body,''))" +
				" || '|' || length(IFNULL(d.options_json,'')) || '|' || length(IFNULL(d.answer_json,'')) || '|' || d.workflow_id",
			build: buildConfirmRows,
		},
		{
			kind: SearchKindSession, table: "feedback_sessions", pk: "id",
			fp: "IFNULL(d.updated_at,'') || '|' || IFNULL(d.status,'') || '|' || length(IFNULL(d.title,'')) || '|' || length(IFNULL(d.summary,''))" +
				" || '|' || length(IFNULL(d.response_text,'')) || '|' || length(IFNULL(d.user_messages,'')) || '|' || IFNULL(d.workflow_id,'')",
			cols:  "d.id, d.workflow_id, d.kind, d.title, d.summary, d.status, d.response_text, d.user_messages, d.created_at, d.updated_at",
			build: buildSessionRows,
		},
		{
			// 用户追加（#303 B）：版本戳含状态与「是否已读」，所以读取、确认、撤回都会让条目跟着变化或被移出（live 不再满足即成孤儿）。
			kind: SearchKindMessage, table: "queued_feedbacks", pk: "id", numeric: true,
			live: searchMessageLive,
			fp: "IFNULL(d.status,'') || '|' || (d.delivered_at IS NOT NULL) || '|' || IFNULL(d.kind,'') || '|' || IFNULL(d.workflow_id,'')" +
				" || '|' || length(IFNULL(d.response_text,'')) || '|' || length(IFNULL(d.user_messages,''))",
			cols:  "d.id, d.workflow_id, d.kind, d.status, d.response_text, d.user_messages, d.delivered_at, d.retracted_at, d.created_at, d.updated_at",
			build: buildMessageRows,
		},
		{
			// 群消息发出后不可改：条目只有「出现」与「消失」两种变化，不做版本戳对账。
			kind: SearchKindChat, table: "chat_messages", pk: "id", numeric: true,
			live:  "d.kind = '" + model.ChatKindText + "' AND d.body <> ''",
			build: buildChatRows,
		},
	}
}

func searchSourceOf(kind string) *searchSource {
	for _, s := range searchSources() {
		if s.kind == kind {
			return s
		}
	}
	return nil
}

// ---- 文档 ----

type searchDocRow struct {
	model.ProjectDoc
	FP string `gorm:"column:fp"`
}

func buildDocRows(ctx context.Context, db *gorm.DB, src *searchSource, refs []string) ([]searchRow, error) {
	var rows []searchDocRow
	if err := src.fetch(ctx, db, refs, &rows); err != nil {
		return nil, err
	}
	out := make([]searchRow, 0, len(rows))
	for _, d := range rows {
		tokens := []string{searchKindToken(SearchKindDoc), searchWorkflowToken(d.WorkflowID)}
		if d.ProjectID > 0 {
			tokens = append(tokens, searchProjectToken(d.ProjectID))
		}
		out = append(out, searchRow{
			Kind: SearchKindDoc, Ref: strconv.FormatUint(uint64(d.ID), 10), FP: d.FP,
			// 路径与标签和标题一样是「名字」，进标题列：命中它们的文档排在只有正文命中的前面。
			Title:  strings.TrimSpace(d.Title + " " + d.Path + " " + strings.Join(d.Tags, " ")),
			Body:   capIndexText(d.Body),
			Tokens: tokens, Touched: d.UpdatedAt,
			WorkflowID: d.WorkflowID, ProjectID: d.ProjectID, Seq: int64(d.Seq), Path: d.Path,
			Status: d.Status, Sub: d.Kind, DisplayTitle: d.Title, Archived: d.Status == model.DocStatusArchived, UpdatedAt: d.UpdatedAt,
		})
	}
	return out, nil
}

// ---- 任务 ----

type searchTaskRow struct {
	model.WorkItem
	FP string `gorm:"column:fp"`
}

func buildTaskRows(ctx context.Context, db *gorm.DB, src *searchSource, refs []string) ([]searchRow, error) {
	var rows []searchTaskRow
	if err := src.fetch(ctx, db, refs, &rows); err != nil {
		return nil, err
	}
	out := make([]searchRow, 0, len(rows))
	for _, t := range rows {
		tokens := []string{searchKindToken(SearchKindTask), searchWorkflowToken(t.WorkflowID)}
		var pid uint
		if p, _, ok := ParseBoardKey(t.BoardKey); ok && p > 0 {
			pid = p
			tokens = append(tokens, searchProjectToken(p))
		}
		body := strings.Join([]string{strings.Join(t.Labels, " "), t.Description, t.Progress, t.Conclusion}, "\n")
		out = append(out, searchRow{
			Kind: SearchKindTask, Ref: strconv.FormatUint(uint64(t.ID), 10), FP: t.FP,
			Title: t.Title, Body: capIndexText(body), Tokens: tokens, Touched: t.UpdatedAt,
			WorkflowID: t.WorkflowID, ProjectID: pid, Seq: int64(t.Seq),
			Status: t.State, Sub: t.Kind, DisplayTitle: t.Title, UpdatedAt: t.UpdatedAt,
		})
	}
	return out, nil
}

// ---- 确认项 ----

type searchConfirmRow struct {
	model.ConfirmItem
	FP string `gorm:"column:fp"`
}

func buildConfirmRows(ctx context.Context, db *gorm.DB, src *searchSource, refs []string) ([]searchRow, error) {
	var rows []searchConfirmRow
	if err := src.fetch(ctx, db, refs, &rows); err != nil {
		return nil, err
	}
	out := make([]searchRow, 0, len(rows))
	for _, c := range rows {
		parts := []string{c.Body}
		var opts []model.ConfirmOption
		if c.OptionsJSON != "" && json.Unmarshal([]byte(c.OptionsJSON), &opts) == nil {
			for _, o := range opts {
				parts = append(parts, o.Label, o.Detail)
			}
		}
		var ans model.ConfirmAnswer
		if c.AnswerJSON != "" && json.Unmarshal([]byte(c.AnswerJSON), &ans) == nil {
			parts = append(parts, ans.Custom, ans.Note)
		}
		out = append(out, searchRow{
			Kind: SearchKindConfirm, Ref: strconv.FormatUint(uint64(c.ID), 10), FP: c.FP,
			Title: c.Title, Body: capIndexText(strings.Join(parts, "\n")),
			Tokens:  []string{searchKindToken(SearchKindConfirm), searchWorkflowToken(c.WorkflowID)},
			Touched: c.UpdatedAt, WorkflowID: c.WorkflowID, Seq: int64(c.Seq),
			Status: c.Status, Sub: c.Kind, DisplayTitle: c.Title, UpdatedAt: c.UpdatedAt,
		})
	}
	return out, nil
}

// ---- 会话轮次 ----

type searchSessionRow struct {
	model.FeedbackSession
	FP string `gorm:"column:fp"`
}

func buildSessionRows(ctx context.Context, db *gorm.DB, src *searchSource, refs []string) ([]searchRow, error) {
	var rows []searchSessionRow
	if err := src.fetch(ctx, db, refs, &rows); err != nil {
		return nil, err
	}
	out := make([]searchRow, 0, len(rows))
	for _, s := range rows {
		body := strings.Join([]string{s.Summary, s.ResponseText, strings.Join(s.UserMessages, "\n")}, "\n")
		title := strings.TrimSpace(s.Title)
		display := title
		if display == "" {
			display = firstLine(s.Summary, 80)
		}
		touched := s.UpdatedAt
		if touched.IsZero() {
			touched = s.CreatedAt
		}
		out = append(out, searchRow{
			Kind: SearchKindSession, Ref: s.ID, FP: s.FP,
			Title: title, Body: capIndexText(body),
			Tokens:  []string{searchKindToken(SearchKindSession), searchWorkflowToken(s.WorkflowID)},
			Touched: touched, WorkflowID: s.WorkflowID, Status: s.Status, DisplayTitle: display,
			Sub: s.Kind, Archived: s.Status == "archived", UpdatedAt: touched,
		})
	}
	return out, nil
}

// ---- 用户追加 ----

// searchMessageLive 是一条收件箱行「应该进索引」的条件（别名 d）：
//   - 人工追加：kind 为空或 append（确认项答复、群聊 @、分支消息是系统投递的，不算用户的话）；
//   - 智能体已经读到了全文：status 是 consumed（读过并确认，或被「秒回」并走）或 expired，或者排队行已经有 delivered_at（读了还没确认）。
//     还在排队、没人读过的不收录——否则智能体能靠检索提前看到正文，而「撤回」的逻辑认为它还不知道（撤回时不会通知它忽略）；
//   - 撤回的（status = revoked，不论智能体读没读到过）不收录；读到之后才被撤回的，因为不再满足条件，会作为孤儿条目被移出索引；
//   - 有文字或快捷标签可搜（只有图片的没有可搜的内容）。
var searchMessageLive = searchMessageLiveSQL()

func searchMessageLiveSQL() string {
	system := make([]string, 0, len(systemInboxKinds))
	for _, k := range systemInboxKinds {
		system = append(system, "'"+k+"'")
	}
	return "(d.kind IS NULL OR d.kind NOT IN (" + strings.Join(system, ",") + "))" +
		" AND IFNULL(d.status,'') <> 'revoked'" +
		" AND (d.status IN ('consumed','expired') OR d.delivered_at IS NOT NULL)" +
		" AND (TRIM(IFNULL(d.response_text,'')) <> '' OR IFNULL(d.user_messages,'') NOT IN ('','[]','null'))"
}

type searchMessageRow struct {
	model.QueuedFeedback
	FP string `gorm:"column:fp"`
}

// messageIndexBody 是一条追加的可搜正文：智能体在回执里看到的文字（ResponseText），再加界面上展示的快捷标签。
func messageIndexBody(q model.QueuedFeedback) string {
	parts := make([]string, 0, 2)
	if t := strings.TrimSpace(q.ResponseText); t != "" {
		parts = append(parts, t)
	}
	if len(q.UserMessages) > 0 {
		if tags := strings.TrimSpace(strings.Join(q.UserMessages, "\n")); tags != "" {
			parts = append(parts, tags)
		}
	}
	return strings.Join(parts, "\n")
}

func buildMessageRows(ctx context.Context, db *gorm.DB, src *searchSource, refs []string) ([]searchRow, error) {
	var rows []searchMessageRow
	if err := src.fetch(ctx, db, refs, &rows); err != nil {
		return nil, err
	}
	out := make([]searchRow, 0, len(rows))
	for i := range rows {
		m := &rows[i]
		body := messageIndexBody(m.QueuedFeedback)
		out = append(out, searchRow{
			Kind: SearchKindMessage, Ref: strconv.FormatUint(uint64(m.ID), 10), FP: m.FP,
			Body:    capIndexText(body),
			Tokens:  []string{searchKindToken(SearchKindMessage), searchWorkflowToken(m.WorkflowID)},
			Touched: m.CreatedAt, WorkflowID: m.WorkflowID, Status: m.DeriveState(),
			Sub: inboxMessageKind(m.Kind), DisplayTitle: firstLine(body, 80), UpdatedAt: m.CreatedAt,
		})
	}
	return out, nil
}

// firstLine 取文本第一个非空行，按字符数截断。
func firstLine(s string, maxRunes int) string {
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if utf8.RuneCountInString(ln) > maxRunes {
			rs := []rune(ln)
			return string(rs[:maxRunes]) + "…"
		}
		return ln
	}
	return ""
}

// ---- 群消息 ----

type searchChatRow struct {
	model.ChatMessage
	FP string `gorm:"column:fp"`
}

func buildChatRows(ctx context.Context, db *gorm.DB, src *searchSource, refs []string) ([]searchRow, error) {
	var rows []searchChatRow
	if err := src.fetch(ctx, db, refs, &rows); err != nil {
		return nil, err
	}
	out := make([]searchRow, 0, len(rows))
	for _, m := range rows {
		out = append(out, searchRow{
			Kind: SearchKindChat, Ref: strconv.FormatUint(uint64(m.ID), 10),
			Body:    capIndexText(m.Body),
			Tokens:  []string{searchKindToken(SearchKindChat), searchGroupToken(m.ConversationID)},
			Touched: m.CreatedAt, ConversationID: m.ConversationID, Seq: m.Seq,
			Actor: m.SenderRef, UpdatedAt: m.CreatedAt,
		})
	}
	return out, nil
}
