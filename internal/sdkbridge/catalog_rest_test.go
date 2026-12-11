package sdkbridge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// 公开目录（GET /v1/models）客户端的测试：真的起 httptest 服务，断言发出的请求（方法、路径、Authorization、没有查询串）、
// 解析结果、每一种失败的分类、Key 永远不出现在错误里、不跟随重定向、超时与取消的区别。

const restTestKey = "key_RESTTEST0123456789abcdef"

type restReq struct {
	Method, Path, RawQuery, Auth, Accept, UserAgent string
}

// restLab 是一个会记录每个请求的假目录服务。
type restLab struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []restReq
}

func newRESTLab(t *testing.T, h http.HandlerFunc) *restLab {
	t.Helper()
	l := &restLab{}
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.reqs = append(l.reqs, restReq{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("Accept"), r.Header.Get("User-Agent")})
		l.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(l.Server.Close)
	return l
}

func (l *restLab) requests() []restReq {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]restReq(nil), l.reqs...)
}

func serveBody(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func fetchREST(t *testing.T, base string) ([]CatalogModel, error) {
	t.Helper()
	return FetchRESTCatalog(context.Background(), nil, base, restTestKey)
}

func asREST(t *testing.T, err error) *RESTError {
	t.Helper()
	var re *RESTError
	if !errors.As(err, &re) {
		t.Fatalf("想要 *RESTError，实际 %T：%v", err, err)
	}
	return re
}

func TestFetchRESTCatalogSendsOneKeyedGETAndParsesVariants(t *testing.T) {
	lab := newRESTLab(t, serveBody(200, string(fixtureRaw(t))))
	got, err := fetchREST(t, lab.URL)
	if err != nil {
		t.Fatal(err)
	}
	reqs := lab.requests()
	if len(reqs) != 1 {
		t.Fatalf("应只发一次请求：%+v", reqs)
	}
	r := reqs[0]
	if r.Method != http.MethodGet || r.Path != "/v1/models" || r.RawQuery != "" {
		t.Errorf("请求不对：%+v", r)
	}
	if r.Auth != "Bearer "+restTestKey {
		t.Errorf("Authorization = %q", r.Auth)
	}
	if r.Accept != "application/json" {
		t.Errorf("Accept = %q", r.Accept)
	}
	if r.UserAgent != "relaymesh-sdk-agent/"+ShimVersion {
		t.Errorf("User-Agent = %q", r.UserAgent)
	}

	want := restFixture(t)
	if len(got) != len(want) {
		t.Fatalf("解析出 %d 个模型，夹具有 %d 个", len(got), len(want))
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FetchRESTCatalog 的结果应与「解析夹具并给有变体的模型标 MaxKnown」一致")
	}
	for _, m := range got {
		if !m.MaxKnown {
			t.Errorf("%s 有变体，应标 MaxKnown", m.ID)
		}
	}
	sonnet := fixtureModel(t, got, "claude-sonnet-5-5")
	maxVariants := 0
	for _, v := range sonnet.Variants {
		if v.IsMaxMode {
			maxVariants++
		}
	}
	if len(sonnet.Variants) != 10 || maxVariants != 5 {
		t.Errorf("sonnet-5-5：变体 %d 个、其中 Max %d 个（想要 10 / 5）", len(sonnet.Variants), maxVariants)
	}
}

func TestFetchRESTCatalogMaxKnownNeedsVariants(t *testing.T) {
	lab := newRESTLab(t, serveBody(200, `{"items":[{"id":"bare"},{"id":"empty","variants":[]},{"id":"one","variants":[{"isDefault":true}]}]}`))
	got, err := fetchREST(t, lab.URL)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, m := range got {
		known[m.ID] = m.MaxKnown
	}
	if !reflect.DeepEqual(known, map[string]bool{"bare": false, "empty": false, "one": true}) {
		t.Errorf("MaxKnown 只给有变体的模型：%v", known)
	}
}

func TestFetchRESTCatalogKeepsTheBasePath(t *testing.T) {
	for _, suffix := range []string{"", "/", "/api", "/api/", "/a/b//"} {
		lab := newRESTLab(t, serveBody(200, `{"items":[]}`))
		if _, err := fetchREST(t, lab.URL+suffix); err != nil {
			t.Fatalf("%q：%v", suffix, err)
		}
		want := strings.TrimRight(suffix, "/") + "/v1/models"
		if got := lab.requests()[0].Path; got != want {
			t.Errorf("基地址后缀 %q：请求路径 %q，想要 %q", suffix, got, want)
		}
	}
}

func TestRESTEndpointAcceptsOnlySafeBases(t *testing.T) {
	good := map[string]string{
		"https://api.cursor.com":     "https://api.cursor.com/v1/models",
		"  https://api.cursor.com  ": "https://api.cursor.com/v1/models",
		"https://api.cursor.com///":  "https://api.cursor.com/v1/models",
		"HTTPS://api.cursor.com":     "https://api.cursor.com/v1/models",
		"https://gw.example/x/y/":    "https://gw.example/x/y/v1/models",
		"http://127.0.0.1:8080":      "http://127.0.0.1:8080/v1/models",
		"http://127.0.0.2:1":         "http://127.0.0.2:1/v1/models",
		"http://localhost:9/x/":      "http://localhost:9/x/v1/models",
		"http://LOCALHOST:7":         "http://LOCALHOST:7/v1/models",
		"http://[::1]:7":             "http://[::1]:7/v1/models",
	}
	for in, want := range good {
		got, err := restEndpoint(in)
		if err != nil || got != want {
			t.Errorf("restEndpoint(%q) = %q, %v；想要 %q", in, got, err, want)
		}
	}

	bad := []struct {
		in       string
		contains string
		secret   string // 报错里不许出现的原文片段
	}{
		{"", "没有配置公开目录的地址", ""},
		{"   ", "没有配置公开目录的地址", ""},
		{"http://example.com", "必须是 https", ""},
		{"http://10.0.0.5:8080", "必须是 https", ""},
		{"http://127.0.0.1.evil.example", "必须是 https", ""},
		{"http://localhost.evil.example", "必须是 https", ""},
		{"ftp://example.com", "必须是 https", ""},
		{"https://user:hunter2@example.com", "不能带用户名密码", "hunter2"},
		{"https://hunter2@example.com", "不能带用户名密码", "hunter2"},
		{"https://example.com?token=hunter2", "不能带用户名密码、查询串或片段", "hunter2"},
		{"https://example.com?", "不能带用户名密码、查询串或片段", ""},
		{"https://example.com/#hunter2", "不能带用户名密码、查询串或片段", "hunter2"},
		{"https://", "不是合法的地址", ""},
		{"example.com", "不是合法的地址", ""},
		{"://hunter2", "不是合法的地址", "hunter2"},
		{"https://exa mple.com", "不是合法的地址", ""},
	}
	for _, tc := range bad {
		_, err := restEndpoint(tc.in)
		var me *ModelError
		if !errors.As(err, &me) {
			t.Errorf("restEndpoint(%q) 应当是 *ModelError，实际 %v", tc.in, err)
			continue
		}
		if !strings.Contains(me.Msg, tc.contains) || !strings.Contains(me.Msg, EnvBackendURL) {
			t.Errorf("restEndpoint(%q) 的报错 %q 应含 %q 与 %s", tc.in, me.Msg, tc.contains, EnvBackendURL)
		}
		if tc.secret != "" && strings.Contains(me.Msg, tc.secret) {
			t.Errorf("restEndpoint(%q) 的报错回显了原文：%q", tc.in, me.Msg)
		}
	}
}

func TestFetchRESTCatalogRefusesUnsafeBaseBeforeSendingTheKey(t *testing.T) {
	lab := newRESTLab(t, serveBody(200, `{"items":[]}`))
	for _, base := range []string{lab.URL + "?x=1", strings.Replace(lab.URL, "http://", "http://u:p@", 1)} {
		_, err := fetchREST(t, base)
		var me *ModelError
		if !errors.As(err, &me) {
			t.Fatalf("%q 应被拒绝：%v", base, err)
		}
		if strings.Contains(me.Msg, restTestKey) {
			t.Errorf("报错里不该有 Key")
		}
	}
	if n := len(lab.requests()); n != 0 {
		t.Errorf("不安全的基地址不该发出任何请求，实际 %d 个", n)
	}
}

func TestFetchRESTCatalogWithoutKeySendsNothing(t *testing.T) {
	lab := newRESTLab(t, serveBody(200, `{"items":[]}`))
	for _, key := range []string{"", "   ", "\t\n"} {
		_, err := FetchRESTCatalog(context.Background(), nil, lab.URL, key)
		if !errors.Is(err, ErrNoKey) {
			t.Errorf("key=%q：想要 ErrNoKey，实际 %v", key, err)
		}
	}
	if n := len(lab.requests()); n != 0 {
		t.Errorf("没有 Key 不该发请求，实际 %d 个", n)
	}
}

func TestFetchRESTCatalogHTTPFailuresAreClassified(t *testing.T) {
	cases := []struct {
		status    int
		body      string
		msg       string
		cat, code string
	}{
		{401, `{"message":"Invalid User API Key"}`, "Invalid User API Key", CatActionRequired, "unauthenticated"},
		{403, `{"error":{"message":"no access"}}`, "no access", CatActionRequired, "permission_denied"},
		{404, `{"error":"no such route"}`, "no such route", CatNonRetriable, "not_found"},
		{408, ``, "（空响应）", CatRetriable, "unavailable"},
		{429, `{"message":"slow down"}`, "slow down", CatRetriable, "resource_exhausted"},
		{500, "<html>boom</html>", "<html>boom</html>", CatRetriable, "unavailable"},
		{502, ``, "（空响应）", CatRetriable, "unavailable"},
		{503, `{"message":"maintenance"}`, "maintenance", CatRetriable, "unavailable"},
		{400, `{"message":"bad request"}`, "bad request", CatNonRetriable, "failed_precondition"},
		{418, `{"message":"teapot"}`, "teapot", CatNonRetriable, "failed_precondition"},
		{302, ``, "（空响应）", CatNonRetriable, "failed_precondition"},
	}
	for _, tc := range cases {
		lab := newRESTLab(t, serveBody(tc.status, tc.body))
		_, err := fetchREST(t, lab.URL)
		re := asREST(t, err)
		if re.Status != tc.status || re.Msg != tc.msg {
			t.Errorf("HTTP %d：Status=%d Msg=%q，想要 %q", tc.status, re.Status, re.Msg, tc.msg)
		}
		if n := len(lab.requests()); n != 1 {
			t.Errorf("HTTP %d：只该发一次请求（不自动重试），实际 %d 次", tc.status, n)
		}
		f := Classify(err)
		if f.Category != tc.cat || f.Code != tc.code || f.Cancelled {
			t.Errorf("HTTP %d：Classify = %+v，想要 %s / %s", tc.status, f, tc.cat, tc.code)
		}
		wantErr := "公开目录接口返回 HTTP " + strconv.Itoa(tc.status) + "：" + tc.msg
		if err.Error() != wantErr || f.Message != wantErr {
			t.Errorf("HTTP %d：报错文字 %q / %q，想要 %q", tc.status, err.Error(), f.Message, wantErr)
		}
		// 包进 MaxCheckError 之后：类别与码不变，说明里补上怎么跳过检查。
		wf := Classify(&MaxCheckError{Err: err})
		if wf.Category != tc.cat || wf.Code != tc.code {
			t.Errorf("HTTP %d：包装后 Classify = %+v", tc.status, wf)
		}
		if !strings.HasPrefix(wf.Message, "无法核对 Max 状态：") || !strings.Contains(wf.Message, wantErr) || !strings.Contains(wf.Message, EnvMaxCheck+"=off") {
			t.Errorf("HTTP %d：包装后的说明 %q", tc.status, wf.Message)
		}
	}
}

func TestRESTErrorFormatting(t *testing.T) {
	inner := errors.New("inner")
	re := &RESTError{Status: 0, Msg: "连不上", Err: inner}
	if got := re.Error(); got != "公开目录接口不可用：连不上" {
		t.Errorf("没有状态码：%q", got)
	}
	if !errors.Is(re, inner) {
		t.Errorf("Unwrap 应当给出底层错误")
	}
	re2 := &RESTError{Status: 429, Msg: "慢点"}
	if got := re2.Error(); got != "公开目录接口返回 HTTP 429：慢点" {
		t.Errorf("有状态码：%q", got)
	}
	if re2.Unwrap() != nil {
		t.Errorf("没有底层错误时 Unwrap 应为 nil")
	}
	mce := &MaxCheckError{Err: re2}
	if got := mce.Error(); got != "无法核对 Max 状态：公开目录接口返回 HTTP 429：慢点" {
		t.Errorf("MaxCheckError：%q", got)
	}
	if !errors.Is(mce, re2) || mce.Unwrap() != error(re2) {
		t.Errorf("MaxCheckError 应能 Unwrap 到底层错误")
	}
}

func TestRESTErrorMessageIsOneCleanShortLine(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"顶层 message", `{"message":"a"}`, "a"},
		{"error.message", `{"error":{"message":"b"}}`, "b"},
		{"error 是字符串", `{"error":"c"}`, "c"},
		{"顶层 message 优先", `{"message":"top","error":{"message":"inner"}}`, "top"},
		{"空 message 退到 error.message", `{"message":"","error":{"message":"inner"}}`, "inner"},
		{"没有可用字段就给原文", `{"error":{"code":7}}`, `{"error":{"code":7}}`},
		{"不是 JSON 的纯文本", "gateway timeout", "gateway timeout"},
		{"控制字符与换行压成空格", "{\"message\":\"l1\\nl2\\t\\u0007l3\"}", "l1 l2 l3"},
		{"多余空白折叠", "  a   b \n c  ", "a b c"},
		{"空体", "", "（空响应）"},
		{"只有空白", " \n\t ", "（空响应）"},
		{"按字符数截断，不切坏汉字", strings.Repeat("测", 250), strings.Repeat("测", 200) + "…"},
		{"恰好 200 个字符不截断", strings.Repeat("x", 200), strings.Repeat("x", 200)},
		{"201 个字符截断", strings.Repeat("x", 201), strings.Repeat("x", 200) + "…"},
	}
	for _, tc := range cases {
		if got := restErrorMessage([]byte(tc.body), nil); got != tc.want {
			t.Errorf("%s：得到 %q，想要 %q", tc.name, got, tc.want)
		}
	}
}

