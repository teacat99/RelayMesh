package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 分支「为什么不在同一张项目板上」（#280）：branch list 的 board_reason、就绪度与派单被拒的说明，必须按真实原因说话。

// briefOf 现算主会话 wf-main 眼里某个活动分支的概况（含派单概况与就绪度）。
func (e *assignEnv) briefOf(t *testing.T, branch string) BranchBrief {
	t.Helper()
	links, err := e.st.ActiveBranchLinks(e.ctx, "wf-main")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range e.st.BranchBriefs(e.ctx, links.AsMain) {
		if b.BranchWorkflowID == branch {
			return b
		}
	}
	t.Fatalf("没有找到分支 %s 的概况", branch)
	return BranchBrief{}
}

// briefOfPair 造一行只带「主会话 / 分支」两端的概况，直接喂给 branchAssignOf（不需要真有这条关系）。
func briefOfPair(parent, branch string) *BranchBrief {
	return &BranchBrief{WorkflowBranch: model.WorkflowBranch{ParentWorkflowID: parent, BranchWorkflowID: branch}}
}

func assignMissing(t *testing.T, b BranchBrief) string {
	t.Helper()
	for _, r := range b.Readiness {
		if r.Key == BranchReadyAssign {
			return strings.Join(r.Missing, "")
		}
	}
	t.Fatalf("就绪度里没有 assign: %+v", b.Readiness)
	return ""
}

// 同板的行不多出任何字段（JSON 与以前逐字节一致）；会话目录没登记进任何项目的分支沿用主会话的板（#284），同样是同板；
// 没有关系、目录又没登记的工作流说「目录没登记」，并且建议先登记目录再建任务（这条说明还用在指派被拒的文案里）。
func TestBranchAssignReasonPlainCases(t *testing.T) {
	e := newAssignEnv(t)
	for _, wf := range []string{"wf-b1", "wf-solo"} {
		shared := e.briefOf(t, wf)
		if raw, _ := json.Marshal(shared.Assign); string(raw) != `{"open":true,"board_shared":true}` {
			t.Fatalf("%s 同板的行不该多出原因字段: %s", wf, raw)
		}
		for _, r := range shared.Readiness {
			if r.Key == BranchReadyAssign && !r.Ready {
				t.Fatalf("%s 同板且开放的分支派单应就绪: %+v", wf, r)
			}
		}
	}

	seedWorkflowDir(t, e.st, "wf-nodir", "devhost", "/tmp/nodir", time.Now())
	a := e.st.branchAssignOf(e.ctx, briefOfPair("wf-main", "wf-nodir"), map[string]string{})
	if a == nil || a.BoardShared || a.BoardReason != BoardWhyDirNotRegistered || a.MainBoardReason != "" {
		t.Fatalf("项目外的工作流: %+v", a)
	}
	mustContain(t, "board_note", a.BoardNote, "分支的会话目录没有登记进任何项目")
	miss := notSharedMissing(a)
	mustContain(t, "就绪度", miss, "同一张项目板", "分支的会话目录没有登记进任何项目", "登记进主会话所在的项目", "不要让它先建任务或规划节点")
	raw, _ := json.Marshal(a)
	mustContain(t, "assign 的 JSON", string(raw), `"board_reason":"dir_not_registered"`, `"board_note":"`)
	mustNotContain(t, "assign 的 JSON", string(raw), "main_board_reason")
}

