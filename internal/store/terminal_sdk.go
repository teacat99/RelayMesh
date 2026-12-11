package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// Cursor SDK 桥管理（#384 二期）的 Hub 侧设置。放在 system_settings 里，沿用终端偏好 / 启动器预设的存法：
// 不新增表与列，旧版本读不到这个键就当没有设置。
//
//   - TerminalSDKKey 的值是 JSON（TerminalSDKSettings）：下载镜像清单、自动检测开关、主机访问本 Hub 的地址；
//   - TerminalSDKKeyKey 的值是 Hub 保管的 Cursor API Key 的**密文**（embedding.Vault 的密封格式，见 internal/terminal/sdk_key.go）：
//     库里永远没有明文，备份与回滚点里也只有密文。

const (
	// TerminalSDKKey 是 SDK 桥管理设置在 system_settings 表里的键。
	TerminalSDKKey = "terminal_sdk"
	// TerminalSDKKeyKey 是 Hub 保管的 Cursor API Key（密文）的键。
	TerminalSDKKeyKey = "terminal_sdk_key"

	// MaxSDKMirrors 是镜像清单的条数上限：镜像只是「更快的下载源」，几条就够；上限防的是把命令行撑到装不下。
	MaxSDKMirrors = 8
	// MaxSDKMirrorPrefixLen 是单个镜像前缀的最大长度（字节）。
	MaxSDKMirrorPrefixLen = 512
	// MaxSDKHubURLLen 是「主机访问本 Hub 的地址」的最大长度（字节）。
	MaxSDKHubURLLen = 256

	// SDKDetectAuto 是自动检测的默认值（空串，保持和「没设置过」一致）；SDKDetectOff 关闭自动检测。
	SDKDetectAuto = ""
	SDKDetectOff  = "off"
)

// ErrInvalidSDKSettings 表示 SDK 桥管理设置不合法；错误信息面向用户。
var ErrInvalidSDKSettings = errors.New("SDK 设置不合法")

// SDKMirror 是一个下载镜像：名字（审计、进度、界面里只出现它）与前缀（可能带令牌，只在命令行里出现，运行记录里脱敏）。
type SDKMirror struct {
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
}

// TerminalSDKSettings 是 SDK 桥管理的 Hub 侧设置。零值 = 没有镜像、自动检测开、地址取环境变量 / 设置页的「对外地址」。
type TerminalSDKSettings struct {
	// Mirrors 是下载镜像（只影响速度，不影响信任：哈希只认可信来源，见方案 §3.3）。
	Mirrors []SDKMirror `json:"mirrors,omitempty"`
	// Detect 是自动检测：空串 = 开（默认）；"off" = 关。检测只读、不自动安装。
	Detect string `json:"detect,omitempty"`
	// HubURL 是主机访问本 Hub 的地址（取垫片、取 Key 票据都用它）；空 = 用环境变量 RELAYMESH_PUBLIC_URL 或设置页的「对外地址」。
	HubURL string `json:"hub_url,omitempty"`
}

var (
	// 镜像名比垫片的规则多一条：必须以字母或数字开头（名字会出现在 --source 与 --mirror 的值里，以 - 开头容易被误认成参数）。
	sdkMirrorNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
	sdkHostnameRe   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	sdkPathRe       = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)*/?$`)
)

// sdkReservedMirrorNames 是镜像不能用的名字：垫片里 github 指官方源、auto 指自动选择（与垫片 bridgeinst.ParseMirror 一致）。
func sdkReservedMirrorName(name string) bool {
	low := strings.ToLower(name)
	return low == "github" || low == "auto"
}

// sdkPublicHostname 与垫片的 publicHostname 同一个口径：不是 IP 字面量、不是 localhost 与常见的本机 / 内网后缀。
// 这只是缩小面（DNS 解析到内网的名字挡不住）；完整性靠哈希。
func sdkPublicHostname(h string) bool {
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
	return !strings.Contains(h, "%")
}

// NormalizeSDKMirror 校验并规整一个镜像：规则与垫片自己解析 `--mirror 名字=前缀` 时完全一致
// （垫片遇到不合法的镜像会拒绝整条命令，所以 Hub 必须在保存时就挡住；两边是否一致由测试逐条对照）。
func NormalizeSDKMirror(m SDKMirror) (SDKMirror, error) {
	name, prefix := strings.TrimSpace(m.Name), strings.TrimSpace(m.Prefix)
	if name == "" || prefix == "" {
		return SDKMirror{}, fmt.Errorf("%w：镜像要写名字和前缀（例如 my-mirror 与 https://镜像域名/）", ErrInvalidSDKSettings)
	}
	if !sdkMirrorNameRe.MatchString(name) {
		return SDKMirror{}, fmt.Errorf("%w：镜像名 %q 不合法：1～32 个字母、数字、点、下划线或连字符，且以字母或数字开头", ErrInvalidSDKSettings, name)
	}
	if sdkReservedMirrorName(name) {
		return SDKMirror{}, fmt.Errorf("%w：镜像不能叫 %q（那是保留名）", ErrInvalidSDKSettings, name)
	}
	if len(prefix) > MaxSDKMirrorPrefixLen {
		return SDKMirror{}, fmt.Errorf("%w：镜像 %q 的前缀太长（上限 %d 字节）", ErrInvalidSDKSettings, name, MaxSDKMirrorPrefixLen)
	}
	for _, r := range prefix {
		if r < 0x21 || r == 0x7f || r == '\'' || r == '"' || r == '`' || r == '\\' || r == '$' {
			// 前缀会被单引号包裹后放进命令行：空白、控制字符与引号 / 反斜杠 / $ 一律不要（合法的地址里本来就不该有）。
			return SDKMirror{}, fmt.Errorf("%w：镜像 %q 的前缀里有不允许的字符（空白、引号、反斜杠、$ 与控制字符）", ErrInvalidSDKSettings, name)
		}
	}
	u, err := url.Parse(prefix)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return SDKMirror{}, fmt.Errorf("%w：镜像 %q 的前缀不合法：要一个 https 地址，不带账号、查询串与片段", ErrInvalidSDKSettings, name)
	}
	if u.Scheme != "https" {
		return SDKMirror{}, fmt.Errorf("%w：镜像 %q 的前缀必须是 https", ErrInvalidSDKSettings, name)
	}
	if !sdkPublicHostname(u.Hostname()) {
		return SDKMirror{}, fmt.Errorf("%w：镜像 %q 的前缀指向 IP 地址或本机 / 内网名字，不接受", ErrInvalidSDKSettings, name)
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return SDKMirror{Name: name, Prefix: prefix}, nil
}

