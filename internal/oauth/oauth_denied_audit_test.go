package oauth_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/oauth"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"gorm.io/gorm"
)

// #310：令牌端点的拒绝要进审计（带授权编号与原因代码），成功 / 撤销事件带授权编号与来源；
// 以及刷新路径上「库暂时出错」不能把授权弄坏。全部走真实 HTTP 路由，不碰内部函数。

// dClock 是可手动拨动的服务时钟（令牌过期、限频窗口都按它走）。
type dClock struct {
	mu  sync.Mutex
	now time.Time
}

func newDClock(t *testing.T) *dClock {
	t.Helper()
	c := &dClock{now: time.Now()}
	oauth.SetServiceClock(c.Now)
	t.Cleanup(func() { oauth.SetServiceClock(nil) })
	return c
}

func (c *dClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *dClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// details 返回某类审计事件的详情，新的在前。
func (r *regrantEnv) details(event string) []string {
	r.t.Helper()
	rows := r.auditEvents(event)
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Detail)
	}
	return out
}

// mustHave 断言 detail 同时含有 want 里的每一段。
func mustHave(t *testing.T, detail string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(detail, w) {
			t.Fatalf("审计详情 %q 里应含 %q", detail, w)
		}
	}
}

func postRevoke(t *testing.T, e *regrantEnv, token string) {
	t.Helper()
	form := url.Values{}
	form.Set("token", token)
	req := httptest.NewRequest(http.MethodPost, "/oauth/revoke", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("revoke %d %s", w.Code, w.Body.String())
	}
}

// newGrant 让同一个连接器再授权一次并换到令牌，返回新授权编号与令牌（extra 里可放 supersede 等）。
func (r *regrantEnv) newGrant(extra map[string]any) (grantID uint, access, refresh string) {
	r.t.Helper()
	code, res := r.decide(r.authorize(), extra)
	if code != http.StatusOK {
		r.t.Fatalf("批准失败 %d %v", code, res)
	}
	access, refresh = r.exchange(authCodeOf(r.t, res))
	for _, row := range r.credentials() {
		if row.OAuth != nil && row.OAuth.GrantID != r.oldGrantID && grantID < row.OAuth.GrantID {
			grantID = row.OAuth.GrantID
		}
	}
	if grantID == 0 {
		// 新授权已被后来的撤销拿走了凭据行：从批准审计的末尾取编号。
		d := r.details("oauth_consent_granted")
		if len(d) == 0 {
			r.t.Fatal("没有批准审计")
		}
		last := d[0][strings.LastIndex(d[0], "grant=#")+len("grant=#"):]
		for _, ch := range last {
			if ch < '0' || ch > '9' {
				break
			}
			grantID = grantID*10 + uint(ch-'0')
		}
	}
	return grantID, access, refresh
}

// ── 成功事件带授权编号 ──

func TestAuditDetails_SuccessEventsCarryGrantID(t *testing.T) {
	e := newRegrantEnv(t)
	id := "grant=#" + itoa(e.oldGrantID)

	if d := e.details("oauth_consent_granted"); len(d) != 1 || !strings.HasSuffix(d[0], " "+id) {
		t.Fatalf("批准审计的末尾应是授权编号 %q: %v", id, d)
	}
	if d := e.details("oauth_token_issued"); len(d) != 1 || d[0] != id {
		t.Fatalf("发令牌审计应只含授权编号 %q: %v", id, d)
	}
	postRefresh(t, e.engine, e.refresh, e.clientID, e.resource, http.StatusOK)
	if d := e.details("oauth_token_refresh"); len(d) != 1 || d[0] != id {
		t.Fatalf("刷新审计应只含授权编号 %q: %v", id, d)
	}
}

// ── 拒绝事件 ──

