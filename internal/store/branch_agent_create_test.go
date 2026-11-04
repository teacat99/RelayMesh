package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #271 / #264 I-2 / I-3：主会话的 Agent 经 branch(create) 建分支时的约束（开放范围只能收窄、项目目录不能落进别的项目），
// 以及主会话看到的「能力就绪度」。网页上用户自己建的分支不受这些约束。

func sessionRows(t *testing.T, st *Store, wf string) int64 {
	t.Helper()
	var n int64
	if err := st.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAgentBranchCreate_ExposeOnlyNarrows(t *testing.T) {
	st := newBranchStore(t)
	ctx := context.Background()
	mkWF(t, st, "wf-main", "主会话")
	agent := model.BranchCreatedByAgent("wf-main")
	spec := func(preset string, expose *model.BranchExpose) *CreateWebBranchSpec {
		return &CreateWebBranchSpec{ParentWorkflowID: "wf-main", CreatedBy: agent, ExposePreset: preset, Expose: expose}
	}

	// 不给 = 协作预设（原行为不变）
	def, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "默认", WorkflowID: "wf-ag-default", Branch: spec("", nil)})
	if err != nil || def.Branch.Expose.PresetName() != model.ExposePresetCollab {
		t.Fatalf("默认应是协作预设: %+v %v", def, err)
	}
	// 收窄：visible 比 collab 窄
	vis, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "只可见", WorkflowID: "wf-ag-visible", Branch: spec("visible", nil)})
	if err != nil || vis.Branch.Expose.PresetName() != model.ExposePresetVisible {
		t.Fatalf("visible 应能建: %+v %v", vis, err)
	}
	// 收窄：在 collab 上逐项关掉
	narrow := model.BranchExpose{History: model.ExposeHistorySummary, Say: true, Params: model.ExposeParamsOff, Tasks: model.ExposeTasksRead}
	nw, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "逐项收窄", WorkflowID: "wf-ag-narrow", Branch: spec("", &narrow)})
	if err != nil || nw.Branch.Expose != narrow {
		t.Fatalf("逐项收窄应能建且原样保存: %+v %v", nw, err)
	}

	// 放宽：managed 预设、params 更高、launch 打开……一律拒绝，并且不留半个会话
	wide := []struct {
		name   string
		preset string
		expose *model.BranchExpose
		want   string
	}{
		{"managed 预设", "managed", nil, "launch"},
		{"params 更高", "", &model.BranchExpose{History: model.ExposeHistoryFull, Decide: true, Say: true, Params: model.ExposeParamsAll, Tasks: model.ExposeTasksAssign}, "params"},
		{"launch 打开", "", &model.BranchExpose{History: model.ExposeHistoryFull, Decide: true, Say: true, Params: model.ExposeParamsResident, Launch: true, Tasks: model.ExposeTasksAssign}, "launch"},
	}
	for i, c := range wide {
		id := []string{"wf-ag-wide-1", "wf-ag-wide-2", "wf-ag-wide-3"}[i]
		_, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: c.name, WorkflowID: id, Branch: spec(c.preset, c.expose)})
		wantBranchErr(t, err, ErrForbidden, c.want)
		if n := sessionRows(t, st, id); n != 0 {
			t.Fatalf("%s：被拒绝后不该留下占位会话，留了 %d 行", c.name, n)
		}
	}
	// 取值不在枚举里：是入参错（不是越权）
	_, err = st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "乱写", WorkflowID: "wf-ag-bogus",
		Branch: spec("", &model.BranchExpose{History: "everything", Params: model.ExposeParamsOff, Tasks: model.ExposeTasksRead})})
	wantBranchErr(t, err, ErrInvalidInput, "history")

	// 人在网页上建的不受上限限制：managed 照常能建
	human, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "用户建的托管", WorkflowID: "wf-human-managed",
		Branch: &CreateWebBranchSpec{ParentWorkflowID: "wf-main", ExposePreset: "managed"}})
	if err != nil || human.Branch.Expose.PresetName() != model.ExposePresetManaged {
		t.Fatalf("用户建的托管分支应能建: %+v %v", human, err)
	}
}

