package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 智能体检索额度 REST（#303 C）：登录用户读写三个每分钟额度，智能体令牌一律挡在外面（V9）；
// 「语义合计」同时是语义检索「查询向量外发」的限速，改了要同步过去。

const agentQuotaPath = "/api/v1/search/agent-quota"

func quotaOf(t *testing.T, res wiredResp) (kw, sem, global int) {
	t.Helper()
	k, kok := res.Body["keyword_per_minute"].(float64)
	s, sok := res.Body["semantic_per_minute"].(float64)
	g, gok := res.Body["semantic_global_per_minute"].(float64)
	if res.Code != http.StatusOK || !kok || !sok || !gok {
		t.Fatalf("应 200 并带三个额度数字：%d %s", res.Code, res.Raw)
	}
	return int(k), int(s), int(g)
}

func quotaAudits(t *testing.T, e *cfEnv) []model.AuditEvent {
	t.Helper()
	events, err := e.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: model.AuditSearchAgentQuota})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestAgentSearchQuotaREST_DefaultsRangesAndPartialUpdate(t *testing.T) {
	e := newCfEnv(t)

	res := e.call("GET", agentQuotaPath, nil)
	if k, s, g := quotaOf(t, res); k != 60 || s != 6 || g != 30 {
		t.Fatalf("默认应是 60 / 6 / 30：%s", res.Raw)
	}
	if res.Body["is_default"] != true {
		t.Fatalf("没改过 is_default 应为 true：%s", res.Raw)
	}
	def, _ := res.Body["defaults"].(map[string]any)
	if def["keyword_per_minute"] != float64(60) || def["semantic_per_minute"] != float64(6) || def["semantic_global_per_minute"] != float64(30) {
		t.Fatalf("应带默认值：%s", res.Raw)
	}
	lim, _ := res.Body["limits"].(map[string]any)
	kwLim, _ := lim["keyword_per_minute"].(map[string]any)
	semLim, _ := lim["semantic_per_minute"].(map[string]any)
	glLim, _ := lim["semantic_global_per_minute"].(map[string]any)
	if kwLim["min"] != float64(1) || kwLim["max"] != float64(600) || semLim["max"] != float64(120) || glLim["max"] != float64(600) {
		t.Fatalf("应带取值范围 1–600 / 1–120 / 1–600：%s", res.Raw)
	}

	// 只改一项，其它不动
	res = e.call("PUT", agentQuotaPath, map[string]any{"keyword_per_minute": 150})
	if k, s, g := quotaOf(t, res); k != 150 || s != 6 || g != 30 {
		t.Fatalf("只改全文：%s", res.Raw)
	}
	if res.Body["is_default"] != false {
		t.Fatalf("改过之后 is_default 应为 false：%s", res.Raw)
	}
	res = e.call("PUT", agentQuotaPath, map[string]any{"semantic_per_minute": 20, "semantic_global_per_minute": 80})
	if k, s, g := quotaOf(t, res); k != 150 || s != 20 || g != 80 {
		t.Fatalf("语义两项一起改：%s", res.Raw)
	}
	// 持久化：重新读与库里一致
	if k, s, g := quotaOf(t, e.call("GET", agentQuotaPath, nil)); k != 150 || s != 20 || g != 80 {
		t.Fatalf("读回的值应与刚改的一致")
	}
	q, err := e.srv.store.AgentSearchQuota(context.Background())
	if err != nil || q != (store.AgentSearchQuota{KeywordPerMinute: 150, SemanticPerMinute: 20, SemanticGlobalPerMinute: 80}) {
		t.Fatalf("库里的值应与接口一致：%+v %v", q, err)
	}
}

