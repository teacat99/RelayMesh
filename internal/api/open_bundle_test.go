package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

type bundleTestPart struct {
	S  int    `json:"s"`
	E  string `json:"e"`
	RA string `json:"ra"`
	B  string `json:"b"`
}

type bundleTestResp struct {
	V     int              `json:"v"`
	Parts []bundleTestPart `json:"parts"`
}

func bundleURL(wf string, reqs []bundleReq) string {
	raw, _ := json.Marshal(reqs)
	return "/api/v1/workflows/" + wf + "/open-bundle?q=" + url.QueryEscape(string(raw))
}

func getBundle(t *testing.T, srv *Server, wf string, reqs []bundleReq, headers ...string) (*httptest.ResponseRecorder, bundleTestResp) {
	t.Helper()
	w := rawGet(srv, bundleURL(wf, reqs), headers...)
	var out bundleTestResp
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("包的响应不是合法 JSON：%v\n%s", err, w.Body.String())
		}
	}
	return w, out
}

func allBundleNames() []string {
	names := make([]string, 0, len(bundleParts))
	for n := range bundleParts {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func decodeAny(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("不是合法 JSON：%v\n%s", err, string(raw))
	}
	return v
}

// 包里每一项的状态码 / ETag / 正文必须与单独请求逐项一致（语义不变量：合并只是打包，不改任何一项的内容）。
func TestOpenBundleMatchesIndividualRequests(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	const wf = "wf-bundle-eq"
	if _, err := srv.store.CreateFeedbackSession(context.Background(), store.CreateSessionInput{SessionID: "s-bundle-1", WorkflowID: wf, ProjectDirectory: "/tmp/bundle", Title: "t", Summary: "s"}); err != nil {
		t.Fatal(err)
	}

	names := allBundleNames()
	reqs := make([]bundleReq, 0, len(names)+1)
	for _, n := range names {
		reqs = append(reqs, bundleReq{P: n})
	}
	reqs = append(reqs, bundleReq{P: "work-updates?limit=5"}) // 查询串原样转给接口

	w, got := getBundle(t, srv, wf, reqs, auth...)
	if w.Code != http.StatusOK {
		t.Fatalf("合并请求应 200：%d %s", w.Code, w.Body.String())
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("包本身必须 no-store：%q", cc)
	}
	if got.V != 1 || len(got.Parts) != len(reqs) { // 协议版本是页面认的字面量，不跟着常量走
		t.Fatalf("版本或项数不对：v=%d parts=%d want %d", got.V, len(got.Parts), len(reqs))
	}
	ok200 := 0
	for i, r := range reqs {
		single := rawGet(srv, "/api/v1/workflows/"+wf+"/"+r.P, auth...)
		p := got.Parts[i]
		if p.S != single.Code {
			t.Fatalf("%s：状态码 包=%d 单独=%d", r.P, p.S, single.Code)
		}
		if p.E != single.Header().Get("ETag") {
			t.Fatalf("%s：ETag 包=%q 单独=%q", r.P, p.E, single.Header().Get("ETag"))
		}
		t.Logf("%-18s → %d etag=%v body=%dB", r.P, p.S, p.E != "", len(p.B))
		if single.Code != http.StatusOK {
			if len(p.B) != 0 {
				t.Fatalf("%s：非 200 的项不应带正文：%s", r.P, p.B)
			}
			continue
		}
		ok200++
		if !reflect.DeepEqual(decodeAny(t, []byte(p.B)), decodeAny(t, single.Body.Bytes())) {
			t.Fatalf("%s：正文与单独请求不一致\n包：%s\n单独：%s", r.P, p.B, single.Body.String())
		}
	}
	if ok200 < len(names)-2 {
		t.Fatalf("白名单里应当几乎都能 200（否则这个测试没有守住什么）：200 的只有 %d / %d", ok200, len(reqs))
	}
}

// 带 ETag 的项：页面手里的 ETag 与现在一致就回 304（没有正文），不一致回 200；与单独请求的条件请求语义相同。
func TestOpenBundleConditionalPerPart(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	const wf = "wf-bundle-etag"
	var etagged []string
	etags := map[string]string{}
	for _, n := range allBundleNames() {
		single := rawGet(srv, "/api/v1/workflows/"+wf+"/"+n, auth...)
		if single.Code == http.StatusOK && single.Header().Get("ETag") != "" {
			etagged = append(etagged, n)
			etags[n] = single.Header().Get("ETag")
		}
	}
	if len(etagged) < 4 {
		t.Fatalf("应有几项自带 ETag：%v", etagged)
	}
	var reqs []bundleReq
	for _, n := range etagged {
		reqs = append(reqs, bundleReq{P: n, E: etags[n]})
	}
	reqs = append(reqs, bundleReq{P: etagged[0], E: `W/"definitely-not-current"`})
	_, got := getBundle(t, srv, wf, reqs, auth...)
	for i, n := range etagged {
		p := got.Parts[i]
		if p.S != http.StatusNotModified || p.E != etags[n] || len(p.B) != 0 {
			t.Fatalf("%s：ETag 一致应 304、带回 ETag、没有正文：s=%d e=%q body=%d", n, p.S, p.E, len(p.B))
		}
	}
	last := got.Parts[len(reqs)-1]
	if last.S != http.StatusOK || len(last.B) == 0 || last.E != etags[etagged[0]] {
		t.Fatalf("ETag 不一致应 200 带正文：s=%d e=%q", last.S, last.E)
	}
}

// 认证边界：包与单独请求同一套鉴权。未登录 401；MCP 令牌 403（与管理面一致）；包里各项用的是外层请求的凭据。
func TestOpenBundleAuthBoundaries(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	reqs := []bundleReq{{P: "docs"}, {P: "checkpoints"}}
	if w, _ := getBundle(t, srv, "wf-auth", reqs); w.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401：%d %s", w.Code, w.Body.String())
	}
	if w, _ := getBundle(t, srv, "wf-auth", reqs, "Authorization", "Bearer not-a-token"); w.Code != http.StatusUnauthorized {
		t.Fatalf("坏令牌应 401：%d", w.Code)
	}
	if w, _ := getBundle(t, srv, "wf-auth", reqs, "Authorization", "Bearer "+wiredMCPToken); w.Code != http.StatusForbidden {
		t.Fatalf("MCP 令牌访问管理面应 403：%d %s", w.Code, w.Body.String())
	}
	if w, got := getBundle(t, srv, "wf-auth", reqs, "Authorization", "Bearer "+tok); w.Code != http.StatusOK || len(got.Parts) != 2 {
		t.Fatalf("登录后应 200：%d %s", w.Code, w.Body.String())
	}
}

