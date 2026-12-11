package bridgeinst

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPlatformKey(t *testing.T) {
	cases := []struct {
		os, arch, want, mOS, mArch string
	}{
		{"linux", "amd64", "linux-x64", "linux", "x64"},
		{"linux", "arm64", "linux-arm64", "linux", "arm64"},
		{"darwin", "arm64", "darwin-arm64", "darwin", "arm64"},
		{"darwin", "amd64", "darwin-x64", "darwin", "x64"},
	}
	for _, c := range cases {
		p := Platform{c.os, c.arch}
		got, err := p.Key()
		if err != nil || got != c.want {
			t.Errorf("%v.Key() = %q, %v；想要 %q", p, got, err, c.want)
		}
		o, a := p.ManifestOSArch()
		if o != c.mOS || a != c.mArch {
			t.Errorf("%v.ManifestOSArch() = %s/%s；想要 %s/%s", p, o, a, c.mOS, c.mArch)
		}
	}
	for _, p := range []Platform{{"windows", "amd64"}, {"freebsd", "amd64"}, {"linux", "386"}} {
		if _, err := p.Key(); CodeOf(err) != CodeUnsupportedPlatform {
			t.Errorf("%v 应当 unsupported_platform，得到 %v", p, err)
		}
	}
	if got := AssetName("linux-x64"); got != "cursor-sdk-bridge-standalone-linux-x64.tar.gz" {
		t.Errorf("AssetName = %q", got)
	}
}

func TestNormalizeAndCompareVersions(t *testing.T) {
	for in, want := range map[string]string{"1.5.5": "1.5.5", "v1.5.5": "1.5.5", " v2.0.0-rc.1 ": "2.0.0-rc.1"} {
		got, err := NormalizeVersion(in)
		if err != nil || got != want {
			t.Errorf("NormalizeVersion(%q) = %q, %v；想要 %q", in, got, err, want)
		}
	}
	// 版本号会变成目录名：一切带路径成分或奇怪字符的写法都必须拒绝。
	for _, bad := range []string{"", "latest", "1.5", "1.5.5.1", "../1.5.5", "1.5.5/../x", "1.5.5\x00", "v", "1.5.5;rm", "1.5.5-", "01234567.1.1", "1.5.5-" + strings.Repeat("a", 30)} {
		if _, err := NormalizeVersion(bad); CodeOf(err) != CodeInvalidArgument {
			t.Errorf("NormalizeVersion(%q) 应当 invalid_argument，得到 %v", bad, err)
		}
	}
	cmp := []struct {
		a, b string
		want int
	}{
		{"1.5.5", "1.5.5", 0}, {"1.5.5", "1.5.6", -1}, {"1.10.0", "1.9.9", 1}, {"2.0.0", "1.99.99", 1},
		{"1.5.5-rc.1", "1.5.5", -1}, {"1.5.5", "1.5.5-rc.1", 1}, {"1.5.5-rc.1", "1.5.5-rc.2", -1},
	}
	for _, c := range cmp {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%s, %s) = %d；想要 %d", c.a, c.b, got, c.want)
		}
	}
}

func TestBuiltinListWellFormed(t *testing.T) {
	if len(builtinArchives) == 0 {
		t.Fatal("内置清单不能是空的")
	}
	for v := range builtinArchives {
		if _, err := NormalizeVersion(v); err != nil {
			t.Errorf("内置清单里的版本 %q 写法不合法", v)
		}
		for _, p := range []string{"linux-x64", "linux-arm64", "darwin-arm64", "darwin-x64"} {
			sha, size, ok := BuiltinArchive(v, p)
			if !ok || !sha256HexRe.MatchString(sha) || size <= 0 || size > defaultMaxArchive {
				t.Errorf("内置清单 %s/%s 不合格：%q %d %v", v, p, sha, size, ok)
			}
		}
	}
	if sha, size, ok := BuiltinArchive("1.5.5", "linux-x64"); !ok || sha != "585bb7988b44998d5f17a4aa74e7fb82ecced99da0bf3d462faae15d922d3620" || size != 54041140 {
		t.Errorf("1.5.5 linux-x64 的内置记录与真实核对结果不符：%q %d", sha, size)
	}
	if _, _, ok := BuiltinArchive("0.0.1", "linux-x64"); ok {
		t.Error("不在清单里的版本不该命中")
	}
	if vs := BuiltinVersions(); len(vs) == 0 || vs[len(vs)-1] != "1.5.5" {
		t.Errorf("BuiltinVersions = %v", vs)
	}
}

