package terminal

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// Cursor SDK 引擎（#384）在 Hub 这一侧的小零件：命令里的开关、运行记录里的引擎判断、资源数据（垫片的 system/rm_stats 与 result.peak_mb）。

// sdkOptionsOf 返回命令要带的 SDK 开关（默认值已补齐，智能体名已按工作流派生）；CLI 引擎返回 nil——命令的每一个字节都不变。
func sdkOptionsOf(run store.HeadlessRun) *store.HeadlessSDK {
	if !run.IsSDK() {
		return nil
	}
	s := run.EffectiveSDK()
	return &s
}

// engineTag 是给界面用的引擎标记：SDK 引擎是 "sdk"，CLI 引擎是空串（不输出，旧界面与旧记录完全不变）。
func engineTag(run store.HeadlessRun) string {
	if run.IsSDK() {
		return store.HeadlessEngineSDK
	}
	return ""
}

// keyHubOf 报告这条预设的运行是否用 Hub 保管的 Key（SDK 引擎，且 Key 来源是 hub）。
func keyHubOf(run store.HeadlessRun) bool {
	return run.IsSDK() && run.SDK != nil && run.SDK.EffectiveKeySource() == store.SDKKeyFromHub
}

// launcherRunDetail 是 launcher_run 审计行的详情：预设编号与权限姿态；只有非默认引擎（sdk）才多写一段 engine=sdk，
// 只有 Key 由 Hub 保管的运行才多写一段 key=hub（谁用 Hub 保管的 Key 跑了哪个预设一眼能查到；票据与 Key 都不进审计），
// CLI 预设与 Key 在主机上的 SDK 预设的审计行与以前一字不差。extra 是调用方的附注（如 via=gui_fallback），为空就不写。命令与提示词永远不进审计。
func launcherRunDetail(presetID, posture, engine string, keyHub bool, extra string) string {
	d := "preset=" + presetID + " posture=" + posture
	if engine != "" {
		d += " engine=" + engine
	}
	if keyHub {
		d += " key=hub"
	}
	if extra != "" {
		d += " " + extra
	}
	return d
}

// isSDKCommand 从一条已提交的非交互命令判断它是不是 SDK 引擎拼的：Hub 给 SDK 运行总是在 `--output-format stream-json` 之后立刻写
// `--mode`（见 headlessCmd.sdkArgs），CLI 命令里同一位置是提示词。只看第一处 `--output-format stream-json`（Hub 写的那处，在提示词之前），
// 所以提示词里写了什么都骗不了它；可执行文件的名字不能作依据——它可以手填。
func isSDKCommand(cmd string) bool {
	const marker = " --output-format stream-json "
	i := strings.Index(cmd, marker)
	return i >= 0 && strings.HasPrefix(cmd[i+len(marker):], "--mode ")
}

// sdkKillGraceSeconds 是 SDK 运行被取消 / 超时时，主机上 SIGTERM 之后到强制 SIGKILL 之间的宽限（#408，run 帧的 kill_grace_ms）。
// 默认的 3 秒对 SDK 垫片太短：它收到 SIGTERM 后要先取消模型请求（真桥约 2.5 秒）、写出终局、再关桥并清掉桥留在进程组里的子进程，
// 3 秒一到就被 SIGKILL，关桥那一步没做完，桥的子进程就成了孤儿（用假桥在实验里复现过）。
// 20 秒要比垫片自己的收尾死线（sdkbridge.DefaultStopDeadline，15 秒）长，留出让垫片自己把桥组清干净并退出的余量；
// 两个数的大小关系有测试盯着（run_sdk_test.go）。正常取消在几秒内就结束，宽限只在桥卡住时才会用满。
const sdkKillGraceSeconds = 20

// killGraceFor 返回这条命令的取消宽限（秒）：SDK 运行用 sdkKillGraceSeconds，其余 0（= 主机的默认）。
func killGraceFor(cmd string) int {
	if isSDKCommand(cmd) {
		return sdkKillGraceSeconds
	}
	return 0
}

// runProductName 是这条命令跑的程序的叫法，写进给人看的失败原因里（「Cursor CLI 报了……」）：
// SDK 垫片的错误行与 CLI 同一格式，但出错的不是 CLI，写 CLI 会让人去查错地方。
func runProductName(cmd string) string {
	if isSDKCommand(cmd) {
		return "Cursor SDK"
	}
	return "Cursor CLI"
}

