// Package semantic 是「可选语义检索」（#266 步骤 2b）的核心：切块、凭据隐去、向量量化、内存索引、后台嵌入流水线与查询。
//
// 隐私与资源不变量（设计文档 V1–V9，每一条都有对应测试与变异对照）：
//   - V1 关闭 = 零协程、零出站、零内存缓存：工作协程只在「总开关开 + 未暂停 + 密钥可用 + 至少勾了一个项目」时才存在；
//   - V2 同意范围：只有「已勾选项目 ∩ 允许的内容类型」内、未归档的内容才会被切块外发；外发前再按真实归属核对一次；
//   - V3 凭据隐去：外发的、哈希的、给用户看的片段都是隐去之后的文本（TitleAndLines 是唯一入口）；
//   - V4 逐条回源校验：查询命中要重读最新原文、核对范围与归档、重算 text_hash，对不上就丢弃；
//   - V5 出站只经 embedding.Service.Embed：本包不引入 net/http（有测试盯着）；
//   - V6 资源有界：块数上限、嵌入限速（块 / 分钟）、查询限速（次 / 分钟）、不在持有数据库连接时出站；
//   - V7 向量只在同一签名（model|dims）内比较；签名变了旧向量作废，重建要用户确认；
//   - V8 取消勾选的项目，向量立刻删除（同步），不等下一轮对账；
//   - V9 只给网页登录用户（由 API 层保证）。
package semantic

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 默认参数（Options 里没给的取这里）。
const (
	DefaultChunksPerMinute          = 1000                      // 嵌入限速：每分钟最多外发多少块
	DefaultQueriesPerMinute         = 30                        // 查询限速：每分钟最多外发多少次查询向量
	DefaultMaxChunks                = 200_000                   // 向量块数上限（内存索引约 200 MB @1024 维）
	DefaultMinScore         float32 = embedding.DefaultMinScore // 默认相似度下限：低于它的语义命中不展示（设置页「相似度下限」可调，默认值的来由见 embedding.DefaultMinScore）
	defaultGroupSize                = 20                        // 流水线一次处理的条目数
	defaultReconcileEvery           = 3 * time.Minute
	defaultBatchPause               = 200 * time.Millisecond
	defaultBackoffMin               = 30 * time.Second
	defaultBackoffMax               = 10 * time.Minute
	defaultIdleRelease              = 30 * time.Minute
	defaultQueryCacheSize           = 128
	defaultQueryCacheTTL            = 10 * time.Minute
	carryMax                        = 4096 // 流水线内存里暂存「已嵌入、尚未落库」的块向量的上限（约 4 MB @1024 维）
	failedSigPrefix                 = "failed|"
	maxConsecutiveBad               = 5 // 连续这么多条被服务以 400 拒绝（中间没有成功）：判定为系统性问题，自动暂停
)

// Options 创建控制器的参数。
type Options struct {
	Store *store.Store
	Embed *embedding.Service

	ChunksPerMinute  int
	QueriesPerMinute int
	MaxChunks        int
	GroupSize        int
	ReconcileEvery   time.Duration
	BatchPause       time.Duration
	BackoffMin       time.Duration
	BackoffMax       time.Duration
	IdleRelease      time.Duration
	// MinScore 大于 0 时是对相似度下限的强制覆盖（测试 / 运维用）；0 = 跟随设置页里的「相似度下限」。
	MinScore       float32
	QueryCacheSize int
	QueryCacheTTL  time.Duration

	Now  func() time.Time
	Logf func(format string, args ...any)
}

