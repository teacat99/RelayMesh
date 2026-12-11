package sdkbridge

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// 这一组测试用 2026-12-05 从真实账号的公开目录（GET /v1/models）截下来的 8 个模型做夹具（testdata/rest_models_trimmed.json）：
// default、gpt-5-mini（没有 Max 变体）、kimi-k2.7-code（唯一变体是 Max，没有参数）、composer-2.5 与 gpt-5.3-codex（默认变体是 fast=true）、
// claude-sonnet-5-5 与 claude-sonnet-4-6（混合：小上下文档位不是 Max，默认变体却是 Max）、claude-opus-5-5（全是 Max）。
// 「桥给的目录」由同一份 JSON 去掉 aliases、isMaxMode 与空 params 得到——和真实桥的响应逐模型对照过，只有这三处不同。

func fixtureRaw(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "rest_models_trimmed.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// bridgeJSON 把公开目录的 JSON 改成官方桥 ListModels 的样子。
func bridgeJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var doc map[string][]map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, m := range doc["items"] {
		delete(m, "aliases")
		vs, _ := m["variants"].([]any)
		for _, v := range vs {
			vm := v.(map[string]any)
			delete(vm, "isMaxMode")
			if ps, ok := vm["params"].([]any); ok && len(ps) == 0 {
				delete(vm, "params")
			}
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// restFixture 是 FetchRESTCatalog 会返回的样子（有变体的模型都标 MaxKnown）。
func restFixture(t *testing.T) []CatalogModel {
	t.Helper()
	c, err := ParseCatalog(fixtureRaw(t))
	if err != nil {
		t.Fatal(err)
	}
	for i := range c {
		c[i].MaxKnown = len(c[i].Variants) > 0
	}
	return c
}

func bridgeFixture(t *testing.T) []CatalogModel {
	t.Helper()
	c, err := ParseCatalog(bridgeJSON(t, fixtureRaw(t)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mergedFixture(t *testing.T) []CatalogModel {
	return MergeMaxFlags(bridgeFixture(t), restFixture(t))
}

func fixtureModel(t *testing.T, c []CatalogModel, id string) CatalogModel {
	t.Helper()
	for _, m := range c {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("夹具里没有模型 %s", id)
	return CatalogModel{}
}

// mp 把 "id","value","id","value" 写成参数列表。
func mp(kv ...string) []ModelParam {
	var out []ModelParam
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, ModelParam{ID: kv[i], Value: kv[i+1]})
	}
	return out
}

func TestParseCatalogReadsVariants(t *testing.T) {
	rest := restFixture(t)
	m := fixtureModel(t, rest, "claude-sonnet-5-5")
	if len(m.Variants) != 10 {
		t.Fatalf("claude-sonnet-5-5 应有 10 个变体，实际 %d", len(m.Variants))
	}
	def, ok := defaultVariant(m)
	if !ok || def.DisplayName != "Claude Sonnet 5.5 1M High" || describeParams(def.Params) != "context=1m reasoning_effort=high" {
		t.Errorf("默认变体不对：%+v", def)
	}
	for _, v := range m.Variants {
		wantMax := mustValue(t, v, "context") == "1m"
		if v.IsMaxMode != wantMax {
			t.Errorf("变体 %s 的 isMaxMode = %v，想要 %v（只有 1M 档位是 Max）", variantName(v), v.IsMaxMode, wantMax)
		}
	}
	if !m.MaxKnown || !m.hasVariantMax() {
		t.Errorf("公开目录给的变体应当可靠（MaxKnown）")
	}

	k := fixtureModel(t, rest, "kimi-k2.7-code")
	if len(k.Variants) != 1 || !k.Variants[0].IsMaxMode || len(k.Variants[0].Params) != 0 {
		t.Errorf("kimi-k2.7-code 应只有一个没有参数的 Max 变体：%+v", k.Variants)
	}

	// 桥给的目录：变体与默认标记都在，但没有 isMaxMode，所以不能当可靠来源。
	b := fixtureModel(t, bridgeFixture(t), "claude-sonnet-5-5")
	if len(b.Variants) != 10 || b.MaxKnown || b.hasVariantMax() {
		t.Errorf("桥给的目录带变体，但 Max 标记不可靠：variants=%d MaxKnown=%v", len(b.Variants), b.MaxKnown)
	}
	for _, v := range b.Variants {
		if v.IsMaxMode {
			t.Errorf("桥的目录里不该有 isMaxMode：%s", variantName(v))
		}
	}
	if d, ok := defaultVariant(b); !ok || d.DisplayName != "Claude Sonnet 5.5 1M High" {
		t.Errorf("桥的目录应保留 isDefault：%+v", d)
	}
	if p := fixtureModel(t, bridgeFixture(t), "default"); len(p.Variants) != 1 || len(p.Variants[0].Params) != 0 || !p.Variants[0].IsDefault {
		t.Errorf("没有参数的模型：桥省略了 params，也应解析成一个无参数的默认变体：%+v", p.Variants)
	}
}

func mustValue(t *testing.T, v VariantDef, id string) string {
	t.Helper()
	val, ok := variantValue(v, id)
	if !ok {
		t.Fatalf("变体 %s 没有参数 %s", variantName(v), id)
	}
	return val
}

func TestParseCatalogIgnoresMalformedVariants(t *testing.T) {
	raw := []byte(`{"items":[
	  {"id":"a","variants":"nope"},
	  {"id":"b","variants":[1,{"params":"x","isDefault":"yes"},{"params":[{"id":"","value":"v"},{"id":"p","value":"v"}],"isMaxMode":true}]},
	  {"id":"c"}]}`)
	c, err := ParseCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(c) != 3 || len(c[0].Variants) != 0 || len(c[2].Variants) != 0 {
		t.Fatalf("格式不对的 variants 应当当作没有变体信息：%+v", c)
	}
	// b：数字项被跳过；非数组的 params 当没有参数；isDefault 不是布尔当 false；空 id 的参数被跳过。
	if len(c[1].Variants) != 2 {
		t.Fatalf("b 应解析出 2 个变体：%+v", c[1].Variants)
	}
	if v := c[1].Variants[0]; len(v.Params) != 0 || v.IsDefault || v.IsMaxMode {
		t.Errorf("坏的变体应该全是零值：%+v", v)
	}
	if v := c[1].Variants[1]; !v.IsMaxMode || !reflect.DeepEqual(v.Params, mp("p", "v")) {
		t.Errorf("第二个变体不对：%+v", v)
	}
}

func TestParseCatalogAcceptsSnakeCaseVariantFlags(t *testing.T) {
	// 同一个字段两种写法都认（protojson 的默认写法是驼峰，保留原字段名的写法是下划线）。
	raw := []byte(`{"items":[{"id":"a","variants":[
	  {"is_max_mode":true,"is_default":false,"params":[{"id":"p","value":"v"}]},
	  {"isMaxMode":false,"isDefault":true,"params":[{"id":"p","value":"w"}]}]}]}`)
	c, err := ParseCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(c) != 1 || len(c[0].Variants) != 2 {
		t.Fatalf("应解析出 1 个模型 2 个变体：%+v", c)
	}
	if v := c[0].Variants[0]; !v.IsMaxMode || v.IsDefault {
		t.Errorf("下划线写法的 is_max_mode 应当被认：%+v", v)
	}
	if v := c[0].Variants[1]; v.IsMaxMode || !v.IsDefault {
		t.Errorf("驼峰写法的 isDefault 应当被认：%+v", v)
	}
	raw = []byte(`{"items":[{"id":"a","variants":[{"is_default":true,"params":[{"id":"p","value":"v"}]}]}]}`)
	if c, err = ParseCatalog(raw); err != nil || len(c) != 1 || len(c[0].Variants) != 1 || !c[0].Variants[0].IsDefault {
		t.Errorf("下划线写法的 is_default 应当被认：%v %+v", err, c)
	}
}

func TestHasVariantMaxNeedsKnownFlagsAndVariants(t *testing.T) {
	v := []VariantDef{vd("a", true, false)}
	cases := []struct {
		name string
		m    CatalogModel
		want bool
	}{
		{"标记可靠且有变体", CatalogModel{ID: "x", MaxKnown: true, Variants: v}, true},
		{"没有标记可靠", CatalogModel{ID: "x", Variants: v}, false},
		{"标了可靠却没有变体", CatalogModel{ID: "x", MaxKnown: true}, false},
		{"两样都没有", CatalogModel{ID: "x"}, false},
	}
	for _, tc := range cases {
		if got := tc.m.hasVariantMax(); got != tc.want {
			t.Errorf("%s：hasVariantMax = %v，想要 %v", tc.name, got, tc.want)
		}
	}
}

func TestAltModelsSkipsTheModelItself(t *testing.T) {
	catalog := []CatalogModel{
		synth("self", vd("plain", true, false, "p", "a")),
		synth("other", vd("plain", true, false, "p", "a")),
		synth("maxonly", vd("m", true, true, "p", "a")),
		{ID: "unknown", Variants: []VariantDef{vd("plain", true, false)}}, // 没有可靠的变体信息：不能拿来建议
	}
	if got := altModels(catalog, "self"); got != "other" {
		t.Errorf("altModels = %q，想要只有 other（不含自己、全是 Max 的、没有可靠信息的）", got)
	}
	if got := altModels(catalog, "other"); got != "self" {
		t.Errorf("altModels = %q，想要只有 self", got)
	}
}

func TestPickVariantPrefersSlowOnlyWhenFastWasNotAsked(t *testing.T) {
	m := synth("m",
		vd("fast", true, false, "fast", "true", "effort", "high"),
		vd("slow", false, false, "fast", "false", "effort", "high"))
	if got := pickVariant(m, m.Variants, map[string]string{}); variantName(got) != "slow" {
		t.Errorf("没提 fast 时应优先 fast=false：选了 %s", variantName(got))
	}
	// 用户自己提了 fast：不再偏向慢档，按「与默认变体最接近」选（默认变体是 fast=true 那个）。
	if got := pickVariant(m, m.Variants, map[string]string{"fast": "true"}); variantName(got) != "fast" {
		t.Errorf("用户提了 fast 时不该再偏向 fast=false：选了 %s", variantName(got))
	}
}

// resolve 用合并后的夹具目录选模型。
func resolve(t *testing.T, id string, explicit []ModelParam, max MaxMode) (ModelSelection, []string, error) {
	t.Helper()
	return ResolveModelChecked(mergedFixture(t), id, explicit, max)
}

func TestResolveSonnet55OffPicksOnlyNonMaxVariants(t *testing.T) {
	cases := []struct {
		name     string
		explicit []ModelParam
		want     string // describeParams 的写法
		notes    []string
	}{
		{"全部写明（用户要的：300k + max effort）", mp("reasoning_effort", "max", "context", "300k"), "context=300k reasoning_effort=max",
			[]string{"Max off：选了变体「Claude Sonnet 5.5 Max」（context=300k reasoning_effort=max）；目录标明它不是 Max Mode"}},
		{"只写 effort=max（漏了 context：旧写法会落到默认的 1M Max）", mp("reasoning_effort", "max"), "context=300k reasoning_effort=max",
			[]string{"选了变体「Claude Sonnet 5.5 Max」", "没写的参数按目录补齐：context=300k（最接近默认变体「Claude Sonnet 5.5 1M High」的非 Max 档位）"}},
		{"只写 context=300k：effort 取最接近默认的 high", mp("context", "300k"), "context=300k reasoning_effort=high",
			[]string{"没写的参数按目录补齐：reasoning_effort=high"}},
		{"什么也不写：取最接近默认变体（1M High）的非 Max 档位", nil, "context=300k reasoning_effort=high",
			[]string{"没写的参数按目录补齐：context=300k reasoning_effort=high"}},
		{"只写 effort=low", mp("reasoning_effort", "low"), "context=300k reasoning_effort=low", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sel, notes, err := resolve(t, "claude-sonnet-5-5", tc.explicit, MaxOff)
			if err != nil {
				t.Fatal(err)
			}
			if sel.ID != "claude-sonnet-5-5" || describeParams(sel.Params) != tc.want {
				t.Errorf("选到 %s %q，想要 %q", sel.ID, describeParams(sel.Params), tc.want)
			}
			if len(sel.Params) != 2 || sel.Params[0].ID != "context" || sel.Params[1].ID != "reasoning_effort" {
				t.Errorf("参数必须补全并按 id 排序：%+v", sel.Params)
			}
			joined := strings.Join(notes, "\n")
			for _, w := range tc.notes {
				if !strings.Contains(joined, w) {
					t.Errorf("notes 里应有 %q：\n%s", w, joined)
				}
			}
			if len(notes) == 0 || !strings.Contains(notes[0], "目录标明它不是 Max Mode") {
				t.Errorf("第一条 note 要说明变体不是 Max：%v", notes)
			}
			if len(tc.explicit) == 2 && len(notes) != 1 {
				t.Errorf("参数写全了就不该有「补齐」那条：%v", notes)
			}
		})
	}
}

func TestResolveOffRefusesWhenOnlyMaxVariantsFit(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		explicit []ModelParam
		contains []string
	}{
		{"参数限定到 1M（全是 Max）", "claude-sonnet-5-5", mp("context", "1m"),
			[]string{"需要 Max Mode", "Max 现在是关闭", "context=300k", "reasoning_effort=low|medium|high|xhigh|max", "--max on"}},
		{"1M + effort", "claude-sonnet-5-5", mp("context", "1m", "reasoning_effort", "high"), []string{"context=1m reasoning_effort=high", "需要 Max Mode"}},
		{"整个模型都是 Max", "claude-opus-5-5", nil,
			[]string{"所有变体都是 Max Mode", "claude-sonnet-5-5", "gpt-5-mini", "composer-2.5", "确认账号能用 Max 之后再加 --max on"}},
		{"整个模型都是 Max（写了参数也一样）", "claude-opus-5-5", mp("effort", "high"), []string{"所有变体都是 Max Mode"}},
		{"唯一变体是 Max、没有参数", "kimi-k2.7-code", nil, []string{"所有变体都是 Max Mode", "gpt-5-mini"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := resolve(t, tc.model, tc.explicit, MaxOff)
			var me *ModelError
			if !errors.As(err, &me) {
				t.Fatalf("应当是 *ModelError，实际 %T %v", err, err)
			}
			for _, w := range tc.contains {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("错误里应有 %q：%v", w, err)
				}
			}
		})
	}
	// 替代模型只列有非 Max 变体的：全是 Max 的模型（自己、kimi）不该出现。
	_, _, err := resolve(t, "claude-opus-5-5", nil, MaxOff)
	for _, bad := range []string{"claude-opus-5-5、", "kimi-k2.7-code"} {
		if strings.Contains(strings.SplitN(err.Error(), "（models 子命令", 2)[0], bad) {
			t.Errorf("替代模型里不该有 %q：%v", bad, err)
		}
	}
}

func TestResolveMaxOnPicksOnlyMaxVariants(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		explicit []ModelParam
		want     string
		notes    []string
	}{
		{"默认变体本身就是 Max", "claude-sonnet-5-5", nil, "context=1m reasoning_effort=high",
			[]string{"Max on：选了变体「Claude Sonnet 5.5 1M High」", "目录标明它是 Max Mode"}},
		{"只写 effort=max：取 1M 的那个", "claude-sonnet-5-5", mp("reasoning_effort", "max"), "context=1m reasoning_effort=max",
			[]string{"最接近默认变体「Claude Sonnet 5.5 1M High」的 Max 档位"}},
		{"全是 Max 的模型：取默认变体（fast=false）", "claude-opus-5-5", nil, "context=1m effort=medium fast=false", []string{"目录的默认变体"}},
		{"没有参数的 Max 变体", "kimi-k2.7-code", nil, "无参数", []string{"目录标明它是 Max Mode"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sel, notes, err := resolve(t, tc.model, tc.explicit, MaxOn)
			if err != nil {
				t.Fatal(err)
			}
			if describeParams(sel.Params) != tc.want {
				t.Errorf("选到 %q，想要 %q", describeParams(sel.Params), tc.want)
			}
			joined := strings.Join(notes, "\n")
			for _, w := range tc.notes {
				if !strings.Contains(joined, w) {
					t.Errorf("notes 里应有 %q：\n%s", w, joined)
				}
			}
		})
	}
}

func TestResolveMaxOnConflicts(t *testing.T) {
	_, _, err := resolve(t, "claude-sonnet-5-5", mp("context", "300k"), MaxOn)
	if err == nil || !strings.Contains(err.Error(), "对应的是非 Max 变体，与 --max on 冲突") || !strings.Contains(err.Error(), "context=1m") {
		t.Errorf("参数限定到非 Max 档位却要 --max on：应报冲突并列出 Max 档位：%v", err)
	}
	for _, id := range []string{"gpt-5-mini", "default", "composer-2.5"} {
		_, _, err := resolve(t, id, nil, MaxOn)
		if err == nil || !strings.Contains(err.Error(), "没有 Max 变体，--max on 无法生效") {
			t.Errorf("%s 没有 Max 变体，--max on 应报错：%v", id, err)
		}
	}
}

func TestResolveModelsWithoutMaxVariants(t *testing.T) {
	for _, id := range []string{"gpt-5-mini", "default"} {
		sel, notes, err := resolve(t, id, nil, MaxOff)
		if err != nil {
			t.Fatal(err)
		}
		if sel.ID != id || len(sel.Params) != 0 {
			t.Errorf("%s：没有参数，选择里不该带参数：%+v", id, sel)
		}
		if b, _ := json.Marshal(sel); string(b) != `{"id":"`+id+`"}` {
			t.Errorf("没有参数时不该带 params 键：%s", b)
		}
		if len(notes) != 1 || !strings.Contains(notes[0], "目录标明它不是 Max Mode") {
			t.Errorf("notes = %v", notes)
		}
	}
}

func TestResolveAvoidsFastUnlessAskedTo(t *testing.T) {
	// composer-2.5 与 gpt-5.3-codex 的默认变体都是 fast=true（更贵）；没提 fast 时优先 fast=false。
	sel, notes, err := resolve(t, "composer-2.5", nil, MaxOff)
	if err != nil || describeParams(sel.Params) != "fast=false" {
		t.Fatalf("composer-2.5 默认变体是 fast=true，没提 fast 时应选 fast=false：%v %+v", err, sel)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "最接近默认变体「Composer 2.5」的非 Max 档位") {
		t.Errorf("notes = %v", notes)
	}
	sel, _, err = resolve(t, "gpt-5.3-codex", nil, MaxOff)
	if err != nil || describeParams(sel.Params) != "fast=false reasoning=high" {
		t.Errorf("fast=false 之后再取最接近默认（reasoning=high）：%v %+v", err, sel)
	}
	sel, _, err = resolve(t, "gpt-5.3-codex", mp("reasoning", "low"), MaxOff)
	if err != nil || describeParams(sel.Params) != "fast=false reasoning=low" {
		t.Errorf("写了 reasoning 也一样优先 fast=false：%v %+v", err, sel)
	}
	// 用户明确要 fast 就听用户的。
	sel, notes, err = resolve(t, "composer-2.5", mp("fast", "true"), MaxOff)
	if err != nil || describeParams(sel.Params) != "fast=true" || len(notes) != 1 {
		t.Errorf("显式 fast=true 要照办：%v %+v %v", err, sel, notes)
	}
	sel, _, err = resolve(t, "gpt-5.3-codex", mp("fast", "true"), MaxOff)
	if err != nil || describeParams(sel.Params) != "fast=true reasoning=high" {
		t.Errorf("显式 fast=true：reasoning 取默认的 high：%v %+v", err, sel)
	}
}

func TestResolveSonnet46PicksClosestToDefault(t *testing.T) {
	// 默认变体 thinking=true context=1m effort=medium（Max）；关闭 Max 时取 200k 里最接近的：thinking=true effort=medium。
	sel, _, err := resolve(t, "claude-sonnet-4-6", nil, MaxOff)
	if err != nil || describeParams(sel.Params) != "context=200k effort=medium thinking=true" {
		t.Errorf("sonnet-4-6：%v %+v", err, sel)
	}
	sel, _, err = resolve(t, "claude-sonnet-4-6", mp("thinking", "false"), MaxOff)
	if err != nil || describeParams(sel.Params) != "context=200k effort=medium thinking=false" {
		t.Errorf("sonnet-4-6 thinking=false：%v %+v", err, sel)
	}
}

func TestResolveRejectsBadExplicitParams(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		explicit []ModelParam
		contains []string
	}{
		{"没有这个参数", "claude-sonnet-5-5", mp("nope", "1"), []string{`没有参数 "nope"`, "可用的参数：context、reasoning_effort"}},
		{"把 Max 当参数写", "claude-sonnet-5-5", mp("max", "true"), []string{`没有参数 "max"`, "Max 不是模型参数，由变体决定，用 --max on|off 控制"}},
		// 末尾的「）」不能省：每个取值只列一次（两个 context 档位下各有一套 effort，不去重会列成 low…max、low…max）。
		{"没有这个取值", "claude-sonnet-5-5", mp("reasoning_effort", "ultra"), []string{`参数 reasoning_effort 没有取值 "ultra"`, "可选：low、medium、high、xhigh、max）"}},
		{"取值大小写不同也算没有", "claude-sonnet-5-5", mp("context", "300K"), []string{`没有取值 "300K"`}},
		{"同一参数给了两个值", "claude-sonnet-5-5", mp("context", "300k", "context", "1m"), []string{"--model-param context 给了两个不同的值", `"300k"`, `"1m"`}},
		{"没有参数的模型却给了参数", "gpt-5-mini", mp("fast", "false"), []string{"这个模型没有可选参数"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := resolve(t, tc.model, tc.explicit, MaxOff)
			var me *ModelError
			if !errors.As(err, &me) {
				t.Fatalf("应当是 *ModelError，实际 %T %v", err, err)
			}
			for _, w := range tc.contains {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("错误里应有 %q：%v", w, err)
				}
			}
		})
	}
	// 重复但相同的值不算冲突。
	if sel, _, err := resolve(t, "claude-sonnet-5-5", mp("context", "300k", "context", "300k", "reasoning_effort", "max"), MaxOff); err != nil || describeParams(sel.Params) != "context=300k reasoning_effort=max" {
		t.Errorf("相同的重复参数应当合并：%v %+v", err, sel)
	}
}

