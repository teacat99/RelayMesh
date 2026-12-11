package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 分支任务板模式（#379）：板解析的第 0 条规则、预检、切换流程（合并 / 删除 / 取消）、审计与通知。
// 全部在内存库里跑；真实数据不会被碰。

type bmEnv struct {
	*inheritEnv
	pkey string
}

func newBMEnv(t *testing.T) *bmEnv {
	t.Helper()
	e := newInheritEnv(t)
	return &bmEnv{inheritEnv: e, pkey: ProjectBoardKey(e.project.ID)}
}

// setMode 直接写库改模式，只用来测「解析」本身（不经过切换流程）。
func (e *bmEnv) setMode(t *testing.T, wf, mode string) {
	t.Helper()
	if err := e.st.db.Model(&model.WorkflowBranch{}).Where("branch_workflow_id = ?", wf).Update("board_mode", mode).Error; err != nil {
		t.Fatal(err)
	}
}

func (e *bmEnv) apply(t *testing.T, in BoardModeInput) *BoardModeResult {
	t.Helper()
	if in.By == "" {
		in.By = model.BranchCreatedByHuman
	}
	res, err := e.st.ApplyBoardMode(e.ctx, in)
	if err != nil {
		t.Fatalf("ApplyBoardMode(%s → %q, %s): %v", in.WorkflowID, in.Mode, in.Content, err)
	}
	return res
}

func (e *bmEnv) applyErr(t *testing.T, in BoardModeInput, kind ErrorKind, sub string) {
	t.Helper()
	if in.By == "" {
		in.By = model.BranchCreatedByHuman
	}
	_, err := e.st.ApplyBoardMode(e.ctx, in)
	wantKindErr(t, err, kind, sub)
}

func wantKindErr(t *testing.T, err error, kind ErrorKind, sub string) {
	t.Helper()
	if err == nil {
		t.Fatalf("应该报错（%v，含 %q）", kind, sub)
	}
	var ae *AppError
	if !errors.As(err, &ae) {
		t.Fatalf("不是 AppError: %v", err)
	}
	if ae.Kind != kind || !strings.Contains(ae.Message, sub) {
		t.Fatalf("错误应是 %v 且含 %q，实际 %v / %q", kind, sub, ae.Kind, ae.Message)
	}
}

func (e *bmEnv) countItems(t *testing.T, board string) int {
	t.Helper()
	var n int64
	if err := e.st.db.Model(&model.WorkItem{}).Where("board_key = ?", board).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func (e *bmEnv) countModules(t *testing.T, board string) int {
	t.Helper()
	var n int64
	if err := e.st.db.Model(&model.WorkModule{}).Where("board_key = ?", board).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func (e *bmEnv) itemsOn(t *testing.T, board string) []model.WorkItem {
	t.Helper()
	var rows []model.WorkItem
	if err := e.st.db.Where("board_key = ?", board).Order("seq ASC").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func (e *bmEnv) plan(t *testing.T, wf string, nodes ...WorkPlanNode) {
	t.Helper()
	if _, err := e.st.ApplyWorkPlan(e.ctx, wf, nodes, false); err != nil {
		t.Fatalf("规划 %s: %v", wf, err)
	}
}

// moduleID 取工作流所在板上某个路径的规划节点编号。
func (e *bmEnv) moduleID(t *testing.T, wf, path string) uint {
	t.Helper()
	list, err := e.st.ListWorkModules(e.ctx, wf)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list.Modules {
		if m.Path == path {
			return m.ID
		}
	}
	t.Fatalf("%s 的规划树里没有 %q: %+v", wf, path, list.Modules)
	return 0
}

func (e *bmEnv) taskIn(t *testing.T, wf, title string, moduleID uint) *model.WorkItem {
	t.Helper()
	return mustCreate(t, e.st, WorkItemInput{WorkflowID: wf, Title: title, ModuleID: moduleID}, agentAs(wf, WorkPolicyOff))
}

func (e *bmEnv) projectB(t *testing.T) *model.Project {
	t.Helper()
	p, err := e.st.CreateProject(e.ctx, ProjectInput{Name: "B", Slug: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddProjectDir(e.ctx, p.ID, "devhost", "/home/user/b", ""); err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *bmEnv) inboxTexts(t *testing.T, wf string) []string {
	t.Helper()
	var rows []model.QueuedFeedback
	if err := e.st.db.Where("workflow_id = ? AND kind = ?", wf, model.InboxKindBranch).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ResponseText)
	}
	return out
}

func (e *bmEnv) audits(t *testing.T, action string) []model.AuditEvent {
	t.Helper()
	evs, err := e.st.ListAuditEvents(e.ctx, AuditFilter{Action: action, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// ---- 板解析：状态矩阵 ----

func TestBoardModeResolutionMatrix(t *testing.T) {
	type tc struct {
		name  string
		setup func(t *testing.T, e *bmEnv)
		mode  string
		key   func(e *bmEnv) string
		code  string
		guest bool // BoardGuestOf 是否把它当主会话板的「客人」
	}
	own := func(*bmEnv) string { return WorkflowBoardKey("wf-br") }
	proj := func(e *bmEnv) string { return e.pkey }

	unregistered := func(t *testing.T, e *bmEnv) { e.branch(t, "wf-br", "/tmp/br", "wf-main") }
	inheritedTasks := func(t *testing.T, e *bmEnv) {
		e.branch(t, "wf-br", "/tmp/br", "wf-main")
		e.task(t, "wf-br", "继承期间建的任务") // 落在主会话的项目板上
	}
	inMainProject := func(t *testing.T, e *bmEnv) { e.branch(t, "wf-br", "/home/user/a", "wf-main") }
	inOtherProject := func(t *testing.T, e *bmEnv) {
		e.projectB(t)
		e.branch(t, "wf-br", "/home/user/b", "wf-main")
	}
	closedWithTasks := func(t *testing.T, e *bmEnv) {
		e.branch(t, "wf-br", "/tmp/br", "wf-main")
		e.task(t, "wf-br", "关系结束前建的任务")
		if _, err := e.st.CloseBranch(e.ctx, "wf-br", model.BranchCreatedByHuman); err != nil {
			t.Fatal(err)
		}
	}
	closedNoTasks := func(t *testing.T, e *bmEnv) {
		e.branch(t, "wf-br", "/tmp/br", "wf-main")
		if _, err := e.st.CloseBranch(e.ctx, "wf-br", model.BranchCreatedByHuman); err != nil {
			t.Fatal(err)
		}
	}

	cases := []tc{
		{"未登记目录·无任务·自动", unregistered, model.BoardModeAuto, proj, BoardWhyInherited, true},
		{"未登记目录·无任务·继承", unregistered, model.BoardModeInherit, proj, BoardWhyInherited, true},
		{"未登记目录·无任务·独立", unregistered, model.BoardModeOwn, own, BoardWhyOwnBoard, false},
		{"未登记目录·任务在项目板·独立（第 0 条先于粘性）", inheritedTasks, model.BoardModeOwn, own, BoardWhyOwnBoard, false},
		{"未登记目录·任务在项目板·继承", inheritedTasks, model.BoardModeInherit, proj, BoardWhyInherited, true},
		{"目录在主会话的项目·自动", inMainProject, model.BoardModeAuto, proj, BoardWhyProjectDir, false},
		{"目录在主会话的项目·继承（本来就是项目成员，不降成客人）", inMainProject, model.BoardModeInherit, proj, BoardWhyProjectDir, false},
		{"目录在主会话的项目·独立", inMainProject, model.BoardModeOwn, own, BoardWhyOwnBoard, false},
		{"目录在别的项目·自动", inOtherProject, model.BoardModeAuto, func(e *bmEnv) string {
			var p model.Project
			if err := e.st.db.Where("slug = ?", "b").Take(&p).Error; err != nil {
				t.Fatal(err)
			}
			return ProjectBoardKey(p.ID)
		}, BoardWhyProjectDir, false},
		{"目录在别的项目·继承（显式选择强制用主会话的板；切换流程不允许走到这一步）", inOtherProject, model.BoardModeInherit, proj, BoardWhyInherited, true},
		{"目录在别的项目·独立", inOtherProject, model.BoardModeOwn, own, BoardWhyOwnBoard, false},
		{"关系已结束·独立被忽略·任务留在项目板（粘性）", closedWithTasks, model.BoardModeOwn, proj, BoardWhyPinnedByTasks, false},
		{"关系已结束·继承被忽略·没有任务回到按目录", closedNoTasks, model.BoardModeInherit, own, BoardWhyDirNotRegistered, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newBMEnv(t)
			c.setup(t, e)
			e.setMode(t, "wf-br", c.mode)
			w := e.why(t, "wf-br") // 内含 BoardWhy.Key == BoardKeyOf 的不变量
			if want := c.key(e); w.Key != want || e.key(t, "wf-br") != want {
				t.Fatalf("板应是 %s，实际 BoardWhy.Key=%s BoardKeyOf=%s (%+v)", want, w.Key, e.key(t, "wf-br"), w)
			}
			if w.Code != c.code {
				t.Fatalf("原因代码应是 %s，实际 %s (%+v)", c.code, w.Code, w)
			}
			active := !strings.Contains(c.name, "已结束")
			wantMode := ""
			if active {
				wantMode = c.mode // 活动关系里显式取值才带出来；自动就是空串
			}
			if w.Mode != wantMode {
				t.Fatalf("BoardWhy.Mode 应是 %q，实际 %q", wantMode, w.Mode)
			}
			if active { // 「已结束的客人」是另一套口径（#284），这里只断言活动关系
				parent, ended, err := e.st.BoardGuestOf(e.ctx, "wf-br")
				if err != nil {
					t.Fatal(err)
				}
				if got := parent == "wf-main" && !ended; got != c.guest {
					t.Fatalf("客人判定应为 %v，实际 parent=%q ended=%v", c.guest, parent, ended)
				}
			}
		})
	}
}

func TestBoardModeAssigneeDropdownFollowsExplicitMode(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	ids := func() string {
		got, err := e.st.BoardWorkflowIDs(e.ctx, e.pkey)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, ",")
	}
	if got := ids(); got != "wf-br,wf-main" {
		t.Fatalf("自动沿用时下拉里应有分支: %s", got)
	}
	e.setMode(t, "wf-br", model.BoardModeOwn)
	if got := ids(); got != "wf-main" {
		t.Fatalf("独立之后不该再出现在主会话板的指派下拉里: %s", got)
	}
	e.setMode(t, "wf-br", model.BoardModeInherit)
	if got := ids(); got != "wf-br,wf-main" {
		t.Fatalf("继承之后应回到下拉里: %s", got)
	}
}

func TestBoardModeMainOnIndependentBoard(t *testing.T) {
	e := newBMEnv(t)
	seedWorkflowDir(t, e.st, "wf-main2", "devhost", "/tmp/main2", time.Now())
	e.branch(t, "wf-br2", "/tmp/br2", "wf-main2")
	e.setMode(t, "wf-br2", model.BoardModeInherit)
	w := e.why(t, "wf-br2")
	if w.Key != WorkflowBoardKey("wf-main2") || w.Code != BoardWhyInherited {
		t.Fatalf("主会话在独立板上，继承的就是它的独立板: %+v", w)
	}
	mustContain(t, "说明", w.Text("这个分支"), "用户把它的任务板设成了「继承主会话」", "主会话自己的独立任务板")
	e.setMode(t, "wf-br2", model.BoardModeOwn)
	if w := e.why(t, "wf-br2"); w.Key != WorkflowBoardKey("wf-br2") || w.Code != BoardWhyOwnBoard {
		t.Fatalf("独立: %+v", w)
	}
}

func TestBoardWhyTextForExplicitModes(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	e.setMode(t, "wf-br", model.BoardModeOwn)
	mustContain(t, "独立", e.why(t, "wf-br").Text("这个分支"),
		"这个分支是主会话 wf-main 的分支", "用户把它的任务板设成了「独立」", "自己的独立任务板", "切回「继承主会话任务板」")
	e.setMode(t, "wf-br", model.BoardModeInherit)
	mustContain(t, "继承", e.why(t, "wf-br").Text("这个分支"),
		"用户把它的任务板设成了「继承主会话」", "项目 a 的任务板")
	if strings.Contains(e.why(t, "wf-br").Text("这个分支"), "会话目录没有登记进别的项目") {
		t.Fatal("显式继承不该再讲目录登记的自动原因")
	}
	e.setMode(t, "wf-br", model.BoardModeAuto)
	mustContain(t, "自动", e.why(t, "wf-br").Text("这个分支"), "会话目录没有登记进别的项目", "沿用主会话所在的任务板")
}

// ---- 预检 ----

func TestPlanBoardModeErrorsAndSame(t *testing.T) {
	e := newBMEnv(t)
	if _, err := e.st.PlanBoardMode(e.ctx, "wf-main", model.BoardModeOwn); err == nil {
		t.Fatal("主会话不是分支，应报错")
	} else {
		wantKindErr(t, err, ErrNotFound, "不是任何会话的分支")
	}
	if _, err := e.st.PlanBoardMode(e.ctx, " ", model.BoardModeOwn); err == nil {
		t.Fatal("空编号应报错")
	}
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	if _, err := e.st.PlanBoardMode(e.ctx, "wf-br", "weird"); err == nil {
		t.Fatal("不认识的模式应报错")
	}
	p, err := e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeAuto)
	if err != nil || !p.Same || p.Target != "auto" || p.Mode != "auto" || p.ToBoard != "" {
		t.Fatalf("自动 → 自动应是 Same: %+v %v", p, err)
	}
	e.setMode(t, "wf-br", model.BoardModeOwn)
	p, err = e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeOwn)
	if err != nil || !p.Same || p.Mode != "own" {
		t.Fatalf("独立 → 独立应是 Same: %+v %v", p, err)
	}
	if _, err := e.st.CloseBranch(e.ctx, "wf-br", model.BranchCreatedByHuman); err != nil {
		t.Fatal(err)
	}
	_, err = e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeInherit)
	wantKindErr(t, err, ErrInvalidInput, "分支关系已经结束")
	e.applyErr(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit}, ErrInvalidInput, "分支关系已经结束")
}