func (o *Options) fill() {
	if o.ChunksPerMinute <= 0 {
		o.ChunksPerMinute = DefaultChunksPerMinute
	}
	if o.QueriesPerMinute <= 0 {
		o.QueriesPerMinute = DefaultQueriesPerMinute
	}
	if o.MaxChunks <= 0 {
		o.MaxChunks = DefaultMaxChunks
	}
	if o.GroupSize <= 0 {
		o.GroupSize = defaultGroupSize
	}
	if o.ReconcileEvery <= 0 {
		o.ReconcileEvery = defaultReconcileEvery
	}
	if o.BatchPause < 0 {
		o.BatchPause = 0
	} else if o.BatchPause == 0 {
		o.BatchPause = defaultBatchPause
	}
	if o.BackoffMin <= 0 {
		o.BackoffMin = defaultBackoffMin
	}
	if o.BackoffMax <= 0 {
		o.BackoffMax = defaultBackoffMax
	}
	if o.IdleRelease <= 0 {
		o.IdleRelease = defaultIdleRelease
	}
	if o.MinScore < 0 {
		o.MinScore = 0
	}
	if o.QueryCacheSize <= 0 {
		o.QueryCacheSize = defaultQueryCacheSize
	}
	if o.QueryCacheTTL <= 0 {
		o.QueryCacheTTL = defaultQueryCacheTTL
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logf == nil {
		o.Logf = func(f string, a ...any) { log.Printf("[semantic] "+f, a...) }
	}
}

// State 是语义检索的状态（界面徽标与查询回执共用）。
type State string

const (
	StateOff          State = "off"           // 总开关关
	StateNoProject    State = "no_project"    // 开了，但一个项目都没勾
	StateNoKinds      State = "no_kinds"      // 开了，但没有允许外发的内容类型
	StatePaused       State = "paused"        // 用户暂停
	StateAttention    State = "attention"     // 自动暂停：需要处理（原因见 Reason）
	StateNoKey        State = "no_key"        // API Key 不可用
	StateNeedsDims    State = "needs_dims"    // 向量维度为 0，无法确定签名
	StateNeedsRebuild State = "needs_rebuild" // 模型 / 维度变了，旧向量已停用，等用户确认重建
	StateIdle         State = "idle"          // 已追平
	StateRunning      State = "running"       // 正在嵌入
	StateRetry        State = "retry"         // 外呼失败，等待重试
	StateBudget       State = "budget"        // 今日 token 额度用完
	StateFull         State = "full"          // 向量块数到达上限

	// 以下只出现在查询回执里。
	StateOK         State = "ok"
	StateProjectOff State = "project_off" // 查询限定的项目没有开启语义检索
	StateThrottled  State = "throttled"   // 查询过于频繁
	StateDegraded   State = "degraded"    // 查询失败，已退回词法
	StateEmpty      State = "empty"       // 还没有任何向量
)

// SigOf 是向量库的签名：只有同一签名的向量才能互相比较（V7）。
func SigOf(cfg embedding.Config) string { return cfg.Model + "|" + strconv.Itoa(cfg.Dimensions) }

// 流水线内部用的哨兵错误。
var (
	errScopeChanged  = errors.New("范围在处理期间被修改")
	errConfigChanged = errors.New("嵌入配置在处理期间被修改")
	errFull          = errors.New("向量块数已达上限")
	errStopped       = errors.New("不再满足运行条件")
)

type eval struct {
	run    store.SemanticRun
	pids   []uint
	cfg    embedding.Config
	key    embedding.KeyView
	sig    string
	state  State // 非空 = 现在不该跑、也不该查
	reason string
}

// effectiveMinScore 是此刻生效的相似度下限：Options 里的强制覆盖优先（测试 / 运维），
// 否则取设置里的值（改完立刻生效，每次查询都按当时的配置读），都没有就退回默认值。
func (c *Controller) effectiveMinScore(cfg embedding.Config) float32 {
	if c.o.MinScore > 0 {
		return c.o.MinScore
	}
	if cfg.MinScore > 0 {
		return float32(cfg.MinScore)
	}
	return DefaultMinScore
}

func keyReason(k embedding.KeyView) string {
	switch k.State {
	case embedding.KeyHostMismatch:
		return "已保存的密钥属于另一个服务地址，请重新粘贴"
	case embedding.KeyUnreadable:
		return "已保存的密钥无法解开，请重新粘贴"
	default:
		return "还没有保存 API Key"
	}
}

type runState struct {
	state     State
	reason    string
	retryAt   time.Time
	lastErr   string
	lastErrAt time.Time

	snapAt       time.Time
	eligible     int
	covered      int
	pending      int
	pendingChars int64
	stale        int
	failed       int

	done, total int
	failedNow   int // 本次运行里被判定为无法嵌入的条目数
}

// Controller 管理语义检索的后台嵌入流水线、内存索引与查询。可并发使用。
type Controller struct {
	o    Options
	st   *store.Store
	emb  *embedding.Service
	logf func(string, ...any)

	// notifyMu 把「评估设置 → 停 / 起 / 唤醒工作协程」串成一个整体：并发的设置修改（开关、暂停、勾选……）不会互相踩。
	// 它只被 Notify 持有，持锁期间可能等工作协程退出，所以工作协程自己绝不能调用 Notify。
	notifyMu sync.Mutex

	mu      sync.Mutex // 只保护下面的运行态字段，持锁时不做任何 IO
	closed  bool
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
	rt      runState
	wake    chan struct{}

	// dataMu 串行化「库里向量数据的变更」与「内存索引的加载 / 增量更新」，并保护 scopeGen / ix。
	dataMu   sync.Mutex
	scopeGen uint64
	ix       *Index
	ixUsed   time.Time
	ixTimer  *time.Timer

	chunkCount atomic.Int64

	carry map[string]Vec // 仅工作协程使用；协程退出即清空（V1）

	cLimiter *bucket
	qLimiter *bucket
	qCache   *vecCache

	covMu sync.Mutex
	cov   map[string]covEntry
}

// NewController 创建控制器：不启动任何协程，不做任何外呼。
func NewController(o Options) *Controller {
	o.fill()
	return &Controller{
		o: o, st: o.Store, emb: o.Embed, logf: o.Logf,
		wake:     make(chan struct{}, 1),
		cLimiter: newBucket(o.ChunksPerMinute, o.Now),
		qLimiter: newBucket(o.QueriesPerMinute, o.Now),
		qCache:   newVecCache(o.QueryCacheSize, o.QueryCacheTTL, o.Now),
		cov:      map[string]covEntry{},
	}
}

// SetQueriesPerMinute 改「查询向量外发」每分钟最多多少次，立即生效。设置页「智能体检索额度」里的「语义合计」保存时调用，
// 进程启动时也按存下的值调用一次，所以这个限速（网页搜索框与智能体共用）跟着用户设的合计走；缓存命中的查询不占次数。
func (c *Controller) SetQueriesPerMinute(n int) { c.qLimiter.setPerMinute(n) }

// QueriesPerMinute 是「查询向量外发」当前每分钟的上限。
func (c *Controller) QueriesPerMinute() int { return c.qLimiter.perMinute() }

// ---- 评估：现在该不该跑 ----

func (c *Controller) evaluate(ctx context.Context) (*eval, error) {
	run, err := c.st.GetSemanticRun(ctx)
	if err != nil {
		return nil, err
	}
	pids, err := c.st.SemanticProjectIDs(ctx)
	if err != nil {
		return nil, err
	}
	view, err := c.emb.Status(ctx)
	if err != nil {
		return nil, err
	}
	ev := &eval{run: run, pids: pids, cfg: view.Config, key: view.Key, sig: SigOf(view.Config)}
	switch {
	case !run.Enabled:
		ev.state = StateOff
	case run.Paused && run.PauseReason != "":
		ev.state, ev.reason = StateAttention, run.PauseReason
	case run.Paused:
		ev.state = StatePaused
	case len(pids) == 0:
		ev.state = StateNoProject
	case len(run.Kinds) == 0:
		ev.state = StateNoKinds
	case view.Key.State != embedding.KeyOK:
		ev.state, ev.reason = StateNoKey, keyReason(view.Key)
	case view.Config.Dimensions <= 0:
		ev.state, ev.reason = StateNeedsDims, "向量维度为 0（用服务默认）时无法确定向量库签名，请填写一个具体维度"
	}
	return ev, nil
}

// ---- 生命周期 ----

// Notify 通知控制器「设置变了」，按最新设置对齐工作协程，可以放心在任何改动设置的地方调用（总开关、范围、暂停、密钥、嵌入配置）：
//   - 现在不该跑（关闭 / 暂停 / 没有项目 / 没有密钥……）→ 立刻叫停工作协程（取消进行中的外呼、叫醒睡眠）并等它退出，再释放内存缓存；
//     返回时不会再有这条流水线发出的新请求（已经在路上的那个请求被取消，结果丢弃）；
//   - 该跑、已有工作协程 → 唤醒它立即对账；
//   - 该跑、没有工作协程 → 启动。
//
// 启动时调用一次即可恢复上次的运行。不能在工作协程里调用（它会等工作协程退出）。
func (c *Controller) Notify() {
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()

	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ev, err := c.evaluate(ctx)
	if err != nil {
		c.logf("读取设置失败：%v", err)
		return
	}
	if ev.state != "" {
		c.stopWorker()
		c.clearSnapshot()
		c.releaseAll()
		return
	}
	c.mu.Lock()
	running := c.running
	c.mu.Unlock()
	if running {
		c.kick()
		return
	}
	c.start()
}

// clearSnapshot 丢掉上一次对账留下的快照（范围内条目数、已追平数、待嵌入数、本轮进度）。必须在工作协程已经退出之后调用。
// 工作协程停了，这些数字就没人维护了：留着只会越来越旧，还会和当下的范围对不上（取消勾选、关闭之后仍报「范围内 9 条」）。
// 需要时由 Status(detail=true) 现算；重新运行后的第一次对账会写回新的快照。
func (c *Controller) clearSnapshot() {
	c.mu.Lock()
	c.rt.snapAt = time.Time{}
	c.rt.eligible, c.rt.covered, c.rt.pending = 0, 0, 0
	c.rt.pendingChars, c.rt.stale, c.rt.failed = 0, 0, 0
	c.rt.done, c.rt.total = 0, 0
	c.mu.Unlock()
}

// stopWorker 让工作协程立刻退出并等到它退出：取消进行中的外呼，也叫醒它的各种睡眠（对账间隔、退避、限速）。没有工作协程时什么都不做。
func (c *Controller) stopWorker() {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

func (c *Controller) kick() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Controller) start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.running {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.running, c.cancel, c.done = true, cancel, make(chan struct{})
	c.rt.state, c.rt.reason, c.rt.retryAt = StateRunning, "", time.Time{}
	go c.loop(ctx, c.done)
}

// Close 停止工作协程并释放全部内存；之后 Notify 不再起任何协程。可重复调用。
func (c *Controller) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.stopWorker()
	c.releaseAll()
}

