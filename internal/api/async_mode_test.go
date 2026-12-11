package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

const amWF = "wf-async-rest"

func amPath() string { return "/api/v1/workflows/" + amWF + "/async-mode" }

func amView(t *testing.T, res wiredResp) map[string]any {
	t.Helper()
	v, ok := res.Body["async_mode"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 async_mode: %d %s", res.Code, res.Raw)
	}
	return v
}

// 开关与档位只给登录的 Web 用户：匿名 401，MCP 令牌 403，URL 令牌不被接受。
func TestAsyncModeREST_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	routes := []struct {
		method, path string
		body         any
	}{
		{"GET", amPath(), nil},
		{"PUT", amPath(), map[string]any{"enabled": true}},
		{"POST", amPath() + "/release-gate", nil},
		{"GET", "/api/v1/async-mode/preview", nil},
		{"GET", "/api/v1/auth-profiles", nil},
		{"POST", "/api/v1/auth-profiles", map[string]any{"name": "x", "level": "L1", "rules": "r"}},
		{"PUT", "/api/v1/auth-profiles/1", map[string]any{"rules": "r"}},
		{"POST", "/api/v1/auth-profiles/1/default", nil},
		{"DELETE", "/api/v1/auth-profiles/1", nil},
	}
	tokens := map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred}
	for _, rt := range routes {
		if res := wiredCall(e.srv, rt.method, rt.path, rt.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s %s 应 401，实际 %d", rt.method, rt.path, res.Code)
		}
		for name, tok := range tokens {
			res := wiredCall(e.srv, rt.method, rt.path, rt.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s 访问 %s %s 应 403 mcp_token_forbidden，实际 %d %s", name, rt.method, rt.path, res.Code, res.Raw)
			}
		}
	}
	// 被拒绝的请求什么也没改。
	v := amView(t, e.call("GET", amPath(), nil))
	if v["enabled"] != false || v["ever_enabled"] != false {
		t.Fatalf("被拒绝的请求不该改变状态: %v", v)
	}
}

