package semantic

import (
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

func TestStatusDetailReportsEveryProjectWithPerKindSizes(t *testing.T) {
	e := newCtlEnv(t)
	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	e.doc("wf-a", a.ID, "甲文档一", longBody+"mk-st-a1")
	e.doc("wf-a", a.ID, "甲文档二", longBody+"mk-st-a2")
	e.task("wf-a", store.ProjectBoardKey(a.ID), "甲任务", longBody+"mk-st-ta")
	e.doc("wf-b", b.ID, "乙文档", longBody+"mk-st-b1")
	e.enable([]string{"doc"}, a.ID) // 只勾甲、只允许文档
	e.waitCovered()

	st := e.status(true)
	if st.Eligible != 2 || st.Covered != 2 || st.Pending != 0 || st.PendingTokens != 0 {
		t.Fatalf("整体只含已勾选项目里允许类型的条目：%+v", st)
	}
	byID := map[uint]ProjectStatus{}
	for _, p := range st.Projects {
		byID[p.ID] = p
	}
	pa, pb := byID[a.ID], byID[b.ID]
	if !pa.Enabled || pa.Eligible != 2 || pa.Covered != 2 || pa.PendingTokens != 0 {
		t.Fatalf("甲项目：%+v", pa)
	}
	if pa.Kinds["doc"].Count != 2 || pa.Kinds["task"].Count != 1 || pa.Kinds["doc"].Chars <= 0 || pa.Kinds["task"].Chars <= 0 {
		t.Fatalf("甲项目应给出五类里每类的体量（含当前不允许的任务）：%+v", pa.Kinds)
	}
	if len(pa.Kinds) != len(store.SearchKinds) {
		t.Fatalf("五类都应出现：%v", pa.Kinds)
	}
	if pa.EstTokens != EstimateTokensFor(pa.Chars) || pa.Chars != pa.Kinds["doc"].Chars {
		t.Fatalf("甲项目的估算只含允许类型的字符：%+v", pa)
	}
	// 乙没勾选：仍给出「如果勾上会有多大」，且全部算作还没追平
	if pb.Enabled || pb.Eligible != 1 || pb.Covered != 0 || pb.PendingTokens <= 0 || pb.Kinds["doc"].Count != 1 {
		t.Fatalf("没勾选的项目应给出预估：%+v", pb)
	}
	if pb.PendingTokens != pb.EstTokens {
		t.Fatalf("全都没嵌入时，待嵌入估算应等于全部：%+v", pb)
	}
	// 没有详情时不做昂贵的现算
	if plain := e.status(false); len(plain.Projects) != 0 {
		t.Fatalf("非详情状态不该带项目列表：%d", len(plain.Projects))
	}
}

// 设置页的统计要把五类内容都归到它所属的项目：文档按项目 ID，任务按项目板或所在工作流，
// 确认项与会话汇报按所在工作流，群消息按群所属的项目。任何一类归不到项目，总量就会少算、永远「追不平」。
func TestStatusDetailAttributesEveryKindToItsOwningProject(t *testing.T) {
	e := newCtlEnv(t)
	w := buildWorld(e)
	// 甲的工作流自己的板上再放一个任务（不在项目板上，靠工作流归属）
	e.task("wf-a1", store.WorkflowBoardKey("wf-a1"), "甲工作流板上的任务", longBody+"mk-a-wftask")
	// 每个项目各有一条锚点会话（建项目时用来把工作流挂到项目目录）+ 一条真正的会话汇报
	want := map[string]int{"doc": 1, "task": 2, "confirm": 1, "session": 2, "chat": 1}
	wantB := map[string]int{"doc": 1, "task": 1, "confirm": 1, "session": 2, "chat": 1}

	e.enable(nil, w.A.ID) // 默认五类，只勾甲
	st := e.waitCovered()
	byID := func(st *Status) map[uint]ProjectStatus {
		m := map[uint]ProjectStatus{}
		for _, p := range st.Projects {
			m[p.ID] = p
		}
		return m
	}
	check := func(label string, p ProjectStatus, want map[string]int) {
		t.Helper()
		sum := 0
		for kind, n := range want {
			if got := p.Kinds[kind].Count; got != n {
				t.Errorf("%s：%s 应有 %d 条，got %d（%+v）", label, kind, n, got, p.Kinds)
			}
			if p.Kinds[kind].Chars <= 0 {
				t.Errorf("%s：%s 的体量不该是 0", label, kind)
			}
			sum += n
		}
		if p.Eligible != sum {
			t.Errorf("%s：范围内共 %d 条，got %d", label, sum, p.Eligible)
		}
	}
	sumOf := func(m map[string]int) int {
		n := 0
		for _, v := range m {
			n += v
		}
		return n
	}
	ps := byID(st)
	check("甲", ps[w.A.ID], want)
	check("乙", ps[w.B.ID], wantB)
	if !ps[w.A.ID].Enabled || ps[w.B.ID].Enabled {
		t.Fatalf("只勾了甲：%+v / %+v", ps[w.A.ID], ps[w.B.ID])
	}
	if ps[w.A.ID].Covered != sumOf(want) || ps[w.B.ID].Covered != 0 {
		t.Fatalf("甲全部追平、乙一条都没嵌入：甲 %d/%d，乙 %d", ps[w.A.ID].Covered, ps[w.A.ID].Eligible, ps[w.B.ID].Covered)
	}
	if st.Eligible != sumOf(want) || st.Covered != st.Eligible || st.Pending != 0 {
		t.Fatalf("整体只算已勾选的甲：%+v", st)
	}
	if ps[w.B.ID].PendingTokens <= 0 || ps[w.B.ID].PendingTokens != ps[w.B.ID].EstTokens {
		t.Fatalf("乙没勾选时给出「勾上之后」的预估：%+v", ps[w.B.ID])
	}

	// 两个项目都勾：整体 = 两个项目之和，逐类都不丢
	if _, err := e.ctl.SetScope(e.ctx, nil, &[]uint{w.A.ID, w.B.ID}); err != nil {
		t.Fatal(err)
	}
	st = e.waitCovered()
	if st.Eligible != sumOf(want)+sumOf(wantB) || st.Covered != st.Eligible {
		t.Fatalf("两个项目都勾之后整体应是两者之和：%+v", st)
	}

	// 收窄类型：整体与每个项目都只算允许的类型
	if _, err := e.ctl.SetScope(e.ctx, &[]string{"chat", "session"}, nil); err != nil {
		t.Fatal(err)
	}
	st = e.waitCovered()
	ps = byID(st)
	if st.Eligible != 2*(want["chat"]+want["session"]) || ps[w.A.ID].Eligible != want["chat"]+want["session"] || ps[w.B.ID].Eligible != wantB["chat"]+wantB["session"] {
		t.Fatalf("只允许群消息与会话汇报时的统计不对：整体 %d，甲 %d，乙 %d", st.Eligible, ps[w.A.ID].Eligible, ps[w.B.ID].Eligible)
	}
	if ps[w.A.ID].Kinds["doc"].Count != want["doc"] {
		t.Fatalf("不允许的类型仍给出体量（预估用）：%+v", ps[w.A.ID].Kinds)
	}
}

func TestStatusDetailCountsPendingAfterNewContentArrives(t *testing.T) {
	e := newCtlEnv(t)
	a := e.project("alpha", "wf-a")
	e.doc("wf-a", a.ID, "旧文档", longBody+"mk-pend-old")
	e.enable([]string{"doc"}, a.ID)
	e.waitCovered()
	// 暂停之后新增内容：状态里要看到「还差多少」
	e.must(e.ctl.Pause(e.ctx))
	waitFor(t, "协程退出", 5*time.Second, func() bool { return !e.ctl.Running() })
	e.doc("wf-a", a.ID, "新文档", longBody+"mk-pend-new")
	st := e.status(true)
	if st.Eligible != 2 || st.Covered != 1 || st.Pending != 1 || st.PendingTokens <= 0 {
		t.Fatalf("新增内容应算作待嵌入：%+v", st)
	}
	if st.State != StatePaused {
		t.Fatalf("暂停时状态应是 paused：%s", st.State)
	}
}

// 不带 detail 的状态里，「范围内 / 已追平 / 待嵌入」是工作协程上一次对账的快照。工作协程停了（关闭、暂停、取消勾选）之后
// 快照没人维护，不能继续报旧数字（例如已经没有任何勾选项目，却还说「范围内 9 条」）；要看现算的数字用 detail。
func TestStatusPlainDropsTheSnapshotOnceTheWorkerStops(t *testing.T) {
	e := newCtlEnv(t)
	a := e.project("alpha", "wf-a")
	e.doc("wf-a", a.ID, "甲文档一", longBody+"mk-snap-1")
	e.doc("wf-a", a.ID, "甲文档二", longBody+"mk-snap-2")
	e.enable([]string{"doc"}, a.ID)

	// 运行中：快照在，且带时间
	var run *Status
	waitFor(t, "快照出现且已追平", 20*time.Second, func() bool {
		run = e.status(false)
		return run.Eligible == 2 && run.Covered == 2 && run.SnapshotAt != nil
	})
	if run.State == StateOff || run.State == StatePaused || run.State == StateNoProject {
		t.Fatalf("运行中的状态不对：%s", run.State)
	}
	vectors := run.Entries
	if vectors != 2 {
		t.Fatalf("应已嵌入两个条目：%d", vectors)
	}

	assertNoSnapshot := func(what string, want State) {
		t.Helper()
		st := e.status(false)
		if st.State != want {
			t.Fatalf("%s：状态应是 %s，实际 %s", what, want, st.State)
		}
		if st.SnapshotAt != nil || st.Eligible != 0 || st.Covered != 0 || st.Pending != 0 || st.PendingTokens != 0 || st.ProgressDone != 0 || st.ProgressTotal != 0 {
			t.Fatalf("%s：工作协程已停，状态里不该再带旧快照：%+v", what, st)
		}
	}

	// 暂停：没有快照；向量仍在；现算（detail）仍给出准确的数字
	e.must(e.ctl.Pause(e.ctx))
	assertNoSnapshot("暂停", StatePaused)
	if st := e.status(false); st.Entries != vectors {
		t.Fatalf("暂停不删向量：%d", st.Entries)
	}
	if d := e.status(true); d.Eligible != 2 || d.Covered != 2 || d.SnapshotAt == nil {
		t.Fatalf("detail 要现算：%+v", d)
	}

	// 继续之后第一次对账会写回快照
	e.must(e.ctl.Resume(e.ctx))
	waitFor(t, "继续后快照写回", 20*time.Second, func() bool {
		st := e.status(false)
		return st.SnapshotAt != nil && st.Eligible == 2 && st.Covered == 2
	})

	// 总开关关闭：没有快照；向量保留
	_, err := e.ctl.SetEnabled(e.ctx, false)
	e.must(err)
	assertNoSnapshot("关闭", StateOff)
	if st := e.status(false); st.Entries != vectors {
		t.Fatalf("关闭不删向量：%d", st.Entries)
	}

	// 重新打开、再取消全部勾选：没有勾选项目，不能还报旧的范围内条目数
	_, err = e.ctl.SetEnabled(e.ctx, true)
	e.must(err)
	waitFor(t, "重新打开后快照写回", 20*time.Second, func() bool {
		st := e.status(false)
		return st.SnapshotAt != nil && st.Eligible == 2
	})
	_, err = e.ctl.SetScope(e.ctx, nil, &[]uint{})
	e.must(err)
	assertNoSnapshot("取消全部勾选", StateNoProject)
	if d := e.status(true); d.Eligible != 0 || d.Covered != 0 {
		t.Fatalf("没有勾选项目时 detail 也应是 0：%+v", d)
	}
	if st := e.status(false); st.Entries != 0 {
		t.Fatalf("取消勾选要同步删向量：%d", st.Entries)
	}
}

// 设置也可能不经 Notify 就变了（直接改库、别的进程……）：状态由 evaluate 现算，快照不能盖过它。
func TestStatusPlainDoesNotServeTheSnapshotWhenSettingsSayNotToRun(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.ReconcileEvery = time.Hour })
	a := e.project("alpha", "wf-a")
	e.doc("wf-a", a.ID, "甲文档", longBody+"mk-snap-direct")
	e.enable([]string{"doc"}, a.ID)
	waitFor(t, "快照出现", 20*time.Second, func() bool {
		st := e.status(false)
		return st.SnapshotAt != nil && st.Eligible == 1 && st.Covered == 1
	})

	_, err := e.st.UpdateSemanticRun(e.ctx, func(r store.SemanticRun) store.SemanticRun { r.Paused = true; return r }, nil)
	e.must(err)
	if st := e.status(false); st.State != StatePaused || st.SnapshotAt != nil || st.Eligible != 0 || st.Covered != 0 || st.ProgressTotal != 0 {
		t.Fatalf("设置已经说「暂停」，状态不该再带旧快照：%+v", st)
	}

	// 之后 Notify 看到「不该跑」：停掉协程，并把控制器内部的快照清掉（再次运行之前不会再露面）
	e.ctl.Notify()
	waitFor(t, "协程退出", 5*time.Second, func() bool { return !e.ctl.Running() })
	e.ctl.mu.Lock()
	snapAt, eligible, total := e.ctl.rt.snapAt, e.ctl.rt.eligible, e.ctl.rt.total
	e.ctl.mu.Unlock()
	if !snapAt.IsZero() || eligible != 0 || total != 0 {
		t.Fatalf("Notify 停掉协程之后应清掉内部快照：snapAt=%v eligible=%d total=%d", snapAt, eligible, total)
	}
}

func TestEstimateTokensForIsAConservativeUpperBound(t *testing.T) {
	if EstimateTokensFor(0) != 0 {
		t.Fatal("0 字符 0 token")
	}
	if got := EstimateTokensFor(1000); got != 800 {
		t.Fatalf("1000 字符按 0.8 估：%d", got)
	}
}
