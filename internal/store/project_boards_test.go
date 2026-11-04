package store

import (
	"testing"
	"time"
)

// 项目页「任务」页签的任务板清单（#291）。夹具见 board_test.go 的 boardFixture：
// 项目 A（目录 /home/user/a）里有 wf-1、wf-2，目录外还有 wf-solo。

func boardByKeyView(l *ProjectBoardList, key string) *ProjectBoardView {
	for i := range l.Boards {
		if l.Boards[i].BoardKey == key {
			return &l.Boards[i]
		}
	}
	return nil
}

// 一个工作流先在项目外建任务（落独立板），之后目录才归进项目：它成了项目成员，任务却因粘性留在独立板上。
func moveIntoProjectKeepingBoard(t *testing.T, st *Store, wf string, tasks int) {
	t.Helper()
	seedWorkflowDir(t, st, wf, "devhost", "/tmp/other", time.Now().Add(-time.Hour))
	for i := 0; i < tasks; i++ {
		boardTask(t, st, wf, wf+" 的任务")
	}
	seedWorkflowDir(t, st, wf, "devhost", "/home/user/a", time.Now().Add(time.Minute))
}

// 空项目：项目板照样在（页面里才建得出第一条任务），代表工作流是一个按目录会落在项目板上的成员。
func TestProjectBoardsOfEmptyProject(t *testing.T) {
	st, ctx, a := boardFixture(t)
	l, err := st.ProjectBoardsOf(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Boards) != 1 || l.DefaultBoard != ProjectBoardKey(a.ID) {
		t.Fatalf("应只有项目板且默认它: %+v", l)
	}
	b := l.Boards[0]
	if !b.Own || b.Kind != ProjectBoardKindProject || b.ProjectID != a.ID || b.Total != 0 || b.WorkflowID != "wf-1" {
		t.Fatalf("空项目板: %+v", b)
	}
	if b.Members == nil || len(b.Members) != 0 {
		t.Fatalf("Members 应是空数组（JSON 里是 []）: %#v", b.Members)
	}
}

// 没有任何目录的项目：没有成员可当代表，WorkflowID 为空，页面据此给出空状态而不是去请求。
func TestProjectBoardsOfProjectWithoutDirs(t *testing.T) {
	st, ctx := projTestStore(t)
	p, err := st.CreateProject(ctx, ProjectInput{Name: "空", Slug: "empty"})
	if err != nil {
		t.Fatal(err)
	}
	l, err := st.ProjectBoardsOf(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Boards) != 1 || l.Boards[0].WorkflowID != "" || l.DefaultBoard != ProjectBoardKey(p.ID) {
		t.Fatalf("没有目录的项目: %+v", l)
	}
}

// 项目板 + 成员工作流还钉着的独立板；项目外工作流的板不出现；项目板有任务时默认它。
func TestProjectBoardsOfOwnBoardAndMemberStandaloneBoard(t *testing.T) {
	st, ctx, a := boardFixture(t)
	boardTask(t, st, "wf-1", "甲")
	boardTask(t, st, "wf-2", "乙")
	moveIntoProjectKeepingBoard(t, st, "wf-0-legacy", 3)
	boardTask(t, st, "wf-solo", "项目外的") // 它的独立板与项目无关

	l, err := st.ProjectBoardsOf(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Boards) != 2 || l.Boards[0].BoardKey != ProjectBoardKey(a.ID) {
		t.Fatalf("应是 项目板 + 一张独立板，项目板排第一: %+v", l.Boards)
	}
	if boardByKeyView(l, WorkflowBoardKey("wf-solo")) != nil {
		t.Fatalf("项目外工作流的板不该出现: %+v", l.Boards)
	}
	own := l.Boards[0]
	if own.Total != 2 || own.Active != 2 || own.WorkflowID != "wf-1" || len(own.Members) != 2 || own.Members[0] != "wf-1" || own.Members[1] != "wf-2" {
		t.Fatalf("项目板: %+v", own)
	}
	legacy := boardByKeyView(l, WorkflowBoardKey("wf-0-legacy"))
	if legacy == nil || legacy.Own || legacy.Kind != ProjectBoardKindStandalone || legacy.Total != 3 || legacy.WorkflowID != "wf-0-legacy" || len(legacy.Members) != 1 {
		t.Fatalf("独立板: %+v", legacy)
	}
	if l.DefaultBoard != ProjectBoardKey(a.ID) {
		t.Fatalf("项目板有任务，默认应是它: %s", l.DefaultBoard)
	}
	// 代表工作流真的解析到各自的板（任务接口就靠它）
	for _, b := range l.Boards {
		if k, err := st.BoardKeyOf(ctx, b.WorkflowID); err != nil || k != b.BoardKey {
			t.Fatalf("板 %s 的代表 %s 解析到 %s（%v）", b.BoardKey, b.WorkflowID, k, err)
		}
	}
}

