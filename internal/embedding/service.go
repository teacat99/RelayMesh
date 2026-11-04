package embedding

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// CredentialName 是库里保存的唯一一份密钥的名字（表按名字做主键，将来要存别的密钥也不必改表）。
const CredentialName = "embedding"

// TestSentence 是「测试连接」发出的唯一内容：一句固定的英文，不含任何用户数据。
const TestSentence = "RelayMesh embedding connection test"

// 测试连接的最短间隔：它会真的向外发请求，不能被当成放大器反复点。
const defaultTestInterval = 3 * time.Second

// ErrThrottled 表示测试太频繁（或上一次还没结束）。
var ErrThrottled = errors.New("测试过于频繁，请稍等几秒再试")

// ErrBudgetExceeded 表示今日 token 预算不够这一次调用（调用没有发出）。
var ErrBudgetExceeded = errors.New("今日 token 预算已用完")

// ErrKeyNotReady 表示密钥不可用（没设置、主机变了或主密钥文件有问题）；具体原因见包装后的说明。
var ErrKeyNotReady = errors.New("API Key 不可用")

// Credential 是库里保存的一份密封密钥；不含明文。
type Credential struct {
	Name      string
	Sealed    string
	Last4     string
	BoundHost string
	UpdatedAt time.Time
}

// UsageDay 是一天的用量（按 Hub 本地日期）。次数包含失败的尝试。
type UsageDay struct {
	Day      string `json:"day"`
	Requests int64  `json:"requests"`
	Tokens   int64  `json:"tokens"`
	Errors   int64  `json:"errors"`
}

// UsageTotals 是全部历史（保留期内）的累计。
type UsageTotals struct {
	Requests int64 `json:"requests"`
	Tokens   int64 `json:"tokens"`
	Errors   int64 `json:"errors"`
}

// Persistence 是持久化的需求，由 *store.Store 实现。
type Persistence interface {
	// GetEmbeddingConfig 读配置；从未保存过返回 DefaultConfig。
	GetEmbeddingConfig(ctx context.Context) (Config, error)
	// UpdateEmbeddingConfig 在一个事务里「读—改—写」；validate 不通过就不写。
	UpdateEmbeddingConfig(ctx context.Context, mutate func(Config) Config, validate func(Config) error) (Config, error)

	GetEmbeddingCredential(ctx context.Context) (Credential, bool, error)
	PutEmbeddingCredential(ctx context.Context, c Credential) error
	DeleteEmbeddingCredential(ctx context.Context) error

	// ReserveEmbeddingTokens 原子地检查并预留今天的预算：cap > 0 且 已用 + estimate 超过 cap 时返回 false（不改动任何东西）；
	// 否则 tokens += estimate、requests += 1 并返回 true。cap == 0 表示不检查（仍然记账）。
	ReserveEmbeddingTokens(ctx context.Context, day string, estimate, cap int64) (bool, error)
	// SettleEmbeddingTokens 用真实用量替换预留：tokens += actual - estimate（不低于 0）；failed 时 errors += 1。
	SettleEmbeddingTokens(ctx context.Context, day string, estimate, actual int64, failed bool) error
	EmbeddingUsageDays(ctx context.Context, fromDay, toDay string) ([]UsageDay, error)
	EmbeddingUsageTotals(ctx context.Context) (UsageTotals, error)
}

// Options 创建 Service 的参数。
type Options struct {
	Persistence Persistence
	// DataDir 是主密钥文件所在目录；空串 = 保管库不可用（不能保存密钥）。
	DataDir   string
	UserAgent string
	// Now 与 TestInterval 供测试替换。
	Now          func() time.Time
	TestInterval time.Duration
}

// Service 把配置、密钥保管、外呼、用量预算拼在一起。可并发使用。
type Service struct {
	p         Persistence
	vault     *Vault
	userAgent string
	now       func() time.Time
	testEvery time.Duration

	mu sync.Mutex // 串行化：保存配置、保存 / 清除密钥

	testMu   sync.Mutex
	testing  bool
	lastTest time.Time
}

