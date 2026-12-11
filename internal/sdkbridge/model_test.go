package sdkbridge

import (
	"errors"
	"strings"
	"testing"
)

const sampleCatalog = `{"items":[
 {"id":"composer-2","displayName":"Composer 2","description":"fast","parameters":[
   {"id":"max","displayName":"Max Mode","values":[{"value":"true","displayName":"On"},{"value":"false","displayName":"Off"}]},
   {"id":"effort","displayName":"Effort","values":[{"value":"low"},{"value":"high"}]},
   {"displayName":"no id param is skipped","values":[{"value":"x"}]},
   "not an object"],
  "variants":[{"params":[{"id":"max","value":"true"}],"displayName":"Max","isDefault":true}]},
 {"id":"plain-model","display_name":"Plain"},
 {"id":"","displayName":"no id is skipped"},
 "not an object",
 {"id":"Mixed-Case","parameters":[{"id":"x","values":[]}]}
]}`

func mustCatalog(t *testing.T, raw string) []CatalogModel {
	t.Helper()
	c, err := ParseCatalog([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseCatalog(t *testing.T) {
	c := mustCatalog(t, sampleCatalog)
	if len(c) != 3 {
		t.Fatalf("应解出 3 个模型（跳过无 id 与非对象），得到 %d：%+v", len(c), c)
	}
	m := c[0]
	if m.ID != "composer-2" || m.DisplayName != "Composer 2" || len(m.Params) != 2 {
		t.Fatalf("第一个模型：%+v", m)
	}
	if p := m.Params[0]; p.ID != "max" || p.DisplayName != "Max Mode" || len(p.Values) != 2 || p.Values[0].Value != "true" || p.Values[1].DisplayName != "Off" {
		t.Errorf("Max 参数：%+v", p)
	}
	if c[1].DisplayName != "Plain" {
		t.Errorf("snake_case 显示名：%+v", c[1])
	}
	if empty := mustCatalog(t, `{}`); len(empty) != 0 {
		t.Errorf("没有 items 应得空目录")
	}
	if _, err := ParseCatalog([]byte(`[1]`)); err == nil {
		t.Errorf("响应不是对象应报错")
	}
	if _, err := ParseCatalog([]byte(`{"items":"x"}`)); err == nil {
		t.Errorf("items 不是数组应报错")
	}
}

func TestResolveModelMaxOffByDefault(t *testing.T) {
	sel, notes, err := ResolveModel(mustCatalog(t, sampleCatalog), "composer-2", nil, MaxOff)
	if err != nil {
		t.Fatal(err)
	}
	if sel.ID != "composer-2" || len(sel.Params) != 1 || sel.Params[0] != (ModelParam{ID: "max", Value: "false"}) {
		t.Errorf("默认应显式关闭 Max：%+v", sel)
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "Max off") {
		t.Errorf("应在诊断里体现开关：%q", notes)
	}
}

func TestResolveModelMaxOnOnlyWhenAsked(t *testing.T) {
	sel, _, err := ResolveModel(mustCatalog(t, sampleCatalog), "composer-2", nil, MaxOn)
	if err != nil {
		t.Fatal(err)
	}
	if sel.Params[0] != (ModelParam{ID: "max", Value: "true"}) {
		t.Errorf("--max on 应写 true：%+v", sel)
	}
}

func TestResolveModelMaxParamWritings(t *testing.T) {
	cases := []struct {
		name    string
		param   string
		off, on string
	}{
		{"id max_mode", `{"id":"max_mode","values":[{"value":"true"},{"value":"false"}]}`, "false", "true"},
		{"显示名 Max", `{"id":"p1","displayName":"Max","values":[{"value":"yes"},{"value":"no"}]}`, "no", "yes"},
		{"数字取值", `{"id":"maxMode","values":[{"value":"1"},{"value":"0"}]}`, "0", "1"},
		{"取值认显示名", `{"id":"max","values":[{"value":"a","displayName":"On"},{"value":"b","displayName":"Off"}]}`, "b", "a"},
		{"enabled/disabled", `{"id":"max","values":[{"value":"enabled"},{"value":"disabled"}]}`, "disabled", "enabled"},
		{"没有可选值列表", `{"id":"max"}`, "false", "true"},
		{"id 带分隔符与大小写", `{"id":"Max-Mode","values":[{"value":"on"},{"value":"off"}]}`, "off", "on"},
	}
	for _, c := range cases {
		cat := mustCatalog(t, `{"items":[{"id":"m","parameters":[`+c.param+`]}]}`)
		off, _, err := ResolveModel(cat, "m", nil, MaxOff)
		if err != nil || len(off.Params) != 1 || off.Params[0].Value != c.off {
			t.Errorf("%s：关闭应写 %q，得到 %+v err=%v", c.name, c.off, off, err)
		}
		on, _, err := ResolveModel(cat, "m", nil, MaxOn)
		if err != nil || len(on.Params) != 1 || on.Params[0].Value != c.on {
			t.Errorf("%s：打开应写 %q，得到 %+v err=%v", c.name, c.on, on, err)
		}
	}
}

func TestResolveModelAmbiguousMaxValuesRefuseToGuess(t *testing.T) {
	cases := map[string]string{
		"取值认不出":    `{"id":"max","values":[{"value":"low"},{"value":"high"}]}`,
		"两个「关闭」写法": `{"id":"max","values":[{"value":"false"},{"value":"off"},{"value":"true"}]}`,
		"只有「打开」":   `{"id":"max","values":[{"value":"true"}]}`,
	}
	for name, p := range cases {
		cat := mustCatalog(t, `{"items":[{"id":"m","parameters":[`+p+`]}]}`)
		_, _, err := ResolveModel(cat, "m", nil, MaxOff)
		var me *ModelError
		if !errors.As(err, &me) || !strings.Contains(me.Msg, "--model-param max=") {
			t.Errorf("%s：应拒绝并提示 --model-param：%v", name, err)
		}
	}
}

func TestResolveModelNoMaxParam(t *testing.T) {
	cat := mustCatalog(t, sampleCatalog)
	sel, notes, err := ResolveModel(cat, "plain-model", nil, MaxOff)
	if err != nil || len(sel.Params) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "没有 Max") {
		t.Errorf("没有 Max 参数时关闭无事可做：%+v %q %v", sel, notes, err)
	}
	_, _, err = ResolveModel(cat, "plain-model", nil, MaxOn)
	var me *ModelError
	if !errors.As(err, &me) || !strings.Contains(me.Msg, "没有 Max 参数") {
		t.Errorf("--max on 而模型没有 Max 参数应拒绝：%v", err)
	}
}

func TestResolveModelTwoMaxLikeParamsRefuse(t *testing.T) {
	cat := mustCatalog(t, `{"items":[{"id":"m","parameters":[{"id":"max","values":[{"value":"true"},{"value":"false"}]},{"id":"x","displayName":"Max Mode","values":[{"value":"on"},{"value":"off"}]}]}]}`)
	_, _, err := ResolveModel(cat, "m", nil, MaxOff)
	if err == nil || !strings.Contains(err.Error(), "多个像 Max 的参数") {
		t.Errorf("应拒绝：%v", err)
	}
}

func TestResolveModelNotMistakingMaxTokensForMax(t *testing.T) {
	cat := mustCatalog(t, `{"items":[{"id":"m","parameters":[{"id":"max_tokens","displayName":"Maximum Tokens","values":[{"value":"1000"},{"value":"2000"}]}]}]}`)
	sel, notes, err := ResolveModel(cat, "m", nil, MaxOff)
	if err != nil || len(sel.Params) != 0 || !strings.Contains(strings.Join(notes, ""), "没有 Max") {
		t.Errorf("max_tokens 不是 Max 开关：%+v %q %v", sel, notes, err)
	}
}

func TestResolveModelExplicitParams(t *testing.T) {
	cat := mustCatalog(t, sampleCatalog)
	// 显式的非 Max 参数原样写入，Max 仍然自动关闭；结果按 id 排序。
	sel, _, err := ResolveModel(cat, "composer-2", []ModelParam{{ID: "zeta", Value: "1"}, {ID: "effort", Value: "high"}}, MaxOff)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range sel.Params {
		ids = append(ids, p.ID+"="+p.Value)
	}
	if got := strings.Join(ids, ","); got != "effort=high,max=false,zeta=1" {
		t.Errorf("参数 = %s", got)
	}
	// 显式给了 Max：以它为准，不再自动处理。
	sel, notes, err := ResolveModel(cat, "composer-2", []ModelParam{{ID: "max", Value: "off"}}, MaxOff)
	if err != nil || len(sel.Params) != 1 || sel.Params[0].Value != "off" || !strings.Contains(strings.Join(notes, ""), "显式指定") {
		t.Errorf("显式 Max：%+v %q %v", sel, notes, err)
	}
	// 与 --max 冲突才报错。
	if _, _, err = ResolveModel(cat, "composer-2", []ModelParam{{ID: "max", Value: "true"}}, MaxOff); err == nil || !strings.Contains(err.Error(), "冲突") {
		t.Errorf("--model-param max=true 与默认关闭冲突应报错：%v", err)
	}
	if _, _, err = ResolveModel(cat, "composer-2", []ModelParam{{ID: "max", Value: "true"}}, MaxOn); err != nil {
		t.Errorf("一致不应报错：%v", err)
	}
	// 取值不是开关写法（认不出冲突与否）：放行，交给 SDK 校验。
	if _, _, err = ResolveModel(cat, "composer-2", []ModelParam{{ID: "max", Value: "weird"}}, MaxOff); err != nil {
		t.Errorf("认不出的取值应原样放行：%v", err)
	}
}

func TestResolveModelDoesNotMutateCallerSlice(t *testing.T) {
	cat := mustCatalog(t, sampleCatalog)
	explicit := []ModelParam{{ID: "effort", Value: "low"}}
	if _, _, err := ResolveModel(cat, "composer-2", explicit, MaxOff); err != nil {
		t.Fatal(err)
	}
	if len(explicit) != 1 || explicit[0].ID != "effort" {
		t.Errorf("调用方的切片不应被改动：%+v", explicit)
	}
}

func TestResolveModelLookup(t *testing.T) {
	cat := mustCatalog(t, sampleCatalog)
	if sel, _, err := ResolveModel(cat, "mixed-case", nil, MaxOff); err != nil || sel.ID != "Mixed-Case" {
		t.Errorf("大小写不同但唯一应认：%+v %v", sel, err)
	}
	dup := mustCatalog(t, `{"items":[{"id":"Ab"},{"id":"aB"}]}`)
	if _, _, err := ResolveModel(dup, "AB", nil, MaxOff); err == nil {
		t.Errorf("大小写不同且不唯一应拒绝")
	}
	if sel, _, err := ResolveModel(dup, "Ab", nil, MaxOff); err != nil || sel.ID != "Ab" {
		t.Errorf("精确匹配优先：%+v %v", sel, err)
	}
	_, _, err := ResolveModel(cat, "nope", nil, MaxOff)
	if err == nil || !strings.Contains(err.Error(), "composer-2") || !strings.Contains(err.Error(), "models 子命令") {
		t.Errorf("找不到应列出可用的并提示 models：%v", err)
	}
	if _, _, err := ResolveModel(nil, "x", nil, MaxOff); err == nil || !strings.Contains(err.Error(), "目录是空的") {
		t.Errorf("空目录：%v", err)
	}
	if _, _, err := ResolveModel(cat, "  ", nil, MaxOff); err == nil || !strings.Contains(err.Error(), "没有指定模型") {
		t.Errorf("空模型：%v", err)
	}
}

func TestResolveModelNotFoundListIsBounded(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"items":[`)
	for i := 0; i < 40; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"id":"model-` + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `"}`)
	}
	sb.WriteString(`]}`)
	_, _, err := ResolveModel(mustCatalog(t, sb.String()), "zzz", nil, MaxOff)
	if err == nil || !strings.Contains(err.Error(), "等共 40 个") {
		t.Errorf("过长的列表应截断并写明总数：%v", err)
	}
}

func TestParseMaxMode(t *testing.T) {
	for in, want := range map[string]MaxMode{"": MaxOff, " off ": MaxOff, "false": MaxOff, "0": MaxOff, "NO": MaxOff, "on": MaxOn, "TRUE": MaxOn, "1": MaxOn, "yes": MaxOn, "enabled": MaxOn} {
		got, err := ParseMaxMode(in)
		if err != nil || got != want {
			t.Errorf("ParseMaxMode(%q) = %v, %v，期望 %v", in, got, err, want)
		}
	}
	for _, in := range []string{"max", "maybe", "2", "none"} {
		if _, err := ParseMaxMode(in); err == nil {
			t.Errorf("ParseMaxMode(%q) 应报错", in)
		}
	}
	if MaxOff.String() != "off" || MaxOn.String() != "on" {
		t.Errorf("String()")
	}
}

func TestParseModelParam(t *testing.T) {
	if p, err := ParseModelParam(" effort = high "); err != nil || p != (ModelParam{ID: "effort", Value: "high"}) {
		t.Errorf("%+v %v", p, err)
	}
	for _, bad := range []string{"", "noequals", "=v", "id=", "bad id=1", "a=" + strings.Repeat("x", 200), "a=b\nc", "-x=1"} {
		if _, err := ParseModelParam(bad); err == nil {
			t.Errorf("ParseModelParam(%q) 应报错", bad)
		}
	}
	ps, err := ParseModelParams("a=1, b=2,,c=x=y")
	if err != nil || len(ps) != 3 || ps[2] != (ModelParam{ID: "c", Value: "x=y"}) {
		t.Errorf("ParseModelParams：%+v %v", ps, err)
	}
	if _, err := ParseModelParams("a=1,bad"); err == nil {
		t.Errorf("列表里有坏项应报错")
	}
	if ps, err := ParseModelParams(""); err != nil || len(ps) != 0 {
		t.Errorf("空串应得空列表")
	}
}

func TestModelErrorClassifiedAsNonRetriableInvalidArgument(t *testing.T) {
	_, _, err := ResolveModel(nil, "x", nil, MaxOff)
	f := Classify(err)
	if f.Category != CatNonRetriable || f.Code != "invalid_argument" {
		t.Errorf("%+v", f)
	}
}
