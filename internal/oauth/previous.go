package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 同一个应用再次授权（#294）。
//
// 连接器（ChatGPT / Claude 的自定义连接器等）每走一遍授权，Hub 就新建一条授权加一条隐藏凭据，旧的并不会消失。
// 管理员在凭据管理里为旧凭据调好的主机、执行模式上限、限额、有效期、来源限制与权限，对新凭据一概不适用——
// 连接器改拿新令牌之后，那些设置「相当于失效」，凭据列表里同一个应用还会出现一串。
//
// 解决办法是在批准页上让管理员选两件事（都只认「同一个 client_id、还没撤销」的授权）：
//   - 沿用：新凭据以旧授权对应凭据「现在」的设置为底（inheritCredentialSettings）；
//   - 撤销旧授权：等**新授权真正发出令牌之后**才撤销（supersedeGrants）。不在批准那一刻撤销，是因为连接器可能批准了却一直没来取令牌
//     （生产上就出现过），那样新旧两边都不可用；等新令牌发出去再收旧的，最坏的结果只是旧的多留一会儿。

// previousGrantsMax 是授权页最多列出的旧授权条数：同一个应用重复授权很多次时，不让页面与请求体无限变长。
const previousGrantsMax = 20

// ErrInvalidPreviousGrant 表示「沿用 / 撤销」的目标不是这个应用名下还没撤销的授权。批准会失败、待决请求保留，用户可以重新选择。
var ErrInvalidPreviousGrant = errors.New("previous grant not found, already revoked, or belongs to another application")

// ClientGroupKey 把 client_id 变成一个不透明、稳定的分组键（SHA-256 前 8 字节的十六进制），给授权列表 / 凭据列表把「同一个应用」归到一起用。
// 不直接给 client_id：它在授权页之外没有用处，而列表只需要一个能比较相等的键。空 client_id 返回空串。
func ClientGroupKey(clientID string) string {
	if clientID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(clientID))
	return hex.EncodeToString(sum[:8])
}

// PreviousGrant 是授权页「你之前授权过这个应用」那一栏里的一条：旧授权与它对应凭据**现在**的设置（不是批准时的快照）。
type PreviousGrant struct {
	GrantID      uint    `json:"grant_id"`
	CredentialID uint    `json:"credential_id"`
	CreatedAt    string  `json:"created_at"`
	LastUsedAt   *string `json:"last_used_at"`
	// Live 为 false 表示连接器还没用授权码换过令牌（半成品授权）：它的设置只是批准页给的默认值，没有沿用的价值，但可以顺手清掉。
	Live     bool `json:"live"`
	IsActive bool `json:"is_active"`

	TerminalHosts   []string          `json:"terminal_hosts"`
	TerminalModeCap string            `json:"terminal_mode_cap"`
	Permissions     model.Permissions `json:"permissions"`
	ExpiresAt       *string           `json:"expires_at"`
	HasLimits       bool              `json:"has_limits"`
	AllowedCIDRs    int               `json:"allowed_cidr_count"`
	// WholeFS 为 true 表示这条凭据现在开着「允许整个文件系统」：它**不会**被沿用（开启它要刚刚重新验证密码并写审计，
	// 不能借批准页悄悄带过去），批准页据此提示管理员需要的话在凭据管理里重新开启。
	WholeFS bool `json:"whole_fs"`
}

// PreviousGrants 列出某个应用（client_id）名下还没撤销的授权，新的在前，最多 previousGrantsMax 条，附上它们对应凭据现在的设置。
// 凭据已经不存在的授权没有可展示、可沿用的东西，跳过。
func (s *Service) PreviousGrants(ctx context.Context, clientID string) ([]PreviousGrant, error) {
	out := []PreviousGrant{}
	if clientID == "" {
		return out, nil
	}
	grants, err := s.store.ListLiveOAuthGrantsForClient(ctx, clientID)
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		if len(out) >= previousGrantsMax {
			break
		}
		cred, err := s.store.GetCredential(ctx, g.CredentialID)
		if err != nil || cred == nil {
			continue
		}
		out = append(out, previousGrantView(g, cred))
	}
	return out, nil
}

