package terminal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentstate"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// SDK 引擎的对话记忆（#396，用户 #20712）：预设选了「新会话 · 记下编号」，运行却报
// 「找不到要续接的 SDK 会话」——Hub 把编辑器 / CLI 的 hook 汇报的对话当成「这个工作流的对话」交给了 SDK 去 --resume，
// 而 SDK 只认自己建的对话。修法是 SDK 引擎有自己的对话记忆（只记 SDK 运行学到的），不看 hook 汇报的对话。

// sdkConvOut 是 SDK 新开对话的运行输出：init 事件带着 SDK 给的对话编号（agent- 开头），随后一条成功的终局。
const sdkConvOut = "{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"agent-sdk-new-1\"}\n" +
	"{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"已接入，等待指示\",\"session_id\":\"agent-sdk-new-1\"}\n"

// sdkNotFoundErr 是垫片对「--resume 的对话找不到」打出的错误行（要你处理，错误码 not_found；见 sdkbridge/sdkerr.go）。
const sdkNotFoundErr = "ActionRequiredError: [not_found] 找不到要续接的 SDK 会话\n"

// sdkPreset 是 SDK 引擎的预设配置；extra 里的键盖过默认。
func sdkPreset(extra map[string]any) map[string]any {
	r := map[string]any{"workflow_id": launcherWF, "engine": "sdk", "posture": "force"}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

// ideSession 让 hook 汇报工作流里有一个已经结束（空闲）的编辑器对话 conv：它出现在智能体会话列表里。
func (f *execFixture) ideSession(t *testing.T, conv string) {
	t.Helper()
	at := time.Now().Add(-time.Hour)
	f.sessionEvent(t, launcherWF, conv, "h", "/work/app", "ide", agentstate.EvPrompt, at)
	f.sessionEvent(t, launcherWF, conv, "h", "/work/app", "ide", agentstate.EvStop, at.Add(time.Minute))
}

// liveSession 让 hook 汇报工作流里有一个正在工作的对话 conv（刚收到提示词、还没停）。
func (f *execFixture) liveSession(t *testing.T, conv string) {
	t.Helper()
	f.sessionEvent(t, launcherWF, conv, "h", "/work/app", "ide", agentstate.EvPrompt, time.Now().Add(-2*time.Second))
}

// rememberSDKConv 让工作流记着一个 SDK 对话（等价于 Hub 发起的 SDK 运行曾从 init 事件里学到它）。
func (f *execFixture) rememberSDKConv(t *testing.T, wf, conv string) {
	t.Helper()
	if !f.env.store.RecordSDKConversation(context.Background(), wf, conv, time.Now()) {
		t.Fatalf("记 SDK 对话失败：%s %s", wf, conv)
	}
}

// waitSDKMemory 等工作流记着的 SDK 对话变成 want（空串 = 没有）：运行监视与运行结束的处理都是异步的。
func (f *execFixture) waitSDKMemory(t *testing.T, wf, want string) {
	t.Helper()
	eventually(t, autoWait, "SDK 对话记忆变成「"+want+"」", func() bool {
		return f.env.store.SDKConversationOf(context.Background(), wf) == want
	})
}

// wantWakeError 断言 err 是给定错误码的拒绝，并返回它。
func wantWakeError(t *testing.T, err error, code string) *wakeError {
	t.Helper()
	var we *wakeError
	if !errors.As(err, &we) || we.Code != code {
		t.Fatalf("应被拒绝（%s）：%v", code, err)
	}
	return we
}

// 复现 #20712：工作流上有 hook 汇报的编辑器 / CLI 对话（chat-9 记在对话链路上，chat-ide-1 在会话列表里），
// SDK 预设「新会话 · 记下编号」第一次运行必须新开，不能 --resume 其中任何一个。
func TestSDKNewRememberNeverResumesAHookReportedConversation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *execFixture)
	}{
		{"hook 汇报的对话编号记在工作流的对话链路上", func(t *testing.T, f *execFixture) {}}, // launcherFixture 已经记了 chat-9
		{"hook 汇报的对话在智能体会话列表里", func(t *testing.T, f *execFixture) { f.ideSession(t, "chat-ide-1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, id := launcherFixture(t, sdkPreset(map[string]any{"source": "new", "after_new": "remember"}))
			tc.setup(t, f)
			f.completeReadable(sdkConvOut)

			plan, err := f.runLauncher(id)
			if err != nil {
				t.Fatal(err)
			}
			if !plan.NewConversation || plan.ConversationID != "" {
				t.Fatalf("第一次应新开 SDK 对话，不是续接 hook 汇报的对话：%+v", plan)
			}
			rec := f.dbRun(t, plan.RunID)
			if strings.Contains(rec.Command, "--resume") {
				t.Fatalf("新开对话的命令不该带 --resume：%s", rec.Command)
			}
			f.waitRunFinal(t, plan.RunID)
		})
	}
}

