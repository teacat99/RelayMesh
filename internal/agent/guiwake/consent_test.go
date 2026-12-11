package guiwake

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 同意文件是 GUI 唤醒唯一的开关：这里的测试把「写错一个字就关闭」「只有本机能开」「改了立刻生效」这些性质锁住。

const goodEndpoint = "http://127.0.0.1:9222"

func writeRaw(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(ConsentPath(dir), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func consentCode(t *testing.T, err error) string {
	t.Helper()
	var ce *ConsentError
	if !errors.As(err, &ce) {
		t.Fatalf("想要 *ConsentError，得到 %T：%v", err, err)
	}
	return ce.Code
}

func ptr[T any](v T) *T { return &v }

func TestParseEndpoint(t *testing.T) {
	good := map[string]int{
		"http://127.0.0.1:9222":  9222,
		"http://127.0.0.1:1":     1,
		"http://127.0.0.1:65535": 65535,
	}
	for in, want := range good {
		got, err := ParseEndpoint(in)
		if err != nil || got != want {
			t.Errorf("ParseEndpoint(%q) = %d, %v；想要 %d", in, got, err, want)
		}
	}
	bad := []string{
		"", "http://localhost:9222", "http://[::1]:9222", "https://127.0.0.1:9222", "HTTP://127.0.0.1:9222",
		"http://127.0.0.1:9222/", "http://127.0.0.1:9222/json", "http://127.0.0.1:9222?x=1", "http://127.0.0.1",
		"http://127.0.0.1:", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://127.0.0.1:09222",
		"http://127.0.0.1:123456", "http://user@127.0.0.1:9222", "http://0.0.0.0:9222", "http://127.0.0.2:9222",
		"http://192.168.1.5:9222", " http://127.0.0.1:9222", "http://127.0.0.1:9222 ", "http://127.0.0.1:9222\n",
		"http://127.0.0.1:92 22", "http://127.0.0.1:-1", "http://127.0.0.1:0x10",
	}
	for _, in := range bad {
		if got, err := ParseEndpoint(in); err == nil {
			t.Errorf("ParseEndpoint(%q) 应该拒绝，却得到端口 %d", in, got)
		}
	}
}

func TestResolve_Defaults(t *testing.T) {
	r, err := Consent{Enabled: true, Endpoint: goodEndpoint}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if r.Port != 9222 || r.Endpoint != goodEndpoint {
		t.Fatalf("端点不对：%+v", r)
	}
	// 缺省只读：不写 allow 就只能 probe
	if !r.Allows(termproto.GuiOpProbe) || r.Allows(termproto.GuiOpResume) || r.Allows(termproto.GuiOpNew) {
		t.Fatalf("缺省应该只允许 probe：%v", r.Allow)
	}
	if r.AllowList() != "probe" {
		t.Fatalf("AllowList=%q", r.AllowList())
	}
	if r.Title != DefaultPageTitle || r.URLRegexp.String() != DefaultPageURLPattern {
		t.Fatalf("页面识别规则缺省值不对：%q %q", r.Title, r.URLRegexp)
	}
	if !r.RestoreAfterResume || r.RestoreAfterNew {
		t.Fatalf("还原选择的缺省值不对：resume=%v new=%v", r.RestoreAfterResume, r.RestoreAfterNew)
	}
	if r.Selectors != DefaultSelectors() {
		t.Fatalf("没有覆盖时应该就是内置选择器")
	}
}

func TestResolve_AllowIsCanonicalAndRestoreFlagsCanBeSet(t *testing.T) {
	r, err := Consent{Enabled: true, Endpoint: goodEndpoint, Allow: []string{"new", "resume", "probe", "resume"},
		RestoreAfterResume: ptr(false), RestoreAfterNew: ptr(true)}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if got := r.AllowList(); got != "probe,resume,new" {
		t.Fatalf("AllowList=%q，应该是规范顺序且去重", got)
	}
	if r.RestoreAfterResume || !r.RestoreAfterNew {
		t.Fatalf("还原选择的开关没有生效：resume=%v new=%v", r.RestoreAfterResume, r.RestoreAfterNew)
	}
}

func TestResolve_PageOverrides(t *testing.T) {
	r, err := Consent{Enabled: true, Endpoint: goodEndpoint, Page: &PageSpec{Title: "Agents", URLPattern: `^file://`}}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "Agents" || !r.URLRegexp.MatchString("file:///x") || r.URLRegexp.MatchString("http://x") {
		t.Fatalf("页面覆盖没有生效：%q %q", r.Title, r.URLRegexp)
	}
	// 只覆盖一项，另一项保持缺省
	r, err = Consent{Enabled: true, Endpoint: goodEndpoint, Page: &PageSpec{Title: "Agents"}}.Resolve()
	if err != nil || r.URLRegexp.String() != DefaultPageURLPattern {
		t.Fatalf("只覆盖标题时地址规则应保持缺省：%v %v", r, err)
	}
}

func TestResolve_Rejections(t *testing.T) {
	long := strings.Repeat("a", maxSelectorBytes+1)
	cases := []struct {
		name string
		c    Consent
		code string
	}{
		{"没有端点", Consent{Enabled: true}, termproto.GuiErrBadEndpoint},
		{"端点是 localhost", Consent{Enabled: true, Endpoint: "http://localhost:9222"}, termproto.GuiErrBadEndpoint},
		{"未知动作", Consent{Enabled: true, Endpoint: goodEndpoint, Allow: []string{"probe", "delete"}}, termproto.GuiErrDisabled},
		{"空动作名", Consent{Enabled: true, Endpoint: goodEndpoint, Allow: []string{""}}, termproto.GuiErrDisabled},
		{"动作名大小写不对", Consent{Enabled: true, Endpoint: goodEndpoint, Allow: []string{"Resume"}}, termproto.GuiErrDisabled},
		{"未知的选择器键", Consent{Enabled: true, Endpoint: goodEndpoint, Selectors: map[string]string{"nope": "x"}}, termproto.GuiErrSelectorInvalid},
		{"空的选择器值", Consent{Enabled: true, Endpoint: goodEndpoint, Selectors: map[string]string{"row": ""}}, termproto.GuiErrSelectorInvalid},
		{"选择器值过长", Consent{Enabled: true, Endpoint: goodEndpoint, Selectors: map[string]string{"row": long}}, termproto.GuiErrSelectorInvalid},
		{"页面标题过长", Consent{Enabled: true, Endpoint: goodEndpoint, Page: &PageSpec{Title: long}}, termproto.GuiErrDisabled},
		{"页面地址规则过长", Consent{Enabled: true, Endpoint: goodEndpoint, Page: &PageSpec{URLPattern: long}}, termproto.GuiErrDisabled},
		{"页面地址规则不是正则", Consent{Enabled: true, Endpoint: goodEndpoint, Page: &PageSpec{URLPattern: "("}}, termproto.GuiErrDisabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := c.c.Resolve()
			if err == nil {
				t.Fatalf("应该被拒绝，却得到 %+v", r)
			}
			if got := consentCode(t, err); got != c.code {
				t.Fatalf("错误码=%q，想要 %q（%v）", got, c.code, err)
			}
		})
	}
}

func TestLoadConsent_MissingAndDisabledAreNormalStates(t *testing.T) {
	if _, err := LoadConsent(""); !errors.Is(err, ErrConsentMissing) {
		t.Fatalf("数据目录为空：%v", err)
	}
	dir := t.TempDir()
	if _, err := LoadConsent(dir); !errors.Is(err, ErrConsentMissing) {
		t.Fatalf("没有文件：%v", err)
	}
	for _, body := range []string{
		`{"enabled":false,"endpoint":"` + goodEndpoint + `","allow":["resume"]}`,
		`{}`,
		`{"endpoint":"` + goodEndpoint + `"}`,
	} {
		writeRaw(t, dir, body)
		if _, err := LoadConsent(dir); !errors.Is(err, ErrConsentDisabled) {
			t.Fatalf("%s：想要 ErrConsentDisabled，得到 %v", body, err)
		}
	}
}

func TestLoadConsent_StrictParsing(t *testing.T) {
	ok := `{"enabled":true,"endpoint":"` + goodEndpoint + `","allow":["probe","resume"]}`
	cases := []struct {
		name, body, code string
	}{
		{"未知字段（写错键名）", `{"enabled":true,"endpoint":"` + goodEndpoint + `","alow":["new"]}`, termproto.GuiErrDisabled},
		{"页面里的未知字段", `{"enabled":true,"endpoint":"` + goodEndpoint + `","page":{"titel":"x"}}`, termproto.GuiErrDisabled},
		{"尾随第二个对象", ok + ` {"enabled":true}`, termproto.GuiErrDisabled},
		{"尾随垃圾", ok + `x`, termproto.GuiErrDisabled},
		{"不是 JSON", `enabled: true`, termproto.GuiErrDisabled},
		{"空文件", ``, termproto.GuiErrDisabled},
		{"数组", `[]`, termproto.GuiErrDisabled},
		{"allow 的类型不对", `{"enabled":true,"endpoint":"` + goodEndpoint + `","allow":"resume"}`, termproto.GuiErrDisabled},
		{"启用但没有端点", `{"enabled":true}`, termproto.GuiErrBadEndpoint},
		{"端点不是回环地址", `{"enabled":true,"endpoint":"http://192.168.1.5:9222"}`, termproto.GuiErrBadEndpoint},
		{"allow 里有未知动作", `{"enabled":true,"endpoint":"` + goodEndpoint + `","allow":["probe","reboot"]}`, termproto.GuiErrDisabled},
		{"选择器键写错", `{"enabled":true,"endpoint":"` + goodEndpoint + `","selectors":{"rows":"x"}}`, termproto.GuiErrSelectorInvalid},
		{"文件过大", `{"enabled":true,"endpoint":"` + goodEndpoint + `","pad":"` + strings.Repeat("a", maxConsentBytes) + `"}`, termproto.GuiErrDisabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeRaw(t, dir, c.body)
			r, err := LoadConsent(dir)
			if err == nil {
				t.Fatalf("应该被拒绝，却得到 %+v", r)
			}
			if got := consentCode(t, err); got != c.code {
				t.Fatalf("错误码=%q，想要 %q（%v）", got, c.code, err)
			}
		})
	}
	// 对照：一份正常的文件确实能读
	dir := t.TempDir()
	writeRaw(t, dir, ok)
	r, err := LoadConsent(dir)
	if err != nil || r.Port != 9222 || !r.Allows(termproto.GuiOpResume) || r.Allows(termproto.GuiOpNew) {
		t.Fatalf("正常文件读不出来：%+v %v", r, err)
	}
}

