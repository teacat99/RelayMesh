package model

import (
	"slices"
	"testing"
	"time"
)

func TestSplitModulePath(t *testing.T) {
	cases := map[string][]string{
		"终端":          {"终端"},
		" 终端 / 历史日志 ": {"终端", "历史日志"},
		"终端>历史日志":     {"终端", "历史日志"},
		"终端＞历史日志":     {"终端", "历史日志"},
		"终端／历史日志":     {"终端", "历史日志"},
		"终端›历史日志":     {"终端", "历史日志"},
		"终端→历史日志":     {"终端", "历史日志"},
		"/终端//历史日志/":  {"终端", "历史日志"},
		"":            {},
		" / ":         {},
	}
	for in, want := range cases {
		if got := SplitModulePath(in); !slices.Equal(got, want) {
			t.Errorf("SplitModulePath(%q) = %v，期望 %v", in, got, want)
		}
	}
}

func TestEffectivePercent(t *testing.T) {
	p := func(v int) *int { return &v }
	cases := []struct {
		name        string
		state       string
		percent     *int
		total, done int
		want        int
		from        string
	}{
		{"待办默认 0", WorkStateTodo, nil, 0, 0, 0, "state"},
		{"进行中默认 50", WorkStateDoing, nil, 0, 0, 50, "state"},
		{"验证中默认 90", WorkStateReview, nil, 0, 0, 90, "state"},
		{"搁置默认 0", WorkStateShelved, nil, 0, 0, 0, "state"},
		{"评审默认 0（球在用户手里，进度还没动）", WorkStateUserReview, nil, 0, 0, 0, "state"},
		{"评审也可以有显式进度", WorkStateUserReview, p(40), 0, 0, 40, "explicit"},
		{"显式值优先于状态", WorkStateDoing, p(20), 0, 0, 20, "explicit"},
		{"显式 0 也算显式", WorkStateDoing, p(0), 0, 0, 0, "explicit"},
		{"显式值越界被夹到范围内", WorkStateDoing, p(250), 0, 0, 100, "explicit"},
		{"显式负值被夹到 0", WorkStateDoing, p(-5), 0, 0, 0, "explicit"},
		{"已完成恒为 100", WorkStateDone, p(10), 0, 0, 100, "state"},
		{"子任务比例", WorkStateDoing, nil, 4, 1, 25, "children"},
		{"子任务比例四舍五入", WorkStateTodo, nil, 3, 2, 67, "children"},
		{"显式值优先于子任务", WorkStateDoing, p(80), 4, 1, 80, "explicit"},
		{"已完成优先于子任务", WorkStateDone, nil, 4, 1, 100, "state"},
	}
	for _, c := range cases {
		got, from := EffectivePercent(c.state, c.percent, c.total, c.done)
		if got != c.want || from != c.from {
			t.Errorf("%s: 得到 %d/%s，期望 %d/%s", c.name, got, from, c.want, c.from)
		}
	}
}

func TestWorkModuleStatsOpen(t *testing.T) {
	s := WorkModuleStats{Todo: 2, Doing: 1, Review: 3, Done: 5, Shelved: 4}
	if s.Open() != 6 {
		t.Fatalf("Open() = %d，期望 6（待办 + 进行中 + 验证中）", s.Open())
	}
	// 评审是活跃任务（#325）：算未结束，模块的「未结束」与进度都要把它算进去，它不会像暂缓那样从统计里消失
	s.UserReview = 4
	if s.Open() != 10 {
		t.Fatalf("Open() = %d，期望 10（待办 + 评审 + 进行中 + 验证中）", s.Open())
	}
}

