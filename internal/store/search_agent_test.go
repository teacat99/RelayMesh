package store

import (
	"context"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 智能体检索开关（#274）的存储侧测试：默认值、局部更新、认不出的值回退默认、访问判定用的文档元数据。

func TestAgentSearchAccessDefaultsAndPartialUpdates(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()

	got, err := st.AgentSearchAccess(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Keyword || got.Semantic {
		t.Fatalf("没设过时应该是 全文开 / 语义关，得到 %+v", got)
	}
	if got != DefaultAgentSearchAccess() {
		t.Fatalf("默认值函数与实际默认不一致: %+v vs %+v", got, DefaultAgentSearchAccess())
	}

	off, on := false, true
	// 只改全文：语义保持默认
	got, err = st.SetAgentSearchAccess(ctx, &off, nil)
	if err != nil || got.Keyword || got.Semantic {
		t.Fatalf("只关全文: %+v %v", got, err)
	}
	// 只改语义：全文保持刚才设的关
	got, err = st.SetAgentSearchAccess(ctx, nil, &on)
	if err != nil || got.Keyword || !got.Semantic {
		t.Fatalf("只开语义（全文应仍是关）: %+v %v", got, err)
	}
	// 两个都不给：什么都不动
	got, err = st.SetAgentSearchAccess(ctx, nil, nil)
	if err != nil || got.Keyword || !got.Semantic {
		t.Fatalf("什么都不给应原样返回: %+v %v", got, err)
	}
	// 读回与返回一致，且重复写同一个值不出错（upsert）
	got, err = st.SetAgentSearchAccess(ctx, &on, &off)
	if err != nil || !got.Keyword || got.Semantic {
		t.Fatalf("反过来: %+v %v", got, err)
	}
	again, err := st.AgentSearchAccess(ctx)
	if err != nil || again != got {
		t.Fatalf("读回应与返回一致: %+v vs %+v (%v)", again, got, err)
	}
	if _, err := st.SetAgentSearchAccess(ctx, &on, &off); err != nil {
		t.Fatalf("重复写同一个值不该出错: %v", err)
	}
}

func TestAgentSearchAccessUnknownValuesFallBackToDefaults(t *testing.T) {
	st := newConfirmStore(t)
	ctx := context.Background()
	for _, tc := range []struct {
		kw, sem  string
		wantKw   bool
		wantSem  bool
		describe string
	}{
		{"garbage", "garbage", true, false, "认不出的值各自回退默认"},
		{"", "", true, false, "空串回退默认"},
		{"off", "on", false, true, "off / on 也认"},
		{"FALSE", "YES", false, true, "大小写不敏感"},
		{" 0 ", " 1 ", false, true, "前后空白不影响"},
	} {
		if err := st.db.Save(&model.SystemSetting{Key: searchAgentKeywordKey, Value: tc.kw}).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.db.Save(&model.SystemSetting{Key: searchAgentSemanticKey, Value: tc.sem}).Error; err != nil {
			t.Fatal(err)
		}
		got, err := st.AgentSearchAccess(ctx)
		if err != nil || got.Keyword != tc.wantKw || got.Semantic != tc.wantSem {
			t.Fatalf("%s: 全文=%q 语义=%q 得到 %+v（%v）", tc.describe, tc.kw, tc.sem, got, err)
		}
	}
}

func TestDocACLFactsReturnsMetadataAndSkipsMissingOrDeleted(t *testing.T) {
	st, ctx := projTestStore(t)
	p, err := st.CreateProject(ctx, ProjectInput{Name: "ACL 元数据", Slug: "acl-facts"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertProjectModule(ctx, p.ID, ModuleInput{Path: "mod/one", Title: "一"}); err != nil {
		t.Fatal(err)
	}
	// 绑定模块要求工作流已经归属项目
	seedWorkflowDir(t, st, "wf-acl-a", "h", "/acl/a", time.Now())
	if _, err := st.AddProjectDir(ctx, p.ID, "h", "/acl/a", ""); err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateProjectDoc(ctx, ProjectDocInput{WorkflowID: "wf-acl-a", Path: "a.md", Body: "正文 A", ModulePath: "mod/one"}, DocActor{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateProjectDoc(ctx, ProjectDocInput{WorkflowID: "wf-acl-b", Path: "b.md", Body: "正文 B"}, DocActor{})
	if err != nil {
		t.Fatal(err)
	}

	got, err := st.DocACLFacts(ctx, []uint{a.Doc.ID, b.Doc.ID, 999999})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("不存在的编号不该出现: %+v", got)
	}
	fa := got[a.Doc.ID]
	if fa.WorkflowID != "wf-acl-a" || fa.Path != "a.md" || fa.ModulePath != "mod/one" || fa.ID != a.Doc.ID {
		t.Fatalf("A 的元数据不对: %+v", fa)
	}
	if got[b.Doc.ID].WorkflowID != "wf-acl-b" || got[b.Doc.ID].ModulePath != "" {
		t.Fatalf("B 的元数据不对: %+v", got[b.Doc.ID])
	}

	// 空列表不查库、不出错
	empty, err := st.DocACLFacts(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("空输入应得到空结果: %+v %v", empty, err)
	}

	// 删除之后取不到：调用方按「没有这条」处理
	if err := st.SoftDeleteProjectDoc(ctx, a.Doc.ID); err != nil {
		t.Fatal(err)
	}
	got, err = st.DocACLFacts(ctx, []uint{a.Doc.ID, b.Doc.ID})
	if err != nil || len(got) != 1 {
		t.Fatalf("已删除的文档不该再返回: %+v %v", got, err)
	}
	if _, ok := got[a.Doc.ID]; ok {
		t.Fatalf("已删除的文档不该出现")
	}
}
