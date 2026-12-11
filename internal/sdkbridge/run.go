package sdkbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 退出码（与 Cursor CLI 的 headless 约定一致；Hub 的 run_exit.go 据此与 stderr 末行分类失败）。
const (
	ExitOK        = 0
	ExitFailure   = 1
	ExitUsage     = 2
	ExitCancelled = 130
)

const (
	svcAgent  = "SdkAgentService"
	svcCursor = "SdkCursorService"

	defaultCancelDrain = 10 * time.Second
	defaultRunIDWait   = 3 * time.Second // 取消时等 run id 的最长时间（没有 run id 就没法发 CancelRun）
	maxRecoverAttempts = 3
	closeAgentTimeout  = 3 * time.Second
	cancelRPCTimeout   = 5 * time.Second
	diagPrefix         = "[relaymesh-sdk-agent] "
	maxListAgentPages  = 5
)

// DefaultStopDeadline 是从「被要求停下」（取消 / 内存超限）到「桥进程组被强杀」的最长时间（#408）。
// 正常的收尾（CancelRun、等终局、Shutdown RPC、关桥）几秒就完；各阶段的等待加起来最坏却能到 30 秒左右（桥卡住时），
// 而 Hub 发起的运行里主机在 SIGTERM 之后只给固定的宽限（terminal.sdkKillGraceSeconds，20 秒）就 SIGKILL 整个垫片：
// 垫片还没来得及关桥就被杀，桥留在自己进程组里的子进程会变成孤儿。所以垫片给自己设一个比主机宽限短的死线，
// 到点直接清掉桥的整个进程组，剩下的收尾（写终局、清理令牌目录）立刻就能做完。
const DefaultStopDeadline = 15 * time.Second

// defaultQueueWait 是没有设置排队时限（RunConfig.QueueWait <= 0）时并发名额最多排队多久。
// 做成变量只为让测试能把半小时缩短；生产代码不改它。
var defaultQueueWait = 30 * time.Minute

// 运行被要求停下的原因。
const (
	stopNone int32 = iota
	stopUser
	stopMemory
)

// RunConfig 是一次 headless 运行的全部输入。零值字段取各自注释里的默认；Stdout 只写合法的 stream-json 行，
// Stderr 写诊断，失败时末行是 Failure.ErrorLine()。
type RunConfig struct {
	Prompt    string
	Workspace string // 绝对路径，必须是已存在的目录
	Model     string // 必填：垫片不替用户猜模型
	Params    []ModelParam
	Max       MaxMode // 默认关闭
	Resume    string  // 续接指定的 SDK 智能体
	Continue  bool    // 续接该工作目录最近的 SDK 智能体

	// MaxCheck 决定发请求前要不要用公开 REST 目录核对 Max 状态（零值 = 不核对，Max 状态由 SDK 自己判断；
	// 命令行默认 strict，见 catalog_rest.go）。strict 时 BackendURL 必填（命令行默认 DefaultBackendURL）；
	// HTTPClient 只给测试替换（nil = 默认客户端）。
	MaxCheck   MaxCheck
	BackendURL string
	HTTPClient *http.Client

	// 一期（#384）的运行选项；零值全是 #381 的原行为（见 options.go）。
	MCP            MCPMode   // 空 / all = 全转；workflow = 只转 RelayMesh 自己的那一项；off = 不转
	SettingSources []string  // 非空 = 打开设置层并读这些来源（project、user、team、mdm、plugins、all）；空 = 不打开（规则 / skills / hook / 项目子 Agent 都不加载）
	SubAgents      bool      // true = 不禁用 task 工具；false = disallowedTools 含 task
	Mode           AgentMode // 空 = 不传；agent / plan = CreateAgent / ResumeAgent / 每次 Send 都显式传（续接也一样，免得桥沿用旧模式）
	Name           string    // 智能体名称（AgentOptions.name）；空 = 不传
	// StatsEvery > 0 打开资源统计：每隔这么久采一次桥进程组的内存 / 进程数 / CPU，变化够大才写一行 system/rm_stats，
	// result 行带上内存峰值 peak_mb；0 = 不统计（库的旧行为，命令行默认 5 秒）。StatsSampler 只给测试替换（nil = 读 /proc）。
	// StatsHeartbeat 是「至少隔多久写一行」（#401：Hub 按分钟聚合资源曲线，变化不大的分钟也要有一个点）：0 = 默认 1 分钟；
	// 负数 = 关掉（只给测试用，回到「变化够大才写」的旧行为）。
	StatsEvery     time.Duration
	StatsHeartbeat time.Duration
	StatsSampler   func(pgid int) (GroupStats, bool)

	APIKey   string // 绝不进命令行 / 日志 / 输出
	KeyInEnv bool   // 同时把 Key 放进桥的环境（官方文档的做法；风险见方案 R13）
	PassEnv  []string
	BaseEnv  []string // 通常是 os.Environ()
	Home     string   // 用户主目录（读用户级 mcp.json）
	Getenv   func(string) string

	BridgeBin     string
	BridgeSHA256  string
	StateDir      string // 垫片自己的状态目录：桥的 SDK 存储（按工作目录分开）与并发名额
	MaxRuns       int    // 同时最多几个运行；<= 0 不限制
	QueueWait     time.Duration
	RSSLimitKB    int64 // 桥进程组的内存上限（KB）；<= 0 只记录峰值
	OOMScoreAdj   int
	StartTimeout  time.Duration
	ShutdownGrace time.Duration
	ThinkEvery    time.Duration
	IdleTimeout   time.Duration // 流里最长无帧时间；0 = 客户端默认
	CancelDrain   time.Duration // 取消之后最多再等多久终局；0 = 10 秒
	RunIDWait     time.Duration // 取消时最多等多久 run id（拿不到就没法发 CancelRun，直接收流）；0 = 3 秒
	StopDeadline  time.Duration // 被要求停下之后最多多久把桥的进程组强杀（#408，见 DefaultStopDeadline）；0 = 15 秒；负数 = 不设（只给测试用）
	WatchEvery    time.Duration // 内存看门狗的采样间隔；0 = 3 秒
	FlushEvery    time.Duration // 助手文字增量合并成一行的最长等待；0 = 250 毫秒（见 TranslatorConfig）

	Stdout io.Writer
	Stderr io.Writer
}

