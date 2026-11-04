package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// #271 / #264 I-2 / I-3：branch(create) 可以给编号、项目目录与（只能收窄的）开放范围；create 与 list 都带「能力就绪度」。

func TestBranchTool_CreateWithIDDirectoryAndExpose(t *testing.T) {
	srv, _ := branchFixture(t)
	ctx := context.Background()
	pa, err := srv.store.CreateProject(ctx, store.ProjectInput{Name: "A", Slug: "proj-a"})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := srv.store.CreateProject(ctx, store.ProjectInput{Name: "B", Slug: "proj-b"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct {
		p   uint
		dir string
	}{{pa.ID, "/code/a"}, {pa.ID, "/code/a-wt"}, {pb.ID, "/code/b"}} {
		if _, err := srv.store.AddProjectDir(ctx, d.p, "h", d.dir, "x"); err != nil {
			t.Fatal(err)
		}
	}

	// 带编号 + 同项目目录 + 收窄（仅可见底、再把 history 提到 full）：都按给的建，目录与编号原样回显
	created := branchDo(t, srv, "wf-main", map[string]any{
		"action": "create", "title": "缓存方案", "branch": "cache-plan", "branch_directory": "/code/a-wt",
		"expose_preset": "visible", "expose": map[string]any{"history": "full"},
	})
	if created["branch"] != "cache-plan" || created["project_directory"] != "/code/a-wt" || created["ok"] != true {
		t.Fatalf("应使用给定的编号与目录: %v", created)
	}
	ex, _ := created["expose"].(map[string]any)
	if ex["preset"] != "custom" || ex["say"] != false {
		t.Fatalf("仅可见 + history=full 应是自定义、不能发消息: %v", ex)
	}
	if sp, _ := created["start_prompt"].(string); !strings.Contains(sp, "cache-plan") || !strings.Contains(sp, "/code/a-wt") {
		t.Fatalf("启动提示词应带编号与绑定的目录: %q", sp)
	}
	// 建完当场告诉主会话哪些能力还没就绪：仅可见 → 没开派单；launch 没开也没预设
	rd, _ := created["readiness"].([]any)
	if len(rd) != 5 {
		t.Fatalf("create 应带 5 项就绪度（消息 / 定夺 / 启动 / 派单 / 改常驻规则）: %v", created["readiness"])
	}
	byKey := map[string]map[string]any{}
	for _, it := range rd {
		m, _ := it.(map[string]any)
		byKey[m["key"].(string)] = m
	}
	if byKey["say"]["ready"] != false || byKey["assign"]["ready"] != false || byKey["launch"]["ready"] != false {
		t.Fatalf("仅可见的分支 say / assign / launch 都不该就绪: %v", byKey)
	}
	// 改常驻规则（#302）：仅可见底的「改参数」是 off，主会话写不了常驻规则；缺什么与去哪里开写得清楚
	if byKey["params"]["ready"] != false {
		t.Fatalf("仅可见的分支不该能改常驻规则: %v", byKey["params"])
	}
	miss, _ := json.Marshal(byKey["params"]["missing"])
	for _, want := range []string{"常驻规则", "session_params", "协作", "主会话改参数"} {
		if !strings.Contains(string(miss), want) {
			t.Fatalf("params 没就绪时应写明 %q: %s", want, miss)
		}
	}

	// 放宽：managed、比 collab 更宽的逐项取值 → 拒绝并说明（只有用户能放宽）
	if msg := branchFail(t, srv, "wf-main", map[string]any{"action": "create", "title": "托管", "branch": "rej-managed", "expose_preset": "managed"}); !strings.Contains(msg, "只能收窄") {
		t.Fatalf("managed 应被拒绝: %s", msg)
	}
	if msg := branchFail(t, srv, "wf-main", map[string]any{"action": "create", "title": "放宽", "expose": map[string]any{"params": "all"}}); !strings.Contains(msg, "params") {
		t.Fatalf("params=all 应被拒绝并点名 params: %s", msg)
	}
	if msg := branchFail(t, srv, "wf-main", map[string]any{"action": "create", "title": "放宽", "expose": map[string]any{"launch": true}}); !strings.Contains(msg, "launch") {
		t.Fatalf("launch=true 应被拒绝并点名 launch: %s", msg)
	}
	// 入参不合法
	if msg := branchFail(t, srv, "wf-main", map[string]any{"action": "create", "title": "乱写", "expose_preset": "turbo"}); !strings.Contains(msg, "visible / collab / managed") {
		t.Fatalf("未知预设应报入参错: %s", msg)
	}
	if msg := branchFail(t, srv, "wf-main", map[string]any{"action": "create", "title": "乱写", "expose": map[string]any{"history": "everything"}}); !strings.Contains(msg, "history") {
		t.Fatalf("history 取值不合法应报入参错: %s", msg)
	}

	// 目录：别的项目的不行；编号：已存在 / 不合规都明确报错
	if msg := branchFail(t, srv, "wf-main", map[string]any{"action": "create", "title": "越权", "branch": "rej-cross", "branch_directory": "/code/b"}); !strings.Contains(msg, "proj-b") {
		t.Fatalf("别的项目的目录应被拒绝并点名项目: %s", msg)
	}
	if msg := branchFail(t, srv, "wf-main", map[string]any{"action": "create", "title": "重名", "branch": "cache-plan"}); !strings.Contains(msg, "already exists") {
		t.Fatalf("编号已存在应报冲突: %s", msg)
	}
	if msg := branchFail(t, srv, "wf-main", map[string]any{"action": "create", "title": "坏编号", "branch": "a b"}); !strings.Contains(msg, "workflow_id") {
		t.Fatalf("编号不合规应报入参错: %s", msg)
	}

	// 被拒绝的请求一个会话、一条关系都不留
	for _, id := range []string{"rej-managed", "rej-cross"} {
		var n int64
		if err := srv.store.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", id).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("被拒绝的 %s 不该留下占位会话: n=%d err=%v", id, n, err)
		}
		if rel, _ := srv.store.BranchOf(ctx, id); rel != nil {
			t.Fatalf("被拒绝的 %s 不该有关系: %+v", id, rel)
		}
	}

	// list：每个活动分支都带 5 项就绪度；缺什么写得出来
	list := branchDo(t, srv, "wf-main", map[string]any{"action": "list"})
	items, _ := list["branches"].([]any)
	if len(items) != 1 {
		t.Fatalf("被拒绝的请求不该留下分支，应只有 1 个: %v", list)
	}
	first, _ := items[0].(map[string]any)
	raw, _ := json.Marshal(first["readiness"])
	for _, want := range []string{`"key":"say"`, `"key":"decide"`, `"key":"launch"`, `"key":"assign"`, `"key":"params"`, `"missing"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("list 的就绪度应含 %s: %s", want, raw)
		}
	}

	// 不带这些新参数的 create 行为不变：生成 wf-web- 编号、协作预设
	plain := branchDo(t, srv, "wf-main", map[string]any{"action": "create", "title": "照旧"})
	if bw, _ := plain["branch"].(string); !strings.HasPrefix(bw, "wf-web-") {
		t.Fatalf("不给编号应生成: %v", plain)
	}
	if px, _ := plain["expose"].(map[string]any); px["preset"] != "collab" {
		t.Fatalf("不给开放范围应是协作预设: %v", plain["expose"])
	}
	if _, has := plain["project_directory"]; has {
		t.Fatalf("不给目录不该回显 project_directory: %v", plain)
	}

	// 先后顺序提醒（#280）：新分支还没落在主会话所在的项目板上（没有目录）时，create 的结果带 board_tip；
	// 已经同板的不带，免得白白吓人。（测试里 Hub 的主机名是空的，要把它设成登记目录时用的 "h"，带同项目目录的分支才算同板。）
	srv.cfg.HostName = "h"
	same := branchDo(t, srv, "wf-main", map[string]any{"action": "create", "title": "同板", "branch": "same-board", "branch_directory": "/code/a-wt"})
	srv.cfg.HostName = ""
	if _, has := same["board_tip"]; has {
		t.Fatalf("带同项目目录建的分支已经同板，不该有 board_tip: %v", same["board_tip"])
	}
	for _, it := range same["readiness"].([]any) {
		if m, _ := it.(map[string]any); m["key"] == "assign" && m["ready"] != true {
			t.Fatalf("同板且协作预设的分支派单应就绪: %v", m)
		}
	}

	// 不给目录的分支（里面的 Agent 还没连上）沿用主会话的项目板（#284）：同板，create 的结果不带 board_tip，派单也就绪。
	if _, has := plain["board_tip"]; has {
		t.Fatalf("没有目录的分支沿用主会话的项目板，不该有 board_tip: %v", plain["board_tip"])
	}
	for _, it := range plain["readiness"].([]any) {
		if m, _ := it.(map[string]any); m["key"] == "assign" && m["ready"] != true {
			t.Fatalf("沿用主会话项目板的分支派单应就绪: %v", m)
		}
	}
	// 协作预设（不给开放范围时的默认）自带「改参数：常驻规则」：改常驻规则就绪，没有 missing（#302）
	var plainParams map[string]any
	for _, it := range plain["readiness"].([]any) {
		if m, _ := it.(map[string]any); m["key"] == "params" {
			plainParams = m
		}
	}
	if plainParams == nil || plainParams["ready"] != true || plainParams["missing"] != nil {
		t.Fatalf("协作预设的分支应能改常驻规则: %v", plain["readiness"])
	}

	// 主会话自己不在项目任务板上（wf-lone 的目录没登记进任何项目）：分支沿用的是它的独立板，不同板——这时才需要先后顺序提醒：
	// 先让用户登记主会话自己的目录，登记完成之前别建任务（任务一建就钉住）。
	if _, err := srv.store.CreateFeedbackSession(ctx, store.CreateSessionInput{
		SessionID: "s-wf-lone", WorkflowID: "wf-lone", EnvHostName: "h", ProjectDirectory: "/code/lone", Title: "t-lone", Summary: "s",
	}); err != nil {
		t.Fatal(err)
	}
	lone := branchDo(t, srv, "wf-lone", map[string]any{"action": "create", "title": "独立会话的分支"})
	tip, _ := lone["board_tip"].(string)
	for _, want := range []string{"先让用户把你自己的会话目录登记进项目", "你和分支都不要建任务或规划节点", "不会自动换板", "从 #1 单独编号", "不需要再登记分支的目录"} {
		if !strings.Contains(tip, want) {
			t.Fatalf("board_tip 应含 %q: %q", want, tip)
		}
	}
	// 就绪度里同一件事也说清：问题出在主会话一侧，登记它的目录；分支自己的目录不用登记。
	var assignMissing string
	for _, it := range lone["readiness"].([]any) {
		if m, _ := it.(map[string]any); m["key"] == "assign" {
			assignMissing = strings.Join(anyStrings(m["missing"]), "")
		}
	}
	for _, want := range []string{"同一张项目板", "主会话自己的会话目录没有登记进任何项目", "不需要再登记分支的目录", "不要让主会话或分支先建任务或规划节点"} {
		if !strings.Contains(assignMissing, want) {
			t.Fatalf("主会话不在项目板上时，派单就绪度应含 %q: %q", want, assignMissing)
		}
	}

	// 主会话名下已经有任务（钉在独立板上）：登记目录也换不了板，提醒不能再劝人去登记，改为指向就绪度里的原因。
	callToolJSON(t, srv, "task_board", map[string]any{
		"workflow_id": "wf-lone", "project_directory": "/code/lone", "host_name": "h", "action": "batch",
		"ops": []any{map[string]any{"title": "独立板上的任务", "kind": "feature"}},
	})
	pinned := branchDo(t, srv, "wf-lone", map[string]any{"action": "create", "title": "主会话已被任务钉住"})
	gtip, _ := pinned["board_tip"].(string)
	if !strings.Contains(gtip, "readiness 里 assign 的 missing") || strings.Contains(gtip, "先让用户把你自己的会话目录登记进项目") {
		t.Fatalf("主会话被任务钉住时，提醒应指向就绪度而不是劝人登记目录: %q", gtip)
	}
}

// anyStrings 把 JSON 里的字符串数组（[]any）取成 []string。
func anyStrings(v any) []string {
	var out []string
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}
