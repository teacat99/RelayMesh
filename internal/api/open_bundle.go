package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// 会话切换的「合并请求」（#365 三期 S9）：GET /api/v1/workflows/:workflow_id/open-bundle
//
// 背景：切到一个会话，页面要同时取十几个只属于这个工作流的小接口（文档目录、提示词、所属项目、草稿、草稿图片、确认项与确认看板、
// 任务进展、检查点、收件箱、分支动态……）。它们各自一个请求，其中八个还是「重 GET」，页面一侧的并发闸（resilience.ts，同时 3 个）
// 会把它们排成一波一波地发。这个接口让页面把同一个工作流的这些请求打成一个包，服务端在内部并发地各跑一遍，把每一份的状态码、
// ETag 与正文放进同一个响应里回来。
//
// 做法：**不重写任何业务逻辑**。每一份都是用一个合成的 GET 请求走一遍整个 Gin 引擎（鉴权、分道、条件请求、各自的 handler 全部照常），
// 所以每一份的正文、状态码、ETag 与单独请求逐项一致，认证与授权也与单独请求完全相同；包本身只做「并发 + 打包」。
//
// 请求：查询参数 q = JSON 数组，每项 {"p":"<子路径>[?<查询串>]","e":"<页面手里的 ETag，没有就不写>"}。
//   - 子路径只认 bundleParts 白名单（相对 /api/v1/workflows/:workflow_id/ 的固定名字），一项不合法整个请求 400——不做「部分接受」，
//     调用方的 bug 要在第一次就暴露；查询串原样转给对应的接口，由它自己校验；
//   - 最多 bundleMaxParts 项；ETag 非空时作为这一项的 If-None-Match，内容没变这一项回 304、没有正文。
//
// 响应：{"v":1,"parts":[{"s":200,"e":"<ETag>","b":"<正文的 JSON 文本>"},{"s":304,"e":"<ETag>"},{"s":503,"ra":"3"}, …]}，与请求同序。
//   - s = 这一项的 HTTP 状态码；e = ETag（接口没有就省略）；ra = Retry-After（只在有的时候）；
//     b = 正文，只在 200 时给，是接口原样输出的 JSON 文本（作为字符串放进来，保证是合法 JSON）——页面把它原样交给 axios，每个调用方各解析一份，
//     不需要「解析整个包 → 再序列化每一项」；
//   - 任何一项失败都不影响其他项（状态码 ≠ 200 / 304 的页面会自己再单独请求一次，沿用单独请求的重试与报错）；
//   - 响应本身 Cache-Control: no-store：每一项的「是否变了」由 ETag 说了算，页面自己留着各项的正文。
//
// 与重接口分道（lane.go）的关系：这个接口本身不是重 GET——它只是调度者，不占分道名额；它内部发出的每一项各自照常过分道。
// 如果它自己占名额、里面的项再各占一个，几个页面同时打开就会互相占着名额等对方（死锁到超时），所以它不在 heavyGETRoutes 里
// （lane_test.go 的 TestLaneHeavyListExcludesOpenBundle 守着）。

const (
	bundleVersion       = 1
	bundleMaxParts      = 16
	bundleMaxQueryParam = 6 << 10 // 参数 q 的字节上限
	bundleMaxSubQuery   = 512     // 单项查询串的字节上限
	bundleMaxETag       = 128
	bundleMaxPartBytes  = 2 << 20 // 单项正文上限；超过的这一项回 413，页面自己再单独请求
	bundleMaxTotalBytes = 6 << 20 // 整个包的正文上限
	bundleConcurrency   = 4       // 包内同时在跑的项数
	bundleTimeout       = 30 * time.Second

	// bundleChildHeader 标记「这是包内部发出的子请求」：子请求不允许再发包（白名单里本来就没有 open-bundle，这是第二道保险）。
	bundleChildHeader = "X-Rm-Bundle-Child"
)

