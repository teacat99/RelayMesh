package sdkbridge

import (
	"runtime"
	"sort"
	"strings"
)

// 传给桥的环境是最小白名单（方案 §13.4 第 5 条），不是垫片环境的全量复制：桥会执行模型要求的 shell 命令，
// 垫片环境里的其他变量（别的服务的令牌、云凭据……）没有理由交给它。

// envAllowExact 是按名字放行的变量（比较时转大写，所以小写的 http_proxy 也放行）。
var envAllowExact = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "LANG": true, "TZ": true, "TMPDIR": true, "TERM": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "NODE_EXTRA_CA_CERTS": true, "REQUESTS_CA_BUNDLE": true, "CURL_CA_BUNDLE": true,
	"XDG_RUNTIME_DIR": true, "XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true, "XDG_DATA_HOME": true,
}

// envAllowWindows 是 Windows 上进程正常工作需要的变量。
var envAllowWindows = map[string]bool{
	"SYSTEMROOT": true, "COMSPEC": true, "PATHEXT": true, "USERPROFILE": true, "APPDATA": true, "LOCALAPPDATA": true,
	"TEMP": true, "TMP": true, "WINDIR": true, "PROGRAMDATA": true, "PROGRAMFILES": true, "HOMEDRIVE": true, "HOMEPATH": true,
}

// envNeverPass 是即使被 RELAYMESH_SDK_PASS_ENV 点名也不会原样透传的变量：Key 由我们自己决定放不放，桥的配置由我们自己定。
func envNeverPass(upper string) bool {
	return upper == "CURSOR_API_KEY" || upper == "CURSOR_SDK_CLIENT_LANGUAGE" || strings.HasPrefix(upper, "CURSOR_SDK_BRIDGE_") ||
		strings.HasPrefix(upper, "CURSOR_SDK_STORE_") || strings.HasPrefix(upper, "CURSOR_SDK_TOOL_") || upper == "CURSOR_SDK_LOCAL_STORE"
}

// ParsePassEnv 解析 RELAYMESH_SDK_PASS_ENV（逗号分隔的变量名）。
func ParsePassEnv(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// BuildBridgeEnv 从 base（通常是 os.Environ()）里挑出要交给桥的变量，再补上：
// CURSOR_SDK_CLIENT_LANGUAGE=go（让 Cursor 能归因流量）、keyInEnv 为真时的 CURSOR_API_KEY。
// pass 里点名的变量也会带上（除 envNeverPass 里的）。结果按名字排序，便于测试与比较。
func BuildBridgeEnv(base []string, apiKey string, keyInEnv bool, pass []string) []string {
	passSet := map[string]bool{}
	for _, n := range pass {
		passSet[strings.ToUpper(n)] = true
	}
	win := runtime.GOOS == "windows"
	var out []string
	for _, kv := range base {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		up := strings.ToUpper(name)
		if envNeverPass(up) {
			continue
		}
		switch {
		case envAllowExact[up], strings.HasPrefix(up, "LC_"), win && envAllowWindows[up], passSet[up]:
			out = append(out, kv)
		}
	}
	out = append(out, "CURSOR_SDK_CLIENT_LANGUAGE=go")
	if keyInEnv && apiKey != "" {
		out = append(out, "CURSOR_API_KEY="+apiKey)
	}
	sort.Strings(out)
	return out
}

// SetEnv 返回 env 的拷贝，其中 name 的值被设成 value：原有的同名项（Windows 上不分大小写）全部去掉，再补上一项，结果仍按名字排序。
func SetEnv(env []string, name, value string) []string {
	win := runtime.GOOS == "windows"
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && (k == name || (win && strings.EqualFold(k, name))) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, name+"="+value)
	sort.Strings(out)
	return out
}