// Running 报告工作协程是否存在（V1 的测试用）。
func (c *Controller) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

func (c *Controller) finishWorker(done chan struct{}) {
	c.carry = nil
	c.mu.Lock()
	c.running = false
	c.cancel = nil
	if c.rt.state == StateRunning || c.rt.state == StateIdle || c.rt.state == StateRetry {
		c.rt.state = ""
	}
	c.mu.Unlock()
	close(done)
}

// releaseAll 释放内存索引与查询缓存（V1：不该跑的时候不占内存）。
func (c *Controller) releaseAll() {
	c.dataMu.Lock()
	c.releaseIndexLocked()
	c.dataMu.Unlock()
	c.qCache.clear()
	c.covMu.Lock()
	c.cov = map[string]covEntry{}
	c.covMu.Unlock()
}

func (c *Controller) releaseIndexLocked() {
	c.ix = nil
	if c.ixTimer != nil {
		c.ixTimer.Stop()
		c.ixTimer = nil
	}
}

func (c *Controller) setState(s State, reason string, retryAt time.Time) {
	c.mu.Lock()
	c.rt.state, c.rt.reason, c.rt.retryAt = s, reason, retryAt
	c.mu.Unlock()
}

func (c *Controller) noteError(msg string) {
	c.mu.Lock()
	c.rt.lastErr, c.rt.lastErrAt = msg, c.o.Now()
	c.mu.Unlock()
}

