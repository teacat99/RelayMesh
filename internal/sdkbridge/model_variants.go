package sdkbridge

import (
	"fmt"
	"sort"
	"strings"
)

// 变体与 Max Mode（用户约束 1「必须能在关闭 Max 下启动、默认关闭」的落地）。
//
// 2026-12-05 用真实账号的公开目录核对过的事实（详见 docs/terminal-operations.md §13.2）：Max Mode 不是模型参数，
// 而是目录里每个「变体」（一组完整的参数取值）带的标记 isMaxMode。官方桥的 ListModels 给变体的 params / displayName /
// isDefault，不给 isMaxMode；公开 REST 目录（GET https://api.cursor.com/v1/models）两者都给。模型分三类：
// 有的模型一个 Max 变体也没有；有的是混合的（较小的上下文档位不是 Max，如 claude-sonnet-5-5 的 300k）；
// 有的全是 Max 变体。每个模型恰有一个默认变体，带 Max 变体的模型默认变体往往就是 Max（claude-sonnet-5-5 默认是 1M High）。
// 所以只靠 --model-param 选参数时，漏写一个参数就可能落到 Max 变体上，而「账号不能用 Max」的失败信息与 Max 看不出关系。
//
// 这里的做法：目录里有变体、且每个变体的 isMaxMode 都有可靠来源（CatalogModel.MaxKnown）时，按变体选：
//   - --max off（默认）只在非 Max 变体里选；--max on 只在 Max 变体里选；
//   - 用户显式给的参数必须能落到某个变体上：参数名、取值、组合写错都在发请求之前报错，并列出可选的档位；
//   - 没写全的参数，从符合条件的变体里挑「与默认变体最接近」的一个补齐（相同参数个数最多，并列取目录里靠前的；
//     用户没提 fast 时优先 fast=false），补齐的结果写进 notes；
//   - 没有符合条件的变体就报错，错误里说明原因和替代办法。永远不「猜」：猜错的代价是账号被拒或悄悄按 Max 计费。

// hasVariantMax：目录里有变体，且每个变体的 isMaxMode 都有可靠来源，可以按变体判断 Max。
func (m CatalogModel) hasVariantMax() bool { return m.MaxKnown && len(m.Variants) > 0 }

// hasMaxParam：目录把 Max 当成了普通参数（旧猜测的写法；真实目录里没见过，保留给将来可能的变化）。
func (m CatalogModel) hasMaxParam() bool {
	for _, p := range m.Params {
		if isMaxParam(p) {
			return true
		}
	}
	return false
}

func variantValue(v VariantDef, id string) (string, bool) {
	for _, p := range v.Params {
		if p.ID == id {
			return p.Value, true
		}
	}
	return "", false
}

