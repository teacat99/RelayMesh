package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/notify"
)

// 追踪块（#330 R1）在回执、收件箱与 task_board overview 里的表现：久未更新的进行中任务、待收口的父任务、在等用户的确认卡。

// trackLinesOf 取文本里所有以 track: 开头的行。
func trackLinesOf(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, asyncmode.TrackPrefix) {
			out = append(out, l)
		}
	}
	return out
}

// backdateAsk 把某张确认卡的创建时间往回拨 ago，用来造「等了很久的确认卡」。
func backdateAsk(t *testing.T, srv *Server, wf string, seq int, ago time.Duration) {
	t.Helper()
	err := srv.store.WithTx(context.Background(), func(tx *gorm.DB) error {
		return tx.Model(&model.ConfirmItem{}).Where("workflow_id = ? AND seq = ?", wf, seq).
			UpdateColumn("created_at", time.Now().Add(-ago)).Error
	})
	if err != nil {
		t.Fatalf("拨动确认卡创建时间失败: %v", err)
	}
}

// seedTrackingScene 造一个典型的异步会话场景：
//
//	#1 进行中，进展「做到第三步」，5 小时没更新；#2 进行中，刚更新；#3 评审（等用户）；
//	#4 父任务（进行中）只有一个还没开工的子任务 #5；Q1 是一张 L2 确认卡。
func seedTrackingScene(t *testing.T, srv *Server, wf string) {
	t.Helper()
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	seedGateTasks(t, srv, wf, "doing", "doing", "user_review")
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "create", "title": "父任务", "module": "核心/功能甲", "description": "测试用", "state": "doing"},
	}})
	out := gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "create", "title": "子任务甲", "module": "核心/功能甲", "description": "测试用", "state": "todo", "parent_task_id": 4},
	}})
	if !strings.Contains(out, `"created": 1`) {
		t.Fatalf("建子任务失败: %s", out)
	}
	gateCall(t, srv, "task_board", map[string]any{"action": "batch", "workflow_id": wf, "ops": []map[string]any{
		{"op": "update", "task_id": 1, "progress": "做到第三步"},
	}})
	backdateTask(t, srv, wf, 1, 5*time.Hour)
	if ref, _ := askOK(t, srv, map[string]any{"workflow_id": wf, "title": "批准热更生产吗？", "options": l2Options(), "risk": "L2"})["ref"].(string); ref != "Q1" {
		t.Fatalf("第一张卡应是 Q1: %s", ref)
	}
}

// 回执里的追踪行放在 auth: 之后、tasks: 之前；收件箱里放在最前面，并多带评审任务。
func TestTrackingLinesInReceiptAndInbox(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-track-lines"
	seedTrackingScene(t, srv, wf)

	notice := gateNotice(t, srv, wf)
	lines := trackLinesOf(notice)
	if len(lines) != 3 {
		t.Fatalf("回执应有 3 行追踪行（久未更新 / 待收口 / 在等用户）: %d\n%s", len(lines), notice)
	}
	for _, want := range []string{"进行中久未更新（超过 3 小时）", "#1 进行中 5 小时没更新", "〔现做到：做到第三步〕", "补一句进展"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("久未更新行缺少 %q: %s", want, lines[0])
		}
	}
	if strings.Contains(lines[0], "#2") || strings.Contains(lines[0], "#4") {
		t.Errorf("刚更新过的任务不该被点名: %s", lines[0])
	}
	if want := "父任务待收口：#4 只剩 1 个子任务 #5 没完成（0/1）"; !strings.Contains(lines[1], want) {
		t.Errorf("待收口行缺少 %q: %s", want, lines[1])
	}
	if want := "在等用户：确认卡 Q1（L2，已等 不到 1 分钟）"; !strings.Contains(lines[2], want) {
		t.Errorf("在等用户行缺少 %q: %s", want, lines[2])
	}
	if strings.Contains(lines[2], "评审任务") {
		t.Errorf("回执的 tasks: 行已经点名评审任务，追踪行不该重复: %s", lines[2])
	}
	iAuth, iTrack, iTasks := strings.Index(notice, "\nauth:"), strings.Index(notice, "\ntrack: "), strings.Index(notice, "\ntasks:")
	if iAuth < 0 || iTrack < iAuth || iTasks < iTrack {
		t.Fatalf("追踪行应在 auth: 之后、tasks: 之前（%d %d %d）:\n%s", iAuth, iTrack, iTasks, notice)
	}

	inbox := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	if !strings.HasPrefix(inbox, asyncmode.TrackPrefix+"进行中久未更新") {
		t.Fatalf("追踪块应在收件箱最前面:\n%s", inbox)
	}
	if got := trackLinesOf(inbox); len(got) != 3 || !strings.Contains(got[2], "评审任务 #3") {
		t.Fatalf("收件箱的「在等用户」应带评审任务 #3: %v", got)
	}
	if last, at := strings.LastIndex(inbox, asyncmode.TrackPrefix), strings.Index(inbox, "inbox: workflow_id="); at < last {
		t.Fatalf("追踪块应整体在 inbox: 正文之前（%d %d）:\n%s", last, at, inbox)
	}
}