func TestAsyncModeREST_EnableBeforeHookWaitsThenTakesEffectAndDegrades(t *testing.T) {
	e := newCfEnv(t)

	// 初始：没开启过、没见过 hook。开关永远能点（#271：can_enable 恒为 true，是否见过 hook 看 hook_last_seen_at）。
	v := amView(t, e.call("GET", amPath(), nil))
	if v["enabled"] != false || v["effective"] != false || v["mode"] != "sync" || v["can_enable"] != true {
		t.Fatalf("初始状态不对: %v", v)
	}
	if _, has := v["reason"]; has {
		t.Fatalf("从没开启过的工作流没有降级原因: %v", v)
	}
	if _, has := v["hook_last_seen_at"]; has {
		t.Fatalf("没见过 hook 就没有 hook_last_seen_at: %v", v)
	}
	prof, _ := v["profile"].(map[string]any)
	if prof["name"] != "标准授权" || prof["is_default"] != true {
		t.Fatalf("应带默认档位: %v", prof)
	}

	// 没见过 hook 也能提前开启（#271）：开着、暂未生效，原因 no_hook，说明里写「自动生效」；开启时刻与「开启过」都已记下。
	res := e.call("PUT", amPath(), map[string]any{"enabled": true})
	if res.Code != http.StatusOK {
		t.Fatalf("没见过 hook 也应能提前开启: %d %s", res.Code, res.Raw)
	}
	v = amView(t, res)
	if v["enabled"] != true || v["ever_enabled"] != true || v["effective"] != false || v["mode"] != "sync" || v["reason"] != "no_hook" || v["enabled_at"] == nil {
		t.Fatalf("提前开启后应是「开着、暂未生效」: %v", v)
	}
	if !strings.Contains(fmt.Sprint(v["reason_text"]), "自动生效") {
		t.Fatalf("原因说明应写明 hook 接入后自动生效: %v", v)
	}
	// 没见过 hook：带排查提示（项目里没装，或主机的 agent 已换成 Grok，#411）。
	if hint := fmt.Sprint(v["reason_hint"]); !strings.Contains(hint, "install --grok") || !strings.Contains(hint, "relaymesh-hook status") {
		t.Fatalf("没见过 hook 时应带排查提示: %v", v)
	}

	// hook 事件一出现就自动转成异步，不需要再点一次；收件箱状态接口带同样的 async_mode。
	e.srv.store.RecordHookSeen(amWF, time.Now())
	v = amView(t, e.call("GET", amPath(), nil))
	if v["enabled"] != true || v["effective"] != true || v["mode"] != "async" || v["can_enable"] != true || v["enabled_at"] == nil {
		t.Fatalf("hook 出现后应自动生效: %v", v)
	}
	if _, has := v["reason"]; has {
		t.Fatalf("生效后不该再有降级原因: %v", v)
	}
	if _, has := v["reason_hint"]; has {
		t.Fatalf("生效后不该再有排查提示: %v", v)
	}
	if v["hook_fresh_minutes"] != float64(60) {
		t.Fatalf("应告知 hook 新鲜度窗口: %v", v)
	}
	inbox := e.call("GET", "/api/v1/workflows/"+amWF+"/inbox", nil)
	if inbox.Code != http.StatusOK {
		t.Fatalf("收件箱状态: %d %s", inbox.Code, inbox.Raw)
	}
	if iv := amView(t, inbox); iv["effective"] != true {
		t.Fatalf("收件箱状态里的 async_mode 应与开关同源: %v", iv)
	}

	// 关闭：永远允许；ever_enabled 保留，原因是 disabled。
	v = amView(t, e.call("PUT", amPath(), map[string]any{"enabled": false}))
	if v["enabled"] != false || v["effective"] != false || v["ever_enabled"] != true || v["reason"] != "disabled" {
		t.Fatalf("关闭后的状态不对: %v", v)
	}
	if !strings.Contains(fmt.Sprint(v["reason_text"]), "关闭") {
		t.Fatalf("应带人话原因: %v", v)
	}
	if _, has := v["reason_hint"]; has {
		t.Fatalf("用户自己关掉的不需要排查提示: %v", v)
	}
}

func TestAsyncModeREST_PickProfile(t *testing.T) {
	e := newCfEnv(t)
	res := e.call("POST", "/api/v1/auth-profiles", map[string]any{"name": "谨慎", "level": "L0", "rules": "只读分析，写入先问"})
	if res.Code != http.StatusCreated {
		t.Fatalf("建档位: %d %s", res.Code, res.Raw)
	}
	item, _ := res.Body["item"].(map[string]any)
	id, _ := item["id"].(float64)

	// 没开启过的工作流也能先选档位，不改变「从未开启」。
	v := amView(t, e.call("PUT", amPath(), map[string]any{"profile_id": id}))
	if v["profile_id"] != id || v["ever_enabled"] != false {
		t.Fatalf("选档位不该改变开启状态: %v", v)
	}
	if prof, _ := v["profile"].(map[string]any); prof["name"] != "谨慎" {
		t.Fatalf("应解析出选中的档位: %v", v)
	}

	// 档位不存在 → 404；0 → 跟随默认。
	if res := e.call("PUT", amPath(), map[string]any{"profile_id": 99999}); res.Code != http.StatusNotFound {
		t.Fatalf("不存在的档位应 404: %d %s", res.Code, res.Raw)
	}
	v = amView(t, e.call("PUT", amPath(), map[string]any{"profile_id": 0}))
	if prof, _ := v["profile"].(map[string]any); prof["name"] != "标准授权" {
		t.Fatalf("profile_id=0 应回到默认档位: %v", v)
	}

	// 空请求 / 坏请求。
	if res := e.call("PUT", amPath(), map[string]any{}); res.Code != http.StatusBadRequest {
		t.Fatalf("空请求应 400: %d", res.Code)
	}
}