func TestAgentSearchQuotaREST_RejectsBadBodiesWithoutChangingAnything(t *testing.T) {
	e := newCfEnv(t)
	e.call("PUT", agentQuotaPath, map[string]any{"keyword_per_minute": 100})

	for name, body := range map[string]any{
		"空对象":           map[string]any{},
		"只有无关字段":        map[string]any{"enabled": true},
		"数字写成字符串":       map[string]any{"keyword_per_minute": "100"},
		"小数":            map[string]any{"semantic_per_minute": 6.5},
		"null 不算给了值":    map[string]any{"keyword_per_minute": nil, "reset": nil},
		"reset 为 false": map[string]any{"reset": false},
		"reset 与数值同给":   map[string]any{"reset": true, "keyword_per_minute": 10},
		"全文为 0":         map[string]any{"keyword_per_minute": 0},
		"全文为负":          map[string]any{"keyword_per_minute": -1},
		"全文超上限":         map[string]any{"keyword_per_minute": 601},
		"语义单令牌超上限":      map[string]any{"semantic_per_minute": 121, "semantic_global_per_minute": 600},
		"语义合计超上限":       map[string]any{"semantic_global_per_minute": 601},
		"合计小于单令牌":       map[string]any{"semantic_per_minute": 50},
		"合法项带着非法项":      map[string]any{"keyword_per_minute": 300, "semantic_global_per_minute": 0},
	} {
		res := e.call("PUT", agentQuotaPath, body)
		if res.Code != http.StatusBadRequest || res.str("error") == "" {
			t.Errorf("%s 应 400 并带说明：%d %s", name, res.Code, res.Raw)
		}
	}
	// 说明里要写清范围与规则
	res := e.call("PUT", agentQuotaPath, map[string]any{"semantic_per_minute": 50})
	if !strings.Contains(res.str("error"), "不能小于") {
		t.Errorf("合计小于单令牌的说明应讲清规则：%s", res.Raw)
	}
	res = e.call("PUT", agentQuotaPath, map[string]any{"keyword_per_minute": 601})
	if !strings.Contains(res.str("error"), "1–600") {
		t.Errorf("超上限的说明应写出范围：%s", res.Raw)
	}
	// 不是 JSON / 空请求体
	res = wiredCall(e.srv, "PUT", agentQuotaPath, nil, append([]string{"Content-Type", "application/json"}, e.auth...)...)
	if res.Code != http.StatusBadRequest {
		t.Errorf("空请求体应 400：%d %s", res.Code, res.Raw)
	}

	// 失败的请求什么也没改，也没留下审计
	if k, s, g := quotaOf(t, e.call("GET", agentQuotaPath, nil)); k != 100 || s != 6 || g != 30 {
		t.Fatalf("坏请求不应改变额度：%d %d %d", k, s, g)
	}
	if n := len(quotaAudits(t, e)); n != 1 {
		t.Fatalf("只有最初那次成功的修改该留审计：%d", n)
	}
}

func TestAgentSearchQuotaREST_ResetRestoresDefaults(t *testing.T) {
	e := newCfEnv(t)
	e.call("PUT", agentQuotaPath, map[string]any{"keyword_per_minute": 300, "semantic_per_minute": 40, "semantic_global_per_minute": 200})

	res := e.call("PUT", agentQuotaPath, map[string]any{"reset": true})
	if k, s, g := quotaOf(t, res); k != 60 || s != 6 || g != 30 || res.Body["is_default"] != true {
		t.Fatalf("重置应回到 60 / 6 / 30：%s", res.Raw)
	}
	if k, s, g := quotaOf(t, e.call("GET", agentQuotaPath, nil)); k != 60 || s != 6 || g != 30 {
		t.Fatalf("重置后读到的应是默认值")
	}
	// 本来就是默认值时再重置也没问题（幂等）
	if res := e.call("PUT", agentQuotaPath, map[string]any{"reset": true}); res.Code != http.StatusOK {
		t.Fatalf("重复重置应 200：%d %s", res.Code, res.Raw)
	}
}

func TestAgentSearchQuotaREST_AuditRecordsOnlyValuesOfWhatChanged(t *testing.T) {
	e := newCfEnv(t)
	e.call("PUT", agentQuotaPath, map[string]any{"keyword_per_minute": 90})
	e.call("PUT", agentQuotaPath, map[string]any{"semantic_per_minute": 12, "semantic_global_per_minute": 40})
	e.call("PUT", agentQuotaPath, map[string]any{"reset": true})

	events := quotaAudits(t, e)
	if len(events) != 3 {
		t.Fatalf("三次修改应有三条审计：%d", len(events))
	}
	seen := map[string]bool{}
	for _, ev := range events {
		if ev.ActorKind != "human" || ev.ScopeKind != "search" || ev.ScopeRef != "agent" || ev.ProjectID != 0 {
			t.Fatalf("审计主体 / 范围不对（应是网页用户对全局检索设置的修改）：%+v", ev)
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(ev.Detail), &d); err != nil {
			t.Fatalf("detail 应是 JSON：%q %v", ev.Detail, err)
		}
		switch {
		case len(d) == 1 && d["keyword_per_minute"] == float64(90):
			seen["keyword"] = true
		case len(d) == 2 && d["semantic_per_minute"] == float64(12) && d["semantic_global_per_minute"] == float64(40):
			seen["semantic"] = true
		case len(d) == 1 && d["reset"] == true:
			seen["reset"] = true
		default:
			t.Fatalf("detail 只该记被修改项的新值（或 reset）：%v", d)
		}
	}
	if !seen["keyword"] || !seen["semantic"] || !seen["reset"] {
		t.Fatalf("三条审计的形状都应出现：%v", seen)
	}
}