func TestFetchRESTCatalogOKButNotACatalog(t *testing.T) {
	for _, body := range []string{"not json", "[1,2]", `{"items":"x"}`, ""} {
		lab := newRESTLab(t, serveBody(200, body))
		_, err := fetchREST(t, lab.URL)
		re := asREST(t, err)
		if re.Status != 200 || re.Msg != "响应不是模型目录" || re.Err == nil {
			t.Errorf("body %q：%+v", body, re)
		}
		if f := Classify(err); f.Category != CatNonRetriable || f.Code != "internal" {
			t.Errorf("body %q：Classify = %+v", body, f)
		}
	}
}

func TestFetchRESTCatalogDoesNotFollowRedirects(t *testing.T) {
	target := newRESTLab(t, serveBody(200, `{"items":[]}`))
	hop := newRESTLab(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/models", http.StatusFound)
	})
	for name, hc := range map[string]*http.Client{"默认客户端": nil, "自带跟随重定向的客户端": {}} {
		_, err := FetchRESTCatalog(context.Background(), hc, hop.URL, restTestKey)
		if re := asREST(t, err); re.Status != http.StatusFound {
			t.Errorf("%s：重定向应作为失败报出：%+v", name, re)
		}
	}
	if n := len(target.requests()); n != 0 {
		t.Errorf("重定向的目标收到了 %d 个请求（Key 会被带出去）：%+v", n, target.requests())
	}
	if n := len(hop.requests()); n != 2 {
		t.Errorf("跳板应收到 2 个请求，实际 %d", n)
	}
}

