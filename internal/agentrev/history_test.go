package agentrev

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// 内置的登记表必须能解析、通过校验，并且至少登记了「基线 + 当前」两行（否则 Hub 永远回退到旧判断）。
func TestEmbeddedHistoryIsValid(t *testing.T) {
	h, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("内置登记表不合规: %v", err)
	}
	if h.Len() < 2 {
		t.Fatalf("内置登记表只有 %d 行", h.Len())
	}
}

// history.json 必须是 Marshal 输出的规范写法：go run ./cmd/agentrev record 重写文件时，已有的行一个字节都不能变，
// 否则每登记一次 diff 里都会混进无关的改动。
func TestEmbeddedHistoryIsCanonical(t *testing.T) {
	h, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if got := string(h.Marshal()); got != string(embeddedHistory) {
		t.Fatalf("history.json 不是规范写法（一行一条、紧凑 JSON、末尾换行）。请用 go run ./cmd/agentrev record 追加，不要手工改格式。\n想要:\n%s\n实际:\n%s", got, embeddedHistory)
	}
}

// 防遗忘（Q186）：当前源码的指纹必须已经登记。改了 Agent 一侧的代码（指纹会变）却没有选「要不要让主机升级」，这里就会失败。
func TestCurrentRevIsRegistered(t *testing.T) {
	root := repoRoot(t)
	rev, err := Compute(root)
	if err != nil {
		t.Fatalf("计算当前指纹失败: %v", err)
	}
	h, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if !h.Has(rev) {
		last, _ := h.Last()
		t.Fatalf("当前源码的 Agent 侧代码指纹 %s 还没有登记到「升级级别」表（%s，最后一行是 %s）。\n"+
			"Agent 一侧的代码变了，必须明确选一次这次改动要不要让主机升级：\n"+
			"  go run ./cmd/agentrev record --bump all --note \"一句话：升级后得到什么\"        # 所有系统都要升\n"+
			"  go run ./cmd/agentrev record --bump windows,linux --note \"…\"                # 只有某些系统要升（windows / linux / darwin 的组合）\n"+
			"  go run ./cmd/agentrev record --bump none --note \"一句话：为什么无需升级\"      # 注释、测试辅助、别的系统、指纹覆盖范围调整等\n"+
			"登记之后重新运行本测试；登记表只追加、不改写已登记的行。", rev, HistoryFile, last.Rev)
	}
}

// 登记表与计算它的代码都不在指纹目录里：登记一行不会让指纹变化，也就没有「登记了指纹又变、再登记」的循环。
func TestHistoryIsOutsideTheFingerprint(t *testing.T) {
	for _, d := range Dirs {
		if d == "internal/agentrev" || strings.HasPrefix(d, "internal/agentrev/") || d == "cmd/agentrev" {
			t.Fatalf("Dirs 里不能有 %s：登记表在这个目录里，登记会改变指纹", d)
		}
	}
	files, err := Files(repoRoot(t), Dirs)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.Contains(f, "agentrev") {
			t.Fatalf("指纹文件清单里不该有 %s", f)
		}
	}
}

func e(rev string, note string, bump ...string) Entry {
	return Entry{Rev: rev, Bump: bump, Note: note, At: "2026-11-03"}
}

const (
	revA = "aaaaaaaaaaaa"
	revB = "bbbbbbbbbbbb"
	revC = "cccccccccccc"
	revD = "dddddddddddd"
	revE = "eeeeeeeeeeee"
)

// sampleHistory 是 A（基线，全部）、B（无需升级）、C（只有 Windows）、D（只有 Linux）、E（全部）。
func sampleHistory(t *testing.T) *History {
	t.Helper()
	h := &History{}
	for _, x := range []Entry{
		e(revA, "基线", SystemAll),
		e(revB, "只改注释", SystemNone),
		e(revC, "Windows 的修复", SystemWindows),
		e(revD, "Linux 的修复", SystemLinux),
		e(revE, "通用的新功能", SystemAll),
	} {
		if err := h.Append(x); err != nil {
			t.Fatalf("Append %s: %v", x.Rev, err)
		}
	}
	return h
}