// 不合法的请求整个 400：一项不合法就谁也不执行（不做「部分接受」）。
func TestOpenBundleRejectsBadRequests(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	base := "/api/v1/workflows/wf-bad/open-bundle"
	get := func(q string, headers ...string) *httptest.ResponseRecorder {
		return rawGet(srv, base+"?q="+url.QueryEscape(q), append(append([]string{}, auth...), headers...)...)
	}
	many := make([]bundleReq, bundleMaxParts+1)
	for i := range many {
		many[i] = bundleReq{P: "docs"}
	}
	manyRaw, _ := json.Marshal(many)
	longQuery := `[{"p":"docs?x=` + strings.Repeat("a", bundleMaxSubQuery+1-len("x=")) + `"}]` // 查询串恰好比上限多 1 字节
	longETag := `[{"p":"docs","e":"` + strings.Repeat("a", bundleMaxETag+1) + `"}]`
	hugeQ := `[{"p":"docs"}` + strings.Repeat(` `, bundleMaxQueryParam) + `]`
	cases := map[string]string{
		"缺 q":         "",
		"不是 JSON":     `not json`,
		"不是数组":        `{"p":"docs"}`,
		"空数组":         `[]`,
		"多余内容":        `[{"p":"docs"}] x`,
		"未知字段":        `[{"p":"docs","extra":1}]`,
		"项数超限":        string(manyRaw),
		"不在白名单":       `[{"p":"work-items"}]`,
		"会话整表":        `[{"p":"sessions"}]`,
		"终端接口":        `[{"p":"terminal"}]`,
		"嵌套包":         `[{"p":"open-bundle"}]`,
		"路径穿越":        `[{"p":"../../auth/status"}]`,
		"斜杠穿越":        `[{"p":"docs/../../x"}]`,
		"大小写变体":       `[{"p":"Docs"}]`,
		"带前导斜杠":       `[{"p":"/docs"}]`,
		"查询串带空格":      `[{"p":"docs?a=b c"}]`,
		"查询串带井号":      `[{"p":"docs?a=b#frag"}]`,
		"查询串带控制字符":    "[{\"p\":\"docs?a=\\u0001\"}]",
		"查询串带非 ASCII": `[{"p":"docs?a=中文"}]`,
		"查询串带 DEL":    "[{\"p\":\"docs?a=\\u007f\"}]",
		"查询串坏转义":      `[{"p":"docs?a=%zz"}]`,
		"查询串过长":       longQuery,
		"ETag 过长":     longETag,
		"ETag 带换行":    `[{"p":"docs","e":"a\nb"}]`,
		"q 过长":        hugeQ,
	}
	for name, q := range cases {
		w := get(q)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s：应 400，实际 %d %s", name, w.Code, w.Body.String())
		}
	}
	// 缺参数 q 时要给出明确的原因（而不是 JSON 解析的杂音）
	if w := get(""); !strings.Contains(w.Body.String(), "缺少参数 q") {
		t.Errorf("缺 q 的提示不对：%s", w.Body.String())
	}
	// 同一个请求里一项不合法，合法的那项也不能被执行：没有「部分成功」
	if w := get(`[{"p":"docs"},{"p":"nope"}]`); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), `"parts"`) {
		t.Errorf("一项不合法应整体 400 且不带 parts：%d %s", w.Code, w.Body.String())
	}
	// 子请求打的标记：带着它的请求不能再发包（防嵌套的第二道保险）
	if w := rawGet(srv, bundleURL("wf-bad", []bundleReq{{P: "docs"}}), append(append([]string{}, auth...), bundleChildHeader, "1")...); w.Code != http.StatusBadRequest {
		t.Errorf("子请求发包应 400：%d", w.Code)
	}
}