type runner struct {
	cfg    RunConfig
	redact *Redactor
	out    io.Writer
	errw   io.Writer

	stopCh     chan struct{}
	stopReason atomic.Int32
	streamDone chan struct{}

	mu      sync.Mutex
	runID   string
	runIDCh chan struct{}
	agentID string

	cancelStream func()
	trMu         sync.Mutex // 翻译器不是并发安全的；它还管着输出行的先后顺序（流回调与定时冲刷共用）
	tr           *Translator
	haveResult   bool
	result       StreamResult
	memKB        atomic.Int64
	statsPeakKB  atomic.Int64 // 资源统计循环见过的内存峰值（StatsEvery > 0 时才有）
}

// Run 跑一次运行，返回退出码（ExitOK / ExitFailure / ExitUsage / ExitCancelled）。ctx 被取消表示用户 / Hub 要停：
// 先 CancelRun，再给终局一点时间，超时才掐流；所有路径都走同一个桥关闭序列。
func Run(ctx context.Context, cfg RunConfig) int {
	r := &runner{
		cfg: cfg, redact: NewRedactor(), out: cfg.Stdout, errw: cfg.Stderr,
		stopCh: make(chan struct{}), streamDone: make(chan struct{}), runIDCh: make(chan struct{}),
	}
	if r.out == nil {
		r.out = io.Discard
	}
	if r.errw == nil {
		r.errw = io.Discard
	}
	return r.run(ctx)
}

func (r *runner) requestStop(reason int32) {
	if r.stopReason.CompareAndSwap(stopNone, reason) {
		close(r.stopCh)
	}
}

// diag 写一行诊断到 stderr（已脱敏、单行）。
func (r *runner) diag(format string, args ...any) {
	fmt.Fprintln(r.errw, diagPrefix+r.redact.String(oneLine(fmt.Sprintf(format, args...))))
}

func (r *runner) writeLine(l Line) {
	if len(l) == 0 {
		return
	}
	buf := make([]byte, 0, len(l)+1)
	buf = append(append(buf, l...), '\n')
	if _, err := r.out.Write(buf); err != nil {
		r.requestStop(stopUser) // 输出管道断了：没人在看了，收尾
	}
}

func (r *runner) errorLine(f Failure) {
	fmt.Fprintln(r.errw, r.redact.String(f.ErrorLine()))
}

// failEarly 处理还没写出任何 stdout 行之前的失败。
func (r *runner) failEarly(err error) int {
	f := Classify(err)
	var me *ModelError
	switch {
	case f.Cancelled:
		r.diag("已取消")
		return ExitCancelled
	case errors.As(err, &me):
		r.errorLine(f)
		return ExitUsage
	}
	r.errorLine(f)
	return ExitFailure
}

