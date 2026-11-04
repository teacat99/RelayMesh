package store

import (
	"strconv"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「用户追加」（#303 B）：收件箱里已被智能体读到的人工追加进索引，排队中的与撤回的不进，系统投递的行不进。

// appendMsg 用和网页追加同一条路径存一条追加（排队中）。
func (f *searchFix) appendMsg(wf, text string, tags ...string) model.QueuedFeedback {
	f.t.Helper()
	q, err := f.st.QueueWorkflowFeedback(f.ctx, QueueFeedbackInput{WorkflowID: wf, ResponseText: text, UserMessages: tags})
	f.must(err)
	return *q
}

// readInbox 让智能体读到这个工作流收件箱里排队的追加（排队 → 已送达）。
func (f *searchFix) readInbox(wf string) {
	f.t.Helper()
	_, err := f.st.InboxRead(f.ctx, wf, InboxReadOptions{}, time.Now())
	f.must(err)
}

func (f *searchFix) rawInbox(row model.QueuedFeedback) model.QueuedFeedback {
	f.t.Helper()
	if row.CreatedAt.IsZero() {
		row.CreatedAt = time.Now()
	}
	row.UpdatedAt = row.CreatedAt
	f.must(f.st.db.Create(&row).Error)
	return row
}

func msgRef(id uint) string { return strconv.FormatUint(uint64(id), 10) }

func messageHits(f *searchFix, q string, extra ...func(*SearchQuery)) []SearchHit {
	f.t.Helper()
	query := SearchQuery{Q: q, Kinds: []string{SearchKindMessage}}
	for _, fn := range extra {
		fn(&query)
	}
	return f.search(query).Hits
}

func TestSearchMessageOnlyAfterAgentReadsIt(t *testing.T) {
	f := newSearchFix(t)
	a := f.appendMsg("wf-a", "把归档导出的增量包也加上校验和\n另外别忘了写文档", "加校验")

	// 排队中：智能体还没读到，不能让它靠检索提前看到正文（撤回逻辑认为它还不知道）。
	if got := messageHits(f, "增量包"); len(got) != 0 {
		t.Fatalf("排队中的追加不该被搜到: %+v", got)
	}

	f.readInbox("wf-a")
	got := messageHits(f, "增量包")
	if len(got) != 1 || got[0].Kind != SearchKindMessage || got[0].Ref != msgRef(a.ID) {
		t.Fatalf("读取之后应搜到这条追加: %+v", got)
	}
	h := got[0]
	if h.WorkflowID != "wf-a" || h.Status != model.InboxStateDelivered || h.Sub != "append" {
		t.Errorf("命中字段: workflow=%q status=%q sub=%q", h.WorkflowID, h.Status, h.Sub)
	}
	if h.Title != "把归档导出的增量包也加上校验和" || h.Snippet == "" || h.UpdatedAt.IsZero() {
		t.Errorf("标题取第一行、要有片段与时间: %+v", h)
	}
	// 快捷标签与正文一起可搜；多行正文的后半段也搜得到。
	if got := messageHits(f, "加校验"); len(got) != 1 {
		t.Errorf("快捷标签应可搜: %+v", got)
	}
	if got := messageHits(f, "别忘了写文档"); len(got) != 1 {
		t.Errorf("正文后面的行应可搜: %+v", got)
	}

	// 确认之后状态变成 acked，仍可搜（版本戳含状态，条目跟着刷新）。
	acked, err := f.st.InboxAck(f.ctx, "wf-a", nil, time.Now())
	f.must(err)
	if len(acked) != 1 {
		t.Fatalf("应确认 1 条: %v", acked)
	}
	got = messageHits(f, "增量包")
	if len(got) != 1 || got[0].Status != model.InboxStateAcked {
		t.Fatalf("确认后状态应是 acked: %+v", got)
	}

	// 不带 kinds 的默认查询也包含「用户追加」，类型过滤能把它挡开。
	all := f.search(SearchQuery{Q: "增量包"})
	if !sameSet(ids(all), SearchKindMessage+":"+msgRef(a.ID)) {
		t.Fatalf("默认查询应包含用户追加: %v", ids(all))
	}
	if other := f.search(SearchQuery{Q: "增量包", Kinds: []string{SearchKindDoc, SearchKindSession}}); len(other.Hits) != 0 {
		t.Fatalf("没选这一类就不该出现: %v", ids(other))
	}
}

func TestSearchMessageSkipsSystemRevokedUnreadAndEmpty(t *testing.T) {
	f := newSearchFix(t)
	now := time.Now()
	read := func(q model.QueuedFeedback) model.QueuedFeedback {
		q.WorkflowID, q.Status, q.DeliveredAt = "wf-a", "consumed", &now
		return f.rawInbox(q)
	}
	keepLegacy := read(model.QueuedFeedback{Kind: "", ResponseText: "旧数据的追加：灰度发布清单"})
	keepAppend := read(model.QueuedFeedback{Kind: "append", ResponseText: "新的追加：灰度发布顺序"})
	// 系统投递的行不是用户的话。
	read(model.QueuedFeedback{Kind: model.InboxKindAnswer, ResponseText: "确认项答复：灰度发布选 a"})
	read(model.QueuedFeedback{Kind: model.InboxKindChatMention, ResponseText: "群聊里有人点名：灰度发布"})
	read(model.QueuedFeedback{Kind: model.InboxKindBranch, ResponseText: "分支消息：灰度发布进展"})
	// 撤回的不收录（不论智能体读没读到过）。
	rev := read(model.QueuedFeedback{Kind: "append", ResponseText: "撤回了的追加：灰度发布改期"})
	f.must(f.st.db.Model(&model.QueuedFeedback{}).Where("id = ?", rev.ID).Update("status", "revoked").Error)
	// 没有可搜的内容（既没有文字也没有快捷标签）。
	read(model.QueuedFeedback{Kind: "append", ResponseText: "   "})
	// 排队中且没被读过的不收录。
	f.rawInbox(model.QueuedFeedback{WorkflowID: "wf-a", Kind: "append", Status: "pending", ResponseText: "还在排队：灰度发布提醒"})
	// 过期的（从未送达）可检索，状态是 expired。
	exp := f.rawInbox(model.QueuedFeedback{WorkflowID: "wf-a", Kind: "append", Status: "expired", ResponseText: "过期的追加：灰度发布备注"})

	got := messageHits(f, "灰度发布")
	var refs []string
	for _, h := range got {
		refs = append(refs, h.Ref)
	}
	if !sameSet(refs, msgRef(keepLegacy.ID), msgRef(keepAppend.ID), msgRef(exp.ID)) {
		t.Fatalf("只应搜到三条（旧数据、新追加、过期的）: got %v", refs)
	}
	for _, h := range got {
		if h.Ref == msgRef(exp.ID) && h.Status != model.InboxStateExpired {
			t.Errorf("过期的追加状态应是 expired: %+v", h)
		}
	}
}

func TestSearchMessageRetractionLeavesTheIndex(t *testing.T) {
	f := newSearchFix(t)
	a := f.appendMsg("wf-a", "先按旧方案做数据库迁移")
	f.readInbox("wf-a")
	if got := messageHits(f, "数据库迁移"); len(got) != 1 {
		t.Fatalf("读取后应搜到: %+v", got)
	}
	f.sync()
	if st := f.status(); messageKindStatus(t, st).Indexed != 1 {
		t.Fatalf("同步后索引里应有这一条: %+v", messageKindStatus(t, st))
	}

	// 智能体读到之后用户撤回：下一次查询就搜不到（不用等对账），同步后条目也被移出索引。
	if _, err := f.st.RevokeQueuedFeedback(f.ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if got := messageHits(f, "数据库迁移"); len(got) != 0 {
		t.Fatalf("撤回的追加不该再被搜到: %+v", got)
	}
	f.sync()
	st := messageKindStatus(t, f.status())
	if st.Indexed != 0 || st.Source != 0 {
		t.Fatalf("撤回后索引与应索引的行数都应是 0: %+v", st)
	}
	var left int64
	f.must(f.st.db.Table("search_entries").Where("kind = ?", SearchKindMessage).Count(&left).Error)
	if left != 0 {
		t.Fatalf("撤回后不该留下条目: %d", left)
	}
}

func messageKindStatus(t *testing.T, st *SearchIndexStatus) SearchKindStatus {
	t.Helper()
	for _, k := range st.Kinds {
		if k.Kind == SearchKindMessage {
			return k
		}
	}
	t.Fatalf("状态里没有 message 这一类: %+v", st.Kinds)
	return SearchKindStatus{}
}

func TestSearchMessageScopeFollowsWorkflowAndProject(t *testing.T) {
	f := newSearchFix(t)
	p := f.project("alpha", "wf-a", "wf-b")
	a := f.appendMsg("wf-a", "甲工作流的追加：联调窗口定在周三")
	b := f.appendMsg("wf-b", "乙工作流的追加：联调窗口定在周四")
	c := f.appendMsg("wf-c", "项目外的追加：联调窗口定在周五")
	for _, wf := range []string{"wf-a", "wf-b", "wf-c"} {
		f.readInbox(wf)
	}

	all := messageHits(f, "联调窗口")
	if len(all) != 3 {
		t.Fatalf("不限范围应搜到三条: %+v", all)
	}
	inProject := messageHits(f, "联调窗口", func(q *SearchQuery) { q.ProjectID = p.ID })
	var refs []string
	for _, h := range inProject {
		refs = append(refs, h.Ref)
	}
	if !sameSet(refs, msgRef(a.ID), msgRef(b.ID)) {
		t.Fatalf("项目范围只含项目内工作流的追加: %v (项目外那条是 %d)", refs, c.ID)
	}
	one := messageHits(f, "联调窗口", func(q *SearchQuery) { q.WorkflowID = "wf-a" })
	if len(one) != 1 || one[0].Ref != msgRef(a.ID) {
		t.Fatalf("工作流范围只含这个工作流的追加: %+v", one)
	}
}

func TestSearchMessageMovedWorkflowFollowsOwner(t *testing.T) {
	f := newSearchFix(t)
	a := f.appendMsg("wf-a", "要转交的追加：压测脚本放在 tools 目录")
	f.readInbox("wf-a")
	if got := messageHits(f, "压测脚本", func(q *SearchQuery) { q.WorkflowID = "wf-a" }); len(got) != 1 {
		t.Fatalf("改归属前应在 wf-a 下: %+v", got)
	}
	// 追加被挪到别的工作流（按工作流批量更新，GORM 回调认不出主键 → 整体对账）。
	f.must(f.st.db.Model(&model.QueuedFeedback{}).Where("workflow_id = ?", "wf-a").UpdateColumn("workflow_id", "wf-z").Error)
	if got := messageHits(f, "压测脚本", func(q *SearchQuery) { q.WorkflowID = "wf-a" }); len(got) != 0 {
		t.Fatalf("改归属后不该再算 wf-a 的: %+v", got)
	}
	got := messageHits(f, "压测脚本", func(q *SearchQuery) { q.WorkflowID = "wf-z" })
	if len(got) != 1 || got[0].Ref != msgRef(a.ID) || got[0].WorkflowID != "wf-z" {
		t.Fatalf("改归属后应在 wf-z 下: %+v", got)
	}
}

func TestSearchMessageTrashRestoreMarksForReindex(t *testing.T) {
	f := newSearchFix(t)
	f.appendMsg("wf-a", "回收站里的追加：缓存预热脚本")
	f.readInbox("wf-a")
	if got := messageHits(f, "缓存预热"); len(got) != 1 {
		t.Fatalf("搜得到: %+v", got)
	}
	f.sync()
	// 按列以 map 插入的行（回收站恢复就是这么写的）GORM 回调认不出主键：靠 markSessionsForReindex 让它们尽快被索引。
	now := time.Now()
	f.must(f.st.db.Table("queued_feedbacks").Create(map[string]any{
		"workflow_id": "wf-a", "response_text": "恢复回来的追加：缓存预热脚本二期", "user_messages": "[]", "images": "[]",
		"status": "consumed", "kind": "append", "delivered_at": now, "created_at": now, "updated_at": now,
	}).Error)
	f.st.markSessionsForReindex()
	if got := messageHits(f, "预热脚本二期"); len(got) != 1 {
		t.Fatalf("恢复回来的追加应很快搜到: %+v", got)
	}
}

func TestSemanticMessageKindIsOptIn(t *testing.T) {
	f := newSearchFix(t)
	// 从未保存过设置：默认类型是最初的五类，不含「用户追加」；显式勾选后才有。
	def := DefaultSemanticRun()
	for _, k := range def.Kinds {
		if k == SearchKindMessage {
			t.Fatalf("默认不外发用户追加: %v", def.Kinds)
		}
	}
	if len(def.Kinds) != len(SearchKinds)-1 {
		t.Fatalf("默认应是除用户追加之外的五类: %v", def.Kinds)
	}
	run, err := f.st.GetSemanticRun(f.ctx)
	f.must(err)
	if len(run.Kinds) != len(def.Kinds) {
		t.Fatalf("没保存过设置时读到的是默认值: %v", run.Kinds)
	}
	kinds, err := NormalizeSemanticKinds([]string{SearchKindMessage, SearchKindDoc})
	f.must(err)
	if len(kinds) != 2 || kinds[0] != SearchKindDoc || kinds[1] != SearchKindMessage {
		t.Fatalf("类型按固定顺序规整: %v", kinds)
	}
	saved, err := f.st.UpdateSemanticRun(f.ctx, func(r SemanticRun) SemanticRun {
		r.Kinds = append(r.Kinds, SearchKindMessage)
		return r
	}, nil)
	f.must(err)
	if len(saved.Kinds) != len(SearchKinds) {
		t.Fatalf("勾选后应是全部类型: %v", saved.Kinds)
	}
	// 已经保存过的实例，类型列表是显式的：新增一类不会自动给它加上。
	f.must(f.st.db.Save(&model.SystemSetting{Key: SemanticRunKey, Value: `{"enabled":true,"kinds":["doc","task","confirm","session","chat"]}`}).Error)
	old, err := f.st.GetSemanticRun(f.ctx)
	f.must(err)
	if len(old.Kinds) != 5 {
		t.Fatalf("旧设置不受新增类型影响: %v", old.Kinds)
	}
}

func TestSemanticEligibleMessagesFollowProjectsAndRead(t *testing.T) {
	f := newSearchFix(t)
	pa := f.project("alpha", "wf-a")
	pb := f.project("beta", "wf-b")
	inA := f.appendMsg("wf-a", "甲项目的追加：评测集换成新版本")
	inB := f.appendMsg("wf-b", "乙项目的追加：评测集暂时不动")
	f.readInbox("wf-a")
	f.readInbox("wf-b")
	// 读完之后又来一条还在排队的：不算。
	queued := f.rawInbox(model.QueuedFeedback{WorkflowID: "wf-a", Kind: "append", Status: "pending", ResponseText: "还在排队的追加：评测集下周再换"})

	set, err := f.st.SemanticEligible(f.ctx, []string{SearchKindMessage}, []uint{pa.ID})
	f.must(err)
	got := set[SearchKindMessage]
	if len(got) != 1 {
		t.Fatalf("甲项目只有一条已读的追加（排队的与乙项目的都不算）: %+v", got)
	}
	info, ok := got[msgRef(inA.ID)]
	if !ok || info.WorkflowID != "wf-a" || info.Chars <= 0 || info.FP == "" || len(info.Owners) != 1 || info.Owners[0] != pa.ID {
		t.Fatalf("候选条目的归属与字数: %+v", info)
	}
	both, err := f.st.SemanticEligible(f.ctx, []string{SearchKindMessage}, []uint{pa.ID, pb.ID})
	f.must(err)
	if len(both[SearchKindMessage]) != 2 {
		t.Fatalf("两个项目的并集有两条: %+v", both[SearchKindMessage])
	}
	if _, ok := both[SearchKindMessage][msgRef(inB.ID)]; !ok {
		t.Fatalf("应含乙项目的追加: %+v", both[SearchKindMessage])
	}
	// 没勾选这一类就不出现。
	none, err := f.st.SemanticEligible(f.ctx, []string{SearchKindDoc}, []uint{pa.ID})
	f.must(err)
	if len(none[SearchKindMessage]) != 0 {
		t.Fatalf("没勾选不该列出: %+v", none)
	}
	// 回源读原文：正文是文字加快捷标签，归属字段齐全。
	texts, err := f.st.SemanticLoad(f.ctx, SearchKindMessage, []string{msgRef(inA.ID), msgRef(queued.ID)})
	f.must(err)
	if len(texts) != 1 || texts[0].Ref != msgRef(inA.ID) || texts[0].Body != "甲项目的追加：评测集换成新版本" || texts[0].WorkflowID != "wf-a" {
		t.Fatalf("SemanticLoad: %+v", texts)
	}
}
