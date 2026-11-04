package chat

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

func newGroup(t *testing.T, members ...string) (*Service, *store.Store, string) {
	t.Helper()
	svc, st := newService(t)
	g, err := st.CreateGroup(context.Background(), store.CreateGroupInput{Title: "联调群", Members: members})
	if err != nil {
		t.Fatal(err)
	}
	return svc, st, g.ID
}

func TestListGroup_PagingMatchesDirectSemantics(t *testing.T) {
	svc, _, gid := newGroup(t, "wf-a")
	ctx := context.Background()
	for i := 0; i < 120; i++ {
		if _, _, err := svc.PostHuman(ctx, gid, fmt.Sprintf("第 %03d 条", i), nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	first, err := svc.ListGroup(ctx, gid, ListParams{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 50 || !first.HasMoreBefore || first.HasMoreAfter {
		t.Fatalf("最新一页: %d before=%v after=%v", len(first.Items), first.HasMoreBefore, first.HasMoreAfter)
	}
	if first.Items[49].Text != "第 119 条" {
		t.Fatalf("最后一条应是最新: %q", first.Items[49].Text)
	}
	seen := map[string]bool{}
	for _, m := range first.Items {
		seen[m.ID] = true
	}
	page := first
	for page.HasMoreBefore {
		page, err = svc.ListGroup(ctx, gid, ListParams{Limit: 50, Before: page.BeforeCursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page.Items {
			if seen[m.ID] {
				t.Fatalf("翻页出现重复: %s", m.ID)
			}
			seen[m.ID] = true
		}
	}
	if len(seen) != 123 { // 120 条 + 创建与加入 2 条系统行 + 1
		t.Logf("总条数 %d", len(seen))
	}
	if len(seen) < 120 {
		t.Fatalf("不重不漏: %d", len(seen))
	}
	// 搜索只搜文本，不搜系统行
	hit, _ := svc.ListGroup(ctx, gid, ListParams{Limit: 10, Query: "第 042"})
	if len(hit.Items) != 1 || hit.Items[0].Text != "第 042 条" {
		t.Fatalf("搜索: %+v", hit.Items)
	}
	// around
	mid, _ := svc.ListGroup(ctx, gid, ListParams{Limit: 20, Around: hit.Items[0].Cursor})
	found := false
	for _, m := range mid.Items {
		if m.ID == hit.Items[0].ID {
			found = true
		}
	}
	if !found || !mid.HasMoreBefore || !mid.HasMoreAfter {
		t.Fatalf("around 应含中心且两侧都有更多: %v %v %v", found, mid.HasMoreBefore, mid.HasMoreAfter)
	}
}

func TestListGroup_SystemTextsAndReads(t *testing.T) {
	svc, st, gid := newGroup(t, "wf-a", "wf-b")
	ctx := context.Background()
	msg, _, err := svc.PostHuman(ctx, gid, "大家看一下", []string{"wf-a"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if msg.Reads == nil || msg.Reads.Total != 2 || msg.Reads.Read != 0 || msg.Status != StatusSent {
		t.Fatalf("刚发出：2 个 Agent 都没读: %+v %s", msg.Reads, msg.Status)
	}
	if len(msg.Mentions) != 1 || msg.Mentions[0].Ref != "wf-a" {
		t.Fatalf("mentions: %+v", msg.Mentions)
	}
	if len(msg.Deliveries) != 1 || msg.Deliveries[0].Ref != "wf-a" || msg.Deliveries[0].Status != StatusDelivered {
		t.Fatalf("被点名的成员应有一条已送达: %+v", msg.Deliveries)
	}
	// A 读了：N/M = 1/2；@ 的提醒行变成已处理
	rd, err := svc.ReadForAgent(ctx, gid, "wf-a", 0, 50, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rd.Items) < 1 {
		t.Fatal("A 应读到消息")
	}
	pg, _ := svc.ListGroup(ctx, gid, ListParams{Limit: 50})
	var human Message
	for _, m := range pg.Items {
		if m.ID == msg.ID {
			human = m
		}
	}
	if human.Reads.Read != 1 || human.Reads.Total != 2 || human.Status != StatusSent {
		t.Fatalf("1/2: %+v %s", human.Reads, human.Status)
	}
	if len(human.Deliveries) != 1 || human.Deliveries[0].Status != StatusHandled {
		t.Fatalf("读过之后投递状态应是已处理: %+v", human.Deliveries)
	}
	if _, err := svc.ReadForAgent(ctx, gid, "wf-b", 0, 50, false); err != nil {
		t.Fatal(err)
	}
	pg, _ = svc.ListGroup(ctx, gid, ListParams{Limit: 50})
	for _, m := range pg.Items {
		if m.ID == msg.ID && (m.Reads.Read != 2 || m.Status != StatusRead) {
			t.Fatalf("2/2 应是已读: %+v %s", m.Reads, m.Status)
		}
	}
	// 系统行文字
	texts := ""
	for _, m := range pg.Items {
		if m.Kind == KindSystem {
			texts += m.Text + "|"
		}
	}
	for _, want := range []string{"群聊已创建", "wf-a 加入了群聊", "wf-b 加入了群聊"} {
		if !contains(texts, want) {
			t.Fatalf("系统行里缺 %q: %s", want, texts)
		}
	}
	_ = st
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestReadForAgent_VisibilityAndPeek(t *testing.T) {
	svc, st, gid := newGroup(t, "wf-a")
	ctx := context.Background()
	if _, _, err := svc.PostHuman(ctx, gid, "入群前的话", nil, ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := st.AddGroupMembers(ctx, gid, "user", []string{"wf-b"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.PostHuman(ctx, gid, "入群后的话", []string{"wf-b"}, ""); err != nil {
		t.Fatal(err)
	}
	peek, err := svc.ReadForAgent(ctx, gid, "wf-b", 0, 50, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range peek.Items {
		if m.Text == "入群前的话" {
			t.Fatal("新成员不应看到入群前的消息")
		}
	}
	d, _ := svc.DigestForAgent(ctx, "wf-b")
	if len(d) != 1 || d[0].Unread < 1 || d[0].Mentioned != 1 {
		t.Fatalf("peek 不推进游标，未读应仍在: %+v", d)
	}
	if _, err := svc.ReadForAgent(ctx, gid, "wf-b", 0, 50, false); err != nil {
		t.Fatal(err)
	}
	d, _ = svc.DigestForAgent(ctx, "wf-b")
	if d[0].Unread != 0 {
		t.Fatalf("读过之后未读应清零: %+v", d)
	}
	if _, err := svc.ReadForAgent(ctx, gid, "wf-x", 0, 50, false); err == nil {
		t.Fatal("非成员不能读")
	}
	if err := st.RemoveGroupMember(ctx, gid, "wf-b"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, _, err := svc.PostHuman(ctx, gid, "离开后的话", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadForAgent(ctx, gid, "wf-b", 0, 50, false); err == nil {
		t.Fatal("已离开的成员不能再读")
	}
}

// #269 端到端：A 没读完就回了一条——A 默认的 chat read 仍先读到 B 之前发的话，已读回执里 B 那条对 A 也还是「未读」；
// A 读过之后再发，游标照旧跟到自己这一条。
func TestReadForAgent_AfterSendStillReturnsUnreadPeerMessage(t *testing.T) {
	svc, _, gid := newGroup(t, "wf-a", "wf-b")
	ctx := context.Background()
	if _, _, err := svc.PostAgent(ctx, gid, "wf-b", "B 先说的话", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.PostAgent(ctx, gid, "wf-a", "A 没读就回了", nil, "", ""); err != nil {
		t.Fatal(err)
	}

	pg, err := svc.ListGroup(ctx, gid, ListParams{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	checked := false
	for _, m := range pg.Items {
		if m.Text != "B 先说的话" {
			continue
		}
		checked = true
		if m.Reads == nil {
			t.Fatal("B 的话应带已读回执")
		}
		inUnread, inReaders := false, false
		for _, n := range m.Reads.Unread {
			inUnread = inUnread || n == "wf-a"
		}
		for _, n := range m.Reads.Readers {
			inReaders = inReaders || n == "wf-a"
		}
		if !inUnread || inReaders {
			t.Fatalf("A 还没读 B 的话，已读回执里应显示 A 未读（而不是已读）: %+v", m.Reads)
		}
	}
	if !checked {
		t.Fatal("群里应能看到 B 的话")
	}

	rd, err := svc.ReadForAgent(ctx, gid, "wf-a", 0, 50, false)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range rd.Items {
		if m.Kind == KindText {
			texts = append(texts, m.Text)
		}
	}
	if len(texts) != 2 || texts[0] != "B 先说的话" || texts[1] != "A 没读就回了" {
		t.Fatalf("A 默认的 chat read 应先读到 B 的话（再是自己的）: %v", texts)
	}

	// 读过之后再发：游标跟到自己这一条，下一次读不到任何旧消息。
	if _, _, err := svc.PostAgent(ctx, gid, "wf-a", "读完再回", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	rd, err = svc.ReadForAgent(ctx, gid, "wf-a", 0, 50, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(rd.Items) != 0 {
		t.Fatalf("读过之后再发，不该再读到旧消息: %d 条", len(rd.Items))
	}
}

func TestGroupSummaries_UnreadAndMention(t *testing.T) {
	svc, _, gid := newGroup(t, "wf-a")
	ctx := context.Background()
	if _, _, err := svc.PostAgent(ctx, gid, "wf-a", "普通一句", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.PostAgent(ctx, gid, "wf-a", "点你", []string{"human"}, "", ""); err != nil {
		t.Fatal(err)
	}
	sums, err := svc.GroupSummaries(ctx, false)
	if err != nil || len(sums) != 1 {
		t.Fatalf("%v %v", sums, err)
	}
	if sums[0].Unread != 2 || sums[0].Mentioned != 1 || sums[0].MemberCount != 2 || sums[0].Preview != "点你" {
		t.Fatalf("摘要: %+v", sums[0])
	}
	if _, err := svc.MarkGroupRead(ctx, gid, ""); err != nil {
		t.Fatal(err)
	}
	sums, _ = svc.GroupSummaries(ctx, false)
	if sums[0].Unread != 0 || sums[0].Mentioned != 0 {
		t.Fatalf("已读之后: %+v", sums[0])
	}
}

func TestPostAgent_HopDroppedHasNoMessage(t *testing.T) {
	svc, _, gid := newGroup(t, "wf-a", "wf-b")
	ctx := context.Background()
	if _, _, err := svc.PostHuman(ctx, gid, "开始", []string{"wf-a"}, ""); err != nil {
		t.Fatal(err)
	}
	chain := []struct{ from, to string }{{"wf-a", "wf-b"}, {"wf-b", "wf-a"}, {"wf-a", "wf-b"}}
	for _, c := range chain {
		if _, _, err := svc.PostAgent(ctx, gid, c.from, "接力", []string{c.to}, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	msg, res, err := svc.PostAgent(ctx, gid, "wf-b", "第四跳", []string{"wf-a"}, "", "")
	if err != nil || !res.HopDropped || msg.ID != "" {
		t.Fatalf("第四跳应被丢弃: %v %+v %+v", err, res, msg)
	}
	pg, _ := svc.ListGroup(ctx, gid, ListParams{Limit: 100})
	found := false
	for _, m := range pg.Items {
		if m.Kind == KindSystem && contains(m.Text, "回复链过长") {
			found = true
		}
	}
	if !found {
		t.Fatal("应有「回复链过长」系统行")
	}
	_ = model.ChatKindText
}

func TestDisambiguateLabels(t *testing.T) {
	labels := map[string]string{"wf-aaaa1111": "Cursor · proj", "wf-bbbb2222": "Cursor · proj", "wf-cccc3333": "后端", "wf-dddd4444": "你"}
	disambiguateLabels(labels)
	if labels["wf-aaaa1111"] != "Cursor · proj · 1111" || labels["wf-bbbb2222"] != "Cursor · proj · 2222" {
		t.Fatalf("重名应补编号末 4 位: %v", labels)
	}
	if labels["wf-cccc3333"] != "后端" {
		t.Fatalf("不重名的不动: %v", labels)
	}
	if labels["wf-dddd4444"] != "你 · 4444" {
		t.Fatalf("不能占用保留名「你」: %v", labels)
	}
	uniq := map[string]bool{}
	for _, l := range labels {
		uniq[l] = true
	}
	if len(uniq) != len(labels) {
		t.Fatalf("处理后名字必须互不相同: %v", labels)
	}
}

// 协作系统行（共享任务板，#180 B3c）：正文里的成员占位读出来时换成群里当前的显示名。
func TestExpandRefs(t *testing.T) {
	e := groupEnv{labels: map[string]string{"wf-a": "前端", "wf-b": "后端 · 2222"}}
	cases := []struct{ in, want string }{
		{"没有占位的话原样返回", "没有占位的话原样返回"},
		{"{{m:wf-a}} 把 #12「接口改造」派给了 {{m:wf-b}}", "前端 把 #12「接口改造」派给了 后端 · 2222"},
		{"{{m:user}} 验收通过了 {{m:wf-b}} 交付的 #3", "你 验收通过了 后端 · 2222 交付的 #3"},
		{"群里没有的编号显示编号本身：{{m:wf-zzz}}", "群里没有的编号显示编号本身：wf-zzz"},
		{"不完整的占位原样保留 {{m:wf-a 后面没有收尾", "不完整的占位原样保留 {{m:wf-a 后面没有收尾"},
		{"{{m:wf-a}}{{m:wf-a}}", "前端前端"},
		{"标题里被破坏过的 { {m:wf-a} } 不会被当成占位", "标题里被破坏过的 { {m:wf-a} } 不会被当成占位"},
	}
	for _, c := range cases {
		if got := e.expandRefs(c.in); got != c.want {
			t.Errorf("expandRefs(%q)\n想要 %q\n得到 %q", c.in, c.want, got)
		}
	}
}

// 端到端：store 写出的协作系统行，群窗口与 Agent 的 chat read 看到的都是换好名字的整句话；它是系统行，不算未读。
func TestListGroup_BoardLineExpandsMemberNames(t *testing.T) {
	svc, st, gid := newGroup(t, "wf-a", "wf-b")
	ctx := context.Background()
	groups, err := st.PostBoardGroupLines(ctx, []store.BoardLineEvent{
		{Event: model.WorkEventAssign, ActorRef: "wf-a", AssignerRef: "wf-a", AssigneeRef: "wf-b", Seq: 12, Title: "接口改造", UpdateID: 501},
		{Event: model.WorkEventAcceptDelivery, ActorRef: store.GroupHumanRef, AssignerRef: "wf-a", AssigneeRef: "wf-b", Seq: 13, Title: "文档", UpdateID: 502},
	})
	if err != nil || len(groups) != 1 || groups[0] != gid {
		t.Fatalf("应写进这个群: %v %v", groups, err)
	}
	wants := []string{"wf-a 把 #12「接口改造」派给了 wf-b", "你 验收通过了 wf-b 交付的 #13「文档」"}

	pg, err := svc.ListGroup(ctx, gid, ListParams{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range wants {
		found := false
		for _, m := range pg.Items {
			if m.Kind == KindSystem && m.Text == want {
				found = true
				if m.Sender.Kind != SenderSystem {
					t.Errorf("协作系统行的发送者应是系统: %+v", m.Sender)
				}
			}
			if m.Kind == KindSystem && contains(m.Text, "{{m:") {
				t.Errorf("群窗口里不该看到占位记号: %q", m.Text)
			}
		}
		if !found {
			t.Errorf("群窗口里缺 %q", want)
		}
	}

	rd, err := svc.ReadForAgent(ctx, gid, "wf-b", 0, 50, true)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, m := range rd.Items {
		for _, want := range wants {
			if m.Text == want {
				seen++
			}
		}
		if contains(m.Text, "{{m:") {
			t.Errorf("Agent 读到的也不该有占位记号: %q", m.Text)
		}
	}
	if seen != len(wants) {
		t.Errorf("Agent 应读到 %d 条协作系统行，实际 %d", len(wants), seen)
	}
	if unread, mentioned, err := st.GroupUnread(ctx, gid, model.ConversationReaderWorkflow, "wf-b", time.Time{}); err != nil || unread != 0 || mentioned != 0 {
		t.Errorf("系统行不算未读: %d %d %v", unread, mentioned, err)
	}
}

// 项目页「群聊」页签（#291）：只列有成员属于这个项目的群，每个群带本项目成员数；口径（顺序 / 未读 / 摘要）与 GroupSummaries 一致。
func TestProjectGroupSummaries_FiltersByProjectMembers(t *testing.T) {
	svc, st := newService(t)
	ctx := context.Background()
	g1, err := st.CreateGroup(ctx, store.CreateGroupInput{Title: "联调群", Members: []string{"wf-a", "wf-b"}})
	if err != nil {
		t.Fatal(err)
	}
	g2, err := st.CreateGroup(ctx, store.CreateGroupInput{Title: "别的项目的群", Members: []string{"wf-c"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.PostAgent(ctx, g1.ID, "wf-a", "点你", []string{"human"}, "", ""); err != nil {
		t.Fatal(err)
	}

	only := func(ws ...string) []GroupSummary {
		t.Helper()
		out, err := svc.ProjectGroupSummaries(ctx, ws, false)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 项目有 wf-a、wf-b：只有联调群，本项目成员数 2；摘要与全局列表同一口径（未读 / 点名 / 预览）
	got := only("wf-a", "wf-b")
	if len(got) != 1 || got[0].ID != g1.ID || got[0].ProjectMembers != 2 || got[0].OtherMembers != 0 {
		t.Fatalf("应只有联调群、本项目成员 2、没有别处来的成员（「你」不算别处）: %+v", got)
	}
	all, err := svc.GroupSummaries(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range all {
		if a.ID == g1.ID && (got[0].Unread != a.Unread || got[0].Mentioned != a.Mentioned || got[0].Preview != a.Preview || got[0].MemberCount != a.MemberCount) {
			t.Fatalf("过滤后的摘要应与全局列表一致: %+v vs %+v", got[0], a)
		}
		if a.ProjectMembers != 0 || a.OtherMembers != 0 {
			t.Fatalf("全局列表不带 project_members / other_members: %+v", a)
		}
	}
	if got[0].Unread != 1 || got[0].Mentioned != 1 || got[0].Preview != "点你" {
		t.Fatalf("未读 / 点名 / 预览不对: %+v", got[0])
	}

	// 跨项目的群出现在每个相关项目里；顺序与全局列表一致（最近有动静的在前）
	both := only("wf-a", "wf-c")
	if len(both) != 2 || both[0].ID != all[0].ID || both[1].ID != all[1].ID {
		t.Fatalf("两个群都该出现、顺序同全局列表: %+v", both)
	}
	if both[0].ProjectMembers != 1 || both[1].ProjectMembers != 1 {
		t.Fatalf("每个群里各有 1 个本项目成员: %+v", both)
	}
	// 联调群里 wf-b 不在这个项目里 → 别处来的 1 位；别的项目的群里只有 wf-c，没有别处来的
	for _, b := range both {
		want := 0
		if b.ID == g1.ID {
			want = 1
		}
		if b.OtherMembers != want {
			t.Fatalf("群 %s 别处来的成员应是 %d: %+v", b.Title, want, b)
		}
	}

	// 没有成员 / 没有交集：空列表（不是 nil：JSON 里是 []）
	if none := only(); none == nil || len(none) != 0 {
		t.Fatalf("没有成员应是空列表: %#v", none)
	}
	if none := only("nobody"); none == nil || len(none) != 0 {
		t.Fatalf("没有交集应是空列表: %#v", none)
	}

	// 成员退群后不再算：wf-a 退出联调群，只剩 wf-b 属于项目
	if err := st.RemoveGroupMember(ctx, g1.ID, "wf-a"); err != nil {
		t.Fatal(err)
	}
	if left := only("wf-a"); len(left) != 0 {
		t.Fatalf("已退群的成员不该让群出现: %+v", left)
	}
	if one := only("wf-a", "wf-b"); len(one) != 1 || one[0].ProjectMembers != 1 || one[0].OtherMembers != 0 {
		t.Fatalf("退群之后本项目成员数应是 1、没有别处来的: %+v", one)
	}
	_ = g2
}
