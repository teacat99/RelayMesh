package semantic

import (
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「内容太短，不嵌入」只是语义检索这一侧的规则（Params.MinRunes，去掉空白与隐去内容之后少于 20 个字符）；
// 关键词全文索引没有这条规则：同样太短的内容照样进索引、照样能被关键词搜到（用户 #2562）。
//
// 这个测试把两句话钉在一起：五类内容各造一条「太短」的，语义一侧必须全部判为跳过（没有向量、一个字也没发出去），
// 同时关键词一侧必须各自搜得到。任何一边改了规则，这里先红。
func TestTooShortForSemanticIsStillFoundByKeywordSearch(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")

	doc := e.doc("wf-a", p.ID, "好的", "已确认")
	task := e.task("wf-a", "w:wf-a", "补测", "")
	cf := e.confirm("wf-a", "同意吗", "")
	ss := e.session("wf-a", "完工", "已合并")
	e.group("g-short", "短群", uid(p.ID))
	e.chat("g-short", "wf-a", "收到啦")

	e.enable(nil, p.ID)
	st := e.waitCovered()

	// 语义一侧：全是 skipped，没有向量，没有任何文本发给嵌入服务。
	// 范围里是 6 条：五条夹具，加上 project() 为了把工作流归进项目而建的「anchor」锚点会话（也很短）。
	const want = 6
	if st.Eligible != want || st.Skipped != want || st.Chunks != 0 || st.Entries != 0 {
		t.Fatalf("内容都应判为「太短、不嵌入」且没有向量：eligible=%d skipped=%d chunks=%d entries=%d，要 %d 条全部跳过（夹具的可见字符数要少于 %d，改夹具时留意）",
			st.Eligible, st.Skipped, st.Chunks, st.Entries, want, DefaultParams.MinRunes)
	}
	if n := e.fake.Requests(); n != 0 || e.sent() != "" {
		t.Fatalf("太短的内容不该发给嵌入服务：%d 次请求，内容 %q", n, e.sent())
	}
	l := e.incomplete()
	if l.Total != want || l.Counts[ReasonTooShort] != want {
		t.Fatalf("明细里应是 %d 条「内容太短」：%+v", want, l.Counts)
	}

	// 关键词一侧：各自搜得到，而且就是它本身
	cases := []struct{ kind, ref, word string }{
		{"doc", uid(doc.ID), "已确认"},
		{"task", uid(task.ID), "补测"},
		{"confirm", uid(cf.ID), "同意吗"},
		{"session", ss.ID, "已合并"},
	}
	for _, c := range cases {
		res, err := e.st.Search(e.ctx, store.SearchQuery{Q: c.word, Kinds: []string{c.kind}})
		if err != nil {
			t.Fatalf("搜 %q（%s）：%v", c.word, c.kind, err)
		}
		if len(res.Hits) != 1 || res.Hits[0].Kind != c.kind || res.Hits[0].Ref != c.ref {
			t.Fatalf("太短的 %s 应能被关键词搜到：搜 %q 得 %+v，要 %s:%s", c.kind, c.word, res.Hits, c.kind, c.ref)
		}
	}
	res, err := e.st.Search(e.ctx, store.SearchQuery{Q: "收到啦", Kinds: []string{"chat"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Kind != "chat" || res.Hits[0].ConversationID != "g-short" {
		t.Fatalf("太短的群消息应能被关键词搜到：%+v", res.Hits)
	}
}
