package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 会话自定义授权（#388）的 REST 与回执：档位是默认版本，会话自己的规则是覆盖，历史版本最近 10 个。

const waWF = "wf-auth-rest"

func waPath(suffix string) string { return "/api/v1/workflows/" + waWF + "/prompts" + suffix }

// waAuth 取响应里 prompts.auth。
func waAuth(t *testing.T, res wiredResp) map[string]any {
	t.Helper()
	a, ok := wpView(t, res)["auth"].(map[string]any)
	if !ok {
		t.Fatalf("prompts 里没有 auth: %d %s", res.Code, res.Raw)
	}
	return a
}

func waEffective(t *testing.T, auth map[string]any) map[string]any {
	t.Helper()
	eff, ok := auth["effective"].(map[string]any)
	if !ok {
		t.Fatalf("auth 里没有 effective: %v", auth)
	}
	return eff
}

func waRevs(t *testing.T, auth map[string]any) []map[string]any {
	t.Helper()
	raw, ok := auth["revisions"].([]any)
	if !ok {
		t.Fatalf("auth.revisions 应是数组（不是 null）: %v", auth["revisions"])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.(map[string]any))
	}
	return out
}

// 写入口只给登录的 Web 用户：匿名 401，MCP 令牌 403；被拒绝的请求什么也没改。
func TestWorkflowAuthREST_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	routes := []struct {
		method, path string
		body         any
	}{
		{"PUT", waPath(""), map[string]any{"auth_rules": "放宽一切", "auth_level": "L1"}},
		{"POST", waPath("/auth/preview"), map[string]any{"auth_rules": "x"}},
		{"POST", waPath("/auth/restore"), map[string]any{"revision_id": 1}},
		{"POST", "/api/v1/auth-profiles/1/factory", nil},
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
	a := waAuth(t, e.call("GET", waPath(""), nil))
	if a["custom"] != false || a["rev"] != float64(0) || a["rules"] != "" {
		t.Fatalf("被拒绝的请求什么也没改: %v", a)
	}
}

