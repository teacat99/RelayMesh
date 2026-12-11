package bridgeinst

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// oddServer 起一个按自定义处理函数回应的假服务器，返回指向它的配置（API 与发布页都指向它）。
func oddServer(t *testing.T, h http.HandlerFunc) Config {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := Config{
		StateDir: t.TempDir(), APIBase: srv.URL, ReleaseBase: srv.URL + "/cursor/sdk-bridge/releases",
		OfficialHosts: []string{"127.0.0.1"}, AllowHTTP: true, APITimeout: 2 * time.Second, RetryBackoff: -1,
	}
	return c.withDefaults()
}

func TestLatestReleaseViaAPI(t *testing.T) {
	plat := hostPlatKey(t)
	arch := []byte("some-archive-bytes")
	g := newFakeGH(t, "9.9.9", arch)
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	rel, err := c.latestRelease(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "9.9.9" || rel.Tag != "v9.9.9" || rel.Via != "api" {
		t.Fatalf("发布信息不对：%+v", rel)
	}
	a, ok := rel.Assets[AssetName(plat)]
	if !ok || a.Digest != "sha256:"+sha256Hex(arch) || a.Size != int64(len(arch)) {
		t.Errorf("本平台的附件信息不对：%+v", a)
	}
	if len(rel.Assets) != 4 {
		t.Errorf("四个平台的附件都该列出，实际 %d 个", len(rel.Assets))
	}
}

func TestLatestReleaseFallsBackToRedirectWhenAPIFails(t *testing.T) {
	for name, tweak := range map[string]func(*fakeGH){
		"限额（403 + Remaining 0）": func(g *fakeGH) { g.APILimit = true },
		"服务端错误（500）":            func(g *fakeGH) { g.APIStatus = 500 },
		"被拒绝（403 无限额头）":         func(g *fakeGH) { g.APIStatus = 403 },
	} {
		t.Run(name, func(t *testing.T) {
			g := newFakeGH(t, "9.9.9", []byte("x"))
			tweak(g)
			c, _ := g.config(t, t.TempDir())
			rel, err := c.withDefaults().latestRelease(ctxT(t))
			if err != nil {
				t.Fatalf("退路应当能取到标签：%v", err)
			}
			if rel.Version != "9.9.9" || rel.Via != "redirect" || len(rel.Assets) != 0 {
				t.Errorf("退路的结果不对：%+v", rel)
			}
		})
	}
}

func TestLatestReleaseBothPathsFail(t *testing.T) {
	g := newFakeGH(t, "9.9.9", []byte("x"))
	g.APILimit = true
	c, _ := g.config(t, t.TempDir())
	c.ReleaseBase = "http://127.0.0.1:1/cursor/sdk-bridge/releases" // 退路也不通
	_, err := c.withDefaults().latestRelease(ctxT(t))
	if CodeOf(err) != CodeRateLimited {
		t.Fatalf("以 API 的原因为主，应当 rate_limited，得到 %v", err)
	}
	for _, want := range []string{"60 次", "分钟后恢复", "退路"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息里应当有 %q：%s", want, err.Error())
		}
	}
}

func TestReleaseByVersion(t *testing.T) {
	g := newFakeGH(t, "9.9.9", []byte("x"))
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	rel, err := c.releaseByVersion(ctxT(t), "9.9.9")
	if err != nil || rel.Version != "9.9.9" || rel.Via != "api" {
		t.Fatalf("取指定版本：%+v %v", rel, err)
	}
	if _, err := c.releaseByVersion(ctxT(t), "1.2.3"); CodeOf(err) != CodeVersionNotFound {
		t.Errorf("没有的版本应当 version_not_found，得到 %v", err)
	}
	// 预发布：latest 不收（退到重定向取到正式版标签），指定版本可以。
	g.Prerelease = true
	if rel, err := c.releaseByVersion(ctxT(t), "9.9.9"); err != nil || rel.Version != "9.9.9" {
		t.Errorf("指定预发布版本应当可以：%+v %v", rel, err)
	}
	if rel, err := c.latestRelease(ctxT(t)); err != nil || rel.Via != "redirect" {
		t.Errorf("latest 遇到预发布应当退到重定向：%+v %v", rel, err)
	}
}

