package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 可选语义检索（#266 第 2 步 · 2a）的设置接口：配置、API Key、测试连接、用量。
//
// 这些路由挂在登录之后的 v1 组：调用者就是登录的「人」，MCP 令牌进不来。
// API Key 只写不读：响应里只有 has_key / last4 / state，从不回显明文，也不进日志、审计与错误信息。
// 本文件的接口除「测试连接」外都不会向外发任何请求；2a 阶段「测试连接」发出的也只有一句固定的英文，不含任何用户内容。

const (
	// 配置与测试请求体上限：一张表单远小于这个数。
	semanticMaxBody = 32 << 10
	// 密钥请求体上限：密钥最长 512 个字符，留出 JSON 转义的余量。
	semanticMaxKeyBody = 4 << 10
)

// 审计里的操作名（Detail 只记这些，不含任何取值）。
const (
	semanticOpSet   = "set"
	semanticOpClear = "clear"
)

// newSemanticService 创建语义检索服务：不启动协程、不外呼。主密钥文件放在数据库所在目录（内存库没有数据目录，保管库不可用）。
func newSemanticService(cfg *config.Config, st *store.Store) *embedding.Service {
	ua := "RelayMesh"
	if cfg != nil && cfg.Version != "" {
		ua += "/" + cfg.Version
	}
	return embedding.NewService(embedding.Options{Persistence: st, DataDir: st.DataDir(), UserAgent: ua})
}

// GetSemantic GET /api/v1/search/semantic
// 返回配置、密钥状态（不含明文）、今日与累计用量、默认值与取值范围、出站防护模式。
func (h *APIHandler) GetSemantic(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	view, err := h.semantic.Status(c.Request.Context())
	if err != nil {
		log.Printf("[search] 读取语义检索设置失败: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取语义检索设置失败"})
		return
	}
	c.JSON(http.StatusOK, view)
}

// UpdateSemantic PUT /api/v1/search/semantic
// 部分更新非机密配置：请求体里没给的字段保持原值。密钥不能走这里（会被明确拒绝），见 PUT .../key。
func (h *APIHandler) UpdateSemantic(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var upd embedding.Update
	if !bindSemanticJSON(c, semanticMaxBody, &upd, semanticConfigHint, false) {
		return
	}
	view, err := h.semantic.UpdateConfig(c.Request.Context(), upd)
	if err != nil {
		h.respondSemanticError(c, "保存语义检索配置", err)
		return
	}
	changed := semanticChangedFields(upd)
	if len(changed) > 0 {
		detail := map[string]any{"changed": changed}
		if upd.AllowPrivate != nil {
			detail["allow_private"] = view.Config.AllowPrivate
		}
		host := semanticHostOf(view.Config)
		if upd.BaseURL == nil && upd.AllowPrivate == nil {
			host = ""
		}
		if host != "" {
			detail["host"] = host
		}
		h.humanAudit(c, 0, model.AuditSearchSemanticConfig, "search", "semantic", host, detail)
		// 日志只记改了哪些字段，不记取值（服务地址的路径里可能带网关令牌）。
		log.Printf("[search] 语义检索配置已更新：字段=%s", strings.Join(changed, ","))
		// 模型 / 维度 / 额度等变化要让运行控制器重新评估（签名变了会停用旧向量并等你确认重建）。
		h.semctl.Notify()
	}
	c.JSON(http.StatusOK, view)
}

// SetSemanticKey PUT /api/v1/search/semantic/key {"api_key": "..."}
// 校验、密封后存库（密钥绑定到当前配置的服务主机）；替换已有的。响应不含明文。
func (h *APIHandler) SetSemanticKey(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		APIKey *string `json:"api_key"`
	}
	if !bindSemanticJSON(c, semanticMaxKeyBody, &body, semanticKeyHint, false) {
		return
	}
	if body.APIKey == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": semanticKeyHint})
		return
	}
	view, err := h.semantic.SetKey(c.Request.Context(), *body.APIKey)
	if err != nil {
		h.respondSemanticError(c, "保存 API Key", err)
		return
	}
	h.humanAudit(c, 0, model.AuditSearchSemanticKey, "search", "semantic", view.Key.BoundHost, map[string]any{"op": semanticOpSet})
	log.Printf("[search] 语义检索 API Key 已保存（绑定主机 %s）", view.Key.BoundHost)
	h.semctl.Notify() // 之前因为密钥不可用而停着的运行可以起来了
	c.JSON(http.StatusOK, view)
}

// ClearSemanticKey DELETE /api/v1/search/semantic/key
func (h *APIHandler) ClearSemanticKey(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	view, err := h.semantic.ClearKey(c.Request.Context())
	if err != nil {
		h.respondSemanticError(c, "清除 API Key", err)
		return
	}
	h.humanAudit(c, 0, model.AuditSearchSemanticKey, "search", "semantic", "", map[string]any{"op": semanticOpClear})
	log.Printf("[search] 语义检索 API Key 已清除")
	h.semctl.Notify() // 没有密钥就不该有工作协程：评估之后停下并释放内存
	c.JSON(http.StatusOK, view)
}