func (r *runner) validate() error {
	cfg := &r.cfg
	switch {
	case strings.TrimSpace(cfg.Prompt) == "":
		return modelErrorf("提示词不能为空")
	case cfg.Workspace == "" || !filepath.IsAbs(cfg.Workspace):
		return modelErrorf("--workspace 必须是绝对路径")
	case cfg.Resume != "" && cfg.Continue:
		return modelErrorf("--resume 与 --continue 不能同时用")
	case strings.TrimSpace(cfg.StateDir) == "":
		return modelErrorf("没有状态目录：用 --state-dir 或 RELAYMESH_SDK_STATE_DIR")
	case !cfg.MCP.valid():
		return modelErrorf("--mcp 的值 %q 不认识：写 all、workflow 或 off", string(cfg.MCP))
	case !cfg.Mode.valid():
		return modelErrorf("--mode 的值 %q 不认识：写 agent 或 plan", string(cfg.Mode))
	}
	if _, ok := settingSourceProto(cfg.SettingSources); !ok {
		return modelErrorf("设置来源 %q 里有认不出的名字：可写 project、user、team、mdm、plugins、all", strings.Join(cfg.SettingSources, ","))
	}
	if _, err := NormalizeAgentName(cfg.Name); err != nil {
		return err
	}
	if st, err := os.Stat(cfg.Workspace); err != nil || !st.IsDir() {
		return modelErrorf("--workspace %s 不是已存在的目录", cfg.Workspace)
	}
	// 公开目录的地址写错是用法问题：在启动桥之前就拒绝（Key 会发给这个地址，不能等到发出去才发现不安全）。
	if cfg.MaxCheck == MaxCheckStrict {
		if _, err := restEndpoint(cfg.BackendURL); err != nil {
			return err
		}
	}
	return nil
}

// launchBridge 抢名额（如需）、启动桥并握手。返回的 cleanup 必须调用（释放名额并关闭桥）。
func (r *runner) launchBridge(ctx context.Context, useSlot bool) (*Bridge, func(), error) {
	cfg := &r.cfg
	release := func() {}
	if useSlot {
		wait := cfg.QueueWait
		if wait <= 0 {
			wait = defaultQueueWait
		}
		rel, err := AcquireSlot(ctx, filepath.Join(cfg.StateDir, "slots"), cfg.MaxRuns, wait, func(max int) {
			r.diag("并发名额已满（同时最多 %d 个 SDK 运行），排队等待……", max)
		})
		if err != nil {
			return nil, nil, err
		}
		release = rel
	}
	adj := cfg.OOMScoreAdj
	if runtime.GOOS != "linux" {
		adj = 0
	}
	// 给桥一个私有的 TMPDIR（状态目录下，flock 独占）：垫片被 kill -9 时桥来不及删的令牌目录留在这里，下一个抢到这个名额的
	// 运行一上来就扫掉，不会堆在共用的 /tmp 里。拿不到也不致命：诊断一行，沿用系统临时目录。
	env := BuildBridgeEnv(cfg.BaseEnv, cfg.APIKey, cfg.KeyInEnv, cfg.PassEnv)
	releaseScratch := func() {}
	if dir, rel, err := AcquireScratch(filepath.Join(cfg.StateDir, "tmp")); err != nil {
		r.diag("私有临时目录不可用，桥沿用系统的临时目录：%v", err)
	} else {
		releaseScratch = rel
		if dir != "" {
			env = SetEnv(env, "TMPDIR", dir)
		}
	}
	b, err := Launch(ctx, LaunchConfig{
		BinPath: cfg.BridgeBin, BinSHA256: cfg.BridgeSHA256,
		Workspace: cfg.Workspace, StateRoot: StateRootFor(cfg.StateDir, cfg.Workspace),
		Env:          env,
		StartTimeout: cfg.StartTimeout, ShutdownGrace: cfg.ShutdownGrace,
		OOMScoreAdj: adj, Redact: r.redact,
		Logf: func(format string, args ...any) { r.diag(format, args...) },
	})
	if err != nil {
		releaseScratch()
		release()
		return nil, nil, err
	}
	if cfg.IdleTimeout > 0 {
		b.Client.IdleTimeout = cfg.IdleTimeout
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			r.closeAgent(b)
			if err := b.Close(); err != nil {
				r.diag("关闭桥时：%v", err)
			}
			releaseScratch() // 桥已经退了：清掉它留在私有 TMPDIR 里的东西（正常退出时本来就是空的）
			release()
		})
	}
	return b, cleanup, nil
}

// closeAgent 尽力告诉桥这个智能体用完了（状态已落在存储里，下次可以续接）。
func (r *runner) closeAgent(b *Bridge) {
	r.mu.Lock()
	id := r.agentID
	r.mu.Unlock()
	if id == "" || !b.Alive() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeAgentTimeout)
	defer cancel()
	_ = b.Client.Unary(ctx, svcAgent, "CloseAgent", map[string]any{"agentId": id}, nil)
}