func TestPlanBoardModeInheritContent(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")

	// 现在就与主会话同板（自动沿用）：没有内容要处理，ToBoard 是主会话的板。
	p, err := e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeInherit)
	if err != nil || p.Same || p.ToBoard != e.pkey || p.FromBoard != e.pkey || len(p.Choices) != 0 || p.Blocked != "" || p.Items != 0 {
		t.Fatalf("同板时只改列: %+v %v", p, err)
	}

	// 切到独立后建内容：6 个任务（1 个已完成），2 个规划节点。
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	e.plan(t, "wf-br", WorkPlanNode{Name: "终端", Features: []WorkPlanNode{{Name: "历史日志"}}})
	var done *model.WorkItem
	for i := 1; i <= 6; i++ {
		it := e.taskIn(t, "wf-br", fmt.Sprintf("独立任务 %d", i), 0)
		done = it
	}
	mustUpdate(t, e.st, done.ID, WorkItemPatch{State: sp(model.WorkStateDone), Conclusion: sp("ok")}, agentAs("wf-br", WorkPolicyOff))

	p, err = e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeInherit)
	if err != nil {
		t.Fatal(err)
	}
	if p.FromBoard != WorkflowBoardKey("wf-br") || p.ToBoard != e.pkey || p.OwnBoard != WorkflowBoardKey("wf-br") || p.ParentBoard != e.pkey {
		t.Fatalf("板: %+v", p)
	}
	if p.Items != 6 || p.OpenItems != 5 || p.Modules != 2 {
		t.Fatalf("数量应是 6 个任务 / 5 个未结束 / 2 个节点: %+v", p)
	}
	if len(p.Samples) != boardModeSamples || p.Samples[0].Seq != 1 || p.Samples[0].Title != "独立任务 1" || p.Samples[4].Seq != 5 {
		t.Fatalf("样例应是按序号的前 %d 条: %+v", boardModeSamples, p.Samples)
	}
	if strings.Join(p.Choices, ",") != "merge,delete" || p.MergeBlocked != "" || p.Blocked != "" {
		t.Fatalf("应要求在合并 / 删除里二选一: %+v", p)
	}
	// 预检是只读的：库里什么都没变。
	if e.countItems(t, WorkflowBoardKey("wf-br")) != 6 {
		t.Fatal("预检不该改数据")
	}
	// JSON 形状：前端按这些键读。
	raw, _ := json.Marshal(p)
	for _, k := range []string{`"items":6`, `"open_items":5`, `"modules":2`, `"choices":["merge","delete"]`, `"target":"inherit"`, `"mode":"own"`} {
		if !strings.Contains(string(raw), k) {
			t.Fatalf("预检 JSON 缺 %s: %s", k, raw)
		}
	}
}

