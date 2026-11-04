package oauth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"gorm.io/gorm"
)

func TestDenyGate(t *testing.T) {
	g := newDenyGate()
	t0 := time.Unix(1_700_000_000, 0)

	steps := []struct {
		key        string
		at         time.Duration
		wantOK     bool
		wantSupped int
	}{
		{"a", 0, true, 0},
		{"a", 10 * time.Second, false, 0},
		{"a", 59 * time.Second, false, 0},
		{"b", 59 * time.Second, true, 0},                 // 另一个键互不影响
		{"a", 61 * time.Second, true, 2},                 // 窗口过后放行，并报出被压掉的 2 条
		{"a", 62 * time.Second, false, 0},                // 新窗口重新计
		{"a", 61*time.Second + denyAuditWindow, true, 1}, // 再过一个窗口：报出 62s 那一条
	}
	for i, s := range steps {
		ok, supp := g.allow(s.key, t0.Add(s.at))
		if ok != s.wantOK || supp != s.wantSupped {
			t.Fatalf("step %d (%s +%v): got ok=%v suppressed=%d, want ok=%v suppressed=%d", i, s.key, s.at, ok, supp, s.wantOK, s.wantSupped)
		}
	}
}

func TestDenyGateBoundsMemory(t *testing.T) {
	g := newDenyGate()
	t0 := time.Unix(1_700_000_000, 0)
	for i := 0; i < denyGateMaxKeys+10; i++ {
		g.allow(fmt.Sprintf("k%d", i), t0)
	}
	// 窗口过去后再来一个新键：过期的键被清掉，表不会无限增长。
	g.allow("fresh", t0.Add(2*denyAuditWindow))
	if len(g.last) > 2 {
		t.Fatalf("过期的键应被清理，剩 %d 个", len(g.last))
	}
}

func TestDenyDetail(t *testing.T) {
	cases := []struct {
		name       string
		grantType  string
		reason     string
		grantID    uint
		extra      string
		suppressed int
		want       string
	}{
		{"未知令牌", grantTypeRefresh, denyUnknownToken, 0, "", 0, "refresh_token reason=unknown_token"},
		{"带授权与期限", grantTypeRefresh, denyIdleExpired, 7, "expired_at=2026-11-02T02:42:24Z", 0, "refresh_token reason=idle_expired grant=#7 expired_at=2026-11-02T02:42:24Z"},
		{"带压掉条数", grantTypeCode, denyPKCEFailed, 12, "", 3, "authorization_code reason=pkce_failed grant=#12 suppressed=3"},
	}
	for _, c := range cases {
		if got := denyDetail(c.grantType, c.reason, c.grantID, c.extra, c.suppressed); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := revokeDetail(5, RevokeSourceSupersede); got != "grant=#5 source=supersede" {
		t.Errorf("revokeDetail = %q", got)
	}
	if got := timeRef("revoked_at", time.Date(2026, 11, 2, 10, 42, 24, 0, time.FixedZone("x", 8*3600))); got != "revoked_at=2026-11-02T02:42:24Z" {
		t.Errorf("timeRef 应转成 UTC: %q", got)
	}
}

// 读策略出错时用默认值：旧写法忽略错误，拿到全零策略 → 令牌有效期 0、刷新令牌闲置期限 0 天，授权下次刷新就被判闲置到期。
func TestPolicyFallsBackToDefaultsWhenReadFails(t *testing.T) {
	ctx := context.Background()
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(config.LoadWithMode("stdio"), st, nil, nil)

	custom := model.OAuthPolicy{Enabled: true, AccessTokenTTLMinutes: 5, RefreshIdleDays: 7, RefreshAbsoluteDays: 14}
	if err := st.SaveOAuthPolicy(ctx, custom); err != nil {
		t.Fatal(err)
	}
	if got := svc.policy(ctx); got != custom {
		t.Fatalf("读得出来时应原样返回库里的策略: %+v", got)
	}

	stmt := &gorm.Statement{DB: st.DB()}
	if err := stmt.Parse(&model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	table := stmt.Schema.Table
	const name = "rm_test_policy_fault"
	if err := st.DB().Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(errors.New("injected: database is locked"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove(name) })

	got := svc.policy(ctx)
	if got != model.DefaultOAuthPolicy() {
		t.Fatalf("读出错时应是默认策略，got %+v", got)
	}
	if got.AccessTokenTTLMinutes <= 0 || got.RefreshIdleDays <= 0 || got.RefreshAbsoluteDays <= 0 {
		t.Fatalf("默认策略的期限必须都是正数: %+v", got)
	}
}