func TestDeniedAudit_RevokedGrantRefreshNamesGrantAndReason(t *testing.T) {
	e := newRegrantEnv(t)
	if code, body := e.rest(http.MethodDelete, "/api/v1/oauth/grants/"+itoa(e.oldGrantID), nil); code != http.StatusOK {
		t.Fatalf("撤销授权 %d %s", code, body)
	}
	postRefresh(t, e.engine, e.refresh, e.clientID, e.resource, http.StatusBadRequest)

	rows := e.auditEvents("oauth_token_denied")
	if len(rows) != 1 {
		t.Fatalf("应有 1 条拒绝审计，got %d", len(rows))
	}
	if rows[0].Result != "deny" {
		t.Fatalf("结果应为 deny，got %q", rows[0].Result)
	}
	mustHave(t, rows[0].Detail, "refresh_token", "reason=revoked", "grant=#"+itoa(e.oldGrantID), "revoked_at=")
	// 不含令牌、应用标识与访问令牌。
	for _, secret := range []string{e.refresh, e.access, e.clientID} {
		if strings.Contains(rows[0].Detail, secret) {
			t.Fatalf("拒绝审计不能含令牌 / 应用标识: %q", rows[0].Detail)
		}
	}
	// 同一授权同一原因一分钟内再来：只记第一条。
	postRefresh(t, e.engine, e.refresh, e.clientID, e.resource, http.StatusBadRequest)
	if n := len(e.auditEvents("oauth_token_denied")); n != 1 {
		t.Fatalf("同一类拒绝一分钟内应只记 1 条，got %d", n)
	}
}

func TestDeniedAudit_UnknownTokenIsThrottledAndCountsSuppressed(t *testing.T) {
	clk := newDClock(t)
	e := newRegrantEnv(t)
	unknown := strings.Repeat("x", 40)

	for i := 0; i < 3; i++ {
		postRefresh(t, e.engine, unknown+itoa(uint(i)), e.clientID, e.resource, http.StatusBadRequest)
	}
	d := e.details("oauth_token_denied")
	if len(d) != 1 {
		t.Fatalf("三次未知令牌应只记 1 条，got %d: %v", len(d), d)
	}
	mustHave(t, d[0], "refresh_token", "reason=unknown_token")
	if strings.Contains(d[0], "grant=") || strings.Contains(d[0], "suppressed=") {
		t.Fatalf("第一条不该带授权编号与压掉条数: %q", d[0])
	}

	clk.advance(61 * time.Second)
	postRefresh(t, e.engine, unknown+"9", e.clientID, e.resource, http.StatusBadRequest)
	d = e.details("oauth_token_denied")
	if len(d) != 2 {
		t.Fatalf("窗口过后应再记 1 条，got %d: %v", len(d), d)
	}
	mustHave(t, d[0], "reason=unknown_token", "suppressed=2")

	postRefresh(t, e.engine, unknown+"10", e.clientID, e.resource, http.StatusBadRequest)
	if n := len(e.auditEvents("oauth_token_denied")); n != 2 {
		t.Fatalf("新窗口内的下一次仍应被压掉，got %d", n)
	}
}

func TestDeniedAudit_ExpiryReasonsCarryDeadline(t *testing.T) {
	t.Run("absolute", func(t *testing.T) {
		clk := newDClock(t)
		e := newRegrantEnv(t)
		refresh := e.refresh
		// 每 25 天刷新一次：闲置期限（30 天）一直被顺延，第 100 天碰上绝对期限（90 天）。
		for i := 0; i < 3; i++ {
			clk.advance(25 * 24 * time.Hour)
			refresh = postRefresh(t, e.engine, refresh, e.clientID, e.resource, http.StatusOK)
		}
		clk.advance(25 * 24 * time.Hour)
		postRefresh(t, e.engine, refresh, e.clientID, e.resource, http.StatusBadRequest)
		d := e.details("oauth_token_denied")
		if len(d) != 1 {
			t.Fatalf("应有 1 条拒绝审计: %v", d)
		}
		mustHave(t, d[0], "reason=absolute_expired", "grant=#"+itoa(e.oldGrantID), "expired_at=")
	})
	t.Run("idle", func(t *testing.T) {
		clk := newDClock(t)
		e := newRegrantEnv(t)
		clk.advance(31 * 24 * time.Hour)
		postRefresh(t, e.engine, e.refresh, e.clientID, e.resource, http.StatusBadRequest)
		d := e.details("oauth_token_denied")
		if len(d) != 1 {
			t.Fatalf("应有 1 条拒绝审计: %v", d)
		}
		mustHave(t, d[0], "reason=idle_expired", "grant=#"+itoa(e.oldGrantID), "expired_at=")
	})
}

func TestDeniedAudit_MismatchReasons(t *testing.T) {
	e := newRegrantEnv(t)
	postRefresh(t, e.engine, e.refresh, "another-client", e.resource, http.StatusBadRequest)
	postRefresh(t, e.engine, e.refresh, e.clientID, "https://other.example.test/mcp", http.StatusBadRequest)
	d := e.details("oauth_token_denied")
	if len(d) != 2 {
		t.Fatalf("应有 2 条拒绝审计（原因不同不互相压）: %v", d)
	}
	id := "grant=#" + itoa(e.oldGrantID)
	mustHave(t, d[1], "reason=client_mismatch", id)
	mustHave(t, d[0], "reason=resource_mismatch", id)
	for _, row := range d {
		if strings.Contains(row, "another-client") || strings.Contains(row, "other.example.test") {
			t.Fatalf("拒绝审计不能含对方提交的标识: %q", row)
		}
	}
}

