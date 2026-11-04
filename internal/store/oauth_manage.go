package store

import (
	"context"
	"fmt"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"gorm.io/gorm"
)

// 「MCP 凭据管理」页（#286）要管理的，不只是手动创建的令牌，还有 OAuth 授权自动创建的那批隐藏凭据：
// 连接器每拿到一次授权，Hub 就为它建一条隐藏凭据，权限、主机授权、有效期、来源限制和启停都存在这条记录上，
// 每次调用都会重新读取，所以管理员改了它，下一次调用就生效。这里提供「哪些凭据应当出现在管理页里」的单一口径。
//
// 判断「授权仍然有效」用两个条件：没被撤销，并且连接器已经用授权码换过令牌（RefreshTokenHash 非空）。
// 后者把「用户点了同意、但连接器一直没来换令牌」的半成品排除在外——它们没有任何访问能力，也不该出现在列表里。
const liveOAuthGrantWhere = "revoked_at IS NULL AND refresh_token_hash <> ''"

// credOAuthSourceColumn 是 MCPCredential.OAuthSource 在库里的列名。GORM 的默认命名把 OAuthSource 拆成 o_auth_source
// （不是直觉里的 oauth_source），线上的库就是这个名字；这里写死它，由 TestListManageableCredentialsIncludesLiveOAuthOnly 兜底。
const credOAuthSourceColumn = "o_auth_source"

// ListManageableCredentials 返回「MCP 凭据管理」页应当列出的全部凭据：
// 手动创建的（非隐藏），加上由 OAuth 授权创建且授权仍然有效的那些。其他隐藏凭据（授权已撤销、从未换过令牌）不在其中。
func (s *Store) ListManageableCredentials(ctx context.Context) ([]model.MCPCredential, error) {
	live := s.db.WithContext(ctx).Model(&model.OAuthGrant{}).Select("credential_id").Where(liveOAuthGrantWhere)
	var creds []model.MCPCredential
	err := s.db.WithContext(ctx).
		Where("hidden = ? OR hidden IS NULL OR ("+credOAuthSourceColumn+" = ? AND id IN (?))", false, model.CredentialSourceOAuth, live).
		Order("created_at ASC").Find(&creds).Error
	return creds, err
}

// GetCredentialIfManageable 按编号读取「MCP 凭据管理」里可见的凭据：非隐藏的，或由 OAuth 授权创建且授权仍然有效的。
// 第二个返回值是 OAuth 凭据对应的授权（普通凭据为 nil）。其余隐藏凭据一律按「未找到」处理。
//
// 令牌的查看与重新生成不走这里，仍用 GetCredentialIfVisible：OAuth 凭据里那串随机值只是占位，从不对外，也不能当 Bearer 用。
func (s *Store) GetCredentialIfManageable(ctx context.Context, id uint) (*model.MCPCredential, *model.OAuthGrant, error) {
	var cred model.MCPCredential
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&cred).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil, NewNotFoundError("credential not found")
	}
	if err != nil {
		return nil, nil, err
	}
	if !cred.Hidden {
		return &cred, nil, nil
	}
	if !cred.IsOAuthOwned() {
		return nil, nil, NewNotFoundError("credential not found")
	}
	grant, err := s.GetOAuthGrant(ctx, *cred.OAuthGrantID)
	if err != nil {
		return nil, nil, err
	}
	if grant == nil || grant.CredentialID != cred.ID || grant.RevokedAt != nil || grant.RefreshTokenHash == "" {
		return nil, nil, NewNotFoundError("credential not found")
	}
	return &cred, grant, nil
}

// OAuthGrantsByCredentialIDs 一次读出一批凭据对应的、仍然有效的 OAuth 授权，键是凭据编号；没有授权的凭据不在结果里。
func (s *Store) OAuthGrantsByCredentialIDs(ctx context.Context, ids []uint) (map[uint]model.OAuthGrant, error) {
	out := make(map[uint]model.OAuthGrant, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var grants []model.OAuthGrant
	if err := s.db.WithContext(ctx).Where("credential_id IN ?", ids).Where(liveOAuthGrantWhere).Find(&grants).Error; err != nil {
		return nil, err
	}
	for _, g := range grants {
		out[g.CredentialID] = g
	}
	return out, nil
}

// guardOAuthOwnedUpdate 在更新一把 OAuth 授权创建的凭据时，处理两个只对它成立的约束（更新载荷已经过 SanitizeCredentialUpdates）：
//
//   - host_name 对它没有意义（连接器不属于某台机器），而且保存 host_name 会触发对历史会话的回溯绑定，所以一律忽略；
//   - 「项目归档导出」不开放给 OAuth 连接器（运行时见 tools_project_archive.go 的拒绝），这里提前给出明确的错误，
//     而不是让管理员勾上之后，连接器在调用时才撞墙。
func guardOAuthOwnedUpdate(cred *model.MCPCredential, updates map[string]any) error {
	delete(updates, "host_name")
	if permVal, ok := updates["permissions"]; ok {
		if perms, isPerms := permVal.(model.Permissions); isPerms && perms.Archive {
			return NewInvalidInputError(oauthArchiveRefusal(cred))
		}
	}
	if v, ok := updates["archive_projects"]; ok {
		if list, isList := v.(model.UintList); isList && len(list) > 0 {
			return NewInvalidInputError(oauthArchiveRefusal(cred))
		}
	}
	return nil
}

func oauthArchiveRefusal(cred *model.MCPCredential) string {
	return fmt.Sprintf("OAuth 授权的客户端（凭据「%s」）不能使用「项目归档导出」；需要这项能力请新建一把普通令牌", cred.Name)
}
