package embedding

import (
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strings"
	"testing"
)

// 相似度下限与单价（#273 / Q152）：默认值、整理、合法范围、部分更新、旧数据兼容。
func TestMinScoreAndPriceDefaultsNormalizeAndBounds(t *testing.T) {
	d := DefaultConfig()
	if d.MinScore != 0.50 || DefaultMinScore != 0.50 {
		t.Fatalf("默认相似度下限应是 0.50：%v / %v", d.MinScore, DefaultMinScore)
	}
	if d.PricePerMillion != 0 || d.PriceCurrency != "" {
		t.Fatalf("不预置任何价格：%+v", d)
	}

	// 手写的 Config{}（下限为 0）整理后取默认下限，仍然合法
	zero := Config{BaseURL: DefaultBaseURL, Model: DefaultModel, Dimensions: 1024, BatchSize: 10, TimeoutSeconds: 60}.Normalize()
	if zero.MinScore != DefaultMinScore || zero.Validate() != nil {
		t.Fatalf("下限为 0 应取默认值并合法：%+v %v", zero, zero.Validate())
	}

	// 取整：下限三位小数、单价六位小数；币种去首尾空白
	c := d
	c.MinScore = 0.5555
	c.PricePerMillion = 0.1 + 0.2 // 0.30000000000000004
	c.PriceCurrency = "  ¥ "
	c = c.Normalize()
	if c.MinScore != 0.556 || c.PricePerMillion != 0.3 || c.PriceCurrency != "¥" {
		t.Fatalf("整理结果不对：%+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("整理后应合法：%v", err)
	}

	// 边界值都合法：下限 0.20 / 0.90，单价 0 与上限，币种恰好 8 个字、单价为 0 时币种可空
	for _, tc := range []struct {
		name   string
		mutate func(*Config)
	}{
		{"下限最小", func(c *Config) { c.MinScore = MinMinScore }},
		{"下限最大", func(c *Config) { c.MinScore = MaxMinScore }},
		{"单价上限", func(c *Config) { c.PricePerMillion = MaxPricePerMillion; c.PriceCurrency = "$" }},
		{"币种八个字", func(c *Config) { c.PricePerMillion = 1; c.PriceCurrency = "人民币人民币人民" }},
		{"单价为零币种可空", func(c *Config) { c.PricePerMillion = 0; c.PriceCurrency = "" }},
		{"单价为零币种可留", func(c *Config) { c.PricePerMillion = 0; c.PriceCurrency = "¥" }},
	} {
		cfg := DefaultConfig()
		tc.mutate(&cfg)
		if err := cfg.Normalize().Validate(); err != nil {
			t.Fatalf("%s 应合法：%v", tc.name, err)
		}
	}
}

func TestUpdateApplyToCoversMinScoreAndPrice(t *testing.T) {
	cur := DefaultConfig()
	ms, price, cur2 := 0.62, 0.5, "¥"
	got := Update{MinScore: &ms, PricePerMillion: &price, PriceCurrency: &cur2}.ApplyTo(cur)
	if got.MinScore != 0.62 || got.PricePerMillion != 0.5 || got.PriceCurrency != "¥" {
		t.Fatalf("三个新字段应被应用：%+v", got)
	}
	// 没给的字段保持原值；只改币种也行
	empty := ""
	back := Update{PricePerMillion: ptrFloat(0), PriceCurrency: &empty}.ApplyTo(got)
	if back.MinScore != 0.62 || back.PricePerMillion != 0 || back.PriceCurrency != "" || back.BaseURL != cur.BaseURL {
		t.Fatalf("清掉单价与币种后其余字段不该变：%+v", back)
	}
	if err := back.Validate(); err != nil {
		t.Fatalf("清掉单价后应合法：%v", err)
	}
}

// 旧版本存下的配置（没有这三个字段）读出来仍然合法；新字段原样往返。
func TestConfigJSONRoundTripAndLegacyShape(t *testing.T) {
	d := DefaultConfig()
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"min_score":0.5`, `"price_per_million":0`, `"price_currency":""`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("JSON 里应含 %s：%s", key, raw)
		}
	}
	// 旧数据：在默认值之上解码（与 store.decodeEmbeddingConfig 一致），缺的字段保持默认
	legacy := `{"base_url":"https://example.com/v1","model":"m1","dimensions":512,"batch_size":5,"timeout_seconds":30,"daily_token_cap":2000,"allow_private":false}`
	c := DefaultConfig()
	if err := json.Unmarshal([]byte(legacy), &c); err != nil {
		t.Fatal(err)
	}
	c = c.Normalize()
	if c.MinScore != DefaultMinScore || c.PricePerMillion != 0 || c.PriceCurrency != "" || c.Model != "m1" || c.Validate() != nil {
		t.Fatalf("旧数据应读成默认的新字段且合法：%+v %v", c, c.Validate())
	}
}

func ptrFloat(v float64) *float64 { return &v }

func TestDefaultConfigIsValid(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatalf("默认配置应当合法: %v", err)
	}
	c := DefaultConfig()
	if c.AllowPrivate {
		t.Fatalf("默认必须是严格模式（不允许内网与 http）")
	}
	if c.BaseURL != DefaultBaseURL || c.Model != DefaultModel || c.Dimensions != 1024 || c.BatchSize != 10 || c.TimeoutSeconds != 60 || c.DailyTokenCap != 1_000_000 {
		t.Fatalf("默认值与方案不一致: %+v", c)
	}
}

func TestConfigValidateRejectsBadInput(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"空地址", func(c *Config) { c.BaseURL = "" }, "不能为空"},
		{"http 默认拒绝", func(c *Config) { c.BaseURL = "http://example.com/v1" }, "只允许 https"},
		{"不是网址", func(c *Config) { c.BaseURL = "not a url" }, "空白"},
		{"缺协议", func(c *Config) { c.BaseURL = "example.com/v1" }, "有效的网址"},
		{"ftp 协议", func(c *Config) { c.BaseURL = "ftp://example.com/v1" }, "https://"},
		{"带用户信息", func(c *Config) { c.BaseURL = "https://user:pw@example.com/v1" }, "用户名或密码"},
		{"带查询串", func(c *Config) { c.BaseURL = "https://example.com/v1?key=1" }, "查询串"},
		{"带片段", func(c *Config) { c.BaseURL = "https://example.com/v1#x" }, "查询串或片段"},
		{"带 /embeddings", func(c *Config) { c.BaseURL = "https://example.com/v1/embeddings" }, "/embeddings"},
		{"localhost", func(c *Config) { c.BaseURL = "https://localhost/v1" }, "本机或内网"},
		{"子域 localhost", func(c *Config) { c.BaseURL = "https://a.localhost/v1" }, "本机或内网"},
		{"回环 IP", func(c *Config) { c.BaseURL = "https://127.0.0.1/v1" }, "本机、内网或保留"},
		{"私网 IP", func(c *Config) { c.BaseURL = "https://10.1.2.3/v1" }, "本机、内网或保留"},
		{"元数据 IP", func(c *Config) { c.BaseURL = "https://169.254.169.254/v1" }, "本机、内网或保留"},
		{"IPv6 回环", func(c *Config) { c.BaseURL = "https://[::1]/v1" }, "本机、内网或保留"},
		{"端口为 0", func(c *Config) { c.BaseURL = "https://example.com:0/v1" }, "端口"},
		{"端口超界", func(c *Config) { c.BaseURL = "https://example.com:70000/v1" }, "端口"},
		{"地址含空格", func(c *Config) { c.BaseURL = "https://exa mple.com/v1" }, "空白"},
		{"地址过长", func(c *Config) { c.BaseURL = "https://example.com/" + strings.Repeat("a", 400) }, "太长"},
		{"空模型", func(c *Config) { c.Model = "" }, "模型名不能为空"},
		{"模型名带空格", func(c *Config) { c.Model = "a b" }, "模型名"},
		{"模型名带引号", func(c *Config) { c.Model = `x"y` }, "模型名"},
		{"模型名过长", func(c *Config) { c.Model = strings.Repeat("m", 101) }, "模型名"},
		{"维度过小", func(c *Config) { c.Dimensions = 5 }, "向量维度"},
		{"维度过大", func(c *Config) { c.Dimensions = 5000 }, "向量维度"},
		{"批大小 0", func(c *Config) { c.BatchSize = 0 }, "批大小"},
		{"批大小过大", func(c *Config) { c.BatchSize = 26 }, "批大小"},
		{"超时过短", func(c *Config) { c.TimeoutSeconds = 4 }, "超时"},
		{"超时过长", func(c *Config) { c.TimeoutSeconds = 301 }, "超时"},
		{"上限过小", func(c *Config) { c.DailyTokenCap = 500 }, "每日 token 上限"},
		{"上限为负", func(c *Config) { c.DailyTokenCap = -1 }, "每日 token 上限"},
		{"上限过大", func(c *Config) { c.DailyTokenCap = MaxDailyTokenCap + 1 }, "每日 token 上限"},
		{"相似度下限过低", func(c *Config) { c.MinScore = 0.19 }, "相似度下限"},
		{"相似度下限过高", func(c *Config) { c.MinScore = 0.91 }, "相似度下限"},
		{"相似度下限为负", func(c *Config) { c.MinScore = -0.5 }, "相似度下限"},
		{"相似度下限不是数", func(c *Config) { c.MinScore = math.NaN() }, "相似度下限"},
		{"相似度下限取整成零不会被换成默认值", func(c *Config) { c.MinScore = 0.0004 }, "相似度下限"},
		{"单价为负", func(c *Config) { c.PricePerMillion = -1; c.PriceCurrency = "¥" }, "单价"},
		{"单价过大", func(c *Config) { c.PricePerMillion = MaxPricePerMillion + 1; c.PriceCurrency = "¥" }, "单价"},
		{"单价是无穷", func(c *Config) { c.PricePerMillion = math.Inf(1); c.PriceCurrency = "¥" }, "单价"},
		{"单价不是数", func(c *Config) { c.PricePerMillion = math.NaN(); c.PriceCurrency = "¥" }, "单价"},
		{"填了单价没填币种", func(c *Config) { c.PricePerMillion = 0.5 }, "币种"},
		{"币种过长", func(c *Config) { c.PricePerMillion = 0.5; c.PriceCurrency = "ABCDEFGHI" }, "币种标记最多"},
		{"币种带空格", func(c *Config) { c.PricePerMillion = 0.5; c.PriceCurrency = "C N" }, "空白"},
		{"币种带控制字符", func(c *Config) { c.PricePerMillion = 0.5; c.PriceCurrency = "C\x07" }, "空白或控制"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := DefaultConfig()
			tc.mutate(&c)
			err := c.Normalize().Validate()
			if err == nil {
				t.Fatalf("应当拒绝")
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("错误应包装 ErrInvalidConfig: %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息应含 %q，实际 %q", tc.want, err.Error())
			}
		})
	}
}

