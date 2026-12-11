package agent

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 「自动升级」在本机数据目录里留下的同意文件（方案见文档库 design/agent-auto-upgrade.md）：
//
//	<数据目录>/auto-upgrade.json      主机所有者的同意：文件存在且合规 = 已开启（relaymesh-agent auto-upgrade enable / disable）
//
// 同意放在主机本地：Hub 看不到这个文件的内容（时间段、空闲参数、钉住的公钥只有所有者能改）；
// 唯一的例外是「模式」——Hub 的管理员可以在 Web 上远程把它设为 off / notify / silent（#362，ApplyRemoteAutoUpgrade），
// 这时文件里的 source 记为 hub，`auto-upgrade status` 与 Agent 日志都会说明；所有者随时可以在本机改回或收回。
// Agent 每次都现读（不缓存），下一次检查与握手就会反映出来。
const autoUpgradeFile = "auto-upgrade.json"

// maxAutoUpgradeFileBytes 限制同意文件的大小：它只有几十个字节，更大的一律当作损坏。
const maxAutoUpgradeFileBytes = 4 << 10

// AutoUpgradeConfig 是主机所有者对「自动升级」的同意。
type AutoUpgradeConfig struct {
	// Mode 是 termproto.AutoUpgradeNotify 或 termproto.AutoUpgradeSilent。
	Mode string `json:"mode"`
	// At 是写入时刻（Unix 秒），只用于 `auto-upgrade status` 展示。
	At int64 `json:"at,omitempty"`
	// Source 记录这份同意最后是谁写的：空表示主机所有者在本机写的（auto-upgrade enable / install --auto-upgrade）；
	// AutoSourceHub 表示 Hub 的管理员在 Web 上远程设置的（#362）。只用于 `auto-upgrade status` 与日志里的说明，不影响任何判断。
	// 旧版本程序读到这个字段会直接忽略。
	Source string `json:"source,omitempty"`
	// Window 是静默升级允许开始的时间段（HH:MM-HH:MM，主机本地时间）；空表示不限。只对静默模式有意义。
	Window string `json:"window,omitempty"`
	// TrustKeys 是主机所有者钉住的发布公钥（rmpub1:…）：与编进程序的公钥一起构成静默升级的信任名单。
	// 只对静默模式有意义；Hub 既不能读到它，也无法添加。
	TrustKeys []string `json:"trust_keys,omitempty"`

	// 下面三项是「空闲升级」（只对静默模式有意义；#335）：默认开启，旧的同意文件没有这几个字段，读出来就是默认值。
	//
	// Idle 为 nil 表示没有明说，按默认「开启」；false 表示所有者明确要求不看主机忙不忙（回到只看时间段的旧行为）。
	Idle *bool `json:"idle,omitempty"`
	// IdleMinutes 是主机要连续空闲多久才开始升级（分钟）；0 表示默认（defaultIdleMinutes）。
	IdleMinutes int `json:"idle_minutes,omitempty"`
	// MaxDeferDays 是为等空闲最多顺延多少天；超过之后对这个版本只提示、不再静默升级（绝不强行）。0 表示默认。
	MaxDeferDays int `json:"max_defer_days,omitempty"`
}

// AutoSourceHub 是 AutoUpgradeConfig.Source 的取值：这份同意（或这次关闭）是 Hub 的管理员远程设置的。
const AutoSourceHub = "hub"

// AutoUpgradePath 是同意文件的路径。
func AutoUpgradePath(dataDir string) string { return filepath.Join(dataDir, autoUpgradeFile) }

// autoFileState 是同意文件的状况。
type autoFileState int

const (
	autoFileMissing autoFileState = iota // 不存在（或没有数据目录）
	autoFileOK                           // 存在且合规：模式是 off / notify / silent 之一
	autoFileBroken                       // 存在但读不懂：不是普通文件、过大、不是合规的 JSON、模式不认识
)

// readAutoUpgradeFile 读取同意文件并区分三种状况。off 只出现在 Hub 远程关闭之后留下的「休眠」标记里（其余设置原样保留，
// 供之后再次开启时沿用）；它不算同意：ReadAutoUpgrade 把它当作没有同意，旧版本程序读到它同样如此。
func readAutoUpgradeFile(dataDir string) (AutoUpgradeConfig, autoFileState) {
	if dataDir == "" {
		return AutoUpgradeConfig{}, autoFileMissing
	}
	path := AutoUpgradePath(dataDir)
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return AutoUpgradeConfig{}, autoFileMissing
		}
		return AutoUpgradeConfig{}, autoFileBroken
	}
	if !st.Mode().IsRegular() || st.Size() > maxAutoUpgradeFileBytes {
		return AutoUpgradeConfig{}, autoFileBroken
	}
	f, err := os.Open(path)
	if err != nil {
		return AutoUpgradeConfig{}, autoFileBroken
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxAutoUpgradeFileBytes+1))
	if err != nil || len(data) > maxAutoUpgradeFileBytes {
		return AutoUpgradeConfig{}, autoFileBroken
	}
	var cfg AutoUpgradeConfig
	if json.Unmarshal(data, &cfg) != nil || !termproto.ValidAutoSetMode(cfg.Mode) {
		return AutoUpgradeConfig{}, autoFileBroken
	}
	return cfg, autoFileOK
}

