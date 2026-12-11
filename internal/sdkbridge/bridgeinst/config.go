package bridgeinst

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Mirror 是一个下载镜像：「前缀 + 原始地址」这一种写法（https://镜像域名/ + https://github.com/…）。
// 名字是它在界面、审计与进度里的唯一标识（前缀里可能带令牌，从不出现在输出里）。
type Mirror struct {
	Name   string
	Prefix string
}

// officialSourceName 是官方源的名字；镜像不能叫这个名字，也不能叫 auto。
const officialSourceName = "github"

var mirrorNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

// ParseMirror 解析 `名字=前缀`（Hub 用重复的 --mirror 传给垫片）。前缀必须是 https（allowHTTP 只给测试）、有主机名、不是 IP 字面量 / 环回，
// 末尾没有斜杠就补一个。
func ParseMirror(spec string, allowHTTP bool) (Mirror, error) {
	name, prefix, ok := strings.Cut(spec, "=")
	name, prefix = strings.TrimSpace(name), strings.TrimSpace(prefix)
	if !ok || name == "" || prefix == "" {
		return Mirror{}, errf(CodeInvalidArgument, "镜像要写成 名字=前缀 的样子（例如 my-mirror=https://镜像域名/）")
	}
	if !mirrorNameRe.MatchString(name) {
		return Mirror{}, errf(CodeInvalidArgument, "镜像名 %q 不合法：1～32 个字母、数字、点、下划线或连字符", name)
	}
	if low := strings.ToLower(name); low == officialSourceName || low == "auto" {
		return Mirror{}, errf(CodeInvalidArgument, "镜像不能叫 %q（那是保留名）", name)
	}
	u, err := url.Parse(prefix)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Mirror{}, errf(CodeInvalidArgument, "镜像 %q 的前缀不合法：要一个 https 地址，不带账号、查询串与片段", name)
	}
	if u.Scheme != "https" && !(allowHTTP && u.Scheme == "http") {
		return Mirror{}, errf(CodeInvalidArgument, "镜像 %q 的前缀必须是 https", name)
	}
	if !allowHTTP && !publicHostname(u.Hostname()) {
		return Mirror{}, errf(CodeInvalidArgument, "镜像 %q 的前缀指向 IP 地址或本机 / 内网名字，不接受", name)
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return Mirror{Name: name, Prefix: prefix}, nil
}

// publicHostname：不是 IP 字面量、不是 localhost 与常见的本机 / 内网后缀。DNS 解析到内网的名字挡不住（用代理的环境里解析本来就在代理那头），
// 所以这只是缩小面；完整性靠哈希。
func publicHostname(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "" || h == "localhost" {
		return false
	}
	if ip := net.ParseIP(strings.Trim(h, "[]")); ip != nil {
		return false
	}
	for _, suf := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa", ".localdomain"} {
		if strings.HasSuffix(h, suf) {
			return false
		}
	}
	return !strings.Contains(h, "%") // 带区域的 IPv6
}

