package sdkbridge

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// 模型与 Max 开关（用户约束 1：必须能在「关闭 Max」下启动，默认关闭，适配过程要体现这个开关）。
//
// Cursor 的模型目录（SdkCursorService.ListModels）里，每个模型带一组「参数」（ModelParameterDefinition：id、显示名、可选值），
// 运行时把选中的取值写进 ModelSelection.params。Max 是不是其中一个参数、它的 id 与取值叫什么，没有文档（方案 R1），
// 要等 P2 用真实账号核对。所以这里的解析写成纯函数：认几种常见写法，认不出或有歧义就拒绝并提示用 --model-param 手动指定，
// 绝不「猜一个」——猜错的代价是悄悄以 Max 模式计费。

// ModelParam 是写进 ModelSelection.params 的一个取值。
type ModelParam struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

// ModelSelection 是 CreateAgent / ResumeAgent / Send 的 model 选项。
type ModelSelection struct {
	ID     string       `json:"id"`
	Params []ModelParam `json:"params,omitempty"`
}

// ParamValueDef 是参数的一个可选值。
type ParamValueDef struct {
	Value       string
	DisplayName string
}

// ParamDef 是模型的一个参数定义。
type ParamDef struct {
	ID          string
	DisplayName string
	Values      []ParamValueDef
}

// VariantDef 是模型目录里的一个「变体」：一组完整的参数取值，加上它是不是默认变体、是不是 Max Mode。
// 官方桥的 ListModels 给 params / displayName / isDefault，不给 isMaxMode；公开 REST 目录两者都给，
// 垫片用 MergeMaxFlags 把 isMaxMode 补进来（见 catalog_rest.go 与 model_variants.go）。
type VariantDef struct {
	DisplayName string
	Params      []ModelParam
	IsDefault   bool
	IsMaxMode   bool
}

// CatalogModel 是模型目录里的一项。
type CatalogModel struct {
	ID          string
	DisplayName string
	Description string
	Params      []ParamDef
	Variants    []VariantDef
	// MaxKnown 为真表示每个变体的 isMaxMode 都来自公开目录（可靠）；只有这时才敢按变体判断 Max。
	// 官方桥自己的响应永远是 false：它不带 isMaxMode，缺失与「不是 Max」在 JSON 里分不开。
	MaxKnown bool
}

// ParseCatalog 解析 ListModels 的响应（{"items":[…]}）；不认识的字段一律忽略。
func ParseCatalog(raw []byte) ([]CatalogModel, error) {
	o, ok := parseObj(raw)
	if !ok {
		return nil, fmt.Errorf("sdkbridge: ListModels 的响应不是 JSON 对象")
	}
	var items []json.RawMessage
	if v, has := o.raw("items"); has {
		if err := json.Unmarshal(v, &items); err != nil {
			return nil, fmt.Errorf("sdkbridge: ListModels 的 items 不是数组：%w", err)
		}
	}
	out := make([]CatalogModel, 0, len(items))
	for _, it := range items {
		mo, ok := parseObj(it)
		if !ok {
			continue
		}
		m := CatalogModel{ID: mo.str("id"), DisplayName: mo.str("displayName", "display_name"), Description: mo.str("description")}
		if m.ID == "" {
			continue
		}
		if pv, has := mo.raw("parameters"); has {
			var params []json.RawMessage
			if json.Unmarshal(pv, &params) == nil {
				for _, p := range params {
					po, ok := parseObj(p)
					if !ok {
						continue
					}
					pd := ParamDef{ID: po.str("id"), DisplayName: po.str("displayName", "display_name")}
					if vv, has := po.raw("values"); has {
						var vals []json.RawMessage
						if json.Unmarshal(vv, &vals) == nil {
							for _, v := range vals {
								if vo, ok := parseObj(v); ok {
									pd.Values = append(pd.Values, ParamValueDef{Value: vo.str("value"), DisplayName: vo.str("displayName", "display_name")})
								}
							}
						}
					}
					if pd.ID != "" {
						m.Params = append(m.Params, pd)
					}
				}
			}
		}
		m.Variants = parseVariants(mo)
		out = append(out, m)
	}
	return out, nil
}

