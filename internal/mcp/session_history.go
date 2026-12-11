package mcp

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// get_session_history 的轮数、字符预算与翻页（#303）。
//
// 旧版有两个问题：
//  1. 存储层把超过 50 的条数悄悄改回 10，「最近 100 行」实际只有 10 行，而这 10 行里往往大半是进度通知，真正的汇报几乎看不到；
//  2. 每一轮的汇报正文原样全给，没有任何上限，一轮长汇报就能占掉上万字符。
//
// 现在按「轮数 + 字符预算」从新往旧列：进度通知不占轮数，只留一行；列不下的给游标让智能体自己往前翻。
// 预算没被用到时（小工作流）结果与旧版逐字一致：新增的键只在「有东西被省略或截断」时才出现。
const (
	historyDefaultRounds   = 30
	historyMaxRounds       = 100
	historyDefaultMaxChars = 30000
	historyMinMaxChars     = 2000
	historyMaxMaxChars     = 200000
	// historySingleMaxChars 是只读一条会话（只给 session_id）时的默认字符上限：专门点名要这一条，就该给全文。
	historySingleMaxChars  = 100000
	historyDefaultAppended = 10
	historyMaxAppended     = store.InboxListMax

	// historyScanBatch 是每批从库里往回读多少行；historyScanMaxRows 是一次调用最多翻过多少行（含进度通知），
	// 防止一个全是通知的工作流把一次调用拖得太久。
	historyScanBatch   = 100
	historyScanMaxRows = 2000

	// 进度通知只列最近 historyNoticeMax 条，总共不超过预算的六分之一，每条只留标题与第一行。
	historyNoticeMax        = 20
	historyNoticeTitleRunes = 40
	historyNoticeHeadRunes  = 80
	historyNoticeBudgetDiv  = 6

	// historyRowOverhead 是每一轮除正文之外（键名、时间、主机、目录……）估算占用的字符数。
	historyRowOverhead = 240

	// 追加信息最多占预算的三分之一；单条正文最多这么多字。
	historyAppendedBudgetDiv = 3
	historyAppendedTextRunes = 3000
)

type getSessionHistoryArgs struct {
	WorkflowID string `json:"workflow_id"`
	SessionID  string `json:"session_id"`
	Rounds     *int   `json:"rounds"`
	MaxChars   *int   `json:"max_chars"`
	Before     string `json:"before"`
	Appended   *int   `json:"appended"`
	Kind       string `json:"kind"`
}

// historyParams 是规整之后的翻页参数（缺省与越界都已处理）。
type historyParams struct {
	Rounds   int
	MaxChars int
	Before   string
	Appended int
	// Filter 选读哪些行：默认汇报轮次与进度通知一起（通知只列最近几条精简项）；round 只读汇报；notice 只读进度通知（可翻页读全）。
	Filter store.SessionKindFilter
}

// parseHistoryKind 解析 kind 参数：空 / all = 都要，round = 只读汇报轮次，notice = 只读进度通知；别的值明确报错，免得写错了悄悄读到别的东西。
func parseHistoryKind(kind string) (store.SessionKindFilter, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "all":
		return store.SessionsAll, nil
	case "round", "rounds":
		return store.SessionsRounds, nil
	case "notice", "notices":
		return store.SessionsNotices, nil
	}
	return store.SessionsAll, store.NewInvalidInputError(fmt.Sprintf("kind %q 不认识：可用的是 \"round\"（只读汇报轮次）、\"notice\"（只读进度通知）或不填（都要）", kind))
}

// parseHistoryParams 规整参数：rounds 缺省 30、最多 100；max_chars 缺省 3 万（只读单条时 10 万）、范围 2000–20 万；
// appended 缺省 10、0 = 不要、最多 200。越界的值按边界取，不报错。
func parseHistoryParams(a getSessionHistoryArgs, single bool) historyParams {
	p := historyParams{Before: strings.TrimSpace(a.Before)}

	switch {
	case a.Rounds == nil || *a.Rounds <= 0:
		p.Rounds = historyDefaultRounds
	case *a.Rounds > historyMaxRounds:
		p.Rounds = historyMaxRounds
	default:
		p.Rounds = *a.Rounds
	}

	def := historyDefaultMaxChars
	if single {
		def = historySingleMaxChars
	}
	switch {
	case a.MaxChars == nil || *a.MaxChars <= 0:
		p.MaxChars = def
	case *a.MaxChars < historyMinMaxChars:
		p.MaxChars = historyMinMaxChars
	case *a.MaxChars > historyMaxMaxChars:
		p.MaxChars = historyMaxMaxChars
	default:
		p.MaxChars = *a.MaxChars
	}

	switch {
	case a.Appended == nil || *a.Appended < 0:
		p.Appended = historyDefaultAppended
	case *a.Appended > historyMaxAppended:
		p.Appended = historyMaxAppended
	default:
		p.Appended = *a.Appended
	}
	return p
}