// Config 是一次 bridge 操作的全部输入。零值字段取生产默认；带「测试」字样的字段只给单元测试用，命令行不暴露。
type Config struct {
	// StateDir 是垫片的状态目录；桥装在它下面的 bridge/。
	StateDir string
	// Platform 零值 = 本机。
	Platform Platform
	// Out 是输出器；nil = 丢弃。
	Out *Emitter
	// Mirrors 是配置的下载镜像（按顺序，官方源总是候选）。
	Mirrors []Mirror
	// ArchiveSHA256 是手工钉的压缩包哈希（--archive-sha256）。
	ArchiveSHA256 string
	// UserAgent 默认 relaymesh-sdk-agent。
	UserAgent string
	// Env 是握手自检时交给桥进程的基础环境来源（命令行入口把自己收到的环境传进来）；nil = 本进程环境。
	Env []string

	// ---- 网络（测试可替换）----
	Transport     http.RoundTripper // nil = 带 ProxyFromEnvironment 的默认传输
	APIBase       string            // 默认 https://api.github.com
	ReleaseBase   string            // 默认 https://github.com/cursor/sdk-bridge/releases
	OfficialHosts []string          // 官方源允许跳转到的主机；默认 github.com / api.github.com / *.githubusercontent.com
	AllowHTTP     bool              // 测试：允许 http 地址（生产绝不）

	// ---- 时限与限额（测试可调小）----
	APITimeout       time.Duration // 一次 API / 重定向请求，默认 10 秒
	ProbeTimeout     time.Duration // 探测，默认 8 秒
	StallTimeout     time.Duration // 下载多久没有进展就当断了，默认 60 秒
	TotalTimeout     time.Duration // 一次安装里全部下载的总时限，默认 15 分钟
	MaxAttempts      int           // 下载尝试次数，默认 3
	RetryBackoff     time.Duration // 两次下载尝试之间的等待；0 = 1 秒，负数 = 不等（测试）
	MaxArchive       int64         // 压缩包上限，默认 200 MB
	MaxUnpacked      int64         // 解压后总量上限，默认 400 MB
	MinFreeBytes     int64         // 状态目录所在分区的最小可用空间，默认 300 MB
	SelfCheckTimeout time.Duration // 握手自检的总时限，默认 20 秒

	// selfCheckEnv 是测试用的、交给桥进程的额外环境（生产没有）。
	selfCheckEnv []string
	// now 可替换时间（测试）。
	now func() time.Time
}

const (
	defaultAPITimeout       = 10 * time.Second
	defaultProbeTimeout     = 8 * time.Second
	defaultStallTimeout     = 60 * time.Second
	defaultTotalTimeout     = 15 * time.Minute
	defaultMaxAttempts      = 3
	defaultMaxArchive       = 200 << 20
	defaultMaxUnpacked      = 400 << 20
	defaultMinFree          = 300 << 20
	defaultSelfCheckTimeout = 20 * time.Second
	maxJSONBody             = 2 << 20
)

// withDefaults 返回补齐默认值的拷贝。
func (c Config) withDefaults() Config {
	if c.Platform == (Platform{}) {
		c.Platform = HostPlatform()
	}
	if c.Out == nil {
		c.Out = NewEmitter(nil, false, NewRedactor())
	}
	if c.Out.red == nil {
		c.Out.red = NewRedactor()
	}
	for _, m := range c.Mirrors {
		c.Out.red.AddMirror(m.Name, m.Prefix)
	}
	if c.UserAgent == "" {
		c.UserAgent = "relaymesh-sdk-agent"
	}
	if c.APIBase == "" {
		c.APIBase = defaultAPIBase
	}
	if c.ReleaseBase == "" {
		c.ReleaseBase = defaultReleaseURL
	}
	if len(c.OfficialHosts) == 0 {
		c.OfficialHosts = []string{"github.com", "api.github.com", "*.githubusercontent.com"}
	}
	if c.APITimeout <= 0 {
		c.APITimeout = defaultAPITimeout
	}
	if c.ProbeTimeout <= 0 {
		c.ProbeTimeout = defaultProbeTimeout
	}
	if c.StallTimeout <= 0 {
		c.StallTimeout = defaultStallTimeout
	}
	if c.TotalTimeout <= 0 {
		c.TotalTimeout = defaultTotalTimeout
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = defaultMaxAttempts
	}
	if c.MaxArchive <= 0 {
		c.MaxArchive = defaultMaxArchive
	}
	if c.MaxUnpacked <= 0 {
		c.MaxUnpacked = defaultMaxUnpacked
	}
	if c.MinFreeBytes <= 0 {
		c.MinFreeBytes = defaultMinFree
	}
	if c.SelfCheckTimeout <= 0 {
		c.SelfCheckTimeout = defaultSelfCheckTimeout
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c
}

// hostAllowed 判断官方源的重定向主机是否在白名单里（支持 *.suffix）。
func hostAllowed(patterns []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, p := range patterns {
		p = strings.ToLower(p)
		if strings.HasPrefix(p, "*.") {
			if strings.HasSuffix(host, p[1:]) && len(host) > len(p)-1 {
				return true
			}
			continue
		}
		if host == p {
			return true
		}
	}
	return false
}
