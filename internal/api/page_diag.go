package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 网页「诊断模式」的上报接口（#290）：页面发现上一次异常退出（疑似渲染进程崩溃）后，把崩溃前的「面包屑」交给服务端留存。
// 这些接口都在 /api/v1 之下：只认人类登录的 JWT，MCP 令牌一律 403。只存数字与短标记，不含会话正文；库里只留最近 store.PageDiagKeep 条。
// 这是排障用的诊断设施：用户复测稳定后决定保留（#5190），之后出问题还用它采集；将来真要拿掉，整套（页面侧的诊断模式、这两个接口、model.PageDiagReport）一并拿掉。

const (
	// pageDiagMaxBody 是一次上报的请求体上限；面包屑环形缓冲是几百条短记录，正常远小于它。
	pageDiagMaxBody = 160 << 10
	// pageDiagMaxPayload 是 payload 本身的上限（写进库的那一段）。
	pageDiagMaxPayload = 128 << 10
	pageDiagMaxFlags   = 8
	pageDiagMaxUALen   = 256
)

var (
	pageDiagKinds   = map[string]bool{"crash-suspect": true, "manual": true, "record": true}
	pageDiagFlagRE  = regexp.MustCompile(`^[a-z0-9_-]{1,16}$`)
	errPageDiagBody = errors.New("请求体应是 {\"kind\":\"crash-suspect|manual|record\",\"flags\":[…],\"payload\":{…}}")
)

type pageDiagIn struct {
	Kind    string          `json:"kind"`
	Flags   []string        `json:"flags"`
	Payload json.RawMessage `json:"payload"`
}

// pageDiagView 是读取时的一条：payload 原样给出（页面交来的 JSON 对象），不在服务端解析。
type pageDiagView struct {
	ID        uint            `json:"id"`
	CreatedAt time.Time       `json:"created_at"`
	Kind      string          `json:"kind"`
	Flags     []string        `json:"flags"`
	UserAgent string          `json:"user_agent"`
	Payload   json.RawMessage `json:"payload"`
}

func newPageDiagView(r model.PageDiagReport) pageDiagView {
	flags := []string{}
	if strings.TrimSpace(r.Flags) != "" {
		flags = strings.Split(r.Flags, ",")
	}
	payload := json.RawMessage(r.Payload)
	if !json.Valid(payload) { // 库里理应都是合法 JSON；万一不是，给一个空对象而不是让整个列表响应坏掉
		payload = json.RawMessage(`{}`)
	}
	return pageDiagView{ID: r.ID, CreatedAt: r.CreatedAt, Kind: r.Kind, Flags: flags, UserAgent: r.UserAgent, Payload: payload}
}

// validatePageDiag 检查上报的形状：kind 在白名单内、开关名是短小写标识、payload 是不超过上限的 JSON 对象。
// 返回清理后的开关串（逗号分隔）。
func validatePageDiag(in *pageDiagIn) (flags string, err error) {
	in.Kind = strings.TrimSpace(in.Kind)
	if !pageDiagKinds[in.Kind] {
		return "", errPageDiagBody
	}
	if len(in.Flags) > pageDiagMaxFlags {
		return "", errPageDiagBody
	}
	for _, f := range in.Flags {
		if !pageDiagFlagRE.MatchString(f) {
			return "", errPageDiagBody
		}
	}
	flags = strings.Join(in.Flags, ",")
	if len(flags) > 64 {
		return "", errPageDiagBody
	}
	payload := strings.TrimSpace(string(in.Payload))
	if payload == "" || len(payload) > pageDiagMaxPayload || !strings.HasPrefix(payload, "{") || !json.Valid([]byte(payload)) {
		return "", errPageDiagBody
	}
	return flags, nil
}

// AddPageDiagReport POST /api/v1/diag/page-reports  {"kind","flags","payload"}
func (h *APIHandler) AddPageDiagReport(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, pageDiagMaxBody)
	var in pageDiagIn
	if err := c.ShouldBindJSON(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "诊断上报太大"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": errPageDiagBody.Error()})
		return
	}
	flags, err := validatePageDiag(&in)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ua := strings.TrimSpace(c.GetHeader("User-Agent"))
	if utf8.RuneCountInString(ua) > pageDiagMaxUALen {
		ua = string([]rune(ua)[:pageDiagMaxUALen])
	}
	rec := &model.PageDiagReport{Kind: in.Kind, Flags: flags, UserAgent: ua, Payload: strings.TrimSpace(string(in.Payload))}
	if err := h.store.AddPageDiagReport(c.Request.Context(), rec, store.PageDiagKeep); err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "id": rec.ID})
}

// ListPageDiagReports GET /api/v1/diag/page-reports?limit=20&kind=browser-crash —— 最新在前。
// kind 不写 = 两类混在一起按时间排（页面自己交来的 + 浏览器自报的崩溃）；写了就只列这一种（crash-suspect / manual / record / browser-crash）。
// keep 是页面自己交来的那一类的保留条数（旧字段，保持不变），浏览器自报崩溃的保留条数在 browser_keep。
func (h *APIHandler) ListPageDiagReports(c *gin.Context) {
	limit := 20
	if v := strings.TrimSpace(c.Query("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit 应是正整数"})
			return
		}
		limit = n
	}
	kind := strings.TrimSpace(c.Query("kind"))
	if kind != "" && !pageDiagKinds[kind] && kind != store.PageDiagKindBrowserCrash {
		c.JSON(http.StatusBadRequest, gin.H{"error": "kind 应是 crash-suspect、manual、record 或 browser-crash"})
		return
	}
	list, err := h.store.ListPageDiagReports(c.Request.Context(), kind, limit)
	if err != nil {
		respondDocError(c, err)
		return
	}
	items := make([]pageDiagView, 0, len(list))
	for _, r := range list {
		items = append(items, newPageDiagView(r))
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "keep": store.PageDiagKeep, "browser_keep": store.BrowserCrashKeep})
}
