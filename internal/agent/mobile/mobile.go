// Package mobile 是把 Agent 嵌进别的进程的门面（#355：Android App 进程内的 c-shared 库）：启动、停止、状态、日志。
//
// 它不依赖 cgo，所以能在任何平台上单测；JNI 的翻译在 cmd/relaymesh-agent-android，只是把字符串收发接到这里。
//
// 约定：
//   - 一个进程里只有一个 Agent：Runner 持互斥锁，Start 在已运行 / 正在停止时返回错误；
//   - 配置只在启动时生效：外壳要改配置就先 Stop 再 Start（进程内，约一两秒 + 重连）；
//   - 运行的是现成的 cli.Run（`run --holder embedded …`），不改变 Agent 的任何行为；
//   - Stop 在有限时间内返回；超时不杀进程，状态保持 stopping，下次 Start 会拒绝直到真正停下。
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/cli"
)

// Config 是外壳传入的配置（JSON）。字段名即 JSON 键；未知键会被拒绝（外壳与库同一个 APK 里构建，写错了要立刻发现）。
type Config struct {
	// Server 是 Hub 的地址（https://… 或 wss://…；明文 http / ws 需要同时给 Insecure）。必填。
	Server string `json:"server"`
	// Pins 是固定的服务端证书指纹（sha256:…，可多个）；Hub 用自签名证书时必填，非交互环境不会弹「是否信任」的询问。
	Pins []string `json:"pins,omitempty"`
	// Insecure 允许明文 ws://（仅限完全受控的内网）。
	Insecure bool `json:"insecure,omitempty"`
	// DataDir 是 Agent 的数据目录（身份密钥、记录、模型执行输出、凭据库都在里面）。必填，绝对路径。
	DataDir string `json:"data_dir"`
	// HomeDir 是会话的 HOME；缺省 DataDir/home。TmpDir 是 TMPDIR；缺省 DataDir/tmp。
	// Go 在 Android 上的默认临时目录是 /data/local/tmp，App 身份写不进去，所以必须显式给。
	HomeDir string `json:"home_dir,omitempty"`
	TmpDir  string `json:"tmp_dir,omitempty"`

	// 本机一票否决（Hub 没有任何接口能改它们）与网关：
	DenyModelExec bool `json:"deny_model_exec,omitempty"`
	NoRecord      bool `json:"no_record,omitempty"`
	NoSSHGateway  bool `json:"no_ssh_gateway,omitempty"`
	// MaxSessions 是本机会话数上限（0 = Agent 默认）。Android 的幻影进程清理对全机后代进程总数有上限，外壳应给个保守值。
	MaxSessions int `json:"max_sessions,omitempty"`

	// 设备信息（不可信自报字段，用于让管理员在启用时辨认主机）：设备名当作主机名，系统描述如「Android 14 (API 34)」。
	DeviceName string `json:"device_name,omitempty"`
	DeviceInfo string `json:"device_info,omitempty"`
	// Provider 是本机选择的权限提供者（native / shizuku / su）；缺省 native。阶段 1 只有 native。
	Provider string `json:"provider,omitempty"`

	// LogFile 非空时把 Agent 的输出同步追加到这个文件（超过 256 KiB 的旧文件在启动时改名为 .1）。
	LogFile string `json:"log_file,omitempty"`
	// DeviceLogFile 是外壳自己的设备日志文件（App 的生命周期、保活巡检、退出记录），绝对路径。给出它（或 LogFile）之后，Agent 才具备
	// 「设备所有者允许时 Hub 可以读取这两份日志的最近几行」的能力（#427 第二增量）；是否允许由外壳在 DataDir 里写的开关文件决定，默认关闭。
	DeviceLogFile string `json:"device_log_file,omitempty"`
}

// 状态名。connecting / pending / online / retrying 与 agent.State 同名同义；stopped / starting / stopping 是门面自己的。
const (
	StateStopped  = "stopped"
	StateStarting = "starting"
	StateStopping = "stopping"
)

// Status 是 Agent 当前状态的快照（JSON 给外壳）。
type Status struct {
	State string `json:"state"`
	// Detail 是状态的补充说明：retrying 时是失败原因；stopped 时是上一次运行为什么结束（Exit 同值，便于外壳只读一个字段）。
	Detail string `json:"detail,omitempty"`
	// Code 是 retrying 时服务端的关闭码（没有则 0）；RetryMs 是下次重试前的等待毫秒数。
	Code    int   `json:"code,omitempty"`
	RetryMs int64 `json:"retry_ms,omitempty"`
	// Machine 是本机的机器码（身份已生成时才有）：管理员在 Web 上核对它再启用主机。
	Machine string `json:"machine,omitempty"`
	// Since 是进入当前状态的时刻（Unix 毫秒）。
	Since int64 `json:"since"`
	// Exit 是最近一次运行结束的原因（从未运行过为空）。
	Exit string `json:"exit,omitempty"`
}

