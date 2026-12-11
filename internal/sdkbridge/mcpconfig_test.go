package sdkbridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeMCP(t *testing.T, root, content string) {
	t.Helper()
	dir := filepath.Join(root, ".cursor")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadMCPServersStdioAndHTTPShape(t *testing.T) {
	ws, home := t.TempDir(), t.TempDir()
	writeMCP(t, ws, `{"mcpServers":{
	  "files":{"command":"npx","args":["-y","@x/files","${workspaceFolder}"],"env":{"LEVEL":"debug"},"cwd":"${workspaceFolder}/sub"},
	  "remote":{"url":"https://example.test/mcp","headers":{"X-Trace":"1"}}}}`)
	l := LoadMCPServers(ws, home, envMap(nil))
	if len(l.Warnings) != 0 {
		t.Fatalf("不应有警告：%q", l.Warnings)
	}
	files, remote := l.Servers["files"], l.Servers["remote"]
	if files.Stdio == nil || files.HTTP != nil || files.Stdio.Command != "npx" || files.Stdio.Args[2] != ws || files.Stdio.Cwd != ws+"/sub" || files.Stdio.Env["LEVEL"] != "debug" {
		t.Errorf("stdio 项：%+v", files.Stdio)
	}
	if remote.HTTP == nil || remote.Stdio != nil || remote.HTTP.Type != httpTransportHTTP || remote.HTTP.URL != "https://example.test/mcp" || remote.HTTP.Headers["X-Trace"] != "1" {
		t.Errorf("http 项：%+v", remote.HTTP)
	}
	b, _ := json.Marshal(files)
	if string(b) != `{"stdio":{"command":"npx","args":["-y","@x/files","`+ws+`"],"env":{"LEVEL":"debug"},"cwd":"`+ws+`/sub"}}` {
		t.Errorf("stdio 的 JSON 形状（proto3 oneof）：%s", b)
	}
	b, _ = json.Marshal(remote)
	if string(b) != `{"http":{"type":"HTTP_MCP_TRANSPORT_TYPE_HTTP","url":"https://example.test/mcp","headers":{"X-Trace":"1"}}}` {
		t.Errorf("http 的 JSON 形状：%s", b)
	}
	if got := strings.Join(l.Names(), ","); got != "files,remote" {
		t.Errorf("Names() = %s", got)
	}
	if len(l.Sources) != 1 {
		t.Errorf("Sources = %q", l.Sources)
	}
}

func TestLoadMCPServersProjectOverridesUser(t *testing.T) {
	ws, home := t.TempDir(), t.TempDir()
	writeMCP(t, home, `{"mcpServers":{"shared":{"command":"user-cmd"},"only-user":{"command":"u"}}}`)
	writeMCP(t, ws, `{"mcpServers":{"shared":{"command":"project-cmd"},"only-project":{"url":"https://p.test/mcp"}}}`)
	l := LoadMCPServers(ws, home, envMap(nil))
	if l.Servers["shared"].Stdio == nil || l.Servers["shared"].Stdio.Command != "project-cmd" {
		t.Errorf("同名项应以项目级为准：%+v", l.Servers["shared"])
	}
	if got := strings.Join(l.Names(), ","); got != "only-project,only-user,shared" {
		t.Errorf("两边的独有项都应保留：%s", got)
	}
	if len(l.Sources) != 2 {
		t.Errorf("Sources = %q", l.Sources)
	}
}

func TestLoadMCPServersSSEDetection(t *testing.T) {
	ws := t.TempDir()
	writeMCP(t, ws, `{"mcpServers":{
	  "typed":{"url":"https://a.test/stream","type":"sse"},
	  "by-suffix":{"url":"https://b.test/sse"},
	  "by-suffix-slash-query":{"url":"https://c.test/sse/?token=x"},
	  "streamable":{"url":"https://d.test/mcp","type":"streamable-http"},
	  "plain":{"url":"https://e.test/other"}}}`)
	l := LoadMCPServers(ws, "", envMap(nil))
	want := map[string]string{"typed": httpTransportSSE, "by-suffix": httpTransportSSE, "by-suffix-slash-query": httpTransportSSE, "streamable": httpTransportHTTP, "plain": httpTransportHTTP}
	for name, typ := range want {
		if s := l.Servers[name]; s.HTTP == nil || s.HTTP.Type != typ {
			t.Errorf("%s：type = %+v，期望 %s", name, s.HTTP, typ)
		}
	}
}

func TestLoadMCPServersInterpolation(t *testing.T) {
	ws, home := filepath.Join(t.TempDir(), "my-proj"), t.TempDir()
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMCP(t, ws, `{"mcpServers":{"s":{"command":"${userHome}${pathSeparator}bin${/}tool","args":["--base","${workspaceFolderBasename}","${unknown}"],
	  "env":{"TOKEN":"${env:MY_TOKEN}"}}}}`)
	l := LoadMCPServers(ws, home, envMap(map[string]string{"MY_TOKEN": "s3cr3t-token-value"}))
	if len(l.Warnings) != 0 {
		t.Fatalf("警告：%q", l.Warnings)
	}
	s := l.Servers["s"].Stdio
	sep := string(filepath.Separator)
	if s.Command != home+sep+"bin"+sep+"tool" {
		t.Errorf("command = %s", s.Command)
	}
	if s.Args[1] != "my-proj" || s.Args[2] != "${unknown}" {
		t.Errorf("args = %q（不认识的变量应原样保留）", s.Args)
	}
	if s.Env["TOKEN"] != "s3cr3t-token-value" {
		t.Errorf("env = %v", s.Env)
	}
}

func TestLoadMCPServersURLInterpolation(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "my-proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMCP(t, ws, `{"mcpServers":{"web":{"url":"https://${env:MCP_HOST}/mcp?ws=${workspaceFolderBasename}"}}}`)
	l := LoadMCPServers(ws, "", envMap(map[string]string{"MCP_HOST": "mcp.example.test"}))
	if len(l.Warnings) != 0 || l.Servers["web"].HTTP == nil {
		t.Fatalf("应保留 web：%v %q", l.Names(), l.Warnings)
	}
	if got, want := l.Servers["web"].HTTP.URL, "https://mcp.example.test/mcp?ws=my-proj"; got != want {
		t.Errorf("url = %q，想要 %q（url 里的变量也要展开）", got, want)
	}
}

func TestLoadMCPServersHeaderInterpolation(t *testing.T) {
	// 远程服务器最常见的凭据就是请求头里的 ${env:TOKEN}：不展开，桥拿到的就是字面量，服务器只会回 401。
	ws := filepath.Join(t.TempDir(), "my-proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMCP(t, ws, `{"mcpServers":{"web":{"url":"https://x.test/mcp","headers":{"Authorization":"Bearer ${env:MCP_TOKEN}","X-Project":"${workspaceFolderBasename}","X-Plain":"1"}}}}`)
	l := LoadMCPServers(ws, "", envMap(map[string]string{"MCP_TOKEN": "tok-0123456789abcdef"}))
	if len(l.Warnings) != 0 || l.Servers["web"].HTTP == nil {
		t.Fatalf("应保留 web：%v %q", l.Names(), l.Warnings)
	}
	h := l.Servers["web"].HTTP.Headers
	if h["Authorization"] != "Bearer tok-0123456789abcdef" || h["X-Project"] != "my-proj" || h["X-Plain"] != "1" {
		t.Errorf("headers = %v（请求头里的变量也要展开）", h)
	}
	// 展开后的凭据要登记进脱敏名单（它是展开出来的，原文件里并没有这串字符）。
	if joined := strings.Join(l.Secrets(), "|"); !strings.Contains(joined, "tok-0123456789abcdef") {
		t.Errorf("展开后的令牌应登记为需要遮盖的内容：%q", l.Secrets())
	}
}

func TestLoadMCPServersCommandEmptyAfterExpansionIsSkipped(t *testing.T) {
	// ${userHome} 在没有主目录时展开成空串：command 看着不是空的、展开后却是空的，不能带着空命令交给桥。
	ws := t.TempDir()
	writeMCP(t, ws, `{"mcpServers":{"gone":{"command":"${userHome}"},"ok":{"command":"fine"}}}`)
	l := LoadMCPServers(ws, "", envMap(nil))
	if len(l.Servers) != 1 || l.Servers["ok"].Stdio == nil {
		t.Fatalf("只有 ok 应保留：%v", l.Names())
	}
	if joined := strings.Join(l.Warnings, "\n"); !strings.Contains(joined, `"gone"`) || !strings.Contains(joined, "展开后是空的") {
		t.Errorf("警告里应点名 gone 并说明展开后是空的：%q", l.Warnings)
	}
}

func TestLoadMCPServersWithoutHomeNeverReadsARelativeUserFile(t *testing.T) {
	// home 为空时「用户级」路径会退化成相对路径 .cursor/mcp.json（落在当前目录里）：绝不能把它当用户配置读。
	cwd := t.TempDir()
	writeMCP(t, cwd, `{"mcpServers":{"stray":{"command":"should-not-load"}}}`)
	t.Chdir(cwd)
	l := LoadMCPServers(t.TempDir(), "", envMap(nil))
	if len(l.Servers) != 0 || len(l.Sources) != 0 || len(l.Warnings) != 0 {
		t.Errorf("没有主目录时不该读任何用户级配置：servers=%v sources=%v warnings=%q", l.Names(), l.Sources, l.Warnings)
	}
}

func TestLoadMCPServersMissingEnvSkipsEntryAndNamesOnlyTheVariable(t *testing.T) {
	ws := t.TempDir()
	writeMCP(t, ws, `{"mcpServers":{
	  "needs-env":{"url":"https://x.test/mcp","headers":{"Authorization":"Bearer ${env:NOT_SET_ANYWHERE}"}},
	  "needs-env-arg":{"command":"c","args":["${env:ALSO_MISSING}"]},
	  "needs-env-cmd":{"command":"${env:CMD_MISSING}"},
	  "ok":{"command":"fine"}}}`)
	l := LoadMCPServers(ws, "", envMap(map[string]string{"UNRELATED": "do-not-leak-this-value"}))
	if len(l.Servers) != 1 || l.Servers["ok"].Stdio == nil {
		t.Fatalf("只有 ok 应保留：%v", l.Names())
	}
	joined := strings.Join(l.Warnings, "\n")
	for _, name := range []string{"needs-env", "needs-env-arg", "needs-env-cmd", "NOT_SET_ANYWHERE", "ALSO_MISSING", "CMD_MISSING"} {
		if !strings.Contains(joined, name) {
			t.Errorf("警告里应点名 %s：\n%s", name, joined)
		}
	}
	if strings.Contains(joined, "do-not-leak-this-value") || strings.Contains(joined, "Bearer") {
		t.Errorf("警告里不能有任何值：\n%s", joined)
	}
}

func TestLoadMCPServersInvalidEntriesSkipped(t *testing.T) {
	ws := t.TempDir()
	writeMCP(t, ws, `{"mcpServers":{
	  "both":{"command":"c","url":"https://x.test"},
	  "neither":{"args":["a"]},
	  "bad-type":{"url":"https://x.test","type":"websocket"},
	  "not-object":"just a string",
	  "blank-cmd":{"command":"  "},
	  "good":{"command":"ok"}}}`)
	l := LoadMCPServers(ws, "", envMap(nil))
	if len(l.Servers) != 1 || l.Servers["good"].Stdio == nil {
		t.Errorf("只有 good 应保留：%v", l.Names())
	}
	if len(l.Warnings) != 5 {
		t.Errorf("应有 5 条警告，得到 %d：%q", len(l.Warnings), l.Warnings)
	}
	for _, name := range []string{"both", "neither", "bad-type", "not-object", "blank-cmd"} {
		if !strings.Contains(strings.Join(l.Warnings, "\n"), `"`+name+`"`) {
			t.Errorf("警告里应点名 %s", name)
		}
	}
}

func TestLoadMCPServersFileProblems(t *testing.T) {
	// 文件不存在：不算警告。
	if l := LoadMCPServers(t.TempDir(), t.TempDir(), envMap(nil)); len(l.Warnings) != 0 || len(l.Servers) != 0 || len(l.Sources) != 0 {
		t.Errorf("没有文件：%+v", l)
	}
	// 坏 JSON：警告，另一份不受影响。
	ws, home := t.TempDir(), t.TempDir()
	writeMCP(t, ws, `{not json`)
	writeMCP(t, home, `{"mcpServers":{"u":{"command":"x"}}}`)
	l := LoadMCPServers(ws, home, envMap(nil))
	if len(l.Warnings) != 1 || !strings.Contains(l.Warnings[0], "项目级 mcp.json 不是合法 JSON") || l.Servers["u"].Stdio == nil {
		t.Errorf("坏 JSON：%+v", l)
	}
	// mcp.json 是目录：警告。
	ws2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws2, ".cursor", "mcp.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if l := LoadMCPServers(ws2, "", envMap(nil)); len(l.Warnings) != 1 || !strings.Contains(l.Warnings[0], "读不了项目级 mcp.json") {
		t.Errorf("目录：%+v", l.Warnings)
	}
	// 超过 1 MiB：警告。
	ws3 := t.TempDir()
	writeMCP(t, ws3, `{"mcpServers":{"x":{"command":"`+strings.Repeat("a", 1<<20)+`"}}}`)
	if l := LoadMCPServers(ws3, "", envMap(nil)); len(l.Warnings) != 1 || len(l.Servers) != 0 {
		t.Errorf("超大文件：%d 条警告", len(l.Warnings))
	}
	// home 为空：不去读 <工作目录>/.cursor 之外的东西。
	ws4 := t.TempDir()
	writeMCP(t, ws4, `{"mcpServers":{"p":{"command":"x"}}}`)
	if l := LoadMCPServers(ws4, "", envMap(nil)); len(l.Servers) != 1 {
		t.Errorf("home 为空时只读项目级：%v", l.Names())
	}
}

func TestMCPLoadSecrets(t *testing.T) {
	l := MCPLoad{Servers: map[string]MCPServer{
		"a": {HTTP: &MCPHTTP{URL: "https://x", Headers: map[string]string{"Authorization": "Bearer abcdefgh12345678", "X-Trace": "plain-but-long-value", "X-Api-Key": "short",
			"Cookie": "sid=0123456789abcdefcookie"}}},
		"b": {Stdio: &MCPStdio{Command: "c", Env: map[string]string{"GITHUB_TOKEN": "ghp_0123456789abcdef", "LEVEL": "debug-level-long"}}},
	}}
	got := strings.Join(l.Secrets(), "|")
	for _, want := range []string{"Bearer abcdefgh12345678", "abcdefgh12345678", "ghp_0123456789abcdef", "sid=0123456789abcdefcookie"} {
		if !strings.Contains(got, want) {
			t.Errorf("应登记 %q：%s", want, got)
		}
	}
	for _, not := range []string{"plain-but-long-value", "short", "debug-level-long"} {
		if strings.Contains(got, not) {
			t.Errorf("不该登记 %q（键名不像凭据或值太短）：%s", not, got)
		}
	}
	r := NewRedactor(l.Secrets()...)
	if out := r.String("auth=Bearer abcdefgh12345678 tok=ghp_0123456789abcdef"); strings.Contains(out, "abcdefgh") || strings.Contains(out, "ghp_") {
		t.Errorf("登记后应抹掉：%s", out)
	}
}

func TestMCPLoadSecretsFromURLs(t *testing.T) {
	// RelayMesh 自己的 MCP 地址就是 ?token=… 的形状，而这些地址会被原样交给桥：桥的日志与错误信息里可能带出它，必须能被遮盖。
	cases := []struct {
		name   string
		url    string
		secret []string // 必须登记
		not    []string // 不能登记
	}{
		{"token 查询参数", "https://hub.example.test/mcp?token=rm-0123456789abcdef&ws=short", []string{"rm-0123456789abcdef"}, []string{"ws=short", "short"}},
		{"名字像凭据的参数（apikey）", "https://x.test/mcp?apikey=abc-12345678&mode=fast-mode-long", []string{"abc-12345678"}, []string{"fast-mode-long"}},
		{"名字看不出来但长得像令牌", "https://x.test/mcp?t=AbCdEf0123456789XyZ", []string{"AbCdEf0123456789XyZ"}, nil},
		{"长值里有斜杠不当令牌（像路径）", "https://x.test/mcp?path=/home/someone/a-long-project-dir", nil, []string{"/home/someone/a-long-project-dir"}},
		{"长值里有空格不当令牌", "https://x.test/mcp?q=hello%20world%20this%20is%20long%20text", nil, []string{"hello world this is long text"}},
		{"user:password@", "https://alice:pa55w0rd-long@x.test/mcp", []string{"pa55w0rd-long"}, nil},
		{"令牌当用户名用", "https://tok_0123456789abcdef@x.test/mcp", []string{"tok_0123456789abcdef"}, nil},
		{"百分号编码的令牌两种写法都登记", "https://x.test/mcp?token=a%2Bb%2Fc-0123456789", []string{"a%2Bb%2Fc-0123456789", "a+b/c-0123456789"}, nil},
		{"值解码失败时按原文判断长度", "https://x.test/mcp?t=%zz0123456789abcdefg", []string{"%zz0123456789abcdefg"}, nil},
		{"参数名本身是百分号编码的（to%6Ben = token）", "https://x.test/mcp?to%6Ben=abc-12345678", []string{"abc-12345678"}, nil},
		{"没有查询参数", "https://x.test/mcp", nil, []string{"x.test", "https://x.test/mcp"}},
		{"地址解析不了也不 panic", "http://[::1", nil, nil},
	}
	for _, c := range cases {
		l := MCPLoad{Servers: map[string]MCPServer{"s": {HTTP: &MCPHTTP{URL: c.url}}}}
		got := l.Secrets()
		set := map[string]bool{}
		for _, s := range got {
			set[s] = true
		}
		for _, want := range c.secret {
			if !set[want] {
				t.Errorf("%s：应登记 %q，实际 %q", c.name, want, got)
			}
		}
		for _, not := range c.not {
			if set[not] {
				t.Errorf("%s：不该登记 %q，实际 %q", c.name, not, got)
			}
		}
	}
	// 登记之后，桥的日志里带出整个地址时令牌被遮盖，地址的其余部分原样保留。
	l := MCPLoad{Servers: map[string]MCPServer{"s": {HTTP: &MCPHTTP{URL: "https://hub.example.test/mcp?token=rm-0123456789abcdef"}}}}
	out := NewRedactor(l.Secrets()...).String("connect failed: https://hub.example.test/mcp?token=rm-0123456789abcdef: 401")
	if strings.Contains(out, "rm-0123456789abcdef") || !strings.Contains(out, "https://hub.example.test/mcp?token=") {
		t.Errorf("遮盖后应只抹掉令牌本身：%s", out)
	}
}
