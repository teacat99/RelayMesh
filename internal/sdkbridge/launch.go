package sdkbridge

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 桥进程的启动与握手（官方协议 protocol.md）：带 CURSOR_API_KEY 启动可执行文件，扫描标准错误里唯一的一行
// `cursor-sdk-bridge ready {json}`，读令牌文件，Ping + GetVersion 握手，每个 RPC 带 Bearer。
// 一次运行一个桥（形态 A）：互不影响、内存随运行结束释放、崩溃只影响这一次运行。

const (
	readyPrefix = "cursor-sdk-bridge ready "

	// ProtocolVersion 是垫片认的协议版本；sdk.v1 只增不改，所以新版桥不会让它失效。
	ProtocolVersion = "sdk.v1"

	defaultStartTimeout  = 30 * time.Second
	defaultShutdownGrace = 2 * time.Second
	handshakeTimeout     = 15 * time.Second
	maxBridgeLine        = 64 << 10
	tokenDirPrefix       = "cursor-sdk-bridge-"
	maxTokenFileSize     = 4096
	ringLines            = 80
)

// requiredCapabilities 是垫片必需的能力串（官方清单有 12 项，这里只要用到的）。桥报告的清单非空而缺了其中任何一项就拒绝；
// 清单为空（桥没有声明）则放行，用到时由 RPC 自己报错。
var requiredCapabilities = []string{"agent.create", "agent.resume", "agent.send", "run.observe", "run.cancel", "cursor.catalog"}

// ErrBridgeStartTimeout：桥在时限内没有打出 ready 行。
var ErrBridgeStartTimeout = errors.New("SDK Bridge 启动超时（没有等到 ready 行）")

// CodeBridgeStartTimeout 是对应的本地原因码。
const CodeBridgeStartTimeout = "bridge_start_timeout"

// ReadyInfo 是桥的发现信息（ready 行里的 JSON）。令牌绝不出现在它的 String / 日志里。
type ReadyInfo struct {
	SchemaVersion       int
	ServerVersion       string
	PID                 int
	Transport           string
	Protocol            string
	Host                string
	Port                int
	URL                 string
	AuthTokenFile       string
	AuthToken           string // 老版本桥可能内联；有就优先，但绝不能记日志
	WorkspaceRef        string
	StateRoot           string
	MaxConcurrentAgents int64
	MaxMessageBytes     int64
}

// ParseReady 解析 ready 行里前缀之后的 JSON。
func ParseReady(payload string) (ReadyInfo, error) {
	o, ok := parseObj([]byte(payload))
	if !ok {
		return ReadyInfo{}, fmt.Errorf("%w：ready 行里的 JSON 不是对象", ErrBridgeIncompat)
	}
	return ReadyInfo{
		SchemaVersion:       int(o.num("schemaVersion", "schema_version")),
		ServerVersion:       o.str("serverVersion", "server_version"),
		PID:                 int(o.num("pid")),
		Transport:           o.str("transport"),
		Protocol:            o.str("protocol"),
		Host:                o.str("host"),
		Port:                int(o.num("port")),
		URL:                 o.str("url"),
		AuthTokenFile:       o.str("authTokenFile", "auth_token_file"),
		AuthToken:           o.str("authToken", "auth_token"),
		WorkspaceRef:        o.str("workspaceRef", "workspace_ref"),
		StateRoot:           o.str("stateRoot", "state_root"),
		MaxConcurrentAgents: o.num("maxConcurrentAgents", "max_concurrent_agents"),
		MaxMessageBytes:     o.num("maxMessageBytes", "max_message_bytes"),
	}, nil
}