func TestPlanBoardModeInheritBlockedOnThirdBoard(t *testing.T) {
	e := newBMEnv(t)
	pb := e.projectB(t)
	e.branch(t, "wf-br", "/home/user/b", "wf-main") // 目录登记在别的项目：自己用项目 b 的板
	e.setMode(t, "wf-br", model.BoardModeAuto)
	e.task(t, "wf-br", "项目 b 板上的任务")
	if k := e.key(t, "wf-br"); k != ProjectBoardKey(pb.ID) {
		t.Fatalf("前提：分支应在项目 b 的板上: %s", k)
	}
	p, err := e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeInherit)
	if err != nil {
		t.Fatal(err)
	}
	if p.Blocked == "" || len(p.Choices) != 0 {
		t.Fatalf("第三张板上不能切到继承: %+v", p)
	}
	mustContain(t, "原因", p.Blocked, "项目 b 的任务板", "项目 a 的任务板", "项目任务板是共享的")
	e.applyErr(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit, Content: BoardContentDelete, Confirm: "delete", Expect: &BoardModeExpect{}},
		ErrInvalidInput, "项目任务板是共享的")
	if e.countItems(t, ProjectBoardKey(pb.ID)) != 1 {
		t.Fatal("被拒绝之后项目板上的任务不能少")
	}
	// 切到独立不受限：不搬数据，任务留在项目 b 的板上。
	r := e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	if !r.Changed || r.Plan.LeftBehind != 1 || e.countItems(t, ProjectBoardKey(pb.ID)) != 1 {
		t.Fatalf("独立: %+v", r.Plan)
	}
}

func TestPlanBoardModeOwnFacts(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	mgr := managerAs("wf-main", WorkPolicyOff)
	// 主会话派两个任务给分支：一个待办、一个已交付待验收（review，不退回）。
	a := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-main", Title: "派给分支的待办", Assignee: "wf-br"}, mgr)
	b := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-main", Title: "派给分支、已交付", Assignee: "wf-br"}, mgr)
	br := agentAs("wf-br", WorkPolicyOff)
	mustUpdate(t, e.st, b.ID, WorkItemPatch{Claim: "accept"}, br)
	mustUpdate(t, e.st, b.ID, WorkItemPatch{State: sp(model.WorkStateReview)}, br)
	e.task(t, "wf-br", "分支自己在主会话板上建的任务")
	if a.AssigneeWorkflowID != "wf-br" {
		t.Fatalf("前提：待办应已派给分支: %+v", a)
	}

	p, err := e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeOwn)
	if err != nil {
		t.Fatal(err)
	}
	if p.ReturnTasks != 1 || p.LeftBehind != 1 || p.ToBoard != WorkflowBoardKey("wf-br") || p.Blocked != "" || len(p.Choices) != 0 {
		t.Fatalf("切到独立应退回 1 个待办、留下 1 个自己建的任务: %+v", p)
	}
}

// ---- 切换流程 ----

func TestApplyBoardModeToOwnReturnsAssignedTasks(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	mgr := managerAs("wf-main", WorkPolicyOff)
	a := mustCreate(t, e.st, WorkItemInput{WorkflowID: "wf-main", Title: "派给分支的待办", Assignee: "wf-br"}, mgr)
	own := e.task(t, "wf-br", "分支自己建的任务")

	r := e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	if !r.Changed || r.Branch.BoardMode != model.BoardModeOwn || len(r.Returned) != 1 || r.Returned[0] != a.Seq {
		t.Fatalf("应改成独立并退回派来的任务: %+v", r)
	}
	if k := e.key(t, "wf-br"); k != WorkflowBoardKey("wf-br") {
		t.Fatalf("板应换成自己的独立板: %s", k)
	}
	got, err := e.st.GetWorkItem(e.ctx, a.ID)
	if err != nil || got.AssigneeWorkflowID != "" || got.AssignedByWorkflowID != "" || got.ClaimState != "" || got.State != model.WorkStateTodo {
		t.Fatalf("派来的任务应撤销指派、状态不变: %+v %v", got, err)
	}
	var unassign *model.WorkItemUpdate
	for i := range got.Updates {
		if got.Updates[i].Event == model.WorkEventUnassign {
			unassign = &got.Updates[i]
		}
	}
	if unassign == nil || !strings.Contains(unassign.Text, "分支改用独立任务板，不再和主会话共用，任务退回主会话（原承接者 wf-br）") {
		t.Fatalf("时间线应写明退回原因: %+v", got.Updates)
	}
	// 分支自己建的任务按约定留在主会话的板上，不带走。
	if g, err := e.st.GetWorkItem(e.ctx, own.ID); err != nil || g.BoardKey != e.pkey {
		t.Fatalf("留在原板: %+v %v", g, err)
	}
	// 通知：两边各一条（分支讲板换了与留下几个，主会话讲退回了哪些）。
	bt, pt := e.inboxTexts(t, "wf-br"), e.inboxTexts(t, "wf-main")
	if len(bt) == 0 || len(pt) == 0 {
		t.Fatalf("两边都该收到系统消息: branch=%v parent=%v", bt, pt)
	}
	mustContain(t, "分支收到", bt[len(bt)-1], "改成了「独立」", "你之前在原来那张板上建的 1 个任务留在那里", fmt.Sprintf("#%d", a.Seq), "已退回主会话名下")
	mustContain(t, "主会话收到", pt[len(pt)-1], "改成了「独立」", "你派给它、还没交付的 1 个任务", fmt.Sprintf("#%d", a.Seq))
	// 审计：只记数量，不记标题。
	evs := e.audits(t, AuditBranchBoardMode)
	if len(evs) != 1 || evs[0].Target != "wf-br" || evs[0].ScopeRef != "wf-main" {
		t.Fatalf("审计: %+v", evs)
	}
	for _, want := range []string{`"from_mode":"auto"`, `"to_mode":"own"`, `"returned_tasks":1`} {
		if !strings.Contains(evs[0].Detail, want) {
			t.Fatalf("审计详情缺 %s: %s", want, evs[0].Detail)
		}
	}
	if strings.Contains(evs[0].Detail, "派给分支") {
		t.Fatalf("审计里不能有任务标题: %s", evs[0].Detail)
	}
	// 幂等：再切一次什么都不发生（不重复审计、不重复通知）。
	r2 := e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	if r2.Changed || !r2.Plan.Same || len(e.audits(t, AuditBranchBoardMode)) != 1 || len(e.inboxTexts(t, "wf-br")) != len(bt) {
		t.Fatalf("重复切换应是空操作: %+v", r2)
	}
}