// NormalizeSDKHubURL 校验并规整「主机访问本 Hub 的地址」：http / https、有主机名、不带账号 / 查询串 / 片段，
// 路径只允许常规字符（它会被拼进命令行与票据请求）。末尾的斜杠去掉。空串合法（= 用环境变量 / 设置页的「对外地址」）。
func NormalizeSDKHubURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > MaxSDKHubURLLen || !utf8.ValidString(raw) {
		return "", fmt.Errorf("%w：Hub 地址太长或不是有效文本（上限 %d 字节）", ErrInvalidSDKSettings, MaxSDKHubURLLen)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("%w：Hub 地址要写成 http(s)://主机名[:端口][/路径]，不带账号、查询串与片段", ErrInvalidSDKSettings)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("%w：Hub 地址必须以 https:// 或 http:// 开头", ErrInvalidSDKSettings)
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip == nil && !sdkHostnameRe.MatchString(host) {
		return "", fmt.Errorf("%w：Hub 地址里的主机名不合法", ErrInvalidSDKSettings)
	}
	if p := u.Port(); p != "" {
		n := 0
		for _, c := range p {
			if c < '0' || c > '9' || n > 65535 {
				return "", fmt.Errorf("%w：Hub 地址里的端口不合法", ErrInvalidSDKSettings)
			}
			n = n*10 + int(c-'0')
		}
		if n < 1 || n > 65535 {
			return "", fmt.Errorf("%w：Hub 地址里的端口不合法", ErrInvalidSDKSettings)
		}
	}
	if !sdkPathRe.MatchString(u.EscapedPath()) {
		return "", fmt.Errorf("%w：Hub 地址里的路径只能是字母、数字、点、下划线、波浪线与连字符组成的目录", ErrInvalidSDKSettings)
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.EscapedPath(), "/"), nil
}

// Normalize 规整设置：逐个镜像去空白并补末尾斜杠、检测开关取小写、地址去尾斜杠。不合法的项原样保留（交给 Validate 报错）。
func (s TerminalSDKSettings) Normalize() TerminalSDKSettings {
	out := TerminalSDKSettings{Detect: strings.ToLower(strings.TrimSpace(s.Detect)), HubURL: strings.TrimSpace(s.HubURL)}
	if out.Detect == "auto" {
		out.Detect = SDKDetectAuto
	}
	if n, err := NormalizeSDKHubURL(out.HubURL); err == nil {
		out.HubURL = n
	}
	for _, m := range s.Mirrors {
		if n, err := NormalizeSDKMirror(m); err == nil {
			m = n
		} else {
			m = SDKMirror{Name: strings.TrimSpace(m.Name), Prefix: strings.TrimSpace(m.Prefix)}
		}
		out.Mirrors = append(out.Mirrors, m)
	}
	return out
}

// Validate 检查一份（已规整的）设置。
func (s TerminalSDKSettings) Validate() error {
	switch s.Detect {
	case SDKDetectAuto, SDKDetectOff:
	default:
		return fmt.Errorf("%w：自动检测只能是开或关", ErrInvalidSDKSettings)
	}
	if _, err := NormalizeSDKHubURL(s.HubURL); err != nil {
		return err
	}
	if len(s.Mirrors) > MaxSDKMirrors {
		return fmt.Errorf("%w：镜像最多 %d 个，现在是 %d 个", ErrInvalidSDKSettings, MaxSDKMirrors, len(s.Mirrors))
	}
	seen := map[string]bool{}
	for _, m := range s.Mirrors {
		n, err := NormalizeSDKMirror(m)
		if err != nil {
			return err
		}
		if n != m {
			return fmt.Errorf("%w：镜像 %q 没有规整（前缀要以斜杠结尾）", ErrInvalidSDKSettings, m.Name)
		}
		low := strings.ToLower(m.Name)
		if seen[low] {
			return fmt.Errorf("%w：镜像名 %q 重复了（名字不分大小写）", ErrInvalidSDKSettings, m.Name)
		}
		seen[low] = true
	}
	return nil
}

