// Package embedding 是「可选语义检索」（#266 第 2 步）与在线嵌入服务之间的那一层。
//
// 它只做三件事，并且彼此隔离：
//   - config.go   配置的形状、默认值、校验（不含密钥）；
//   - vault.go    API Key 的密封保管：数据目录里自动生成的主密钥文件（0600）+ AES-256-GCM，密文绑定到服务主机；
//   - guard.go / client.go  对外的一次 HTTP 调用：只允许 https、拨号时检查实际 IP（防 SSRF）、不跟随重定向、错误先打码；
//   - service.go  把上面几块与持久化、用量预算拼起来，给 API 层与后续的向量流水线用。
//
// 本包是叶子包（只依赖标准库与 internal/secure），持久化通过 Persistence 接口由 store 实现。
package embedding

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultBaseURL 是阿里云百炼的 OpenAI 兼容接口（填到 /v1 为止，请求时再拼 /embeddings）。
	DefaultBaseURL = "https://dashscope.aliyuncs.com/compatible-mode/v1"
	// DefaultModel 取自用户 bailian.env 里的默认配置；备选 text-embedding-v4。
	DefaultModel = "qwen3.7-text-embedding"
	// DefaultDimensions 是默认向量维度；最终取值由评测集决定（步骤 3），这里只是起步值。
	DefaultDimensions = 1024
	// DefaultBatchSize 是一次请求带几条文本；百炼 text-embedding-v4 的上限是 10。
	DefaultBatchSize = 10
	// DefaultTimeoutSeconds 是单次请求的总超时。
	DefaultTimeoutSeconds = 60
	// DefaultDailyTokenCap 是每天最多花多少 token（Hub 本地日期）；0 = 不限。
	DefaultDailyTokenCap int64 = 1_000_000
	// DefaultMinScore 是语义命中的默认相似度下限（余弦相似度）：低于它的命中不展示。
	// 0.35 → 0.50：2026-10-27 在生产上用 15 道自拟问题扫过一遍——0.35 时没有答案的问题会凑出一组不相关的结果（误报 2/4），
	// 0.50 起零误报，而期望命中的分数最小 0.63。样本很小，所以设置页里可以调（用户确认项 Q152 选 a）。
	DefaultMinScore = 0.50
)

// 各字段的合法范围（界面从服务端的 Limits 里读，不另存一份）。
const (
	MinDimensions        = 16
	MaxDimensions        = 4096
	MaxBatchSize         = 25
	MinTimeoutSeconds    = 5
	MaxTimeoutSeconds    = 300
	MinDailyTokenCap     = 1000
	MaxDailyTokenCap     = 10_000_000_000
	MinMinScore          = 0.20
	MaxMinScore          = 0.90
	MaxPricePerMillion   = 1_000_000.0
	MaxCurrencyLen       = 8 // 币种标记最多几个字符（按字，不按字节）
	maxBaseURLLen        = 300
	maxModelLen          = 100
	MinKeyLen            = 8
	MaxKeyLen            = 512
	minKeyLenForLastFour = 16
)

// ErrInvalidConfig 表示配置取值不合法；错误信息面向用户，可以直接展示。
var ErrInvalidConfig = errors.New("语义检索配置不合法")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w：%s", ErrInvalidConfig, fmt.Sprintf(format, args...))
}

var modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,99}$`)

// Config 是持久化的完整配置（不含密钥，密钥在 Vault 里）。
type Config struct {
	// BaseURL 是嵌入服务的地址，填到 /v1 为止，不带末尾斜杠，不含 /embeddings。
	BaseURL string `json:"base_url"`
	// Model 是模型名，原样放进请求。
	Model string `json:"model"`
	// Dimensions 是向量维度；0 表示不传，用服务的默认维度。
	Dimensions int `json:"dimensions"`
	// BatchSize 是一次请求最多带几条文本。
	BatchSize int `json:"batch_size"`
	// TimeoutSeconds 是单次请求的总超时。
	TimeoutSeconds int `json:"timeout_seconds"`
	// DailyTokenCap 是每天的 token 上限（Hub 本地日期）；0 = 不限。
	DailyTokenCap int64 `json:"daily_token_cap"`
	// AllowPrivate 打开后允许 http 与回环 / 内网地址，并按环境变量走代理——用于自建服务；
	// 代价是密钥可能以明文经过链路，也失去了拨号时的地址检查。默认关。
	AllowPrivate bool `json:"allow_private"`
	// MinScore 是语义命中的相似度下限（余弦相似度，MinMinScore–MaxMinScore）：低于它的命中不展示；改完立刻生效，不影响已嵌入的向量。
	// 库里没有这个字段的旧配置读出来是 DefaultMinScore（见 store 的 decode：在默认值之上解码）。
	MinScore float64 `json:"min_score"`
	// PricePerMillion 是用户按供应商官方定价自己填的单价（每百万 token 多少钱，币种见 PriceCurrency）；0 = 没填，界面不估算费用。
	// 只用于界面展示估算费用：不参与每日额度、限速与外发，Hub 也不预置任何价格（价格会变，各家不同）。
	PricePerMillion float64 `json:"price_per_million"`
	// PriceCurrency 是单价的币种标记（如 ¥ / $ / CNY），只用于展示；填了单价就必须填。
	PriceCurrency string `json:"price_currency"`
}

// DefaultConfig 是从未配置过时的取值。
func DefaultConfig() Config {
	return Config{
		BaseURL:        DefaultBaseURL,
		Model:          DefaultModel,
		Dimensions:     DefaultDimensions,
		BatchSize:      DefaultBatchSize,
		TimeoutSeconds: DefaultTimeoutSeconds,
		DailyTokenCap:  DefaultDailyTokenCap,
		MinScore:       DefaultMinScore,
	}
}

// roundTo 按小数位四舍五入：去掉 0.1+0.2 这类浮点噪声，也让保存与回显的数字一致。
func roundTo(v float64, places int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v // 交给 Validate 拒绝
	}
	p := math.Pow10(places)
	return math.Round(v*p) / p
}

// Normalize 只做无损整理（去空白、去末尾斜杠、数字取整到合理小数位），不改变含义。
// MinScore 为 0 视为「没设」，取默认值（手写的 Config{} 与旧数据都因此仍然合法）。
func (c Config) Normalize() Config {
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	c.Model = strings.TrimSpace(c.Model)
	c.PriceCurrency = strings.TrimSpace(c.PriceCurrency)
	if c.MinScore == 0 {
		c.MinScore = DefaultMinScore
	} else {
		c.MinScore = roundTo(c.MinScore, 3) // 0.0004 取整成 0 之后由 Validate 拒绝，不会被悄悄换成默认值
	}
	c.PricePerMillion = roundTo(c.PricePerMillion, 6)
	return c
}

// Validate 检查整张配置。错误是 ErrInvalidConfig 的包装，信息可直接展示。
func (c Config) Validate() error {
	if _, err := ParseBaseURL(c.BaseURL, c.AllowPrivate); err != nil {
		return invalid("%s", err.Error())
	}
	if c.Model == "" {
		return invalid("模型名不能为空")
	}
	if len(c.Model) > maxModelLen || !modelPattern.MatchString(c.Model) {
		return invalid("模型名只能含字母、数字和 . _ : / -，最长 %d 个字符", maxModelLen)
	}
	if c.Dimensions != 0 && (c.Dimensions < MinDimensions || c.Dimensions > MaxDimensions) {
		return invalid("向量维度要么填 0（用服务默认），要么在 %d–%d 之间", MinDimensions, MaxDimensions)
	}
	if c.BatchSize < 1 || c.BatchSize > MaxBatchSize {
		return invalid("批大小要在 1–%d 之间", MaxBatchSize)
	}
	if c.TimeoutSeconds < MinTimeoutSeconds || c.TimeoutSeconds > MaxTimeoutSeconds {
		return invalid("超时要在 %d–%d 秒之间", MinTimeoutSeconds, MaxTimeoutSeconds)
	}
	if c.DailyTokenCap != 0 && (c.DailyTokenCap < MinDailyTokenCap || c.DailyTokenCap > MaxDailyTokenCap) {
		return invalid("每日 token 上限要么填 0（不限），要么在 %d–%d 之间", MinDailyTokenCap, int64(MaxDailyTokenCap))
	}
	if math.IsNaN(c.MinScore) || c.MinScore < MinMinScore || c.MinScore > MaxMinScore {
		return invalid("相似度下限要在 %.2f–%.2f 之间", MinMinScore, MaxMinScore)
	}
	if math.IsNaN(c.PricePerMillion) || math.IsInf(c.PricePerMillion, 0) || c.PricePerMillion < 0 || c.PricePerMillion > MaxPricePerMillion {
		return invalid("单价要在 0–%.0f 之间（0 表示不估算费用）", MaxPricePerMillion)
	}
	if utf8.RuneCountInString(c.PriceCurrency) > MaxCurrencyLen {
		return invalid("币种标记最多 %d 个字符", MaxCurrencyLen)
	}
	if strings.IndexFunc(c.PriceCurrency, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return invalid("币种标记里不能有空白或控制字符")
	}
	if c.PricePerMillion > 0 && c.PriceCurrency == "" {
		return invalid("填了单价，请同时填币种标记（如 ¥ 或 $）")
	}
	return nil
}

// Update 是部分更新：没给的字段保持原值。
type Update struct {
	BaseURL         *string  `json:"base_url"`
	Model           *string  `json:"model"`
	Dimensions      *int     `json:"dimensions"`
	BatchSize       *int     `json:"batch_size"`
	TimeoutSeconds  *int     `json:"timeout_seconds"`
	DailyTokenCap   *int64   `json:"daily_token_cap"`
	AllowPrivate    *bool    `json:"allow_private"`
	MinScore        *float64 `json:"min_score"`
	PricePerMillion *float64 `json:"price_per_million"`
	PriceCurrency   *string  `json:"price_currency"`
}

// ApplyTo 把更新叠加在 cur 上，返回已整理的新配置（不校验）。
func (u Update) ApplyTo(cur Config) Config {
	if u.BaseURL != nil {
		cur.BaseURL = *u.BaseURL
	}
	if u.Model != nil {
		cur.Model = *u.Model
	}
	if u.Dimensions != nil {
		cur.Dimensions = *u.Dimensions
	}
	if u.BatchSize != nil {
		cur.BatchSize = *u.BatchSize
	}
	if u.TimeoutSeconds != nil {
		cur.TimeoutSeconds = *u.TimeoutSeconds
	}
	if u.DailyTokenCap != nil {
		cur.DailyTokenCap = *u.DailyTokenCap
	}
	if u.AllowPrivate != nil {
		cur.AllowPrivate = *u.AllowPrivate
	}
	if u.MinScore != nil {
		cur.MinScore = *u.MinScore
	}
	if u.PricePerMillion != nil {
		cur.PricePerMillion = *u.PricePerMillion
	}
	if u.PriceCurrency != nil {
		cur.PriceCurrency = *u.PriceCurrency
	}
	return cur.Normalize()
}

// Limits 是各数字字段的合法范围，随 GET 一起给界面。
type Limits struct {
	MinDimensions      int     `json:"min_dimensions"`
	MaxDimensions      int     `json:"max_dimensions"`
	MaxBatchSize       int     `json:"max_batch_size"`
	MinTimeoutSeconds  int     `json:"min_timeout_seconds"`
	MaxTimeoutSeconds  int     `json:"max_timeout_seconds"`
	MinDailyTokenCap   int64   `json:"min_daily_token_cap"`
	MaxDailyTokenCap   int64   `json:"max_daily_token_cap"`
	MinKeyLen          int     `json:"min_key_len"`
	MaxKeyLen          int     `json:"max_key_len"`
	MinMinScore        float64 `json:"min_min_score"`
	MaxMinScore        float64 `json:"max_min_score"`
	MaxPricePerMillion float64 `json:"max_price_per_million"`
	MaxCurrencyLen     int     `json:"max_currency_len"`
}

// DefaultLimits 返回当前版本的范围。
func DefaultLimits() Limits {
	return Limits{
		MinDimensions: MinDimensions, MaxDimensions: MaxDimensions, MaxBatchSize: MaxBatchSize,
		MinTimeoutSeconds: MinTimeoutSeconds, MaxTimeoutSeconds: MaxTimeoutSeconds,
		MinDailyTokenCap: MinDailyTokenCap, MaxDailyTokenCap: MaxDailyTokenCap,
		MinKeyLen: MinKeyLen, MaxKeyLen: MaxKeyLen,
		MinMinScore: MinMinScore, MaxMinScore: MaxMinScore,
		MaxPricePerMillion: MaxPricePerMillion, MaxCurrencyLen: MaxCurrencyLen,
	}
}

// ParseBaseURL 解析并校验服务地址，返回规整后的 URL（无末尾斜杠）。
// 默认只收 https；allowPrivate 时也收 http。无论哪种，地址里都不许有用户信息、查询串、片段，
// 也不许以 /embeddings 结尾（请求时由客户端拼）。主机是字面 IP 或 localhost 时，在这里就按「内网」拦下（早报错，拨号时还会再查一次）。
func ParseBaseURL(raw string, allowPrivate bool) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("服务地址不能为空")
	}
	if len(raw) > maxBaseURLLen {
		return nil, fmt.Errorf("服务地址太长（最多 %d 个字符）", maxBaseURLLen)
	}
	if strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return nil, errors.New("服务地址里不能有空白或控制字符")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errors.New("服务地址不是有效的网址（应形如 https://host/v1）")
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme == "https":
	case scheme == "http" && allowPrivate:
	case scheme == "http":
		return nil, errors.New("默认只允许 https；自建服务要用 http 时，请先打开「允许 http 与内网地址」")
	default:
		return nil, errors.New("服务地址只能以 https:// 开头")
	}
	if u.User != nil {
		return nil, errors.New("服务地址里不能带用户名或密码")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("服务地址里不能带查询串或片段（# ?）")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil, errors.New("服务地址缺少主机名")
	}
	if p := u.Port(); p != "" {
		if n := atoiPort(p); n < 1 || n > 65535 {
			return nil, errors.New("服务地址里的端口无效")
		}
	}
	u.Scheme = scheme
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	if strings.HasSuffix(strings.ToLower(u.Path), "/embeddings") {
		return nil, errors.New("服务地址请填到 /v1 为止，不要带 /embeddings")
	}
	if !allowPrivate {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return nil, errors.New("默认不允许连接本机或内网地址；自建服务请先打开「允许 http 与内网地址」")
		}
		if ip, ok := parseIPLiteral(host); ok && blockedAddr(ip) {
			return nil, errors.New("默认不允许连接本机、内网或保留地址；自建服务请先打开「允许 http 与内网地址」")
		}
	}
	return u, nil
}

func atoiPort(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
		if n > 65535 {
			return -1
		}
	}
	return n
}

// BoundHost 是密钥绑定的主机标识：小写主机名 + 端口（缺省按协议补 443 / 80）。
// 同一个服务换路径（/v1 → /v2）不算换主机；换了主机或端口，已保存的密钥就不再可用，要重新粘贴。
func BoundHost(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "http") {
			port = "80"
		} else {
			port = "443"
		}
	}
	if strings.Contains(host, ":") { // IPv6 字面量
		return "[" + host + "]:" + port
	}
	return host + ":" + port
}

// ValidateAPIKey 整理并检查用户粘贴的密钥：去首尾空白；长度 8–512；只能是可见 ASCII，中间不许有空白。
// 错误信息不含密钥本身。
func ValidateAPIKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", errors.New("密钥不能为空")
	}
	if len(key) < MinKeyLen {
		return "", fmt.Errorf("密钥太短（至少 %d 个字符）", MinKeyLen)
	}
	if len(key) > MaxKeyLen {
		return "", fmt.Errorf("密钥太长（最多 %d 个字符）", MaxKeyLen)
	}
	for _, r := range key {
		if r < 0x21 || r > 0x7e {
			return "", errors.New("密钥里有空白、中文或不可见字符，请重新复制（只应含字母、数字和常见符号）")
		}
	}
	return key, nil
}

// LastFour 返回给界面看的末四位；密钥不够长（< 16）时一个字符都不露。
func LastFour(key string) string {
	if len(key) < minKeyLenForLastFour {
		return ""
	}
	return key[len(key)-4:]
}
