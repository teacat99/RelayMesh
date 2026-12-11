package cli

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
)

// gui-wake survey 的命令行层（#324）：参数校验、报告文件、摘要输出。真实的勘察流程（要无头 Chrome 与假页面）在 guiwake 包的测试里。

const surveyRepo = "repo:github.com/owner/name"

func surveyCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	code, env := runCLI(t, append([]string{"gui-wake", "survey"}, args...), nil)
	return code, out(env), errOut(env)
}

// 勘察不读不写 Agent 的数据目录与同意文件：--data-dir 以及别的动作的选项一律拒绝；它自己的选项也不能用在别的动作上。
func TestGuiWakeSurveyFlagsBelongToSurvey(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"--data-dir", dir},
		{"--allow", "probe"},
		{"--conv", "x"},
		{"--json"},
		{"--maintain", "observe"},
	} {
		code, _, stderr := surveyCLI(t, append([]string{"--repo", surveyRepo}, args...)...)
		if code != 2 || !strings.Contains(stderr, "不用于 gui-wake survey") {
			t.Errorf("survey %v：code=%d stderr=%q", args, code, stderr)
		}
	}
	for _, action := range []string{"status", "disable", "probe", "check", "enable"} {
		for _, flagArgs := range [][]string{{"--yes"}, {"--expand", "none"}, {"--also-expand", "x"}, {"--probe-add-entry"}, {"--redact", "all"}, {"--out", "x.json"}, {"--page-title", "x"}, {"--timeout", "5s"}} {
			args := append([]string{"gui-wake", action}, flagArgs...)
			args = append(args, "--data-dir", dir)
			if action == "check" {
				args = append(args, "--repo", surveyRepo)
			}
			if action == "enable" {
				args = append(args, "--allow", "probe")
			}
			code, env := runCLI(t, args, nil)
			if code != 2 || !strings.Contains(errOut(env), "不用于 gui-wake "+action) {
				t.Errorf("%s %v：code=%d stderr=%q", action, flagArgs, code, errOut(env))
			}
		}
	}
	// 不认识的动作的提示里有 survey
	if code, env := runCLI(t, []string{"gui-wake", "nope"}, nil); code != 2 || !strings.Contains(errOut(env), "survey") {
		t.Errorf("不认识的动作：code=%d stderr=%q", code, errOut(env))
	}
}

func TestGuiWakeSurveyRejectsBadArguments(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--expand", "x"}, "ask / auto / none"},
		{[]string{"--redact", "weird"}, "normal / all / none"},
		{[]string{"--timeout", "500ms"}, "1 秒"},
		{[]string{"--also-expand", "("}, "正则"},
		{[]string{"--repo", "github.com/owner/name"}, "--repo"},
		{[]string{"--repo", "repo:"}, "--repo"},
	} {
		code, _, stderr := surveyCLI(t, c.args...)
		if code != 2 || !strings.Contains(stderr, "参数错误") || !strings.Contains(stderr, c.want) {
			t.Errorf("%v：code=%d stderr=%q，应含 %q", c.args, code, stderr, c.want)
		}
	}
}

// 调试端口不是回环地址：不发任何请求，退出码 2，报告照样写出来。
func TestGuiWakeSurveyRefusesNonLoopbackAndWritesReport(t *testing.T) {
	report := filepath.Join(t.TempDir(), "r.json")
	code, stdout, stderr := surveyCLI(t, "--endpoint", "http://example.com:9222", "--repo", surveyRepo, "--yes", "--out", report)
	if code != 2 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	rep := readSurveyReport(t, report)
	if rep.Result != guiwake.SurveyResultRefused {
		t.Errorf("result=%s", rep.Result)
	}
	if !strings.Contains(stdout, "预检没通过（什么都没点）：endpoint_not_loopback") || !strings.Contains(stdout, "只接受 http://127.0.0.1:<端口>") {
		t.Errorf("摘要里应说清楚原因与怎么办：%q", stdout)
	}
}

