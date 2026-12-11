package api

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 这组测试守住 #366 的 H1：图片直链是匿名的（网页 <img> 与智能体直链都带不了登录头），
// 链接里的 ?hash= 就是取图凭据。生产上实证过的问题：追加收件箱的编号是连续整数、会话编号只有 32 位随机，
// 而旧接口根本不核对 hash，任何人都能枚举着取到用户发来的截图。

// 1×1 的 PNG。
const gatePNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="

// 带脚本的 SVG：同源下被直接打开会执行脚本，所以必须以附件形式返回并带沙箱 CSP。
var gateSVG = base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(document.domain)</script></svg>`))

const gateNotFoundBody = `{"error":"image not found"}`

func gateSessionWithImages(t *testing.T, st *store.Store, imgs ...model.SessionImage) *model.FeedbackSession {
	t.Helper()
	sess, err := st.CreateFeedbackSession(t.Context(), store.CreateSessionInput{WorkflowID: "wf-gate", Title: "gate", Summary: "s"})
	if err != nil {
		t.Fatalf("创建会话: %v", err)
	}
	if _, err := st.SubmitFeedback(t.Context(), store.SubmitFeedbackInput{SessionID: sess.ID, ResponseText: "img", Images: imgs}); err != nil {
		t.Fatalf("提交带图反馈: %v", err)
	}
	return sess
}

// gateGet 直接请求图片接口；remoteAddr 为空用 httptest 默认来源地址，hdr 是附加的请求头。
func gateGet(srv *Server, target, remoteAddr string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.Engine().ServeHTTP(w, req)
	return w
}

func TestImageGate_HashIsTheCredential(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	sess := gateSessionWithImages(t, st, model.SessionImage{Name: "a.png", Format: "png", Data: gatePNG})
	hash := model.ImageContentHash(gatePNG)
	base := "/api/v1/sessions/" + sess.ID + "/images/0"

	// 正确的哈希：200，响应带上安全头；缓存只允许私有（链接本身就是凭据，不让共享缓存替别人留存）。
	w := gateGet(srv, base+"?hash="+hash, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("带正确哈希应返回 200，实际 %d：%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type 应为 image/png，实际 %q", ct)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("应带 X-Content-Type-Options: nosniff，实际 %q", got)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("图片响应应自带沙箱 CSP，实际 %q", csp)
	}
	cc := w.Header().Get("Cache-Control")
	if !strings.Contains(cc, "private") || strings.Contains(cc, "public") || !strings.Contains(cc, "immutable") {
		t.Fatalf("缓存头应为 private 且不可变，实际 %q", cc)
	}
	etag := w.Header().Get("ETag")
	if etag != `"`+hash+`"` {
		t.Fatalf("ETag 应是带引号的内容哈希，实际 %q", etag)
	}
	if w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("PNG 不应按附件下载，实际 %q", w.Header().Get("Content-Disposition"))
	}

	// 其余一切都是同一个 404：没带哈希、哈希不对、形状不对、会话不存在、序号越界——不暴露「这个编号有没有图」。
	bogus := "0000000000000000"
	if bogus == hash {
		t.Fatal("测试数据巧合")
	}
	cases := map[string]string{
		"缺哈希":        base,
		"空哈希":        base + "?hash=",
		"错误的哈希":      base + "?hash=" + bogus,
		"只给了正确哈希的前缀": base + "?hash=" + hash[:8],
		"正确哈希多一位":    base + "?hash=" + hash + "0",
		"哈希过长":       base + "?hash=" + strings.Repeat("a", 65),
		"哈希含路径字符":    base + "?hash=../../etc/passwd",
		"哈希含空字节":     base + "?hash=%00%00%00%00%00%00%00%00",
		"不存在的会话":     "/api/v1/sessions/sess-00000000/images/0?hash=" + hash,
		"序号越界":       "/api/v1/sessions/" + sess.ID + "/images/3?hash=" + hash,
		"不存在的追加消息":   "/api/v1/sessions/inbox-987654/images/0?hash=" + hash,
	}
	for name, target := range cases {
		got := gateGet(srv, target, "", nil)
		if got.Code != http.StatusNotFound {
			t.Fatalf("%s：应返回 404，实际 %d", name, got.Code)
		}
		if body := strings.TrimSpace(got.Body.String()); body != gateNotFoundBody {
			t.Fatalf("%s：404 的内容必须与其它未命中完全一致，实际 %s", name, body)
		}
		if strings.HasPrefix(got.Header().Get("Content-Type"), "image/") {
			t.Fatalf("%s：未命中不能返回图片类型，实际 %q", name, got.Header().Get("Content-Type"))
		}
	}

	// 条件请求：正确的哈希 + ETag 命中才是 304；带着正确的 ETag 却没有哈希，不能靠 304 探测到图片存在。
	inm := map[string]string{"If-None-Match": etag}
	if got := gateGet(srv, base+"?hash="+hash, "", inm); got.Code != http.StatusNotModified {
		t.Fatalf("哈希与 ETag 都正确应返回 304，实际 %d", got.Code)
	}
	if got := gateGet(srv, base, "", inm); got.Code != http.StatusNotFound {
		t.Fatalf("没有哈希时即使 ETag 正确也应 404，实际 %d", got.Code)
	}
	if got := gateGet(srv, base+"?hash="+bogus, "", inm); got.Code != http.StatusNotFound {
		t.Fatalf("哈希不对时即使 ETag 正确也应 404，实际 %d", got.Code)
	}

	// 没有登录绕过：图片直链本来就是匿名的，带上什么登录头都不能替代哈希。
	if got := gateGet(srv, base, "", map[string]string{"Authorization": "Bearer anything"}); got.Code != http.StatusNotFound {
		t.Fatalf("带登录头也不能免哈希，实际 %d", got.Code)
	}
}

// 服务端自己生成的链接必须能通过这道门：列表接口返回的 URL 直接请求就能取到图。
func TestImageGate_LinksIssuedByServerPassTheGate(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	sess := gateSessionWithImages(t, st,
		model.SessionImage{Name: "a.png", Format: "png", Data: gatePNG},
		model.SessionImage{Name: "b.png", Format: "png", Data: "data:image/png;base64," + gatePNG, Hash: "feedfacecafe0123"},
	)
	w := gateGet(srv, "/api/v1/workflows/wf-gate/sessions", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("会话列表: %d %s", w.Code, w.Body.String())
	}
	body := decodeBody(t, w)
	sessions, _ := body["sessions"].([]any)
	var urls []string
	for _, s := range sessions {
		m, _ := s.(map[string]any)
		if m["session_id"] != sess.ID {
			continue
		}
		imgs, _ := m["images"].([]any)
		for _, im := range imgs {
			if u, _ := im.(map[string]any)["url"].(string); u != "" {
				urls = append(urls, u)
			}
		}
	}
	if len(urls) != 2 {
		t.Fatalf("列表里应给出两张图片的链接，实际 %v", urls)
	}
	if !strings.HasSuffix(urls[1], "?hash=feedfacecafe0123") {
		t.Fatalf("已经存了哈希的图片，链接应使用存的哈希，实际 %s", urls[1])
	}
	for i, u := range urls {
		if got := gateGet(srv, u, "", nil); got.Code != http.StatusOK {
			t.Fatalf("第 %d 张图片的链接 %s 应能直接取到图，实际 %d", i, u, got.Code)
		}
	}
}

func TestImageGate_SVGIsServedAsSandboxedAttachment(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	sess := gateSessionWithImages(t, st, model.SessionImage{Name: "x.svg", Format: "svg", Data: gateSVG})
	w := gateGet(srv, "/api/v1/sessions/"+sess.ID+"/images/0?hash="+model.ImageContentHash(gateSVG), "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("SVG 应能取到，实际 %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Fatalf("Content-Type 应为 image/svg+xml，实际 %q", ct)
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("SVG 应按附件返回（直接打开地址时不渲染脚本），实际 %q", cd)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("SVG 响应应带沙箱 CSP，实际 %q", csp)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("SVG 响应应带 nosniff")
	}
}

// 紧急回退开关：RELAYMESH_IMAGE_LEGACY_ANON=true 恢复旧行为（不核对哈希），给还没来得及换链接的旧智能体留退路。
func TestImageGate_LegacySwitchRestoresHashlessLinks(t *testing.T) {
	srv, st := newNtfyTestServer(t, func(c *config.Config) { c.ImageLegacyAnon = true })
	sess := gateSessionWithImages(t, st, model.SessionImage{Name: "a.png", Format: "png", Data: gatePNG})
	base := "/api/v1/sessions/" + sess.ID + "/images/0"
	for name, target := range map[string]string{
		"没带哈希":   base,
		"哈希不对":   base + "?hash=0000000000000000",
		"带了正确哈希": base + "?hash=" + model.ImageContentHash(gatePNG),
	} {
		if got := gateGet(srv, target, "", nil); got.Code != http.StatusOK {
			t.Fatalf("回退开关打开时 %s 也应 200，实际 %d", name, got.Code)
		}
	}
	// 开关只放宽哈希：不存在的会话照旧 404。
	if got := gateGet(srv, "/api/v1/sessions/sess-00000000/images/0", "", nil); got.Code != http.StatusNotFound {
		t.Fatalf("不存在的会话应 404，实际 %d", got.Code)
	}
}

// 未命中限额：只数没取到图的请求，超限回 429；取到图的不占名额，也不受它影响。
func TestImageGate_MissLimiter(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	sess := gateSessionWithImages(t, st, model.SessionImage{Name: "a.png", Format: "png", Data: gatePNG})
	base := "/api/v1/sessions/" + sess.ID + "/images/0"
	good := base + "?hash=" + model.ImageContentHash(gatePNG)
	bad := base + "?hash=0000000000000000"
	addr := "198.51.100.7:4000"

	for i := 0; i < imageMissPerIPPerMin; i++ {
		if got := gateGet(srv, bad, addr, nil); got.Code != http.StatusNotFound {
			t.Fatalf("第 %d 次未命中还在额度内，应是 404，实际 %d", i+1, got.Code)
		}
	}
	over := gateGet(srv, bad, addr, nil)
	if over.Code != http.StatusTooManyRequests || over.Header().Get("Retry-After") == "" {
		t.Fatalf("超出单个来源地址的额度应回 429 并带 Retry-After，实际 %d / %q", over.Code, over.Header().Get("Retry-After"))
	}
	// 合法链接不受影响：同一个出口地址后面可能还有正常用户。
	if got := gateGet(srv, good, addr, nil); got.Code != http.StatusOK {
		t.Fatalf("超限地址上的合法链接仍应 200，实际 %d", got.Code)
	}
	// 其它来源地址不受影响。
	if got := gateGet(srv, bad, "198.51.100.8:4000", nil); got.Code != http.StatusNotFound {
		t.Fatalf("其它来源地址的第一次未命中应是 404，实际 %d", got.Code)
	}
}

func TestImageGate_GlobalMissBudget(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	sess := gateSessionWithImages(t, st, model.SessionImage{Name: "a.png", Format: "png", Data: gatePNG})
	base := "/api/v1/sessions/" + sess.ID + "/images/0"
	good := base + "?hash=" + model.ImageContentHash(gatePNG)
	bad := base + "?hash=0000000000000000"

	// 每个地址只用一次：单地址额度远没到，把全站额度一点点耗尽（分散在很多地址上的扫描）。
	for i := 0; i < imageMissGlobalPerMin; i++ {
		addr := fmt.Sprintf("100.64.%d.%d:4000", i/200, i%200+1)
		if got := gateGet(srv, bad, addr, nil); got.Code != http.StatusNotFound {
			t.Fatalf("第 %d 次未命中还在全站额度内，应是 404，实际 %d", i+1, got.Code)
		}
	}
	if got := gateGet(srv, bad, "100.65.0.1:4000", nil); got.Code != http.StatusTooManyRequests {
		t.Fatalf("全站未命中额度用完后，新地址的未命中也应回 429，实际 %d", got.Code)
	}
	if got := gateGet(srv, good, "100.65.0.2:4000", nil); got.Code != http.StatusOK {
		t.Fatalf("全站额度用完后合法链接仍应 200，实际 %d", got.Code)
	}
}

// 存进来的哈希是客户端自报的（网页端上传时自带，草稿图片接口也只截断长度），形状再怪也不能留出一把弱凭据：
// 太短的存值被忽略，服务端按正文现算；服务端发出去的链接用的就是现算的值，照样能取到图。
func TestImageGate_WeakStoredHashIsNotACredential(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	sess := gateSessionWithImages(t, st, model.SessionImage{Name: "a.png", Format: "png", Data: gatePNG, Hash: "a"})
	base := "/api/v1/sessions/" + sess.ID + "/images/0"

	if got := gateGet(srv, base+"?hash=a", "", nil); got.Code != http.StatusNotFound {
		t.Fatalf("太短的存值不能当凭据，实际 %d", got.Code)
	}
	if got := gateGet(srv, base+"?hash=aaaaaaaa", "", nil); got.Code != http.StatusNotFound {
		t.Fatalf("凭空猜的值不能取到图，实际 %d", got.Code)
	}
	if got := gateGet(srv, base+"?hash="+model.ImageContentHash(gatePNG), "", nil); got.Code != http.StatusOK {
		t.Fatalf("按正文现算的哈希应能取到图，实际 %d", got.Code)
	}

	// 列表接口发出的链接用的正是现算的值。
	w := gateGet(srv, "/api/v1/workflows/wf-gate/sessions", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), base+"?hash="+model.ImageContentHash(gatePNG)) {
		t.Fatalf("列表里的链接应使用现算的哈希：%d %s", w.Code, w.Body.String())
	}
}
