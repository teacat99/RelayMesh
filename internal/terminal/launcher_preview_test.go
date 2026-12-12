package terminal

import (
	"strings"
	"testing"
	"time"
)

// 预设表单里的命令预览（#435，launcher_preview.go）与额外参数的保存 / 运行 / 审计。
// 命令的拼法、位置、引号与拒绝规则在 headless_run_test.go；预览与真正下发的命令一致在 session_launchers_test.go；这里是预览接口本身、
// 保存时的校验，以及「额外参数真的到了主机、审计只记个数」。

const launcherPreviewPath = "/api/v1/terminal/launchers/preview"

// previewOf 以只登录（不解锁）的身份请求预览，返回 preview 对象；响应原文也一并给出，好检查「数组永远是数组」。
func (f *execFixture) previewOf(t *testing.T, host, dir string, run map[string]any) (map[string]any, string) {
	t.Helper()
	res := f.env.call("POST", launcherPreviewPath, map[string]any{"host": host, "dir": dir, "run": run}, "Authorization", humanAuth(testUser))
	pv, _ := res.Body["preview"].(map[string]any)
	if res.Status != 200 || pv == nil {
		t.Fatalf("预览失败: %d %s", res.Status, res.Raw)
	}
	return pv, res.Raw
}

func strList(t *testing.T, v any) []string {
	t.Helper()
	raw, ok := v.([]any)
	if !ok {
		t.Fatalf("应是数组，得到 %#v", v)
	}
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		out = append(out, x.(string))
	}
	return out
}

func TestLauncherPreviewRESTIsReadOnlyAndShowsTheCommand(t *testing.T) {
	f := newExecFixture(t)
	body := map[string]any{"host": f.a.code, "dir": "/work/app", "run": map[string]any{"workflow_id": "wf-1"}}

	// 登录即可（不需要解锁）；没登录 401。
	if res := f.env.call("POST", launcherPreviewPath, body); res.Status != 401 {
		t.Fatalf("没登录应 401: %d %s", res.Status, res.Raw)
	}

	// 最小草稿：对话编号运行时才从工作流里取，提示词是占位符；数组永远是数组（不是 null）。
	pv, raw := f.previewOf(t, f.a.code, "/work/app", map[string]any{"workflow_id": "wf-1"})
	if want := "agent -p --resume <对话编号> --approve-mcps --trust --workspace '/work/app' --output-format stream-json '<提示词>'"; pv["command"] != want {
		t.Fatalf("最小草稿的命令不对：\n got %v\nwant %s", pv["command"], want)
	}
	if !strings.Contains(raw, `"args":[]`) || !strings.Contains(raw, `"problems":[]`) || pv["args_error"] != nil || pv["note"] != nil || pv["windows"] != nil {
		t.Fatalf("没有额外参数、没有问题时：数组应是空数组、不带 args_error / note / windows：%s", raw)
	}

	// 额外参数 + 模型 + force + 环境变量前缀：与真正运行同一个拼法。
	pv, _ = f.previewOf(t, f.a.code, "/work/app", map[string]any{
		"workflow_id": "wf-1", "bin": "GROK_TITLE_REFRESH=0 grok", "model": "m-1", "posture": "force",
		"extra_args": `  --no-wait-for-background --rules 'be brief'  `,
	})
	if want := "GROK_TITLE_REFRESH='0' grok -p --resume <对话编号> --approve-mcps --trust --model 'm-1' --force --no-wait-for-background --rules 'be brief' --workspace '/work/app' --output-format stream-json '<提示词>'"; pv["command"] != want {
		t.Fatalf("带额外参数的命令不对：\n got %v\nwant %s", pv["command"], want)
	}
	if got := strList(t, pv["args"]); strings.Join(got, "|") != "--no-wait-for-background|--rules|be brief" {
		t.Fatalf("额外参数应拆成三个参数：%q", got)
	}

	// 固定了对话编号就用真的编号；新会话没有 --resume；最近会话是 --continue。
	for _, tc := range []struct {
		name string
		run  map[string]any
		want string
	}{
		{"固定对话", map[string]any{"conversation_id": "chat-7"}, "agent -p --resume chat-7 --approve-mcps --trust --x --workspace"},
		{"新会话", map[string]any{"workflow_id": "wf-1", "source": "new"}, "agent -p --approve-mcps --trust --x --workspace"},
		{"最近会话", map[string]any{"workflow_id": "wf-1", "source": "continue"}, "agent -p --continue --approve-mcps --trust --x --workspace"},
	} {
		tc.run["extra_args"] = "--x"
		pv, _ = f.previewOf(t, f.a.code, "/work/app", tc.run)
		if cmd, _ := pv["command"].(string); !strings.HasPrefix(cmd, tc.want) || !strings.HasSuffix(cmd, "'<提示词>'") {
			t.Errorf("%s：命令不对：%v", tc.name, pv["command"])
		}
	}

	// 额外参数写错：args_error 点名问题、args 是空数组，command 是去掉额外参数后的样子；错误原文与保存、运行时是同一句。
	pv, raw = f.previewOf(t, f.a.code, "/work/app", map[string]any{"workflow_id": "wf-1", "extra_args": "--model x"})
	if msg, _ := pv["args_error"].(string); !strings.Contains(msg, "「--model」") || !strings.Contains(msg, "「模型」选项") {
		t.Fatalf("应点名保留参数并指向对应选项：%s", raw)
	}
	if want := "agent -p --resume <对话编号> --approve-mcps --trust --workspace '/work/app' --output-format stream-json '<提示词>'"; pv["command"] != want || !strings.Contains(raw, `"args":[]`) {
		t.Fatalf("写错时命令应是不带额外参数的样子、args 为空数组：%s", raw)
	}

	// 草稿不完整：拼不出命令时说明原因，不报错也不瞎拼。
	pv, raw = f.previewOf(t, f.a.code, "", map[string]any{"workflow_id": "wf-1", "extra_args": "--x"})
	if pv["command"] != "" || !strings.Contains(strings.Join(strList(t, pv["problems"]), "|"), "工作目录") || pv["args_error"] != nil {
		t.Fatalf("没填目录：不该有命令，应说明原因，且不是额外参数的错：%s", raw)
	}
	pv, raw = f.previewOf(t, f.a.code, "/work/app", map[string]any{"workflow_id": "wf-1", "model": "bad model"})
	if pv["command"] != "" || !strings.Contains(strings.Join(strList(t, pv["problems"]), "|"), "模型名不合法") {
		t.Fatalf("模型名不合法：应说明原因：%s", raw)
	}

	// 只读：预览了这么多次，没有一个运行到达主机；预览用的是草稿，不会落任何预设。
	if f.sim.runCount() != 0 {
		t.Fatalf("预览不该提交运行: %d", f.sim.runCount())
	}
	if list, _ := f.env.store.ListTerminalLaunchers(t.Context()); len(list) != 0 {
		t.Fatalf("预览不该保存预设: %+v", list)
	}
}

