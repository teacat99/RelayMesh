package store

import (
	"context"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// oauthFixture 建一条授权 + 它的隐藏凭据。exchanged 表示连接器是否已用授权码换过令牌（RefreshTokenHash 非空）。
func oauthFixture(t *testing.T, st *Store, client string, exchanged bool) (*model.OAuthGrant, *model.MCPCredential) {
	t.Helper()
	ctx := context.Background()
	g := &model.OAuthGrant{ClientID: client, ClientDisplayName: client, Scopes: model.StringList{"exec"}}
	if err := st.CreateOAuthGrant(ctx, g); err != nil {
		t.Fatal(err)
	}
	cred := &model.MCPCredential{
		IsActive:        true,
		Permissions:     model.Permissions{Terminal: true},
		TerminalHosts:   model.StringList{"*"},
		TerminalModeCap: model.TerminalModeApprove,
	}
	if err := st.CreateHiddenOAuthCredential(ctx, g.ID, "OAuth: "+client, cred); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateOAuthGrantCredential(ctx, g.ID, cred.ID); err != nil {
		t.Fatal(err)
	}
	if exchanged {
		if err := st.UpdateOAuthGrantRefreshMeta(ctx, g.ID, "hash-"+client, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	return g, cred
}

func idsOf(list []model.MCPCredential) map[uint]bool {
	out := map[uint]bool{}
	for _, c := range list {
		out[c.ID] = true
	}
	return out
}

// 管理页的口径：手动凭据 + 授权仍有效的 OAuth 凭据。授权被撤销的、连接器从未来换过令牌的，都不在其中。
func TestListManageableCredentialsIncludesLiveOAuthOnly(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	manual := &model.MCPCredential{Name: "manual", Permissions: model.Permissions{Feedback: true}}
	if err := st.CreateCredential(ctx, manual); err != nil {
		t.Fatal(err)
	}
	_, live := oauthFixture(t, st, "live", true)
	_, pending := oauthFixture(t, st, "pending", false)
	revokedGrant, revoked := oauthFixture(t, st, "revoked", true)
	if err := st.RevokeOAuthGrant(ctx, revokedGrant.ID); err != nil {
		t.Fatal(err)
	}
	// 没有 oauth 来源的隐藏凭据（不该存在，但库里若有，管理页不能把它当 OAuth 凭据放出来）。
	stray := &model.MCPCredential{Name: "stray-hidden", Token: strings.Repeat("a1b2", 8), Hidden: true, IsActive: true}
	if err := st.db.Create(stray).Error; err != nil {
		t.Fatal(err)
	}

	list, err := st.ListManageableCredentials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := idsOf(list)
	if !got[manual.ID] || !got[live.ID] {
		t.Fatalf("手动凭据与有效的 OAuth 凭据应在列表里: %v", got)
	}
	for name, c := range map[string]*model.MCPCredential{"pending": pending, "revoked": revoked, "stray": stray} {
		if got[c.ID] {
			t.Fatalf("%s 不应出现在管理列表里: %v", name, got)
		}
	}
	if len(list) != 2 {
		t.Fatalf("应恰好 2 条，got %d", len(list))
	}

	// 原有的「可见凭据」口径不变：OAuth 凭据仍然是隐藏的。
	visible, _ := st.ListVisibleCredentials(ctx)
	if got := idsOf(visible); got[live.ID] || !got[manual.ID] {
		t.Fatalf("ListVisibleCredentials 不应把 OAuth 凭据放出来: %v", got)
	}
}

func TestGetCredentialIfManageable(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	manual := &model.MCPCredential{Name: "manual", Permissions: model.Permissions{Feedback: true}}
	if err := st.CreateCredential(ctx, manual); err != nil {
		t.Fatal(err)
	}
	g, live := oauthFixture(t, st, "live", true)
	_, pending := oauthFixture(t, st, "pending", false)

	if c, grant, err := st.GetCredentialIfManageable(ctx, manual.ID); err != nil || c == nil || grant != nil {
		t.Fatalf("手动凭据应可管理且没有授权: %v %v %v", c, grant, err)
	}
	c, grant, err := st.GetCredentialIfManageable(ctx, live.ID)
	if err != nil || c == nil || grant == nil || grant.ID != g.ID {
		t.Fatalf("有效的 OAuth 凭据应可管理并带出授权: %v %v %v", c, grant, err)
	}
	if _, _, err := st.GetCredentialIfManageable(ctx, pending.ID); err == nil {
		t.Fatal("连接器还没换过令牌的凭据不应可管理")
	}
	if err := st.RevokeOAuthGrant(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.GetCredentialIfManageable(ctx, live.ID); err == nil {
		t.Fatal("授权撤销后凭据不应再可管理")
	}
	if _, _, err := st.GetCredentialIfManageable(ctx, 99999); err == nil {
		t.Fatal("不存在的编号应报未找到")
	}
	// 令牌的查看 / 重新生成仍走 GetCredentialIfVisible：OAuth 凭据对它不可见。
	if _, err := st.GetCredentialIfVisible(ctx, live.ID); err == nil {
		t.Fatal("GetCredentialIfVisible 不应返回 OAuth 隐藏凭据")
	}
}

func TestOAuthGrantsByCredentialIDs(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	g1, c1 := oauthFixture(t, st, "one", true)
	_, c2 := oauthFixture(t, st, "two", false) // 没换过令牌：不算有效
	g3, c3 := oauthFixture(t, st, "three", true)
	if err := st.RevokeOAuthGrant(ctx, g3.ID); err != nil {
		t.Fatal(err)
	}

	m, err := st.OAuthGrantsByCredentialIDs(ctx, []uint{c1.ID, c2.ID, c3.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 1 || m[c1.ID].ID != g1.ID {
		t.Fatalf("只应带出有效授权: %v", m)
	}
	if m, err := st.OAuthGrantsByCredentialIDs(ctx, nil); err != nil || len(m) != 0 {
		t.Fatalf("空输入应返回空: %v %v", m, err)
	}
}

// OAuth 凭据的更新约束：host_name 被忽略（也不触发对历史会话的回溯绑定）；「项目归档导出」被拒绝；其余字段与普通凭据一样可改。
func TestUpdateOAuthOwnedCredentialGuards(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	_, cred := oauthFixture(t, st, "guard", true)

	// 一条没有凭据的历史会话：保存 host_name 本会把它回溯绑到这把凭据上。
	legacy := &model.FeedbackSession{ID: "legacy-1", WorkflowID: "wf", Status: "completed"}
	if err := st.db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}

	got, err := st.UpdateCredential(ctx, cred.ID, map[string]any{
		"host_name": "should-be-ignored",
		"note":      "edited",
		"permissions": map[string]any{
			"terminal": true, "terminal_compat": true,
		},
		"terminal_hosts":    []any{"RM-AAAA-BBBB-CCCC-DDDD"},
		"terminal_mode_cap": "readonly",
	})
	if err != nil {
		t.Fatalf("更新 OAuth 凭据: %v", err)
	}
	if got.HostName != "" {
		t.Fatalf("host_name 应被忽略: %q", got.HostName)
	}
	if got.Note != "edited" || !got.Permissions.TerminalCompat || got.TerminalModeCap != "readonly" ||
		len(got.TerminalHosts) != 1 || got.TerminalHosts[0] != "RM-AAAA-BBBB-CCCC-DDDD" {
		t.Fatalf("其余字段应照常更新: %#v", got)
	}
	if !got.Hidden || got.OAuthSource != model.CredentialSourceOAuth || got.OAuthGrantID == nil {
		t.Fatalf("来源标记不能被更新改掉: %#v", got)
	}
	var sess model.FeedbackSession
	if err := st.db.First(&sess, "id = ?", "legacy-1").Error; err != nil {
		t.Fatal(err)
	}
	if sess.CredentialID != nil && *sess.CredentialID != 0 {
		t.Fatalf("历史会话不应被回溯绑到 OAuth 凭据: %v", *sess.CredentialID)
	}

	for name, upd := range map[string]map[string]any{
		"archive 位":    {"permissions": map[string]any{"archive": true}},
		"archive 项目名单": {"archive_projects": []any{1}},
	} {
		if _, err := st.UpdateCredential(ctx, cred.ID, upd); err == nil || !strings.Contains(err.Error(), "项目归档导出") {
			t.Fatalf("%s 应被明确拒绝: %v", name, err)
		}
	}
	// 空名单不是授予：前端整条回传时会带着 archive_projects: []。
	if _, err := st.UpdateCredential(ctx, cred.ID, map[string]any{"archive_projects": []any{}, "hidden": true, "oauth": map[string]any{"grant_id": 1}}); err != nil {
		t.Fatalf("空的 archive_projects 与只读来源字段应被接受 / 忽略: %v", err)
	}

	// 普通凭据不受这两条约束影响：host_name 照常保存。
	manual := &model.MCPCredential{Name: "manual", Permissions: model.Permissions{Feedback: true}}
	if err := st.CreateCredential(ctx, manual); err != nil {
		t.Fatal(err)
	}
	m, err := st.UpdateCredential(ctx, manual.ID, map[string]any{"host_name": "wsl"})
	if err != nil || m.HostName != "wsl" {
		t.Fatalf("普通凭据的 host_name 应照常保存: %v %#v", err, m)
	}
}