func (r *runner) listModels(ctx context.Context, b *Bridge) ([]CatalogModel, error) {
	var raw json.RawMessage
	err := b.Client.Unary(ctx, svcCursor, "ListModels", map[string]any{"options": map[string]any{"apiKey": r.cfg.APIKey}}, &raw)
	if err != nil {
		return nil, err
	}
	return ParseCatalog(raw)
}

// resolveModel 选出要用的模型与参数。strict：先等公开目录、补上 Max 标记，再按变体选，取不到或认不出就拒绝；
// off：用桥的目录原样解析，Max 变体由 SDK 自己判断（并在 notes 里说明没有核对）。
func (r *runner) resolveModel(catalog []CatalogModel, restCh <-chan restResult) (ModelSelection, []string, error) {
	cfg := &r.cfg
	if restCh == nil {
		sel, notes, err := ResolveModel(catalog, cfg.Model, cfg.Params, cfg.Max)
		if err != nil {
			return ModelSelection{}, nil, err
		}
		return sel, append(notes, fmt.Sprintf("没有核对 Max 状态（%s=off）：模型的变体是不是 Max 由 SDK 自己判断", EnvMaxCheck)), nil
	}
	rr := <-restCh
	if rr.err != nil {
		return ModelSelection{}, nil, &MaxCheckError{Err: rr.err}
	}
	return ResolveModelChecked(MergeMaxFlags(catalog, rr.catalog), cfg.Model, cfg.Params, cfg.Max)
}

// agentOptions 拼 CreateAgent / ResumeAgent 的 options。续接时必须原样再传一遍（SDK 不记这些）。
// 零值配置下它与 #381 的输出逐字节相同：model、local.cwd、disallowedTools=[task]、apiKey，加上读到的 MCP。
func (r *runner) agentOptions(sel ModelSelection, load MCPLoad) map[string]any {
	cfg := &r.cfg
	local := map[string]any{"cwd": []string{cfg.Workspace}}
	if sources, _ := settingSourceProto(cfg.SettingSources); len(sources) > 0 {
		// 打开设置层：SDK 自己读这些来源里的规则、skills、hook 与 .cursor/agents（名字在 validate 里已核对过）。
		local["settingSources"] = sources
	}
	opts := map[string]any{"model": sel, "local": local, "apiKey": cfg.APIKey}
	if !cfg.SubAgents {
		// 用户约束 3（默认）：禁用子 Agent。不传 agents；设置层里的 .cursor/agents 也因为 task 工具被禁而用不上。
		opts["disallowedTools"] = []string{"task"}
	}
	if cfg.Mode != "" {
		opts["mode"] = cfg.Mode.protoEnum()
	}
	if name := strings.TrimSpace(cfg.Name); name != "" {
		opts["name"] = name
	}
	if len(load.Servers) > 0 {
		opts["mcpServers"] = load.Servers
	}
	return opts
}

// sendRequest 是 Send 的请求体。设了模式就每次都带 options.mode：桥会把智能体存起来，续接时不显式传，就可能沿用上一次的模式
// （预设从 plan 改回 agent 之后，续聊必须真的回到 agent）。
func (r *runner) sendRequest(agentID string) map[string]any {
	req := map[string]any{"agentId": agentID, "message": map[string]any{"text": r.cfg.Prompt}}
	if r.cfg.Mode != "" {
		req["options"] = map[string]any{"mode": r.cfg.Mode.protoEnum()}
	}
	return req
}

// optionsSummary 是写进诊断的一行运行选项（排查「为什么这次加载了 hook / 没转 MCP」时直接看得到）。
func (r *runner) optionsSummary() string {
	cfg := &r.cfg
	mode, settings, sub, mcp := "不传", "关", "关", string(cfg.MCP)
	if cfg.Mode != "" {
		mode = string(cfg.Mode)
	}
	if len(cfg.SettingSources) > 0 {
		settings = strings.Join(cfg.SettingSources, ",")
	}
	if cfg.SubAgents {
		sub = "开"
	}
	if len(cfg.SettingSources) > 0 {
		mcp = "由设置层决定" // 设置层开着时垫片不转发，--mcp 不起作用（见 run 里的说明）
	} else if mcp == "" {
		mcp = string(MCPAll)
	}
	s := fmt.Sprintf("模式 %s；设置层 %s；子 Agent %s；MCP %s", mode, settings, sub, mcp)
	if name := strings.TrimSpace(cfg.Name); name != "" {
		s += "；名称 " + name
	}
	return s
}

func isNotFound(err error) bool {
	var ce *ConnectError
	if !errors.As(err, &ce) {
		return false
	}
	return ce.Code == "not_found" || (ce.SDK != nil && ce.SDK.Code == "AGENT_NOT_FOUND")
}

