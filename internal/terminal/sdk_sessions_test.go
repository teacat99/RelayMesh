package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
)

// SDK 页的「会话」栏（#406）：列出一个工作流在某台主机、某个目录里的 SDK 会话，并标出各个预设「下次接着哪个」。
// 主机上的列表由垫片的 `agents --json` 只读地查（经 ExecService），Hub 自己记得的会话（SDK 对话记忆与运行记录）并进同一张表。

const sdkSessWF = "wf-sdk-sess"

func sdkAgent(id, name, modified string, archived bool) sdkbridge.AgentSummary {
	return sdkbridge.AgentSummary{AgentID: id, Name: name, LastModified: modified, Archived: archived}
}

// sdkAgentsOut 是垫片 `agents --json` 成功时打出的 done 行：用垫片自己的 Emitter 与 sdkbridge.AgentsResult 生成，字段名随垫片走
// （垫片改了字段名而 Hub 没跟上，这里的测试会立刻失败，而不是等到生产环境才发现表是空的）。
func sdkAgentsOut(t *testing.T, truncated bool, agents ...sdkbridge.AgentSummary) string {
	t.Helper()
	if agents == nil {
		agents = []sdkbridge.AgentSummary{}
	}
	return emit(t, "agents", sdkbridge.AgentsResult{Workspace: "/work/app", Agents: agents, Truncated: truncated})
}

func sdkAgentsFailOut(t *testing.T, code, msg string) string {
	t.Helper()
	return emitFail(t, "agents", &bridgeinst.Error{Code: code, Message: msg})
}

func tm(s string) *time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return &t
}

// ---------- 命令 ----------

const sdkTestTicket = "abcdefghijklmnop_-ABC123"

