//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// #406：`agents` 子命令端到端——垫片（realMain / 子进程）+ 真的假桥进程。
// 关心的：JSON 事件行的形状（最后一行 done / error）、各种失败的稳定错误码与退出码、参数校验、人读文字、Key 不出现在任何输出里。

// seedShimAgents 把预先存在的会话写进垫片给这个工作目录用的桥存储（假桥启动时从 agents.json 读）。
func seedShimAgents(t *testing.T, l *shimLab, agents ...map[string]any) {
	t.Helper()
	root := sdkbridge.StateRootFor(l.state, l.ws)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(agents)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func shimAgent(id, name, cwd, modified string, archived bool) map[string]any {
	a := map[string]any{"agentId": id, "cwd": cwd, "createdAt": modified, "lastModified": modified}
	if name != "" {
		a["name"] = name
	}
	if archived {
		a["archived"] = true
	}
	return a
}

// eventLines 把 --json 的 stdout 拆成一行一个对象；每一行都必须是合法 JSON。
func eventLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var evs []map[string]any
	for _, ln := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if ln == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("stdout 里有不是 JSON 的行 %q：%v\n%s", ln, err, out)
		}
		evs = append(evs, m)
	}
	return evs
}

type agentsDone struct {
	Event  string `json:"event"`
	Action string `json:"action"`
	Result struct {
		Workspace string `json:"workspace"`
		Agents    []struct {
			AgentID      string `json:"agent_id"`
			Name         string `json:"name"`
			LastModified string `json:"last_modified"`
			CreatedAt    string `json:"created_at"`
			Archived     bool   `json:"archived"`
		} `json:"agents"`
		Truncated bool `json:"truncated"`
	} `json:"result"`
}

func TestShimAgentsJSON(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{ListIgnoresCwd: true})
	seedShimAgents(t, lab,
		shimAgent("agent-old", "旧的会话", lab.ws, "2026-12-01T00:00:10Z", false),
		shimAgent("agent-new", "", lab.ws, "2026-12-01T00:00:30Z", false),
		shimAgent("agent-arch", "归档了", lab.ws, "2026-12-01T00:00:20Z", true),
		shimAgent("agent-foreign", "别的目录", "/somewhere/else", "2026-12-01T00:00:40Z", false))

	code, out, errs := lab.inproc([]string{"agents", "--json", "--workspace", lab.ws}, nil)
	if code != 0 {
		t.Fatalf("退出码 = %d\nstdout:\n%s\nstderr:\n%s", code, out, errs)
	}
	evs := eventLines(t, out)
	if len(evs) != 1 {
		t.Fatalf("成功时 stdout 应当只有一行 done：\n%s", out)
	}
	var done agentsDone
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &done); err != nil {
		t.Fatal(err)
	}
	if done.Event != "done" || done.Action != "agents" || done.Result.Workspace != lab.ws || done.Result.Truncated {
		t.Fatalf("done 行不对：%s", out)
	}
	var ids []string
	for _, a := range done.Result.Agents {
		ids = append(ids, a.AgentID)
	}
	if got := strings.Join(ids, ","); got != "agent-new,agent-arch,agent-old" {
		t.Errorf("会话 = %s（最近使用的在前，别的目录的不列）", got)
	}
	if a := done.Result.Agents[1]; !a.Archived || a.Name != "归档了" || a.LastModified != "2026-12-01T00:00:20Z" || a.CreatedAt != "2026-12-01T00:00:20Z" {
		t.Errorf("已归档的一项不对：%+v", a)
	}
	if strings.Contains(out, e2eKey) || strings.Contains(errs, e2eKey) {
		t.Error("输出里有 Key")
	}
	lab.bridgesGone()
}

func TestShimAgentsEmptyAndLimit(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	code, out, _ := lab.inproc([]string{"agents", "--json", "--workspace", lab.ws}, nil)
	if code != 0 || !strings.Contains(out, `"agents":[]`) {
		t.Fatalf("没有会话应输出空数组：code=%d out=%s", code, out)
	}

	seedShimAgents(t, lab,
		shimAgent("agent-a", "", lab.ws, "2026-12-01T00:00:10Z", false),
		shimAgent("agent-b", "", lab.ws, "2026-12-01T00:00:20Z", false))
	code, out, errs := lab.inproc([]string{"agents", "--json", "--limit", "1", "--workspace", lab.ws}, nil)
	if code != 0 {
		t.Fatalf("退出码 = %d\n%s", code, errs)
	}
	var done agentsDone
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &done); err != nil {
		t.Fatal(err)
	}
	if len(done.Result.Agents) != 1 || done.Result.Agents[0].AgentID != "agent-b" || !done.Result.Truncated {
		t.Errorf("--limit 1 应只留最新的并标截断：%s", out)
	}
}

