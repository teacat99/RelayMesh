package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 浏览器自报的崩溃（#290）：浏览器（Chrome / Edge ≥ 96）在渲染进程崩溃、内存不足或无响应之后，会按首页响应头
// Reporting-Endpoints 里登记的地址，把一份「崩溃通知」POST 回来（Reporting API 的 crash 报告）。页面本身来不及做任何事的那种崩溃，
// 这是唯一能从浏览器侧拿到原因的办法。
//
// 它是没有登录也能写的入口（浏览器发送时不带登录令牌），所以收得很克制：
//   - 只收 type = crash 的报告，其余（弃用提醒、干预提醒……）直接丢弃；
//   - 请求体最多 browserDiagMaxBody 字节，一次最多处理 browserDiagMaxPerRequest 条；
//   - 字段全部走白名单、截短，不存原文；网址只留「主机 + 路径 + wf 参数」；
//   - 全站每分钟 browserDiagGlobalPerMin 条、同一个来源地址每分钟 browserDiagPerIPPerMin 条，超出的静默丢弃；
//   - 库里最多留 store.BrowserCrashKeep 条，且与页面自己交来的上报分开计数（见 store/page_diag.go）；
//   - 设置里有总开关（默认开）：关掉之后首页不再带响应头、入口也不再入库。
//
// 这是排障用的诊断设施，和 page_diag.go 一起：用户复测稳定后决定保留（#5190），之后出问题还用它采集。

const (
	// browserDiagPath 是 Reporting-Endpoints 里登记的地址（以斜杠开头的同源路径）。
	browserDiagPath = "/api/v1/diag/browser-reports"

	browserDiagMaxBody       = 8 << 10
	browserDiagMaxPerRequest = 5
	browserDiagGlobalPerMin  = 30
	browserDiagPerIPPerMin   = 10

	browserDiagMaxStack    = 4096
	browserDiagMaxURL      = 300
	browserDiagMaxUA       = 256
	browserDiagMaxAPIPairs = 12
	browserDiagMaxKeyLen   = 64
	browserDiagMaxValLen   = 512
	browserDiagMaxExtra    = 10
	browserDiagMaxWf       = 80
)

// windowLimiter 是最朴素的固定窗口计数器：全站一个、每个来源地址一个。只在内存里，重启清零。
type windowLimiter struct {
	mu        sync.Mutex
	window    time.Duration
	globalMax int
	keyMax    int
	global    windowCount
	keys      map[string]*windowCount
	now       func() time.Time
}

type windowCount struct {
	start time.Time
	n     int
}

func newWindowLimiter(window time.Duration, globalMax, keyMax int) *windowLimiter {
	return &windowLimiter{window: window, globalMax: globalMax, keyMax: keyMax, keys: map[string]*windowCount{}, now: time.Now}
}

// allow 记一次请求并回答能不能收：全站与这个来源地址的窗口都没满才收；被拒绝的请求不占名额。
func (l *windowLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.global.start) >= l.window {
		l.global = windowCount{start: now}
	}
	kc := l.keys[key]
	if kc == nil || now.Sub(kc.start) >= l.window {
		if len(l.keys) > 512 { // 来源地址太多（多半是被人扫）：清掉已经过期的窗口，防止表无限长大
			for k, v := range l.keys {
				if now.Sub(v.start) >= l.window {
					delete(l.keys, k)
				}
			}
		}
		kc = &windowCount{start: now}
		l.keys[key] = kc
	}
	if l.global.n >= l.globalMax || kc.n >= l.keyMax {
		return false
	}
	l.global.n++
	kc.n++
	return true
}

// browserDiagState 是浏览器自报崩溃入口的内存状态（限流器）；零值可用，第一次用到时才创建。
type browserDiagState struct {
	once    sync.Once
	limiter *windowLimiter
}

func (s *browserDiagState) get() *windowLimiter {
	s.once.Do(func() {
		s.limiter = newWindowLimiter(time.Minute, browserDiagGlobalPerMin, browserDiagPerIPPerMin)
	})
	return s.limiter
}

// reportingIn 是 Reporting API 一条报告的外壳（规范里的 type / age / url / user_agent / body）。
type reportingIn struct {
	Type      string          `json:"type"`
	Age       json.Number     `json:"age"`
	URL       string          `json:"url"`
	UserAgent string          `json:"user_agent"`
	Body      json.RawMessage `json:"body"`
}

// crashBodyIn 是 crash 报告的 body。字段按规范与 Chromium 的实现取（reason / stack / is_top_level / visibility_state / crash_report_api），
// 其余字段不收，只把名字记下来（extra_keys），好让人发现「浏览器多发了什么」。
type crashBodyIn struct {
	Reason          *string        `json:"reason"`
	Stack           *string        `json:"stack"`
	IsTopLevel      *bool          `json:"is_top_level"`
	VisibilityState *string        `json:"visibility_state"`
	CrashReportAPI  map[string]any `json:"crash_report_api"`
}

var crashBodyKnown = map[string]bool{"reason": true, "stack": true, "is_top_level": true, "visibility_state": true, "crash_report_api": true}

