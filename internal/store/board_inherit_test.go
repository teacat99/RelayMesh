package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 分支默认沿用主会话的任务板（#284）：归板规则、优先级、例外、主会话换板时的跟随、关系结束之后的去向，
// 以及「客人」在这张板上的权利边界（对别人建的任务和规划节点只读，只能新建自己的、接手指派给自己的）。

type inheritEnv struct {
	st      *Store
	ctx     context.Context
	project *model.Project // 项目 a：目录 /home/user/a
}

// newInheritEnv 造项目 a（目录 /home/user/a）与落在项目里的主会话 wf-main；分支们的目录由各用例自己定。
func newInheritEnv(t *testing.T) *inheritEnv {
	t.Helper()
	st, ctx := projTestStore(t)
	t.Cleanup(func() { _ = st.Close() })
	proj, err := st.CreateProject(ctx, ProjectInput{Name: "A", Slug: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddProjectDir(ctx, proj.ID, "devhost", "/home/user/a", ""); err != nil {
		t.Fatal(err)
	}
	seedWorkflowDir(t, st, "wf-main", "devhost", "/home/user/a", time.Now())
	return &inheritEnv{st: st, ctx: ctx, project: proj}
}

// branch 造一个目录是 dir（空 = 没有任何会话）的工作流，并把它挂成 parent 的活动分支（用户建的，协作预设）。
func (e *inheritEnv) branch(t *testing.T, wf, dir, parent string) {
	t.Helper()
	if dir != "" {
		seedWorkflowDir(t, e.st, wf, "devhost", dir, time.Now())
	}
	e.link(t, wf, parent)
}

func (e *inheritEnv) link(t *testing.T, wf, parent string) {
	t.Helper()
	if _, err := e.st.LinkBranch(e.ctx, LinkBranchInput{ParentWorkflowID: parent, BranchWorkflowID: wf, CreatedBy: model.BranchCreatedByHuman, SkipRateLimit: true}); err != nil {
		t.Fatalf("LinkBranch %s: %v", wf, err)
	}
}

func (e *inheritEnv) key(t *testing.T, wf string) string {
	t.Helper()
	k, err := e.st.BoardKeyOf(e.ctx, wf)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (e *inheritEnv) why(t *testing.T, wf string) BoardWhy {
	t.Helper()
	w, err := e.st.BoardWhyOf(e.ctx, wf)
	if err != nil {
		t.Fatal(err)
	}
	// 不变量：BoardWhy.Key 永远等于 BoardKeyOf 的结果。
	if k := e.key(t, wf); w.Key != k {
		t.Fatalf("%s: BoardWhy.Key=%q 与 BoardKeyOf=%q 不一致", wf, w.Key, k)
	}
	return w
}

func (e *inheritEnv) task(t *testing.T, wf, title string) *model.WorkItem {
	t.Helper()
	return mustCreate(t, e.st, WorkItemInput{WorkflowID: wf, Title: title}, agentAs(wf, WorkPolicyOff))
}

func TestBranchInheritsMainBoard(t *testing.T) {
	e := newInheritEnv(t)
	pkey := ProjectBoardKey(e.project.ID)
	seedWorkflowDir(t, e.st, "wf-br", "devhost", "/tmp/br", time.Now())

	// 还没有关系：按目录，落在自己的独立板上。
	if w := e.why(t, "wf-br"); w.Code != BoardWhyDirNotRegistered || w.Key != WorkflowBoardKey("wf-br") {
		t.Fatalf("没有关系时按目录: %+v", w)
	}
	e.link(t, "wf-br", "wf-main")

	// 挂成分支之后：没有登记进任何项目的目录 + 名下没有任务 → 沿用主会话的项目板。
	w := e.why(t, "wf-br")
	if w.Code != BoardWhyInherited || w.Key != pkey || w.From != "wf-main" || w.KeyProject != "a" || w.Pinned != 0 {
		t.Fatalf("应沿用主会话的项目板: %+v", w)
	}
	if w.DirReason != BoardWhyDirNotRegistered || w.DirKey != WorkflowBoardKey("wf-br") {
		t.Fatalf("按目录本来该落的板要如实记下: %+v", w)
	}
	if w.Diverges() {
		t.Fatalf("沿用不是被钉住，不该触发「任务还留在原来的板上」提示: %+v", w)
	}
	mustContain(t, "说明", w.Text("这个分支"), "这个分支是主会话 wf-main 的分支", "会话目录没有登记进别的项目", "沿用主会话所在的任务板", "项目 a 的任务板")

	// 派单概况：同板，JSON 与同板的行逐字节一致（没有多出任何字段）。
	links, err := e.st.ActiveBranchLinks(e.ctx, "wf-main")
	if err != nil {
		t.Fatal(err)
	}
	briefs := e.st.BranchBriefs(e.ctx, links.AsMain)
	if len(briefs) != 1 || briefs[0].Assign == nil || !briefs[0].Assign.BoardShared {
		t.Fatalf("沿用主会话板的分支应同板: %+v", briefs)
	}
	if raw, _ := json.Marshal(briefs[0].Assign); string(raw) != `{"open":true,"board_shared":true}` {
		t.Fatalf("同板的 JSON 形状: %s", raw)
	}

	// 派单的下拉：项目板上能指派的工作流里要有它（它的目录不在项目里，只靠沿用）。
	ids, err := e.st.BoardWorkflowIDs(e.ctx, pkey)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "wf-br,wf-main" {
		t.Fatalf("BoardWorkflowIDs = %v，应含沿用这张板的分支", ids)
	}

	// 分支自己建的任务落在主会话的项目板上，编号与主会话共用；主会话按板查得到。
	mt := e.task(t, "wf-main", "主会话的任务")
	bt := e.task(t, "wf-br", "分支的任务")
	if mt.BoardKey != pkey || bt.BoardKey != pkey || bt.Seq != mt.Seq+1 {
		t.Fatalf("两边的任务应在同一张板、编号连着: main=%+v branch=%+v", mt, bt)
	}
	// 建出任务之后原因仍是「沿用」（任务就在沿用的那张板上，不算被钉住）。
	if w := e.why(t, "wf-br"); w.Code != BoardWhyInherited || w.Key != pkey {
		t.Fatalf("沿用期间建任务不改变原因: %+v", w)
	}
	got, err := e.st.GetWorkItemBySeq(e.ctx, "wf-main", bt.Seq)
	if err != nil || got.WorkflowID != "wf-br" {
		t.Fatalf("主会话应能按板查到分支的任务: %+v %v", got, err)
	}
}

func TestBranchInheritanceExceptions(t *testing.T) {
	e := newInheritEnv(t)
	pkey := ProjectBoardKey(e.project.ID)

	// 目录登记在另一个项目里：按目录走，两个项目的任务不混。
	pb, err := e.st.CreateProject(e.ctx, ProjectInput{Name: "B", Slug: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddProjectDir(e.ctx, pb.ID, "devhost", "/home/user/b", ""); err != nil {
		t.Fatal(err)
	}
	e.branch(t, "wf-in-b", "/home/user/b", "wf-main")
	if w := e.why(t, "wf-in-b"); w.Code != BoardWhyProjectDir || w.Key != ProjectBoardKey(pb.ID) || w.From != "" {
		t.Fatalf("目录在另一个项目里的分支不沿用: %+v", w)
	}

	// 目录在主会话自己的项目里（比如 git worktree）：按目录走，同样是项目板；原因是目录而不是沿用。
	e.branch(t, "wf-in-a", "/home/user/a", "wf-main")
	if w := e.why(t, "wf-in-a"); w.Code != BoardWhyProjectDir || w.Key != pkey {
		t.Fatalf("目录就在主会话的项目里: %+v", w)
	}

	// 目录只登记在已归档的项目名下（归档的项目不算项目板）：沿用。
	pc, err := e.st.CreateProject(e.ctx, ProjectInput{Name: "C", Slug: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddProjectDir(e.ctx, pc.ID, "devhost", "/home/user/c", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.st.ArchiveProject(e.ctx, pc.ID); err != nil {
		t.Fatal(err)
	}
	e.branch(t, "wf-in-archived", "/home/user/c", "wf-main")
	if w := e.why(t, "wf-in-archived"); w.Code != BoardWhyInherited || w.Key != pkey {
		t.Fatalf("目录属于已归档项目的分支应沿用: %+v", w)
	}

	// 里面的 Agent 还没连上（占位会话没有带目录）：沿用。用户在网页里建分支就是这样一个状态。
	if _, err := e.st.CreateWebWorkflow(e.ctx, CreateWebWorkflowInput{Title: "还没连上", WorkflowID: "wf-ghost", EnvHostName: "devhost",
		Branch: &CreateWebBranchSpec{ParentWorkflowID: "wf-main"}}); err != nil {
		t.Fatal(err)
	}
	if w := e.why(t, "wf-ghost"); w.Code != BoardWhyInherited || w.Key != pkey || w.DirReason != BoardWhyNoSessionDir {
		t.Fatalf("还没有带目录的会话的分支应沿用: %+v", w)
	}

	// 不是分支的工作流不受影响。
	seedWorkflowDir(t, e.st, "wf-plain", "devhost", "/tmp/plain", time.Now())
	if w := e.why(t, "wf-plain"); w.Code != BoardWhyDirNotRegistered || w.Key != WorkflowBoardKey("wf-plain") {
		t.Fatalf("普通工作流照旧: %+v", w)
	}

	// 派单的下拉只列真正落在这张板上的：沿用的（目录在已归档项目里的、还没连上的）和目录就在项目里的成员在，
	// 目录登记在另一个项目里的分支（虽然它的主会话在这张板上）不在，普通工作流也不在。
	ids, err := e.st.BoardWorkflowIDs(e.ctx, pkey)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids, ","); got != "wf-ghost,wf-in-a,wf-in-archived,wf-main" {
		t.Fatalf("BoardWorkflowIDs = %s", got)
	}
}

// 已有任务把它钉在别处的老分支不沿用（任务不搬家，换板只能经显式合并）；任务清空之后（用户在网页里删掉）自动沿用。
func TestBranchInheritanceLegacyPinnedWinsThenClears(t *testing.T) {
	e := newInheritEnv(t)
	pkey := ProjectBoardKey(e.project.ID)
	seedWorkflowDir(t, e.st, "wf-legacy", "devhost", "/tmp/legacy", time.Now())
	old1 := e.task(t, "wf-legacy", "挂成分支之前建的任务一")
	old2 := e.task(t, "wf-legacy", "挂成分支之前建的任务二")
	e.link(t, "wf-legacy", "wf-main")

	w := e.why(t, "wf-legacy")
	if w.Code != BoardWhyPinnedByTasks || w.Key != WorkflowBoardKey("wf-legacy") || w.Pinned != 2 || w.From != "" {
		t.Fatalf("老分支应仍钉在自己的板上: %+v", w)
	}
	mustContain(t, "说明", w.Text("这个分支"), "这个分支名下已有 2 个任务", "自己的独立任务板")

	// 它新建的任务跟着粘性留在自己的板上，不会因为挂成了分支就换板。
	again := e.task(t, "wf-legacy", "挂成分支之后建的任务")
	if again.BoardKey != WorkflowBoardKey("wf-legacy") {
		t.Fatalf("粘性：新任务也在自己的板上: %+v", again)
	}
	// 同板检查：它不在主会话的板上，派不了单。
	links, err := e.st.ActiveBranchLinks(e.ctx, "wf-main")
	if err != nil {
		t.Fatal(err)
	}
	if b := e.st.BranchBriefs(e.ctx, links.AsMain)[0]; b.Assign == nil || b.Assign.BoardShared || b.Assign.BoardReason != BoardWhyPinnedByTasks {
		t.Fatalf("老分支不同板: %+v", b.Assign)
	}

	// 用户把它名下的任务都删掉：粘性消失，下一次解析自动沿用主会话的板（没有任何数据搬家）。
	for _, id := range []uint{old1.ID, old2.ID, again.ID} {
		if _, err := e.st.DeleteWorkItem(e.ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if w := e.why(t, "wf-legacy"); w.Code != BoardWhyInherited || w.Key != pkey {
		t.Fatalf("任务清空后应沿用主会话的板: %+v", w)
	}
}

// 主会话自己不在项目板上：分支沿用的是它的独立板；主会话之后登记了目录，没有任务的分支跟着到项目板，建过任务的留在原板。
func TestBranchInheritanceFollowsMainBoard(t *testing.T) {
	e := newInheritEnv(t)
	seedWorkflowDir(t, e.st, "wf-lone", "devhost", "/tmp/lone", time.Now())
	e.branch(t, "wf-quiet", "/tmp/quiet", "wf-lone") // 之后不建任务
	e.branch(t, "wf-busy", "/tmp/busy", "wf-lone")   // 沿用期间建任务

	lone := WorkflowBoardKey("wf-lone")
	for _, wf := range []string{"wf-quiet", "wf-busy"} {
		if w := e.why(t, wf); w.Code != BoardWhyInherited || w.Key != lone || w.KeyProject != "" {
			t.Fatalf("%s 应沿用主会话的独立板: %+v", wf, w)
		}
	}
	mustContain(t, "说明", e.why(t, "wf-quiet").Text("这个分支"), "沿用主会话所在的任务板", "主会话自己的独立任务板")

	// 派单概况：沿用的是独立板，不是项目板，仍然「不同板」，原因写 inherited，并说明问题出在主会话一侧。
	links, err := e.st.ActiveBranchLinks(e.ctx, "wf-lone")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range e.st.BranchBriefs(e.ctx, links.AsMain) {
		a := b.Assign
		if a == nil || a.BoardShared || a.BoardReason != BoardWhyInherited || a.MainBoardReason != BoardWhyDirNotRegistered {
			t.Fatalf("%s: 主会话不在项目板上时分支不同板、原因是沿用: %+v", b.BranchWorkflowID, a)
		}
		mustContain(t, b.BranchWorkflowID+" 的 board_note", a.BoardNote, "主会话自己的会话目录没有登记进任何项目", "沿用主会话所在的任务板")
		mustContain(t, b.BranchWorkflowID+" 的建议", a.NotSharedAdvice("主会话所在的项目"), "把主会话的会话目录登记进项目", "不需要再登记分支的目录", "登记完成之前")
	}

	// 分支在沿用期间建任务：落在主会话的独立板上，原因仍是沿用。
	bt := e.task(t, "wf-busy", "沿用期间建的任务")
	if bt.BoardKey != lone {
		t.Fatalf("任务应落在主会话的独立板: %+v", bt)
	}
	if w := e.why(t, "wf-busy"); w.Code != BoardWhyInherited || w.Key != lone {
		t.Fatalf("建过任务但仍在沿用的板上: %+v", w)
	}

	// 主会话登记了目录：它换到项目板；没有任务的分支自动跟过去，建过任务的留在原来的独立板（任务不搬家）。
	if _, err := e.st.AddProjectDir(e.ctx, e.project.ID, "devhost", "/tmp/lone", ""); err != nil {
		t.Fatal(err)
	}
	pkey := ProjectBoardKey(e.project.ID)
	if k := e.key(t, "wf-lone"); k != pkey {
		t.Fatalf("主会话登记目录后应在项目板上: %q", k)
	}
	if w := e.why(t, "wf-quiet"); w.Code != BoardWhyInherited || w.Key != pkey || w.KeyProject != "a" {
		t.Fatalf("没有任务的分支应跟着主会话换板: %+v", w)
	}
	busy := e.why(t, "wf-busy")
	if busy.Code != BoardWhyPinnedByTasks || busy.Key != lone || busy.Pinned != 1 || !busy.Diverges() {
		t.Fatalf("建过任务的分支应留在原来的板上并提示分歧: %+v", busy)
	}
	// 钉住的是主会话的独立板，不是它「自己的」：说明里要点名是谁的板。
	mustContain(t, "说明", busy.Text("这个分支"), "工作流 wf-lone 的独立任务板")
	mustNotContain(t, "说明", busy.Text("这个分支"), "钉在自己的独立任务板")
}

// 关系结束之后不再沿用：没有任务的回到按目录；沿用期间建过任务的仍钉在原板上（任务不搬家）。
func TestBranchInheritanceEndsWithRelation(t *testing.T) {
	e := newInheritEnv(t)
	pkey := ProjectBoardKey(e.project.ID)
	e.branch(t, "wf-idle", "/tmp/idle", "wf-main")
	e.branch(t, "wf-worked", "/tmp/worked", "wf-main")
	e.task(t, "wf-worked", "分支建的任务")

	for _, wf := range []string{"wf-idle", "wf-worked"} {
		if _, err := e.st.CloseBranch(e.ctx, wf, model.BranchCreatedByHuman); err != nil {
			t.Fatal(err)
		}
	}
	if w := e.why(t, "wf-idle"); w.Code != BoardWhyDirNotRegistered || w.Key != WorkflowBoardKey("wf-idle") {
		t.Fatalf("没有任务的分支结束后按目录: %+v", w)
	}
	w := e.why(t, "wf-worked")
	if w.Code != BoardWhyPinnedByTasks || w.Key != pkey || w.Pinned != 1 || w.From != "" {
		t.Fatalf("建过任务的分支结束后仍留在项目板上: %+v", w)
	}
	// 项目板上的任务没有被改动：主会话照样能按板看到。
	if _, err := e.st.GetWorkItemBySeq(e.ctx, "wf-main", 1); err != nil {
		t.Fatalf("结束分支不该影响任务本身: %v", err)
	}
	ids, err := e.st.BoardWorkflowIDs(e.ctx, pkey)
	if err != nil {
		t.Fatal(err)
	}
	// 结束的分支不再算「沿用这张板的分支」；它名下有任务，所以仍在项目板的工作流里（与任务粘性一致），没有任务的不在。
	if strings.Join(ids, ",") != "wf-main,wf-worked" {
		t.Fatalf("BoardWorkflowIDs = %v", ids)
	}
}

// 沿用链有跳数上限、有环也一定停：手工改库造出来的数据不会让解析卡住。
func TestBranchInheritanceHopsAndCycles(t *testing.T) {
	e := newInheritEnv(t)
	for _, wf := range []string{"wf-x", "wf-y", "wf-z", "wf-w", "wf-v"} {
		seedWorkflowDir(t, e.st, wf, "devhost", "/tmp/"+wf, time.Now())
	}
	insert := func(branch, parent string) {
		t.Helper()
		row := model.WorkflowBranch{BranchWorkflowID: branch, ParentWorkflowID: parent, Status: model.BranchStatusActive, CreatedBy: model.BranchCreatedByHuman}
		if err := e.st.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 环：x 是 y 的分支，y 又是 x 的分支。
	insert("wf-x", "wf-y")
	insert("wf-y", "wf-x")
	// 链：w → z → main（两跳）：w 的主会话 z 本身沿用 main 的板，w 再沿用它——两跳以内可以走到。
	insert("wf-z", "wf-main")
	insert("wf-w", "wf-z")

	for _, wf := range []string{"wf-x", "wf-y"} {
		if _, err := e.st.BoardWhyOf(e.ctx, wf); err != nil {
			t.Fatalf("环不能让解析出错: %s %v", wf, err)
		}
	}
	if k := e.key(t, "wf-w"); k != ProjectBoardKey(e.project.ID) {
		t.Fatalf("两跳的链仍能走到项目板: %q", k)
	}
	// 三跳的链 v → w → z → main：沿用最多追两跳，第三跳不再往上追——v 落在 z 按自己的目录解析出的独立板上，
	// 不会一路追到 main 的项目板。手工造出更深的链也有同样确定的结果（不会因为链更长而走得更远）。
	insert("wf-v", "wf-w")
	if k := e.key(t, "wf-v"); k != WorkflowBoardKey("wf-z") {
		t.Fatalf("三跳的链最多追两跳，应停在 z 自己的独立板上: %q", k)
	}
	// 自己是自己的主会话（脏数据）：不沿用。
	insert("wf-self", "wf-self")
	if k := e.key(t, "wf-self"); k != WorkflowBoardKey("wf-self") {
		t.Fatalf("自指的关系不沿用: %q", k)
	}
}

// 已结束的关系（历史）再多，也不能把活动的分支从派单下拉里挤掉：清单只取活动关系（读取有 BranchListMax 的上限，没有排序）。
func TestBoardWorkflowIDsIgnoresClosedBranchHistory(t *testing.T) {
	e := newInheritEnv(t)
	rows := make([]model.WorkflowBranch, 0, BranchListMax+1)
	for i := 0; i <= BranchListMax; i++ { // 比上限多一条
		rows = append(rows, model.WorkflowBranch{BranchWorkflowID: fmt.Sprintf("wf-old-%03d", i), ParentWorkflowID: "wf-main",
			Status: model.BranchStatusClosed, CreatedBy: model.BranchCreatedByHuman})
	}
	if err := e.st.db.CreateInBatches(rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	e.branch(t, "wf-late", "/tmp/late", "wf-main") // 历史之后才建的活动分支
	ids, err := e.st.BoardWorkflowIDs(e.ctx, ProjectBoardKey(e.project.ID))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids, ","); got != "wf-late,wf-main" {
		t.Fatalf("BoardWorkflowIDs = %s，活动的分支不能被已结束的历史挤掉", got)
	}
}

func TestBoardGuestOf(t *testing.T) {
	e := newInheritEnv(t)
	guest := func(wf string) (string, bool) {
		t.Helper()
		parent, ended, err := e.st.BoardGuestOf(e.ctx, wf)
		if err != nil {
			t.Fatal(err)
		}
		return parent, ended
	}

	e.branch(t, "wf-live", "/tmp/live", "wf-main")      // 活动 + 沿用
	e.branch(t, "wf-member", "/home/user/a", "wf-main") // 目录就在项目里：成员，不是客人
	seedWorkflowDir(t, e.st, "wf-legacy", "devhost", "/tmp/legacy", time.Now())
	e.task(t, "wf-legacy", "老分支的任务") // 钉在自己的板上
	e.link(t, "wf-legacy", "wf-main")
	e.branch(t, "wf-gone", "/tmp/gone", "wf-main") // 沿用期间建任务，之后结束
	e.task(t, "wf-gone", "留在主会话板上的任务")
	e.branch(t, "wf-gone-idle", "/tmp/gone-idle", "wf-main") // 没建过任务，结束
	e.branch(t, "wf-gone-member", "/home/user/a", "wf-main")
	e.task(t, "wf-gone-member", "成员的任务")
	// 结束的老分支：任务是目录登记之前建的、钉在自己的独立板上，之后它的目录登记进了另一个项目 b——
	// 钉住它的不是主会话的板，结束之后碰不到主会话的任务，不算客人（目录与钉住的板不是同一张，才会走到「主会话现在的板」那一步判断）。
	pb, err := e.st.CreateProject(e.ctx, ProjectInput{Name: "B", Slug: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddProjectDir(e.ctx, pb.ID, "devhost", "/home/user/b", ""); err != nil {
		t.Fatal(err)
	}
	seedWorkflowDir(t, e.st, "wf-gone-legacy", "devhost", "/tmp/gone-legacy", time.Now())
	e.task(t, "wf-gone-legacy", "登记目录之前建的任务")
	seedWorkflowDir(t, e.st, "wf-gone-legacy", "devhost", "/home/user/b", time.Now().Add(time.Minute))
	e.link(t, "wf-gone-legacy", "wf-main")
	if w := e.why(t, "wf-gone-legacy"); w.Code != BoardWhyPinnedByTasks || w.Key != WorkflowBoardKey("wf-gone-legacy") || w.DirKey != ProjectBoardKey(pb.ID) {
		t.Fatalf("准备：wf-gone-legacy 应钉在自己的独立板上、目录归项目 b: %+v", w)
	}
	for _, wf := range []string{"wf-gone", "wf-gone-idle", "wf-gone-member", "wf-gone-legacy"} {
		if _, err := e.st.CloseBranch(e.ctx, wf, model.BranchCreatedByHuman); err != nil {
			t.Fatal(err)
		}
	}
	seedWorkflowDir(t, e.st, "wf-plain", "devhost", "/tmp/plain", time.Now())

	cases := []struct {
		wf         string
		parent     string
		ended      bool
		whyIsGuest string
	}{
		{"wf-live", "wf-main", false, "活动的沿用分支是客人"},
		{"wf-gone", "wf-main", true, "结束后任务仍留在主会话板上的分支仍是客人"},
		{"wf-member", "", false, "目录在项目里的分支是成员"},
		{"wf-legacy", "", false, "钉在自己独立板上的老分支碰不到主会话的任务"},
		{"wf-gone-idle", "", false, "结束且没留任务的分支回到自己的板"},
		{"wf-gone-member", "", false, "目录在项目里的成员结束后仍是成员"},
		{"wf-gone-legacy", "", false, "结束的老分支钉在自己的独立板上，不是主会话的板"},
		{"wf-main", "", false, "主会话不是客人"},
		{"wf-plain", "", false, "普通工作流不是客人"},
	}
	for _, c := range cases {
		if parent, ended := guest(c.wf); parent != c.parent || ended != c.ended {
			t.Errorf("%s: %s: BoardGuestOf = (%q, %v)，期望 (%q, %v)", c.wf, c.whyIsGuest, parent, ended, c.parent, c.ended)
		}
	}
}

// 客人的拒绝文案：把权利边界说清楚（活动的与已结束的各说各的），非客人的文案与以前逐字一致。
func TestGuestDenyMessages(t *testing.T) {
	e := newInheritEnv(t)
	mainTask := e.task(t, "wf-main", "主会话的任务")

	patch := WorkItemPatch{Progress: sp("我想改")}
	plain := agentAs("wf-other", WorkPolicyEnforce)
	_, errPlain := e.st.UpdateWorkItem(e.ctx, mainTask.ID, patch, plain)
	if errPlain == nil {
		t.Fatal("非创建者的普通 Agent 在强制档应被拒绝")
	}
	plainMsg := errPlain.(*AppError).Message
	mustNotContain(t, "非客人的文案", plainMsg, "沿用主会话", "分支")

	live := agentAs("wf-live", WorkPolicyEnforce)
	live.InheritedFrom = "wf-main"
	updateErr(t, e.st, mainTask.ID, patch, live, ErrForbidden, "你所在的分支沿用主会话（wf-main）的任务板：对别人建的任务只读，可以新建自己的任务、接手指派给你的任务")

	ended := agentAs("wf-gone", WorkPolicyEnforce)
	ended.InheritedFrom, ended.InheritedEnded = "wf-main", true
	updateErr(t, e.st, mainTask.ID, patch, ended, ErrForbidden, "你所在的分支已经结束，但你的任务仍留在主会话（wf-main）的任务板上：对别人建的任务只读，只能新建、修改自己的任务")

	// 客人自己建的任务（任务属于它自己的工作流，板是沿用来的）照常能改；强制档下新建也放行。
	e.branch(t, "wf-live", "/tmp/live", "wf-main")
	own := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-live", Title: "客人自己建的"}, live)
	if own.BoardKey != mainTask.BoardKey {
		t.Fatalf("客人自己建的任务应在主会话的板上: %+v", own)
	}
	if got := mustUpdate(t, e.st, own.ID, WorkItemPatch{Progress: sp("自己的进展")}, live); got.Item.Progress != "自己的进展" {
		t.Fatalf("客人应能改自己建的任务: %+v", got.Item)
	}
}

// 规划树对客人只追加：新节点放行、同名节点直接沿用（幂等）；别人建的节点不能改名、移除、改说明，也不能 reorder；自己建的节点照常能改。
func TestPlanAppendOnlyForGuests(t *testing.T) {
	e := newInheritEnv(t)
	e.branch(t, "wf-live", "/tmp/live", "wf-main")
	plan := func(wf string, appendOnly, reorder bool, nodes ...WorkPlanNode) (*WorkPlanResult, error) {
		return e.st.ApplyWorkPlanAs(e.ctx, wf, nodes, reorder, appendOnly)
	}
	mustPlan := func(wf string, appendOnly bool, nodes ...WorkPlanNode) *WorkPlanResult {
		t.Helper()
		res, err := plan(wf, appendOnly, false, nodes...)
		if err != nil {
			t.Fatalf("规划失败: %v", err)
		}
		return res
	}
	forbidden := func(what string, nodes []WorkPlanNode, reorder bool, subs ...string) {
		t.Helper()
		_, err := plan("wf-live", true, reorder, nodes...)
		ae, ok := err.(*AppError)
		if !ok || ae.Kind != ErrForbidden {
			t.Fatalf("%s: 应被拒绝（Forbidden）: %v", what, err)
		}
		mustContain(t, what, ae.Message, subs...)
	}
	desc := func(s string) *string { return &s }

	// 主会话先规划：终端 / 历史日志。
	mustPlan("wf-main", false, WorkPlanNode{Name: "终端", Description: desc("终端相关"), Features: []WorkPlanNode{{Name: "历史日志"}}})

	// 客人追加自己的模块与功能：放行，建在同一张板上。
	res := mustPlan("wf-live", true, WorkPlanNode{Name: "分支专题", Features: []WorkPlanNode{{Name: "调研"}}})
	if len(res.Created) != 2 {
		t.Fatalf("应新建 2 个节点: %+v", res)
	}
	// 在主会话的模块下追加新功能：放行。
	mustPlan("wf-live", true, WorkPlanNode{Name: "终端", Features: []WorkPlanNode{{Name: "输入法"}}})
	// 同名节点直接沿用：重复提交主会话的计划是幂等的（不算改动）。
	if res := mustPlan("wf-live", true, WorkPlanNode{Name: "终端", Features: []WorkPlanNode{{Name: "历史日志"}, {Name: "输入法"}}}); res.Changed() {
		t.Fatalf("同名节点应直接沿用，不算改动: %+v", res)
	}

	// 别人建的节点：不能改名、移除、改说明；整份计划不生效（原子）。
	forbidden("改名", []WorkPlanNode{{Name: "终端", Rename: "终端子系统"}}, false, "「终端」是", "只读", "不能改名")
	forbidden("移除", []WorkPlanNode{{Name: "终端", Features: []WorkPlanNode{{Name: "历史日志", Remove: true}}}}, false, "「终端/历史日志」", "不能移除")
	forbidden("改说明", []WorkPlanNode{{Name: "终端", Description: desc("我来改说明")}}, false, "不能改说明")
	forbidden("夹带改名的整份计划", []WorkPlanNode{{Name: "新模块"}, {Name: "终端", Rename: "X"}}, false, "只读")
	forbidden("reorder", []WorkPlanNode{{Name: "分支专题"}}, true, "不能调整（reorder）")
	list, err := e.st.ListWorkModules(e.ctx, "wf-main")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list.Modules {
		if m.Name == "新模块" || m.Name == "终端子系统" || m.Name == "X" {
			t.Fatalf("被拒绝的计划不该有任何节点生效: %+v", list.Modules)
		}
	}
	// 说明与原来一致不算「改说明」，放行。
	mustPlan("wf-live", true, WorkPlanNode{Name: "终端", Description: desc("终端相关")})

	// 客人自己建的节点：照常能改名、改说明、移除。
	mustPlan("wf-live", true, WorkPlanNode{Name: "分支专题", Rename: "分支专题二", Description: desc("我自己的")})
	mustPlan("wf-live", true, WorkPlanNode{Name: "分支专题二", Features: []WorkPlanNode{{Name: "调研", Remove: true}}})

	// 主会话（不是客人）仍能改任何节点，包括客人建的。
	mustPlan("wf-main", false, WorkPlanNode{Name: "分支专题二", Rename: "分支专题三"}, WorkPlanNode{Name: "终端", Rename: "终端子系统"})
}
