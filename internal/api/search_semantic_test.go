package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 假密钥：一眼能认出来，测试里反复检查它不出现在任何响应、日志、审计与数据库里。
const semCanary = "sk-CANARY-0123456789abcdefXYZ"

// semFake 是一个假的嵌入服务（OpenAI 兼容）：记录收到的请求，按请求里的 dimensions 回向量。
type semFake struct {
	*httptest.Server
	hits atomic.Int64

	mu     sync.Mutex
	auth   string
	ua     string
	path   string
	body   map[string]any
	status int // 非 0：用这个状态码应答，并把 Authorization 头原样回显在错误信息里（考验打码）
}

func newSemFake(t *testing.T) *semFake {
	t.Helper()
	f := &semFake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.auth, f.ua, f.path, f.body = r.Header.Get("Authorization"), r.Header.Get("User-Agent"), r.URL.Path, body
		status := f.status
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "Incorrect API key provided: " + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")}})
			return
		}
		dims := 1024
		if d, ok := body["dimensions"].(float64); ok {
			dims = int(d)
		}
		inputs, _ := body["input"].([]any)
		data := make([]map[string]any, 0, len(inputs))
		for i := range inputs {
			vec := make([]float32, dims)
			for j := range vec {
				vec[j] = 0.01 * float32(i+j%5+1)
			}
			data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": vec})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list", "model": "fake-model", "data": data,
			"usage": map[string]any{"prompt_tokens": 5, "total_tokens": 5},
		})
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *semFake) setStatus(code int) {
	f.mu.Lock()
	f.status = code
	f.mu.Unlock()
}

func (f *semFake) last() (auth, ua, path string, body map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.auth, f.ua, f.path, f.body
}

// semEnv 是一台真实装配的 Hub（文件库 + 登录保护），语义检索服务的测试间隔调短。
type semEnv struct {
	t   *testing.T
	srv *Server
	st  *store.Store
	dir string
	tok string
}

func newSemEnv(t *testing.T) *semEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(filepath.Join(dir, "relaymesh.db"))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	cfg := &config.Config{
		ProjectID: "sem-proj", WebUsername: "admin", WebPassword: wiredPassword,
		JWTSecret: wiredJWTSecret, MCPToken: wiredMCPToken, Version: "9.9.9-test",
	}
	srv := NewServer(cfg, st, nil)
	// 不调用 srv.Start()：语义检索 2a 没有任何后台协程，也用不着别的。
	srv.handler.semantic = embedding.NewService(embedding.Options{
		Persistence: st, DataDir: st.DataDir(), UserAgent: "RelayMesh/test", TestInterval: 300 * time.Millisecond,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
		_ = st.Close()
	})
	return &semEnv{t: t, srv: srv, st: st, dir: dir, tok: wiredLogin(t, srv)}
}

func (e *semEnv) call(method, path string, body any) wiredResp {
	return wiredCall(e.srv, method, path, body, "Authorization", "Bearer "+e.tok)
}

// rawCall 发送原样的请求体（用来构造不合法的 JSON）。
func (e *semEnv) rawCall(method, path, body string) wiredResp {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.tok)
	w := httptest.NewRecorder()
	e.srv.Engine().ServeHTTP(w, req)
	res := wiredResp{Code: w.Code, Raw: w.Body.String()}
	_ = json.Unmarshal(w.Body.Bytes(), &res.Body)
	return res
}

func (e *semEnv) masterKeyPath() string { return filepath.Join(e.dir, "master.key") }

func (e *semEnv) pointAt(f *semFake) {
	e.t.Helper()
	res := e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{
		"base_url": f.URL + "/v1", "allow_private": true, "dimensions": 16, "model": "fake-model",
	})
	if res.Code != http.StatusOK {
		e.t.Fatalf("把服务地址指向假服务失败: %d %s", res.Code, res.Raw)
	}
}

func (e *semEnv) setKey(key string) wiredResp {
	e.t.Helper()
	res := e.call(http.MethodPut, "/api/v1/search/semantic/key", map[string]any{"api_key": key})
	if res.Code != http.StatusOK {
		e.t.Fatalf("保存密钥失败: %d %s", res.Code, res.Raw)
	}
	return res
}

