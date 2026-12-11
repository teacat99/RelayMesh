package deeplink

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// golden 是网页一侧（frontend/src/lib/deepLinks.test.ts）读的同一份文件：这里核对「builder(args) 生成的地址 == link」。
const goldenPath = "../../frontend/src/lib/deepLinks.golden.json"

type goldenCase struct {
	Name     string   `json:"name"`
	Builder  string   `json:"builder"`
	Args     []string `json:"args"`
	Link     string   `json:"link"`
	Route    string   `json:"route"`
	Query    []string `json:"query"`
	Consumer string   `json:"consumer"`
}

func loadGolden(t *testing.T) []goldenCase {
	t.Helper()
	raw, err := os.ReadFile(goldenPath)
	if errors.Is(err, os.ErrNotExist) {
		t.Skipf("没有前端目录（%s），跳过契约核对", goldenPath)
	}
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []goldenCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("golden 不是合法 JSON：%v", err)
	}
	if len(doc.Cases) < 10 {
		t.Fatalf("golden 用例太少（%d）：契约没有覆盖到所有地址", len(doc.Cases))
	}
	return doc.Cases
}

func (c goldenCase) build(t *testing.T) string {
	t.Helper()
	arg := func(i int) string {
		if i >= len(c.Args) {
			t.Fatalf("%s：builder %s 缺第 %d 个参数", c.Name, c.Builder, i+1)
		}
		return c.Args[i]
	}
	switch c.Builder {
	case "Home":
		return Home(arg(0), arg(1))
	case "Confirm":
		return Confirm(arg(0), arg(1))
	case "Group":
		return Group(arg(0))
	case "WorkTask":
		id, err := strconv.ParseUint(arg(1), 10, 64)
		if err != nil {
			t.Fatalf("%s：任务编号不是整数：%v", c.Name, err)
		}
		return WorkTask(arg(0), id)
	case "WorkOffered":
		return WorkOffered(arg(0))
	case "Exec":
		return Exec
	case "ExecRun":
		return ExecRun(arg(0), arg(1))
	}
	t.Fatalf("%s：不认识的 builder %q（新增了生成函数就要在这里和 golden 里各加一条）", c.Name, c.Builder)
	return ""
}

func TestGoldenLinks(t *testing.T) {
	for _, c := range loadGolden(t) {
		if got := c.build(t); got != c.Link {
			t.Errorf("%s：%s%q 生成 %q，golden 写的是 %q", c.Name, c.Builder, c.Args, got, c.Link)
		}
	}
}