// wait 睡 d（可被 Notify 唤醒）；返回 false 表示 ctx 已取消。
func (c *Controller) wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	case <-c.wake:
		return true
	}
}

// sleep 睡 d（不被唤醒）；返回 false 表示 ctx 已取消。
func (c *Controller) sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type backoff struct {
	min, max, cur time.Duration
}

func (b *backoff) next() time.Duration {
	if b.cur == 0 {
		b.cur = b.min
	} else {
		b.cur *= 2
		if b.cur > b.max {
			b.cur = b.max
		}
	}
	return time.Duration(float64(b.cur) * (0.8 + 0.4*rand.Float64()))
}

func (b *backoff) reset() { b.cur = 0 }

// ---- 工作协程 ----

func (c *Controller) loop(ctx context.Context, done chan struct{}) {
	defer c.finishWorker(done)
	c.carry = map[string]Vec{}
	bo := &backoff{min: c.o.BackoffMin, max: c.o.BackoffMax}
	idleHook := func() bool { return c.wait(ctx, c.o.ReconcileEvery) }

	for ctx.Err() == nil {
		// 先取代数、再读设置：SetScope 在持有 dataMu 的整个过程里改设置、删孤儿并让代数前进，
		// 所以「代数是改动之后的」就意味着随后读到的设置也是改动之后的；代数是改动之前的，则改动之后任何落库 / 删除都会被丢弃。
		// 反过来（先读设置、后取代数）会让「旧设置 + 新代数」的计划混过校验，把刚被取消的内容类型又嵌回去。
		gen := c.currentGen()
		ev, err := c.evaluate(ctx)
		if err != nil {
			if c.handleErr(ctx, err, bo) {
				return
			}
			continue
		}
		if ev.state != "" {
			c.releaseAll()
			return
		}
		pl, err := c.reconcile(ctx, ev)
		if err != nil {
			if c.handleErr(ctx, err, bo) {
				return
			}
			continue
		}
		c.recordPlan(pl)

		if len(pl.orphans) > 0 {
			if err := c.deleteOrphans(ctx, gen, pl); err != nil {
				if c.handleErr(ctx, err, bo) {
					return
				}
				continue
			}
		}
		if len(pl.retag) > 0 {
			if err := c.applyRetag(ctx, gen, pl); err != nil {
				if c.handleErr(ctx, err, bo) {
					return
				}
				continue
			}
		}
		if pl.stale > 0 {
			// 签名变了：旧向量已停用，不自动重嵌（V7）；用户确认重建后会 Notify 重新进来。状态由库里的统计推出（Status）。
			return
		}
		if len(pl.todo) == 0 {
			c.setState(StateIdle, "", time.Time{})
			if !idleHook() {
				return
			}
			continue
		}

		c.setState(StateRunning, "", time.Time{})
		c.mu.Lock()
		c.rt.done, c.rt.total = 0, len(pl.todo)
		c.mu.Unlock()
		committed, err := c.process(ctx, ev, pl, gen, bo)
		if err != nil {
			if c.handleErr(ctx, err, bo) {
				return
			}
			continue
		}
		if committed == 0 {
			// 一轮下来什么都没落库（内容在变 / 全被判无法嵌入）：别空转，等下一次对账间隔
			if !idleHook() {
				return
			}
		}
	}
}