// Cursor SDK 引擎的命令由 Hub 固定拼出：不预览命令，给说明；写了额外参数要明确指出（保存时也会被拒绝）。Windows 主机是 PowerShell 写法，
// 不支持额外参数：明确指出，并给出不带额外参数的 PowerShell 命令。
func TestLauncherPreviewEngineAndHostLimits(t *testing.T) {
	f := newExecFixture(t)

	pv, raw := f.previewOf(t, f.a.code, "/work/app", map[string]any{"workflow_id": "wf-1", "engine": "sdk"})
	if pv["command"] != "" || !strings.Contains(pv["note"].(string), "SDK") || pv["args_error"] != nil || !strings.Contains(raw, `"problems":[]`) {
		t.Fatalf("SDK 引擎：不预览命令、给说明、没有额外参数就没有 args_error：%s", raw)
	}
	pv, raw = f.previewOf(t, f.a.code, "/work/app", map[string]any{"workflow_id": "wf-1", "engine": "sdk", "extra_args": "--x"})
	if msg, _ := pv["args_error"].(string); !strings.Contains(msg, "Cursor CLI 引擎") || pv["command"] != "" {
		t.Fatalf("SDK 引擎写了额外参数应明确指出：%s", raw)
	}

	win, _ := f.addWindowsHost(t, "powershell")
	pv, raw = f.previewOf(t, win.code, `C:\work\app`, map[string]any{"workflow_id": "wf-1"})
	if want := `& 'agent' -p --resume <对话编号> --approve-mcps --trust --workspace 'C:\work\app' --output-format stream-json '<提示词>'`; pv["command"] != want || pv["windows"] != true {
		t.Fatalf("Windows 主机的预览应是 PowerShell 写法：\n got %v\nwant %s\n%s", pv["command"], want, raw)
	}
	pv, raw = f.previewOf(t, win.code, `C:\work\app`, map[string]any{"workflow_id": "wf-1", "extra_args": "--no-wait-for-background"})
	if msg, _ := pv["args_error"].(string); !strings.Contains(msg, "Windows 主机暂不支持额外参数") || strings.Contains(pv["command"].(string), "no-wait") ||
		strings.Join(strList(t, pv["args"]), "|") != "--no-wait-for-background" {
		t.Fatalf("Windows 主机写了额外参数应明确指出，命令不带它，args 仍展示拆分结果：%s", raw)
	}
	if f.sim.runCount() != 0 {
		t.Fatal("预览不该提交运行")
	}
}

