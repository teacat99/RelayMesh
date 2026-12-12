package terminal

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 预设表单里的命令预览与额外参数的审计附注（#435）。
//
// 预览按表单草稿拼出「点运行时会执行的那一行命令」，让人在保存之前就看到额外参数落在哪个位置、被怎么加了引号。
// 它与真正的运行共用同一个 headlessCmd.build()（同一套校验、同一个参数顺序与引号规则），所以预览不会和实际命令各拼一份；
// 只读：不产生运行记录、不签票据、不查对话、不碰主机，登录即可。与真实命令只有两处不同：提示词用占位符，
// 「指定会话」又没固定对话编号时（真正的编号运行时才从工作流里取）对话编号用占位符。
const (
	// previewChatSentinel 与 previewPromptSentinel 是拼命令时代替对话编号与提示词的朴素字面量：它们能通过 build() 的校验，
	// 也不会被 Windows 的转义改动；拼完再换成给人看的占位符。
	previewChatSentinel   = "rm-preview-conversation"
	previewPromptSentinel = "rm-preview-prompt"
	previewChatShown      = "<对话编号>"
	previewPromptShown    = "<提示词>"
)

// launcherPreviewRequest 是预览的入参：预设表单里与命令有关的部分（主机决定 PowerShell 还是 POSIX 写法，目录与运行选项决定命令内容）。
type launcherPreviewRequest struct {
	Host string            `json:"host"`
	Dir  string            `json:"dir"`
	Run  store.HeadlessRun `json:"run"`
}

// LauncherCommandPreview 是命令预览的结果。数组永远是数组（不会是 null）。
type LauncherCommandPreview struct {
	// Command 是整条命令（提示词与未固定的对话编号是占位符）；拼不出来时为空，原因在 Problems。
	Command string `json:"command"`
	// Args 是额外参数拆开之后的参数列表（没写、写错时是空数组）：界面据此让人核对「我写的到底被拆成了几个参数」。
	Args []string `json:"args"`
	// ArgsError 是额外参数本身的问题（写法、Hub 自己管的参数、引擎、Windows 主机……）：界面写在额外参数输入框下面。
	// 有它的时候 Command 是不带额外参数拼出的命令（别的部分没问题时），好让人看到「去掉它之后的样子」。
	ArgsError string `json:"args_error,omitempty"`
	// Problems 是别的拼不出命令的原因（可执行文件、目录、模型……），每项一句话；表单自己的校验会逐项报，这里只在拼不出来时说明为什么没有预览。
	Problems []string `json:"problems"`
	// Windows 表示目标主机是 Windows：命令是 PowerShell 写法。
	Windows bool `json:"windows,omitempty"`
	// Note 是对这份预览的补充说明（例如 SDK 引擎的命令由 Hub 固定拼出、不在这里预览）。
	Note string `json:"note,omitempty"`
}

// previewLauncherCommand 按表单草稿拼命令预览。草稿可以不完整（还没填目录、工作流编号……）：拼不出时 Problems 说明原因，不报错。
func (h *Hub) previewLauncherCommand(ctx context.Context, req launcherPreviewRequest) LauncherCommandPreview {
	out := LauncherCommandPreview{Args: []string{}, Problems: []string{}}
	// 规整与表单保存时同一套（去首尾空白、引擎小写、环境变量前缀规整……）；草稿里别的字段不合法不影响预览，所以忽略它的校验结果。
	run, _ := store.NormalizeHeadlessRun(req.Run)
	if args, err := store.ParseHeadlessExtraArgs(run.ExtraArgs); err == nil && len(args) > 0 {
		out.Args = args
	}

	if run.IsSDK() {
		out.Note = "Cursor SDK 引擎的命令由 Hub 固定拼出（模式、MCP 范围等在 SDK 设置里选），这里不预览；保存后，会话页「运行」的确认窗里能看到整条命令。"
		if run.ExtraArgs != "" {
			out.ArgsError = "额外参数只用于 Cursor CLI 引擎；Cursor SDK 引擎的命令行由 Hub 固定拼出"
		}
		return out
	}

	if code, err := termproto.NormalizeMachineCode(strings.TrimSpace(req.Host)); err == nil {
		if host, _ := h.store.GetTerminalHost(ctx, code); host != nil {
			out.Windows = isWindowsOS(host.OS)
		}
	}

	hc := headlessCmd{
		Bin: run.EffectiveBin(), Dir: strings.TrimSpace(req.Dir), Posture: run.EffectivePosture(),
		Prompt: previewPromptSentinel, Model: run.Model, ExtraArgs: run.ExtraArgs, Windows: out.Windows,
	}
	switch run.EffectiveSource() {
	case store.HeadlessSourceNew:
		hc.New = true
	case store.HeadlessSourceContinue:
		hc.Continue = true
	default:
		hc.ChatID = run.ConversationID
		if hc.ChatID == "" {
			hc.ChatID = previewChatSentinel
		}
	}

	cmd, err := hc.build()
	if err != nil && hc.ExtraArgs != "" {
		// 拼不出来：先看是不是额外参数造成的——去掉它再拼一次，能拼出来就说明问题在额外参数上（错误原文就是真正运行时会报的那一句）。
		bare := hc
		bare.ExtraArgs = ""
		if c2, err2 := bare.build(); err2 == nil {
			out.ArgsError, cmd, err = err.Error(), c2, nil
		}
	}
	if err != nil {
		out.Problems = append(out.Problems, err.Error())
		return out
	}
	out.Command = previewShown(cmd)
	return out
}

// previewShown 把拼命令时用的朴素占位字面量换成给人看的占位符：提示词永远是命令的最后一个词；
// 对话编号是 Hub 自己的 `-p --resume <编号>`，出现在任何额外参数之前，所以按这个固定位置换，参数里写了什么都不会换错地方。
func previewShown(cmd string) string {
	if q := "'" + previewPromptSentinel + "'"; strings.HasSuffix(cmd, q) {
		cmd = strings.TrimSuffix(cmd, q) + "'" + previewPromptShown + "'"
	}
	return strings.Replace(cmd, " -p --resume "+previewChatSentinel+" ", " -p --resume "+previewChatShown+" ", 1)
}

// handleLauncherPreview 是只读预览：不产生运行记录、不签票据，登录即可（保存预设才要刚刚解锁）。
func (h *Hub) handleLauncherPreview(c *gin.Context) {
	var req launcherPreviewRequest
	if !bindJSON(c, &req) {
		return
	}
	c.JSON(http.StatusOK, gin.H{"preview": h.previewLauncherCommand(c.Request.Context(), req)})
}

// extraArgsAudit 是审计行里的额外参数附注（#435）：预设带了几个额外参数就写 args=N，内容不进审计（与命令、提示词一样）；
// 没带返回空串，审计行与以前一字不差。
func extraArgsAudit(run *store.HeadlessRun) string {
	if run == nil {
		return ""
	}
	if args, err := store.ParseHeadlessExtraArgs(run.ExtraArgs); err == nil && len(args) > 0 {
		return "args=" + strconv.Itoa(len(args))
	}
	return ""
}
