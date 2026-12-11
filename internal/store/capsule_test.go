package store

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/capsule"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 恢复胶囊提醒的事实与状态（#348）。

var capBase = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// capSession 直接写入一行带指定创建时间的会话（走正常创建会改时间，测试需要精确控制先后）。
func capSession(t *testing.T, st *Store, id, wf, kind, commit string, at time.Time) {
	t.Helper()
	row := &model.FeedbackSession{ID: id, WorkflowID: wf, Kind: kind, Summary: "s-" + id, GitCommit: commit, CreatedAt: at, UpdatedAt: at}
	if err := st.db.Create(row).Error; err != nil {
		t.Fatalf("写入会话 %s 失败：%v", id, err)
	}
}

// capCheckpoint 保存一份指定保存时间、基准提交的胶囊。
func capCheckpoint(t *testing.T, st *Store, wf, commit string, at time.Time) *model.WorkflowCheckpoint {
	t.Helper()
	content := model.CheckpointContent{Basis: model.CheckpointBasis{GitCommit: commit}, Objective: "目标"}
	raw, _ := json.Marshal(content)
	cp := &model.WorkflowCheckpoint{WorkflowID: wf, ContentJSON: string(raw), CreatedAt: at, UpdatedAt: at}
	if err := st.SaveCheckpoint(context.Background(), cp); err != nil {
		t.Fatalf("保存胶囊失败：%v", err)
	}
	return cp
}

func capFacts(t *testing.T, st *Store, wf string) capsule.Facts {
	t.Helper()
	f, err := st.CapsuleFacts(context.Background(), wf)
	if err != nil {
		t.Fatalf("CapsuleFacts：%v", err)
	}
	return f
}

func TestCapsuleFactsNoActivity(t *testing.T) {
	st := newMemStore(t)
	for _, wf := range []string{"wf-none", "", "   "} {
		f := capFacts(t, st, wf)
		if f.HasCapsule || f.TurnsSince != 0 || !f.FirstActivityAt.IsZero() || f.AnchorMoved || f.PhaseSwitched {
			t.Fatalf("没有任何活动应是零值（%q）：%+v", wf, f)
		}
		if !f.Baseline().IsZero() {
			t.Fatalf("没有活动也没有胶囊时没有基线：%+v", f)
		}
	}
}

func TestCapsuleFactsWithoutCapsuleCountsFromFirstActivity(t *testing.T) {
	st := newMemStore(t)
	const wf = "wf-nocap"
	capSession(t, st, "s1", wf, "", "", capBase)
	capSession(t, st, "s2", wf, model.FeedbackKindNotice, "", capBase.Add(10*time.Minute))
	capSession(t, st, "s3", wf, "", "", capBase.Add(20*time.Minute))
	capSession(t, st, "other", "wf-other", "", "", capBase.Add(5*time.Minute)) // 别的工作流不算

	f := capFacts(t, st, wf)
	if f.HasCapsule || !f.FirstActivityAt.Equal(capBase) {
		t.Fatalf("没有胶囊时起点是最早一次汇报：%+v", f)
	}
	// 没有胶囊：最早那一次汇报本身也算一轮，进度气泡也算。
	if f.TurnsSince != 3 {
		t.Fatalf("应数 3 轮（含最早一次与进度气泡）：%+v", f)
	}
	if !f.Baseline().Equal(capBase) {
		t.Fatalf("基线应是最早活动：%+v", f)
	}
}

func TestCapsuleFactsWithCapsuleCountsStrictlyAfterSave(t *testing.T) {
	st := newMemStore(t)
	const wf = "wf-cap"
	capSession(t, st, "before", wf, "", "", capBase.Add(-time.Hour))
	capSession(t, st, "same", wf, "", "", capBase) // 与保存时间相同：不算「保存之后」
	cp := capCheckpoint(t, st, wf, "", capBase)
	capSession(t, st, "a1", wf, "", "", capBase.Add(time.Minute))
	capSession(t, st, "a2", wf, model.FeedbackKindNotice, "", capBase.Add(2*time.Minute))

	f := capFacts(t, st, wf)
	if !f.HasCapsule || f.Revision != cp.Revision || !f.SavedAt.Equal(capBase) {
		t.Fatalf("应带上最近一份胶囊：%+v", f)
	}
	if f.TurnsSince != 2 {
		t.Fatalf("只数严格晚于保存时间的（含进度气泡）：%+v", f)
	}
	if !f.Baseline().Equal(capBase) {
		t.Fatalf("基线应是保存时间：%+v", f)
	}

	// 再存一份：基线移到新的保存时间，计数从头来。
	cp2 := capCheckpoint(t, st, wf, "", capBase.Add(time.Hour))
	f = capFacts(t, st, wf)
	if f.Revision != cp2.Revision || f.Revision != cp.Revision+1 || f.TurnsSince != 0 {
		t.Fatalf("新胶囊之后计数归零、版本取最新：%+v", f)
	}
}