// TestSemantic POST /api/v1/search/semantic/test {"draft": {...}}（请求体可省略）
// 用已保存的 API Key 与（草稿叠加后的）配置向服务发一句固定的英文，核对地址、鉴权、模型与维度。
// draft 只含非机密字段，只对这一次测试有效，不保存；密钥只会发给它绑定的那台主机。
// 不论服务端成败，接口本身返回 200，结果在 result 里；草稿不合法 400，太频繁 429。
func (h *APIHandler) TestSemantic(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var req struct {
		Draft *embedding.Update `json:"draft"`
	}
	if !bindSemanticJSON(c, semanticMaxBody, &req, semanticConfigHint, true) {
		return
	}
	ctx := c.Request.Context()
	res, err := h.semantic.Test(ctx, req.Draft)
	if err != nil {
		if errors.Is(err, embedding.ErrThrottled) {
			c.Header("Retry-After", "3")
			c.JSON(http.StatusTooManyRequests, gin.H{"error": err.Error()})
			return
		}
		h.respondSemanticError(c, "测试连接", err)
		return
	}
	h.humanAudit(c, 0, model.AuditSearchSemanticTest, "search", "semantic", res.Host, map[string]any{"ok": res.OK, "kind": res.Kind})
	out := gin.H{"result": res}
	if view, err := h.semantic.Status(ctx); err == nil {
		out["usage"] = view.Usage
		out["key"] = view.Key
	}
	c.JSON(http.StatusOK, out)
}

// SemanticUsage GET /api/v1/search/semantic/usage?days=14：最近 N 天（含今天）每天的用量，没有记录的日子不出现。
func (h *APIHandler) SemanticUsage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	days := 14
	if raw := strings.TrimSpace(c.Query("days")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 400 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days 应是 1–400 的整数"})
			return
		}
		days = n
	}
	items, err := h.semantic.Usage(c.Request.Context(), days)
	if err != nil {
		log.Printf("[search] 读取语义检索用量失败: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取用量失败"})
		return
	}
	if items == nil {
		items = []embedding.UsageDay{}
	}
	c.JSON(http.StatusOK, gin.H{"days": items})
}

// respondSemanticError 把 embedding 包的错误翻成状态码。错误信息面向用户且不含密钥，可以直接展示；
// 其余（数据库、文件系统）只在日志里留细节，响应里给一句概括。
func (h *APIHandler) respondSemanticError(c *gin.Context, what string, err error) {
	switch {
	case errors.Is(err, embedding.ErrInvalidConfig):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case errors.Is(err, embedding.ErrVaultUnavailable), errors.Is(err, embedding.ErrBadMasterKey):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	default:
		log.Printf("[search] %s失败: %v", what, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": what + "失败，详情见 Hub 日志"})
	}
}

const (
	semanticConfigHint = "请求体应是只含这些字段的 JSON 对象：base_url、model、dimensions、batch_size、timeout_seconds、daily_token_cap、allow_private、min_score、price_per_million、price_currency"
	semanticKeyHint    = "请求体应为 {\"api_key\": \"…\"}"
)

// bindSemanticJSON 读取并严格解码请求体：限长、不许未知字段、不许多余内容；失败时已写好响应并返回 false。
// 错误信息只含字段名，从不回显取值（取值里可能就是密钥）。allowEmpty 为 true 时空请求体按 {} 处理。
func bindSemanticJSON(c *gin.Context, limit int64, dst any, hint string, allowEmpty bool) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "请求内容过大"})
		} else {
			c.JSON(http.StatusBadRequest, gin.H{"error": "读取请求内容失败"})
		}
		return false
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		if allowEmpty {
			return true
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": hint})
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": semanticDecodeMessage(err, hint)})
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求内容里有多余的内容"})
		return false
	}
	return true
}

// semanticDecodeMessage 把 JSON 解码错误翻成不含取值的提示。
func semanticDecodeMessage(err error, hint string) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		field := typeErr.Field
		if field == "" {
			field = "请求体"
		}
		return "字段 " + field + " 的类型不对"
	}
	if rest, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		name, uerr := strconv.Unquote(rest)
		if uerr != nil {
			name = rest
		}
		if secretLikeField(name) {
			return "API Key 不能随配置一起提交（它只写不读）；请改用 PUT /api/v1/search/semantic/key"
		}
		return "不认识的字段「" + name + "」。" + hint
	}
	return "请求内容不是有效的 JSON。" + hint
}

// secretLikeField 判断字段名是不是在传密钥，用来给出更明确的提示。
func secretLikeField(name string) bool {
	switch strings.ToLower(strings.ReplaceAll(name, "-", "_")) {
	case "api_key", "apikey", "key", "token", "secret", "authorization", "password", "bearer":
		return true
	}
	return false
}

// semanticChangedFields 列出这次更新里给了哪些字段（只有字段名，没有取值），顺序固定。
func semanticChangedFields(u embedding.Update) []string {
	var out []string
	add := func(present bool, name string) {
		if present {
			out = append(out, name)
		}
	}
	add(u.BaseURL != nil, "base_url")
	add(u.Model != nil, "model")
	add(u.Dimensions != nil, "dimensions")
	add(u.BatchSize != nil, "batch_size")
	add(u.TimeoutSeconds != nil, "timeout_seconds")
	add(u.DailyTokenCap != nil, "daily_token_cap")
	add(u.AllowPrivate != nil, "allow_private")
	add(u.MinScore != nil, "min_score")
	add(u.PricePerMillion != nil, "price_per_million")
	add(u.PriceCurrency != nil, "price_currency")
	return out
}

// semanticHostOf 取配置里服务地址的「主机:端口」（审计与日志只记这个，不记路径）。
func semanticHostOf(cfg embedding.Config) string {
	u, err := embedding.ParseBaseURL(cfg.BaseURL, cfg.AllowPrivate)
	if err != nil {
		return ""
	}
	return embedding.BoundHost(u)
}
