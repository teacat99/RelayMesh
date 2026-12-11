package hookcli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// install --grok / uninstall --grok 与 status 里 Grok 行的测试（#411）。
// 所有路径都落在沙箱：HOME 与 GROK_HOME 指向临时目录，绝不碰真实的 ~/.grok。

// grokEnvVars 是 Grok 相关、测试里要先清掉的环境变量。
var grokEnvVars = []string{"GROK_HOME", "GROK_SESSION_ID", "GROK_WORKSPACE_ROOT"}

func (s *goSandbox) grokHooksFile() string {
	return filepath.Join(s.home, ".grok", "hooks", grokHooksFile)
}

func (s *goSandbox) runInstallGrokCLI(extraEnv []string, opts GrokInstallOptions) (stdout, stderr string, code int) {
	s.t.Helper()
	goHookTestMu.Lock()
	defer goHookTestMu.Unlock()
	wd, _ := os.Getwd()
	defer func() { _ = os.Chdir(wd) }()
	_ = os.Chdir(s.project)
	if opts.Project == "" {
		opts.Project = s.project
	}
	defer pushEnv(envPairs(extraEnv, map[string]string{"HOME": s.home, "USERPROFILE": s.home}),
		append([]string{"RELAYMESH_TOKEN"}, grokEnvVars...)...)()
	return captureStdoutStderr(s.t, func() { code = RunInstallGrok(opts) }, &code)
}

func (s *goSandbox) runUninstallGrokCLI(extraEnv []string, project string, userScope bool) (stdout, stderr string, code int) {
	s.t.Helper()
	goHookTestMu.Lock()
	defer goHookTestMu.Unlock()
	wd, _ := os.Getwd()
	defer func() { _ = os.Chdir(wd) }()
	_ = os.Chdir(s.project)
	defer pushEnv(envPairs(extraEnv, map[string]string{"HOME": s.home, "USERPROFILE": s.home}), grokEnvVars...)()
	return captureStdoutStderr(s.t, func() { code = RunUninstallGrok(project, userScope) }, &code)
}

// captureStdoutStderr 在 fn 里同时截获标准输出与标准错误（fn 负责写 code，这里只是为了让调用处读起来直）。
func captureStdoutStderr(t *testing.T, fn func(), code *int) (string, string, int) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	or, ow, _ := os.Pipe()
	er, ew, _ := os.Pipe()
	os.Stdout, os.Stderr = ow, ew
	fn()
	_ = ow.Close()
	_ = ew.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	var so, se strings.Builder
	_, _ = io.Copy(&so, or)
	_, _ = io.Copy(&se, er)
	return so.String(), se.String(), *code
}

func readGrokDocT(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("%s 不是合法 JSON: %v\n%s", path, err, b)
	}
	return doc
}

// grokHandlers 按事件取出文件里的全部处理器（把 matcher group 拍平）。
func grokHandlers(doc map[string]any, event string) []map[string]any {
	hooks, _ := doc["hooks"].(map[string]any)
	groups, _ := hooks[event].([]any)
	var out []map[string]any
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		hs, _ := gm["hooks"].([]any)
		for _, h := range hs {
			if hm, ok := h.(map[string]any); ok {
				out = append(out, hm)
			}
		}
	}
	return out
}

func ourGrokHandlers(doc map[string]any, event string) []map[string]any {
	var out []map[string]any
	for _, h := range grokHandlers(doc, event) {
		if isOurHookCommand(str(h["command"])) {
			out = append(out, h)
		}
	}
	return out
}