func TestShimAgentsTextMode(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	seedShimAgents(t, lab,
		shimAgent("agent-a", "会话甲", lab.ws, "2026-12-01T00:00:10Z", false),
		shimAgent("agent-b", "", lab.ws, "2026-12-01T00:00:20Z", true))
	code, out, errs := lab.inproc([]string{"agents", "--workspace", lab.ws}, nil)
	if code != 0 {
		t.Fatalf("退出码 = %d\n%s", code, errs)
	}
	for _, want := range []string{lab.ws, "共 2 个", "agent-a", "会话甲", "agent-b", "[已归档]"} {
		if !strings.Contains(out, want) {
			t.Errorf("文字输出应包含 %q：\n%s", want, out)
		}
	}
	if strings.HasPrefix(strings.TrimSpace(out), "{") {
		t.Errorf("不带 --json 时不该输出 JSON：\n%s", out)
	}
	// 相对路径会先转成绝对路径再用（这里指向的目录不存在，所以报 workspace_missing，而不是 invalid_argument）
	if code, _, errs := lab.inproc([]string{"agents", "--workspace", "relative-dir"}, nil); code == 0 || !strings.Contains(errs, "workspace_missing") {
		t.Errorf("相对路径指向的目录不存在：code=%d stderr=%s", code, errs)
	}
}

func TestShimAgentsFailuresHaveStableCodes(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	cases := []struct {
		name     string
		sc       fakebridge.Scenario
		args     func(l *shimLab) []string
		over     map[string]string
		prepare  func(l *shimLab)
		wantCode string
		wantExit int
	}{
		{"没有 Key", fakebridge.Scenario{}, nil, map[string]string{"RELAYMESH_SDK_KEY_FILE": ""}, nil, "no_key", 1},
		{"Key 文件权限不安全", fakebridge.Scenario{}, nil, nil, func(l *shimLab) { _ = os.Chmod(l.keyFile, 0o644) }, "invalid_key_file", 1},
		{"桥不存在", fakebridge.Scenario{}, nil, map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "/nonexistent/cursor-sdk-bridge"}, nil, "bridge_missing", 1},
		{"工作目录不存在", fakebridge.Scenario{}, func(l *shimLab) []string { return []string{"agents", "--json", "--workspace", missing} }, nil, nil, "workspace_missing", 1},
		{"桥拒绝了 Key", fakebridge.Scenario{ListError: &fakebridge.ErrSpec{Code: "unauthenticated", Message: "bad key"}}, nil, nil, nil, "unauthenticated", 1},
		{"桥暂时不可用", fakebridge.Scenario{ListError: &fakebridge.ErrSpec{Code: "unavailable", Message: "upstream down"}}, nil, nil, nil, "unavailable", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newShimLab(t, tc.sc)
			if tc.prepare != nil {
				tc.prepare(lab)
			}
			args := []string{"agents", "--json", "--workspace", lab.ws}
			if tc.args != nil {
				args = tc.args(lab)
			}
			code, out, errs := lab.inproc(args, tc.over)
			if code != tc.wantExit {
				t.Fatalf("退出码 = %d，想要 %d\nstdout:\n%s\nstderr:\n%s", code, tc.wantExit, out, errs)
			}
			evs := eventLines(t, out)
			if len(evs) == 0 {
				t.Fatalf("失败也要在 stdout 给出最后一行 error：\nstderr:\n%s", errs)
			}
			last := evs[len(evs)-1]
			if last["event"] != "error" || last["action"] != "agents" || last["code"] != tc.wantCode {
				t.Errorf("最后一行 = %v，想要 error / agents / %s", last, tc.wantCode)
			}
			if msg, _ := last["message"].(string); strings.TrimSpace(msg) == "" {
				t.Errorf("error 行要带说明：%v", last)
			}
			if strings.Contains(out, e2eKey) || strings.Contains(errs, e2eKey) {
				t.Error("输出里有 Key")
			}
			lab.bridgesGone()
		})
	}

	// 不带 --json：失败写 stderr（带错误码），stdout 是空的
	lab := newShimLab(t, fakebridge.Scenario{})
	code, out, errs := lab.inproc([]string{"agents", "--workspace", lab.ws}, map[string]string{"RELAYMESH_SDK_KEY_FILE": ""})
	if code != 1 || strings.TrimSpace(out) != "" || !strings.Contains(errs, "（no_key）") {
		t.Errorf("文字模式的失败：code=%d stdout=%q stderr=%q", code, out, errs)
	}
}

func TestShimAgentsArgumentValidation(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"agents", "extra"}, "不接受位置参数"},
		{[]string{"agents", "--limit", "0"}, "--limit"},
		{[]string{"agents", "--limit", "x"}, "--limit"},
		{[]string{"agents", "--limit", "201"}, "--limit 最大 200"},
		{[]string{"agents", "--limit"}, "缺少值"},
		{[]string{"agents", "--json=1"}, "不接受值"},
		{[]string{"models", "--json"}, "只用于 agents 子命令"},
		{[]string{"models", "--limit", "5"}, "只用于 agents 子命令"},
		{[]string{"-p", "--json", "--model", "m", "--workspace", lab.ws, "hi"}, "只用于 agents 子命令"},
		{[]string{"-p", "--limit", "3", "--model", "m", "--workspace", lab.ws, "hi"}, "只用于 agents 子命令"},
	}
	for _, tc := range cases {
		code, out, errs := lab.inproc(tc.args, nil)
		if code != 2 || !strings.Contains(errs, tc.want) || strings.TrimSpace(out) != "" {
			t.Errorf("%v：code=%d stdout=%q stderr=%q，想要退出码 2 且 stderr 含 %q", tc.args, code, out, errs, tc.want)
		}
	}
	if n := len(lab.records()); n != 0 {
		t.Errorf("参数错误不该启动桥（假桥的日志里有 %d 条记录）", n)
	}
}