func TestAuthProfilesREST_CRUDAndGuards(t *testing.T) {
	e := newCfEnv(t)

	res := e.call("GET", "/api/v1/auth-profiles", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("列表: %d %s", res.Code, res.Raw)
	}
	items, _ := res.Body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应只有种子档位: %v", res.Body)
	}
	seed, _ := items[0].(map[string]any)
	seedID := seed["id"].(float64)
	if res.Body["default_id"] != seedID {
		t.Fatalf("default_id 应指向种子档位: %v", res.Body)
	}
	limits, _ := res.Body["limits"].(map[string]any)
	if limits["max"] != float64(12) || limits["name_max"] != float64(24) || limits["rules_max"] != float64(240) {
		t.Fatalf("应带校验口径: %v", limits)
	}

	// 校验：等级只有 L0 / L1（不可逆永远要问，没有 L2 档位）、名称唯一、规则不能为空。
	bad := []struct {
		name string
		body map[string]any
		code int
	}{
		{"L2 档位", map[string]any{"name": "放飞", "level": "L2", "rules": "什么都做"}, http.StatusBadRequest},
		{"空规则", map[string]any{"name": "空", "level": "L1", "rules": "  "}, http.StatusBadRequest},
		{"空名称", map[string]any{"name": " ", "level": "L1", "rules": "r"}, http.StatusBadRequest},
		{"重名", map[string]any{"name": "标准授权", "level": "L1", "rules": "r"}, http.StatusConflict},
		{"规则过长", map[string]any{"name": "长", "level": "L1", "rules": strings.Repeat("字", 241)}, http.StatusBadRequest},
	}
	for _, tc := range bad {
		if res := e.call("POST", "/api/v1/auth-profiles", tc.body); res.Code != tc.code {
			t.Errorf("%s: 应 %d，实际 %d %s", tc.name, tc.code, res.Code, res.Raw)
		}
	}

	// 新建 / 改 / 设默认 / 删。
	res = e.call("POST", "/api/v1/auth-profiles", map[string]any{"name": "稳妥", "level": "l0", "rules": "只读，写入先问"})
	if res.Code != http.StatusCreated {
		t.Fatalf("建档位: %d %s", res.Code, res.Raw)
	}
	created, _ := res.Body["item"].(map[string]any)
	id := created["id"].(float64)
	if created["level"] != "L0" || created["is_default"] != false {
		t.Fatalf("等级应规整成大写、新档位不是默认: %v", created)
	}
	path := fmt.Sprintf("/api/v1/auth-profiles/%d", int(id))
	if res := e.call("PUT", path, map[string]any{"rules": "只读分析"}); res.Code != http.StatusOK {
		t.Fatalf("改档位: %d %s", res.Code, res.Raw)
	} else if item, _ := res.Body["item"].(map[string]any); item["rules"] != "只读分析" || item["name"] != "稳妥" {
		t.Fatalf("只改给出的字段: %v", item)
	}
	if res := e.call("POST", path+"/default", nil); res.Code != http.StatusOK {
		t.Fatalf("设默认: %d %s", res.Code, res.Raw)
	}
	list := e.call("GET", "/api/v1/auth-profiles", nil)
	if list.Body["default_id"] != id {
		t.Fatalf("默认应换成新档位: %v", list.Body)
	}
	// 默认档位不能删。
	if res := e.call("DELETE", path, nil); res.Code != http.StatusConflict {
		t.Fatalf("默认档位不能删: %d %s", res.Code, res.Raw)
	}
	// 非默认可以删；删后工作流选用它的回落到默认。
	seedPath := fmt.Sprintf("/api/v1/auth-profiles/%d", int(seedID))
	e.call("PUT", amPath(), map[string]any{"profile_id": seedID})
	if res := e.call("DELETE", seedPath, nil); res.Code != http.StatusOK {
		t.Fatalf("删非默认档位: %d %s", res.Code, res.Raw)
	}
	v := amView(t, e.call("GET", amPath(), nil))
	if prof, _ := v["profile"].(map[string]any); prof["name"] != "稳妥" {
		t.Fatalf("选用的档位被删后应回落默认: %v", v)
	}
	// 坏编号。
	if res := e.call("DELETE", "/api/v1/auth-profiles/abc", nil); res.Code != http.StatusBadRequest {
		t.Fatalf("坏编号应 400: %d", res.Code)
	}
	if res := e.call("DELETE", "/api/v1/auth-profiles/424242", nil); res.Code != http.StatusNotFound {
		t.Fatalf("不存在应 404: %d %s", res.Code, res.Raw)
	}
}

