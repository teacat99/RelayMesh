package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 退出（热更新 / 重启）的第一步是排空 MCP 挂起的反馈等待（#307）：挂着的 interactive_feedback 要带着重启回执返回，
// 而不是等到 http.Server.Shutdown 的期限一到被连接断开顶掉。这里走完整的 HTTP 入口（Engine → /mcp），验证 Shutdown 接上了排空。
func TestShutdownDrainsHeldMCPWaitsWithARestartReceipt(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(&config.Config{}, st, nil)

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"interactive_feedback","arguments":` +
		`{"workflow_id":"wf-shutdown-drain","project_directory":"/test","summary":"等用户回复（排空测试）"}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		srv.Engine().ServeHTTP(rec, req)
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for srv.MCPServer().HeldWaits() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("interactive_feedback 没有挂起成等待")
		}
		time.Sleep(5 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	srv.Shutdown(ctx)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown 之后挂起的请求仍没有返回（默认要挂 120 秒）")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("排空应在几十毫秒内完成，整个 Shutdown 实际用了 %v", d)
	}

	out := rec.Body.String()
	for _, want := range []string{"=== 等待回执 ===", "【服务更新】", "AwaitShell({ block_until_ms: 20000 })", "wf-shutdown-drain"} {
		if !strings.Contains(out, want) {
			t.Fatalf("响应里应有 %q，实际：%s", want, out)
		}
	}
	if !srv.MCPServer().Draining() {
		t.Fatal("Shutdown 之后应处于排空状态")
	}
	if n := srv.MCPServer().HeldWaits(); n != 0 {
		t.Fatalf("不该还有挂着的等待，实际 %d", n)
	}
}