// handleErr 把一次失败分类处理；返回 true 表示工作协程应当退出。
func (c *Controller) handleErr(ctx context.Context, err error, bo *backoff) (stop bool) {
	switch {
	case ctx.Err() != nil:
		return true
	case errors.Is(err, errScopeChanged), errors.Is(err, errConfigChanged), errors.Is(err, errStopped):
		return false
	case errors.Is(err, embedding.ErrBudgetExceeded):
		c.setState(StateBudget, "今日 token 额度已用完，明天（或调高额度后）继续", time.Time{})
		return !c.wait(ctx, c.untilTomorrow())
	case errors.Is(err, errFull):
		c.setState(StateFull, fmt.Sprintf("向量块数已达上限 %d；请减少勾选的项目或内容类型", c.o.MaxChunks), time.Time{})
		return !c.wait(ctx, c.o.ReconcileEvery)
	case errors.Is(err, embedding.ErrKeyNotReady):
		c.autoPause(ctx, "API Key 不可用，请到设置里重新保存")
		return true
	}
	var ce *embedding.CallError
	if errors.As(err, &ce) {
		if ce.Kind == embedding.KindCanceled {
			return ctx.Err() != nil
		}
		if ce.Retryable() {
			d := bo.next()
			if ce.RetryAfter > d {
				d = ce.RetryAfter
			}
			c.noteError(ce.Message)
			c.setState(StateRetry, ce.Message, c.o.Now().Add(d))
			c.logf("外呼失败（%s），%s 后重试", ce.Kind, d.Round(time.Second))
			// 可被唤醒：用户点「重新扫描」、改了设置、修好了服务之后，不必干等完退避
			return !c.wait(ctx, d)
		}
		// 鉴权失败、地址 / 模型不对、证书、被拦截、响应异常、请求不被接受：重试没有意义，自动暂停等人处理
		c.autoPause(ctx, ce.Message)
		return true
	}
	// 其它（数据库错误等）：当作可重试，错误文本不外露
	d := bo.next()
	c.noteError("内部错误，稍后重试")
	c.setState(StateRetry, "内部错误，稍后重试", c.o.Now().Add(d))
	c.logf("流水线内部错误：%v；%s 后重试", err, d.Round(time.Second))
	return !c.wait(ctx, d)
}