func TestRESTClientCopiesAndHardensTheCallersClient(t *testing.T) {
	tr := &http.Transport{}
	hc := &http.Client{Transport: tr}
	c := restClient(hc)
	if c == hc {
		t.Fatalf("restClient 必须复制调用方的客户端，不能原地改")
	}
	if c.Transport != http.RoundTripper(tr) {
		t.Errorf("应保留调用方的 Transport")
	}
	if c.Timeout != restTimeout {
		t.Errorf("没设超时时应补上 %v，实际 %v", restTimeout, c.Timeout)
	}
	if hc.Timeout != 0 || hc.CheckRedirect != nil {
		t.Errorf("调用方的客户端被改动了：%+v", hc)
	}
	if c.CheckRedirect == nil || c.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Errorf("必须禁止跟随重定向")
	}
	if got := restClient(&http.Client{Timeout: 3 * time.Second}).Timeout; got != 3*time.Second {
		t.Errorf("调用方设了超时就保留：%v", got)
	}
	if got := restClient(nil); got.Timeout != restTimeout || got.CheckRedirect == nil {
		t.Errorf("nil 客户端：%+v", got)
	}
}

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

func TestFetchRESTCatalogErrorsNeverContainTheKey(t *testing.T) {
	type tcase struct {
		name string
		run  func() error
	}
	echo := func(status int, body string) func() error {
		return func() error {
			lab := newRESTLab(t, serveBody(status, body))
			_, err := fetchREST(t, lab.URL)
			return err
		}
	}
	cases := []tcase{
		{"JSON message 回显 Key", echo(401, `{"message":"bad key `+restTestKey+`"}`)},
		{"error.message 回显 Key", echo(403, `{"error":{"message":"`+restTestKey+` denied"}}`)},
		{"纯文本回显 Key", echo(500, "oops "+restTestKey)},
		{"Key 正好跨在 200 字符的截断线上", echo(500, strings.Repeat("x", 195)+restTestKey)},
		{"传输层错误里带着 Key", func() error {
			hc := &http.Client{Transport: failingTransport{errors.New("dial failed for " + restTestKey)}}
			_, err := FetchRESTCatalog(context.Background(), hc, "http://127.0.0.1:1", restTestKey)
			return err
		}},
	}
	for _, tc := range cases {
		err := tc.run()
		re := asREST(t, err)
		texts := []string{err.Error(), re.Msg, Classify(err).ErrorLine(), Classify(&MaxCheckError{Err: err}).ErrorLine()}
		if re.Err != nil {
			texts = append(texts, re.Err.Error())
		}
		for _, s := range texts {
			if strings.Contains(s, restTestKey) || strings.Contains(s, "key_") {
				t.Errorf("%s：报错里还有 Key（或它的残段）：%q", tc.name, s)
			}
		}
		if !strings.Contains(re.Msg, redactMask) {
			t.Errorf("%s：被抹掉的位置应留下 %q：%q", tc.name, redactMask, re.Msg)
		}
	}
}