// parseVariants 解析模型的 variants（缺失或格式不对 = 没有变体信息）。
func parseVariants(mo obj) []VariantDef {
	vv, has := mo.raw("variants")
	if !has {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(vv, &items) != nil {
		return nil
	}
	var out []VariantDef
	for _, it := range items {
		vo, ok := parseObj(it)
		if !ok {
			continue
		}
		v := VariantDef{DisplayName: vo.str("displayName", "display_name"), IsDefault: vo.boolean("isDefault", "is_default"), IsMaxMode: vo.boolean("isMaxMode", "is_max_mode")}
		if pv, has := vo.raw("params"); has {
			var ps []json.RawMessage
			if json.Unmarshal(pv, &ps) == nil {
				for _, p := range ps {
					if po, ok := parseObj(p); ok && po.str("id") != "" {
						v.Params = append(v.Params, ModelParam{ID: po.str("id"), Value: po.str("value")})
					}
				}
			}
		}
		out = append(out, v)
	}
	return out
}

// ModelError 是模型 / 参数解析失败：配置问题，不是网络问题，重试没有用。
type ModelError struct{ Msg string }

func (e *ModelError) Error() string { return e.Msg }

func modelErrorf(format string, args ...any) *ModelError {
	return &ModelError{Msg: fmt.Sprintf(format, args...)}
}

// MaxMode 是 Max 开关的取值。
type MaxMode int

const (
	// MaxOff 是默认值：显式把 Max 参数设成关闭（用户约束 1）。
	MaxOff MaxMode = iota
	// MaxOn 显式打开 Max。垫片不会自己打开，只有 --max on 才会。
	MaxOn
)

func (m MaxMode) String() string {
	if m == MaxOn {
		return "on"
	}
	return "off"
}

// onValues / offValues 是模型参数取值里「打开 / 关闭」的常见写法（小写后比较，取值与显示名都看）。
var (
	onValues  = map[string]bool{"true": true, "on": true, "enabled": true, "enable": true, "yes": true, "1": true, "max": true}
	offValues = map[string]bool{"false": true, "off": true, "disabled": true, "disable": true, "no": true, "0": true, "none": true, "standard": true, "normal": true}
)

// ParseMaxMode 解析 --max / RELAYMESH_SDK_MAX：空串 = 关闭（默认）。命令行上只认明确的开关写法。
func ParseMaxMode(s string) (MaxMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return MaxOff, nil
	case "on", "true", "1", "yes", "enabled":
		return MaxOn, nil
	case "off", "false", "0", "no", "disabled":
		return MaxOff, nil
	}
	return MaxOff, modelErrorf("--max 的值 %q 不认识：写 on 或 off", s)
}

var paramIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// ParseModelParam 解析一个 `id=value`。
func ParseModelParam(s string) (ModelParam, error) {
	id, value, ok := strings.Cut(s, "=")
	id, value = strings.TrimSpace(id), strings.TrimSpace(value)
	if !ok || !paramIDRe.MatchString(id) || value == "" || len(value) > 128 || strings.ContainsAny(value, "\r\n\x00") {
		return ModelParam{}, modelErrorf("模型参数 %q 不合法：写成 id=value", s)
	}
	return ModelParam{ID: id, Value: value}, nil
}