func TestAgentBranchCreate_CustomIDAndConflict(t *testing.T) {
	st := newBranchStore(t)
	ctx := context.Background()
	mkWF(t, st, "wf-main", "主会话")
	spec := &CreateWebBranchSpec{ParentWorkflowID: "wf-main", CreatedBy: model.BranchCreatedByAgent("wf-main")}

	res, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "支付重构", WorkflowID: "pay-refactor", Branch: spec})
	if err != nil || res.Session.WorkflowID != "pay-refactor" || res.Branch.BranchWorkflowID != "pay-refactor" {
		t.Fatalf("应使用给定的编号: %+v %v", res, err)
	}
	// 编号已存在：冲突，且不动已有那个分支
	_, err = st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "又一个", WorkflowID: "pay-refactor", Branch: spec})
	wantBranchErr(t, err, ErrConflict, "already exists")
	// 编号与主会话同名也是「已存在」
	_, err = st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "撞主会话", WorkflowID: "wf-main", Branch: spec})
	wantBranchErr(t, err, ErrConflict, "already exists")
	// 编号不合规
	_, err = st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "坏编号", WorkflowID: "a b", Branch: spec})
	wantBranchErr(t, err, ErrInvalidInput, "workflow_id")
	// 不给编号：照常生成
	gen, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "生成编号", Branch: spec})
	if err != nil || !strings.HasPrefix(gen.Session.WorkflowID, "wf-web-") {
		t.Fatalf("不给编号应生成 wf-web-…: %+v %v", gen, err)
	}
}