// RunSDKView 是一次运行的资源现状：SDK 运行由垫片每隔几秒按桥进程组汇总一行 system/rm_stats，结束时 result 带本次峰值；
// 开了「记录资源占用」的 CLI 预设运行（#407）由主机守护进程按运行进程组写同样的行（字段名沿用 sdk，免得改动界面与接口的约定）。
// 只有 Linux 主机上采样；其他平台没有数据（界面写「此平台不采样」）。
type RunSDKView struct {
	// RSSMB 是桥进程组此刻的常驻内存（MB）；Procs 是进程数；CPUPct 是 CPU 占用（一个核心满载 = 100）。
	RSSMB  int64   `json:"rss_mb"`
	Procs  int     `json:"procs"`
	CPUPct float64 `json:"cpu_pct"`
	// PeakMB 是这次运行见到的内存峰值（MB）；0 = 还没有。
	PeakMB int64 `json:"peak_mb,omitempty"`
	// StoreMB 是 CLI 运行起点的对话存储大小（MB，#407）：对话越长、存储越大，每次运行的起步越慢，这个数用来对照运行时长；0 = 没有数据（SDK 运行、别的 CLI、没量到）。
	StoreMB int64 `json:"store_mb,omitempty"`
	// At 是这份数据的采样时间（主机上垫片的时钟）；终局记录里没有采样行时为空。
	At *time.Time `json:"at,omitempty"`
	// Live 为真表示这是运行中实时读到的最新一条；为假表示运行已经结束，取自输出末尾预览（只含预览窗口里能看到的最后一条）。
	Live bool `json:"live,omitempty"`
}

// rmStats 是 system/rm_stats 行里的数字（解析器认出之后交给运行监视）。
type rmStats struct {
	T       int64 // 写这一行时的 Unix 毫秒（主机的时钟）
	RSSMB   int64
	Procs   int
	CPUPct  float64
	PeakMB  int64
	StoreMB int64 // 运行起点的对话存储大小（MB，只有 CLI 主机守护进程写；0 = 没有）
}

// view 把一条 rm_stats 变成界面用的视图。
func (s rmStats) view(live bool, now time.Time) *RunSDKView {
	v := &RunSDKView{RSSMB: s.RSSMB, Procs: s.Procs, CPUPct: s.CPUPct, PeakMB: s.PeakMB, StoreMB: s.StoreMB, Live: live}
	switch {
	case s.T > 0:
		at := time.UnixMilli(s.T)
		v.At = &at
	case !now.IsZero():
		at := now // 行里没有时间戳（不该发生）：用读到它的时间
		v.At = &at
	}
	return v
}

// extractRunSDK 从运行输出的预览里提取资源数据（SDK 垫片写的，或 #407 里 CLI 主机守护进程写的）：预览里最后一条 system/rm_stats，
// 以及 result 行的 peak_mb（与采样行里的峰值取较大者）。预览是按字节截的，开头与结尾可能是半行——不是完整 JSON 的行一律跳过。
// 什么都没有（没有采样行、也没有 peak_mb：本平台不采样，或预览窗口里没有）返回 nil。
func extractRunSDK(preview string) *RunSDKView {
	var (
		last *rmStats
		peak int64
	)
	for _, ln := range strings.Split(preview, "\n") {
		ln = strings.TrimSpace(ln)
		if !strings.HasPrefix(ln, "{") || (!strings.Contains(ln, `"rm_stats"`) && !strings.Contains(ln, `"peak_mb"`)) {
			continue
		}
		var ev rawStreamEvent
		if json.Unmarshal([]byte(ln), &ev) != nil {
			continue
		}
		switch {
		case ev.Type == "system" && ev.Subtype == "rm_stats":
			last = &rmStats{T: ev.T, RSSMB: ev.RSSMB, Procs: ev.Procs, CPUPct: ev.CPUPct, PeakMB: ev.PeakMB, StoreMB: ev.StoreMB}
		case ev.Type == "result" && ev.PeakMB > peak:
			peak = ev.PeakMB
		}
	}
	switch {
	case last != nil:
		if peak > last.PeakMB {
			last.PeakMB = peak
		}
		return last.view(false, time.Time{})
	case peak > 0:
		return &RunSDKView{PeakMB: peak}
	}
	return nil
}