func isLoopbackHost(h string) bool {
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// BaseURL 校验发现信息并返回要连接的地址：schemaVersion 必须是 1，transport tcp，protocol connect，
// 地址必须是回环（桥「默认只绑回环」，不是回环说明配置被改过——不信任）。
func (r ReadyInfo) BaseURL() (string, error) {
	switch {
	case r.SchemaVersion != 1:
		return "", fmt.Errorf("%w：ready 行的 schemaVersion=%d（只认 1）", ErrBridgeIncompat, r.SchemaVersion)
	case r.Transport != "tcp":
		return "", fmt.Errorf("%w：ready 行的 transport=%q（只认 tcp）", ErrBridgeIncompat, r.Transport)
	case r.Protocol != "connect":
		return "", fmt.Errorf("%w：ready 行的 protocol=%q（只认 connect）", ErrBridgeIncompat, r.Protocol)
	}
	raw := r.URL
	if raw == "" {
		if r.Host == "" || r.Port <= 0 {
			return "", fmt.Errorf("%w：ready 行里既没有 url 也没有 host 与 port", ErrBridgeIncompat)
		}
		raw = "http://" + net.JoinHostPort(strings.Trim(r.Host, "[]"), strconv.Itoa(r.Port))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return "", fmt.Errorf("%w：ready 行里的地址不是 http://主机:端口", ErrBridgeIncompat)
	}
	if !isLoopbackHost(u.Hostname()) {
		return "", fmt.Errorf("%w：桥监听的不是回环地址（%s），拒绝连接", ErrBridgeIncompat, u.Hostname())
	}
	if p, err := strconv.Atoi(u.Port()); err != nil || p < 1 || p > 65535 {
		return "", fmt.Errorf("%w：ready 行里的端口不对", ErrBridgeIncompat)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// readToken 取 Bearer 令牌：优先内联（老版本桥），否则读令牌文件。文件必须是属主为当前用户、
// 且组与其他人没有任何权限的普通文件（不是符号链接），不超过 4 KiB。返回令牌与桥建的临时目录（用来收尾删除；没有则为空）。
func (r ReadyInfo) readToken() (token, dir string, err error) {
	if r.AuthToken != "" {
		return strings.TrimSpace(r.AuthToken), "", nil
	}
	p := r.AuthTokenFile
	if p == "" {
		return "", "", fmt.Errorf("%w：ready 行里没有令牌文件", ErrBridgeIncompat)
	}
	if !filepath.IsAbs(p) {
		return "", "", fmt.Errorf("%w：令牌文件路径不是绝对路径", ErrBridgeIncompat)
	}
	info, err := os.Lstat(p)
	if err != nil {
		return "", "", fmt.Errorf("%w：令牌文件不存在或读不了", ErrBridgeIncompat)
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%w：令牌文件不是普通文件", ErrBridgeIncompat)
	}
	if !sameOwnerAndPrivate(info) {
		return "", "", fmt.Errorf("%w：令牌文件的属主或权限不安全（要求属主是当前用户且组与其他人无权限）", ErrBridgeIncompat)
	}
	if info.Size() == 0 || info.Size() > maxTokenFileSize {
		return "", "", fmt.Errorf("%w：令牌文件大小不合理（%d 字节）", ErrBridgeIncompat, info.Size())
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", "", fmt.Errorf("%w：读令牌文件失败", ErrBridgeIncompat)
	}
	token = strings.TrimSpace(string(data))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", "", fmt.Errorf("%w：令牌文件内容不对", ErrBridgeIncompat)
	}
	if d := filepath.Dir(p); strings.HasPrefix(filepath.Base(d), tokenDirPrefix) {
		dir = d
	}
	return token, dir, nil
}

// BridgeVersion 是 GetVersion 的结果。
type BridgeVersion struct {
	Bridge       string
	Protocol     string
	Capabilities []string
}

// LaunchConfig 是启动一个桥的全部输入。
type LaunchConfig struct {
	// BinPath 是桥可执行文件（cursor-sdk-bridge）。
	BinPath string
	// BinSHA256 非空时，启动前核对可执行文件的哈希（十六进制，不分大小写），不符拒绝。
	BinSHA256 string
	// Workspace 是桥的工作目录与 --workspace。
	Workspace string
	// StateRoot 是 --state-root：桥保存本地智能体状态的目录（每个工作目录一份，见 StateRootFor）。
	StateRoot string
	// Env 是交给桥的完整环境（用 BuildBridgeEnv 生成）。
	Env []string
	// StartTimeout 是等 ready 行的时限；0 = 30 秒。
	StartTimeout time.Duration
	// ShutdownGrace 是关闭时 Shutdown RPC 的宽限；0 = 2 秒。
	ShutdownGrace time.Duration
	// OOMScoreAdj 非零时调高桥的 oom_score_adj（Linux；调低需要特权，所以只接受正数）。
	OOMScoreAdj int
	// Redact 用来抹掉桥输出里的机密；令牌握手后会自动登记。
	Redact *Redactor
	// Logf 接收诊断（已脱敏、绝不含 ready 行原文）；nil = 不输出。
	Logf func(format string, args ...any)
}

// Bridge 是一个已经握手成功的桥进程。
type Bridge struct {
	Client  *Client
	Info    ReadyInfo
	Version BridgeVersion

	cmd         *exec.Cmd
	pid         int
	exited      chan struct{}
	waitErr     error
	ring        *lineRing
	tokenDir    string
	grace       time.Duration
	logf        func(string, ...any)
	readersDone chan struct{}
	pipes       []*os.File
	closeOnce   sync.Once
	closeErr    error
}

// PID 返回桥的进程号（也是它的进程组号）。
func (b *Bridge) PID() int { return b.pid }

// Done 在桥进程退出时关闭。
func (b *Bridge) Done() <-chan struct{} { return b.exited }

// Alive 表示桥进程还在。
func (b *Bridge) Alive() bool {
	select {
	case <-b.exited:
		return false
	default:
		return true
	}
}

// ExitErr 返回桥退出的原因（描述性字符串里有退出码 / 信号）；还没退出返回 nil。
func (b *Bridge) ExitErr() error {
	select {
	case <-b.exited:
		return b.waitErr
	default:
		return nil
	}
}

// StderrTail 返回桥最近输出的最多 n 行（已脱敏）。
func (b *Bridge) StderrTail(n int) string { return b.ring.Tail(n) }

// lineRing 是定长的最近输出缓冲。
type lineRing struct {
	mu    sync.Mutex
	lines []string
	max   int
}

func (r *lineRing) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) >= r.max {
		copy(r.lines, r.lines[1:])
		r.lines = r.lines[:len(r.lines)-1]
	}
	r.lines = append(r.lines, s)
}