// bundleParts 是可以进包的子路径（相对 /api/v1/workflows/:workflow_id/）。只收「按工作流取的小接口 + JSON 正文 + 页面切换时都要取」的：
// 会话整表（很大、有自己的缓存与条件请求、还有依赖它的 bodies）、任务清单（按任务板缓存）、终端相关接口（自带解锁闸门）都不收。
// phase（工作流阶段：几百字节、纯读、没有 ETag）是 S11 加进来的：切回已看过的会话时，大部分接口已被按板缓存与 ETag 挡掉，
// 它是少数每次切换都要单独发的小请求之一，并进包后回看又少一个请求。
var bundleParts = map[string]struct{}{
	"docs":           {},
	"phase":          {},
	"prompts":        {},
	"project":        {},
	"drafts":         {},
	"draft-images":   {},
	"confirms":       {},
	"confirms/board": {},
	"work-updates":   {},
	"checkpoints":    {},
	"inbox":          {},
	"branch-feed":    {},
}

type bundleReq struct {
	P string `json:"p"`
	E string `json:"e,omitempty"`
}

type bundlePart struct {
	S  int    `json:"s"`
	E  string `json:"e,omitempty"`
	RA string `json:"ra,omitempty"`
	B  string `json:"b,omitempty"` // 正文的原始 JSON 文本（字符串）：页面原样交给 axios 各自解析，不用再「解析 → 再序列化」
}

type bundleResp struct {
	V     int          `json:"v"`
	Parts []bundlePart `json:"parts"`
}

// parseBundleRequest 解析并校验参数 q；任何一项不合法都返回错误（整个请求 400）。
func parseBundleRequest(raw string) ([]bundleReq, error) {
	if raw == "" {
		return nil, errors.New("缺少参数 q")
	}
	if len(raw) > bundleMaxQueryParam {
		return nil, fmt.Errorf("参数 q 太长（上限 %d 字节）", bundleMaxQueryParam)
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var reqs []bundleReq
	if err := dec.Decode(&reqs); err != nil {
		return nil, fmt.Errorf("参数 q 不是合法的请求列表：%v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("参数 q 后面还有多余的内容")
	}
	if len(reqs) == 0 {
		return nil, errors.New("请求列表为空")
	}
	if len(reqs) > bundleMaxParts {
		return nil, fmt.Errorf("一次最多 %d 项", bundleMaxParts)
	}
	for i, r := range reqs {
		if err := validateBundleReq(r); err != nil {
			return nil, fmt.Errorf("第 %d 项：%v", i+1, err)
		}
	}
	return reqs, nil
}

func validateBundleReq(r bundleReq) error {
	name, query, _ := strings.Cut(r.P, "?")
	if _, ok := bundleParts[name]; !ok {
		return fmt.Errorf("不支持的子路径 %q", truncateForError(name))
	}
	if len(query) > bundleMaxSubQuery {
		return fmt.Errorf("查询串太长（上限 %d 字节）", bundleMaxSubQuery)
	}
	// 查询串必须已经是 URL 编码过的可打印 ASCII：不收空白、控制字符、井号（片段）。保证拼出来的地址不会被解析成别的东西
	for i := 0; i < len(query); i++ {
		if b := query[i]; b <= 0x20 || b >= 0x7f || b == '#' {
			return errors.New("查询串里有不允许的字符")
		}
	}
	if _, err := url.ParseQuery(query); err != nil {
		return fmt.Errorf("查询串不合法：%v", err)
	}
	if len(r.E) > bundleMaxETag {
		return errors.New("ETag 太长")
	}
	for i := 0; i < len(r.E); i++ {
		if b := r.E[i]; b < 0x20 || b >= 0x7f {
			return errors.New("ETag 里有不允许的字符")
		}
	}
	return nil
}

func truncateForError(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}

// bundleCapture 是内部子请求的响应收集器：只收状态码、头与正文（超过上限不再收，标记 over）。
type bundleCapture struct {
	header http.Header
	status int
	buf    bytes.Buffer
	limit  int
	over   bool
}

func newBundleCapture(limit int) *bundleCapture {
	return &bundleCapture{header: http.Header{}, limit: limit}
}

func (w *bundleCapture) Header() http.Header { return w.header }

func (w *bundleCapture) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *bundleCapture) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.over {
		return len(p), nil
	}
	if w.buf.Len()+len(p) > w.limit {
		w.over = true
		w.buf.Reset()
		return len(p), nil
	}
	return w.buf.Write(p)
}