func sub(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

// 语义检索的所有路由都在登录保护之后：匿名 401、MCP 令牌 403（与其余管理接口一致）。
func TestSemanticAPIRoutesRequireWebLogin(t *testing.T) {
	e := newSemEnv(t)
	count := 0
	for _, r := range e.srv.Engine().Routes() {
		if !strings.HasPrefix(r.Path, "/api/v1/search/semantic") {
			continue
		}
		count++
		if res := wiredCall(e.srv, r.Method, r.Path, nil); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名访问 %s %s 应 401，得到 %d", r.Method, r.Path, res.Code)
		}
		if res := wiredCall(e.srv, r.Method, r.Path, nil, "Authorization", "Bearer "+wiredMCPToken); res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
			t.Errorf("MCP 令牌访问 %s %s 应 403 mcp_token_forbidden，得到 %d %s", r.Method, r.Path, res.Code, res.Raw)
		}
	}
	if count != 16 { // 2a：配置 / 密钥（设置与清除）/ 测试 / 用量 = 6；2b：状态 / 开关 / 范围 / 暂停 / 继续 / 立即检查 / 重建 / 清除向量 / 查询 = 9；#276：未完整嵌入的条目明细 = 1
		t.Fatalf("语义检索应有 16 条路由，实际 %d", count)
	}
	if res := e.call(http.MethodGet, "/api/v1/search/semantic", nil); res.Code != http.StatusOK {
		t.Fatalf("登录后应可读取: %d %s", res.Code, res.Raw)
	}
}

func TestSemanticAPIDefaultsAndPartialUpdate(t *testing.T) {
	fake := newSemFake(t)
	e := newSemEnv(t)

	res := e.call(http.MethodGet, "/api/v1/search/semantic", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", res.Code, res.Raw)
	}
	want := embedding.DefaultConfig()
	if sub(res.Body, "config", "base_url") != want.BaseURL || sub(res.Body, "config", "model") != want.Model ||
		sub(res.Body, "config", "dimensions") != float64(want.Dimensions) || sub(res.Body, "config", "daily_token_cap") != float64(want.DailyTokenCap) ||
		sub(res.Body, "config", "allow_private") != false || sub(res.Body, "guard", "mode") != "strict" {
		t.Fatalf("默认配置不对: %s", res.Raw)
	}
	if sub(res.Body, "key", "state") != "none" || sub(res.Body, "key", "has_key") != false || sub(res.Body, "key", "vault_available") != true {
		t.Fatalf("默认应没有密钥、保管库可用: %s", res.Raw)
	}
	if sub(res.Body, "usage", "cap") != float64(want.DailyTokenCap) || sub(res.Body, "usage", "remaining") != float64(want.DailyTokenCap) {
		t.Fatalf("用量概况不对: %s", res.Raw)
	}
	if sub(res.Body, "defaults", "model") != want.Model || sub(res.Body, "limits", "max_batch_size") != float64(embedding.MaxBatchSize) {
		t.Fatalf("应带上默认值与取值范围: %s", res.Raw)
	}
	// 只读设置页不会创建主密钥文件（S1/K1），也不会外呼。
	if _, err := os.Stat(e.masterKeyPath()); !os.IsNotExist(err) {
		t.Fatalf("没保存过密钥就不该有主密钥文件: %v", err)
	}

	// 部分更新：没给的字段保持原值。
	res = e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"model": " text-embedding-v4 ", "dimensions": 512})
	if res.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", res.Code, res.Raw)
	}
	if sub(res.Body, "config", "model") != "text-embedding-v4" || sub(res.Body, "config", "dimensions") != float64(512) || sub(res.Body, "config", "batch_size") != float64(want.BatchSize) {
		t.Fatalf("部分更新结果不对: %s", res.Raw)
	}
	res = e.call(http.MethodGet, "/api/v1/search/semantic", nil)
	if sub(res.Body, "config", "model") != "text-embedding-v4" {
		t.Fatalf("应已持久化: %s", res.Raw)
	}

	// 取值不合法：400、信息可读、已保存的不变。
	bad := []struct {
		name string
		body map[string]any
		want string
	}{
		{"只许 https", map[string]any{"base_url": "http://example.com/v1"}, "https"},
		{"别的协议", map[string]any{"base_url": "ftp://example.com/v1"}, "https://"},
		{"带 /embeddings", map[string]any{"base_url": "https://example.com/v1/embeddings"}, "/embeddings"},
		{"带用户信息", map[string]any{"base_url": "https://u:pw@example.com/v1"}, "用户名或密码"},
		{"带查询串", map[string]any{"base_url": "https://example.com/v1?k=1"}, "查询串"},
		{"回环字面量", map[string]any{"base_url": "https://127.0.0.1/v1"}, "本机"},
		{"内网字面量", map[string]any{"base_url": "https://10.1.2.3/v1"}, "内网"},
		{"云元数据地址", map[string]any{"base_url": "https://169.254.169.254/v1"}, "保留"},
		{"localhost", map[string]any{"base_url": "https://localhost/v1"}, "本机"},
		{"模型为空", map[string]any{"model": ""}, "模型名不能为空"},
		{"模型含非法字符", map[string]any{"model": "bad model!"}, "模型名只能含"},
		{"维度太小", map[string]any{"dimensions": 7}, "向量维度"},
		{"批大小为零", map[string]any{"batch_size": 0}, "批大小"},
		{"批大小太大", map[string]any{"batch_size": 26}, "批大小"},
		{"超时太短", map[string]any{"timeout_seconds": 1}, "超时"},
		{"每日上限太小", map[string]any{"daily_token_cap": 5}, "每日 token 上限"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			res := e.call(http.MethodPut, "/api/v1/search/semantic", tc.body)
			if res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), tc.want) {
				t.Fatalf("应 400 且含 %q: %d %s", tc.want, res.Code, res.Raw)
			}
		})
	}
	res = e.call(http.MethodGet, "/api/v1/search/semantic", nil)
	if sub(res.Body, "config", "model") != "text-embedding-v4" || sub(res.Body, "config", "base_url") != want.BaseURL {
		t.Fatalf("被拒绝的更新不得改动已保存的配置: %s", res.Raw)
	}

	// 请求体的形状：严格。
	shape := []struct {
		name string
		body string
		want string
		code int
	}{
		{"密钥不能随配置提交", `{"api_key":"sk-SHOULDNOTECHO-0123456789"}`, "PUT /api/v1/search/semantic/key", 400},
		{"别名也算密钥", `{"token":"abc"}`, "PUT /api/v1/search/semantic/key", 400},
		{"未知字段", `{"nope":1}`, "不认识的字段", 400},
		{"类型不对", `{"dimensions":"512"}`, "类型不对", 400},
		{"不是 JSON", `not json`, "不是有效的 JSON", 400},
		{"多余的内容", `{"model":"a"}{"model":"b"}`, "多余", 400},
		{"空请求体", ``, "请求体应是", 400},
		{"过大", `{"model":"` + strings.Repeat("a", 40<<10) + `"}`, "过大", 413},
	}
	for _, tc := range shape {
		t.Run(tc.name, func(t *testing.T) {
			res := e.rawCall(http.MethodPut, "/api/v1/search/semantic", tc.body)
			if res.Code != tc.code || !strings.Contains(res.str("error"), tc.want) {
				t.Fatalf("应 %d 且含 %q: %d %s", tc.code, tc.want, res.Code, res.Raw)
			}
			if strings.Contains(res.Raw, "SHOULDNOTECHO") {
				t.Fatalf("错误信息不得回显请求里的取值: %s", res.Raw)
			}
		})
	}

	// 打开「允许 http 与内网地址」后，指向本地假服务的 http 地址才合法，防护模式随之变为 relaxed。
	res = e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"allow_private": true, "base_url": fake.URL + "/v1"})
	if res.Code != http.StatusOK || sub(res.Body, "guard", "mode") != "relaxed" || sub(res.Body, "config", "allow_private") != true {
		t.Fatalf("打开 allow_private: %d %s", res.Code, res.Raw)
	}
	if fake.hits.Load() != 0 {
		t.Fatalf("改配置不得外呼: %d", fake.hits.Load())
	}
}