func (r *runner) openAgent(ctx context.Context, b *Bridge, opts map[string]any) (string, error) {
	cfg := &r.cfg
	id := strings.TrimSpace(cfg.Resume)
	if id == "" && cfg.Continue {
		last, err := r.latestAgent(ctx, b)
		if err != nil {
			return "", err
		}
		id = last
		r.diag("续接该工作目录最近的 SDK 会话 %s", id)
	}
	var resp struct {
		AgentID string `json:"agentId"`
	}
	if id != "" {
		err := b.Client.Unary(ctx, svcAgent, "ResumeAgent", map[string]any{"agentId": id, "options": opts}, &resp)
		if err != nil {
			if isNotFound(err) {
				return "", fmt.Errorf("%w：%s（可能换了工作目录，或桥的状态目录被清掉了）；可以把预设改成「新会话」再试", ErrSessionNotFound, id)
			}
			return "", err
		}
		return firstNonEmpty(resp.AgentID, id), nil
	}
	if err := b.Client.Unary(ctx, svcAgent, "CreateAgent", map[string]any{"options": opts}, &resp); err != nil {
		return "", err
	}
	if resp.AgentID == "" {
		return "", fmt.Errorf("%w：CreateAgent 没有返回 agentId", ErrBridgeIncompat)
	}
	return resp.AgentID, nil
}

func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// latestAgent 找该工作目录里 lastModified 最新的本地智能体（--continue 的含义）；没有返回 ErrNoPreviousChats。
func (r *runner) latestAgent(ctx context.Context, b *Bridge) (string, error) {
	items, _, err := r.listLocalAgents(ctx, b) // 翻页、按目录再筛一遍：与 `agents` 子命令共用（agents.go）
	if err != nil {
		return "", err
	}
	best, bestAt := "", time.Time{}
	for _, it := range items {
		if it.Archived {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, it.LastModified)
		if best == "" || at.After(bestAt) {
			best, bestAt = it.AgentID, at
		}
	}
	if best == "" {
		return "", ErrNoPreviousChats
	}
	return best, nil
}

func (r *runner) learn(m StreamMessage) {
	if m.RunID == "" {
		return
	}
	r.mu.Lock()
	if r.runID == "" {
		r.runID = m.RunID
		close(r.runIDCh)
	}
	r.mu.Unlock()
}

func (r *runner) currentRunID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runID
}

// flushLoop 定时把攒了一阵的助手文字交出去：流里暂时没有新帧（模型停顿、工具在跑）时，尾巴不能一直压着。
// 流结束（streamDone 关闭）就退出；最后一次冲刷由主流程在写 result 行前做。
func (r *runner) flushLoop(flushEvery time.Duration) {
	if flushEvery <= 0 {
		flushEvery = defaultFlushEvery
	}
	every := flushEvery / 3
	if every < 5*time.Millisecond {
		every = 5 * time.Millisecond
	}
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-r.streamDone:
			return
		case <-tk.C:
			r.trMu.Lock()
			for _, l := range r.tr.FlushStale() {
				r.writeLine(l)
			}
			r.trMu.Unlock()
		}
	}
}

// consume 读一个运行流（Send 或 ObserveRun）直到结束帧 / done / 出错；翻译后的行直接写 stdout。
// ObserveRun 是续追早已在跑的运行：第一个字节也按空闲超时算（见 Client.StreamResume），Send 才给新运行的冷启动留足时间。
func (r *runner) consume(ctx context.Context, b *Bridge, method string, req any) error {
	stream := b.Client.Stream
	if method == "ObserveRun" {
		stream = b.Client.StreamResume
	}
	return stream(ctx, svcAgent, method, req, func(raw json.RawMessage) error {
		m, err := ParseStreamMessage(raw)
		if err != nil {
			return nil // 坏的 JSON 帧：忽略（Connect 的帧本身是完整的），不让一个怪帧毁掉整次运行
		}
		r.learn(m)
		if m.Kind == KindDone {
			return ErrStop // 结束标记永远要认（哪怕它是重放帧）
		}
		r.trMu.Lock()
		defer r.trMu.Unlock()
		if r.tr.Replayed(m) {
			return nil // 重放帧（偏移不超过已处理的高水位）：丢。去重必须按偏移，不能按内容（助手文字是 token 级增量，会重复）
		}
		if m.Kind == KindResult {
			r.haveResult, r.result = true, m.Result
		}
		for _, l := range r.tr.Message(m) {
			r.writeLine(l)
		}
		return nil
	})
}