func TestConfigValidateAcceptsBoundaryValues(t *testing.T) {
	ok := []func(*Config){
		func(c *Config) { c.Dimensions = 0 },
		func(c *Config) { c.Dimensions = MinDimensions },
		func(c *Config) { c.Dimensions = MaxDimensions },
		func(c *Config) { c.BatchSize = 1 },
		func(c *Config) { c.BatchSize = MaxBatchSize },
		func(c *Config) { c.TimeoutSeconds = MinTimeoutSeconds },
		func(c *Config) { c.TimeoutSeconds = MaxTimeoutSeconds },
		func(c *Config) { c.DailyTokenCap = 0 },
		func(c *Config) { c.DailyTokenCap = MinDailyTokenCap },
		func(c *Config) { c.Model = "text-embedding-v4" },
		func(c *Config) { c.Model = "org/model:1.2_x" },
		func(c *Config) { c.BaseURL = "https://example.com" },
		func(c *Config) { c.BaseURL = "https://example.com:8443/api/v1/" },
		func(c *Config) { c.BaseURL = "HTTPS://Example.COM/V1" },
	}
	for i, m := range ok {
		c := DefaultConfig()
		m(&c)
		if err := c.Normalize().Validate(); err != nil {
			t.Fatalf("边界值 #%d 应当合法: %v", i, err)
		}
	}
}