// 相似度下限与单价（#273 / Q152）：默认值与取值范围随 GET 一起给界面；保存后原样回显；不合法的 400 且不改动已保存的；
// 价格只是展示用的数字，不动额度；审计只记字段名。
func TestSemanticAPIMinScoreAndPriceSettings(t *testing.T) {
	logs := captureLogs(t)
	e := newSemEnv(t)

	res := e.call(http.MethodGet, "/api/v1/search/semantic", nil)
	if res.Code != http.StatusOK || sub(res.Body, "config", "min_score") != 0.5 || sub(res.Body, "config", "price_per_million") != float64(0) || sub(res.Body, "config", "price_currency") != "" {
		t.Fatalf("默认应是下限 0.50、没有单价: %d %s", res.Code, res.Raw)
	}
	if sub(res.Body, "defaults", "min_score") != 0.5 || sub(res.Body, "limits", "min_min_score") != 0.2 || sub(res.Body, "limits", "max_min_score") != 0.9 ||
		sub(res.Body, "limits", "max_price_per_million") != embedding.MaxPricePerMillion || sub(res.Body, "limits", "max_currency_len") != float64(embedding.MaxCurrencyLen) {
		t.Fatalf("GET 应带上默认值与新字段的取值范围: %s", res.Raw)
	}

	// 设置下限与单价：原样回显、已持久化；其余字段不变；额度不受影响
	res = e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"min_score": 0.6, "price_per_million": 0.5, "price_currency": " ¥ "})
	if res.Code != http.StatusOK || sub(res.Body, "config", "min_score") != 0.6 || sub(res.Body, "config", "price_per_million") != 0.5 || sub(res.Body, "config", "price_currency") != "¥" ||
		sub(res.Body, "config", "model") != embedding.DefaultModel || sub(res.Body, "usage", "cap") != float64(embedding.DefaultDailyTokenCap) {
		t.Fatalf("保存结果不对: %d %s", res.Code, res.Raw)
	}
	if g := e.call(http.MethodGet, "/api/v1/search/semantic", nil); sub(g.Body, "config", "min_score") != 0.6 || sub(g.Body, "config", "price_currency") != "¥" {
		t.Fatalf("应已持久化: %s", g.Raw)
	}
	// 只改别的字段：新字段保持原值
	if r := e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"batch_size": 7}); sub(r.Body, "config", "min_score") != 0.6 || sub(r.Body, "config", "price_per_million") != 0.5 {
		t.Fatalf("部分更新不该动新字段: %s", r.Raw)
	}
	// 清掉单价（0）与币种：回到「不估算」
	if r := e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"price_per_million": 0, "price_currency": ""}); r.Code != http.StatusOK || sub(r.Body, "config", "price_per_million") != float64(0) {
		t.Fatalf("清掉单价: %d %s", r.Code, r.Raw)
	}

	bad := []struct {
		name string
		body map[string]any
		want string
	}{
		{"下限太低", map[string]any{"min_score": 0.1}, "相似度下限"},
		{"下限太高", map[string]any{"min_score": 0.95}, "相似度下限"},
		{"下限为负", map[string]any{"min_score": -1}, "相似度下限"},
		{"单价为负", map[string]any{"price_per_million": -1, "price_currency": "¥"}, "单价"},
		{"单价太大", map[string]any{"price_per_million": 2000000, "price_currency": "¥"}, "单价"},
		{"有单价没币种", map[string]any{"price_per_million": 1}, "币种"},
		{"币种太长", map[string]any{"price_per_million": 1, "price_currency": "ABCDEFGHI"}, "币种标记最多"},
		{"币种带空格", map[string]any{"price_per_million": 1, "price_currency": "A B"}, "空白"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			r := e.call(http.MethodPut, "/api/v1/search/semantic", tc.body)
			if r.Code != http.StatusBadRequest || !strings.Contains(r.str("error"), tc.want) {
				t.Fatalf("应 400 且含 %q: %d %s", tc.want, r.Code, r.Raw)
			}
		})
	}
	if g := e.call(http.MethodGet, "/api/v1/search/semantic", nil); sub(g.Body, "config", "min_score") != 0.6 || sub(g.Body, "config", "price_per_million") != float64(0) {
		t.Fatalf("被拒绝的更新不得改动已保存的配置: %s", g.Raw)
	}
	// 类型不对：不回显取值
	if r := e.rawCall(http.MethodPut, "/api/v1/search/semantic", `{"min_score":"0.6"}`); r.Code != http.StatusBadRequest || !strings.Contains(r.str("error"), "类型不对") {
		t.Fatalf("字符串形式的下限应被拒绝: %d %s", r.Code, r.Raw)
	}

	// 审计只记字段名
	events, _ := e.st.ListAuditEvents(context.Background(), store.AuditFilter{Action: "search.semantic_config"})
	var names []string
	for _, ev := range events {
		var d struct {
			Changed []string `json:"changed"`
		}
		_ = json.Unmarshal([]byte(ev.Detail), &d)
		names = append(names, strings.Join(d.Changed, "+"))
		if strings.Contains(ev.Detail, "0.6") || strings.Contains(ev.Detail, "¥") {
			t.Fatalf("审计里不该有取值: %s", ev.Detail)
		}
	}
	// 三次真正改动：先设下限与单价币种、再改批大小、最后清掉单价与币种（审计列表是新的在前，这里不依赖顺序）
	sort.Strings(names)
	if got := strings.Join(names, "|"); got != "batch_size|min_score+price_per_million+price_currency|price_per_million+price_currency" {
		t.Fatalf("审计应按字段名记录新字段: %v", names)
	}
	if strings.Contains(logs.String(), "¥") {
		t.Fatalf("日志里不该有币种取值:\n%s", logs.String())
	}
}

