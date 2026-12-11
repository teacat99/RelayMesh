package model

import (
	"testing"
	"time"
)

func TestParseWorkBlockerRef(t *testing.T) {
	cases := []struct {
		in   string
		want string // 规范写法；空串 = 不认
	}{
		{"#12", "#12"},
		{"12", "#12"},
		{" 12 ", "#12"},
		{"Q23", "Q23"},
		{"q23", "Q23"},
		{"#1", "#1"},
		{"007", "#7"},
		{"", ""},
		{"#", ""},
		{"Q", ""},
		{"#0", ""},
		{"0", ""},
		{"-3", ""},
		{"+3", ""},
		{"#1.5", ""},
		{"#12a", ""},
		{"T12", ""},
		{"##12", ""},
		{"Q#12", ""},
		{"#1234567890", ""}, // 超过 9 位：宁可拒绝也不溢出
		{"commit:abc1234", ""},
	}
	for _, c := range cases {
		ref, ok := ParseWorkBlockerRef(c.in)
		if c.want == "" {
			if ok {
				t.Errorf("ParseWorkBlockerRef(%q) = %v，应当不认", c.in, ref)
			}
			continue
		}
		if !ok || ref.String() != c.want {
			t.Errorf("ParseWorkBlockerRef(%q) = (%v, %v)，想要 %s", c.in, ref, ok, c.want)
		}
	}
}

func TestApplySchedule(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }

	t.Run("没设计划字段：全空、不是 Ready", func(t *testing.T) {
		w := &WorkItem{State: WorkStateTodo}
		w.ApplySchedule(now, nil)
		if w.DueState != "" || w.DueInSec != nil || w.Waiting || w.BlockedOn != nil || w.Ready {
			t.Fatalf("没设计划字段却有派生值：%+v", w)
		}
		if w.HasSchedule() {
			t.Fatal("HasSchedule 应为 false")
		}
	})

	t.Run("截止：逾期 / 临近 / 还早", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			due   time.Duration
			state string
		}{
			{"过了一秒", -time.Second, WorkDueOverdue},
			{"过了三天", -72 * time.Hour, WorkDueOverdue},
			{"刚好此刻", 0, WorkDueSoon},
			{"23 小时后", 23 * time.Hour, WorkDueSoon},
			{"刚好 24 小时", WorkDueSoonWindow, WorkDueSoon},
			{"24 小时零一秒", WorkDueSoonWindow + time.Second, ""},
			{"一周后", 7 * 24 * time.Hour, ""},
		} {
			w := &WorkItem{State: WorkStateDoing, DueAt: at(c.due)}
			w.ApplySchedule(now, nil)
			if w.DueState != c.state {
				t.Errorf("%s：DueState=%q，想要 %q", c.name, w.DueState, c.state)
			}
			if w.DueInSec == nil || *w.DueInSec != int64(c.due/time.Second) {
				t.Errorf("%s：DueInSec=%v，想要 %d", c.name, w.DueInSec, int64(c.due/time.Second))
			}
		}
	})

	t.Run("不早于：没到点是 Waiting，到点（含刚好）不是", func(t *testing.T) {
		w := &WorkItem{State: WorkStateTodo, NotBefore: at(time.Hour)}
		w.ApplySchedule(now, nil)
		if !w.Waiting || w.Ready {
			t.Fatalf("没到点：Waiting=%v Ready=%v", w.Waiting, w.Ready)
		}
		w = &WorkItem{State: WorkStateTodo, NotBefore: at(0)}
		w.ApplySchedule(now, nil)
		if w.Waiting || !w.Ready {
			t.Fatalf("刚好到点：Waiting=%v Ready=%v", w.Waiting, w.Ready)
		}
		w = &WorkItem{State: WorkStateTodo, NotBefore: at(-time.Hour)}
		w.ApplySchedule(now, nil)
		if w.Waiting || !w.Ready {
			t.Fatalf("已过点：Waiting=%v Ready=%v", w.Waiting, w.Ready)
		}
	})

	t.Run("前置：有未满足的是被阻塞，全满足且待办才是 Ready", func(t *testing.T) {
		w := &WorkItem{State: WorkStateTodo, BlockedBy: StringArray{"#12", "Q23"}}
		w.ApplySchedule(now, []string{"Q23"})
		if len(w.BlockedOn) != 1 || w.BlockedOn[0] != "Q23" || w.Ready {
			t.Fatalf("还有一个没满足：BlockedOn=%v Ready=%v", w.BlockedOn, w.Ready)
		}
		w.ApplySchedule(now, nil)
		if w.BlockedOn != nil || !w.Ready {
			t.Fatalf("全满足：BlockedOn=%v Ready=%v", w.BlockedOn, w.Ready)
		}
		// unmet 切片不被派生字段引用：调用方之后改它不影响任务。
		un := []string{"#12"}
		w.ApplySchedule(now, un)
		un[0] = "#99"
		if w.BlockedOn[0] != "#12" {
			t.Fatalf("BlockedOn 与入参共用了底层数组：%v", w.BlockedOn)
		}
	})

	t.Run("Ready 只给待办：进行中 / 评审 / 验证中即使条件都满足也不是", func(t *testing.T) {
		for _, st := range []string{WorkStateDoing, WorkStateUserReview, WorkStateReview} {
			w := &WorkItem{State: st, BlockedBy: StringArray{"#1"}}
			w.ApplySchedule(now, nil)
			if w.Ready {
				t.Errorf("状态 %s 不该是 Ready", st)
			}
		}
	})

	t.Run("等的条件没到齐：Waiting 与 BlockedOn 同时成立时都不 Ready", func(t *testing.T) {
		w := &WorkItem{State: WorkStateTodo, NotBefore: at(time.Hour), BlockedBy: StringArray{"#1"}}
		w.ApplySchedule(now, []string{"#1"})
		if !w.Waiting || len(w.BlockedOn) != 1 || w.Ready {
			t.Fatalf("Waiting=%v BlockedOn=%v Ready=%v", w.Waiting, w.BlockedOn, w.Ready)
		}
		// 只有前置满足、时间没到：仍不 Ready。
		w.ApplySchedule(now, nil)
		if !w.Waiting || w.Ready {
			t.Fatalf("时间没到：Waiting=%v Ready=%v", w.Waiting, w.Ready)
		}
	})

	t.Run("已关闭的任务：派生字段全清，旧值不残留", func(t *testing.T) {
		for _, st := range []string{WorkStateDone, WorkStateShelved} {
			w := &WorkItem{
				State: st, DueAt: at(-time.Hour), NotBefore: at(time.Hour), BlockedBy: StringArray{"#1"},
				DueState: WorkDueOverdue, Waiting: true, BlockedOn: []string{"#1"}, Ready: true,
			}
			secs := int64(5)
			w.DueInSec = &secs
			w.ApplySchedule(now, []string{"#1"})
			if w.DueState != "" || w.DueInSec != nil || w.Waiting || w.BlockedOn != nil || w.Ready {
				t.Errorf("状态 %s 应当全清：%+v", st, w)
			}
			if !w.HasSchedule() {
				t.Errorf("状态 %s：计划字段本身仍应保留", st)
			}
		}
	})
}