// 边界值恰好合法：上限本身可以通过（防止「上限」被悄悄收紧一格）。
func TestOpenBundleAcceptsLimitsExactly(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	reqs := make([]bundleReq, bundleMaxParts)
	for i := range reqs {
		reqs[i] = bundleReq{P: "docs"}
	}
	// 查询串恰好 bundleMaxSubQuery 字节、ETag 恰好 bundleMaxETag 字节
	reqs[0] = bundleReq{P: "docs?x=" + strings.Repeat("a", bundleMaxSubQuery-len("x=")), E: strings.Repeat("e", bundleMaxETag)}
	w, got := getBundle(t, srv, "wf-limits", reqs, auth...)
	if w.Code != http.StatusOK || len(got.Parts) != bundleMaxParts {
		t.Fatalf("恰好在上限上的请求应 200：%d %s", w.Code, w.Body.String())
	}
	for i, p := range got.Parts {
		if p.S != http.StatusOK {
			t.Fatalf("第 %d 项应 200：%+v", i, p)
		}
	}
}

// 失败隔离：包里一项失败不影响其他项；失败项只回状态码（页面自己再单独请求一次）。
func TestOpenBundleFailureIsolation(t *testing.T) {
	srv := newWiredServer(t, nil)
	tok := wiredLogin(t, srv)
	auth := []string{"Authorization", "Bearer " + tok}
	const wf = "wf-bundle-iso"
	// 找一个会让单独请求失败（非 2xx）的查询串；失败项在包里必须同样失败，其余项照常
	var badP string
	for _, p := range []string{"work-updates?limit=abc", "work-updates?limit=-1", "work-updates?limit=999999999999999999999", "confirms?status=%FF%FE"} {
		if rawGet(srv, "/api/v1/workflows/"+wf+"/"+p, auth...).Code >= 400 {
			badP = p
			break
		}
	}
	if badP == "" {
		t.Skip("没有找到会让单独请求失败的合法查询串；失败隔离由 TestRunBundlePartStatuses 用假引擎覆盖")
	}
	_, got := getBundle(t, srv, wf, []bundleReq{{P: "docs"}, {P: badP}, {P: "checkpoints"}}, auth...)
	if got.Parts[0].S != http.StatusOK || got.Parts[2].S != http.StatusOK {
		t.Fatalf("失败不应牵连其他项：%+v", got.Parts)
	}
	if got.Parts[1].S < 400 || len(got.Parts[1].B) != 0 {
		t.Fatalf("失败项应只回状态码：%+v", got.Parts[1])
	}
}

