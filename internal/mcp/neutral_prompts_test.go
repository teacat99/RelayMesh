package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #373：异步智能体读到的提示词里没有只属于同步 1:1 的话。两处要守住——
//  1. initialize 指引（治理令牌收到的全文）：同步专属的回执标记只出现在第 13 条那一条「同步 1:1（回执头没有 mode: async）」里，
//     其余各条（第 1~12 条）都与对话模式无关；
//  2. 异步回执（回执头 + async: 契约 + auth: 行）：没有同步回执的标记，也没有阶段提示词。
//
// 同步回执本身一字不改，由 testdata/sync_receipts.golden 逐字节固定（TestSyncReceiptsGolden）。

// syncBulletPrefix 是第 13 条里同步那一条的开头。
const syncBulletPrefix = "   - 同步 1:1（回执头没有 mode: async）："

// syncReceiptMarkers 是同步回执才会出现的标记（AwaitShell 不算：「等待只能用计时器」两种模式都适用）。
var syncReceiptMarkers = []string{
	"=== 等待回执 ===", "=== 用户反馈 ===", "=== 反馈超时 ===", "phase_prompt",
	"continue_feedback_session", "【收尾宽限】", "同步 1:1 里若提完问题",
}

// syncBullet 取出第 13 条里同步那一条（整行）。
func syncBullet(t *testing.T, section string) string {
	t.Helper()
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, syncBulletPrefix) {
			return line
		}
	}
	t.Fatalf("第 13 条里找不到同步那一条（以 %q 开头）", syncBulletPrefix)
	return ""
}

func TestInstructionsKeepSyncMarkersInOneGatedBullet(t *testing.T) {
	srv := setupTestMCPServer(t)
	ctx := context.Background()

	for name, perms := range map[string]model.Permissions{
		"治理":      {Feedback: true},
		"治理 + 终端": {Feedback: true, Terminal: true},
	} {
		full := srv.InstructionsForPermissions(ctx, perms)
		gated := 0
		for _, line := range strings.Split(full, "\n") {
			for _, mark := range syncReceiptMarkers {
				if !strings.Contains(line, mark) {
					continue
				}
				if !strings.HasPrefix(line, syncBulletPrefix) {
					t.Errorf("%s 令牌的指引里，同步回执的标记 %q 只能出现在第 13 条同步那一条里，实际在：%s", name, mark, line)
				} else {
					gated++
				}
			}
		}
		if gated == 0 {
			t.Errorf("%s 令牌的指引里应有第 13 条的同步指针（它是同步智能体读到等待回执标记的唯一地方）", name)
		}
		// 第 3、4 条的同步半边按回执头分流，且都点明了「看回执」
		for _, must := range []string{"对话分两种模式，以回执头为准", "进入开发的批准方式随对话模式而定，以回执头为准"} {
			if !strings.Contains(full, must) {
				t.Errorf("%s 令牌的指引缺少分流句 %q", name, must)
			}
		}
	}

	// 同步那一条是指针：保留标记词、计时器与 continue_feedback_session，不复述回执里的细节
	bullet := syncBullet(t, waitFlowsInstructionsSection)
	for _, must := range []string{"=== 等待回执 ===", "AwaitShell", "continue_feedback_session", "【收尾宽限】", "=== 用户反馈 ===", "=== 反馈超时 ===", "以回执为准"} {
		if !strings.Contains(bullet, must) {
			t.Errorf("第 13 条同步那一条缺少 %q", must)
		}
	}
}

func TestAsyncReceiptHasNoSyncOnlyVocabulary(t *testing.T) {
	srv := setupTestMCPServer(t)
	const asyncWF = "wf-neutral-prompts-async"
	seedRound(t, srv, asyncWF)
	enableAsync(t, srv, asyncWF)

	notice := resultText(inboxCall(t, srv, asyncCred(), "interactive_feedback", map[string]any{
		"workflow_id": asyncWF, "summary": "进度", "title": "进度", "project_directory": asyncTestProject, "wait": false,
	}))
	if !strings.Contains(notice, "mode: async") || !strings.Contains(notice, "async:") || !strings.Contains(notice, "auth:") {
		t.Fatalf("测试前提：应是异步生效的回执：\n%s", notice)
	}
	for _, mark := range syncReceiptMarkers {
		if strings.Contains(notice, mark) {
			t.Errorf("异步回执里不该出现同步专属的 %q：\n%s", mark, notice)
		}
	}
	// 连接指引第 4 条的异步半条说「回执头的 current_phase 只是进度标签」：回执头里确实还带着这一行
	if !strings.Contains(notice, "current_phase:") {
		t.Errorf("异步回执头仍应带 current_phase（第 4 条的异步半条引用它）：\n%s", notice)
	}
}

