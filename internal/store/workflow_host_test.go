package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 工作流级主机覆盖（#299）：用户在网页上为某个工作流固定主机，优先于凭据绑定 / 全局设置 / 环境变量 / 继承；
// 设置时把名下已有的行一并改过去；清除只是回到自动；它和凭据改主机名的级联、回收站、删除各条路径的交互。

// hostsOfWorkflow 返回一个工作流在会话与排队追加两张表里出现过的不同主机。
func hostsOfWorkflow(t *testing.T, st *Store, wf string) []string {
	t.Helper()
	b, err := st.WorkflowBindingOf(context.Background(), wf)
	if err != nil {
		t.Fatalf("读取 %s 的绑定: %v", wf, err)
	}
	return b.Hosts
}

// sessionStamps 记下一个工作流每一行会话的 updated_at。
func sessionStamps(t *testing.T, st *Store, wf string) map[string]time.Time {
	t.Helper()
	var rows []model.FeedbackSession
	if err := st.db.Where("workflow_id = ?", wf).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	out := make(map[string]time.Time, len(rows))
	for _, r := range rows {
		out[r.ID] = r.UpdatedAt
	}
	return out
}

func mustSetHost(t *testing.T, st *Store, wf, host string) *WorkflowHostResult {
	t.Helper()
	res, err := st.SetWorkflowHost(context.Background(), WorkflowHostRequest{WorkflowID: wf, HostName: host}, true)
	if err != nil {
		t.Fatalf("设置 %s 的主机为 %q: %v", wf, host, err)
	}
	return res
}

