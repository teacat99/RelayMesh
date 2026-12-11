package guiwake

import (
	"context"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 只读勘察（survey.go）的测试。不需要 Chrome 的部分在这里（所有平台都能编译与运行）：参数、静态保证、预检拒绝里不用页面的几种；
// 要真实浏览器的流程测试在 survey_chrome_test.go（目标始终是 testdata/fake-agents.html 里的「假 Cursor Agents 页面」，绝不碰真实的 Cursor）。

func TestSurveyOptionsValidate(t *testing.T) {
	d := SurveyOptions{}.withDefaults()
	if d.Endpoint != "http://127.0.0.1:9222" || d.Redact != SurveyRedactNormal || d.PageTitle != "Cursor Agents" || d.Timeout != 8*time.Second || d.Yes {
		t.Errorf("默认值不对：%+v", d)
	}
	if err := (SurveyOptions{}).Validate(); err != nil {
		t.Errorf("全默认应当合法：%v", err)
	}
	cases := []struct {
		name string
		o    SurveyOptions
		want string
	}{
		{"expand 写错", SurveyOptions{Expand: "x"}, "ask / auto / none"},
		{"redact 写错", SurveyOptions{Redact: "weird"}, "normal / all / none"},
		{"timeout 太小", SurveyOptions{Timeout: 500 * time.Millisecond}, "1 秒"},
		{"also-expand 不是正则", SurveyOptions{AlsoExpand: "("}, "正则"},
	}
	for _, c := range cases {
		err := c.o.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：err=%v，应含 %q", c.name, err, c.want)
		}
	}
	for _, ok := range []string{SurveyExpandAsk, SurveyExpandAuto, SurveyExpandNone, ""} {
		if err := (SurveyOptions{Expand: ok}).Validate(); err != nil {
			t.Errorf("expand=%q 应当合法：%v", ok, err)
		}
	}
	if re := regexp.MustCompile("(?i)" + surveyExcludeLabel); !re.MatchString("Attach file") || !re.MatchString("发送") || re.MatchString("Folder") {
		t.Error("排除词应匹配附件 / 发送，不该匹配 Folder")
	}
}