// Tail 返回最后 n 行，换行连接。
func (r *lineRing) Tail(n int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	lines := r.lines
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// scanLines 逐行读 r，每行最多保留 maxLine 字节（超出的部分丢弃，行照样算一行）；读到 EOF 返回。
func scanLines(r io.Reader, maxLine int, fn func(line string)) {
	br := bufio.NewReaderSize(r, 32<<10)
	var cur []byte
	over := false
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(chunk) > 0 && !over {
			if len(cur)+len(chunk) > maxLine {
				chunk = chunk[:maxLine-len(cur)]
				over = true
			}
			cur = append(cur, chunk...)
		}
		if err != nil {
			if len(cur) > 0 {
				fn(string(cur))
			}
			return
		}
		if !isPrefix {
			fn(string(cur))
			cur, over = cur[:0], false
		}
	}
}

// StateRootFor 给每个工作目录一份独立的 SDK 状态目录（用户约束 4：每个项目独立智能体内存）。
func StateRootFor(stateDir, workspace string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(workspace)))
	return filepath.Join(stateDir, "store", hex.EncodeToString(sum[:8]))
}

func checkBinary(cfg LaunchConfig) error {
	if strings.TrimSpace(cfg.BinPath) == "" {
		return fmt.Errorf("%w：没有指定桥的位置（--bridge-bin、RELAYMESH_SDK_BRIDGE_BIN，或先运行 `relaymesh-sdk-agent bridge install` 安装官方桥）", ErrBridgeMissing)
	}
	st, err := os.Stat(cfg.BinPath)
	switch {
	case err != nil:
		return fmt.Errorf("%w：%s", ErrBridgeMissing, cfg.BinPath)
	case !st.Mode().IsRegular():
		return fmt.Errorf("%w：%s 不是普通文件", ErrBridgeMissing, cfg.BinPath)
	case runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0:
		return fmt.Errorf("%w：%s 没有执行权限", ErrBridgeMissing, cfg.BinPath)
	}
	if want := strings.ToLower(strings.TrimSpace(cfg.BinSHA256)); want != "" {
		f, err := os.Open(cfg.BinPath)
		if err != nil {
			return fmt.Errorf("%w：读不了 %s", ErrBridgeMissing, cfg.BinPath)
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return fmt.Errorf("%w：读 %s 失败", ErrBridgeMissing, cfg.BinPath)
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			return fmt.Errorf("%w：桥的 SHA256 与钉死的值不符（实际 %s…）", ErrBridgeIncompat, got[:12])
		}
	}
	return nil
}