// golden 自己要一致：query 里列的键必须正好是 link 里的查询键，免得网页一侧按一份不准的清单去核对。
func TestGoldenQueryKeysMatchLink(t *testing.T) {
	for _, c := range loadGolden(t) {
		u, err := url.Parse(c.Link)
		if err != nil {
			t.Fatalf("%s：link 无法解析：%v", c.Name, err)
		}
		var keys []string
		for k := range u.Query() {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		want := append([]string(nil), c.Query...)
		sort.Strings(want)
		if strings.Join(keys, ",") != strings.Join(want, ",") {
			t.Errorf("%s：link %q 的查询键是 %v，golden 的 query 写的是 %v", c.Name, c.Link, keys, want)
		}
		if len(want) > 0 && c.Consumer == "" {
			t.Errorf("%s：带查询参数的地址必须写明由哪个页面读（consumer）", c.Name)
		}
	}
}

func TestJoin(t *testing.T) {
	cases := []struct{ base, link, want string }{
		{"", "/?wf=a", ""},
		{"https://rm.example.com", "", "https://rm.example.com"},
		{"https://rm.example.com/", "/?wf=a&s=b", "https://rm.example.com/?wf=a&s=b"},
		{"https://rm.example.com", "/?wf=a", "https://rm.example.com/?wf=a"},
		{"https://rm.example.com/app/", "/?wf=a", "https://rm.example.com/app/?wf=a"},
		{"https://rm.example.com/app", "/docs/x?y=1", "https://rm.example.com/app/docs/x?y=1"},
		{"https://rm.example.com/?lang=zh", "/?wf=a", "https://rm.example.com/?lang=zh&wf=a"},
		{"https://rm.example.com/", "relative", "https://rm.example.com/"},
		{"https://rm.example.com/", "//evil.example.net/x", "https://rm.example.com/"},
		{"  https://rm.example.com/  ", "/?wf=a", "https://rm.example.com/?wf=a"},
		{"%zz", "/?wf=a", "%zz"}, // 解析失败：原样返回，不拼接
		{"https://rm.example.com/#top", "/?wf=a", "https://rm.example.com/?wf=a#top"},
		// 已经转义过的路径原样保留（以前会被转义第二遍：%E9 → %25E9，点开找不到项目）
		{"https://rm.example.com/", "/work/%E9%A1%B9%E7%9B%AE-A?task=3", "https://rm.example.com/work/%E9%A1%B9%E7%9B%AE-A?task=3"},
		{"https://rm.example.com/", "/work/my%20proj?quick=offered", "https://rm.example.com/work/my%20proj?quick=offered"},
		{"https://rm.example.com/", "/group/grp:abc%2Fdef", "https://rm.example.com/group/grp:abc%2Fdef"},
		{"https://rm.example.com/app/", "/work/wf%20b%2F%E4%B8%AD?quick=offered", "https://rm.example.com/app/work/wf%20b%2F%E4%B8%AD?quick=offered"},
		{"https://rm.example.com/a%20b/", "/exec/r/ab12cd?run=run-9", "https://rm.example.com/a%20b/exec/r/ab12cd?run=run-9"},
	}
	for _, c := range cases {
		if got := Join(c.base, c.link); got != c.want {
			t.Errorf("Join(%q, %q) = %q，期望 %q", c.base, c.link, got, c.want)
		}
	}
}

// 对 golden 里的每条地址、几种常见的点击地址写法：拼出来的网址路径与查询串都和原链接一模一样（只多一个前缀）。
func TestJoinPreservesEveryGoldenLink(t *testing.T) {
	bases := map[string]string{
		"https://rm.example.com":          "",
		"https://rm.example.com/":         "",
		"https://rm.example.com/app/":     "/app",
		"https://rm.example.com:8443/rm":  "/rm",
		"http://192.168.1.20:18775/":      "",
		"https://rm.example.com/sub%20x/": "/sub%20x",
	}
	for _, c := range loadGolden(t) {
		lu, err := url.Parse(c.Link)
		if err != nil {
			t.Fatal(err)
		}
		for base, prefix := range bases {
			got := Join(base, c.Link)
			u, err := url.Parse(got)
			if err != nil {
				t.Fatalf("%s + %s 拼出来的不是网址：%q（%v）", base, c.Link, got, err)
			}
			if want := prefix + lu.EscapedPath(); u.EscapedPath() != want {
				t.Errorf("%s：Join(%q, %q) 路径 %q，期望 %q", c.Name, base, c.Link, u.EscapedPath(), want)
			}
			if u.RawQuery != lu.RawQuery {
				t.Errorf("%s：Join(%q, %q) 查询串 %q，期望 %q", c.Name, base, c.Link, u.RawQuery, lu.RawQuery)
			}
			// 还原：路径里的编号解码后要回到原来的编号
			if strings.HasPrefix(c.Link, "/work/") || strings.HasPrefix(c.Link, "/group/") {
				if want := prefixDecoded(prefix) + lu.Path; u.Path != want {
					t.Errorf("%s：Join(%q, %q) 解码后的路径 %q，期望 %q", c.Name, base, c.Link, u.Path, want)
				}
			}
		}
	}
}

func prefixDecoded(p string) string {
	d, err := url.PathUnescape(p)
	if err != nil {
		return p
	}
	return d
}

func TestWorkflowIDsSurviveBuildAndJoin(t *testing.T) {
	for _, id := range []string{"wf-1", "wf b/中", "项目 A", "a%b", "x?y=1&z=2", "p+q", "e2e ntfy 链接", "a#b", "  spaced  "} {
		want := strings.TrimSpace(id) // 首尾空白一律去掉（路径与查询串两种写法一致）
		t.Run(id, func(t *testing.T) {
			// 路径里的编号：解码后回到原编号
			for name, link := range map[string]string{"work-task": WorkTask(id, 7), "work-offered": WorkOffered(id), "group": Group(id)} {
				u, err := url.Parse(Join("https://rm.example.com/", link))
				if err != nil {
					t.Fatalf("%s：拼出来的不是网址：%v", name, err)
				}
				if got := strings.TrimPrefix(strings.TrimPrefix(u.Path, "/work/"), "/group/"); got != want {
					t.Errorf("%s：路径里的编号解码后是 %q，期望 %q", name, got, want)
				}
			}
			// 查询串里的编号：解码后回到原编号
			for name, link := range map[string]string{"home": Home(id, "sess-1"), "confirm": Confirm(id, "Q2")} {
				u, err := url.Parse(Join("https://rm.example.com/", link))
				if err != nil {
					t.Fatalf("%s：拼出来的不是网址：%v", name, err)
				}
				if got := u.Query().Get("wf"); got != want {
					t.Errorf("%s：查询串里的工作流编号解码后是 %q，期望 %q", name, got, want)
				}
			}
		})
	}
}

func TestConfirmRefValidation(t *testing.T) {
	// 与网页 deepLinkTarget 的 /^Q[1-9]\d{0,5}$/ 一致：不带前导 0、最多 6 位
	for ref, want := range map[string]string{
		"Q1":          "/?wf=w&q=Q1",
		" Q23 ":       "/?wf=w&q=Q23",
		"Q123456":     "/?wf=w&q=Q123456",
		"":            "/?wf=w",
		"q1":          "/?wf=w",
		"Q":           "/?wf=w",
		"Q0":          "/?wf=w",
		"Q01":         "/?wf=w",
		"Q1x":         "/?wf=w",
		"Q-1":         "/?wf=w",
		"23":          "/?wf=w",
		"Q1234567":    "/?wf=w", // 超过 6 位：网页的解析也不认
		"Q1&wf=other": "/?wf=w",
	} {
		if got := Confirm("w", ref); got != want {
			t.Errorf("Confirm(w, %q) = %q，期望 %q", ref, got, want)
		}
	}
}

func TestBuildersWithoutTargets(t *testing.T) {
	if got := Home("", ""); got != "/" {
		t.Errorf("Home 什么都不给应是首页：%q", got)
	}
	if got := Home("  ", "\t"); got != "/" {
		t.Errorf("只有空白也算没给：%q", got)
	}
	if got := Group(""); got != "/group" {
		t.Errorf("没有群编号应是群列表：%q", got)
	}
	if got := WorkTask("", 5); got != "/work?task=5" {
		t.Errorf("没有工作流时任务页自己挑项目：%q", got)
	}
	if got := WorkOffered(""); got != "/work?quick=offered" {
		t.Errorf("%q", got)
	}
	if got := ExecRun("  ", "run-1"); got != Exec {
		t.Errorf("没有线程键退回终端页：%q", got)
	}
	if got := ExecRun("k1", ""); got != "/exec/r/k1" {
		t.Errorf("没有运行编号只打开线程页：%q", got)
	}
}