// 事故复盘：项目外的分支先建了任务（那时还没有沿用主会话板这回事）、之后目录才登记进项目——board_shared 仍是假，原因必须是「钉住」，
// 建议不能再是「去登记目录」。#284 之后这只会发生在老分支上：新分支沿用主会话的板，建出来的任务和主会话在同一张板上。
func TestBranchAssignReasonPinnedByTasks(t *testing.T) {
	e := newAssignEnv(t)
	e.legacyBranch(t, "wf-legacy", 2)

	check := func(stage string, dirNow string) {
		t.Helper()
		b := e.briefOf(t, "wf-legacy")
		a := b.Assign
		if a.BoardShared || a.BoardReason != BoardWhyPinnedByTasks || a.MainBoardReason != "" {
			t.Fatalf("%s: %+v", stage, a)
		}
		mustContain(t, stage+" 的 board_note", a.BoardNote, "分支名下已有 2 个任务", "自己的独立任务板", dirNow, "不会因为目录归属变化而自动换板")
		miss := assignMissing(t, b)
		mustContain(t, stage+" 的就绪度", miss, "同一张项目板", "已有 2 个任务", "换不了板", "暂时派不了单", "用户决定")
		// 不能再把人引到「去登记目录」这个修不好问题的动作上。
		mustNotContain(t, stage+" 的就绪度", miss, "登记进主会话所在的项目", "不要让它先建任务")
	}
	// 目录还没登记：已经被任务钉在独立板上（登记救不了它）。
	check("登记前", "会话目录现在没有登记进任何项目")

	// 把它的目录登记进项目：板不变，说明里多出「目录现在属于项目 a」。
	proj, err := e.st.ProjectOfWorkflow(e.ctx, "wf-main")
	if err != nil || proj == nil {
		t.Fatalf("主会话应在项目里: %v %v", proj, err)
	}
	if _, err := e.st.AddProjectDir(e.ctx, proj.ID, "devhost", "/tmp/wf-legacy", ""); err != nil {
		t.Fatal(err)
	}
	check("登记后", "会话目录现在属于项目 a")

	// 派单被拒的说明（先建后派、创建时带承接者两条路径）也按钉住来说，并且仍带「不在这张任务板上」。
	main := e.mainActor(t, WorkPolicyEnforce)
	_, err = e.st.CreateWorkItem(e.ctx, WorkItemInput{WorkflowID: "wf-main", Title: "派给它", Assignee: "wf-legacy"}, main)
	ae, ok := err.(*AppError)
	if !ok || ae.Kind != ErrInvalidInput {
		t.Fatalf("应是同板检查报错: %v", err)
	}
	mustContain(t, "创建时派单被拒", ae.Message, "不在这张任务板上", "它名下已有 2 个任务", "显式合并", "不能指派给它")
	it := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-main", Title: "先建后派"}, main)
	updateErr(t, e.st, it.ID, WorkItemPatch{Assignee: sp("wf-legacy")}, main, ErrInvalidInput, "它名下已有 2 个任务")
}

// 任务只钉住了独立板上的规划节点：原因是 pinned_by_modules，说明里数的是规划节点。
func TestBranchAssignReasonPinnedByModules(t *testing.T) {
	e := newAssignEnv(t)
	e.legacyBranch(t, "wf-legacy", 0, "分支的规划")
	a := e.briefOf(t, "wf-legacy").Assign
	if a.BoardReason != BoardWhyPinnedByModules {
		t.Fatalf("规划节点钉住: %+v", a)
	}
	mustContain(t, "board_note", a.BoardNote, "已有 1 个规划节点")
}

