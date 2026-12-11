package termproto

import (
	"errors"
	"regexp"
)

// Agent 的「自动升级」协议（方案见文档库 design/agent-auto-upgrade.md）。
//
// 信任边界：自动升级的同意放在主机本地的同意文件里（relaymesh-agent auto-upgrade enable --mode notify|silent），
// 时间段、空闲参数与钉住的发布公钥只能在主机上改；Agent 在握手里声明本机选的模式（Meta.AutoUpgrade）。
// 检查与升级请求（auto_upgrade_check / auto_upgrade_request）永远由 Agent 主动发起，Hub 只回答——
// 「什么时候去问、问完怎么办」始终是主机自己的决定，Hub 一侧还有一个「总闸」可以让它一律回答「不提供」。
//
// 远程设置（#362，用户 Q294 / Q299 拍板）：Hub 的管理员可以在 Web 上替一台主机把「模式」设为 off / notify / silent，
// 前提是这台主机的 Agent 在握手里声明了 Meta.AutoUpgradeRemote = allowed（新版本才会声明，旧版本不声明、Hub 就不发）。
// 这个帧（auto_upgrade_set）里只有一个字段能改：模式。时间段、空闲参数、钉住的公钥、下载地址……一概不在帧里，
// Agent 也不会从帧里取这些东西；它只改本机同意文件里的模式（保留所有者原来的其余设置），并在回执里说清楚结果。
// 即使 Hub 被攻破，最坏也只是把主机切到「提示」或「静默」——静默升级仍要验发布签名，签名对不上就既不运行也不安装。

// 文本控制帧类型。
const (
	TAutoUpgradeCheck     = "auto_upgrade_check"      // Agent → Hub：问「有没有比我新的版本」
	TAutoUpgradeOffer     = "auto_upgrade_offer"      // Hub → Agent：对一次检查的回答
	TAutoUpgradeRequest   = "auto_upgrade_request"    // Agent → Hub：静默模式下，「我现在就要升级到这个版本，请给我下载凭据」
	TAutoUpgradeGrant     = "auto_upgrade_grant"      // Hub → Agent：对一次请求的裁决；只有 granted 带下载凭据与发布签名
	TAutoUpgradeSet       = "auto_upgrade_set"        // Hub → Agent：管理员在 Web 上替这台主机设置自动升级的模式（只带模式）
	TAutoUpgradeSetResult = "auto_upgrade_set_result" // Agent → Hub：对一次设置的回执（成功与否、生效后的模式）
)

// Meta.AutoUpgradeRemote 的取值：Agent 愿意接受 Hub 远程设置自动升级模式。空串 = 不接受（旧版本、前台运行、
// 不支持自动升级的系统）：Hub 一律不发 auto_upgrade_set，界面上只给「到主机上执行的命令」。
const AutoUpgradeRemoteAllowed = "allowed"

// Meta.AutoUpgrade 的取值。空串表示这个 Agent 不提供自动升级（旧版本、前台运行、临时身份、暂不支持的系统）。
const (
	AutoUpgradeOff    = "off"    // 支持，但主机所有者没有开启
	AutoUpgradeNotify = "notify" // 只提示：发现新版本只记录与显示，不下载、不安装
	AutoUpgradeSilent = "silent" // 静默：发现新版本后自己下载、验签、升级（要求发布产物带独立签名）
)

// ValidAutoUpgradeMode 判断 s 是否是「主机所有者可以选的开启模式」（不含 off：关闭是删除同意，不是一种模式）。
func ValidAutoUpgradeMode(s string) bool { return s == AutoUpgradeNotify || s == AutoUpgradeSilent }

// ValidAutoSetMode 判断 s 是否是 auto_upgrade_set 允许带的模式：off 也在其中——远程「收紧」永远允许。
func ValidAutoSetMode(s string) bool { return s == AutoUpgradeOff || ValidAutoUpgradeMode(s) }

// AutoUpgradeOffer.Status 的取值。
const (
	AutoOfferDisabled    = "disabled"    // Hub 的总闸是关的：不提供任何自动升级
	AutoOfferNotAllowed  = "not_allowed" // 这台主机没有声明开启（模式 off / 没有声明）
	AutoOfferUpToDate    = "up_to_date"  // 没有比当前更新的版本
	AutoOfferAvailable   = "available"   // 有更新的版本，Version 是它
	AutoOfferUnavailable = "unavailable" // Hub 这边没有适用于这台主机的构建，或没有版本清单
	AutoOfferTooSoon     = "too_soon"    // 检查得太频繁，这次不回答实质内容
)

// AutoUpgradeCheck 是 Agent 的一次检查。帧里只有标识：版本与平台以握手时声明的为准（Hub 本来就有），
// 这样 Agent 无法借检查帧让 Hub 去查任意版本或任意平台。
type AutoUpgradeCheck struct {
	T  string `json:"t"`
	ID string `json:"id"`
}

// Validate 检查字段格式。
func (c AutoUpgradeCheck) Validate() error {
	if !upgradeIDRe.MatchString(c.ID) {
		return errors.New("auto_upgrade_check id 格式不对")
	}
	return nil
}

