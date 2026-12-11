package front

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// 「升级中」回执：按住的请求等满设置里的时长、上游仍没起来时，前置门替 Hub 回一句人话。
// 回执的写法按调用方分三类：MCP 的 JSON-RPC 调用（回一条带原 id 的结果，客户端不会把它当成断线）、
// 网页 / API（503 + Retry-After）、其它（WebSocket / SSE 握手等，503 纯文本）。

// isMCPPath 判断是不是 MCP 入口：/mcp、/mcp/、/mcp/<令牌>、/mcp/c/<令牌> 等。
func isMCPPath(p string) bool {
	return p == "/mcp" || strings.HasPrefix(p, "/mcp/")
}

// rpcEnvelope 只取回执需要的两个字段：id（原样回显）与 method（决定怎么回）。
type rpcEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
}

// isRequest：既有 id 又有 method 才是需要回应的请求；没有 id 的是通知，没有 method 的是客户端对服务端的应答，都不需要（也不该）回应。
func (e rpcEnvelope) isRequest() bool { return len(e.ID) > 0 && e.Method != "" }

// parseRPC 解析一个 JSON-RPC 报文：单个对象或批量数组。解析不了返回 ok=false。
func parseRPC(body []byte) (msgs []rpcEnvelope, batch bool, ok bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, false, false
	}
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &msgs); err != nil || len(msgs) == 0 {
			return nil, true, false
		}
		return msgs, true, true
	}
	var one rpcEnvelope
	if err := json.Unmarshal(trimmed, &one); err != nil {
		return nil, false, false
	}
	return []rpcEnvelope{one}, false, true
}

// upgradingText 是「升级中」回执的正文；secs 是建议多久后再试（秒）。
func upgradingText(secs int) string {
	return fmt.Sprintf("升级中，约 %d 秒后再试（本次调用未执行）。RelayMesh 正在升级重启，这不是出错，已提交的数据不受影响；请过几秒后重新发起同一个调用。", secs)
}

// interruptedText：连接已经接上、请求已经送出，却在升级切换时被掐断。这时 Hub 到底有没有执行不确定，不能说「未执行」。
func interruptedText() string {
	return "升级切换时连接被中断，本次调用可能已执行也可能没有。请先确认结果（例如读取最新状态），再决定是否重新发起。"
}

// rpcResult / rpcError 是回执的 JSON-RPC 外壳；ID 用 RawMessage 原样回显（数字、字符串、null 都不会被改写）。
type rpcResult struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type rpcErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcError struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   rpcErrorBody    `json:"error"`
}

// toolErrorResult 是 MCP 工具调用失败的标准结果形状：isError=true，正文放在 content 里，智能体读到的就是这句话。
type toolErrorResult struct {
	Content []toolText `json:"content"`
	IsError bool       `json:"isError"`
}

type toolText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// buildRPCReceipts 为一个报文里的每个「请求」生成回执；全是通知 / 应答时返回 nil（调用方回 202）。
// 回应方式：ping → 空结果（客户端的保活探测不能失败，否则会被判定为失联）；tools/call → isError 结果；其它方法 → JSON-RPC 错误。
func buildRPCReceipts(msgs []rpcEnvelope, batch bool, text string) ([]byte, bool) {
	var out []any
	for _, m := range msgs {
		if !m.isRequest() {
			continue
		}
		switch m.Method {
		case "ping":
			out = append(out, rpcResult{JSONRPC: "2.0", ID: m.ID, Result: struct{}{}})
		case "tools/call":
			out = append(out, rpcResult{JSONRPC: "2.0", ID: m.ID, Result: toolErrorResult{
				Content: []toolText{{Type: "text", Text: text}}, IsError: true,
			}})
		default:
			out = append(out, rpcError{JSONRPC: "2.0", ID: m.ID, Error: rpcErrorBody{Code: -32000, Message: text}})
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	var (
		data []byte
		err  error
	)
	if batch {
		data, err = json.Marshal(out)
	} else {
		data, err = json.Marshal(out[0])
	}
	if err != nil {
		return nil, false
	}
	return data, true
}

// writeMCPReceipt 回 MCP 调用的回执。body 是（缓存下来的）请求体，可能为 nil（太大没缓存 / 读失败）。
// status 是 JSON-RPC 回执自身的 HTTP 状态（200）；解析不了请求体时无法确定 id，退回 503 + id:null 的错误。
func writeMCPReceipt(w http.ResponseWriter, body []byte, text string, retrySecs int) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Retry-After", strconv.Itoa(retrySecs))

	msgs, batch, ok := parseRPC(body)
	if !ok {
		h.Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		data, _ := json.Marshal(rpcError{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: rpcErrorBody{Code: -32000, Message: text}})
		_, _ = w.Write(data)
		return
	}
	data, has := buildRPCReceipts(msgs, batch, text)
	if !has {
		// 全是通知 / 客户端应答：MCP 规定这类报文回 202、不带正文。
		w.WriteHeader(http.StatusAccepted)
		return
	}
	h.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// writeWebReceipt 回网页 / API / 其它请求的 503。浏览器直接打开页面时给一页会自动刷新的提示，API 与 fetch 拿 JSON。
func writeWebReceipt(w http.ResponseWriter, r *http.Request, text string, retrySecs int) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Retry-After", strconv.Itoa(retrySecs))

	accept := r.Header.Get("Accept")
	isUpgrade := r.Header.Get("Upgrade") != ""
	switch {
	case isUpgrade || strings.Contains(accept, "text/event-stream"):
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(text))
	case strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(accept, "application/json"):
		h.Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		data, _ := json.Marshal(map[string]any{
			"error":               "upgrading",
			"message":             text,
			"retry_after_seconds": retrySecs,
		})
		_, _ = w.Write(data)
	case strings.Contains(accept, "text/html"):
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		// 页面里只出现数字，不回显任何请求内容。
		fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">`+
			`<meta http-equiv="refresh" content="%d"><title>升级中</title></head>`+
			`<body style="font:16px/1.6 system-ui,sans-serif;max-width:32em;margin:20vh auto;padding:0 1em;color:#333">`+
			`<h1 style="font-size:1.3em">升级中</h1><p>RelayMesh 正在升级重启，约 %d 秒后会自动重试，数据不受影响。</p></body></html>`, retrySecs, retrySecs)
	default:
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(text))
	}
}