// NewService 创建服务。它不启动任何协程，不做任何外呼。
func NewService(o Options) *Service {
	s := &Service{
		p:         o.Persistence,
		vault:     NewVault(o.DataDir),
		userAgent: o.UserAgent,
		now:       o.Now,
		testEvery: o.TestInterval,
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.testEvery <= 0 {
		s.testEvery = defaultTestInterval
	}
	return s
}

// KeyState 是已保存密钥的状态。
type KeyState string

const (
	KeyNone         KeyState = "none"          // 没有保存过
	KeyOK           KeyState = "ok"            // 可用
	KeyHostMismatch KeyState = "host_mismatch" // 服务地址的主机换了，旧密钥只认原主机
	KeyUnreadable   KeyState = "unreadable"    // 主密钥文件缺失 / 无效，或密文被改动
)

// KeyView 是给界面的密钥状态：永远不含明文，只有「有没有」「末四位」「绑定的主机」。
type KeyView struct {
	State          KeyState   `json:"state"`
	HasKey         bool       `json:"has_key"`
	Last4          string     `json:"last4,omitempty"`
	BoundHost      string     `json:"bound_host,omitempty"`
	UpdatedAt      *time.Time `json:"updated_at,omitempty"`
	VaultAvailable bool       `json:"vault_available"`
	// Reason 在 unreadable 时说明原因：no_master_key | bad_master_key | cannot_open。
	Reason string `json:"reason,omitempty"`
}

// UsageView 是用量概况。
type UsageView struct {
	Day       string      `json:"day"`
	Today     UsageDay    `json:"today"`
	Cap       int64       `json:"cap"`
	Remaining *int64      `json:"remaining"` // nil = 不限
	Totals    UsageTotals `json:"totals"`
}

// GuardView 说明出站防护当前的模式。
type GuardView struct {
	Mode string `json:"mode"` // strict | relaxed
}

// View 是 GET 的完整响应。
type View struct {
	Config   Config    `json:"config"`
	Key      KeyView   `json:"key"`
	Usage    UsageView `json:"usage"`
	Defaults Config    `json:"defaults"`
	Limits   Limits    `json:"limits"`
	Guard    GuardView `json:"guard"`
}

// Status 返回当前配置、密钥状态与用量。
func (s *Service) Status(ctx context.Context) (View, error) {
	cfg, err := s.p.GetEmbeddingConfig(ctx)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, cfg)
}

func (s *Service) view(ctx context.Context, cfg Config) (View, error) {
	_, key, err := s.resolveKey(ctx, cfg)
	if err != nil {
		return View{}, err
	}
	usage, err := s.usageView(ctx, cfg)
	if err != nil {
		return View{}, err
	}
	mode := "strict"
	if cfg.AllowPrivate {
		mode = "relaxed"
	}
	return View{Config: cfg, Key: key, Usage: usage, Defaults: DefaultConfig(), Limits: DefaultLimits(), Guard: GuardView{Mode: mode}}, nil
}

func (s *Service) today() string { return s.now().Format("2006-01-02") }

func (s *Service) usageView(ctx context.Context, cfg Config) (UsageView, error) {
	day := s.today()
	days, err := s.p.EmbeddingUsageDays(ctx, day, day)
	if err != nil {
		return UsageView{}, err
	}
	totals, err := s.p.EmbeddingUsageTotals(ctx)
	if err != nil {
		return UsageView{}, err
	}
	u := UsageView{Day: day, Today: UsageDay{Day: day}, Cap: cfg.DailyTokenCap, Totals: totals}
	if len(days) > 0 {
		u.Today = days[0]
	}
	if cfg.DailyTokenCap > 0 {
		rem := cfg.DailyTokenCap - u.Today.Tokens
		if rem < 0 {
			rem = 0
		}
		u.Remaining = &rem
	}
	return u, nil
}