func TestFetchRESTCatalogTransportFailureIsRetriable(t *testing.T) {
	lab := newRESTLab(t, serveBody(200, `{"items":[]}`))
	url := lab.URL
	lab.Close()
	_, err := fetchREST(t, url)
	re := asREST(t, err)
	if re.Status != 0 || re.Msg == "" || re.Err == nil {
		t.Errorf("连不上：%+v", re)
	}
	if f := Classify(err); f.Category != CatRetriable || f.Code != "unavailable" || f.Cancelled {
		t.Errorf("连不上应当可重试：%+v", f)
	}
	if !strings.HasPrefix(err.Error(), "公开目录接口不可用：") {
		t.Errorf("没有状态码时的文字：%q", err.Error())
	}
}

func TestFetchRESTCatalogShortBodyIsAReadFailure(t *testing.T) {
	lab := newRESTLab(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, `{"items"`) // 声明了 1000 字节只给 8 字节：服务器会断开连接
	})
	_, err := fetchREST(t, lab.URL)
	re := asREST(t, err)
	if re.Status != 0 || !strings.HasPrefix(re.Msg, "读响应失败：") || re.Err == nil {
		t.Errorf("响应被截断：%+v", re)
	}
	if f := Classify(err); f.Category != CatRetriable || f.Code != "unavailable" {
		t.Errorf("读响应失败应当可重试：%+v", f)
	}
}