// canceller 等到被要求停下，然后先礼后兵：CancelRun，再给终局一点时间，超时才掐流。
func (r *runner) canceller(b *Bridge) {
	select {
	case <-r.stopCh:
	case <-r.streamDone:
		return
	}
	r.cancelRun(b)
	drain := r.cfg.CancelDrain
	if drain <= 0 {
		drain = defaultCancelDrain
	}
	select {
	case <-r.streamDone:
	case <-time.After(drain):
		r.diag("取消之后 %s 内没有等到运行终局，直接收流", drain)
		r.cancelStream()
	}
}

// stopDeadman 是收尾的死线（#408）：被要求停下之后 StopDeadline 内整个收尾还没做完（runDone 还没关），就直接强杀桥的进程组。
// 它不替代正常的收尾——CancelRun、写终局、Shutdown RPC 照常按序进行；桥一死，卡在它身上的那几步（等终局、等 Shutdown）立刻解除，
// 剩下的收尾几乎是瞬间的。没有被要求停下（正常跑完）时它什么也不做，随运行结束退出。
func (r *runner) stopDeadman(ctx context.Context, b *Bridge, runDone <-chan struct{}) {
	d := r.cfg.StopDeadline
	if d == 0 {
		d = DefaultStopDeadline
	}
	if d < 0 {
		return
	}
	select {
	case <-r.stopCh:
	case <-ctx.Done(): // 启动阶段（还没登记 stopCh 的监听）就被取消：同样从这一刻起计时
	case <-runDone:
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		r.diag("被要求停下已经 %s，收尾还没完成：直接强杀桥的进程组（免得它留在组里的子进程变成孤儿）", d)
		b.KillGroup()
	case <-runDone:
	}
}

func (r *runner) cancelRun(b *Bridge) {
	wait := r.cfg.RunIDWait
	if wait <= 0 {
		wait = defaultRunIDWait
	}
	select {
	case <-r.runIDCh:
	case <-r.streamDone:
		return
	case <-time.After(wait):
		r.diag("还没有拿到 run id，没法发 CancelRun，直接收流（桥关闭时运行会一起结束）")
		r.cancelStream()
		return
	}
	r.mu.Lock()
	runID, agentID := r.runID, r.agentID
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), cancelRPCTimeout)
	defer cancel()
	if err := b.Client.Unary(ctx, svcAgent, "CancelRun", map[string]any{"runId": runID, "agentId": agentID}, nil); err != nil {
		f := Classify(err)
		r.diag("CancelRun 没有成功（运行可能已经结束）：%s", f.Message)
	}
}

func transportCut(err error) bool {
	var te *TransportError
	return errors.Is(err, ErrStreamTruncated) || errors.Is(err, ErrStreamIdle) || errors.As(err, &te)
}

// classifyStreamErr 给没有终局的流失败一个原因：桥死了就报崩溃（带退出码与最后的输出）。
func (r *runner) classifyStreamErr(b *Bridge, err error) Failure {
	select {
	case <-b.Done():
	case <-time.After(300 * time.Millisecond): // 连接断得比进程退出早几毫秒
	}
	if !b.Alive() {
		return Classify(fmt.Errorf("%w（%s）：%s", ErrBridgeExited, exitDesc(b.ExitErr()), nonEmpty(b.StderrTail(8), "没有输出")))
	}
	return Classify(err)
}

func (r *runner) memoryFailure() Failure {
	kb := r.memKB.Load()
	return Classify(fmt.Errorf("%w：桥进程组常驻内存 %d MB，超过上限 %d MB，已取消这次运行（接着原对话续跑会重新启动桥，内存一般会回到正常值；经常超就调高上限：--rss-limit-mb / RELAYMESH_SDK_RSS_LIMIT_MB，Hub 发起的运行在预设的「桥内存上限」里改）",
		ErrMemoryLimit, kb/1024, r.cfg.RSSLimitKB/1024))
}

