package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 条件请求（#169 / P4）：体积大、读多写少的 JSON 列表带弱 ETag，If-None-Match 命中就回 304、不写正文也不压缩。
//
// 为什么要它：工作流的会话整表（GET /workflows/{id}/sessions）在生产上是 600 KB～1 MB（压缩后），而页面会因为刷新、重连、
// 离开 30 秒以上切回来等原因反复整表同步，绝大多数时候内容根本没变。浏览器的 HTTP 缓存认得 ETag 与 Cache-Control: no-cache：
// 拿到 304 就透明地用回缓存里的那一份，页面代码一行都不用改。

// weakETag 返回内容的弱校验符 W/"<sha256 的前 16 字节>"。
// 用弱的：同一份内容经 gzip 传输（Vary: Accept-Encoding）字节不同，强校验符会被严格的缓存判为不匹配。
func weakETag(content []byte) string {
	sum := sha256.Sum256(content)
	return `W/"` + hex.EncodeToString(sum[:16]) + `"`
}

// etagMatches 判断请求头 If-None-Match 是否命中 etag（RFC 7232 §3.2 的弱比较：忽略 W/ 前缀；支持 * 与逗号分隔的多个）。
func etagMatches(header, etag string) bool {
	header = strings.TrimSpace(header)
	if header == "" || etag == "" {
		return false
	}
	if header == "*" {
		return true
	}
	want := strings.TrimPrefix(etag, "W/")
	for _, part := range strings.Split(header, ",") {
		if strings.TrimPrefix(strings.TrimSpace(part), "W/") == want {
			return true
		}
	}
	return false
}

// respondConditionalJSON 写出已经序列化好的 JSON：带 ETag 与 Cache-Control: private, no-cache（可以缓存，但每次必须向服务器校验），
// If-None-Match 命中时返回 304 且没有正文。
func respondConditionalJSON(c *gin.Context, etag string, body []byte) {
	c.Header("ETag", etag)
	c.Header("Cache-Control", "private, no-cache")
	if etagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}

// respondJSONETag 序列化 v 并按内容带弱 ETag 回应（#353 B）：正文与 c.JSON(200, v) 逐字节一致，If-None-Match 命中回 304。
//
// 用在「切换工作流时每次都要取一遍、而内容绝大多数时候没变」的列表接口上（任务清单、分支动态、检查点、确认项、进展流、文档目录……）：
// 服务端照常查库与序列化（版本以内容为准，不靠 updated_at 推断，写路径忘了刷新时间也不会让页面拿到过期的 304），省掉的是传输与浏览器的重复解析。
// 序列化失败时什么也没写、返回错误，调用方按自己接口的错误口径处理。
func respondJSONETag(c *gin.Context, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	respondConditionalJSON(c, weakETag(body), body)
	return nil
}

// weakETagIgnoringNumber 与 weakETag 一样给内容算弱校验符，但把正文里「"key":<数值>」的数值部分略过不算（键名与冒号仍计入）。
//
// 为什么要它（#353 B 热更后复测，D-519）：任务清单里每个带截止时间、还没关闭的任务都带 due_in_sec（距截止的秒数，读取时现算），
// 它每过一秒就变一次——整份正文因此每次都不一样，内容哈希永远对不上，生产上 388 KB 的清单一次 304 也没拿到（实验库里没有带截止的任务，所以测试没发现）。
// 页面并不用这个数（倒计时用 due_at 与浏览器时钟算），而「逾期 / 24 小时内到期」的状态变化由 due_state 体现，那是正文里别的字段，
// 照常计入版本——所以略过 due_in_sec 的数值既不会漏掉真正的变化，也不会让一个秒级漂移的字段毁掉整份缓存。
// 代价：命中 304 时浏览器复用的那份里，due_in_sec 可能是几十秒甚至更久以前的值（要精确倒计时请用 due_at 自己算）。
//
// 匹配的是 JSON 里真正的键：键名两侧是未转义的双引号，而字符串值里出现的双引号一定带反斜杠，所以文本里碰巧写着 due_in_sec 的字符串不会被误判。
// 数值的字符集取 JSON 数字允许的那几个（-+.eE 与数字）；键后面不是数字（null、字符串……）时一个字节也不略过。
// 没出现这个键时与 weakETag 完全相同。
func weakETagIgnoringNumber(content []byte, key string) string {
	needle := []byte(`"` + key + `":`)
	h := sha256.New()
	rest := content
	for {
		at := bytes.Index(rest, needle)
		if at < 0 {
			_, _ = h.Write(rest)
			break
		}
		end := at + len(needle)
		_, _ = h.Write(rest[:end])
		for end < len(rest) && isJSONNumberByte(rest[end]) {
			end++
		}
		rest = rest[end:]
	}
	sum := h.Sum(nil)
	return `W/"` + hex.EncodeToString(sum[:16]) + `"`
}

func isJSONNumberByte(b byte) bool {
	return (b >= '0' && b <= '9') || b == '-' || b == '+' || b == '.' || b == 'e' || b == 'E'
}

// respondJSONETagIgnoring 同 respondJSONETag，但 ETag 不计入 volatileKey 这个键的数值（见 weakETagIgnoringNumber）。
// 正文仍是完整、最新的（200 时带当下的数值），只是版本比较不再被它拖累。
func respondJSONETagIgnoring(c *gin.Context, v any, volatileKey string) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	respondConditionalJSON(c, weakETagIgnoringNumber(body, volatileKey), body)
	return nil
}

// marshalSessionsPayload 序列化「{"sessions": [...]}」整表响应（与 c.JSON(200, gin.H{"sessions": sessions}) 逐字节一致），
// 并给出它的内容版本 ETag。
//
// 版本不含 last_keepalive_at：它在 Agent 等待期间每次心跳都变，算进去的话，Agent 在线时每次打开页面都得重传整表；
// 页面上这个字段由 /sessions/current 与 SSE 校准。is_mcp_active / mcp_active_at / mcp_timeout_seconds 在一个等待者的生命周期内不变，
// 它们入版本——等待者开始 / 结束会让版本变化，缓存里的整表不会长期带着过时的「Agent 在线」。
// 其余字段（含正文、状态、各种时间戳）全部入版本：以内容为准，不靠「updated_at 没变所以没变」这类推断，
// 任何一条写路径忘了刷新 updated_at 也不会让页面拿到过期的 304。
func marshalSessionsPayload(sessions []model.FeedbackSession) (body []byte, etag string, err error) {
	marshal := func() ([]byte, error) { return json.Marshal(gin.H{"sessions": sessions}) }

	var withKeepalive []int
	for i := range sessions {
		if sessions[i].LastKeepaliveAt != nil {
			withKeepalive = append(withKeepalive, i)
		}
	}
	if len(withKeepalive) == 0 {
		// 常见情形（没有 Agent 在等）：正文就是版本，只序列化一次
		body, err = marshal()
		if err != nil {
			return nil, "", err
		}
		return body, weakETag(body), nil
	}

	saved := make([]*time.Time, len(withKeepalive))
	for k, i := range withKeepalive {
		saved[k] = sessions[i].LastKeepaliveAt
		sessions[i].LastKeepaliveAt = nil
	}
	version, err := marshal()
	for k, i := range withKeepalive {
		sessions[i].LastKeepaliveAt = saved[k]
	}
	if err != nil {
		return nil, "", err
	}
	body, err = marshal()
	if err != nil {
		return nil, "", err
	}
	return body, weakETag(version), nil
}