func TestFetchRESTCatalogBodyLimit(t *testing.T) {
	const doc = `{"items":[]}`
	pad := func(total int) string { return doc + strings.Repeat(" ", total-len(doc)) }

	exact := newRESTLab(t, serveBody(200, pad(restBodyLimit)))
	if got, err := fetchREST(t, exact.URL); err != nil || len(got) != 0 {
		t.Fatalf("恰好 %d 字节应当收下：%v", restBodyLimit, err)
	}
	for name, status := range map[string]int{"200": 200, "500": 500} {
		big := newRESTLab(t, serveBody(status, pad(restBodyLimit+1)))
		_, err := fetchREST(t, big.URL)
		re := asREST(t, err)
		if re.Status != 0 || re.Msg != "响应超过 8 MiB，已放弃" {
			t.Errorf("%s：超限应在看状态码之前拒绝：%+v", name, re)
		}
	}
}

func TestFetchRESTCatalogTimeoutIsRetriableNotACancel(t *testing.T) {
	old := restTimeout
	restTimeout = 150 * time.Millisecond
	t.Cleanup(func() { restTimeout = old })
	release := make(chan struct{})
	lab := newRESTLab(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	start := time.Now()
	_, err := fetchREST(t, lab.URL)
	re := asREST(t, err)
	if re.Status != 0 {
		t.Errorf("超时没有状态码：%+v", re)
	}
	if f := Classify(err); f.Cancelled || f.Category != CatRetriable || f.Code != "unavailable" {
		t.Errorf("超时是可重试的失败，不是用户取消（会变成退出码 130）：%+v", f)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("超时没有生效：%v", d)
	}
}

func TestFetchRESTCatalogCancelIsPassedThroughUnwrapped(t *testing.T) {
	started := make(chan struct{}, 1)
	lab := newRESTLab(t, func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := FetchRESTCatalog(ctx, nil, lab.URL, restTestKey)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("请求没有到达服务")
	}
	cancel()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("取消之后 5 秒还没返回")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消应原样返回 context.Canceled：%v", err)
	}
	var re *RESTError
	if errors.As(err, &re) {
		t.Errorf("取消不该包成 RESTError：%+v", re)
	}
	if f := Classify(err); !f.Cancelled {
		t.Errorf("Classify 应认出取消：%+v", f)
	}
	if f := Classify(&MaxCheckError{Err: err}); !f.Cancelled {
		t.Errorf("包进 MaxCheckError 之后仍应是取消：%+v", f)
	}
}