// 密钥只写不读：保存 / 替换 / 清除的全过程里，明文不出现在任何响应、日志、审计里，库里只有密文。
func TestSemanticAPIKeyLifecycleNeverLeaks(t *testing.T) {
	logs := captureLogs(t)
	e := newSemEnv(t)
	ctx := context.Background()

	// 不合法的密钥：400，不创建主密钥文件，也不回显。
	badKeys := []struct {
		name string
		body string
		want string
		code int
	}{
		{"没有 api_key 字段", `{}`, "api_key", 400},
		{"类型不对", `{"api_key":123}`, "类型不对", 400},
		{"太短", `{"api_key":"short"}`, "太短", 400},
		{"含空白", `{"api_key":"has space inside the key 123"}`, "空白", 400},
		{"含中文", `{"api_key":"中文中文中文中文中文"}`, "不可见字符", 400},
		{"多余字段", `{"api_key":"sk-ECHOCHECK-0123456789","extra":1}`, "不认识的字段", 400},
		{"过大", `{"api_key":"` + strings.Repeat("a", 5000) + `"}`, "过大", 413},
		{"不是 JSON", `sk-ECHOCHECK-0123456789`, "不是有效的 JSON", 400},
	}
	for _, tc := range badKeys {
		res := e.rawCall(http.MethodPut, "/api/v1/search/semantic/key", tc.body)
		if res.Code != tc.code || !strings.Contains(res.str("error"), tc.want) {
			t.Errorf("%s：应 %d 且含 %q，得到 %d %s", tc.name, tc.code, tc.want, res.Code, res.Raw)
		}
		if strings.Contains(res.Raw, "ECHOCHECK") || strings.Contains(res.Raw, "has space") {
			t.Errorf("%s：错误响应回显了请求取值: %s", tc.name, res.Raw)
		}
	}
	if _, err := os.Stat(e.masterKeyPath()); !os.IsNotExist(err) {
		t.Fatalf("所有密钥都被拒绝，不该创建主密钥文件: %v", err)
	}
	if res := e.call(http.MethodGet, "/api/v1/search/semantic", nil); sub(res.Body, "key", "has_key") != false {
		t.Fatalf("被拒绝的密钥不得留下痕迹: %s", res.Raw)
	}

	// 保存。
	res := e.setKey("  " + semCanary + "  ") // 两端空白会被去掉
	if sub(res.Body, "key", "state") != "ok" || sub(res.Body, "key", "has_key") != true || sub(res.Body, "key", "last4") != "fXYZ" ||
		sub(res.Body, "key", "bound_host") != "dashscope.aliyuncs.com:443" {
		t.Fatalf("保存后的状态不对: %s", res.Raw)
	}
	if strings.Contains(res.Raw, "CANARY") {
		t.Fatalf("保存响应泄露了密钥: %s", res.Raw)
	}
	fi, err := os.Stat(e.masterKeyPath())
	if err != nil {
		t.Fatalf("保存密钥后应创建主密钥文件: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("主密钥文件权限应为 0600: %v", fi.Mode().Perm())
	}

	// 之后读到的每一处都不含明文：设置页、用量、全局设置、审计列表、审计 CSV。
	for _, p := range []string{"/api/v1/search/semantic", "/api/v1/search/semantic/usage", "/api/v1/settings", "/api/v1/audit", "/api/v1/audit/export.csv", "/api/v1/search/status"} {
		r := e.call(http.MethodGet, p, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", p, r.Code)
		}
		if strings.Contains(r.Raw, "CANARY") {
			t.Fatalf("GET %s 泄露了密钥: %s", p, r.Raw)
		}
	}

	// 库里只有密文，且与明文无关。
	cred, ok, err := e.st.GetEmbeddingCredential(ctx)
	if err != nil || !ok || !strings.HasPrefix(cred.Sealed, "v1:") || strings.Contains(cred.Sealed, "CANARY") || cred.Last4 != "fXYZ" {
		t.Fatalf("库里的凭据不对: %+v %v %v", cred, ok, err)
	}

	// 替换：末四位跟着变；清除：回到没有密钥。
	res = e.setKey("sk-REPLACED-9876543210-ABCD")
	if sub(res.Body, "key", "last4") != "ABCD" {
		t.Fatalf("替换后末四位应更新: %s", res.Raw)
	}
	res = e.call(http.MethodDelete, "/api/v1/search/semantic/key", nil)
	if res.Code != http.StatusOK || sub(res.Body, "key", "state") != "none" || sub(res.Body, "key", "has_key") != false {
		t.Fatalf("清除后应没有密钥: %d %s", res.Code, res.Raw)
	}
	if _, ok, _ := e.st.GetEmbeddingCredential(ctx); ok {
		t.Fatal("清除后库里不应再有凭据")
	}

	// 审计：记了「谁在什么时候保存 / 清除了密钥」，但不含任何密钥内容。
	events, err := e.st.ListAuditEvents(ctx, store.AuditFilter{Action: "search."})
	if err != nil {
		t.Fatal(err)
	}
	ops := map[string]int{}
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		if strings.Contains(string(raw), "CANARY") || strings.Contains(string(raw), "REPLACED") {
			t.Fatalf("审计里出现了密钥: %s", raw)
		}
		if ev.Action != "search.semantic_key" || ev.ActorKind != "human" {
			t.Errorf("意外的审计事件: %+v", ev)
		}
		var d map[string]any
		_ = json.Unmarshal([]byte(ev.Detail), &d)
		ops[d["op"].(string)]++
	}
	if ops["set"] != 2 || ops["clear"] != 1 {
		t.Fatalf("应有 2 次保存与 1 次清除的审计: %v", ops)
	}

	if out := logs.String(); strings.Contains(out, "CANARY") || strings.Contains(out, "REPLACED") || strings.Contains(out, "ECHOCHECK") {
		t.Fatalf("日志里出现了密钥或请求取值:\n%s", out)
	}
	if !strings.Contains(logs.String(), "API Key 已保存") || !strings.Contains(logs.String(), "API Key 已清除") {
		t.Fatalf("应有保存 / 清除的日志（不含取值）:\n%s", logs.String())
	}
}

