package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

const checkRepo = "repo:github.com/teacat99/relaymesh-private"

func readyCheckProbe() *termproto.GuiProbe {
	return &termproto.GuiProbe{
		Reachable: true, Pages: 1, Level: termproto.GuiProbeLevel, RowsTotal: 3, Running: 1, ReposTotal: 1,
		Checks: []termproto.GuiCheck{
			{Name: "sidebar", Want: "=1", Got: 1, OK: true},
			{Name: "selected", Want: "<=1", Got: 0, OK: true},
			{Name: "orphan_editors", Want: "=0", Got: 0, OK: true},
			{Name: "foreground_draft", Want: "=0", Got: 0, OK: true},
		},
		Repos: []termproto.GuiProbeRepo{{Repo: checkRepo, Rows: 3, NewAgents: 1, NewEnabled: 1}},
	}
}

func renderCheck(t *testing.T, p *termproto.GuiProbe, code, msg string) string {
	t.Helper()
	env := testEnv(t)
	rep := guiCheckReport{Readiness: termproto.EvaluateNewReadiness(p, code, checkRepo), Code: code, Msg: msg}
	rep.Ready = rep.Readiness.Ready
	if p != nil {
		rep.Proc = p.Proc
	}
	printGuiCheck(env, rep)
	return out(env)
}

func TestGuiWakeCheckNeedsAValidRepo(t *testing.T) {
	dir := t.TempDir()
	code, _, stderr := guiWake(t, dir, "check")
	if code != 2 || !strings.Contains(stderr, "--repo") {
		t.Errorf("没给 --repo：code=%d stderr=%q", code, stderr)
	}
	for _, bad := range []string{"github.com/owner/name", "repo:", "repo:github.com/owner/na me"} {
		code, _, stderr := guiWake(t, dir, "check", "--repo", bad)
		if code != 2 || !strings.Contains(stderr, "--repo") {
			t.Errorf("--repo %q：code=%d stderr=%q", bad, code, stderr)
		}
	}
	// --repo 只属于 check
	for _, action := range []string{"status", "disable", "probe", "enable"} {
		args := []string{action, "--repo", checkRepo}
		if action == "enable" {
			args = append(args, "--allow", "probe")
		}
		code, _, stderr := guiWake(t, dir, args...)
		if code != 2 || !strings.Contains(stderr, "不用于 gui-wake "+action) {
			t.Errorf("%s --repo：code=%d stderr=%q", action, code, stderr)
		}
	}
	// check 不接受别的动作的选项
	if code, _, stderr := guiWake(t, dir, "check", "--repo", checkRepo, "--conv", "x"); code != 2 || !strings.Contains(stderr, "不用于 gui-wake check") {
		t.Errorf("check --conv：code=%d stderr=%q", code, stderr)
	}
}

// 本机没开 GUI 唤醒：不是「探测失败」的含糊报错，而是说清楚为什么、怎么办；退出码非 0，--json 里是同一份结论。
func TestGuiWakeCheckWithoutConsentSaysHowToEnable(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := guiWake(t, dir, "check", "--repo", checkRepo)
	if code != 1 || stderr != "" {
		t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	for _, want := range []string{"没能完成检查", termproto.GuiErrDisabled, "relaymesh-agent gui-wake enable --allow probe,resume,new"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("输出缺少 %q：\n%s", want, stdout)
		}
	}

	code, stdout, _ = guiWake(t, dir, "check", "--repo", checkRepo, "--json")
	var rep guiCheckReport
	if code != 1 || json.Unmarshal([]byte(stdout), &rep) != nil {
		t.Fatalf("--json：code=%d %s", code, stdout)
	}
	if rep.Ready || rep.Readiness.Code != termproto.GuiErrDisabled || rep.Readiness.Advice == "" || len(rep.Readiness.Items) != 9 || rep.Readiness.Repo != checkRepo {
		t.Errorf("--json 的结论：%+v", rep)
	}
	for _, it := range rep.Readiness.Items {
		if it.State != termproto.ReadyUnknown || it.Label == "" {
			t.Errorf("没能检查时每项都是 unknown 且有文字：%+v", it)
		}
	}
}