// sessionHistoryItem 是一轮会话在历史里的完整样子（与旧版的字段逐一相同）。
func sessionHistoryItem(sess *model.FeedbackSession) map[string]any {
	item := map[string]any{
		"session_id":        sess.ID,
		"workflow_id":       sess.WorkflowID,
		"title":             sess.Title,
		"summary":           sess.Summary,
		"status":            sess.Status,
		"consumed_by_ai":    sess.ConsumedByAI,
		"response_text":     sess.ResponseText,
		"user_messages":     sess.UserMessages,
		"created_at":        sess.CreatedAt,
		"updated_at":        sess.UpdatedAt,
		"host_name":         sess.HostName,
		"project_directory": sess.ProjectDirectory,
	}
	addAnchorFields(item, sess)
	addReplyTimeFields(item, sess)
	addKindField(item, sess)
	return item
}

// historyCut 按字（rune）截断，返回截断后的文字与是否真的截断了。
func historyCut(s string, max int) (string, bool) {
	if max < 0 {
		max = 0
	}
	if utf8.RuneCountInString(s) <= max {
		return s, false
	}
	return string(([]rune(s))[:max]), true
}

// historyRoundChars 估算一轮占用的字符数：标题、汇报正文、用户的回复与快捷标签，再加上每轮固定的外壳。
func historyRoundChars(sess *model.FeedbackSession) int {
	n := historyRowOverhead + utf8.RuneCountInString(sess.Title) + utf8.RuneCountInString(sess.Summary) + utf8.RuneCountInString(sess.ResponseText)
	for _, m := range sess.UserMessages {
		n += utf8.RuneCountInString(m)
	}
	return n
}

// fitRoundItem 把一轮压进 budget 个字符（只在这一轮单独就超出预算时用）：
// 用户的话（回复与快捷标签）最多占三分之一，其余留给汇报正文；被压缩的一轮带 truncated: true 与全文字符数。
func fitRoundItem(item map[string]any, sess *model.FeedbackSession, budget int) {
	full := historyRoundChars(sess)
	room := budget - historyRowOverhead - utf8.RuneCountInString(sess.Title)
	if room < 200 {
		room = 200
	}
	userCap := room / 3

	resp, _ := historyCut(sess.ResponseText, userCap)
	left := userCap - utf8.RuneCountInString(resp)
	msgs := make([]string, 0, len(sess.UserMessages))
	for _, m := range sess.UserMessages {
		n := utf8.RuneCountInString(m)
		if n > left {
			break
		}
		msgs = append(msgs, m)
		left -= n
	}
	userUsed := userCap - left

	sumCap := room - userUsed
	summary, cut := historyCut(sess.Summary, sumCap)
	if cut {
		summary += fmt.Sprintf("\n\n…（已截断：这一轮全文约 %d 字符，这里只留了前 %d 个字；要读全文，用 session_id（不带 workflow_id）单独读取这一条，并把 max_chars 调大）", full, sumCap)
	}
	item["summary"] = summary
	item["response_text"] = resp
	item["user_messages"] = msgs
	item["truncated"] = true
	item["chars_total"] = full
}

// historyHeadline 取进度通知正文里第一行有内容的文字（去掉 Markdown 标题符号），最多 80 个字；被截断时末尾加省略号。
func historyHeadline(summary string) string {
	for _, line := range strings.Split(summary, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>*- "))
		if line == "" {
			continue
		}
		out, cut := historyCut(line, historyNoticeHeadRunes)
		if cut {
			out += "…"
		}
		return out
	}
	return ""
}

