package sdkbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

// 公开 REST 模型目录（GET /v1/models）：官方桥的 ListModels 不带变体的 isMaxMode，这里补上。
//
// 为什么要这一步（2026-12-05 用真实账号核对）：Max Mode 是变体上的标记，只有公开目录给；SDK 自己在本地按变体推断 Max，
// 参数没写全就会落到默认变体（带 Max 变体的模型默认往往就是 Max）。账号不能用 Max 时，只靠 --model-param 选参数不可靠，
// 所以垫片在发请求之前用公开目录核对：要么选出确定不是 Max 的变体，要么清楚地拒绝（见 model_variants.go）。
// 这一步只读：一次 GET，带 Key，不写任何东西，响应不落盘。

// 环境变量名（命令行层读取；库里的报错要引用它们）。
const (
	EnvMaxCheck   = "RELAYMESH_SDK_MAX_CHECK"
	EnvBackendURL = "RELAYMESH_SDK_BACKEND_URL"
)

// DefaultBackendURL 是公开目录接口的基地址。
const DefaultBackendURL = "https://api.cursor.com"

const (
	restModelsPath = "/v1/models"
	restBodyLimit  = 8 << 20 // 真实响应约 120 KB
)

// restTimeout 是一次目录请求的总时限（用 var 只是为了测试能把它缩短，生产代码不改它）。
var restTimeout = 20 * time.Second

// MaxCheck 决定发请求之前要不要用公开目录核对 Max 状态。
type MaxCheck int

const (
	// MaxCheckOff 不核对：Max 状态完全由 SDK 自己判断（零值，库的旧行为）。
	MaxCheckOff MaxCheck = iota
	// MaxCheckStrict 发请求前用公开目录核对：取不到、或查不到这个模型就拒绝（命令行默认）。
	MaxCheckStrict
)

func (c MaxCheck) String() string {
	if c == MaxCheckStrict {
		return "strict"
	}
	return "off"
}

// ParseMaxCheck 解析 RELAYMESH_SDK_MAX_CHECK：空串与 strict = 核对，off = 不核对。
func ParseMaxCheck(s string) (MaxCheck, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "strict":
		return MaxCheckStrict, nil
	case "off":
		return MaxCheckOff, nil
	}
	return MaxCheckStrict, modelErrorf("%s 的值 %q 不认识：写 strict 或 off", EnvMaxCheck, s)
}

// RESTError 是公开目录接口的失败。
type RESTError struct {
	Status int    // HTTP 状态码；0 表示没拿到响应（网络、超时、响应过大）
	Msg    string // 一句话原因（不含 Key）
	Err    error  // 底层原因，可能为 nil
}

func (e *RESTError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("公开目录接口返回 HTTP %d：%s", e.Status, e.Msg)
	}
	return "公开目录接口不可用：" + e.Msg
}

func (e *RESTError) Unwrap() error { return e.Err }

// MaxCheckError 把「核对 Max 状态时出的问题」包起来，Classify 据此在报错里补上怎么跳过这项检查。
type MaxCheckError struct{ Err error }

func (e *MaxCheckError) Error() string {
	return fmt.Sprintf("无法核对 Max 状态：%v", e.Err)
}

func (e *MaxCheckError) Unwrap() error { return e.Err }

// classifyREST 给公开目录接口的失败分类：401 / 403 要人处理，429 与网络类可重试，其余不重试。
func classifyREST(re *RESTError) Failure {
	switch {
	case re.Status == http.StatusUnauthorized:
		return Failure{Category: CatActionRequired, Code: "unauthenticated", Message: re.Error()}
	case re.Status == http.StatusForbidden:
		return Failure{Category: CatActionRequired, Code: "permission_denied", Message: re.Error()}
	case re.Status == http.StatusTooManyRequests:
		return Failure{Category: CatRetriable, Code: "resource_exhausted", Message: re.Error()}
	case re.Status == http.StatusNotFound:
		return Failure{Category: CatNonRetriable, Code: "not_found", Message: re.Error()}
	case re.Status == 0, re.Status == http.StatusRequestTimeout, re.Status >= 500:
		return Failure{Category: CatRetriable, Code: "unavailable", Message: re.Error()}
	case re.Status == http.StatusOK:
		return Failure{Category: CatNonRetriable, Code: "internal", Message: re.Error()}
	}
	return Failure{Category: CatNonRetriable, Code: "failed_precondition", Message: re.Error()}
}

// restEndpoint 校验并拼出目录接口的地址。Key 会发给这个地址，所以必须是 https（只有回环地址可以用 http，给测试用），
// 不能带用户名密码 / 查询串 / 片段；报错不回显原文（免得里面夹着凭据）。
func restEndpoint(base string) (string, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return "", modelErrorf("没有配置公开目录的地址（%s）", EnvBackendURL)
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", modelErrorf("%s 不是合法的地址", EnvBackendURL)
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", modelErrorf("%s 里不能带用户名密码、查询串或片段", EnvBackendURL)
	}
	if !(u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
		return "", modelErrorf("%s 必须是 https（只有回环地址可以用 http）", EnvBackendURL)
	}
	u.Path = strings.TrimRight(u.Path, "/") + restModelsPath
	u.RawPath = ""
	return u.String(), nil
}

