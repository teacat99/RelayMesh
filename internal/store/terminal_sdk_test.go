package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
)

func TestSDKSettingsDefaultsAndRoundTrip(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	got, err := st.GetTerminalSDKSettings(ctx)
	if err != nil || len(got.Mirrors) != 0 || got.Detect != SDKDetectAuto || got.HubURL != "" {
		t.Fatalf("从未设置时应是零值（没有镜像、自动检测开、地址为空）: %+v err=%v", got, err)
	}

	// 三项分别保存，互不覆盖（读—改—写）。
	if _, err := st.UpdateTerminalSDKSettings(ctx, func(s *TerminalSDKSettings) {
		s.Mirrors = []SDKMirror{{Name: "fast", Prefix: "https://mirror.example.com/gh"}}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTerminalSDKSettings(ctx, func(s *TerminalSDKSettings) { s.Detect = "OFF" }); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTerminalSDKSettings(ctx, func(s *TerminalSDKSettings) { s.HubURL = " https://hub.example.com/relay/ " }); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetTerminalSDKSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mirrors) != 1 || got.Mirrors[0] != (SDKMirror{Name: "fast", Prefix: "https://mirror.example.com/gh/"}) {
		t.Fatalf("镜像应保留并补上末尾斜杠: %+v", got.Mirrors)
	}
	if got.Detect != SDKDetectOff || got.HubURL != "https://hub.example.com/relay" {
		t.Fatalf("检测开关与地址应同时保留且规整: %+v", got)
	}

	// 「auto」与空串都是默认（开）。
	if _, err := st.UpdateTerminalSDKSettings(ctx, func(s *TerminalSDKSettings) { s.Detect = "auto" }); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.GetTerminalSDKSettings(ctx); got.Detect != SDKDetectAuto {
		t.Fatalf("auto 应存成默认: %+v", got)
	}
}

func TestSDKSettingsInvalidUpdateIsRejectedAndKeepsTheOldValue(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalSDKSettings(ctx, func(s *TerminalSDKSettings) {
		s.Mirrors = []SDKMirror{{Name: "keep", Prefix: "https://keep.example.com/"}}
	}); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*TerminalSDKSettings){
		"镜像名为空":  func(s *TerminalSDKSettings) { s.Mirrors = []SDKMirror{{Name: "", Prefix: "https://a.example.com/"}} },
		"镜像名含空格": func(s *TerminalSDKSettings) { s.Mirrors = []SDKMirror{{Name: "a b", Prefix: "https://a.example.com/"}} },
		"保留名 github": func(s *TerminalSDKSettings) {
			s.Mirrors = []SDKMirror{{Name: "GitHub", Prefix: "https://a.example.com/"}}
		},
		"保留名 auto": func(s *TerminalSDKSettings) {
			s.Mirrors = []SDKMirror{{Name: "auto", Prefix: "https://a.example.com/"}}
		},
		"前缀是 http": func(s *TerminalSDKSettings) { s.Mirrors = []SDKMirror{{Name: "a", Prefix: "http://a.example.com/"}} },
		"前缀是 IP":   func(s *TerminalSDKSettings) { s.Mirrors = []SDKMirror{{Name: "a", Prefix: "https://10.0.0.1/"}} },
		"前缀带查询串": func(s *TerminalSDKSettings) {
			s.Mirrors = []SDKMirror{{Name: "a", Prefix: "https://a.example.com/?t=1"}}
		},
		"重名（不分大小写）": func(s *TerminalSDKSettings) {
			s.Mirrors = []SDKMirror{{Name: "a", Prefix: "https://a.example.com/"}, {Name: "A", Prefix: "https://b.example.com/"}}
		},
		"镜像太多": func(s *TerminalSDKSettings) {
			s.Mirrors = nil
			for i := 0; i < MaxSDKMirrors+1; i++ {
				s.Mirrors = append(s.Mirrors, SDKMirror{Name: "m" + strings.Repeat("x", i), Prefix: "https://a.example.com/"})
			}
		},
		"检测开关乱写":    func(s *TerminalSDKSettings) { s.Detect = "sometimes" },
		"地址不是 http": func(s *TerminalSDKSettings) { s.HubURL = "ftp://hub.example.com" },
		"地址带账号":     func(s *TerminalSDKSettings) { s.HubURL = "https://u:p@hub.example.com" },
	}
	for name, mut := range bad {
		if _, err := st.UpdateTerminalSDKSettings(ctx, mut); !errors.Is(err, ErrInvalidSDKSettings) {
			t.Errorf("%s: 应拒绝并返回 ErrInvalidSDKSettings，得到 %v", name, err)
		}
	}
	got, _ := st.GetTerminalSDKSettings(ctx)
	if len(got.Mirrors) != 1 || got.Mirrors[0].Name != "keep" {
		t.Fatalf("被拒绝的更新不该改动已有设置: %+v", got)
	}
}

