package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimdist"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

func shimSha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// shimDist 造一个 agent-dist：垫片、hook、Agent、签名与元数据混在一起，垫片入口只该放出垫片。
func shimDist(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"relaymesh-sdk-agent-linux-amd64":     "SHIM-linux-amd64",
		"relaymesh-sdk-agent-darwin-arm64":    "SHIM-darwin-arm64",
		"relaymesh-hook-linux-amd64":          "HOOK-linux-amd64",
		"relaymesh-agent-linux-amd64":         "AGENT-linux-amd64",
		"relaymesh-sdk-agent-linux-amd64.sig": "SIG",
		"VERSION":                             "v0.0.0\n",
		"REV":                                 "abc\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func shimRouter(dist string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := &APIHandler{cfg: &config.Config{AgentDistDir: dist}}
	r := gin.New()
	r.GET(sdkshimdist.InstallShPath, h.ServeSDKShimInstallSh)
	r.GET(sdkshimdist.BinPrefix+":name", h.ServeSDKShimBinary)
	r.HEAD(sdkshimdist.BinPrefix+":name", h.ServeSDKShimBinary)
	return r
}

func shimGet(r http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func TestServeSDKShimInstallSh(t *testing.T) {
	r := shimRouter(shimDist(t))
	w := shimGet(r, http.MethodGet, sdkshimdist.InstallShPath)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200 got %d", w.Code)
	}
	if w.Body.String() != string(sdkshimdist.InstallSh()) {
		t.Fatal("发出去的应是内嵌的安装脚本原文（脚本是静态的，不渲染）")
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("应按纯文本发送：%q", ct)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("应带 no-store：%v", w.Header())
	}
	if !strings.Contains(w.Body.String(), "relaymesh-sdk-agent") {
		t.Error("install.sh 应提到 relaymesh-sdk-agent")
	}
}

// 不管目录里有没有对应文件：不在垫片白名单里的名字一律 404（hook、Agent、Windows、签名、穿越写法）。
func TestServeSDKShimBinaryRejectsEverythingOutsideTheWhitelist(t *testing.T) {
	r := shimRouter(shimDist(t))
	for _, name := range []string{
		"relaymesh-hook-linux-amd64", "relaymesh-agent-linux-amd64", "relaymesh-sdk-agent-linux-amd64.sig",
		"relaymesh-sdk-agent-windows-amd64.exe", "relaymesh-sdk-agent-windows-amd64", "relaymesh-sdk-agent-linux-amd64.exe",
		"VERSION", "REV", "evil.bin", "..", "%2e%2e", "..%2fVERSION", "RELAYMESH-SDK-AGENT-LINUX-AMD64",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := shimGet(r, method, sdkshimdist.BinPrefix+name)
			if w.Code != http.StatusNotFound {
				t.Errorf("%s %s：want 404 got %d", method, name, w.Code)
			}
			if strings.Contains(w.Body.String(), "HOOK-") || strings.Contains(w.Body.String(), "AGENT-") || strings.Contains(w.Body.String(), "SIG") {
				t.Errorf("%s %s：不该放出别的文件内容：%q", method, name, w.Body.String())
			}
		}
	}
}

