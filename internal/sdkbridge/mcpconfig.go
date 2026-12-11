package sdkbridge

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// MCP 配置转换（方案 §13.4 第 2 条）：垫片自己读工作区与用户的 .cursor/mcp.json，转成 SDK 的内联 mcpServers，
// 每次 CreateAgent / ResumeAgent 都传。好处：不靠 settingSources，所以规则、skills、hook、项目里的子 Agent 文件都不会被加载，行为可预测。
//
// 约定（与 Cursor 的 mcp.json 一致）：
//   - {"mcpServers": {"<名字>": {...}}}，项目级覆盖用户级的同名项；
//   - 带 command 的是 stdio（args / env / cwd 可选），带 url 的是 http 或 sse（headers 可选；type 写明 sse 或 URL 以 /sse 结尾按 sse）；
//   - 值里可以引用 ${env:NAME}、${workspaceFolder}、${workspaceFolderBasename}、${userHome}、${pathSeparator}（也写作 ${/}）；
//   - 无效项（两种都有、都没有、引用了不存在的环境变量）跳过，并在返回的警告里点名——只写名字，不写值。

// MCPStdio 是 stdio 型 MCP 服务器。
type MCPStdio struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
}

// MCPHTTP 是 http / sse 型 MCP 服务器。Type 是枚举名（proto3 JSON 写法）。
type MCPHTTP struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// MCPServer 是 McpServerConfig（oneof：stdio 或 http）。
type MCPServer struct {
	Stdio *MCPStdio `json:"stdio,omitempty"`
	HTTP  *MCPHTTP  `json:"http,omitempty"`
}

const (
	httpTransportHTTP = "HTTP_MCP_TRANSPORT_TYPE_HTTP"
	httpTransportSSE  = "HTTP_MCP_TRANSPORT_TYPE_SSE"
)

// MCPLoad 是加载结果。
type MCPLoad struct {
	Servers  map[string]MCPServer
	Warnings []string // 被跳过的项与读不了的文件（不含任何值）
	Sources  []string // 实际读到的文件
}

// Names 返回服务器名字（排序），日志用。
func (l MCPLoad) Names() []string {
	out := make([]string, 0, len(l.Servers))
	for n := range l.Servers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// LoadMCPServers 读 <home>/.cursor/mcp.json 与 <workspace>/.cursor/mcp.json 并合并（项目覆盖用户）。
// getenv 为 nil 时用 os.Getenv。文件不存在不算警告；文件存在但读不了 / 不是合法 JSON 算警告。
func LoadMCPServers(workspace, home string, getenv func(string) string) MCPLoad {
	if getenv == nil {
		getenv = os.Getenv
	}
	res := MCPLoad{Servers: map[string]MCPServer{}}
	vars := interpolation{workspace: workspace, home: home, getenv: getenv}
	for _, src := range []struct{ label, path string }{
		{"用户", filepath.Join(home, ".cursor", "mcp.json")},
		{"项目", filepath.Join(workspace, ".cursor", "mcp.json")},
	} {
		if home == "" && src.label == "用户" {
			continue
		}
		data, err := readSmallFile(src.path, 1<<20)
		if err != nil {
			if !os.IsNotExist(err) {
				res.Warnings = append(res.Warnings, fmt.Sprintf("读不了%s级 mcp.json（%s）：%v", src.label, src.path, errorKind(err)))
			}
			continue
		}
		res.Sources = append(res.Sources, src.path)
		servers, warns := parseMCPConfig(data, src.label, vars)
		res.Warnings = append(res.Warnings, warns...)
		for name, s := range servers {
			res.Servers[name] = s // 项目级后读，覆盖同名的用户级
		}
	}
	return res
}

func errorKind(err error) string {
	switch {
	case os.IsPermission(err):
		return "没有权限"
	default:
		return "读取失败"
	}
}

func readSmallFile(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("不是普通文件")
	}
	if st.Size() > max {
		return nil, fmt.Errorf("文件超过 %d 字节", max)
	}
	buf := make([]byte, st.Size())
	if _, err := io.ReadFull(f, buf); err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	return buf, nil
}