func TestParseMaxCheck(t *testing.T) {
	for in, want := range map[string]MaxCheck{
		"": MaxCheckStrict, "strict": MaxCheckStrict, " Strict ": MaxCheckStrict, "STRICT": MaxCheckStrict,
		"off": MaxCheckOff, " OFF ": MaxCheckOff, "Off": MaxCheckOff,
	} {
		got, err := ParseMaxCheck(in)
		if err != nil || got != want {
			t.Errorf("ParseMaxCheck(%q) = %v, %v；想要 %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"on", "false", "0", "no", "strictt", "o ff", "disable"} {
		got, err := ParseMaxCheck(bad)
		var me *ModelError
		if !errors.As(err, &me) || !strings.Contains(me.Msg, EnvMaxCheck) || !strings.Contains(me.Msg, `"`+bad+`"`) {
			t.Errorf("ParseMaxCheck(%q) 应报 ModelError 并点名 %s 与取值：%v", bad, EnvMaxCheck, err)
		}
		if got != MaxCheckStrict {
			t.Errorf("ParseMaxCheck(%q) 出错时应落在更安全的 strict 一侧，实际 %v", bad, got)
		}
	}
	var zero MaxCheck
	if zero != MaxCheckOff || MaxCheckStrict.String() != "strict" || MaxCheckOff.String() != "off" {
		t.Errorf("零值应是 off（库的旧行为）：zero=%v strict=%s off=%s", zero, MaxCheckStrict, MaxCheckOff)
	}
}

// ---------- MergeMaxFlags ----------

func vdef(name string, max, def bool, kv ...string) VariantDef {
	return VariantDef{DisplayName: name, Params: mp(kv...), IsMaxMode: max, IsDefault: def}
}

func TestMergeMaxFlagsFillsEveryVariantAndNeverMutatesItsInputs(t *testing.T) {
	bridge := []CatalogModel{{
		ID: "m", DisplayName: "M", Params: []ParamDef{{ID: "ctx"}},
		Variants: []VariantDef{vdef("", false, true, "ctx", "small", "eff", "hi"), vdef("bridge-name", false, false, "eff", "lo", "ctx", "big")},
	}}
	rest := []CatalogModel{{
		ID: "m", MaxKnown: true,
		Variants: []VariantDef{vdef("REST Small", false, false, "eff", "hi", "ctx", "small"), vdef("REST Big", true, true, "ctx", "big", "eff", "lo")},
	}}
	bridgeBefore := append([]VariantDef(nil), bridge[0].Variants...)
	restBefore := append([]VariantDef(nil), rest[0].Variants...)

	got := MergeMaxFlags(bridge, rest)
	if len(got) != 1 || !got[0].MaxKnown {
		t.Fatalf("两个变体都对上了，应标 MaxKnown：%+v", got)
	}
	v := got[0].Variants
	if v[0].IsMaxMode || !v[1].IsMaxMode {
		t.Errorf("isMaxMode 应取自公开目录（参数顺序不同也要对上）：%+v", v)
	}
	if !v[0].IsDefault || !v[1].IsDefault {
		t.Errorf("isDefault 取两边的并集：桥标了第一个，公开目录标了第二个：%+v", v)
	}
	if v[0].DisplayName != "REST Small" || v[1].DisplayName != "bridge-name" {
		t.Errorf("显示名：桥没给就用公开目录的，桥给了就保留桥的：%+v", v)
	}
	if got[0].DisplayName != "M" || len(got[0].Params) != 1 {
		t.Errorf("桥给的其他字段原样保留：%+v", got[0])
	}
	if !reflect.DeepEqual(bridge[0].Variants, bridgeBefore) || !reflect.DeepEqual(rest[0].Variants, restBefore) {
		t.Errorf("MergeMaxFlags 改动了入参")
	}
	got[0].Variants[0].IsMaxMode = true
	if bridge[0].Variants[0].IsMaxMode {
		t.Errorf("返回的变体切片必须是副本")
	}
}

func TestMergeMaxFlagsStaysUnknownWhenTheCatalogsDisagree(t *testing.T) {
	bridge := []CatalogModel{
		{ID: "partial", MaxKnown: true, Variants: []VariantDef{vdef("", false, true, "a", "1"), vdef("", false, false, "a", "2")}},
		{ID: "absent", MaxKnown: true, Variants: []VariantDef{vdef("", false, true, "a", "1")}},
		{ID: "novariants-rest", MaxKnown: true, Variants: []VariantDef{vdef("", false, true, "a", "1")}},
		{ID: "wrong-params", Variants: []VariantDef{vdef("", false, true, "a", "1")}},
	}
	rest := []CatalogModel{
		{ID: "partial", Variants: []VariantDef{vdef("", true, true, "a", "1")}},
		{ID: "novariants-rest"},
		{ID: "wrong-params", Variants: []VariantDef{vdef("", true, true, "a", "1", "b", "2")}},
		{ID: "rest-only", Variants: []VariantDef{vdef("", true, true)}},
	}
	got := MergeMaxFlags(bridge, rest)
	if len(got) != len(bridge) {
		t.Fatalf("结果以桥的目录为准（%d 个），实际 %d 个：%+v", len(bridge), len(got), got)
	}
	for i, m := range got {
		if m.ID != bridge[i].ID {
			t.Errorf("顺序应与桥的目录一致：第 %d 个是 %s", i, m.ID)
		}
		if m.MaxKnown {
			t.Errorf("%s：对不上就不能标 MaxKnown（桥传进来的 MaxKnown 也不能沿用）", m.ID)
		}
	}
	// 对上的那个变体仍然拿到了标记，对不上的保持原样。
	if !got[0].Variants[0].IsMaxMode || got[0].Variants[1].IsMaxMode {
		t.Errorf("partial：能对上的变体照样补标记：%+v", got[0].Variants)
	}
	if got[3].Variants[0].IsMaxMode {
		t.Errorf("wrong-params：参数组合不同就是对不上，不能借用别的变体的标记")
	}
}

func TestMergeMaxFlagsAdoptsRESTVariantsWhenTheBridgeHasNone(t *testing.T) {
	bridge := []CatalogModel{{ID: "plain", DisplayName: "Plain"}, {ID: "none"}}
	rest := []CatalogModel{
		{ID: "plain", Variants: []VariantDef{vdef("Plain", false, true)}},
		{ID: "other", Variants: []VariantDef{vdef("x", true, true, "a", "1")}},
	}
	got := MergeMaxFlags(bridge, rest)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if !got[0].MaxKnown || len(got[0].Variants) != 1 || got[0].Variants[0].IsMaxMode || !got[0].Variants[0].IsDefault {
		t.Errorf("桥没给变体时直接采用公开目录的：%+v", got[0])
	}
	if got[0].DisplayName != "Plain" {
		t.Errorf("桥的显示名保留：%+v", got[0])
	}
	if got[1].MaxKnown || len(got[1].Variants) != 0 {
		t.Errorf("公开目录里没有的模型保持未知：%+v", got[1])
	}
	got[0].Variants[0].IsMaxMode = true
	if rest[0].Variants[0].IsMaxMode {
		t.Errorf("采用的变体切片必须是副本")
	}
}

func TestMergeMaxFlagsOnFixtureMatchesTheRESTCatalog(t *testing.T) {
	merged := mergedFixture(t)
	rest := restFixture(t)
	if len(merged) != len(rest) {
		t.Fatalf("%d vs %d", len(merged), len(rest))
	}
	for i, m := range merged {
		if !m.MaxKnown {
			t.Errorf("%s：夹具来自同一份真实目录，每个模型都该对上", m.ID)
		}
		if len(m.Variants) != len(rest[i].Variants) {
			t.Errorf("%s：变体数 %d vs %d", m.ID, len(m.Variants), len(rest[i].Variants))
			continue
		}
		for j, v := range m.Variants {
			if v.IsMaxMode != rest[i].Variants[j].IsMaxMode || v.IsDefault != rest[i].Variants[j].IsDefault {
				t.Errorf("%s 的变体 %s：合并后 Max=%v 默认=%v，公开目录 Max=%v 默认=%v", m.ID, variantName(v), v.IsMaxMode, v.IsDefault, rest[i].Variants[j].IsMaxMode, rest[i].Variants[j].IsDefault)
			}
		}
	}
}
