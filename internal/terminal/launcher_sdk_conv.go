package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// SDK 引擎的对话记忆（#396，用户 #20712）。
//
// 预设运行接哪个对话，对 CLI 引擎来说看的是 hook 汇报的对话（会话列表与对话链路）——编辑器 / CLI 的智能体最近在哪个对话里，
// 预设就接着它。SDK 引擎不能这样：SDK 只认自己建的对话，把编辑器的对话交给它 --resume 只会得到 not_found。
// 所以 SDK 预设「没固定对话编号」时只看 SDK 自己的记忆：
//  1. store.SDKConversationOf：Hub 发起的 SDK 运行从输出的 init 事件里学到的对话（见 runWatcher.learn）；
//  2. 没有记忆时从这个工作流最近的 SDK 运行记录里找——升级之前 SDK 运行学到的对话只记在 hook 的对话链路上，没有这份记忆；
//     记录还在，就接着它，别把用户手上正在用的对话丢了。
//
// 都没有就是「没有已知的 SDK 对话」：「新会话 · 记下编号」新开一个，「指定会话」要用户固定编号或改成新会话。

// sdkHistoryScan 是从运行记录里找 SDK 对话时最多翻这个工作流的几条记录（新的在前；记录里也有 CLI 与别的预设的运行）。
const sdkHistoryScan = 30

// sdkRememberedConversation 返回这个工作流此刻记着的 SDK 对话编号；没有就是空串。不看 hook 汇报的任何对话。
func (g *guardService) sdkRememberedConversation(ctx context.Context, wf string) string {
	if wf == "" {
		return ""
	}
	if c := g.h.store.SDKConversationOf(ctx, wf); c != "" {
		return c
	}
	return g.sdkConversationFromHistory(ctx, wf)
}

// sdkConversationFromHistory 从这个工作流最近的 SDK 运行记录里找出它们接着的对话编号（新的在前，取最新的一个）。
//   - 没真正跑起来的运行（还在等批准、被拒绝）不算：它们的命令是 Hub 当时选的，没被 SDK 验证过；
//   - 碰到「找不到要续接的 SDK 会话」的失败就停：桥的状态被清掉或工作目录换了，更早的对话多半也不在了，只有这条之后新开的才可信。
func (g *guardService) sdkConversationFromHistory(ctx context.Context, wf string) string {
	rows, err := g.h.store.ListTerminalRuns(ctx, store.RunFilter{WorkflowID: wf, Limit: sdkHistoryScan})
	if err != nil {
		log.Printf("[terminal] 读取工作流 %s 的 SDK 运行记录失败（按没有已知 SDK 对话处理）：%v", wf, err)
		return ""
	}
	for _, rec := range rows {
		if !isSDKCommand(rec.Command) || rec.StartedAt == nil {
			continue
		}
		if sdkSessionNotFound(rec) {
			return ""
		}
		if c := convOfRun(rec); c != "" {
			return c
		}
	}
	return ""
}

// sdkSessionNotFound 判断一次运行是不是 SDK 因为「找不到要续接的 SDK 会话」失败的：SDK 命令、带 --resume、
// 运行失败，且垫片打出的错误行是 ActionRequiredError: [not_found]（见 run_exit.go 与 sdkbridge/sdkerr.go）。
func sdkSessionNotFound(rec model.TerminalRun) bool {
	if rec.State != model.RunFailed || !isSDKCommand(rec.Command) || convFromRunCommand(rec.Command) == "" {
		return false
	}
	e := classifyRunExit(rec)
	return e.Class == ExitActionRequired && e.Code == "not_found"
}

// sdkNoConversationError 是 SDK 预设「指定会话」没有固定编号、也没有记着 SDK 对话时的拒绝原因。
func sdkNoConversationError() *wakeError {
	return newWakeError(409, "no_conversation",
		"还不知道要接着哪个 SDK 对话（这个工作流里还没有 SDK 运行学到过对话编号，或记着的那个已经找不到了；编辑器 / CLI 里的对话 SDK 认不得，所以不会去接）："+
			"在预设里固定一个 SDK 对话编号，或把对话来源改成「新会话」先跑一次")
}

// sdkNewConversationNotice 是 SDK 预设新开对话时随运行计划返回的提示（不挡运行）。
const sdkNewConversationNotice = "这个工作流还没有记着 SDK 对话：这次运行会新开一个 SDK 对话；对话编号从它的输出里学到之后，再运行就是接着它，不会再新开（编辑器 / CLI 里的对话 SDK 认不得，不算）"

// sdkContinueNotice 是 SDK 预设「最近会话」（--continue）随运行计划返回的提示：接哪个对话是垫片的决定。
const sdkContinueNotice = "这次运行用 --continue，接着这个目录里 SDK 垫片认的最近一个 SDK 对话——它由垫片决定，可能不是这个工作流的（同一目录有多个 SDK 对话时，请改用「指定会话」）"

// forgetStaleSDKConversation 在 SDK 运行因为「找不到要续接的 SDK 会话」失败时，把这个工作流记着的、正好是它 --resume 的那个对话忘掉：
// 桥的状态目录被清掉、或工作目录换了，记着的对话就再也接不上，不忘掉的话「新会话 · 记下编号」的预设会一直拿它去续接、一直失败
// （这类错误属于「要你处理」，不会自动重试）。忘掉之后，下一次运行就按没有已知对话处理——记下编号的预设会新开一个。
// 只忘「记着的正好是它」的：预设里固定的编号是用户明确指定的，不动；别的运行已经学到新对话的也不动。自带 panic 保护——它是旁路。
func (g *guardService) forgetStaleSDKConversation(rec model.TerminalRun) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[terminal] 忘掉失效的 SDK 对话 panic：%v", r)
		}
	}()
	wf := strings.TrimSpace(rec.WorkflowID)
	if wf == "" || !sdkSessionNotFound(rec) {
		return
	}
	conv := convFromRunCommand(rec.Command)
	ctx := g.h.ctx
	if !g.h.store.ForgetSDKConversation(ctx, wf, conv) {
		return
	}
	meta, _ := json.Marshal(map[string]any{"mode": "sdk_conversation_forget", "run_id": rec.RunID, "conversation": conv})
	g.addWakeLine(ctx, wf, "system", launcherLearnActor,
		fmt.Sprintf("SDK 找不到对话 %s（可能换了工作目录，或桥的状态目录被清掉了）：已把它从这个工作流的 SDK 对话记忆里删掉。"+
			"「新会话 · 记下编号」的预设下一次运行会新开一个 SDK 对话；固定了对话编号的预设要换一个编号，或改成新会话", shortConv(conv)),
		string(meta), g.h.now())
}