// historyNoticeItem 是进度通知在历史里的精简样子：编号、时间、标题与第一行（工作流被用户命名过时，通知的标题都一样，所以要有第一行才分得清）。
// 通知不占「轮数」名额，要读某一条的全文用它的 session_id。
// 第二个返回值是它估算占用的字符数。
func historyNoticeItem(sess *model.FeedbackSession) (map[string]any, int) {
	title, _ := historyCut(strings.TrimSpace(sess.Title), historyNoticeTitleRunes)
	head := historyHeadline(sess.Summary)
	item := map[string]any{
		"session_id": sess.ID,
		"kind":       model.FeedbackKindNotice,
		"compact":    true,
		"title":      title,
		"summary":    head,
		"created_at": sess.CreatedAt,
	}
	if sess.NoticeLevel != "" {
		item["notice_level"] = sess.NoticeLevel
	}
	// 重点消息被用户确认过就带上确认时间（#377）：ack: 行只告知一次，错过了的智能体可以在历史里查到哪些重点消息已被确认。
	if sess.AckedAt != nil && sess.NoticeLevel == model.FeedbackNoticeLevelKey {
		item["acked_at"] = *sess.AckedAt
	}
	return item, historyRowOverhead/2 + utf8.RuneCountInString(title) + utf8.RuneCountInString(head)
}

// historyPage 是一次翻页的结果。
type historyPage struct {
	Items          []map[string]any // 新→旧；汇报轮次是完整内容（超预算的第一轮被截断），进度通知是一行精简项
	Rounds         int              // Items 里真正的汇报轮次数
	Notices        int              // Items 里列出的进度通知数
	NoticesOmitted int              // 窗口内因条数 / 预算上限没列出的进度通知数
	Truncated      int              // 被截断的轮次数
	NextBefore     string           // 还有更早的内容时，翻页游标（传给下一次的 before）
	OmittedRounds  int64            // 游标之后（更早）的汇报轮次数
	OmittedNotices int64            // 游标之后（更早）的进度通知数
	ScanLimited    bool             // 翻过的行数到了上限，停在了半路
}

// readWorkflowHistory 从 p.Before（空 = 最新）往回读一个工作流，列出至多 p.Rounds 轮、总共不超过 budget 个字符。
//
// 进度通知先按顺序列出（受条数与六分之一预算限制）；如果之后因为轮数或预算停下，最后一轮之后列出的通知比窗口里最老的一轮还老，
// 要撤回——它们会出现在下一页，窗口始终是连续的一段。放不下的第一轮（最新的一轮）被截断而不是丢掉，所以至少总有一轮可看。
func (s *Server) readWorkflowHistory(ctx context.Context, workflowID string, p historyParams, budget int) (*historyPage, error) {
	if p.Filter == store.SessionsNotices {
		return s.readNoticeHistory(ctx, workflowID, p, budget)
	}
	pg := &historyPage{}
	noticeCap := budget / historyNoticeBudgetDiv
	used, noticeUsed := 0, 0
	cursor := p.Before
	scanned := 0

	oldestRound := ""
	lastRoundIdx := -1
	tailListed, tailOmitted, tailCost := 0, 0, 0
	trimTail := func() {
		if lastRoundIdx < 0 {
			return
		}
		pg.Items = pg.Items[:lastRoundIdx+1]
		pg.Notices -= tailListed
		pg.NoticesOmitted -= tailOmitted
		used -= tailCost
		noticeUsed -= tailCost
		tailListed, tailOmitted, tailCost = 0, 0, 0
	}

	done := false
	for !done {
		batch, err := s.store.ListWorkflowSessionsBefore(ctx, workflowID, cursor, historyScanBatch, p.Filter)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for i := range batch {
			sess := &batch[i]
			scanned++

			if sess.Kind == model.FeedbackKindNotice {
				item, cost := historyNoticeItem(sess)
				if pg.Notices >= historyNoticeMax || noticeUsed+cost > noticeCap || used+cost > budget {
					pg.NoticesOmitted++
					tailOmitted++
				} else {
					pg.Items = append(pg.Items, item)
					pg.Notices++
					used += cost
					noticeUsed += cost
					tailListed++
					tailCost += cost
				}
				continue
			}

			cost := historyRoundChars(sess)
			item := sessionHistoryItem(sess)
			if used+cost > budget {
				if pg.Rounds > 0 {
					trimTail()
					pg.NextBefore = oldestRound
					done = true
					break
				}
				fitRoundItem(item, sess, budget-used)
				pg.Truncated++
				cost = budget - used
			}
			pg.Items = append(pg.Items, item)
			pg.Rounds++
			used += cost
			oldestRound = sess.ID
			lastRoundIdx = len(pg.Items) - 1
			tailListed, tailOmitted, tailCost = 0, 0, 0
			if pg.Rounds >= p.Rounds {
				pg.NextBefore = sess.ID
				done = true
				break
			}
		}
		if done {
			break
		}
		last := batch[len(batch)-1].ID
		if scanned >= historyScanMaxRows {
			pg.ScanLimited = true
			pg.NextBefore = last
			break
		}
		if len(batch) < historyScanBatch {
			break // 不满一批：已经翻到头了
		}
		cursor = last
	}

	if pg.NextBefore != "" {
		rounds, notices, err := s.store.CountWorkflowSessionsBefore(ctx, workflowID, pg.NextBefore)
		if err != nil {
			return nil, err
		}
		if rounds+notices == 0 {
			pg.NextBefore = "" // 恰好停在最老的一行：没有更早的了
		} else {
			pg.OmittedRounds, pg.OmittedNotices = rounds, notices
		}
	}
	return pg, nil
}

