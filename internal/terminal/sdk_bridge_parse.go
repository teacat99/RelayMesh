package terminal

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimver"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// ---------- 垫片输出的解析与翻译（#384 二期）----------
//
// 垫片的 `--json` 输出是「一行一个对象」：phase / progress / info 是过程，最后一行是 done（带 result）或 error（带稳定的错误码）。
// 这里做三件事，全部是纯函数，方便用表格测：
//  1. 把一次运行的输出读成「过程摘要 + 最后一行」（带上限；主机上的一切文字都当作不可信输入）；
//  2. 把最后一行翻成界面用的视图（状态、一句话、下一步）；
//  3. 把垫片的错误码翻成人话与下一步。

const (
	sdkMaxLineBytes   = 64 << 10 // 单行上限：超过的行当作噪声丢掉
	sdkMaxTrailer     = 4        // 探针之后最多留几行非 JSON 文字（旧垫片 `version` 的第一行）
	sdkMaxListItems   = 16       // 视图里各个列表（已装版本、探测结果……）最多留几项
	sdkMaxTextRunes   = 300      // 视图里单条文字的上限（来自主机的文字都过 SanitizeText 并限长）
	sdkMaxShortRunes  = 80       // 版本号、路径之类短字段的上限
	sdkMaxPathRunes   = 260      // 路径的上限
	sdkMaxBytesFields = 1 << 40  // 字节数的合理上限（再大的当作无效）
)

// 状态（SDKStatusView.State）。
const (
	SDKStateReady        = "ready"         // 垫片够新、桥可用
	SDKStateNoShim       = "no_shim"       // 主机上没有垫片
	SDKStateShimOld      = "shim_old"      // 垫片太旧，没有 `bridge` 子命令（一期的垫片）
	SDKStateNoBridge     = "no_bridge"     // 有垫片，没有官方桥
	SDKStateBridgeBroken = "bridge_broken" // 桥文件不在 / 不可执行 / 校验不符 / 清单无效
	SDKStateUnsupported  = "unsupported"   // 这类主机不支持 Hub 一键管理（Windows、Android、SSH）
	SDKStateBlocked      = "blocked"       // 现在不能在这台主机上执行命令（离线、没开模型访问、已暂停、只读……）；原因见 Reason
	SDKStatePending      = "pending"       // 探测已提交，还在等批准或还没跑完
	SDKStateError        = "error"         // 探测没得到可用的结果
	SDKStateUnknown      = "unknown"       // 还没有探测过
)

// SDKStatusView 是一台主机上垫片与桥的现状（界面的主视图）。
type SDKStatusView struct {
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"` // 机器可读的细分原因：blocked 的闸门码、error / bridge_broken 的原因
	Message string `json:"message"`          // 一句人话
	Next    string `json:"next,omitempty"`   // 建议的下一步（人话）
	// CheckedAt 是 Hub 得到这个结果的时间（Hub 的时钟）；还没探测过时为空。
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	// RunID 是产生这个结果的那次运行（可以去 ExecMesh 的历史里看原始输出）。
	RunID     string          `json:"run_id,omitempty"`
	Shim      *SDKShimView    `json:"shim,omitempty"`
	Bridge    *SDKBridgeView  `json:"bridge,omitempty"`
	Key       *SDKKeyView     `json:"key,omitempty"`
	Resources *SDKResources   `json:"resources,omitempty"`
	Hazards   []SDKHazardView `json:"hazards,omitempty"`
}

// SDKShimView 是垫片自己的信息。
type SDKShimView struct {
	Version        string   `json:"version"`
	OS             string   `json:"os,omitempty"`
	Arch           string   `json:"arch,omitempty"`
	Protocol       string   `json:"protocol,omitempty"`
	VerifiedBridge string   `json:"verified_bridge,omitempty"` // 垫片内置核对过的桥版本
	Path           string   `json:"path,omitempty"`
	Capabilities   []string `json:"capabilities,omitempty"`
	// HubVersion 是这个 Hub 自带的垫片版本；UpdateAvailable 为真表示主机上的垫片比它旧（用「安装垫片」更新）。
	HubVersion      string `json:"hub_version,omitempty"`
	UpdateAvailable bool   `json:"update_available,omitempty"`
}

// SDKBridgeView 是桥的现状（字段与垫片 `bridge status --json` 的 bridge 一栏同名）。
type SDKBridgeView struct {
	Found         bool               `json:"found"`
	Source        string             `json:"source"` // flag | env | installed | path | none
	Path          string             `json:"path,omitempty"`
	Version       string             `json:"version,omitempty"`
	Executable    bool               `json:"executable"`
	Size          int64              `json:"size,omitempty"`
	Integrity     string             `json:"integrity,omitempty"` // ok | mismatch | no_record | not_checked | not_installed
	ManifestOK    bool               `json:"manifest_ok"`
	Current       string             `json:"current,omitempty"`
	CurrentState  string             `json:"current_state,omitempty"`
	Previous      string             `json:"previous,omitempty"`
	PreviousState string             `json:"previous_state,omitempty"`
	Installed     []SDKInstalledView `json:"installed,omitempty"`
}