// 第一次新开之后：对话编号从输出里学到，记进 SDK 自己的记忆（不写 hook 的对话链路）；第二次接着它——不是 hook 汇报的 chat-9。
func TestSDKNewRememberLearnsItsOwnConversationAndResumesIt(t *testing.T) {
	f, id := launcherFixture(t, sdkPreset(map[string]any{"source": "new", "after_new": "remember"}))
	ctx := context.Background()
	f.completeReadable(sdkConvOut)

	first, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if !first.NewConversation {
		t.Fatalf("第一次应新开：%+v", first)
	}
	f.waitRunFinal(t, first.RunID)
	f.waitSDKMemory(t, launcherWF, "agent-sdk-new-1")
	f.waitChat(t, "聊天里有「新对话已建立」", func(x []string) bool { return chatHas(x, "新对话已建立", "agent-sd…") })
	// hook 汇报的对话链路不被改动：编辑器 / CLI 的预设与一键唤醒接着的仍是它们自己的对话。
	if got := f.env.store.AgentLinkOf(ctx, launcherWF).ConversationID; got != "chat-9" {
		t.Fatalf("SDK 学到的对话不该写进 hook 的对话链路：%q", got)
	}

	f.completeReadable(sdkConvOut)
	second, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if second.NewConversation || second.ConversationID != "agent-sdk-new-1" {
		t.Fatalf("第二次应接着 SDK 自己的对话，而不是 hook 汇报的 chat-9：%+v", second)
	}
	cmd := f.dbRun(t, second.RunID).Command
	if !strings.Contains(cmd, " --resume agent-sdk-new-1 ") || strings.Contains(cmd, "chat-9") {
		t.Fatalf("命令应带 SDK 自己的对话编号：%s", cmd)
	}
	f.waitRunFinal(t, second.RunID)
}

// 「指定会话」且没固定编号：只接着 SDK 自己记的对话；没有就拒绝，原因里说明 SDK 认不得编辑器 / CLI 的对话。
func TestSDKResumeWithoutPinnedConversationUsesOnlyTheSDKMemory(t *testing.T) {
	t.Run("没有 SDK 对话：拒绝，不去接 hook 汇报的对话", func(t *testing.T) {
		f, id := launcherFixture(t, sdkPreset(nil))
		f.ideSession(t, "chat-ide-1")
		f.completeWith(launcherResultOut)

		_, err := f.runLauncher(id)
		we := wantWakeError(t, err, "no_conversation")
		for _, part := range []string{"SDK", "固定", "新会话"} {
			if !strings.Contains(we.Message, part) {
				t.Errorf("拒绝原因里应写明 %q：%s", part, we.Message)
			}
		}
		time.Sleep(50 * time.Millisecond) // 给「万一提交了」的运行一点到达时间
		if n := f.sim.runCount(); n != 0 {
			t.Fatalf("被拒绝的运行不该到达主机：%d", n)
		}
	})
	t.Run("有 SDK 对话：接着它，不接 hook 汇报的", func(t *testing.T) {
		f, id := launcherFixture(t, sdkPreset(nil))
		f.ideSession(t, "chat-ide-1")
		f.rememberSDKConv(t, launcherWF, "agent-mem-1")
		f.completeWith(launcherResultOut)

		plan, err := f.runLauncher(id)
		if err != nil {
			t.Fatal(err)
		}
		if plan.ConversationID != "agent-mem-1" || plan.NewConversation {
			t.Fatalf("应接着 SDK 记着的对话：%+v", plan)
		}
		cmd := f.dbRun(t, plan.RunID).Command
		if !strings.Contains(cmd, " --resume agent-mem-1 ") || strings.Contains(cmd, "chat-9") || strings.Contains(cmd, "chat-ide-1") {
			t.Fatalf("命令不对：%s", cmd)
		}
		f.waitRunFinal(t, plan.RunID)
	})
}