func (r *runner) run(ctx context.Context) int {
	cfg := &r.cfg
	if err := r.validate(); err != nil {
		return r.failEarly(err)
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return r.failEarly(ErrNoKey)
	}
	r.redact.Add(cfg.APIKey)

	load := LoadMCPServers(cfg.Workspace, cfg.Home, cfg.Getenv)
	// 设置层开着时 MCP 完全由设置层决定（#384 Q331 a）：SDK 自己会读项目层与用户层的 mcp.json（真桥实测，D-587），
	// 垫片再内联转发一份，同一个服务器就会被启动两次；所以这时一个都不转，--mcp 不起作用，只写一行 stderr 说明。
	// 垫片这时对 mcp.json 的解析意见（warnings）与这次运行无关，不再输出，免得被误会成「转发出了问题」。
	forward := len(cfg.SettingSources) == 0
	if forward {
		for _, w := range load.Warnings {
			r.diag("MCP：%s", w)
		}
	}
	for _, s := range load.Secrets() { // 机密按完整的清单登记：设置层打开时 SDK 自己也会读 mcp.json，输出里可能带出没转发的那些
		r.redact.Add(s)
	}
	if forward {
		var dropped []string
		load, dropped = FilterMCP(load, cfg.MCP)
		if len(dropped) > 0 {
			r.diag("MCP（%s）：没有转给 SDK 的服务器：%s", cfg.MCP, strings.Join(dropped, "、"))
		}
	} else {
		mode := cfg.MCP
		if mode == "" {
			mode = MCPAll
		}
		if mode == MCPOff {
			// Hub 里新建的预设默认就是「一个都不转」（#392）：设置层开着时本来就一个都不转，没有什么被忽略；
			// 这时再写「被忽略」，每次运行都像在报警。--mcp all / workflow 与设置层相冲突才值得提醒。
			r.diag("MCP：设置层开着（%s），SDK 自己读项目层与用户层的 mcp.json，垫片不内联转发（--mcp off）",
				strings.Join(cfg.SettingSources, ","))
		} else {
			r.diag("MCP：设置层开着（%s），SDK 自己读项目层与用户层的 mcp.json，垫片不再内联转发；--mcp %s 被忽略（要让它生效，请同时 --settings off）",
				strings.Join(cfg.SettingSources, ","), mode)
		}
		load = MCPLoad{Servers: map[string]MCPServer{}, Sources: load.Sources}
	}
	if names := load.Names(); len(names) > 0 {
		r.diag("内联 MCP 服务器：%s", strings.Join(names, "、"))
	}
	r.diag("运行选项：%s", r.optionsSummary())

	// 公开目录与桥的启动并行取（只读的一次 GET）；结果在选模型时才用。
	var restCh <-chan restResult
	if cfg.MaxCheck == MaxCheckStrict {
		restCh = r.startRESTCatalog(ctx)
	}

	b, cleanup, err := r.launchBridge(ctx, true)
	if err != nil {
		return r.failEarly(err)
	}
	// 死线要活到收尾（cleanup）彻底做完：defer 后进先出，所以先登记 close、后登记 cleanup，返回时先 cleanup、再 close。
	runDone := make(chan struct{})
	defer close(runDone)
	defer cleanup()
	go r.stopDeadman(ctx, b, runDone)

	catalog, err := r.listModels(ctx, b)
	if err != nil {
		return r.failEarly(err)
	}
	sel, notes, err := r.resolveModel(catalog, restCh)
	if err != nil {
		return r.failEarly(err)
	}
	for _, n := range notes {
		r.diag("%s", n)
	}

	agentID, err := r.openAgent(ctx, b, r.agentOptions(sel, load))
	if err != nil {
		return r.failEarly(err)
	}
	r.mu.Lock()
	r.agentID = agentID
	r.mu.Unlock()

	r.tr = NewTranslator(TranslatorConfig{SessionID: agentID, Model: sel.ID, Cwd: cfg.Workspace, ThinkEvery: cfg.ThinkEvery, FlushEvery: cfg.FlushEvery, Redact: r.redact})
	for _, l := range r.tr.Init() {
		r.writeLine(l)
	}
	go r.flushLoop(cfg.FlushEvery)

	// 内存看门狗用 Background：用户取消之后的收尾阶段也要继续盯着。
	watch := &MemWatch{PGID: b.PID(), LimitKB: cfg.RSSLimitKB, Every: cfg.WatchEvery, OnBreach: func(kb int64) {
		r.memKB.Store(kb)
		r.requestStop(stopMemory)
	}}
	watchOK := watch.Start(context.Background())
	if !watchOK {
		r.diag("内存看门狗在本平台不可用（只在 Linux 上按进程组统计内存）")
	}
	defer watch.Stop()
	if cfg.StatsEvery > 0 {
		go r.statsLoop(b.PID(), cfg.StatsEvery)
	}

	go func() {
		select {
		case <-ctx.Done():
			r.requestStop(stopUser)
		case <-r.streamDone:
		}
	}()
	streamCtx, cancelStream := context.WithCancel(context.Background())
	r.cancelStream = cancelStream
	defer cancelStream()
	go r.canceller(b)

	streamErr := r.consume(streamCtx, b, "Send", r.sendRequest(agentID))
	for attempt := 1; !r.haveResult && streamCtx.Err() == nil && attempt <= maxRecoverAttempts; attempt++ {
		if r.stopReason.Load() != stopNone || !b.Alive() {
			break
		}
		runID := r.currentRunID()
		if runID == "" {
			break // 没有 run id，没法追：按原错误收尾
		}
		if streamErr != nil && !transportCut(streamErr) && Classify(streamErr).Category != CatRetriable {
			break // 桥明确拒绝（不是断流）：追也没用
		}
		cause := "流结束了但没有终局"
		if streamErr != nil {
			cause = streamErr.Error()
		}
		req := map[string]any{"runId": runID}
		where := "从头追"
		if off := r.tr.LastOffset(); off != "" {
			req["afterOffset"] = off // 接着最后处理的那一帧往后追；万一桥不认，翻译器还会按偏移丢掉重放帧
			where = "续追，偏移 " + off + " 之后"
		}
		r.diag("流中断，用 ObserveRun %s（第 %d 次）：%s", where, attempt, cause)
		select {
		case <-time.After(time.Duration(attempt) * 400 * time.Millisecond):
		case <-r.stopCh:
		}
		streamErr = r.consume(streamCtx, b, "ObserveRun", req)
	}
	close(r.streamDone)

	// 先分析（要看桥是不是还活着），再收拾，最后才写 stderr 末行：末行必须是错误行，Hub 才认得。
	out, fail, code := r.analyze(b, streamErr)
	r.trMu.Lock()
	for _, l := range r.tr.Flush() { // 攒着的助手文字先交出去，再写 result 行
		r.writeLine(l)
	}
	if cfg.StatsEvery > 0 { // 资源统计打开时 result 带上内存峰值（看门狗与统计循环谁见到的大用谁）
		out.PeakKB = max(watch.PeakKB(), r.statsPeakKB.Load())
	}
	r.writeLine(r.tr.ResultLine(out)) // result 行尽早交给 Hub，不等桥关完
	r.trMu.Unlock()
	watch.Stop()
	if watchOK {
		limit := "无上限"
		if cfg.RSSLimitKB > 0 {
			limit = fmt.Sprintf("上限 %d MB", cfg.RSSLimitKB/1024)
		}
		r.diag("桥进程组内存峰值 %d MB（%s）", watch.PeakKB()/1024, limit)
	}
	cleanup()
	switch {
	case code == ExitCancelled:
		r.diag("已取消")
	case code != ExitOK:
		r.errorLine(fail)
	}
	return code
}