// SDKInstalledView 是垫片装过的一个桥版本。
type SDKInstalledView struct {
	Version     string `json:"version"`
	Current     bool   `json:"current"`
	Previous    bool   `json:"previous"`
	Size        int64  `json:"size,omitempty"`
	Source      string `json:"source,omitempty"`
	InstalledAt string `json:"installed_at,omitempty"`
}

// SDKKeyView 是主机上 Cursor API Key 的就绪情况（只有「有没有」和来源，垫片从不输出值）。
type SDKKeyView struct {
	Ready   bool   `json:"ready"`
	Source  string `json:"source,omitempty"` // file | env | default-file | none
	Problem string `json:"problem,omitempty"`
}

// SDKResources 是垫片的资源上限与占用。
type SDKResources struct {
	MaxRuns    int `json:"max_runs"`
	SlotsInUse int `json:"slots_in_use"`
	RSSLimitMB int `json:"rss_limit_mb"`
}

// SDKHazardView 是垫片提示的一条隐患。
type SDKHazardView struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// SDKCheckView 是 `bridge check` 的结果。
type SDKCheckView struct {
	Platform        string         `json:"platform,omitempty"`
	Installed       string         `json:"installed,omitempty"`
	Latest          string         `json:"latest"`
	UpdateAvailable bool           `json:"update_available"`
	Verified        bool           `json:"verified"`
	HashSources     []string       `json:"hash_sources,omitempty"`
	Via             string         `json:"via,omitempty"`
	Probe           []SDKProbeView `json:"probe,omitempty"`
	Message         string         `json:"message"`
}

// SDKProbeView 是一个下载源的探测结果。
type SDKProbeView struct {
	Source    string `json:"source"`
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Message   string `json:"message,omitempty"`
}

// SDKSelfCheckView 是新装 / 回退之后桥的启动自检结果。
type SDKSelfCheckView struct {
	BridgeVersion string `json:"bridge_version,omitempty"`
	Protocol      string `json:"protocol,omitempty"`
	StartMS       int64  `json:"start_ms,omitempty"`
}

// SDKInstallView 是 `bridge install` 的成功结果。
type SDKInstallView struct {
	Version         string            `json:"version"`
	Previous        string            `json:"previous,omitempty"`
	Source          string            `json:"source,omitempty"`
	HashSources     []string          `json:"hash_sources,omitempty"`
	Verified        bool              `json:"verified"`
	DownloadedBytes int64             `json:"downloaded_bytes,omitempty"`
	ElapsedMS       int64             `json:"elapsed_ms,omitempty"`
	SelfCheck       *SDKSelfCheckView `json:"selfcheck,omitempty"`
}

// SDKRollbackView 是 `bridge rollback` 的成功结果。
type SDKRollbackView struct {
	From      string            `json:"from,omitempty"`
	To        string            `json:"to"`
	SelfCheck *SDKSelfCheckView `json:"selfcheck,omitempty"`
}

// SDKProgressView 是安装过程里最近一次下载进度。
type SDKProgressView struct {
	Phase  string `json:"phase,omitempty"`
	Source string `json:"source,omitempty"`
	Bytes  int64  `json:"bytes"`
	Total  int64  `json:"total,omitempty"`
}

// ---------- 读输出 ----------

// sdkFinal 是输出的最后一行（done 或 error）。
type sdkFinal struct {
	Event   string
	Action  string
	Code    string
	Message string
	Result  json.RawMessage
}

// sdkOutput 是一次运行输出的摘要。
type sdkOutput struct {
	Probe     string   // 状态探针的标记：no_shim | status_failed；没有为空
	ProbeExit int      // status_failed 时垫片的退出码
	Trailer   []string // 探针标记之后的非 JSON 行（旧垫片 `version` 的第一行）
	Phase     string   // 最近一个 phase 事件
	PhaseMsg  string
	Progress  *SDKProgressView // 最近一个 progress 事件
	Final     *sdkFinal        // 最后一个 done / error
	Junk      int              // 解析不了的行数
}

type sdkWireLine struct {
	Event   string          `json:"event"`
	Action  string          `json:"action"`
	Phase   string          `json:"phase"`
	Message string          `json:"message"`
	Code    string          `json:"code"`
	Source  string          `json:"source"`
	Bytes   int64           `json:"bytes"`
	Total   int64           `json:"total"`
	Result  json.RawMessage `json:"result"`
	Probe   string          `json:"rm_probe"`
	Exit    int             `json:"exit"`
}

// sdkText 清理来自主机的文字：控制字符、方向控制符一律去掉，并限长。
func sdkText(s string, max int) string { return termproto.SanitizeText(strings.TrimSpace(s), max) }