// synth 造一个只带变体的模型（MaxKnown），用来测夹具里没有的形状。
func synth(id string, variants ...VariantDef) CatalogModel {
	m := CatalogModel{ID: id, MaxKnown: true, Variants: variants}
	seen := map[string]bool{}
	for _, v := range variants {
		for _, p := range v.Params {
			if !seen[p.ID] {
				seen[p.ID] = true
				m.Params = append(m.Params, ParamDef{ID: p.ID})
			}
		}
	}
	return m
}

func vd(name string, def, max bool, kv ...string) VariantDef {
	return VariantDef{DisplayName: name, IsDefault: def, IsMaxMode: max, Params: mp(kv...)}
}

func TestResolveSyntheticShapes(t *testing.T) {
	t.Run("组合不存在", func(t *testing.T) {
		c := []CatalogModel{synth("m", vd("m1", true, false, "a", "1", "b", "x"), vd("m2", false, false, "a", "2", "b", "y"))}
		_, _, err := ResolveModelChecked(c, "m", mp("a", "1", "b", "y"), MaxOff)
		if err == nil || !strings.Contains(err.Error(), "没有同时满足 a=1 b=y 的变体") || !strings.Contains(err.Error(), "a=1|2 b=x|y") {
			t.Errorf("参数各自都有、组合却不存在：%v", err)
		}
	})
	t.Run("目录没有标默认变体：取第一个符合的", func(t *testing.T) {
		c := []CatalogModel{synth("m", vd("m1", false, false, "a", "1"), vd("m2", false, false, "a", "2"))}
		sel, notes, err := ResolveModelChecked(c, "m", nil, MaxOff)
		if err != nil || describeParams(sel.Params) != "a=1" || !strings.Contains(strings.Join(notes, "\n"), "目录没有标默认变体，取第一个符合的档位") {
			t.Errorf("%v %+v %v", err, sel, notes)
		}
	})
	t.Run("并列取目录里靠前的", func(t *testing.T) {
		c := []CatalogModel{synth("m",
			vd("d", true, true, "a", "9", "b", "9"),
			vd("m1", false, false, "a", "1", "b", "1"), vd("m2", false, false, "a", "2", "b", "2"))}
		sel, _, err := ResolveModelChecked(c, "m", nil, MaxOff)
		if err != nil || describeParams(sel.Params) != "a=1 b=1" {
			t.Errorf("两个候选与默认变体一样远：取靠前的 %v %+v", err, sel)
		}
	})
	t.Run("候选里没有 fast=false 就不过滤", func(t *testing.T) {
		c := []CatalogModel{synth("m", vd("m1", true, false, "fast", "true"), vd("m2", false, true, "fast", "false"))}
		sel, _, err := ResolveModelChecked(c, "m", nil, MaxOff)
		if err != nil || describeParams(sel.Params) != "fast=true" {
			t.Errorf("非 Max 里只有 fast=true 的变体：只能选它 %v %+v", err, sel)
		}
	})
	t.Run("默认变体就是被选中的变体", func(t *testing.T) {
		c := []CatalogModel{synth("m", vd("m1", false, false, "a", "1"), vd("m2", true, false, "a", "2"))}
		sel, notes, err := ResolveModelChecked(c, "m", nil, MaxOff)
		if err != nil || describeParams(sel.Params) != "a=2" || !strings.Contains(strings.Join(notes, "\n"), "（目录的默认变体）") {
			t.Errorf("%v %+v %v", err, sel, notes)
		}
	})
	t.Run("变体的 displayName 为空就写参数", func(t *testing.T) {
		c := []CatalogModel{synth("m", vd("", true, false, "a", "1"))}
		_, notes, err := ResolveModelChecked(c, "m", nil, MaxOff)
		if err != nil || !strings.Contains(notes[0], "选了变体「a=1」（a=1）") {
			t.Errorf("%v %v", err, notes)
		}
	})
}