func TestInstallGrok_FreshUserScope(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	stdout, stderr, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin})
	if code != 0 {
		t.Fatalf("install --grok 失败: %d\n%s\n%s", code, stdout, stderr)
	}
	path := s.grokHooksFile()
	doc := readGrokDocT(t, path)
	if len(doc) != 1 {
		t.Fatalf("顶层只应有 hooks: %v", doc)
	}
	for _, ev := range grokEvents {
		hs := grokHandlers(doc, ev.Grok)
		if len(hs) != 1 {
			t.Fatalf("%s 应恰好登记一个处理器: %v", ev.Grok, hs)
		}
		want := map[string]any{"type": "command", "command": bin + " --grok " + ev.Sub, "timeout": float64(5)}
		if !reflect.DeepEqual(hs[0], want) {
			t.Fatalf("%s 的处理器:\nwant %v\n got %v", ev.Grok, want, hs[0])
		}
	}
	if n := len(doc["hooks"].(map[string]any)); n != len(grokEvents) {
		t.Fatalf("事件数: want %d got %d", len(grokEvents), n)
	}
	for _, want := range []string{"创建 " + path, "Grok 安装完成", "只上报「发生了什么」", "新开 / 续跑的会话才会带上"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("输出里缺少 %q:\n%s", want, stdout)
		}
	}
	b, _ := os.ReadFile(path)
	assertNoSecret(t, string(b)+stdout+stderr, "安装结果", testToken, urlSecret)
	if len(backupsOf(t, path)) != 0 {
		t.Fatal("全新安装不需要备份")
	}
}

func TestInstallGrok_IdempotentThenUpdatesCommandPath(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("首次安装失败")
	}
	path := s.grokHooksFile()
	first, _ := os.ReadFile(path)

	stdout, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin})
	second, _ := os.ReadFile(path)
	if code != 0 || !strings.Contains(stdout, "已经是最新状态") || string(first) != string(second) {
		t.Fatalf("重复安装应是空操作: code=%d\n%s", code, stdout)
	}
	if len(backupsOf(t, path)) != 0 {
		t.Fatal("空操作不应产生备份")
	}

	// 换一个二进制路径：原地更新（每个事件仍只有一个处理器），并备份旧文件。
	otherDir := filepath.Join(s.tmp, "other")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	other := fakeBinary(t, otherDir)
	stdout, _, code = s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: other})
	if code != 0 || !strings.Contains(stdout, "更新 "+path) {
		t.Fatalf("换路径应更新: code=%d\n%s", code, stdout)
	}
	doc := readGrokDocT(t, path)
	for _, ev := range grokEvents {
		hs := ourGrokHandlers(doc, ev.Grok)
		if len(hs) != 1 || hs[0]["command"] != other+" --grok "+ev.Sub {
			t.Fatalf("%s 应指向新路径且只有一个: %v", ev.Grok, hs)
		}
	}
	if len(backupsOf(t, path)) != 1 {
		t.Fatalf("更新前应备份一份: %v", backupsOf(t, path))
	}
}

