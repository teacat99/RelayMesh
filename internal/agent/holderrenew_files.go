package agent

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 「守护进程空闲换新」在本机数据目录里留下的两个文件（#337 / M4，Agent 升级改造 #333）：
//
//	<数据目录>/holder-renew.json        主机所有者的同意：文件存在且合规 = 已开启（relaymesh-agent holder auto-renew enable / disable）
//	<数据目录>/holder-renew-state.json  Agent 自己写的记录：最近一次检查的结论、进行中的换新、尝试次数（auto-renew status 读它）
//
// 与 auto-upgrade 一样的信任立场：同意只放在主机本地，Hub 既看不到、也创建不了；Agent 每个周期都现读，所有者收回之后下一个周期就停。
// 默认关闭——换新会让守护进程退出，没有所有者的明确动作，Agent 不会去动它。
//
// 读不清的文件一律落在「不动」的一侧：同意文件读不清 = 没有同意；记录文件读不清 = 当作没有记录（记录只用来展示、接上进行中的换新、
// 限制尝试次数——丢了最坏是多试一两次，所以 Agent 另在内存里也数一份，同一个进程不会因为记录坏了而无限重试；
// 反过来，记录写不进去时 Agent 拒绝开始新的尝试：记不下账就不动手）。
const (
	holderRenewFile      = "holder-renew.json"
	holderRenewStateFile = "holder-renew-state.json"
	maxHolderRenewBytes  = 4 << 10

	defaultRenewIdleMinutes  = 10
	defaultRenewDrainMinutes = 30
	maxRenewMinutes          = 24 * 60

	// maxRenewAttempts 是对同一个目标（Agent 的版本与代码指纹）最多发起几次换新：试满就停下，直到出现更新的 Agent 版本
	// 或所有者重新 enable。与静默升级的「同一个版本最多两次」同一个口径。
	maxRenewAttempts = 2
)

// HolderRenewConfig 是主机所有者对「守护进程空闲换新」的同意。
type HolderRenewConfig struct {
	// At 是写入时刻（Unix 秒），只用于 status 展示。
	At int64 `json:"at,omitempty"`
	// IdleMinutes 是守护进程要连续「完全空闲」（没有运行中的会话、没有模型命令）多久才换新；0 表示默认 10 分钟。
	IdleMinutes int `json:"idle_minutes,omitempty"`
	// DrainMinutes 是请求排空之后最多等多久：超时仍没退出，就撤销这次排空（守护进程较新时）或如实标成「卡住」；0 表示默认 30 分钟。
	DrainMinutes int `json:"drain_minutes,omitempty"`
}

// HolderRenewSettings 是补好默认值之后的设置。Problem 非空表示设置不合规（此时不会换新）。
type HolderRenewSettings struct {
	IdleFor      time.Duration
	DrainTimeout time.Duration
	Problem      string
}

// Settings 补默认值并校验。
func (c HolderRenewConfig) Settings() HolderRenewSettings {
	s := HolderRenewSettings{
		IdleFor:      time.Duration(defaultRenewIdleMinutes) * time.Minute,
		DrainTimeout: time.Duration(defaultRenewDrainMinutes) * time.Minute,
	}
	if c.IdleMinutes < 0 || c.IdleMinutes > maxRenewMinutes {
		s.Problem = "空闲时长应在 1 分钟到 24 小时之间"
		return s
	}
	if c.DrainMinutes < 0 || c.DrainMinutes > maxRenewMinutes {
		s.Problem = "等待排空的时长应在 1 分钟到 24 小时之间"
		return s
	}
	if c.IdleMinutes > 0 {
		s.IdleFor = time.Duration(c.IdleMinutes) * time.Minute
	}
	if c.DrainMinutes > 0 {
		s.DrainTimeout = time.Duration(c.DrainMinutes) * time.Minute
	}
	return s
}

// HolderRenewPath 是同意文件的路径。
func HolderRenewPath(dataDir string) string { return filepath.Join(dataDir, holderRenewFile) }