func TestCapsuleFactsAnchor(t *testing.T) {
	const full = "57bb6d1a2b3c4d5e6f708192a3b4c5d6e7f80912"
	t.Run("保存之后交付了不同的提交：锚点变了", func(t *testing.T) {
		st := newMemStore(t)
		capSession(t, st, "old", "wf", "", "aaaaaaa", capBase.Add(-time.Hour))
		capCheckpoint(t, st, "wf", "aaaaaaa", capBase)
		capSession(t, st, "new", "wf", "", "bbbbbbb1234567", capBase.Add(time.Hour))
		f := capFacts(t, st, "wf")
		if !f.AnchorMoved || f.AnchorFrom != "aaaaaaa" || f.AnchorTo != "bbbbbbb" {
			t.Fatalf("应判锚点变了（短哈希用于文案）：%+v", f)
		}
	})
	t.Run("保存之后交付的还是同一个提交（长短哈希互为前缀）：没变", func(t *testing.T) {
		st := newMemStore(t)
		capCheckpoint(t, st, "wf", "57bb6d1", capBase)
		capSession(t, st, "again", "wf", "", full, capBase.Add(time.Hour))
		if f := capFacts(t, st, "wf"); f.AnchorMoved {
			t.Fatalf("同一个提交不该算变了：%+v", f)
		}
	})
	t.Run("最近的交付在保存之前：没变（不能在刚保存完就判成锚点变了）", func(t *testing.T) {
		st := newMemStore(t)
		capSession(t, st, "delivered", "wf", "", "aaaaaaa", capBase.Add(-time.Hour))
		// 智能体保存时显式写了一个比最近交付更新的提交。
		capCheckpoint(t, st, "wf", "ccccccc", capBase)
		if f := capFacts(t, st, "wf"); f.AnchorMoved {
			t.Fatalf("交付在保存之前，不该判锚点变了（否则提醒停不下来）：%+v", f)
		}
	})
	t.Run("胶囊基准里没有提交、之后出现了第一个交付锚点：算变了，文案没有 from", func(t *testing.T) {
		st := newMemStore(t)
		capCheckpoint(t, st, "wf", "", capBase)
		capSession(t, st, "first", "wf", "", "bbbbbbb", capBase.Add(time.Hour))
		f := capFacts(t, st, "wf")
		if !f.AnchorMoved || f.AnchorFrom != "" || f.AnchorTo != "bbbbbbb" {
			t.Fatalf("%+v", f)
		}
	})
	t.Run("没有任何交付锚点：没变", func(t *testing.T) {
		st := newMemStore(t)
		capCheckpoint(t, st, "wf", "aaaaaaa", capBase)
		capSession(t, st, "plain", "wf", "", "", capBase.Add(time.Minute))
		if f := capFacts(t, st, "wf"); f.AnchorMoved {
			t.Fatalf("%+v", f)
		}
	})
	t.Run("沉淀时间：保存后不满 10 分钟的交付视为同一时刻，满了才算", func(t *testing.T) {
		settle := capsule.EventSettle
		for _, c := range []struct {
			name  string
			delta time.Duration
			want  bool
		}{
			{"紧接着交付", time.Second, false},
			{"差一点点", settle - time.Nanosecond, false},
			{"刚好满", settle, true},
			{"之后很久", 3 * time.Hour, true},
		} {
			st := newMemStore(t)
			capCheckpoint(t, st, "wf", "aaaaaaa", capBase)
			capSession(t, st, "d", "wf", "", "bbbbbbb", capBase.Add(c.delta))
			if f := capFacts(t, st, "wf"); f.AnchorMoved != c.want {
				t.Fatalf("%s（+%v）：AnchorMoved 应为 %v：%+v", c.name, c.delta, c.want, f)
			}
		}
	})
	t.Run("再存一份胶囊之后，锚点事件消失", func(t *testing.T) {
		st := newMemStore(t)
		capCheckpoint(t, st, "wf", "aaaaaaa", capBase)
		capSession(t, st, "new", "wf", "", "bbbbbbb", capBase.Add(time.Hour))
		capCheckpoint(t, st, "wf", "bbbbbbb", capBase.Add(2*time.Hour))
		if f := capFacts(t, st, "wf"); f.AnchorMoved {
			t.Fatalf("重新保存之后不该再判锚点变了：%+v", f)
		}
	})
	t.Run("胶囊内容损坏：只影响锚点判断，其余事实照常", func(t *testing.T) {
		st := newMemStore(t)
		cp := &model.WorkflowCheckpoint{WorkflowID: "wf", ContentJSON: "{坏的", CreatedAt: capBase, UpdatedAt: capBase}
		if err := st.SaveCheckpoint(context.Background(), cp); err != nil {
			t.Fatal(err)
		}
		capSession(t, st, "x", "wf", "", "bbbbbbb", capBase.Add(time.Hour))
		f := capFacts(t, st, "wf")
		if !f.HasCapsule || f.TurnsSince != 1 {
			t.Fatalf("事实应照常：%+v", f)
		}
	})
}

