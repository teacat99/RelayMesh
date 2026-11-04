package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 智能体检索开关 REST（#274）：登录用户读写两项开关，智能体令牌一律挡在外面（V9）。

const agentAccessPath = "/api/v1/search/agent-access"

func agentAccessOf(t *testing.T, res wiredResp) (keyword, semantic bool) {
	t.Helper()
	k, kok := res.Body["keyword"].(bool)
	s, sok := res.Body["semantic"].(bool)
	if res.Code != http.StatusOK || !kok || !sok {
		t.Fatalf("应 200 并带 keyword / semantic 两个布尔：%d %s", res.Code, res.Raw)
	}
	return k, s
}

func TestAgentSearchAccessREST_DefaultsAndPartialUpdate(t *testing.T) {
	e := newCfEnv(t)

	// 默认：全文开、语义关（语义每次查询都要把查询词外发，默认必须是关的）
	res := e.call("GET", agentAccessPath, nil)
	if k, s := agentAccessOf(t, res); !k || s {
		t.Fatalf("默认应为 全文=开 语义=关：%s", res.Raw)
	}

	// 只改一项，另一项不动
	res = e.call("PUT", agentAccessPath, map[string]any{"semantic": true})
	if k, s := agentAccessOf(t, res); !k || !s {
		t.Fatalf("只开语义：全文应保持开、语义应变开：%s", res.Raw)
	}
	res = e.call("PUT", agentAccessPath, map[string]any{"keyword": false})
	if k, s := agentAccessOf(t, res); k || !s {
		t.Fatalf("只关全文：语义应保持开：%s", res.Raw)
	}
	// 持久化：重新读得到的就是改完的值
	if k, s := agentAccessOf(t, e.call("GET", agentAccessPath, nil)); k || !s {
		t.Fatalf("读回的值应与刚改的一致")
	}
	st, err := e.srv.store.AgentSearchAccess(context.Background())
	if err != nil || st.Keyword || !st.Semantic {
		t.Fatalf("库里的值应与接口一致：%+v %v", st, err)
	}

	// 两项一起改
	res = e.call("PUT", agentAccessPath, map[string]any{"keyword": true, "semantic": false})
	if k, s := agentAccessOf(t, res); !k || s {
		t.Fatalf("两项一起改：%s", res.Raw)
	}
}

func TestAgentSearchAccessREST_RejectsBadBodiesWithoutChangingAnything(t *testing.T) {
	e := newCfEnv(t)
	e.call("PUT", agentAccessPath, map[string]any{"semantic": true})

	for name, body := range map[string]any{
		"空对象":        map[string]any{},
		"只有无关字段":     map[string]any{"enabled": true},
		"布尔写成字符串":    map[string]any{"keyword": "yes"},
		"布尔写成数字":     map[string]any{"semantic": 1},
		"null 不算给了值": map[string]any{"keyword": nil, "semantic": nil},
	} {
		res := e.call("PUT", agentAccessPath, body)
		if res.Code != http.StatusBadRequest || res.str("error") == "" {
			t.Errorf("%s 应 400 并带说明：%d %s", name, res.Code, res.Raw)
		}
	}
	// 不是 JSON
	res := wiredCall(e.srv, "PUT", agentAccessPath, nil, append([]string{"Content-Type", "application/json"}, e.auth...)...)
	if res.Code != http.StatusBadRequest {
		t.Errorf("空请求体应 400：%d %s", res.Code, res.Raw)
	}

	// 失败的请求什么也没改，也没留下审计
	if k, s := agentAccessOf(t, e.call("GET", agentAccessPath, nil)); !k || !s {
		t.Fatalf("坏请求不应改变开关")
	}
	events, err := e.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: model.AuditSearchAgentAccess})
	if err != nil || len(events) != 1 {
		t.Fatalf("只有最初那次成功的修改该留审计：%d %v", len(events), err)
	}
}

func TestAgentSearchAccessREST_AuditRecordsWhatChangedAndNothingElse(t *testing.T) {
	e := newCfEnv(t)
	e.call("PUT", agentAccessPath, map[string]any{"semantic": true})
	e.call("PUT", agentAccessPath, map[string]any{"keyword": false, "semantic": false})

	events, err := e.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: model.AuditSearchAgentAccess})
	if err != nil || len(events) != 2 {
		t.Fatalf("两次修改应有两条审计：%d %v", len(events), err)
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
		switch len(d) {
		case 1: // 第一次只给了 semantic
			if d["semantic"] != true {
				t.Fatalf("第一次只改了语义：%v", d)
			}
			seen["partial"] = true
		case 2: // 第二次两项都给了
			if d["keyword"] != false || d["semantic"] != false {
				t.Fatalf("第二次两项都关：%v", d)
			}
			seen["both"] = true
		default:
			t.Fatalf("detail 只该记被修改的开关：%v", d)
		}
	}
	if !seen["partial"] || !seen["both"] {
		t.Fatalf("两条审计的形状都应出现：%v", seen)
	}
}

// V9：智能体不能给自己开检索权限。匿名 401，MCP 令牌（环境变量 / 凭据库）403 + mcp_token_forbidden，且什么都没改。
func TestAgentSearchAccessREST_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	routes := []struct {
		method string
		body   any
	}{
		{"GET", nil},
		{"PUT", map[string]any{"semantic": true}},
		{"PUT", map[string]any{"keyword": false}},
	}
	tokens := map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred}
	for _, rt := range routes {
		if res := wiredCall(e.srv, rt.method, agentAccessPath, rt.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s 应 401，实际 %d", rt.method, res.Code)
		}
		for name, tok := range tokens {
			res := wiredCall(e.srv, rt.method, agentAccessPath, rt.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s %s 应 403 mcp_token_forbidden，实际 %d %s", name, rt.method, res.Code, res.Raw)
			}
		}
	}
	if k, s := agentAccessOf(t, e.call("GET", agentAccessPath, nil)); !k || s {
		t.Fatalf("被拒绝的调用不应改动开关（应仍是默认 全文=开 语义=关）")
	}
	if events, _ := e.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: model.AuditSearchAgentAccess}); len(events) != 0 {
		t.Fatalf("被拒绝的调用不应留下「修改开关」的审计：%d", len(events))
	}
}