// 项目板还是空的、任务都在成员钉着的独立板上：默认打开那张有任务的板；项目板的代表要跳过钉在别处的成员（wf-0-legacy 排在最前）。
func TestProjectBoardsOfDefaultsToBoardWithTasksWhenOwnIsEmpty(t *testing.T) {
	st, ctx, a := boardFixture(t)
	moveIntoProjectKeepingBoard(t, st, "wf-0-legacy", 2)

	l, err := st.ProjectBoardsOf(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	own := boardByKeyView(l, ProjectBoardKey(a.ID))
	if own == nil || own.Total != 0 || own.WorkflowID != "wf-1" {
		t.Fatalf("项目板应为空、代表跳过 wf-0-legacy 取 wf-1: %+v", own)
	}
	if l.DefaultBoard != WorkflowBoardKey("wf-0-legacy") {
		t.Fatalf("项目板为空而别的板有任务，默认应是那张板: %s", l.DefaultBoard)
	}
	if l.Boards[0].BoardKey != ProjectBoardKey(a.ID) {
		t.Fatalf("项目板仍排第一: %+v", l.Boards)
	}
}

// 成员工作流钉在「别的项目」的板上：带上那个项目的名字，Own 为假。
func TestProjectBoardsOfOtherProjectsBoard(t *testing.T) {
	st, ctx, a := boardFixture(t)
	b, err := st.CreateProject(ctx, ProjectInput{Name: "B 项目", Slug: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddProjectDir(ctx, b.ID, "devhost", "/home/user/b", ""); err != nil {
		t.Fatal(err)
	}
	seedWorkflowDir(t, st, "wf-b1", "devhost", "/home/user/b", time.Now().Add(-time.Hour))
	boardTask(t, st, "wf-b1", "B 的任务")
	seedWorkflowDir(t, st, "wf-b1", "devhost", "/home/user/a", time.Now().Add(time.Minute)) // 之后目录挪进了 A

	l, err := st.ProjectBoardsOf(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	ob := boardByKeyView(l, ProjectBoardKey(b.ID))
	if ob == nil || ob.Own || ob.Kind != ProjectBoardKindProject || ob.ProjectID != b.ID || ob.ProjectName != "B 项目" || ob.Total != 1 || ob.WorkflowID != "wf-b1" {
		t.Fatalf("别的项目的板: %+v", ob)
	}
	if l.DefaultBoard != ob.BoardKey {
		t.Fatalf("A 的项目板为空，默认应是 B 的板: %s", l.DefaultBoard)
	}
	// 反过来看 B：wf-b1 已不在 B 的目录里，但 B 的项目板上有它的任务，板照样是 B 自己的
	lb, err := st.ProjectBoardsOf(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if own := lb.Boards[0]; !own.Own || own.Total != 1 || own.WorkflowID != "wf-b1" || len(own.Members) != 0 {
		t.Fatalf("B 自己的板应仍带着任务（粘性），成员为空（wf-b1 不再是 B 的成员）: %+v", own)
	}
}