func sortedParams(ps []ModelParam) []ModelParam {
	out := append([]ModelParam(nil), ps...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// paramKey 是一组参数的规范写法（按 id 排序）；两个变体的参数相同当且仅当 key 相同。
func paramKey(ps []ModelParam) string {
	parts := make([]string, 0, len(ps))
	for _, p := range sortedParams(ps) {
		parts = append(parts, p.ID+"\x1f"+p.Value)
	}
	return strings.Join(parts, "\x1e")
}

// describeParams 把一组参数写成人看的一行："context=300k reasoning_effort=max"。
func describeParams(ps []ModelParam) string {
	if len(ps) == 0 {
		return "无参数"
	}
	parts := make([]string, 0, len(ps))
	for _, p := range sortedParams(ps) {
		parts = append(parts, p.ID+"="+p.Value)
	}
	return strings.Join(parts, " ")
}

func variantName(v VariantDef) string {
	if v.DisplayName != "" {
		return v.DisplayName
	}
	return describeParams(v.Params)
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// knownParamIDs 是模型有哪些参数：参数定义里的加上变体里出现过的。
func knownParamIDs(m CatalogModel) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, p := range m.Params {
		add(p.ID)
	}
	for _, v := range m.Variants {
		for _, p := range v.Params {
			add(p.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// valuesOf 是某个参数在变体里出现过的取值（按首次出现的顺序，去重）。
func valuesOf(m CatalogModel, id string) []string {
	var out []string
	for _, v := range m.Variants {
		if val, ok := variantValue(v, id); ok && !containsStr(out, val) {
			out = append(out, val)
		}
	}
	return out
}

// tierSummary 概括一批变体的参数取值：每个参数一段 "id=v1|v2"，按参数 id 排序，取值按首次出现的顺序。
// 这是提示用的：各参数取值的组合不一定都存在。
func tierSummary(vs []VariantDef) string {
	var order []string
	vals := map[string][]string{}
	for _, v := range vs {
		for _, p := range v.Params {
			if _, ok := vals[p.ID]; !ok {
				order = append(order, p.ID)
			}
			if !containsStr(vals[p.ID], p.Value) {
				vals[p.ID] = append(vals[p.ID], p.Value)
			}
		}
	}
	if len(order) == 0 {
		return "无参数"
	}
	sort.Strings(order)
	parts := make([]string, 0, len(order))
	for _, id := range order {
		parts = append(parts, id+"="+strings.Join(vals[id], "|"))
	}
	return strings.Join(parts, " ")
}

// splitByMax 把模型的变体分成（Max，非 Max）两组。
func splitByMax(m CatalogModel) (maxVs, plainVs []VariantDef) {
	for _, v := range m.Variants {
		if v.IsMaxMode {
			maxVs = append(maxVs, v)
		} else {
			plainVs = append(plainVs, v)
		}
	}
	return maxVs, plainVs
}

// altModels 列出目录里有非 Max 变体的模型（最多 8 个），给「这个模型全是 Max」的报错做替代建议。
func altModels(catalog []CatalogModel, except string) string {
	var ids []string
	for _, c := range catalog {
		if c.ID == except || !c.hasVariantMax() {
			continue
		}
		if _, plain := splitByMax(c); len(plain) > 0 {
			ids = append(ids, c.ID)
		}
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		return "（目录里没找到）"
	}
	more := ""
	if len(ids) > 8 {
		more = fmt.Sprintf(" 等共 %d 个", len(ids))
		ids = ids[:8]
	}
	return strings.Join(ids, "、") + more
}

func describeWant(want map[string]string, order []string) string {
	parts := make([]string, 0, len(order))
	for _, id := range order {
		parts = append(parts, id+"="+want[id])
	}
	return strings.Join(parts, " ")
}

func variantMatches(v VariantDef, want map[string]string) bool {
	for id, val := range want {
		if got, ok := variantValue(v, id); !ok || got != val {
			return false
		}
	}
	return true
}

func defaultVariant(m CatalogModel) (VariantDef, bool) {
	for _, v := range m.Variants {
		if v.IsDefault {
			return v, true
		}
	}
	return VariantDef{}, false
}

// closeness 是变体与默认变体相同的参数个数。
func closeness(v, def VariantDef) int {
	n := 0
	for _, p := range v.Params {
		if dv, ok := variantValue(def, p.ID); ok && dv == p.Value {
			n++
		}
	}
	return n
}

// pickVariant 从符合条件的变体里挑一个：用户没提 fast 时优先 fast=false；再取与默认变体最接近的，并列取目录里靠前的。
func pickVariant(m CatalogModel, cands []VariantDef, want map[string]string) VariantDef {
	if _, given := want["fast"]; !given && containsStr(knownParamIDs(m), "fast") {
		var slow []VariantDef
		for _, v := range cands {
			if val, _ := variantValue(v, "fast"); val == "false" {
				slow = append(slow, v)
			}
		}
		if len(slow) > 0 {
			cands = slow
		}
	}
	def, hasDef := defaultVariant(m)
	best, bestScore := cands[0], -1
	for _, v := range cands {
		score := 0
		if hasDef {
			score = closeness(v, def)
		}
		if score > bestScore {
			best, bestScore = v, score
		}
	}
	return best
}

// resolveByVariants 是 ResolveModel 在目录带可靠变体信息时的实现（设计见文件头注释）。
func resolveByVariants(catalog []CatalogModel, m CatalogModel, explicit []ModelParam, max MaxMode) (ModelSelection, []string, error) {
	want := map[string]string{}
	var order []string
	for _, p := range explicit {
		if prev, dup := want[p.ID]; dup {
			if prev != p.Value {
				return ModelSelection{}, nil, modelErrorf("--model-param %s 给了两个不同的值（%q 与 %q）：只留一个", p.ID, prev, p.Value)
			}
			continue
		}
		want[p.ID] = p.Value
		order = append(order, p.ID)
	}

	ids := knownParamIDs(m)
	for _, id := range order {
		if !containsStr(ids, id) {
			hint := ""
			if isMaxParamID(id) {
				hint = "；Max 不是模型参数，由变体决定，用 --max on|off 控制"
			}
			avail := "这个模型没有可选参数"
			if len(ids) > 0 {
				avail = "可用的参数：" + strings.Join(ids, "、")
			}
			return ModelSelection{}, nil, modelErrorf("模型 %q 没有参数 %q（%s）%s", m.ID, id, avail, hint)
		}
		if vals := valuesOf(m, id); !containsStr(vals, want[id]) {
			return ModelSelection{}, nil, modelErrorf("模型 %q 的参数 %s 没有取值 %q（可选：%s）", m.ID, id, want[id], strings.Join(vals, "、"))
		}
	}

	var fit []VariantDef
	for _, v := range m.Variants {
		if variantMatches(v, want) {
			fit = append(fit, v)
		}
	}
	if len(fit) == 0 {
		return ModelSelection{}, nil, modelErrorf("模型 %q 没有同时满足 %s 的变体（目录里的参数取值：%s）", m.ID, describeWant(want, order), tierSummary(m.Variants))
	}

	var eligible []VariantDef
	for _, v := range fit {
		if v.IsMaxMode == (max == MaxOn) {
			eligible = append(eligible, v)
		}
	}
	if len(eligible) == 0 {
		return ModelSelection{}, nil, maxVariantError(catalog, m, max, want, order)
	}

	best := pickVariant(m, eligible, want)
	params := sortedParams(best.Params)
	flag := "不是"
	if best.IsMaxMode {
		flag = "是"
	}
	notes := []string{fmt.Sprintf("Max %s：选了变体「%s」（%s）；目录标明它%s Max Mode", max, variantName(best), describeParams(params), flag)}
	var filled []ModelParam
	for _, p := range params {
		if _, given := want[p.ID]; !given {
			filled = append(filled, p)
		}
	}
	if len(filled) > 0 {
		notes = append(notes, fmt.Sprintf("没写的参数按目录补齐：%s（%s）", describeParams(filled), fillSource(m, best, max)))
	}
	return ModelSelection{ID: m.ID, Params: params}, notes, nil
}

// fillSource 说明补齐的参数是哪里来的。
func fillSource(m CatalogModel, best VariantDef, max MaxMode) string {
	def, hasDef := defaultVariant(m)
	switch {
	case !hasDef:
		return "目录没有标默认变体，取第一个符合的档位"
	case best.IsDefault:
		return "目录的默认变体"
	case max == MaxOn:
		return fmt.Sprintf("最接近默认变体「%s」的 Max 档位", variantName(def))
	}
	return fmt.Sprintf("最接近默认变体「%s」的非 Max 档位", variantName(def))
}

// maxVariantError：参数限定之后，没有一个变体符合 --max 的要求。
func maxVariantError(catalog []CatalogModel, m CatalogModel, max MaxMode, want map[string]string, order []string) error {
	maxVs, plainVs := splitByMax(m)
	if max == MaxOn {
		if len(maxVs) == 0 {
			return modelErrorf("模型 %q 没有 Max 变体，--max on 无法生效：去掉 --max，或改用别的模型", m.ID)
		}
		return modelErrorf("模型 %q 的 %s 对应的是非 Max 变体，与 --max on 冲突：去掉 --max on，或改参数（这个模型的 Max 档位：%s）",
			m.ID, describeWant(want, order), tierSummary(maxVs))
	}
	if len(plainVs) == 0 {
		return modelErrorf("模型 %q 的所有变体都是 Max Mode，而 Max 现在是关闭（默认）。账号不能用 Max 的话换一个有非 Max 档位的模型：%s（models 子命令看全部）；"+
			"确认账号能用 Max 之后再加 --max on", m.ID, altModels(catalog, m.ID))
	}
	return modelErrorf("模型 %q 的 %s 对应的变体需要 Max Mode，而 Max 现在是关闭（默认）。这个模型的非 Max 档位：%s；或者加 --max on",
		m.ID, describeWant(want, order), tierSummary(plainVs))
}