// sensitiveKeyRe 认「像凭据」的键名（header / env 的名字）。
var sensitiveKeyRe = regexp.MustCompile(`(?i)authorization|token|secret|password|passwd|api[-_]?key|cookie|credential`)

// Secrets 返回配置里像凭据的值（header / env 里键名带 token、key、secret、password、authorization 等的，长度够长的），
// 交给 Redactor 登记：这些值会随请求发给桥，但绝不能出现在垫片的输出里。Authorization 的 Bearer 前缀会剥掉再登记一份。
func (l MCPLoad) Secrets() []string {
	var out []string
	addValue := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) < minSecretLen {
			return
		}
		out = append(out, v)
		if i := strings.IndexByte(v, ' '); i > 0 {
			if rest := strings.TrimSpace(v[i+1:]); len(rest) >= minSecretLen {
				out = append(out, rest)
			}
		}
	}
	add := func(k, v string) {
		if sensitiveKeyRe.MatchString(k) {
			addValue(v)
		}
	}
	for _, s := range l.Servers {
		if s.Stdio != nil {
			for k, v := range s.Stdio.Env {
				add(k, v)
			}
		}
		if s.HTTP != nil {
			for k, v := range s.HTTP.Headers {
				add(k, v)
			}
			addURLSecrets(s.HTTP.URL, addValue)
		}
	}
	sort.Strings(out)
	return out
}

// opaqueQueryLen：地址查询参数里不短于这个长度、又不含空格与斜杠的值，不管参数叫什么都按「多半是令牌」处理。
const opaqueQueryLen = 16

// addURLSecrets 登记地址里的凭据：user:password@ 里的账号与密码（把令牌当用户名用的写法也有）、
// 名字像凭据的查询参数的值、名字看不出来但长得像令牌的值。每个值登记原文（地址里的写法）与解码后的写法。
// RelayMesh 自己的 MCP 地址就是 ?token=… 的形状，这些地址会被原样交给桥，桥的日志与错误信息里可能带出它。
func addURLSecrets(raw string, addValue func(v string)) {
	u, err := url.Parse(raw)
	if err != nil {
		return
	}
	both := func(rawVal string) {
		addValue(rawVal)
		if dec, err := url.QueryUnescape(rawVal); err == nil {
			addValue(dec)
		}
	}
	if u.User != nil {
		name, pass, hasPass := strings.Cut(u.User.String(), ":")
		both(name)
		if hasPass {
			both(pass)
		}
	}
	for _, kv := range strings.Split(u.RawQuery, "&") {
		k, v, _ := strings.Cut(kv, "=")
		if dk, err := url.QueryUnescape(k); err == nil {
			k = dk
		}
		dv, err := url.QueryUnescape(v)
		if err != nil {
			dv = v
		}
		if sensitiveKeyRe.MatchString(k) || (len(dv) >= opaqueQueryLen && !strings.ContainsAny(dv, " /\\")) {
			both(v)
		}
	}
}

type interpolation struct {
	workspace, home string
	getenv          func(string) string
}

var interpRe = regexp.MustCompile(`\$\{([^}]*)\}`)

// expand 展开值里的变量；遇到不存在 / 为空的环境变量，返回缺失的变量名（调用方据此跳过整项）。
func (v interpolation) expand(s string) (string, string) {
	missing := ""
	out := interpRe.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		switch {
		case strings.HasPrefix(name, "env:"):
			key := strings.TrimPrefix(name, "env:")
			val := v.getenv(key)
			if val == "" && missing == "" {
				missing = key
			}
			return val
		case name == "workspaceFolder":
			return v.workspace
		case name == "workspaceFolderBasename":
			return filepath.Base(v.workspace)
		case name == "userHome":
			return v.home
		case name == "pathSeparator" || name == "/":
			return string(filepath.Separator)
		}
		return m // 不认识的变量原样保留
	})
	return out, missing
}