// truncRunes 把字符串按字符数截短（不会切坏多字节字符），顺便去掉控制字符（换行与制表符保留给调用栈）。
func truncRunes(s string, max int, keepNewlines bool) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= max {
			break
		}
		if r == utf8.RuneError || (r < 0x20 && !(keepNewlines && (r == '\n' || r == '\t'))) || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// sanitizeReportURL 只留「协议 + 主机 + 路径」，以及 wf 参数（崩溃发生在哪个会话里）；其余查询串与片段都丢掉。解析不了或不是 http(s) 就返回空。
func sanitizeReportURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	out := u.Scheme + "://" + u.Host + u.EscapedPath()
	if wf := strings.TrimSpace(u.Query().Get("wf")); wf != "" {
		out += "?wf=" + url.QueryEscape(truncRunes(wf, browserDiagMaxWf, false))
	}
	return truncRunes(out, browserDiagMaxURL, false)
}

// sanitizeReasonString 把浏览器给的 reason 收敛成固定几种：oom / unresponsive / unspecified（没给）/ other:<短标记>。
func sanitizeReasonString(p *string) string {
	if p == nil || strings.TrimSpace(*p) == "" {
		return "unspecified"
	}
	v := strings.ToLower(strings.TrimSpace(*p))
	switch v {
	case "oom", "unresponsive":
		return v
	}
	var b strings.Builder
	for _, r := range v {
		if b.Len() >= 24 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "other"
	}
	return "other:" + b.String()
}

// apiValueString 把 crash_report_api 里的值收敛成短字符串：字符串 / 数字 / 布尔收下，其余（嵌套对象等）丢掉。
func apiValueString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return truncRunes(t, browserDiagMaxValLen, false), true
	case bool:
		return fmt.Sprint(t), true
	case float64:
		return fmt.Sprint(t), true
	}
	return "", false
}

// buildBrowserCrash 把一条 crash 报告整理成要入库的记录；不是 crash、body 不是对象时返回 ok = false。
func buildBrowserCrash(in reportingIn, headerUA string, now time.Time) (rec *model.PageDiagReport, ok bool) {
	if strings.ToLower(strings.TrimSpace(in.Type)) != "crash" {
		return nil, false
	}
	var body crashBodyIn
	var rawBody map[string]json.RawMessage
	if len(in.Body) > 0 && string(in.Body) != "null" {
		if err := json.Unmarshal(in.Body, &rawBody); err != nil {
			return nil, false
		}
		// 字段类型对不上（比如 reason 不是字符串）时不丢整条：Unmarshal 遇到类型错误会继续解后面的字段，能解析多少收多少
		_ = json.Unmarshal(in.Body, &body)
	}

	payload := map[string]any{
		"v":           1,
		"source":      "reporting-api",
		"received_at": now.UTC().Format(time.RFC3339),
		"url":         sanitizeReportURL(in.URL),
		"reason":      sanitizeReasonString(body.Reason),
	}
	if age, err := in.Age.Float64(); err == nil && age >= 0 && age < 7*24*3600*1000 {
		payload["age_ms"] = int64(age)
	}
	if body.IsTopLevel != nil {
		payload["is_top_level"] = *body.IsTopLevel
	}
	if body.VisibilityState != nil {
		switch v := strings.ToLower(strings.TrimSpace(*body.VisibilityState)); v {
		case "visible", "hidden", "prerender":
			payload["visibility_state"] = v
		}
	}
	if body.Stack != nil && strings.TrimSpace(*body.Stack) != "" {
		payload["stack"] = truncRunes(*body.Stack, browserDiagMaxStack, true)
	}
	if len(body.CrashReportAPI) > 0 {
		keys := make([]string, 0, len(body.CrashReportAPI))
		for k := range body.CrashReportAPI {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		api := map[string]string{}
		for _, k := range keys {
			if len(api) >= browserDiagMaxAPIPairs {
				break
			}
			if v, ok := apiValueString(body.CrashReportAPI[k]); ok {
				if key := truncRunes(k, browserDiagMaxKeyLen, false); key != "" {
					api[key] = v
				}
			}
		}
		if len(api) > 0 {
			payload["crash_report_api"] = api
		}
	}
	var extra []string
	for k := range rawBody {
		if !crashBodyKnown[k] {
			extra = append(extra, truncRunes(k, 32, false))
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		if len(extra) > browserDiagMaxExtra {
			extra = extra[:browserDiagMaxExtra]
		}
		payload["extra_keys"] = extra
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, false
	}
	ua := strings.TrimSpace(in.UserAgent)
	if ua == "" {
		ua = strings.TrimSpace(headerUA)
	}
	return &model.PageDiagReport{Kind: store.PageDiagKindBrowserCrash, UserAgent: truncRunes(ua, browserDiagMaxUA, false), Payload: string(raw)}, true
}

// parseReportingBody 解析 Reporting API 的请求体：规范里是一个报告数组；容错接受单个报告对象。
func parseReportingBody(raw []byte) ([]reportingIn, error) {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return nil, errors.New("请求体为空")
	}
	if raw[0] == '{' {
		var one reportingIn
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, err
		}
		return []reportingIn{one}, nil
	}
	var list []reportingIn
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// reportingContentTypeOK 只认 Reporting API 的 application/reports+json（容错 application/json）。
func reportingContentTypeOK(ct string) bool {
	mt, _, err := mime.ParseMediaType(strings.TrimSpace(ct))
	if err != nil {
		return false
	}
	return mt == "application/reports+json" || mt == "application/json"
}

// PostBrowserCrashReports POST /api/v1/diag/browser-reports —— 浏览器的 Reporting API 把崩溃通知投到这里（匿名只写）。
// 能收下的、收不下被丢弃的、开关关着的，一律回 204：浏览器会为非 2xx 反复重试，没有必要让它重试，也不给探测的人任何反馈。
// 只有「请求体太大」（413）、「内容类型不对」（415）、「解析不了」（400）与「库写失败」（500）会如实回应。
func (h *APIHandler) PostBrowserCrashReports(c *gin.Context) {
	if !h.browserDiag.get().allow(c.ClientIP()) {
		c.Status(http.StatusNoContent)
		return
	}
	if on, _ := h.store.DiagBrowserReportsEnabled(c.Request.Context()); !on {
		c.Status(http.StatusNoContent)
		return
	}
	if !reportingContentTypeOK(c.GetHeader("Content-Type")) {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "内容类型应是 application/reports+json"})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, browserDiagMaxBody)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "上报太大"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "读取请求体失败"})
		return
	}
	reports, err := parseReportingBody(raw)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体应是 Reporting API 的报告数组"})
		return
	}
	if len(reports) > browserDiagMaxPerRequest {
		reports = reports[:browserDiagMaxPerRequest]
	}
	now := time.Now()
	headerUA := c.GetHeader("User-Agent")
	for _, in := range reports {
		rec, ok := buildBrowserCrash(in, headerUA, now)
		if !ok {
			continue
		}
		if err := h.store.AddPageDiagReport(c.Request.Context(), rec, store.BrowserCrashKeep); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存失败"})
			return
		}
	}
	c.Status(http.StatusNoContent)
}

