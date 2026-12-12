package hygiene

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// 公开文档不带内部编号，也不指向私有库独有的路径。
//
// README、更新日志、docs/ 下的手册与四个公开工作流都是写给陌生读者看的（docs/ 还随二进制内嵌，经 MCP 工具 usage_guide
// 读给接入的智能体）。里面的 `#376` 这样的任务号、`D-161` 这样的决策号、`Q369` 这样的确认项号，只在私有库的记录里有意义；
// `scripts/e2e-terminal/…` 这样的路径，公开库里根本没有这个文件——读者点不开、搜不到，只会觉得这份文档没写完。
// 公开库发布后的残留扫描每次都翻出一批这类东西（v2.1.0、v2.2.0 各一次），所以把它钉在 `go test` 上：
// 私有树与公开树都会跑到这条，写文档时就会被拦下，不必等发布后再整理。
//
// 要引用一次改动，写功能名或版本号，不写内部编号；讲「编号引用」这个功能本身时要举例，用约定的示例编号（exampleRefs）。

// exampleRefs 是文档里讲「编号引用」功能时反复用到的示例编号，不对应任何真实的任务 / 确认项。
var exampleRefs = map[string]bool{
	"#12": true, "#13": true, "#14": true, "#164": true,
	"Q12": true, "Q23": true, "Q89": true,
}

// publicAndroidScripts 是公开库里 scripts/ 下唯一存在的文件（与 scripts/lib/public-sync-common.sh 的
// RELAYMESH_PUBLIC_ANDROID_SCRIPTS 一致，下面的 TestPublicDocsAllowedScriptsMatchSync 在私有树里核对）。
var publicAndroidScripts = []string{
	"apk-info.sh", "build-agent-lib.sh", "build-apk.sh", "lib-sdk.sh", "sign-apk.sh", "stage-apk.sh",
}

// publicWorkflows 是会进公开库的四个工作流（私有库独有的同步工作流不在其中）。
var publicWorkflows = []string{
	".github/workflows/ci.yml",
	".github/workflows/docker-publish.yml",
	".github/workflows/docker-publish-agent.yml",
	".github/workflows/release-binaries.yml",
}

var (
	taskRefRE     = regexp.MustCompile(`(^|[^A-Za-z0-9&/$#])(#[0-9]+)\b`)
	decisionRefRE = regexp.MustCompile(`\bD-[0-9]+\b`)
	confirmRefRE  = regexp.MustCompile(`\bQ[0-9]+\b`)
	scriptPathRE  = regexp.MustCompile(`\bscripts/[A-Za-z0-9_./*-]*`)
	privateDirRE  = regexp.MustCompile(`\.cursor/(decisions|sessions|design|planning|rules|skills|tmp)\b|RelayMesh-Private|sync-public-(release|docs)`)
)

// repoRoot 返回仓库根目录；不是在仓库里跑（找不到 go.mod）就跳过。
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skipf("找不到仓库根目录的 go.mod（%s），跳过: %v", root, err)
	}
	return root
}

// publicDocFiles 列出所有写给公开读者看的文件（相对仓库根，正斜杠）。
// 其中任何一个读不到都直接失败：文件被挪走或改名时，守卫不能悄悄少扫一份。
func publicDocFiles(t *testing.T, root string) []string {
	t.Helper()
	files := []string{"README.md", "CHANGELOG.md"}
	md, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(md) == 0 {
		t.Fatal("docs/ 下一份 .md 都没有：目录被挪走了？守卫要跟着改")
	}
	sort.Strings(md)
	for _, f := range md {
		rel, err := filepath.Rel(root, f)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, filepath.ToSlash(rel))
	}
	return append(files, publicWorkflows...)
}

type docFinding struct {
	file string
	line int
	kind string
	hit  string
	text string
}