// RunFunc 是运行 Agent 命令行的函数（默认 cli.Run；测试注入）。
type RunFunc func(ctx context.Context, args []string, env cli.Env) int

// Runner 管理进程内唯一的 Agent。零值不可用，用 NewRunner。
type Runner struct {
	version, rev string
	run          RunFunc
	setenv       func(key, value string) error
	now          func() time.Time

	mu       sync.Mutex
	st       Status
	running  bool // 运行 goroutine 还没有退出
	stopping bool
	cancel   context.CancelFunc
	done     chan struct{}
	dataDir  string
	logs     *ring
}

// NewRunner 创建运行 cli.Run 的 Runner。version / rev 是 Agent 的版本号与代码指纹（构建时注入，可为空）。
func NewRunner(version, rev string) *Runner {
	return &Runner{version: version, rev: rev, run: cli.Run, setenv: os.Setenv, now: time.Now,
		st: Status{State: StateStopped}, logs: newRing(nil)}
}

var (
	errRunning  = errors.New("Agent 已在运行：要改配置请先停止再启动")
	errStopping = errors.New("Agent 正在停止，请稍后再试")
)

// normalize 校验并补全默认值，返回副本。
func (c Config) normalize() (Config, error) {
	c.Server = strings.TrimSpace(c.Server)
	c.DataDir = strings.TrimSpace(c.DataDir)
	if c.Server == "" {
		return c, errors.New("缺少服务端地址（server）")
	}
	if c.DataDir == "" || !filepath.IsAbs(c.DataDir) {
		return c, errors.New("数据目录（data_dir）必须是绝对路径")
	}
	if c.MaxSessions < 0 {
		return c, errors.New("会话数上限（max_sessions）不能为负数")
	}
	// 服务端地址与证书指纹的写法由 Agent 自己的解析器校验：写错的配置在 Start 里同步报错，而不是启动后才在日志里失败。
	target, err := agent.ParseServer(c.Server)
	if err != nil {
		return c, err
	}
	if err := (agent.TrustOptions{Pins: c.Pins, Insecure: c.Insecure}).Validate(target); err != nil {
		return c, err
	}
	if c.HomeDir == "" {
		c.HomeDir = filepath.Join(c.DataDir, "home")
	}
	if c.TmpDir == "" {
		c.TmpDir = filepath.Join(c.DataDir, "tmp")
	}
	for _, d := range []string{c.HomeDir, c.TmpDir} {
		if !filepath.IsAbs(d) {
			return c, fmt.Errorf("目录 %q 必须是绝对路径", d)
		}
	}
	for name, p := range map[string]string{"log_file": c.LogFile, "device_log_file": c.DeviceLogFile} {
		if p != "" && !filepath.IsAbs(p) {
			return c, fmt.Errorf("日志文件（%s）必须是绝对路径", name)
		}
	}
	switch c.Provider {
	case "", "native", "shizuku", "su":
	default:
		return c, fmt.Errorf("不认识的权限提供者 %q（只能是 native / shizuku / su）", c.Provider)
	}
	return c, nil
}

// args 把配置翻成 cli 的命令行。只用 run：不触碰 install / supervise 等服务管理命令（Android 上没有它们的概念）。
func (c Config) args() []string {
	a := []string{"run", "--server", c.Server, "--data-dir", c.DataDir, "--holder", "embedded"}
	for _, p := range c.Pins {
		a = append(a, "--pin", strings.TrimSpace(p))
	}
	if c.Insecure {
		a = append(a, "--insecure")
	}
	if c.DenyModelExec {
		a = append(a, "--deny-model-exec")
	}
	if c.NoRecord {
		a = append(a, "--no-record")
	}
	if c.NoSSHGateway {
		a = append(a, "--no-ssh-gateway")
	}
	if c.MaxSessions > 0 {
		a = append(a, "--max-sessions", strconv.Itoa(c.MaxSessions))
	}
	return a
}

// env 是 Agent 需要的进程环境变量（HOME / TMPDIR 与外壳传入的设备信息）。空值也要设：重启时要覆盖上一次的值。
func (c Config) env() [][2]string {
	prov := c.Provider
	if prov == "" {
		prov = "native"
	}
	return [][2]string{
		{"HOME", c.HomeDir},
		{"TMPDIR", c.TmpDir},
		{agent.EnvAndroidName, c.DeviceName},
		{agent.EnvAndroidInfo, c.DeviceInfo},
		{agent.EnvProvider, prov},
		// 设备日志读取的两个来源：空值也要设，重启时才能覆盖上一次的值。
		{agent.EnvDeviceLog, c.DeviceLogFile},
		{agent.EnvAgentLog, c.LogFile},
	}
}