// 连不上调试端口：退出码 2；报告写成 0600；摘要里指路。
func TestGuiWakeSurveyUnreachableWritesPrivateReport(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("拿不到本机端口：%v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	report := filepath.Join(t.TempDir(), "sub-report.json")
	code, stdout, stderr := surveyCLI(t, "--endpoint", "http://127.0.0.1:"+strconv.Itoa(port), "--repo", surveyRepo, "--yes", "--timeout", "2s", "--out", report)
	if code != 2 || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	// Windows 没有 POSIX 权限位（统一报 0666），权限位只在其它系统上核对。
	if st, err := os.Stat(report); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Errorf("报告应写成 0600：%v %v", st, err)
	}
	rep := readSurveyReport(t, report)
	if rep.Result != guiwake.SurveyResultRefused || len(rep.Expansions) != 0 || rep.NewComposer != nil {
		t.Errorf("连不上就不该有勘察内容：%+v", rep)
	}
	for _, want := range []string{"报告已写入：" + report, "已遮盖路径与较长的文字", "预检没通过（什么都没点）：unreachable", "--remote-debugging-port"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("输出里应有 %q：\n%s", want, stdout)
		}
	}
}

// --redact none 的报告含原文，要在输出里明说。
func TestGuiWakeSurveyRedactNoneIsFlagged(t *testing.T) {
	report := filepath.Join(t.TempDir(), "r.json")
	code, stdout, _ := surveyCLI(t, "--endpoint", "http://example.com:9222", "--yes", "--redact", "none", "--out", report)
	if code != 2 || !strings.Contains(stdout, "未遮盖，含原文") {
		t.Errorf("code=%d stdout=%q", code, stdout)
	}
	code, stdout, _ = surveyCLI(t, "--endpoint", "http://example.com:9222", "--yes", "--redact", "all", "--out", report)
	if code != 2 || !strings.Contains(stdout, "全部文字已遮盖") {
		t.Errorf("code=%d stdout=%q", code, stdout)
	}
}

// 默认的报告文件名在当前目录下：gui-survey-report-<UTC 时间>.json。
func TestGuiWakeSurveyDefaultReportName(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Skip(err)
	}
	defer func() { _ = os.Chdir(old) }()
	code, stdout, _ := surveyCLI(t, "--endpoint", "http://example.com:9222", "--yes")
	if code != 2 {
		t.Fatalf("code=%d stdout=%q", code, stdout)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "gui-survey-report-*.json"))
	if len(matches) != 1 {
		t.Fatalf("应在当前目录写出一个默认命名的报告：%v", matches)
	}
}

// stdin 是 /dev/null（systemd / cron / ExecMesh 的常态）或不是文件时，后面没有人可问。
func TestSurveyCanAskRejectsDevNullAndBuffers(t *testing.T) {
	if surveyCanAsk(strings.NewReader("y\n")) {
		t.Error("缓冲区不是终端")
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Skip(err)
	}
	defer null.Close()
	old := isInteractive
	defer func() { isInteractive = old }()
	isInteractive = func(io.Reader) bool { return true } // 模拟「Linux 上 /dev/null 被当成字符设备」
	if surveyCanAsk(null) {
		t.Error("/dev/null 后面没有人，不该问")
	}
	if !surveyCanAsk(strings.NewReader("")) {
		t.Error("isInteractive 说是终端、又不是 /dev/null 文件的，应当可以问（测试注入）")
	}
}

func TestSurveyReasonHintCoversKnownReasons(t *testing.T) {
	for _, r := range []string{"unreachable", "ws_failed", "no_page", "ambiguous_page", "endpoint_not_loopback", "ws_not_loopback", "sidebar_count_2", "blocked_dialog",
		"draft_present", "stale_new_composer", "multiple_selected", "repo_not_found", "repo_ambiguous", "new_agent_missing", "new_agent_ambiguous", "new_agent_disabled", "no_repo_given"} {
		if surveyReasonHint(r) == "" {
			t.Errorf("预检原因 %q 没有对应的指路", r)
		}
	}
	if surveyReasonHint("something_else") != "" {
		t.Error("不认识的原因不该编造指路")
	}
}

func readSurveyReport(t *testing.T, path string) *guiwake.SurveyReport {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读报告失败：%v", err)
	}
	var rep guiwake.SurveyReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("报告不是合法的 JSON：%v\n%s", err, raw)
	}
	return &rep
}