// V9：智能体不能给自己加额度。匿名 401，MCP 令牌（环境变量 / 凭据库）403 + mcp_token_forbidden，且什么都没改。
func TestAgentSearchQuotaREST_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	routes := []struct {
		method string
		body   any
	}{
		{"GET", nil},
		{"PUT", map[string]any{"keyword_per_minute": 500}},
		{"PUT", map[string]any{"reset": true}},
	}
	tokens := map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred}
	for _, rt := range routes {
		if res := wiredCall(e.srv, rt.method, agentQuotaPath, rt.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s 应 401，实际 %d", rt.method, res.Code)
		}
		for name, tok := range tokens {
			res := wiredCall(e.srv, rt.method, agentQuotaPath, rt.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s %s 应 403 mcp_token_forbidden，实际 %d %s", name, rt.method, res.Code, res.Raw)
			}
		}
	}
	if k, s, g := quotaOf(t, e.call("GET", agentQuotaPath, nil)); k != 60 || s != 6 || g != 30 {
		t.Fatalf("被拒绝的调用不应改动额度：%d %d %d", k, s, g)
	}
	if n := len(quotaAudits(t, e)); n != 0 {
		t.Fatalf("被拒绝的调用不应留下「修改额度」的审计：%d", n)
	}
}

// 「语义合计」同时是语义检索「查询向量外发」的限速：保存时同步过去；只改别的项不动它；重置回到默认。
func TestAgentSearchQuotaREST_SyncsTheSemanticQueryLimiter(t *testing.T) {
	e := newCfEnv(t)
	ctl := e.srv.handler.semctl
	if got := ctl.QueriesPerMinute(); got != 30 {
		t.Fatalf("默认 30：%d", got)
	}
	e.call("PUT", agentQuotaPath, map[string]any{"semantic_global_per_minute": 77})
	if got := ctl.QueriesPerMinute(); got != 77 {
		t.Fatalf("保存合计 77 后查询向量外发的上限应是 77：%d", got)
	}
	e.call("PUT", agentQuotaPath, map[string]any{"keyword_per_minute": 200, "semantic_per_minute": 10})
	if got := ctl.QueriesPerMinute(); got != 77 {
		t.Fatalf("只改别的项不该动它：%d", got)
	}
	// 非法的修改不同步
	if res := e.call("PUT", agentQuotaPath, map[string]any{"semantic_global_per_minute": 5}); res.Code != http.StatusBadRequest {
		t.Fatalf("合计 5 < 单令牌 10 应 400：%d", res.Code)
	}
	if got := ctl.QueriesPerMinute(); got != 77 {
		t.Fatalf("失败的修改不该改动上限：%d", got)
	}
	e.call("PUT", agentQuotaPath, map[string]any{"reset": true})
	if got := ctl.QueriesPerMinute(); got != 30 {
		t.Fatalf("重置后应回到默认 30：%d", got)
	}
}

// 进程重启后：按库里存的合计额度建语义控制器，不是回到默认值。
func TestAgentSearchQuotaStartupAppliesTheStoredGlobalQuota(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	g := 55
	if _, err := st.SetAgentSearchQuota(context.Background(), store.AgentSearchQuotaPatch{SemanticGlobalPerMinute: &g}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ProjectID: "wired-proj", WebUsername: "admin", WebPassword: wiredPassword, JWTSecret: wiredJWTSecret, MCPToken: wiredMCPToken}
	srv := NewServer(cfg, st, nil)
	srv.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	})
	if got := srv.handler.semctl.QueriesPerMinute(); got != 55 {
		t.Fatalf("启动时应按库里的合计额度 55 建控制器：%d", got)
	}
}