// 用假引擎直接测 runBundlePart / GetOpenBundle 的内部行为：头的转发、状态码映射、体积上限、崩溃隔离、并发上限。
func fakeBundleHandler(engine http.Handler) *APIHandler {
	return &APIHandler{bundleEngine: engine}
}

func TestRunBundlePartStatuses(t *testing.T) {
	var seen sync.Map
	engine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.URL.Path+"?"+r.URL.RawQuery, r.Header.Clone())
		seen.Store("remote:"+r.URL.Path, r.RemoteAddr)
		seen.Store("frag:"+r.URL.Path, r.URL.Fragment)
		switch {
		case strings.HasSuffix(r.URL.Path, "/ok"):
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("ETag", `W/"abc"`)
			_, _ = w.Write([]byte(`{"a": 1}` + "\n"))
		case strings.HasSuffix(r.URL.Path, "/notmod"):
			w.Header().Set("ETag", r.Header.Get("If-None-Match"))
			w.WriteHeader(http.StatusNotModified)
		case strings.HasSuffix(r.URL.Path, "/busy"):
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"busy"}`))
		case strings.HasSuffix(r.URL.Path, "/big"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`["`))
			chunk := []byte(strings.Repeat("x", 1<<20))
			for i := 0; i < 3; i++ {
				_, _ = w.Write(chunk)
			}
			_, _ = w.Write([]byte(`"]`))
		case strings.HasSuffix(r.URL.Path, "/ctype"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(`{"a":1}`))
		case strings.HasSuffix(r.URL.Path, "/html"):
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html></html>`))
		case strings.HasSuffix(r.URL.Path, "/badjson"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"a":`))
		case strings.HasSuffix(r.URL.Path, "/boom"):
			panic("boom")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	h := fakeBundleHandler(engine)
	outer := httptest.NewRequest(http.MethodGet, "/api/v1/workflows/wf%2Fx/open-bundle", nil)
	outer.Header.Set("Authorization", "Bearer secret-token")
	outer.Header.Set("X-Terminal-Unlock", "unlock-1")
	outer.Header.Set("Accept-Encoding", "gzip")
	outer.Header.Set("Cookie", "should=not-forward")
	outer.RemoteAddr = "10.1.2.3:4567"
	var total atomic.Int64
	run := func(name, etag string) bundlePart {
		return h.runBundlePart(context.Background(), outer, "wf/x", bundleReq{P: name, E: etag}, &total)
	}

	if p := run("ok", ""); p.S != 200 || p.E != `W/"abc"` || p.B != `{"a": 1}` {
		t.Fatalf("200：%+v %q", p, p.B)
	}
	if p := run("notmod", `W/"mine"`); p.S != 304 || p.E != `W/"mine"` || len(p.B) != 0 {
		t.Fatalf("304：%+v", p)
	}
	if p := run("busy", ""); p.S != 503 || p.RA != "3" || len(p.B) != 0 {
		t.Fatalf("503 + Retry-After：%+v", p)
	}
	if p := run("big", ""); p.S != http.StatusRequestEntityTooLarge || len(p.B) != 0 {
		t.Fatalf("超过单项上限应 413 且不带正文：s=%d body=%d", p.S, len(p.B))
	}
	if p := run("ctype", ""); p.S != http.StatusBadGateway || len(p.B) != 0 {
		t.Fatalf("正文是 JSON 但 Content-Type 不是 JSON 的 200 应 502：%+v", p)
	}
	if p := run("html", ""); p.S != http.StatusBadGateway || len(p.B) != 0 {
		t.Fatalf("非 JSON 的 200 应 502：%+v", p)
	}
	if p := run("badjson", ""); p.S != http.StatusBadGateway || len(p.B) != 0 {
		t.Fatalf("坏 JSON 的 200 应 502：%+v", p)
	}
	if p := run("missing", ""); p.S != 404 {
		t.Fatalf("404：%+v", p)
	}
	if p := run("boom", ""); p.S != http.StatusInternalServerError {
		// 假引擎不带 Recovery 中间件：崩溃由 runBundlePart 自己兜住
		t.Fatalf("崩溃应 500：%+v", p)
	}

	// 子请求带什么头：只有认证与来源相关的；不带 Accept-Encoding（正文要原样收下）、不带 Cookie
	// 工作流 ID 里的 / 经过转义再被解析，路径上还是原来那个 ID（不能被拆成两段）
	v, ok := seen.Load("/api/v1/workflows/wf/x/ok?")
	if !ok {
		t.Fatal("假引擎没有记录到 ok 项的请求头")
	}
	if rm, _ := seen.Load("remote:/api/v1/workflows/wf/x/ok"); rm != "10.1.2.3:4567" {
		t.Fatalf("子请求要带外层的来源地址：%v", rm)
	}
	hdr := v.(http.Header)
	if hdr.Get("Authorization") != "Bearer secret-token" || hdr.Get("X-Terminal-Unlock") != "unlock-1" {
		t.Fatalf("认证相关的头必须原样转发：%v", hdr)
	}
	if hdr.Get(bundleChildHeader) == "" {
		t.Fatalf("子请求必须带内部标记：%v", hdr)
	}
	if hdr.Get("Accept-Encoding") != "" || hdr.Get("Cookie") != "" {
		t.Fatalf("不应转发 Accept-Encoding / Cookie：%v", hdr)
	}
	if hdr.Get("If-None-Match") != "" {
		t.Fatalf("没给 ETag 的项不应带 If-None-Match：%v", hdr)
	}
	if hdr.Get("X-Forwarded-For") != "" {
		t.Fatalf("外层没有的头不能凭空出现：%v", hdr)
	}

	// 查询串原样转给接口；工作流 ID 里的特殊字符（空格 ? # %）经转义后路径仍是原来的 ID，不会被当成查询串或片段
	if p := h.runBundlePart(context.Background(), outer, "wf a?b#c%d", bundleReq{P: "ok?x=1&y=%E4%B8%AD"}, &total); p.S != 200 {
		t.Fatalf("特殊字符的工作流 ID：%+v", p)
	}
	if _, ok := seen.Load("/api/v1/workflows/wf a?b#c%d/ok?x=1&y=%E4%B8%AD"); !ok {
		keys := []string{}
		seen.Range(func(k, _ any) bool { keys = append(keys, k.(string)); return true })
		sort.Strings(keys)
		t.Fatalf("路径与查询串没有按原样送到引擎：%v", keys)
	}
	if fr, _ := seen.Load("frag:/api/v1/workflows/wf a?b#c%d/ok"); fr != "" {
		t.Fatalf("不能出现片段：%v", fr)
	}
}

