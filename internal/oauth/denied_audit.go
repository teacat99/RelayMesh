package oauth

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 令牌端点拒绝与撤销来源的审计（#310）。
//
// #309 排查「连接器提示需要重新连接」时发现：令牌端点拒绝刷新 / 换码（400 invalid_grant 等）一律不写审计，
// 撤销事件的详情也只有「grant」——既看不出是哪条授权、因为什么被拒，也看不出是谁撤的，只能靠反代访问日志反推。
// 这里补齐三件事：
//   - 每次拒绝写一条 oauth_token_denied，详情是「换取方式 reason=原因代码 [grant=#授权编号] [期限时间点] [suppressed=N]」；
//   - 找不到授权的未知令牌 / 授权码任何人都能反复提交，所以按「换取方式 + 原因 + 授权」限频：一分钟内同一类只记第一条，
//     下一条带上被压掉的条数（suppressed=N），审计不会被刷满；
//   - 成功事件与撤销事件都带上授权编号，撤销事件还写明来源（admin 管理员 / supersede 新授权取代 / connector 连接器自己撤销）。
//
// 详情里只有授权编号、原因代码与时间点：不含令牌、授权码、验证码、应用名与来源地址。

// EventTokenDenied 是令牌端点拒绝一次刷新 / 换码的审计事件名（与 terminal.EvOAuthTokenDenied 一致）。
const EventTokenDenied = "oauth_token_denied"

// 令牌换取方式（详情的第一个词）。
const (
	grantTypeRefresh = "refresh_token"
	grantTypeCode    = "authorization_code"
)

// 拒绝原因代码（详情里的 reason=…）。新增原因时同步 docs/oauth.md 的「审计事件」小节。
const (
	denyUnknownToken     = "unknown_token"     // 刷新：没有任何授权持有这枚刷新令牌（从没发过，或已经比「上一枚」还旧）
	denyLookupError      = "lookup_error"      // 刷新：查库出错（不是令牌的问题，返回 5xx 让连接器稍后重试）
	denyWriteError       = "write_error"       // 刷新：写库出错（同上；不会把新令牌交给连接器，旧的刷新令牌仍然有效）
	denyRevoked          = "revoked"           // 刷新：授权已经被撤销
	denyClientMismatch   = "client_mismatch"   // 刷新 / 换码：client_id 或 redirect_uri 与授权时的不一致
	denyResourceMismatch = "resource_mismatch" // 刷新 / 换码：资源指示符与授权时的不一致（invalid_target）
	denyIdleExpired      = "idle_expired"      // 刷新：刷新令牌闲置到期
	denyAbsoluteExpired  = "absolute_expired"  // 刷新：达到绝对期限
	denyCodeInvalid      = "code_invalid"      // 换码：授权码不存在、已过期或已用过
	denyPKCEFailed       = "pkce_failed"       // 换码：code_verifier 校验失败
)

// 撤销来源（oauth_revoke 详情里的 source=…）。
const (
	RevokeSourceAdmin     = "admin"     // 管理员在设置里撤销授权，或删除了授权创建的凭据
	RevokeSourceSupersede = "supersede" // 批准新授权时勾选了「撤销旧授权」
	RevokeSourceConnector = "connector" // 连接器自己调用了 /oauth/revoke（RFC 7009）
)

const (
	denyAuditWindow = time.Minute
	denyGateMaxKeys = 1024
)

// denyGate 按键限频：一个窗口内同一个键只放行第一次，其余只计数，下次放行时一并报出被压掉的条数。
type denyGate struct {
	mu   sync.Mutex
	last map[string]time.Time
	held map[string]int
}

func newDenyGate() *denyGate {
	return &denyGate{last: make(map[string]time.Time), held: make(map[string]int)}
}

// allow 返回这一次要不要写审计；写的时候 suppressed 是同一个键上一条之后被压掉的条数。
func (g *denyGate) allow(key string, now time.Time) (ok bool, suppressed int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if at, seen := g.last[key]; seen && now.Sub(at) < denyAuditWindow {
		g.held[key]++
		return false, 0
	}
	suppressed = g.held[key]
	delete(g.held, key)
	g.last[key] = now
	if len(g.last) > denyGateMaxKeys {
		for k, at := range g.last {
			if now.Sub(at) >= denyAuditWindow {
				delete(g.last, k)
				delete(g.held, k)
			}
		}
	}
	return true, suppressed
}

// auditDenied 记一条令牌端点拒绝审计。grantID 为 0 表示没有找到对应的授权；extra 是可选的期限时间点之类的补充（不含机密）。
func (s *Service) auditDenied(grantType, reason string, grantID uint, extra string) {
	if s == nil || s.audit == nil || s.deny == nil {
		return
	}
	key := fmt.Sprintf("%s|%s|%d", grantType, reason, grantID)
	ok, suppressed := s.deny.allow(key, s.now())
	if !ok {
		return
	}
	s.audit(EventTokenDenied, "deny", denyDetail(grantType, reason, grantID, extra, suppressed))
}

func denyDetail(grantType, reason string, grantID uint, extra string, suppressed int) string {
	parts := []string{grantType, "reason=" + reason}
	if grantID != 0 {
		parts = append(parts, grantRef(grantID))
	}
	if extra != "" {
		parts = append(parts, extra)
	}
	if suppressed > 0 {
		parts = append(parts, fmt.Sprintf("suppressed=%d", suppressed))
	}
	return strings.Join(parts, " ")
}

// grantRef 是审计详情里指向一条授权的写法：grant=#12。
func grantRef(grantID uint) string { return fmt.Sprintf("grant=#%d", grantID) }

// timeRef 是审计详情里的时间点写法：key=2026-11-02T02:42:24Z（UTC，秒精度）。
func timeRef(key string, t time.Time) string { return key + "=" + t.UTC().Format(time.RFC3339) }

// revokeDetail 是 oauth_revoke 审计的详情：授权编号 + 来源。
func revokeDetail(grantID uint, source string) string {
	return grantRef(grantID) + " source=" + source
}

// RevokeBroadcastedElsewhere 判断一条 oauth_revoke 审计对应的凭据列表变化是否已经由别处广播过：
// 管理端发起的撤销（source=admin：API 处理函数自己广播）与被新授权取代（source=supersede：随后的
// oauth_grant_superseded 事件广播）不需要再广播一次；连接器自己撤销（source=connector）没有别的广播来源，要在审计钩子里广播，
// 否则打开着的凭据页要等下一次刷新才看到授权消失。旧版本只写「grant」，按管理端发起处理。
func RevokeBroadcastedElsewhere(detail string) bool {
	if detail == "grant" {
		return true
	}
	return strings.Contains(detail, "source="+RevokeSourceAdmin) || strings.Contains(detail, "source="+RevokeSourceSupersede)
}

// policy 读 OAuth 策略；读不出来（查库出错）时用默认值，而不是忽略错误后拿到全零的策略——
// 全零意味着访问令牌有效期 0、刷新令牌闲置期限 0 天：新签出的令牌当场过期，授权下次刷新就被判闲置到期、只能重新连接。
func (s *Service) policy(ctx context.Context) model.OAuthPolicy {
	p, err := s.store.GetOAuthPolicy(ctx)
	if err != nil {
		return model.DefaultOAuthPolicy()
	}
	return p
}