// analyze 判定这次运行的结局：返回 result 行要用的 Outcome、失败分类与退出码。不写任何输出。
func (r *runner) analyze(b *Bridge, streamErr error) (Outcome, Failure, int) {
	reason := r.stopReason.Load()
	var (
		out  Outcome
		fail Failure
		code = ExitOK
	)
	switch {
	case r.haveResult:
		sr := r.result
		out = Outcome{Status: sr.Status, Result: sr.Result, ErrorCode: firstNonEmpty(sr.ErrorCode, sr.Result.ErrorCode)}
		switch sr.Status {
		case StatusFinished:
		case StatusCancelled:
			switch reason {
			case stopMemory:
				fail, code = r.memoryFailure(), ExitFailure
				out.Status = StatusError
			case stopUser:
				fail, code = Failure{Cancelled: true, Message: "已取消"}, ExitCancelled
			default:
				fail, code = Failure{Message: "运行被取消（不是本垫片发起的）"}, ExitFailure
			}
		default: // ERROR / EXPIRED，以及认不出的状态
			text := firstNonEmpty(sr.Result.ErrorMessage, r.tr.FailureText())
			if text == "" && sr.Status == StatusExpired {
				text = "运行已过期"
			}
			fail = ClassifySDK(out.ErrorCode, text, 0)
			if fail.Category == "" && !fail.Cancelled && sr.Status == StatusError {
				// 按错误码与说明都没分出类别：看看是不是「和服务器通讯失败」的文字（说明里，或助手的最后一段话里），是就按可重试。
				for _, cand := range []string{text, r.tr.LastText()} {
					if tf, ok := ClassifyTransportText(cand); ok {
						fail = tf
						break
					}
				}
			}
			code = ExitFailure
			if fail.Cancelled {
				code = ExitCancelled
			}
		}
	default:
		switch {
		case reason == stopMemory:
			fail, code = r.memoryFailure(), ExitFailure
			out.Status = StatusError
		case reason == stopUser:
			fail, code = Failure{Cancelled: true, Message: "已取消"}, ExitCancelled
			out.Status = StatusCancelled
		case streamErr != nil:
			fail, code = r.classifyStreamErr(b, streamErr), ExitFailure
			out.Status = StatusError
		default:
			fail = Failure{Category: CatRetriable, Code: "unavailable", Message: "流结束了，但没有收到运行的终局"}
			code, out.Status = ExitFailure, StatusError
		}
	}
	out.Failure = fail
	out.Cancelled = fail.Cancelled
	return out, fail, code
}