func previousGrantView(g model.OAuthGrant, cred *model.MCPCredential) PreviousGrant {
	format := func(t *time.Time) *string {
		if t == nil {
			return nil
		}
		v := t.Format(time.RFC3339)
		return &v
	}
	hosts := append([]string{}, []string(cred.TerminalHosts)...)
	return PreviousGrant{
		GrantID: g.ID, CredentialID: g.CredentialID,
		CreatedAt: g.CreatedAt.Format(time.RFC3339), LastUsedAt: format(cred.LastUsedAt),
		Live: g.RefreshTokenHash != "", IsActive: cred.IsActive,
		TerminalHosts: hosts, TerminalModeCap: cred.TerminalModeCap,
		Permissions: cred.Permissions, ExpiresAt: format(cred.ExpiresAt),
		HasLimits: !cred.TerminalLimits.IsZero(), AllowedCIDRs: len(cred.AllowedCIDRs),
		WholeFS: model.EffectiveWholeFS(cred.Permissions, cred.TerminalLimits),
	}
}

// previousSelection 是批准时对「沿用 / 撤销」目标校验之后的结果。
type previousSelection struct {
	source     *model.OAuthGrant
	sourceCred *model.MCPCredential
	supersede  []uint
}

// resolvePrevious 校验批准请求里的 inherit_from / supersede：每一个都必须是 clientID 名下还没撤销的授权，
// 沿用目标还要有凭据。两者都没给返回 (nil, nil)；任何一个不合格整体失败（ErrInvalidPreviousGrant），不做任何修改。
func (s *Service) resolvePrevious(ctx context.Context, clientID string, inheritFrom uint, supersede []uint) (*previousSelection, error) {
	if inheritFrom == 0 && len(supersede) == 0 {
		return nil, nil
	}
	live, err := s.store.ListLiveOAuthGrantsForClient(ctx, clientID)
	if err != nil {
		return nil, err
	}
	byID := make(map[uint]*model.OAuthGrant, len(live))
	for i := range live {
		byID[live[i].ID] = &live[i]
	}
	sel := &previousSelection{}
	if inheritFrom != 0 {
		g := byID[inheritFrom]
		if g == nil {
			return nil, ErrInvalidPreviousGrant
		}
		cred, err := s.store.GetCredential(ctx, g.CredentialID)
		if err != nil {
			var ae *store.AppError
			if errors.As(err, &ae) && ae.Kind == store.ErrNotFound {
				return nil, ErrInvalidPreviousGrant
			}
			return nil, err
		}
		sel.source, sel.sourceCred = g, cred
	}
	seen := make(map[uint]bool, len(supersede))
	for _, id := range supersede {
		if seen[id] {
			continue
		}
		seen[id] = true
		if byID[id] == nil {
			return nil, ErrInvalidPreviousGrant
		}
		sel.supersede = append(sel.supersede, id)
	}
	return sel, nil
}