func TestAgentBranchCreate_DirectoryStaysInOwnProject(t *testing.T) {
	st := newBranchStore(t)
	ctx := context.Background()
	pa, err := st.CreateProject(ctx, ProjectInput{Name: "A", Slug: "proj-a"})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := st.CreateProject(ctx, ProjectInput{Name: "B", Slug: "proj-b"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct {
		p   uint
		dir string
	}{{pa.ID, "/srv/a"}, {pa.ID, "/srv/a-wt"}, {pb.ID, "/srv/b"}} {
		if _, err := st.AddProjectDir(ctx, d.p, "devhost", d.dir, "x"); err != nil {
			t.Fatal(err)
		}
	}
	seedWorkflowDir(t, st, "wf-main", "devhost", "/srv/a", time.Now()) // 主会话在项目 A 的板上
	mkWF(t, st, "wf-solo", "没有目录的主会话")                                 // 主会话在独立板上
	agent := func(main string) *CreateWebBranchSpec {
		return &CreateWebBranchSpec{ParentWorkflowID: main, CreatedBy: model.BranchCreatedByAgent(main)}
	}
	create := func(id, main, dir string) (*CreateWebWorkflowResult, error) {
		return st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: id, WorkflowID: id, ProjectDirectory: dir, EnvHostName: "devhost", Branch: agent(main)})
	}

	// 同一个项目里的另一个目录（比如 git worktree）：放行，并且分支与主会话在同一张项目板上
	same, err := create("wf-ag-same", "wf-main", "/srv/a-wt")
	if err != nil {
		t.Fatalf("同项目目录应放行: %v", err)
	}
	if same.Session.ProjectDirectory != "/srv/a-wt" {
		t.Fatalf("目录应落到占位会话上: %q", same.Session.ProjectDirectory)
	}
	mk, _ := st.BoardKeyOf(ctx, "wf-main")
	bk, _ := st.BoardKeyOf(ctx, "wf-ag-same")
	if mk != bk || !isProjectBoard(mk) {
		t.Fatalf("同项目目录的分支应与主会话同一张项目板: main=%q branch=%q", mk, bk)
	}

	// 不属于任何项目的目录：放行；分支沿用主会话的项目板（#284），碰不到别的项目的数据，也不会落到一张没人看的独立板上
	free, err := create("wf-ag-free", "wf-main", "/srv/nobody")
	if err != nil {
		t.Fatalf("无项目的目录应放行: %v", err)
	}
	if fb, _ := st.BoardKeyOf(ctx, free.Session.WorkflowID); fb != mk {
		t.Fatalf("无项目的目录应沿用主会话的项目板: branch=%q main=%q", fb, mk)
	}
	if why, err := st.BoardWhyOf(ctx, "wf-ag-free"); err != nil || why.Code != BoardWhyInherited || why.From != "wf-main" {
		t.Fatalf("归板原因应是沿用主会话: %+v %v", why, err)
	}

	// 别的项目的目录：拒绝，写明是哪个项目，并且整体回滚
	_, err = create("wf-ag-cross", "wf-main", "/srv/b")
	wantBranchErr(t, err, ErrForbidden, "proj-b")
	if n := sessionRows(t, st, "wf-ag-cross"); n != 0 {
		t.Fatalf("越权被拒后不该留下占位会话: %d", n)
	}
	// 占位会话用的主机与项目登记的主机不同（智能体真正汇报时带的可以是别的主机）：照样按路径拦住，不能靠换主机绕过
	_, err = st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "换主机", WorkflowID: "wf-ag-otherhost", ProjectDirectory: "/srv/b", EnvHostName: "some-other-host", Branch: agent("wf-main")})
	wantBranchErr(t, err, ErrForbidden, "proj-b")
	if n := sessionRows(t, st, "wf-ag-otherhost"); n != 0 {
		t.Fatalf("换主机的越权请求被拒后不该留下占位会话: %d", n)
	}
	// 目录只登记在已归档的项目名下：归档项目不参与板的解析，放行
	pc, err := st.CreateProject(ctx, ProjectInput{Name: "C", Slug: "proj-c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddProjectDir(ctx, pc.ID, "devhost", "/srv/c", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveProject(ctx, pc.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := create("wf-ag-archived", "wf-main", "/srv/c"); err != nil {
		t.Fatalf("已归档项目的目录应放行: %v", err)
	}
	// 主会话在独立板上，给的目录属于某个项目：同样拒绝（它不在那个项目的板上）
	_, err = create("wf-ag-solo-cross", "wf-solo", "/srv/a-wt")
	wantBranchErr(t, err, ErrForbidden, "proj-a")
	// 不给目录：行为不变
	if _, err := create("wf-ag-nodir", "wf-main", ""); err != nil {
		t.Fatalf("不给目录应照常创建: %v", err)
	}

	// 用户在网页里建的不受这条限制（用户本来就能管所有项目）
	human, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "用户建", WorkflowID: "wf-human-cross", ProjectDirectory: "/srv/b", EnvHostName: "devhost",
		Branch: &CreateWebBranchSpec{ParentWorkflowID: "wf-main"}})
	if err != nil || human.Session.ProjectDirectory != "/srv/b" {
		t.Fatalf("用户建的分支可以绑任意目录: %+v %v", human, err)
	}
}

