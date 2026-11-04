package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/mcp"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/semantic"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 相关线索（#303 D，Q191 a）的 REST 与触发：设置页读写五项设置（只给网页登录的用户，V9；#304 加了会话汇报类的单独下限），
// 用户发消息的几条路径（回复待答复的会话、追加到会话、追加进收件箱）起后台计算并在算好后通知网页，系统消息不触发，发送从不等它。

const hintsPath = "/api/v1/search/hints"

func hintsOf(t *testing.T, res wiredResp) (enabled bool, max int, threshold float64, perHour int) {
	t.Helper()
	en, eok := res.Body["enabled"].(bool)
	m, mok := res.Body["max"].(float64)
	th, tok := res.Body["threshold"].(float64)
	ph, pok := res.Body["per_hour"].(float64)
	if res.Code != http.StatusOK || !eok || !mok || !tok || !pok {
		t.Fatalf("应 200 并带四项设置：%d %s", res.Code, res.Raw)
	}
	return en, int(m), th, int(ph)
}

func hintsAudits(t *testing.T, e *cfEnv) []model.AuditEvent {
	t.Helper()
	events, err := e.srv.store.ListAuditEvents(context.Background(), store.AuditFilter{Action: model.AuditSearchHints})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestSearchHintsREST_DefaultsRangesAndPartialUpdate(t *testing.T) {
	e := newCfEnv(t)

	res := e.call("GET", hintsPath, nil)
	if en, m, th, ph := hintsOf(t, res); !en || m != 3 || th != 0.6 || ph != 30 {
		t.Fatalf("默认应是 开 / 3 / 0.60 / 30：%s", res.Raw)
	}
	if res.Body["is_default"] != true {
		t.Fatalf("没改过 is_default 应为 true：%s", res.Raw)
	}
	if res.Body["agent_semantic"] != false {
		t.Fatalf("「允许智能体使用语义检索」默认关，要如实告诉设置页：%s", res.Raw)
	}
	def, _ := res.Body["defaults"].(map[string]any)
	if def["enabled"] != true || def["max"] != float64(3) || def["threshold"] != 0.6 || def["per_hour"] != float64(30) {
		t.Fatalf("应带默认值：%s", res.Raw)
	}
	lim, _ := res.Body["limits"].(map[string]any)
	maxLim, _ := lim["max"].(map[string]any)
	thrLim, _ := lim["threshold"].(map[string]any)
	phLim, _ := lim["per_hour"].(map[string]any)
	if maxLim["min"] != float64(1) || maxLim["max"] != float64(5) || thrLim["min"] != 0.3 || thrLim["max"] != 0.95 || phLim["min"] != float64(1) || phLim["max"] != float64(600) {
		t.Fatalf("应带取值范围 1–5 / 0.30–0.95 / 1–600：%s", res.Raw)
	}
	stats, _ := res.Body["stats"].(map[string]any)
	if stats == nil {
		t.Fatalf("应带统计：%s", res.Raw)
	}

	// 只改一项，其它不动
	res = e.call("PUT", hintsPath, map[string]any{"max": 5})
	if en, m, th, ph := hintsOf(t, res); !en || m != 5 || th != 0.6 || ph != 30 || res.Body["is_default"] != false {
		t.Fatalf("只改条数：%s", res.Raw)
	}
	res = e.call("PUT", hintsPath, map[string]any{"enabled": false, "threshold": 0.75, "per_hour": 12})
	if en, m, th, ph := hintsOf(t, res); en || m != 5 || th != 0.75 || ph != 12 {
		t.Fatalf("开关、阈值、小时上限一起改：%s", res.Raw)
	}
	// 持久化：重新读与库里一致
	if en, m, th, ph := hintsOf(t, e.call("GET", hintsPath, nil)); en || m != 5 || th != 0.75 || ph != 12 {
		t.Fatalf("读回的值应与刚改的一致")
	}
	cfg, err := e.srv.store.SearchHintsConfig(context.Background())
	if err != nil || cfg != (store.SearchHintsConfig{Enabled: false, Max: 5, Threshold: 0.75, SessionThreshold: 0.70, PerHour: 12}) {
		t.Fatalf("库里的值应与接口一致：%+v %v", cfg, err)
	}
	// 只把开关改回来也行（false → true 不被当成「没给」）
	if en, _, _, _ := hintsOf(t, e.call("PUT", hintsPath, map[string]any{"enabled": true})); !en {
		t.Fatal("enabled:true 应能改回开")
	}
}

// 会话汇报类线索的单独下限（#304，Q194 b）：默认 0.70，范围同全局下限 0.30–0.95，两个下限各管各的；
// 接口的当前值 / 默认值 / 范围、局部修改、越界拒绝、审计、重置都带上它。
func TestSearchHintsREST_SessionThreshold(t *testing.T) {
	e := newCfEnv(t)

	res := e.call("GET", hintsPath, nil)
	def, _ := res.Body["defaults"].(map[string]any)
	lim, _ := res.Body["limits"].(map[string]any)
	sLim, _ := lim["session_threshold"].(map[string]any)
	if res.Body["session_threshold"] != 0.7 || def["session_threshold"] != 0.7 || sLim["min"] != 0.3 || sLim["max"] != 0.95 {
		t.Fatalf("当前值与默认值应是 0.70，范围 0.30–0.95：%s", res.Raw)
	}

	// 只改会话类下限：全局下限与其它项不动，is_default 变 false
	res = e.call("PUT", hintsPath, map[string]any{"session_threshold": 0.82})
	if en, m, th, ph := hintsOf(t, res); !en || m != 3 || th != 0.6 || ph != 30 || res.Body["session_threshold"] != 0.82 || res.Body["is_default"] != false {
		t.Fatalf("只改会话类下限：%s", res.Raw)
	}
	// 只改全局下限：会话类下限保持（各管各的）
	res = e.call("PUT", hintsPath, map[string]any{"threshold": 0.9})
	if _, _, th, _ := hintsOf(t, res); th != 0.9 || res.Body["session_threshold"] != 0.82 {
		t.Fatalf("改全局下限不动会话类下限：%s", res.Raw)
	}
	cfg, err := e.srv.store.SearchHintsConfig(context.Background())
	if err != nil || cfg.Threshold != 0.9 || cfg.SessionThreshold != 0.82 {
		t.Fatalf("库里的值应与接口一致：%+v %v", cfg, err)
	}

	// 越界与类型不对：400 + 说明，什么都不改
	for name, v := range map[string]any{"太低": 0.29, "太高": 0.96, "零": 0, "负数": -0.7, "字符串": "0.7"} {
		res := e.call("PUT", hintsPath, map[string]any{"session_threshold": v})
		if res.Code != http.StatusBadRequest || res.str("error") == "" {
			t.Errorf("会话类下限%s应 400 并带说明：%d %s", name, res.Code, res.Raw)
		}
	}
	res = e.call("PUT", hintsPath, map[string]any{"session_threshold": 0.96})
	if !strings.Contains(res.str("error"), "会话汇报类") || !strings.Contains(res.str("error"), "0.30–0.95") {
		t.Errorf("越界的说明应点名「会话汇报类」并写出范围：%s", res.Raw)
	}
	if got, _ := e.srv.store.SearchHintsConfig(context.Background()); got.SessionThreshold != 0.82 || got.Threshold != 0.9 {
		t.Fatalf("坏请求不应改变设置：%+v", got)
	}

	// 审计只记被改项的新值
	var sawSession bool
	for _, ev := range hintsAudits(t, e) {
		var d map[string]any
		if err := json.Unmarshal([]byte(ev.Detail), &d); err != nil {
			t.Fatalf("detail 应是 JSON：%q %v", ev.Detail, err)
		}
		if len(d) == 1 && d["session_threshold"] == 0.82 {
			sawSession = true
		}
	}
	if !sawSession {
		t.Fatal("改会话类下限应留一条只含 session_threshold 新值的审计")
	}

	// 重置：回到 0.70 / 默认
	res = e.call("PUT", hintsPath, map[string]any{"reset": true})
	if res.Body["session_threshold"] != 0.7 || res.Body["threshold"] != 0.6 || res.Body["is_default"] != true {
		t.Fatalf("重置应回到 0.60 / 会话类 0.70：%s", res.Raw)
	}
}

func TestSearchHintsREST_RejectsBadBodiesWithoutChangingAnything(t *testing.T) {
	e := newCfEnv(t)
	e.call("PUT", hintsPath, map[string]any{"max": 4})

	for name, body := range map[string]any{
		"空对象":           map[string]any{},
		"只有无关字段":        map[string]any{"keyword_per_minute": 10},
		"开关写成字符串":       map[string]any{"enabled": "yes"},
		"条数写成字符串":       map[string]any{"max": "3"},
		"条数是小数":         map[string]any{"max": 2.5},
		"阈值写成字符串":       map[string]any{"threshold": "0.6"},
		"小时上限是小数":       map[string]any{"per_hour": 1.5},
		"null 不算给了值":    map[string]any{"enabled": nil, "reset": nil},
		"reset 为 false": map[string]any{"reset": false},
		"reset 与数值同给":   map[string]any{"reset": true, "max": 2},
		"条数为 0":         map[string]any{"max": 0},
		"条数超上限":         map[string]any{"max": 6},
		"阈值太低":          map[string]any{"threshold": 0.29},
		"阈值太高":          map[string]any{"threshold": 0.96},
		"小时上限为 0":       map[string]any{"per_hour": 0},
		"小时上限超上限":       map[string]any{"per_hour": 601},
		"合法项带着非法项":      map[string]any{"enabled": false, "per_hour": 0},
	} {
		res := e.call("PUT", hintsPath, body)
		if res.Code != http.StatusBadRequest || res.str("error") == "" {
			t.Errorf("%s 应 400 并带说明：%d %s", name, res.Code, res.Raw)
		}
	}
	// 说明里要写清范围
	res := e.call("PUT", hintsPath, map[string]any{"max": 6})
	if !strings.Contains(res.str("error"), "1–5") {
		t.Errorf("条数超上限的说明应写出范围：%s", res.Raw)
	}
	// 空请求体 / 不是 JSON
	res = wiredCall(e.srv, "PUT", hintsPath, nil, append([]string{"Content-Type", "application/json"}, e.auth...)...)
	if res.Code != http.StatusBadRequest {
		t.Errorf("空请求体应 400：%d %s", res.Code, res.Raw)
	}

	// 失败的请求什么也没改，也没留下审计（「合法项带着非法项」连合法的那项也不能写进去）
	if en, m, th, ph := hintsOf(t, e.call("GET", hintsPath, nil)); !en || m != 4 || th != 0.6 || ph != 30 {
		t.Fatalf("坏请求不应改变设置：%v %d %v %d", en, m, th, ph)
	}
	if n := len(hintsAudits(t, e)); n != 1 {
		t.Fatalf("只有最初那次成功的修改该留审计：%d", n)
	}
}

func TestSearchHintsREST_ResetRestoresDefaults(t *testing.T) {
	e := newCfEnv(t)
	e.call("PUT", hintsPath, map[string]any{"enabled": false, "max": 5, "threshold": 0.9, "per_hour": 500})

	res := e.call("PUT", hintsPath, map[string]any{"reset": true})
	if en, m, th, ph := hintsOf(t, res); !en || m != 3 || th != 0.6 || ph != 30 || res.Body["is_default"] != true {
		t.Fatalf("重置应回到 开 / 3 / 0.60 / 30：%s", res.Raw)
	}
	if en, m, th, ph := hintsOf(t, e.call("GET", hintsPath, nil)); !en || m != 3 || th != 0.6 || ph != 30 {
		t.Fatalf("重置后读到的应是默认值")
	}
	if res := e.call("PUT", hintsPath, map[string]any{"reset": true}); res.Code != http.StatusOK {
		t.Fatalf("重复重置应 200：%d %s", res.Code, res.Raw)
	}
}

func TestSearchHintsREST_AuditRecordsOnlyValuesOfWhatChanged(t *testing.T) {
	e := newCfEnv(t)
	e.call("PUT", hintsPath, map[string]any{"enabled": false})
	e.call("PUT", hintsPath, map[string]any{"max": 2, "threshold": 0.8, "per_hour": 10})
	e.call("PUT", hintsPath, map[string]any{"reset": true})

	events := hintsAudits(t, e)
	if len(events) != 3 {
		t.Fatalf("三次修改应有三条审计：%d", len(events))
	}
	seen := map[string]bool{}
	for _, ev := range events {
		if ev.ActorKind != "human" || ev.ScopeKind != "search" || ev.ScopeRef != "hints" || ev.ProjectID != 0 {
			t.Fatalf("审计主体 / 范围不对（应是网页用户对全局检索设置的修改）：%+v", ev)
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(ev.Detail), &d); err != nil {
			t.Fatalf("detail 应是 JSON：%q %v", ev.Detail, err)
		}
		switch {
		case len(d) == 1 && d["enabled"] == false:
			seen["enabled"] = true
		case len(d) == 3 && d["max"] == float64(2) && d["threshold"] == 0.8 && d["per_hour"] == float64(10):
			seen["numbers"] = true
		case len(d) == 1 && d["reset"] == true:
			seen["reset"] = true
		default:
			t.Fatalf("detail 只该记被修改项的新值（或 reset）：%v", d)
		}
	}
	if !seen["enabled"] || !seen["numbers"] || !seen["reset"] {
		t.Fatalf("三条审计的形状都应出现：%v", seen)
	}
}

// V9：智能体不能给自己改线索的开关与额度。匿名 401，MCP 令牌（环境变量 / 凭据库）403 + mcp_token_forbidden，且什么都没改。
func TestSearchHintsREST_OnlyForWebUsers(t *testing.T) {
	e := newCfEnv(t)
	routes := []struct {
		method string
		body   any
	}{
		{"GET", nil},
		{"PUT", map[string]any{"enabled": false}},
		{"PUT", map[string]any{"reset": true}},
	}
	tokens := map[string]string{"环境变量 MCP 令牌": wiredMCPToken, "凭据库令牌": e.cred}
	for _, rt := range routes {
		if res := wiredCall(e.srv, rt.method, hintsPath, rt.body); res.Code != http.StatusUnauthorized {
			t.Errorf("匿名 %s 应 401，实际 %d", rt.method, res.Code)
		}
		for name, tok := range tokens {
			res := wiredCall(e.srv, rt.method, hintsPath, rt.body, "Authorization", "Bearer "+tok)
			if res.Code != http.StatusForbidden || res.str("code") != "mcp_token_forbidden" {
				t.Errorf("%s %s 应 403 mcp_token_forbidden，实际 %d %s", name, rt.method, res.Code, res.Raw)
			}
		}
	}
	if en, m, th, ph := hintsOf(t, e.call("GET", hintsPath, nil)); !en || m != 3 || th != 0.6 || ph != 30 {
		t.Fatalf("被拒绝的调用不应改动设置：%v %d %v %d", en, m, th, ph)
	}
	if n := len(hintsAudits(t, e)); n != 0 {
		t.Fatalf("被拒绝的调用不应留下「修改相关线索」的审计：%d", n)
	}
}

// ---- 触发 ----

// hintQuerier 是语义检索的伪造器：记录每次调用，可以让它卡住直到放行，返回一条固定的「旧文档」命中。
type hintQuerier struct {
	mu      sync.Mutex
	calls   []semantic.QueryParams
	release chan struct{} // 非 nil 时，Query 要等它被关闭才返回
	hits    []semantic.QueryHit
}

func (f *hintQuerier) Query(ctx context.Context, p semantic.QueryParams) (*semantic.QueryResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, p)
	rel := f.release
	hits := f.hits
	f.mu.Unlock()
	if rel != nil {
		select {
		case <-rel:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &semantic.QueryResult{State: semantic.StateOK, Hits: hits}, nil
}

func (f *hintQuerier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

const apiHintText = "登录页的验收清单要再对一遍，顺便看看首屏闪烁的问题"

// hintsEnv 建一个有项目、两个工作流（wf-h 是用户发消息的这个，wf-old 里是被检索到的旧内容）、开了「允许智能体使用语义检索」并接上伪造器的环境。
func hintsEnv(t *testing.T) (*cfEnv, *hintQuerier) {
	t.Helper()
	e := newCfEnv(t)
	ctx := context.Background()
	st := e.srv.store
	for _, d := range []struct{ wf, dir string }{{"wf-h", "/code/h"}, {"wf-old", "/code/old"}} {
		if _, err := st.CreateFeedbackSession(ctx, store.CreateSessionInput{
			SessionID: "s-" + d.wf, WorkflowID: d.wf, EnvHostName: "h", ProjectDirectory: d.dir, Title: "t-" + d.wf, Summary: "会话摘要 " + d.wf,
		}); err != nil {
			t.Fatal(err)
		}
	}
	p, err := st.CreateProject(ctx, store.ProjectInput{Name: "项目 H", Slug: "h"})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/code/h", "/code/old"} {
		if _, err := st.AddProjectDir(ctx, p.ID, "h", dir, ""); err != nil {
			t.Fatal(err)
		}
	}
	yes := true
	if _, err := st.SetAgentSearchAccess(ctx, nil, &yes); err != nil {
		t.Fatal(err)
	}
	q := &hintQuerier{hits: []semantic.QueryHit{{
		SearchHit: store.SearchHit{Kind: store.SearchKindDoc, Ref: "7", Title: "登录页设计", Path: "design/login.md", WorkflowID: "wf-old", UpdatedAt: time.Now().Add(-48 * time.Hour)},
		Score:     0.83,
	}}}
	e.srv.handler.mcpServer.SetSemanticQuerier(q)
	return e, q
}

// settle 让 wf-h 的那一轮会话先走完并被智能体读走，之后用户的消息就只能进收件箱排队。
func (e *cfEnv) settle(t *testing.T, sessionID string) {
	t.Helper()
	if res := e.call("POST", "/api/v1/sessions/"+sessionID+"/submit", map[string]any{"response_text": "好"}); res.Code != http.StatusOK {
		t.Fatalf("提交回复：%d %s", res.Code, res.Raw)
	}
	if err := e.srv.store.MarkSessionConsumedByAI(context.Background(), sessionID); err != nil {
		t.Fatal(err)
	}
}

// hintStats 读后台线索计算的统计（做完一次计算记一次，不论有没有外发查询）。
func (e *cfEnv) hintStats() (total int, outcomes map[string]int) {
	st := e.srv.handler.mcpServer.HintStats()
	return st.Total, st.Outcomes
}

// waitHintRuns 等到后台线索计算累计做完了 n 次：测试按「做完一次再做下一步」推进，避免后台计算读到后面步骤才改的设置。
func (e *cfEnv) waitHintRuns(t *testing.T, n int) {
	t.Helper()
	waitFor(t, "后台线索计算做完 "+strconv.Itoa(n)+" 次", func() bool {
		total, _ := e.hintStats()
		return total >= n
	})
}

func sseCount(msgs []string, event, contains string) int {
	n := 0
	for _, m := range msgs {
		if strings.HasPrefix(m, "event: "+event+"\n") && strings.Contains(m, contains) {
			n++
		}
	}
	return n
}

func TestHintsTrigger_QueuedAppendGetsHintsAndTheWebIsTold(t *testing.T) {
	e, q := hintsEnv(t)
	e.settle(t, "s-wf-h")
	events := watchSSE(t, e.srv)

	res := e.call("POST", "/api/v1/workflows/wf-h/append", map[string]any{"response_text": apiHintText})
	if res.Code != http.StatusOK || res.str("type") != "queued" {
		t.Fatalf("应排进收件箱：%d %s", res.Code, res.Raw)
	}
	queued, _ := res.Body["queued"].(map[string]any)
	id := uint(queued["id"].(float64))

	var row *model.QueuedFeedback
	waitFor(t, "追加上有了线索", func() bool {
		r, err := e.srv.store.GetQueuedFeedback(context.Background(), id)
		if err != nil || r == nil || len(r.Hints) == 0 {
			return false
		}
		row = r
		return true
	})
	if len(row.Hints) != 1 || row.Hints[0].Kind != store.SearchKindDoc || row.Hints[0].Ref != "design/login.md" || row.Hints[0].Title != "登录页设计" {
		t.Fatalf("线索不对：%+v", row.Hints)
	}
	if row.HintsAt == nil {
		t.Fatal("应记下线索算好的时间")
	}
	if q.count() != 1 {
		t.Fatalf("一条消息只该外发一次语义查询：%d", q.count())
	}
	q.mu.Lock()
	p := q.calls[0]
	q.mu.Unlock()
	if p.Q != apiHintText || p.ProjectID == 0 {
		t.Fatalf("查询应带这条消息的文字与项目：%+v", p)
	}

	// 网页得到通知：发出时一次，算好后又一次（刷新这条追加）
	waitFor(t, "算好后又通知了一次网页", func() bool {
		return sseCount(events(), "queued_feedback_updated", `"id":`+uid(id)) >= 1
	})

	// 收件箱列表（REST）把线索也带出去，网页据此显示
	list := e.call("GET", "/api/v1/workflows/wf-h/inbox", nil)
	items, _ := list.Body["items"].([]any)
	if list.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("收件箱应有这一条：%d %s", list.Code, list.Raw)
	}
	item, _ := items[0].(map[string]any)
	hints, _ := item["hints"].([]any)
	if len(hints) != 1 || item["hints_at"] == nil {
		t.Fatalf("收件箱条目应带 hints 与 hints_at：%s", list.Raw)
	}
	h0, _ := hints[0].(map[string]any)
	if h0["kind"] != "doc" || h0["ref"] != "design/login.md" || h0["title"] != "登录页设计" {
		t.Fatalf("线索的字段：%v", h0)
	}
}

func TestHintsTrigger_ReplyToPendingSessionGetsHintsAndTheSessionIsBroadcast(t *testing.T) {
	e, q := hintsEnv(t)
	events := watchSSE(t, e.srv)

	res := e.call("POST", "/api/v1/sessions/s-wf-h/submit", map[string]any{"response_text": apiHintText})
	if res.Code != http.StatusOK {
		t.Fatalf("提交回复：%d %s", res.Code, res.Raw)
	}
	waitFor(t, "会话回复上有了线索", func() bool {
		s, err := e.srv.store.GetFeedbackSession(context.Background(), "s-wf-h")
		return err == nil && s != nil && len(s.ReplyHints) == 1
	})
	if q.count() != 1 {
		t.Fatalf("应外发一次语义查询：%d", q.count())
	}
	// 写线索不改会话的更新时间（网页按「不比本地旧」收下补丁）；会话被广播给网页，载荷里带着线索
	waitFor(t, "网页收到带线索的会话更新", func() bool {
		return sseCount(events(), "session_updated", `"reply_hints"`) >= 1
	})
}

func TestHintsTrigger_AppendIntoPendingSessionAlsoComputes(t *testing.T) {
	e, q := hintsEnv(t)
	res := e.call("POST", "/api/v1/workflows/wf-h/append", map[string]any{"response_text": apiHintText})
	if res.Code != http.StatusOK || res.str("type") != "session" {
		t.Fatalf("待答复的会话应直接收下这条：%d %s", res.Code, res.Raw)
	}
	waitFor(t, "会话回复上有了线索", func() bool {
		s, err := e.srv.store.GetFeedbackSession(context.Background(), "s-wf-h")
		return err == nil && s != nil && len(s.ReplyHints) == 1
	})
	if q.count() != 1 {
		t.Fatalf("应外发一次语义查询：%d", q.count())
	}
}

func TestHintsTrigger_ForcedInboxMessageComputes(t *testing.T) {
	// 工作流页「作为追加」/ 新建工作流的第一条消息走 ForceInbox：也是用户发的消息
	e, q := hintsEnv(t)
	st := e.srv.store
	if _, err := e.srv.handler.deliverWorkflowFeedback(context.Background(), "wf-h", workflowFeedbackInput{ResponseText: apiHintText, ForceInbox: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "收件箱里的消息有了线索", func() bool {
		var rows []model.QueuedFeedback
		if err := st.DB().Where("workflow_id = ?", "wf-h").Find(&rows).Error; err != nil {
			return false
		}
		return len(rows) == 1 && len(rows[0].Hints) == 1
	})
	if q.count() != 1 {
		t.Fatalf("应外发一次语义查询：%d", q.count())
	}
}

func TestHintsTrigger_SystemMessagesNeverCompute(t *testing.T) {
	e, q := hintsEnv(t)
	item := e.ask(t, "wf-h", "是否采用方案 A？这是一个足够长的确认项标题", "L1")
	if res := e.call("POST", cfBase("wf-h")+"/Q"+strconv.Itoa(item.Seq)+"/answer", map[string]any{"options": []string{"a"}}); res.Code != http.StatusOK {
		t.Fatalf("答复确认项：%d %s", res.Code, res.Raw)
	}
	if len(e.answerMessages(t, "wf-h")) == 0 {
		t.Fatal("确认项的答复应作为系统消息进收件箱")
	}
	time.Sleep(300 * time.Millisecond) // 后台计算若被误触发，这点时间足够它跑完
	if total, _ := e.hintStats(); total != 0 {
		t.Fatalf("确认项答复是系统消息，连后台计算都不该起：%d", total)
	}
	if q.count() != 0 {
		t.Fatalf("确认项答复是系统消息，不该触发线索计算：%d", q.count())
	}
}

func TestHintsTrigger_OffShortAndUnavailableSendsNormallyWithoutQuery(t *testing.T) {
	e, q := hintsEnv(t)
	e.settle(t, "s-wf-h") // 这一步提交的「好」本身是条短消息，也算一次后台计算
	e.waitHintRuns(t, 1)

	// 关掉：照常发出，不外发
	if res := e.call("PUT", hintsPath, map[string]any{"enabled": false}); res.Code != http.StatusOK {
		t.Fatal(res.Raw)
	}
	res := e.call("POST", "/api/v1/workflows/wf-h/append", map[string]any{"response_text": apiHintText})
	if res.Code != http.StatusOK || res.str("type") != "queued" {
		t.Fatalf("关掉线索不影响发送：%d %s", res.Code, res.Raw)
	}
	e.waitHintRuns(t, 2)

	// 打开，但消息太短
	e.call("PUT", hintsPath, map[string]any{"enabled": true})
	res = e.call("POST", "/api/v1/workflows/wf-h/append", map[string]any{"response_text": "继续"})
	if res.Code != http.StatusOK || res.str("type") != "queued" {
		t.Fatalf("短消息照常发送：%d %s", res.Code, res.Raw)
	}
	e.waitHintRuns(t, 3)

	// 「允许智能体使用语义检索」关了：照常发出，不外发
	no := false
	if _, err := e.srv.store.SetAgentSearchAccess(context.Background(), nil, &no); err != nil {
		t.Fatal(err)
	}
	res = e.call("POST", "/api/v1/workflows/wf-h/append", map[string]any{"response_text": apiHintText})
	if res.Code != http.StatusOK || res.str("type") != "queued" {
		t.Fatalf("开关关了照常发送：%d %s", res.Code, res.Raw)
	}
	e.waitHintRuns(t, 4)

	if q.count() != 0 {
		q.mu.Lock()
		first := q.calls[0].Q
		q.mu.Unlock()
		t.Fatalf("这三种情况都不该外发语义查询：%d（第一次查的是 %q）", q.count(), first)
	}
	if _, out := e.hintStats(); out[mcp.HintOutcomeShort] != 2 || out[mcp.HintOutcomeOff] != 1 || out[mcp.HintOutcomeAgentOff] != 1 {
		t.Fatalf("统计应分别记下 短 ×2（settle 的「好」与「继续」）、关闭 ×1、智能体语义关 ×1：%v", out)
	}
	var rows []model.QueuedFeedback
	if err := e.srv.store.DB().Where("workflow_id = ?", "wf-h").Find(&rows).Error; err != nil || len(rows) != 3 {
		t.Fatalf("三条消息都应在收件箱里：%d %v", len(rows), err)
	}
	for _, r := range rows {
		if len(r.Hints) != 0 || r.HintsAt != nil {
			t.Fatalf("没算线索就不该有线索：%+v", r)
		}
	}
}

// 发送从不等线索：语义检索卡住时，追加的 HTTP 请求照样立刻返回；放行后线索才补上。
func TestHintsTrigger_SendDoesNotWaitForTheSemanticQuery(t *testing.T) {
	e, q := hintsEnv(t)
	e.settle(t, "s-wf-h")
	release := make(chan struct{})
	q.mu.Lock()
	q.release = release
	q.mu.Unlock()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	start := time.Now()
	res := e.call("POST", "/api/v1/workflows/wf-h/append", map[string]any{"response_text": apiHintText})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("发送不该等语义查询：用了 %v", elapsed)
	}
	if res.Code != http.StatusOK || res.str("type") != "queued" {
		t.Fatalf("应排进收件箱：%d %s", res.Code, res.Raw)
	}
	queued, _ := res.Body["queued"].(map[string]any)
	id := uint(queued["id"].(float64))

	waitFor(t, "语义查询已经在后台发出", func() bool { return q.count() == 1 })
	if r, _ := e.srv.store.GetQueuedFeedback(context.Background(), id); r == nil || len(r.Hints) != 0 {
		t.Fatalf("查询还卡着，不该已经有线索：%+v", r)
	}
	close(release)
	released = true
	waitFor(t, "放行后线索补上", func() bool {
		r, err := e.srv.store.GetQueuedFeedback(context.Background(), id)
		return err == nil && r != nil && len(r.Hints) == 1
	})
}