func TestSDKAgentsCommandGolden(t *testing.T) {
	const bin = "~/.local/bin/relaymesh-sdk-agent"
	got, err := sdkAgentsCommand(bin, "/work/app", 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	const want = `B=~/.local/bin/relaymesh-sdk-agent; if case "$B" in */*) [ -x "$B" ];; *) command -v "$B" >/dev/null 2>&1;; esac; then ` +
		`"$B" agents --json --workspace '/work/app' --limit 100 </dev/null; else printf '{"rm_probe":"no_shim"}\n'; fi`
	if got != want {
		t.Fatalf("命令不对：\n got %s\nwant %s", got, want)
	}
	// 总带 --json：旧垫片不认识它，读参数时就以用法错误退出，什么都不会运行。
	if !strings.Contains(got, " agents --json ") {
		t.Fatalf("命令里必须带 --json：%s", got)
	}

	// 带票据与地址：排在条数之后；去掉它们，其余一字不差。
	key := &sdkKeyArgs{Ticket: sdkTestTicket, URL: "https://hub.example.com"}
	withKey, err := sdkAgentsCommand(bin, "/work/app", 100, key)
	if err != nil {
		t.Fatal(err)
	}
	wantKey := strings.Replace(want, ` --limit 100 </dev/null`, ` --limit 100 --key-ticket '`+sdkTestTicket+`' --key-url 'https://hub.example.com' </dev/null`, 1)
	if withKey != wantKey {
		t.Fatalf("带票据的命令不对：\n got %s\nwant %s", withKey, wantKey)
	}

	// 目录里的单引号被转义，条数照写。
	quoted, err := sdkAgentsCommand(bin, "/work/it's here", 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(quoted, `--workspace '/work/it'\''s here' --limit 50 </dev/null`) {
		t.Fatalf("目录没有被正确引用：%s", quoted)
	}
}

func TestSDKAgentsCommandRejectsBadInputs(t *testing.T) {
	good := &sdkKeyArgs{Ticket: sdkTestTicket, URL: "https://hub.example.com"}
	for _, tc := range []struct {
		name, bin, dir string
		limit          int
		key            *sdkKeyArgs
	}{
		{"垫片路径为空", "", "/work/app", 100, nil},
		{"垫片路径带空格", "~/my shim", "/work/app", 100, nil},
		{"垫片路径带分号", "x;id", "/work/app", 100, nil},
		{"垫片路径是前缀命令", "sudo", "/work/app", 100, nil},
		{"目录不是绝对路径", store.DefaultSDKBin, "work/app", 100, nil},
		{"目录里有换行", store.DefaultSDKBin, "/work/a\nb", 100, nil},
		{"目录是 Windows 路径", store.DefaultSDKBin, `C:\work`, 100, nil},
		{"条数为 0", store.DefaultSDKBin, "/work/app", 0, nil},
		{"条数为负", store.DefaultSDKBin, "/work/app", -1, nil},
		{"条数超过上限", store.DefaultSDKBin, "/work/app", sdkAgentsMaxLimit + 1, nil},
		{"票据太短", store.DefaultSDKBin, "/work/app", 100, &sdkKeyArgs{Ticket: "short", URL: good.URL}},
		{"票据里有单引号", store.DefaultSDKBin, "/work/app", 100, &sdkKeyArgs{Ticket: "abcdefghijkl'; id; '", URL: good.URL}},
		{"地址不是 https", store.DefaultSDKBin, "/work/app", 100, &sdkKeyArgs{Ticket: good.Ticket, URL: "http://hub.example.com"}},
		{"地址没规整", store.DefaultSDKBin, "/work/app", 100, &sdkKeyArgs{Ticket: good.Ticket, URL: "https://hub.example.com/"}},
	} {
		if got, err := sdkAgentsCommand(tc.bin, tc.dir, tc.limit, tc.key); err == nil || got != "" {
			t.Errorf("%s：应被拒绝，得到 %q %v", tc.name, got, err)
		}
	}
	// 错误文字里不含票据。
	if _, err := sdkAgentsCommand(store.DefaultSDKBin, "/work/app", 100, &sdkKeyArgs{Ticket: sdkTestTicket, URL: "http://hub.example.com"}); err == nil || strings.Contains(err.Error(), sdkTestTicket) {
		t.Errorf("错误里不该有票据：%v", err)
	}
	// 边界值本身可以。
	for _, limit := range []int{1, sdkAgentsMaxLimit} {
		if _, err := sdkAgentsCommand(store.DefaultSDKBin, "/work/app", limit, nil); err != nil {
			t.Errorf("条数 %d 应通过：%v", limit, err)
		}
	}
}

// 真的用 sh 跑一遍：假垫片把收到的每个参数各记一行，验证引用没有破坏参数边界；没有垫片、垫片失败时命令的行为。
func TestSDKAgentsCommandAgainstFakeShims(t *testing.T) {
	const okLine = `{"action":"agents","event":"done","result":{"workspace":"/w","agents":[]}}`
	dir := "/work/it's here"
	cmd, err := sdkAgentsCommand(store.DefaultSDKBin, dir, 77, &sdkKeyArgs{Ticket: sdkTestTicket, URL: "https://hub.example.com"})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("垫片收到的参数一个不差，标准输入是空的", func(t *testing.T) {
		home := t.TempDir()
		argsFile := filepath.Join(t.TempDir(), "args")
		writeExec(t, filepath.Join(home, ".local/bin/relaymesh-sdk-agent"),
			"#!/bin/sh\nIN=\"$(cat)\"; [ -z \"$IN\" ] || exit 9\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> '"+argsFile+"'; done\nprintf '%s\\n' '"+okLine+"'\n")
		out, _, code := sdkSh(t, home, "", cmd)
		if code != 0 || strings.TrimSpace(out) != okLine {
			t.Fatalf("out=%q code=%d", out, code)
		}
		raw, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"agents", "--json", "--workspace", dir, "--limit", "77", "--key-ticket", sdkTestTicket, "--key-url", "https://hub.example.com"}
		if got := strings.Split(strings.TrimRight(string(raw), "\n"), "\n"); !slices.Equal(got, want) {
			t.Fatalf("垫片收到的参数：\n got %q\nwant %q", got, want)
		}
	})
	t.Run("没有垫片", func(t *testing.T) {
		out, _, code := sdkSh(t, t.TempDir(), "", cmd)
		if code != 0 || strings.TrimSpace(out) != `{"rm_probe":"no_shim"}` {
			t.Fatalf("out=%q code=%d", out, code)
		}
	})
	t.Run("命令的退出码就是垫片的退出码", func(t *testing.T) {
		home := t.TempDir()
		writeExec(t, filepath.Join(home, ".local/bin/relaymesh-sdk-agent"), "#!/bin/sh\nprintf '%s\\n' '"+okLine+"'\nexit 3\n")
		out, _, code := sdkSh(t, home, "", cmd)
		if code != 3 || strings.TrimSpace(out) != okLine {
			t.Fatalf("out=%q code=%d", out, code)
		}
	})
	t.Run("旧垫片：用法错误的退出码与 stderr 原样带出来", func(t *testing.T) {
		home := t.TempDir()
		writeExec(t, filepath.Join(home, ".local/bin/relaymesh-sdk-agent"), "#!/bin/sh\necho '不认识的参数: --json' >&2\nexit 2\n")
		out, errOut, code := sdkSh(t, home, "", cmd)
		if code != 2 || out != "" || !strings.Contains(errOut, "不认识的参数") {
			t.Fatalf("out=%q err=%q code=%d", out, errOut, code)
		}
	})
}

// ---------- 运行命令里的工作目录 ----------

func TestWorkspaceOfRunCommand(t *testing.T) {
	for _, tc := range []struct {
		name, cmd, want string
		ok              bool
	}{
		{"普通", "~/.local/bin/relaymesh-sdk-agent -p --resume c1 --approve-mcps --trust --workspace '/work/app' --output-format stream-json --mode agent 'hi'", "/work/app", true},
		{"目录里有单引号", `x --workspace '/work/it'\''s' --output-format stream-json --mode agent 'hi'`, "/work/it's", true},
		{"目录里有空格", `x --workspace '/work/my app' --output-format stream-json`, "/work/my app", true},
		{"没有 --workspace", "x -p --resume c1 'hi'", "", false},
		{"没引号的不认", "x --workspace /work/app y", "", false},
		{"提示词里写的不算（只取第一处）", `x --workspace '/real' --output-format stream-json --mode agent '--workspace '\''/fake'\'''`, "/real", true},
		{"夹在别的词中间不算", "x --not--workspace '/a'", "", false},
		{"开头就是", "--workspace '/a' x", "/a", true},
	} {
		got, ok := workspaceOfRunCommand(tc.cmd)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s：得到 %q %v，期望 %q %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// ---------- 垫片输出的解析与翻译 ----------

func TestDeriveSDKSessions(t *testing.T) {
	list := sdkAgentsOut(t, false,
		sdkAgent("agent-1", "第一个", "2026-12-08T10:00:00Z", false),
		sdkAgent("agent-2", "", "", true))

	t.Run("成功：字段原样带过来", func(t *testing.T) {
		r := deriveSDKSessions(okRun(list))
		if r.State != SDKSessOK || r.Agents == nil || len(r.Agents.Agents) != 2 || r.Agents.Truncated {
			t.Fatalf("%+v", r)
		}
		a, b := r.Agents.Agents[0], r.Agents.Agents[1]
		if a.ID != "agent-1" || a.Name != "第一个" || a.LastModified == nil || !a.LastModified.Equal(*tm("2026-12-08T10:00:00Z")) || a.Archived {
			t.Fatalf("第一个：%+v", a)
		}
		if b.ID != "agent-2" || b.Name != "" || b.LastModified != nil || !b.Archived {
			t.Fatalf("第二个：%+v", b)
		}
	})
	t.Run("被截断的标记原样带过来", func(t *testing.T) {
		r := deriveSDKSessions(okRun(sdkAgentsOut(t, true, sdkAgent("agent-1", "", "", false))))
		if r.State != SDKSessOK || !r.Agents.Truncated {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("空列表也是成功（不是读不懂）", func(t *testing.T) {
		r := deriveSDKSessions(okRun(sdkAgentsOut(t, false)))
		if r.State != SDKSessOK || r.Agents == nil || len(r.Agents.Agents) != 0 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("done 行之前的噪声不碍事", func(t *testing.T) {
		r := deriveSDKSessions(okRun("shell banner\n{\"not\":\"ours\"}\n" + list))
		if r.State != SDKSessOK || len(r.Agents.Agents) != 2 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("主机上没有垫片", func(t *testing.T) {
		r := deriveSDKSessions(okRun("{\"rm_probe\":\"no_shim\"}\n"))
		if r.State != SDKSessNoShim || r.Message == "" || r.Next == "" || r.Agents != nil {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("旧垫片：不认识 --json，用法错误退出码 2", func(t *testing.T) {
		o := sdkRunOutcome{RunID: "r1", State: model.RunFailed, ExitCode: intp(2), Stderr: "relaymesh-sdk-agent: 不认识的参数 --json\n"}
		if r := deriveSDKSessions(o); r.State != SDKSessShimOld || r.Next == "" {
			t.Fatalf("%+v", r)
		}
		// 只有「退出码 2 + 这句话」才算：别的 stderr、别的退出码都不是。
		o.Stderr = "usage: something else\n"
		if r := deriveSDKSessions(o); r.State != SDKSessFailed || r.Code != "bad_shim_exit" {
			t.Fatalf("退出码 2 但不是旧垫片的话：%+v", r)
		}
		o.Stderr, o.ExitCode = "不认识的参数\n", intp(1)
		if r := deriveSDKSessions(o); r.State != SDKSessFailed || r.Code != "bad_shim_exit" {
			t.Fatalf("退出码不是 2：%+v", r)
		}
		o.ExitCode = intp(0)
		if r := deriveSDKSessions(o); r.State != SDKSessFailed || r.Code != "unparseable" {
			t.Fatalf("退出码 0：%+v", r)
		}
	})
	t.Run("垫片打出了错误行：按错误码给人话和下一步", func(t *testing.T) {
		o := sdkRunOutcome{RunID: "r1", State: model.RunFailed, ExitCode: intp(1), Stdout: sdkAgentsFailOut(t, "workspace_missing", "目录不存在：/work/app")}
		r := deriveSDKSessions(o)
		if r.State != SDKSessFailed || r.Code != "workspace_missing" || !strings.HasPrefix(r.Message, "这个工作目录在主机上不存在") || !strings.Contains(r.Message, "目录不存在") || r.Next == "" {
			t.Fatalf("%+v", r)
		}
		// 即使 stderr 里也有「不认识的参数」，有错误行就按错误行说话。
		o.Stderr, o.ExitCode = "不认识的参数\n", intp(2)
		if r := deriveSDKSessions(o); r.Code != "workspace_missing" {
			t.Fatalf("错误行优先：%+v", r)
		}
	})
	t.Run("每个垫片错误码都有说法", func(t *testing.T) {
		for code := range sdkSessionGuides {
			r := deriveSDKSessions(sdkRunOutcome{State: model.RunFailed, ExitCode: intp(1), Stdout: sdkAgentsFailOut(t, code, "")})
			if r.State != SDKSessFailed || r.Code != code || r.Message == "" || r.Next == "" {
				t.Errorf("%s：%+v", code, r)
			}
		}
	})
	t.Run("不认识的错误码：照实说，不编造含义", func(t *testing.T) {
		r := deriveSDKSessions(sdkRunOutcome{State: model.RunFailed, ExitCode: intp(1), Stdout: sdkAgentsFailOut(t, "brand_new_code", "出了新问题")})
		if r.State != SDKSessFailed || r.Code != "brand_new_code" || !strings.Contains(r.Message, "brand_new_code") || !strings.Contains(r.Message, "出了新问题") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("回应与请求的操作对不上", func(t *testing.T) {
		r := deriveSDKSessions(okRun(emit(t, "status", map[string]any{"x": 1})))
		if r.State != SDKSessFailed || r.Code != "unparseable" || !strings.Contains(r.Message, "status") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("agents 缺失或不是数组：读不懂", func(t *testing.T) {
		for name, line := range map[string]string{
			"没有 agents":     `{"event":"done","action":"agents","result":{"workspace":"/w"}}`,
			"agents 是 null": `{"event":"done","action":"agents","result":{"workspace":"/w","agents":null}}`,
			"agents 是对象":    `{"event":"done","action":"agents","result":{"workspace":"/w","agents":{}}}`,
			"没有 result":     `{"event":"done","action":"agents"}`,
		} {
			if r := deriveSDKSessions(okRun(line + "\n")); r.State != SDKSessFailed || r.Code != "unparseable" {
				t.Errorf("%s：%+v", name, r)
			}
		}
	})
	t.Run("没有终局行", func(t *testing.T) {
		if r := deriveSDKSessions(okRun("random text\n")); r.State != SDKSessFailed || r.Code != "unparseable" {
			t.Fatalf("退出码 0：%+v", r)
		}
		r := deriveSDKSessions(sdkRunOutcome{State: model.RunFailed, ExitCode: intp(7), Stderr: "boom\n"})
		if r.State != SDKSessFailed || r.Code != "bad_shim_exit" || !strings.Contains(r.Message, "7") || !strings.Contains(r.Message, "boom") {
			t.Fatalf("退出码 7：%+v", r)
		}
	})
	t.Run("运行层的各种终态", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			o    sdkRunOutcome
			code string
		}{
			{"被拒绝", sdkRunOutcome{State: model.RunDenied}, "run_denied"},
			{"被拒批", sdkRunOutcome{State: model.RunRejected}, "run_denied"},
			{"被取消", sdkRunOutcome{State: model.RunCancelled}, "run_cancel"},
			{"丢了", sdkRunOutcome{State: model.RunLost}, "run_lost"},
			{"超时", sdkRunOutcome{State: model.RunTimedOut}, "run_timeout"},
			{"提交就被闸门拒绝", sdkRunOutcome{Err: &termexec.Error{Code: "host_offline", Message: "主机离线"}}, "host_offline"},
		} {
			// 即使 stdout 里有一份完整的列表：运行没正常结束就不信它。
			tc.o.Stdout = list
			if r := deriveSDKSessions(tc.o); r.State != SDKSessFailed || r.Code != tc.code || r.Message == "" || r.Agents != nil {
				t.Errorf("%s：%+v", tc.name, r)
			}
		}
	})
}

// 垫片报来的每个字段都不可信：编号要是 Hub 认的对话编号写法、重复的只留第一个、名字清理并限长、时间认不出就当没有、条数封顶。
func TestParseSDKAgentsCleansWhatTheShimReports(t *testing.T) {
	marshal := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	type row = map[string]any
	raw := marshal(map[string]any{"workspace": "/w", "truncated": false, "agents": []row{
		{"agent_id": "agent-ok", "name": "好\x1b名字\x07", "last_modified": "2026-12-08T10:00:00+08:00", "created_at": "不是时间"},
		{"agent_id": "agent-ok", "name": "重复的"},
		{"agent_id": "bad id with spaces", "name": "x"},
		{"agent_id": "has/slash", "name": "x"},
		{"agent_id": strings.Repeat("a", 65), "name": "编号太长"},
		{"agent_id": "", "name": "空编号"},
		{"agent_id": "agent-long", "name": strings.Repeat("长", 200), "last_modified": "2026-12-08T10:00:00." + strings.Repeat("0", 60) + "Z"},
		{"agent_id": "agent-arch", "archived": true},
	}})
	res, ok := parseSDKAgents(raw)
	if !ok || res == nil {
		t.Fatal("应读得懂")
	}
	var ids []string
	for _, a := range res.Agents {
		ids = append(ids, a.ID)
	}
	if want := []string{"agent-ok", "agent-long", "agent-arch"}; !slices.Equal(ids, want) {
		t.Fatalf("编号 %v，期望 %v", ids, want)
	}
	ok1, long, arch := res.Agents[0], res.Agents[1], res.Agents[2]
	if ok1.Name != "好名字" {
		t.Errorf("控制字符应被去掉：%q", ok1.Name)
	}
	if ok1.LastModified == nil || !ok1.LastModified.Equal(*tm("2026-12-08T02:00:00Z")) || ok1.LastModified.Location() != time.UTC {
		t.Errorf("时间应读成 UTC：%v", ok1.LastModified)
	}
	if ok1.CreatedAt != nil {
		t.Errorf("认不出的时间应当没有：%v", ok1.CreatedAt)
	}
	if n := len([]rune(long.Name)); n != sdkSessionNameRunes {
		t.Errorf("名字应限长到 %d 个字，得到 %d", sdkSessionNameRunes, n)
	}
	if long.LastModified != nil {
		t.Errorf("过长的时间串（哪怕是合法的）应当没有：%v", long.LastModified)
	}
	if !arch.Archived || arch.Name != "" {
		t.Errorf("归档：%+v", arch)
	}

	// 恰好 sdkSessionNameRunes 个字的名字（垫片的上限）一个字都不能少。
	exact := strings.Repeat("名", sdkSessionNameRunes)
	res, ok = parseSDKAgents(marshal(map[string]any{"agents": []row{{"agent_id": "a1", "name": exact}}}))
	if !ok || res.Agents[0].Name != exact {
		t.Errorf("垫片允许的最长名字不该被 Hub 再截短：%q", res.Agents[0].Name)
	}

	// 条数封顶，并标成被截断。
	many := make([]row, sdkSessionsMaxItems+50)
	for i := range many {
		many[i] = row{"agent_id": fmt.Sprintf("agent-%03d", i)}
	}
	res, ok = parseSDKAgents(marshal(map[string]any{"agents": many}))
	if !ok || len(res.Agents) != sdkSessionsMaxItems || !res.Truncated {
		t.Errorf("条数应封顶并标截断：%d %v", len(res.Agents), res.Truncated)
	}
	// 刚好封顶：不算截断。
	res, ok = parseSDKAgents(marshal(map[string]any{"agents": many[:sdkSessionsMaxItems]}))
	if !ok || len(res.Agents) != sdkSessionsMaxItems || res.Truncated {
		t.Errorf("刚好 %d 条不是截断：%d %v", sdkSessionsMaxItems, len(res.Agents), res.Truncated)
	}
}

func TestNewestActiveAgent(t *testing.T) {
	if got := newestActiveAgent(nil); got != "" {
		t.Errorf("没有列表：%q", got)
	}
	if got := newestActiveAgent(&sdkAgentsResult{}); got != "" {
		t.Errorf("空列表：%q", got)
	}
	host := &sdkAgentsResult{Agents: []sdkAgentRow{
		{ID: "arch-newest", LastModified: tm("2026-12-09T00:00:00Z"), Archived: true},
		{ID: "no-time"},
		{ID: "old", LastModified: tm("2026-12-01T00:00:00Z")},
		{ID: "new", LastModified: tm("2026-12-08T00:00:00Z")},
	}}
	if got := newestActiveAgent(host); got != "new" {
		t.Errorf("最近且没归档的应是 new：%q", got)
	}
	// 全部归档：没有可接的。
	if got := newestActiveAgent(&sdkAgentsResult{Agents: []sdkAgentRow{{ID: "a", Archived: true}}}); got != "" {
		t.Errorf("全归档：%q", got)
	}
	// 只有认不出时间的：也能选出一个（垫片同样会接它）。
	if got := newestActiveAgent(&sdkAgentsResult{Agents: []sdkAgentRow{{ID: "x"}, {ID: "y"}}}); got != "x" {
		t.Errorf("没有时间时取第一个：%q", got)
	}
}

// ---------- 合并 ----------

func sessionIDsOfItems(items []SDKSessionItem) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func itemOf(t *testing.T, items []SDKSessionItem, id string) SDKSessionItem {
	t.Helper()
	for _, it := range items {
		if it.ID == id {
			return it
		}
	}
	t.Fatalf("表里没有 %s：%v", id, sessionIDsOfItems(items))
	return SDKSessionItem{}
}

func TestMergeSDKSessions(t *testing.T) {
	host := &sdkAgentsResult{Agents: []sdkAgentRow{
		{ID: "a-new", Name: "最新", LastModified: tm("2026-12-08T10:00:00Z"), CreatedAt: tm("2026-12-07T09:00:00Z")},
		{ID: "a-old", LastModified: tm("2026-12-01T10:00:00Z")},
		{ID: "a-arch", LastModified: tm("2026-12-09T10:00:00Z"), Archived: true},
		{ID: "a-notime"},
	}}
	hub := []sdkHubSession{
		{ID: "a-old", UsedAt: tm("2026-12-08T12:00:00Z")},
		{ID: "a-hubonly", UsedAt: tm("2026-12-05T00:00:00Z")},
	}
	presets := []SDKSessionPreset{
		{ID: "p1", Name: "固定", Mode: store.HeadlessSourceResume, Conv: "a-pinned-gone", Pinned: true},
		{ID: "p2", Name: "最近", Mode: store.HeadlessSourceContinue, NextConv: "a-new"},
		{ID: "p3", Name: "新开", Mode: store.HeadlessSourceNew},
		{ID: "p4", Name: "没对话", Mode: store.HeadlessSourceResume, Problem: "还不知道接哪个"},
	}

	t.Run("主机列表完整：来源、缺失、排序都对", func(t *testing.T) {
		items := mergeSDKSessions(host, hub, "a-rem", presets)
		// 被预设「下次接着」的在前（新的在前），其余按最近使用（主机时间与 Hub 用过的时间取较晚者）从新到旧，认不出时间的排最后（同样按编号）。
		want := []string{"a-new", "a-pinned-gone", "a-arch", "a-old", "a-hubonly", "a-notime", "a-rem"}
		if got := sessionIDsOfItems(items); !slices.Equal(got, want) {
			t.Fatalf("顺序 %v，期望 %v", got, want)
		}
		type exp struct {
			source            string
			missing, archived bool
			nextFor           []string
		}
		for id, e := range map[string]exp{
			"a-new":         {source: "host", nextFor: []string{"最近"}},
			"a-pinned-gone": {source: "hub", missing: true, nextFor: []string{"固定"}},
			"a-arch":        {source: "host", archived: true},
			"a-old":         {source: "both"},
			"a-hubonly":     {source: "hub", missing: true},
			"a-notime":      {source: "host"},
			"a-rem":         {source: "hub", missing: true},
		} {
			it := itemOf(t, items, id)
			if it.Source != e.source || it.Missing != e.missing || it.Archived != e.archived || !slices.Equal(it.NextFor, e.nextFor) {
				t.Errorf("%s：%+v，期望 %+v", id, it, e)
			}
		}
		if it := itemOf(t, items, "a-old"); it.HubUsedAt == nil || !it.HubUsedAt.Equal(*tm("2026-12-08T12:00:00Z")) || it.LastModified == nil {
			t.Errorf("a-old 应同时有主机时间与 Hub 用过的时间：%+v", it)
		}
		if it := itemOf(t, items, "a-rem"); !it.Remembered {
			t.Errorf("记着的那个应标出来：%+v", it)
		}
		if it := itemOf(t, items, "a-new"); it.Name != "最新" {
			t.Errorf("名字应带过来：%+v", it)
		}
		if it := itemOf(t, items, "a-new"); it.CreatedAt == nil || !it.CreatedAt.Equal(*tm("2026-12-07T09:00:00Z")) {
			t.Errorf("创建时间应带过来：%+v", it)
		}
		if it := itemOf(t, items, "a-old"); it.CreatedAt != nil {
			t.Errorf("主机没报创建时间就是没有：%+v", it)
		}
	})
	t.Run("主机列表被截断：不下「主机上找不到」的结论", func(t *testing.T) {
		cut := *host
		cut.Truncated = true
		for _, it := range mergeSDKSessions(&cut, hub, "a-rem", presets) {
			if it.Missing {
				t.Errorf("列表被截断时不该说 %s 找不到：%+v", it.ID, it)
			}
		}
	})
	t.Run("没拿到主机列表：只列 Hub 记得的，同样不下结论", func(t *testing.T) {
		items := mergeSDKSessions(nil, hub, "a-rem", presets[:1])
		if got, want := sessionIDsOfItems(items), []string{"a-pinned-gone", "a-old", "a-hubonly", "a-rem"}; !slices.Equal(got, want) {
			t.Fatalf("顺序 %v，期望 %v", got, want)
		}
		for _, it := range items {
			if it.Missing || it.Source != "hub" {
				t.Errorf("%+v", it)
			}
		}
	})
	t.Run("同一个编号多处出现只有一行", func(t *testing.T) {
		h := &sdkAgentsResult{Agents: []sdkAgentRow{{ID: "same", LastModified: tm("2026-12-08T00:00:00Z")}}}
		items := mergeSDKSessions(h,
			[]sdkHubSession{{ID: "same", UsedAt: tm("2026-12-07T00:00:00Z")}},
			"same",
			[]SDKSessionPreset{
				{Name: "甲", Mode: store.HeadlessSourceResume, Conv: "same"},
				{Name: "乙", Mode: store.HeadlessSourceContinue, NextConv: "same"},
			})
		if len(items) != 1 {
			t.Fatalf("应只有一行：%+v", items)
		}
		it := items[0]
		if it.Source != "both" || it.Missing || !it.Remembered || !slices.Equal(it.NextFor, []string{"甲", "乙"}) {
			t.Fatalf("%+v", it)
		}
		// Hub 用过的时间早于主机时间：以较晚者排序，但 HubUsedAt 仍是它自己的。
		if it.HubUsedAt == nil || !it.HubUsedAt.Equal(*tm("2026-12-07T00:00:00Z")) {
			t.Fatalf("%+v", it)
		}
	})
	t.Run("Hub 记得的会话取各次中最近的时间", func(t *testing.T) {
		items := mergeSDKSessions(nil, []sdkHubSession{{ID: "x", UsedAt: tm("2026-12-01T00:00:00Z")}, {ID: "x", UsedAt: tm("2026-12-03T00:00:00Z")}, {ID: "x", UsedAt: tm("2026-12-02T00:00:00Z")}}, "", nil)
		if len(items) != 1 || items[0].HubUsedAt == nil || !items[0].HubUsedAt.Equal(*tm("2026-12-03T00:00:00Z")) {
			t.Fatalf("%+v", items)
		}
	})
	t.Run("条数封顶", func(t *testing.T) {
		h := &sdkAgentsResult{}
		base := *tm("2026-12-01T00:00:00Z")
		for i := range sdkSessionsMaxItems + 30 {
			at := base.Add(time.Duration(i) * time.Minute)
			h.Agents = append(h.Agents, sdkAgentRow{ID: fmt.Sprintf("a-%03d", i), LastModified: &at})
		}
		items := mergeSDKSessions(h, nil, "", nil)
		if len(items) != sdkSessionsMaxItems {
			t.Fatalf("应封顶 %d 条，得到 %d", sdkSessionsMaxItems, len(items))
		}
		// 封顶砍的是最旧的。
		if items[0].ID != fmt.Sprintf("a-%03d", sdkSessionsMaxItems+29) {
			t.Fatalf("最新的应在最前：%s", items[0].ID)
		}
	})
	t.Run("什么都没有", func(t *testing.T) {
		if items := mergeSDKSessions(nil, nil, "", nil); items == nil || len(items) != 0 {
			t.Fatalf("应是空清单（不是 nil，JSON 里要是 []）：%#v", items)
		}
	})
}

// ---------- 夹具 ----------

// sdkSessFixture 配一台装了假垫片的主机，和工作流 wf-sdk-sess 的两条 SDK 预设（都在 /work/app）：
// pin = 指定会话 agent-pinned；last = 最近会话。
func sdkSessFixture(t *testing.T, opts ...envOption) (*execFixture, *sdkSim) {
	t.Helper()
	f := newExecFixture(t, opts...)
	ss := f.attachSDKSim(t)
	f.saveLauncher(t, "pin", "固定", sdkPreset(map[string]any{"workflow_id": sdkSessWF, "conversation_id": "agent-pinned"}))
	f.saveLauncher(t, "last", "最近", sdkPreset(map[string]any{"workflow_id": sdkSessWF, "source": "continue"}))
	return f, ss
}

const sdkSessQuery = "/sessions?workflow=" + sdkSessWF

// 主机上的列表：agent-arch 最新但已归档；agent-new 是最近一个没归档的。
func sdkSessHostList(t *testing.T) string {
	t.Helper()
	return sdkAgentsOut(t, false,
		sdkAgent("agent-new", "最新的", "2026-12-08T10:00:00Z", false),
		sdkAgent("agent-pinned", "固定的那个", "2026-12-07T09:00:00Z", false),
		sdkAgent("agent-arch", "归档的", "2026-12-09T09:00:00Z", true),
		sdkAgent("agent-both", "两边都有", "2026-12-01T09:00:00Z", false))
}

func sdkSessionsOf(t *testing.T, r apiResult) map[string]any {
	t.Helper()
	if r.Status != 200 {
		t.Fatalf("状态码 %d：%s", r.Status, r.Raw)
	}
	v, ok := r.Body["sessions"].(map[string]any)
	if !ok {
		t.Fatalf("没有 sessions：%s", r.Raw)
	}
	return v
}

func viewItems(t *testing.T, v map[string]any) []map[string]any {
	t.Helper()
	raw, ok := v["sessions"].([]any)
	if !ok {
		t.Fatalf("sessions 不是数组：%v", v["sessions"])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.(map[string]any))
	}
	return out
}

func viewItemIDs(t *testing.T, v map[string]any) []string {
	t.Helper()
	out := []string{}
	for _, it := range viewItems(t, v) {
		out = append(out, it["id"].(string))
	}
	return out
}

func viewItem(t *testing.T, v map[string]any, id string) map[string]any {
	t.Helper()
	for _, it := range viewItems(t, v) {
		if it["id"] == id {
			return it
		}
	}
	t.Fatalf("表里没有 %s：%v", id, viewItemIDs(t, v))
	return nil
}

func viewPreset(t *testing.T, v map[string]any, id string) map[string]any {
	t.Helper()
	raw, _ := v["presets"].([]any)
	for _, r := range raw {
		if p := r.(map[string]any); p["id"] == id {
			return p
		}
	}
	t.Fatalf("没有预设 %s：%v", id, v["presets"])
	return nil
}

// field 取视图里的文字字段；缺失（省略）得到空串。
func field(v map[string]any, key string) string {
	s, _ := v[key].(string)
	return s
}

func strsOf(v any) []string {
	out := []string{}
	raw, _ := v.([]any)
	for _, r := range raw {
		out = append(out, fmt.Sprint(r))
	}
	return out
}

var sdkSeedSeq atomic.Int64

// seedSDKRun 直接写一条这个工作流的 SDK 运行记录（命令的写法与 Hub 真正发出的一致）：started 为 nil 表示没有真正开始。
func (f *execFixture) seedSDKRun(t *testing.T, machine, conv, dir string, started *time.Time) {
	t.Helper()
	f.seedSDKRunWith(t, machine, conv, dir, started, model.RunSucceeded, "")
}

// seedSDKRunWith 同上，并指定运行的终态与输出末尾（造「找不到要续接的 SDK 会话」之类的失败）。越晚写入的越新。
func (f *execFixture) seedSDKRunWith(t *testing.T, machine, conv, dir string, started *time.Time, state, tail string) {
	t.Helper()
	n := sdkSeedSeq.Add(1)
	rec := &model.TerminalRun{
		RunID: fmt.Sprintf("sdkseed%04d", n), ThreadKey: fmt.Sprintf("sdkseedthread%04d", n), Backend: "agent", ActorKind: ActorSystem,
		CredentialName: launcherRunCaller, WorkflowID: sdkSessWF, Thread: "t", Target: machine, Cwd: dir,
		Description: "造出来的 SDK 运行", State: state, TimeoutSec: 600, StartedAt: started, PreviewTail: tail,
		CreatedAt: time.Now().Add(time.Duration(n) * time.Second),
		Command: "~/.local/bin/relaymesh-sdk-agent -p --resume " + conv + " --approve-mcps --trust --workspace " + shellQuote(dir) +
			" --output-format stream-json --mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 --name 'RelayMesh x' 'hello'",
	}
	if err := f.env.store.CreateTerminalRun(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

// ---------- 经 REST 的完整流程 ----------

func TestSDKSessionsListTheHostsSessionsAndMergeWhatTheHubKnows(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() { ss.agents = sdkSessHostList(t) })

	// Hub 记得：工作流记着 agent-mem（主机列表里没有）；这个目录里跑过 agent-both；
	// 别的目录、别的主机上的运行、没真正开始的运行都不算。
	f.rememberSDKConv(t, sdkSessWF, "agent-mem")
	used := tm("2026-12-08T12:00:00Z")
	f.seedSDKRun(t, f.a.code, "agent-both", "/work/app", used)
	f.seedSDKRun(t, f.a.code, "agent-otherdir", "/work/other", used)
	f.seedSDKRun(t, "0000000000000000", "agent-otherhost", "/work/app", used)
	f.seedSDKRun(t, f.a.code, "agent-notstarted", "/work/app", nil)

	r := f.sdkGet(sdkSessQuery)
	v := sdkSessionsOf(t, r)
	if v["state"] != SDKSessOK || v["host_listed"] != true || v["dir"] != "/work/app" || v["machine_code"] != f.a.code || v["workflow_id"] != sdkSessWF || v["truncated"] != nil || v["cached"] != nil {
		t.Fatalf("%s", r.Raw)
	}
	if v["checked_at"] == nil || v["run_id"] == "" || v["run_id"] == nil {
		t.Fatalf("应带取得时间与运行编号：%s", r.Raw)
	}
	if got := strsOf(v["dirs"]); !slices.Equal(got, []string{"/work/app"}) {
		t.Fatalf("dirs = %v", got)
	}

	// 顺序：被预设「下次接着」的在前（新的在前），其余按最近使用从新到旧，认不出时间的排最后。
	want := []string{"agent-new", "agent-pinned", "agent-arch", "agent-both", "agent-mem"}
	if got := viewItemIDs(t, v); !slices.Equal(got, want) {
		t.Fatalf("会话顺序 %v，期望 %v", got, want)
	}
	for id, e := range map[string]struct {
		source  string
		missing bool
		next    []string
	}{
		"agent-new":    {"host", false, []string{"最近"}},
		"agent-pinned": {"both", false, []string{"固定"}}, // 预设固定了它，Hub 也「知道」它
		"agent-arch":   {"host", false, nil},
		"agent-both":   {"both", false, nil},
		"agent-mem":    {"hub", true, nil},
	} {
		it := viewItem(t, v, id)
		if it["source"] != e.source || (it["missing"] == true) != e.missing || !slices.Equal(strsOf(it["next_for"]), e.next) {
			t.Errorf("%s：%v", id, it)
		}
	}
	if it := viewItem(t, v, "agent-arch"); it["archived"] != true {
		t.Errorf("归档标记：%v", it)
	}
	if it := viewItem(t, v, "agent-both"); it["hub_used_at"] == nil || it["last_modified"] == nil || it["name"] != "两边都有" {
		t.Errorf("agent-both 应同时有主机时间、Hub 用过的时间与名字：%v", it)
	}
	if it := viewItem(t, v, "agent-mem"); it["remembered"] != true || it["hub_used_at"] != nil {
		t.Errorf("agent-mem 是记着的、没有运行记录：%v", it)
	}

	// 预设：各自下次怎么接对话。
	pin, last := viewPreset(t, v, "pin"), viewPreset(t, v, "last")
	if pin["mode"] != "resume" || pin["conversation_id"] != "agent-pinned" || pin["pinned"] != true || pin["problem"] != nil {
		t.Errorf("pin：%v", pin)
	}
	if last["mode"] != "continue" || last["next_conversation_id"] != "agent-new" {
		t.Errorf("last 应接垫片会接的最近一个没归档的：%v", last)
	}

	// 命令与运行记录：只读、固定的命令、预设的目录。
	if ss.count(sdkKindSessions) != 1 {
		t.Fatalf("应只在主机上查一次：%d", ss.count(sdkKindSessions))
	}
	wantCmd, err := sdkAgentsCommand(store.DefaultSDKBin, "/work/app", sdkAgentsLimit, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := ss.last(sdkKindSessions); got != wantCmd {
		t.Fatalf("命令不对：\n got %s\nwant %s", got, wantCmd)
	}
	rec := f.dbRun(t, v["run_id"].(string))
	if rec.State != model.RunSucceeded || rec.Target != f.a.code || rec.TimeoutSec != sdkSessionsTimeout || !strings.Contains(rec.Description, "只读") {
		t.Fatalf("运行记录：%+v", rec)
	}

	// 审计：只记条数，不含目录与会话内容。
	logs := f.auditsOf(t, EvSDKSessions)
	if len(logs) != 1 || logs[0].Detail != "end sessions count=4" || logs[0].Result != ResultOK || logs[0].MachineCode != f.a.code {
		t.Fatalf("审计：%+v", logs)
	}
	for _, leak := range []string{"/work/app", "agent-", "最新的"} {
		if strings.Contains(logs[0].Detail, leak) {
			t.Errorf("审计里不该有 %q：%s", leak, logs[0].Detail)
		}
	}
}

func TestSDKSessionsKeepAnEmptyHostListDistinctFromNoListAtAll(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() { ss.agents = sdkAgentsOut(t, false) })
	f.seedSDKRun(t, f.a.code, "agent-gone", "/work/app", tm("2026-12-08T12:00:00Z"))

	v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if v["state"] != SDKSessOK || v["host_listed"] != true {
		t.Fatalf("空列表也是拿到了列表：%v", v)
	}
	// 主机上一个都没有，而 Hub 记得 agent-gone 与固定的 agent-pinned：它们都该标「主机上找不到」。
	for _, id := range []string{"agent-gone", "agent-pinned"} {
		if it := viewItem(t, v, id); it["missing"] != true || it["source"] != "hub" {
			t.Errorf("%s：%v", id, it)
		}
	}
	// 「最近会话」预设没有可接的：不写 next_conversation_id。
	if last := viewPreset(t, v, "last"); last["next_conversation_id"] != nil {
		t.Errorf("last：%v", last)
	}
}

func TestSDKSessionsCacheTTLAndRefreshThrottle(t *testing.T) {
	f, ss := sdkSessFixture(t, withFakeClock())
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	clock := f.env.clock

	first := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if first["state"] != SDKSessOK || first["cached"] != nil || ss.count(sdkKindSessions) != 1 {
		t.Fatalf("第一次应在主机上查：%v", first)
	}
	// TTL 之内：回缓存，不再执行。
	for _, d := range []time.Duration{0, sdkSessionsTTL - time.Second} {
		clock.Advance(d)
		v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
		if v["state"] != SDKSessOK || v["cached"] != true || v["run_id"] != first["run_id"] || ss.count(sdkKindSessions) != 1 {
			t.Fatalf("TTL 之内应回缓存（再推进 %v）：%v（执行 %d 次）", d, v, ss.count(sdkKindSessions))
		}
	}
	// 恰好满 TTL：算过期，重新查。
	clock.Advance(time.Second)
	v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if v["state"] != SDKSessOK || v["cached"] != nil || v["run_id"] == first["run_id"] || ss.count(sdkKindSessions) != 2 {
		t.Fatalf("满 TTL 应重新查：%v（执行 %d 次）", v, ss.count(sdkKindSessions))
	}

	// 手动刷新：缓存还新鲜也照查。
	v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&refresh=1"))
	if v["cached"] != nil || v["throttled"] != nil || ss.count(sdkKindSessions) != 3 {
		t.Fatalf("手动刷新应重新查：%v（执行 %d 次）", v, ss.count(sdkKindSessions))
	}
	// 紧接着再刷新：被节流，回缓存，并说明。
	v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&refresh=1"))
	if v["state"] != SDKSessOK || v["cached"] != true || v["throttled"] != true || ss.count(sdkKindSessions) != 3 {
		t.Fatalf("连点刷新应被节流：%v（执行 %d 次）", v, ss.count(sdkKindSessions))
	}
	clock.Advance(sdkRefreshGap - time.Second)
	if v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&refresh=1")); v["throttled"] != true || ss.count(sdkKindSessions) != 3 {
		t.Fatalf("节流窗口内仍应节流：%v", v)
	}
	clock.Advance(time.Second) // 恰好满窗口：放行
	if v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&refresh=1")); v["throttled"] != nil || v["cached"] != nil || ss.count(sdkKindSessions) != 4 {
		t.Fatalf("窗口过后刷新应放行：%v（执行 %d 次）", v, ss.count(sdkKindSessions))
	}
}

// 不同目录各有各的缓存，互不影响；节流也是按目录算。
func TestSDKSessionsKeepOneCachePerDirectory(t *testing.T) {
	f, ss := sdkSessFixture(t)
	f.saveLauncherAt(t, "other", "另一个目录", f.a.code, "/work/other", sdkPreset(map[string]any{"workflow_id": sdkSessWF, "source": "continue"}))
	ss.set(func() { ss.agents = sdkSessHostList(t) })

	a := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	dirs := strsOf(a["dirs"])
	if len(dirs) != 2 || !slices.Contains(dirs, "/work/app") || !slices.Contains(dirs, "/work/other") || a["dir"] != dirs[0] {
		t.Fatalf("应有两个目录，默认第一个：%v / %v", dirs, a["dir"])
	}
	// 每个目录只列自己的预设。
	other := sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&dir=/work/other"))
	if other["dir"] != "/work/other" || other["state"] != SDKSessOK || other["cached"] != nil {
		t.Fatalf("另一个目录应单独查：%v", other)
	}
	if raw, _ := other["presets"].([]any); len(raw) != 1 || viewPreset(t, other, "other") == nil {
		t.Fatalf("另一个目录只有它自己的预设：%v", other["presets"])
	}
	if !strings.Contains(ss.last(sdkKindSessions), "--workspace '/work/other'") || ss.count(sdkKindSessions) != 2 {
		t.Fatalf("应各查一次，后一次查的是 /work/other：%d %s", ss.count(sdkKindSessions), ss.last(sdkKindSessions))
	}
	// 两个目录再取：各自回缓存；目录写法不规整（末尾斜杠）也认。
	for _, q := range []string{sdkSessQuery, sdkSessQuery + "&dir=/work/other", sdkSessQuery + "&dir=/work/other/", sdkSessQuery + "&dir=/work/app/"} {
		if v := sdkSessionsOf(t, f.sdkGet(q)); v["cached"] != true {
			t.Errorf("%s：应回缓存：%v", q, v)
		}
	}
	if ss.count(sdkKindSessions) != 2 {
		t.Fatalf("缓存应按目录各一份：%d", ss.count(sdkKindSessions))
	}
	// 刷新 /work/other 的节流不影响 /work/app。
	f.sdkGet(sdkSessQuery + "&dir=/work/other&refresh=1")
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&dir=/work/app&refresh=1")); v["throttled"] != nil || ss.count(sdkKindSessions) != 4 {
		t.Fatalf("节流应按目录算：%v（执行 %d 次）", v, ss.count(sdkKindSessions))
	}
}

func TestSDKSessionsRejectADirThatIsNoPresetsWorkDir(t *testing.T) {
	f, ss := sdkSessFixture(t)
	for _, dir := range []string{"/etc", "/work", "/work/app/sub", "relative", "/work/ap\np", strings.Repeat("a", 2000)} {
		r := f.sdkGet(sdkSessQuery + "&dir=" + urlEscape(dir))
		if r.Status != 400 || (r.Body["code"] != "bad_dir" && r.Body["code"] != "bad_request") {
			t.Errorf("目录 %q 应 400：%d %s", dir, r.Status, r.Raw)
		}
	}
	if ss.count(sdkKindSessions) != 0 || f.sim.runCount() != 0 {
		t.Fatalf("不是预设工作目录的路径不该触发任何运行：%d", f.sim.runCount())
	}
}

func urlEscape(s string) string {
	return strings.NewReplacer("%", "%25", "\n", "%0A", " ", "%20", "&", "%26", "#", "%23").Replace(s)
}

func TestSDKSessionsStatesThatNeverTouchTheHost(t *testing.T) {
	f, ss := sdkSessFixture(t)

	// 工作流在这台主机上没有 SDK 预设：不知道该查哪个目录。
	v := sdkSessionsOf(t, f.sdkGet("/sessions?workflow=wf-nobody"))
	if v["state"] != SDKSessNoPreset || field(v, "message") == "" || field(v, "next") == "" || len(strsOf(v["dirs"])) != 0 || len(viewItems(t, v)) != 0 {
		t.Fatalf("没有预设：%v", v)
	}
	// 不带工作流：看这台主机上全部 SDK 预设，Hub 记得的不列（没有可依据的工作流）。
	f.rememberSDKConv(t, sdkSessWF, "agent-mem")
	f.seedSDKRun(t, f.a.code, "agent-seeded", "/work/app", tm("2026-12-08T12:00:00Z"))
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	v = sdkSessionsOf(t, f.sdkGet("/sessions"))
	if v["state"] != SDKSessOK || v["workflow_id"] != nil {
		t.Fatalf("不带工作流：%v", v)
	}
	for _, it := range viewItems(t, v) {
		if it["id"] == "agent-mem" || it["id"] == "agent-seeded" || it["source"] == "hub" && it["id"] != "agent-pinned" {
			t.Errorf("不带工作流时不该列 Hub 记得的：%v", it)
		}
	}
	if ss.count(sdkKindSessions) != 1 {
		t.Fatalf("只有第二次查询到达主机：%d", ss.count(sdkKindSessions))
	}

	// 非 SDK 预设（CLI 引擎的续聊预设）不算。
	f2 := newExecFixture(t)
	s2 := f2.attachSDKSim(t)
	f2.saveLauncher(t, "cli", "CLI 预设", map[string]any{"workflow_id": sdkSessWF, "conversation_id": "chat-1"})
	if v := sdkSessionsOf(t, f2.sdkGet(sdkSessQuery)); v["state"] != SDKSessNoPreset || s2.count(sdkKindSessions) != 0 {
		t.Fatalf("CLI 预设不该触发会话查询：%v", v)
	}
}

func TestSDKSessionsOnAnUnsupportedHostSaysSoBeforeAnythingElse(t *testing.T) {
	f := newExecFixture(t)
	win, _ := f.addWindowsHost(t, "powershell")
	f.attachSDKSim(t)
	r := f.env.call("GET", "/api/v1/terminal/sdk/hosts/"+win.code+sdkSessQuery, nil, "Authorization", humanAuth(testUser))
	v := sdkSessionsOf(t, r)
	// 这台 Windows 主机上没有（也不可能有）SDK 预设；要说的是「不支持」，不是「去创建一个预设」。
	if v["state"] != SDKSessUnsupported || field(v, "message") == "" {
		t.Fatalf("Windows 主机：%s", r.Raw)
	}
	if f.sim.runCount() != 0 {
		t.Fatal("不支持的主机上不该执行任何命令")
	}
}

func TestSDKSessionsAreBlockedWhenTheHostCannotRunCommands(t *testing.T) {
	f, ss := sdkSessFixture(t)
	f.env.creds.set("", "", nil) // 清空 Web 密码 = 执行总闸关闭（整个终端 REST 都不可用，所以直接问管理者）
	v, serr := f.env.hub.sdk.Sessions(context.Background(), f.a.code, sdkSessionsReq{Workflow: sdkSessWF}, testUser)
	if serr != nil {
		t.Fatal(serr)
	}
	if v.State != SDKSessBlocked || v.Code != "exec_disabled" || v.Message == "" || v.HostListed {
		t.Fatalf("总闸关闭：%+v", v)
	}
	if len(v.Presets) != 2 {
		t.Errorf("被挡住时也要列出预设（让人知道这一栏是哪些预设）：%+v", v.Presets)
	}
	if ss.count(sdkKindSessions) != 0 || f.sim.runCount() != 0 {
		t.Fatal("被挡住时不该提交任何运行")
	}
}

// 最近一次核对已经说明垫片不行：不必去主机上碰壁。缓存太旧、没核对过、缓存里没有垫片信息时，让命令自己说。
func TestSDKSessionsTrustACachedStatusOnlyWhileItIsFresh(t *testing.T) {
	now := func(f *execFixture) time.Time { return f.env.hub.now() }
	setStatus := func(f *execFixture, st *SDKStatusView, age time.Duration) {
		m := f.env.hub.sdk
		m.mu.Lock()
		defer m.mu.Unlock()
		hs := m.hostLocked(f.a.code)
		hs.status, hs.statusAt = st, now(f).Add(-age)
	}
	caps := []string{sdkCapBridge, sdkCapKeyTicket}
	for _, tc := range []struct {
		name      string
		st        *SDKStatusView
		age       time.Duration
		wantState string
		wantRun   bool
	}{
		{"没有垫片", &SDKStatusView{State: SDKStateNoShim}, time.Minute, SDKSessNoShim, false},
		{"垫片太旧（核对结论）", &SDKStatusView{State: SDKStateShimOld}, time.Minute, SDKSessShimOld, false},
		{"垫片没声明 agents 能力", &SDKStatusView{Shim: &SDKShimView{Capabilities: caps}}, time.Minute, SDKSessShimOld, false},
		{"垫片声明了 agents 能力", &SDKStatusView{Shim: &SDKShimView{Capabilities: append(slices.Clone(caps), sdkCapAgentsList)}}, time.Minute, SDKSessOK, true},
		{"缓存里没有垫片信息：不下结论", &SDKStatusView{State: SDKStateNoBridge}, time.Minute, SDKSessOK, true},
		{"缓存太旧（没有垫片）：让命令自己说", &SDKStatusView{State: SDKStateNoShim}, sdkKeyCapMaxAge + time.Minute, SDKSessOK, true},
		{"缓存太旧（能力不全）：让命令自己说", &SDKStatusView{Shim: &SDKShimView{Capabilities: caps}}, sdkKeyCapMaxAge + time.Minute, SDKSessOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ss := sdkSessFixture(t, withFakeClock())
			ss.set(func() { ss.agents = sdkSessHostList(t) })
			setStatus(f, tc.st, tc.age)
			v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
			if v["state"] != tc.wantState {
				t.Fatalf("状态 %v，期望 %s：%v", v["state"], tc.wantState, v)
			}
			if ran := ss.count(sdkKindSessions) == 1; ran != tc.wantRun || (!ran && ss.count(sdkKindSessions) != 0) {
				t.Fatalf("在主机上执行 %d 次，期望执行=%v", ss.count(sdkKindSessions), tc.wantRun)
			}
			if !tc.wantRun && (field(v, "message") == "" || field(v, "next") == "") {
				t.Errorf("要说清原因与下一步：%v", v)
			}
		})
	}
}

// 垫片在主机上说了算：没有垫片 / 旧垫片 / 垫片报错 / 输出读不懂，都经 Hub 翻成对应的状态。
func TestSDKSessionsTranslateWhatTheHostAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		out    func(t *testing.T) string
		stderr string
		exit   int
		state  string
		code   string
		inMsg  string
	}{
		{"主机上没有垫片", func(*testing.T) string { return "{\"rm_probe\":\"no_shim\"}\n" }, "", 0, SDKSessNoShim, "", "没有 SDK 垫片"},
		{"旧垫片", func(*testing.T) string { return "" }, "relaymesh-sdk-agent: 不认识的参数 --json\n", 2, SDKSessShimOld, "", "太旧"},
		{"垫片报：目录不存在", func(t *testing.T) string { return sdkAgentsFailOut(t, "workspace_missing", "没有这个目录") }, "", 1, SDKSessFailed, "workspace_missing", "这个工作目录在主机上不存在"},
		{"垫片报：没有 Key", func(t *testing.T) string { return sdkAgentsFailOut(t, "no_key", "") }, "", 1, SDKSessFailed, "no_key", "API Key"},
		{"垫片报：超时", func(t *testing.T) string { return sdkAgentsFailOut(t, "timeout", "") }, "", 1, SDKSessFailed, "timeout", "超时"},
		{"输出读不懂", func(*testing.T) string { return "garbage\n" }, "", 0, SDKSessFailed, "unparseable", ""},
		{"垫片崩了", func(*testing.T) string { return "" }, "panic: boom\n", 7, SDKSessFailed, "bad_shim_exit", "退出码 7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ss := sdkSessFixture(t)
			ss.set(func() {
				ss.agents = tc.out(t)
				ss.exit[sdkKindSessions] = tc.exit
				ss.stderr[sdkKindSessions] = tc.stderr
			})
			v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
			msg, _ := v["message"].(string)
			code, _ := v["code"].(string)
			next, _ := v["next"].(string)
			if v["state"] != tc.state || code != tc.code || !strings.Contains(msg, tc.inMsg) || msg == "" || next == "" || v["host_listed"] == true {
				t.Fatalf("%s", mustJSON(v))
			}
			// 失败时仍然列出预设，Hub 记得的会话也在（不下「主机上找不到」的结论）。
			if viewPreset(t, v, "pin") == nil || viewItem(t, v, "agent-pinned")["missing"] == true {
				t.Fatalf("失败时的表：%s", mustJSON(v))
			}
			// 主机上跑过的结论缓存（不会因为刷新页面就再去主机上碰壁一次）。
			sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
			if ss.count(sdkKindSessions) != 1 {
				t.Fatalf("失败的结论也该缓存：执行 %d 次", ss.count(sdkKindSessions))
			}
			logs := f.auditsOf(t, EvSDKSessions)
			if len(logs) != 1 || logs[0].Result != ResultFail || !strings.HasPrefix(logs[0].Detail, "end sessions state="+tc.state) {
				t.Fatalf("审计：%+v", logs)
			}
		})
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// 同一个目录同时只有一个查询在飞：并发的请求加入它；它结束后新鲜的缓存也不再执行。
func TestSDKSessionsConcurrentRequestsShareOneQuery(t *testing.T) {
	f, ss := sdkSessFixture(t)
	hold := make(chan struct{})
	ss.set(func() {
		ss.agents = sdkSessHostList(t)
		ss.holds[sdkKindSessions] = []chan struct{}{hold}
	})
	const n = 8
	views := make([]SDKSessionsView, n)
	errs := make([]*sdkError, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			views[i], errs[i] = f.env.hub.sdk.Sessions(context.Background(), f.a.code, sdkSessionsReq{Workflow: sdkSessWF}, testUser)
		}()
	}
	eventually(t, 5*time.Second, "查询命令到达主机", func() bool { return ss.count(sdkKindSessions) >= 1 })
	close(hold)
	wg.Wait()
	for i := range n {
		if errs[i] != nil || views[i].State != SDKSessOK || len(views[i].Sessions) == 0 {
			t.Fatalf("请求 %d：%+v %+v", i, views[i], errs[i])
		}
	}
	if ss.count(sdkKindSessions) != 1 || len(sdkRunsOf(t, f)) != 1 {
		t.Fatalf("并发的请求应共用一次查询：执行 %d 次，运行记录 %d 条", ss.count(sdkKindSessions), len(sdkRunsOf(t, f)))
	}
}

// 同步等不到结果：回「进行中」；查询在后台继续，结束后再取就是结果，期间的重复请求不会再发起一次。
func TestSDKSessionsReportLoadingWhileTheQueryRuns(t *testing.T) {
	overrideGlobal(t, &sdkSessionsWait, 300*time.Millisecond)
	f, ss := sdkSessFixture(t)
	hold := make(chan struct{})
	ss.set(func() {
		ss.agents = sdkSessHostList(t)
		ss.holds[sdkKindSessions] = []chan struct{}{hold}
	})
	var v map[string]any
	for range 2 {
		v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
		if v["state"] != SDKSessLoading || v["host_listed"] == true || field(v, "message") == "" {
			t.Fatalf("查询还没结束应是 loading：%v", v)
		}
		// 这时表里已经有 Hub 知道的（预设固定的那个），只是还不下「找不到」的结论。
		if it := viewItem(t, v, "agent-pinned"); it["missing"] == true {
			t.Fatalf("还没拿到主机列表，不能说找不到：%v", it)
		}
	}
	if ss.count(sdkKindSessions) != 1 {
		t.Fatalf("重复的请求应加入同一个查询：%d", ss.count(sdkKindSessions))
	}
	close(hold)
	eventually(t, 5*time.Second, "查询结束", func() bool {
		return sdkSessionsOf(t, f.sdkGet(sdkSessQuery))["state"] == SDKSessOK
	})
	if ss.count(sdkKindSessions) != 1 {
		t.Fatalf("结束后取的是缓存：%d", ss.count(sdkKindSessions))
	}
}

// 「需批准」的主机：打开这一栏不替人发起查询（否则每次展开都弹一条批准）；点刷新才提交，等批准期间立刻显示「等待批准」。
func TestSDKSessionsNeverQueryAnApproveModeHostUnlessAsked(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	f.setModel(t, map[string]any{"exec_mode": "approve"})

	v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if v["state"] != SDKSessIdle || field(v, "message") == "" || field(v, "next") == "" || f.sim.runCount() != 0 || len(sdkRunsOf(t, f)) != 0 {
		t.Fatalf("需批准的主机不该自动查询：%v", v)
	}
	// 即使如此，预设与 Hub 知道的会话照样给。
	if viewPreset(t, v, "pin") == nil || viewItem(t, v, "agent-pinned") == nil {
		t.Fatalf("idle 时也要有预设与 Hub 知道的会话：%v", v)
	}

	began := time.Now()
	v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&refresh=1"))
	if time.Since(began) > 5*time.Second {
		t.Fatalf("等批准不该让请求挂着：%v", time.Since(began))
	}
	if v["state"] != SDKSessPending || v["run_id"] == nil || f.sim.runCount() != 0 {
		t.Fatalf("应等待批准，命令还没发给主机：%v", v)
	}
	runs := sdkRunsOf(t, f)
	if len(runs) != 1 || runs[0].State != model.RunAwaitingApproval || runs[0].RunID != v["run_id"] {
		t.Fatalf("应有一条等待批准的运行：%+v", runs)
	}
	// 再点刷新、再展开：都加入同一次查询，不重复提交。
	for _, q := range []string{sdkSessQuery + "&refresh=1", sdkSessQuery} {
		if again := sdkSessionsOf(t, f.sdkGet(q)); again["state"] != SDKSessPending || again["run_id"] != v["run_id"] {
			t.Fatalf("%s：%v", q, again)
		}
	}
	if len(sdkRunsOf(t, f)) != 1 || ss.count(sdkKindSessions) != 0 {
		t.Fatalf("不该重复提交：%d / %d", len(sdkRunsOf(t, f)), ss.count(sdkKindSessions))
	}

	if r := f.env.call("POST", "/api/v1/terminal/exec/runs/"+runs[0].RunID+"/approve", nil, f.adm...); r.Status != 200 {
		t.Fatalf("批准：%d %s", r.Status, r.Raw)
	}
	eventually(t, 10*time.Second, "批准后查询完成", func() bool {
		return sdkSessionsOf(t, f.sdkGet(sdkSessQuery))["state"] == SDKSessOK
	})
	// 批准的那次结果成了缓存：需批准的主机上之后的展开直接给它，不再要批准。
	cached := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if cached["cached"] != true || ss.count(sdkKindSessions) != 1 || len(sdkRunsOf(t, f)) != 1 {
		t.Fatalf("批准后只执行一次：%v（%d / %d）", cached, ss.count(sdkKindSessions), len(sdkRunsOf(t, f)))
	}
}

// 拒批的结论也缓存（不会一展开就又弹一条批准），但手动刷新可以重试。
func TestSDKSessionsRetryAfterARejectedApproval(t *testing.T) {
	f, ss := sdkSessFixture(t, withFakeClock())
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	f.setModel(t, map[string]any{"exec_mode": "approve"})

	v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&refresh=1"))
	if v["state"] != SDKSessPending {
		t.Fatalf("%v", v)
	}
	id := v["run_id"].(string)
	if r := f.env.call("POST", "/api/v1/terminal/exec/runs/"+id+"/reject", nil, f.adm...); r.Status != 200 {
		t.Fatalf("拒批：%d %s", r.Status, r.Raw)
	}
	eventually(t, 10*time.Second, "拒批的结论出来", func() bool {
		return sdkSessionsOf(t, f.sdkGet(sdkSessQuery))["state"] == SDKSessFailed
	})
	v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if v["code"] != "run_denied" || v["cached"] != true || ss.count(sdkKindSessions) != 0 || len(sdkRunsOf(t, f)) != 1 {
		t.Fatalf("拒批后展开应给缓存的结论，不再提交：%v", v)
	}
	f.env.clock.Advance(sdkRefreshGap + time.Second)
	if v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery+"&refresh=1")); v["state"] != SDKSessPending || len(sdkRunsOf(t, f)) != 2 {
		t.Fatalf("手动刷新可以重试：%v", v)
	}
}

// 主机上正在安装 / 回退 / 更新：不发起查询（免得和它抢同一个桥）；有缓存就给缓存。
func TestSDKSessionsWaitWhileAnOperationRunsOnTheHost(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	m := f.env.hub.sdk

	m.mu.Lock()
	job := m.newJob(sdkOpInstall, f.a.code, testUser)
	m.hostLocked(f.a.code).job = job
	m.mu.Unlock()

	v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if v["state"] != SDKSessBusy || field(v, "message") == "" || ss.count(sdkKindSessions) != 0 {
		t.Fatalf("操作进行中：%v", v)
	}
	job.close() // 操作结束
	v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if v["state"] != SDKSessOK || ss.count(sdkKindSessions) != 1 {
		t.Fatalf("操作结束后应正常查：%v", v)
	}
	// 又开始一个操作：已有缓存就照给，刷新也不发起。
	m.mu.Lock()
	job = m.newJob(sdkOpRollback, f.a.code, testUser)
	m.hostLocked(f.a.code).job = job
	m.mu.Unlock()
	for _, q := range []string{sdkSessQuery, sdkSessQuery + "&refresh=1"} {
		if v := sdkSessionsOf(t, f.sdkGet(q)); v["state"] != SDKSessOK || v["cached"] != true || ss.count(sdkKindSessions) != 1 {
			t.Fatalf("%s：操作进行中应给缓存：%v", q, v)
		}
	}
	job.close()
}

// 装 / 回退 / 更新桥与垫片之后，主机的现状变了：之前缓存的会话列表作废。
func TestSDKSessionsCacheIsDroppedWhenAnOperationChangesTheHost(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() {
		ss.agents = sdkSessHostList(t)
		ss.rollback = emit(t, "rollback", bridgeinst.RollbackResult{From: "1.5.5", To: "1.0.0"})
	})
	sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["cached"] != true || ss.count(sdkKindSessions) != 1 {
		t.Fatalf("先确认有缓存：%v", v)
	}
	j, serr := f.env.hub.sdk.StartOp(context.Background(), f.a.code, sdkOpRollback, sdkOpParams{}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	<-j.done
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["cached"] != nil || ss.count(sdkKindSessions) != 2 {
		t.Fatalf("操作之后应重新查：%v（执行 %d 次）", v, ss.count(sdkKindSessions))
	}
}

// ---------- Hub 保管的 Key ----------

var sessionKeyArgsRe = regexp.MustCompile(` --key-ticket '([A-Za-z0-9_-]{16,256})' --key-url '([^']+)' </dev/null`)

func hubKeySessFixture(t *testing.T, withKey bool, opts ...envOption) (*execFixture, *sdkSim) {
	t.Helper()
	f, ss := sdkSessFixture(t, append([]envOption{withKeyVault(t.TempDir()), withPublicBase(keyRunHub, "env")}, opts...)...)
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	// 把 pin 的 Key 来源改成 Hub 保管；last 仍用主机上的 Key：这个目录里只要有一条预设用 Hub 的 Key，查询就带票据。
	f.saveLauncher(t, "pin", "固定", sdkPreset(map[string]any{
		"workflow_id": sdkSessWF, "conversation_id": "agent-pinned", "sdk": map[string]any{"key_source": "hub"},
	}))
	if withKey {
		if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
			t.Fatalf("保存 Key：%d %s", r.Status, r.Raw)
		}
	}
	return f, ss
}

func TestSDKSessionsCarryAKeyTicketWhenAPresetUsesTheHubsKey(t *testing.T) {
	f, ss := hubKeySessFixture(t, true)
	r := f.sdkGet(sdkSessQuery)
	v := sdkSessionsOf(t, r)
	if v["state"] != SDKSessOK {
		t.Fatalf("%s", r.Raw)
	}
	cmd := ss.last(sdkKindSessions)
	m := sessionKeyArgsRe.FindStringSubmatch(cmd)
	if m == nil || m[2] != keyRunHub {
		t.Fatalf("命令里应带票据与 Hub 地址：%s", cmd)
	}
	ticket := m[1]
	if strings.Contains(cmd, keyCanary) || ticket == sdkKeyPreviewTicket {
		t.Fatalf("命令里不能有 Key 本身，也不能是预览用的假票据：%s", cmd)
	}
	// 存档的命令里票据被抹掉（地址留着）；对外的 JSON 与审计里没有票据。
	rec := f.dbRun(t, v["run_id"].(string))
	if strings.Contains(rec.Command, ticket) || !strings.Contains(rec.Command, "--key-ticket [REDACTED] --key-url '"+keyRunHub+"'") {
		t.Fatalf("存档的命令里票据应被抹掉：%s", rec.Command)
	}
	if strings.Contains(r.Raw, ticket) || strings.Contains(r.Raw, keyCanary) {
		t.Fatalf("返回的 JSON 里不该有票据或 Key：%s", r.Raw)
	}
	for _, a := range f.audits(t) {
		if strings.Contains(a.Detail, ticket) || strings.Contains(a.Detail, keyCanary) {
			t.Fatalf("审计里不该有票据或 Key：%+v", a)
		}
	}
	// 每次真正去主机上查都换新票据（一次性）。
	f.sdkGet(sdkSessQuery + "&refresh=1")
	if ss.count(sdkKindSessions) != 2 {
		t.Fatalf("手动刷新应再查一次：%d", ss.count(sdkKindSessions))
	}
	if m2 := sessionKeyArgsRe.FindStringSubmatch(ss.last(sdkKindSessions)); m2 == nil || m2[1] == ticket {
		t.Fatalf("第二次查询应换新票据：%v", m2)
	}
}

func TestSDKSessionsDoNotCarryATicketWhenNoPresetUsesTheHubsKey(t *testing.T) {
	f, ss := sdkSessFixture(t, withKeyVault(t.TempDir()), withPublicBase(keyRunHub, "env"))
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["state"] != SDKSessOK {
		t.Fatalf("%v", v)
	}
	if cmd := ss.last(sdkKindSessions); strings.Contains(cmd, "--key-ticket") || strings.Contains(cmd, "--key-url") {
		t.Fatalf("没有预设用 Hub 的 Key，就不该带票据：%s", cmd)
	}
}

// 前置检查与预设运行同一口径：这些问题在主机上碰壁之前就说清，而且不缓存（修好之后马上能用）。
func TestSDKSessionsExplainKeyProblemsBeforeTouchingTheHost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) (*execFixture, *sdkSim)
		code  string
	}{
		{"Hub 里没有 Key", func(t *testing.T) (*execFixture, *sdkSim) { return hubKeySessFixture(t, false) }, "sdk_key_not_set"},
		{"Hub 没有对外地址", func(t *testing.T) (*execFixture, *sdkSim) {
			return hubKeySessFixture(t, true, withPublicBase("", ""))
		}, "sdk_key_hub_url"},
		{"Hub 的对外地址是 http", func(t *testing.T) (*execFixture, *sdkSim) {
			return hubKeySessFixture(t, true, withPublicBase("http://hub.example.com", "env"))
		}, "sdk_key_hub_url"},
		{"垫片不支持票据（最近一次核对）", func(t *testing.T) (*execFixture, *sdkSim) {
			f, ss := hubKeySessFixture(t, true)
			f.seedShimStatus([]string{sdkCapBridge, sdkCapAgentsList}, f.env.hub.now().Add(-time.Minute))
			return f, ss
		}, "sdk_key_shim_old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ss := tc.setup(t)
			v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
			if v["state"] != SDKSessFailed || v["code"] != tc.code || field(v, "message") == "" || v["host_listed"] == true {
				t.Fatalf("%v", v)
			}
			if ss.count(sdkKindSessions) != 0 || f.sim.runCount() != 0 || len(sdkRunsOf(t, f)) != 0 {
				t.Fatal("前置检查没过：不该提交任何运行")
			}
			// 前置失败不缓存：同一目录接着再取，仍是现场判断（不会因为缓存而一直报旧问题）。
			if again := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); again["cached"] != nil || again["code"] != tc.code {
				t.Fatalf("前置失败不该缓存：%v", again)
			}
		})
	}

	// 问题修好之后，下一次展开马上就能查（不必等缓存过期，也不必点刷新）。
	f, ss := hubKeySessFixture(t, false)
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["code"] != "sdk_key_not_set" {
		t.Fatalf("%v", v)
	}
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["state"] != SDKSessOK || ss.count(sdkKindSessions) != 1 {
		t.Fatalf("保存 Key 之后应马上能查：%v", v)
	}
}

// ---------- 预设怎么接对话 ----------

func TestSDKSessionsDescribeHowEachPresetContinuesTheConversation(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	// 再加三条：新会话（记下编号）、指定会话但没固定编号、另一个工作流的预设（不该出现）。
	f.saveLauncher(t, "fresh", "新开", sdkPreset(map[string]any{"workflow_id": sdkSessWF, "source": "new", "after_new": "remember"}))
	f.saveLauncher(t, "loose", "没固定", sdkPreset(map[string]any{"workflow_id": sdkSessWF}))
	f.saveLauncher(t, "foreign", "别的工作流", sdkPreset(map[string]any{"workflow_id": "wf-else", "conversation_id": "agent-else"}))

	v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if raw, _ := v["presets"].([]any); len(raw) != 4 {
		t.Fatalf("只列这个工作流的 SDK 预设：%v", v["presets"])
	}
	if p := viewPreset(t, v, "fresh"); p["mode"] != "new" || p["conversation_id"] != nil || p["problem"] != nil {
		t.Errorf("新会话（还没记着对话）：%v", p)
	}
	if p := viewPreset(t, v, "loose"); p["mode"] != "resume" || p["conversation_id"] != nil || p["problem"] == nil || p["pinned"] != nil {
		t.Errorf("指定会话但没固定编号、也没有记忆：应说明还不知道接哪个：%v", p)
	}
	for _, it := range viewItems(t, v) {
		if it["id"] == "agent-else" {
			t.Errorf("别的工作流的预设固定的对话不该出现：%v", it)
		}
	}

	// 工作流记住了一个 SDK 对话之后：新会话（记下编号）与没固定编号的预设都改成接着它。
	f.rememberSDKConv(t, sdkSessWF, "agent-both")
	v = sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	for _, id := range []string{"fresh", "loose"} {
		p := viewPreset(t, v, id)
		if p["mode"] != "resume" || p["conversation_id"] != "agent-both" || p["pinned"] != nil || p["problem"] != nil {
			t.Errorf("%s 应接着记着的 agent-both：%v", id, p)
		}
	}
	if it := viewItem(t, v, "agent-both"); !slices.Equal(strsOf(it["next_for"]), []string{"新开", "没固定"}) && !slices.Equal(strsOf(it["next_for"]), []string{"没固定", "新开"}) || it["remembered"] != true {
		t.Errorf("agent-both：%v", it)
	}
}

// ---------- 范围：只看这台主机、这个目录、这个工作流的 ----------

func TestSDKSessionsOnlyCoverThisHostsPresets(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	other, otherSim := f.addSDKHostOS(t, "other-box", "Debian GNU/Linux 13 (trixie)", "linux")
	f.saveLauncherAt(t, "h2", "另一台主机", other.code, "/srv/else", sdkPreset(map[string]any{"workflow_id": sdkSessWF, "conversation_id": "agent-h2"}))
	otherSim.set(func() {
		otherSim.agents = sdkAgentsOut(t, false, sdkAgent("agent-h2", "那边的", "2026-12-08T10:00:00Z", false))
	})

	v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	if got := strsOf(v["dirs"]); !slices.Equal(got, []string{"/work/app"}) {
		t.Fatalf("这台主机只有 /work/app：%v", got)
	}
	if raw, _ := v["presets"].([]any); len(raw) != 2 {
		t.Fatalf("别的主机的预设不该出现：%v", v["presets"])
	}
	if slices.Contains(viewItemIDs(t, v), "agent-h2") {
		t.Fatalf("别的主机的会话不该出现：%v", viewItemIDs(t, v))
	}
	if ss.count(sdkKindSessions) != 1 || otherSim.count(sdkKindSessions) != 0 {
		t.Fatalf("查询只该到这台主机：%d / %d", ss.count(sdkKindSessions), otherSim.count(sdkKindSessions))
	}

	r := f.env.call("GET", "/api/v1/terminal/sdk/hosts/"+other.code+sdkSessQuery, nil, "Authorization", humanAuth(testUser))
	w := sdkSessionsOf(t, r)
	if w["dir"] != "/srv/else" || w["state"] != SDKSessOK || !slices.Equal(viewItemIDs(t, w), []string{"agent-h2"}) || otherSim.count(sdkKindSessions) != 1 || ss.count(sdkKindSessions) != 1 {
		t.Fatalf("另一台主机：%s", r.Raw)
	}
	if !strings.Contains(otherSim.last(sdkKindSessions), "--workspace '/srv/else'") {
		t.Fatalf("应查另一台主机预设的目录：%s", otherSim.last(sdkKindSessions))
	}
}

func TestSDKSessionsUseTheShimPathFromThePresets(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() { ss.agents = sdkSessHostList(t) })
	for id, name := range map[string]string{"pin": "固定", "last": "最近"} {
		run := map[string]any{"workflow_id": sdkSessWF, "bin": "~/bin/my-shim"}
		if id == "pin" {
			run["conversation_id"] = "agent-pinned"
		} else {
			run["source"] = "continue"
		}
		f.saveLauncher(t, id, name, sdkPreset(run))
	}
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["state"] != SDKSessOK {
		t.Fatalf("%v", v)
	}
	if cmd := ss.last(sdkKindSessions); !strings.HasPrefix(cmd, "B=~/bin/my-shim; ") {
		t.Fatalf("应用预设里写的垫片路径：%s", cmd)
	}
}