func TestCapsuleFactsPhase(t *testing.T) {
	ctx := context.Background()
	setChanged := func(t *testing.T, st *Store, wf string, at time.Time) {
		t.Helper()
		if err := st.db.Model(&model.WorkflowPhaseState{}).Where("workflow_id = ?", wf).Update("phase_changed_at", at).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Run("保存之后阶段真的换了：带上切换前后的阶段", func(t *testing.T) {
		st := newMemStore(t)
		capCheckpoint(t, st, "wf", "", capBase)
		if err := st.SetWorkflowPhase(ctx, "wf", model.PhasePlan, false); err != nil {
			t.Fatal(err)
		}
		if err := st.SetWorkflowPhase(ctx, "wf", model.PhaseDev, false); err != nil {
			t.Fatal(err)
		}
		setChanged(t, st, "wf", capBase.Add(time.Hour))
		f := capFacts(t, st, "wf")
		if !f.PhaseSwitched || f.PhaseFrom != model.PhasePlan || f.PhaseTo != model.PhaseDev {
			t.Fatalf("应记下最近一次切换（plan → dev）：%+v", f)
		}
	})
	t.Run("沉淀时间：保存后不满 10 分钟的阶段切换视为同一时刻，满了才算", func(t *testing.T) {
		settle := capsule.EventSettle
		for _, c := range []struct {
			name  string
			delta time.Duration
			want  bool
		}{
			{"紧接着切阶段", time.Second, false},
			{"差一点点", settle - time.Nanosecond, false},
			{"刚好满", settle, true},
		} {
			st := newMemStore(t)
			capCheckpoint(t, st, "wf", "", capBase)
			if err := st.SetWorkflowPhase(ctx, "wf", model.PhaseDev, false); err != nil {
				t.Fatal(err)
			}
			setChanged(t, st, "wf", capBase.Add(c.delta))
			if f := capFacts(t, st, "wf"); f.PhaseSwitched != c.want {
				t.Fatalf("%s（+%v）：PhaseSwitched 应为 %v：%+v", c.name, c.delta, c.want, f)
			}
		}
	})
	t.Run("阶段在保存之前换的：没有事件", func(t *testing.T) {
		st := newMemStore(t)
		if err := st.SetWorkflowPhase(ctx, "wf", model.PhaseDev, false); err != nil {
			t.Fatal(err)
		}
		setChanged(t, st, "wf", capBase.Add(-time.Minute))
		capCheckpoint(t, st, "wf", "", capBase)
		if f := capFacts(t, st, "wf"); f.PhaseSwitched {
			t.Fatalf("%+v", f)
		}
	})
	t.Run("重复设成同一个阶段不算切换（异步汇报每次都带 phase）", func(t *testing.T) {
		st := newMemStore(t)
		if err := st.SetWorkflowPhase(ctx, "wf", model.PhaseDev, false); err != nil {
			t.Fatal(err)
		}
		setChanged(t, st, "wf", capBase.Add(-time.Hour))
		capCheckpoint(t, st, "wf", "", capBase)
		for i := 0; i < 3; i++ {
			if err := st.SetWorkflowPhase(ctx, "wf", model.PhaseDev, i == 1); err != nil {
				t.Fatal(err)
			}
		}
		if f := capFacts(t, st, "wf"); f.PhaseSwitched {
			t.Fatalf("同一阶段重复设置不该判成切换：%+v", f)
		}
	})
	t.Run("没有胶囊：不判阶段事件", func(t *testing.T) {
		st := newMemStore(t)
		if err := st.SetWorkflowPhase(ctx, "wf", model.PhaseDev, false); err != nil {
			t.Fatal(err)
		}
		capSession(t, st, "s", "wf", "", "", capBase)
		if f := capFacts(t, st, "wf"); f.PhaseSwitched {
			t.Fatalf("%+v", f)
		}
	})
}

func TestSetWorkflowPhaseRecordsOnlyRealChanges(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	get := func() *model.WorkflowPhaseState {
		t.Helper()
		s, err := st.GetWorkflowPhase(ctx, "wf")
		if err != nil || s == nil {
			t.Fatalf("读阶段：%v %v", s, err)
		}
		return s
	}

	// 第一次就设成默认阶段：不算切换。
	if err := st.SetWorkflowPhase(ctx, "wf", model.DefaultPhaseID, false); err != nil {
		t.Fatal(err)
	}
	if s := get(); s.PhaseChangedAt != nil || s.PrevPhaseID != "" {
		t.Fatalf("设成默认阶段不算切换：%+v", s)
	}
	// 换到别的阶段：记下时间与之前的阶段。
	if err := st.SetWorkflowPhase(ctx, "wf", model.PhaseDev, false); err != nil {
		t.Fatal(err)
	}
	s := get()
	if s.PhaseChangedAt == nil || s.PrevPhaseID != model.DefaultPhaseID || s.CurrentPhaseID != model.PhaseDev {
		t.Fatalf("真的换了应记下：%+v", s)
	}
	first := *s.PhaseChangedAt
	// 重复设成同一阶段：时间不动。
	time.Sleep(5 * time.Millisecond)
	if err := st.SetWorkflowPhase(ctx, "wf", model.PhaseDev, true); err != nil {
		t.Fatal(err)
	}
	if s = get(); s.PhaseChangedAt == nil || !s.PhaseChangedAt.Equal(first) || s.PrevPhaseID != model.DefaultPhaseID {
		t.Fatalf("同一阶段重复设置不该动切换记录：%+v", s)
	}
	// 旧五段式 id 先换成新 id 再比较：assess 落库是 discuss，开发 → assess 是一次真切换。
	if err := st.SetWorkflowPhase(ctx, "wf", "assess", false); err != nil {
		t.Fatal(err)
	}
	if s = get(); s.CurrentPhaseID != model.PhaseDiscuss || s.PrevPhaseID != model.PhaseDev || s.PhaseChangedAt.Equal(first) {
		t.Fatalf("旧 id 应先规范化再比较：%+v", s)
	}
	// 第一次就设成非默认阶段：算一次切换，之前的阶段是默认阶段。
	if err := st.SetWorkflowPhase(ctx, "wf-2", model.PhasePlan, false); err != nil {
		t.Fatal(err)
	}
	s2, _ := st.GetWorkflowPhase(ctx, "wf-2")
	if s2.PhaseChangedAt == nil || s2.PrevPhaseID != model.DefaultPhaseID {
		t.Fatalf("新记录第一次就设成别的阶段也是切换：%+v", s2)
	}
}

func TestCapsuleTrackerPersistence(t *testing.T) {
	old := capsuleFlushDelay
	capsuleFlushDelay = 20 * time.Millisecond
	t.Cleanup(func() { capsuleFlushDelay = old })

	path := filepath.Join(t.TempDir(), "rm.db")
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()

	tr := st.CapsuleTracker()
	if tr2 := st.CapsuleTracker(); tr2 != tr {
		t.Fatal("同一个库应返回同一个 Tracker")
	}
	if tr.Len() != 0 {
		t.Fatalf("新库应是空状态：%d", tr.Len())
	}

	tr.MarkAgent("wf-a", now)
	tr.Snooze("wf-b", now.Add(2*time.Hour), now)
	// 防抖落盘：短时间内（远小于 3 秒的生产值）应当写进 system_settings。
	deadline := time.Now().Add(3 * time.Second)
	var rec model.SystemSetting
	for {
		if err := st.db.WithContext(ctx).Where("key = ?", CapsuleStateKey).First(&rec).Error; err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("防抖落盘没有发生")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var saved map[string]capsule.State
	if err := json.Unmarshal([]byte(rec.Value), &saved); err != nil {
		t.Fatalf("落盘内容不是合法 JSON：%v\n%s", err, rec.Value)
	}
	if len(saved) != 2 || saved["wf-a"].AgentAt.IsZero() || saved["wf-b"].SnoozeUntil.IsZero() {
		t.Fatalf("落盘内容不对：%s", rec.Value)
	}
	if tr.Dirty() {
		t.Fatal("落盘之后不该再脏")
	}

	// 关库前还没落盘的改动要写出去：改完立刻关（防抖时间还没到）。
	tr.MarkNtfy("wf-c", now)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// 重新打开：三条状态都在，且是同样的内容。
	st2, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	tr2 := st2.CapsuleTracker()
	if tr2.Len() != 3 {
		t.Fatalf("重启后应装回 3 条状态：%d", tr2.Len())
	}
	if got := tr2.Get("wf-b").SnoozeUntil; got.Sub(now.Add(2*time.Hour)).Abs() > time.Second {
		t.Fatalf("稍后提醒没原样装回：%v", got)
	}
	if tr2.Get("wf-c").NtfyAt.IsZero() {
		t.Fatal("关库前的改动没落盘")
	}
	if tr2.Dirty() {
		t.Fatal("装载不该把状态标脏")
	}
}

func TestCapsuleTrackerCorruptedStateStartsEmpty(t *testing.T) {
	st := newMemStore(t)
	if err := st.db.Save(&model.SystemSetting{Key: CapsuleStateKey, Value: "{不是 JSON", UpdatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if tr := st.CapsuleTracker(); tr.Len() != 0 {
		t.Fatalf("坏存档应按空状态开始：%d", tr.Len())
	}
	// 之后照常工作。
	st.CapsuleTracker().MarkAgent("wf", time.Now())
	if st.CapsuleTracker().Get("wf").AgentAt.IsZero() {
		t.Fatal("装载失败后 Tracker 应照常可用")
	}
}

func TestCapsuleFlushAfterCloseIsHarmless(t *testing.T) {
	old := capsuleFlushDelay
	capsuleFlushDelay = 10 * time.Millisecond
	t.Cleanup(func() { capsuleFlushDelay = old })

	st, err := New(filepath.Join(t.TempDir(), "rm.db"))
	if err != nil {
		t.Fatal(err)
	}
	tr := st.CapsuleTracker()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// 库已关闭：之后的改动不再安排落盘，也不会因为写已关闭的库而出错或 panic。
	tr.MarkAgent("wf", time.Now())
	time.Sleep(60 * time.Millisecond)
}

func TestActiveWorkflowIDs(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	capSession(t, st, "a1", "wf-old", "", "", capBase.Add(-72*time.Hour))
	capSession(t, st, "b1", "wf-mid", "", "", capBase.Add(-5*time.Hour))
	capSession(t, st, "b2", "wf-mid", model.FeedbackKindNotice, "", capBase.Add(-4*time.Hour))
	capSession(t, st, "c1", "wf-new", "", "", capBase.Add(-time.Hour))
	capSession(t, st, "d1", "wf-arch", "", "", capBase.Add(-30*time.Minute))
	if err := st.db.Model(&model.FeedbackSession{}).Where("id = ?", "d1").Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}

	got, err := st.ActiveWorkflowIDs(ctx, capBase.Add(-24*time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "wf-new" || got[1] != "wf-mid" {
		t.Fatalf("应只有最近 24 小时有会话、未归档的两个工作流，最近的在前：%v", got)
	}
	if got, _ = st.ActiveWorkflowIDs(ctx, capBase.Add(-24*time.Hour), 1); len(got) != 1 || got[0] != "wf-new" {
		t.Fatalf("limit 应生效：%v", got)
	}
	if got, _ = st.ActiveWorkflowIDs(ctx, capBase.Add(-100*time.Hour), 10); len(got) != 3 {
		t.Fatalf("窗口放大后应包含 wf-old：%v", got)
	}
	if got, _ = st.ActiveWorkflowIDs(ctx, capBase.Add(time.Hour), 10); len(got) != 0 {
		t.Fatalf("窗口之后没有活动：%v", got)
	}
}

// 窗口起点本身算在窗口里；没有工作流编号的会话（不属于任何工作流）不出现在候选里。
func TestActiveWorkflowIDsBoundaryAndBlankWorkflow(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	since := capBase.Add(-24 * time.Hour)
	capSession(t, st, "edge", "wf-edge", "", "", since)
	capSession(t, st, "blank", "", "", "", capBase.Add(-time.Hour))
	got, err := st.ActiveWorkflowIDs(ctx, since, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "wf-edge" {
		t.Fatalf("恰好在窗口起点的会话应算在内、空工作流编号不该出现：%v", got)
	}
}

// limit 非正或超过 500 时按默认的 200 封顶（候选再多也不会把一次扫描拖成全库扫描）。
func TestActiveWorkflowIDsLimitClamp(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	for i := 0; i < 210; i++ {
		capSession(t, st, fmt.Sprintf("s%03d", i), fmt.Sprintf("wf-%03d", i), "", "", capBase.Add(-time.Duration(i)*time.Minute))
	}
	for _, limit := range []int{0, -3, 501, 100000} {
		got, err := st.ActiveWorkflowIDs(ctx, capBase.Add(-24*time.Hour), limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 200 {
			t.Fatalf("limit=%d 应按默认 200 封顶：%d", limit, len(got))
		}
	}
	got, err := st.ActiveWorkflowIDs(ctx, capBase.Add(-24*time.Hour), 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 210 {
		t.Fatalf("500 以内的 limit 照给：%d", len(got))
	}
}

// ---- #404：主会话 ↔ 分支互发的消息与 Agent 动静要算进「有活动」 ----

// capBranchPair 建一对主会话 / 分支（各有一行很早以前的汇报，好让关系能建起来），返回两个工作流编号。
func capBranchPair(t *testing.T, st *Store) (string, string) {
	t.Helper()
	mainWF, branchWF := "wf-cap-main", "wf-cap-branch"
	capSession(t, st, "m0", mainWF, "", "", capBase.Add(-48*time.Hour))
	capSession(t, st, "b0", branchWF, "", "", capBase.Add(-48*time.Hour))
	mustLink(t, st, mainWF, branchWF, "human")
	return mainWF, branchWF
}

// capSay 往 to 的收件箱写一条 from 发出的分支消息（与 BranchSay 写的是同一种行），时间可控。
func capSay(t *testing.T, st *Store, from, to, actorKind string, at time.Time) *model.QueuedFeedback {
	t.Helper()
	row, err := st.queueBranchRow(context.Background(), to, "消息 "+at.Format("15:04:05"), from, model.MsgActor{Kind: actorKind, Workflow: from}, at)
	if err != nil {
		t.Fatalf("写分支消息失败：%v", err)
	}
	return row
}

// capAgent 直接写一行 Agent 会话，last 是最近一次 hook / MCP 动静。
func capAgent(t *testing.T, st *Store, wf, conv string, last time.Time) {
	t.Helper()
	row := &model.AgentSession{IdentityID: 1, ConversationID: conv, WorkflowID: wf, StartedAt: last.Add(-time.Hour), LastEventAt: last, State: "working", CreatedAt: last, UpdatedAt: last}
	if err := st.db.Create(row).Error; err != nil {
		t.Fatalf("写 Agent 会话失败：%v", err)
	}
}

// 本工作流自己发出的主分消息按「轮」计入；收到的不算；保存之前（含同一时刻）的不算。
func TestCapsuleFactsCountsOwnBranchMessages(t *testing.T) {
	st := newMemStore(t)
	mainWF, branchWF := capBranchPair(t, st)
	capCheckpoint(t, st, mainWF, "", capBase)
	capCheckpoint(t, st, branchWF, "", capBase)

	capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase.Add(-time.Minute)) // 保存之前
	capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase)                   // 与保存同一时刻：不算「之后」
	for i := 1; i <= 3; i++ {
		capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase.Add(time.Duration(i)*time.Minute)) // 分支 → 主会话 ×3
	}
	for i := 1; i <= 2; i++ {
		capSay(t, st, mainWF, branchWF, model.ActorKindMain, capBase.Add(time.Duration(i)*10*time.Minute)) // 主会话 → 分支 ×2
	}

	fb := capFacts(t, st, branchWF)
	if fb.BranchTurns != 3 || fb.TurnsSince != 3 {
		t.Fatalf("分支应只数自己发出的 3 条（不数收到的 2 条）：%+v", fb)
	}
	fm := capFacts(t, st, mainWF)
	if fm.BranchTurns != 2 || fm.TurnsSince != 2 {
		t.Fatalf("主会话应只数自己发出的 2 条（不数收到的 3 条）：%+v", fm)
	}
	// 没有关系的第三方一条都不沾。
	capSession(t, st, "x0", "wf-cap-other", "", "", capBase.Add(-time.Hour))
	capCheckpoint(t, st, "wf-cap-other", "", capBase)
	if fo := capFacts(t, st, "wf-cap-other"); fo.BranchTurns != 0 || fo.TurnsSince != 0 {
		t.Fatalf("没有主分关系的工作流不该有主分消息：%+v", fo)
	}
}

// branchPartners 只返回「对端」：每行关系两边的编号都会被看一遍，所以自己必须被挡掉；两边的关系都找、
// 没有关系的第三方不沾（变异 M11「对端里包含自己」存活后补：现实里没有「发给自己、又由自己发出」的消息，
// 只靠计数测不出这道守卫，所以直接钉住这个辅助函数的约定）。
func TestCapsuleBranchPartnersContract(t *testing.T) {
	st := newMemStore(t)
	mainWF, branchWF := capBranchPair(t, st)
	capSession(t, st, "b1", "wf-cap-branch-2", "", "", capBase.Add(-48*time.Hour))
	mustLink(t, st, mainWF, "wf-cap-branch-2", "human")
	capSession(t, st, "x0", "wf-cap-other", "", "", capBase.Add(-48*time.Hour))

	asSet := func(ids []string) map[string]bool {
		m := make(map[string]bool, len(ids))
		for _, id := range ids {
			if m[id] {
				t.Fatalf("对端列表里有重复编号 %s：%v", id, ids)
			}
			m[id] = true
		}
		return m
	}

	got, err := st.branchPartners(context.Background(), mainWF)
	if err != nil {
		t.Fatal(err)
	}
	m := asSet(got)
	if len(m) != 2 || !m[branchWF] || !m["wf-cap-branch-2"] || m[mainWF] {
		t.Fatalf("主会话的对端应正好是两个分支、不含自己：%v", got)
	}

	got, err = st.branchPartners(context.Background(), branchWF)
	if err != nil {
		t.Fatal(err)
	}
	if m = asSet(got); len(m) != 1 || !m[mainWF] || m[branchWF] {
		t.Fatalf("分支的对端应正好是主会话、不含自己：%v", got)
	}

	got, err = st.branchPartners(context.Background(), "wf-cap-other")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("没有关系的工作流没有对端：%v", got)
	}
}

// 汇报与主分消息相加；撤回的、路由请示的那一行、用户发言的抄送、别人发的都不算；关系结束之后之前发的照样算。
func TestCapsuleFactsBranchMessagesExclusionsAndSum(t *testing.T) {
	st := newMemStore(t)
	mainWF, branchWF := capBranchPair(t, st)
	capCheckpoint(t, st, branchWF, "", capBase)
	capSession(t, st, "rep1", branchWF, "", "", capBase.Add(time.Minute)) // 一轮汇报
	capSession(t, st, "rep2", branchWF, model.FeedbackKindNotice, "", capBase.Add(2*time.Minute))

	good := capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase.Add(3*time.Minute)) // 算
	revoked := capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase.Add(4*time.Minute))
	if err := st.db.Model(&model.QueuedFeedback{}).Where("id = ?", revoked.ID).Update("status", "revoked").Error; err != nil {
		t.Fatal(err)
	}
	routed := capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase.Add(5*time.Minute))
	if err := st.db.Model(&model.QueuedFeedback{}).Where("id = ?", routed.ID).Update("origin_ref", "c:Q7").Error; err != nil {
		t.Fatal(err)
	}
	capSay(t, st, branchWF, mainWF, model.ActorKindHuman, capBase.Add(6*time.Minute))           // 用户在分支里的发言抄送给主会话：是用户说的，不是智能体的一轮
	capSay(t, st, "wf-cap-stranger", mainWF, model.ActorKindBranch, capBase.Add(7*time.Minute)) // 别的工作流发给主会话的：不是分支自己的

	f := capFacts(t, st, branchWF)
	if f.BranchTurns != 1 || f.TurnsSince != 3 {
		t.Fatalf("2 轮汇报 + 1 条有效主分消息 = 3 轮（撤回 / 路由请示 / 用户抄送 / 别人发的都不算）：%+v（有效那条 id=%d）", f, good.ID)
	}

	// 关系结束之后，结束之前发的消息仍在基线之后：照样算。
	if _, err := st.CloseBranch(context.Background(), branchWF, "human"); err != nil {
		t.Fatalf("CloseBranch：%v", err)
	}
	if f = capFacts(t, st, branchWF); f.BranchTurns != 1 || f.TurnsSince != 3 {
		t.Fatalf("已结束的关系里、保存之后发的消息仍算：%+v", f)
	}
}

// 没有胶囊：起点是最早一次汇报，与它同一时刻的消息也算（含起点，与汇报同口径）。
func TestCapsuleFactsNoCapsuleBranchMessagesFromFirstActivity(t *testing.T) {
	st := newMemStore(t)
	mainWF, branchWF := capBranchPair(t, st)
	// 把分支唯一的一行汇报挪到 capBase：它就是最早一次汇报。
	if err := st.db.Model(&model.FeedbackSession{}).Where("id = ?", "b0").Updates(map[string]any{"created_at": capBase, "updated_at": capBase}).Error; err != nil {
		t.Fatal(err)
	}
	capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase.Add(-time.Second)) // 起点之前：不算
	capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase)                   // 与起点同一时刻：算
	capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase.Add(time.Minute))  // 算

	f := capFacts(t, st, branchWF)
	if f.HasCapsule || f.BranchTurns != 2 || f.TurnsSince != 3 {
		t.Fatalf("没有胶囊：1 轮汇报（含起点自己）+ 2 条主分消息 = 3 轮：%+v", f)
	}
}