func TestWorkflowHostOverride_BeatsEverySourceOnEveryPath(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	if err := st.SaveSettings(ctx, map[string]any{"hostName": "global-box"}); err != nil {
		t.Fatal(err)
	}
	seedRebindWorkflow(t, st, "wf-ov", "/work/ov", "cred-box", 2, false, 1)
	seedRebindWorkflow(t, st, "wf-plain", "/work/plain", "cred-box", 1, false, 0)
	mustSetHost(t, st, "wf-ov", "tkydev")

	// 汇报路径：凭据、环境变量都说别的主机，也以用户固定的为准。
	rep, err := st.CreateFeedbackSession(ctx, CreateSessionInput{
		SessionID: "wf-ov-next", WorkflowID: "wf-ov", ProjectDirectory: "/work/ov",
		CredentialHostName: "cred-box", EnvHostName: "env-box", Summary: "下一轮",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.HostName != "tkydev" {
		t.Errorf("汇报路径：固定的主机应排在凭据绑定之前，得到 %q", rep.HostName)
	}

	// 进度通知路径（与汇报共用同一条优先级链，但是另一份代码）。
	nt, err := st.CreateNoticeSession(ctx, CreateSessionInput{
		SessionID: "wf-ov-notice", WorkflowID: "wf-ov", ProjectDirectory: "/work/ov",
		CredentialHostName: "cred-box", EnvHostName: "env-box", Summary: "进度",
	})
	if err != nil {
		t.Fatal(err)
	}
	if nt.HostName != "tkydev" {
		t.Errorf("通知路径：固定的主机应排在凭据绑定之前，得到 %q", nt.HostName)
	}

	// 追加路径：调用方带的主机不算数。
	q, err := st.QueueWorkflowFeedback(ctx, QueueFeedbackInput{WorkflowID: "wf-ov", HostName: "cred-box", ResponseText: "追加"})
	if err != nil {
		t.Fatal(err)
	}
	if q.HostName != "tkydev" {
		t.Errorf("追加路径：应带固定的主机，得到 %q", q.HostName)
	}

	// 没有被固定的工作流完全不受影响：凭据绑定仍排在全局设置之前。
	plain, err := st.CreateNoticeSession(ctx, CreateSessionInput{
		SessionID: "wf-plain-notice", WorkflowID: "wf-plain", ProjectDirectory: "/work/plain",
		CredentialHostName: "cred-box", Summary: "进度",
	})
	if err != nil {
		t.Fatal(err)
	}
	if plain.HostName != "cred-box" {
		t.Errorf("没有固定主机的工作流应照旧用凭据主机，得到 %q", plain.HostName)
	}

	if got := hostsOfWorkflow(t, st, "wf-ov"); !reflect.DeepEqual(got, []string{"tkydev"}) {
		t.Errorf("固定之后整个工作流只应剩一个主机: %v", got)
	}
	if got := hostsOfWorkflow(t, st, "wf-plain"); !reflect.DeepEqual(got, []string{"cred-box"}) {
		t.Errorf("别的工作流不应被改动: %v", got)
	}
}

func TestSetWorkflowHost_PreviewThenApply(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	seedRebindWorkflow(t, st, "wf-prev", "/work/prev", "old-box", 2, true, 2)
	stamps := sessionStamps(t, st, "wf-prev")

	pre, err := st.SetWorkflowHost(ctx, WorkflowHostRequest{WorkflowID: "wf-prev", HostName: "  new-box "}, false)
	if err != nil {
		t.Fatal(err)
	}
	if pre.Op != WorkflowHostOpSet || pre.ToHost != "new-box" || pre.FromHost != "old-box" || pre.FromOverride != "" {
		t.Errorf("预览的基本画像不对: %+v", pre)
	}
	if pre.SessionsToMove != 3 || pre.QueuedToMove != 2 || pre.Pending != 1 {
		t.Errorf("预览的行数应是 会话 3 / 追加 2 / 等待 1: %+v", pre)
	}
	if pre.Applied || pre.Noop {
		t.Errorf("预览不应已执行、也不是空操作: %+v", pre)
	}
	if got := hostsOfWorkflow(t, st, "wf-prev"); !reflect.DeepEqual(got, []string{"old-box"}) {
		t.Fatalf("预览不应写任何数据: %v", got)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, "wf-prev"); ov != "" {
		t.Fatalf("预览不应写覆盖: %q", ov)
	}

	res := mustSetHost(t, st, "wf-prev", "new-box")
	if !res.Applied || res.SessionsToMove != 3 || res.QueuedToMove != 2 {
		t.Errorf("执行结果不对: %+v", res)
	}
	if got := hostsOfWorkflow(t, st, "wf-prev"); !reflect.DeepEqual(got, []string{"new-box"}) {
		t.Errorf("执行后所有行都应是新主机: %v", got)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, "wf-prev"); ov != "new-box" {
		t.Errorf("覆盖应写成 new-box: %q", ov)
	}
	if after := sessionStamps(t, st, "wf-prev"); !reflect.DeepEqual(after, stamps) {
		t.Errorf("改主机不应改动 updated_at（否则工作流会看起来刚刚活跃过）:\n前 %v\n后 %v", stamps, after)
	}
	b, err := st.WorkflowBindingOf(ctx, "wf-prev")
	if err != nil {
		t.Fatal(err)
	}
	if b.Sessions != 3 || b.Queued != 2 || b.Pending != 1 {
		t.Errorf("行数不应变化: %+v", b)
	}

	again := mustSetHost(t, st, "wf-prev", "new-box")
	if !again.Noop || again.Applied {
		t.Errorf("同样的覆盖再设一次应是空操作: %+v", again)
	}
}

func TestSetWorkflowHost_NormalizesAndValidates(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	seedRebindWorkflow(t, st, "wf-val", "/work/val", "old-box", 1, false, 0)

	for _, apply := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			req  WorkflowHostRequest
			kind ErrorKind
		}{
			{"空工作流编号", WorkflowHostRequest{WorkflowID: "  ", HostName: "x"}, ErrInvalidInput},
			{"不存在的工作流", WorkflowHostRequest{WorkflowID: "wf-ghost", HostName: "x"}, ErrNotFound},
			{"主机名过长", WorkflowHostRequest{WorkflowID: "wf-val", HostName: strings.Repeat("h", WebWorkflowHostNameMaxRunes+1)}, ErrInvalidInput},
		} {
			if _, err := st.SetWorkflowHost(ctx, tc.req, apply); appErrKind(err) != tc.kind {
				t.Errorf("%s（apply=%v）：期望 %v，得到 %v", tc.name, apply, tc.kind, err)
			}
		}
	}
	if got := hostsOfWorkflow(t, st, "wf-val"); !reflect.DeepEqual(got, []string{"old-box"}) {
		t.Fatalf("被拒绝的请求不应改动任何行: %v", got)
	}

	// 多行折成一行（与新建会话时填的主机同一套规整）。
	res := mustSetHost(t, st, "wf-val", "dev\nbox")
	if res.ToHost != "dev box" {
		t.Errorf("主机名应折成单行: %q", res.ToHost)
	}
	if got := hostsOfWorkflow(t, st, "wf-val"); !reflect.DeepEqual(got, []string{"dev box"}) {
		t.Errorf("折行后的主机应写进所有行: %v", got)
	}
}