// Start 启动 Agent（非阻塞）。启动之后的失败（参数不被 cli 接受、服务端地址写错等）不会在这里返回，
// 而是让状态很快变成 stopped 并在 Detail / Exit 里写明原因，同时日志里有 cli 的原话。
func (r *Runner) Start(cfg Config) error {
	cfg, err := cfg.normalize()
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		if r.stopping {
			return errStopping
		}
		return errRunning
	}
	for _, d := range []string{cfg.DataDir, cfg.HomeDir, cfg.TmpDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("无法创建目录 %s: %w", d, err)
		}
	}
	for _, kv := range cfg.env() {
		if err := r.setenv(kv[0], kv[1]); err != nil {
			return fmt.Errorf("设置环境变量 %s 失败: %w", kv[0], err)
		}
	}

	var logFile *os.File
	if f := openLogFile(cfg.LogFile); f != nil {
		logFile = f
	}
	if logFile != nil {
		r.logs = newRing(logFile)
	} else {
		r.logs = newRing(nil)
	}
	logs := r.logs
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.cancel, r.done, r.running, r.stopping, r.dataDir = cancel, done, true, false, cfg.DataDir
	machine := ""
	if id, err := agent.LoadIdentity(cfg.DataDir); err == nil {
		machine = id.MachineCode()
	}
	r.st = Status{State: StateStarting, Since: r.now().UnixMilli(), Machine: machine, Exit: r.st.Exit}

	env := cli.Env{
		Version: r.version,
		Rev:     r.rev,
		Prog:    "relaymesh-agent",
		// 空的标准输入 = 非交互：未知证书不会弹询问（必须给 pins），也不会等待输入。
		Stdin:        strings.NewReader(""),
		Stdout:       logs,
		Stderr:       logs,
		Getenv:       os.Getenv,
		OnAgentEvent: r.onEvent,
	}
	args := cfg.args()
	go r.main(ctx, args, env, logs, logFile, done)
	return nil
}

// main 在自己的 goroutine 里运行 cli.Run，结束后落到 stopped 并写明原因。
func (r *Runner) main(ctx context.Context, args []string, env cli.Env, logs *ring, logFile *os.File, done chan struct{}) {
	code := -1
	panicked := ""
	func() {
		// 只有这个最外层 goroutine 的 panic 能在这里接住；Agent 内部其他 goroutine 的 panic 仍会带倒进程（与普通 Agent 一致）。
		defer func() {
			if p := recover(); p != nil {
				panicked = fmt.Sprint(p)
				fmt.Fprintf(logs, "Agent 异常终止: %s\n", panicked)
			}
		}()
		code = r.run(ctx, args, env)
	}()
	stopped := ctx.Err() != nil

	r.mu.Lock()
	exit := exitText(code, panicked, stopped, logs.Last())
	machine := r.st.Machine
	if machine == "" {
		if id, err := agent.LoadIdentity(r.dataDir); err == nil {
			machine = id.MachineCode()
		}
	}
	r.running, r.stopping, r.cancel = false, false, nil
	r.st = Status{State: StateStopped, Detail: exit, Exit: exit, Machine: machine, Since: r.now().UnixMilli()}
	r.mu.Unlock()

	if logFile != nil {
		_ = logFile.Close()
	}
	close(done)
}

// exitText 说明这次运行为什么结束。last 是日志里最后一行，在非正常结束时附上（cli 的错误原话在那里）。
func exitText(code int, panicked string, stopped bool, last string) string {
	switch {
	case panicked != "":
		return "Agent 异常终止: " + panicked
	case stopped && code == 0:
		return "已停止"
	case code == 0:
		return "Agent 已退出"
	}
	msg := fmt.Sprintf("Agent 退出，退出码 %d", code)
	if last != "" {
		msg += "：" + last
	}
	return msg
}

// onEvent 接收 Agent 的连接状态变化（同步调用，必须快）。正在停止时不覆盖 stopping。
func (r *Runner) onEvent(ev agent.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.running || r.stopping {
		return
	}
	st := Status{State: string(ev.State), Since: r.now().UnixMilli(), Machine: r.st.Machine, Exit: r.st.Exit}
	switch ev.State {
	case agent.StatePending:
		// 待启用时事件的说明就是机器码。
		if ev.Detail != "" {
			st.Machine = ev.Detail
		}
	case agent.StateRetrying:
		st.Detail, st.Code, st.RetryMs = ev.Detail, ev.Code, ev.Retry.Milliseconds()
	}
	r.st = st
}

