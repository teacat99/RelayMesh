package terminal

import (
	"context"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// ---------- Hub 代你在主机上执行「垫片与桥」的管理命令（#384 二期）----------
//
// 管理命令走和模型运行完全相同的 Exec 管线：总开关、暂停、主机的「模型访问」、执行模式（自动 / 需批准 / 只读）、
// 审计与运行记录一个都不少——这是有意的：Hub 在主机上执行命令，不该有一条绕开闸门的内部通道。
// 命令全是 Hub 固定生成的（见 sdk_bridge_cmd.go），不接受调用方给的任何命令文字。

const (
	// sdkCaller 是管理命令的调用方名字：它会出现在运行记录与审计里，一眼能和模型运行区分开。
	sdkCaller = "SDK 桥管理"
	// sdkThread 是管理命令的线程标签。
	sdkThread    = "sdk-bridge"
	sdkUserAgent = "RelayMesh-Hub/sdk-bridge"
)

// sdkRunSpec 是提交一条管理命令的全部输入。
type sdkRunSpec struct {
	Machine     string
	Command     string
	Description string
	TimeoutSec  int // 命令本身的最长运行时间
}

// sdkRunOutcome 是一次管理命令的结果快照。
type sdkRunOutcome struct {
	RunID     string
	State     string // model.Run*
	ExitCode  *int
	Stdout    string
	Stderr    string
	Truncated bool
	Reason    string // 运行层的原因码（denied / rejected / failed 无退出码时）
	Message   string // 运行层的人话
	// Err 非空表示提交就被闸门拒绝（没有产生运行）。
	Err *termexec.Error
	// Pending 为真表示还没有终态：在等批准，或者还在运行。
	Pending bool
}

// sdkCallerFor 造管理命令用的内部身份：只对这一台主机有终端权限。令牌串只为通过强度检查，不对应任何真实凭据。
func (s *ExecService) sdkCallerFor(machine string) termexec.Caller {
	cred := &model.MCPCredential{
		Name:          sdkCaller,
		Permissions:   model.Permissions{Terminal: true},
		TerminalHosts: []string{machine},
	}
	return termexec.Caller{
		CredentialName: sdkCaller,
		Credential:     cred,
		Permissions:    cred.Permissions,
		TokenString:    s.headlessToken(),
		Source:         "hub-sdk",
		UserAgent:      sdkUserAgent,
	}
}

// sdkGate 在不产生任何审计、不提交任何运行的前提下，判断「现在能不能在这台主机上执行命令」。
// 顺序与 Exec 一致：总开关 → 主机已启用 → 主机闸门（模型访问 / 暂停 / 在线 / 本机一票否决）→ 执行模式。
// 返回空串表示放行。真正提交时 Exec 仍会再检查一遍（这里只是为了让界面的轮询不产生一堆拒绝审计）。
func (s *ExecService) sdkGate(ctx context.Context, rec model.TerminalHost) (code, msg string) {
	if e := s.g1(ctx); e != nil {
		return e.Code, e.Message
	}
	if rec.Status != termproto.HostStatusEnabled {
		return termexec.CodeNotAllowed, "这台主机没有启用"
	}
	if c := s.hostBlock(rec, s.peerFor(rec.MachineCode)); c != "" {
		return c, blockMessage(c)
	}
	if effectiveMode(rec.ExecMode, "") == model.TerminalModeReadonly {
		return termexec.CodeReadonly, blockMessage(termexec.CodeReadonly)
	}
	return "", ""
}

// submitSDK 以内部身份提交一条管理命令，提交后立刻返回（不等运行结束）：
// Exec 的同步等待在「需批准」的主机上会连等批准的时间一起算，等满才返回；改由驱动协程用 pollSDK 轮询，
// 运行一结束轮询就返回，快命令并不更慢。
func (s *ExecService) submitSDK(ctx context.Context, sp sdkRunSpec) sdkRunOutcome {
	out, err := s.Exec(ctx, s.sdkCallerFor(sp.Machine), termexec.ExecRequest{
		Target: sp.Machine, Command: sp.Command, Shell: sdkManagedShell, Description: sp.Description, Thread: sdkThread,
		TimeoutSeconds: sp.TimeoutSec, WaitSet: true, WaitSeconds: 0, MaxOutputBytes: execDefaultOutput,
	})
	return sdkOutcomeOf(out, err)
}

// pollSDK 查一次运行的现状，最多再等 waitSec 秒让它结束。
func (s *ExecService) pollSDK(ctx context.Context, machine, runID string, waitSec int) sdkRunOutcome {
	out, err := s.Run(ctx, s.sdkCallerFor(machine), termexec.RunRequest{Action: "status", RunID: runID, WaitSeconds: waitSec})
	o := sdkOutcomeOf(out, err)
	if o.RunID == "" {
		o.RunID = runID
	}
	return o
}

// outputSDK 读运行输出的一段（按字节偏移）。返回文字、下一个偏移、是否已到末尾。读不到（主机离线、输出被清理）返回错误。
func (s *ExecService) outputSDK(ctx context.Context, machine, runID string, off int64) (text string, next int64, eof bool, err error) {
	out, err := s.Run(ctx, s.sdkCallerFor(machine), termexec.RunRequest{Action: "output", RunID: runID, Stream: "stdout", Offset: off, Limit: 32 << 10})
	if err != nil {
		return "", off, false, err
	}
	page, ok := out.(*termexec.OutputPage)
	if !ok || page == nil {
		return "", off, false, nil
	}
	return page.Text, page.NextOffset, page.EOF, nil
}

// sdkOutcomeOf 把 Exec / Run 的返回翻成结果快照。
func sdkOutcomeOf(out any, err error) sdkRunOutcome {
	if err != nil {
		if te, ok := err.(*termexec.Error); ok {
			return sdkRunOutcome{Err: te}
		}
		return sdkRunOutcome{Err: &termexec.Error{Code: termexec.CodeInternal, Message: "提交运行失败"}}
	}
	res, ok := out.(*termexec.RunResult)
	if !ok || res == nil {
		return sdkRunOutcome{Err: &termexec.Error{Code: termexec.CodeInternal, Message: "返回值不认识"}}
	}
	o := sdkRunOutcome{RunID: res.RunID, State: res.State, ExitCode: res.ExitCode, Reason: res.Reason, Message: res.Message}
	o.Pending = !model.IsFinalRunState(res.State)
	o.Stdout, o.Truncated = joinOutput(res.Stdout)
	o.Stderr, _ = joinOutput(res.Stderr)
	return o
}

// joinOutput 取一路输出的文字：被截断时把开头与末尾拼起来（管理命令的关键信息——最后一行 done / error——在末尾）。
func joinOutput(o *termexec.Output) (string, bool) {
	if o == nil {
		return "", false
	}
	if o.Truncated && o.Tail != "" {
		return strings.TrimRight(o.Text, "\n") + "\n" + o.Tail, true
	}
	return o.Text, o.Truncated
}