// scanPublicDoc 逐行找出一份文件里不该出现的东西。
func scanPublicDoc(rel, text string) []docFinding {
	allowedScripts := map[string]bool{"scripts/android": true, "scripts/android/": true}
	for _, s := range publicAndroidScripts {
		allowedScripts["scripts/android/"+s] = true
	}
	var out []docFinding
	for i, line := range strings.Split(text, "\n") {
		add := func(kind, hit string) {
			out = append(out, docFinding{file: rel, line: i + 1, kind: kind, hit: hit, text: strings.TrimSpace(line)})
		}
		for _, m := range taskRefRE.FindAllStringSubmatch(line, -1) {
			if !exampleRefs[m[2]] {
				add("任务号", m[2])
			}
		}
		for _, m := range decisionRefRE.FindAllString(line, -1) {
			add("决策号", m)
		}
		for _, m := range confirmRefRE.FindAllString(line, -1) {
			if !exampleRefs[m] {
				add("确认项号", m)
			}
		}
		for _, m := range scriptPathRE.FindAllString(line, -1) {
			p := strings.TrimRight(m, ".-")
			if !allowedScripts[p] {
				add("私有库脚本路径", p)
			}
		}
		for _, m := range privateDirRE.FindAllString(line, -1) {
			add("私有库记录 / 工作流", m)
		}
	}
	return out
}