// Usage 返回 [from, to]（含）区间内每天的用量，没有记录的日子不出现。
func (s *Service) Usage(ctx context.Context, days int) ([]UsageDay, error) {
	if days < 1 {
		days = 1
	}
	if days > 400 {
		days = 400
	}
	to := s.now()
	from := to.AddDate(0, 0, -(days - 1))
	return s.p.EmbeddingUsageDays(ctx, from.Format("2006-01-02"), to.Format("2006-01-02"))
}

// resolveKey 读出并解封已保存的密钥。明文只返回给调用方（Test / Embed），Status 立刻丢弃。
// 失败不是错误：状态写在 KeyView 里；只有数据库读取失败才返回 error。
func (s *Service) resolveKey(ctx context.Context, cfg Config) (string, KeyView, error) {
	view := KeyView{State: KeyNone, VaultAvailable: s.vault.Available()}
	cred, ok, err := s.p.GetEmbeddingCredential(ctx)
	if err != nil {
		return "", view, err
	}
	if !ok {
		return "", view, nil
	}
	view.HasKey = true
	view.Last4 = cred.Last4
	view.BoundHost = cred.BoundHost
	t := cred.UpdatedAt
	view.UpdatedAt = &t

	u, perr := ParseBaseURL(cfg.BaseURL, cfg.AllowPrivate)
	if perr != nil || BoundHost(u) != cred.BoundHost {
		view.State = KeyHostMismatch
		return "", view, nil
	}
	plain, oerr := s.vault.Open(cred.Sealed, cred.BoundHost)
	if oerr != nil {
		view.State = KeyUnreadable
		switch {
		case errors.Is(oerr, ErrNoMasterKey), errors.Is(oerr, ErrVaultUnavailable):
			view.Reason = "no_master_key"
		case errors.Is(oerr, ErrBadMasterKey):
			view.Reason = "bad_master_key"
		default:
			view.Reason = "cannot_open"
		}
		return "", view, nil
	}
	view.State = KeyOK
	return plain, view, nil
}

// UpdateConfig 保存非机密配置（部分更新）。校验不过返回 ErrInvalidConfig 的包装。
func (s *Service) UpdateConfig(ctx context.Context, upd Update) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.p.UpdateEmbeddingConfig(ctx, upd.ApplyTo, Config.Validate)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, cfg)
}

// SetKey 校验、密封并保存密钥（替换已有的）。密钥绑定到当前配置的服务主机。
func (s *Service) SetKey(ctx context.Context, raw string) (View, error) {
	key, err := ValidateAPIKey(raw)
	if err != nil {
		return View{}, fmt.Errorf("%w：%s", ErrInvalidConfig, err.Error())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.p.GetEmbeddingConfig(ctx)
	if err != nil {
		return View{}, err
	}
	u, err := ParseBaseURL(cfg.BaseURL, cfg.AllowPrivate)
	if err != nil {
		return View{}, fmt.Errorf("%w：先把服务地址改对再保存密钥（%s）", ErrInvalidConfig, err.Error())
	}
	host := BoundHost(u)
	sealed, err := s.vault.Seal(key, host)
	if err != nil {
		return View{}, err
	}
	if err := s.p.PutEmbeddingCredential(ctx, Credential{
		Name: CredentialName, Sealed: sealed, Last4: LastFour(key), BoundHost: host, UpdatedAt: s.now(),
	}); err != nil {
		return View{}, err
	}
	return s.view(ctx, cfg)
}

// ClearKey 删除已保存的密钥。主密钥文件保留（里面没有任何用户数据，删掉没有收益）。
func (s *Service) ClearKey(ctx context.Context) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.p.DeleteEmbeddingCredential(ctx); err != nil {
		return View{}, err
	}
	cfg, err := s.p.GetEmbeddingConfig(ctx)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, cfg)
}

