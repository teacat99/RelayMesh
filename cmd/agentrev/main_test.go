package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentrev"
)

// exec 在进程内运行一次命令，返回退出码与两路输出。
func exec(args ...string) (code int, out, errOut string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

// fakeRoot 建一个只有登记表的模块根，并把「算指纹」换成固定值。
func fakeRoot(t *testing.T, doc string, rev string, computeErr error) string {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, filepath.FromSlash(agentrev.HistoryFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	oldCompute, oldNow := computeRev, now
	computeRev = func(string) (string, error) { return rev, computeErr }
	now = func() time.Time { return time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { computeRev, now = oldCompute, oldNow })
	return root
}

const oneRow = `{
  "entries": [
    {"rev":"aaaaaaaaaaaa","bump":["all"],"note":"基线","at":"2026-10-18"}
  ]
}
`

func TestNoSubcommandStillPrintsTheFingerprint(t *testing.T) {
	// 构建脚本、Dockerfile 与发布流水线都依赖这个用法：只输出指纹本身，一行。
	code, out, errOut := exec("-C", "../..")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	if !regexp.MustCompile(`^[0-9a-f]{12}\n$`).MatchString(out) {
		t.Fatalf("输出应只有一行指纹: %q", out)
	}
	want, err := agentrev.Compute("../..")
	if err != nil || out != want+"\n" {
		t.Fatalf("与 agentrev.Compute 不一致: %q vs %q (%v)", out, want, err)
	}
	if code, _, errOut := exec("-C", t.TempDir()); code != 1 || !strings.Contains(errOut, "go.mod") {
		t.Fatalf("不是模块根应当失败: code=%d err=%q", code, errOut)
	}
	if code, _, _ := exec("-bogus"); code != 2 {
		t.Fatalf("未知选项应是用法错误: %d", code)
	}
	if code, _, errOut := exec("-C", "../..", "extra"); code != 2 || !strings.Contains(errOut, "extra") {
		t.Fatalf("多余参数应是用法错误: %d %q", code, errOut)
	}
}

func TestUnknownSubcommand(t *testing.T) {
	if code, _, errOut := exec("frobnicate"); code != 2 || !strings.Contains(errOut, "frobnicate") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func TestRecordAppendsAndKeepsEarlierRowsByteForByte(t *testing.T) {
	root := fakeRoot(t, oneRow, "bbbbbbbbbbbb", nil)
	code, out, errOut := exec("record", "-C", root, "--bump", "Windows, linux", "--note", " 修了一个只在 Windows 和 Linux 上出现的问题 ")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	if !strings.Contains(out, "已登记第 2 行：bbbbbbbbbbbb") || !strings.Contains(out, "bump=windows,linux") {
		t.Fatalf("输出: %q", out)
	}
	got, _ := os.ReadFile(historyPath(root))
	want := strings.Replace(oneRow, "\n  ]\n}\n",
		",\n    {\"rev\":\"bbbbbbbbbbbb\",\"bump\":[\"windows\",\"linux\"],\"note\":\"修了一个只在 Windows 和 Linux 上出现的问题\",\"at\":\"2026-11-03\"}\n  ]\n}\n", 1)
	if string(got) != want {
		t.Fatalf("追加后的文件不对:\n%s\n想要:\n%s", got, want)
	}
	// 追加的结果仍是规范写法：再读再写一遍不变。
	h, err := agentrev.LoadHistoryFile(historyPath(root))
	if err != nil || string(h.Marshal()) != string(got) {
		t.Fatalf("追加后不是规范写法: %v", err)
	}
}

func TestRecordUsesTheCurrentFingerprintAndExplicitRev(t *testing.T) {
	root := fakeRoot(t, oneRow, "cccccccccccc", nil)
	if code, out, errOut := exec("record", "-C", root, "--bump", "none", "--note", "只改注释"); code != 0 || !strings.Contains(out, "cccccccccccc") {
		t.Fatalf("默认登记当前指纹: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, errOut := exec("record", "-C", root, "--rev", "dddddddddddd", "--at", "2026-10-01", "--bump", "darwin", "--note", "补登记"); code != 0 || !strings.Contains(out, "dddddddddddd") {
		t.Fatalf("--rev 登记指定指纹: code=%d out=%q err=%q", code, out, errOut)
	}
	h, _ := agentrev.LoadHistoryFile(historyPath(root))
	es := h.Entries()
	if len(es) != 3 || es[1].Rev != "cccccccccccc" || es[1].At != "2026-11-03" || es[2].At != "2026-10-01" {
		t.Fatalf("登记结果: %+v", es)
	}
}

func TestRecordRefusesAndLeavesTheFileAlone(t *testing.T) {
	root := fakeRoot(t, oneRow, "bbbbbbbbbbbb", nil)
	cases := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"没有 bump", []string{"--note", "x"}, 2, "不能为空"},
		{"bump 不认识", []string{"--bump", "mac", "--note", "x"}, 2, "不认识"},
		{"all 和别的一起", []string{"--bump", "all,linux", "--note", "x"}, 2, "单独出现"},
		{"没有说明", []string{"--bump", "all"}, 2, "--note"},
		{"说明只有空白", []string{"--bump", "all", "--note", "   "}, 2, "--note"},
		{"指纹已登记", []string{"--rev", "aaaaaaaaaaaa", "--bump", "all", "--note", "x"}, 1, "已经登记过"},
		{"指纹不合规", []string{"--rev", "XYZ", "--bump", "all", "--note", "x"}, 1, "不合规"},
		{"日期不合规", []string{"--at", "yesterday", "--bump", "all", "--note", "x"}, 1, "YYYY-MM-DD"},
		{"多余参数", []string{"--bump", "all", "--note", "x", "extra"}, 2, "extra"},
	}
	for _, c := range cases {
		code, _, errOut := exec(append([]string{"record", "-C", root}, c.args...)...)
		if code != c.code || !strings.Contains(errOut, c.want) {
			t.Errorf("%s：code=%d err=%q，想要 %d 且含 %q", c.name, code, errOut, c.code, c.want)
		}
		if got, _ := os.ReadFile(historyPath(root)); string(got) != oneRow {
			t.Errorf("%s：失败的登记不该改动文件:\n%s", c.name, got)
		}
	}
	// 算不出指纹（目录不全）时不写。
	root2 := fakeRoot(t, oneRow, "", errors.New("agentrev: 不是模块根目录"))
	if code, _, errOut := exec("record", "-C", root2, "--bump", "all", "--note", "x"); code != 1 || !strings.Contains(errOut, "模块根") {
		t.Errorf("算不出指纹应当失败: code=%d err=%q", code, errOut)
	}
	// 登记表缺失 / 损坏：报错，不新建。
	root3 := t.TempDir()
	if code, _, errOut := exec("record", "-C", root3, "--rev", "eeeeeeeeeeee", "--bump", "all", "--note", "x"); code != 1 || !strings.Contains(errOut, "读取登记表失败") {
		t.Errorf("缺登记表应当失败: code=%d err=%q", code, errOut)
	}
	if _, err := os.Stat(historyPath(root3)); err == nil {
		t.Error("缺登记表时不该顺手建一个")
	}
}

func TestCheck(t *testing.T) {
	root := fakeRoot(t, oneRow, "aaaaaaaaaaaa", nil)
	code, out, errOut := exec("check", "-C", root)
	if code != 0 || errOut != "" || !strings.Contains(out, "已登记（第 1 行，bump=all）：基线") {
		t.Fatalf("已登记: code=%d out=%q err=%q", code, out, errOut)
	}
	root2 := fakeRoot(t, oneRow, "ffffffffffff", nil)
	code, out, errOut = exec("check", "-C", root2)
	if code != 1 || out != "" {
		t.Fatalf("没登记: code=%d out=%q", code, out)
	}
	for _, want := range []string{"ffffffffffff", "还没有登记", "record --bump all", "record --bump none"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("提示里缺 %q: %s", want, errOut)
		}
	}
	root3 := fakeRoot(t, oneRow, "", errors.New("agentrev: boom"))
	if code, _, errOut := exec("check", "-C", root3); code != 1 || !strings.Contains(errOut, "boom") {
		t.Fatalf("算不出指纹: code=%d err=%q", code, errOut)
	}
}

func TestList(t *testing.T) {
	doc := `{
  "entries": [
    {"rev":"aaaaaaaaaaaa","bump":["all"],"note":"基线","at":"2026-10-18"},
    {"rev":"bbbbbbbbbbbb","bump":["windows"],"note":"` + strings.Repeat("长", 80) + `","at":"2026-10-19"},
    {"rev":"cccccccccccc","bump":["none"],"note":"只改注释","at":"2026-10-20"}
  ]
}
`
	root := fakeRoot(t, doc, "cccccccccccc", nil)
	code, out, errOut := exec("list", "-C", root)
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("应有表头 + 3 行: %q", out)
	}
	// 级别是累计的：B 只让 windows 加一级，C（none）谁都不加。
	if !regexp.MustCompile(`bbbbbbbbbbbb\s+2026-10-19\s+2\s+1\s+1\s+windows`).MatchString(lines[2]) {
		t.Errorf("第二行级别不对: %q", lines[2])
	}
	if !regexp.MustCompile(`cccccccccccc\s+2026-10-20\s+2\s+1\s+1\s+none`).MatchString(lines[3]) || !strings.Contains(lines[3], "← 当前源码") {
		t.Errorf("第三行级别或「当前」标记不对: %q", lines[3])
	}
	if strings.Contains(lines[2], strings.Repeat("长", 80)) || !strings.Contains(lines[2], "…") {
		t.Errorf("过长的说明应被截断: %q", lines[2])
	}
	if code, _, _ := exec("list", "-C", t.TempDir()); code != 1 {
		t.Errorf("缺登记表应当失败: %d", code)
	}
}

func TestRealTableIsCheckedAndListed(t *testing.T) {
	if code, out, errOut := exec("check", "-C", "../.."); code != 0 || !strings.Contains(out, "已登记") {
		t.Fatalf("仓库自己的登记表必须登记了当前指纹: code=%d out=%q err=%q", code, out, errOut)
	}
	code, out, _ := exec("list", "-C", "../..")
	if code != 0 || !strings.Contains(out, "← 当前源码") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}