func TestDeniedAudit_CodeExchangeFailures(t *testing.T) {
	e := newRegrantEnv(t)

	// 授权码不存在：没有授权编号。
	postTokenPair(t, e.engine, "no-such-code", e.clientID, e.redirectURI, e.resource, e.verifier, http.StatusBadRequest)
	d := e.details("oauth_token_denied")
	if len(d) != 1 {
		t.Fatalf("应有 1 条: %v", d)
	}
	mustHave(t, d[0], "authorization_code", "reason=code_invalid")
	if strings.Contains(d[0], "grant=") || strings.Contains(d[0], "no-such-code") {
		t.Fatalf("未知授权码的拒绝审计不能带授权编号与授权码: %q", d[0])
	}

	// 验证码（PKCE）不对：知道是哪条授权。
	code, res := e.decide(e.authorize(), nil)
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	authCode := authCodeOf(t, res)
	postTokenPair(t, e.engine, authCode, e.clientID, e.redirectURI, e.resource, strings.Repeat("z", 43), http.StatusBadRequest)
	d = e.details("oauth_token_denied")
	if len(d) != 2 {
		t.Fatalf("应有 2 条: %v", d)
	}
	mustHave(t, d[0], "authorization_code", "reason=pkce_failed", "grant=#")
	if strings.Contains(d[0], strings.Repeat("z", 43)) || strings.Contains(d[0], authCode) {
		t.Fatalf("拒绝审计不能含验证码与授权码: %q", d[0])
	}
}

func TestDeniedAudit_CodeReplayNamesGrant(t *testing.T) {
	e := newRegrantEnv(t)
	code, res := e.decide(e.authorize(), nil)
	if code != http.StatusOK {
		t.Fatalf("批准失败 %d %v", code, res)
	}
	authCode := authCodeOf(t, res)
	e.exchange(authCode)
	postTokenPair(t, e.engine, authCode, e.clientID, e.redirectURI, e.resource, e.verifier, http.StatusBadRequest)
	d := e.details("oauth_code_replay")
	if len(d) != 1 || !strings.HasPrefix(d[0], "grant=#") {
		t.Fatalf("授权码重放审计应带授权编号: %v", d)
	}
}

func TestDeniedAudit_RefreshReplayNamesGrant(t *testing.T) {
	clk := newDClock(t)
	e := newRegrantEnv(t)
	postRefresh(t, e.engine, e.refresh, e.clientID, e.resource, http.StatusOK)
	clk.advance(11 * time.Second)
	postRefresh(t, e.engine, e.refresh, e.clientID, e.resource, http.StatusBadRequest)
	d := e.details("oauth_refresh_replay")
	if len(d) != 1 || d[0] != "grant=#"+itoa(e.oldGrantID) {
		t.Fatalf("刷新令牌重放审计应带授权编号: %v", d)
	}
}

// ── 撤销来源 ──

func TestRevokeAudit_AdminSource(t *testing.T) {
	e := newRegrantEnv(t)
	// 在凭据管理里删除 OAuth 授权创建的凭据，就是管理员撤销这条授权。
	if code, body := e.rest(http.MethodDelete, "/api/v1/credentials/"+itoa(e.oldCredID), nil); code != http.StatusOK {
		t.Fatalf("删除凭据 %d %s", code, body)
	}
	d := e.details("oauth_revoke")
	if len(d) != 1 || d[0] != "grant=#"+itoa(e.oldGrantID)+" source=admin" {
		t.Fatalf("管理员撤销审计 %v", d)
	}
}

