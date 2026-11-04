package model

import (
	"strings"
	"testing"
)

// #264 I-3：Agent 自己建分支时开放范围只能收窄，ExceedsCeiling 是这条规则的判定。
func TestBranchExpose_ExceedsCeiling(t *testing.T) {
	collab, _ := BranchExposePreset(ExposePresetCollab)
	visible, _ := BranchExposePreset(ExposePresetVisible)
	managed, _ := BranchExposePreset(ExposePresetManaged)

	cases := []struct {
		name string
		want BranchExpose
		over []string // 期望被点名的项（子串）；空 = 不超出
	}{
		{"与上限相同", collab, nil},
		{"仅可见比协作窄", visible, nil},
		{"托管比协作宽：params 与 launch", managed, []string{"params", "launch"}},
		{"history 更高", BranchExpose{History: ExposeHistoryFull, Decide: true, Say: true, Params: ExposeParamsResident, Tasks: ExposeTasksAssign}, nil},
		{"params 升到 resident_phase", BranchExpose{History: ExposeHistoryFull, Params: ExposeParamsResidentPhase, Tasks: ExposeTasksAssign}, []string{"params"}},
		{"launch 从关到开", BranchExpose{History: ExposeHistorySummary, Params: ExposeParamsOff, Tasks: ExposeTasksRead, Launch: true}, []string{"launch"}},
		{"全部关到最小", BranchExpose{History: ExposeHistoryOff, Params: ExposeParamsOff, Tasks: ExposeTasksRead}, nil},
		{"不认识的取值按超出处理", BranchExpose{History: "everything", Params: ExposeParamsOff, Tasks: ExposeTasksRead}, []string{"history"}},
	}
	for _, c := range cases {
		got := c.want.ExceedsCeiling(collab)
		if len(c.over) == 0 {
			if len(got) != 0 {
				t.Errorf("%s：不该超出，得到 %v", c.name, got)
			}
			continue
		}
		joined := strings.Join(got, "；")
		for _, sub := range c.over {
			if !strings.Contains(joined, sub) {
				t.Errorf("%s：应点名 %q，得到 %v", c.name, sub, got)
			}
		}
		if len(got) != len(c.over) {
			t.Errorf("%s：应恰有 %d 项超出，得到 %v", c.name, len(c.over), got)
		}
	}

	// 上限本身更窄时，协作也算超出：tasks / decide / say 都被点名
	over := collab.ExceedsCeiling(visible)
	joined := strings.Join(over, "；")
	for _, sub := range []string{"history", "decide", "say", "params", "tasks"} {
		if !strings.Contains(joined, sub) {
			t.Errorf("协作相对仅可见应点名 %q，得到 %v", sub, over)
		}
	}
}