func TestApplyBoardModeDeleteFlow(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	own := WorkflowBoardKey("wf-br")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})

	e.plan(t, "wf-br", WorkPlanNode{Name: "终端", Features: []WorkPlanNode{{Name: "历史日志"}}})
	m := e.moduleID(t, "wf-br", "终端/历史日志")
	t1 := e.taskIn(t, "wf-br", "独立任务甲", m)
	t2 := e.taskIn(t, "wf-br", "独立任务乙", 0)
	t3 := e.taskIn(t, "wf-br", "独立任务丙", 0)
	// 时间线（建任务时已有）、会话关联、别名都要随任务一起删。
	var sid []string
	if err := e.st.db.Model(&model.FeedbackSession{}).Where("workflow_id = ?", "wf-br").Pluck("id", &sid).Error; err != nil || len(sid) == 0 {
		t.Fatalf("前提：分支应有会话: %v %v", sid, err)
	}
	if err := e.st.LinkWorkItemSession(e.ctx, t1.ID, sid[0]); err != nil {
		t.Fatal(err)
	}
	if err := e.st.db.Create(&model.WorkItemAlias{OldWorkflowID: "wf-br", OldSeq: 77, WorkItemID: t2.ID, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	// 主会话板上有一个不相干的任务：删除绝不能碰它。
	mt := e.task(t, "wf-main", "主会话的任务")
	ids := []uint{t1.ID, t2.ID, t3.ID}

	in := BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit, Content: BoardContentDelete, Confirm: "delete", Expect: &BoardModeExpect{Items: 3, Modules: 2}}

	// 各种不合格的请求：全部拒绝，且一条数据都没少。
	bad := in
	bad.Content = ""
	e.applyErr(t, bad, ErrInvalidInput, "content 必须是 merge")
	bad = in
	bad.Content = "wipe"
	e.applyErr(t, bad, ErrInvalidInput, "content 必须是 merge")
	bad = in
	bad.Confirm = ""
	e.applyErr(t, bad, ErrInvalidInput, "必须带 confirm=delete")
	bad = in
	bad.Confirm = "yes"
	e.applyErr(t, bad, ErrInvalidInput, "必须带 confirm=delete")
	bad = in
	bad.Expect = nil
	e.applyErr(t, bad, ErrInvalidInput, "必须带 expect")
	bad = in
	bad.Expect = &BoardModeExpect{Items: 2, Modules: 2}
	e.applyErr(t, bad, ErrConflict, "现在是 3 个任务、2 个规划节点（你确认的是 2 个、2 个）")
	bad = in
	bad.Expect = &BoardModeExpect{Items: 3, Modules: 1}
	e.applyErr(t, bad, ErrConflict, "重新预检")
	if e.countItems(t, own) != 3 || e.countModules(t, own) != 2 {
		t.Fatal("被拒绝的请求不该删任何东西")
	}
	if b, _ := e.st.BranchOf(e.ctx, "wf-br"); b.BoardMode != model.BoardModeOwn {
		t.Fatalf("被拒绝的请求不该改模式: %q", b.BoardMode)
	}

	// 竞争：确认之后智能体又建了一个任务 → 409，让人重新看一眼。
	e.taskIn(t, "wf-br", "弹窗期间新建的任务", 0)
	e.applyErr(t, in, ErrConflict, "现在是 4 个任务")
	if e.countItems(t, own) != 4 {
		t.Fatal("冲突时不该删")
	}
	in.Expect = &BoardModeExpect{Items: 4, Modules: 2}

	r := e.apply(t, in)
	if !r.Changed || r.Content != BoardContentDelete || r.DeletedItems != 4 || r.DeletedModules != 2 || r.Branch.BoardMode != model.BoardModeInherit {
		t.Fatalf("删除结果: %+v", r)
	}
	if e.countItems(t, own) != 0 || e.countModules(t, own) != 0 {
		t.Fatal("独立板应被清空")
	}
	if k := e.key(t, "wf-br"); k != e.pkey {
		t.Fatalf("应改用主会话的板: %s", k)
	}
	// 板的序号计数器要保留（删除只清内容，号不复用）：计数器行还在，且不小于被删掉的最大序号 4。
	var last int
	if err := e.st.db.Model(&model.WorkBoardCounter{}).Where("board_key = ?", own).Select("COALESCE(MAX(last_seq), 0)").Scan(&last).Error; err != nil || last < 4 {
		t.Fatalf("删除之后板的序号计数器要保留: last_seq=%d err=%v", last, err)
	}
	// 级联：时间线、会话关联、别名都没了。
	for _, tbl := range []struct {
		name  string
		model any
		col   string
	}{{"时间线", &model.WorkItemUpdate{}, "work_item_id"}, {"会话关联", &model.WorkItemSession{}, "work_item_id"}, {"别名", &model.WorkItemAlias{}, "work_item_id"}} {
		var n int64
		if err := e.st.db.Model(tbl.model).Where(tbl.col+" IN ?", ids).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("%s 应随任务删除: n=%d err=%v", tbl.name, n, err)
		}
	}
	// 主会话的任务毫发无损，时间线也还在。
	if g, err := e.st.GetWorkItem(e.ctx, mt.ID); err != nil || g.Title != "主会话的任务" || len(g.Updates) == 0 {
		t.Fatalf("主会话的任务不能被碰: %+v %v", g, err)
	}
	// 计数器保留：号不复用。切回独立后新任务的序号接在旧的后面。
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	again := e.taskIn(t, "wf-br", "切回独立后的第一个任务", 0)
	if again.BoardKey != own || again.Seq <= 4 {
		t.Fatalf("序号不应复用已删除的号: %+v", again)
	}
	// 审计：数量，没有标题。
	evs := e.audits(t, AuditBranchBoardDelete)
	if len(evs) != 1 || !strings.Contains(evs[0].Detail, `"items":4`) || !strings.Contains(evs[0].Detail, `"modules":2`) {
		t.Fatalf("删除审计: %+v", evs)
	}
	for _, title := range []string{"独立任务甲", "独立任务乙", "弹窗期间新建的任务", "终端", "历史日志"} {
		if strings.Contains(evs[0].Detail, title) {
			t.Fatalf("审计里不能有标题 / 节点名 %q: %s", title, evs[0].Detail)
		}
	}
	// 通知。
	bt := e.inboxTexts(t, "wf-br")
	mustContain(t, "分支收到", bt[len(bt)-2], "改成了「继承主会话」", "永久删除了你独立任务板上的 4 个任务、2 个规划节点（不可恢复）")
}

func TestApplyBoardModeInheritWithoutContentNeedsNoChoice(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	// 独立板是空的：直接切，不要求 content / expect / confirm。
	r := e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit})
	if !r.Changed || r.Content != "" || r.DeletedItems != 0 || r.MergedItems != 0 || e.key(t, "wf-br") != e.pkey {
		t.Fatalf("空独立板直接切: %+v", r)
	}
	mustContain(t, "通知", e.inboxTexts(t, "wf-br")[len(e.inboxTexts(t, "wf-br"))-1], "改成了「继承主会话」", "之后用主会话所在的任务板")
	// 回到自动：只改列。
	r = e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeAuto})
	if !r.Changed || r.Branch.BoardMode != "" {
		t.Fatalf("自动: %+v", r)
	}
	mustContain(t, "通知", e.inboxTexts(t, "wf-br")[len(e.inboxTexts(t, "wf-br"))-1], "恢复成了「自动」")
}