type readyResult struct {
	info ReadyInfo
	err  error
}

// Launch 启动桥并完成握手。失败时桥已经被收拾干净。
func Launch(ctx context.Context, cfg LaunchConfig) (*Bridge, error) {
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = defaultStartTimeout
	}
	if cfg.ShutdownGrace <= 0 {
		cfg.ShutdownGrace = defaultShutdownGrace
	}
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if err := checkBinary(cfg); err != nil {
		return nil, err
	}
	args := []string{"--host", "127.0.0.1", "--port", "0"}
	if cfg.Workspace != "" {
		args = append(args, "--workspace", cfg.Workspace)
	}
	if cfg.StateRoot != "" {
		if err := os.MkdirAll(cfg.StateRoot, 0o700); err != nil {
			return nil, fmt.Errorf("sdkbridge: 建桥的状态目录失败：%w", err)
		}
		args = append(args, "--state-root", cfg.StateRoot)
	}
	cmd := exec.Command(cfg.BinPath, args...)
	cmd.Env = cfg.Env
	if st, err := os.Stat(cfg.Workspace); err == nil && st.IsDir() {
		cmd.Dir = cfg.Workspace
	}
	cmd.SysProcAttr = platformSysProcAttr()

	// 自己建管道（而不是 StdoutPipe）：exec 不会在 Wait 里提前关掉读端，崩溃前最后几行输出不会丢。
	errR, errW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		errR.Close()
		errW.Close()
		return nil, err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, outW, errW

	b := &Bridge{
		cmd:         cmd,
		exited:      make(chan struct{}),
		ring:        &lineRing{max: ringLines},
		grace:       cfg.ShutdownGrace,
		logf:        logf,
		readersDone: make(chan struct{}),
		pipes:       []*os.File{errR, outR},
	}
	redact := cfg.Redact
	if redact == nil {
		redact = NewRedactor()
	}

	// 在一个锁定了系统线程的协程里启动并 Wait 桥：Linux 的 Pdeathsig 绑「创建子进程的线程」，
	// 这个线程要活到桥退出，否则线程一退桥就被内核杀掉。
	startErr := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := cmd.Start(); err != nil {
			startErr <- err
			return
		}
		startErr <- nil
		b.waitErr = cmd.Wait()
		close(b.exited)
	}()
	if err := <-startErr; err != nil {
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		return nil, fmt.Errorf("%w：启动失败：%v", ErrBridgeMissing, shortExecErr(err))
	}
	outW.Close()
	errW.Close()
	b.pid = cmd.Process.Pid
	if cfg.OOMScoreAdj > 0 {
		if err := setOOMScoreAdj(b.pid, cfg.OOMScoreAdj); err != nil {
			logf("没能调高桥的 oom_score_adj：%v", shortExecErr(err))
		}
	}

	readyCh := make(chan readyResult, 1)
	var readers sync.WaitGroup
	readers.Add(2)
	go func() {
		defer readers.Done()
		found := false
		scanLines(errR, maxBridgeLine, func(line string) {
			if !found && strings.HasPrefix(line, readyPrefix) {
				found = true
				info, err := ParseReady(strings.TrimPrefix(line, readyPrefix))
				readyCh <- readyResult{info, err}
				return // ready 行原文不进缓冲：老版本桥可能内联令牌
			}
			b.ring.add(redact.String(line))
		})
	}()
	go func() {
		defer readers.Done()
		scanLines(outR, maxBridgeLine, func(line string) { b.ring.add("[stdout] " + redact.String(line)) })
	}()
	go func() { readers.Wait(); close(b.readersDone) }()

	fail := func(err error) (*Bridge, error) {
		b.hardClose()
		return nil, err
	}

	var res readyResult
	timer := time.NewTimer(cfg.StartTimeout)
	defer timer.Stop()
	select {
	case res = <-readyCh:
	case <-b.exited:
		b.waitReaders(500 * time.Millisecond)
		err := fmt.Errorf("%w（%s）：%s", ErrBridgeExited, exitDesc(b.waitErr), nonEmpty(b.ring.Tail(10), "没有任何输出"))
		b.hardClose() // 清掉可能残留在进程组里的子进程，并关管道
		return nil, err
	case <-timer.C:
		return fail(fmt.Errorf("%w：等了 %s", ErrBridgeStartTimeout, cfg.StartTimeout))
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	if res.err != nil {
		return fail(res.err)
	}
	b.Info = res.info
	base, err := res.info.BaseURL()
	if err != nil {
		return fail(err)
	}
	token, dir, err := res.info.readToken()
	if err != nil {
		return fail(err)
	}
	b.tokenDir = dir
	redact.Add(token)
	b.Client = NewClient(base, token)

	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := b.handshake(hctx); err != nil {
		return fail(err)
	}
	logf("桥已就绪：pid=%d 版本=%s 协议=%s", b.pid, b.Version.Bridge, b.Version.Protocol)
	return b, nil
}

