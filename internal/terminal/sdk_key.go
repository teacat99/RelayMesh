package terminal

import (
	"context"
	"errors"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimver"
	"github.com/teacat99/RelayMesh/v2/internal/secure"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ---------- Hub 保管的 Cursor API Key（#384 二期，用户确认项 Q347 选 a）----------
//
// 谁都可以选择「Key 放在主机上」（垫片读文件 / 环境变量，Hub 完全不知道它）；这一节是另一条路：Key 放在 Hub 里，
// 运行启动时「一次性票据现取、只放内存」地送到主机上。
//   - 存放：密文放在 system_settings（store.TerminalSDKKeyKey），主密钥在数据目录的 master.key，与数据库分开
//     （见 internal/embedding 的 Vault，用途是 PurposeSDKKey）——只拿到数据库备份的人读不出 Key。
//     Web 上只有「设置 / 清除」两个动作：**任何接口都不回显 Key**，审计与日志里也没有它的任何部分（连长度都没有）。
//   - 送达：运行启动时 Hub 为这次运行签发一张票据（内存里只存摘要，3 分钟有效，兑换即销毁；票据上记着目标主机的机器码与预设，
//     只用于审计——兑换入口并不核对主机身份），命令行里只有票据与 Hub 地址，没有 Key；
//     主机上的垫片拿票据 POST <Hub 地址>/sdk/cursor/key 换到 Key，只放进内存。
//   - 兑换入口不要求登录（垫片没有 Hub 的登录身份），所以：所有失败（没有这张票据、过期、已用过、没保存 Key、Key 解不开）
//     都是同一个 401，响应里没有任何可以探测的差别，原因只写进审计；按来源地址限速；响应带 no-store。

const (
	// EvSDKKeySet / EvSDKKeyDelete：管理员在设置里保存 / 清除 Hub 保管的 Key。详情只写动作，绝不含 Key 的任何部分。
	EvSDKKeySet    = "sdk_key_set"
	EvSDKKeyDelete = "sdk_key_delete"
	// EvSDKKeyRedeem：垫片拿票据来兑换 Key（成功或被拒）。详情只写结果与原因代码、预设编号，机器码在机器码一列。
	EvSDKKeyRedeem = "sdk_key_redeem"

	// SDKKeyRoute 是兑换入口的路径；垫片把它接在 --key-url 后面（cmd/relaymesh-sdk-agent/keyticket.go 的 keyTicketPath，
	// 两处的一致由 TestSDKKeyRouteStaysInStepWithTheShim 对照）。
	SDKKeyRoute = "/sdk/cursor/key"

	sdkKeyTicketPurpose = "sdk-key"
	// sdkKeyTicketTTL 是票据的有效期：够命令在主机上启动（含排队），又短到泄露了也没多少可乘之机。
	// 「需批准」的主机上，批准晚于这个时间票据就过期了，垫片会说「票据被拒绝」，重新运行即可。
	sdkKeyTicketTTL = 3 * time.Minute
	// sdkKeyTicketMax 是同时未过期的票据数上限：每次运行一张，远用不到。
	sdkKeyTicketMax = 256
	// sdkKeyRedeemPerMinute 是兑换入口每个来源地址每分钟的次数（成败都算）。
	sdkKeyRedeemPerMinute = 30
)

var (
	errSDKKeyNotSet     = errors.New("Hub 还没有保存 Cursor API Key")
	errSDKKeyUnreadable = errors.New("Hub 保存的 Cursor API Key 解不开")
)

// SDKKeyVault 是 Hub 保管 SDK Key 用的保险库（api 里用 internal/embedding 的 Vault 实现：主密钥在数据目录的文件里）。
// 零值（Options.KeyVault 为 nil）表示这个 Hub 不能保管 Key。
type SDKKeyVault interface {
	// Available 报告有没有持久的数据目录可以放主密钥文件（内存数据库没有）。
	Available() bool
	Seal(plain string) (string, error)
	// Open 解开 Seal 的输出；密文被动过、主密钥丢了或被换了都返回错误（不区分原因）。
	Open(sealed string) (string, error)
}

// sdkKeyVaultBound 是 SDK Key 密文的绑定对象（写进密文的 AAD）：库里只有这一把 Cursor Key，固定值即可；
// 它与别的密文（比如嵌入服务的 Key）靠用途 embedding.PurposeSDKKey 隔开。
const sdkKeyVaultBound = "cursor-sdk"

type embeddingKeyVault struct{ v *embedding.Vault }

// NewSDKKeyVault 用数据目录里的主密钥文件（master.key，首次保存 Key 时才创建）造保险库；
// dir 为空（内存数据库）时 Available 为 false。与嵌入服务共用同一把主密钥文件、不同的用途。
func NewSDKKeyVault(dir string) SDKKeyVault { return embeddingKeyVault{embedding.NewVault(dir)} }

func (k embeddingKeyVault) Available() bool { return k.v.Available() }

func (k embeddingKeyVault) Seal(plain string) (string, error) {
	return k.v.SealFor(embedding.PurposeSDKKey, plain, sdkKeyVaultBound)
}

func (k embeddingKeyVault) Open(sealed string) (string, error) {
	return k.v.OpenFor(embedding.PurposeSDKKey, sealed, sdkKeyVaultBound)
}

func (h *Hub) sdkVaultOK() bool {
	return h.opts.KeyVault != nil && h.opts.KeyVault.Available()
}

// openSDKKey 读出并解开 Hub 保管的 Key。没保存返回 errSDKKeyNotSet；保存了但解不开返回 errSDKKeyUnreadable
// （这时仍带回保存时间）；其余是存储错误。返回的明文只该留在调用者的栈上，不得写进日志、审计或响应。
func (h *Hub) openSDKKey(ctx context.Context) (key string, savedAt time.Time, err error) {
	blob, at, ok, err := h.store.GetTerminalSDKKeyBlob(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	if !ok {
		return "", time.Time{}, errSDKKeyNotSet
	}
	if h.opts.KeyVault == nil {
		return "", at, errSDKKeyUnreadable
	}
	plain, oerr := h.opts.KeyVault.Open(blob)
	if oerr != nil || plain == "" {
		return "", at, errSDKKeyUnreadable
	}
	return plain, at, nil
}

// ---------- 视图 ----------

// SDKHubKeyView 是设置页看到的「Hub 保管的 Key」状态：永远没有 Key 本身，也没有它的任何片段
// （与 SDKKeyView 不同：那个是主机上的 Key 就绪情况，来自垫片的状态输出）。
type SDKHubKeyView struct {
	// Set：Hub 里保存了一把 Key。
	Set     bool       `json:"set"`
	SavedAt *time.Time `json:"saved_at,omitempty"`
	// Readable：保存的 Key 现在能解开（主密钥文件丢了或被换过就解不开，要重新设置一次）。只在 Set 时有意义。
	Readable bool `json:"readable"`
	// VaultOK：这个 Hub 有地方放主密钥（持久的数据目录）；为 false 时「设置」会被拒绝。
	VaultOK bool `json:"vault_ok"`
}

func (h *Hub) sdkKeyView(ctx context.Context) (SDKHubKeyView, error) {
	v := SDKHubKeyView{VaultOK: h.sdkVaultOK()}
	_, at, err := h.openSDKKey(ctx)
	switch {
	case err == nil:
		v.Set, v.Readable = true, true
	case errors.Is(err, errSDKKeyUnreadable):
		v.Set = true
	case errors.Is(err, errSDKKeyNotSet):
		return v, nil
	default:
		return v, err
	}
	v.SavedAt = &at
	return v, nil
}

// ---------- 保存 / 清除 ----------

// sdkKeyFresh 是保存 / 清除 Key 共用的刚解锁检查：令牌不够新就拒绝，并写一条（限流的）拒绝审计。
func (h *Hub) sdkKeyFresh(c *gin.Context, event, message string) bool {
	return h.requireFresh(c, freshDenial{
		Message: message,
		Audit: func(actor, ip string) {
			h.audit.recordLimited(c.Request.Context(), actor, auditEvent{
				Event: event, Result: ResultDeny, Actor: actor, IP: ip, ActorKind: ActorHuman,
				Detail: "denied: unlock token not fresh",
			})
		},
	})
}

type sdkKeyRequest struct {
	Key string `json:"key"`
}

// handleSDKKeyPut 保存（或替换）Hub 保管的 Key（刚解锁 + 审计）。成功后返回与设置页 GET 相同的内容（只有状态，没有 Key）。
func (h *Hub) handleSDKKeyPut(c *gin.Context) {
	ctx := c.Request.Context()
	if !h.sdkKeyFresh(c, EvSDKKeySet, "保存 Hub 保管的 Key 需要重新输入一次密码确认") {
		return
	}
	var req sdkKeyRequest
	if !bindJSON(c, &req) {
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Key 不能为空", "code": "bad_request"})
		return
	}
	if err := sdkshimver.CheckKeyShape(key); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Key " + err.Error(), "code": "bad_request"})
		return
	}
	if !h.sdkVaultOK() {
		c.JSON(http.StatusConflict, gin.H{
			"error": "这个 Hub 没有持久的数据目录，没法安全地保管 Key（改用主机上的 Key 文件即可）",
			"code":  "vault_unavailable",
		})
		return
	}
	sealed, err := h.opts.KeyVault.Seal(key)
	if err != nil {
		log.Printf("[terminal] 密封 SDK Key 失败：%v", err)
		h.fail(c, err)
		return
	}
	if err := h.store.SetTerminalSDKKeyBlob(ctx, sealed); err != nil {
		log.Printf("[terminal] 保存 SDK Key 失败：%v", err)
		h.fail(c, err)
		return
	}
	h.audit.record(ctx, auditEvent{
		Event: EvSDKKeySet, Actor: subjectOf(c), IP: c.ClientIP(), ActorKind: ActorHuman, Detail: "saved",
	})
	h.writeSDKSettingsBody(c, http.StatusOK)
}

// handleSDKKeyDelete 清除 Hub 保管的 Key（刚解锁 + 审计）；没保存过也算成功。尚未兑换的票据一并作废。
func (h *Hub) handleSDKKeyDelete(c *gin.Context) {
	ctx := c.Request.Context()
	if !h.sdkKeyFresh(c, EvSDKKeyDelete, "清除 Hub 保管的 Key 需要重新输入一次密码确认") {
		return
	}
	if err := h.store.DeleteTerminalSDKKeyBlob(ctx); err != nil {
		log.Printf("[terminal] 清除 SDK Key 失败：%v", err)
		h.fail(c, err)
		return
	}
	h.sdkKeyTickets.RevokeAll()
	h.audit.record(ctx, auditEvent{
		Event: EvSDKKeyDelete, Actor: subjectOf(c), IP: c.ClientIP(), ActorKind: ActorHuman, Detail: "deleted",
	})
	h.writeSDKSettingsBody(c, http.StatusOK)
}

// ---------- 票据：签发与兑换 ----------

// issueSDKKeyTicket 为一次运行签发取 Key 的票据，票据上记着目标主机与预设（只用于审计）。Hub 没保存 Key 或保存的解不开时不签发
// （errSDKKeyNotSet / errSDKKeyUnreadable），让运行在启动前就说清楚原因，而不是等垫片在主机上碰壁。
func (h *Hub) issueSDKKeyTicket(ctx context.Context, machineCode, bind string) (string, error) {
	return h.issueSDKKeyTicketFor(ctx, machineCode, bind, sdkKeyTicketTTL)
}

// issueSDKKeyTicketFor 与 issueSDKKeyTicket 相同，只是有效期由调用方定（「需批准」的主机上要把等批准的时间算进去，见 sdkKeyTicketTTLFor）。
func (h *Hub) issueSDKKeyTicketFor(ctx context.Context, machineCode, bind string, ttl time.Duration) (string, error) {
	if _, _, err := h.openSDKKey(ctx); err != nil {
		return "", err
	}
	return h.sdkKeyTickets.Issue(sdkKeyTicketPurpose, machineCode, bind, ttl)
}

// sdkKeyTicketTTLFor 是给这台主机的一次运行签发票据的有效期：自动执行的主机上命令马上下发，sdkKeyTicketTTL 足够；
// 「需批准」的主机上，命令要等人批准（最长 execApprovalTTL）才下发，票据得撑过这段等待，不然批准晚了几分钟 Key 就取不到了。
// 票据一次有效、只认 Hub 自己签发的，命令在批准之前只在 Hub 内存里（落库的是脱敏副本）；票据上记着目标主机与预设，
// 兑换时写进审计（兑换入口不认主机身份，所以「记着」不等于「限定只有这台主机能兑换」）。多留几分钟不会多出什么口子。
func sdkKeyTicketTTLFor(host *model.TerminalHost) time.Duration {
	if host != nil && effectiveMode(host.ExecMode, "") == model.TerminalModeApprove {
		return sdkKeyTicketTTL + execApprovalTTL
	}
	return sdkKeyTicketTTL
}

func sdkKeyBindDetail(bind string) string {
	if bind == "" {
		return ""
	}
	return " preset=" + bind
}

// redeemSDKKey 兑换一张票据；失败一律只返回 false（调用方统一回 401），原因只进审计。
func (h *Hub) redeemSDKKey(ctx context.Context, ticket, ip string) (string, bool) {
	deny := func(machine, bind, why string) (string, bool) {
		h.audit.recordLimited(ctx, ip, auditEvent{
			Event: EvSDKKeyRedeem, Result: ResultDeny, Actor: "system", IP: ip, MachineCode: machine, ActorKind: ActorSystem,
			Detail: "denied: " + why + sdkKeyBindDetail(bind),
		})
		return "", false
	}
	info, ok := h.sdkKeyTickets.Redeem(ticket, sdkKeyTicketPurpose)
	if !ok {
		return deny("", "", "ticket invalid, expired or already used")
	}
	key, _, err := h.openSDKKey(ctx)
	switch {
	case err == nil:
	case errors.Is(err, errSDKKeyNotSet):
		return deny(info.Subject, info.Bind, "no key saved")
	case errors.Is(err, errSDKKeyUnreadable):
		return deny(info.Subject, info.Bind, "key unreadable")
	default:
		log.Printf("[terminal] 兑换 SDK Key 票据时读存储失败：%v", err)
		return deny(info.Subject, info.Bind, "store error")
	}
	h.audit.record(ctx, auditEvent{
		Event: EvSDKKeyRedeem, Actor: "system", IP: ip, MachineCode: info.Subject, ActorKind: ActorSystem,
		Detail: "redeemed" + sdkKeyBindDetail(info.Bind),
	})
	return key, true
}

func (h *Hub) mountSDKKey(engine *gin.Engine) {
	engine.POST(SDKKeyRoute, h.handleSDKKeyRedeem)
}

// handleSDKKeyRedeem 是垫片兑换 Key 的入口：票据在 Authorization: Bearer 头里，请求体为空；成功回 200 {"key": "…"}。
// 限速在最前面（成败都算），所有失败的响应体完全一样。
func (h *Hub) handleSDKKeyRedeem(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	ip := c.ClientIP()
	if !h.sdkKeyLimit.allow(ip) {
		c.Header("Retry-After", "60")
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "too many requests"})
		return
	}
	key, ok := h.redeemSDKKey(c.Request.Context(), bearerToken(c.Request), ip)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"key": key})
}