// HolderRenewStatePath 是记录文件的路径。
func HolderRenewStatePath(dataDir string) string {
	return filepath.Join(dataDir, holderRenewStateFile)
}

// readSmallJSON 读一个只有几十个字节的本机文件：不存在、不是普通文件（符号链接、目录）、过大、读不全，一律返回 false。
func readSmallJSON(path string) ([]byte, bool) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxHolderRenewBytes {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxHolderRenewBytes+1))
	if err != nil || len(data) > maxHolderRenewBytes {
		return nil, false
	}
	return data, true
}

// ReadHolderRenew 读取同意。文件不存在、不是普通文件、过大、不是合规的 JSON，一律视为「没有同意」（false）：
// 换新会让守护进程退出，读不清楚的时候必须落在关闭的一侧。设置里的数值不合规时仍返回 true，由 Settings().Problem 说明——
// 这样 status 能告诉所有者「开着，但设置有问题所以不会动」，而不是谎称没开。
func ReadHolderRenew(dataDir string) (HolderRenewConfig, bool) {
	if dataDir == "" {
		return HolderRenewConfig{}, false
	}
	data, ok := readSmallJSON(HolderRenewPath(dataDir))
	if !ok {
		return HolderRenewConfig{}, false
	}
	var cfg HolderRenewConfig
	if json.Unmarshal(data, &cfg) != nil {
		return HolderRenewConfig{}, false
	}
	return cfg, true
}

