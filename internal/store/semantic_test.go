package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

func semRefs(set SemanticSet, kind string) []string {
	var out []string
	for ref := range set[kind] {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

func u(n uint) string { return strconv.FormatUint(uint64(n), 10) }

func TestSemanticRunDefaultsAndUpdate(t *testing.T) {
	f := newSearchFix(t)
	got, err := f.st.GetSemanticRun(f.ctx)
	f.must(err)
	if got.Enabled || got.Paused || strings.Join(got.Kinds, ",") != "doc,task,confirm,session,chat" {
		t.Fatalf("默认值应是总开关关、五类全开（Q145）：%+v", got)
	}
	next, err := f.st.UpdateSemanticRun(f.ctx, func(r SemanticRun) SemanticRun {
		r.Enabled = true
		r.Kinds = []string{"session", "doc", "doc"}
		return r
	}, nil)
	f.must(err)
	if !next.Enabled || strings.Join(next.Kinds, ",") != "doc,session" {
		t.Fatalf("类型应去重并按固定顺序：%+v", next)
	}
	back, err := f.st.GetSemanticRun(f.ctx)
	f.must(err)
	if !back.Enabled || strings.Join(back.Kinds, ",") != "doc,session" {
		t.Fatalf("读回不一致：%+v", back)
	}
	if _, err := f.st.UpdateSemanticRun(f.ctx, func(r SemanticRun) SemanticRun { r.Kinds = []string{"doc", "terminal"}; return r }, nil); err == nil {
		t.Fatal("不认识的类型应被拒绝")
	}
	// 被拒绝的更新不应改动已保存的值
	if again, _ := f.st.GetSemanticRun(f.ctx); strings.Join(again.Kinds, ",") != "doc,session" {
		t.Fatalf("被拒绝的更新改动了设置：%+v", again)
	}
	// 显式清空类型（一个都不发）要如实保存，而不是回到默认
	empty, err := f.st.UpdateSemanticRun(f.ctx, func(r SemanticRun) SemanticRun { r.Kinds = []string{}; return r }, nil)
	f.must(err)
	if len(empty.Kinds) != 0 {
		t.Fatalf("显式清空应保存为空：%+v", empty)
	}
	if again, _ := f.st.GetSemanticRun(f.ctx); len(again.Kinds) != 0 {
		t.Fatalf("读回的类型应为空：%+v", again)
	}
	// validate 不通过就不写
	_, err = f.st.UpdateSemanticRun(f.ctx, func(r SemanticRun) SemanticRun { r.Paused = true; return r },
		func(SemanticRun) error { return NewInvalidInputError("不行") })
	if err == nil {
		t.Fatal("validate 的错误应原样返回")
	}
	if again, _ := f.st.GetSemanticRun(f.ctx); again.Paused {
		t.Fatal("validate 失败时不该写入")
	}
	// 损坏的值按默认处理
	f.must(f.st.db.Save(&model.SystemSetting{Key: SemanticRunKey, Value: "{bad json", UpdatedAt: time.Now()}).Error)
	if d, err := f.st.GetSemanticRun(f.ctx); err != nil || d.Enabled || len(d.Kinds) != 5 {
		t.Fatalf("损坏的值应回到默认：%+v %v", d, err)
	}
}

func TestSemanticProjectsSet(t *testing.T) {
	f := newSearchFix(t)
	a := f.project("a", "wf-a")
	b := f.project("b", "wf-b")
	ids, err := f.st.SemanticProjectIDs(f.ctx)
	f.must(err)
	if len(ids) != 0 {
		t.Fatalf("默认一个项目都不勾：%v", ids)
	}
	added, removed, err := f.st.SetSemanticProjectIDs(f.ctx, []uint{b.ID, a.ID, a.ID})
	f.must(err)
	if len(added) != 2 || len(removed) != 0 {
		t.Fatalf("应新增 2 个：added=%v removed=%v", added, removed)
	}
	added, removed, err = f.st.SetSemanticProjectIDs(f.ctx, []uint{a.ID})
	f.must(err)
	if len(added) != 0 || len(removed) != 1 || removed[0] != b.ID {
		t.Fatalf("应移除 b：added=%v removed=%v", added, removed)
	}
	if got, _ := f.st.SemanticProjectIDs(f.ctx); len(got) != 1 || got[0] != a.ID {
		t.Fatalf("现在只该勾 a：%v", got)
	}
	if _, _, err := f.st.SetSemanticProjectIDs(f.ctx, []uint{a.ID, 9999}); err == nil {
		t.Fatal("不存在的项目应被拒绝")
	}
	if _, _, err := f.st.SetSemanticProjectIDs(f.ctx, []uint{0}); err == nil {
		t.Fatal("ID 0 应被拒绝")
	}
	// 被拒绝的整体更新不改变已勾选的
	if got, _ := f.st.SemanticProjectIDs(f.ctx); len(got) != 1 || got[0] != a.ID {
		t.Fatalf("被拒绝的更新改动了勾选：%v", got)
	}
	if _, removed, err = f.st.SetSemanticProjectIDs(f.ctx, nil); err != nil || len(removed) != 1 {
		t.Fatalf("清空应移除 a：%v %v", removed, err)
	}
}

// semWorld 造一个有两个项目、一个无项目工作流的世界，每一类内容各放进范围内与范围外的样本。
type semWorld struct {
	f                  *searchFix
	A, B               model.Project
	docA, docB, docOld model.ProjectDoc
	docArch, docDel    model.ProjectDoc
	taskA, taskAwf     model.WorkItem
	taskB, taskX       model.WorkItem
	cA, cB, cX         model.ConfirmItem
	sA, sArch, sB, sX  model.FeedbackSession
}

func newSemWorld(t *testing.T) *semWorld {
	f := newSearchFix(t)
	w := &semWorld{f: f}
	w.A = f.project("alpha", "wf-a1", "wf-a2")
	w.B = f.project("beta", "wf-b1")

	w.docA = f.doc("wf-a1", w.A.ID, "甲项目设计文档", "这是甲项目的设计文档正文，足够长以便嵌入。")
	w.docB = f.doc("wf-b1", w.B.ID, "乙项目设计文档", "这是乙项目的设计文档正文，足够长以便嵌入。")
	w.docOld = f.doc("wf-a1", 0, "挂在会话名下的老文档", "老文档没有迁进项目，项目范围里不含它。")
	w.docArch = f.doc("wf-a1", w.A.ID, "已归档文档", "这份文档已经归档，不该被嵌入，也不该被语义检索命中。")
	f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", w.docArch.ID).Update("status", model.DocStatusArchived).Error)
	w.docDel = f.doc("wf-a1", w.A.ID, "已删除文档", "这份文档被软删除了，不该出现。")
	f.must(f.st.db.Delete(&model.ProjectDoc{}, w.docDel.ID).Error)

	w.taskA = f.task("wf-a1", ProjectBoardKey(w.A.ID), "甲项目任务", "项目板上的任务")
	w.taskAwf = f.task("wf-a2", WorkflowBoardKey("wf-a2"), "甲项目工作流的独立板任务", "工作流自己的板")
	w.taskB = f.task("wf-b1", ProjectBoardKey(w.B.ID), "乙项目任务", "乙项目板")
	w.taskX = f.task("wf-x", WorkflowBoardKey("wf-x"), "无项目任务", "不在任何项目里")

	w.cA = f.confirm("wf-a1", "甲项目确认项", "甲项目的一个确认项")
	w.cB = f.confirm("wf-b1", "乙项目确认项", "乙项目的一个确认项")
	w.cX = f.confirm("wf-x", "无项目确认项", "不在任何项目里")

	w.sA = f.session("wf-a1", "甲项目会话", "甲项目的一次汇报")
	w.sArch = f.session("wf-a1", "甲项目归档会话", "已归档的汇报")
	f.must(f.st.db.Model(&model.FeedbackSession{}).Where("id = ?", w.sArch.ID).Update("status", "archived").Error)
	w.sB = f.session("wf-b1", "乙项目会话", "乙项目的一次汇报")
	w.sX = f.session("wf-x", "无项目会话", "不在任何项目里")
	return w
}

func TestSemanticEligibleScopeAndKinds(t *testing.T) {
	w := newSemWorld(t)
	f := w.f
	// 群：gA 绑定甲项目；gB 由乙的工作流参与；gX 无关；gArch 绑定甲但已归档
	f.group("g-a", "甲群", u(w.A.ID))
	f.group("g-b", "乙群", "", "wf-b1")
	f.group("g-x", "无关群", "", "wf-x")
	f.group("g-arch", "甲的归档群", u(w.A.ID))
	f.must(f.st.db.Model(&model.Conversation{}).Where("id = ?", "g-arch").Update("archived_at", time.Now()).Error)
	for _, g := range []string{"g-a", "g-b", "g-x", "g-arch"} {
		f.chat(g, "wf-a1", "群里的第一条消息")
		f.chat(g, "wf-a1", "群里的第二条消息")
	}
	// 非文本消息不计入
	f.must(f.st.db.Create(&model.ChatMessage{ConversationID: "g-a", Seq: 3, SenderKind: "system", Kind: "notice", Body: "系统提示"}).Error)

	all := append([]string(nil), SearchKinds...)
	set, err := f.st.SemanticEligible(f.ctx, all, []uint{w.A.ID})
	f.must(err)

	if got := semRefs(set, SearchKindDoc); len(got) != 1 || got[0] != u(w.docA.ID) {
		t.Errorf("文档：只该有 docA（不含老文档、已归档、已删除、乙项目）：%v", got)
	}
	wantTasks := []string{u(w.taskA.ID), u(w.taskAwf.ID)}
	sort.Strings(wantTasks)
	if got := semRefs(set, SearchKindTask); strings.Join(got, ",") != strings.Join(wantTasks, ",") {
		t.Errorf("任务：项目板与成员工作流的任务都该在，乙与无项目的不在：got %v want %v", got, wantTasks)
	}
	if got := semRefs(set, SearchKindConfirm); len(got) != 1 || got[0] != u(w.cA.ID) {
		t.Errorf("确认项：只该有 cA：%v", got)
	}
	sess := semRefs(set, SearchKindSession)
	hasA, hasArch, hasB, hasX := false, false, false, false
	for _, r := range sess {
		switch r {
		case w.sA.ID:
			hasA = true
		case w.sArch.ID:
			hasArch = true
		case w.sB.ID:
			hasB = true
		case w.sX.ID:
			hasX = true
		}
	}
	if !hasA || hasArch || hasB || hasX {
		t.Errorf("会话汇报：只该有 sA（不含归档、乙、无项目）：%v", sess)
	}
	if got := semRefs(set, SearchKindChat); len(got) != 1 || got[0] != "g-a/0" {
		t.Errorf("群消息：只该有甲项目绑定的群 g-a 的第 0 段（归档群、乙群、无关群都不在）：%v", got)
	}
	if info := set[SearchKindChat]["g-a/0"]; info.ConversationID != "g-a" || info.FP != "2|2|"+strconv.Itoa(utf8.RuneCountInString("群里的第一条消息")+utf8.RuneCountInString("群里的第二条消息")) {
		t.Errorf("群消息段的信息不对（非文本消息不该计入）：%+v", info)
	}

	// 只要文档
	only, err := f.st.SemanticEligible(f.ctx, []string{SearchKindDoc}, []uint{w.A.ID})
	f.must(err)
	if len(only) != 1 || len(only[SearchKindDoc]) != 1 {
		t.Errorf("只勾文档类型时只该有文档：%v", only)
	}
	// 并集
	both, err := f.st.SemanticEligible(f.ctx, []string{SearchKindDoc, SearchKindConfirm}, []uint{w.A.ID, w.B.ID})
	f.must(err)
	if len(both[SearchKindDoc]) != 2 || len(both[SearchKindConfirm]) != 2 {
		t.Errorf("两个项目的并集：%d 篇文档、%d 个确认项", len(both[SearchKindDoc]), len(both[SearchKindConfirm]))
	}
	// 没有项目 / 没有类型 = 什么都没有（同意范围的底线）
	if none, _ := f.st.SemanticEligible(f.ctx, all, nil); none.Count() != 0 {
		t.Errorf("没有勾选项目时不该有任何候选：%d", none.Count())
	}
	if none, _ := f.st.SemanticEligible(f.ctx, nil, []uint{w.A.ID}); none.Count() != 0 {
		t.Errorf("没有允许类型时不该有任何候选：%d", none.Count())
	}
	// 不存在的项目被跳过，不报错
	if odd, err := f.st.SemanticEligible(f.ctx, all, []uint{9999}); err != nil || odd.Count() != 0 {
		t.Errorf("不存在的项目应被跳过：%d %v", odd.Count(), err)
	}
	// 体积估算与归属快照
	if d := set[SearchKindDoc][u(w.docA.ID)]; d.Chars <= 0 || d.ProjectID != w.A.ID || d.WorkflowID != "wf-a1" || d.FP == "" {
		t.Errorf("文档的体积与归属快照不对：%+v", d)
	}
	if tk := set[SearchKindTask][u(w.taskA.ID)]; tk.ProjectID != w.A.ID {
		t.Errorf("项目板任务的 ProjectID 应取自板：%+v", tk)
	}
	if tk := set[SearchKindTask][u(w.taskAwf.ID)]; tk.ProjectID != 0 || tk.WorkflowID != "wf-a2" {
		t.Errorf("独立板任务没有 ProjectID：%+v", tk)
	}
}

// 每个候选条目都带着「属于哪些项目」：设置页据此按项目统计体量与覆盖率（含没勾选的项目，给「勾上之后会有多大」的预估）。
func TestSemanticEligibleOwners(t *testing.T) {
	w := newSemWorld(t)
	f := w.f
	f.group("g-a", "甲群", u(w.A.ID))
	f.group("g-b", "乙群", "", "wf-b1")
	f.chat("g-a", "wf-a1", "甲群的一条消息")
	f.chat("g-b", "wf-b1", "乙群的一条消息")

	all := append([]string(nil), SearchKinds...)
	set, err := f.st.SemanticEligible(f.ctx, all, []uint{w.A.ID, w.B.ID})
	f.must(err)
	owners := func(kind, ref string) string {
		info, ok := set[kind][ref]
		if !ok {
			return "<missing>"
		}
		return fmt.Sprint(info.Owners)
	}
	a, b := fmt.Sprint([]uint{w.A.ID}), fmt.Sprint([]uint{w.B.ID})
	cases := []struct{ kind, ref, want, what string }{
		{SearchKindDoc, u(w.docA.ID), a, "甲的文档"},
		{SearchKindDoc, u(w.docB.ID), b, "乙的文档"},
		{SearchKindTask, u(w.taskA.ID), a, "甲项目板上的任务"},
		{SearchKindTask, u(w.taskAwf.ID), a, "甲成员工作流自己板上的任务"},
		{SearchKindTask, u(w.taskB.ID), b, "乙项目板上的任务"},
		{SearchKindConfirm, u(w.cA.ID), a, "甲的确认项"},
		{SearchKindConfirm, u(w.cB.ID), b, "乙的确认项"},
		{SearchKindSession, w.sA.ID, a, "甲的会话汇报"},
		{SearchKindSession, w.sB.ID, b, "乙的会话汇报"},
		{SearchKindChat, "g-a/0", a, "甲绑定群的消息段"},
		{SearchKindChat, "g-b/0", b, "乙成员工作流参与的群的消息段"},
	}
	for _, c := range cases {
		if got := owners(c.kind, c.ref); got != c.want {
			t.Errorf("%s 的归属项目：got %s want %s", c.what, got, c.want)
		}
	}
	// 范围外的内容不会出现，也就没有归属
	if owners(SearchKindDoc, u(w.docOld.ID)) != "<missing>" || owners(SearchKindConfirm, u(w.cX.ID)) != "<missing>" {
		t.Error("无项目的内容不该出现在候选里")
	}
	// 只传一个项目时，归属只会是它（统计口径随传入的项目走）
	only, err := f.st.SemanticEligible(f.ctx, []string{SearchKindConfirm}, []uint{w.A.ID})
	f.must(err)
	if got := fmt.Sprint(only[SearchKindConfirm][u(w.cA.ID)].Owners); got != a {
		t.Errorf("单个项目时归属应只有它：%s", got)
	}

	// 一个工作流同一时刻只属于一个项目（最近的会话在哪个项目目录就归哪个），所以文档、任务、确认项、会话汇报只有一个归属；
	// 跨项目的群才会同时属于两个项目：绑定了甲，同时乙的工作流是它的成员。
	f.group("g-ab", "跨项目群", u(w.A.ID), "wf-b1")
	f.chat("g-ab", "wf-b1", "跨项目群里的一条消息")
	set, err = f.st.SemanticEligible(f.ctx, all, []uint{w.A.ID, w.B.ID})
	f.must(err)
	if got, want := owners(SearchKindChat, "g-ab/0"), fmt.Sprint([]uint{w.A.ID, w.B.ID}); got != want {
		t.Errorf("跨项目群的消息段应同时属于两个项目：got %s want %s", got, want)
	}
	if got := owners(SearchKindChat, "g-a/0"); got != a {
		t.Errorf("只绑定甲的群不受影响：%s", got)
	}
	// 总量不因共享而翻倍：一个条目仍只出现一次
	if n := len(set[SearchKindChat]); n != 3 {
		t.Errorf("共享不该让条目重复：群消息段应有 3 条（g-a、g-b、g-ab），got %d", n)
	}
	// 只勾乙时，跨项目群仍在范围内（乙的工作流是它的成员），归属里带着甲——统计时用「是否有任一归属项目被勾选」判断
	onlyB, err := f.st.SemanticEligible(f.ctx, []string{SearchKindChat}, []uint{w.B.ID})
	f.must(err)
	if got, ok := onlyB[SearchKindChat]["g-ab/0"]; !ok || fmt.Sprint(got.Owners) != b {
		t.Errorf("只传乙时，跨项目群的消息段仍在范围内，归属只含传入的项目：%+v ok=%v", got, ok)
	}
}

func TestSemanticEligibleChatSegments(t *testing.T) {
	f := newSearchFix(t)
	p := f.project("p", "wf-1")
	f.group("g", "大群", u(p.ID))
	for i := 1; i <= 450; i++ {
		f.chat("g", "wf-1", fmt.Sprintf("第 %d 条消息", i))
	}
	set, err := f.st.SemanticEligible(f.ctx, []string{SearchKindChat}, []uint{p.ID})
	f.must(err)
	// 段号 = seq / 200：seq 1..199 → 第 0 段，200..399 → 第 1 段，400..450 → 第 2 段
	if got := semRefs(set, SearchKindChat); strings.Join(got, ",") != "g/0,g/1,g/2" {
		t.Fatalf("450 条消息应成 3 段：%v", got)
	}
	seg0, seg1, seg2 := set[SearchKindChat]["g/0"].FP, set[SearchKindChat]["g/1"].FP, set[SearchKindChat]["g/2"].FP
	if !strings.HasPrefix(seg0, "199|199|") || !strings.HasPrefix(seg1, "200|399|") || !strings.HasPrefix(seg2, "51|450|") {
		t.Fatalf("段版本戳不对：%s %s %s", seg0, seg1, seg2)
	}
	// 追加消息：写满的段版本戳不变，最后一段变
	f.chat("g", "wf-1", "新来的一条消息")
	again, err := f.st.SemanticEligible(f.ctx, []string{SearchKindChat}, []uint{p.ID})
	f.must(err)
	if again[SearchKindChat]["g/0"].FP != seg0 || again[SearchKindChat]["g/1"].FP != seg1 {
		t.Fatal("写满的段版本戳不该因追加而变化")
	}
	if again[SearchKindChat]["g/2"].FP == seg2 {
		t.Fatal("最后一段的版本戳应随新消息变化")
	}
	// 回源读取：段内消息按 seq 升序，边界正确
	texts, err := f.st.SemanticLoad(f.ctx, SearchKindChat, []string{"g/0", "g/1", "g/2", "g/9", "bad-ref", "nope/0"})
	f.must(err)
	if len(texts) != 3 {
		t.Fatalf("应读到 3 段（不存在的段 / 坏 ref / 不存在的群被忽略）：%d", len(texts))
	}
	byRef := map[string]SemanticText{}
	for _, tx := range texts {
		byRef[tx.Ref] = tx
	}
	if m := byRef["g/0"].Messages; len(m) != 199 || m[0].Seq != 1 || m[198].Seq != 199 {
		t.Errorf("第 0 段应是 seq 1..199：%d 条", len(m))
	}
	if m := byRef["g/1"].Messages; len(m) != 200 || m[0].Seq != 200 || m[199].Seq != 399 {
		t.Errorf("第 1 段应是 seq 200..399：%d 条", len(m))
	}
	if m := byRef["g/2"].Messages; len(m) != 52 || byRef["g/2"].DisplayTitle != "大群" || m[0].Seq != 400 {
		t.Errorf("第 2 段应有 52 条（含新追加的）且带群名：%d 条 %q", len(m), byRef["g/2"].DisplayTitle)
	}
	// 回源读到的版本戳必须与对账用的口径一致（中文消息：SQL length() 数字符，不是字节），否则会无限重新嵌入
	for ref, e := range again[SearchKindChat] {
		if byRef[ref].FP != e.FP {
			t.Errorf("%s：回源版本戳 %s 与对账版本戳 %s 不一致", ref, byRef[ref].FP, e.FP)
		}
	}
}

func semEntry(kind, ref, sig string) model.EmbedEntry {
	return model.EmbedEntry{Kind: kind, Ref: ref, FP: "fp1", TextHash: "th1", Sig: sig, State: "ok", WorkflowID: "wf", ProjectID: 1}
}

func semChunk(seq int, hash string, vec ...byte) model.EmbedChunk {
	return model.EmbedChunk{Seq: seq, Hash: hash, Dims: len(vec), Scale: 0.01, Vec: vec}
}

func TestSemanticPutScanDeleteClear(t *testing.T) {
	f := newSearchFix(t)
	sig := "m|4"
	f.must(f.st.SemanticPut(f.ctx, semEntry("doc", "1", sig), []model.EmbedChunk{semChunk(0, "h0", 1, 2, 3, 4), semChunk(1, "h1", 5, 6, 7, 8)}))
	f.must(f.st.SemanticPut(f.ctx, semEntry("doc", "2", sig), []model.EmbedChunk{semChunk(0, "h2", 9, 9, 9, 9)}))
	f.must(f.st.SemanticPut(f.ctx, semEntry("task", "7", "other|4"), []model.EmbedChunk{semChunk(0, "h3", 1, 1, 1, 1)}))
	skipped := semEntry("doc", "3", sig)
	skipped.State = "skipped"
	f.must(f.st.SemanticPut(f.ctx, skipped, nil))

	entries, err := f.st.SemanticEntries(f.ctx)
	f.must(err)
	if len(entries["doc"]) != 3 || len(entries["task"]) != 1 || entries["doc"]["1"].Chunks != 2 {
		t.Fatalf("条目不对：%+v", entries)
	}

	// 孤儿块（没有对应条目）不该被扫描出来
	f.must(f.st.db.Create(&model.EmbedChunk{Kind: "doc", Ref: "999", Seq: 0, Hash: "orphan", Dims: 4, Scale: 1, Vec: []byte{1, 1, 1, 1}}).Error)

	var seen []string
	f.must(f.st.SemanticScan(f.ctx, sig, func(e model.EmbedEntry, chunks []model.EmbedChunk) error {
		seen = append(seen, fmt.Sprintf("%s/%s:%d", e.Kind, e.Ref, len(chunks)))
		for i, c := range chunks {
			if c.Seq != i {
				t.Errorf("块应按 seq 升序：%s/%s 第 %d 块 seq=%d", e.Kind, e.Ref, i, c.Seq)
			}
		}
		return nil
	}))
	if strings.Join(seen, ",") != "doc/1:2,doc/2:1" {
		t.Fatalf("只该扫出当前签名、state=ok、有块的条目：%v", seen)
	}

	// 复用：按块哈希取现有向量
	vecs, err := f.st.SemanticChunkVectors(f.ctx, "doc", "1")
	f.must(err)
	if len(vecs) != 2 || vecs["h1"].Vec[0] != 5 {
		t.Fatalf("块哈希索引不对：%+v", vecs)
	}

	// 整体替换一个条目的块
	f.must(f.st.SemanticPut(f.ctx, semEntry("doc", "1", sig), []model.EmbedChunk{semChunk(0, "h9", 7, 7, 7, 7)}))
	vecs, _ = f.st.SemanticChunkVectors(f.ctx, "doc", "1")
	if len(vecs) != 1 || vecs["h9"].Vec[0] != 7 {
		t.Fatalf("替换后应只剩新块：%+v", vecs)
	}
	if e, _ := f.st.SemanticEntries(f.ctx); e["doc"]["1"].Chunks != 1 {
		t.Fatalf("条目的块数应同步：%+v", e["doc"]["1"])
	}

	// 只更新版本戳：向量原样保留
	touched := semEntry("doc", "1", sig)
	touched.FP, touched.WorkflowID, touched.ProjectID = "fp2", "wf-new", 42
	f.must(f.st.SemanticTouchEntry(f.ctx, touched))
	e, _ := f.st.SemanticEntries(f.ctx)
	if e["doc"]["1"].FP != "fp2" || e["doc"]["1"].WorkflowID != "wf-new" || e["doc"]["1"].ProjectID != 42 || e["doc"]["1"].TextHash != "th1" {
		t.Fatalf("Touch 只该更新版本戳与归属：%+v", e["doc"]["1"])
	}
	if v, _ := f.st.SemanticChunkVectors(f.ctx, "doc", "1"); len(v) != 1 {
		t.Fatal("Touch 不该动向量")
	}

	st, err := f.st.SemanticStats(f.ctx, sig)
	f.must(err)
	// 块总数是物理行数（含上面故意造的孤儿块，共 4 行）；体积按「条目的块数 × 签名里的维度」折算：
	// 3 个 ok 条目各 1 块、每块 4 字节 = 12，孤儿块不计入（统计不去扫向量表本身，见 SemanticStats）。
	if st.Entries != 3 || st.Skipped != 1 || st.Failed != 0 || st.StaleSig != 1 || st.Chunks != 4 || st.VecBytes != 12 || st.Truncated != 0 {
		t.Fatalf("统计不对：%+v", st)
	}

	// 删除条目连带删块
	f.must(f.st.SemanticDeleteEntries(f.ctx, []SemanticKey{{"doc", "1"}, {"task", "7"}, {"doc", "nope"}}))
	e, _ = f.st.SemanticEntries(f.ctx)
	if _, ok := e["doc"]["1"]; ok || len(e["task"]) != 0 {
		t.Fatalf("条目没删掉：%+v", e)
	}
	if v, _ := f.st.SemanticChunkVectors(f.ctx, "doc", "1"); len(v) != 0 {
		t.Fatal("块没有随条目删除")
	}
	if v, _ := f.st.SemanticChunkVectors(f.ctx, "doc", "2"); len(v) != 1 {
		t.Fatal("别的条目的块不该被删")
	}

	n, c, err := f.st.SemanticClear(f.ctx)
	f.must(err)
	if n != 2 || c < 2 {
		t.Fatalf("清空应删掉剩下的 2 个条目：entries=%d chunks=%d", n, c)
	}
	if st, _ := f.st.SemanticStats(f.ctx, sig); st.Entries != 0 || st.Chunks != 0 || st.Skipped != 0 {
		t.Fatalf("清空后应全为 0：%+v", st)
	}
	if err := f.st.SemanticPut(f.ctx, model.EmbedEntry{}, nil); err == nil {
		t.Fatal("缺少类型或 ref 的条目应被拒绝")
	}
}

func TestSemanticLoadTextsPerKind(t *testing.T) {
	w := newSemWorld(t)
	f := w.f
	docs, err := f.st.SemanticLoad(f.ctx, SearchKindDoc, []string{u(w.docA.ID), u(w.docDel.ID), "99999"})
	f.must(err)
	if len(docs) != 1 || docs[0].Ref != u(w.docA.ID) {
		t.Fatalf("已删除与不存在的文档不该读到：%+v", docs)
	}
	d := docs[0]
	if !strings.Contains(d.EmbedTitle, "甲项目设计文档") || !strings.Contains(d.EmbedTitle, w.docA.Path) ||
		!strings.Contains(d.Body, "甲项目的设计文档正文") || d.ProjectID != w.A.ID || d.WorkflowID != "wf-a1" || d.DisplayTitle != "甲项目设计文档" {
		t.Fatalf("文档文本不对：%+v", d)
	}
	tasks, err := f.st.SemanticLoad(f.ctx, SearchKindTask, []string{u(w.taskA.ID)})
	f.must(err)
	if len(tasks) != 1 || tasks[0].ProjectID != w.A.ID || !strings.Contains(tasks[0].Body, "项目板上的任务") {
		t.Fatalf("任务文本不对：%+v", tasks)
	}
	cs, err := f.st.SemanticLoad(f.ctx, SearchKindConfirm, []string{u(w.cA.ID)})
	f.must(err)
	if len(cs) != 1 || !strings.Contains(cs[0].Body, "同意方案") {
		t.Fatalf("确认项正文应含选项：%+v", cs)
	}
	ss, err := f.st.SemanticLoad(f.ctx, SearchKindSession, []string{w.sA.ID, w.sArch.ID})
	f.must(err)
	if len(ss) != 2 {
		t.Fatalf("会话应读到两条：%d", len(ss))
	}
	for _, s := range ss {
		if s.Ref == w.sArch.ID && !s.Archived {
			t.Error("归档会话应标记 Archived")
		}
		if s.Ref == w.sA.ID && s.Archived {
			t.Error("普通会话不该标记 Archived")
		}
	}
	if _, err := f.st.SemanticLoad(f.ctx, "terminal", []string{"1"}); err == nil {
		t.Fatal("不认识的类型应报错")
	}
	if got, err := f.st.SemanticLoad(f.ctx, SearchKindDoc, nil); err != nil || got != nil {
		t.Fatal("空 refs 应返回空")
	}
}

func TestSemanticVisibleHonoursScopeArchiveAndDrift(t *testing.T) {
	w := newSemWorld(t)
	f := w.f
	f.group("g-a", "甲群", u(w.A.ID))
	f.group("g-b", "乙群", "", "wf-b1")
	f.chat("g-a", "wf-a1", "甲群的消息")
	f.chat("g-b", "wf-b1", "乙群的消息")

	cands := []SemanticKey{
		{SearchKindDoc, u(w.docA.ID)}, {SearchKindDoc, u(w.docB.ID)}, {SearchKindDoc, u(w.docDel.ID)},
		{SearchKindTask, u(w.taskA.ID)}, {SearchKindTask, u(w.taskB.ID)}, {SearchKindTask, u(w.taskX.ID)},
		{SearchKindConfirm, u(w.cA.ID)}, {SearchKindConfirm, u(w.cB.ID)},
		{SearchKindSession, w.sA.ID}, {SearchKindSession, w.sArch.ID}, {SearchKindSession, w.sB.ID},
		{SearchKindChat, "g-a/0"}, {SearchKindChat, "g-b/0"},
	}
	visibleKeys := func(scope *SemanticScope) []string {
		m, err := f.st.SemanticVisible(f.ctx, scope, cands)
		f.must(err)
		var out []string
		for k := range m {
			out = append(out, strings.ReplaceAll(k, "\x00", ":"))
		}
		sort.Strings(out)
		return out
	}

	scopeA, err := f.st.SemanticScopeFor(f.ctx, SearchQuery{ProjectID: w.A.ID})
	f.must(err)
	got := visibleKeys(scopeA)
	want := []string{
		"doc:" + u(w.docA.ID), "task:" + u(w.taskA.ID), "confirm:" + u(w.cA.ID), "session:" + w.sA.ID, "chat:g-a/0",
	}
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("项目甲的范围：\n got  %v\n want %v", got, want)
	}

	// 全库范围：除已删除、已归档外都可见（文档 2 + 任务 3 + 确认项 2 + 会话 2（不含归档）+ 群 2 = 11）
	global, err := f.st.SemanticScopeFor(f.ctx, SearchQuery{})
	f.must(err)
	all := visibleKeys(global)
	if len(all) != 11 {
		t.Fatalf("全库范围应有 11 条：%d %v", len(all), all)
	}
	for _, k := range all {
		if k == "session:"+w.sArch.ID || k == "doc:"+u(w.docDel.ID) {
			t.Fatalf("已归档 / 已删除的内容不该可见：%s", k)
		}
	}

	// 归属漂移：docA 被移到项目乙，嵌入时的快照还说它在甲——回源时按真实归属判断，甲范围里不再可见
	f.must(f.st.db.Model(&model.ProjectDoc{}).Where("id = ?", w.docA.ID).Update("project_id", w.B.ID).Error)
	if has := strings.Join(visibleKeys(scopeA), "|"); strings.Contains(has, "doc:"+u(w.docA.ID)) {
		t.Fatalf("文档移走之后，甲范围里不该还看得到：%s", has)
	}
	// 群被归档后不可见
	f.must(f.st.db.Model(&model.Conversation{}).Where("id = ?", "g-a").Update("archived_at", time.Now()).Error)
	if has := strings.Join(visibleKeys(scopeA), "|"); strings.Contains(has, "chat:g-a/0") {
		t.Fatalf("归档群的消息不该可见：%s", has)
	}

	// AllowsMeta 与回源判断同口径
	if !scopeA.AllowsMeta(SearchKindDoc, "wf-a1", w.A.ID, "") || scopeA.AllowsMeta(SearchKindDoc, "wf-a1", w.B.ID, "") {
		t.Fatal("AllowsMeta：文档按 project_id 判断")
	}
	if !scopeA.AllowsMeta(SearchKindConfirm, "wf-a2", 0, "") || scopeA.AllowsMeta(SearchKindConfirm, "wf-b1", 0, "") {
		t.Fatal("AllowsMeta：确认项按工作流判断")
	}
	if !global.AllowsMeta(SearchKindChat, "", 0, "whatever") {
		t.Fatal("AllowsMeta：全库范围全部放行")
	}
}

func TestParseSemanticChatRef(t *testing.T) {
	cases := []struct {
		in   string
		conv string
		seg  int64
		ok   bool
	}{
		{"g-1/0", "g-1", 0, true},
		{"abc/def/12", "abc/def", 12, true},
		{"nogroup", "", 0, false},
		{"/3", "", 0, false},
		{"g/", "", 0, false},
		{"g/-1", "", 0, false},
		{"g/x", "", 0, false},
	}
	for _, c := range cases {
		conv, seg, ok := ParseSemanticChatRef(c.in)
		if ok != c.ok || conv != c.conv || seg != c.seg {
			t.Errorf("ParseSemanticChatRef(%q) = %q,%d,%v，期望 %q,%d,%v", c.in, conv, seg, ok, c.conv, c.seg, c.ok)
		}
	}
}

func TestSemanticScanPagesAcrossManyEntries(t *testing.T) {
	f := newSearchFix(t)
	sig := "m|2"
	const n = 250 // 超过一页（100），覆盖按 (kind, ref) 翻页
	for i := 0; i < n; i++ {
		kind := "doc"
		if i%2 == 1 {
			kind = "task"
		}
		ref := fmt.Sprintf("%04d", i)
		chunks := []model.EmbedChunk{semChunk(0, "a"+ref, 1, 2)}
		if i%3 == 0 {
			chunks = append(chunks, semChunk(1, "b"+ref, 3, 4))
		}
		f.must(f.st.SemanticPut(f.ctx, semEntry(kind, ref, sig), chunks))
	}
	// 另一个签名与 skipped 的条目不该出现
	f.must(f.st.SemanticPut(f.ctx, semEntry("doc", "zzz-other-sig", "x|2"), []model.EmbedChunk{semChunk(0, "o", 1, 2)}))
	sk := semEntry("doc", "zzz-skipped", sig)
	sk.State = "skipped"
	f.must(f.st.SemanticPut(f.ctx, sk, nil))

	count, chunkCount := 0, 0
	var prev string
	f.must(f.st.SemanticScan(f.ctx, sig, func(e model.EmbedEntry, chunks []model.EmbedChunk) error {
		key := e.Kind + "/" + e.Ref
		if prev != "" && key <= prev {
			t.Fatalf("应按 (类型, ref) 升序且不重复：%s 排在 %s 之后", key, prev)
		}
		prev = key
		count++
		chunkCount += len(chunks)
		return nil
	}))
	wantChunks := n
	for i := 0; i < n; i++ {
		if i%3 == 0 {
			wantChunks++
		}
	}
	if count != n || chunkCount != wantChunks {
		t.Fatalf("应扫出 %d 个条目 %d 个块，实际 %d / %d", n, wantChunks, count, chunkCount)
	}
	// fn 返回错误应立即中止并原样返回
	calls := 0
	boom := fmt.Errorf("boom")
	if err := f.st.SemanticScan(f.ctx, sig, func(model.EmbedEntry, []model.EmbedChunk) error { calls++; return boom }); err != boom || calls != 1 {
		t.Fatalf("回调出错应立即中止：err=%v calls=%d", err, calls)
	}
}

func TestSemanticPauseReasonAndPrune(t *testing.T) {
	f := newSearchFix(t)
	a := f.project("a", "wf-a")
	b := f.project("b", "wf-b")
	if _, _, err := f.st.SetSemanticProjectIDs(f.ctx, []uint{a.ID, b.ID}); err != nil {
		t.Fatal(err)
	}
	run, err := f.st.UpdateSemanticRun(f.ctx, func(r SemanticRun) SemanticRun {
		r.Enabled, r.Paused, r.PauseReason = true, true, "服务拒绝了这把 key"
		return r
	}, nil)
	f.must(err)
	if got, _ := f.st.GetSemanticRun(f.ctx); got.PauseReason != run.PauseReason || !got.Paused {
		t.Fatalf("自动暂停的原因应保存：%+v", got)
	}
	// 继续运行时原因被清掉，不会残留成「幽灵原因」
	run, err = f.st.UpdateSemanticRun(f.ctx, func(r SemanticRun) SemanticRun { r.Paused = false; return r }, nil)
	f.must(err)
	if got, _ := f.st.GetSemanticRun(f.ctx); got.PauseReason != "" || got.Paused {
		t.Fatalf("取消暂停后不该保留原因：%+v", got)
	}

	// 删除项目 b 之后，悬空的勾选被清掉，a 保留
	f.must(f.st.db.Delete(&model.Project{}, b.ID).Error)
	gone, err := f.st.PruneSemanticProjects(f.ctx)
	f.must(err)
	if len(gone) != 1 || gone[0] != b.ID {
		t.Fatalf("应只清掉 b：%v", gone)
	}
	if ids, _ := f.st.SemanticProjectIDs(f.ctx); len(ids) != 1 || ids[0] != a.ID {
		t.Fatalf("a 应保留：%v", ids)
	}
	if gone, _ := f.st.PruneSemanticProjects(f.ctx); len(gone) != 0 {
		t.Fatalf("再清一次应没有变化：%v", gone)
	}
}

func TestSemanticScopeUnionAllowsOnlyTickedProjects(t *testing.T) {
	w := newSemWorld(t)
	f := w.f
	f.group("g-a", "甲群", u(w.A.ID))
	f.group("g-b", "乙群", "", "wf-b1")
	f.group("g-x", "无关群", "", "wf-x")
	for _, g := range []string{"g-a", "g-b", "g-x"} {
		f.chat(g, "wf-a1", "消息")
	}
	cands := []SemanticKey{
		{SearchKindDoc, u(w.docA.ID)}, {SearchKindDoc, u(w.docB.ID)}, {SearchKindDoc, u(w.docOld.ID)},
		{SearchKindTask, u(w.taskA.ID)}, {SearchKindTask, u(w.taskAwf.ID)}, {SearchKindTask, u(w.taskB.ID)}, {SearchKindTask, u(w.taskX.ID)},
		{SearchKindConfirm, u(w.cA.ID)}, {SearchKindConfirm, u(w.cB.ID)}, {SearchKindConfirm, u(w.cX.ID)},
		{SearchKindSession, w.sA.ID}, {SearchKindSession, w.sX.ID},
		{SearchKindChat, "g-a/0"}, {SearchKindChat, "g-b/0"}, {SearchKindChat, "g-x/0"},
	}
	keys := func(ps ...uint) []string {
		sc, err := f.st.SemanticScopeUnion(f.ctx, ps)
		f.must(err)
		m, err := f.st.SemanticVisible(f.ctx, sc, cands)
		f.must(err)
		var out []string
		for k := range m {
			out = append(out, strings.ReplaceAll(k, "\x00", ":"))
		}
		sort.Strings(out)
		return out
	}
	// 没有项目：什么都不放行
	if got := keys(); len(got) != 0 {
		t.Fatalf("没有勾选项目时不该放行任何内容：%v", got)
	}
	// 只有甲
	gotA := keys(w.A.ID)
	for _, k := range gotA {
		if strings.Contains(k, u(w.docB.ID)) && strings.HasPrefix(k, "doc:") || strings.HasPrefix(k, "confirm:"+u(w.cB.ID)) || k == "chat:g-b/0" || k == "chat:g-x/0" {
			t.Fatalf("甲的范围不该含乙 / 无关内容：%s", k)
		}
	}
	want := []string{"doc:" + u(w.docA.ID), "task:" + u(w.taskA.ID), "task:" + u(w.taskAwf.ID), "confirm:" + u(w.cA.ID), "session:" + w.sA.ID, "chat:g-a/0"}
	sort.Strings(want)
	if strings.Join(gotA, "|") != strings.Join(want, "|") {
		t.Fatalf("甲的范围：\n got  %v\n want %v", gotA, want)
	}
	// 甲 + 乙：并集，且仍不含无项目内容与「挂在会话名下的老文档」
	gotAB := keys(w.A.ID, w.B.ID)
	have := map[string]bool{}
	for _, k := range gotAB {
		have[k] = true
	}
	for _, k := range []string{"doc:" + u(w.docA.ID), "doc:" + u(w.docB.ID), "task:" + u(w.taskB.ID), "confirm:" + u(w.cB.ID), "chat:g-b/0"} {
		if !have[k] {
			t.Fatalf("并集里应包含 %s：%v", k, gotAB)
		}
	}
	for _, k := range []string{"doc:" + u(w.docOld.ID), "task:" + u(w.taskX.ID), "confirm:" + u(w.cX.ID), "session:" + w.sX.ID, "chat:g-x/0"} {
		if have[k] {
			t.Fatalf("并集里不该包含 %s", k)
		}
	}
	// 不存在的项目被忽略，不报错
	if got := keys(9999); len(got) != 0 {
		t.Fatalf("不存在的项目不该放行任何内容：%v", got)
	}
}

// 统计要把「失败」「太短不嵌入」「超长截断」「旧签名」分开数，体积按块数与维度折算（不依赖向量表的内容）。
func TestSemanticStatsSeparatesFailedTruncatedAndStale(t *testing.T) {
	f := newSearchFix(t)
	cur := "m|4"

	trunc := semEntry("doc", "t", cur)
	trunc.Truncated = true
	f.must(f.st.SemanticPut(f.ctx, trunc, []model.EmbedChunk{semChunk(0, "a", 1, 2, 3, 4), semChunk(1, "b", 1, 2, 3, 4), semChunk(2, "c", 1, 2, 3, 4)}))
	f.must(f.st.SemanticPut(f.ctx, semEntry("doc", "plain", cur), []model.EmbedChunk{semChunk(0, "d", 1, 2, 3, 4)}))
	f.must(f.st.SemanticPut(f.ctx, semEntry("task", "old", "old-model|8"), []model.EmbedChunk{semChunk(0, "e", 1, 2, 3, 4, 5, 6, 7, 8)}))
	short := semEntry("doc", "short", "")
	short.State = "skipped"
	f.must(f.st.SemanticPut(f.ctx, short, nil))
	failed := semEntry("doc", "failed", "failed|"+cur)
	failed.State = "skipped"
	f.must(f.st.SemanticPut(f.ctx, failed, nil))
	failed2 := semEntry("task", "failed2", "failed|"+cur)
	failed2.State = "skipped"
	f.must(f.st.SemanticPut(f.ctx, failed2, nil))

	st, err := f.st.SemanticStats(f.ctx, cur)
	f.must(err)
	want := SemanticStats{Entries: 3, Skipped: 1, Failed: 2, Chunks: 5, StaleSig: 1, VecBytes: 4*4 + 1*8, Truncated: 1}
	if st != want {
		t.Fatalf("统计不对：got %+v want %+v", st, want)
	}

	// 签名格式异常时体积按 0 折算，不 panic
	if semanticSigDims("no-pipe") != 0 || semanticSigDims("m|x") != 0 || semanticSigDims("a|b|16") != 16 {
		t.Fatal("签名维度解析不对")
	}
}

// 条目记下嵌入时的单条块数上限（#276）：写入与覆盖照单全收；只更新版本戳（Touch）时，0 表示「没有新信息」、不能把已记的上限冲掉，
// 大于 0 才写入（补后半部分被服务拒绝时靠它记下新上限，免得每轮对账都重试）。
func TestSemanticEntryChunkCapIsRecordedAndTouchOnlyWritesPositive(t *testing.T) {
	f := newSearchFix(t)
	sig := "m|4"
	capOf := func() int {
		t.Helper()
		e, err := f.st.SemanticEntries(f.ctx)
		f.must(err)
		return e["doc"]["1"].ChunkCap
	}

	// 旧版本写入的条目没有这个字段：读出来是 0（含义是「按 200 算」，由语义模块解释）
	f.must(f.st.SemanticPut(f.ctx, semEntry("doc", "1", sig), []model.EmbedChunk{semChunk(0, "h0", 1, 2, 3, 4)}))
	if got := capOf(); got != 0 {
		t.Fatalf("没填上限的条目应读出 0，得到 %d", got)
	}

	withCap := semEntry("doc", "1", sig)
	withCap.Truncated, withCap.ChunkCap = true, 600
	f.must(f.st.SemanticPut(f.ctx, withCap, []model.EmbedChunk{semChunk(0, "h0", 1, 2, 3, 4)}))
	if got := capOf(); got != 600 {
		t.Fatalf("写入的上限应原样读出，得到 %d", got)
	}

	// Touch 带 0：不动已记的上限；其余版本戳照常更新
	touch := semEntry("doc", "1", sig)
	touch.FP, touch.ChunkCap = "fp2", 0
	f.must(f.st.SemanticTouchEntry(f.ctx, touch))
	e, _ := f.st.SemanticEntries(f.ctx)
	if e["doc"]["1"].ChunkCap != 600 || e["doc"]["1"].FP != "fp2" || !e["doc"]["1"].Truncated {
		t.Fatalf("Touch 带 0 不该改上限与截断标记：%+v", e["doc"]["1"])
	}

	// Touch 带正数：写入新上限，且不碰向量与块数
	touch.ChunkCap = 200
	f.must(f.st.SemanticTouchEntry(f.ctx, touch))
	if got := capOf(); got != 200 {
		t.Fatalf("Touch 带正数应写入，得到 %d", got)
	}
	if v, _ := f.st.SemanticChunkVectors(f.ctx, "doc", "1"); len(v) != 1 {
		t.Fatal("Touch 不该动向量")
	}

	// 整体覆盖（重做完成）：以新写入的为准，包括回到 0
	f.must(f.st.SemanticPut(f.ctx, semEntry("doc", "1", sig), []model.EmbedChunk{semChunk(0, "h1", 4, 3, 2, 1)}))
	if got := capOf(); got != 0 {
		t.Fatalf("整体覆盖应以新写入的为准，得到 %d", got)
	}
}

// 旧库升级：embed_entries 没有 chunk_cap 列时，启动迁移自动补上（默认 0），已有条目的数据原样保留。
func TestSemanticChunkCapColumnIsAddedToALegacyTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	ctx := context.Background()
	sig := "m|4"

	st := openFileStore(t, path)
	e := semEntry("doc", "1", sig)
	e.Truncated, e.ChunkCap = true, 200
	if err := st.SemanticPut(ctx, e, []model.EmbedChunk{semChunk(0, "h0", 1, 2, 3, 4)}); err != nil {
		t.Fatal(err)
	}
	// 还原成旧版本的表结构：这一列还不存在
	if err := st.db.Exec("ALTER TABLE embed_entries DROP COLUMN chunk_cap").Error; err != nil {
		t.Fatalf("构造旧库失败：%v", err)
	}
	if st.db.Migrator().HasColumn(&model.EmbedEntry{}, "chunk_cap") {
		t.Fatal("旧库不该有 chunk_cap 列")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2 := openFileStore(t, path)
	if !st2.db.Migrator().HasColumn(&model.EmbedEntry{}, "chunk_cap") {
		t.Fatal("启动迁移应补上 chunk_cap 列")
	}
	got, err := st2.SemanticEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := got["doc"]["1"]
	if old.ChunkCap != 0 || !old.Truncated || old.Chunks != 1 || old.TextHash != "th1" || old.Sig != sig || old.State != "ok" {
		t.Fatalf("旧条目应原样保留且上限为 0（按 200 算）：%+v", old)
	}
	if v, _ := st2.SemanticChunkVectors(ctx, "doc", "1"); len(v) != 1 {
		t.Fatal("旧条目的向量应保留")
	}
	// 补列之后可以正常记录上限
	old.ChunkCap = 600
	if err := st2.SemanticTouchEntry(ctx, old); err != nil {
		t.Fatal(err)
	}
	got, _ = st2.SemanticEntries(ctx)
	if got["doc"]["1"].ChunkCap != 600 {
		t.Fatalf("补列之后应能写入上限：%+v", got["doc"]["1"])
	}
}