func TestSemanticAPITestConnection(t *testing.T) {
	logs := captureLogs(t)
	fake := newSemFake(t)
	e := newSemEnv(t)
	e.pointAt(fake)

	// 没有密钥：不外呼，给出明确的提示。
	res := e.call(http.MethodPost, "/api/v1/search/semantic/test", nil)
	if res.Code != http.StatusOK || sub(res.Body, "result", "ok") != false || sub(res.Body, "result", "kind") != "no_key" {
		t.Fatalf("没有密钥时应提示先保存: %d %s", res.Code, res.Raw)
	}
	if fake.hits.Load() != 0 {
		t.Fatalf("没有密钥不得外呼: %d", fake.hits.Load())
	}

	// 除「测试连接」之外的操作都不外呼。
	e.setKey(semCanary)
	e.call(http.MethodGet, "/api/v1/search/semantic", nil)
	e.call(http.MethodGet, "/api/v1/search/semantic/usage", nil)
	e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"batch_size": 5})
	if fake.hits.Load() != 0 {
		t.Fatalf("保存配置 / 密钥与读取用量都不得外呼: %d", fake.hits.Load())
	}

	// 测试：只发一句固定英文，带上密钥与约定的头。（没有外呼的测试——如上面的「没有密钥」——不占用节流。）
	res = e.call(http.MethodPost, "/api/v1/search/semantic/test", nil)
	if res.Code != http.StatusOK || sub(res.Body, "result", "ok") != true || sub(res.Body, "result", "kind") != "ok" {
		t.Fatalf("测试应成功: %d %s", res.Code, res.Raw)
	}
	if fake.hits.Load() != 1 {
		t.Fatalf("应只外呼一次: %d", fake.hits.Load())
	}
	auth, ua, path, body := fake.last()
	if auth != "Bearer "+semCanary || ua != "RelayMesh/test" || path != "/v1/embeddings" {
		t.Fatalf("请求头 / 路径不对: %q %q %q", auth, ua, path)
	}
	inputs, _ := body["input"].([]any)
	if len(inputs) != 1 || inputs[0] != embedding.TestSentence || body["model"] != "fake-model" || body["dimensions"] != float64(16) {
		t.Fatalf("测试只应发出固定的一句英文: %v", body)
	}
	if sub(res.Body, "result", "dimensions") != float64(16) || sub(res.Body, "result", "tokens") != float64(5) {
		t.Fatalf("结果应带上实际维度与 token: %s", res.Raw)
	}
	if strings.Contains(res.Raw, "CANARY") {
		t.Fatalf("测试响应泄露了密钥: %s", res.Raw)
	}
	if sub(res.Body, "usage", "today", "requests") != float64(1) || sub(res.Body, "usage", "today", "tokens") != float64(5) {
		t.Fatalf("测试应计入今日用量: %s", res.Raw)
	}

	// 太频繁：429（测试会真的外呼，不能被当成放大器）。
	if res = e.call(http.MethodPost, "/api/v1/search/semantic/test", nil); res.Code != http.StatusTooManyRequests {
		t.Fatalf("紧接着再测应 429: %d %s", res.Code, res.Raw)
	}
	if fake.hits.Load() != 1 {
		t.Fatalf("被节流的测试不得外呼: %d", fake.hits.Load())
	}
	time.Sleep(350 * time.Millisecond)

	// 草稿：叠加在已保存的配置上试一次，不保存。
	res = e.call(http.MethodPost, "/api/v1/search/semantic/test", map[string]any{"draft": map[string]any{"model": "draft-model"}})
	if res.Code != http.StatusOK || sub(res.Body, "result", "ok") != true {
		t.Fatalf("草稿测试: %d %s", res.Code, res.Raw)
	}
	if _, _, _, b := fake.last(); b["model"] != "draft-model" {
		t.Fatalf("应用草稿里的模型试发: %v", b)
	}
	if g := e.call(http.MethodGet, "/api/v1/search/semantic", nil); sub(g.Body, "config", "model") != "fake-model" {
		t.Fatalf("草稿不得被保存: %s", g.Raw)
	}
	time.Sleep(350 * time.Millisecond)

	// 草稿不合法 / 想夹带密钥：400，不外呼。
	hits := fake.hits.Load()
	for _, tc := range []struct{ body, want string }{
		{`{"draft":{"dimensions":1}}`, "向量维度"},
		{`{"draft":{"api_key":"sk-SHOULDNOTECHO-0123456789"}}`, "PUT /api/v1/search/semantic/key"},
		{`{"draft":{"base_url":"ftp://x"}}`, "https://"},
		{`{"nope":1}`, "不认识的字段"},
	} {
		r := e.rawCall(http.MethodPost, "/api/v1/search/semantic/test", tc.body)
		if r.Code != http.StatusBadRequest || !strings.Contains(r.str("error"), tc.want) || strings.Contains(r.Raw, "SHOULDNOTECHO") {
			t.Errorf("%s：应 400 且含 %q: %d %s", tc.body, tc.want, r.Code, r.Raw)
		}
	}
	if fake.hits.Load() != hits {
		t.Fatalf("草稿不合法不得外呼")
	}

	// 服务拒绝了这把密钥（并且把它回显在错误信息里）：接口仍是 200，result 里说明原因，密钥已被打码；失败也计入用量。
	fake.setStatus(http.StatusUnauthorized)
	res = e.call(http.MethodPost, "/api/v1/search/semantic/test", nil)
	if res.Code != http.StatusOK || sub(res.Body, "result", "ok") != false || sub(res.Body, "result", "kind") != "auth" || sub(res.Body, "result", "http_status") != float64(401) {
		t.Fatalf("鉴权失败的结果不对: %d %s", res.Code, res.Raw)
	}
	if strings.Contains(res.Raw, "CANARY") {
		t.Fatalf("失败信息泄露了密钥: %s", res.Raw)
	}
	if sub(res.Body, "usage", "today", "errors") != float64(1) {
		t.Fatalf("失败应计入错误数: %s", res.Raw)
	}

	// 审计：记了点击测试的事实与结果，没有密钥与服务返回的文字。
	events, _ := e.st.ListAuditEvents(context.Background(), store.AuditFilter{Action: "search.semantic_test"})
	if len(events) != 4 { // 无密钥 + 成功 + 草稿成功 + 鉴权失败（400 与 429 不记）
		t.Fatalf("应有 4 条测试审计，实际 %d", len(events))
	}
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		if strings.Contains(string(raw), "CANARY") || strings.Contains(string(raw), "Incorrect API key") {
			t.Fatalf("审计里出现了密钥或服务返回的文字: %s", raw)
		}
	}
	if out := logs.String(); strings.Contains(out, "CANARY") {
		t.Fatalf("日志里出现了密钥:\n%s", out)
	}
}

