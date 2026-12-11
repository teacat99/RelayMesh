package mcp

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #356：提示词校准的三个方向：
//  1. 要用户拍板的决策走确认卡（async_ask），主动、及时，不夹在汇报里顺带问；
//  2. 还有待办 / 进行中 / 验证中的任务时不提前结束会话；
//  3. 新的大需求立刻建任务入队（用户定顺序），问一句、查个现状这类小需求当场答复。
//
// 方向落在两类地方：initialize 指引（可编辑的第 3 条 + 追加的第 10 / 11 / 13 条，自定义过指引的部署同样收得到追加章节）
// 与工具说明（每次调用工具都会读到，比长上下文里的指引更不容易被冲淡）。这里把每个方向的关键句钉住：
// 谁改措辞时把要点改丢了，这里会失败，提醒同步调整，而不是悄悄漂开。
func TestInitializeInstructionsCarryPromptCalibration(t *testing.T) {
	srv := setupTestMCPServer(t)
	ctx := context.Background()
	full := srv.InstructionsForPermissions(ctx, model.Permissions{Feedback: true})

	// 第 3 条在可编辑的默认指引里（存量设置靠迁移换成新写法，见 internal/store/communication_section_test.go）
	def := store.DefaultServerInstructions
	for _, mark := range []string{
		"走确认卡（async_ask）", "更不要自己替用户拍板", "不要发完卡就结束会话", "马上用 interactive_feedback 答复信息", "不要提前结束会话",
	} {
		if !strings.Contains(def, mark) {
			t.Errorf("默认指引的第 3 条缺少要点 %q", mark)
		}
	}
	if !strings.HasPrefix(full, def[:200]) {
		t.Error("没有自定义过指引的部署，下发的指引应以默认指引开头")
	}
	if strings.Contains(full, "提问请示、歧义澄清、阶段汇报与任务最终总结，必须统一通过") {
		t.Error("指引里不该再把提问请示、歧义澄清一律交给 interactive_feedback")
	}

	// 追加章节（自定义过指引的部署同样收得到）
	for _, c := range []struct {
		name    string
		section string
		marks   []string
		maxRune int
	}{
		{"第 10 条 任务清单", taskBoardInstructionsSection, []string{
			"新事项先分流", "任务号与排位", "不建任务、不打断手头的工作",
			"队列顺序由用户定", "due_at / not_before / blocked_by", "不要擅自插队或跳过",
			"有未完成任务不提前收尾", "不要拿评审 / 暂缓来凑收尾",
		}, 2700},
		{"第 11 条 收件箱", inboxInstructionsSection, []string{"读完先分大小再动手", "答复信息", "待办队列", "任务号与排位"}, 800},
		{"第 13 条 等待流程", waitFlowsInstructionsSection, []string{"就不是收尾的时候", "待办 / 进行中 / 验证中", "先发确认卡再把等用户拍板的任务置「评审」"}, 1100},
	} {
		for _, mark := range c.marks {
			if !strings.Contains(c.section, mark) {
				t.Errorf("%s 缺少要点 %q", c.name, mark)
			}
		}
		if n := utf8.RuneCountInString(c.section); n > c.maxRune {
			t.Errorf("%s 每次 initialize 都会下发，要保持精炼：%d 字，上限 %d", c.name, n, c.maxRune)
		}
		if !strings.Contains(full, c.section) {
			t.Errorf("%s 应出现在治理令牌的指引里", c.name)
		}
	}
}

// 工具说明里的三个方向：interactive_feedback 只管汇报（决策走卡、有未完成任务不收尾），async_ask 是决策的通道，
// task_board 讲新需求分流与「顺序听用户」。
func TestToolDescriptionsCarryPromptCalibration(t *testing.T) {
	tools := GetToolDefinitionsForPermissions(model.Permissions{Feedback: true, Sessions: true})
	desc := func(name string) string {
		t.Helper()
		for _, td := range tools {
			if td.Name == name {
				return td.Description
			}
		}
		t.Fatalf("没有工具 %s", name)
		return ""
	}

	fb := desc("interactive_feedback")
	for _, mark := range []string{
		"REPORTS", "async_ask confirmation cards", "never decide for the user",
		"todo / doing / review", "wait:false", "Do NOT end the session while a task",
		"nothing else left to do, ask here and wait per the receipt",
	} {
		if !strings.Contains(fb, mark) {
			t.Errorf("interactive_feedback 的工具说明缺少 %q", mark)
		}
	}
	for _, gone := range []string{"Route all questions through summary", "At ambiguity or major decisions", "explicit questions for the user"} {
		if strings.Contains(fb, gone) {
			t.Errorf("interactive_feedback 的工具说明不该再有旧说法 %q", gone)
		}
	}

	ask := desc("async_ask")
	for _, mark := range []string{"The channel for DECISIONS", "proactively", "never decide for the user", "kind=plan card before any large change", "mark your recommendation"} {
		if !strings.Contains(ask, mark) {
			t.Errorf("async_ask 的工具说明缺少 %q", mark)
		}
	}

	board := desc("task_board")
	for _, mark := range []string{"Intake and queue", "answered at once", "is the USER's call", "due_at / not_before / blocked_by", "never use user_review or shelved just to make wrap-up possible"} {
		if !strings.Contains(board, mark) {
			t.Errorf("task_board 的工具说明缺少 %q", mark)
		}
	}
}