// ---------- 运行：命令里带票据 ----------

const (
	// sdkKeyPreviewTicket 是命令预览里占位的票据：预览会被界面反复调用，不能每次都签发一张真的；它形状合格、一眼看得出不是真的。
	// 真票据只在提交运行的那一刻签发（runLauncherWith）。万一预览的命令被拿去执行，垫片拿它来兑换只会得到统一的 401。
	sdkKeyPreviewTicket = "ticket-issued-when-the-run-starts"
	// sdkCapKeyTicket 是垫片声明「能凭票据从 Hub 取 Key」的能力名（垫片 shimCapabilities 里的名字，TestSDKCapabilitiesStayInStepWithTheShim 对照）。
	sdkCapKeyTicket = "key-ticket-v1"
	// sdkKeyCapMaxAge 是「最近一次核对」还作数的最长时间：垫片可能在 Hub 之外被更新，太旧的缓存不该挡住运行（让垫片自己说）。
	sdkKeyCapMaxAge = 30 * time.Minute
	// sdkKeyURLMax 与垫片收的 --key-url 上限一致（cmd/relaymesh-sdk-agent/keyticket.go 的 maxKeyURLLength）。
	sdkKeyURLMax = 512
)

// sdkKeyTicketRe 与垫片收的票据形状一致（cmd/relaymesh-sdk-agent/keyticket.go 的 ticketRe，TestSDKKeyShapesStayInStepWithTheShim 对照）。
var sdkKeyTicketRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,256}$`)

// checkKeyTicketArgs 是命令里 --key-ticket / --key-url 的第二道关（第一道是 checkSDKKeyForRun 与设置页）：
// 票据形状合格；地址是规整过的、可以送 Key 的 Hub 地址（https，或环回地址的 http）。错误文字不含票据。
func checkKeyTicketArgs(ticket, keyURL string) error {
	if !sdkKeyTicketRe.MatchString(ticket) {
		return errors.New("取 Key 的票据格式不对")
	}
	if keyURL == "" || len(keyURL) > sdkKeyURLMax {
		return errors.New("取 Key 用的 Hub 地址为空或太长")
	}
	if norm, err := store.NormalizeSDKHubURL(keyURL); err != nil || norm != keyURL || !sdkTicketURLOK(norm) {
		return errors.New("取 Key 用的 Hub 地址要写成规整的 https 地址（环回地址可以是 http）")
	}
	return nil
}

// freshSDKStatus 返回这台主机最近一次核对的结果（副本）；没核对过、或缓存太旧（超过 sdkKeyCapMaxAge）返回 nil。
// 垫片可能在 Hub 之外被更新，太旧的缓存不该挡住任何操作——让垫片自己说。
func (m *sdkManager) freshSDKStatus(machine string) *SDKStatusView {
	m.mu.Lock()
	defer m.mu.Unlock()
	hs := m.hosts[machine]
	if hs == nil || hs.status == nil || m.h.now().Sub(hs.statusAt) > sdkKeyCapMaxAge {
		return nil
	}
	st := *hs.status
	return &st
}

// shimCapability 按最近一次核对的缓存说明这台主机上的垫片声明了没有某项能力（capName 是垫片 shimCapabilities 里的名字）。
// known 为假 = 没有可信的依据（没核对过、缓存太旧、缓存里没有垫片的信息）：不挡运行，让垫片自己说。
func (m *sdkManager) shimCapability(machine, capName string) (known, supported bool) {
	st := m.freshSDKStatus(machine)
	if st == nil || st.Shim == nil {
		return false, false
	}
	return true, slices.Contains(st.Shim.Capabilities, capName)
}

// shimKeyTicketSupport 按最近一次核对的缓存说明这台主机上的垫片支不支持凭票据从 Hub 取 Key（能力 key-ticket-v1）。
// known 为假 = 没有可信的依据（没核对过、缓存太旧、缓存里没有垫片的信息）：不挡运行，让垫片自己说。
func (m *sdkManager) shimKeyTicketSupport(machine string) (known, supported bool) {
	return m.shimCapability(machine, sdkCapKeyTicket)
}

// sdkKeyRunError 把「Hub 保管的 Key」读取 / 签发的错误翻成运行前置检查的错误（面向用户：原因 + 下一步）。
func sdkKeyRunError(err error) *wakeError {
	switch {
	case errors.Is(err, errSDKKeyNotSet):
		return newWakeError(http.StatusConflict, "sdk_key_not_set",
			"这个预设的 Key 来源是「Hub 保管」，但 Hub 里还没有保存 Cursor API Key：到 SDK 页的「环境与设置」里设置「Hub 保管的 Key」，或把预设的 Key 来源改回「主机上的 Key」")
	case errors.Is(err, errSDKKeyUnreadable):
		return newWakeError(http.StatusConflict, "sdk_key_unreadable",
			"Hub 保存的 Cursor API Key 现在解不开（数据目录里的主密钥文件丢了或被换过）：到 SDK 页的「环境与设置」里重新设置一次「Hub 保管的 Key」，或把预设的 Key 来源改回「主机上的 Key」")
	}
	if errors.Is(err, secure.ErrTooManyTickets) {
		return newWakeError(http.StatusTooManyRequests, "sdk_key_busy", "同时等着兑换的 Key 票据太多了（上限 256 张），稍后再试")
	}
	log.Printf("[terminal] 读取 Hub 保管的 SDK Key 失败：%v", err)
	return newWakeError(http.StatusInternalServerError, "sdk_key_store", "读取 Hub 保管的 Key 失败")
}

// checkSDKKeyForRun 检查一次「Key 来源 = Hub」的运行现在能不能带上票据，返回票据要带的 Hub 地址：
// Hub 里有一把能解开的 Key；Hub 有一个能送 Key 的对外地址（https，环回地址除外）；主机上的垫片按最近一次核对没有明确缺少票据能力。
// 只读（不签发票据）：预览会反复调用它。真正的签发在 runLauncherWith。
func (h *Hub) checkSDKKeyForRun(ctx context.Context, machine string) (string, *wakeError) {
	if _, _, err := h.openSDKKey(ctx); err != nil {
		return "", sdkKeyRunError(err)
	}
	settings, err := h.store.GetTerminalSDKSettings(ctx)
	if err != nil {
		return "", sdkKeyRunError(err)
	}
	addr := h.sdkHubAddr(ctx, settings)
	switch {
	case addr.Source == sdkHubFromNone:
		return "", newWakeError(http.StatusConflict, "sdk_key_hub_url",
			"Hub 还没有对外地址，主机不知道去哪里取 Key：到 SDK 页的「环境与设置」里填「Hub 对外地址」（https），或设置环境变量 RELAYMESH_PUBLIC_URL；也可以把预设的 Key 来源改回「主机上的 Key」")
	case !addr.TicketOK:
		return "", newWakeError(http.StatusConflict, "sdk_key_hub_url",
			"Hub 的对外地址是 http（"+addr.URL+"）：Key 只会通过 https 送到主机（环回地址除外）。到 SDK 页的「环境与设置」里把「Hub 对外地址」改成 https，或把预设的 Key 来源改回「主机上的 Key」")
	}
	if known, ok := h.sdk.shimKeyTicketSupport(machine); known && !ok {
		return "", newWakeError(http.StatusConflict, "sdk_key_shim_old",
			"这台主机上的垫片还不支持从 Hub 取 Key（以最近一次核对为准）：到 SDK 页的「环境与设置」里点「更新垫片」，或把预设的 Key 来源改回「主机上的 Key」")
	}
	return addr.URL, nil
}