// 大小上限要被单独测到：超限的内容本身是一份合法的 JSON，后面只是跟着空白，「过大」才是唯一的拒绝理由——
// 不会被「JSON 被截断」「有未知字段」之类别的原因顶替（上面表里那条「文件过大」带着未知字段，
// 变异检查里「把两道大小检查都拿掉」它照样能过）。边界两侧各测一次：恰好等于上限接受，超过一点和超过很多都拒绝。
func TestLoadConsent_TheSizeLimitIsTheOnlyReasonForRejection(t *testing.T) {
	base := `{"enabled":true,"endpoint":"` + goodEndpoint + `"}`
	padTo := func(n int) string { return base + strings.Repeat(" ", n-len(base)) }

	dir := t.TempDir()
	writeRaw(t, dir, padTo(maxConsentBytes))
	if r, err := LoadConsent(dir); err != nil || r.Port != 9222 {
		t.Fatalf("恰好等于上限的合法文件应当被接受：%+v %v", r, err)
	}
	for _, n := range []int{maxConsentBytes + 1, maxConsentBytes * 2} {
		writeRaw(t, dir, padTo(n))
		r, err := LoadConsent(dir)
		if err == nil {
			t.Fatalf("%d 字节（上限 %d）应当被拒绝，却得到 %+v", n, maxConsentBytes, r)
		}
		if got := consentCode(t, err); got != termproto.GuiErrDisabled {
			t.Fatalf("%d 字节：错误码=%q（%v）", n, got, err)
		}
	}
	// ReadConsent（`status` / 重新开启时读原始内容）同样受这个上限约束。
	if _, err := ReadConsent(dir); err == nil {
		t.Fatal("ReadConsent 也不该接受超限的文件")
	}
}