// ParseModelParams 解析逗号分隔的 `id=value,id=value`（RELAYMESH_SDK_MODEL_PARAMS）。
func ParseModelParams(s string) ([]ModelParam, error) {
	var out []ModelParam
	for _, part := range strings.Split(s, ",") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		p, err := ParseModelParam(part)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func normalizeToken(s string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// maxIDs 是 Max 参数 id（归一化后）的已知写法；显示名只认 Max / Max Mode。
var maxIDs = map[string]bool{"max": true, "maxmode": true, "enablemax": true, "usemax": true, "maxenabled": true}

func isMaxParamID(id string) bool { return maxIDs[normalizeToken(id)] }

func isMaxParam(p ParamDef) bool {
	if isMaxParamID(p.ID) {
		return true
	}
	d := normalizeToken(p.DisplayName)
	return d == "max" || d == "maxmode"
}

// classifyValue 判断一个参数取值是「打开」还是「关闭」（看 value 与显示名）；两者都不是返回 ok=false。
func classifyValue(v ParamValueDef) (on, ok bool) {
	for _, s := range []string{v.Value, v.DisplayName} {
		n := strings.ToLower(strings.TrimSpace(s))
		switch {
		case onValues[n]:
			return true, true
		case offValues[n]:
			return false, true
		}
	}
	return false, false
}

// maxValueFor 在 Max 参数的可选值里找「打开 / 关闭」对应的取值；没有可选值列表时按布尔写法。
func maxValueFor(p ParamDef, want MaxMode) (string, error) {
	if len(p.Values) == 0 {
		if want == MaxOn {
			return "true", nil
		}
		return "false", nil
	}
	var ons, offs []string
	for _, v := range p.Values {
		if on, ok := classifyValue(v); ok {
			if on {
				ons = append(ons, v.Value)
			} else {
				offs = append(offs, v.Value)
			}
		}
	}
	pick := offs
	if want == MaxOn {
		pick = ons
	}
	if len(pick) != 1 {
		return "", modelErrorf("模型的 Max 参数 %q 的可选值 %s 认不出哪个是「%s」：请用 --model-param %s=<取值> 手动指定",
			p.ID, describeValues(p.Values), map[MaxMode]string{MaxOff: "关闭", MaxOn: "打开"}[want], p.ID)
	}
	return pick[0], nil
}

func describeValues(vs []ParamValueDef) string {
	parts := make([]string, 0, len(vs))
	for _, v := range vs {
		if v.DisplayName != "" && v.DisplayName != v.Value {
			parts = append(parts, fmt.Sprintf("%q(%s)", v.Value, v.DisplayName))
		} else {
			parts = append(parts, fmt.Sprintf("%q", v.Value))
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// ResolveModel 在模型目录里找到 id，决定写进 ModelSelection.params 的取值。
//
// 目录带有可靠的变体信息（CatalogModel.MaxKnown）时按变体选，见 model_variants.go：Max 由变体决定，--max off 只选非 Max 变体。
// 否则退回旧写法：用户显式给的参数原样写入；Max 参数（找到且用户没有显式给）按 max 设成关闭（默认）或打开——
// 这条路径不知道变体是不是 Max，所以对「没有 Max 参数」的模型什么也保证不了，只能在 notes 里说明。
// 返回的 notes 是给 stderr 的诊断（比如「该模型没有 Max 参数，关闭 Max 无事可做」）。
func ResolveModel(catalog []CatalogModel, id string, explicit []ModelParam, max MaxMode) (ModelSelection, []string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ModelSelection{}, nil, modelErrorf("没有指定模型：用 --model 或 RELAYMESH_SDK_MODEL（可以用 models 子命令看账号能用什么）")
	}
	m, err := findModel(catalog, id)
	if err != nil {
		return ModelSelection{}, nil, err
	}
	if m.hasVariantMax() {
		return resolveByVariants(catalog, m, explicit, max)
	}
	var notes []string
	params := append([]ModelParam(nil), explicit...)

	// 用户显式给了 Max 参数：以它为准；与 --max 明显冲突才报错。
	for _, p := range params {
		if !isMaxParamID(p.ID) {
			continue
		}
		on, ok := classifyValue(ParamValueDef{Value: p.Value})
		if ok && (on != (max == MaxOn)) {
			return ModelSelection{}, nil, modelErrorf("--model-param %s=%s 与 --max %s 冲突：只留一个", p.ID, p.Value, max)
		}
		notes = append(notes, fmt.Sprintf("Max 参数由 --model-param 显式指定（%s=%s）", p.ID, p.Value))
		return finalize(m, params), notes, nil
	}

	var maxParams []ParamDef
	for _, p := range m.Params {
		if isMaxParam(p) {
			maxParams = append(maxParams, p)
		}
	}
	switch len(maxParams) {
	case 0:
		if max == MaxOn {
			return ModelSelection{}, nil, modelErrorf("模型 %q 没有 Max 参数，--max on 无法生效：去掉 --max，或改用别的模型", m.ID)
		}
		notes = append(notes, fmt.Sprintf("模型 %q 的参数里没有 Max，关闭 Max 无事可做", m.ID))
	case 1:
		v, err := maxValueFor(maxParams[0], max)
		if err != nil {
			return ModelSelection{}, nil, err
		}
		params = append(params, ModelParam{ID: maxParams[0].ID, Value: v})
		notes = append(notes, fmt.Sprintf("Max %s（%s=%s）", max, maxParams[0].ID, v))
	default:
		ids := make([]string, 0, len(maxParams))
		for _, p := range maxParams {
			ids = append(ids, p.ID)
		}
		return ModelSelection{}, nil, modelErrorf("模型 %q 有多个像 Max 的参数 %v，认不出哪个：请用 --model-param <id>=<取值> 手动指定", m.ID, ids)
	}
	return finalize(m, params), notes, nil
}

// ResolveModelChecked 是 ResolveModel 加一道门：必须能确认这个模型每个变体是不是 Max（目录里有可靠的变体标记，
// 或者目录里有明确的 Max 参数），否则拒绝——「认不出就拒绝」，不放过去让 SDK 自己猜（猜到 Max 变体，
// 账号不能用 Max 的话整个运行会以和 Max 毫无关系的报错失败）。
func ResolveModelChecked(catalog []CatalogModel, id string, explicit []ModelParam, max MaxMode) (ModelSelection, []string, error) {
	sel, notes, err := ResolveModel(catalog, id, explicit, max)
	if err != nil {
		return ModelSelection{}, nil, err
	}
	m, err := findModel(catalog, strings.TrimSpace(id))
	if err != nil {
		return ModelSelection{}, nil, err
	}
	if !m.hasVariantMax() && !m.hasMaxParam() {
		return ModelSelection{}, nil, modelErrorf("模型 %q 在公开目录里没有可核对的变体信息（新模型、内部别名，或与桥给的目录对不上），"+
			"没法确认它的变体是不是 Max Mode；确认要用的话设 %s=off 跳过这项检查（之后 Max 状态由 SDK 自己判断）", m.ID, EnvMaxCheck)
	}
	return sel, notes, nil
}

func finalize(m CatalogModel, params []ModelParam) ModelSelection {
	sort.SliceStable(params, func(i, j int) bool { return params[i].ID < params[j].ID })
	return ModelSelection{ID: m.ID, Params: params}
}

// findModel 按 id 找模型：先精确匹配，再不分大小写（只在唯一时认）。找不到列出前 12 个可用的。
func findModel(catalog []CatalogModel, id string) (CatalogModel, error) {
	for _, m := range catalog {
		if m.ID == id {
			return m, nil
		}
	}
	var hits []CatalogModel
	for _, m := range catalog {
		if strings.EqualFold(m.ID, id) {
			hits = append(hits, m)
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	ids := make([]string, 0, len(catalog))
	for _, m := range catalog {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	more := ""
	if len(ids) > 12 {
		ids, more = ids[:12], fmt.Sprintf(" 等共 %d 个", len(catalog))
	}
	if len(catalog) == 0 {
		return CatalogModel{}, modelErrorf("账号的模型目录是空的，没法确认模型 %q", id)
	}
	return CatalogModel{}, modelErrorf("模型 %q 不在账号可用的列表里（可用：%s%s；用 models 子命令看完整列表）", id, strings.Join(ids, "、"), more)
}