// bareScriptRE 匹配「裸」的私有库脚本文件名（不带 scripts/ 前缀，例如 `deploy-direct.sh`）——只靠路径规则拦不住它们。
// 名单取自私有树 scripts/ 与 scripts/lib/ 下的 *.sh；公开树里没有这些文件，返回 nil、不扫。
func bareScriptRE(root string) *regexp.Regexp {
	var names []string
	for _, dir := range []string{"scripts", filepath.Join("scripts", "lib")} {
		files, _ := filepath.Glob(filepath.Join(root, dir, "*.sh"))
		for _, f := range files {
			names = append(names, regexp.QuoteMeta(filepath.Base(f)))
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	return regexp.MustCompile(`(^|[^A-Za-z0-9_.-])(` + strings.Join(names, "|") + `)`)
}

// scanBareScripts 逐行找出裸的私有库脚本文件名；带 scripts/ 前缀的写法已由 scanPublicDoc 的路径规则报告，这里不重复。
func scanBareScripts(rel, text string, re *regexp.Regexp) []docFinding {
	if re == nil {
		return nil
	}
	var out []docFinding
	for i, line := range strings.Split(text, "\n") {
		for _, m := range re.FindAllStringSubmatchIndex(line, -1) {
			start, end := m[4], m[5]
			if strings.HasSuffix(line[:start], "scripts/") || strings.HasSuffix(line[:start], "scripts/lib/") {
				continue
			}
			out = append(out, docFinding{file: rel, line: i + 1, kind: "私有库脚本名", hit: line[start:end], text: strings.TrimSpace(line)})
		}
	}
	return out
}

func TestPublicDocsHaveNoInternalReferences(t *testing.T) {
	root := repoRoot(t)
	bare := bareScriptRE(root)
	var all []docFinding
	for _, rel := range publicDocFiles(t, root) {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("读不到 %s：%v", rel, err)
		}
		all = append(all, scanPublicDoc(rel, string(b))...)
		all = append(all, scanBareScripts(rel, string(b), bare)...)
	}
	if len(all) == 0 {
		return
	}
	// 默认只列前 40 条，免得一次写了很多时刷屏；RM_HYGIENE_ALL=1 列全部。
	limit := 40
	if os.Getenv("RM_HYGIENE_ALL") == "1" {
		limit = len(all)
	}
	var sb strings.Builder
	for i, f := range all {
		if i >= limit {
			fmt.Fprintf(&sb, "  …还有 %d 处（RM_HYGIENE_ALL=1 列全部）\n", len(all)-limit)
			break
		}
		text := []rune(f.text)
		if len(text) > 110 {
			text = append(text[:110], '…')
		}
		fmt.Fprintf(&sb, "  %s:%d  %s %s  ｜%s\n", f.file, f.line, f.kind, f.hit, string(text))
	}
	t.Fatalf("公开文档里有 %d 处只对私有库有意义的内容（写功能名或版本号，不写内部编号 / 私有路径；举例用 #12 / Q12 / Q23 这类示例编号）：\n%s", len(all), sb.String())
}

// 扫描规则本身的自测：几种该拦的、几种该放行的，防止正则改坏之后守卫悄悄变成摆设。
func TestScanPublicDocRules(t *testing.T) {
	flagged := []struct{ text, hit string }{
		{"收尾判定（#376，取代回复窗口）", "#376"},
		{"见决策 D-161", "D-161"},
		{"（Q369 b，需要仓库所有者配置）", "Q369"},
		{"跑 `scripts/e2e-terminal/e2e/launcher-run.mjs`", "scripts/e2e-terminal/e2e/launcher-run.mjs"},
		{"用 scripts/release-notes.sh 生成", "scripts/release-notes.sh"},
		{"详见 .cursor/decisions.md", ".cursor/decisions"},
		{"推到 RelayMesh-Private", "RelayMesh-Private"},
		{"#400 之前默认 1536 MB", "#400"},
	}
	for _, c := range flagged {
		got := scanPublicDoc("x.md", c.text)
		found := false
		for _, f := range got {
			if f.hit == c.hit {
				found = true
			}
		}
		if !found {
			t.Errorf("%q 应该被拦下（命中 %q），实际 %+v", c.text, c.hit, got)
		}
	}
	passed := []string{
		"任务写 `#12`，确认项写 `Q12`，再如 `Q23`、`Q89→#164`、`#13 #14`",
		"见 [构建](docs/terminal-operations.md#12-2-构建) 与 &#39; 与 #fff 与 #1a2b3c",
		"Android 构建脚本 `scripts/android/build-apk.sh`、`scripts/android/sign-apk.sh`，目录 `scripts/android/`",
		"在 `~/.cursor/mcp.json` 里加入配置；`.cursor/mcp.json` 放项目根目录",
		"`https://example.com/#/路由` 与 `a/b#12` 不是编号引用",
		"HTTP/2 与 D-Bus 与 FQ1 不是编号",
	}
	for _, text := range passed {
		if got := scanPublicDoc("x.md", text); len(got) != 0 {
			t.Errorf("%q 不该被拦，却命中了 %+v", text, got)
		}
	}
}

// 裸脚本名规则的自测：名单取自 scripts/ 下的文件；加了路径前缀的写法不重复报，别人自己的同名前缀 / 公开脚本不误伤。
func TestScanBareScripts(t *testing.T) {
	root := t.TempDir()
	if bareScriptRE(root) != nil {
		t.Fatal("没有 scripts/ 时应该返回 nil（公开树里不扫裸脚本名）")
	}
	for _, f := range []string{"scripts/deploy-direct.sh", "scripts/test-deploy-direct-lock.sh", "scripts/lib/public-sync-common.sh"} {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	re := bareScriptRE(root)
	if re == nil {
		t.Fatal("scripts/ 下有脚本时应该生成匹配规则")
	}
	cases := []struct {
		text string
		want int
	}{
		{"热更用 `deploy-direct.sh`", 1},
		{"先 bash deploy-direct.sh，再看 test-deploy-direct-lock.sh", 2},
		{"（public-sync-common.sh 里的白名单）", 1},
		{"路径写法 scripts/deploy-direct.sh 由路径规则报告，这里不重复", 0},
		{"自己项目里的 my-deploy-direct.sh、verify.sh 与根目录的 install.sh", 0},
	}
	for _, c := range cases {
		if got := scanBareScripts("x.md", c.text, re); len(got) != c.want {
			t.Errorf("%q 应该命中 %d 处，实际 %+v", c.text, c.want, got)
		}
	}
}

// 守卫里放行的脚本清单必须和公开库同步脚本里的白名单一致（只在私有树里能核对；公开树里没有那份脚本，跳过）。
func TestPublicDocsAllowedScriptsMatchSync(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "scripts", "lib", "public-sync-common.sh"))
	if err != nil {
		t.Skipf("没有 scripts/lib/public-sync-common.sh（公开树）：%v", err)
	}
	m := regexp.MustCompile(`(?m)^RELAYMESH_PUBLIC_ANDROID_SCRIPTS="([^"]*)"`).FindSubmatch(b)
	if m == nil {
		t.Fatal("public-sync-common.sh 里找不到 RELAYMESH_PUBLIC_ANDROID_SCRIPTS=\"…\"，守卫要跟着改")
	}
	want := strings.Fields(string(m[1]))
	got := append([]string(nil), publicAndroidScripts...)
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(want, " ") != strings.Join(got, " ") {
		t.Fatalf("publicdocs_test.go 的 publicAndroidScripts 与同步白名单不一致：\n  同步白名单: %v\n  守卫里:     %v\n（两处要一起改）", want, got)
	}
}