func TestSetWorkflowHost_ClearGoesBackToAutomatic(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	seedRebindWorkflow(t, st, "wf-clr", "/work/clr", "cred-box", 1, false, 1)

	if res := mustSetHost(t, st, "wf-clr", ""); !res.Noop || res.Applied || res.Op != WorkflowHostOpClear {
		t.Errorf("清除一个本来就没有的覆盖应是空操作: %+v", res)
	}

	mustSetHost(t, st, "wf-clr", "tkydev")
	pre, err := st.SetWorkflowHost(ctx, WorkflowHostRequest{WorkflowID: "wf-clr"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if pre.Op != WorkflowHostOpClear || pre.FromOverride != "tkydev" || pre.Noop || pre.ProjectAfterKnown {
		t.Errorf("清除的预览不对（改后归属取决于下一轮，算不出来）: %+v", pre)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, "wf-clr"); ov != "tkydev" {
		t.Fatalf("预览不应清除: %q", ov)
	}

	res := mustSetHost(t, st, "wf-clr", "")
	if !res.Applied || res.Op != WorkflowHostOpClear {
		t.Errorf("清除应已执行: %+v", res)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, "wf-clr"); ov != "" {
		t.Errorf("覆盖应已删除: %q", ov)
	}
	if got := hostsOfWorkflow(t, st, "wf-clr"); !reflect.DeepEqual(got, []string{"tkydev"}) {
		t.Errorf("清除不改已有的行（保持当前标签）: %v", got)
	}

	// 下一轮起按原来的链重新算：凭据绑定的主机回来了。
	nt, err := st.CreateNoticeSession(ctx, CreateSessionInput{
		SessionID: "wf-clr-next", WorkflowID: "wf-clr", ProjectDirectory: "/work/clr",
		CredentialHostName: "cred-box", Summary: "清除后的第一轮",
	})
	if err != nil {
		t.Fatal(err)
	}
	if nt.HostName != "cred-box" {
		t.Errorf("清除之后应回到凭据绑定的主机，得到 %q", nt.HostName)
	}
}

func TestSetWorkflowHost_ShowsProjectMembershipBeforeAndAfter(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	p, err := st.CreateProject(ctx, ProjectInput{Name: "项目甲", Slug: "proj-a"})
	if err != nil {
		t.Fatal(err)
	}
	// 项目登记的是（tkydev，/work/pj）；工作流现在挂着另一个主机标签，所以对不上、不在项目里。
	if _, err := st.AddProjectDir(ctx, p.ID, "tkydev", "/work/pj", ""); err != nil {
		t.Fatal(err)
	}
	seedRebindWorkflow(t, st, "wf-pj", "/work/pj", "relaymesh-prod", 1, false, 0)
	if got, err := st.ProjectOfWorkflow(ctx, "wf-pj"); err != nil || got != nil {
		t.Fatalf("前提：主机对不上时工作流不属于项目: %+v %v", got, err)
	}

	pre, err := st.SetWorkflowHost(ctx, WorkflowHostRequest{WorkflowID: "wf-pj", HostName: "tkydev"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if pre.ProjectDir != "/work/pj" || pre.ProjectBefore != nil || !pre.ProjectAfterKnown || pre.ProjectAfter == nil || pre.ProjectAfter.ID != p.ID || pre.ProjectAfter.Name != "项目甲" {
		t.Errorf("预览应写明「改后会加入项目甲」: %+v", pre)
	}
	mustSetHost(t, st, "wf-pj", "tkydev")
	if got, err := st.ProjectOfWorkflow(ctx, "wf-pj"); err != nil || got == nil || got.ID != p.ID {
		t.Fatalf("改完主机后工作流应属于项目甲: %+v %v", got, err)
	}

	// 反方向：换成一个项目没登记的主机，会移出项目。
	out, err := st.SetWorkflowHost(ctx, WorkflowHostRequest{WorkflowID: "wf-pj", HostName: "other-box"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if out.ProjectBefore == nil || out.ProjectBefore.ID != p.ID || out.ProjectAfter != nil || !out.ProjectAfterKnown {
		t.Errorf("预览应写明「改后会移出项目甲」: %+v", out)
	}

	// 没有项目目录的工作流谈不上项目归属：不给前后对比。
	if _, err := st.CreateNoticeSession(ctx, CreateSessionInput{SessionID: "wf-nodir-s", WorkflowID: "wf-nodir", CredentialHostName: "a-box", Summary: "无目录"}); err != nil {
		t.Fatal(err)
	}
	nd, err := st.SetWorkflowHost(ctx, WorkflowHostRequest{WorkflowID: "wf-nodir", HostName: "tkydev"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if nd.ProjectDir != "" || nd.ProjectBefore != nil || nd.ProjectAfter != nil || nd.ProjectAfterKnown {
		t.Errorf("没有目录时不应给项目前后对比: %+v", nd)
	}
}

func TestCreateWebWorkflow_TypedHostBecomesTheOverride(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	res, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "固定主机", WorkflowID: "wf-typed", HostName: " tkydev ", EnvHostName: "env-host"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Session.HostName != "tkydev" {
		t.Fatalf("占位会话应带用户填的主机: %q", res.Session.HostName)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, "wf-typed"); ov != "tkydev" {
		t.Fatalf("用户填的主机应同时固定为覆盖: %q", ov)
	}
	// 智能体接入后用凭据绑定的另一个主机汇报：以用户填的为准（修的就是这个缺口）。
	rep, err := st.CreateFeedbackSession(ctx, CreateSessionInput{
		SessionID: "s-typed-1", WorkflowID: "wf-typed", ProjectDirectory: "/work/typed",
		CredentialHostName: "cred-box", Summary: "第一次汇报",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.HostName != "tkydev" {
		t.Errorf("智能体第一次汇报应沿用用户填的主机，得到 %q", rep.HostName)
	}

	// 留空：不写覆盖，沿用原来的链。
	blank, err := st.CreateWebWorkflow(ctx, CreateWebWorkflowInput{Title: "不填主机", WorkflowID: "wf-blank", EnvHostName: "env-host"})
	if err != nil {
		t.Fatal(err)
	}
	if blank.Session.HostName != "env-host" {
		t.Errorf("留空时占位会话落环境主机: %q", blank.Session.HostName)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, "wf-blank"); ov != "" {
		t.Errorf("留空不应写覆盖: %q", ov)
	}
	rep2, err := st.CreateFeedbackSession(ctx, CreateSessionInput{
		SessionID: "s-blank-1", WorkflowID: "wf-blank", ProjectDirectory: "/work/blank",
		CredentialHostName: "cred-box", Summary: "第一次汇报",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.HostName != "cred-box" {
		t.Errorf("留空的会话应照旧由凭据绑定的主机决定，得到 %q", rep2.HostName)
	}
}

func TestCredentialHostCascade_SkipsOverriddenWorkflows(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	cred := &model.MCPCredential{Name: "级联测试", HostName: "h1", IsActive: true}
	if err := st.CreateCredential(ctx, cred); err != nil {
		t.Fatal(err)
	}
	for _, wf := range []string{"wf-pinned", "wf-follow"} {
		if _, err := st.CreateFeedbackSession(ctx, CreateSessionInput{
			SessionID: "s-" + wf, WorkflowID: wf, ProjectDirectory: "/work/" + wf,
			CredentialID: cred.ID, CredentialHostName: "h1", Summary: "x",
		}); err != nil {
			t.Fatal(err)
		}
	}
	mustSetHost(t, st, "wf-pinned", "pinned-box")

	if _, err := st.UpdateCredential(ctx, cred.ID, map[string]any{"host_name": "h2"}); err != nil {
		t.Fatal(err)
	}
	if got := hostsOfWorkflow(t, st, "wf-follow"); !reflect.DeepEqual(got, []string{"h2"}) {
		t.Errorf("没有固定主机的工作流应跟着凭据改: %v", got)
	}
	if got := hostsOfWorkflow(t, st, "wf-pinned"); !reflect.DeepEqual(got, []string{"pinned-box"}) {
		t.Errorf("固定了主机的工作流不应被凭据的级联冲掉: %v", got)
	}

	// 旧会话回填到凭据的那条路径（EnsureEnvMCPCredential 等）同样要绕开被固定的工作流。
	cred.HostName = "h3"
	st.syncLegacySessionsToCredential(ctx, cred)
	if got := hostsOfWorkflow(t, st, "wf-follow"); !reflect.DeepEqual(got, []string{"h3"}) {
		t.Errorf("回填路径：没有固定主机的工作流应跟着凭据改: %v", got)
	}
	if got := hostsOfWorkflow(t, st, "wf-pinned"); !reflect.DeepEqual(got, []string{"pinned-box"}) {
		t.Errorf("回填路径：固定了主机的工作流不应被冲掉: %v", got)
	}

	// 清除覆盖之后，它重新跟随凭据。
	mustSetHost(t, st, "wf-pinned", "")
	if _, err := st.UpdateCredential(ctx, cred.ID, map[string]any{"host_name": "h4"}); err != nil {
		t.Fatal(err)
	}
	if got := hostsOfWorkflow(t, st, "wf-pinned"); !reflect.DeepEqual(got, []string{"h4"}) {
		t.Errorf("清除覆盖后应重新跟随凭据: %v", got)
	}
}

func TestHostOverride_RemovedWithTheLastSession(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	seedRebindWorkflow(t, st, "wf-del", "/work/del", "a-box", 2, false, 0)
	mustSetHost(t, st, "wf-del", "pinned-box")

	var rows []model.FeedbackSession
	if err := st.db.Where("workflow_id = ?", "wf-del").Order("created_at ASC").Find(&rows).Error; err != nil || len(rows) != 2 {
		t.Fatalf("前提：应有两轮: %d %v", len(rows), err)
	}
	if _, err := st.DeleteFeedbackSession(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, "wf-del"); ov != "pinned-box" {
		t.Errorf("还剩一轮时覆盖应保留: %q", ov)
	}
	if _, err := st.DeleteFeedbackSession(ctx, rows[1].ID); err != nil {
		t.Fatal(err)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, "wf-del"); ov != "" {
		t.Errorf("工作流清空后覆盖应一并清理，不留孤儿设置: %q", ov)
	}
}

func TestHostOverride_SurvivesTrashAndRestore(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-trash-host"
	seedTrashWorkflow(t, st, wf)
	mustSetHost(t, st, wf, "tkydev")

	entry, err := st.TrashWorkflow(ctx, TrashInput{WorkflowID: wf, ConfirmName: trashCustomName, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, wf); ov != "" {
		t.Fatalf("进回收站后原表里不应留着覆盖设置: %q", ov)
	}
	if _, err := st.RestoreWorkflowTrash(ctx, entry.ID); err != nil {
		t.Fatal(err)
	}
	if ov, _ := st.WorkflowHostOverride(ctx, wf); ov != "tkydev" {
		t.Errorf("恢复后覆盖应回来: %q", ov)
	}
	if got := hostsOfWorkflow(t, st, wf); !reflect.DeepEqual(got, []string{"tkydev"}) {
		t.Errorf("恢复后各行的主机应是固定的主机: %v", got)
	}
}

func TestWorkflowHostInfoOf_ReportsTheFacts(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	if err := st.SaveSettings(ctx, map[string]any{"hostName": "global-box"}); err != nil {
		t.Fatal(err)
	}
	cred := &model.MCPCredential{Name: "WSL 令牌", HostName: "cred-box", IsActive: true}
	if err := st.CreateCredential(ctx, cred); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFeedbackSession(ctx, CreateSessionInput{
		SessionID: "s-info", WorkflowID: "wf-info", ProjectDirectory: "/work/info",
		CredentialID: cred.ID, CredentialHostName: "cred-box", Summary: "x",
	}); err != nil {
		t.Fatal(err)
	}

	info, err := st.WorkflowHostInfoOf(ctx, "wf-info")
	if err != nil {
		t.Fatal(err)
	}
	if info.Host != "cred-box" || info.Override != "" || info.CredentialName != "WSL 令牌" || info.CredentialHost != "cred-box" ||
		info.GlobalHost != "global-box" || info.ProjectDir != "/work/info" || info.Project != nil {
		t.Errorf("事实不对: %+v", info)
	}

	mustSetHost(t, st, "wf-info", "tkydev")
	info, err = st.WorkflowHostInfoOf(ctx, "wf-info")
	if err != nil {
		t.Fatal(err)
	}
	if info.Host != "tkydev" || info.Override != "tkydev" || info.CredentialHost != "cred-box" || info.GlobalHost != "global-box" {
		t.Errorf("固定之后：当前主机与覆盖应是 tkydev，凭据与全局主机照旧列出: %+v", info)
	}

	if _, err := st.WorkflowHostInfoOf(ctx, "wf-ghost"); appErrKind(err) != ErrNotFound {
		t.Errorf("不存在的工作流应 NotFound: %v", err)
	}
	if _, err := st.WorkflowHostInfoOf(ctx, " "); appErrKind(err) != ErrInvalidInput {
		t.Errorf("空工作流编号应 InvalidInput: %v", err)
	}
}