// ReadAutoUpgrade 读取同意。文件不存在、不是普通文件、过大、不是合规的 JSON、模式不认识（含 Hub 远程关闭后留下的休眠标记），
// 一律视为「没有同意」（false）：自动升级是一项会改动程序的能力，读不清楚的时候必须落在关闭的一侧。
func ReadAutoUpgrade(dataDir string) (AutoUpgradeConfig, bool) {
	cfg, state := readAutoUpgradeFile(dataDir)
	if state != autoFileOK || !termproto.ValidAutoUpgradeMode(cfg.Mode) {
		return AutoUpgradeConfig{}, false
	}
	return cfg, true
}

// ReadAutoUpgradeFile 读取同意文件的原始内容，包括 Hub 远程关闭之后留下的休眠标记（Mode 为 off）；读不到或读不懂时第二个返回值为 false。
// 只供 `auto-upgrade status` 说明「这个设置从哪来」：是否已开启一律以 ReadAutoUpgrade 为准。
func ReadAutoUpgradeFile(dataDir string) (AutoUpgradeConfig, bool) {
	cfg, state := readAutoUpgradeFile(dataDir)
	return cfg, state == autoFileOK
}

// AutoUpgradeMode 返回握手里声明的模式：已开启时是 notify / silent，否则是 off。
func AutoUpgradeMode(dataDir string) string {
	if cfg, ok := ReadAutoUpgrade(dataDir); ok {
		return cfg.Mode
	}
	return termproto.AutoUpgradeOff
}

// WriteAutoUpgrade 写入同意（先写临时文件再改名，读的一方不会看到写了一半的内容）。
func WriteAutoUpgrade(dataDir string, cfg AutoUpgradeConfig) error {
	if dataDir == "" {
		return errors.New("数据目录为空")
	}
	if !termproto.ValidAutoUpgradeMode(cfg.Mode) {
		return errors.New("自动升级的模式必须是 notify 或 silent")
	}
	if cfg.Mode != termproto.AutoUpgradeSilent && (cfg.Window != "" || len(cfg.TrustKeys) > 0) {
		return errors.New("时间段与发布公钥只用于静默模式")
	}
	if cfg.Mode != termproto.AutoUpgradeSilent && (cfg.Idle != nil || cfg.IdleMinutes != 0 || cfg.MaxDeferDays != 0) {
		return errors.New("空闲升级的设置只用于静默模式")
	}
	if problem := cfg.Settings().Problem; problem != "" {
		return errors.New(problem)
	}
	if cfg.At == 0 {
		cfg.At = time.Now().Unix()
	}
	return writeAutoUpgradeFile(dataDir, cfg)
}

// writeAutoUpgradeFile 把同意内容原样写盘（先写临时文件再改名）。调用方负责校验：本机命令走 WriteAutoUpgrade，
// Hub 的远程设置走 ApplyRemoteAutoUpgrade（后者要保留所有者在静默模式下的设置，即使当前模式是 notify 或 off）。
func writeAutoUpgradeFile(dataDir string, cfg AutoUpgradeConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(AutoUpgradePath(dataDir), append(data, '\n'), 0o600)
}