// parseSDKOutput 把一次运行的标准输出读成摘要。每一行都是不可信的：过长的行、不是 JSON 的行都只计数不使用。
func parseSDKOutput(text string) sdkOutput {
	var out sdkOutput
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if len(line) > sdkMaxLineBytes || line[0] != '{' {
			out.Junk++
			if out.Probe != "" && line[0] != '{' && len(out.Trailer) < sdkMaxTrailer {
				out.Trailer = append(out.Trailer, sdkText(line, 200))
			}
			continue
		}
		var w sdkWireLine
		if err := json.Unmarshal([]byte(line), &w); err != nil {
			out.Junk++
			continue
		}
		switch {
		case w.Probe != "":
			// 探针标记只认两个值；别的当作噪声。
			if w.Probe == "no_shim" || w.Probe == "status_failed" {
				out.Probe = w.Probe
				if w.Probe == "status_failed" && w.Exit >= 0 && w.Exit <= 255 {
					out.ProbeExit = w.Exit
				}
			} else {
				out.Junk++
			}
		case w.Event == "phase":
			out.Phase, out.PhaseMsg = sdkText(w.Phase, 32), sdkText(w.Message, sdkMaxTextRunes)
		case w.Event == "progress":
			if w.Bytes >= 0 && w.Bytes <= sdkMaxBytesFields && w.Total >= 0 && w.Total <= sdkMaxBytesFields {
				out.Progress = &SDKProgressView{Phase: sdkText(w.Phase, 32), Source: sdkText(w.Source, 32), Bytes: w.Bytes, Total: w.Total}
			}
		case w.Event == "done" || w.Event == "error":
			out.Final = &sdkFinal{
				Event: w.Event, Action: sdkText(w.Action, 16), Code: sdkText(w.Code, 40),
				Message: sdkText(w.Message, sdkMaxTextRunes), Result: w.Result,
			}
		}
	}
	return out
}

// ---------- 翻译：status ----------