// 保存预设时的校验：写对的存取一致；Hub 自己管的参数、写法错误、SDK 引擎上写了额外参数都被拒绝，错误点名问题。
func TestLauncherSaveViaRESTValidatesExtraArgs(t *testing.T) {
	f := newExecFixture(t)
	save := func(run map[string]any) apiResult {
		return f.env.putLauncher("/api/v1/terminal/launchers/p1", map[string]any{"name": "续聊", "host": f.a.code, "dir": "/work/app", "kind": "headless", "run": run}, f.adm...)
	}
	for name, tc := range map[string]struct {
		run  map[string]any
		want string
	}{
		"Hub 自己管的模型": {map[string]any{"workflow_id": "wf", "extra_args": "--model x"}, "「--model」"},
		"force":      {map[string]any{"workflow_id": "wf", "extra_args": "-p --force"}, "「-p」"},
		"第一个不是选项":    {map[string]any{"workflow_id": "wf", "extra_args": "no-wait"}, "以 - 开头"},
		"引号没关":       {map[string]any{"workflow_id": "wf", "extra_args": "--x 'a"}, "引号没有成对"},
		"骗识别的字样":     {map[string]any{"workflow_id": "wf", "extra_args": `--x "a --resume b"`}, "--resume"},
		"SDK 引擎":     {map[string]any{"workflow_id": "wf", "engine": "sdk", "extra_args": "--x"}, "Cursor CLI 引擎"},
	} {
		res := save(tc.run)
		msg, _ := res.Body["error"].(string)
		if res.Status != 400 || !strings.Contains(msg, "额外参数") || !strings.Contains(msg, tc.want) {
			t.Errorf("%s：应 400 并点名 %q：%d %s", name, tc.want, res.Status, res.Raw)
		}
	}
	if list, _ := f.env.store.ListTerminalLaunchers(t.Context()); len(list) != 0 {
		t.Fatalf("被拒绝的预设不该落库: %+v", list)
	}

	res := save(map[string]any{"workflow_id": "wf", "extra_args": "  --no-wait-for-background --add-dir '/tmp/a b'  "})
	if res.Status != 200 {
		t.Fatalf("写对的额外参数应保存成功: %d %s", res.Status, res.Raw)
	}
	list, err := f.env.store.ListTerminalLaunchers(t.Context())
	if err != nil || len(list) != 1 || list[0].Run == nil || list[0].Run.ExtraArgs != "--no-wait-for-background --add-dir '/tmp/a b'" {
		t.Fatalf("保存后读回的额外参数不对（应去首尾空白）：%+v (%v)", list, err)
	}
}

// 额外参数真的到了主机：命令里有它们；审计只记个数（args=N），不记内容；没带额外参数的预设审计行与以前一字不差。
func TestLauncherRunWithExtraArgsReachesTheHostAndAuditsOnlyTheCount(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF})
	f.completeWith(launcherResultOut)
	f.saveLauncher(t, "p2", "带参数", map[string]any{"workflow_id": launcherWF, "extra_args": "--no-wait-for-background --rules 'secret text'"})

	run := func(id string) map[string]any {
		res := f.env.call("POST", "/api/v1/terminal/launchers/"+id+"/run", nil, f.adm...)
		if res.Status != 200 {
			t.Fatalf("运行 %s 失败: %d %s", id, res.Status, res.Raw)
		}
		r, _ := res.Body["run"].(map[string]any)
		f.waitRunFinal(t, r["run_id"].(string))
		return r
	}
	run(id)
	run("p2")
	eventually(t, 2*time.Second, "主机收到两次运行", func() bool { return f.sim.runCount() == 2 })

	cmd := f.sim.lastRun().Cmd
	if !strings.Contains(cmd, " --trust --no-wait-for-background --rules 'secret text' --workspace '/work/app' ") {
		t.Fatalf("额外参数应在 Hub 自己的参数之后、--workspace 之前：%s", cmd)
	}
	logs := f.env.auditEvents(EvLauncherRun)
	details := map[string]bool{}
	for _, l := range logs {
		details[l.Detail] = true
	}
	if len(logs) != 2 || !details["preset=p1 posture=allowlist"] || !details["preset=p2 posture=allowlist args=3"] {
		t.Fatalf("审计：没带额外参数的与以前一字不差；带了的只多一个 args=N：%+v", logs)
	}
	for _, l := range logs {
		if strings.Contains(l.Detail, "secret") || strings.Contains(l.Detail, "no-wait") {
			t.Fatalf("审计不该含额外参数的内容: %q", l.Detail)
		}
	}
}