func TestParseMirror(t *testing.T) {
	good, err := ParseMirror("my-mirror=https://mirror.example.com/prefix", false)
	if err != nil || good.Name != "my-mirror" || good.Prefix != "https://mirror.example.com/prefix/" {
		t.Fatalf("合法镜像解析错了：%+v %v", good, err)
	}
	bad := map[string]string{
		"没有等号":       "mirror-only",
		"空名字":        "=https://m.example.com/",
		"空前缀":        "m=",
		"名字带斜杠":      "a/b=https://m.example.com/",
		"名字过长":       strings.Repeat("a", 33) + "=https://m.example.com/",
		"保留名 github": "github=https://m.example.com/",
		"保留名 auto":   "AUTO=https://m.example.com/",
		"http":       "m=http://m.example.com/",
		"带账号":        "m=https://user:pw@m.example.com/",
		"带查询串":       "m=https://m.example.com/?token=1",
		"带片段":        "m=https://m.example.com/#x",
		"IP 字面量":     "m=https://1.2.3.4/",
		"IPv6":       "m=https://[::1]/",
		"localhost":  "m=https://localhost/",
		"内网后缀":       "m=https://gh.internal/",
		"本机后缀":       "m=https://gh.local/",
		"无主机":        "m=https:///path",
		"文件协议":       "m=file:///etc/passwd",
	}
	for name, spec := range bad {
		if _, err := ParseMirror(spec, false); CodeOf(err) != CodeInvalidArgument {
			t.Errorf("%s：%q 应当 invalid_argument，得到 %v", name, spec, err)
		}
	}
	if _, err := ParseMirror("m=http://127.0.0.1:8080/x", true); err != nil {
		t.Errorf("测试模式应当放行 http 回环：%v", err)
	}
}

func TestParseMirrorErrorNeverEchoesPrefix(t *testing.T) {
	// 前缀里可能带令牌：不管哪种错误，消息里都不能出现前缀原文。
	for _, spec := range []string{
		"m=http://token-ABC123.example.com/secret-path/",
		"github=https://token-ABC123.example.com/secret-path/",
		"m=https://user:token-ABC123@example.com/",
		"m=https://1.2.3.4/token-ABC123/",
	} {
		_, err := ParseMirror(spec, false)
		if err == nil {
			t.Fatalf("%q 应当被拒绝", spec)
		}
		if strings.Contains(err.Error(), "ABC123") || strings.Contains(err.Error(), "secret-path") {
			t.Errorf("错误信息泄露了前缀内容：%q", err.Error())
		}
	}
}

func TestHostAllowed(t *testing.T) {
	pats := []string{"github.com", "api.github.com", "*.githubusercontent.com"}
	for host, want := range map[string]bool{
		"github.com": true, "GitHub.com": true, "api.github.com": true,
		"objects.githubusercontent.com": true, "release-assets.githubusercontent.com.": true,
		"githubusercontent.com": false, "evilgithubusercontent.com": false, "github.com.evil.com": false,
		"x.github.com": false, "127.0.0.1": false, "": false,
	} {
		if got := hostAllowed(pats, host); got != want {
			t.Errorf("hostAllowed(%q) = %v；想要 %v", host, got, want)
		}
	}
}

func redirectReq(t *testing.T, raw string) *http.Request {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Request{URL: u}
}