// 整个包的正文总量有上限：超出的项回 413（页面单独请求它）。
func TestRunBundlePartTotalLimit(t *testing.T) {
	engine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`"` + strings.Repeat("y", 1<<20) + `"`))
	})
	h := fakeBundleHandler(engine)
	outer := httptest.NewRequest(http.MethodGet, "/x", nil)
	var total atomic.Int64
	n413, n200 := 0, 0
	for i := 0; i < 8; i++ {
		switch p := h.runBundlePart(context.Background(), outer, "wf", bundleReq{P: "docs"}, &total); p.S {
		case 200:
			n200++
		case http.StatusRequestEntityTooLarge:
			n413++
			if len(p.B) != 0 {
				t.Fatalf("超限项不应带正文")
			}
		default:
			t.Fatalf("意外状态 %d", p.S)
		}
	}
	if n200 == 0 || n413 == 0 || int64(n200)*(1<<20) > bundleMaxTotalBytes {
		t.Fatalf("总量上限没有按预期起作用：200=%d 413=%d", n200, n413)
	}
}

// 包内并发有上限、也确实并发：8 项各占 40ms，同时在跑的数量要 ≥2 且 ≤ bundleConcurrency。
func TestOpenBundleConcurrencyIsBounded(t *testing.T) {
	var cur, maxSeen atomic.Int32
	engine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for {
			m := maxSeen.Load()
			if n <= m || maxSeen.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		cur.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	h := fakeBundleHandler(engine)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/workflows/:workflow_id/open-bundle", h.GetOpenBundle)
	reqs := make([]bundleReq, 0, 8)
	for i := 0; i < 8; i++ {
		reqs = append(reqs, bundleReq{P: "docs?i=" + strconv.Itoa(i)})
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, bundleURL("wf", reqs), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var out bundleTestResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Parts) != 8 {
		t.Fatalf("响应不对：%v %s", err, w.Body.String())
	}
	for i, p := range out.Parts {
		if p.S != 200 {
			t.Fatalf("第 %d 项：%+v", i, p)
		}
	}
	if m := maxSeen.Load(); m < 2 || m > bundleConcurrency {
		t.Fatalf("同时在跑的项数应在 [2,%d]：%d", bundleConcurrency, m)
	}
}

// 引擎没接（测试里直接构造的 handler）：回 503，不 panic。
func TestOpenBundleWithoutEngine(t *testing.T) {
	h := &APIHandler{}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/workflows/:workflow_id/open-bundle", h.GetOpenBundle)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, bundleURL("wf", []bundleReq{{P: "docs"}}), nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("应 503：%d", w.Code)
	}
}