func TestParseHistoryRejectsBadTables(t *testing.T) {
	good := `{"rev":"aaaaaaaaaaaa","bump":["all"],"note":"基线"}`
	cases := []struct {
		name, doc, want string
	}{
		{"不是 JSON", `{`, "合法的 JSON"},
		{"多余的字段", `{"entries":[],"extra":1}`, "extra"},
		{"对象之后还有内容", `{"entries":[]} {}`, "多余内容"},
		{"指纹是大写", `{"entries":[{"rev":"AAAAAAAAAAAA","bump":["all"],"note":"x"}]}`, "不合规"},
		{"指纹太短", `{"entries":[{"rev":"aaaa","bump":["all"],"note":"x"}]}`, "不合规"},
		{"重复登记", `{"entries":[` + good + `,` + good + `]}`, "已经登记过"},
		{"bump 为空", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":[],"note":"x"}]}`, "不能为空"},
		{"没有写 bump", `{"entries":[{"rev":"aaaaaaaaaaaa","note":"x"}]}`, "不能为空"},
		{"不认识的系统", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":["freebsd"],"note":"x"}]}`, "不认识"},
		{"all 和别的系统一起", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":["all","windows"],"note":"x"}]}`, "单独出现"},
		{"none 和别的系统一起", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":["windows","none"],"note":"x"}]}`, "单独出现"},
		{"系统重复", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":["linux","linux"],"note":"x"}]}`, "重复"},
		{"说明为空", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":["all"],"note":"  "}]}`, "说明不能为空"},
		{"说明太长", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":["all"],"note":"` + strings.Repeat("长", MaxNoteRunes+1) + `"}]}`, "超过"},
		{"说明里有换行", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":["all"],"note":"a\nb"}]}`, "换行"},
		{"日期不合规", `{"entries":[{"rev":"aaaaaaaaaaaa","bump":["all"],"note":"x","at":"11/03"}]}`, "YYYY-MM-DD"},
	}
	for _, c := range cases {
		_, err := ParseHistory([]byte(c.doc))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：想要含 %q 的错误，得到 %v", c.name, c.want, err)
		}
	}
	if h, err := ParseHistory([]byte(`{"entries":[]}`)); err != nil || h.Len() != 0 {
		t.Errorf("空表是合法的（Hub 回退到旧判断）：%v", err)
	}
}

func TestNormalizeBump(t *testing.T) {
	got, err := ParseBump(" Linux , WINDOWS ")
	if err != nil || !reflect.DeepEqual(got, []string{SystemWindows, SystemLinux}) {
		t.Fatalf("顺序应固定为 windows、linux、darwin: %v %v", got, err)
	}
	for in, want := range map[string][]string{"ALL": {SystemAll}, "none": {SystemNone}, "darwin": {SystemDarwin}} {
		got, err := ParseBump(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseBump(%q) = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", " , ", "all,none", "windows,all", "mac"} {
		if _, err := ParseBump(bad); err == nil {
			t.Errorf("ParseBump(%q) 应当报错", bad)
		}
	}
}

func TestEntryApplies(t *testing.T) {
	cases := []struct {
		bump []string
		goos string
		want bool
	}{
		{[]string{SystemAll}, "windows", true},
		{[]string{SystemAll}, "", true},
		{[]string{SystemNone}, "windows", false},
		{[]string{SystemNone}, "", false}, // none 对谁都不升级，包括不认识的系统
		{[]string{SystemWindows}, "windows", true},
		{[]string{SystemWindows}, "linux", false},
		{[]string{SystemWindows}, "darwin", false},
		{[]string{SystemWindows, SystemDarwin}, "darwin", true},
		{[]string{SystemWindows, SystemDarwin}, "linux", false},
		// 不认识的系统：只要不是 none 就按要升级算（宁可多提醒一次）。
		{[]string{SystemWindows}, "", true},
		{[]string{SystemLinux}, "freebsd", true},
	}
	for _, c := range cases {
		if got := (Entry{Bump: c.bump}).Applies(c.goos); got != c.want {
			t.Errorf("%v 对 %q：得到 %v，想要 %v", c.bump, c.goos, got, c.want)
		}
	}
}

func TestLevelIsCumulativePerSystem(t *testing.T) {
	h := sampleHistory(t)
	want := map[string]map[string]int{
		revA: {"windows": 1, "linux": 1, "darwin": 1},
		revB: {"windows": 1, "linux": 1, "darwin": 1}, // none 不加级
		revC: {"windows": 2, "linux": 1, "darwin": 1},
		revD: {"windows": 2, "linux": 2, "darwin": 1},
		revE: {"windows": 3, "linux": 3, "darwin": 2},
	}
	for rev, per := range want {
		for goos, lv := range per {
			if got, ok := h.Level(goos, rev); !ok || got != lv {
				t.Errorf("Level(%s, %s) = %d, %v，想要 %d", goos, rev, got, ok, lv)
			}
		}
	}
	if _, ok := h.Level("windows", "ffffffffffff"); ok {
		t.Error("没登记的指纹不该有级别")
	}
}

func revs(es []Entry) string {
	var out []string
	for _, x := range es {
		out = append(out, x.Rev[:1])
	}
	return strings.Join(out, "")
}

func TestBetween(t *testing.T) {
	h := sampleHistory(t)
	cases := []struct {
		goos, from, to string
		forward        bool
		gains, skipped string
	}{
		{"windows", revA, revE, true, "ce", "bd"},
		{"linux", revA, revE, true, "de", "bc"},
		{"darwin", revA, revE, true, "e", "bcd"},
		{"windows", revB, revC, true, "c", ""},
		{"linux", revB, revC, true, "", "c"}, // 差异存在、但对 Linux 无需升级
		{"darwin", revA, revB, true, "", "b"},
		{"", revA, revE, true, "cde", "b"}, // 不认识的系统：保守，只有 none 被跳过
		{"windows", revE, revA, false, "", ""},
		{"windows", revC, revC, false, "", ""},
	}
	for _, c := range cases {
		span, ok := h.Between(c.goos, c.from, c.to)
		if !ok {
			t.Errorf("%s %s→%s：两边都登记了，应当 ok", c.goos, c.from[:1], c.to[:1])
			continue
		}
		if span.Forward != c.forward || revs(span.Gains) != c.gains || revs(span.Skipped) != c.skipped {
			t.Errorf("%s %s→%s：forward=%v gains=%q skipped=%q，想要 %v %q %q",
				c.goos, c.from[:1], c.to[:1], span.Forward, revs(span.Gains), revs(span.Skipped), c.forward, c.gains, c.skipped)
		}
		if span.NeedsUpgrade() != (c.forward && c.gains != "") {
			t.Errorf("%s %s→%s：NeedsUpgrade 与 gains 不一致", c.goos, c.from[:1], c.to[:1])
		}
	}
	if _, ok := h.Between("windows", revA, "ffffffffffff"); ok {
		t.Error("目标指纹没登记：应当 !ok，让调用方回退到旧判断")
	}
	if _, ok := h.Between("windows", "ffffffffffff", revA); ok {
		t.Error("主机指纹没登记：应当 !ok，让调用方回退到旧判断")
	}
}

func TestNilHistoryIsSafe(t *testing.T) {
	var h *History
	if h.Len() != 0 || h.Has(revA) || h.Entries() != nil {
		t.Error("nil 登记表应当像空表一样")
	}
	if _, ok := h.Between("windows", revA, revB); ok {
		t.Error("nil 登记表不该给出判断")
	}
	if _, ok := h.Level("windows", revA); ok {
		t.Error("nil 登记表不该有级别")
	}
	if _, ok := h.Last(); ok {
		t.Error("nil 登记表没有最后一行")
	}
}

func TestMarshalRoundTripAndFile(t *testing.T) {
	h := sampleHistory(t)
	h2, err := ParseHistory(h.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(h.Entries(), h2.Entries()) {
		t.Fatalf("写出再读回应当一致:\n%v\n%v", h.Entries(), h2.Entries())
	}
	if err := h.Append(e(revA, "又登记一次", SystemNone)); err == nil || !strings.Contains(err.Error(), "已经登记过") {
		t.Fatalf("重复登记应当报错: %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "history.json")
	if err := h.WriteFile(path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadHistoryFile(path)
	if err != nil || !reflect.DeepEqual(h.Entries(), got.Entries()) {
		t.Fatalf("文件读回不一致: %v", err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("文件权限应是 0644: %v %v", st, err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".history-*"))
	if len(left) != 0 {
		t.Fatalf("写完不该留下临时文件: %v", left)
	}
	// 追加一行再写：已有的行逐字节不变。
	before, _ := os.ReadFile(path)
	if err := got.Append(e("ffffffffffff", "新的一行", SystemLinux)); err != nil {
		t.Fatal(err)
	}
	if err := got.WriteFile(path); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimRight(string(before), "\n"), "\n")
	prefix := strings.Join(lines[:len(lines)-2], "\n") // 去掉最后一条之后的「]」与「}」两行
	if !strings.HasPrefix(string(after), prefix) {
		t.Fatalf("追加一行不该改动已有的行:\n%s\n---\n%s", before, after)
	}
	if _, err := LoadHistoryFile(filepath.Join(dir, "none.json")); err == nil {
		t.Error("读不存在的文件应当报错")
	}
}

func TestMarshalKeepsTextReadable(t *testing.T) {
	h := &History{}
	if err := h.Append(e(revA, "支持 <rc> & 「中文」", SystemAll)); err != nil {
		t.Fatal(err)
	}
	out := string(h.Marshal())
	if !strings.Contains(out, "支持 <rc> & 「中文」") {
		t.Fatalf("说明应原样写出（不转义 < > &、不转成 \\u 序列）: %s", out)
	}
	if got := string((&History{}).Marshal()); got != "{\n  \"entries\": []\n}\n" {
		t.Fatalf("空表的写法: %q", got)
	}
}

func TestGOOSFromPlatform(t *testing.T) {
	for in, want := range map[string]string{
		"linux-amd64": "linux", "windows-arm64": "windows", "darwin-arm64": "darwin", " LINUX-amd64 ": "linux",
		"linux": "linux", "freebsd-amd64": "", "": "", "-amd64": "",
	} {
		if got := GOOSFromPlatform(in); got != want {
			t.Errorf("GOOSFromPlatform(%q) = %q，想要 %q", in, got, want)
		}
	}
}

// 归一规则必须与前端 hostGOOS 一致（frontend/src/lib/terminal/upgrade.ts）：下面前半部分就是前端单测（upgrade.test.ts）里的全部写法，
// 后半部分是前端没有单测、但规则上明确的几种。两边改规则要一起改。
func TestGOOSFromDescription(t *testing.T) {
	for in, want := range map[string]string{
		// 前端 hostGOOS 的用例
		"Ubuntu 24.04.2 LTS":             "linux",
		"Debian GNU/Linux 12 (bookworm)": "linux",
		"Alpine Linux v3.20":             "linux",
		"CentOS Linux 7 (Core)":          "linux",
		"Linux":                          "linux",
		"macOS 14.5":                     "darwin",
		"macOS":                          "darwin",
		"Darwin":                         "darwin",
		"windows":                        "windows",
		"Windows 11 Pro":                 "windows",
		"":                               "",
		"freebsd":                        "",
		"FreeBSD 14.0-RELEASE":           "",
		"OpenBSD 7.5":                    "",
		// 规则上明确的其他写法
		"OpenWrt 23.05.2":          "linux",
		"Mac OS X 10.15":           "darwin",
		"OS X 10.9":                "darwin",
		"Microsoft Windows 11 Pro": "windows",
		"SunOS Solaris 11":         "",
		"plan9":                    "",
		"   ":                      "",
	} {
		if got := GOOSFromDescription(in); got != want {
			t.Errorf("GOOSFromDescription(%q) = %q，想要 %q", in, got, want)
		}
	}
}