func TestChangeSDKSettingsLetsTheCallbackSeeTheStoredValueAndRefuse(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalSDKSettings(ctx, func(s *TerminalSDKSettings) {
		s.Mirrors = []SDKMirror{{Name: "keep", Prefix: "https://keep.example.com/"}}
		s.Detect = SDKDetectOff
	}); err != nil {
		t.Fatal(err)
	}

	// 回调能看到库里现在的值，也可以拒绝：错误原样返回，它做过的修改一个字都不落库。
	refuse := errors.New("回调拒绝了")
	var seen TerminalSDKSettings
	_, err := st.ChangeTerminalSDKSettings(ctx, func(cur *TerminalSDKSettings) error {
		seen = *cur
		cur.Detect = SDKDetectAuto
		cur.HubURL = "https://hub.example.com"
		return refuse
	})
	if err != refuse {
		t.Fatalf("回调的错误应原样返回，得到 %v", err)
	}
	if len(seen.Mirrors) != 1 || seen.Mirrors[0].Name != "keep" || seen.Detect != SDKDetectOff {
		t.Fatalf("回调应看到库里现在的值: %+v", seen)
	}
	got, _ := st.GetTerminalSDKSettings(ctx)
	if got.Detect != SDKDetectOff || got.HubURL != "" || len(got.Mirrors) != 1 {
		t.Fatalf("被拒绝的修改不该落库: %+v", got)
	}

	// 回调不拒绝时与 Update 一样：规整、校验、保存，并返回保存后的值。
	saved, err := st.ChangeTerminalSDKSettings(ctx, func(cur *TerminalSDKSettings) error {
		cur.HubURL = " https://hub.example.com/relay/ "
		return nil
	})
	if err != nil || saved.HubURL != "https://hub.example.com/relay" || len(saved.Mirrors) != 1 || saved.Detect != SDKDetectOff {
		t.Fatalf("保存后的值应是规整过的、并保留没改的项: %+v err=%v", saved, err)
	}
	if got, _ = st.GetTerminalSDKSettings(ctx); got.HubURL != saved.HubURL || got.Detect != saved.Detect || len(got.Mirrors) != 1 || got.Mirrors[0] != saved.Mirrors[0] {
		t.Fatalf("库里的值应与返回值一致: %+v vs %+v", got, saved)
	}

	// 校验失败仍然是 ErrInvalidSDKSettings，并且不落库。
	if _, err := st.ChangeTerminalSDKSettings(ctx, func(cur *TerminalSDKSettings) error {
		cur.Detect = "sometimes"
		return nil
	}); !errors.Is(err, ErrInvalidSDKSettings) {
		t.Fatalf("校验不通过应返回 ErrInvalidSDKSettings，得到 %v", err)
	}
	if got, _ = st.GetTerminalSDKSettings(ctx); got.Detect != SDKDetectOff {
		t.Fatalf("校验失败不该落库: %+v", got)
	}
}