// RemoveAutoUpgrade 收回同意。文件本来就不存在不算错。
func RemoveAutoUpgrade(dataDir string) error {
	if dataDir == "" {
		return errors.New("数据目录为空")
	}
	if err := os.Remove(AutoUpgradePath(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RemoteAutoError 是一次远程设置被拒绝或失败的原因：Code 是 termproto.AutoSet* 稳定代码，Message 是给人看的说明。
type RemoteAutoError struct {
	Code    string
	Message string
}

func (e *RemoteAutoError) Error() string { return e.Message }

// RemoteAutoResult 是一次远程设置前后本机生效的模式（off / notify / silent）；被拒绝或失败时 To 等于 From（现状）。
type RemoteAutoResult struct {
	From string
	To   string
}

// ApplyRemoteAutoUpgrade 处理 Hub 的管理员在 Web 上替这台主机设置自动升级模式（#362，用户 Q294 / Q299 拍板）。
//
// 它只改「模式」：时间段、空闲参数、钉住的公钥都不从 Hub 来，也不会被改动——所有者原来的设置原样保留，
// 即使当前模式是 notify 或 off（off 时同意文件留下一个休眠标记：mode 为 off，其余字段还在，之后再开启时沿用；
// 它与没有同意文件等效，旧版本程序读到它同样当作未开启）。要收回这些设置，所有者在本机执行 auto-upgrade disable。
//
//   - off：永远允许（收紧）。本来就是关的什么也不写；否则把同意改成休眠标记，并清掉过时的检查结果。
//   - notify：写入合并后的同意。读不懂的同意文件不替所有者猜（broken_file）。
//   - silent：在 notify 的条件之上，设置里不能有问题（broken_config），并且至少要有一把可信的发布公钥（no_keys）——
//     与本机 enable 的要求完全一致。
//
// 写入的同意带 source=hub 与写入时刻，status 与日志据此告诉所有者这个设置是远程做的。已经是请求的模式时不改文件（幂等）。
// 不清空静默升级的尝试记录：远程切换不应当让「连续失败而暂停」的版本重新获得机会（那是所有者在本机重新 enable 才有的待遇）。
func ApplyRemoteAutoUpgrade(dataDir, mode string, now time.Time) (RemoteAutoResult, error) {
	return applyRemoteAutoUpgrade(dataDir, mode, now, embeddedReleaseKeys())
}

// applyRemoteAutoUpgrade 是 ApplyRemoteAutoUpgrade 的实际逻辑，编进程序的发布公钥由调用方给出：
// 测试用它验证「没有任何可信公钥」的分支，不必去改写包级变量（后台协程还在读它时改写会是一个数据竞争）。
func applyRemoteAutoUpgrade(dataDir, mode string, now time.Time, embedded []ed25519.PublicKey) (RemoteAutoResult, error) {
	current := AutoUpgradeMode(dataDir)
	res := RemoteAutoResult{From: current, To: current}
	if !termproto.ValidAutoSetMode(mode) {
		return res, &RemoteAutoError{Code: termproto.AutoSetBadMode, Message: "不认识的模式：" + mode}
	}
	if dataDir == "" {
		return res, &RemoteAutoError{Code: termproto.AutoSetNotSupported, Message: "这个 Agent 没有可写的数据目录，不能远程设置"}
	}
	raw, state := readAutoUpgradeFile(dataDir)

	if mode == termproto.AutoUpgradeOff {
		res.To = termproto.AutoUpgradeOff
		// 没有文件、读不懂的文件、已经是休眠标记：本来就是关的（读不懂的文件按「没有同意」处理，也不去动它）。
		if state != autoFileOK || raw.Mode == termproto.AutoUpgradeOff {
			return res, nil
		}
		raw.Mode, raw.Source, raw.At = termproto.AutoUpgradeOff, AutoSourceHub, now.Unix()
		if werr := writeAutoUpgradeFile(dataDir, raw); werr != nil {
			res.To = current
			return res, &RemoteAutoError{Code: termproto.AutoSetWriteFailed, Message: "无法写入同意文件：" + werr.Error()}
		}
		// 检查结果跟着同意走：关闭之后不再留着一份会让人误会的旧结果（删不掉也无妨，status 只在已开启时才展示它）。
		_ = RemoveAutoCheckNote(dataDir)
		return res, nil
	}

	if state == autoFileBroken {
		return res, &RemoteAutoError{Code: termproto.AutoSetBrokenFile,
			Message: "本机的同意文件读不懂（" + AutoUpgradePath(dataDir) + "）：不替所有者猜测，请所有者在本机用 auto-upgrade status 查看，必要时 disable 后重新开启"}
	}
	if state == autoFileOK && raw.Mode == mode {
		res.To = mode
		return res, nil // 已经是请求的模式
	}
	cfg := AutoUpgradeConfig{}
	if state == autoFileOK {
		cfg = raw // 保留所有者原来的时间段、空闲参数与钉住的公钥（Hub 既不能读到也不能改它们）
	}
	cfg.Mode, cfg.Source, cfg.At = mode, AutoSourceHub, now.Unix()
	if mode == termproto.AutoUpgradeSilent {
		set := cfg.Settings()
		if set.Problem != "" {
			return res, &RemoteAutoError{Code: termproto.AutoSetBrokenConfig,
				Message: "本机同意文件里的设置有问题（" + set.Problem + "），静默升级不会进行，不能在此基础上打开：请所有者在本机修正，或 disable 后重新开启"}
		}
		if len(set.keysWith(embedded)) == 0 {
			return res, &RemoteAutoError{Code: termproto.AutoSetNoKeys,
				Message: "这台主机没有可信的发布公钥，静默升级没有办法验证新版本，不能开启（自行编译的程序可能没编进公钥）：可以先设为提示，或由所有者在本机用 --trust-key 钉住公钥后再开启"}
		}
	}
	if werr := writeAutoUpgradeFile(dataDir, cfg); werr != nil {
		return res, &RemoteAutoError{Code: termproto.AutoSetWriteFailed, Message: "无法写入同意文件：" + werr.Error()}
	}
	res.To = mode
	return res, nil
}

// DescribeRemoteAutoSet 是 Agent 日志里记一次远程设置的说明：「Hub 的管理员远程把自动升级从 X 改为 Y」。
func DescribeRemoteAutoSet(from, to string) string {
	return fmt.Sprintf("Hub 的管理员远程把自动升级从「%s」改为「%s」", autoModeWord(from), autoModeWord(to))
}

func autoModeWord(mode string) string {
	switch mode {
	case termproto.AutoUpgradeNotify:
		return "只提示"
	case termproto.AutoUpgradeSilent:
		return "静默升级"
	default:
		return "关闭"
	}
}