// 派单被拒的说明：承接者在项目外（没有任务）、承接者没有会话、承接者在另一个项目里，各说各的原因。
func TestCheckAssigneeMessagesByReason(t *testing.T) {
	e := newAssignEnv(t)
	main := e.mainActor(t, WorkPolicyEnforce)
	other, err := e.st.CreateProject(e.ctx, ProjectInput{Name: "C", Slug: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddProjectDir(e.ctx, other.ID, "devhost", "/home/user/c", ""); err != nil {
		t.Fatal(err)
	}
	seedWorkflowDir(t, e.st, "wf-in-c", "devhost", "/home/user/c", time.Now())
	seedWorkflowDir(t, e.st, "wf-nodir", "devhost", "/tmp/nodir", time.Now())

	cases := []struct {
		assignee string
		want     []string
	}{
		{"wf-nodir", []string{"它的会话目录没有登记进任何项目", "不在这张任务板上"}},
		{"wf-ghost", []string{"它还没有带目录的会话", "不在这张任务板上"}},
		{"wf-in-c", []string{"它的会话目录属于项目 c", "不在这张任务板上"}},
	}
	for _, c := range cases {
		it := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-main", Title: "派给 " + c.assignee}, main)
		_, err := e.st.UpdateWorkItem(e.ctx, it.ID, WorkItemPatch{Assignee: sp(c.assignee)}, main)
		ae, ok := err.(*AppError)
		if !ok || ae.Kind != ErrInvalidInput {
			t.Fatalf("%s: 应是同板检查报错: %v", c.assignee, err)
		}
		mustContain(t, c.assignee+" 的拒绝说明", ae.Message, c.want...)
	}
}

// 任务本身在独立板上（没有可指派的对象）：按任务所属工作流的原因说话；名下已有任务的，不再劝人「先把目录归入项目」。
func TestCheckAssigneeStandaloneBoardMessage(t *testing.T) {
	e := newAssignEnv(t)
	human := WorkActor{Kind: model.WorkActorHuman}
	seedWorkflowDir(t, e.st, "wf-lone", "devhost", "/tmp/lone", time.Now())

	// 还没有任务：创建时带承接者，板是按目录现解析的独立板——先登记目录就能解决。
	_, err := e.st.CreateWorkItem(e.ctx, WorkItemInput{WorkflowID: "wf-lone", Title: "带承接者", Assignee: "wf-b1"}, human)
	ae, ok := err.(*AppError)
	if !ok || ae.Kind != ErrInvalidInput {
		t.Fatalf("独立板上创建时带承接者应被拒: %v", err)
	}
	mustContain(t, "没有任务时", ae.Message, "没有可指派的对象", "它所在的工作流的会话目录没有登记进任何项目", "先把工作流的目录登记进项目", "不要先建任务")

	// 已经有任务：登记目录也换不了板，说明必须如实写出来。
	it := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-lone", Title: "已有任务"}, human)
	_, err = e.st.UpdateWorkItem(e.ctx, it.ID, WorkItemPatch{Assignee: sp("wf-b1")}, human)
	ae, ok = err.(*AppError)
	if !ok || ae.Kind != ErrInvalidInput {
		t.Fatalf("独立板上的任务指派应被拒: %v", err)
	}
	mustContain(t, "已有任务时", ae.Message, "没有可指派的对象", "已有 1 个任务", "清空这个工作流名下的任务和规划节点")
	mustNotContain(t, "已有任务时", ae.Message, "先把工作流的目录登记进项目")
}

// 主会话自己不在项目板上：问题出在主会话一侧，要写 main_board_reason，建议也换成「把两边登记进同一个项目」。
func TestBranchAssignReasonMainOutsideProject(t *testing.T) {
	e := newAssignEnv(t)
	seedWorkflowDir(t, e.st, "wf-nodir", "devhost", "/tmp/nodir", time.Now())
	a := e.st.branchAssignOf(e.ctx, briefOfPair("wf-nodir", "wf-b1"), map[string]string{})
	if a == nil || a.BoardShared || a.BoardReason != BoardWhyProjectDir || a.MainBoardReason != BoardWhyDirNotRegistered {
		t.Fatalf("主会话在项目外: %+v", a)
	}
	mustContain(t, "board_note", a.BoardNote, "主会话自己的会话目录没有登记进任何项目", "分支的会话目录属于项目 a")
	mustNotContain(t, "board_note", a.BoardNote, "不是主会话所在的项目") // 主会话压根不在项目里，这句会说错
	mustContain(t, "建议", a.NotSharedAdvice("主会话所在的项目"), "把主会话的会话目录登记进项目")

	// 两边都在项目里、但是不同的项目：说明分支不是主会话所在的那个。
	other, err := e.st.CreateProject(e.ctx, ProjectInput{Name: "C", Slug: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddProjectDir(e.ctx, other.ID, "devhost", "/home/user/c", ""); err != nil {
		t.Fatal(err)
	}
	seedWorkflowDir(t, e.st, "wf-in-c", "devhost", "/home/user/c", time.Now())
	a = e.st.branchAssignOf(e.ctx, briefOfPair("wf-main", "wf-in-c"), map[string]string{})
	if a == nil || a.BoardShared || a.BoardReason != BoardWhyProjectDir || a.MainBoardReason != "" {
		t.Fatalf("分支在另一个项目: %+v", a)
	}
	mustContain(t, "board_note", a.BoardNote, "分支的会话目录属于项目 c，不是主会话所在的项目")
	mustContain(t, "建议", a.NotSharedAdvice("主会话所在的项目"), "改登记到主会话所在的项目")

	// 分支一个会话都没有：no_session_dir，并提醒登记完成之前别建任务。
	a = e.st.branchAssignOf(e.ctx, briefOfPair("wf-main", "wf-ghost"), map[string]string{})
	if a == nil || a.BoardShared || a.BoardReason != BoardWhyNoSessionDir {
		t.Fatalf("没有会话的分支: %+v", a)
	}
	mustContain(t, "board_note", a.BoardNote, "还没有带目录的会话")
	mustContain(t, "建议", a.NotSharedAdvice("主会话所在的项目"), "不要让它先建任务或规划节点")
}