func TestRedirectPolicy(t *testing.T) {
	c := Config{}.withDefaults()
	official := c.newClient(kindOfficial).CheckRedirect
	mirror := c.newClient(kindMirror).CheckRedirect
	ok := func(f func(*http.Request, []*http.Request) error, raw string) bool {
		return f(redirectReq(t, raw), nil) == nil
	}
	// 官方：只许去 GitHub 自己的域名，只许 https。
	if !ok(official, "https://release-assets.githubusercontent.com/x") || !ok(official, "https://github.com/x") {
		t.Error("官方源应当允许跳到 GitHub 的域名")
	}
	for _, bad := range []string{"https://evil.com/x", "http://github.com/x", "https://127.0.0.1/x", "https://githubusercontent.com.evil.com/x"} {
		if ok(official, bad) {
			t.Errorf("官方源不该允许跳到 %s", bad)
		}
	}
	// 镜像：允许它自己的 CDN，但不许跳到 IP 字面量 / 环回 / 内网名字，也不许 http。
	if !ok(mirror, "https://cdn.mirror-example.com/x") {
		t.Error("镜像应当允许跳到它自己的 CDN")
	}
	for _, bad := range []string{"https://10.0.0.1/x", "https://192.168.1.1/x", "https://[::1]/x", "https://169.254.169.254/x", "https://localhost/x", "https://db.internal/x", "http://cdn.example.com/x"} {
		if ok(mirror, bad) {
			t.Errorf("镜像不该允许跳到 %s", bad)
		}
	}
	// 跳转次数上限。
	via := make([]*http.Request, maxRedirects)
	if err := official(redirectReq(t, "https://github.com/x"), via); !errors.Is(err, errTooManyRedirects) {
		t.Errorf("跳转过多应当拒绝，得到 %v", err)
	}
}