// 密钥绑定到保存时的服务主机：改了服务地址之后，旧密钥不会被发给新地址，测试也不会外呼。
func TestSemanticAPIKeyIsBoundToItsHost(t *testing.T) {
	a, b := newSemFake(t), newSemFake(t)
	e := newSemEnv(t)
	e.pointAt(a)
	e.setKey(semCanary)

	// 改到另一台服务：状态变为 host_mismatch，旧主机的信息仍在，界面据此提示「重新粘贴」。
	if res := e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"base_url": b.URL + "/v1"}); res.Code != http.StatusOK || sub(res.Body, "key", "state") != "host_mismatch" {
		t.Fatalf("换了主机应提示密钥不再适用: %d %s", res.Code, res.Raw)
	}
	res := e.call(http.MethodPost, "/api/v1/search/semantic/test", nil)
	if res.Code != http.StatusOK || sub(res.Body, "result", "kind") != "host_mismatch" || sub(res.Body, "result", "ok") != false {
		t.Fatalf("主机变了应拒绝测试: %d %s", res.Code, res.Raw)
	}
	// 不改已保存的配置、只在草稿里指向别处试一下：同样不会把密钥发过去（防「改地址 + 点测试」把密钥送给别人）。
	e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{"base_url": a.URL + "/v1"})
	res = e.call(http.MethodPost, "/api/v1/search/semantic/test", map[string]any{"draft": map[string]any{"base_url": b.URL + "/v1"}})
	if sub(res.Body, "result", "kind") != "host_mismatch" {
		t.Fatalf("草稿指向别的主机也应拒绝: %s", res.Raw)
	}
	if a.hits.Load() != 0 || b.hits.Load() != 0 {
		t.Fatalf("密钥不得被发给任何主机: a=%d b=%d", a.hits.Load(), b.hits.Load())
	}
	// 改回原主机：密钥重新可用，测试成功，只有 a 收到了请求。
	res = e.call(http.MethodPost, "/api/v1/search/semantic/test", nil)
	if sub(res.Body, "result", "ok") != true || a.hits.Load() != 1 || b.hits.Load() != 0 {
		t.Fatalf("改回原主机应可用: %s a=%d b=%d", res.Raw, a.hits.Load(), b.hits.Load())
	}
}

