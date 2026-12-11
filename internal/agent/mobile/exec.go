package mobile

// 特权 Agent 的 exec 入口驱动（#372，阶段 2.0）。
//
// Android 上的「特权宿主」是一个单独的进程：App 经 su（之后经 Shizuku）拉起 libagentexec.so，它以 root（或 shell）身份
// 运行同一个 Runner；App 自己进程里的 Native 宿主不受影响。这个进程与 App 之间只有标准输入输出这一根「线」，一行一个 JSON：
//
//	App → 进程（标准输入）：{"cmd":"start","config":{…同 Config…}}、{"cmd":"ping"}、{"cmd":"stop"}
//	进程 → App（标准输出）：hello、started、status、log、pong、warn、error、bye（见 ExecEvent）
//
// 标准输出只放协议行；任何诊断文字走标准错误（App 必须把它读走，否则管道写满会卡住进程）。
//
// 防孤儿（App 被杀、su 客户端没了，进程却还以 root 身份留着一个 Agent）有三道，都在这里，由注入的时钟驱动、可确定性单测：
//   - 标准输入 EOF（App 或 su 客户端没了）→ 停止；
//   - 启动之后 LeaseTTL 内没有收到任何命令行（App 约每 20 秒一个 ping）→ 停止（管道没断、但 App 已不在照看）；
//   - hello 之后 StartTimeout 内没有等到 start → 退出（App 拉起了进程却没有后续）。
// 没有监督脚本：脚本要在 root 的 shell 里跑，行为随各家 su 实现而异；Go 里的这一段与 Agent 同一套测试。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// ExecProto 是 exec 协议的版本，hello 里带上；App 不认识的版本不启动。
const ExecProto = 1

// 进程的退出码（bye 事件里的 code 同值）。
const (
	// ExecExitStopped：被要求停止——stop 命令、标准输入 EOF、信号、标准输出断了。
	ExecExitStopped = 0
	// ExecExitLease：租约到期或 hello 之后没等到 start——App 不见了或没在照看。
	ExecExitLease = 2
	// ExecExitFailed：配置不对 / 第一次启动失败 / 协议被破坏。
	ExecExitFailed = 3
)

const (
	execDefaultTick         = time.Second
	execDefaultHeartbeat    = 5 * time.Second
	execDefaultLeaseTTL     = 120 * time.Second
	execDefaultStartTimeout = 20 * time.Second
	execDefaultStopWait     = 8 * time.Second

	// execMaxLine 是标准输入里一行命令的上限（配置 JSON 只有几百字节，1 MiB 已经远超正常）。
	execMaxLine = 1 << 20
	// execLogChunk 是一个 log 事件最多带的行数：每行最多 2 KiB，一个事件不超过约 100 KiB，App 端按行读取不会撑爆。
	execLogChunk = 50
)