func TestRedactorAndEmitter(t *testing.T) {
	red := NewRedactor()
	red.AddMirror("fast", "https://m.example.com/tok_SECRET/")
	got := red.Scrub("GET https://m.example.com/tok_SECRET/https://github.com/cursor/sdk-bridge/releases/download/v1/x.tar.gz?sig=ABC&x=1 失败")
	for _, leak := range []string{"tok_SECRET", "sig=ABC"} {
		if strings.Contains(got, leak) {
			t.Errorf("脱敏后仍含 %q：%s", leak, got)
		}
	}
	if !strings.Contains(got, "[镜像 fast]") {
		t.Errorf("镜像前缀应当换成名字：%s", got)
	}
	// 前缀被截掉末尾斜杠的写法也要抹掉。
	if s := red.Scrub("dial https://m.example.com/tok_SECRET: eof"); strings.Contains(s, "tok_SECRET") {
		t.Errorf("截断写法漏了：%s", s)
	}
	if s := (*Redactor)(nil).Scrub("https://a.example.com/x?k=v#f"); strings.Contains(s, "k=v") || strings.Contains(s, "#f") {
		t.Errorf("nil 脱敏器也要去掉查询串：%s", s)
	}

	var buf bytes.Buffer
	em := NewEmitter(&buf, true, red)
	em.Phase("download", "从 https://m.example.com/tok_SECRET/x 下载")
	em.Progress("download", 5<<20, 50<<20, "fast")
	em.Info("probe", map[string]any{"results": []string{"a"}}, "探测 https://m.example.com/tok_SECRET/")
	em.Fail("install", errors.New("拨号 https://m.example.com/tok_SECRET/ 失败"))
	if strings.Contains(buf.String(), "tok_SECRET") {
		t.Errorf("输出泄露了镜像令牌：%s", buf.String())
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 || !strings.Contains(lines[3], `"event":"error"`) || !strings.Contains(lines[3], `"code":"local_io_error"`) {
		t.Errorf("最后一行应当是带稳定码的 error：%v", lines)
	}

	// 对象里的字符串字段（不论嵌在第几层、是字符串还是列表里的元素）也要脱敏，不只是 message：
	// emit 是唯一出口，调用方漏脱敏时它兜底；大整数原样保留（不被转成浮点数）。
	buf.Reset()
	NewEmitter(&buf, true, red).Done("install", map[string]any{
		"source": "fast",
		"note":   "镜像 https://m.example.com/tok_SECRET/x?sig=ABC 很慢",
		"list":   []string{"https://m.example.com/tok_SECRET/y"},
		"nested": map[string]any{"deep": []any{map[string]any{"u": "https://m.example.com/tok_SECRET/z#frag"}}},
		"count":  12345678901,
	}, "完成")
	for _, leak := range []string{"tok_SECRET", "sig=ABC", "#frag"} {
		if strings.Contains(buf.String(), leak) {
			t.Errorf("对象字段里的 %q 没被兜底脱敏：%s", leak, buf.String())
		}
	}
	if !strings.Contains(buf.String(), `"count":12345678901`) || !strings.Contains(buf.String(), `"source":"fast"`) {
		t.Errorf("脱敏不该改动无关字段：%s", buf.String())
	}

	// 文本模式不是 JSON，但同样脱敏。
	buf.Reset()
	NewEmitter(&buf, false, red).Done("install", map[string]any{"a": 1}, "完成 https://m.example.com/tok_SECRET/")
	if strings.Contains(buf.String(), "tok_SECRET") || strings.HasPrefix(buf.String(), "{") {
		t.Errorf("文本模式输出不对：%q", buf.String())
	}
}

// 给人看的文字里，already_latest 不是「失败」（退出码 0），其余错误码仍是「失败」；JSON 里两者都是 error 行，由码区分。
func TestEmitterFailTextLabels(t *testing.T) {
	var buf bytes.Buffer
	NewEmitter(&buf, false, nil).Fail("install", errf(CodeAlreadyLatest, "已经装着 1.5.5"))
	if got := buf.String(); !strings.HasPrefix(got, "无需安装（already_latest）：已经装着 1.5.5") {
		t.Errorf("already_latest 的文字不对：%q", got)
	}
	buf.Reset()
	NewEmitter(&buf, false, nil).Fail("install", errf(CodeHashMismatch, "哈希不符"))
	if got := buf.String(); !strings.HasPrefix(got, "失败（hash_mismatch）：哈希不符") {
		t.Errorf("其他错误码应当写「失败」：%q", got)
	}
	buf.Reset()
	NewEmitter(&buf, true, nil).Fail("install", errf(CodeAlreadyLatest, "已经装着 1.5.5"))
	if got := buf.String(); !strings.Contains(got, `"event":"error"`) || !strings.Contains(got, `"code":"already_latest"`) || strings.Contains(got, "无需安装（") {
		t.Errorf("JSON 里 already_latest 仍是 error 行且不带文字前缀：%q", got)
	}
}

func TestErrorCodes(t *testing.T) {
	if CodeOf(errors.New("x")) != CodeLocalIO {
		t.Error("非 *Error 应当归为 local_io_error")
	}
	e := wrapf(CodeNoNetwork, errors.New("底层"), "上层 %d", 1)
	if CodeOf(e) != CodeNoNetwork || e.Error() != "上层 1" || !errors.Is(e, e.Err) {
		t.Errorf("wrapf 不对：%+v", e)
	}
	// 稳定的错误码清单：Hub 与界面按名字取人话，改名会让它们落空。
	want := []string{"no_network", "rate_limited", "no_trusted_hash", "hash_conflict", "hash_mismatch", "too_large", "disk_space", "unpack_unsafe",
		"bad_package", "selfcheck_failed", "unsupported_platform", "already_latest", "busy", "no_previous", "invalid_argument", "version_not_found", "local_io_error", "cancelled"}
	got := []string{CodeNoNetwork, CodeRateLimited, CodeNoTrustedHash, CodeHashConflict, CodeHashMismatch, CodeTooLarge, CodeDiskSpace, CodeUnpackUnsafe,
		CodeBadPackage, CodeSelfcheckFailed, CodeUnsupportedPlatform, CodeAlreadyLatest, CodeBusy, CodeNoPrevious, CodeInvalidArgument, CodeVersionNotFound, CodeLocalIO, CodeCancelled}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("错误码 %d 变了：%q（应为 %q）", i, got[i], want[i])
		}
	}
}