// handshake 做 Ping + GetVersion，并核对协议版本与能力。
func (b *Bridge) handshake(ctx context.Context) error {
	var ping struct {
		Message string `json:"message"`
	}
	if err := b.Client.Unary(ctx, "SdkBridgeControlService", "Ping", nil, &ping); err != nil {
		var ce *ConnectError
		if errors.As(err, &ce) && ce.Code == "unauthenticated" {
			return fmt.Errorf("%w：桥拒绝了它自己给出的令牌（Ping 返回 unauthenticated）", ErrBridgeIncompat)
		}
		return err
	}
	var ver struct {
		BridgeVersion   string   `json:"bridgeVersion"`
		ProtocolVersion string   `json:"protocolVersion"`
		Capabilities    []string `json:"capabilities"`
	}
	if err := b.Client.Unary(ctx, "SdkBridgeControlService", "GetVersion", nil, &ver); err != nil {
		return err
	}
	b.Version = BridgeVersion{Bridge: ver.BridgeVersion, Protocol: ver.ProtocolVersion, Capabilities: ver.Capabilities}
	if ver.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("%w：桥的协议版本是 %q，垫片只认 %s", ErrBridgeIncompat, ver.ProtocolVersion, ProtocolVersion)
	}
	if len(ver.Capabilities) > 0 {
		have := map[string]bool{}
		for _, c := range ver.Capabilities {
			have[c] = true
		}
		var missing []string
		for _, c := range requiredCapabilities {
			if !have[c] {
				missing = append(missing, c)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%w：桥缺少必需的能力 %s", ErrBridgeIncompat, strings.Join(missing, "、"))
		}
	}
	return nil
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func exitDesc(err error) string {
	if err == nil {
		return "正常退出"
	}
	return err.Error()
}

// shortExecErr 把 exec / 文件系统错误压成不含路径之外信息的短文本。
func shortExecErr(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func (b *Bridge) waitReaders(d time.Duration) {
	select {
	case <-b.readersDone:
	case <-time.After(d):
	}
}

func (b *Bridge) waitExit(d time.Duration) bool {
	select {
	case <-b.exited:
		return true
	case <-time.After(d):
		return false
	}
}

// Close 干净地关闭桥：Shutdown RPC（带宽限）→ SIGTERM 进程组 → SIGKILL 进程组；最后清掉桥留下的令牌目录。
// 所有退出路径都走这一个序列；可重复调用。
func (b *Bridge) Close() error {
	b.closeOnce.Do(func() { b.closeErr = b.shutdown() })
	return b.closeErr
}

// KillGroup 立刻给桥的整个进程组发 SIGKILL（桥和它留在组里的子进程），不等待、不做清理；之后照常调 Close 收尾。
// 它是「收尾拖得太久」时的最后手段（见 RunConfig.StopDeadline）：桥卡住不响应 Shutdown 时，不等 Close 一层层升级，直接把组清掉。
// 可重复调用；桥已经退出时什么也不发生。
func (b *Bridge) KillGroup() {
	if b == nil || b.pid <= 0 {
		return
	}
	_ = signalGroup(b.pid, killSignal())
}

// 关闭序列各阶段的等待时间（变量只是为了让测试能缩短，生产里不改）。
var (
	shutdownSlack = 2 * time.Second // Shutdown RPC 的宽限之外再多等多久
	termWait      = 2 * time.Second // SIGTERM 之后等多久再 SIGKILL
	killWait      = 3 * time.Second // SIGKILL 之后最多等多久
)

func (b *Bridge) shutdown() error {
	if b.Alive() {
		if b.Client != nil {
			ctx, cancel := context.WithTimeout(context.Background(), b.grace+shutdownSlack)
			_ = b.Client.Unary(ctx, "SdkBridgeControlService", "Shutdown", map[string]any{"graceSeconds": int(b.grace / time.Second)}, nil)
			cancel()
		}
		if !b.waitExit(b.grace + shutdownSlack) {
			_ = signalGroup(b.pid, terminateSignal())
			if !b.waitExit(termWait) {
				_ = signalGroup(b.pid, killSignal())
				b.waitExit(killWait)
			}
		}
	}
	// 桥自己退出了，它的子进程（模型要求跑的命令）可能还在同一个进程组里：一并清掉。
	_ = signalGroup(b.pid, killSignal())
	b.waitReaders(500 * time.Millisecond)
	b.cleanup()
	if !b.Alive() {
		return nil
	}
	return fmt.Errorf("sdkbridge: 桥进程 %d 没能被关闭", b.pid)
}

// hardClose 是握手失败时的收尾：不走 Shutdown RPC，直接杀进程组。
func (b *Bridge) hardClose() {
	b.closeOnce.Do(func() {
		_ = signalGroup(b.pid, terminateSignal())
		if !b.waitExit(time.Second) {
			_ = signalGroup(b.pid, killSignal())
			b.waitExit(killWait)
		}
		_ = signalGroup(b.pid, killSignal())
		b.waitReaders(500 * time.Millisecond)
		b.cleanup()
	})
}

// cleanup 关闭管道读端，并删除桥留下的令牌目录（只删名字以 cursor-sdk-bridge- 开头、属主是当前用户的真目录）。
func (b *Bridge) cleanup() {
	for _, f := range b.pipes {
		_ = f.Close()
	}
	b.pipes = nil
	removeTokenDir(b.tokenDir)
}

func removeTokenDir(dir string) {
	if dir == "" || !filepath.IsAbs(dir) || !strings.HasPrefix(filepath.Base(dir), tokenDirPrefix) {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	_ = os.RemoveAll(dir)
}