// AutoUpgradeOffer 是 Hub 对检查的回答。Agent 收到后必须先过 Sanitized：它来自对端，不可信。
type AutoUpgradeOffer struct {
	T      string `json:"t"`
	ID     string `json:"id"`
	Status string `json:"status"`
	// Version 是 Hub 上最新的 Agent 版本；Status 为 available / up_to_date 时给出。
	Version string `json:"version,omitempty"`
}

// Sanitized 返回净化后的副本；标识或状态不认识时返回 false。
func (o AutoUpgradeOffer) Sanitized() (AutoUpgradeOffer, bool) {
	if !upgradeIDRe.MatchString(o.ID) {
		return AutoUpgradeOffer{}, false
	}
	switch o.Status {
	case AutoOfferDisabled, AutoOfferNotAllowed, AutoOfferUpToDate, AutoOfferAvailable, AutoOfferUnavailable, AutoOfferTooSoon:
	default:
		return AutoUpgradeOffer{}, false
	}
	out := AutoUpgradeOffer{T: TAutoUpgradeOffer, ID: o.ID, Status: o.Status}
	if ValidAgentVersion(o.Version) {
		out.Version = o.Version
	}
	return out, true
}

// AutoUpgradeRequest 是静默模式的 Agent 在「决定现在就升级」时发出的请求：只有标识与它想升级到的版本。
// 版本、平台、模式仍以握手时声明的为准——Agent 无法借请求让 Hub 去签发别的平台、别的主机的东西。
// ID 同时是之后 upgrade_status 进展报告里的升级标识（Hub 把这次请求登记为一次升级）。
type AutoUpgradeRequest struct {
	T       string `json:"t"`
	ID      string `json:"id"`
	Version string `json:"version"`
}

// Validate 检查字段格式。
func (r AutoUpgradeRequest) Validate() error {
	switch {
	case !upgradeIDRe.MatchString(r.ID):
		return errors.New("auto_upgrade_request id 格式不对")
	case !ValidAgentVersion(r.Version):
		return errors.New("auto_upgrade_request 的版本号格式不对")
	}
	return nil
}

// AutoUpgradeGrant.Status 的取值。
const (
	AutoGrantGranted     = "granted"     // 批准：帧里有下载凭据、SHA-256 与发布签名
	AutoGrantDisabled    = "disabled"    // Hub 的总闸是关的
	AutoGrantNotAllowed  = "not_allowed" // 这台主机没有声明静默模式（或是临时身份）
	AutoGrantUpToDate    = "up_to_date"  // 没有比当前更新的版本（或无法证明更新）
	AutoGrantStale       = "stale"       // Hub 上最新的版本已经不是请求的那个：请重新检查
	AutoGrantUnavailable = "unavailable" // Hub 没有适用于这台主机的构建，或没有版本清单
	AutoGrantUnsigned    = "unsigned"    // 这个发布版本没有发布签名：静默模式不会升级到它
	AutoGrantBusy        = "busy"        // 已经有一次升级在进行，或这台主机上有会损失的运行中会话：稍后再来
	AutoGrantTooSoon     = "too_soon"    // 请求得太频繁
)

// MaxSignatureTextLen 是帧里发布签名文本的长度上限（与 relsign.MaxSignatureLen 相同；termproto 不依赖 relsign，
// 所以只在这里限字符集与长度，真正的验证在 Agent 里）。
const MaxSignatureTextLen = 128

var grantSigRe = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,128}$`)

// AutoUpgradeGrant 是 Hub 对静默升级请求的裁决。Agent 收到后必须先过 Sanitized：它来自对端，不可信。
// 与 AutoUpgradeOffer 不同，granted 的裁决带有下载凭据——所以它只在 Agent 自己发出请求之后才会被采纳。
type AutoUpgradeGrant struct {
	T      string `json:"t"`
	ID     string `json:"id"`
	Status string `json:"status"`
	// 以下只在 Status 为 granted 时有：目标版本（与请求一致）、这台主机的升级窗口票据、
	// 目标平台程序的 SHA-256，以及发布流程给这个（版本、平台、SHA-256）签的名（rmsig1:…）。
	Version string `json:"version,omitempty"`
	Ticket  string `json:"ticket,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Sig     string `json:"sig,omitempty"`
}

// Sanitized 返回净化后的副本；标识或状态不认识、或 granted 缺少合规的凭据时返回 false。
// 不是 granted 的裁决里夹带的凭据一律丢弃。
func (g AutoUpgradeGrant) Sanitized() (AutoUpgradeGrant, bool) {
	if !upgradeIDRe.MatchString(g.ID) {
		return AutoUpgradeGrant{}, false
	}
	out := AutoUpgradeGrant{T: TAutoUpgradeGrant, ID: g.ID, Status: g.Status}
	switch g.Status {
	case AutoGrantGranted:
		if !ValidAgentVersion(g.Version) || !upgradeTicketRe.MatchString(g.Ticket) ||
			!upgradeSHA256Re.MatchString(g.SHA256) || !grantSigRe.MatchString(g.Sig) {
			return AutoUpgradeGrant{}, false
		}
		out.Version, out.Ticket, out.SHA256, out.Sig = g.Version, g.Ticket, g.SHA256, g.Sig
	case AutoGrantDisabled, AutoGrantNotAllowed, AutoGrantUpToDate, AutoGrantStale,
		AutoGrantUnavailable, AutoGrantUnsigned, AutoGrantBusy, AutoGrantTooSoon:
		if ValidAgentVersion(g.Version) {
			out.Version = g.Version
		}
	default:
		return AutoUpgradeGrant{}, false
	}
	return out, true
}