// untilTomorrow 到下一个本地零点（多等 30 秒）；最多等 1 小时再复查（调高额度会 Notify 唤醒）。
func (c *Controller) untilTomorrow() time.Duration {
	now := c.o.Now()
	next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 30, 0, now.Location())
	d := next.Sub(now)
	if d > time.Hour {
		d = time.Hour
	}
	return d
}

func (c *Controller) autoPause(ctx context.Context, reason string) {
	if reason == "" {
		reason = "需要处理"
	}
	c.noteError(reason)
	_, err := c.st.UpdateSemanticRun(context.WithoutCancel(ctx), func(r store.SemanticRun) store.SemanticRun {
		r.Paused, r.PauseReason = true, reason
		return r
	}, nil)
	if err != nil {
		c.logf("自动暂停时保存失败：%v", err)
	}
	c.logf("已自动暂停：%s", reason)
	c.releaseAll()
}

func (c *Controller) currentGen() uint64 {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	return c.scopeGen
}

// ---- 对账 ----

type todoItem struct {
	Kind, Ref string
	Info      store.SemanticSourceInfo
}

type plan struct {
	eligible store.SemanticSet
	entries  map[string]map[string]model.EmbedEntry
	todo     []todoItem
	retag    []todoItem
	orphans  []store.SemanticKey

	total        int
	covered      int
	stale        int
	failed       int
	pendingChars int64
}

// entryChunkCap 是条目嵌入时生效的单条块数上限；0（旧数据）按单条上限提高之前的 200 块算。
func entryChunkCap(e model.EmbedEntry) int {
	if e.ChunkCap > 0 {
		return e.ChunkCap
	}
	return LegacyEntryMaxChunks
}

// entryCapStale 表示：条目当年因为超过单条上限被截断，而现在的上限更高——后面没嵌入的那部分现在可以补上了。
// 没被截断的条目块数本来就没碰到上限，所以上限再怎么提高都不会重做它们；
// 已经按当前上限做过的（chunk_cap 等于当前上限，哪怕仍然被截断）也不会反复重做。
func entryCapStale(e model.EmbedEntry) bool {
	return e.State == "ok" && e.Truncated && entryChunkCap(e) < DefaultParams.MaxChunks
}

// entryUpToDate 判断一个已有条目相对当前源行与签名是否已追平；stale 表示「签名不同、需要用户确认重建」。
// 被截断的条目在单条上限提高之后算「没追平」（待办）：只补后面的部分，前面块的向量按块哈希复用、不再外发。
func entryUpToDate(e model.EmbedEntry, info store.SemanticSourceInfo, sig string) (upToDate, stale, failed bool) {
	if e.State == "skipped" {
		if strings.HasPrefix(e.Sig, failedSigPrefix) {
			return e.FP == info.FP && e.Sig == failedSigPrefix+sig, false, true
		}
		return e.FP == info.FP, false, false
	}
	if e.Sig != sig {
		return false, true, false
	}
	if entryCapStale(e) {
		return false, false, false
	}
	return e.FP == info.FP, false, false
}