// TestResult 是「测试连接」的结果；不论成败都不含密钥。
type TestResult struct {
	OK         bool   `json:"ok"`
	Kind       string `json:"kind"` // ok | 外呼失败的分类（ErrKind）| no_key | host_mismatch | unreadable | vault_unavailable
	Message    string `json:"message"`
	Warning    string `json:"warning,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
	LatencyMS  int64  `json:"latency_ms,omitempty"`
	Dimensions int    `json:"dimensions,omitempty"`
	Tokens     int    `json:"tokens,omitempty"`
	Model      string `json:"model,omitempty"`
	Host       string `json:"host,omitempty"`
}

// Test 用已保存的密钥与（草稿叠加后的）配置向服务发一句固定英文，核对地址、鉴权、模型与维度。
// draft 只含非机密字段，只对这一次测试有效，不保存。测试不受每日上限拦截，但计入用量。
// 返回 error 的情形只有：草稿不合法（ErrInvalidConfig）、太频繁（ErrThrottled）、数据库故障；服务端的各种失败都在 TestResult 里。
func (s *Service) Test(ctx context.Context, draft *Update) (TestResult, error) {
	cfg, err := s.p.GetEmbeddingConfig(ctx)
	if err != nil {
		return TestResult{}, err
	}
	if draft != nil {
		cfg = draft.ApplyTo(cfg)
	}
	if err := cfg.Validate(); err != nil {
		return TestResult{}, err
	}
	u, _ := ParseBaseURL(cfg.BaseURL, cfg.AllowPrivate) // Validate 已保证可解析
	host := BoundHost(u)

	key, kv, err := s.resolveKey(ctx, cfg)
	if err != nil {
		return TestResult{}, err
	}
	if kv.State != KeyOK {
		return keyProblemResult(kv, host), nil
	}

	s.testMu.Lock()
	now := s.now()
	if s.testing || now.Sub(s.lastTest) < s.testEvery {
		s.testMu.Unlock()
		return TestResult{}, ErrThrottled
	}
	s.testing, s.lastTest = true, now
	s.testMu.Unlock()
	defer func() {
		s.testMu.Lock()
		s.testing = false
		s.testMu.Unlock()
	}()

	res, callErr := s.call(ctx, cfg, key, []string{TestSentence}, 0)
	out := TestResult{Host: host}
	if callErr != nil {
		var ce *CallError
		if errors.As(callErr, &ce) {
			out.Kind, out.Message, out.HTTPStatus = string(ce.Kind), ce.Message, ce.Status
		} else {
			out.Kind, out.Message = string(KindNetwork), scrub(callErr.Error(), key)
		}
		return out, nil
	}
	out.OK, out.Kind = true, "ok"
	out.HTTPStatus, out.LatencyMS, out.Dimensions, out.Tokens, out.Model = res.Status, res.Latency.Milliseconds(), res.Dimensions, res.Tokens, res.Model
	out.Message = fmt.Sprintf("连接成功：返回 %d 维向量，耗时 %d 毫秒，用了 %d 个 token", res.Dimensions, res.Latency.Milliseconds(), res.Tokens)
	if cfg.Dimensions > 0 && res.Dimensions != cfg.Dimensions {
		out.Warning = fmt.Sprintf("服务返回的是 %d 维，与配置的 %d 维不一致：请把维度改成 %d，或确认这个模型支持你要的维度", res.Dimensions, cfg.Dimensions, res.Dimensions)
	}
	return out, nil
}

func keyProblemResult(kv KeyView, host string) TestResult {
	r := TestResult{Host: host}
	switch kv.State {
	case KeyNone:
		if !kv.VaultAvailable {
			r.Kind, r.Message = "vault_unavailable", ErrVaultUnavailable.Error()
		} else {
			r.Kind, r.Message = "no_key", "还没有保存 API Key：先在上面粘贴并保存"
		}
	case KeyHostMismatch:
		r.Kind, r.Message = "host_mismatch", fmt.Sprintf("已保存的密钥属于 %s，与当前服务地址的主机 %s 不一致；为防止密钥发给别的服务，请重新粘贴这个服务的密钥", kv.BoundHost, host)
	default:
		r.Kind = "unreadable"
		switch kv.Reason {
		case "no_master_key":
			r.Message = "主密钥文件不存在（换过机器，或只恢复了数据库？），已保存的密钥无法解开；请重新粘贴密钥"
		case "bad_master_key":
			r.Message = "主密钥文件内容无效，已保存的密钥无法解开；请检查数据目录里的 master.key，或删除它后重新粘贴密钥"
		default:
			r.Message = "已保存的密钥无法解开（主密钥不匹配或密文被改动）；请重新粘贴密钥"
		}
	}
	return r
}

// Embed 给一批文本取向量，受每日 token 预算约束（先预留、后按真实用量结算）。供向量流水线与检索使用（2b）。
// 返回的错误：*CallError（外呼失败）、ErrBudgetExceeded（没有发出）、ErrKeyNotReady（没有发出）、数据库错误。
func (s *Service) Embed(ctx context.Context, inputs []string) (*EmbedResult, error) {
	cfg, err := s.p.GetEmbeddingConfig(ctx)
	if err != nil {
		return nil, err
	}
	if len(inputs) > cfg.BatchSize {
		return nil, &CallError{Kind: KindBadRequest, Message: fmt.Sprintf("一批最多 %d 条文本（当前配置）", cfg.BatchSize)}
	}
	key, kv, err := s.resolveKey(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if kv.State != KeyOK {
		return nil, fmt.Errorf("%w：%s", ErrKeyNotReady, kv.State)
	}
	res, err := s.call(ctx, cfg, key, inputs, cfg.DailyTokenCap)
	if err != nil {
		return nil, err
	}
	if cfg.Dimensions > 0 && res.Dimensions != cfg.Dimensions {
		return nil, &CallError{Kind: KindBadResponse, Status: res.Status, Message: fmt.Sprintf("服务返回的是 %d 维，与配置的 %d 维不符，已丢弃", res.Dimensions, cfg.Dimensions)}
	}
	return res, nil
}

// call 是所有外呼的唯一出口：预留预算 → 发请求 → 结算用量。cap == 0 表示不拦截（仍记账）。
// 每次调用恰好记一笔，成功失败都记；记账失败只记日志，不影响调用结果。
func (s *Service) call(ctx context.Context, cfg Config, key string, inputs []string, cap int64) (*EmbedResult, error) {
	day := s.today()
	est := int64(EstimateTokens(inputs))
	reserved := false
	if cap > 0 {
		ok, err := s.p.ReserveEmbeddingTokens(ctx, day, est, cap)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrBudgetExceeded
		}
		reserved = true
	} else if ok, err := s.p.ReserveEmbeddingTokens(ctx, day, est, 0); err != nil {
		log.Printf("[embedding] 记录用量失败（预留）：%v", err)
	} else {
		reserved = ok
	}

	client, err := NewClient(cfg, key, s.userAgent)
	if err != nil {
		s.settle(ctx, day, est, 0, true, reserved)
		return nil, err
	}
	res, err := client.Embed(ctx, inputs)
	if err != nil {
		s.settle(ctx, day, est, 0, true, reserved)
		return nil, err
	}
	s.settle(ctx, day, est, int64(res.Tokens), false, reserved)
	return res, nil
}

func (s *Service) settle(ctx context.Context, day string, est, actual int64, failed, reserved bool) {
	if !reserved {
		return
	}
	// ctx 可能已被取消（调用方放弃了），但这一笔账仍要记：用独立的短超时上下文。
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.p.SettleEmbeddingTokens(sctx, day, est, actual, failed); err != nil {
		log.Printf("[embedding] 记录用量失败（结算）：%v", err)
	}
}
