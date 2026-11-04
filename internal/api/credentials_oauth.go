package api

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/oauth"
)

// 「MCP 凭据管理」里的 OAuth 授权凭据（#286）。
//
// 连接器（ChatGPT / Claude 的自定义连接器等）每获得一次 OAuth 授权，Hub 就为它建一条隐藏凭据：
// 权限、主机授权、执行模式上限、有效期、来源限制和启停都存在这条记录上，每次调用重新读取。
// 所以让管理员在凭据管理页里改这条记录，就是改连接器的权限，并且立刻生效。
// 与手动令牌不同的只有三点：没有可查看 / 复制 / 重新生成的令牌（连接器持有的是它自己的访问令牌）、
// 「删除」的含义是撤销授权、「项目归档导出」不开放。

// oauthCredentialInfo 是列表 / 详情里 OAuth 授权凭据携带的来源信息。
type oauthCredentialInfo struct {
	GrantID    uint   `json:"grant_id"`
	ClientName string `json:"client_name"`
	// ClientKey 是「同一个应用」的不透明分组键（#294）：凭据列表据此把同一个应用的多条授权归到一起。
	ClientKey string   `json:"client_key"`
	Scopes    []string `json:"scopes"`
	GrantedAt string   `json:"granted_at"`
	// 刷新令牌的闲置到期与绝对到期；为空表示不限。到期后连接器需要重新授权。
	RefreshExpiresAt  *string `json:"refresh_expires_at"`
	AbsoluteExpiresAt *string `json:"absolute_expires_at"`
}

func newOAuthCredentialInfo(g model.OAuthGrant) *oauthCredentialInfo {
	format := func(t *time.Time) *string {
		if t == nil {
			return nil
		}
		s := t.Format(time.RFC3339)
		return &s
	}
	scopes := []string(g.Scopes)
	if scopes == nil {
		scopes = []string{}
	}
	return &oauthCredentialInfo{
		GrantID:           g.ID,
		ClientName:        g.ClientDisplayName,
		ClientKey:         oauth.ClientGroupKey(g.ClientID),
		Scopes:            scopes,
		GrantedAt:         g.CreatedAt.Format(time.RFC3339),
		RefreshExpiresAt:  format(g.RefreshExpiresAt),
		AbsoluteExpiresAt: format(g.AbsoluteExpiresAt),
	}
}

// oauthOwnedIDs 取出一批凭据里由 OAuth 授权创建的那些的编号。
func oauthOwnedIDs(creds []model.MCPCredential) []uint {
	var ids []uint
	for _, c := range creds {
		if c.IsOAuthOwned() {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// oauthNoTokenBody 是对「查看 / 重新生成 OAuth 授权凭据的令牌」的回答：它没有这样的令牌，要让它失效就撤销授权。
func oauthNoTokenBody() gin.H {
	return gin.H{
		"error": "OAuth 授权创建的凭据没有可查看或重新生成的令牌：连接器持有的是它自己的访问令牌。要让它失效，请撤销授权。",
		"code":  "oauth_credential_no_token",
	}
}

// revokeOAuthOwnedCredential 是对 OAuth 授权凭据执行「删除」的实现：撤销授权。
// 授权被标记撤销、访问令牌全部作废、凭据停用，连接器当前的会话被断开；凭据行留在库里（历史会话与审计仍引用它），
// 但不再出现在列表里。连接器想继续用，必须重新走一遍授权。
func (h *APIHandler) revokeOAuthOwnedCredential(c *gin.Context, cred *model.MCPCredential, grant *model.OAuthGrant) {
	ctx := c.Request.Context()
	if h.oauth != nil {
		// 与「OAuth 授权」页的撤销是同一条路径：同样写审计、同样通知终端模块断开该凭据的会话。
		if err := h.oauth.RevokeGrant(ctx, grant.ID); err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
	} else {
		// OAuth 服务当前没有启用（例如被环境变量关掉），但授权记录与凭据还在库里：按同样的步骤收尾，免得它们一直有效。
		if err := h.store.RevokeOAuthGrant(ctx, grant.ID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		_ = h.store.DeleteOAuthAccessTokensForGrant(ctx, grant.ID)
		_ = h.store.DeactivateCredential(ctx, cred.ID)
		h.terminal.MCPCredentialChanged(cred.ID, "oauth_revoke")
	}
	h.broker.Broadcast("credentials_updated", gin.H{"id": cred.ID, "action": "revoke"})
	c.JSON(http.StatusOK, gin.H{"status": "ok", "revoked_grant": grant.ID})
}