// restClient 复制调用方给的客户端（测试用），补上超时，并且不跟随重定向：Key 不能被带到别处。
func restClient(hc *http.Client) *http.Client {
	var c http.Client
	if hc != nil {
		c = *hc
	}
	if c.Timeout == 0 {
		c.Timeout = restTimeout
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// FetchRESTCatalog 取公开目录，解析成与桥同样的结构（每个有变体的模型标 MaxKnown，供 MergeMaxFlags 取用）。
func FetchRESTCatalog(ctx context.Context, hc *http.Client, baseURL, apiKey string) ([]CatalogModel, error) {
	endpoint, err := restEndpoint(baseURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, ErrNoKey
	}
	// 库自己也把 Key 抹掉（调用方的输出另有一道抹除）：错误信息可能来自服务器的响应文本或传输层，
	// 先抹再截断，免得截断把 Key 切成抹不掉的残段。
	red := NewRedactor(apiKey)
	ctx, cancel := context.WithTimeout(ctx, restTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &RESTError{Msg: "构造请求失败"}
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "relaymesh-sdk-agent/"+ShimVersion)
	resp, err := restClient(hc).Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, err // 被取消：原样返回，让 Classify 认出 context.Canceled
		}
		return nil, &RESTError{Msg: oneLine(red.String(err.Error())), Err: errors.New(red.String(err.Error()))}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, restBodyLimit+1))
	if err != nil {
		return nil, &RESTError{Msg: "读响应失败：" + oneLine(red.String(err.Error())), Err: errors.New(red.String(err.Error()))}
	}
	if len(body) > restBodyLimit {
		return nil, &RESTError{Msg: fmt.Sprintf("响应超过 %d MiB，已放弃", restBodyLimit>>20)}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &RESTError{Status: resp.StatusCode, Msg: restErrorMessage(body, red)}
	}
	catalog, err := ParseCatalog(body)
	if err != nil {
		return nil, &RESTError{Status: resp.StatusCode, Msg: "响应不是模型目录", Err: err}
	}
	for i := range catalog {
		catalog[i].MaxKnown = len(catalog[i].Variants) > 0
	}
	return catalog, nil
}

// restErrorMessage 从错误响应里取一句话：认 {"message":…} 与 {"error":{"message":…}}，都没有就取开头的一小段文字。
// 先抹掉机密再整理与截断（red 可为 nil）。
func restErrorMessage(body []byte, red *Redactor) string {
	msg := ""
	if o, ok := parseObj(body); ok {
		msg = o.str("message")
		if msg == "" {
			msg = o.sub("error").str("message")
		}
		if msg == "" {
			var s string
			if v, has := o.raw("error"); has && json.Unmarshal(v, &s) == nil {
				msg = s
			}
		}
	}
	if msg == "" {
		msg = string(body)
	}
	msg = red.String(msg)
	msg = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, msg)
	msg = strings.Join(strings.Fields(msg), " ")
	if r := []rune(msg); len(r) > 200 {
		msg = string(r[:200]) + "…"
	}
	if msg == "" {
		return "（空响应）"
	}
	return msg
}

// MergeMaxFlags 把公开目录的 isMaxMode 补进桥的目录，返回新目录（不改入参）。以桥为准：只处理桥列出的模型。
// 一个模型只有在桥给的每个变体都能在公开目录里按参数组合找到时才标 MaxKnown；桥没给变体时直接采用公开目录的。
// 对不上的（公开目录里没有这个模型、变体对不上）保持未知——由调用方决定拒绝还是放过（ResolveModelChecked 拒绝）。
func MergeMaxFlags(bridge, rest []CatalogModel) []CatalogModel {
	byID := make(map[string]CatalogModel, len(rest))
	for _, m := range rest {
		byID[m.ID] = m
	}
	out := make([]CatalogModel, len(bridge))
	for i, b := range bridge {
		out[i] = mergeModel(b, byID[b.ID])
	}
	return out
}

func mergeModel(b, r CatalogModel) CatalogModel {
	out := b
	out.MaxKnown = false
	out.Variants = append([]VariantDef(nil), b.Variants...)
	if r.ID == "" || len(r.Variants) == 0 {
		return out
	}
	byKey := make(map[string]VariantDef, len(r.Variants))
	for _, v := range r.Variants {
		byKey[paramKey(v.Params)] = v
	}
	if len(b.Variants) == 0 {
		out.Variants = append([]VariantDef(nil), r.Variants...)
		out.MaxKnown = true
		return out
	}
	known := true
	for i, v := range out.Variants {
		rv, ok := byKey[paramKey(v.Params)]
		if !ok {
			known = false
			continue
		}
		out.Variants[i].IsMaxMode = rv.IsMaxMode
		out.Variants[i].IsDefault = v.IsDefault || rv.IsDefault
		if out.Variants[i].DisplayName == "" {
			out.Variants[i].DisplayName = rv.DisplayName
		}
	}
	out.MaxKnown = known
	return out
}

// restResult 是后台取公开目录的结果。
type restResult struct {
	catalog []CatalogModel
	err     error
}

// startRESTCatalog 在后台取公开目录（与桥的启动并行）；结果只发一次，通道带缓冲，不用的话也不会泄漏。
func (r *runner) startRESTCatalog(ctx context.Context) <-chan restResult {
	ch := make(chan restResult, 1)
	hc, base, key := r.cfg.HTTPClient, r.cfg.BackendURL, r.cfg.APIKey
	go func() {
		c, err := FetchRESTCatalog(ctx, hc, base, key)
		ch <- restResult{catalog: c, err: err}
	}()
	return ch
}