// Flush 是空操作：gin 的 ResponseWriter 在个别路径上会断言 http.Flusher，收集器没有「已经发给对端」这回事。
func (w *bundleCapture) Flush() {}

// GetOpenBundle 实现 GET /api/v1/workflows/:workflow_id/open-bundle，见文件头注释。
func (h *APIHandler) GetOpenBundle(c *gin.Context) {
	if h.bundleEngine == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "合并请求未启用"})
		return
	}
	if c.GetHeader(bundleChildHeader) != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "合并请求不能嵌套"})
		return
	}
	reqs, err := parseBundleRequest(c.Query("q"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	workflowID := c.Param("workflow_id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), bundleTimeout)
	defer cancel()

	parts := make([]bundlePart, len(reqs))
	var total atomic.Int64
	sem := make(chan struct{}, bundleConcurrency)
	var wg sync.WaitGroup
loop:
	for i := range reqs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			// 对端走了 / 超时：没开始的项一律记成超时，已经在跑的等它们自己结束
			for j := i; j < len(reqs); j++ {
				parts[j] = bundlePart{S: http.StatusGatewayTimeout}
			}
			break loop
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			parts[i] = h.runBundlePart(ctx, c.Request, workflowID, reqs[i], &total)
		}(i)
	}
	wg.Wait()

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, bundleResp{V: bundleVersion, Parts: parts})
}

// runBundlePart 用一个合成的 GET 请求把引擎走一遍，收下这一项的状态码、ETag 与正文。
func (h *APIHandler) runBundlePart(ctx context.Context, outer *http.Request, workflowID string, r bundleReq, total *atomic.Int64) (part bundlePart) {
	defer func() {
		if crash := recover(); crash != nil {
			part = bundlePart{S: http.StatusInternalServerError}
		}
	}()
	name, query, _ := strings.Cut(r.P, "?")
	target := "/api/v1/workflows/" + url.PathEscape(workflowID) + "/" + name
	if query != "" {
		target += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return bundlePart{S: http.StatusBadRequest}
	}
	// 只带「认证与身份」相关的头：与外层请求同一个人、同一个来源；不带 Accept-Encoding（正文要原样收下，压缩由外层做）
	for _, k := range []string{"Authorization", "X-Terminal-Unlock", "X-Forwarded-For", "X-Real-Ip", "X-Forwarded-Proto", "User-Agent"} {
		if v := outer.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set(bundleChildHeader, "1")
	if r.E != "" {
		req.Header.Set("If-None-Match", r.E)
	}
	req.RemoteAddr = outer.RemoteAddr
	req.Host = outer.Host
	req.TLS = outer.TLS

	rec := newBundleCapture(bundleMaxPartBytes)
	h.bundleEngine.ServeHTTP(rec, req)

	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	part = bundlePart{S: status, E: rec.header.Get("ETag")}
	if ra := rec.header.Get("Retry-After"); ra != "" && len(ra) <= 32 {
		part.RA = ra
	}
	if status != http.StatusOK {
		return part
	}
	if rec.over {
		return bundlePart{S: http.StatusRequestEntityTooLarge}
	}
	body := bytes.TrimSpace(rec.buf.Bytes())
	if !strings.HasPrefix(strings.ToLower(rec.header.Get("Content-Type")), "application/json") || !json.Valid(body) {
		return bundlePart{S: http.StatusBadGateway}
	}
	if total.Add(int64(len(body))) > bundleMaxTotalBytes {
		return bundlePart{S: http.StatusRequestEntityTooLarge}
	}
	part.B = string(body)
	return part
}