// readNoticeHistory 是 kind: "notice" 的读法：只列进度通知（精简的一行），一页最多 p.Rounds 条、字符预算同样生效，用 before 往回翻——
// 默认视图里因为「最多列 20 条」没列出的通知，都能这样读到全部，不会因为预算而永远看不到。
func (s *Server) readNoticeHistory(ctx context.Context, workflowID string, p historyParams, budget int) (*historyPage, error) {
	pg := &historyPage{}
	used := 0
	cursor := p.Before
	last := ""
	for done := false; !done; {
		batch, err := s.store.ListWorkflowSessionsBefore(ctx, workflowID, cursor, historyScanBatch, store.SessionsNotices)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for i := range batch {
			item, cost := historyNoticeItem(&batch[i])
			if pg.Notices > 0 && used+cost > budget {
				pg.NextBefore, done = last, true
				break
			}
			pg.Items = append(pg.Items, item)
			pg.Notices++
			used += cost
			last = batch[i].ID
			if pg.Notices >= p.Rounds {
				pg.NextBefore, done = last, true
				break
			}
		}
		if done || len(batch) < historyScanBatch {
			break
		}
		cursor = batch[len(batch)-1].ID
	}
	if pg.NextBefore != "" {
		_, notices, err := s.store.CountWorkflowSessionsBefore(ctx, workflowID, pg.NextBefore)
		if err != nil {
			return nil, err
		}
		if notices == 0 {
			pg.NextBefore = "" // 恰好停在最老的一条：没有更早的了
		} else {
			pg.OmittedNotices = notices
		}
	}
	return pg, nil
}