func TestLoadConsent_RejectsSymlinkAndDirectory(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(real, []byte(`{"enabled":true,"endpoint":"`+goodEndpoint+`","allow":["new"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, ConsentPath(dir)); err != nil {
		t.Skipf("这个环境不能建符号链接：%v", err)
	}
	if _, err := LoadConsent(dir); err == nil || consentCode(t, err) != termproto.GuiErrDisabled {
		t.Fatalf("符号链接应当被拒绝：%v", err)
	}

	dir2 := t.TempDir()
	if err := os.Mkdir(ConsentPath(dir2), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConsent(dir2); err == nil || consentCode(t, err) != termproto.GuiErrDisabled {
		t.Fatalf("目录应当被拒绝：%v", err)
	}
}

func TestLoadConsent_EveryCallRereadsTheFile(t *testing.T) {
	dir := t.TempDir()
	on := `{"enabled":true,"endpoint":"` + goodEndpoint + `","allow":["resume"]}`
	writeRaw(t, dir, on)
	if r, err := LoadConsent(dir); err != nil || !r.Allows(termproto.GuiOpResume) {
		t.Fatalf("第一次：%+v %v", r, err)
	}
	writeRaw(t, dir, `{"enabled":true,"endpoint":"`+goodEndpoint+`","allow":["probe"]}`)
	if r, err := LoadConsent(dir); err != nil || r.Allows(termproto.GuiOpResume) {
		t.Fatalf("收窄授权应当立刻生效：%+v %v", r, err)
	}
	writeRaw(t, dir, `{"enabled":false}`)
	if _, err := LoadConsent(dir); !errors.Is(err, ErrConsentDisabled) {
		t.Fatalf("关闭应当立刻生效：%v", err)
	}
	if err := os.Remove(ConsentPath(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConsent(dir); !errors.Is(err, ErrConsentMissing) {
		t.Fatalf("删除应当立刻生效：%v", err)
	}
}

func TestWriteConsent_RoundTripPermissionsAndNoLeftovers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sub", "data")
	c := Consent{Enabled: true, Endpoint: goodEndpoint, Allow: []string{"probe", "resume", "new"},
		Selectors: map[string]string{"newAgent": `button[aria-label="New agent"]`},
		Page:      &PageSpec{Title: "Cursor Agents"}, RestoreAfterNew: ptr(true)}
	for i := 0; i < 3; i++ { // 重复写：覆盖旧文件，不留临时文件
		if err := WriteConsent(dir, c); err != nil {
			t.Fatal(err)
		}
	}
	// 写出去的内容必须能被严格解析器读回来（omitempty / 字段名没有写歪）
	r, err := LoadConsent(dir)
	if err != nil {
		t.Fatalf("写出的文件读不回来：%v", err)
	}
	if r.AllowList() != "probe,resume,new" || r.Selectors.NewAgent != `button[aria-label="New agent"]` || !r.RestoreAfterNew {
		t.Fatalf("读回来的内容不对：%+v", r)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != ConsentFileName {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("数据目录里应该只有同意文件，得到 %v", names)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(ConsentPath(dir))
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("同意文件权限=%v，应为 0600", st.Mode().Perm())
		}
		ds, _ := os.Stat(dir)
		if ds.Mode().Perm() != 0o700 {
			t.Fatalf("新建的数据目录权限=%v，应为 0700", ds.Mode().Perm())
		}
	}
}

func TestWriteConsent_ValidatesBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	if err := WriteConsent(dir, Consent{Enabled: true, Endpoint: "http://localhost:9222"}); err == nil {
		t.Fatal("无效内容不应该写进去")
	}
	if _, err := os.Stat(ConsentPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("无效内容写入失败后不应留下文件：%v", err)
	}
	// 已有的有效文件不会被一次无效写入破坏
	if err := WriteConsent(dir, Consent{Enabled: true, Endpoint: goodEndpoint, Allow: []string{"resume"}}); err != nil {
		t.Fatal(err)
	}
	if err := WriteConsent(dir, Consent{Enabled: true, Endpoint: goodEndpoint, Allow: []string{"nuke"}}); err == nil {
		t.Fatal("未知动作不应该写进去")
	}
	if r, err := LoadConsent(dir); err != nil || !r.Allows(termproto.GuiOpResume) {
		t.Fatalf("旧文件被破坏了：%+v %v", r, err)
	}
	if err := WriteConsent("", Consent{Enabled: true, Endpoint: goodEndpoint}); err == nil {
		t.Fatal("数据目录为空应当报错")
	}
}

func TestRemoveConsent(t *testing.T) {
	dir := t.TempDir()
	if err := WriteConsent(dir, Consent{Enabled: true, Endpoint: goodEndpoint}); err != nil {
		t.Fatal(err)
	}
	if err := RemoveConsent(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConsent(dir); !errors.Is(err, ErrConsentMissing) {
		t.Fatalf("删除后应当是没开启：%v", err)
	}
	if err := RemoveConsent(dir); err != nil {
		t.Fatalf("文件本来就不存在不算错：%v", err)
	}
	if err := RemoveConsent(""); err == nil {
		t.Fatal("数据目录为空应当报错")
	}
}

func TestStatus_ReportsOnlyAValidEnabledConsent(t *testing.T) {
	dir := t.TempDir()
	if mode, ops := Status(dir); mode != termproto.GuiWakeOff || ops != "" {
		t.Fatalf("没有文件：%q %q", mode, ops)
	}
	writeRaw(t, dir, `{"enabled":true,"endpoint":"`+goodEndpoint+`","allow":["resume","probe"]}`)
	if mode, ops := Status(dir); mode != termproto.GuiWakeOn || ops != "probe,resume" {
		t.Fatalf("已开启：%q %q", mode, ops)
	}
	writeRaw(t, dir, `{"enabled":false,"endpoint":"`+goodEndpoint+`","allow":["resume"]}`)
	if mode, ops := Status(dir); mode != termproto.GuiWakeOff || ops != "" {
		t.Fatalf("已关闭：%q %q", mode, ops)
	}
	writeRaw(t, dir, `{"enabled":true,"endpoint":"http://localhost:9222","allow":["resume"]}`)
	if mode, ops := Status(dir); mode != termproto.GuiWakeOff || ops != "" {
		t.Fatalf("无效的文件不能自报为已开启：%q %q", mode, ops)
	}
}

// maintain 是实验档位：缺省 off；只认 off / observe，写错整份文件无效（GUI 唤醒关闭），不会悄悄变成别的意思。
func TestResolve_MaintainDefaultsOffAndRejectsTypos(t *testing.T) {
	r, err := Consent{Enabled: true, Endpoint: goodEndpoint}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if r.Maintain != MaintainOff || r.Observes() {
		t.Fatalf("缺省应当是 off：%q", r.Maintain)
	}
	for in, want := range map[string]string{"": MaintainOff, "off": MaintainOff, "observe": MaintainObserve} {
		r, err := Consent{Enabled: true, Endpoint: goodEndpoint, Maintain: in}.Resolve()
		if err != nil || r.Maintain != want || r.Observes() != (want == MaintainObserve) {
			t.Errorf("maintain=%q → %+v, %v；想要 %q", in, r, err, want)
		}
	}
	for _, bad := range []string{"Observe", "OFF", "observe ", " observe", "on", "true", "act", "heal", "observed", "observe,act"} {
		_, err := Consent{Enabled: true, Endpoint: goodEndpoint, Maintain: bad}.Resolve()
		if err == nil {
			t.Errorf("maintain=%q 应当被拒绝", bad)
			continue
		}
		if consentCode(t, err) != termproto.GuiErrDisabled || !strings.Contains(err.Error(), "off") || !strings.Contains(err.Error(), "observe") {
			t.Errorf("maintain=%q 的错误应当说明可选值：%v", bad, err)
		}
	}
}

func TestLoadConsent_MaintainFromFile(t *testing.T) {
	dir := t.TempDir()
	writeRaw(t, dir, `{"enabled":true,"endpoint":"`+goodEndpoint+`","maintain":"observe"}`)
	r, err := LoadConsent(dir)
	if err != nil || !r.Observes() {
		t.Fatalf("observe 应当读到：%+v, %v", r, err)
	}
	writeRaw(t, dir, `{"enabled":true,"endpoint":"`+goodEndpoint+`"}`)
	if r, err := LoadConsent(dir); err != nil || r.Observes() {
		t.Fatalf("不写 maintain 就是 off：%+v, %v", r, err)
	}
	for _, bad := range []string{
		`"maintain":"obsrve"`, `"maintain":"Observe"`, `"maintain":true`, `"maintain":1`, `"maintain":null,"maintian":"observe"`,
	} {
		writeRaw(t, dir, `{"enabled":true,"endpoint":"`+goodEndpoint+`",`+bad+`}`)
		_, err := LoadConsent(dir)
		if err == nil {
			t.Errorf("%s 应当让同意文件无效", bad)
			continue
		}
		if consentCode(t, err) != termproto.GuiErrDisabled {
			t.Errorf("%s：错误码 = %v", bad, err)
		}
	}
}

func TestWriteConsent_RoundTripsMaintain(t *testing.T) {
	dir := t.TempDir()
	if err := WriteConsent(dir, Consent{Enabled: true, Endpoint: goodEndpoint, Allow: []string{termproto.GuiOpProbe}, Maintain: MaintainObserve}); err != nil {
		t.Fatal(err)
	}
	c, err := ReadConsent(dir)
	if err != nil || c.Maintain != MaintainObserve {
		t.Fatalf("读回 = %+v, %v", c, err)
	}
	data, _ := os.ReadFile(ConsentPath(dir))
	if !strings.Contains(string(data), `"maintain": "observe"`) {
		t.Errorf("同意文件里应当看得见 maintain：%s", data)
	}

	// 不用 maintain 的人，文件里不出现这个键（与升级前的格式一致）
	other := t.TempDir()
	if err := WriteConsent(other, Consent{Enabled: true, Endpoint: goodEndpoint}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(ConsentPath(other)); strings.Contains(string(data), "maintain") {
		t.Errorf("没设 maintain 就不该写这个键：%s", data)
	}

	// 无效取值写不进去，已有的文件也不被破坏
	if err := WriteConsent(dir, Consent{Enabled: true, Endpoint: goodEndpoint, Maintain: "act"}); err == nil {
		t.Fatal("无效 maintain 不该写成功")
	}
	if c, err := ReadConsent(dir); err != nil || c.Maintain != MaintainObserve {
		t.Errorf("失败的写入不该动原文件：%+v, %v", c, err)
	}
}