func TestResolveWithoutReliableVariantsKeepsTheOldBehavior(t *testing.T) {
	bridge := bridgeFixture(t)
	// 没有 Max 标记的目录：不敢按变体选，维持「显式参数原样写入」的旧行为，并说明关闭 Max 无事可做。
	sel, notes, err := ResolveModel(bridge, "claude-sonnet-5-5", mp("reasoning_effort", "max"), MaxOff)
	if err != nil || !reflect.DeepEqual(sel.Params, mp("reasoning_effort", "max")) {
		t.Fatalf("旧行为：参数原样写入 %v %+v", err, sel)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "参数里没有 Max，关闭 Max 无事可做") {
		t.Errorf("notes = %v", notes)
	}
	// ResolveModelChecked 在这种目录上拒绝，并告诉用户怎么跳过。
	_, _, err = ResolveModelChecked(bridge, "claude-sonnet-5-5", mp("reasoning_effort", "max"), MaxOff)
	if err == nil || !strings.Contains(err.Error(), "没有可核对的变体信息") || !strings.Contains(err.Error(), "RELAYMESH_SDK_MAX_CHECK=off") {
		t.Errorf("认不出变体是不是 Max 就拒绝：%v", err)
	}
	// 目录里有明确的 Max 参数（旧猜测的写法）：不靠变体也能确认。
	legacy := []CatalogModel{{ID: "x", Params: []ParamDef{{ID: "max", DisplayName: "Max Mode", Values: []ParamValueDef{{Value: "true"}, {Value: "false"}}}}}}
	sel, _, err = ResolveModelChecked(legacy, "x", nil, MaxOff)
	if err != nil || !reflect.DeepEqual(sel.Params, mp("max", "false")) {
		t.Errorf("有 Max 参数的目录应放行：%v %+v", err, sel)
	}
	// 只有部分变体对得上的模型也不可靠。
	if m := fixtureModel(t, mergedFixture(t), "claude-sonnet-5-5"); !m.hasVariantMax() {
		t.Errorf("合并后的夹具应当可靠")
	}
}

