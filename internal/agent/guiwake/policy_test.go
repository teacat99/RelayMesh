package guiwake

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// 源码层面的「不变量」：GUI 唤醒被设计成只做三件事——在页面里读事实（Runtime.evaluate）、把文字插进输入框
// （Input.insertText）、点一个按钮（Input.dispatchMouseEvent）。它不抢窗口焦点、不导航、不关页面、不按键、不碰网络与存储。
// 这些测试把这条边界写成断言：以后谁往里加了别的 CDP 方法或页面脚本能力，测试会失败，逼着他去改设计文档并重新征得同意。

type literal struct {
	file  string
	value string
}

// sourceLiterals 返回包里所有非测试源文件中的字符串字面量（解析 AST，不会被注释误伤）。
func sourceLiterals(t *testing.T) []literal {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("找不到源文件：%v", err)
	}
	fset := token.NewFileSet()
	var out []literal
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("解析 %s：%v", name, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if bl, ok := n.(*ast.BasicLit); ok && bl.Kind == token.STRING {
				if v, err := strconv.Unquote(bl.Value); err == nil {
					out = append(out, literal{file: name, value: v})
				}
			}
			return true
		})
	}
	return out
}

func TestPolicy_OnlyThreeCDPMethodsAreEverNamed(t *testing.T) {
	allowed := map[string]bool{"Runtime.evaluate": true, "Input.insertText": true, "Input.dispatchMouseEvent": true}
	methodLike := regexp.MustCompile(`^(Accessibility|Audits|Browser|CSS|Debugger|DOM|DOMDebugger|Emulation|Fetch|Input|IO|Log|Network|Overlay|Page|Performance|Runtime|Security|Storage|Target)\.[a-z][A-Za-z]+$`)
	used := map[string]bool{}
	for _, l := range sourceLiterals(t) {
		if methodLike.MatchString(l.value) {
			if !allowed[l.value] {
				t.Errorf("%s 里出现了不在白名单里的 CDP 方法 %q（要加就先改设计文档 §3 并征得同意）", l.file, l.value)
			}
			used[l.value] = true
		}
	}
	// 反过来：白名单里的三个方法确实都在用（避免白名单悄悄变宽而没人察觉）
	var names []string
	for m := range allowed {
		if !used[m] {
			names = append(names, m)
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		t.Errorf("白名单里有从未使用的方法：%v", names)
	}
}

func TestPolicy_PageScriptsHaveNoNetworkStorageNavigationOrSyntheticInput(t *testing.T) {
	banned := []string{
		"fetch(", "XMLHttpRequest", "WebSocket", "EventSource", "sendBeacon", "importScripts", "import(",
		"localStorage", "sessionStorage", "indexedDB", "document.cookie", "caches.",
		"window.open", "location.href", "location.assign", "location.replace", "location.reload", "history.pushState",
		"navigator.", "eval(", "new Function", "setTimeout(", "setInterval(",
		".click()", "dispatchEvent", "new MouseEvent", "new KeyboardEvent", "new InputEvent", "new ClipboardEvent",
		"clipboard", "execCommand('insertText'", `execCommand("insertText"`, "execCommand('paste'", "execCommand('insertHTML'",
		"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write",
		".submit()", "requestSubmit",
	}
	checked := 0
	for _, l := range sourceLiterals(t) {
		if l.file != "scripts.go" && l.file != "survey_script.go" {
			continue
		}
		checked++
		for _, b := range banned {
			if strings.Contains(l.value, b) {
				t.Errorf("%s 的页面脚本里出现了 %q：页面脚本只许读事实、聚焦与滚动；输入与点击一律走 CDP 的受信任输入", l.file, b)
			}
		}
	}
	if checked == 0 {
		t.Fatal("没有读到 scripts.go 里的任何字符串字面量：测试自身失效")
	}
}

func TestPolicy_NoWindowStealingOrBrowserControlAnywhereInGoSources(t *testing.T) {
	banned := []string{"bringToFront", "activateTarget", "Page.navigate", "Target.closeTarget", "Browser.close", "Page.close"}
	for _, l := range sourceLiterals(t) {
		for _, b := range banned {
			if strings.Contains(l.value, b) {
				t.Errorf("%s 的字符串里出现了 %q：GUI 唤醒不抢前台、不导航、不关页面", l.file, b)
			}
		}
	}
	// 源码文本（含标识符）里也不能出现：防止有人用拼接绕过字面量检查
	files, _ := filepath.Glob("*.go")
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		code := stripGoComments(string(raw))
		for _, b := range banned {
			if strings.Contains(code, b) {
				t.Errorf("%s 的代码里出现了 %q", name, b)
			}
		}
	}
}

// stripGoComments 去掉整行与行尾的 // 注释（足够用于这里的关键字检查）。
func stripGoComments(src string) string {
	var out []string
	for _, line := range strings.Split(src, "\n") {
		if i := strings.Index(line, "//"); i >= 0 && !strings.Contains(line[:i], `"`) && !strings.Contains(line[:i], "`") {
			line = line[:i]
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
