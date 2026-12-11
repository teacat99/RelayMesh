package front

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIsMCPPath(t *testing.T) {
	yes := []string{"/mcp", "/mcp/", "/mcp/tok", "/mcp/token/abc", "/mcp/c/xyz"}
	no := []string{"/", "/mcpx", "/api/mcp", "/mcp-info", "", "/MCP"}
	for _, p := range yes {
		if !isMCPPath(p) {
			t.Errorf("%q 应判为 MCP 路径", p)
		}
	}
	for _, p := range no {
		if isMCPPath(p) {
			t.Errorf("%q 不应判为 MCP 路径", p)
		}
	}
}

func TestParseRPC(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantOK    bool
		wantBatch bool
		wantN     int
	}{
		{"单个请求", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, false, 1},
		{"前导空白", "  \n{\"id\":\"a\",\"method\":\"x\"}", true, false, 1},
		{"批量", `[{"id":1,"method":"a"},{"method":"b"}]`, true, true, 2},
		{"空体", ``, false, false, 0},
		{"只有空白", "  \n ", false, false, 0},
		{"不是 JSON", `hello`, false, false, 0},
		{"空数组", `[]`, false, true, 0},
		{"损坏的数组", `[{"id":1`, false, true, 0},
	}
	for _, c := range cases {
		msgs, batch, ok := parseRPC([]byte(c.body))
		if ok != c.wantOK || (ok && (batch != c.wantBatch || len(msgs) != c.wantN)) {
			t.Errorf("%s: ok=%v batch=%v n=%d，期望 ok=%v batch=%v n=%d", c.name, ok, batch, len(msgs), c.wantOK, c.wantBatch, c.wantN)
		}
	}
}

func TestEnvelopeIsRequest(t *testing.T) {
	msgs, _, _ := parseRPC([]byte(`[{"id":1,"method":"a"},{"method":"n"},{"id":2,"result":{}},{"id":null,"method":"z"}]`))
	want := []bool{true, false, false, true}
	for i, m := range msgs {
		if m.isRequest() != want[i] {
			t.Errorf("第 %d 条 isRequest=%v 期望 %v", i, m.isRequest(), want[i])
		}
	}
}

func TestBuildRPCReceiptsShapes(t *testing.T) {
	msgs, batch, _ := parseRPC([]byte(`{"jsonrpc":"2.0","id":42,"method":"tools/call"}`))
	data, ok := buildRPCReceipts(msgs, batch, "升级中，约 9 秒后再试（本次调用未执行）")
	if !ok {
		t.Fatal("应生成回执")
	}
	var got struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Result  struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.JSONRPC != "2.0" || got.ID != 42 || !got.Result.IsError || len(got.Result.Content) != 1 ||
		got.Result.Content[0].Type != "text" || !strings.Contains(got.Result.Content[0].Text, "约 9 秒后再试") {
		t.Errorf("tools/call 回执形状不对: %s", data)
	}

	// 全是通知：没有回执
	msgs, batch, _ = parseRPC([]byte(`[{"method":"a"},{"method":"b"}]`))
	if _, ok := buildRPCReceipts(msgs, batch, "x"); ok {
		t.Errorf("全是通知时不应生成回执")
	}
}

func TestUpgradingTextMentionsSecondsAndNotExecuted(t *testing.T) {
	s := upgradingText(12)
	for _, sub := range []string{"升级中", "12 秒后再试", "本次调用未执行"} {
		if !strings.Contains(s, sub) {
			t.Errorf("回执正文缺少 %q: %s", sub, s)
		}
	}
	if strings.Contains(interruptedText(), "未执行") && !strings.Contains(interruptedText(), "可能已执行") {
		t.Errorf("被掐断的回执不能声称未执行")
	}
}