func TestInstallGrok_PreservesForeignEntriesAndUninstallRestoresThem(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	path := s.grokHooksFile()
	foreignPost := map[string]any{"type": "command", "command": "echo audit", "timeout": float64(10)}
	foreignStop := map[string]any{"type": "command", "command": "/opt/notify/stop.sh"}
	foreignOnly := map[string]any{"type": "command", "command": "/opt/guard/check.sh"}
	oldOurs := map[string]any{"type": "command", "command": "/old/place/relaymesh-hook --grok stop", "timeout": float64(30)}
	original := map[string]any{
		"disableAllHooks": false,
		"hooks": map[string]any{
			"PostToolUse": []any{map[string]any{"matcher": "shell", "hooks": []any{foreignPost}}},
			"Stop":        []any{map[string]any{"hooks": []any{foreignStop, oldOurs}}},
			"PreToolUse":  []any{map[string]any{"matcher": "write_file", "hooks": []any{foreignOnly}}},
		},
	}
	s.writeJSON(path, original)

	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("安装失败")
	}
	doc := readGrokDocT(t, path)
	if doc["disableAllHooks"] != false {
		t.Fatalf("顶层的其它键要保留: %v", doc)
	}
	hooks := doc["hooks"].(map[string]any)
	// 别人的处理器与 matcher 原样保留。
	postGroups := hooks["PostToolUse"].([]any)
	first := postGroups[0].(map[string]any)
	if first["matcher"] != "shell" || !reflect.DeepEqual(first["hooks"], []any{foreignPost}) {
		t.Fatalf("PostToolUse 里别人的 group 被改动: %v", postGroups)
	}
	if len(postGroups) != 2 || len(ourGrokHandlers(doc, "PostToolUse")) != 1 {
		t.Fatalf("我们的 PostToolUse 应追加成独立的 group: %v", postGroups)
	}
	// 旧位置的我们的处理器原地更新（同一个 group，别人的处理器仍在前面）。
	stopGroups := hooks["Stop"].([]any)
	if len(stopGroups) != 1 {
		t.Fatalf("Stop 应复用原来的 group: %v", stopGroups)
	}
	stopHandlers := stopGroups[0].(map[string]any)["hooks"].([]any)
	if len(stopHandlers) != 2 || !reflect.DeepEqual(stopHandlers[0], foreignStop) ||
		stopHandlers[1].(map[string]any)["command"] != bin+" --grok stop" || stopHandlers[1].(map[string]any)["timeout"] != float64(5) {
		t.Fatalf("Stop 的处理器: %v", stopHandlers)
	}
	pre := hooks["PreToolUse"].([]any)
	if len(pre) != 2 || !reflect.DeepEqual(pre[0].(map[string]any)["hooks"], []any{foreignOnly}) {
		t.Fatalf("PreToolUse: %v", pre)
	}
	if len(backupsOf(t, path)) != 1 {
		t.Fatal("改动已有文件前应备份")
	}

	// 卸载：只摘我们的，别人的、其它键、matcher 都在；空掉的事件键消失。
	stdout, _, code := s.runUninstallGrokCLI(nil, s.project, true)
	if code != 0 || !strings.Contains(stdout, "已移除 10 条") {
		t.Fatalf("卸载: code=%d\n%s", code, stdout)
	}
	after := readGrokDocT(t, path)
	want := map[string]any{
		"disableAllHooks": false,
		"hooks": map[string]any{
			"PostToolUse": []any{map[string]any{"matcher": "shell", "hooks": []any{foreignPost}}},
			"Stop":        []any{map[string]any{"hooks": []any{foreignStop}}},
			"PreToolUse":  []any{map[string]any{"matcher": "write_file", "hooks": []any{foreignOnly}}},
		},
	}
	if !reflect.DeepEqual(after, want) {
		gotJSON, _ := json.MarshalIndent(after, "", " ")
		wantJSON, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("卸载后应回到别人原来的样子:\nwant %s\n got %s", wantJSON, gotJSON)
	}
}

func TestInstallGrok_NoStatusKeepsOnlyCoreAndFullInstallRestores(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	path := s.grokHooksFile()
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("完整安装失败")
	}
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin, NoStatus: true}); code != 0 {
		t.Fatal("--no-status 失败")
	}
	doc := readGrokDocT(t, path)
	hooks := doc["hooks"].(map[string]any)
	if len(hooks) != 2 || len(ourGrokHandlers(doc, "PostToolUse")) != 1 || len(ourGrokHandlers(doc, "Stop")) != 1 {
		t.Fatalf("--no-status 只应留 PostToolUse 与 Stop: %v", hooks)
	}
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("再次完整安装失败")
	}
	doc = readGrokDocT(t, path)
	if n := len(doc["hooks"].(map[string]any)); n != len(grokEvents) {
		t.Fatalf("完整安装应补回状态事件: %d", n)
	}
}