func (c *Controller) reconcile(ctx context.Context, ev *eval) (*plan, error) {
	if gone, err := c.st.PruneSemanticProjects(ctx); err != nil {
		return nil, err
	} else if len(gone) > 0 {
		pids, err := c.st.SemanticProjectIDs(ctx)
		if err != nil {
			return nil, err
		}
		ev.pids = pids
		if len(pids) == 0 {
			return nil, errStopped
		}
	}
	elig, err := c.st.SemanticEligible(ctx, ev.run.Kinds, ev.pids)
	if err != nil {
		return nil, err
	}
	entries, err := c.st.SemanticEntries(ctx)
	if err != nil {
		return nil, err
	}
	pl := &plan{eligible: elig, entries: entries, total: elig.Count()}

	for kind, m := range entries {
		for ref := range m {
			if _, ok := elig[kind][ref]; !ok {
				pl.orphans = append(pl.orphans, store.SemanticKey{Kind: kind, Ref: ref})
			}
		}
	}
	sort.Slice(pl.orphans, func(i, j int) bool {
		if pl.orphans[i].Kind != pl.orphans[j].Kind {
			return pl.orphans[i].Kind < pl.orphans[j].Kind
		}
		return pl.orphans[i].Ref < pl.orphans[j].Ref
	})

	for _, kind := range store.SearchKinds {
		refs := make([]string, 0, len(elig[kind]))
		for ref := range elig[kind] {
			refs = append(refs, ref)
		}
		sort.Strings(refs)
		for _, ref := range refs {
			info := elig[kind][ref]
			e, has := entries[kind][ref]
			if !has {
				pl.todo = append(pl.todo, todoItem{kind, ref, info})
				pl.pendingChars += info.Chars
				continue
			}
			up, stale, failed := entryUpToDate(e, info, ev.sig)
			switch {
			case stale:
				pl.stale++
			case up:
				pl.covered++
				if failed {
					pl.failed++
				}
				if e.WorkflowID != info.WorkflowID || e.ProjectID != info.ProjectID || e.ConversationID != info.ConversationID {
					pl.retag = append(pl.retag, todoItem{kind, ref, info})
				}
			default:
				pl.todo = append(pl.todo, todoItem{kind, ref, info})
				pl.pendingChars += info.Chars
			}
		}
	}
	return pl, nil
}

func (c *Controller) recordPlan(pl *plan) {
	c.mu.Lock()
	c.rt.snapAt = c.o.Now()
	c.rt.eligible, c.rt.covered, c.rt.pending = pl.total, pl.covered, len(pl.todo)
	c.rt.pendingChars, c.rt.stale, c.rt.failed = pl.pendingChars, pl.stale, pl.failed
	c.mu.Unlock()
}

// deleteOrphans 删除「已不在范围内」的条目（取消勾选的项目、已归档 / 已删除 / 移出范围的内容、取消的类型）。
func (c *Controller) deleteOrphans(ctx context.Context, gen uint64, pl *plan) error {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	if c.scopeGen != gen {
		return errScopeChanged
	}
	return c.deleteEntriesLocked(ctx, pl.entries, pl.orphans)
}

// deleteEntriesLocked 删库里的条目（连带向量）、同步内存索引与块数计数；调用方持有 dataMu。
func (c *Controller) deleteEntriesLocked(ctx context.Context, entries map[string]map[string]model.EmbedEntry, keys []store.SemanticKey) error {
	if len(keys) == 0 {
		return nil
	}
	if err := c.st.SemanticDeleteEntries(ctx, keys); err != nil {
		return err
	}
	var freed int64
	ikeys := make([]Key, 0, len(keys))
	for _, k := range keys {
		freed += int64(entries[k.Kind][k.Ref].Chunks)
		ikeys = append(ikeys, Key{k.Kind, k.Ref})
	}
	c.chunkCount.Add(-freed)
	if c.ix != nil {
		c.ix.Remove(ikeys...)
	}
	return nil
}