func TestApplyBoardModeMergeFlow(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	own := WorkflowBoardKey("wf-br")

	// 主会话板：规划树「终端/历史日志」、三个任务，其中第 4 号建了又删（计数器已到 4，最大序号是 3）。
	e.plan(t, "wf-main", WorkPlanNode{Name: "终端", Description: ptr("主会话的说明"), Features: []WorkPlanNode{{Name: "历史日志"}}})
	var mains []*model.WorkItem
	for i := 1; i <= 3; i++ {
		mains = append(mains, e.taskIn(t, "wf-main", fmt.Sprintf("主会话任务 %d", i), 0))
	}
	tmp := e.taskIn(t, "wf-main", "建了又删", 0)
	if _, err := e.st.DeleteWorkItem(e.ctx, tmp.ID); err != nil {
		t.Fatal(err)
	}
	if tmp.Seq != 4 {
		t.Fatalf("前提：被删的是 4 号: %d", tmp.Seq)
	}

	// 分支独立板：规划树「终端/历史日志（与主会话重名）、终端/新功能、文档」；四个任务（丙有前置与失效前置，丁的序号被改成 50）。
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	e.plan(t, "wf-br",
		WorkPlanNode{Name: "终端", Description: ptr("分支的说明"), Features: []WorkPlanNode{{Name: "历史日志"}, {Name: "新功能"}}},
		WorkPlanNode{Name: "文档"})
	mHist, mNew, mDoc := e.moduleID(t, "wf-br", "终端/历史日志"), e.moduleID(t, "wf-br", "终端/新功能"), e.moduleID(t, "wf-br", "文档")
	b1 := e.taskIn(t, "wf-br", "分支任务甲", mHist)
	b2 := e.taskIn(t, "wf-br", "分支任务乙", mNew)
	b3 := e.taskIn(t, "wf-br", "分支任务丙", mDoc)
	b4 := e.taskIn(t, "wf-br", "分支任务丁", 0)
	br := agentAs("wf-br", WorkPolicyOff)
	mustUpdate(t, e.st, b3.ID, WorkItemPatch{BlockedBy: &[]string{"#1", "#2"}}, br)
	if err := e.st.db.Model(&model.WorkItem{}).Where("id = ?", b3.ID).Update("blocked_by", model.StringArray{"#1", "#2", "#99", "Q5"}).Error; err != nil {
		t.Fatal(err)
	}
	// 丁的旧号在主会话板上没人用：别名应能解析到它。
	if err := e.st.db.Model(&model.WorkItem{}).Where("id = ?", b4.ID).UpdateColumn("seq", 50).Error; err != nil {
		t.Fatal(err)
	}
	olds := []*model.WorkItem{b1, b2, b3, b4}
	before := map[uint]time.Time{}
	for _, it := range olds {
		g, _ := e.st.GetWorkItem(e.ctx, it.ID)
		before[it.ID] = g.UpdatedAt
	}
	mainBefore := e.countItems(t, e.pkey)
	mainTop := e.moduleID(t, "wf-main", "终端")
	mainHist := e.moduleID(t, "wf-main", "终端/历史日志")

	// 预检：4 个任务、4 个节点，可以合并。
	p, err := e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeInherit)
	if err != nil || p.Items != 4 || p.Modules != 4 || p.MergeBlocked != "" {
		t.Fatalf("预检: %+v %v", p, err)
	}
	in := BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit, Content: BoardContentMerge, Expect: &BoardModeExpect{Items: 4, Modules: 4}}
	bad := in
	bad.Expect = &BoardModeExpect{Items: 4, Modules: 3}
	e.applyErr(t, bad, ErrConflict, "重新预检")
	bad = in
	bad.Content = ""
	e.applyErr(t, bad, ErrInvalidInput, "content 必须是 merge")

	r := e.apply(t, in)
	if !r.Changed || r.Content != BoardContentMerge || r.MergedItems != 4 || r.MergedModules != 2 || r.DroppedBlocked != 1 {
		t.Fatalf("合并结果（新建 2 个节点：新功能、文档；丢弃 1 条失效前置 #99）: %+v", r)
	}
	// 序号：接在 max(计数器 4, 最大序号 3) 之后，按旧序号顺序（甲 1、乙 2、丙 3、丁 50）。
	wantPairs := []BoardRenumber{{1, 5}, {2, 6}, {3, 7}, {50, 8}}
	if fmt.Sprint(r.Renumbered) != fmt.Sprint(wantPairs) {
		t.Fatalf("新旧序号应是 %v，实际 %v", wantPairs, r.Renumbered)
	}
	if e.countItems(t, own) != 0 || e.countModules(t, own) != 0 || e.countItems(t, e.pkey) != mainBefore+4 {
		t.Fatalf("独立板应清空、主会话板多 4 个任务")
	}
	if k := e.key(t, "wf-br"); k != e.pkey {
		t.Fatalf("应改用主会话的板: %s", k)
	}

	var gs []*model.WorkItem
	for _, it := range olds {
		g, err := e.st.GetWorkItem(e.ctx, it.ID)
		if err != nil {
			t.Fatal(err)
		}
		gs = append(gs, g)
	}
	for i, want := range []int{5, 6, 7, 8} {
		if gs[i].BoardKey != e.pkey || gs[i].Seq != want {
			t.Fatalf("%s 应在主会话板上编号 %d，实际 %s #%d", gs[i].Title, want, gs[i].BoardKey, gs[i].Seq)
		}
	}
	// 规划节点：同路径复用主会话的节点（说明以主会话为准），不存在的新建；任务改挂到对应节点。
	if gs[0].ModuleID == nil || *gs[0].ModuleID != mainHist {
		t.Fatalf("重名的「终端/历史日志」应复用主会话的节点 %d，实际 %v", mainHist, gs[0].ModuleID)
	}
	list, _ := e.st.ListWorkModules(e.ctx, "wf-main")
	paths := map[string]uint{}
	desc := map[string]string{}
	for _, m := range list.Modules {
		paths[m.Path] = m.ID
		desc[m.Path] = m.Description
	}
	if len(paths) != 4 || paths["终端"] != mainTop || desc["终端"] != "主会话的说明" || paths["终端/新功能"] == 0 || paths["文档"] == 0 {
		t.Fatalf("合并后的规划树应是 4 个节点、复用主会话的「终端」: %v %v", paths, desc)
	}
	if gs[1].ModuleID == nil || *gs[1].ModuleID != paths["终端/新功能"] || gs[2].ModuleID == nil || *gs[2].ModuleID != paths["文档"] {
		t.Fatalf("任务应改挂到新建的节点: %v %v", gs[1].ModuleID, gs[2].ModuleID)
	}
	if gs[3].ModuleID != nil {
		t.Fatalf("原本未归类的任务仍应未归类: %v", gs[3].ModuleID)
	}
	// blocked_by：#1 → #5、#2 → #6，失效的 #99 丢弃，确认项 Q5 不动。
	if strings.Join(gs[2].BlockedBy, ",") != "#5,#6,Q5" {
		t.Fatalf("blocked_by 应改写为 #5,#6,Q5，实际 %v", gs[2].BlockedBy)
	}
	// 时间线记一条「并入」，且不改 updated_at（搬家不是进展）。
	for _, it := range gs {
		found := false
		for _, u := range it.Updates {
			if strings.Contains(u.Text, "从分支的独立任务板并入主会话的任务板：#") {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s 的时间线缺「并入」记录: %+v", it.Title, it.Updates)
		}
		if !it.UpdatedAt.Equal(before[it.ID]) {
			t.Fatalf("%s 的 updated_at 不该变: %v → %v", it.Title, before[it.ID], it.UpdatedAt)
		}
	}
	mustContain(t, "丙的并入记录", fmt.Sprint(gs[2].Updates), "1 条指向已不存在的任务的前置已丢弃")
	// 别名：旧（创建者, 序号）→ 任务；旧号 50 在主会话板上没人用，按旧号能查到它。
	for i, pr := range wantPairs {
		var a model.WorkItemAlias
		if err := e.st.db.Where("old_workflow_id = ? AND old_seq = ?", "wf-br", pr.OldSeq).Take(&a).Error; err != nil || a.WorkItemID != olds[i].ID {
			t.Fatalf("别名 #%d 应指向 %s: %+v %v", pr.OldSeq, olds[i].Title, a, err)
		}
	}
	if got, err := e.st.GetWorkItemBySeq(e.ctx, "wf-br", 50); err != nil || got.ID != b4.ID {
		t.Fatalf("旧号 50 应经别名解析到丁: %+v %v", got, err)
	}
	// 旧号 1 在主会话板上被主会话自己的 #1 占着：按设计先命中板内的号（别名只在没被占用时才回落）。
	if got, err := e.st.GetWorkItemBySeq(e.ctx, "wf-br", 1); err != nil || got.ID != mains[0].ID {
		t.Fatalf("板内的号优先: %+v %v", got, err)
	}
	// 计数器：主会话板 = 8；分支作为创建者的旧计数也不低于 8；下一个新任务是 9。
	var bc model.WorkBoardCounter
	if err := e.st.db.Where("board_key = ?", e.pkey).Take(&bc).Error; err != nil || bc.LastSeq != 8 {
		t.Fatalf("板计数器应是 8: %+v %v", bc, err)
	}
	var wc model.WorkItemCounter
	if err := e.st.db.Where("workflow_id = ?", "wf-br").Take(&wc).Error; err != nil || wc.LastSeq < 8 {
		t.Fatalf("创建者旧计数不应低于 8: %+v %v", wc, err)
	}
	if nx := e.task(t, "wf-main", "合并之后的新任务"); nx.Seq != 9 {
		t.Fatalf("下一个新任务应是 9: %d", nx.Seq)
	}
	// 审计与通知。
	evs := e.audits(t, AuditBranchBoardMerge)
	if len(evs) != 1 {
		t.Fatalf("合并审计: %+v", evs)
	}
	for _, want := range []string{`"items":4`, `"new_modules":2`, `"dropped_blockers":1`, "#1→#5", "#3→#7", "#50→#8"} {
		if !strings.Contains(evs[0].Detail, want) {
			t.Fatalf("合并审计缺 %s: %s", want, evs[0].Detail)
		}
	}
	for _, title := range []string{"分支任务甲", "分支任务丁", "文档", "新功能"} {
		if strings.Contains(evs[0].Detail, title) {
			t.Fatalf("审计里不能有标题 / 节点名 %q: %s", title, evs[0].Detail)
		}
	}
	bt, pt := e.inboxTexts(t, "wf-br"), e.inboxTexts(t, "wf-main")
	mustContain(t, "分支收到", bt[len(bt)-1], "已并入主会话的任务板", "任务编号变了", "#1→#5", "旧编号在主会话的板上可能指向别的任务")
	mustContain(t, "主会话收到", pt[len(pt)-1], "4 个任务", "已并入你的任务板")
}