func TestInstallGrok_PreviewAndDryRunWriteNothing(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	path := s.grokHooksFile()

	stdout, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin, Preview: true})
	if code != 0 || !strings.Contains(stdout, "[预演] 创建 "+path) || !strings.Contains(stdout, "预览结束：没有写入任何文件") ||
		!strings.Contains(stdout, bin+" --grok stop") {
		t.Fatalf("预览: code=%d\n%s", code, stdout)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("预览不应写文件: %v", err)
	}
	stdout, _, code = s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin, DryRun: true})
	if code != 0 || !strings.Contains(stdout, "[预演]") || strings.Contains(stdout, "预览结束") {
		t.Fatalf("dry-run: code=%d\n%s", code, stdout)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dry-run 不应写文件: %v", err)
	}
	// 已有文件时预览也不改它、不备份。
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin, NoStatus: true}); code != 0 {
		t.Fatal("安装失败")
	}
	before, _ := os.ReadFile(path)
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin, Preview: true}); code != 0 {
		t.Fatal("预览失败")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) || len(backupsOf(t, path)) != 0 {
		t.Fatal("预览不该改动文件或产生备份")
	}
}

func TestInstallGrok_ProjectScope(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: false, Project: s.project, Command: bin}); code != 0 {
		t.Fatal("项目级安装失败")
	}
	projectFile := filepath.Join(s.project, ".grok", "hooks", grokHooksFile)
	doc := readGrokDocT(t, projectFile)
	if len(ourGrokHandlers(doc, "Stop")) != 1 {
		t.Fatalf("项目级文件: %v", doc)
	}
	if _, err := os.Stat(s.grokHooksFile()); !os.IsNotExist(err) {
		t.Fatal("项目级安装不该写用户级文件")
	}
	stdout, _, code := s.runUninstallGrokCLI(nil, s.project, false)
	if code != 0 || !strings.Contains(stdout, "已移除 10 条") {
		t.Fatalf("卸载项目级: %d\n%s", code, stdout)
	}
	if _, err := os.Stat(projectFile); !os.IsNotExist(err) {
		t.Fatal("只有我们的条目时，卸载应删掉文件")
	}
}

func TestInstallGrok_GrokHomeOverride(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	custom := filepath.Join(s.tmp, "custom-grok-home")
	if _, _, code := s.runInstallGrokCLI([]string{"GROK_HOME=" + custom}, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("安装失败")
	}
	if _, err := os.Stat(filepath.Join(custom, "hooks", grokHooksFile)); err != nil {
		t.Fatalf("应写到 $GROK_HOME/hooks: %v", err)
	}
	if _, err := os.Stat(s.grokHooksFile()); !os.IsNotExist(err) {
		t.Fatal("设了 GROK_HOME 就不该写默认位置")
	}
}

func TestInstallGrok_BrokenOrEmptyExistingFile(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	path := s.grokHooksFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// 解析不了的文件：报错、不覆盖。
	if err := os.WriteFile(path, []byte("{ not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin})
	got, _ := os.ReadFile(path)
	if code == 0 || !strings.Contains(stderr, path) || string(got) != "{ not json" {
		t.Fatalf("坏文件应拒绝改动: code=%d stderr=%s file=%q", code, stderr, got)
	}
	// 顶层不是对象：同样拒绝。
	if err := os.WriteFile(path, []byte("[1,2]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code == 0 {
		t.Fatal("顶层是数组应拒绝")
	}
	// 空文件 / 只有空白（带 BOM）：Grok 认为合法，当作没有 hook，正常安装。
	for _, content := range []string{"", "  \n\t", "\xef\xbb\xbf\n"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, stderr, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
			t.Fatalf("空文件 %q 应能安装: %s", content, stderr)
		}
		if len(ourGrokHandlers(readGrokDocT(t, path), "Stop")) != 1 {
			t.Fatalf("空文件 %q 安装后应有登记", content)
		}
		_ = os.Remove(path)
	}
}

func TestInstallGrok_CommandPathHandling(t *testing.T) {
	s := newGoSandbox(t)
	// 带空格的路径：命令里要加双引号。
	spaced := filepath.Join(s.tmp, "with space")
	if err := os.MkdirAll(spaced, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := fakeBinary(t, spaced)
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("带空格的路径应能安装")
	}
	doc := readGrokDocT(t, s.grokHooksFile())
	if got := ourGrokHandlers(doc, "Stop")[0]["command"]; got != `"`+bin+`" --grok stop` {
		t.Fatalf("带空格的路径要加引号: %v", got)
	}
	// shell 会误读的路径：拒绝，且不动已有文件。
	before, _ := os.ReadFile(s.grokHooksFile())
	danger := filepath.Join(s.tmp, "bad$dir")
	if err := os.MkdirAll(danger, 0o755); err != nil {
		t.Fatal(err)
	}
	badBin := fakeBinary(t, danger)
	_, stderr, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: badBin})
	after, _ := os.ReadFile(s.grokHooksFile())
	if code == 0 || !strings.Contains(stderr, "shell 会误读") || string(before) != string(after) {
		t.Fatalf("危险路径应拒绝: code=%d stderr=%s", code, stderr)
	}
	// 指定的二进制不存在：报错。
	if _, stderr, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: filepath.Join(s.tmp, "nope")}); code == 0 || !strings.Contains(stderr, "不存在") {
		t.Fatalf("不存在的 --command: code=%d %s", code, stderr)
	}
}