// 对端取消（页面切走了）：没开始的项记成 504，不会无限等；已经在跑的项等它们自己结束。
func TestOpenBundleCanceledRequestStopsDispatch(t *testing.T) {
	started := make(chan struct{}, 32)
	release := make(chan struct{})
	engine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	h := fakeBundleHandler(engine)
	gin.SetMode(gin.TestMode)
	rt := gin.New()
	rt.GET("/api/v1/workflows/:workflow_id/open-bundle", h.GetOpenBundle)
	reqs := make([]bundleReq, 0, 12)
	for i := 0; i < 12; i++ {
		reqs = append(reqs, bundleReq{P: "docs?i=" + strconv.Itoa(i)})
	}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, bundleURL("wf", reqs), nil).WithContext(ctx)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { rt.ServeHTTP(w, req); close(done) }()
	for i := 0; i < bundleConcurrency; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("前几项没有按并发上限启动")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("取消后包没有及时收尾")
	}
	var out bundleTestResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Parts) != 12 {
		t.Fatalf("响应不对：%v %s", err, w.Body.String())
	}
	n504 := 0
	for _, p := range out.Parts {
		if p.S == http.StatusGatewayTimeout {
			n504++
		}
	}
	if n504 == 0 || len(started) > 2 {
		t.Fatalf("取消后没开始的项应记 504、且不再启动新项：504=%d 之后又启动了 %d", n504, len(started))
	}
}

// 包本身不是重 GET（不占分道名额，否则包与包内各项会互相占着名额等对方）；它也必须是 server.go 里注册的真实路由。
func TestOpenBundleIsNotHeavyAndIsRegistered(t *testing.T) {
	const tpl = "/api/v1/workflows/:workflow_id/open-bundle"
	if isHeavyGETRoute(tpl) {
		t.Fatalf("%q 不能在重接口白名单里", tpl)
	}
	for name := range bundleParts {
		if name == "open-bundle" {
			t.Fatalf("白名单里不能有包自己")
		}
	}
	srv := newWiredServer(t, nil)
	found := false
	for _, ri := range srv.Engine().Routes() {
		if ri.Method == http.MethodGet && ri.Path == tpl {
			found = true
		}
	}
	if !found {
		t.Fatalf("路由没有注册：%s", tpl)
	}
	// 白名单里的每一项都必须对应一个真实注册的 GET 路由（改名 / 删除时这里会红，而不是悄悄 404）
	registered := map[string]bool{}
	for _, ri := range srv.Engine().Routes() {
		if ri.Method == http.MethodGet {
			registered[ri.Path] = true
		}
	}
	for name := range bundleParts {
		if !registered["/api/v1/workflows/:workflow_id/"+name] {
			t.Errorf("白名单项 %q 没有对应的 GET 路由", name)
		}
	}
}