// historyNote 是给智能体看的说明：只在有东西被省略 / 截断 / 精简时才有，告诉它怎么拿到剩下的。
func historyNote(pg *historyPage, p historyParams) string {
	var b strings.Builder
	if p.Filter == store.SessionsNotices {
		if pg.NextBefore != "" {
			fmt.Fprintf(&b, "只读进度通知（kind: \"notice\"）：这次列了最近 %d 条（条数上限 %d、字符预算 %d），更早的还有 %d 条没有列出。要继续往前翻：再调一次，带 before=%q。",
				pg.Notices, p.Rounds, p.MaxChars, pg.OmittedNotices, pg.NextBefore)
		}
		if pg.Notices > 0 {
			b.WriteString("每条通知只给了标题与第一行（compact: true）；要读某一条的全文，用它的 session_id 单独读取。")
		}
		return b.String()
	}
	if pg.NextBefore != "" {
		if p.Filter == store.SessionsRounds {
			fmt.Fprintf(&b, "只读汇报轮次（kind: \"round\"）：这次列了最近 %d 轮（轮数上限 %d、字符预算 %d），更早的还有 %d 轮没有列出。要继续往前翻：再调一次，带 before=%q（可同时调 rounds / max_chars）。",
				pg.Rounds, p.Rounds, p.MaxChars, pg.OmittedRounds, pg.NextBefore)
		} else {
			fmt.Fprintf(&b, "为了不占满上下文，这次只列了最近 %d 轮汇报（轮数上限 %d、字符预算 %d）；更早的还有 %d 轮汇报、%d 条进度通知没有列出。"+
				"要继续往前翻：再调一次，带 before=%q（可同时调 rounds / max_chars）。",
				pg.Rounds, p.Rounds, p.MaxChars, pg.OmittedRounds, pg.OmittedNotices, pg.NextBefore)
		}
		if pg.ScanLimited {
			b.WriteString("（这一页翻过的行数到了上限，后面可能还有汇报，接着翻即可。）")
		}
	}
	if pg.Truncated > 0 {
		b.WriteString("带 truncated: true 的轮次只给了开头一部分；要读全文，用它的 session_id（不带 workflow_id）单独读取，并把 max_chars 调大。")
	}
	if pg.Notices > 0 || pg.NoticesOmitted > 0 {
		b.WriteString("进度通知（kind: notice、compact: true）只给了标题与第一行，不占轮数；")
		if pg.NoticesOmitted > 0 {
			fmt.Fprintf(&b, "窗口里另有 %d 条没有列出（这个视图每次最多列 %d 条、且只占预算的六分之一）——要读到全部通知，带 kind: \"notice\" 往回翻（同样用 before 翻页）；", pg.NoticesOmitted, historyNoticeMax)
		}
		b.WriteString("要读某一条的全文，用它的 session_id 单独读取。")
	}
	return b.String()
}

// appendedPage 是历史里「用户追加」部分的结果。
type appendedPage struct {
	Items   []map[string]any // 从早到晚
	Chars   int              // 估算占用的字符数
	Omitted int              // 保留期内有、但没有列出的条数（超出 appended 条数或字符上限）
}

// appendedMessagesForHistory 把工作流收件箱里的追加信息整理成历史查询的返回项（与 Web 会话页上的「您的追加信息」气泡一致）。
// 只列最近 limit 条、总共不超过 charCap 个字符，单条正文最多 3000 字（被截断的带 text_truncated: true 与全文字数）；
// 只给图片张数与寻址编号，不带图片数据；列表本身只读，不改变任何一条的送达 / 确认状态。
func (s *Server) appendedMessagesForHistory(ctx context.Context, workflowID string, limit, charCap int) appendedPage {
	var pg appendedPage
	if workflowID == "" || limit <= 0 {
		return pg
	}
	items, err := s.store.ListInboxItems(ctx, workflowID)
	if err != nil || len(items) == 0 {
		return pg
	}
	textCap := historyAppendedTextRunes
	if charCap < textCap {
		textCap = charCap
	}
	if textCap < 200 {
		textCap = 200
	}

	// 从最新的往回挑：够数或超出字符上限就停；最后再翻成从早到晚（与旧版一致）。
	picked := make([]map[string]any, 0, limit)
	for i := len(items) - 1; i >= 0 && len(picked) < limit; i-- {
		q := items[i]
		text, cut := historyCut(q.ResponseText, textCap)
		m := map[string]any{
			"id":         q.ID,
			"state":      q.State,
			"created_at": q.CreatedAt,
			"text":       text,
		}
		if cut {
			m["text_truncated"] = true
			m["text_chars"] = utf8.RuneCountInString(q.ResponseText)
		}
		if len(q.UserMessages) > 0 {
			m["user_messages"] = []string(q.UserMessages)
		}
		if q.DeliveredAt != nil {
			m["delivered_at"] = q.DeliveredAt
		}
		if q.AckedAt != nil {
			m["acked_at"] = q.AckedAt
		}
		if q.DeliveredVia != "" {
			m["delivered_via"] = q.DeliveredVia
		}
		if n := len(q.Images); n > 0 {
			m["image_count"] = n
			m["image_session_id"] = store.InboxSessionID(q.ID)
		}
		cost := historyRowOverhead/2 + utf8.RuneCountInString(text)
		for _, u := range q.UserMessages {
			cost += utf8.RuneCountInString(u)
		}
		if len(picked) > 0 && pg.Chars+cost > charCap {
			break
		}
		pg.Chars += cost
		picked = append(picked, m)
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	pg.Items = picked
	pg.Omitted = len(items) - len(picked)
	return pg
}