// --command 指到改过名字的二进制：重装要认得出自己登记过的处理器（形如「<路径> --grok <事件>」），不留重复项。
func TestInstallGrok_RecognizesRenamedBinaryOnReinstall(t *testing.T) {
	s := newGoSandbox(t)
	renamed := filepath.Join(s.tmp, "rmh")
	if err := os.WriteFile(renamed, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: renamed}); code != 0 {
		t.Fatal("安装失败")
	}
	stdout, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: renamed})
	if code != 0 || !strings.Contains(stdout, "已经是最新状态") {
		t.Fatalf("改名的二进制重装应是空操作: code=%d\n%s", code, stdout)
	}
	// 换成标准名字的二进制：改名那份被原地替换，不重复。
	bin := fakeBinary(t, s.tmp)
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("换二进制失败")
	}
	doc := readGrokDocT(t, s.grokHooksFile())
	for _, ev := range grokEvents {
		hs := grokHandlers(doc, ev.Grok)
		if len(hs) != 1 || hs[0]["command"] != bin+" --grok "+ev.Sub {
			t.Fatalf("%s 应只有指向新路径的一个处理器: %v", ev.Grok, hs)
		}
	}
	// 卸载也认得出改名的那份。
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: renamed}); code != 0 {
		t.Fatal("换回改名的二进制失败")
	}
	stdout, _, code = s.runUninstallGrokCLI(nil, s.project, true)
	if code != 0 || !strings.Contains(stdout, "已移除 10 条") {
		t.Fatalf("卸载: code=%d\n%s", code, stdout)
	}
}

func TestUninstallGrok_RemovesEmptyFileKeepsBackup(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	path := s.grokHooksFile()
	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("安装失败")
	}
	stdout, _, code := s.runUninstallGrokCLI(nil, s.project, true)
	if code != 0 || !strings.Contains(stdout, "已移除 10 条") || !strings.Contains(stdout, "已备份原文件") {
		t.Fatalf("卸载: code=%d\n%s", code, stdout)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("只有我们的条目时应删掉文件")
	}
	if len(backupsOf(t, path)) != 1 {
		t.Fatalf("卸载前应留一份备份: %v", backupsOf(t, path))
	}
	// 再卸载一次：没有可移除的，不报错、不动文件系统。
	stdout, _, code = s.runUninstallGrokCLI(nil, s.project, true)
	if code != 0 || !strings.Contains(stdout, "已移除 0 条") {
		t.Fatalf("重复卸载: code=%d\n%s", code, stdout)
	}
}