func TestSemanticAPIUsage(t *testing.T) {
	fake := newSemFake(t)
	e := newSemEnv(t)
	e.pointAt(fake)
	e.setKey(semCanary)

	if res := e.call(http.MethodGet, "/api/v1/search/semantic/usage", nil); res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Raw)
	} else if days, _ := res.Body["days"].([]any); days == nil || len(days) != 0 {
		t.Fatalf("没有用量时应返回空数组而不是 null: %s", res.Raw)
	}
	e.call(http.MethodPost, "/api/v1/search/semantic/test", nil)
	res := e.call(http.MethodGet, "/api/v1/search/semantic/usage?days=7", nil)
	days, _ := res.Body["days"].([]any)
	if len(days) != 1 || sub(map[string]any{"d": days[0]}, "d", "requests") != float64(1) || sub(map[string]any{"d": days[0]}, "d", "tokens") != float64(5) {
		t.Fatalf("应有今天一条记录: %s", res.Raw)
	}
	for _, q := range []string{"days=0", "days=401", "days=abc", "days=-3"} {
		if r := e.call(http.MethodGet, "/api/v1/search/semantic/usage?"+q, nil); r.Code != http.StatusBadRequest {
			t.Errorf("%s 应 400: %d %s", q, r.Code, r.Raw)
		}
	}
	// 设置页的概况里也有累计。
	g := e.call(http.MethodGet, "/api/v1/search/semantic", nil)
	if sub(g.Body, "usage", "totals", "requests") != float64(1) || sub(g.Body, "usage", "remaining") != float64(embedding.DefaultDailyTokenCap-5) {
		t.Fatalf("概况里的累计与剩余额度不对: %s", g.Raw)
	}
}