func TestAuthProfilesREST_CountCap(t *testing.T) {
	e := newCfEnv(t)
	// 种子档位占 1 档，再建 11 档到上限 12，第 13 档被拒绝。
	for i := 0; i < 11; i++ {
		res := e.call("POST", "/api/v1/auth-profiles", map[string]any{"name": fmt.Sprintf("档%d", i), "level": "L1", "rules": "r"})
		if res.Code != http.StatusCreated {
			t.Fatalf("第 %d 档应能建: %d %s", i+2, res.Code, res.Raw)
		}
	}
	if res := e.call("POST", "/api/v1/auth-profiles", map[string]any{"name": "多余", "level": "L1", "rules": "r"}); res.Code != http.StatusConflict {
		t.Fatalf("超过上限应 409: %d %s", res.Code, res.Raw)
	}
}

// 严格收尾门（#232 D2；#376 起取消回复窗口）的 REST：视图带收尾判定（wrapup）与挡着的任务；开关可改；
// 「本次放行」让判定变成已放行；没有东西挡着 / 门已关时放行返回 409 并说明；放行不动任务。
func TestAsyncModeREST_StrictWrapupGate(t *testing.T) {
	e := newCfEnv(t)
	ctx := context.Background()
	agent := store.WorkActor{Kind: "agent", WorkflowID: amWF}
	for i, title := range []string{"待办甲", "进行中乙"} {
		in := store.WorkItemInput{WorkflowID: amWF, Title: title}
		if i == 1 {
			in.State = "doing"
		}
		if _, err := e.srv.store.CreateWorkItem(ctx, in, agent); err != nil {
			t.Fatal(err)
		}
	}
	e.srv.store.RecordHookSeen(amWF, time.Now())
	if res := e.call("PUT", amPath(), map[string]any{"enabled": true}); res.Code != http.StatusOK {
		t.Fatalf("开启失败: %d %s", res.Code, res.Raw)
	}
	wrapupOf := func(v map[string]any) map[string]any {
		w, _ := v["wrapup"].(map[string]any)
		if w == nil {
			t.Fatalf("开启过异步的会话应带 wrapup 判定: %v", v)
		}
		return w
	}
	v := amView(t, e.call("GET", amPath(), nil))
	w := wrapupOf(v)
	if v["strict_wrapup"] != true || w["state"] != "blocked" || w["task_total"] != float64(2) || w["pending"] != float64(2) || w["waived"] != nil {
		t.Fatalf("默认应开着收尾门、挡着 2 个任务: %v", v)
	}
	if line, _ := w["line"].(string); !strings.HasPrefix(line, "wrapup: 还不能收尾") || !strings.Contains(line, "2 个未完成任务挡着（#1 #2）") {
		t.Fatalf("line 应是智能体回执里 wrapup: 行的原文: %v", w["line"])
	}
	gate, _ := w["tasks"].([]any)
	if len(gate) != 2 {
		t.Fatalf("应列出 2 个挡着的任务: %v", w["tasks"])
	}
	first, _ := gate[0].(map[string]any)
	if first["seq"] != float64(1) || first["state"] != "todo" || first["title"] != "待办甲" {
		t.Fatalf("按编号升序、带状态与标题: %v", first)
	}
	// 回复窗口与旧的 gate_* 字段已退役：视图里不该再有
	for _, gone := range []string{"reply_window_until", "reply_window_paused", "reply_window_bank_sec", "active_tasks", "window_add_minutes", "wait_slice_minutes", "gate_total", "gate_tasks", "gate_released"} {
		if _, has := v[gone]; has {
			t.Fatalf("视图里不该再有已退役的字段 %q: %v", gone, v)
		}
	}

	// 回复窗口的 REST 入口已删除
	if res := e.call("POST", "/api/v1/workflows/"+amWF+"/reply-window", map[string]any{"kind": "plus"}); res.Code != http.StatusNotFound {
		t.Fatalf("reply-window 已删除，应 404: %d %s", res.Code, res.Raw)
	}

	// 本次放行：任务一概不动，判定变成已放行，仍如实列出 2 个任务
	res := e.call("POST", amPath()+"/release-gate", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("放行失败: %d %s", res.Code, res.Raw)
	}
	v = amView(t, res)
	w = wrapupOf(v)
	if w["state"] != "released" || w["waived"] != float64(2) || w["task_total"] != float64(2) || w["pending"] != nil {
		t.Fatalf("放行后应是已放行、放过 2 项、仍如实列出 2 个任务: %v", w)
	}
	if line, _ := w["line"].(string); !strings.Contains(line, "用户已「本次放行」") {
		t.Fatalf("放行后 line 应说明原因: %v", w["line"])
	}
	open := 0
	for _, state := range []string{"todo", "doing"} {
		items, _ := e.srv.store.ListWorkItems(ctx, store.WorkItemFilter{WorkflowID: amWF, States: []string{state}, Limit: 10})
		open += len(items)
	}
	if open != 2 {
		t.Fatalf("放行不该动任务: %d", open)
	}

	// 追问用完的记录：带在 wrapup 里给网页显示；放行（再次点击）会清掉它
	if err := e.srv.store.RecordStopNote(ctx, amWF, 2, time.Now()); err != nil {
		t.Fatal(err)
	}
	w = wrapupOf(amView(t, e.call("GET", amPath(), nil)))
	if w["stop_note_at"] == nil || w["stop_note_left"] != float64(2) {
		t.Fatalf("应带着「追问已用完」的记录与剩余项数: %v", w)
	}
	w = wrapupOf(amView(t, e.call("POST", amPath()+"/release-gate", nil)))
	if w["stop_note_at"] != nil || w["state"] != "released" {
		t.Fatalf("放行应清掉记录: %v", w)
	}

	// 关掉收尾门：视图里 strict_wrapup=false、任务不再挡收尾（state=ready，不列任务）；此时放行 409
	res = e.call("PUT", amPath(), map[string]any{"strict_wrapup": false})
	if res.Code != http.StatusOK {
		t.Fatalf("关门失败: %d %s", res.Code, res.Raw)
	}
	v = amView(t, res)
	w = wrapupOf(v)
	if v["strict_wrapup"] != false || w["state"] != "ready" || w["task_total"] != nil || w["tasks"] != nil || w["pending"] != nil {
		t.Fatalf("门关着时任务不挡收尾、不列任务: %v", v)
	}
	if res := e.call("POST", amPath()+"/release-gate", nil); res.Code != http.StatusConflict || !strings.Contains(res.str("error"), "已经关闭") {
		t.Fatalf("门关着时放行应 409: %d %s", res.Code, res.Raw)
	}
	// 再打开：回到严格口径（改开关会复位旧的放行）
	if v := amView(t, e.call("PUT", amPath(), map[string]any{"strict_wrapup": true})); v["strict_wrapup"] != true || wrapupOf(v)["state"] != "blocked" || wrapupOf(v)["task_total"] != float64(2) {
		t.Fatalf("重新开门后应恢复: %v", v)
	}
	// 没有东西挡着（任务都做完）时放行没有意义：409 并说明
	for _, state := range []string{"todo", "doing"} {
		items, _ := e.srv.store.ListWorkItems(ctx, store.WorkItemFilter{WorkflowID: amWF, States: []string{state}, Limit: 10})
		for _, it := range items {
			done, conclusion := "done", "测试完成"
			if _, err := e.srv.store.UpdateWorkItem(ctx, it.ID, store.WorkItemPatch{State: &done, Conclusion: &conclusion}, agent); err != nil {
				t.Fatal(err)
			}
		}
	}
	if res := e.call("POST", amPath()+"/release-gate", nil); res.Code != http.StatusConflict || !strings.Contains(res.str("error"), "没有未完成任务挡着收尾") {
		t.Fatalf("没有东西挡着时放行应 409: %d %s", res.Code, res.Raw)
	}
	// 空请求：提示三个可改的字段
	if res := e.call("PUT", amPath(), map[string]any{}); res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), "strict_wrapup") {
		t.Fatalf("空请求应 400 并提示可改字段: %d %s", res.Code, res.Raw)
	}
	// 没有开过异步的工作流：放行 404，不会凭空建出模式行
	if res := e.call("POST", "/api/v1/workflows/wf-never-async/async-mode/release-gate", nil); res.Code != http.StatusNotFound {
		t.Fatalf("没开过异步应 404: %d %s", res.Code, res.Raw)
	}
}

