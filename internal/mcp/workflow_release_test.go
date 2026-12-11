package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 工作流编号的懒释放（#322）在智能体这一侧：用一个编号汇报时，编号上原来只有已归档的会话——它们被整体移走，
// 这一轮是新会话，回执头里有 workflow_released 行；被别的东西指着时明确报错并写明办法。规则本身见 internal/store/workflow_release_test.go。

// archiveWorkflowRows 把一个工作流现有的所有轮次归档（等价于用户在网页上归档整条会话）。
func archiveWorkflowRows(t *testing.T, srv *Server, wf string) {
	t.Helper()
	if err := srv.store.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Update("status", "archived").Error; err != nil {
		t.Fatal(err)
	}
}

func rowsOf(t *testing.T, srv *Server, where string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := srv.store.DB().Model(&model.FeedbackSession{}).Where(where, args...).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReceiptNotesAReleasedWorkflow(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-release-report"
	seedRound(t, srv, wf)
	archiveWorkflowRows(t, srv, wf)

	text := resultText(inboxCall(t, srv, asyncCred(), "interactive_feedback", map[string]any{
		"workflow_id": wf, "summary": "用归档过的编号开新会话", "title": "新会话", "project_directory": asyncTestProject,
	}))
	line := headerLine(text, "workflow_released:")
	if line == "" {
		t.Fatalf("回执头应有 workflow_released 行：\n%s", text)
	}
	for _, want := range []string{`"` + wf + `"`, "1 轮", wf + ".arch-", "全新的会话", "按编号保存的内容照旧"} {
		if !strings.Contains(line, want) {
			t.Fatalf("workflow_released 行里应有 %q：%s", want, line)
		}
	}
	if n := rowsOf(t, srv, "workflow_id = ?", wf); n != 1 {
		t.Fatalf("编号上应只有新会话这一行: %d", n)
	}
	if n := rowsOf(t, srv, "workflow_id LIKE ? AND status = 'archived'", wf+".arch-%"); n != 1 {
		t.Fatalf("旧会话应整体在带后缀的编号下并仍是已归档: %d", n)
	}

	// 再汇报一次：编号上已经是活动的新会话，不会再释放，回执里也不再有这一行。
	again := resultText(inboxCall(t, srv, asyncCred(), "interactive_feedback", map[string]any{
		"workflow_id": wf, "summary": "接着汇报", "project_directory": asyncTestProject,
	}))
	if strings.Contains(again, "workflow_released:") {
		t.Fatalf("第二次汇报不该再有释放说明：\n%s", again)
	}
}

func TestNoticeNotesAReleasedWorkflow(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-release-notice"
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	archiveWorkflowRows(t, srv, wf)

	text := resultText(inboxCall(t, srv, asyncCred(), "interactive_feedback", map[string]any{
		"workflow_id": wf, "summary": "不阻塞的进度", "project_directory": asyncTestProject, "wait": false,
	}))
	if !strings.Contains(text, "已发布（不阻塞）") {
		t.Fatalf("异步对话生效时应发布成通知：\n%s", text)
	}
	if line := headerLine(text, "workflow_released:"); line == "" || !strings.Contains(line, wf+".arch-") {
		t.Fatalf("通知的回执头也应写明释放：\n%s", text)
	}
	if n := rowsOf(t, srv, "workflow_id = ? AND kind = ?", wf, model.FeedbackKindNotice); n != 1 {
		t.Fatalf("编号上应只有这条新通知: %d", n)
	}
}

func TestReleaseBlockedReportExplainsWhatToDo(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-release-blocked"
	seedRound(t, srv, wf)
	archiveWorkflowRows(t, srv, wf)
	now := time.Now()
	if err := srv.store.DB().Create(&model.ConfirmItem{WorkflowID: wf, Seq: 1, Kind: "ask", Title: "要不要？", OptionsJSON: "[]", Status: model.ConfirmStatusPending, CreatedBy: "agent", CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}

	res := inboxCall(t, srv, asyncCred(), "interactive_feedback", map[string]any{
		"workflow_id": wf, "summary": "被拦下的汇报", "project_directory": asyncTestProject,
	})
	text := resultText(res)
	if !res.IsError || !strings.Contains(text, "1 张待答复的确认卡") || !strings.Contains(text, "处理之后再试") {
		t.Fatalf("应报错并写明原因与办法（isError=%v）：\n%s", res.IsError, text)
	}
	if n := rowsOf(t, srv, "workflow_id = ?", wf); n != 1 {
		t.Fatalf("被拦下时旧会话应原样留在原编号上: %d", n)
	}
	if n := rowsOf(t, srv, "workflow_id LIKE ?", wf+".arch-%"); n != 0 {
		t.Fatalf("被拦下时不该有改名: %d", n)
	}
}

func TestReleasedNoteIsEmptyWithoutRelease(t *testing.T) {
	if got := releasedNote(nil); got != "" {
		t.Fatalf("没有释放时回执头里不该多出任何内容: %q", got)
	}
	got := releasedNote(&model.WorkflowRelease{WorkflowID: "a", MovedTo: "a.arch-20261105-043012", Rounds: 3})
	if !strings.HasPrefix(got, "workflow_released: ") || !strings.Contains(got, "3 轮") || strings.Contains(got, "\n") {
		t.Fatalf("说明应是单行、以 workflow_released: 开头并写明轮数: %q", got)
	}
}