func TestRevokeAudit_ConnectorSourceViaAccessAndRefreshToken(t *testing.T) {
	e := newRegrantEnv(t)

	// 访问令牌那一支。
	postRevoke(t, e, e.access)
	d := e.details("oauth_revoke")
	if len(d) != 1 || d[0] != "grant=#"+itoa(e.oldGrantID)+" source=connector" {
		t.Fatalf("连接器用访问令牌撤销的审计 %v", d)
	}
	postRevoke(t, e, e.access) // 已经撤销过：不重复记
	if n := len(e.auditEvents("oauth_revoke")); n != 1 {
		t.Fatalf("重复撤销不该重复记，got %d", n)
	}

	// 刷新令牌那一支：旧实现不写审计、也不停用凭据。
	newID, newAccess, newRefresh := e.newGrant(nil)
	postRevoke(t, e, newRefresh)
	d = e.details("oauth_revoke")
	if len(d) != 2 || d[0] != "grant=#"+itoa(newID)+" source=connector" {
		t.Fatalf("连接器用刷新令牌撤销的审计 %v", d)
	}
	if code, _ := e.tools(newAccess); code != http.StatusUnauthorized {
		t.Fatalf("撤销后访问令牌应失效，got %d", code)
	}
	g, err := e.st.GetOAuthGrant(t.Context(), newID)
	if err != nil || g == nil || g.RevokedAt == nil {
		t.Fatalf("授权应已撤销: %+v %v", g, err)
	}
	cred, err := e.st.GetCredential(t.Context(), g.CredentialID)
	if err != nil || cred == nil || cred.IsActive {
		t.Fatalf("凭据应已停用: %+v %v", cred, err)
	}
	postRevoke(t, e, newRefresh)
	if n := len(e.auditEvents("oauth_revoke")); n != 2 {
		t.Fatalf("重复撤销不该重复记，got %d", n)
	}
}

func TestRevokeAudit_SupersedeSource(t *testing.T) {
	e := newRegrantEnv(t)
	newID, _, _ := e.newGrant(map[string]any{"supersede": []uint{e.oldGrantID}})
	d := e.details("oauth_revoke")
	if len(d) != 1 || d[0] != "grant=#"+itoa(e.oldGrantID)+" source=supersede" {
		t.Fatalf("被取代的旧授权撤销审计 %v", d)
	}
	if s := e.details("oauth_grant_superseded"); len(s) != 1 || s[0] != "new=#"+itoa(newID)+" old=#"+itoa(e.oldGrantID)+" count=1" {
		t.Fatalf("取代审计应保持原样: %v", s)
	}
}

// 连接器刷新之后顺手拿「已被轮换掉的旧刷新令牌」调撤销接口（清理旧令牌是常见写法）：RFC 7009 对已失效的令牌要求回 200、什么都不做。
// 按刷新令牌查授权时，「上一枚」令牌也会命中（宽限期与重放检测要用它），撤销接口必须自己确认命中的是当前刷新令牌，
// 否则刷新之后刚签发的整条授权会被这次清理一并撤掉，连接器下次使用就只能「重新连接」（#314）。
func TestRevoke_RotatedOldRefreshTokenDoesNotRevokeLiveGrant(t *testing.T) {
	e := newRegrantEnv(t)

	alive := func(step string) {
		t.Helper()
		g, err := e.st.GetOAuthGrant(t.Context(), e.oldGrantID)
		if err != nil || g == nil || g.RevokedAt != nil {
			t.Fatalf("%s：授权应仍然有效: %+v %v", step, g, err)
		}
		cred, err := e.st.GetCredential(t.Context(), g.CredentialID)
		if err != nil || cred == nil || !cred.IsActive {
			t.Fatalf("%s：凭据应仍然启用: %+v %v", step, cred, err)
		}
		if n := len(e.auditEvents("oauth_revoke")); n != 0 {
			t.Fatalf("%s：旧令牌的撤销不该写审计，got %d", step, n)
		}
	}

	r1 := postRefresh(t, e.engine, e.refresh, e.clientID, e.resource, http.StatusOK) // 当前 = r1，上一枚 = 初始刷新令牌
	postRevoke(t, e, e.refresh)                                                      // 旧的：200，什么都不做
	alive("初始令牌被轮换掉之后")

	r2 := postRefresh(t, e.engine, r1, e.clientID, e.resource, http.StatusOK) // 连接继续可用：当前 = r2，上一枚 = r1
	postRevoke(t, e, r1)
	alive("r1 被轮换掉之后")

	postRevoke(t, e, r2) // 当前令牌：撤销生效，来源是连接器
	d := e.details("oauth_revoke")
	if len(d) != 1 || d[0] != "grant=#"+itoa(e.oldGrantID)+" source=connector" {
		t.Fatalf("用当前刷新令牌撤销的审计 %v", d)
	}
	if g, err := e.st.GetOAuthGrant(t.Context(), e.oldGrantID); err != nil || g == nil || g.RevokedAt == nil {
		t.Fatalf("用当前刷新令牌撤销后授权应已撤销: %+v %v", g, err)
	}
	if code, _ := rawRefresh(t, e, r2); code != http.StatusBadRequest {
		t.Fatalf("撤销后刷新应被拒，got %d", code)
	}
}