func TestSDKSettingsReadDropsTamperedMirrors(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	// 绕过 Validate 直接写库：模拟库被改坏。命令行里不能出现这些东西。
	raw := `{"mirrors":[{"name":"ok","prefix":"https://ok.example.com/"},{"name":"x'; rm -rf ~; '","prefix":"https://a.example.com/"},` +
		`{"name":"inj","prefix":"https://a.example.com/$(id)"},{"name":"http","prefix":"http://a.example.com/"}],"detect":"weird","hub_url":"javascript:alert(1)"}`
	if err := st.db.Save(&model.SystemSetting{Key: TerminalSDKKey, Value: raw}).Error; err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTerminalSDKSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mirrors) != 1 || got.Mirrors[0].Name != "ok" {
		t.Fatalf("坏条目应整条丢弃，只剩合法的: %+v", got.Mirrors)
	}
	if got.Detect != SDKDetectAuto || got.HubURL != "" {
		t.Fatalf("坏的检测开关与地址应回到默认: %+v", got)
	}
	// 库里不是 JSON：按零值处理，不报错。
	if err := st.db.Save(&model.SystemSetting{Key: TerminalSDKKey, Value: "not json"}).Error; err != nil {
		t.Fatal(err)
	}
	if got, err = st.GetTerminalSDKSettings(ctx); err != nil || len(got.Mirrors) != 0 {
		t.Fatalf("坏 JSON 应按零值处理: %+v err=%v", got, err)
	}
}

func TestNormalizeSDKHubURL(t *testing.T) {
	ok := map[string]string{
		"":                                  "",
		"  ":                                "",
		"https://hub.example.com":           "https://hub.example.com",
		"https://hub.example.com/":          "https://hub.example.com",
		"http://192.168.1.5:18775":          "http://192.168.1.5:18775",
		"http://127.0.0.1:18794/":           "http://127.0.0.1:18794",
		"https://hub.example.com/a/b/":      "https://hub.example.com/a/b",
		"https://[::1]:8443":                "https://[::1]:8443",
		"HTTPS://Hub.Example.com":           "https://Hub.Example.com",
		" https://hub.example.com:443/rm  ": "https://hub.example.com:443/rm",
		"https://hub.example.com\n":         "https://hub.example.com", // 两端的空白（含换行）只是被修剪，结果里没有它
	}
	for in, want := range ok {
		got, err := NormalizeSDKHubURL(in)
		if err != nil || got != want {
			t.Errorf("NormalizeSDKHubURL(%q) = %q, %v；期望 %q", in, got, err, want)
		}
	}
	bad := []string{
		"hub.example.com", "//hub.example.com", "ftp://hub.example.com", "https://", "https://u@hub.example.com", "https://u:p@hub.example.com",
		"https://hub.example.com?x=1", "https://hub.example.com/#f", "https://hub.example.com/a b", "https://hub.example.com/a'b",
		"https://hub.example.com/$(id)", "https://hub.example.com/a;b", "https://hub.example.com:0", "https://hub.example.com:70000",
		"https://hub_example.com", "https://hub.example.com/%27", "https://hub.example.com/..;/x", "mailto:a@b.c", "https://" + strings.Repeat("a", 300) + ".com",
		"https://hub.example.com/a\nb", "javascript:alert(1)", "https://hub.example.com/a\x00b",
	}
	for _, in := range bad {
		if got, err := NormalizeSDKHubURL(in); err == nil {
			t.Errorf("NormalizeSDKHubURL(%q) 应拒绝，却得到 %q", in, got)
		}
	}
}