func TestAllowPrivateOpensHTTPAndInternalAddresses(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:8080/v1", "http://localhost:9000/v1", "https://10.0.0.5/v1", "http://[::1]:3000/v1", "http://embed.internal/v1"} {
		c := DefaultConfig()
		c.BaseURL = raw
		if err := c.Validate(); err == nil {
			t.Fatalf("严格模式应拒绝 %s", raw)
		}
		c.AllowPrivate = true
		if err := c.Validate(); err != nil {
			t.Fatalf("允许内网时应接受 %s: %v", raw, err)
		}
	}
	// 就算允许内网，用户信息 / 查询串 / 片段仍然不行。
	c := DefaultConfig()
	c.AllowPrivate = true
	for _, raw := range []string{"http://u:p@127.0.0.1/v1", "http://127.0.0.1/v1?x=1", "http://127.0.0.1/v1#f"} {
		c.BaseURL = raw
		if err := c.Validate(); err == nil {
			t.Fatalf("允许内网时也应拒绝 %s", raw)
		}
	}
}

func TestParseBaseURLNormalizes(t *testing.T) {
	u, err := ParseBaseURL("  HTTPS://Example.COM:8443/V1///  ", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.String(); got != "https://example.com:8443/V1" {
		t.Fatalf("规整结果不对: %s", got)
	}
}

func TestUpdateApplyToIsPartial(t *testing.T) {
	cur := DefaultConfig()
	model, batch := "text-embedding-v4", 5
	got := Update{Model: &model, BatchSize: &batch}.ApplyTo(cur)
	if got.Model != "text-embedding-v4" || got.BatchSize != 5 {
		t.Fatalf("给出的字段应生效: %+v", got)
	}
	if got.BaseURL != cur.BaseURL || got.Dimensions != cur.Dimensions || got.TimeoutSeconds != cur.TimeoutSeconds || got.DailyTokenCap != cur.DailyTokenCap || got.AllowPrivate != cur.AllowPrivate {
		t.Fatalf("没给的字段必须保持原值: %+v", got)
	}
	// 显式给 0 / false 也要生效（不能把「给了 0」当成「没给」）。
	zero, off := 0, false
	cap0 := int64(0)
	cur.AllowPrivate = true
	got = Update{Dimensions: &zero, DailyTokenCap: &cap0, AllowPrivate: &off}.ApplyTo(cur)
	if got.Dimensions != 0 || got.DailyTokenCap != 0 || got.AllowPrivate {
		t.Fatalf("显式的零值必须生效: %+v", got)
	}
	// 地址会被整理（去空白、去末尾斜杠）。
	addr := "  https://example.com/v1/  "
	if got = (Update{BaseURL: &addr}).ApplyTo(cur); got.BaseURL != "https://example.com/v1" {
		t.Fatalf("地址应被整理: %q", got.BaseURL)
	}
}

func TestBoundHost(t *testing.T) {
	cases := map[string]string{
		"https://dashscope.aliyuncs.com/compatible-mode/v1": "dashscope.aliyuncs.com:443",
		"https://Example.COM:8443/v1":                       "example.com:8443",
		"http://127.0.0.1/v1":                               "127.0.0.1:80",
		"http://127.0.0.1:18790/v1":                         "127.0.0.1:18790",
		"https://[2001:4860:4860::8888]/v1":                 "[2001:4860:4860::8888]:443",
	}
	for raw, want := range cases {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := BoundHost(u); got != want {
			t.Errorf("BoundHost(%s) = %s，应为 %s", raw, got, want)
		}
	}
	// 同一主机换路径不算换主机。
	a, _ := url.Parse("https://example.com/v1")
	b, _ := url.Parse("https://example.com/other/path")
	if BoundHost(a) != BoundHost(b) {
		t.Fatalf("换路径不应改变绑定主机")
	}
	// 换端口算换主机。
	c, _ := url.Parse("https://example.com:444/v1")
	if BoundHost(a) == BoundHost(c) {
		t.Fatalf("换端口必须算换主机")
	}
}

func TestValidateAPIKey(t *testing.T) {
	good := []string{"sk-0123456789abcdef", "  sk-0123456789abcdef\n", "ABCDEFGH", "a.b-c_d/e+f=g~h!"}
	for _, k := range good {
		got, err := ValidateAPIKey(k)
		if err != nil {
			t.Fatalf("%q 应当合法: %v", k, err)
		}
		if got != strings.TrimSpace(k) {
			t.Fatalf("应去掉首尾空白: %q", got)
		}
	}
	bad := map[string]string{
		"":                       "不能为空",
		"   ":                    "不能为空",
		"short":                  "太短",
		strings.Repeat("a", 513): "太长",
		"sk-abc def ghi jkl":     "空白",
		"sk-中文密钥abcdefgh":        "空白、中文",
		"sk-abc\x00defghi":       "不可见",
		"sk-abcdefgh\tijkl":      "空白",
	}
	for k, want := range bad {
		_, err := ValidateAPIKey(k)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q 应报错含 %q，实际 %v", k, want, err)
		}
		// 错误信息不得带出密钥本身（只在够长、够像密钥时才有意义，这里全部检查）。
		if k != "" && strings.TrimSpace(k) != "" && len(strings.TrimSpace(k)) >= 5 && strings.Contains(err.Error(), strings.TrimSpace(k)) {
			t.Fatalf("错误信息里不得含密钥: %v", err)
		}
	}
}

func TestLastFour(t *testing.T) {
	if got := LastFour("sk-0123456789abcdef"); got != "cdef" {
		t.Fatalf("够长的密钥应给末四位: %q", got)
	}
	if got := LastFour("sk-short-key"); got != "" { // 12 位：不够长，一个字符都不露
		t.Fatalf("太短的密钥不应露出末四位: %q", got)
	}
	if got := LastFour(strings.Repeat("x", 15)); got != "" {
		t.Fatalf("15 位仍不够长: %q", got)
	}
	if got := LastFour(strings.Repeat("x", 16)); got != "xxxx" {
		t.Fatalf("16 位刚好够: %q", got)
	}
}
