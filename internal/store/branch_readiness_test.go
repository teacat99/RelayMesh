package store

import (
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 就绪度里的「改常驻规则」（params，#302）：只看开放范围里「改参数」的档位够不够写常驻规则，
// 与 ApplySessionParams 判定权限用的是同一个函数（model.ParamFieldAllowed），不另写一份规则。
func TestBranchReadinessParams(t *testing.T) {
	find := func(rs []BranchReadiness) *BranchReadiness {
		for i := range rs {
			if rs[i].Key == BranchReadyParams {
				return &rs[i]
			}
		}
		return nil
	}
	for _, c := range []struct {
		level string
		ready bool
	}{
		{model.ExposeParamsOff, false},
		{model.ExposeParamsResident, true},
		{model.ExposeParamsResidentPhase, true},
		{model.ExposeParamsAll, true},
		{"", false},      // 没有这个字段（旧数据）按不可改
		{"bogus", false}, // 不认识的档位宁紧勿松
	} {
		b := &BranchBrief{}
		b.Expose.Params = c.level
		got := find(branchReadiness(b))
		if got == nil {
			t.Fatalf("档位 %q：就绪度里应总有 params 一项（它只依据开放范围，不依赖启动 / 派单数据）", c.level)
		}
		if got.Ready != c.ready {
			t.Errorf("档位 %q：ready = %v，想要 %v", c.level, got.Ready, c.ready)
		}
		if c.ready && len(got.Missing) != 0 {
			t.Errorf("档位 %q：就绪时不该有 missing: %v", c.level, got.Missing)
		}
		if !c.ready {
			if len(got.Missing) != 1 {
				t.Fatalf("档位 %q：没就绪时应只缺一件事: %v", c.level, got.Missing)
			}
			// 缺什么、谁能改、去哪里改：三样都要写出来，主会话读了就知道该请用户做什么
			for _, want := range []string{"常驻规则", "session_params", "协作", "主会话改参数", "只有用户能做"} {
				if !strings.Contains(got.Missing[0], want) {
					t.Errorf("档位 %q：缺失说明应含 %q: %s", c.level, want, got.Missing[0])
				}
			}
		}
	}

	// 前四项的顺序与键不变，params 排在最后（旧的使用方按位置取值不会错位）
	b := &BranchBrief{}
	b.Launch = &BranchLaunch{}
	b.Assign = &BranchAssign{}
	var keys []string
	for _, it := range branchReadiness(b) {
		keys = append(keys, it.Key)
	}
	if got, want := strings.Join(keys, ","), "say,decide,launch,assign,params"; got != want {
		t.Errorf("就绪度的顺序 = %s，想要 %s", got, want)
	}
}