func TestWorkflowAuthREST_SaveReadClearAndRestore(t *testing.T) {
	e := newCfEnv(t)

	// 初始：没有自定义，生效的就是默认档位；带上限，历史是空数组。
	a := waAuth(t, e.call("GET", waPath(""), nil))
	base, _ := a["base"].(map[string]any)
	eff := waEffective(t, a)
	if a["custom"] != false || a["rules"] != "" || a["level"] != "" || a["rev"] != float64(0) ||
		a["max"] != float64(model.AuthProfileRulesMax) || a["line_max"] != float64(asyncmode.AuthLineMax) {
		t.Fatalf("初始应是没有自定义、带上限: %v", a)
	}
	if base["name"] != "标准授权" || base["is_default"] != true || base["selected_id"] != float64(0) || base["level"] != "L1" {
		t.Fatalf("初始的默认版本应是默认档位、没选过: %v", base)
	}
	if !strings.HasPrefix(eff["line"].(string), "auth: 标准授权 [L1] ") || eff["cut"] != false || eff["name"] != "标准授权" {
		t.Fatalf("初始生效的是档位原文: %v", eff)
	}
	if len(waRevs(t, a)) != 0 {
		t.Fatalf("初始历史应为空: %v", a["revisions"])
	}

	// 保存：整理空白、等级大小写不敏感；生效行带「·自定义」；常驻版本不动。
	res := e.call("PUT", waPath(""), map[string]any{"auth_rules": "  读与分析\r\n直接做  ", "auth_level": "l0"})
	if res.Code != http.StatusOK || res.Body["changed"] != true {
		t.Fatalf("保存应成功并 changed: %d %s", res.Code, res.Raw)
	}
	a = waAuth(t, res)
	eff = waEffective(t, a)
	if a["custom"] != true || a["rules"] != "读与分析 直接做" || a["level"] != "L0" || a["rev"] != float64(1) {
		t.Fatalf("保存后应整理文字、等级 L0、版本 1: %v", a)
	}
	if eff["line"] != "auth: 标准授权·自定义 [L0] 读与分析 直接做" || eff["name"] != "标准授权·自定义" || eff["level"] != "L0" {
		t.Fatalf("生效行应是自定义覆盖后的样子: %v", eff)
	}
	if v := wpView(t, res); v["resident_rev"] != float64(0) || v["resident"] != "" {
		t.Fatalf("保存授权不该动常驻: %v", v)
	}
	if v := wpView(t, res); v["updated_by"] == "" || v["updated_at"] == nil {
		t.Fatalf("应记下操作者与时间: %v", v)
	}

	// 同样的内容：不涨版本。
	res = e.call("PUT", waPath(""), map[string]any{"auth_rules": "读与分析 直接做", "auth_level": "L0"})
	if res.Code != http.StatusOK || res.Body["changed"] != false || waAuth(t, res)["rev"] != float64(1) {
		t.Fatalf("没变不该涨版本: %d %s", res.Code, res.Raw)
	}

	// 只带规则、不带等级：沿用现有等级（L0），不会因为漏写把它悄悄放宽成 L1。
	a = waAuth(t, e.call("PUT", waPath(""), map[string]any{"auth_rules": "第二版"}))
	if a["rules"] != "第二版" || a["level"] != "L0" || a["rev"] != float64(2) {
		t.Fatalf("漏写等级应沿用 L0: %v", a)
	}
	// 显式改成 L1。
	a = waAuth(t, e.call("PUT", waPath(""), map[string]any{"auth_rules": "第二版", "auth_level": "L1"}))
	if a["level"] != "L1" || a["rev"] != float64(3) {
		t.Fatalf("只改等级也该涨版本: %v", a)
	}
	// 历史新的在前，带等级。
	revs := waRevs(t, waAuth(t, e.call("GET", waPath(""), nil)))
	if len(revs) != 3 || revs[0]["rev"] != float64(3) || revs[0]["level"] != "L1" || revs[1]["text"] != "第二版" ||
		revs[2]["text"] != "读与分析 直接做" || revs[2]["level"] != "L0" {
		t.Fatalf("历史应新的在前并带等级: %v", revs)
	}

	// 回滚到第 1 版：规则与等级都回来，版本号继续往前走。
	res = e.call("POST", waPath("/auth/restore"), map[string]any{"revision_id": revs[2]["id"]})
	a = waAuth(t, res)
	if res.Code != http.StatusOK || res.Body["changed"] != true || a["rules"] != "读与分析 直接做" || a["level"] != "L0" || a["rev"] != float64(4) {
		t.Fatalf("回滚应成功并涨到 4: %d %s", res.Code, res.Raw)
	}
	// 回滚到当前内容：无操作。
	res = e.call("POST", waPath("/auth/restore"), map[string]any{"revision_id": revs[2]["id"]})
	if res.Code != http.StatusOK || res.Body["changed"] != false || waAuth(t, res)["rev"] != float64(4) {
		t.Fatalf("回滚到现状不该涨版本: %d %s", res.Code, res.Raw)
	}

	// 恢复默认（空规则）：版本 5，生效的回到档位原文；历史里这一版是空的。
	res = e.call("PUT", waPath(""), map[string]any{"auth_rules": ""})
	a = waAuth(t, res)
	eff = waEffective(t, a)
	if res.Code != http.StatusOK || a["custom"] != false || a["rules"] != "" || a["level"] != "" || a["rev"] != float64(5) ||
		!strings.HasPrefix(eff["line"].(string), "auth: 标准授权 [L1] ") || eff["name"] != "标准授权" {
		t.Fatalf("恢复默认应回到档位原文: %d %s", res.Code, res.Raw)
	}
	revs = waRevs(t, a)
	if revs[0]["rev"] != float64(5) || revs[0]["text"] != "" {
		t.Fatalf("历史里的恢复默认应是空规则的一版: %v", revs[0])
	}
	// 已经是默认再恢复默认：无操作。
	if res = e.call("PUT", waPath(""), map[string]any{"auth_rules": "  "}); res.Body["changed"] != false || waAuth(t, res)["rev"] != float64(5) {
		t.Fatalf("已是默认再恢复默认不该涨版本: %s", res.Raw)
	}
	// 回滚到那个空版本（现状已是默认）：无操作；回滚到第 1 版后再回滚到空版本：清掉自定义。
	e.call("POST", waPath("/auth/restore"), map[string]any{"revision_id": revs[len(revs)-1]["id"]})
	res = e.call("POST", waPath("/auth/restore"), map[string]any{"revision_id": revs[0]["id"]})
	if a = waAuth(t, res); a["custom"] != false || a["rules"] != "" {
		t.Fatalf("回滚到空版本应恢复默认: %s", res.Raw)
	}

	// 别的字段的版本不能拿来回滚授权。
	e.call("PUT", waPath(""), map[string]any{"resident": "常驻规则"})
	resRevs := wpView(t, e.call("GET", waPath(""), nil))["revisions"].([]any)
	if res := e.call("POST", waPath("/auth/restore"), map[string]any{"revision_id": resRevs[0].(map[string]any)["id"]}); res.Code != http.StatusNotFound {
		t.Fatalf("常驻的版本不能当授权回滚: %d %s", res.Code, res.Raw)
	}
}