// 合并时的编号：接在目标板已发出的最大序号之后、按旧序号顺序重编；创建者的序号全局唯一（旧索引），
// 新序号要避开创建者在别的板上已占的号，但不该被这批任务自己还没重编的旧序号挤得跳号。
func TestApplyBoardModeMergeNumbering(t *testing.T) {
	t.Run("旧序号与新序号重叠也不跳号", func(t *testing.T) {
		e := newBMEnv(t)
		e.branch(t, "wf-br", "/tmp/br", "wf-main")
		e.task(t, "wf-main", "主会话的任务") // 主会话板 #1
		e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
		a, b := e.task(t, "wf-br", "分支甲"), e.task(t, "wf-br", "分支乙")
		if a.Seq != 1 || b.Seq != 2 {
			t.Fatalf("前提：独立板从 1 起编号: %d %d", a.Seq, b.Seq)
		}
		r := e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit, Content: BoardContentMerge, Expect: &BoardModeExpect{Items: 2}})
		if fmt.Sprint(r.Renumbered) != fmt.Sprint([]BoardRenumber{{1, 2}, {2, 3}}) {
			t.Fatalf("应接在主会话的 #1 之后、不跳号: %v", r.Renumbered)
		}
	})
	t.Run("避开创建者在别的板上已占的序号", func(t *testing.T) {
		e := newBMEnv(t)
		e.branch(t, "wf-br", "/tmp/br", "wf-main")
		e.task(t, "wf-main", "主会话的任务")         // 主会话板 #1
		kept := e.task(t, "wf-br", "继承期间建的任务") // 分支在主会话板上建的，创建者 wf-br 的序号被它占着
		e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
		var own []*model.WorkItem
		for _, title := range []string{"独立板任务一", "独立板任务二", "独立板任务三"} {
			own = append(own, e.task(t, "wf-br", title))
		}
		r := e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit, Content: BoardContentMerge, Expect: &BoardModeExpect{Items: 3}})
		if len(r.Renumbered) != 3 {
			t.Fatalf("应重编 3 个任务: %v", r.Renumbered)
		}
		seen := map[int]bool{1: true, kept.Seq: true} // 主会话的 #1 与分支留在主会话板上的那条
		prev := kept.Seq
		for i, rn := range r.Renumbered {
			if rn.OldSeq != own[i].Seq || rn.NewSeq <= prev || seen[rn.NewSeq] {
				t.Fatalf("新序号应严格递增、不与板上已有的号重复（前一个 %d）: %v", prev, r.Renumbered)
			}
			seen[rn.NewSeq] = true
			prev = rn.NewSeq
		}
		if n := e.countItems(t, e.pkey); n != 5 {
			t.Fatalf("主会话板上应有 5 个任务: %d", n)
		}
	})
}

func TestApplyBoardModeMergeBlockedByModuleLimits(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	// 主会话板：塞满顶层模块上限；分支板：一个主会话板上没有的新顶层模块 → 放不下。
	var nodes []WorkPlanNode
	for i := 0; i < model.WorkModulesMax; i++ {
		nodes = append(nodes, WorkPlanNode{Name: fmt.Sprintf("模块%02d", i)})
	}
	e.plan(t, "wf-main", nodes...)
	e.plan(t, "wf-br", WorkPlanNode{Name: "多出来的模块"})
	e.taskIn(t, "wf-br", "分支任务", 0)

	p, err := e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeInherit)
	if err != nil || p.MergeBlocked == "" || strings.Join(p.Choices, ",") != "merge,delete" {
		t.Fatalf("应报合并放不下、仍可选删除: %+v %v", p, err)
	}
	mustContain(t, "原因", p.MergeBlocked, "顶层模块超过上限 30 个", "现有 30 个", "还要新增 1 个")
	in := BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit, Content: BoardContentMerge, Expect: &BoardModeExpect{Items: 1, Modules: 1}}
	e.applyErr(t, in, ErrInvalidInput, "不能合并")
	if e.countItems(t, WorkflowBoardKey("wf-br")) != 1 || e.countModules(t, WorkflowBoardKey("wf-br")) != 1 {
		t.Fatal("合并被拒绝之后独立板的内容不能动")
	}
	if b, _ := e.st.BranchOf(e.ctx, "wf-br"); b.BoardMode != model.BoardModeOwn {
		t.Fatal("合并被拒绝之后模式不能变")
	}
	// 功能数量上限同理：同名顶层模块下功能放不下。
	e2 := newBMEnv(t)
	e2.branch(t, "wf-br", "/tmp/br", "wf-main")
	e2.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	var feats []WorkPlanNode
	for i := 0; i < model.WorkFeaturesMax; i++ {
		feats = append(feats, WorkPlanNode{Name: fmt.Sprintf("功能%02d", i)})
	}
	e2.plan(t, "wf-main", WorkPlanNode{Name: "满", Features: feats})
	e2.plan(t, "wf-br", WorkPlanNode{Name: "满", Features: []WorkPlanNode{{Name: "多出来的功能"}}})
	p, err = e2.st.PlanBoardMode(e2.ctx, "wf-br", model.BoardModeInherit)
	if err != nil || p.MergeBlocked == "" {
		t.Fatalf("功能放不下: %+v %v", p, err)
	}
	mustContain(t, "原因", p.MergeBlocked, "模块「满」下的功能超过上限 30 个")
	// 同名同功能不算新增：放得下。
	e3 := newBMEnv(t)
	e3.branch(t, "wf-br", "/tmp/br", "wf-main")
	e3.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	e3.plan(t, "wf-main", WorkPlanNode{Name: "满", Features: feats})
	e3.plan(t, "wf-br", WorkPlanNode{Name: "满", Features: feats[:3]})
	if p, err := e3.st.PlanBoardMode(e3.ctx, "wf-br", model.BoardModeInherit); err != nil || p.MergeBlocked != "" {
		t.Fatalf("同名的功能是复用，不算新增: %+v %v", p, err)
	}
}

func TestApplyBoardModeMergeIntoIndependentParentBoard(t *testing.T) {
	e := newBMEnv(t)
	seedWorkflowDir(t, e.st, "wf-main2", "devhost", "/tmp/main2", time.Now())
	e.branch(t, "wf-br2", "/tmp/br2", "wf-main2")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br2", Mode: model.BoardModeOwn})
	e.task(t, "wf-main2", "主会话二的任务")
	e.task(t, "wf-br2", "分支二的任务")
	r := e.apply(t, BoardModeInput{WorkflowID: "wf-br2", Mode: model.BoardModeInherit, Content: BoardContentMerge, Expect: &BoardModeExpect{Items: 1}})
	if r.MergedItems != 1 || fmt.Sprint(r.Renumbered) != "[{1 2}]" {
		t.Fatalf("主会话在独立板上也能并入: %+v", r)
	}
	if k := e.key(t, "wf-br2"); k != WorkflowBoardKey("wf-main2") || e.countItems(t, WorkflowBoardKey("wf-main2")) != 2 {
		t.Fatalf("应并进主会话的独立板: %s", k)
	}
}

func TestExplicitModeSurvivesCloseAndReopen(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	if _, err := e.st.CloseBranch(e.ctx, "wf-br", model.BranchCreatedByHuman); err != nil {
		t.Fatal(err)
	}
	b, _ := e.st.BranchOf(e.ctx, "wf-br")
	if b.BoardMode != model.BoardModeOwn || b.Active() {
		t.Fatalf("结束只改状态，不动模式: %+v", b)
	}
	e.link(t, "wf-br", "wf-main") // 重连同一个主会话 = 重新打开
	b, _ = e.st.BranchOf(e.ctx, "wf-br")
	if !b.Active() || b.BoardMode != model.BoardModeOwn {
		t.Fatalf("重新打开后显式模式仍在: %+v", b)
	}
	if k := e.key(t, "wf-br"); k != WorkflowBoardKey("wf-br") {
		t.Fatalf("重新打开后应继续用独立板: %s", k)
	}
	// 设置变更（开放范围）不会把空串当零值覆盖模式。
	if _, err := e.st.UpdateBranchSettings(e.ctx, "wf-br", UpdateBranchInput{Preset: "visible"}); err != nil {
		t.Fatal(err)
	}
	if b, _ = e.st.BranchOf(e.ctx, "wf-br"); b.BoardMode != model.BoardModeOwn {
		t.Fatalf("改开放范围不该动模式: %+v", b)
	}
}