// 预设里固定了对话编号就用它（用户明确指定的），盖过 SDK 记着的。
func TestSDKPinnedConversationBeatsTheMemory(t *testing.T) {
	f, id := launcherFixture(t, sdkPreset(map[string]any{"conversation_id": "agent-pin-1"}))
	f.rememberSDKConv(t, launcherWF, "agent-mem-1")
	f.completeWith(launcherResultOut)

	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if plan.ConversationID != "agent-pin-1" {
		t.Fatalf("应接着固定的编号：%+v", plan)
	}
	if cmd := f.dbRun(t, plan.RunID).Command; !strings.Contains(cmd, " --resume agent-pin-1 ") || strings.Contains(cmd, "agent-mem-1") {
		t.Fatalf("命令不对：%s", cmd)
	}
	f.waitRunFinal(t, plan.RunID)
}

// 升级之前 SDK 运行学到的对话只记在 hook 的对话链路上，没有 SDK 记忆：没有记忆时从工作流最近的 SDK 运行记录里找，
// 用户手上正在用的 SDK 对话不能因为升级就丢了。
func TestSDKMemoryFallsBackToTheWorkflowsSDKRunHistory(t *testing.T) {
	f, id := launcherFixture(t, sdkPreset(map[string]any{"source": "new", "after_new": "remember"}))
	ctx := context.Background()
	f.completeReadable(sdkConvOut)
	first, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	f.waitRunFinal(t, first.RunID)
	f.waitSDKMemory(t, launcherWF, "agent-sdk-new-1")

	// 模拟升级前：记忆不在，运行记录还在。
	if !f.env.store.ForgetSDKConversation(ctx, launcherWF, "agent-sdk-new-1") {
		t.Fatal("应能删掉记忆")
	}
	f.completeReadable(sdkConvOut)
	second, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if second.NewConversation || second.ConversationID != "agent-sdk-new-1" {
		t.Fatalf("没有记忆时应从运行记录里捡回 SDK 对话，而不是再新开或去接 chat-9：%+v", second)
	}
	f.waitRunFinal(t, second.RunID)
}

// 运行记录里别的引擎（CLI）的运行、别的工作流的运行，都不算 SDK 对话。
func TestSDKRunHistoryIgnoresCLIRunsAndOtherWorkflows(t *testing.T) {
	f, _ := launcherFixture(t, sdkPreset(map[string]any{"source": "new", "after_new": "remember"}))
	f.saveLauncher(t, "pcli", "CLI 续聊", map[string]any{"workflow_id": launcherWF, "posture": "force", "conversation_id": "chat-cli-1"})
	f.saveLauncher(t, "pother", "别的工作流", sdkPreset(map[string]any{"workflow_id": "wf-other", "conversation_id": "agent-other-1"}))
	f.completeReadable(sdkConvOut)
	for _, pid := range []string{"pcli", "pother"} {
		plan, err := f.runLauncher(pid)
		if err != nil {
			t.Fatalf("%s：%v", pid, err)
		}
		f.waitRunFinal(t, plan.RunID)
	}
	if got := f.env.hub.guardian.sdkRememberedConversation(context.Background(), launcherWF); got != "" {
		t.Fatalf("CLI 的运行与别的工作流的运行都不算这个工作流的 SDK 对话：%q", got)
	}
}

// 「找不到要续接的 SDK 会话」：记着的对话再也接不上（桥的状态被清掉、工作目录换了）。忘掉它，下一次新开；
// 运行记录里最新的 SDK 运行就是这次失败，不能再从更早的记录里捡回旧对话。
func TestSDKSessionNotFoundForgetsTheRememberedConversationAndTheNextRunStartsNew(t *testing.T) {
	f, id := launcherFixture(t, sdkPreset(map[string]any{"source": "new", "after_new": "remember"}))
	f.rememberSDKConv(t, launcherWF, "agent-gone-1")
	f.failWith(sdkNotFoundErr)
	first, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if first.NewConversation || first.ConversationID != "agent-gone-1" {
		t.Fatalf("记着 agent-gone-1 就该接着它：%+v", first)
	}
	if rec := f.waitRunFinal(t, first.RunID); rec.State != model.RunFailed {
		t.Fatalf("应失败：%s", rec.State)
	}
	f.waitSDKMemory(t, launcherWF, "")
	f.waitChat(t, "聊天里说明已忘掉失效的对话", func(x []string) bool {
		return chatHas(x, "SDK 找不到对话 agent-go…", "SDK 对话记忆里删掉")
	})

	f.completeReadable(sdkConvOut)
	second, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if !second.NewConversation || second.ConversationID != "" {
		t.Fatalf("忘掉之后「新会话 · 记下编号」应新开，不能再从记录里捡回失效的对话：%+v", second)
	}
	if cmd := f.dbRun(t, second.RunID).Command; strings.Contains(cmd, "--resume") {
		t.Fatalf("新开的命令不该带 --resume：%s", cmd)
	}
	f.waitRunFinal(t, second.RunID)
	f.waitSDKMemory(t, launcherWF, "agent-sdk-new-1") // 新开的对话被记下，之后就是接着它
}