func TestResolveModelCheckedPassesErrorsThrough(t *testing.T) {
	c := mergedFixture(t)
	if _, _, err := ResolveModelChecked(c, "", nil, MaxOff); err == nil || !strings.Contains(err.Error(), "没有指定模型") {
		t.Errorf("空模型：%v", err)
	}
	if _, _, err := ResolveModelChecked(c, "no-such-model", nil, MaxOff); err == nil || !strings.Contains(err.Error(), "不在账号可用的列表里") {
		t.Errorf("不存在的模型：%v", err)
	}
	// 模型 id 前后的空白不影响（ResolveModel 与检查用同一个写法找模型）。
	if sel, _, err := ResolveModelChecked(c, "  gpt-5-mini ", nil, MaxOff); err != nil || sel.ID != "gpt-5-mini" {
		t.Errorf("带空白的模型 id：%v %+v", err, sel)
	}
}

func TestFormatCatalogShowsMaxSituation(t *testing.T) {
	out := FormatCatalog(mergedFixture(t))
	for _, w := range []string{
		"Max 状态取自公开目录：Max 是变体的属性，不是参数",
		"claude-sonnet-5-5  （Claude Sonnet 5.5）\n    Max：非 Max 档位 context=300k reasoning_effort=low|medium|high|xhigh|max；Max 档位 context=1m reasoning_effort=low|medium|high|xhigh|max（--max off 只选非 Max 档位）",
		"kimi-k2.7-code  （Kimi K2.7 Code）\n    Max：全是 Max 变体（--max off 下不能用；确认账号能用 Max 再加 --max on）",
		"gpt-5-mini  （GPT-5 Mini）\n    Max：没有 Max 变体（--max off 下可用）",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("models 输出里应有 %q：\n%s", w, out)
		}
	}
	// 桥给的目录里公开目录没有的模型：标「未核对」。
	c := append(mergedFixture(t), CatalogModel{ID: "composer-2", DisplayName: "Composer 2"})
	if out := FormatCatalog(c); !strings.Contains(out, "composer-2  （Composer 2）\n    Max：未核对") {
		t.Errorf("公开目录里没有的模型应标未核对：\n%s", out)
	}
	// 没有任何变体信息（公开目录没取到）：保持原来的输出，不多出 Max 行。
	plain := FormatCatalog(bridgeFixture(t))
	if strings.Contains(plain, "Max：") || !strings.Contains(plain, "像 Max 开关的参数标 [Max]") {
		t.Errorf("没有公开目录时输出应与以前一样：\n%s", plain[:200])
	}
}