func TestBoardModeViewClassification(t *testing.T) {
	e := newBMEnv(t)
	v, err := e.st.BoardModeOf(e.ctx, "wf-main")
	if err != nil || v.IsBranch || v.Switchable || v.Mode != "auto" {
		t.Fatalf("主会话不是分支: %+v %v", v, err)
	}
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	v, _ = e.st.BoardModeOf(e.ctx, "wf-br")
	if !v.IsBranch || !v.Active || !v.Switchable || v.Mode != "auto" || v.Effective != BoardEffectiveInherit || v.Parent != "wf-main" ||
		v.BoardKey != e.pkey || v.ParentBoardKey != e.pkey || v.OwnBoardKey != WorkflowBoardKey("wf-br") || v.WhyCode != BoardWhyInherited {
		t.Fatalf("自动沿用: %+v", v)
	}
	mustContain(t, "说明", v.Why, "这个分支是主会话 wf-main 的分支")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	v, _ = e.st.BoardModeOf(e.ctx, "wf-br")
	if v.Mode != "own" || v.Effective != BoardEffectiveOwn || v.BoardKey != WorkflowBoardKey("wf-br") || v.WhyCode != BoardWhyOwnBoard {
		t.Fatalf("独立: %+v", v)
	}
	// 第三张板：别的项目板。
	e2 := newBMEnv(t)
	e2.projectB(t)
	e2.branch(t, "wf-br", "/home/user/b", "wf-main")
	if v, _ = e2.st.BoardModeOf(e2.ctx, "wf-br"); v.Effective != BoardEffectiveOther {
		t.Fatalf("目录登记在别的项目: %+v", v)
	}
	if _, err := e.st.CloseBranch(e.ctx, "wf-br", model.BranchCreatedByHuman); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.st.BoardModeOf(e.ctx, "wf-br"); !v.IsBranch || v.Active || v.Switchable || !strings.Contains(v.Reason, "分支关系已经结束") {
		t.Fatalf("已结束: %+v", v)
	}
}

// ---- 智能体看到的话 ----

func TestOwnBoardBranchExplainsWhyAssignmentIsImpossible(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})

	// 主会话派单给独立板上的分支：被拒，原因讲的是「用户把它设成了独立」，不是劝人登记目录。
	_, err := e.st.CreateWorkItem(e.ctx, WorkItemInput{WorkflowID: "wf-main", Title: "派不出去", Assignee: "wf-br"}, managerAs("wf-main", WorkPolicyOff))
	wantKindErr(t, err, ErrInvalidInput, "不在这张任务板上")
	mustContain(t, "派单被拒", err.Error(), "用户把它的任务板设成了「独立」", "切回「继承主会话任务板」")
	if strings.Contains(err.Error(), "登记") {
		t.Fatalf("独立板的原因不该劝人登记目录: %v", err)
	}
	// 就绪度：派单一项缺的是这个，建议只有一条可做的事。
	links, _ := e.st.ActiveBranchLinks(e.ctx, "wf-main")
	briefs := e.st.BranchBriefs(e.ctx, links.AsMain)
	if len(briefs) != 1 || briefs[0].Assign == nil || briefs[0].Assign.BoardShared || briefs[0].Assign.BoardReason != BoardWhyOwnBoard {
		t.Fatalf("派单概况: %+v", briefs)
	}
	var missing string
	for _, r := range briefs[0].Readiness {
		if r.Key == BranchReadyAssign {
			missing = strings.Join(r.Missing, "；")
		}
	}
	mustContain(t, "就绪度", missing, "主会话与它不在同一张项目板上", "用户把这个分支的任务板设成了「独立」", "在分支的任务页把任务板切回「继承主会话任务板」")
	if strings.Contains(missing, "登记进") {
		t.Fatalf("就绪度不该劝人登记目录: %s", missing)
	}
	// 独立板上的任务（分支自己建的）想指派：说明这条任务在分支自己的独立板上。
	it := e.task(t, "wf-br", "独立板上的任务")
	_, err = e.st.UpdateWorkItem(e.ctx, it.ID, WorkItemPatch{Assignee: sp("wf-main")}, managerAs("wf-br", WorkPolicyOff))
	wantKindErr(t, err, ErrInvalidInput, "这条任务在分支自己的独立任务板上，没有可指派的对象")
	mustContain(t, "独立板指派", err.Error(), "用户把它的任务板设成了「独立」")
}

func TestBoardModeNotices(t *testing.T) {
	mk := func(target, content string, mut func(*BoardModeResult)) (string, string) {
		r := &BoardModeResult{Plan: &BoardModePlan{WorkflowID: "wf-br", Parent: "wf-main", Target: target, Modules: 2, LeftBehind: 0}, Content: content}
		if mut != nil {
			mut(r)
		}
		return boardModeNotices(r)
	}
	b, p := mk("inherit", BoardContentMerge, func(r *BoardModeResult) {
		r.MergedItems, r.Renumbered = 2, []BoardRenumber{{1, 9}, {2, 10}}
	})
	mustContain(t, "合并·分支", b, "继承主会话", "2 个任务、2 个规划节点已并入", "#1→#9 #2→#10")
	mustContain(t, "合并·主会话", p, "分支 wf-br", "2 个任务、2 个规划节点已并入你的任务板")
	b, p = mk("inherit", BoardContentDelete, func(r *BoardModeResult) { r.DeletedItems, r.DeletedModules = 3, 1 })
	mustContain(t, "删除", b, "永久删除了你独立任务板上的 3 个任务、1 个规划节点（不可恢复）")
	if p != "" {
		t.Fatalf("删除不通知主会话: %q", p)
	}
	b, p = mk("inherit", "", nil)
	if !strings.Contains(b, "之后用主会话所在的任务板") || p != "" {
		t.Fatalf("无内容继承: %q %q", b, p)
	}
	b, p = mk("own", "", func(r *BoardModeResult) { r.Plan.LeftBehind = 2 })
	mustContain(t, "独立", b, "改成了「独立」", "原来那张板上建的 2 个任务留在那里")
	if p != "" {
		t.Fatalf("没有退回任务就不通知主会话: %q", p)
	}
	b, p = mk("auto", "", nil)
	mustContain(t, "自动", b, "恢复成了「自动」")
	if p != "" {
		t.Fatalf("自动不通知主会话: %q", p)
	}
}

func TestRewriteMergedBlockers(t *testing.T) {
	seqMap := map[int]int{1: 11, 2: 12, 7: 17}
	cases := []struct {
		in      []string
		want    string
		dropped int
	}{
		{nil, "", 0},
		{[]string{"#1", "#2"}, "#11,#12", 0},
		{[]string{"1", "#7"}, "#11,#17", 0},
		{[]string{"#1", "#3", "#99"}, "#11", 2},
		{[]string{"Q5", "q6", "#2"}, "Q5,q6,#12", 0},
		{[]string{"乱写", "#1"}, "乱写,#11", 0},
	}
	for _, c := range cases {
		got, dropped := rewriteMergedBlockers(c.in, seqMap)
		if strings.Join(got, ",") != c.want || dropped != c.dropped {
			t.Fatalf("%v → %v（丢弃 %d），应是 %q（丢弃 %d）", c.in, got, dropped, c.want, c.dropped)
		}
	}
}