// TestSDKMirrorRulesAreNeverLooserThanTheShims 把 Hub 的镜像校验与垫片自己的 bridgeinst.ParseMirror 逐条对照：
// 垫片遇到不合法的镜像会拒绝整条命令，所以 Hub 放行的必须垫片也放行（规整后的前缀一致）；
// Hub 额外多挡的只能是「会被单引号包裹进命令行」的危险字符，不能是别的。
func TestSDKMirrorRulesAreNeverLooserThanTheShims(t *testing.T) {
	names := []string{"fast", "-x", ".x", "_x", "A.b_c-1", strings.Repeat("n", 32), strings.Repeat("n", 33), "", " ", "a b", "github", "GITHUB", "auto", "Auto", "a=b", "名字", "a/b", "ok1"}
	prefixes := []string{
		"https://mirror.example.com/", "https://mirror.example.com", "https://mirror.example.com/gh", "https://mirror.example.com/gh/",
		"http://mirror.example.com/", "ftp://mirror.example.com/", "https://", "", " ", "mirror.example.com",
		"https://127.0.0.1/", "https://[::1]/", "https://localhost/", "https://x.localhost/", "https://x.local/", "https://x.internal/",
		"https://x.lan/", "https://x.home.arpa/", "https://x.localdomain/", "https://user:pw@mirror.example.com/", "https://mirror.example.com/?t=1",
		"https://mirror.example.com/#f", "https://mirror.example.com:8443/x/", "https://Mirror.Example.COM/", "https://mirror.example.com/a b/",
		"https://mirror.example.com/a'b/", "https://mirror.example.com/$(id)/", "https://mirror.example.com/`id`/", "https://mirror.example.com/a\\b/",
		"https://mirror.example.com/\"x/", "https://mirror.example.com/a\tb/", "https://mirror.example.com/%25x/", "https://x.example.com./",
		"https://mirror.example.com/" + strings.Repeat("a", 600),
	}
	forbidden := func(s string) bool {
		for _, r := range s {
			if r < 0x21 || r == 0x7f || r == '\'' || r == '"' || r == '`' || r == '\\' || r == '$' {
				return true
			}
		}
		return len(s) > MaxSDKMirrorPrefixLen
	}
	checked := 0
	for _, n := range names {
		for _, p := range prefixes {
			hub, hubErr := NormalizeSDKMirror(SDKMirror{Name: n, Prefix: p})
			shim, shimErr := bridgeinst.ParseMirror(n+"="+p, false)
			checked++
			switch {
			case hubErr == nil && shimErr != nil:
				t.Errorf("Hub 放行了垫片会拒绝的镜像 name=%q prefix=%q：垫片说 %v", n, p, shimErr)
			case hubErr == nil && (hub.Name != shim.Name || hub.Prefix != shim.Prefix):
				t.Errorf("规整结果与垫片不一致 name=%q prefix=%q：Hub=%+v 垫片=%+v", n, p, hub, shim)
			case hubErr != nil && shimErr == nil && !forbidden(strings.TrimSpace(p)) && !strings.ContainsAny(string([]rune(strings.TrimSpace(n) + "x")[0]), "._-"):
				t.Errorf("Hub 拒绝了垫片接受的镜像，而且不是因为危险字符 name=%q prefix=%q：%v", n, p, hubErr)
			}
		}
	}
	if checked < 400 {
		t.Fatalf("对照的组合太少（%d）", checked)
	}
}

func TestSDKKeyBlobSetGetDelete(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, _, ok, err := st.GetTerminalSDKKeyBlob(ctx); err != nil || ok {
		t.Fatalf("没保存过：ok=%v err=%v", ok, err)
	}
	if err := st.SetTerminalSDKKeyBlob(ctx, "  "); err == nil {
		t.Fatal("空密文应拒绝")
	}
	if err := st.SetTerminalSDKKeyBlob(ctx, "sealed-v1"); err != nil {
		t.Fatal(err)
	}
	blob, at, ok, err := st.GetTerminalSDKKeyBlob(ctx)
	if err != nil || !ok || blob != "sealed-v1" || at.IsZero() {
		t.Fatalf("读回: blob=%q at=%v ok=%v err=%v", blob, at, ok, err)
	}
	if err := st.SetTerminalSDKKeyBlob(ctx, "sealed-v2"); err != nil {
		t.Fatal(err)
	}
	if blob, _, _, _ = st.GetTerminalSDKKeyBlob(ctx); blob != "sealed-v2" {
		t.Fatalf("应覆盖: %q", blob)
	}
	if err := st.DeleteTerminalSDKKeyBlob(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ = st.GetTerminalSDKKeyBlob(ctx); ok {
		t.Fatal("删除后不该再读到")
	}
	if err := st.DeleteTerminalSDKKeyBlob(ctx); err != nil {
		t.Fatalf("重复删除也算成功: %v", err)
	}
	// 设置与密文是两个键：改设置不动密文。
	if err := st.SetTerminalSDKKeyBlob(ctx, "sealed-v3"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTerminalSDKSettings(ctx, func(s *TerminalSDKSettings) { s.Detect = SDKDetectOff }); err != nil {
		t.Fatal(err)
	}
	if blob, _, _, _ = st.GetTerminalSDKKeyBlob(ctx); blob != "sealed-v3" {
		t.Fatalf("改设置不该动密文: %q", blob)
	}
}