// ── 凭据列表的广播规则 ──

func TestRevokeBroadcastedElsewhere(t *testing.T) {
	cases := map[string]bool{
		"grant":                      true, // 旧版本写的详情：管理端发起
		"grant=#3 source=admin":      true,
		"grant=#3 source=supersede":  true,
		"grant=#3 source=connector":  false,
		"":                           false, // 旧版本连接器自己撤销时详情为空
		"grant=#3":                   false,
		"grant=#3 source=unexpected": false,
	}
	for detail, want := range cases {
		if got := oauth.RevokeBroadcastedElsewhere(detail); got != want {
			t.Errorf("RevokeBroadcastedElsewhere(%q) = %v, want %v", detail, got, want)
		}
	}
}

// ── 刷新路径上库暂时出错：不能把授权弄坏 ──

// injectFault 让 gorm 在指定模型的指定操作（query / create / update）上返回错误，模拟库暂时不可用；返回的开关为真时才注入。
func injectFault(t *testing.T, st *store.Store, op string, mdl any) *atomic.Bool {
	t.Helper()
	stmt := &gorm.Statement{DB: st.DB()}
	if err := stmt.Parse(mdl); err != nil {
		t.Fatal(err)
	}
	table := stmt.Schema.Table
	armed := &atomic.Bool{}
	fn := func(tx *gorm.DB) {
		if armed.Load() && tx.Statement.Table == table {
			_ = tx.AddError(errors.New("injected: database is locked"))
		}
	}
	name := "rm_test_fault_" + op + "_" + table
	var err error
	switch op {
	case "query":
		err = st.DB().Callback().Query().Before("gorm:query").Register(name, fn)
		t.Cleanup(func() { _ = st.DB().Callback().Query().Remove(name) })
	case "create":
		err = st.DB().Callback().Create().Before("gorm:create").Register(name, fn)
		t.Cleanup(func() { _ = st.DB().Callback().Create().Remove(name) })
	case "update":
		err = st.DB().Callback().Update().Before("gorm:update").Register(name, fn)
		t.Cleanup(func() { _ = st.DB().Callback().Update().Remove(name) })
	default:
		t.Fatalf("unknown op %q", op)
	}
	if err != nil {
		t.Fatal(err)
	}
	return armed
}

func rawRefresh(t *testing.T, e *regrantEnv, refresh string) (int, string) {
	t.Helper()
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refresh)
	form.Set("client_id", e.clientID)
	form.Set("resource", e.resource)
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestRefresh_StoreErrorsAreRetryableAndLeaveGrantUntouched(t *testing.T) {
	cases := map[string]struct {
		op     string
		mdl    any
		reason string
	}{
		"lookup":        {"query", &model.OAuthGrant{}, "reason=lookup_error"},
		"access_insert": {"create", &model.OAuthAccessToken{}, "reason=write_error"},
		"rotate":        {"update", &model.OAuthGrant{}, "reason=write_error"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newRegrantEnv(t)
			armed := injectFault(t, e.st, c.op, c.mdl)

			armed.Store(true)
			code, body := rawRefresh(t, e, e.refresh)
			armed.Store(false)
			// 库出错回 5xx（连接器会稍后重试），不是 400 invalid_grant（连接器会丢掉整套授权），也不把任何令牌交出去。
			if code != http.StatusInternalServerError || !strings.Contains(body, "server_error") {
				t.Fatalf("库出错应回 500 server_error，got %d %s", code, body)
			}
			if strings.Contains(body, "refresh_token") || strings.Contains(body, "access_token") {
				t.Fatalf("写库失败时不能把令牌交出去: %s", body)
			}
			if d := e.details("oauth_token_denied"); len(d) != 1 || !strings.Contains(d[0], c.reason) {
				t.Fatalf("应记一条 %s 的审计: %v", c.reason, d)
			}

			// 授权没受伤：同一枚刷新令牌仍然有效，换到的新令牌也能再用一轮。
			next := postRefresh(t, e.engine, e.refresh, e.clientID, e.resource, http.StatusOK)
			if next == "" || next == e.refresh {
				t.Fatalf("重试应拿到新刷新令牌: %q", next)
			}
			postRefresh(t, e.engine, next, e.clientID, e.resource, http.StatusOK)
		})
	}
}