func TestParseBoardModeName(t *testing.T) {
	for in, want := range map[string]string{"auto": "", " AUTO ": "", "inherit": "inherit", "Own": "own"} {
		got, ok := ParseBoardModeName(in)
		if !ok || got != want {
			t.Fatalf("%q → %q %v，应是 %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "shared", "独立"} {
		if _, ok := ParseBoardModeName(bad); ok {
			t.Fatalf("%q 不该被接受", bad)
		}
	}
	if !model.ValidBoardMode("") || !model.ValidBoardMode("inherit") || !model.ValidBoardMode("own") || model.ValidBoardMode("x") {
		t.Fatal("ValidBoardMode")
	}
}

// ---- 变异检查补出来的用例 ----

// 显式继承沿主会话取板最多跳 maxInheritHops（2）次：手工改库造出的环必须停下来，过深的链在第二跳之后不再继续沿用。
// 正常流程里分支下面没有分支，这条防线只在数据被改坏时才起作用——所以要直接写库造数据来测。
func TestBoardModeExplicitInheritStopsAtHopLimit(t *testing.T) {
	e := newBMEnv(t)
	link := func(branch, parent string) {
		t.Helper()
		row := model.WorkflowBranch{BranchWorkflowID: branch, ParentWorkflowID: parent, CreatedBy: model.BranchCreatedByHuman,
			Status: model.BranchStatusActive, BoardMode: model.BoardModeInherit, CreatedAt: time.Now()}
		if err := e.st.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 环：互为对方的活动分支、都显式选了继承。必须有确定的结果（跳数用尽后按原有规则，落回自己的板），不能无限递归。
	link("wf-cyc-a", "wf-cyc-b")
	link("wf-cyc-b", "wf-cyc-a")
	for _, wf := range []string{"wf-cyc-a", "wf-cyc-b"} {
		if k := e.key(t, wf); k != WorkflowBoardKey(wf) {
			t.Fatalf("环里的 %s 应落回自己的板，实际 %s", wf, k)
		}
		e.why(t, wf) // 同时核对 BoardWhy 的解析也能在环里停下来、且与 BoardKeyOf 一致
	}
	// 链：d → c → b → a，全部显式继承，a 是根。两跳以内照常沿用（c 到 a 的板），第三跳不再继续（d 停在 b 的板，到不了 a）。
	link("wf-ch-d", "wf-ch-c")
	link("wf-ch-c", "wf-ch-b")
	link("wf-ch-b", "wf-ch-a")
	if k := e.key(t, "wf-ch-c"); k != WorkflowBoardKey("wf-ch-a") {
		t.Fatalf("两跳以内应沿用到根的板，实际 %s", k)
	}
	if k := e.key(t, "wf-ch-d"); k != WorkflowBoardKey("wf-ch-b") {
		t.Fatalf("超过 %d 跳不再沿用：应停在 b 的板，实际 %s", maxInheritHops, k)
	}
}

// 预检的数字只数该数的：搁置与已完成的任务不算「没做完」；「留在原处」只数分支在它现在这张板上建的任务。
func TestPlanBoardModeCountsOnlyWhatMatters(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	setState := func(id uint, state string) {
		t.Helper()
		if err := e.st.db.Model(&model.WorkItem{}).Where("id = ?", id).Update("state", state).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 留在原处：先显式继承，建两个任务，再把其中一个手工挪到第三张板——只数还在现在这张板上的那一个。
	e.setMode(t, "wf-br", model.BoardModeInherit)
	e.task(t, "wf-br", "留在主会话板上的任务")
	stray := e.task(t, "wf-br", "手工挪到别的板上的任务")
	if err := e.st.db.Model(&model.WorkItem{}).Where("id = ?", stray.ID).Update("board_key", "w:elsewhere").Error; err != nil {
		t.Fatal(err)
	}
	p, err := e.st.PlanBoardMode(e.ctx, "wf-br", model.BoardModeOwn)
	if err != nil {
		t.Fatal(err)
	}
	if p.FromBoard != e.pkey || p.LeftBehind != 1 {
		t.Fatalf("留在原处只数现在这张板上的任务: %+v", p)
	}

	// 没做完：待办 / 进行中算，已完成与搁置不算。换一个有独立板的分支来数。
	e.branch(t, "wf-br2", "/tmp/br2", "wf-main")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br2", Mode: model.BoardModeOwn})
	e.taskIn(t, "wf-br2", "待办的", 0)
	setState(e.taskIn(t, "wf-br2", "做完的", 0).ID, model.WorkStateDone)
	setState(e.taskIn(t, "wf-br2", "搁置的", 0).ID, model.WorkStateShelved)
	setState(e.taskIn(t, "wf-br2", "进行中的", 0).ID, model.WorkStateDoing)
	pi, err := e.st.PlanBoardMode(e.ctx, "wf-br2", model.BoardModeInherit)
	if err != nil {
		t.Fatal(err)
	}
	if pi.Items != 4 || pi.OpenItems != 2 {
		t.Fatalf("4 个任务里只有待办与进行中 2 个算没做完: %+v", pi)
	}
}

// 目标板的序号计数器缺失（计数器上线之前建的老板子）时，并入的起点按现有任务的最大序号算，不能撞上已有的号。
func TestApplyBoardModeMergeBaseFallsBackToMaxSeq(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	for i := 1; i <= 3; i++ {
		e.task(t, "wf-main", fmt.Sprintf("主会话任务%d", i))
	}
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	e.taskIn(t, "wf-br", "独立任务", 0)
	if err := e.st.db.Where("board_key = ?", e.pkey).Delete(&model.WorkBoardCounter{}).Error; err != nil {
		t.Fatal(err)
	}
	r := e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit, Content: BoardContentMerge, Expect: &BoardModeExpect{Items: 1, Modules: 0}})
	if len(r.Renumbered) != 1 || r.Renumbered[0].NewSeq != 4 {
		t.Fatalf("计数器缺失时起点应按现有最大序号 3 算，新号应是 #4: %+v", r.Renumbered)
	}
	if n := e.countItems(t, e.pkey); n != 4 {
		t.Fatalf("主会话板上应有 4 个任务: %d", n)
	}
}

// 合并时任务的模块对不上（指向不存在的模块）→ 变「未归类」，而不是带着一个悬空的编号搬过去；对得上的挂到目标板上同路径的节点。
func TestApplyBoardModeMergeClearsDanglingModule(t *testing.T) {
	e := newBMEnv(t)
	e.branch(t, "wf-br", "/tmp/br", "wf-main")
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeOwn})
	e.plan(t, "wf-br", WorkPlanNode{Name: "模块甲"})
	good := e.taskIn(t, "wf-br", "挂在模块上的任务", e.moduleID(t, "wf-br", "模块甲"))
	lost := e.taskIn(t, "wf-br", "模块已经不存在的任务", 0)
	if err := e.st.db.Model(&model.WorkItem{}).Where("id = ?", lost.ID).Update("module_id", 99999).Error; err != nil {
		t.Fatal(err)
	}
	e.apply(t, BoardModeInput{WorkflowID: "wf-br", Mode: model.BoardModeInherit, Content: BoardContentMerge, Expect: &BoardModeExpect{Items: 2, Modules: 1}})
	g, err := e.st.GetWorkItem(e.ctx, good.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g.ModuleID == nil || *g.ModuleID != e.moduleID(t, "wf-main", "模块甲") {
		t.Fatalf("对得上的任务应挂到主会话板上同路径的节点: %+v", g.ModuleID)
	}
	l, err := e.st.GetWorkItem(e.ctx, lost.ID)
	if err != nil {
		t.Fatal(err)
	}
	if l.ModuleID != nil {
		t.Fatalf("模块对不上的任务应变成未归类，不能带着悬空的模块编号: %d", *l.ModuleID)
	}
}

// 审计里的新旧编号对照有上限，超出的只写总数。
func TestBoardModeAuditPairsCapsLongLists(t *testing.T) {
	rs := make([]BoardRenumber, boardAuditSeqs+5)
	for i := range rs {
		rs[i] = BoardRenumber{OldSeq: i + 1, NewSeq: i + 101}
	}
	got := boardAuditPairs(rs)
	if n := strings.Count(got, "→"); n != boardAuditSeqs {
		t.Fatalf("应只列 %d 对，实际 %d: %s", boardAuditSeqs, n, got)
	}
	if !strings.HasSuffix(got, fmt.Sprintf("…共 %d 条", len(rs))) {
		t.Fatalf("超出上限要写总数: %s", got)
	}
	if got := boardAuditPairs(rs[:3]); got != "#1→#101 #2→#102 #3→#103" {
		t.Fatalf("不超上限时原样列出: %q", got)
	}
}