func TestPrintGuiCheckAllGreen(t *testing.T) {
	s := renderCheck(t, readyCheckProbe(), "", "")
	if !strings.Contains(s, "✅ 新建会话就绪度：都就绪（仓库 "+checkRepo+"）") || strings.Count(s, "  ✅ ") != 9 || strings.Contains(s, "❌") || strings.Contains(s, "→") {
		t.Errorf("全绿：\n%s", s)
	}
	for _, want := range []string{"Cursor 的调试端口连得上", "侧栏里有这个仓库分组：分组里有 3 个会话", "会话行：侧栏共 3 行，其中 1 行在运行", "不保证新会话落在你想要的目录、分支与环境上"} {
		if !strings.Contains(s, want) {
			t.Errorf("输出缺少 %q：\n%s", want, s)
		}
	}
}

func TestPrintGuiCheckShowsRedLightsWithAdvice(t *testing.T) {
	p := readyCheckProbe()
	p.Repos, p.ReposTotal = nil, 0
	p.Blockers = 2
	s := renderCheck(t, p, "", "")
	if !strings.Contains(s, "❌ 新建会话就绪度：2 项没通过") {
		t.Errorf("标题：\n%s", s)
	}
	// 红灯下一行是「你要做什么」，且就是 GuiAdvice 的原文
	for _, c := range []string{termproto.GuiErrRepoNotFound, termproto.GuiErrBlockedDialog} {
		if !strings.Contains(s, "     → "+termproto.GuiAdvice(c)+"\n") {
			t.Errorf("缺少 %s 的建议：\n%s", c, s)
		}
	}
	// 依赖分组的 New Agent 按钮这一项读不出来：问号，不带建议
	if !strings.Contains(s, "❔ 分组里有一个可用的「New Agent」按钮") {
		t.Errorf("未知项：\n%s", s)
	}
	if strings.Count(s, "→") != 2 {
		t.Errorf("只有红灯才有建议：\n%s", s)
	}
}

func TestPrintGuiCheckOldAgentAndUnknownOnly(t *testing.T) {
	p := readyCheckProbe()
	p.Level, p.Running = 0, 0
	for i := range p.Repos {
		p.Repos[i].NewEnabled = 0
	}
	p.Checks = p.Checks[:2] // 旧 Agent 不报 orphan_editors / foreground_draft
	s := renderCheck(t, p, "", "")
	if !strings.Contains(s, "❔ 新建会话就绪度：没有红灯，但有几项这次读不出来") || strings.Contains(s, "❌") {
		t.Errorf("没有红灯但有未知：\n%s", s)
	}
	if !strings.Contains(s, "这个 Agent 较旧，不报其中有几行在运行") {
		t.Errorf("旧 Agent 的提示：\n%s", s)
	}
}

func TestPrintGuiCheckCouldNotRun(t *testing.T) {
	s := renderCheck(t, nil, termproto.GuiErrNoEndpoint, "连不上 127.0.0.1:9222")
	if !strings.Contains(s, "❌ 没能完成检查：no_endpoint —— 连不上 127.0.0.1:9222") || !strings.Contains(s, "   → "+termproto.GuiAdvice(termproto.GuiErrNoEndpoint)) {
		t.Errorf("没能完成检查：\n%s", s)
	}
	if strings.Contains(s, "新建会话就绪度") {
		t.Errorf("没能检查时不该列出逐项结论：\n%s", s)
	}
}