// ---- 设置页「异步对话」一组的只读预览（#374）----

func pvOf(t *testing.T, res wiredResp) map[string]any {
	t.Helper()
	pv, ok := res.Body["preview"].(map[string]any)
	if !ok || res.Code != http.StatusOK {
		t.Fatalf("响应里没有 preview: %d %s", res.Code, res.Raw)
	}
	return pv
}

func pvList(t *testing.T, pv map[string]any, key string) []map[string]any {
	t.Helper()
	raw, ok := pv[key].([]any)
	if !ok {
		t.Fatalf("preview.%s 应是数组: %v", key, pv[key])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		m, ok := it.(map[string]any)
		if !ok {
			t.Fatalf("preview.%s 的每一项应是对象: %v", key, it)
		}
		out = append(out, m)
	}
	return out
}

// lineSet 把回执原文拆成行集合：预览里写的每一行，真回执里都得有。
func lineSet(text string) map[string]bool {
	set := map[string]bool{}
	for _, ln := range strings.Split(text, "\n") {
		set[ln] = true
	}
	return set
}

// 只读预览：出厂只有一档默认档位，头部就是真回执头；档位跟着用户的改动走；
// 智能体经真实的 /mcp 入口收到的回执里，预览头部的每一行都在，降级说明也是回执里那一行原文。
func TestAsyncModePreviewREST_MatchesTheRealReceipt(t *testing.T) {
	e := newCfEnv(t)
	const path = "/api/v1/async-mode/preview"

	pv := pvOf(t, e.call("GET", path, nil))
	tiers := pvList(t, pv, "tiers")
	if len(tiers) != 1 || tiers[0]["name"] != "标准授权" || tiers[0]["default"] != true {
		t.Fatalf("出厂应只有一档默认的「标准授权」: %v", tiers)
	}
	header, _ := pv["header"].(string)
	if !strings.HasPrefix(header, "mode: async\n") || !strings.Contains(header, asyncmode.Contract) || !strings.HasSuffix(header, fmt.Sprint(tiers[0]["line"])) {
		t.Fatalf("头部应是 mode: async + 契约 + 默认档位的 auth: 行：\n%s", header)
	}
	if pv["auth_line_max"] != float64(asyncmode.AuthLineMax) {
		t.Fatalf("应告知 auth: 行字数上限: %v", pv["auth_line_max"])
	}
	if got := pvList(t, pv, "degraded"); len(got) != 3 || got[0]["reason"] != "no_hook" || got[1]["reason"] != "hook_stale" || got[2]["reason"] != "disabled" {
		t.Fatalf("应给出三种降级原因（按 no_hook、hook_stale、disabled）: %v", got)
	}
	if got := pvList(t, pv, "samples"); len(got) != 6 {
		t.Fatalf("应有六条示例（收尾判定四种状态 + stop hook 追问两轮）: %v", got)
	}

	// 新建「谨慎」并设为默认：默认标记与头部的 auth: 行一起换，两档都在，顺序同档位列表。
	res := e.call("POST", "/api/v1/auth-profiles", map[string]any{"name": "谨慎", "level": "L0", "rules": "只读分析，写入先问"})
	if res.Code != http.StatusCreated {
		t.Fatalf("建档位: %d %s", res.Code, res.Raw)
	}
	item, _ := res.Body["item"].(map[string]any)
	id, _ := item["id"].(float64)
	if r := e.call("POST", fmt.Sprintf("/api/v1/auth-profiles/%d/default", int(id)), nil); r.Code != http.StatusOK {
		t.Fatalf("设默认: %d %s", r.Code, r.Raw)
	}
	pv = pvOf(t, e.call("GET", path, nil))
	tiers = pvList(t, pv, "tiers")
	if len(tiers) != 2 || tiers[0]["name"] != "标准授权" || tiers[0]["default"] != false || tiers[1]["name"] != "谨慎" || tiers[1]["default"] != true || tiers[1]["level"] != "L0" {
		t.Fatalf("应有两档、默认标记移到「谨慎」: %v", tiers)
	}
	careful := asyncmode.AuthLine(asyncmode.Profile{Name: "谨慎", Level: "L0", Rules: "只读分析，写入先问"})
	if tiers[1]["line"] != careful || tiers[1]["truncated"] != false {
		t.Fatalf("档位的 line 应是回执里的 auth: 行原文: %v", tiers[1])
	}
	// 档位编号是设置页给每一档挂 data-testid / 跳转用的：新建的那一档带自己的编号，且与出厂那一档不同。
	if tiers[1]["id"] != id || tiers[0]["id"] == id || tiers[0]["id"] == float64(0) {
		t.Fatalf("每一档应带自己的档位编号（新建的是 %v）: %v", id, tiers)
	}
	header, _ = pv["header"].(string)
	if !strings.HasSuffix(header, careful) {
		t.Fatalf("头部的 auth: 行应跟着默认档位换成「谨慎」：\n%s", header)
	}

	// 真回执：开启异步 + hook 在线，智能体经真实 /mcp 入口发一条不阻塞的进度，回执里要有预览头部的每一行。
	e.srv.store.RecordHookSeen(amWF, time.Now())
	if r := e.call("PUT", amPath(), map[string]any{"enabled": true}); r.Code != http.StatusOK {
		t.Fatalf("开启失败: %d %s", r.Code, r.Raw)
	}
	args := map[string]any{"workflow_id": amWF, "title": "进度", "summary": "预览核对：进度", "project_directory": "/tmp/rm-preview-api", "wait": false}
	receipt := e.agentTool(t, "interactive_feedback", args)
	have := lineSet(receipt)
	for _, ln := range strings.Split(header, "\n") {
		if !have[ln] {
			t.Errorf("预览头部里的这一行，真回执里没有：%q\n--- 回执 ---\n%s", ln, receipt)
		}
	}
	// 顺序也要对：这几行按预览的顺序出现在真回执里（中间可以夹随工作流状态变化的 wrapup: 等行，e2e 里逐字核对过同一件事）。
	headerLines := strings.Split(header, "\n")
	found := 0
	for _, ln := range strings.Split(receipt, "\n") {
		if found < len(headerLines) && ln == headerLines[found] {
			found++
		}
	}
	if found != len(headerLines) {
		t.Errorf("预览头部的各行应按顺序出现在真回执里，只按序找到 %d/%d 行（接下来该找 %q）\n--- 回执 ---\n%s", found, len(headerLines), headerLines[found], receipt)
	}

	// 降级：关掉异步后，智能体下一次工具回执会补一段模式说明（modeNoticeBlock），里面有预览里 disabled 那一行原文。
	// 这里用读收件箱：同步工作流里 interactive_feedback 会阻塞等用户，测试里不能等。
	if r := e.call("PUT", amPath(), map[string]any{"enabled": false}); r.Code != http.StatusOK {
		t.Fatalf("关闭失败: %d %s", r.Code, r.Raw)
	}
	receipt = e.agentTool(t, "workflow_context", map[string]any{"action": "inbox", "workflow_id": amWF})
	have = lineSet(receipt)
	var disabled map[string]any
	for _, d := range pvList(t, pv, "degraded") {
		if d["reason"] == "disabled" {
			disabled = d
		}
	}
	if disabled == nil || !have[fmt.Sprint(disabled["line"])] {
		t.Errorf("回执里应有预览写的降级行 %v\n--- 回执 ---\n%s", disabled, receipt)
	}
}
