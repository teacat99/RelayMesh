package fakebridge

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// 假桥的请求日志只是给测试看的，绝不能成为使用者真实凭据的落点：e2e 里垫片曾经读到真实的 ~/.cursor/mcp.json，
// 里面 RelayMesh 自己的 MCP 地址是 ?token=… 的形状，被原样写进了日志。

func TestRedactBodyHidesEverySecretShape(t *testing.T) {
	in := map[string]any{
		"options": map[string]any{
			"apiKey": "key-0123456789",
			"mcpServers": map[string]any{
				"hub": map[string]any{"http": map[string]any{
					"url":     "https://alice:pw-SECRET@hub.example.test:8443/mcp/v1?token=rm-SECRET&x=1#frag-SECRET",
					"headers": map[string]any{"Authorization": "Bearer hdr-SECRET"},
				}},
				"files": map[string]any{"stdio": map[string]any{
					"command": "npx", "args": []any{"-y", "@x/files"}, "env": map[string]any{"GITHUB_TOKEN": "env-SECRET"},
				}},
			},
		},
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // 不做 HTML 转义，免得 <redacted …> 变成 \u003c
	enc.SetEscapeHTML(false)
	if err := enc.Encode(redactBody(in)); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, leak := range []string{"key-0123456789", "alice", "pw-SECRET", "rm-SECRET", "frag-SECRET", "hdr-SECRET", "env-SECRET", "x=1"} {
		if strings.Contains(got, leak) {
			t.Errorf("日志里不该出现 %q：%s", leak, got)
		}
	}
	for _, keep := range []string{"<set len=14>", "https://<redacted>@hub.example.test:8443/mcp/v1?<redacted len=", "#<redacted len=", "<redacted len=17>", "<redacted len=10>", `"command":"npx"`, "@x/files"} {
		if !strings.Contains(got, keep) {
			t.Errorf("日志里应保留 %q：%s", keep, got)
		}
	}
	// 入参不被改动（调用方还要用它回应请求）。
	if !strings.Contains(in["options"].(map[string]any)["mcpServers"].(map[string]any)["hub"].(map[string]any)["http"].(map[string]any)["url"].(string), "rm-SECRET") {
		t.Error("redactBody 不能改动传入的请求体")
	}
}

func TestRedactURLShapes(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://example.test/mcp", "https://example.test/mcp"},
		{"https://example.test/a%20b/c", "https://example.test/a%20b/c"},
		{"http://127.0.0.1:9", "http://127.0.0.1:9"},
		{"https://example.test/mcp?token=abc", "https://example.test/mcp?<redacted len=9>"},
		{"https://tok@example.test/mcp", "https://<redacted>@example.test/mcp"},
		{"https://example.test/mcp#section", "https://example.test/mcp#<redacted len=7>"},
		{"http://[::1", "<unparsable url len=11>"},
	}
	for _, c := range cases {
		if got := redactURL(c.in); got != c.want {
			t.Errorf("redactURL(%q) = %q，想要 %q", c.in, got, c.want)
		}
	}
}