func TestBranchReadiness_PureCases(t *testing.T) {
	collab, _ := model.BranchExposePreset(model.ExposePresetCollab)
	visible, _ := model.BranchExposePreset(model.ExposePresetVisible)
	managed, _ := model.BranchExposePreset(model.ExposePresetManaged)
	byKey := func(items []BranchReadiness) map[string]BranchReadiness {
		m := map[string]BranchReadiness{}
		for _, it := range items {
			m[it.Key] = it
		}
		return m
	}
	mk := func(e model.BranchExpose, l *BranchLaunch, a *BranchAssign) *BranchBrief {
		return &BranchBrief{WorkflowBranch: model.WorkflowBranch{Expose: e}, Launch: l, Assign: a}
	}

	// 托管 + 有预设 + 同板：五项全就绪
	all := byKey(branchReadiness(mk(managed, &BranchLaunch{Open: true, Presets: 1}, &BranchAssign{Open: true, BoardShared: true})))
	for _, k := range []string{BranchReadySay, BranchReadyDecide, BranchReadyLaunch, BranchReadyAssign, BranchReadyParams} {
		if !all[k].Ready || len(all[k].Missing) != 0 {
			t.Fatalf("%s 应就绪: %+v", k, all[k])
		}
	}

	// 仅可见：say / decide 缺一条；launch 缺「没开」与「没预设」两条；assign 缺「没开派单」与「不同板」两条；params 缺一条（「改参数」是 off）
	v := byKey(branchReadiness(mk(visible, &BranchLaunch{Open: false, Presets: 0}, &BranchAssign{Open: false, BoardShared: false})))
	for k, wantN := range map[string]int{BranchReadySay: 1, BranchReadyDecide: 1, BranchReadyLaunch: 2, BranchReadyAssign: 2, BranchReadyParams: 1} {
		if v[k].Ready || len(v[k].Missing) != wantN {
			t.Fatalf("%s 应缺 %d 条: %+v", k, wantN, v[k])
		}
	}
	if !strings.Contains(v[BranchReadyAssign].Missing[1], "同一张项目板") || !strings.Contains(v[BranchReadyLaunch].Missing[1], "headless") {
		t.Fatalf("缺失项要说清楚缺什么: %+v / %+v", v[BranchReadyAssign], v[BranchReadyLaunch])
	}

	// 协作：开着「启动」但没有预设 → 只缺预设；派单开了但不同板 → 只缺同板
	c := byKey(branchReadiness(mk(collab, &BranchLaunch{Open: true, Presets: 0}, &BranchAssign{Open: true, BoardShared: false})))
	if c[BranchReadyLaunch].Ready || len(c[BranchReadyLaunch].Missing) != 1 || !strings.Contains(c[BranchReadyLaunch].Missing[0], "预设") {
		t.Fatalf("launch 只应缺预设: %+v", c[BranchReadyLaunch])
	}
	if c[BranchReadyAssign].Ready || len(c[BranchReadyAssign].Missing) != 1 || !strings.Contains(c[BranchReadyAssign].Missing[0], "同板") {
		t.Fatalf("assign 只应缺同板: %+v", c[BranchReadyAssign])
	}

	// 协作自带「改参数：常驻规则」：改常驻规则就绪（#302）
	if !c[BranchReadyParams].Ready || len(c[BranchReadyParams].Missing) != 0 {
		t.Fatalf("协作预设应能改常驻规则: %+v", c[BranchReadyParams])
	}

	// 依据的数据没读出来（Launch / Assign 为 nil）：不给这两项，不替它们下结论；改常驻规则只看开放范围，照常给
	partial := branchReadiness(mk(collab, nil, nil))
	if len(partial) != 3 || partial[0].Key != BranchReadySay || partial[1].Key != BranchReadyDecide || partial[2].Key != BranchReadyParams {
		t.Fatalf("没有 Launch / Assign 数据时只应给 say / decide / params: %+v", partial)
	}
}