type sdkStatusWire struct {
	Shim struct {
		Version        string `json:"version"`
		Path           string `json:"path"`
		OS             string `json:"os"`
		Arch           string `json:"arch"`
		Protocol       string `json:"protocol"`
		VerifiedBridge string `json:"verified_bridge"`
	} `json:"shim"`
	Bridge struct {
		Found         bool   `json:"found"`
		Source        string `json:"source"`
		Path          string `json:"path"`
		Version       string `json:"version"`
		Executable    bool   `json:"executable"`
		Size          int64  `json:"size"`
		Integrity     string `json:"integrity"`
		ManifestOK    bool   `json:"manifest_ok"`
		Current       string `json:"current"`
		CurrentState  string `json:"current_state"`
		Previous      string `json:"previous"`
		PreviousState string `json:"previous_state"`
		Installed     []struct {
			Version     string `json:"version"`
			Current     bool   `json:"current"`
			Previous    bool   `json:"previous"`
			Size        int64  `json:"size"`
			Source      string `json:"source"`
			InstalledAt string `json:"installed_at"`
		} `json:"installed"`
	} `json:"bridge"`
	Key struct {
		Ready   bool   `json:"ready"`
		Source  string `json:"source"`
		Problem string `json:"problem"`
	} `json:"key"`
	Resources struct {
		MaxRuns    int `json:"max_runs"`
		SlotsInUse int `json:"slots_in_use"`
		RSSLimitMB int `json:"rss_limit_mb"`
	} `json:"resources"`
	Hazards []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"hazards"`
	Capabilities []string `json:"capabilities"`
}

// sdkCapBridge 是垫片具备「桥管理」能力的标记（垫片 shimCapabilities 里的名字）。
const sdkCapBridge = "bridge-install-v1"

// sdkVersionLineRe 从旧垫片 `version` 的第一行里取版本号（形如「relaymesh-sdk-agent 0.2.0-p2（实验版）」）。
var sdkVersionLineRe = regexp.MustCompile(`^\S+\s+v?([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(?:-p[0-9]{1,6})?)(?:\s|$|（|\()`)

// sdkDeriveEnv 是推导状态时需要的、不来自主机的信息。
type sdkDeriveEnv struct {
	HubShimVersion string // 这个 Hub 自带的垫片版本
	CanInstallShim bool   // Hub 带着垫片分发包（「安装垫片」可用）
}

// shimNext 是缺垫片 / 垫片旧时的下一步建议。
func (e sdkDeriveEnv) shimNext(action string) string {
	if e.CanInstallShim {
		return "点「" + action + "」，Hub 会把垫片装到这台主机上（不需要你登录主机）。"
	}
	return "这个 Hub 没有自带垫片分发包：请在主机上按文档手动安装或更新 relaymesh-sdk-agent。"
}

// deriveSDKStatus 把一次探测的运行结果翻成状态视图。
func deriveSDKStatus(o sdkRunOutcome, env sdkDeriveEnv) SDKStatusView {
	v := SDKStatusView{RunID: o.RunID}
	switch {
	case o.Err != nil:
		return blockedStatus(o.Err.Code, o.Err.Message, v)
	case o.Pending:
		v.State = SDKStatePending
		if o.State == model.RunAwaitingApproval {
			v.Reason = "awaiting_approval"
			v.Message = "探测命令已提交，正在等待你在 ExecMesh 里批准"
			v.Next = "到 ExecMesh 的批准队列处理这条命令（命令是 Hub 固定生成的只读核对）。"
		} else {
			v.Reason = "running"
			v.Message = "探测还在进行"
		}
		return v
	}
	switch o.State {
	case model.RunDenied, model.RunRejected:
		v.State, v.Reason = SDKStateBlocked, o.State
		v.Message = "探测命令被拒绝（批准队列里被拒绝或批准超时）"
		if o.Message != "" {
			v.Message += "：" + sdkText(o.Message, 120)
		}
		return v
	case model.RunCancelled, model.RunLost, model.RunTimedOut:
		v.State, v.Reason = SDKStateError, o.State
		v.Message = map[string]string{
			model.RunCancelled: "探测被取消了",
			model.RunLost:      "探测的结果无法确认（主机重启或守护进程消失）",
			model.RunTimedOut:  "探测超时，主机没有及时回应",
		}[o.State]
		v.Next = "稍后重试；如果反复出现，检查这台主机的网络与 Agent 是否正常。"
		return v
	}

	out := parseSDKOutput(o.Stdout)
	switch {
	case out.Probe == "no_shim":
		v.State = SDKStateNoShim
		v.Message = "这台主机上没有 SDK 垫片（relaymesh-sdk-agent）"
		v.Next = env.shimNext("安装垫片")
		return v
	case out.Probe == "status_failed":
		return deriveOldShim(v, out, env)
	case out.Final != nil && out.Final.Event == "done" && out.Final.Action == "status":
		return deriveFromStatus(v, out.Final.Result, env)
	case out.Final != nil && out.Final.Event == "error":
		v.State, v.Reason = SDKStateError, out.Final.Code
		g, msg := sdkFailureText(out.Final.Code, out.Final.Message)
		v.Message, v.Next = "垫片报告了错误："+msg, g.Next
		return v
	}
	v.State, v.Reason = SDKStateError, "unparseable"
	v.Message = "没能读懂垫片的回应"
	if o.ExitCode != nil && *o.ExitCode != 0 {
		v.Message += fmt.Sprintf("（退出码 %d）", *o.ExitCode)
	}
	v.Next = "在主机上手动运行 `relaymesh-sdk-agent bridge status` 看看实际输出；必要时更新垫片。"
	return v
}

// blockedStatus 把闸门拒绝翻成状态：能说清是哪道闸门的是 blocked，其余的（参数错误、内部错误）是 error。
func blockedStatus(code, msg string, v SDKStatusView) SDKStatusView {
	switch code {
	case termexec.CodeBadRequest, termexec.CodeInternal:
		v.State, v.Reason = SDKStateError, code
	default:
		v.State, v.Reason = SDKStateBlocked, code
	}
	v.Message = sdkText(msg, sdkMaxTextRunes)
	v.Next = blockedNext(code)
	return v
}

// blockedNext 是各道闸门被挡住时的下一步。
func blockedNext(code string) string {
	switch code {
	case termexec.CodeHostOff:
		return "在 ExecMesh 的主机设置里打开「模型访问」；管理垫片与桥是 Hub 代你在主机上执行命令，走的是同一套闸门。"
	case termexec.CodePaused:
		return "在 ExecMesh 里恢复模型执行（全局或这台主机的暂停开关）。"
	case termexec.CodeHostOffline:
		return "等主机上线后再试。"
	case termexec.CodeHostLegacy:
		return "先升级这台主机上的 Agent（主机页的「升级」）。"
	case termexec.CodeReadonly:
		return "这台主机的执行模式是只读；改成「自动」或「需批准」后才能管理。"
	case termexec.CodeDisabled:
		return "服务端没有开启模型执行（RELAYMESH_TERMINAL_EXEC=on）。"
	}
	return ""
}

// deriveOldShim 处理「有垫片，但 `bridge status` 失败」：旧垫片（一期）不认识 bridge 子命令，用法错误退出 2，同时给出 `version` 的第一行。
func deriveOldShim(v SDKStatusView, out sdkOutput, env sdkDeriveEnv) SDKStatusView {
	ver := ""
	if len(out.Trailer) > 0 {
		if m := sdkVersionLineRe.FindStringSubmatch(out.Trailer[0]); m != nil {
			ver = m[1]
		}
	}
	if ver == "" {
		v.State, v.Reason = SDKStateError, "shim_failed"
		v.Message = fmt.Sprintf("垫片运行失败（退出码 %d），也读不出它的版本", out.ProbeExit)
		v.Next = "在主机上手动运行 `relaymesh-sdk-agent version` 看看报什么；必要时重新安装垫片。" + " " + env.shimNext("安装垫片")
		return v
	}
	v.State, v.Reason = SDKStateShimOld, "no_bridge_command"
	v.Shim = &SDKShimView{Version: ver, HubVersion: env.HubShimVersion, UpdateAvailable: true}
	v.Message = "垫片版本 " + ver + " 太旧，还不会管理桥（需要 " + sdkshimver.Version + " 或更新）"
	v.Next = env.shimNext("更新垫片")
	return v
}

// deriveFromStatus 把 `bridge status --json` 的 result 翻成状态视图。
func deriveFromStatus(v SDKStatusView, raw json.RawMessage, env sdkDeriveEnv) SDKStatusView {
	var w sdkStatusWire
	if len(raw) == 0 || len(raw) > sdkMaxLineBytes || json.Unmarshal(raw, &w) != nil || w.Shim.Version == "" {
		v.State, v.Reason = SDKStateError, "unparseable"
		v.Message = "垫片的 status 回应不完整，读不出版本"
		v.Next = "更新垫片后重试。"
		return v
	}
	shim := &SDKShimView{
		Version: sdkText(w.Shim.Version, sdkMaxShortRunes), OS: sdkText(w.Shim.OS, 16), Arch: sdkText(w.Shim.Arch, 16),
		Protocol: sdkText(w.Shim.Protocol, 16), VerifiedBridge: sdkText(w.Shim.VerifiedBridge, sdkMaxShortRunes),
		Path: sdkText(w.Shim.Path, sdkMaxPathRunes), HubVersion: env.HubShimVersion,
	}
	for _, c := range w.Capabilities {
		if len(shim.Capabilities) < sdkMaxListItems {
			shim.Capabilities = append(shim.Capabilities, sdkText(c, 40))
		}
	}
	if cmp, ok := sdkshimver.Compare(shim.Version, env.HubShimVersion); ok && cmp < 0 {
		shim.UpdateAvailable = true
	}
	v.Shim = shim
	b := SDKBridgeView{
		Found: w.Bridge.Found, Source: sdkText(w.Bridge.Source, 16), Path: sdkText(w.Bridge.Path, sdkMaxPathRunes),
		Version: sdkText(w.Bridge.Version, sdkMaxShortRunes), Executable: w.Bridge.Executable, Size: clampBytes(w.Bridge.Size),
		Integrity: sdkText(w.Bridge.Integrity, 16), ManifestOK: w.Bridge.ManifestOK,
		Current: sdkText(w.Bridge.Current, sdkMaxShortRunes), CurrentState: sdkText(w.Bridge.CurrentState, 16),
		Previous: sdkText(w.Bridge.Previous, sdkMaxShortRunes), PreviousState: sdkText(w.Bridge.PreviousState, 16),
	}
	for _, in := range w.Bridge.Installed {
		if len(b.Installed) >= sdkMaxListItems {
			break
		}
		b.Installed = append(b.Installed, SDKInstalledView{
			Version: sdkText(in.Version, sdkMaxShortRunes), Current: in.Current, Previous: in.Previous, Size: clampBytes(in.Size),
			Source: sdkText(in.Source, 32), InstalledAt: sdkText(in.InstalledAt, 40),
		})
	}
	v.Bridge = &b
	v.Key = &SDKKeyView{Ready: w.Key.Ready, Source: sdkText(w.Key.Source, 16), Problem: sdkText(w.Key.Problem, sdkMaxTextRunes)}
	v.Resources = &SDKResources{MaxRuns: clampSmall(w.Resources.MaxRuns), SlotsInUse: clampSmall(w.Resources.SlotsInUse), RSSLimitMB: clampSmall(w.Resources.RSSLimitMB)}
	for _, h := range w.Hazards {
		if len(v.Hazards) < sdkMaxListItems {
			v.Hazards = append(v.Hazards, SDKHazardView{Code: sdkText(h.Code, 40), Message: sdkText(h.Message, sdkMaxTextRunes)})
		}
	}

	hasBridgeCap := false
	for _, c := range w.Capabilities {
		if c == sdkCapBridge {
			hasBridgeCap = true
		}
	}
	if !hasBridgeCap {
		v.State, v.Reason = SDKStateShimOld, "no_bridge_capability"
		v.Message = "垫片 " + shim.Version + " 没有声明桥管理能力"
		v.Next = env.shimNext("更新垫片")
		return v
	}
	return deriveBridgeState(v, b)
}

// deriveBridgeState 根据桥的现状定状态与说明。
func deriveBridgeState(v SDKStatusView, b SDKBridgeView) SDKStatusView {
	where := bridgeSourceLabel(b.Source)
	switch {
	case b.Source == "none":
		v.State = SDKStateNoBridge
		v.Message = "这台主机上还没有官方桥（Cursor SDK Bridge）"
		v.Next = "点「安装桥」：垫片会下载官方桥、核对校验和、通过启动自检后才切换到它。"
	case !b.Found:
		v.State, v.Reason = SDKStateBridgeBroken, "bridge_missing"
		v.Message = "桥文件不存在（" + where + "指向的位置没有文件）"
		v.Next = "点「安装桥」重新安装；如果是你自己用环境变量或参数指定的路径，请检查那个路径。"
	case !b.Executable:
		v.State, v.Reason = SDKStateBridgeBroken, "not_executable"
		v.Message = "桥文件存在，但没有执行权限"
		v.Next = "点「安装桥」重新安装，或在主机上给桥文件加执行权限。"
	case b.Source == "installed" && b.Integrity == "mismatch":
		v.State, v.Reason = SDKStateBridgeBroken, "integrity_mismatch"
		v.Message = "桥文件与安装时记录的校验不符（可能被改动或没装完整）"
		v.Next = "点「安装桥」重新安装；如果上一个版本是好的，也可以「回退」。"
	case b.Source == "installed" && !b.ManifestOK:
		v.State, v.Reason = SDKStateBridgeBroken, "manifest_bad"
		v.Message = "桥的版本清单缺失或无效"
		v.Next = "点「安装桥」重新安装。"
	default:
		v.State = SDKStateReady
		if b.Version != "" {
			v.Message = "桥 " + b.Version + " 可用（" + where + "）"
		} else {
			v.Message = "桥可用（" + where + "，版本未知）"
		}
		if v.Key != nil && !v.Key.Ready {
			v.Next = "主机上还没有 Cursor API Key：用「主机自带 Key」的预设会失败；用「Hub 保管」的 Key 则不受影响。"
		}
	}
	return v
}

func bridgeSourceLabel(source string) string {
	switch source {
	case "installed":
		return "垫片安装的"
	case "flag":
		return "命令行参数指定的"
	case "env":
		return "环境变量指定的"
	case "path":
		return "PATH 里找到的"
	}
	return "来源不明"
}

func clampBytes(n int64) int64 {
	if n < 0 || n > sdkMaxBytesFields {
		return 0
	}
	return n
}

func clampSmall(n int) int {
	if n < -1 || n > 1<<20 {
		return 0
	}
	return n
}

// ---------- 翻译：check / install / rollback ----------

type sdkCheckWire struct {
	Platform        string   `json:"platform"`
	Installed       string   `json:"installed"`
	Latest          string   `json:"latest"`
	UpdateAvailable bool     `json:"update_available"`
	Verified        bool     `json:"verified"`
	HashSources     []string `json:"hash_sources"`
	Via             string   `json:"via"`
	Probe           []struct {
		Source  string `json:"source"`
		OK      bool   `json:"ok"`
		Millis  int64  `json:"latency_ms"`
		Size    int64  `json:"size"`
		Message string `json:"message"`
	} `json:"probe"`
}

// parseSDKCheck 把 check 的 result 翻成视图。
func parseSDKCheck(raw json.RawMessage) (*SDKCheckView, bool) {
	var w sdkCheckWire
	if len(raw) == 0 || len(raw) > sdkMaxLineBytes || json.Unmarshal(raw, &w) != nil || w.Latest == "" {
		return nil, false
	}
	v := &SDKCheckView{
		Platform: sdkText(w.Platform, 32), Installed: sdkText(w.Installed, sdkMaxShortRunes), Latest: sdkText(w.Latest, sdkMaxShortRunes),
		UpdateAvailable: w.UpdateAvailable, Verified: w.Verified, Via: sdkText(w.Via, 16),
	}
	for _, s := range w.HashSources {
		if len(v.HashSources) < sdkMaxListItems {
			v.HashSources = append(v.HashSources, sdkText(s, 32))
		}
	}
	for _, p := range w.Probe {
		if len(v.Probe) >= sdkMaxListItems {
			break
		}
		v.Probe = append(v.Probe, SDKProbeView{
			Source: sdkText(p.Source, 32), OK: p.OK, LatencyMS: clampBytes(p.Millis), Size: clampBytes(p.Size), Message: sdkText(p.Message, 160),
		})
	}
	switch {
	case v.Installed == "":
		v.Message = "还没有安装；最新版本是 " + v.Latest
	case v.UpdateAvailable:
		v.Message = "有新版本 " + v.Latest + "（当前 " + v.Installed + "）"
	default:
		v.Message = "已经是最新版本 " + v.Installed
	}
	if !v.Verified {
		v.Message += "；这个版本不在垫片内置的核对清单里，安装时会靠联网取到的校验和核对"
	}
	return v, true
}

func parseSDKSelfCheck(raw json.RawMessage) *SDKSelfCheckView {
	var w struct {
		BridgeVersion string `json:"bridge_version"`
		Protocol      string `json:"protocol"`
		StartMS       int64  `json:"start_ms"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &w) != nil {
		return nil
	}
	return &SDKSelfCheckView{BridgeVersion: sdkText(w.BridgeVersion, sdkMaxShortRunes), Protocol: sdkText(w.Protocol, 16), StartMS: clampBytes(w.StartMS)}
}

func parseSDKInstall(raw json.RawMessage) (*SDKInstallView, bool) {
	var w struct {
		Version         string          `json:"version"`
		Previous        string          `json:"previous"`
		Source          string          `json:"source"`
		HashSources     []string        `json:"hash_sources"`
		Verified        bool            `json:"verified"`
		DownloadedBytes int64           `json:"downloaded_bytes"`
		ElapsedMS       int64           `json:"elapsed_ms"`
		SelfCheck       json.RawMessage `json:"selfcheck"`
	}
	if len(raw) == 0 || len(raw) > sdkMaxLineBytes || json.Unmarshal(raw, &w) != nil || w.Version == "" {
		return nil, false
	}
	v := &SDKInstallView{
		Version: sdkText(w.Version, sdkMaxShortRunes), Previous: sdkText(w.Previous, sdkMaxShortRunes), Source: sdkText(w.Source, 32),
		Verified: w.Verified, DownloadedBytes: clampBytes(w.DownloadedBytes), ElapsedMS: clampBytes(w.ElapsedMS), SelfCheck: parseSDKSelfCheck(w.SelfCheck),
	}
	for _, s := range w.HashSources {
		if len(v.HashSources) < sdkMaxListItems {
			v.HashSources = append(v.HashSources, sdkText(s, 32))
		}
	}
	return v, true
}

func parseSDKRollback(raw json.RawMessage) (*SDKRollbackView, bool) {
	var w struct {
		From      string          `json:"from"`
		To        string          `json:"to"`
		SelfCheck json.RawMessage `json:"selfcheck"`
	}
	if len(raw) == 0 || len(raw) > sdkMaxLineBytes || json.Unmarshal(raw, &w) != nil || w.To == "" {
		return nil, false
	}
	return &SDKRollbackView{From: sdkText(w.From, sdkMaxShortRunes), To: sdkText(w.To, sdkMaxShortRunes), SelfCheck: parseSDKSelfCheck(w.SelfCheck)}, true
}

// ---------- 错误码 → 人话与下一步 ----------

// sdkGuide 是一个错误码对应的说明。
type sdkGuide struct {
	Title string
	Next  string
}

// sdkGuides 是垫片稳定的错误码（bridgeinst.Code*）与 Hub 自己的原因码对应的人话。码是约定（别改名），文字可以改。
var sdkGuides = map[string]sdkGuide{
	"no_network":           {"主机访问不到下载源", "检查这台主机的网络或代理；也可以在「SDK 设置」里加一个下载镜像，再重试。"},
	"rate_limited":         {"GitHub 接口限流了（匿名访问每小时有额度）", "过一会儿再试，或在「SDK 设置」里加下载镜像。"},
	"no_trusted_hash":      {"找不到可信的校验和，已拒绝安装", "这个版本不在垫片内置的核对清单里，又没能联网核对；换个网络环境重试，或安装垫片内置核对过的版本。"},
	"hash_conflict":        {"多个来源给出的校验和互相矛盾，已拒绝安装", "可能是镜像缓存了旧文件或被篡改；改用官方源（github）重试。"},
	"hash_mismatch":        {"下载的文件与校验和不符，已丢弃", "多半是镜像缓存了旧文件或下载中断；重试，或改用官方源。"},
	"too_large":            {"下载包超过大小上限，已中止", "这不是正常的官方桥；换个版本或下载源。"},
	"disk_space":           {"主机磁盘空间不够", "清理这台主机的磁盘后重试。"},
	"unpack_unsafe":        {"安装包里有不安全的路径，已拒绝", "这不是正常的官方桥；换个下载源。"},
	"bad_package":          {"安装包的内容不符合预期", "换个版本或下载源重试。"},
	"selfcheck_failed":     {"新装的桥没有通过启动自检，已保持原来的版本不变", "看一眼下面的详细信息；稍后重试，或先继续用现有的版本。"},
	"unsupported_platform": {"这个平台没有官方桥可装", "这类主机目前只能用你自己提供的桥（--bridge-bin）。"},
	"already_latest":       {"已经是最新版本，无需安装", ""},
	"busy":                 {"这台主机上正在安装或更新（另一个进程持有锁）", "等一会儿再试。"},
	"no_previous":          {"没有可回退的旧版本", "只有装过两个以上版本才能回退。"},
	"invalid_argument":     {"垫片不接受这些参数（版本号或下载源写得不对）", "检查版本号（形如 1.5.5）与下载源名字。"},
	"version_not_found":    {"找不到这个版本", "先点「核对」看看有哪些可用版本。"},
	"local_io_error":       {"主机上的文件操作失败（权限或路径问题）", "检查垫片状态目录的权限与磁盘；详细原因见下面的信息。"},
	"cancelled":            {"已取消", ""},
	// Hub 自己的原因码。
	"shim_failed":   {"垫片运行失败", "在主机上手动运行 `relaymesh-sdk-agent version` 看看报什么。"},
	"unparseable":   {"没能读懂垫片的回应", "在主机上手动运行同样的子命令看看实际输出；必要时更新垫片。"},
	"run_timeout":   {"等待超时，主机没有在规定时间内完成", "主机可能很慢或网络不稳；稍后重试。"},
	"run_lost":      {"结果无法确认（主机重启或守护进程消失）", "稍后重新核对一次，看看现状。"},
	"run_denied":    {"命令被拒绝（批准队列里被拒绝或批准超时）", ""},
	"run_cancel":    {"命令被取消了", ""},
	"bad_shim_exit": {"垫片异常退出，也没有给出错误信息", "在主机上手动运行同样的子命令看看实际输出。"},
}

// sdkFailureText 把失败码与垫片自带的消息拼成一句话；码不认识（新版垫片新增的）时照实说，不编造含义。
func sdkFailureText(code, message string) (sdkGuide, string) {
	return guideFailureText(sdkGuides, code, message)
}

// guideFailureText 是 sdkFailureText 的通用形式：说明表由调用方给（管理操作与会话查询各有一张）。
func guideFailureText(guides map[string]sdkGuide, code, message string) (sdkGuide, string) {
	g, ok := guides[code]
	if !ok {
		g = sdkGuide{Title: "垫片报告了失败", Next: "详细信息见下面；必要时更新垫片。"}
		if code != "" {
			g.Title += "（" + sdkText(code, 40) + "）"
		}
	}
	msg := g.Title
	if m := sdkText(message, sdkMaxTextRunes); m != "" && m != g.Title {
		msg += "：" + m
	}
	return g, msg
}

// ---------- 翻译：一次操作的终态 ----------

// sdkOpKind 是管理操作的种类。
const (
	sdkOpCheck       = "check"
	sdkOpInstall     = "install"
	sdkOpRollback    = "rollback"
	sdkOpShimInstall = "shim_install"
)

// sdkOpResult 是一次操作的终态（已翻成人话）。
type sdkOpResult struct {
	OK       bool
	Code     string // 失败码；成功为空
	Message  string
	Next     string
	Check    *SDKCheckView
	Install  *SDKInstallView
	Rollback *SDKRollbackView
}

// deriveRunEnded 翻译「运行本身没有正常跑完」的情形：提交被闸门拒绝、批准被拒、取消、丢失、超时。运行正常结束（含非零退出码）返回 false。
func deriveRunEnded(o sdkRunOutcome) (sdkOpResult, bool) {
	switch {
	case o.Err != nil:
		return sdkOpResult{Code: o.Err.Code, Message: sdkText(o.Err.Message, sdkMaxTextRunes), Next: blockedNext(o.Err.Code)}, true
	case o.State == model.RunDenied || o.State == model.RunRejected:
		g := sdkGuides["run_denied"]
		return sdkOpResult{Code: "run_denied", Message: g.Title, Next: g.Next}, true
	case o.State == model.RunCancelled:
		g := sdkGuides["run_cancel"]
		return sdkOpResult{Code: "run_cancel", Message: g.Title, Next: g.Next}, true
	case o.State == model.RunLost:
		g := sdkGuides["run_lost"]
		return sdkOpResult{Code: "run_lost", Message: g.Title, Next: g.Next}, true
	case o.State == model.RunTimedOut:
		g := sdkGuides["run_timeout"]
		return sdkOpResult{Code: "run_timeout", Message: g.Title, Next: g.Next}, true
	}
	return sdkOpResult{}, false
}

// deriveNoFinal 翻译「运行结束了，输出里却没有垫片的最后一行 done / error」：读不懂；退出码非零就说垫片异常退出，并带上 stderr 的最后一行。
func deriveNoFinal(o sdkRunOutcome) sdkOpResult {
	code := "unparseable"
	if o.ExitCode != nil && *o.ExitCode != 0 {
		code = "bad_shim_exit"
	}
	g := sdkGuides[code]
	msg := g.Title
	if o.ExitCode != nil && *o.ExitCode != 0 {
		msg += fmt.Sprintf("（退出码 %d）", *o.ExitCode)
	}
	if tail := sdkText(lastLine(o.Stderr), 160); tail != "" {
		msg += "：" + tail
	}
	return sdkOpResult{Code: code, Message: msg, Next: g.Next}
}

// deriveSDKOp 把一次操作（check / install / rollback / shim_install）的运行结果翻成终态。
func deriveSDKOp(kind string, o sdkRunOutcome) sdkOpResult {
	if r, ended := deriveRunEnded(o); ended {
		return r
	}
	if kind == sdkOpShimInstall {
		return deriveShimInstall(o)
	}

	out := parseSDKOutput(o.Stdout)
	f := out.Final
	switch {
	case f == nil:
		return deriveNoFinal(o)
	case f.Event == "error":
		g, msg := sdkFailureText(f.Code, f.Message)
		// already_latest 不是故障（垫片退出码 0）：照实说「无需安装」，按成功处理。
		return sdkOpResult{OK: f.Code == "already_latest", Code: f.Code, Message: msg, Next: g.Next}
	case f.Action != kind:
		return sdkOpResult{Code: "unparseable", Message: "垫片的回应与请求的操作对不上（" + sdkText(f.Action, 16) + "）", Next: sdkGuides["unparseable"].Next}
	}
	switch kind {
	case sdkOpCheck:
		if v, ok := parseSDKCheck(f.Result); ok {
			return sdkOpResult{OK: true, Message: v.Message, Check: v}
		}
	case sdkOpInstall:
		if v, ok := parseSDKInstall(f.Result); ok {
			msg := "桥 " + v.Version + " 安装完成，已通过启动自检"
			if v.Previous != "" {
				msg += "（原来是 " + v.Previous + "，可以回退）"
			}
			return sdkOpResult{OK: true, Message: msg, Install: v}
		}
	case sdkOpRollback:
		if v, ok := parseSDKRollback(f.Result); ok {
			msg := "已回退到桥 " + v.To
			if v.From != "" {
				msg += "（原来是 " + v.From + "）"
			}
			return sdkOpResult{OK: true, Message: msg, Rollback: v}
		}
	}
	g := sdkGuides["unparseable"]
	return sdkOpResult{Code: "unparseable", Message: g.Title, Next: g.Next}
}

// deriveShimInstall 翻译「安装垫片」的终态：它跑的是安装脚本（不是 --json 的垫片命令），成败看退出码。
func deriveShimInstall(o sdkRunOutcome) sdkOpResult {
	if o.ExitCode != nil && *o.ExitCode == 0 {
		return sdkOpResult{OK: true, Message: "垫片已安装或更新"}
	}
	msg := "垫片安装失败"
	if o.ExitCode != nil {
		msg += fmt.Sprintf("（退出码 %d）", *o.ExitCode)
	}
	if tail := sdkText(lastLine(o.Stderr), 200); tail != "" {
		msg += "：" + tail
	} else if tail := sdkText(lastLine(o.Stdout), 200); tail != "" {
		msg += "：" + tail
	}
	return sdkOpResult{Code: "shim_install_failed", Message: msg, Next: "检查主机能否访问这个 Hub 的地址（HTTPS 证书、防火墙），详细输出见 ExecMesh 里的这次运行。"}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\r\n \t"), "\n")
	return lines[len(lines)-1]
}