// Agent 动静：有胶囊时要晚于「保存 + 沉淀时间」（严格大于）；没有胶囊时从最早一次汇报起（含）；别的工作流的动静不算。
func TestCapsuleFactsAgentActive(t *testing.T) {
	st := newMemStore(t)
	const wf = "wf-cap-agent"
	capSession(t, st, "a0", wf, "", "", capBase.Add(-time.Hour))
	capCheckpoint(t, st, wf, "", capBase)

	capAgent(t, st, "wf-cap-other-agent", "c-other", capBase.Add(2*time.Hour)) // 别人的动静
	if f := capFacts(t, st, wf); f.AgentActive {
		t.Fatalf("别的工作流的 Agent 动静不该算：%+v", f)
	}
	capAgent(t, st, wf, "c1", capBase.Add(5*time.Minute)) // 保存之后不到沉淀时间：保存动作自己的动静
	if f := capFacts(t, st, wf); f.AgentActive {
		t.Fatalf("保存之后 5 分钟内的动静属于保存动作自己：%+v", f)
	}
	if err := st.db.Model(&model.AgentSession{}).Where("conversation_id = ?", "c1").Update("last_event_at", capBase.Add(capsule.EventSettle)).Error; err != nil {
		t.Fatal(err)
	}
	if f := capFacts(t, st, wf); f.AgentActive {
		t.Fatalf("恰好等于沉淀时间不算（严格晚于）：%+v", f)
	}
	if err := st.db.Model(&model.AgentSession{}).Where("conversation_id = ?", "c1").Update("last_event_at", capBase.Add(capsule.EventSettle+time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if f := capFacts(t, st, wf); !f.AgentActive || f.TurnsSince != 0 {
		t.Fatalf("沉淀时间之后仍有动静：有活动，但一轮汇报都没有：%+v", f)
	}

	// 没有胶囊：从最早一次汇报起（含）。
	const wf2 = "wf-cap-agent-nocap"
	capSession(t, st, "n0", wf2, "", "", capBase)
	capAgent(t, st, wf2, "c2", capBase.Add(-time.Second))
	if f := capFacts(t, st, wf2); f.AgentActive {
		t.Fatalf("最早汇报之前的动静不算：%+v", f)
	}
	capAgent(t, st, wf2, "c3", capBase)
	if f := capFacts(t, st, wf2); !f.AgentActive {
		t.Fatalf("与最早汇报同一时刻的动静算（含起点）：%+v", f)
	}
}

// 候选：近期没有汇报、只有 Agent 动静的会话也要列出来（排在有汇报的后面）；不存在的、已归档的、窗口外的、重复的都不要。
func TestActiveWorkflowIDsIncludesAgentOnlyActive(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	since := capBase.Add(-24 * time.Hour)
	capSession(t, st, "r1", "wf-reported", "", "", capBase.Add(-time.Hour))
	capAgent(t, st, "wf-reported", "c-rep", capBase.Add(-10*time.Minute)) // 有汇报又有动静：只出现一次

	capSession(t, st, "w1", "wf-worker", "", "", capBase.Add(-30*24*time.Hour)) // 很久以前汇报过，窗口里没有汇报
	capAgent(t, st, "wf-worker", "c-w", capBase.Add(-5*time.Minute))
	capSession(t, st, "w2", "wf-worker2", "", "", capBase.Add(-30*24*time.Hour))
	capAgent(t, st, "wf-worker2", "c-w2", capBase.Add(-20*time.Minute))

	capAgent(t, st, "wf-ghost", "c-g", capBase.Add(-time.Minute)) // 一行会话都没有（回收站里删光了）：不存在
	capSession(t, st, "z1", "wf-archived", "", "", capBase.Add(-30*24*time.Hour))
	if err := st.db.Model(&model.FeedbackSession{}).Where("id = ?", "z1").Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}
	capAgent(t, st, "wf-archived", "c-a", capBase.Add(-time.Minute)) // 已归档
	capSession(t, st, "o1", "wf-stale", "", "", capBase.Add(-30*24*time.Hour))
	capAgent(t, st, "wf-stale", "c-s", since.Add(-time.Minute)) // 动静在窗口之外

	got, err := st.ActiveWorkflowIDs(ctx, since, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"wf-reported", "wf-worker", "wf-worker2"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("有汇报的在前，其后是只有动静的（最近的在前）：%v，想要 %v", got, want)
	}
	if got, _ = st.ActiveWorkflowIDs(ctx, since, 2); fmt.Sprint(got) != fmt.Sprint([]string{"wf-reported", "wf-worker"}) {
		t.Fatalf("limit 对合并后的整体生效：%v", got)
	}
	if got, _ = st.ActiveWorkflowIDs(ctx, since, 1); fmt.Sprint(got) != fmt.Sprint([]string{"wf-reported"}) {
		t.Fatalf("limit=1：%v", got)
	}
}

// 生产上看到的样子（#20990）：分支保存胶囊 7 小时后，期间没有一轮汇报，却发了十几条主分消息、Agent 一直在干活——
// 原来是「无新进展」，现在应当按间隔与轮数到点。
func TestCapsuleBranchWorkerIsNotIdle(t *testing.T) {
	st := newMemStore(t)
	mainWF, branchWF := capBranchPair(t, st)
	capCheckpoint(t, st, branchWF, "", capBase)
	for i := 1; i <= 12; i++ {
		capSay(t, st, branchWF, mainWF, model.ActorKindBranch, capBase.Add(time.Duration(i)*20*time.Minute))
	}
	capAgent(t, st, branchWF, "c-run", capBase.Add(7*time.Hour-time.Minute))

	now := capBase.Add(7 * time.Hour)
	f := capFacts(t, st, branchWF)
	if f.TurnsSince != 12 || f.BranchTurns != 12 || !f.AgentActive {
		t.Fatalf("事实应是 12 条主分消息 + Agent 仍在干活：%+v", f)
	}
	d := capsule.Decide(capsule.Defaults(), f, capsule.State{}, now)
	if d.Status != capsule.StatusDue {
		t.Fatalf("不该再是 idle：%+v", d)
	}
	rules := map[string]bool{}
	for _, r := range d.Reasons {
		rules[r.Rule] = true
	}
	if !rules[capsule.RuleInterval] || !rules[capsule.RuleTurns] {
		t.Fatalf("间隔与轮数都应触发：%+v", d.Reasons)
	}
	// 对照：同样的事实去掉主分消息与 Agent 动静，就是原来的 idle——证明这两路信号确实是变化的来源。
	bare := f
	bare.TurnsSince, bare.BranchTurns, bare.AgentActive = 0, 0, false
	if d := capsule.Decide(capsule.Defaults(), bare, capsule.State{}, now); d.Status != capsule.StatusIdle {
		t.Fatalf("对照组应是 idle：%+v", d)
	}
}
