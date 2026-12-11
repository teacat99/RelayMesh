package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 归板原因（#280）：工作流现在落在哪张板、为什么。重点是「钉住」——名下已有任务 / 规划节点的工作流，
// 登记目录之后也不会换板（换板只能经显式合并），原因必须如实说出来，不能让人只盯着「目录没登记」。

// whyEnv：项目 a（目录 /home/user/a）、已归档项目 b（目录 /home/user/b）；几个落在不同位置的工作流。
type whyEnv struct {
	st    *Store
	ctx   context.Context
	a     *model.Project
	human WorkActor
}

func newWhyEnv(t *testing.T) *whyEnv {
	t.Helper()
	st, ctx := projTestStore(t)
	a, err := st.CreateProject(ctx, ProjectInput{Name: "A", Slug: "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateProject(ctx, ProjectInput{Name: "B", Slug: "b"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct {
		p   uint
		dir string
	}{{a.ID, "/home/user/a"}, {b.ID, "/home/user/b"}} {
		if _, err := st.AddProjectDir(ctx, d.p, "devhost", d.dir, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ArchiveProject(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	return &whyEnv{st: st, ctx: ctx, a: a, human: WorkActor{Kind: model.WorkActorHuman}}
}

func (e *whyEnv) why(t *testing.T, wf string) BoardWhy {
	t.Helper()
	w, err := e.st.BoardWhyOf(e.ctx, wf)
	if err != nil {
		t.Fatalf("%s: %v", wf, err)
	}
	// 不变量：归板原因里的 Key 就是 BoardKeyOf 的结果，两个出口不能各说各话。
	key, err := e.st.BoardKeyOf(e.ctx, wf)
	if err != nil || key != w.Key {
		t.Fatalf("%s: BoardWhy.Key=%q 与 BoardKeyOf=%q（%v）不一致", wf, w.Key, key, err)
	}
	return w
}

func (e *whyEnv) tasks(t *testing.T, wf string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		mustCreate(t, e.st, WorkItemInput{WorkflowID: wf, Title: fmt.Sprintf("%s-任务%d", wf, i)}, e.human)
	}
}

func (e *whyEnv) register(t *testing.T, dir string) {
	t.Helper()
	if _, err := e.st.AddProjectDir(e.ctx, e.a.ID, "devhost", dir, ""); err != nil {
		t.Fatal(err)
	}
}

func mustContain(t *testing.T, what, got string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(got, s) {
			t.Errorf("%s 应含 %q，实际: %s", what, s, got)
		}
	}
}

func mustNotContain(t *testing.T, what, got string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(got, s) {
			t.Errorf("%s 不应含 %q，实际: %s", what, s, got)
		}
	}
}

// 没有任务也没有规划节点：只看目录，四种落点各有各的原因。
func TestBoardWhyByDirectoryOnly(t *testing.T) {
	e := newWhyEnv(t)
	now := time.Now()
	seedWorkflowDir(t, e.st, "wf-proj", "devhost", "/home/user/a", now)
	seedWorkflowDir(t, e.st, "wf-x", "devhost", "/tmp/other", now)
	seedWorkflowDir(t, e.st, "wf-arch", "devhost", "/home/user/b", now)

	cases := []struct {
		wf, code, key string
		text          []string
	}{
		{"wf-proj", BoardWhyProjectDir, ProjectBoardKey(e.a.ID), []string{"会话目录属于项目 a"}},
		{"wf-x", BoardWhyDirNotRegistered, "w:wf-x", []string{"没有登记进任何项目", "独立任务板"}},
		{"wf-arch", BoardWhyDirNotRegistered, "w:wf-arch", []string{"已归档的项目 b", "不再算项目任务板"}},
		{"wf-none", BoardWhyNoSessionDir, "w:wf-none", []string{"还没有带目录的会话"}},
	}
	for _, c := range cases {
		w := e.why(t, c.wf)
		if w.Code != c.code || w.Key != c.key || w.DirReason != c.code || w.DirKey != c.key || w.Pinned != 0 || w.Diverges() {
			t.Errorf("%s: %+v，期望 code=%s key=%s 且没有被钉住", c.wf, w, c.code, c.key)
		}
		mustContain(t, c.wf+" 的说明", w.Text("它"), c.text...)
	}
	if w := e.why(t, "wf-proj"); w.KeyProject != "a" || w.DirProject != "a" {
		t.Errorf("项目板上应带项目 slug: %+v", w)
	}
	if w := e.why(t, "wf-arch"); w.Archived != "b" {
		t.Errorf("已归档项目的 slug 应记在 Archived: %+v", w)
	}
	if _, err := e.st.BoardWhyOf(e.ctx, "  "); err == nil {
		t.Fatal("空工作流编号应报错")
	}
}

// 事故复盘（idcm-core 的 slot-5）：先建任务、后登记目录。登记之前它已经被任务钉在独立板上（登记救不了它），登记之后分歧才显出来。
func TestBoardWhyPinnedByTasksSurvivesRegistration(t *testing.T) {
	e := newWhyEnv(t)
	seedWorkflowDir(t, e.st, "wf-late", "devhost", "/tmp/late", time.Now())
	e.tasks(t, "wf-late", 3)

	// 登记之前：钉在自己的独立板上；按目录也是独立板，所以还没有「分歧」，但原因已经是钉住而不是「目录没登记」。
	w := e.why(t, "wf-late")
	if w.Code != BoardWhyPinnedByTasks || w.Key != "w:wf-late" || w.Pinned != 3 || w.DirReason != BoardWhyDirNotRegistered || w.DirKey != "w:wf-late" || w.Diverges() {
		t.Fatalf("登记前: %+v", w)
	}
	mustContain(t, "登记前的说明", w.Text("这个分支"), "这个分支名下已有 3 个任务", "自己的独立任务板", "会话目录现在没有登记进任何项目", "不会因为目录归属变化而自动换板")

	// 登记目录：板不变，分歧出现。
	e.register(t, "/tmp/late")
	w = e.why(t, "wf-late")
	if w.Code != BoardWhyPinnedByTasks || w.Key != "w:wf-late" || w.Pinned != 3 || w.DirReason != BoardWhyProjectDir || w.DirKey != ProjectBoardKey(e.a.ID) || w.DirProject != "a" || !w.Diverges() {
		t.Fatalf("登记后: %+v", w)
	}
	mustContain(t, "登记后的说明", w.Text("这个分支"), "已有 3 个任务", "会话目录现在属于项目 a", "显式合并", "目前还没有")

	// 之后新建的任务仍落在独立板上（粘性），钉住的个数随之增加。
	e.tasks(t, "wf-late", 1)
	if w = e.why(t, "wf-late"); w.Key != "w:wf-late" || w.Pinned != 4 {
		t.Fatalf("再建一个任务: %+v", w)
	}
}

// 钉住它的是规划节点（还没有任务）；有了任务之后改由任务说了算，个数也只数任务。
func TestBoardWhyPinnedByModulesThenTasks(t *testing.T) {
	e := newWhyEnv(t)
	seedWorkflowDir(t, e.st, "wf-mod", "devhost", "/tmp/mod", time.Now())
	if _, err := e.st.CreateWorkModule(e.ctx, "wf-mod", 0, "模块一", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateWorkModule(e.ctx, "wf-mod", 0, "模块二", ""); err != nil {
		t.Fatal(err)
	}
	e.register(t, "/tmp/mod")
	w := e.why(t, "wf-mod")
	if w.Code != BoardWhyPinnedByModules || w.Key != "w:wf-mod" || w.Pinned != 2 || !w.Diverges() || w.DirKey != ProjectBoardKey(e.a.ID) {
		t.Fatalf("只有规划节点: %+v", w)
	}
	mustContain(t, "说明", w.Text("它"), "已有 2 个规划节点", "钉在自己的独立任务板上")
	mustNotContain(t, "说明", w.Text("它"), "个任务")

	// 先规划后建任务：任务落在规划树所在的板；此后先看任务。
	e.tasks(t, "wf-mod", 1)
	w = e.why(t, "wf-mod")
	if w.Code != BoardWhyPinnedByTasks || w.Key != "w:wf-mod" || w.Pinned != 1 {
		t.Fatalf("有了任务: %+v", w)
	}
}

// 任务本来就在项目板上、目录也还在项目里：不算钉住，报目录那一层的原因；目录挪走之后才是钉住（仍留在项目板上）。
func TestBoardWhyProjectBoardTasksAreNotPinnedUntilDirLeaves(t *testing.T) {
	e := newWhyEnv(t)
	now := time.Now()
	seedWorkflowDir(t, e.st, "wf-in", "devhost", "/home/user/a", now.Add(-time.Hour))
	e.tasks(t, "wf-in", 2)
	w := e.why(t, "wf-in")
	if w.Code != BoardWhyProjectDir || w.Pinned != 0 || w.Diverges() || w.Key != ProjectBoardKey(e.a.ID) {
		t.Fatalf("项目板上的任务不算钉住: %+v", w)
	}

	seedWorkflowDir(t, e.st, "wf-in", "devhost", "/tmp/other", now)
	w = e.why(t, "wf-in")
	if w.Code != BoardWhyPinnedByTasks || w.Key != ProjectBoardKey(e.a.ID) || w.KeyProject != "a" || w.Pinned != 2 ||
		w.DirReason != BoardWhyDirNotRegistered || w.DirKey != "w:wf-in" || !w.Diverges() {
		t.Fatalf("目录挪走之后: %+v", w)
	}
	mustContain(t, "说明", w.Text("它"), "钉在项目 a 的任务板上", "会话目录现在没有登记进任何项目")
}

// 钉住的任务全部删掉之后，工作流重新按目录归板（粘性只看现存的任务 / 规划节点）。
func TestBoardWhyUnpinsWhenTasksAreGone(t *testing.T) {
	e := newWhyEnv(t)
	seedWorkflowDir(t, e.st, "wf-late", "devhost", "/tmp/late", time.Now())
	it := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-late", Title: "唯一的任务"}, e.human)
	e.register(t, "/tmp/late")
	if w := e.why(t, "wf-late"); w.Code != BoardWhyPinnedByTasks || !w.Diverges() {
		t.Fatalf("删之前: %+v", w)
	}
	if _, err := e.st.DeleteWorkItem(e.ctx, it.ID); err != nil {
		t.Fatal(err)
	}
	w := e.why(t, "wf-late")
	if w.Code != BoardWhyProjectDir || w.Key != ProjectBoardKey(e.a.ID) || w.Pinned != 0 || w.Diverges() {
		t.Fatalf("删光之后应重新按目录归板: %+v", w)
	}
}

// 已完成 / 已搁置的任务算不算钉住？只删任务、留着规划节点还钉不钉？（idcm-core 在群里问的两件事，答案都是「钉」。）
// 粘性只看名下有没有归板的任务 / 规划节点，不看任务状态；任务删光之后规划节点接着钉住，两样都删光才重新按目录归板。
func TestBoardWhyClosedTasksAndModulesStillPin(t *testing.T) {
	e := newWhyEnv(t)
	seedWorkflowDir(t, e.st, "wf-late", "devhost", "/tmp/late", time.Now())
	mod, err := e.st.CreateWorkModule(e.ctx, "wf-late", 0, "资产与仓库域", "")
	if err != nil {
		t.Fatal(err)
	}
	done := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-late", Title: "已经做完的任务"}, e.human)
	shelved := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-late", Title: "搁置的任务"}, e.human)
	mustUpdate(t, e.st, done.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("做完了")}, e.human)
	mustUpdate(t, e.st, shelved.ID, WorkItemPatch{State: sp(model.WorkStateShelved), Conclusion: sp("先不做"), ResumeWhen: sp("等排期")}, e.human)
	e.register(t, "/tmp/late")

	// 任务都已关闭，照样钉住（个数里也算上）。
	if w := e.why(t, "wf-late"); w.Code != BoardWhyPinnedByTasks || w.Key != "w:wf-late" || w.Pinned != 2 || !w.Diverges() {
		t.Fatalf("已关闭的任务也该钉住: %+v", w)
	}
	// 只删任务：规划节点接着钉住。
	for _, id := range []uint{done.ID, shelved.ID} {
		if _, err := e.st.DeleteWorkItem(e.ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if w := e.why(t, "wf-late"); w.Code != BoardWhyPinnedByModules || w.Key != "w:wf-late" || w.Pinned != 1 || !w.Diverges() {
		t.Fatalf("任务删光后规划节点仍该钉住: %+v", w)
	}
	// 两样都删光，才重新按目录归板。
	if _, err := e.st.DeleteWorkModule(e.ctx, mod.ID); err != nil {
		t.Fatal(err)
	}
	if w := e.why(t, "wf-late"); w.Code != BoardWhyProjectDir || w.Key != ProjectBoardKey(e.a.ID) || w.Pinned != 0 || w.Diverges() {
		t.Fatalf("任务与规划节点都删光后应按目录归板: %+v", w)
	}
}

// 说明文字只在有原因时才有；各原因的措辞带上它该带的事实。
func TestBoardWhyTextAndAdvice(t *testing.T) {
	if got := (BoardWhy{}).Text("它"); got != "" {
		t.Fatalf("没有原因时说明应为空: %q", got)
	}
	if !IsBoardPinned(BoardWhyPinnedByTasks) || !IsBoardPinned(BoardWhyPinnedByModules) || IsBoardPinned(BoardWhyProjectDir) || IsBoardPinned("") {
		t.Fatal("IsBoardPinned 只认两个 pinned_* 代码")
	}
	// 目录解析不出来的变种：钉在项目板上，而会话已经没有带目录。
	w := BoardWhy{Key: "p3", Code: BoardWhyPinnedByTasks, Pinned: 1, KeyProject: "", DirReason: BoardWhyNoSessionDir, DirKey: "w:x"}
	mustContain(t, "无项目名时", w.Text("它"), "钉在项目任务板（p3）上", "它的会话现在没有带目录", "已有 1 个任务")

	advice := []struct {
		a    BranchAssign
		want []string
		not  []string
	}{
		{BranchAssign{BoardReason: BoardWhyNoSessionDir}, []string{"登记进P项目", "不要让它先建任务或规划节点", "不会自动换板"}, nil},
		{BranchAssign{BoardReason: BoardWhyDirNotRegistered}, []string{"登记进P项目", "不要让它先建任务或规划节点"}, nil},
		{BranchAssign{BoardReason: BoardWhyProjectDir}, []string{"改登记到P项目", "另一个项目"}, []string{"不要让它先建任务"}},
		{BranchAssign{BoardReason: BoardWhyPinnedByTasks}, []string{"换不了板", "暂时派不了单", "用户决定", "并入项目板"}, []string{"登记进P项目"}},
		{BranchAssign{BoardReason: BoardWhyPinnedByModules}, []string{"换不了板", "暂时派不了单"}, []string{"登记进P项目"}},
		{BranchAssign{BoardReason: BoardWhyDirNotRegistered, MainBoardReason: BoardWhyDirNotRegistered}, []string{"主会话的会话目录登记进项目", "分支的会话目录登记进同一个项目"}, []string{"登记进P项目"}},
		{BranchAssign{BoardReason: BoardWhyDirNotRegistered, MainBoardReason: BoardWhyPinnedByTasks}, []string{"主会话自己名下已有任务", "用户决定"}, nil},
		{BranchAssign{}, []string{"登记进P项目", "不会自动换板"}, nil}, // 读不出原因：通用的一句，也提醒别只盯目录
	}
	for i, c := range advice {
		got := c.a.NotSharedAdvice("P项目")
		mustContain(t, fmt.Sprintf("建议 %d（%+v）", i, c.a), got, c.want...)
		mustNotContain(t, fmt.Sprintf("建议 %d（%+v）", i, c.a), got, c.not...)
	}
}