// Hub 记得的会话：碰到「找不到要续接的 SDK 会话」的失败就停——桥的状态被清掉或目录换了，更早的对话多半也不在了。
func TestSDKSessionsStopRememberingAtASessionNotFoundFailure(t *testing.T) {
	f, ss := sdkSessFixture(t)
	ss.set(func() { ss.agents = sdkAgentsOut(t, false) })
	at := tm("2026-12-08T12:00:00Z")
	f.seedSDKRun(t, f.a.code, "agent-oldest", "/work/app", at)
	f.seedSDKRunWith(t, f.a.code, "agent-gone", "/work/app", at, model.RunFailed, sdkNotFoundErr)
	f.seedSDKRun(t, f.a.code, "agent-newest", "/work/app", at)

	v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery))
	got := viewItemIDs(t, v)
	slices.Sort(got)
	if want := []string{"agent-newest", "agent-pinned"}; !slices.Equal(got, want) {
		t.Fatalf("表里应只有 %v，得到 %v", want, got)
	}
}

// 查询在飞的时候主机现状变了（装 / 回退 / 更新完成，缓存作废）：这次结果只回给等它的调用方，不能写进缓存。
func TestSDKSessionsIgnoreAQueryThatFinishesAfterTheHostChanged(t *testing.T) {
	f, ss := sdkSessFixture(t)
	hold := make(chan struct{})
	ss.set(func() {
		ss.agents = sdkSessHostList(t)
		ss.holds[sdkKindSessions] = []chan struct{}{hold}
		ss.rollback = emit(t, "rollback", bridgeinst.RollbackResult{From: "1.5.5", To: "1.0.0"})
	})
	done := make(chan SDKSessionsView, 1)
	go func() {
		v, _ := f.env.hub.sdk.Sessions(context.Background(), f.a.code, sdkSessionsReq{Workflow: sdkSessWF}, testUser)
		done <- v
	}()
	eventually(t, 5*time.Second, "查询命令到达主机", func() bool { return ss.count(sdkKindSessions) == 1 })

	j, serr := f.env.hub.sdk.StartOp(context.Background(), f.a.code, sdkOpRollback, sdkOpParams{}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	<-j.done
	close(hold)
	if v := <-done; v.State != SDKSessOK {
		t.Fatalf("等着的调用方仍应拿到这次的结果：%+v", v)
	}
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["cached"] != nil || ss.count(sdkKindSessions) != 2 {
		t.Fatalf("现状变了之后结束的查询不该进缓存：%v（执行 %d 次）", v, ss.count(sdkKindSessions))
	}
}

// 现状变了（缓存清空）之后，新发起的查询在本地就失败了（这里是 Key 被清掉）：先前那个迟到的成功结果只回给等它的调用方，
// 不能写进新查询的缓存项——否则下一次展开会读到一份旧的成功列表，把「没有 Key」这个真实的问题盖住一分钟。
func TestSDKSessionsAnOldSuccessNeverHidesALaterLocalFailure(t *testing.T) {
	overrideGlobal(t, &sdkSessionsWait, 300*time.Millisecond)
	f, ss := hubKeySessFixture(t, true)
	oldHold := make(chan struct{})
	ss.set(func() {
		ss.holds[sdkKindSessions] = []chan struct{}{oldHold}
		ss.rollback = emit(t, "rollback", bridgeinst.RollbackResult{From: "1.5.5", To: "1.0.0"})
	})
	go func() { // 等不到结果就回 loading（等待时间被缩短了）；这里只要它把旧查询发出去
		_, _ = f.env.hub.sdk.Sessions(context.Background(), f.a.code, sdkSessionsReq{Workflow: sdkSessWF}, testUser)
	}()
	eventually(t, 5*time.Second, "旧查询到达主机", func() bool { return ss.count(sdkKindSessions) == 1 })

	// 主机现状被一次操作改了（缓存清空），随后 Key 被清掉：新查询在发命令之前就失败，没有运行编号，也就不写缓存。
	j, serr := f.env.hub.sdk.StartOp(context.Background(), f.a.code, sdkOpRollback, sdkOpParams{}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	<-j.done
	if r := f.sdkKeyDelete(); r.Status != 200 {
		t.Fatalf("清除 Key：%d %s", r.Status, r.Raw)
	}
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["state"] != SDKSessFailed || v["code"] != "sdk_key_not_set" {
		t.Fatalf("没有 Key 应在本地就失败：%v", v)
	}

	// 旧查询迟到地成功结束（审计里多一条它的结果）：之后读到的仍是「没有 Key」，而不是它那份旧的成功列表。
	close(oldHold)
	eventually(t, 5*time.Second, "旧查询结束", func() bool { return len(f.auditsOf(t, EvSDKSessions)) == 2 })
	if v := sdkSessionsOf(t, f.sdkGet(sdkSessQuery)); v["state"] != SDKSessFailed || v["code"] != "sdk_key_not_set" || v["cached"] != nil {
		t.Fatalf("旧查询的结果不能盖住后来的本地失败：%v", v)
	}
	if ss.count(sdkKindSessions) != 1 {
		t.Fatalf("本地失败不该发命令到主机：%d", ss.count(sdkKindSessions))
	}
}

// 每台主机最多缓存几个工作目录的结果：满了丢最旧的；有进行中任务的不丢。
func TestSDKSessionsCacheHoldsAtMostAFewDirectoriesPerHost(t *testing.T) {
	hs := &sdkHost{}
	base := time.Now()
	for i := range sdkSessionsCacheDirs {
		e := hs.sessionsEntryLocked(fmt.Sprintf("/d%02d", i))
		e.at = base.Add(time.Duration(i) * time.Second)
	}
	if len(hs.sessions) != sdkSessionsCacheDirs {
		t.Fatalf("应有 %d 项：%d", sdkSessionsCacheDirs, len(hs.sessions))
	}
	// 已有的目录直接取回，不改变条数。
	if e := hs.sessions["/d05"]; hs.sessionsEntryLocked("/d05") != e || len(hs.sessions) != sdkSessionsCacheDirs {
		t.Fatal("已有的目录应原样取回")
	}
	// 满了再加一个：丢最旧的。
	hs.sessionsEntryLocked("/new1").at = base.Add(time.Hour) // 新项有了结果才算「新」（还没有结果的时间是零值，排最旧）
	if _, ok := hs.sessions["/d00"]; ok || hs.sessions["/new1"] == nil || len(hs.sessions) != sdkSessionsCacheDirs {
		t.Fatalf("应丢掉最旧的 /d00：%d 项", len(hs.sessions))
	}
	// 最旧的那个有进行中的任务：不丢它，丢下一个。
	hs.sessions["/d01"].job = &sdkJob{done: make(chan struct{})}
	hs.sessionsEntryLocked("/new2").at = base.Add(2 * time.Hour)
	if hs.sessions["/d01"] == nil || hs.sessions["/d02"] != nil || hs.sessions["/new2"] == nil {
		t.Fatalf("进行中的不该被丢：/d01=%v /d02=%v", hs.sessions["/d01"], hs.sessions["/d02"])
	}
	// 已经结束的任务不算进行中。
	hs.sessions["/d03"].job = &sdkJob{done: make(chan struct{})}
	close(hs.sessions["/d03"].job.done)
	hs.sessionsEntryLocked("/new3")
	if hs.sessions["/d03"] != nil {
		t.Fatalf("已结束任务的缓存项可以被丢：%v", hs.sessions["/d03"])
	}
	// 还没有结果的项（时间是零值）最先被丢。
	hs.sessionsEntryLocked("/new4")
	if hs.sessions["/new3"] != nil || hs.sessions["/new4"] == nil {
		t.Fatalf("没有结果的 /new3 应最先被丢：%v", hs.sessions["/new3"])
	}
}

// ---------- 入口 ----------

func TestSDKSessionsRouteRequiresALoggedInHuman(t *testing.T) {
	f, ss := sdkSessFixture(t)
	for _, auth := range [][]string{nil, {"Authorization", "Bearer " + execToken}} {
		if r := f.env.call("GET", f.sdkURL(sdkSessQuery), nil, auth...); r.Status != 401 {
			t.Errorf("没登录 / 用 MCP 令牌应 401，得到 %d", r.Status)
		}
	}
	if ss.count(sdkKindSessions) != 0 || f.sim.runCount() != 0 {
		t.Fatal("未授权的请求不该触发任何运行")
	}
	// 登录即可：不需要再解锁（只读）。
	if r := f.sdkGet(sdkSessQuery); r.Status != 200 {
		t.Fatalf("登录的人应能看：%d %s", r.Status, r.Raw)
	}
}

func TestSDKSessionsRouteRejectsBadOrUnknownHosts(t *testing.T) {
	f, ss := sdkSessFixture(t)
	auth := []string{"Authorization", humanAuth(testUser)}
	if r := f.env.call("GET", "/api/v1/terminal/sdk/hosts/not-a-code/sessions", nil, auth...); r.Status != 400 {
		t.Errorf("机器码格式不对应 400：%d %s", r.Status, r.Raw)
	}
	other := []byte(f.a.code)
	if other[len(other)-1] == '0' {
		other[len(other)-1] = '1'
	} else {
		other[len(other)-1] = '0'
	}
	if r := f.env.call("GET", "/api/v1/terminal/sdk/hosts/"+string(other)+"/sessions", nil, auth...); r.Status != 404 || r.Body["code"] != "host_not_found" {
		t.Errorf("未知主机应 404：%d %s", r.Status, r.Raw)
	}
	if r := f.sdkGet("/sessions?workflow=" + strings.Repeat("w", sdkSessionsParamMax+1)); r.Status != 400 {
		t.Errorf("参数太长应 400：%d", r.Status)
	}
	if ss.count(sdkKindSessions) != 0 || f.sim.runCount() != 0 {
		t.Fatal("这些请求都不该产生运行")
	}
}

// 垫片是独立的 main 包，Hub 不能引用它：命令里的参数名、条数上限、能力名都对照垫片源码里的字面量，
// 改了一边忘了另一边，这里先报错，而不是等到主机上才发现垫片拒收。
func TestSDKSessionsStayInStepWithTheShim(t *testing.T) {
	shimDir := filepath.Join("..", "..", "cmd", "relaymesh-sdk-agent")
	caps := goStringSliceLit(t, filepath.Join(shimDir, "bridge_cmd.go"), "shimCapabilities")
	if !slices.Contains(caps, sdkCapAgentsList) {
		t.Errorf("垫片声明的能力 %v 里没有 Hub 要认的 %q", caps, sdkCapAgentsList)
	}
	args, err := os.ReadFile(filepath.Join(shimDir, "args.go"))
	if err != nil {
		t.Fatal(err)
	}
	for flag, kind := range map[string]string{"--json": "kindBool", "--workspace": "kindValue", "--limit": "kindValue", "--key-ticket": "kindValue", "--key-url": "kindValue"} {
		if !regexp.MustCompile(`"` + regexp.QuoteMeta(flag) + `":\s+` + kind).Match(args) {
			t.Errorf("垫片的参数表里没有 %s（%s）", flag, kind)
		}
	}
	if sdkAgentsLimit != sdkbridge.DefaultAgentsLimit || sdkAgentsMaxLimit != sdkbridge.MaxAgentsLimit {
		t.Errorf("Hub 的条数 %d / 上限 %d 与垫片的 %d / %d 对不上", sdkAgentsLimit, sdkAgentsMaxLimit, sdkbridge.DefaultAgentsLimit, sdkbridge.MaxAgentsLimit)
	}
	// 垫片按这个上限收尾，Hub 回给界面的条数不能比它少得多余：Hub 的封顶 >= 垫片的上限。
	if sdkSessionsMaxItems < sdkbridge.MaxAgentsLimit {
		t.Errorf("Hub 回给界面的条数上限 %d 小于垫片一次最多给的 %d", sdkSessionsMaxItems, sdkbridge.MaxAgentsLimit)
	}
	// Hub 拿来认旧垫片的那句话，要和垫片读参数失败时打出的一致。
	argsGo, err := os.ReadFile(filepath.Join(shimDir, "args.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argsGo), "不认识的参数") {
		t.Errorf("垫片读参数失败的提示里没有「不认识的参数」，Hub 认不出旧垫片了")
	}
}