func decodeTerminalSDKSettings(raw string) TerminalSDKSettings {
	var s TerminalSDKSettings
	if raw == "" || json.Unmarshal([]byte(raw), &s) != nil {
		return TerminalSDKSettings{}
	}
	// 读出来的东西不信：库里被改坏的镜像不能进到命令行里，坏条目整条丢弃（保存时 Validate 把关，所以正常情况下不会有）。
	var kept []SDKMirror
	for _, m := range s.Mirrors {
		if n, err := NormalizeSDKMirror(m); err == nil && len(kept) < MaxSDKMirrors {
			kept = append(kept, n)
		}
	}
	s.Mirrors = kept
	if h, err := NormalizeSDKHubURL(s.HubURL); err == nil {
		s.HubURL = h
	} else {
		s.HubURL = ""
	}
	if s.Detect != SDKDetectOff {
		s.Detect = SDKDetectAuto
	}
	return s
}

// GetTerminalSDKSettings 读取 SDK 桥管理设置；从未设置过时返回零值。
func (s *Store) GetTerminalSDKSettings(ctx context.Context) (TerminalSDKSettings, error) {
	var rec model.SystemSetting
	err := s.db.WithContext(ctx).Where("key = ?", TerminalSDKKey).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return TerminalSDKSettings{}, nil
		}
		return TerminalSDKSettings{}, err
	}
	return decodeTerminalSDKSettings(rec.Value), nil
}

// UpdateTerminalSDKSettings 在一个事务里「读—改—写」设置，避免两个设置项同时保存时互相覆盖。
// mutate 只改自己关心的字段；改完的结果先规整、再 Validate，不通过就不写入并返回 ErrInvalidSDKSettings。
func (s *Store) UpdateTerminalSDKSettings(ctx context.Context, mutate func(*TerminalSDKSettings)) (TerminalSDKSettings, error) {
	return s.ChangeTerminalSDKSettings(ctx, func(cur *TerminalSDKSettings) error {
		mutate(cur)
		return nil
	})
}

// ChangeTerminalSDKSettings 与 UpdateTerminalSDKSettings 相同，只是 mutate 可以拒绝这次修改：返回错误时事务回滚、
// 原样返回该错误（例如「镜像没写前缀、也没有保存过同名的镜像」这种要看当前库里内容才能判断的错误）。
func (s *Store) ChangeTerminalSDKSettings(ctx context.Context, mutate func(*TerminalSDKSettings) error) (TerminalSDKSettings, error) {
	var out TerminalSDKSettings
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var rec model.SystemSetting
		cur := TerminalSDKSettings{}
		if err := tx.Where("key = ?", TerminalSDKKey).First(&rec).Error; err == nil {
			cur = decodeTerminalSDKSettings(rec.Value)
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := mutate(&cur); err != nil {
			return err
		}
		cur = cur.Normalize()
		if err := cur.Validate(); err != nil {
			return err
		}
		raw, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		if err := tx.Save(&model.SystemSetting{Key: TerminalSDKKey, Value: string(raw), UpdatedAt: time.Now()}).Error; err != nil {
			return err
		}
		out = cur
		return nil
	})
	return out, err
}

// GetTerminalSDKKeyBlob 读取 Hub 保管的 Cursor API Key 的密文与保存时间；没有保存过时 ok 为 false。
func (s *Store) GetTerminalSDKKeyBlob(ctx context.Context) (blob string, at time.Time, ok bool, err error) {
	var rec model.SystemSetting
	err = s.db.WithContext(ctx).Where("key = ?", TerminalSDKKeyKey).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", time.Time{}, false, nil
		}
		return "", time.Time{}, false, err
	}
	if rec.Value == "" {
		return "", time.Time{}, false, nil
	}
	return rec.Value, rec.UpdatedAt, true, nil
}

// SetTerminalSDKKeyBlob 保存密文（覆盖旧的）。调用方负责先密封：这里不接受空串，也从不看内容。
func (s *Store) SetTerminalSDKKeyBlob(ctx context.Context, blob string) error {
	if strings.TrimSpace(blob) == "" {
		return errors.New("密文不能为空")
	}
	return s.db.WithContext(ctx).Save(&model.SystemSetting{Key: TerminalSDKKeyKey, Value: blob, UpdatedAt: time.Now()}).Error
}

// DeleteTerminalSDKKeyBlob 删除 Hub 保管的 Key（没有保存过也算成功）。
func (s *Store) DeleteTerminalSDKKeyBlob(ctx context.Context) error {
	return s.db.WithContext(ctx).Where("key = ?", TerminalSDKKeyKey).Delete(&model.SystemSetting{}).Error
}