// ExecEvent 是进程发给 App 的一行（JSON）。只有 Ev 必有，其余字段按事件种类出现：
//
//	hello    Proto、Version、Rev、Provider、Uid、Pid          进程就绪（总是第一行）
//	started  —                                                start 成功，Agent 已在启动
//	status   Status                                           Agent 状态（变化时、以及每个心跳间隔至少一次）
//	log      Lines、Next、Dropped                             新增的日志行（Next 是这批之后的序号，Dropped 是被日志环挤掉而错过的行数）
//	pong     —                                                对 ping 的应答（App 据此确认进程没有卡住）
//	warn     Msg                                              无法理解的命令行 / 停止超时等，进程继续运行
//	error    Msg                                              start 失败等；第一次 start 失败紧接着就是 bye
//	bye      Reason、Code、Status                             进程即将退出（总是最后一行）；Reason 见 execReason*
type ExecEvent struct {
	Ev string `json:"ev"`

	Proto    int    `json:"proto,omitempty"`
	Version  string `json:"version,omitempty"`
	Rev      string `json:"rev,omitempty"`
	Provider string `json:"provider,omitempty"`
	// Uid 用指针：0（root）要写出来，而 omitempty 会把 0 当成「没有」。
	Uid *int `json:"uid,omitempty"`
	Pid int  `json:"pid,omitempty"`

	Status *Status `json:"status,omitempty"`

	Lines   []string `json:"lines,omitempty"`
	Next    uint64   `json:"next,omitempty"`
	Dropped uint64   `json:"dropped,omitempty"`

	Msg    string `json:"msg,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Code 同样用指针：退出码 0 要写出来。
	Code *int `json:"code,omitempty"`
}

// bye 的 reason。
const (
	execReasonStop         = "stop"          // 收到 stop 命令
	execReasonEOF          = "eof"           // 标准输入关闭
	execReasonSignal       = "signal"        // 收到 SIGTERM / SIGINT / SIGHUP（上下文被取消）
	execReasonPeerGone     = "peer-gone"     // 标准输出写失败：App 那边已经没了
	execReasonLease        = "lease"         // 租约到期
	execReasonStartTimeout = "start-timeout" // hello 之后没等到 start
	execReasonStartFailed  = "start-failed"  // 第一次 start 失败
	execReasonProtocol     = "protocol"      // 协议被破坏（例如一行超过上限）
)

// execCommand 是 App 发给进程的一行。未知键会被拒绝（App 与进程同一个 APK 里构建，写错了要立刻发现）。
type execCommand struct {
	Cmd    string          `json:"cmd"`
	Config json.RawMessage `json:"config,omitempty"`
}

// ExecRunner 是驱动需要的 Runner 能力；*Runner 满足，测试用假的。
type ExecRunner interface {
	Start(cfg Config) error
	Stop(timeout time.Duration) error
	Status() Status
	LogsSince(seq uint64) (lines []string, next uint64, dropped uint64)
}

var _ ExecRunner = (*Runner)(nil)

// execClock 与 execTicker 是驱动用到的时间；生产用真时钟，测试注入手动推进的假时钟，租约与超时的测试就不靠真的等待。
type execClock interface {
	Now() time.Time
	NewTicker(d time.Duration) execTicker
}

type execTicker interface {
	C() <-chan time.Time
	Stop()
}

type realClock struct{}

func (realClock) Now() time.Time                       { return time.Now() }
func (realClock) NewTicker(d time.Duration) execTicker { return realTicker{time.NewTicker(d)} }

type realTicker struct{ t *time.Ticker }

func (r realTicker) C() <-chan time.Time { return r.t.C }
func (r realTicker) Stop()               { r.t.Stop() }

// ExecOptions 是 RunExec 的参数。零值的时间项取默认：Tick 1 秒、Heartbeat 5 秒、LeaseTTL 120 秒、StartTimeout 20 秒、StopWait 8 秒。
type ExecOptions struct {
	In     io.Reader // 标准输入
	Out    io.Writer // 标准输出：只写协议行
	Runner ExecRunner

	Version, Rev string
	// Provider 是这个执行文件对应的权限提供者：su（默认）或 shizuku。start 里的配置可以不写，写了就必须一致。
	Provider string
	// Uid、Pid 只用于 hello 报告（入口填 os.Getuid / os.Getpid）；App 据此确认「拉起来的真是 root」。
	Uid, Pid int

	Tick         time.Duration // 轮询日志与状态、检查租约的间隔
	Heartbeat    time.Duration // 状态没变化时重复发 status 的间隔
	LeaseTTL     time.Duration // 启动之后没有任何命令行的容忍时间
	StartTimeout time.Duration // hello 之后等 start 的时间
	StopWait     time.Duration // 停止 Agent 时最多等多久

	clock execClock // 测试注入；nil 用真时钟
}

func (o ExecOptions) withDefaults() ExecOptions {
	if o.Provider == "" {
		o.Provider = "su"
	}
	for _, d := range []struct {
		v *time.Duration
		d time.Duration
	}{
		{&o.Tick, execDefaultTick}, {&o.Heartbeat, execDefaultHeartbeat}, {&o.LeaseTTL, execDefaultLeaseTTL},
		{&o.StartTimeout, execDefaultStartTimeout}, {&o.StopWait, execDefaultStopWait},
	} {
		if *d.v <= 0 {
			*d.v = d.d
		}
	}
	if o.clock == nil {
		o.clock = realClock{}
	}
	return o
}

// RunExec 运行 exec 协议直到该退出，返回进程的退出码（ExecExit*）。ctx 被取消（信号）视为被要求停止。
func RunExec(ctx context.Context, o ExecOptions) int {
	o = o.withDefaults()
	enc := json.NewEncoder(o.Out)
	enc.SetEscapeHTML(false)
	l := &execLoop{o: o, enc: enc}
	return l.run(ctx)
}

// execLoop 是 RunExec 的状态；只在 run 的那个 goroutine 里读写，不需要锁。
type execLoop struct {
	o    ExecOptions
	enc  *json.Encoder
	gone bool // 标准输出写失败：App 那边已经没了，不再写

	started    bool // 至少成功 start 过一次：此后才有租约
	startBy    time.Time
	leaseUntil time.Time

	nextSeq    uint64 // 下一次 LogsSince 要传的序号
	lastSent   Status
	haveSent   bool
	lastSendAt time.Time
}

// execInput 是读命令的 goroutine 交给主循环的一项：解析好的命令，或需要告知的事。
type execInput struct {
	cmd   execCommand
	warn  string // 这一行解析不了：告诉 App，继续运行
	fatal string // 读取失败且无法再同步（一行超过上限）：退出
	eof   bool   // 标准输入关闭（或读失败，管道已经坏了）
}

// readCommands 逐行读标准输入。done 关闭后不再阻塞地交付（主循环已经退出）。
func readCommands(r io.Reader, out chan<- execInput, done <-chan struct{}) {
	send := func(it execInput) bool {
		select {
		case out <- it:
			return true
		case <-done:
			return false
		}
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), execMaxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var c execCommand
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			if !send(execInput{warn: "无法理解的命令行（已忽略）: " + err.Error()}) {
				return
			}
			continue
		}
		if !send(execInput{cmd: c}) {
			return
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		send(execInput{fatal: fmt.Sprintf("标准输入里有一行超过 %d 字节，无法继续同步", execMaxLine)})
		return
	}
	send(execInput{eof: true})
}

func (l *execLoop) emit(ev ExecEvent) {
	if l.gone {
		return
	}
	if err := l.enc.Encode(ev); err != nil {
		l.gone = true
	}
}

func (l *execLoop) run(ctx context.Context) int {
	o := l.o
	in := make(chan execInput, 8)
	done := make(chan struct{})
	defer close(done)
	go readCommands(o.In, in, done)

	// 先建好定时器与超时点、再发 hello：App（与测试）看到 hello 时，驱动已经准备好接收命令与时间的推进。
	tk := o.clock.NewTicker(o.Tick)
	defer tk.Stop()
	l.startBy = o.clock.Now().Add(o.StartTimeout)

	uid := o.Uid
	l.emit(ExecEvent{Ev: "hello", Proto: ExecProto, Version: o.Version, Rev: o.Rev, Provider: o.Provider, Uid: &uid, Pid: o.Pid})

	for {
		if l.gone {
			return l.finish(execReasonPeerGone, ExecExitStopped)
		}
		select {
		case <-ctx.Done():
			return l.finish(execReasonSignal, ExecExitStopped)
		case it := <-in:
			if code, reason, quit := l.handle(it); quit {
				return l.finish(reason, code)
			}
		case <-tk.C():
			if code, reason, quit := l.tick(); quit {
				return l.finish(reason, code)
			}
		}
	}
}

// handle 处理读到的一项；quit 为真表示该退出了（code / reason 给 bye）。
func (l *execLoop) handle(it execInput) (code int, reason string, quit bool) {
	switch {
	case it.eof:
		return ExecExitStopped, execReasonEOF, true
	case it.fatal != "":
		l.emit(ExecEvent{Ev: "error", Msg: it.fatal})
		return ExecExitFailed, execReasonProtocol, true
	case it.warn != "":
		l.emit(ExecEvent{Ev: "warn", Msg: it.warn})
		return 0, "", false
	}
	now := l.o.clock.Now()
	// 任何一条能解析的命令行都算「App 还在」。
	if l.started {
		l.leaseUntil = now.Add(l.o.LeaseTTL)
	}
	switch it.cmd.Cmd {
	case "ping":
		l.emit(ExecEvent{Ev: "pong"})
		return 0, "", false
	case "stop":
		return ExecExitStopped, execReasonStop, true
	case "start":
		return l.start(it.cmd.Config, now)
	}
	l.emit(ExecEvent{Ev: "warn", Msg: fmt.Sprintf("不认识的命令 %q（已忽略）", it.cmd.Cmd)})
	return 0, "", false
}

// decodeConfig 严格解码 start 里的配置，并校验它与这个执行文件的权限提供者一致。
func (l *execLoop) decodeConfig(raw json.RawMessage) (Config, error) {
	var cfg Config
	if len(raw) == 0 {
		return cfg, errors.New("start 缺少 config")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("配置不是合法的 JSON: %w", err)
	}
	switch cfg.Provider {
	case "":
		cfg.Provider = l.o.Provider
	case l.o.Provider:
	default:
		return cfg, fmt.Errorf("配置里的权限提供者 %q 与这个执行文件（%s）不一致", cfg.Provider, l.o.Provider)
	}
	return cfg, nil
}

func (l *execLoop) start(raw json.RawMessage, now time.Time) (int, string, bool) {
	cfg, err := l.decodeConfig(raw)
	if err == nil {
		err = l.o.Runner.Start(cfg)
	}
	if err != nil {
		l.emit(ExecEvent{Ev: "error", Msg: err.Error()})
		if !l.started {
			// 第一次就起不来：留着一个什么都不做的 root 进程没有意义，让 App 立刻知道。
			return ExecExitFailed, execReasonStartFailed, true
		}
		return 0, "", false
	}
	l.started = true
	l.leaseUntil = now.Add(l.o.LeaseTTL)
	l.nextSeq = 0 // 每次 Start 都是新的日志环，序号从 0 重数
	l.emit(ExecEvent{Ev: "started"})
	l.flush(now, true)
	return 0, "", false
}

func (l *execLoop) tick() (code int, reason string, quit bool) {
	now := l.o.clock.Now()
	if !l.started {
		if !now.Before(l.startBy) {
			return ExecExitLease, execReasonStartTimeout, true
		}
		return 0, "", false
	}
	if !now.Before(l.leaseUntil) {
		return ExecExitLease, execReasonLease, true
	}
	l.flush(now, false)
	return 0, "", false
}

// flush 把新增的日志行与（变化了或到了心跳间隔的）状态发给 App。force 为真时无条件发一次状态。
func (l *execLoop) flush(now time.Time, force bool) {
	r := l.o.Runner
	lines, next, dropped := r.LogsSince(l.nextSeq)
	l.nextSeq = next
	if len(lines) > 0 || dropped > 0 {
		seq := next - uint64(len(lines)) // 这批第一行的序号
		for first := true; len(lines) > 0 || first; first = false {
			n := min(len(lines), execLogChunk)
			seq += uint64(n)
			ev := ExecEvent{Ev: "log", Lines: lines[:n], Next: seq}
			if first {
				ev.Dropped = dropped
			}
			l.emit(ev)
			lines = lines[n:]
		}
	}
	st := r.Status()
	if force || !l.haveSent || st != l.lastSent || now.Sub(l.lastSendAt) >= l.o.Heartbeat {
		l.emit(ExecEvent{Ev: "status", Status: &st})
		l.lastSent, l.haveSent, l.lastSendAt = st, true, now
	}
}

// finish 停止 Agent（如果起过）、发出最后的日志与状态，以 bye 收尾，返回退出码。
func (l *execLoop) finish(reason string, code int) int {
	o := l.o
	ev := ExecEvent{Ev: "bye", Reason: reason}
	if l.started {
		if err := o.Runner.Stop(o.StopWait); err != nil {
			l.emit(ExecEvent{Ev: "warn", Msg: err.Error()})
		}
		l.flush(o.clock.Now(), true)
		st := o.Runner.Status()
		ev.Status = &st
	}
	ev.Code = &code
	l.emit(ev)
	return code
}