func TestStatus_ShowsGrokRegistration(t *testing.T) {
	defer pushEnv(nil, grokEnvVars...)() // status 读的是进程环境：别让开发机上的 GROK_HOME 把它指到真实目录
	s := newGoSandbox(t)
	f := newFakeMCP(t, map[string]any{"enabled": true, "hooks_enabled": true, "unread": 0, "delivered": 0})
	bin := fakeBinary(t, s.tmp)
	_, _, code := s.runInstallCLI(s.project, nil, InstallOptions{Workflow: "wf-1", Command: bin, McpURL: f.url()})
	if code != 0 {
		t.Fatal("install 失败")
	}
	out, _ := s.runStatus(s.project, tokenEnv())
	for _, want := range []string{"Grok 用户级 hook：未登记", "Grok 项目级 hook：未登记"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺少 %q:\n%s", want, out)
		}
	}

	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin}); code != 0 {
		t.Fatal("install --grok 失败")
	}
	out, _ = s.runStatus(s.project, tokenEnv())
	if !strings.Contains(out, "Grok 用户级 hook：已登记 PostToolUse、Stop；状态事件 8/8") || !strings.Contains(out, "Grok 项目级 hook：未登记") {
		t.Fatalf("用户级应已登记:\n%s", out)
	}

	if _, _, code := s.runInstallGrokCLI(nil, GrokInstallOptions{UserScope: true, Command: bin, NoStatus: true}); code != 0 {
		t.Fatal("--no-status 失败")
	}
	out, _ = s.runStatus(s.project, tokenEnv())
	if !strings.Contains(out, "状态事件 0/8（运行 install --grok 可补上）") {
		t.Fatalf("只登记核心事件时应提示补齐:\n%s", out)
	}

	// 坏文件不拖垮 status。
	if err := os.WriteFile(s.grokHooksFile(), []byte("{ broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, exit := s.runStatus(s.project, tokenEnv())
	if exit != 0 || !strings.Contains(out, "Grok 用户级 hook：无法解析") {
		t.Fatalf("坏文件: exit=%d\n%s", exit, out)
	}
	assertNoSecret(t, out, "status", testToken)
}

func TestMain_InstallAndUninstallGrokFlags(t *testing.T) {
	s := newGoSandbox(t)
	bin := fakeBinary(t, s.tmp)
	goHookTestMu.Lock()
	defer goHookTestMu.Unlock()
	wd, _ := os.Getwd()
	defer func() { _ = os.Chdir(wd) }()
	_ = os.Chdir(s.project)
	defer pushEnv(map[string]string{"HOME": s.home, "USERPROFILE": s.home}, append([]string{"RELAYMESH_TOKEN"}, grokEnvVars...)...)()

	// 默认用户级；--preview 不写。
	out := captureStdout(t, func() {
		if code := Main([]string{"relaymesh-hook", "install", "--grok", "--preview", "--command", bin}); code != 0 {
			t.Fatalf("预览退出码: %d", code)
		}
	})
	if !strings.Contains(out, filepath.Join(s.home, ".grok", "hooks", grokHooksFile)) {
		t.Fatalf("默认应是用户级路径:\n%s", out)
	}
	if _, err := os.Stat(s.grokHooksFile()); !os.IsNotExist(err) {
		t.Fatal("预览不应写文件")
	}
	// 显式 --scope project 写项目级。
	captureStdout(t, func() {
		if code := Main([]string{"relaymesh-hook", "install", "--grok", "--scope", "project", "--project", s.project, "--command", bin}); code != 0 {
			t.Fatalf("项目级安装退出码: %d", code)
		}
	})
	if _, err := os.Stat(filepath.Join(s.project, ".grok", "hooks", grokHooksFile)); err != nil {
		t.Fatalf("项目级文件: %v", err)
	}
	captureStdout(t, func() {
		if code := Main([]string{"relaymesh-hook", "uninstall", "--grok", "--scope", "project", "--project", s.project}); code != 0 {
			t.Fatalf("项目级卸载退出码: %d", code)
		}
	})
	if _, err := os.Stat(filepath.Join(s.project, ".grok", "hooks", grokHooksFile)); !os.IsNotExist(err) {
		t.Fatal("卸载后文件应消失")
	}
}