func TestGuiProcLine(t *testing.T) {
	cases := []struct {
		name string
		p    termproto.GuiProc
		want []string
		not  []string
	}{
		{"运行中", termproto.GuiProc{State: termproto.GuiProcRunning, Procs: 14, RSSMB: 2310, UptimeSec: 3*3600 + 12*60, CPUNow: 3.04, CPUAvg: 87.6, WindowSec: 1200},
			[]string{"进程 14 个", "内存 2310 MB", "已运行 3 小时 12 分", "CPU 当前 3.0%", "最近 20 分钟内平均 88%", "100% = 一个逻辑核"}, nil},
		{"刚开始采样", termproto.GuiProc{State: termproto.GuiProcWarming, Procs: 3, RSSMB: 175},
			[]string{"进程 3 个", "内存 175 MB", "CPU 还在采样"}, []string{"已运行", "平均"}},
		{"没找到", termproto.GuiProc{State: termproto.GuiProcNotFound, Note: "没有进程带着调试端口 9222 启动"}, []string{"没有进程带着调试端口 9222 启动"}, []string{"CPU"}},
		{"不支持且没有备注", termproto.GuiProc{State: termproto.GuiProcUnsupported}, []string{"unsupported"}, nil},
	}
	for _, c := range cases {
		got := guiProcLine(&c.p)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s：缺少 %q：%s", c.name, w, got)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%s：不该有 %q：%s", c.name, w, got)
			}
		}
	}
}

func TestHumanSecondsAndCPUPercent(t *testing.T) {
	for in, want := range map[int64]string{
		0: "0 秒", 42: "42 秒", 59: "59 秒", 60: "1 分钟", 3599: "59 分钟", 3600: "1 小时", 3660: "1 小时 1 分",
		86399: "23 小时 59 分", 86400: "1 天", 90000: "1 天 1 小时", 3 * 86400: "3 天",
	} {
		if got := humanSeconds(in); got != want {
			t.Errorf("humanSeconds(%d) = %q，想要 %q", in, got, want)
		}
	}
	for in, want := range map[float64]string{0: "0.0%", 0.04: "0.0%", 9.94: "9.9%", 10: "10%", 87.6: "88%", 400.4: "400%"} {
		if got := cpuPercent(in); got != want {
			t.Errorf("cpuPercent(%v) = %q，想要 %q", in, got, want)
		}
	}
}

// probe 的输出里带上进程指标（只在同意文件开了 maintain=observe 时 Agent 才会给）。
func TestPrintGuiProbeShowsProcMetricsOnlyWhenPresent(t *testing.T) {
	probe := &termproto.GuiProbe{Reachable: true, Pages: 1}
	env := testEnv(t)
	printGuiProbe(env, termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: probe})
	if strings.Contains(out(env), "进程指标") {
		t.Errorf("没有指标就不该有这一行：\n%s", out(env))
	}
	probe.Proc = &termproto.GuiProc{State: termproto.GuiProcRunning, Procs: 5, RSSMB: 900, CPUNow: 12, CPUAvg: 30, WindowSec: 600}
	env = testEnv(t)
	printGuiProbe(env, termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: probe})
	if !strings.Contains(out(env), "  进程指标   : 进程 5 个，内存 900 MB") {
		t.Errorf("应当显示进程指标：\n%s", out(env))
	}
}

// 探测失败时给出「你要做什么」（按错误码查表，与网页、check 共用同一份文字）；没有建议的码不编一句。
func TestPrintGuiProbeFailureShowsAdvice(t *testing.T) {
	for _, code := range []string{termproto.GuiErrDisabled, termproto.GuiErrNoEndpoint, termproto.GuiErrAmbiguousPage} {
		env := testEnv(t)
		printGuiProbe(env, termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: code, Msg: "原因"})
		want := "  → " + termproto.GuiAdvice(code) + "\n"
		if termproto.GuiAdvice(code) == "" || !strings.Contains(out(env), "探测失败："+code+" —— 原因\n"+want) {
			t.Errorf("%s：失败输出应紧跟建议：\n%s", code, out(env))
		}
	}
	env := testEnv(t)
	printGuiProbe(env, termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrBadRequest, Msg: "x"})
	if strings.Contains(out(env), "→") {
		t.Errorf("没有建议的码不该有「→」行：\n%s", out(env))
	}
	env = testEnv(t)
	printGuiProbe(env, termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Ms: 3})
	if strings.Contains(out(env), "→") || strings.Contains(out(env), "探测失败") {
		t.Errorf("成功的探测不该有建议：\n%s", out(env))
	}
}
