package archive

import (
	"fmt"
	"strings"
)

// 可以选择的内容类别（Options.Include / 清单 scope.include）。
//
// workflows（以及 README.md、manifest.json）永远在包里：其他类别的记录都引用工作流，没有它们，包就无法单独阅读。
// 它出现在取值表里，是为了让调用方可以把「只要工作流清单」明确写出来（include=["workflows"]）。
const (
	IncludeWorkflows = "workflows"
	IncludeGroups    = "groups"
	IncludeTasks     = "tasks"
	IncludeConfirms  = "confirms"
	IncludeInbox     = "inbox"
	IncludeSessions  = "sessions"
	IncludeDocs      = "docs"
)

// AllIncludes 是全部类别，按它们在包里出现的固定顺序。
var AllIncludes = []string{
	IncludeWorkflows, IncludeGroups, IncludeTasks, IncludeConfirms, IncludeInbox, IncludeSessions, IncludeDocs,
}

// NormalizeInclude 校验并规整 include 参数。
//   - 空（nil / 空切片）= 全部类别，返回 nil；
//   - 含未知类别 → ErrInvalidOptions（列出可用的取值）；
//   - 去重、按固定顺序排列，并补上总是在包里的 workflows；
//   - 规整之后等于全部类别时同样返回 nil：「全选」与「不选」导出的是同一个包，清单里也不写 scope.include，
//     所以不带 include 的旧调用方拿到的字节与以前完全相同。
func NormalizeInclude(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	want := make(map[string]bool, len(in))
	for _, raw := range in {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		known := false
		for _, k := range AllIncludes {
			if k == name {
				known = true
				break
			}
		}
		if !known {
			return nil, fmt.Errorf("%w：include 里的 %q 不是可选的类别（可选：%s）", ErrInvalidOptions, clip(raw, 40), strings.Join(AllIncludes, "、"))
		}
		want[name] = true
	}
	if len(want) == 0 {
		return nil, nil
	}
	want[IncludeWorkflows] = true
	out := make([]string, 0, len(want))
	for _, k := range AllIncludes {
		if want[k] {
			out = append(out, k)
		}
	}
	if len(out) == len(AllIncludes) {
		return nil, nil
	}
	return out, nil
}

// EffectiveInclude 返回一次导出实际包含的类别（nil = 全部，也就是 AllIncludes）。
func EffectiveInclude(normalized []string) []string {
	if len(normalized) == 0 {
		return append([]string(nil), AllIncludes...)
	}
	return append([]string(nil), normalized...)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// has 报告这次导出是否包含某个类别。
func (p *Plan) has(cat string) bool {
	if p.include == nil {
		return true
	}
	return p.include[cat]
}

// excludedNotes 是清单 excluded 字段：固定的不导出范围；部分导出时再加一行「这次没有包含的类别」，读清单的人一眼就知道缺的是什么。
func (p *Plan) excludedNotes() []string {
	out := append([]string(nil), ExcludedScope...)
	if p.includeList == nil {
		return out
	}
	var missing []string
	for _, k := range AllIncludes {
		if !p.has(k) {
			missing = append(missing, k)
		}
	}
	return append(out, "按请求只导出部分类别（scope.include）；这次没有包含："+strings.Join(missing, "、"))
}