// 只有「记着的正好是失败运行 --resume 的那个」且失败原因是 not_found 才忘：固定编号是用户指定的，别的失败原因不代表对话没了。
func TestSDKFailuresThatMustNotForgetTheRememberedConversation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		preset map[string]any
		stderr string
	}{
		{"固定了编号的预设找不到它的对话", sdkPreset(map[string]any{"conversation_id": "agent-pin-1"}), sdkNotFoundErr},
		{"别的失败原因（限流）", sdkPreset(nil), autoRetriableErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, id := launcherFixture(t, tc.preset)
			f.rememberSDKConv(t, launcherWF, "agent-mem-1")
			f.failWith(tc.stderr)
			plan, err := f.runLauncher(id)
			if err != nil {
				t.Fatal(err)
			}
			rec := f.waitRunFinal(t, plan.RunID)
			f.waitChat(t, "聊天里有结束行", func(x []string) bool { return chatHas(x, "已结束：失败") })
			time.Sleep(100 * time.Millisecond) // 结束行写完之后才处理「忘掉」：给它一点时间，再确认它没有动记忆
			if got := f.env.store.SDKConversationOf(context.Background(), launcherWF); got != "agent-mem-1" {
				t.Fatalf("记着的对话不该被忘掉：%q", got)
			}
			f.env.hub.guardian.forgetStaleSDKConversation(*rec) // 直接再调一次：同样不动
			if got := f.env.store.SDKConversationOf(context.Background(), launcherWF); got != "agent-mem-1" {
				t.Fatalf("记着的对话不该被忘掉（直接调用）：%q", got)
			}
			if chatHas(f.chatTexts(launcherWF), "SDK 对话记忆里删掉") {
				t.Fatalf("没忘掉就不该说忘掉了：%q", f.chatTexts(launcherWF))
			}
		})
	}
}

// 「最近会话」（--continue）：SDK 的状态保护只看它自己记着的对话，编辑器 / CLI 里有对话正在运行与它无关；CLI 引擎照旧。
func TestSDKContinueGuardOnlyWatchesTheRememberedSDKConversation(t *testing.T) {
	t.Run("CLI 引擎：已知对话在运行就拒绝（照旧）", func(t *testing.T) {
		f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "posture": "force", "source": "continue"})
		f.liveSession(t, "chat-ide-live")
		_, err := f.runLauncher(id)
		wantWakeError(t, err, "conversation_live")
	})
	t.Run("SDK 引擎：编辑器里的对话在运行，不挡 SDK 的最近会话", func(t *testing.T) {
		f, id := launcherFixture(t, sdkPreset(map[string]any{"source": "continue"}))
		f.liveSession(t, "chat-ide-live")
		f.completeWith(launcherResultOut)
		plan, err := f.runLauncher(id)
		if err != nil {
			t.Fatalf("编辑器的对话在运行不该挡住 SDK：%v", err)
		}
		if !plan.Continue {
			t.Fatalf("应是最近会话：%+v", plan)
		}
		if cmd := f.dbRun(t, plan.RunID).Command; !strings.Contains(cmd, " --continue ") {
			t.Fatalf("命令应带 --continue：%s", cmd)
		}
		f.waitRunFinal(t, plan.RunID)
	})
	t.Run("SDK 引擎：记着的 SDK 对话正在运行才拒绝", func(t *testing.T) {
		f, id := launcherFixture(t, sdkPreset(map[string]any{"source": "continue"}))
		f.rememberSDKConv(t, launcherWF, "agent-live-1")
		f.liveSession(t, "agent-live-1")
		_, err := f.runLauncher(id)
		wantWakeError(t, err, "conversation_live")
	})
}