// 勘察的代码里没有任何会写的动作：不输入文字、不按任何键、不导航、不关目标、不拖拽 / 滚轮、不碰数据目录与同意文件；
// 页面里执行的辅助脚本只读（允许的写只有挂载 / 删除 window.__rmSurvey）。
func TestSurveyStaticNoWrites(t *testing.T) {
	code := func(path string) string {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var keep []string
		for _, l := range strings.Split(string(raw), "\n") {
			if !regexp.MustCompile(`^\s*//`).MatchString(l) {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	goSrc := code("survey.go")
	for _, bad := range []string{
		`insertText`, `Page.navigate`, `Page.reload`, `Target.closeTarget`, `Target.createTarget`, `/json/close`, `/json/new`,
		`dispatchKeyEvent`, `"Enter"`, `"Escape"`, `rawKeyDown`, `keyDown`, `windowsVirtualKeyCode`,
		`mouseWheel`, `dragIntercepted`, `Input.dispatchDragEvent`, `Input.insertText`,
		`os.WriteFile`, `os.Create`, `os.OpenFile`, `os.Remove`, `ReadConsent`, `WriteConsent`, `ConsentPath`, `DataDir`,
	} {
		if strings.Contains(goSrc, bad) {
			t.Errorf("survey.go 里不该出现 %s", bad)
		}
	}
	// 页面脚本是 survey_script.go 里的常量（和 scripts.go 一样，不用 go:embed）；去掉 // 注释行再检查
	var keep []string
	for _, l := range strings.Split(surveyHelperJS, "\n") {
		if !regexp.MustCompile(`^\s*//`).MatchString(l) {
			keep = append(keep, l)
		}
	}
	helper := strings.Join(keep, "\n")
	if len(helper) < 2000 {
		t.Fatalf("页面辅助脚本太短：%d 字节", len(helper))
	}
	for _, bad := range []string{
		`\.click\(`, `\.focus\(`, `\.blur\(`, `dispatchEvent`, `\.submit\(`, `\.innerHTML`, `\.textContent\s*=[^=]`, `\.value\s*=[^=]`,
		`\.setAttribute\(`, `\.append\(`, `\.appendChild\(`, `\.remove\(`, `execCommand`, `fetch\(`, `XMLHttpRequest`, `localStorage`, `sessionStorage`, `document\.cookie`,
	} {
		if regexp.MustCompile(bad).MatchString(helper) {
			t.Errorf("页面辅助脚本里不该出现 %s", bad)
		}
	}
}

// 预检拒绝：调试端口不是回环地址 → 不发任何请求（用一个会解析不了的域名也不会去解析）。
func TestSurveyRefusesNonLoopback(t *testing.T) {
	for _, ep := range []string{"http://example.com:9222", "http://192.168.1.5:9222", "http://localhost.invalid:9222", "https://127.0.0.1:9222", "not a url"} {
		rep, code := RunSurvey(context.Background(), SurveyOptions{Endpoint: ep, Repo: testRepo, Yes: true}, SurveyIO{})
		if code != 2 || rep.Result != SurveyResultRefused {
			t.Errorf("%s：code=%d result=%s，应当拒绝（退出码 2）", ep, code, rep.Result)
			continue
		}
		if reasons, _ := rep.Preflight["reasons"].([]string); len(reasons) != 1 || reasons[0] != "endpoint_not_loopback" {
			t.Errorf("%s：reasons=%v", ep, rep.Preflight["reasons"])
		}
	}
}

func TestSurveyRefusesBadOptions(t *testing.T) {
	rep, code := RunSurvey(context.Background(), SurveyOptions{Expand: "x"}, SurveyIO{})
	if code != 2 || rep.Result != SurveyResultRefused {
		t.Fatalf("code=%d result=%s", code, rep.Result)
	}
	if reasons, _ := rep.Preflight["reasons"].([]string); len(reasons) != 1 || reasons[0] != "bad_options" {
		t.Errorf("reasons=%v", rep.Preflight["reasons"])
	}
}

// 调试端口连不上：退出码 2，什么都没点。
func TestSurveyRefusesUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("拿不到本机端口：%v", err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	rep, code := RunSurvey(context.Background(), SurveyOptions{Endpoint: "http://127.0.0.1:" + strconv.Itoa(addr.Port), Repo: testRepo, Yes: true, Timeout: 2 * time.Second}, SurveyIO{})
	if code != 2 || rep.Result != SurveyResultRefused {
		t.Fatalf("code=%d result=%s", code, rep.Result)
	}
	if reasons, _ := rep.Preflight["reasons"].([]string); len(reasons) != 1 || reasons[0] != "unreachable" {
		t.Errorf("reasons=%v", rep.Preflight["reasons"])
	}
	if len(rep.Expansions) != 0 || rep.NewComposer != nil {
		t.Error("连不上就不该有任何勘察内容")
	}
}

// targetBrief 只留类型与网址形态，不留标题与路径。
func TestSurveyTargetBrief(t *testing.T) {
	cases := map[string]string{
		"about:blank#x":                  "about",
		"vscode-file://vscode-app/a/b":   "vscode-file",
		"https://example.com/secret?q=1": "http",
		"http://127.0.0.1:1/a":           "http",
		"devtools://devtools/bundled/x":  "devtools",
		"file:///home/user/projects/p1":  "other",
		"":                               "other",
	}
	for u, want := range cases {
		got := targetBrief(Target{Type: "page", URL: u, Title: "秘密标题"})
		if got.URL != want || got.Type != "page" {
			t.Errorf("%q → %+v，期望形态 %s", u, got, want)
		}
	}
}