// inheritCredentialSettings 把旧凭据「现在」的设置复制到新凭据上。
//
// 复制：权限、可用主机、执行模式上限、令牌级限额、有效期（只复制还没到期的——复制一个已过期的日期只会让新授权一出生就失效）、
// 来源 IP 限制、备注。切片逐个复制，新旧凭据之间不共享底层数组。
// 不复制：令牌、名称、启停与使用统计（新凭据在签发令牌时才启用，统计从零开始）、绑定主机名与项目归档名单（OAuth 凭据本来就没有这两项）。
// 两处有意收紧，不让批准页成为「悄悄带过去」的途径：
//   - 「项目归档导出」权限位一律清掉（OAuth 凭据不开放它，凭据管理的更新接口也拒绝）；
//   - 「允许整个文件系统」开关一律清掉：开启它要刚刚重新验证过密码并写审计（见 model.TerminalLimits.AllowWholeFS），
//     批准页的终端解锁不是同一道门。旧凭据保留的允许目录名单（AllowedPaths）照常沿用——那是收紧而不是放开。
//
// hosts / modeCap 是批准页明确给出的值（hosts 非 nil、modeCap 非空）时以它们为准，否则沿用旧凭据的。
func inheritCredentialSettings(dst, src *model.MCPCredential, hosts []string, modeCap string, now time.Time) {
	dst.Permissions = src.Permissions
	dst.Permissions.Archive = false
	dst.Permissions = dst.Permissions.Normalized()

	if hosts != nil {
		dst.TerminalHosts = model.StringList(append([]string{}, hosts...))
	} else {
		dst.TerminalHosts = model.StringList(append([]string{}, []string(src.TerminalHosts)...))
	}
	if modeCap != "" {
		dst.TerminalModeCap = modeCap
	} else {
		dst.TerminalModeCap = src.TerminalModeCap
	}

	limits := src.TerminalLimits
	limits.AllowedDirs = append([]string(nil), limits.AllowedDirs...)
	limits.AllowedPaths = append([]string(nil), limits.AllowedPaths...)
	limits.AllowWholeFS = false
	dst.TerminalLimits = limits
	// 文件权限位要有文件访问范围才成立（见 TerminalLimits.AllowedPaths）。旧凭据的范围只靠「整个文件系统」撑着时，
	// 范围随开关一起没了，权限位也一并不沿用，免得留下一条「有文件权限、没有范围」的不自洽凭据。
	if dst.Permissions.TerminalFiles && !dst.TerminalLimits.HasFileScope() {
		dst.Permissions.TerminalFiles = false
		dst.Permissions = dst.Permissions.Normalized()
	}

	if src.ExpiresAt != nil && src.ExpiresAt.After(now) {
		t := *src.ExpiresAt
		dst.ExpiresAt = &t
	}
	dst.AllowedCIDRs = model.StringList(append([]string{}, []string(src.AllowedCIDRs)...))
	dst.Note = src.Note
}

// supersedeGrants 在新授权（newGrant）已经发出令牌之后撤销被它取代的旧授权。
// 每一条都重新核对「还没撤销、同一个应用、不是新授权自己」——批准到发令牌之间可能有人手动撤销了它或又授权了一次。
// 撤销走与管理端相同的路径（revokeGrantFrom：授权作废、访问令牌删除、凭据停用、断开它的会话、写 oauth_revoke 审计，来源记 source=supersede）；
// 单条失败不影响其余，也不影响新授权已经成功这件事。审计 oauth_grant_superseded 只记授权编号与条数，不含任何令牌与设置内容。
func (s *Service) supersedeGrants(ctx context.Context, newGrant *model.OAuthGrant, ids []uint) {
	var done []string
	for _, id := range ids {
		if id == newGrant.ID {
			continue
		}
		g, err := s.store.GetOAuthGrant(ctx, id)
		if err != nil || g == nil || g.RevokedAt != nil || g.ClientID != newGrant.ClientID {
			continue
		}
		if err := s.revokeGrantFrom(ctx, id, RevokeSourceSupersede); err != nil {
			continue
		}
		done = append(done, fmt.Sprintf("#%d", id))
	}
	if len(done) > 0 && s.audit != nil {
		s.audit(EventGrantSuperseded, "ok", fmt.Sprintf("new=#%d old=%s count=%d", newGrant.ID, strings.Join(done, ","), len(done)))
	}
}

// EventGrantSuperseded 是「新授权取代了同一个应用的旧授权」的审计事件名（与 terminal.EvOAuthGrantSuperseded 一致）。
const EventGrantSuperseded = "oauth_grant_superseded"