// 同步会话与没配置过异步的工作流：回执、收件箱与概览里都没有追踪内容（INV-2）。
func TestTrackingSilentForSyncWorkflow(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-track-sync"
	seedRound(t, srv, wf)
	seedGateTasks(t, srv, wf, "doing")
	backdateTask(t, srv, wf, 1, 10*time.Hour)

	if got := srv.trackingLines(context.Background(), wf, time.Now(), false); got != nil {
		t.Fatalf("同步会话不该有追踪行: %v", got)
	}
	inbox := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	if strings.Contains(inbox, asyncmode.TrackPrefix) || !strings.HasPrefix(inbox, "inbox:") {
		t.Fatalf("同步会话的收件箱应与以前一致（以 inbox: 开头、没有 track:）:\n%s", inbox)
	}
	ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	for _, k := range []string{"stale_working", "orphan_parents", "pending_asks", "久未更新"} {
		if strings.Contains(ov, k) {
			t.Fatalf("同步会话的 overview 不该有 %q:\n%s", k, ov)
		}
	}
}

// 偏好：阈值能调、开关能整体关掉；关掉后回执、收件箱与概览都不再有追踪内容。
func TestTrackingThresholdAndSwitch(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-track-prefs"
	seedTrackingScene(t, srv, wf)
	setPrefs := func(f func(p *notify.Prefs)) {
		t.Helper()
		if _, err := srv.store.UpdateNotifyPrefs(context.Background(), func(cur notify.Prefs) (notify.Prefs, error) {
			f(&cur)
			return cur, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	joined := func() string { return strings.Join(trackLinesOf(gateNotice(t, srv, wf)), "\n") }

	// 阈值调到 6 小时：5 小时没更新的 #1 不再算久未更新，其余两行照旧。
	setPrefs(func(p *notify.Prefs) { p.TrackStaleMinutes = 360 })
	if got := joined(); strings.Contains(got, "久未更新") || !strings.Contains(got, "父任务待收口") || !strings.Contains(got, "在等用户") {
		t.Fatalf("阈值 6 小时时应只剩待收口与在等用户:\n%s", got)
	}
	// 阈值调到 30 分钟：文案里的门槛随之变化。
	setPrefs(func(p *notify.Prefs) { p.TrackStaleMinutes = 30 })
	if got := joined(); !strings.Contains(got, "进行中久未更新（超过 30 分钟）") || !strings.Contains(got, "#1 进行中 5 小时没更新") {
		t.Fatalf("阈值 30 分钟时门槛应写 30 分钟:\n%s", got)
	}

	// 关掉：三处都没有。
	setPrefs(func(p *notify.Prefs) { p.TrackOff = true })
	if got := joined(); got != "" {
		t.Fatalf("关掉追踪后回执不该有 track: 行:\n%s", got)
	}
	if inbox := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf}); strings.Contains(inbox, asyncmode.TrackPrefix) {
		t.Fatalf("关掉追踪后收件箱不该有 track: 行:\n%s", inbox)
	}
	ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	for _, k := range []string{"stale_working", "orphan_parents", "pending_asks"} {
		if strings.Contains(ov, k) {
			t.Fatalf("关掉追踪后 overview 不该有 %q:\n%s", k, ov)
		}
	}
}

// overview：结构化块 + warnings；确认卡等了一天以上再追加一条催办提醒。
func TestTrackingOverview(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-track-overview"
	seedTrackingScene(t, srv, wf)

	ov := gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	var doc struct {
		Stale struct {
			Total int `json:"total"`
			Tasks []struct {
				Ref, State, Progress string
			} `json:"tasks"`
		} `json:"stale_working"`
		Orphans struct {
			Total   int `json:"total"`
			Parents []struct {
				Ref, Kind, Children, Open string
			} `json:"parents"`
		} `json:"orphan_parents"`
		Asks struct {
			Total int `json:"total"`
			Asks  []struct {
				Ref, Risk string
			} `json:"asks"`
		} `json:"pending_asks"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(ov), &doc); err != nil {
		t.Fatalf("overview 不是 JSON: %v\n%s", err, ov)
	}
	if doc.Stale.Total != 1 || len(doc.Stale.Tasks) != 1 || doc.Stale.Tasks[0].Ref != "#1" || doc.Stale.Tasks[0].State != "doing" || doc.Stale.Tasks[0].Progress != "做到第三步" {
		t.Errorf("stale_working 不对: %+v", doc.Stale)
	}
	if doc.Orphans.Total != 1 || len(doc.Orphans.Parents) != 1 {
		t.Fatalf("orphan_parents 不对: %+v", doc.Orphans)
	}
	if p := doc.Orphans.Parents[0]; p.Ref != "#4" || p.Kind != asyncmode.OrphanLastOne || p.Children != "0/1" || p.Open != "#5" {
		t.Errorf("orphan_parents[0] 不对: %+v", p)
	}
	if doc.Asks.Total != 1 || len(doc.Asks.Asks) != 1 || doc.Asks.Asks[0].Ref != "Q1" || doc.Asks.Asks[0].Risk != "L2" {
		t.Errorf("pending_asks 不对: %+v", doc.Asks)
	}
	all := strings.Join(doc.Warnings, "\n")
	for _, want := range []string{"进行中久未更新（超过 3 小时）", "父任务待收口"} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings 缺少 %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "确认卡已等") {
		t.Errorf("确认卡刚发出，不该有催办警告:\n%s", all)
	}

	// 确认卡等了 30 小时：warnings 里追加催办，追踪行也提醒点名。
	backdateAsk(t, srv, wf, 1, 30*time.Hour)
	ov = gateCall(t, srv, "task_board", map[string]any{"action": "overview", "workflow_id": wf})
	if !strings.Contains(ov, "有确认卡已等 1 天 没答复") || !strings.Contains(ov, "async_ask withdraw") {
		t.Fatalf("等了一天以上的确认卡应有催办警告:\n%s", ov)
	}
	if got := strings.Join(trackLinesOf(gateNotice(t, srv, wf)), "\n"); !strings.Contains(got, "最久一张已等 1 天，下次汇报里点名催一下") {
		t.Fatalf("追踪行应提醒点名催办:\n%s", got)
	}
}

// 默认门槛在两处各定义一份（asyncmode 用于没读到偏好时的兜底，notify 是偏好的出厂默认），必须一致。
func TestTrackStaleDefaultsAgree(t *testing.T) {
	if got := notify.TrackStaleDefaultMinutes; time.Duration(got)*time.Minute != asyncmode.TrackStaleDefault {
		t.Fatalf("两处默认门槛不一致: notify %d 分钟 vs asyncmode %v", got, asyncmode.TrackStaleDefault)
	}
	if got := (notify.Prefs{}).TrackStaleAfter(); got != asyncmode.TrackStaleDefault {
		t.Fatalf("偏好零值的生效门槛应等于默认: %v", got)
	}
}
