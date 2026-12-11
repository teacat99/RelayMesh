package mcp

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 回复窗口在 #376 退役：initialize.instructions 是每个智能体每次连接都读的，任何一节（任务清单、收件箱、等待流程……）
// 都不能再把它当成现行功能引用——有一处漏改（评审那一条里的「不暂停回复窗口」）会让智能体去找一个不存在的东西。
// 这里按各种权限组合取完整指引，逐个退役词检查；e2e（wrapup-gate 第 0 步）对真实 Hub 再查一遍。
func TestInitializeInstructionsDoNotMentionRetiredReplyWindow(t *testing.T) {
	srv := setupTestMCPServer(t)
	ctx := context.Background()
	retired := []string{"回复窗口", "window: 行", "window:", "asyncWindowAddMinutes", "asyncWaitSliceMinutes", "reply-window"}
	for name, perms := range map[string]model.Permissions{
		"治理":      {Feedback: true},
		"治理 + 终端": {Feedback: true, Terminal: true},
		"只读会话":    {Sessions: true},
		"终端（原生）":  {Terminal: true},
		"全部":      {Feedback: true, Sessions: true, SystemInfo: true, Terminal: true, TerminalFiles: true},
	} {
		text := srv.InstructionsForPermissions(ctx, perms)
		for _, gone := range retired {
			if i := strings.Index(text, gone); i >= 0 {
				runes := []rune(text)
				at := utf8.RuneCountInString(text[:i])
				lo, hi := max(at-30, 0), min(at+40, len(runes))
				t.Errorf("%s 令牌的 initialize 指引里不该再有已退役的「%s」：…%s…", name, gone, string(runes[lo:hi]))
			}
		}
	}
}

// 等待用户回复的两种流程写进 initialize.instructions（#121 / #123）：
//   - 能发起 interactive_feedback 的令牌收到这一节，其余令牌（只读会话、终端）不收；
//   - 这一节里提到的回执标记必须真的出现在回执里：回执改了措辞，这里会失败，提醒同步改这一节，不让两边悄悄漂开。
func TestInitializeInstructionsDescribeWaitFlows(t *testing.T) {
	srv := setupTestMCPServer(t)
	ctx := context.Background()
	const heading = "13. 等待用户回复的两种流程"

	// 发放范围
	for name, perms := range map[string]model.Permissions{
		"治理":      {Feedback: true},
		"治理 + 终端": {Feedback: true, Terminal: true},
	} {
		if text := srv.InstructionsForPermissions(ctx, perms); !strings.Contains(text, heading) {
			t.Errorf("%s 令牌的指引应带「等待用户回复的两种流程」一节", name)
		}
	}
	for name, perms := range map[string]model.Permissions{
		"只读会话":    {Sessions: true},
		"系统信息":    {SystemInfo: true},
		"终端（原生）":  {Terminal: true},
		"终端（兼容）":  {Terminal: true, TerminalCompat: true},
		"终端文件":    {TerminalFiles: true},
		"终端 + 文件": {Terminal: true, TerminalFiles: true},
	} {
		if text := srv.InstructionsForPermissions(ctx, perms); strings.Contains(text, "等待用户回复的两种流程") {
			t.Errorf("%s 令牌不会发起 interactive_feedback，不该收到等待流程一节", name)
		}
	}
	// 追加在全局指引末尾：自定义过全局指引的部署也能收到，它排在任务清单与收件箱两节之后
	full := srv.InstructionsForPermissions(ctx, model.Permissions{Feedback: true})
	if !strings.HasSuffix(full, waitFlowsInstructionsSection) {
		t.Error("等待流程一节应追加在指引最末尾")
	}
	if n := utf8.RuneCountInString(waitFlowsInstructionsSection); n > 1100 {
		t.Errorf("这一节每次 initialize 都会下发，要保持精炼：%d 字，上限 1100", n)
	}

	section := waitFlowsInstructionsSection

	// 同步 1:1：等待回执与超时回执
	const syncWF = "wf-wait-flows-sync"
	waiting := srv.formatKeepaliveResult(ctx, &model.FeedbackSession{ID: "sess-wait-flows", WorkflowID: syncWF, PromptWaitMinutes: 1, MaxNoFeedbackChecks: 3})
	timedOut := srv.formatKeepaliveResult(ctx, &model.FeedbackSession{ID: "sess-wait-flows", WorkflowID: syncWF, PromptWaitMinutes: 1, NoFeedbackChecks: 3, MaxNoFeedbackChecks: 3})
	if strings.Contains(waiting, "mode:") {
		t.Fatalf("同步工作流的回执不该带 mode: 行：\n%s", waiting)
	}
	// 回执里的标记：这一节引用的（下面 sectionMarks）必须都在；「+1 分钟」是回执自己的说明（#373 起这一节不再复述它），也要继续在回执里
	sectionMarks := []string{"=== 等待回执 ===", "AwaitShell", "continue_feedback_session", "【收尾宽限】"}
	for _, mark := range append(append([]string{}, sectionMarks...), "+1 分钟") {
		if !strings.Contains(waiting, mark) {
			t.Errorf("同步等待回执里没有 %q（这一节还在引用它）：\n%s", mark, waiting)
		}
	}
	for _, mark := range sectionMarks {
		if !strings.Contains(section, mark) {
			t.Errorf("等待流程一节没有提到同步回执里的 %q", mark)
		}
	}
	// #373：同步那一条只留指针，不再复述回执里的细节（轮次细则、「+1 分钟」自动续挂）
	for _, gone := range []string{"+1 分钟", "清零继续干活", "自动继续挂着"} {
		if strings.Contains(syncBullet(t, section), gone) {
			t.Errorf("同步那一条应只留指针，不该再复述回执里的细节 %q", gone)
		}
	}
	if !strings.Contains(timedOut, "=== 反馈超时 ===") || !strings.Contains(section, "=== 反馈超时 ===") {
		t.Errorf("超时回执与这一节都应有 === 反馈超时 ===：\n%s", timedOut)
	}

	// 异步：发布回执带 mode: async / async: 契约 / wrapup: 行（#376 起 wrapup: 行取代了 window: 回复窗口行）
	const asyncWF = "wf-wait-flows-async"
	seedRound(t, srv, asyncWF)
	enableAsync(t, srv, asyncWF)
	notice := resultText(inboxCall(t, srv, asyncCred(), "interactive_feedback", map[string]any{
		"workflow_id": asyncWF, "summary": "进度", "title": "进度", "project_directory": asyncTestProject, "wait": false,
	}))
	for _, mark := range []string{"mode: async", "async:", "wrapup:", "wait:false", "inbox"} {
		if !strings.Contains(notice, mark) {
			t.Errorf("异步回执里没有 %q（这一节还在引用它）：\n%s", mark, notice)
		}
		if !strings.Contains(section, mark) {
			t.Errorf("等待流程一节没有提到异步回执里的 %q", mark)
		}
	}
	for _, mark := range []string{"暂缓", "评审", "本次放行", "stop hook"} {
		if !strings.Contains(section, mark) {
			t.Errorf("等待流程一节漏了异步规则 %q", mark)
		}
	}
	// #376：回复窗口已退役——回执与这一节都不再引用它，也不再让智能体为等回复而计时
	for _, gone := range []string{"window:", "回复窗口"} {
		if strings.Contains(notice, gone) || strings.Contains(section, gone) {
			t.Errorf("回复窗口已取消，不该再出现 %q：\n%s", gone, notice)
		}
	}
}