func TestWorkflowAuthREST_Validation(t *testing.T) {
	e := newCfEnv(t)

	res := e.call("PUT", waPath(""), map[string]any{"auth_rules": strings.Repeat("长", model.AuthProfileRulesMax+1)})
	if res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), "241") {
		t.Fatalf("超长应 400 并写明字数: %d %s", res.Code, res.Raw)
	}
	if res := e.call("PUT", waPath(""), map[string]any{"auth_rules": "规则", "auth_level": "L2"}); res.Code != http.StatusBadRequest {
		t.Fatalf("错误等级应 400: %d %s", res.Code, res.Raw)
	}
	if res := e.call("PUT", waPath(""), map[string]any{"auth_level": "L0"}); res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), "auth_level") {
		t.Fatalf("auth_level 不能单独提交（要点名 auth_level）: %d %s", res.Code, res.Raw)
	}
	// 与别的字段一起带也不行：等级单独存在没有意义，整个请求被拒绝，合法的常驻也不存。
	if res := e.call("PUT", waPath(""), map[string]any{"resident": "合法的常驻", "auth_level": "L0"}); res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), "auth_level") {
		t.Fatalf("auth_level 带着别的字段也不能单独提交: %d %s", res.Code, res.Raw)
	}
	if v := wpView(t, e.call("GET", waPath(""), nil)); v["resident"] != "" || v["resident_rev"] != float64(0) {
		t.Fatalf("被拒的请求不该存下常驻: %v", v)
	}
	if res := e.call("PUT", waPath(""), map[string]any{}); res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), "auth_rules") {
		t.Fatalf("空请求应 400，并提示可带 auth_rules: %d %s", res.Code, res.Raw)
	}
	// 先全部校验再写：一项不合规，整个请求什么也不保存（常驻合法也不存）。
	res = e.call("PUT", waPath(""), map[string]any{"resident": "合法的常驻", "auth_rules": strings.Repeat("长", model.AuthProfileRulesMax+1)})
	if res.Code != http.StatusBadRequest {
		t.Fatalf("应 400: %d %s", res.Code, res.Raw)
	}
	if v := wpView(t, e.call("GET", waPath(""), nil)); v["resident"] != "" || v["resident_rev"] != float64(0) || v["auth"].(map[string]any)["rev"] != float64(0) {
		t.Fatalf("被拒的请求不该留下任何东西: %v", v)
	}
	// 一个请求同时改常驻与授权：两项都落下，各自涨自己的版本。
	res = e.call("PUT", waPath(""), map[string]any{"resident": "常驻", "auth_rules": "授权", "auth_level": "L1"})
	if v := wpView(t, res); res.Code != http.StatusOK || v["resident_rev"] != float64(1) || v["auth"].(map[string]any)["rev"] != float64(1) {
		t.Fatalf("一次请求同时改两项应都生效: %d %s", res.Code, res.Raw)
	}

	// 回滚与预览的参数校验。
	if res := e.call("POST", waPath("/auth/restore"), map[string]any{}); res.Code != http.StatusBadRequest {
		t.Fatalf("缺 revision_id 应 400: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", waPath("/auth/restore"), map[string]any{"revision_id": 9999}); res.Code != http.StatusNotFound {
		t.Fatalf("不存在的版本应 404: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", waPath("/auth/preview"), map[string]any{}); res.Code != http.StatusBadRequest {
		t.Fatalf("预览缺 auth_rules 应 400: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", waPath("/auth/preview"), map[string]any{"auth_rules": strings.Repeat("长", model.AuthProfileRulesMax+1)}); res.Code != http.StatusBadRequest || !strings.Contains(res.str("error"), "241") {
		t.Fatalf("预览超长应 400 并写明字数: %d %s", res.Code, res.Raw)
	}
}

// 事件：授权有变化时，输入区胶囊（读提示词视图）与异步状态（读工作流模式）都要刷新，所以两个事件都发；没变化什么也不发；
// 只改常驻规则时不该惊动异步状态；设置里恢复某一档的出厂文案要发档位表更新事件。
func TestWorkflowAuthREST_BroadcastsEvents(t *testing.T) {
	e := newCfEnv(t)
	sse := listenSSE(t, e.srv)
	events := func() string { return strings.Join(drainSSE(sse), "\n") }

	if res := e.call("PUT", waPath(""), map[string]any{"auth_rules": "只做分析", "auth_level": "L0"}); res.Code != http.StatusOK {
		t.Fatalf("保存应 200: %d %s", res.Code, res.Raw)
	}
	got := events()
	for _, want := range []string{"workflow_prompts_updated", "workflow_mode_updated"} {
		if !strings.Contains(got, want) {
			t.Fatalf("保存授权应广播 %s:\n%s", want, got)
		}
	}

	// 一模一样再存一次：没变化，什么也不发。
	if res := e.call("PUT", waPath(""), map[string]any{"auth_rules": "只做分析", "auth_level": "L0"}); res.Code != http.StatusOK {
		t.Fatalf("重复保存应 200: %d %s", res.Code, res.Raw)
	}
	if got := events(); got != "" {
		t.Fatalf("没有变化不该广播:\n%s", got)
	}

	// 只改常驻规则：提示词事件有，工作流模式事件没有。
	if res := e.call("PUT", waPath(""), map[string]any{"resident": "常驻"}); res.Code != http.StatusOK {
		t.Fatalf("保存常驻应 200: %d %s", res.Code, res.Raw)
	}
	got = events()
	if !strings.Contains(got, "workflow_prompts_updated") || strings.Contains(got, "workflow_mode_updated") {
		t.Fatalf("只改常驻只该发提示词事件:\n%s", got)
	}

	// 回滚到旧版本、恢复默认同样是授权变化。
	auth := waAuth(t, e.call("GET", waPath(""), nil))
	revs := waRevs(t, auth)
	if len(revs) != 1 {
		t.Fatalf("应有 1 条授权历史: %v", revs)
	}
	if res := e.call("PUT", waPath(""), map[string]any{"auth_rules": ""}); res.Code != http.StatusOK {
		t.Fatalf("恢复默认应 200: %d %s", res.Code, res.Raw)
	}
	if got := events(); !strings.Contains(got, "workflow_mode_updated") {
		t.Fatalf("恢复默认应广播 workflow_mode_updated:\n%s", got)
	}
	if res := e.call("POST", waPath("/auth/restore"), map[string]any{"revision_id": revs[0]["id"]}); res.Code != http.StatusOK {
		t.Fatalf("回滚应 200: %d %s", res.Code, res.Raw)
	}
	got = events()
	for _, want := range []string{"workflow_prompts_updated", "workflow_mode_updated"} {
		if !strings.Contains(got, want) {
			t.Fatalf("回滚应广播 %s:\n%s", want, got)
		}
	}

	// 恢复某一档的出厂文案：档位表事件。
	if res := e.call("POST", "/api/v1/auth-profiles/1/factory", nil); res.Code != http.StatusOK {
		t.Fatalf("恢复出厂应 200: %d %s", res.Code, res.Raw)
	}
	if got := events(); !strings.Contains(got, "auth_profiles_updated") {
		t.Fatalf("恢复出厂应广播 auth_profiles_updated:\n%s", got)
	}
}

// 预览与回执里的 auth: 行逐字相同（同一个函数）；文字没变是当前版本、变了是下一个版本；什么也不保存。
func TestWorkflowAuthREST_PreviewMatchesReceiptLine(t *testing.T) {
	e := newCfEnv(t)

	res := e.call("POST", waPath("/auth/preview"), map[string]any{"auth_rules": "  只做文档\r\n与分析 ", "auth_level": "L0"})
	if res.Code != http.StatusOK {
		t.Fatalf("预览应 200: %d %s", res.Code, res.Raw)
	}
	eff, _ := res.Body["effective"].(map[string]any)
	want := asyncmode.AuthLine(asyncmode.Profile{Name: "标准授权" + store.AuthCustomNameSuffix, Level: "L0", Rules: "只做文档 与分析"})
	if eff["line"] != want || res.Body["rules"] != "只做文档 与分析" || res.Body["level"] != "L0" || res.Body["rev"] != float64(1) ||
		res.Body["empty"] != false || res.Body["changed"] != true || res.Body["length"] != float64(len([]rune("只做文档 与分析"))) {
		t.Fatalf("预览应是回执里 auth: 行的样子、版本 1: %s", res.Raw)
	}
	// 预览什么也没保存。
	if a := waAuth(t, e.call("GET", waPath(""), nil)); a["rev"] != float64(0) || a["custom"] != false {
		t.Fatalf("预览不该保存: %v", a)
	}
	// 空规则：预览的是档位原文（恢复默认之后的样子），没有变化。
	empty := e.call("POST", waPath("/auth/preview"), map[string]any{"auth_rules": "   "})
	eff, _ = empty.Body["effective"].(map[string]any)
	if empty.Code != http.StatusOK || empty.Body["empty"] != true || empty.Body["changed"] != false || empty.Body["rev"] != float64(0) ||
		!strings.HasPrefix(eff["line"].(string), "auth: 标准授权 [L1] ") {
		t.Fatalf("空规则预览应是档位原文且无变化: %s", empty.Raw)
	}
	// 保存之后：文字没变 → 当前版本；改了 → 下一个版本；漏写等级沿用现有等级。
	e.call("PUT", waPath(""), map[string]any{"auth_rules": "第一版", "auth_level": "L0"})
	same := e.call("POST", waPath("/auth/preview"), map[string]any{"auth_rules": "第一版"})
	next := e.call("POST", waPath("/auth/preview"), map[string]any{"auth_rules": "第二版"})
	if same.Body["rev"] != float64(1) || same.Body["changed"] != false || same.Body["level"] != "L0" ||
		next.Body["rev"] != float64(2) || next.Body["changed"] != true || next.Body["level"] != "L0" {
		t.Fatalf("没变是当前版本、改了是下一个版本，等级沿用: same=%s next=%s", same.Raw, next.Raw)
	}
	// 只改等级也是下一个版本。
	if lv := e.call("POST", waPath("/auth/preview"), map[string]any{"auth_rules": "第一版", "auth_level": "L1"}); lv.Body["rev"] != float64(2) || lv.Body["changed"] != true {
		t.Fatalf("只改等级预览应是下一个版本: %s", lv.Raw)
	}
	// 选了别的档位：预览的「默认版本」跟着换。
	prof := e.call("POST", "/api/v1/auth-profiles", map[string]any{"name": "谨慎", "level": "L0", "rules": "只读分析，写入先问"})
	id := prof.Body["item"].(map[string]any)["id"]
	e.call("PUT", amPathFor(waWF), map[string]any{"profile_id": id})
	pv := e.call("POST", waPath("/auth/preview"), map[string]any{"auth_rules": ""})
	eff, _ = pv.Body["effective"].(map[string]any)
	if eff["name"] != "谨慎" || eff["line"] != asyncmode.AuthLine(asyncmode.Profile{Name: "谨慎", Level: "L0", Rules: "只读分析，写入先问"}) {
		t.Fatalf("预览的档位原文应跟着所选档位: %s", pv.Raw)
	}
}

func amPathFor(wf string) string { return "/api/v1/workflows/" + wf + "/async-mode" }

// 端到端：自定义授权出现在智能体真正读到的回执里，并在改动后补一次说明（只一次）；恢复默认后又回到档位原文。
func TestWorkflowAuthREST_CustomShowsUpInTheRealReceipt(t *testing.T) {
	e := newCfEnv(t)
	e.srv.store.RecordHookSeen(waWF, time.Now())
	if r := e.call("PUT", amPathFor(waWF), map[string]any{"enabled": true}); r.Code != http.StatusOK {
		t.Fatalf("开启失败: %d %s", r.Code, r.Raw)
	}
	args := map[string]any{"workflow_id": waWF, "title": "进度", "summary": "核对授权行", "project_directory": "/tmp/rm-auth-api", "wait": false}
	authLineOf := func(receipt string) string {
		for _, ln := range strings.Split(receipt, "\n") {
			if strings.HasPrefix(ln, "auth: ") {
				return ln
			}
		}
		return ""
	}
	defaultLine := asyncmode.AuthLine(asyncmode.Profile{Name: "标准授权", Level: "L1", Rules: authRulesOfDefault(t, e)})
	if got := authLineOf(e.agentTool(t, "interactive_feedback", args)); got != defaultLine {
		t.Fatalf("没自定义时回执里应是档位原文：\n got: %q\nwant: %q", got, defaultLine)
	}
	// 升级后没自定义的会话不该被补任何「授权已更新」说明。
	if rc := e.agentTool(t, "workflow_context", map[string]any{"action": "inbox", "workflow_id": waWF}); authLineOf(rc) != "" {
		t.Fatalf("没改过授权，工具回执不该补 auth: 说明：\n%s", rc)
	}

	// 用户在 Web 里自定义：智能体的下一次工具回执补一次说明（带新的 auth: 行），再下一次就没有了。
	res := e.call("PUT", waPath(""), map[string]any{"auth_rules": "只做文档与分析，其余先问", "auth_level": "L0"})
	customLine := "auth: 标准授权·自定义 [L0] 只做文档与分析，其余先问"
	if eff := waEffective(t, waAuth(t, res)); res.Code != http.StatusOK || eff["line"] != customLine {
		t.Fatalf("保存失败或生效行不对: %d %s", res.Code, res.Raw)
	}
	if rc := e.agentTool(t, "workflow_context", map[string]any{"action": "inbox", "workflow_id": waWF}); authLineOf(rc) != customLine {
		t.Fatalf("改动后下一次回执应补一次说明（新的 auth: 行）：\n%s", rc)
	}
	if rc := e.agentTool(t, "workflow_context", map[string]any{"action": "inbox", "workflow_id": waWF}); authLineOf(rc) != "" {
		t.Fatalf("说明只补一次：\n%s", rc)
	}
	if got := authLineOf(e.agentTool(t, "interactive_feedback", args)); got != customLine {
		t.Fatalf("回执头里的 auth: 行应是自定义的：\n got: %q\nwant: %q", got, customLine)
	}

	// 异步状态接口：生效的档位带「·自定义」、ID 仍是所选档位；标出有自定义与被覆盖的档位。
	v := amView(t, e.call("GET", amPathFor(waWF), nil))
	prof, _ := v["profile"].(map[string]any)
	baseProf, _ := v["base_profile"].(map[string]any)
	if v["auth_custom"] != true || prof["name"] != "标准授权·自定义" || prof["level"] != "L0" || baseProf["name"] != "标准授权" || prof["id"] != baseProf["id"] {
		t.Fatalf("异步状态应标出自定义: %v", v)
	}

	// 选别的档位：自定义依旧压过它，回执不变；换档位本身仍然被智能体知道（签名里有档位编号）。
	p2 := e.call("POST", "/api/v1/auth-profiles", map[string]any{"name": "谨慎", "level": "L0", "rules": "只读分析，写入先问"})
	id2 := p2.Body["item"].(map[string]any)["id"]
	e.call("PUT", amPathFor(waWF), map[string]any{"profile_id": id2})
	if got := authLineOf(e.agentTool(t, "interactive_feedback", args)); got != "auth: 谨慎·自定义 [L0] 只做文档与分析，其余先问" {
		t.Fatalf("自定义应压过所选档位（名称跟着档位换）：%q", got)
	}

	// 恢复默认：回到所选档位（谨慎）的原文，并补一次说明。
	e.call("PUT", waPath(""), map[string]any{"auth_rules": ""})
	back := "auth: 谨慎 [L0] 只读分析，写入先问"
	if rc := e.agentTool(t, "workflow_context", map[string]any{"action": "inbox", "workflow_id": waWF}); authLineOf(rc) != back {
		t.Fatalf("恢复默认后应补一次说明并回到档位原文：\n%s", rc)
	}
	if v := amView(t, e.call("GET", amPathFor(waWF), nil)); v["auth_custom"] != false {
		t.Fatalf("恢复默认后不该再标自定义: %v", v)
	}
}

// 回执用的是档位原文：升级后没自定义的会话，auth: 行与签名都与升级之前逐字一致。
func authRulesOfDefault(t *testing.T, e *cfEnv) string {
	t.Helper()
	res := e.call("GET", "/api/v1/auth-profiles", nil)
	items, _ := res.Body["items"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		if m["is_default"] == true {
			return m["rules"].(string)
		}
	}
	t.Fatalf("没有默认档位: %s", res.Raw)
	return ""
}

func TestAuthProfilesREST_FactoryReset(t *testing.T) {
	e := newCfEnv(t)
	list := e.call("GET", "/api/v1/auth-profiles", nil)
	limits, _ := list.Body["limits"].(map[string]any)
	factory, _ := limits["factory_rules"].(string)
	if factory != store.FactoryAuthProfileRules() || factory == "" || limits["factory_level"] != "L1" {
		t.Fatalf("limits 应带出厂文案与等级: %v", limits)
	}
	def := list.Body["items"].([]any)[0].(map[string]any)
	id := def["id"]

	// 改乱默认档：规则与等级都改了，名称改成别的。
	e.call("PUT", "/api/v1/auth-profiles/"+idPath(id), map[string]any{"name": "我的档", "level": "L0", "rules": "全部先问"})
	res := e.call("POST", "/api/v1/auth-profiles/"+idPath(id)+"/factory", nil)
	item, _ := res.Body["item"].(map[string]any)
	if res.Code != http.StatusOK || item["rules"] != factory || item["level"] != "L1" || item["name"] != "我的档" || item["is_default"] != true {
		t.Fatalf("恢复出厂应还原规则与等级、保留名称与默认标记: %d %s", res.Code, res.Raw)
	}
	// 非默认档位也能恢复；不存在的档位 404；坏编号 400。
	p2 := e.call("POST", "/api/v1/auth-profiles", map[string]any{"name": "谨慎", "level": "L0", "rules": "只读"})
	id2 := p2.Body["item"].(map[string]any)["id"]
	res = e.call("POST", "/api/v1/auth-profiles/"+idPath(id2)+"/factory", nil)
	if item, _ = res.Body["item"].(map[string]any); res.Code != http.StatusOK || item["rules"] != factory || item["level"] != "L1" || item["is_default"] != false {
		t.Fatalf("非默认档位也应能恢复: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", "/api/v1/auth-profiles/99999/factory", nil); res.Code != http.StatusNotFound {
		t.Fatalf("不存在的档位应 404: %d %s", res.Code, res.Raw)
	}
	if res := e.call("POST", "/api/v1/auth-profiles/abc/factory", nil); res.Code != http.StatusBadRequest {
		t.Fatalf("坏编号应 400: %d %s", res.Code, res.Raw)
	}
}

func idPath(id any) string { return fmt.Sprintf("%d", int(id.(float64))) }