func TestShimAgentsAsProcessAndInHelp(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	seedShimAgents(t, lab, shimAgent("agent-p", "进程里", lab.ws, "2026-12-01T00:00:10Z", false))
	p := lab.spawn([]string{"agents", "--json", "--workspace", lab.ws}, nil)
	if code := p.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("子进程退出码 = %d\nstdout:\n%s\nstderr:\n%s", code, p.out.String(), p.errb.String())
	}
	var done agentsDone
	if err := json.Unmarshal([]byte(strings.TrimSpace(p.out.String())), &done); err != nil || len(done.Result.Agents) != 1 {
		t.Fatalf("子进程的 stdout 不对：%s", p.out.String())
	}
	lab.bridgesGone()

	for _, args := range [][]string{{"--help"}, {"help"}} {
		code, out, _ := lab.inproc(args, map[string]string{"RELAYMESH_SDK_KEY_FILE": ""})
		if code != 0 || !strings.Contains(out, "relaymesh-sdk-agent agents") || !strings.Contains(out, "--limit 默认 100、最大 200") {
			t.Errorf("%v：用法里应当写明 agents 子命令：code=%d\n%s", args, code, out)
		}
	}
}

func TestShimDeclaresTheAgentsCapability(t *testing.T) {
	found := false
	for _, c := range shimCapabilities {
		found = found || c == "agents-list-v1"
	}
	if !found {
		t.Errorf("垫片应当声明 agents-list-v1（Hub 据此决定会不会去跑 agents 子命令）：%v", shimCapabilities)
	}
}

// 失败 → 错误码与退出码的对照（直接调 agentsFail：有些原因——超时要等 45 秒、用法类错误从命令行走不到——没法在端到端里造）。
func TestAgentsFailMapsErrorsToCodesAndExitStatuses(t *testing.T) {
	const secret = "crsr_0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := []struct {
		name     string
		err      error
		wantCode string // 空 = 取消：不写任何错误行
		wantExit int
	}{
		{"没有 Key", sdkbridge.ErrNoKey, "no_key", sdkbridge.ExitFailure},
		{"包了一层也认得", fmt.Errorf("读取失败：%w", sdkbridge.ErrNoKey), "no_key", sdkbridge.ExitFailure},
		{"目录不存在", sdkbridge.ErrWorkspaceMissing, "workspace_missing", sdkbridge.ExitFailure},
		{"超时", sdkbridge.ErrAgentsTimeout, "timeout", sdkbridge.ExitFailure},
		{"取消", context.Canceled, "", sdkbridge.ExitCancelled},
		{"用法类错误", &sdkbridge.ModelError{Msg: "工作目录要是绝对路径"}, "invalid_argument", sdkbridge.ExitUsage},
		{"认不出的", errors.New("boom"), "failed", sdkbridge.ExitFailure},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			red := sdkbridge.NewRedactor()
			red.Add(secret)
			code := agentsFail(bridgeinst.NewEmitter(&out, true, nil), true, red, &errOut, c.err)
			if code != c.wantExit {
				t.Fatalf("退出码 = %d，想要 %d", code, c.wantExit)
			}
			if c.wantCode == "" {
				if out.Len() != 0 || errOut.Len() != 0 {
					t.Fatalf("取消不该写任何输出：%q / %q", out.String(), errOut.String())
				}
				return
			}
			evs := eventLines(t, out.String())
			if len(evs) != 1 || evs[0]["event"] != "error" || evs[0]["action"] != "agents" || evs[0]["code"] != c.wantCode {
				t.Fatalf("错误行 = %v，想要码 %q", evs, c.wantCode)
			}
		})
	}

	// 错误消息里出现 Key 时一律抹掉（两种输出方式都一样）。
	for _, jsonMode := range []bool{true, false} {
		var out, errOut bytes.Buffer
		red := sdkbridge.NewRedactor()
		red.Add(secret)
		agentsFail(bridgeinst.NewEmitter(&out, jsonMode, nil), jsonMode, red, &errOut, fmt.Errorf("桥拒绝了 %s", secret))
		if strings.Contains(out.String(), secret) || strings.Contains(errOut.String(), secret) {
			t.Fatalf("json=%v：Key 出现在输出里：%q / %q", jsonMode, out.String(), errOut.String())
		}
		if out.Len()+errOut.Len() == 0 {
			t.Fatalf("json=%v：失败没有任何输出", jsonMode)
		}
	}
}