// ToUpgrade 把已净化的 granted 裁决转成 upgrade 帧的形状：Agent 复用 Web 一键升级的下载 / 校验 / 交接链路，
// 以及它对各字段的 Validate。
func (g AutoUpgradeGrant) ToUpgrade() Upgrade {
	return Upgrade{T: TUpgrade, ID: g.ID, Version: g.Version, Ticket: g.Ticket, SHA256: g.SHA256}
}

// 静默升级的时间段写法：HH:MM-HH:MM，主机本地时间的 24 小时制，可以跨午夜（如 23:00-02:00）。空串表示不限。
var autoWindowRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]-([01][0-9]|2[0-3]):[0-5][0-9]$`)

// ValidAutoWindow 判断 s 是否是合规的时间段写法（不含空串）。起止相同的写法（如 03:00-03:00）含义含糊，不合规。
func ValidAutoWindow(s string) bool {
	return autoWindowRe.MatchString(s) && s[:5] != s[6:]
}

// AutoUpgradeSet 是 Hub 替主机设置自动升级模式的帧（#362）。只有标识与模式：别的一切（时间段、空闲参数、钉住的公钥）
// 都不在帧里，Agent 也不会从帧里取。Hub 只会对声明了 Meta.AutoUpgradeRemote 的 Agent 发它。
type AutoUpgradeSet struct {
	T  string `json:"t"`
	ID string `json:"id"`
	// Mode 是 AutoUpgradeOff / AutoUpgradeNotify / AutoUpgradeSilent。
	Mode string `json:"mode"`
}

// Validate 检查字段格式。
func (m AutoUpgradeSet) Validate() error {
	switch {
	case !upgradeIDRe.MatchString(m.ID):
		return errors.New("auto_upgrade_set id 格式不对")
	case !ValidAutoSetMode(m.Mode):
		return errors.New("auto_upgrade_set 的模式必须是 off、notify 或 silent")
	}
	return nil
}

// AutoUpgradeSetResult.Reason 的取值（失败时给出稳定的代码，界面据此选择说法；Detail 是给人看的原文）。
const (
	AutoSetNotSupported = "not_supported" // 这个 Agent 不接受远程设置（不是被 systemd 管理的常驻服务、临时身份、没有设置通道）
	AutoSetBadMode      = "bad_mode"      // 模式不认识（Hub 与 Agent 版本不一致时的兜底）
	AutoSetBrokenFile   = "broken_file"   // 本机的同意文件读不懂：不替所有者猜，请他在本机处理
	AutoSetBrokenConfig = "broken_config" // 本机同意文件里的设置有问题（时间段 / 公钥 / 空闲参数写法不对）：静默不会进行，不能在此基础上打开
	AutoSetNoKeys       = "no_keys"       // 静默模式需要至少一把可信的发布公钥，这台主机一把都没有
	AutoSetWriteFailed  = "write_failed"  // 写同意文件失败（权限、磁盘）
)

// AutoUpgradeSetResult 是 Agent 对一次设置的回执。Hub 收到后必须先过 Sanitized：它来自对端，不可信。
type AutoUpgradeSetResult struct {
	T  string `json:"t"`
	ID string `json:"id"`
	// OK 为 true 表示主机已经是请求的模式（包括「本来就是」）。
	OK bool `json:"ok"`
	// Mode 是回执时本机生效的模式（OK 时必有；失败时也尽量给出，供界面显示「仍是 …」）。
	Mode string `json:"mode,omitempty"`
	// Reason 是失败原因代码（AutoSet*）；Detail 是给人看的说明。
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Sanitized 返回净化后的副本；标识不合规、或 OK 却没有合规的模式时返回 false。
func (m AutoUpgradeSetResult) Sanitized() (AutoUpgradeSetResult, bool) {
	if !upgradeIDRe.MatchString(m.ID) {
		return AutoUpgradeSetResult{}, false
	}
	out := AutoUpgradeSetResult{T: TAutoUpgradeSetResult, ID: m.ID, OK: m.OK}
	if ValidAutoSetMode(m.Mode) {
		out.Mode = m.Mode
	}
	if m.OK {
		if out.Mode == "" {
			return AutoUpgradeSetResult{}, false
		}
		return out, true
	}
	out.Reason = SanitizeText(m.Reason, 24)
	out.Detail = SanitizeText(m.Detail, MaxUpgradeDetailRunes)
	return out, true
}