// Stop 请求停止并等待 Agent 退出，最多等 timeout。没在运行时立即返回 nil。
// 超时返回错误但不杀进程：状态保持 stopping，Agent 之后停下来时会自己变成 stopped。
func (r *Runner) Stop(timeout time.Duration) error {
	r.mu.Lock()
	if !r.running {
		r.mu.Unlock()
		return nil
	}
	if !r.stopping {
		r.stopping = true
		r.st = Status{State: StateStopping, Since: r.now().UnixMilli(), Machine: r.st.Machine, Exit: r.st.Exit}
	}
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	select {
	case <-done:
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("停止超时（%s）：Agent 还在收尾，状态保持「正在停止」", timeout.Round(time.Millisecond))
	}
}

// Status 返回当前状态快照；不阻塞（只读受锁保护的副本）。
func (r *Runner) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.st
	if st.Machine == "" && r.dataDir != "" {
		if id, err := agent.LoadIdentity(r.dataDir); err == nil {
			st.Machine = id.MachineCode()
			r.st.Machine = st.Machine
		}
	}
	return st
}

// Logs 返回最近 n 行日志（n <= 0 为全部），一行一条，旧的在前。
func (r *Runner) Logs(n int) []string {
	r.mu.Lock()
	logs := r.logs
	r.mu.Unlock()
	return logs.Tail(n)
}

// LogsSince 返回序号 >= seq 的完整日志行（旧的在前），以及下次该传的序号 next；日志环只留最近 200 行，
// seq 之前的行已被挤掉时 dropped 是错过的行数。第一次传 0。每次 Start 都会换一个新的日志环、序号从 0 重新数，
// 所以调用方在重新启动之后要把 seq 清零（特权 exec 入口就是这样做的）。尚未换行的残片不返回。
func (r *Runner) LogsSince(seq uint64) (lines []string, next uint64, dropped uint64) {
	r.mu.Lock()
	logs := r.logs
	r.mu.Unlock()
	return logs.Since(seq)
}

// ---- 给 JNI 用的字符串接口（错误一律以文本返回，空串表示成功；JSON 出错不会 panic）----

// StartJSON 解析 JSON 配置并启动；返回空串表示成功，否则是错误说明。
func (r *Runner) StartJSON(raw string) string {
	var cfg Config
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return "配置不是合法的 JSON: " + err.Error()
	}
	if err := r.Start(cfg); err != nil {
		return err.Error()
	}
	return ""
}

// StopMs 停止并最多等 ms 毫秒；返回空串表示已停止（或本来就没在运行）。
func (r *Runner) StopMs(ms int) string {
	if ms <= 0 {
		ms = 8000
	}
	if err := r.Stop(time.Duration(ms) * time.Millisecond); err != nil {
		return err.Error()
	}
	return ""
}

// StatusJSON 返回 Status 的 JSON。
func (r *Runner) StatusJSON() string {
	b, err := json.Marshal(r.Status())
	if err != nil {
		return `{"state":"stopped","detail":"状态编码失败"}`
	}
	return string(b)
}

// LogsText 返回最近 n 行日志，换行连接。
func (r *Runner) LogsText(n int) string { return strings.Join(r.Logs(n), "\n") }

// MachineCode 返回 dataDir 下已有身份的机器码；还没有身份返回空串，读取失败返回 "error: …"。不会创建身份。
func MachineCode(dataDir string) string {
	id, err := agent.LoadIdentity(dataDir)
	switch {
	case err == nil:
		return id.MachineCode()
	case errors.Is(err, agent.ErrNoIdentity):
		return ""
	}
	return "error: " + err.Error()
}

// ResetIdentity 丢弃 dataDir 下的身份并生成新的（「撤销授权」），返回新的机器码；失败返回 "error: …"。
// 运行中的 Agent 仍持有旧身份，所以必须先停止，否则拒绝。旧机器码会留在 Hub 的主机列表里，需要管理员自行删除。
func (r *Runner) ResetIdentity(dataDir string) string {
	r.mu.Lock()
	running := r.running
	r.mu.Unlock()
	if running {
		return "error: Agent 正在运行，请先停止再撤销授权"
	}
	id, err := agent.ResetIdentity(dataDir)
	if err != nil {
		return "error: " + err.Error()
	}
	r.mu.Lock()
	r.st.Machine = id.MachineCode()
	r.mu.Unlock()
	return id.MachineCode()
}