type rawMCPEntry struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Cwd     string            `json:"cwd"`
	URL     string            `json:"url"`
	Type    string            `json:"type"`
	Headers map[string]string `json:"headers"`
}

func parseMCPConfig(data []byte, label string, vars interpolation) (map[string]MCPServer, []string) {
	var doc struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, []string{fmt.Sprintf("%s级 mcp.json 不是合法 JSON，已整个跳过", label)}
	}
	names := make([]string, 0, len(doc.Servers))
	for n := range doc.Servers {
		names = append(names, n)
	}
	sort.Strings(names)
	out := map[string]MCPServer{}
	var warns []string
	for _, name := range names {
		s, reason := convertMCPEntry(doc.Servers[name], vars)
		if reason != "" {
			warns = append(warns, fmt.Sprintf("%s级 MCP 服务器 %q 被跳过：%s", label, name, reason))
			continue
		}
		out[name] = s
	}
	return out, warns
}

// convertMCPEntry 转换一项；返回非空的 reason 表示跳过（reason 里只有变量名，没有值）。
func convertMCPEntry(raw json.RawMessage, vars interpolation) (MCPServer, string) {
	var e rawMCPEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		return MCPServer{}, "配置项的形状不对"
	}
	hasCmd, hasURL := strings.TrimSpace(e.Command) != "", strings.TrimSpace(e.URL) != ""
	switch {
	case hasCmd && hasURL:
		return MCPServer{}, "同时写了 command 与 url"
	case !hasCmd && !hasURL:
		return MCPServer{}, "既没有 command 也没有 url"
	}
	exp := func(s string) (string, string) { return vars.expand(s) }
	if hasCmd {
		st := &MCPStdio{}
		var miss string
		if st.Command, miss = exp(e.Command); miss != "" {
			return MCPServer{}, "引用了不存在的环境变量 " + miss
		}
		if strings.TrimSpace(st.Command) == "" {
			return MCPServer{}, "command 展开后是空的"
		}
		for _, a := range e.Args {
			v, miss := exp(a)
			if miss != "" {
				return MCPServer{}, "引用了不存在的环境变量 " + miss
			}
			st.Args = append(st.Args, v)
		}
		if len(e.Env) > 0 {
			st.Env = map[string]string{}
			for k, val := range e.Env {
				v, miss := exp(val)
				if miss != "" {
					return MCPServer{}, "引用了不存在的环境变量 " + miss
				}
				st.Env[k] = v
			}
		}
		if e.Cwd != "" {
			v, miss := exp(e.Cwd)
			if miss != "" {
				return MCPServer{}, "引用了不存在的环境变量 " + miss
			}
			st.Cwd = v
		}
		return MCPServer{Stdio: st}, ""
	}
	u, miss := exp(e.URL)
	if miss != "" {
		return MCPServer{}, "引用了不存在的环境变量 " + miss
	}
	h := &MCPHTTP{URL: u, Type: httpTransportHTTP}
	switch strings.ToLower(strings.TrimSpace(e.Type)) {
	case "sse":
		h.Type = httpTransportSSE
	case "", "http", "streamable-http", "streamablehttp":
		if strings.HasSuffix(strings.TrimRight(strings.SplitN(u, "?", 2)[0], "/"), "/sse") {
			h.Type = httpTransportSSE
		}
	default:
		return MCPServer{}, "不认识的 type（只支持 http / sse / stdio）"
	}
	if len(e.Headers) > 0 {
		h.Headers = map[string]string{}
		for k, val := range e.Headers {
			v, miss := exp(val)
			if miss != "" {
				return MCPServer{}, "引用了不存在的环境变量 " + miss
			}
			h.Headers[k] = v
		}
	}
	return MCPServer{HTTP: h}, ""
}