func TestReleaseOddResponses(t *testing.T) {
	g := newFakeGH(t, "9.9.9", []byte("x"))
	g.TagName = "nightly-build"
	c, _ := g.config(t, t.TempDir())
	if _, err := c.withDefaults().releaseByVersion(ctxT(t), "9.9.9"); CodeOf(err) != CodeBadPackage {
		t.Errorf("标签不是 X.Y.Z 应当 bad_package，得到 %v", err)
	}
	notJSON := oddServer(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "<html>captive portal</html>") })
	if _, err := notJSON.releaseByVersion(ctxT(t), "1.0.0"); CodeOf(err) != CodeBadPackage {
		t.Errorf("响应不是 JSON 应当 bad_package，得到 %v", err)
	}
	huge := oddServer(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, strings.Repeat("a", maxJSONBody+10)) })
	if _, err := huge.releaseByVersion(ctxT(t), "1.0.0"); CodeOf(err) != CodeBadPackage {
		t.Errorf("响应过大应当 bad_package，得到 %v", err)
	}
	draft := oddServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"tag_name":"v1.0.0","draft":true,"assets":[]}`)
	})
	if _, err := draft.releaseByVersion(ctxT(t), "1.0.0"); CodeOf(err) != CodeVersionNotFound {
		t.Errorf("草稿发布应当 version_not_found，得到 %v", err)
	}
	// 非法版本号进不了 URL。
	if _, err := c.withDefaults().releaseByVersion(ctxT(t), "../../x"); err == nil {
		t.Error("路径穿越式的版本号不该发出请求")
	}
}

func TestLatestTagByRedirectChecks(t *testing.T) {
	// 跳转到白名单之外的主机。
	evil := oddServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/cursor/sdk-bridge/releases/tag/v6.6.6", http.StatusFound)
	})
	if _, err := evil.latestTagByRedirect(ctxT(t)); CodeOf(err) != CodeBadPackage || !strings.Contains(err.Error(), "白名单") {
		t.Errorf("跳到白名单之外应当拒绝：%v", err)
	}
	// 跳转里没有标签。
	noTag := oddServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/cursor/sdk-bridge/releases", http.StatusFound)
	})
	if _, err := noTag.latestTagByRedirect(ctxT(t)); CodeOf(err) != CodeBadPackage {
		t.Errorf("没有标签应当 bad_package：%v", err)
	}
	// 不是跳转。
	plain := oddServer(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })
	if _, err := plain.latestTagByRedirect(ctxT(t)); CodeOf(err) != CodeNoNetwork {
		t.Errorf("没有跳转应当 no_network：%v", err)
	}
	// 标签写法不对 / 带路径穿越。
	for _, tag := range []string{"nightly", "..%2F..%2Fx", "v1.2"} {
		tag := tag
		c := oddServer(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/cursor/sdk-bridge/releases/tag/"+tag, http.StatusFound)
		})
		if _, err := c.latestTagByRedirect(ctxT(t)); err == nil {
			t.Errorf("标签 %q 不该被接受", tag)
		}
	}
}

func TestResetHint(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	h := http.Header{}
	h.Set("X-RateLimit-Reset", fmt.Sprint(now.Add(25*time.Minute).Unix()))
	if got := resetHint(h, now); !strings.Contains(got, "25 分钟") {
		t.Errorf("resetHint = %q", got)
	}
	h.Set("X-RateLimit-Reset", fmt.Sprint(now.Add(-time.Hour).Unix()))
	if got := resetHint(h, now); !strings.Contains(got, "1 分钟") {
		t.Errorf("已过期的重置时间也至少说 1 分钟：%q", got)
	}
	if got := resetHint(http.Header{}, now); got != "" {
		t.Errorf("没有头就不说：%q", got)
	}
}