// WriteHolderRenew 写入同意（先写临时文件再改名）。设置不合规时拒绝写入。
func WriteHolderRenew(dataDir string, cfg HolderRenewConfig) error {
	if dataDir == "" {
		return errors.New("数据目录为空")
	}
	if problem := cfg.Settings().Problem; problem != "" {
		return errors.New(problem)
	}
	if cfg.At == 0 {
		cfg.At = time.Now().Unix()
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(HolderRenewPath(dataDir), append(data, '\n'), 0o600)
}

// RemoveHolderRenew 收回同意。文件本来就不存在不算错。
func RemoveHolderRenew(dataDir string) error {
	if dataDir == "" {
		return errors.New("数据目录为空")
	}
	if err := os.Remove(HolderRenewPath(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// 记录里 Code 的取值（HolderRenewState.Code）。
const (
	renewCodeProblem   = "problem"            // 同意文件里的设置不合规
	renewCodeNoHolder  = "no_holder"          // 守护进程连不上或没有回答
	renewCodeEmbedded  = "embedded"           // 会话由 Agent 进程自己持有，没有独立的守护进程
	renewCodeCurrent   = "current"            // 守护进程已是 Agent 同一份代码（或更新）
	renewCodeUnknown   = "unknown_order"      // 版本不同但分不出新旧，不动
	renewCodePaused    = "paused"             // 对这个目标已经试满次数
	renewCodeUpgrading = "upgrading"          // Agent 的升级事务还在进行
	renewCodeWaiting   = "waiting_idle"       // 还不空闲，或空闲得还不够久
	renewCodeUnmanaged = "unmanaged"          // 守护进程不是由服务管理器托管的（退出后不会被拉起）
	renewCodeInstalled = "installed_mismatch" // 磁盘上的程序没有通过核对
	renewCodeForeign   = "foreign_drain"      // 守护进程已经在排空（不是我们发起的），不插手
	renewCodeDraining  = "draining"           // 已请求换新，等守护进程退出、被拉起
	renewCodeRenewed   = "renewed"            // 换新完成
	renewCodeFailed    = "failed"             // 请求被拒或换完仍是旧版本
	renewCodeCancelled = "cancelled"          // 排空超时，已撤销
	renewCodeStuck     = "stuck"              // 排空超时，又撤销不了（守护进程太旧）
)

var knownRenewCodes = map[string]bool{
	renewCodeProblem: true, renewCodeNoHolder: true, renewCodeEmbedded: true, renewCodeCurrent: true,
	renewCodeUnknown: true, renewCodePaused: true, renewCodeUpgrading: true, renewCodeWaiting: true,
	renewCodeUnmanaged: true, renewCodeInstalled: true, renewCodeForeign: true, renewCodeDraining: true,
	renewCodeRenewed: true, renewCodeFailed: true, renewCodeCancelled: true, renewCodeStuck: true,
}

// HolderRenewState 是 Agent 留在数据目录里的记录：status 据此展示，进行中的换新也靠它跨 Agent 重启接上。
type HolderRenewState struct {
	// At 是最近一次检查的 Unix 秒；Code / Detail 是那次检查的结论（renewCode*）与一句话说明。
	At     int64  `json:"at"`
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
	// Holder 与 PID 是那次检查时守护进程的版本与进程号。
	Holder string `json:"holder,omitempty"`
	PID    int    `json:"pid,omitempty"`

	// Target 是尝试预算对应的目标（Agent 的版本与代码指纹）；Attempts 是对它已经请求过几次换新。
	// 请求排空之前先记（Agent 在中途崩溃，这次尝试也不会丢）；请求被守护进程拒绝（没有生效）则还回去。
	Target   string `json:"target,omitempty"`
	Attempts int    `json:"attempts,omitempty"`

	// DrainSince 非零表示我们发起了排空、还没有确认结果；DrainPID 是当时守护进程的进程号（进程号变了就是换过了）；
	// DrainCancelable 记下它是否声明了撤销排空的能力（超时时据此决定撤销，还是只能如实说「卡住」）。
	DrainSince      int64 `json:"drain_since,omitempty"`
	DrainPID        int   `json:"drain_pid,omitempty"`
	DrainCancelable bool  `json:"drain_cancelable,omitempty"`

	// RenewedAt / RenewedTo 是最近一次成功换新的时刻与换到的守护进程版本。
	RenewedAt int64  `json:"renewed_at,omitempty"`
	RenewedTo string `json:"renewed_to,omitempty"`
}

// ReadHolderRenewState 读取记录；不存在、过大或损坏时返回零值与 false。展示前按「来自磁盘的不可信文本」净化。
func ReadHolderRenewState(dataDir string) (HolderRenewState, bool) {
	if dataDir == "" {
		return HolderRenewState{}, false
	}
	data, ok := readSmallJSON(HolderRenewStatePath(dataDir))
	if !ok {
		return HolderRenewState{}, false
	}
	var s HolderRenewState
	if json.Unmarshal(data, &s) != nil {
		return HolderRenewState{}, false
	}
	if !knownRenewCodes[s.Code] {
		s.Code, s.Detail = "", ""
	}
	s.Detail = termproto.SanitizeText(s.Detail, termproto.MaxUpgradeDetailRunes)
	if !termproto.ValidAgentVersion(s.Holder) {
		s.Holder = ""
	}
	if !termproto.ValidAgentVersion(s.RenewedTo) {
		s.RenewedTo = ""
	}
	if s.Attempts < 0 || s.Attempts > 1000 {
		s.Attempts = 0
	}
	if s.PID < 0 || s.DrainPID < 0 {
		s.PID, s.DrainPID = 0, 0
	}
	if s.DrainSince < 0 {
		s.DrainSince, s.DrainPID, s.DrainCancelable = 0, 0, false
	}
	return s, s.At > 0
}

// WriteHolderRenewState 保存记录。
func WriteHolderRenewState(dataDir string, s HolderRenewState) error {
	if dataDir == "" {
		return errors.New("数据目录为空")
	}
	s.Detail = termproto.SanitizeText(s.Detail, termproto.MaxUpgradeDetailRunes)
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(HolderRenewStatePath(dataDir), append(data, '\n'), 0o600)
}

// ClearHolderRenewState 删除记录（所有者重新 enable 或收回同意时：尝试次数与进行中的换新一并清零）。文件不存在不算错。
func ClearHolderRenewState(dataDir string) error {
	if dataDir == "" {
		return errors.New("数据目录为空")
	}
	if err := os.Remove(HolderRenewStatePath(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