// #386：每条回执的 active_skills: 行是内置 agent-modes 规范的摘要。它以前写着「online 值守 / away 安全兜底 / autopilot 外部编排」，
// 异步回执里也照读不误，而这三种模式在异步里没有对应物；现在先说适用范围，异步对话以回执头里的异步契约、授权与常驻规则为准。
// 同步回执除这一行之外一字不改（TestSyncReceiptsGolden 逐字节固定）。
// 第一版摘要里写了 async: / auth: / resident: 这样的标记词，被 TestResidentSilentWhenNotConfigured 抓到——见下面的标记词守卫。
func TestAsyncReceiptDoesNotAdvertiseScenarioModes(t *testing.T) {
	srv := setupTestMCPServer(t)
	const asyncWF = "wf-scenario-modes-async"
	seedRound(t, srv, asyncWF)
	enableAsync(t, srv, asyncWF)

	notice := resultText(inboxCall(t, srv, asyncCred(), "interactive_feedback", map[string]any{
		"workflow_id": asyncWF, "summary": "进度", "title": "进度", "project_directory": asyncTestProject, "wait": false,
	}))
	if !strings.Contains(notice, "mode: async") {
		t.Fatalf("测试前提：应是异步生效的回执：\n%s", notice)
	}
	var line string
	for _, l := range strings.Split(notice, "\n") {
		if strings.HasPrefix(l, "active_skills:") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("回执里应有 active_skills: 行（内置 agent-modes 规范是启用的）：\n%s", notice)
	}
	if !strings.Contains(line, store.DefaultAgentModesSummary) {
		t.Errorf("active_skills: 行应带当前的 agent-modes 摘要，实际：%s", line)
	}
	for _, gone := range []string{"online", "away", "autopilot", "值守", "兜底"} {
		if strings.Contains(line, gone) {
			t.Errorf("异步回执的 active_skills: 行不该再宣传对异步没有意义的场景模式 %q：%s", gone, line)
		}
	}
	for _, must := range []string{"只用于同步 1:1 与外部编排", "异步对话以回执头里的异步契约、授权与常驻规则为准"} {
		if !strings.Contains(line, must) {
			t.Errorf("active_skills: 行缺少 %q：%s", must, line)
		}
	}
	// 摘要进每一条回执，所以不能带「带冒号的回执头标记词」：否则「回执里有没有 resident: / wrapup: / next: 行」
	// 这类子串判断会被它冒充。除了行首自己的 active_skills: 之外，这一行里不该再有任何标记词。
	body := strings.TrimPrefix(line, "active_skills:")
	for _, marker := range []string{"mode:", "async:", "auth:", "resident:", "wrapup:", "window:", "next:", "inbox:", "track:"} {
		if strings.Contains(body, marker) {
			t.Errorf("active_skills: 行里不该出现回执头标记词 %q：%s", marker, line)
		}
	}
}

// set_phase 的工具说明与第 4 条的异步半条互相呼应：异步下回执带 auth: 而不是 phase_prompt，也无需切换阶段。
// 其余工具说明里涉及等待 / 收尾的句子本来就是「同步 1:1 时……」的条件句，不在这里重复固定。
func TestSetPhaseToolDescriptionNotesAsyncReceipt(t *testing.T) {
	srv := setupTestMCPServer(t)
	cred := newTerminalCredential(t, srv, "neutral-relay", model.Permissions{Feedback: true, Sessions: true})
	desc, _ := toolNames(t, srv, cred.Token)["workflow_context"]["description"].(string)
	for _, want := range []string{
		`"set_phase"`,
		"in an async conversation the receipt carries the auth: line instead of phase_prompt, and no phase switching is needed",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("workflow_context 的工具说明缺少 %q（#373：set_phase 在异步下的行为）", want)
		}
	}
}