// 改配置也会写审计，但只记字段名与服务主机，不记取值（地址路径里可能带网关令牌）。
func TestSemanticAPIConfigAuditHasNoValues(t *testing.T) {
	logs := captureLogs(t)
	e := newSemEnv(t)
	res := e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{
		"base_url": "https://gateway.example.com/GATEWAYTOKEN123/v1", "model": "m-1", "batch_size": 5,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Raw)
	}
	// 什么都没改：不记审计。
	e.call(http.MethodPut, "/api/v1/search/semantic", map[string]any{})
	events, _ := e.st.ListAuditEvents(context.Background(), store.AuditFilter{Action: "search.semantic_config"})
	if len(events) != 1 {
		t.Fatalf("应只有一条配置审计: %d", len(events))
	}
	ev := events[0]
	if ev.Target != "gateway.example.com:443" || ev.ScopeKind != "search" || ev.ActorKind != "human" {
		t.Fatalf("审计事件不对: %+v", ev)
	}
	raw, _ := json.Marshal(ev)
	if strings.Contains(string(raw), "GATEWAYTOKEN123") || strings.Contains(string(raw), "m-1") {
		t.Fatalf("审计里不应有取值: %s", raw)
	}
	var d struct {
		Changed []string `json:"changed"`
		Host    string   `json:"host"`
	}
	_ = json.Unmarshal([]byte(ev.Detail), &d)
	if strings.Join(d.Changed, ",") != "base_url,model,batch_size" || d.Host != "gateway.example.com:443" {
		t.Fatalf("detail 应是字段名与主机: %s", ev.Detail)
	}
	if strings.Contains(logs.String(), "GATEWAYTOKEN123") {
		t.Fatalf("日志里不应有服务地址的路径:\n%s", logs.String())
	}
}

// 没有数据目录（内存库）时保管库不可用：保存密钥被明确拒绝（409），其余功能照常。
func TestSemanticAPIVaultUnavailableWithoutDataDir(t *testing.T) {
	if store.FileDBHarness {
		t.Skip("这个用例要的就是「内存库没有数据目录」，rmfiledb 模式下前提不成立")
	}
	srv := newWiredServer(t, nil) // :memory: 库
	tok := wiredLogin(t, srv)
	hdr := []string{"Authorization", "Bearer " + tok}
	res := wiredCall(srv, http.MethodGet, "/api/v1/search/semantic", nil, hdr...)
	if res.Code != http.StatusOK || sub(res.Body, "key", "vault_available") != false {
		t.Fatalf("应如实告知保管库不可用: %d %s", res.Code, res.Raw)
	}
	res = wiredCall(srv, http.MethodPut, "/api/v1/search/semantic/key", map[string]any{"api_key": semCanary}, hdr...)
	if res.Code != http.StatusConflict || !strings.Contains(res.str("error"), "持久数据目录") {
		t.Fatalf("应 409 并说明原因: %d %s", res.Code, res.Raw)
	}
	if strings.Contains(res.Raw, "CANARY") {
		t.Fatalf("泄露了密钥: %s", res.Raw)
	}
	if res = wiredCall(srv, http.MethodPut, "/api/v1/search/semantic", map[string]any{"batch_size": 3}, hdr...); res.Code != http.StatusOK {
		t.Fatalf("改配置不依赖保管库: %d %s", res.Code, res.Raw)
	}
}