// diagConfigView 是诊断面板要看的服务端状态：浏览器自报崩溃的开关与已收条数、页面自己交来的上报条数。
func diagConfigView(st store.PageDiagStats) gin.H {
	browser := gin.H{
		"enabled":  st.BrowserReportsOn,
		"count":    st.BrowserCount,
		"keep":     st.BrowserKeep,
		"endpoint": browserDiagPath,
	}
	if st.BrowserLastAt != nil {
		browser["last_at"] = st.BrowserLastAt.UTC().Format(time.RFC3339)
	}
	page := gin.H{"count": st.PageCount, "keep": st.PageKeep}
	if st.PageLastAt != nil {
		page["last_at"] = st.PageLastAt.UTC().Format(time.RFC3339)
	}
	return gin.H{"browser_reports": browser, "page_reports": page}
}

// GetDiagConfig GET /api/v1/diag/config —— 诊断面板的服务端状态（登录的人才能读）。
func (h *APIHandler) GetDiagConfig(c *gin.Context) {
	st, err := h.store.PageDiagStats(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, diagConfigView(st))
}

// PutDiagConfig PUT /api/v1/diag/config  {"browser_reports_enabled": true|false} —— 开关浏览器自报崩溃。
func (h *APIHandler) PutDiagConfig(c *gin.Context) {
	var in struct {
		BrowserReportsEnabled *bool `json:"browser_reports_enabled"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.BrowserReportsEnabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体应是 {\"browser_reports_enabled\": true|false}"})
		return
	}
	if err := h.store.SetDiagBrowserReportsEnabled(c.Request.Context(), *in.BrowserReportsEnabled); err != nil {
		respondDocError(c, err)
		return
	}
	h.GetDiagConfig(c)
}

// setDocumentDiagHeaders 给「首页」类响应（index.html 与 SPA 兜底页）加上浏览器崩溃自报要用的两个响应头：
//   - Reporting-Endpoints：告诉浏览器崩溃通知投到哪里（同时登记 crash-reporting 与 default 两个名字；规范里崩溃报告优先用前者，
//     Chromium 的实现用哪一个以实测为准，所以两个都给，投递只会走其中一个）；
//   - Document-Policy: include-js-call-stacks-in-crash-reports：页面「无响应」类崩溃时让浏览器附上 JS 调用栈。
//
// 开关关着就什么都不加。只对首页响应生效（接口与静态资源不需要）；浏览器按「打开页面那一次的响应头」决定投递地址，所以改开关后要重新打开页面才生效。
func (h *APIHandler) setDocumentDiagHeaders(c *gin.Context) {
	if on, _ := h.store.DiagBrowserReportsEnabled(c.Request.Context()); !on {
		return
	}
	hdr := c.Writer.Header()
	hdr.Set("Reporting-Endpoints", `crash-reporting="`+browserDiagPath+`", default="`+browserDiagPath+`"`)
	hdr.Set("Document-Policy", "include-js-call-stacks-in-crash-reports")
}