// 评审（#325）：状态顺序、别名、与暂缓的分工。
func TestUserReviewWorkState(t *testing.T) {
	want := []string{WorkStateTodo, WorkStateUserReview, WorkStateDoing, WorkStateReview, WorkStateDone, WorkStateShelved, WorkStateAbandoned}
	if len(WorkStates) != len(want) {
		t.Fatalf("WorkStates = %v，期望 %v", WorkStates, want)
	}
	for i := range want {
		if WorkStates[i] != want[i] {
			t.Fatalf("WorkStates[%d] = %q，期望 %q（待办 → 评审 → 进行中 → 验证中 → 已完成，暂缓、废弃在最后）", i, WorkStates[i], want[i])
		}
	}
	for _, in := range []string{"user_review", "评审", "评审中", "待评审", "待拍板", "等你", " 等用户 ", "Pending_Review", "AWAITING_REVIEW"} {
		if got := NormalizeWorkState(in); got != WorkStateUserReview {
			t.Errorf("NormalizeWorkState(%q) = %q，期望 %q", in, got, WorkStateUserReview)
		}
	}
	// 验证中仍是智能体自己的验证，别名不能被评审吞掉
	for _, in := range []string{"review", "验证中", "待确认", "待验收"} {
		if got := NormalizeWorkState(in); got != WorkStateReview {
			t.Errorf("NormalizeWorkState(%q) = %q，期望仍是 %q", in, got, WorkStateReview)
		}
	}
	// 废弃（#424）是另一个终点，别名不能与暂缓 / 完成混淆
	for _, in := range []string{"abandoned", "已废弃", "废弃", "取消", " Cancelled ", "WONTFIX"} {
		if got := NormalizeWorkState(in); got != WorkStateAbandoned {
			t.Errorf("NormalizeWorkState(%q) = %q，期望 %q", in, got, WorkStateAbandoned)
		}
	}
	for _, in := range []string{"shelved", "暂缓", "已搁置"} {
		if got := NormalizeWorkState(in); got != WorkStateShelved {
			t.Errorf("NormalizeWorkState(%q) = %q，期望仍是 %q", in, got, WorkStateShelved)
		}
	}
	// 评审不是「已结束」：它是活跃任务；暂缓、已完成与已废弃才是
	for state, closed := range map[string]bool{WorkStateTodo: false, WorkStateUserReview: false, WorkStateDoing: false, WorkStateReview: false, WorkStateDone: true, WorkStateShelved: true, WorkStateAbandoned: true} {
		if IsClosedWorkState(state) != closed {
			t.Errorf("IsClosedWorkState(%q) = %v，期望 %v", state, !closed, closed)
		}
	}
	// 「停靠」= 评审或暂缓：收尾门放它们走（不挡收尾），也是缘由软提醒的范围
	for state, parked := range map[string]bool{WorkStateTodo: false, WorkStateUserReview: true, WorkStateDoing: false, WorkStateReview: false, WorkStateDone: false, WorkStateShelved: true, WorkStateAbandoned: false} {
		if IsParkedWorkState(state) != parked {
			t.Errorf("IsParkedWorkState(%q) = %v，期望 %v", state, !parked, parked)
		}
	}
}

// 暂缓必须写明怎么回来（#424）：前置、「不早于」、文字恢复条件任一项即可；全空（或只有空白）就是没有回来的路。
func TestHasResumePath(t *testing.T) {
	at := time.Now()
	cases := []struct {
		name string
		item WorkItem
		want bool
	}{
		{"什么都没写", WorkItem{}, false},
		{"恢复条件只有空白", WorkItem{ResumeWhen: " \t\n"}, false},
		{"空前置列表", WorkItem{BlockedBy: StringArray{}}, false},
		{"文字恢复条件", WorkItem{ResumeWhen: "有 Mac 环境"}, true},
		{"前置", WorkItem{BlockedBy: StringArray{"#12"}}, true},
		{"不早于", WorkItem{NotBefore: &at}, true},
		{"只有截止不算回来的路", WorkItem{DueAt: &at}, false},
	}
	for _, c := range cases {
		if got := c.item.HasResumePath(); got != c.want {
			t.Errorf("%s: HasResumePath() = %v，期望 %v", c.name, got, c.want)
		}
	}
}