func TestServeSDKShimBinaryAndChecksumsFromDist(t *testing.T) {
	r := shimRouter(shimDist(t))

	w := shimGet(r, http.MethodGet, sdkshimdist.BinPrefix+"relaymesh-sdk-agent-linux-amd64")
	if w.Code != http.StatusOK || w.Body.String() != "SHIM-linux-amd64" {
		t.Fatalf("应放出垫片：%d %q", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("Content-Length") != "16" {
		t.Errorf("响应头不对：%v", w.Header())
	}

	// HEAD 要用真的 HTTP 服务端验证：httptest.ResponseRecorder 不会像 net/http 那样丢掉 HEAD 的响应体。
	srv := httptest.NewServer(r)
	defer srv.Close()
	head, err := http.Head(srv.URL + sdkshimdist.BinPrefix + "relaymesh-sdk-agent-darwin-arm64")
	if err != nil {
		t.Fatal(err)
	}
	head.Body.Close()
	if head.StatusCode != http.StatusOK || head.ContentLength != 17 {
		t.Errorf("HEAD 应 200 并带长度 17：%d %d", head.StatusCode, head.ContentLength)
	}

	// 目录里没有这个平台的垫片：404。
	if w := shimGet(r, http.MethodGet, sdkshimdist.BinPrefix+"relaymesh-sdk-agent-linux-arm64"); w.Code != http.StatusNotFound {
		t.Errorf("缺这个平台的垫片应 404，got %d", w.Code)
	}

	sums := shimGet(r, http.MethodGet, sdkshimdist.BinPrefix+"checksums.txt")
	if sums.Code != http.StatusOK || !strings.HasPrefix(sums.Header().Get("Content-Type"), "text/plain") || sums.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("checksums.txt 应是 no-store 的纯文本：%d %v", sums.Code, sums.Header())
	}
	want := shimSha("SHIM-darwin-arm64") + "  relaymesh-sdk-agent-darwin-arm64\n" +
		shimSha("SHIM-linux-amd64") + "  relaymesh-sdk-agent-linux-amd64\n"
	if sums.Body.String() != want {
		t.Errorf("校验文件应只含垫片、按名字排序：\n%q\nwant %q", sums.Body.String(), want)
	}
}

// Hub 没带垫片（没有 agent-dist，或目录里只有 hook 与 Agent）：路由给 404，脚本据此说明；绝不借用别的文件。
func TestServeSDKShimWithoutShimsIs404(t *testing.T) {
	onlyOthers := t.TempDir()
	for _, n := range []string{"relaymesh-hook-linux-amd64", "relaymesh-agent-linux-amd64"} {
		if err := os.WriteFile(filepath.Join(onlyOthers, n), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for label, dist := range map[string]string{
		"目录不存在":    filepath.Join(t.TempDir(), "nope"),
		"目录里只有别的类": onlyOthers,
		"空目录":      t.TempDir(),
	} {
		r := shimRouter(dist)
		for _, p := range []string{
			sdkshimdist.BinPrefix + "checksums.txt",
			sdkshimdist.BinPrefix + "relaymesh-sdk-agent-linux-amd64",
		} {
			if w := shimGet(r, http.MethodGet, p); w.Code != http.StatusNotFound {
				t.Errorf("%s %s：want 404 got %d", label, p, w.Code)
			}
		}
		// 安装脚本本身仍然可以下载：它要负责在没有垫片时把话说清楚。
		if w := shimGet(r, http.MethodGet, sdkshimdist.InstallShPath); w.Code != http.StatusOK {
			t.Errorf("%s：安装脚本应始终可下载，got %d", label, w.Code)
		}
	}
}

// 垫片入口与 hook 入口共用一个限流桶：同一个来源地址加起来一分钟 120 次，超过就 429（不分哪一类）。
func TestSDKShimRoutesShareTheHookRateLimiter(t *testing.T) {
	hookLimiter = hookInstallLimiter{}
	t.Cleanup(func() { hookLimiter = hookInstallLimiter{} })
	gin.SetMode(gin.TestMode)
	h := &APIHandler{cfg: &config.Config{AgentDistDir: shimDist(t)}}
	r := gin.New()
	r.GET(sdkshimdist.InstallShPath, h.ServeSDKShimInstallSh)
	r.GET(sdkshimdist.BinPrefix+":name", h.ServeSDKShimBinary)
	r.GET("/hooks/cursor/bin/:name", h.ServeHookBinary)

	// 一半用 hook 入口、一半用垫片入口，把配额用完。
	for i := 0; i < hookInstallRatePerMinute; i++ {
		path := "/hooks/cursor/bin/relaymesh-hook-linux-amd64"
		if i%2 == 1 {
			path = sdkshimdist.BinPrefix + "relaymesh-sdk-agent-linux-amd64"
		}
		if w := shimGet(r, http.MethodGet, path); w.Code != http.StatusOK {
			t.Fatalf("第 %d 次请求应放行，got %d", i+1, w.Code)
		}
	}
	for _, path := range []string{
		sdkshimdist.InstallShPath,
		sdkshimdist.BinPrefix + "relaymesh-sdk-agent-linux-amd64",
		sdkshimdist.BinPrefix + "checksums.txt",
		"/hooks/cursor/bin/relaymesh-hook-linux-amd64",
	} {
		if w := shimGet(r, http.MethodGet, path); w.Code != http.StatusTooManyRequests {
			t.Errorf("%s：配额用完后应 429，got %d", path, w.Code)
		}
	}
	// 非法名字在限流之前就 404（不消耗也不探测配额）。
	if w := shimGet(r, http.MethodGet, sdkshimdist.BinPrefix+"evil.bin"); w.Code != http.StatusNotFound {
		t.Errorf("非法名字应 404，got %d", w.Code)
	}
}

// 走完整的服务端：设了登录密码也不用登录（主机上一条 curl 就能装），响应带 nosniff 与 no-store，
// 脚本里没有任何运行环境的东西。
func TestSDKShimInstallRoutesStayPublicOnTheFullServer(t *testing.T) {
	hookLimiter = hookInstallLimiter{}
	t.Cleanup(func() { hookLimiter = hookInstallLimiter{} })
	dist := shimDist(t)
	srv, _ := newNtfyTestServer(t, func(c *config.Config) {
		c.WebPassword = "a-strong-password"
		c.AgentDistDir = dist
	})
	if code, _, _ := ntfyCall(t, srv, http.MethodGet, "/api/v1/workflows/wf/inbox", nil); code != http.StatusUnauthorized {
		t.Fatalf("前提不成立：设了密码后受保护接口应要求登录，实际 %d", code)
	}
	for _, path := range []string{
		sdkshimdist.InstallShPath,
		sdkshimdist.BinPrefix + "checksums.txt",
		sdkshimdist.BinPrefix + "relaymesh-sdk-agent-linux-amd64",
	} {
		w := httptest.NewRecorder()
		srv.Engine().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s 应可匿名下载: %d %s", path, w.Code, w.Body.String())
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s 应带 nosniff 与 no-store: %v", path, w.Header())
		}
		for _, banned := range []string{"a-strong-password", "ntfy-test-secret", "tok-ntfy"} {
			if strings.Contains(w.Body.String(), banned) {
				t.Fatalf("%s 里不能出现 %q", path, banned)
			}
		}
	}
	// HEAD 路由也注册了（脚本之外，运维常用 HEAD 探活）。
	hw := httptest.NewRecorder()
	srv.Engine().ServeHTTP(hw, httptest.NewRequest(http.MethodHead, sdkshimdist.BinPrefix+"relaymesh-sdk-agent-linux-amd64", nil))
	if hw.Code != http.StatusOK || hw.Header().Get("Content-Length") != "16" {
		t.Fatalf("HEAD 应 200 并带长度：%d %v", hw.Code, hw.Header())
	}
	// 垫片入口不能被拿来读 hook / Agent。
	w := httptest.NewRecorder()
	srv.Engine().ServeHTTP(w, httptest.NewRequest(http.MethodGet, sdkshimdist.BinPrefix+"relaymesh-hook-linux-amd64", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("垫片入口不该放出 hook：%d", w.Code)
	}
}

// /sdk/cursor/ 下没匹配到的路径（含 %2f 穿越写法）不能落进 SPA 兜底页返回 200 text/html：
// 否则 curl -fsSL 一个写错的地址会把整页 HTML 当成「下载成功」。
func TestUnknownSDKShimPathsAre404JSON(t *testing.T) {
	cfg := &config.Config{ProjectID: "p", JWTSecret: "s", MCPToken: "t", FeedbackTimeoutSeconds: 2}
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	spa := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>spa</html>")}}
	srv := NewServer(cfg, st, spa)
	t.Cleanup(func() { srv.Shutdown(context.Background()) })
	for _, path := range []string{
		"/sdk/cursor/bin/..%2f..%2fetc%2fpasswd",
		"/sdk/cursor/bin/%2e%2e/%2e%2e/etc/passwd",
		"/sdk/cursor/unknown",
		"/sdk/cursor/",
		"/sdk/cursor/bin/a/b",
		"/sdk/cursor/install.ps1",
	} {
		w := httptest.NewRecorder()
		srv.Engine().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound || strings.Contains(w.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s 应为 404 JSON，got %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	// 普通前端路由仍走 SPA 兜底。
	w := httptest.NewRecorder()
	srv.Engine().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/some/frontend/route", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "spa") {
		t.Fatalf("SPA 兜底应保持有效，got %d", w.Code)
	}
}