func TestBranchBriefs_ReadinessEndToEnd(t *testing.T) {
	st := newBranchStore(t)
	ctx := context.Background()
	pa, err := st.CreateProject(ctx, ProjectInput{Name: "A", Slug: "proj-a"})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/srv/a", "/srv/a-wt"} {
		if _, err := st.AddProjectDir(ctx, pa.ID, "devhost", dir, "x"); err != nil {
			t.Fatal(err)
		}
	}
	seedWorkflowDir(t, st, "wf-main", "devhost", "/srv/a", time.Now())
	agent := model.BranchCreatedByAgent("wf-main")

	// 与主会话同项目的目录 + 协作预设：say / decide / assign 就绪；launch 缺预设（还没人为它建启动预设）
	res, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "同项目", WorkflowID: "wf-rd-same", ProjectDirectory: "/srv/a-wt", EnvHostName: "devhost",
		Branch: &CreateWebBranchSpec{ParentWorkflowID: "wf-main", CreatedBy: agent}})
	if err != nil {
		t.Fatal(err)
	}
	briefs := st.BranchBriefs(ctx, []model.WorkflowBranch{*res.Branch})
	if len(briefs) != 1 || len(briefs[0].Readiness) != 5 {
		t.Fatalf("活动分支应有 5 项就绪度（消息 / 定夺 / 启动 / 派单 / 改常驻规则）: %+v", briefs)
	}
	got := map[string]BranchReadiness{}
	for _, it := range briefs[0].Readiness {
		got[it.Key] = it
	}
	if !got[BranchReadySay].Ready || !got[BranchReadyDecide].Ready || !got[BranchReadyAssign].Ready {
		t.Fatalf("协作 + 同项目：say / decide / assign 应就绪: %+v", got)
	}
	if got[BranchReadyLaunch].Ready || len(got[BranchReadyLaunch].Missing) != 2 {
		t.Fatalf("协作预设里 launch 没开、也没有预设：应缺两条: %+v", got[BranchReadyLaunch])
	}

	// 不给目录（分支里的 Agent 还没连上）+ 仅可见：沿用主会话的板（#284），assign 只缺一条（没开派单），不再缺「同板」
	vis, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "沿用主会话的板", WorkflowID: "wf-rd-diff", EnvHostName: "devhost",
		Branch: &CreateWebBranchSpec{ParentWorkflowID: "wf-main", CreatedBy: agent, ExposePreset: "visible"}})
	if err != nil {
		t.Fatal(err)
	}
	vb := st.BranchBriefs(ctx, []model.WorkflowBranch{*vis.Branch})[0]
	for _, it := range vb.Readiness {
		if it.Key == BranchReadyAssign && (it.Ready || len(it.Missing) != 1 || !strings.Contains(it.Missing[0], "派单")) {
			t.Fatalf("仅可见 + 沿用主会话的板：assign 应只缺「没开派单」: %+v", it)
		}
	}
	if vb.Assign == nil || !vb.Assign.BoardShared {
		t.Fatalf("没有目录的分支沿用主会话的板，应同板: %+v", vb.Assign)
	}

	// 分支的目录登记在另一个项目里（只有用户能这么建，Agent 建分支的目录不能越界）+ 仅可见：不同板，assign 缺两条（没开派单、不同板）
	pb, err := st.CreateProject(ctx, ProjectInput{Name: "B", Slug: "proj-b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddProjectDir(ctx, pb.ID, "devhost", "/srv/b", "x"); err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "另一个项目", WorkflowID: "wf-rd-other", ProjectDirectory: "/srv/b", EnvHostName: "devhost",
		Branch: &CreateWebBranchSpec{ParentWorkflowID: "wf-main", ExposePreset: "visible"}})
	if err != nil {
		t.Fatal(err)
	}
	ob := st.BranchBriefs(ctx, []model.WorkflowBranch{*other.Branch})[0]
	for _, it := range ob.Readiness {
		if it.Key == BranchReadyAssign && (it.Ready || len(it.Missing) != 2) {
			t.Fatalf("仅可见 + 另一个项目的板：assign 应缺两条: %+v", it)
		}
	}

	// 已结束的关系不填就绪度
	if _, err := st.CloseBranch(ctx, "wf-rd-diff", agent); err != nil {
		t.Fatal(err)
	}
	rows, _ := st.ListAllBranches(ctx)
	for _, b := range st.BranchBriefs(ctx, rows) {
		if b.BranchWorkflowID == "wf-rd-diff" && len(b.Readiness) != 0 {
			t.Fatalf("已结束的关系不该有就绪度: %+v", b.Readiness)
		}
	}
}
