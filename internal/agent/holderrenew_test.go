package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
	"github.com/teacat99/RelayMesh/v2/internal/agent/ptyhost"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// ---------- 纯函数：新旧判断、严格空闲、设置与记录文件 ----------

func TestHolderStale(t *testing.T) {
	const revA, revB = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	cases := []struct {
		name         string
		agentV, agtR string
		holderV, hR  string
		stale        bool
		code         string
	}{
		{"指纹一致：同一份代码，版本号不同也不换", "v1.7.0", revA, "v1.6.0", revA, false, renewCodeCurrent},
		{"指纹不同且守护进程版本更旧：换", "v1.7.0", revA, "v1.6.0", revB, true, ""},
		{"指纹不同但守护进程版本更新：不换（Agent 回退过）", "v1.6.0", revA, "v1.7.0", revB, false, renewCodeCurrent},
		{"没有指纹，版本更旧：换", "v1.7.0", "", "v1.6.0", "", true, ""},
		{"只有一边有指纹：回退到版本号比较", "v1.7.0", revA, "v1.6.0", "", true, ""},
		{"没有指纹，版本一样：不换", "v1.7.0", "", "v1.7.0", "", false, renewCodeCurrent},
		{"没有指纹，守护进程更新：不换", "v1.6.0", "", "v1.7.0", "", false, renewCodeCurrent},
		{"分不出新旧（短哈希）：不动", "abc1234", "", "def5678", "", false, renewCodeUnknown},
		{"Agent 没有自报版本（非发布构建）：不判断", "", "", "v1.6.0", revB, false, renewCodeUnknown},
		{"守护进程没有版本：不换", "v1.7.0", revA, "", "", false, renewCodeCurrent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stale, code, why := holderStale(c.agentV, c.agtR, holder.IPCHello{Holder: c.holderV, Rev: c.hR})
			if stale != c.stale || code != c.code {
				t.Fatalf("stale=%v code=%q why=%q，期望 stale=%v code=%q", stale, code, why, c.stale, c.code)
			}
			if why == "" {
				t.Fatal("必须给出一句话说明")
			}
		})
	}
}

func TestBusyForRenewIsStrict(t *testing.T) {
	ok := WorkSample{Known: true, Persistent: true, RunsKnown: true}
	if why := ok.busyForRenew(); why != "" {
		t.Fatalf("完全空闲应当可以换新: %q", why)
	}
	cases := []struct {
		name string
		w    WorkSample
		want string
	}{
		{"看不清", WorkSample{Why: "连不上"}, "无法确认"},
		{"内嵌", WorkSample{Known: true, Persistent: false, RunsKnown: true}, "内嵌"},
		{"旧守护进程没报模型命令数", WorkSample{Known: true, Persistent: true}, "没法确认没有命令在跑"},
		// 与静默升级的 busy 不同：没人在看、也没人刚操作过的会话，换新照样会把它带走。
		{"有运行中的会话（没人在看）", WorkSample{Known: true, Persistent: true, RunsKnown: true, Running: 1}, "1 个运行中的会话"},
		{"有会话也有人在看", WorkSample{Known: true, Persistent: true, RunsKnown: true, Running: 2, Attached: 1}, "2 个运行中的会话"},
		{"有模型命令", WorkSample{Known: true, Persistent: true, RunsKnown: true, Runs: 3}, "3 个模型命令"},
	}
	for _, c := range cases {
		if why := c.w.busyForRenew(); !strings.Contains(why, c.want) {
			t.Errorf("%s: %q 里应有 %q", c.name, why, c.want)
		}
	}
	// 对照：同一个「有运行中的会话、没人在看、没人刚操作过」，静默升级的判断认为空闲（重启 Agent 不碰守护进程里的会话）。
	w := WorkSample{Known: true, Persistent: true, RunsKnown: true, Running: 1}
	if w.busy(time.Now(), 10*time.Minute) != "" {
		t.Fatal("对照用例失效：静默升级对这种情形应当是空闲")
	}
}

func TestSampleFromStatusRemembersWhetherRunsWereReported(t *testing.T) {
	zero := 0
	if w := sampleFromStatus(holder.IPCStatusReply{Hello: holder.IPCHello{Persistent: true}, Runs: &zero}); !w.RunsKnown || w.Runs != 0 {
		t.Fatalf("报告了 0 个命令也是「知道」: %+v", w)
	}
	if w := sampleFromStatus(holder.IPCStatusReply{Hello: holder.IPCHello{Persistent: true}}); w.RunsKnown {
		t.Fatalf("没有这个字段就是「不知道」: %+v", w)
	}
}

func TestHolderRenewSettings(t *testing.T) {
	if s := (HolderRenewConfig{}).Settings(); s.Problem != "" || s.IdleFor != 10*time.Minute || s.DrainTimeout != 30*time.Minute {
		t.Fatalf("默认值不对: %+v", s)
	}
	if s := (HolderRenewConfig{IdleMinutes: 3, DrainMinutes: 90}).Settings(); s.IdleFor != 3*time.Minute || s.DrainTimeout != 90*time.Minute {
		t.Fatalf("覆盖值不对: %+v", s)
	}
	for _, c := range []HolderRenewConfig{{IdleMinutes: -1}, {IdleMinutes: 24*60 + 1}, {DrainMinutes: -5}, {DrainMinutes: 99999}} {
		if (c.Settings()).Problem == "" {
			t.Errorf("%+v 应当不合规", c)
		}
	}
}

func TestHolderRenewConsentFile(t *testing.T) {
	dir := t.TempDir()
	if _, ok := ReadHolderRenew(dir); ok {
		t.Fatal("没有文件就是没有同意")
	}
	if err := WriteHolderRenew(dir, HolderRenewConfig{IdleMinutes: 7}); err != nil {
		t.Fatal(err)
	}
	cfg, ok := ReadHolderRenew(dir)
	if !ok || cfg.IdleMinutes != 7 || cfg.At == 0 {
		t.Fatalf("读回: %+v %v", cfg, ok)
	}
	if st, err := os.Stat(HolderRenewPath(dir)); err != nil || st.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("同意文件权限应是 0600: %v %v", st, err)
	}
	if err := WriteHolderRenew(dir, HolderRenewConfig{IdleMinutes: -3}); err == nil {
		t.Fatal("不合规的设置不能写入")
	}
	if got, _ := ReadHolderRenew(dir); got.IdleMinutes != 7 {
		t.Fatalf("写入被拒绝时不能改动原来的同意: %+v", got)
	}
	if err := RemoveHolderRenew(dir); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadHolderRenew(dir); ok {
		t.Fatal("收回之后就是没有同意")
	}
	if err := RemoveHolderRenew(dir); err != nil {
		t.Fatalf("重复收回不算错: %v", err)
	}
	if err := WriteHolderRenew("", HolderRenewConfig{}); err == nil {
		t.Fatal("没有数据目录必须报错")
	}
}

func TestHolderRenewConsentReadsUnclearAsOff(t *testing.T) {
	dir := t.TempDir()
	path := HolderRenewPath(dir)
	for name, content := range map[string]string{
		"不是 JSON": "enabled please",
		"过大":      `{"at":1,"pad":"` + strings.Repeat("x", maxHolderRenewBytes) + `"}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadHolderRenew(dir); ok {
			t.Errorf("%s：读不清楚的同意必须当作没有同意", name)
		}
	}
	// 符号链接、目录都不是普通文件。
	_ = os.Remove(path)
	if runtime.GOOS != "windows" {
		target := filepath.Join(dir, "real.json")
		if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadHolderRenew(dir); ok {
			t.Error("符号链接不能当作同意文件")
		}
		_ = os.Remove(path)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadHolderRenew(dir); ok {
		t.Error("目录不能当作同意文件")
	}
	_ = os.Remove(path)

	// 数值不合规时仍算「开着」：status 要能告诉所有者「开着，但设置有问题所以不会动」。
	if err := os.WriteFile(path, []byte(`{"idle_minutes": 99999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, ok := ReadHolderRenew(dir)
	if !ok || cfg.Settings().Problem == "" {
		t.Fatalf("应读到同意，并带着设置问题: %+v %v", cfg, ok)
	}
}

func TestHolderRenewStateRoundTripAndSanitizing(t *testing.T) {
	dir := t.TempDir()
	if _, ok := ReadHolderRenewState(dir); ok {
		t.Fatal("没有记录")
	}
	in := HolderRenewState{
		At: 100, Code: renewCodeRenewed, Detail: "已换新", Holder: "v1.7.0", PID: 42,
		Target: "v1.7.0|aaaaaaaaaaaa", Attempts: 1, DrainSince: 90, DrainPID: 41, DrainCancelable: true,
		RenewedAt: 99, RenewedTo: "v1.7.0",
	}
	if err := WriteHolderRenewState(dir, in); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadHolderRenewState(dir)
	if !ok || got != in {
		t.Fatalf("读回不一致:\n got %+v\nwant %+v", got, in)
	}

	// 磁盘上的内容不可信：未知结论、不合规的版本号、越界的数字、带控制字符的说明都要净化。
	bad := `{"at":5,"code":"<script>","detail":"a\u0000b\u001b[31m` + strings.Repeat("长", 500) + `","holder":"not a version!","attempts":-4,"drain_since":-1,"renewed_to":"x y"}`
	if err := os.WriteFile(HolderRenewStatePath(dir), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok = ReadHolderRenewState(dir)
	if !ok {
		t.Fatal("At 合规时仍应读到")
	}
	if got.Code != "" || got.Detail != "" || got.Holder != "" || got.RenewedTo != "" || got.Attempts != 0 || got.DrainSince != 0 {
		t.Fatalf("没有净化: %+v", got)
	}
	if err := ClearHolderRenewState(dir); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadHolderRenewState(dir); ok {
		t.Fatal("清掉之后没有记录")
	}
	if err := ClearHolderRenewState(dir); err != nil {
		t.Fatalf("重复清除不算错: %v", err)
	}
}

// ---------- 对着真的守护进程（进程内、真实的 Unix 套接字）演练 ----------

const (
	rigOld = "v1.6.0"
	rigNew = "v1.7.0"
	revOld = "aaaaaaaaaaaa"
	revNew = "bbbbbbbbbbbb"
)

// renewFarm 是一个能「换守护进程」的测试环境：同一个套接字背后，当前是第几代守护进程由它决定。
// 它同时扮演服务管理器（Restart=always）：守护进程收到排空请求并退出之后，过一小会儿拉起下一代。
type renewFarm struct {
	t      *testing.T
	dir    string
	socket string
	spawn  *ptyhost.FakeSpawner

	// 配置（启动前定好）。
	persistent bool
	auto       bool                                // 模拟 Restart=always：排空退出后自动换成下一代
	nextVer    func(gen int) (version, rev string) // 第 gen 代守护进程自报的版本与指纹

	mu       sync.Mutex
	gen      int
	host     *holder.Host
	cancel   context.CancelFunc
	done     chan struct{}
	stripCap bool // 模拟较旧的守护进程：握手之后抹掉 drain_ctl，Agent 就会走普通排空
	hook     func(c holder.Conn) holder.Conn
	dials    int
	restarts int
	sent     []holder.IPCShutdown // 客户端发出的全部关停帧
	version  string               // Agent 握手时自报的版本
	stopped  bool
}

func newRenewFarm(t *testing.T, gens func(gen int) (string, string)) *renewFarm {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的 AF_UNIX 行为由专门的实机验证覆盖")
	}
	dir, err := os.MkdirTemp("", "rmr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &renewFarm{
		t: t, dir: dir, socket: holder.SocketPath(dir), spawn: &ptyhost.FakeSpawner{},
		persistent: true, auto: true, nextVer: gens, version: rigNew,
	}
	t.Cleanup(f.stop)
	return f
}

// start 拉起第 f.gen 代守护进程。
func (f *renewFarm) start() {
	f.t.Helper()
	ver, rev := f.nextVer(f.gen)
	h, err := holder.NewHost(holder.HostOptions{
		Manager: holder.ManagerOptions{
			Spawner: f.spawn,
			Shell: func(rows, cols uint16) (ptyhost.Spec, error) {
				return ptyhost.Spec{Path: "/bin/fakeshell", Rows: rows, Cols: cols}, nil
			},
		},
		Version: ver, Rev: rev, Persistent: f.persistent,
		PID: 1000 + f.gen, // 一个进程里模拟多个守护进程：靠进程号区分
	})
	if err != nil {
		f.t.Fatal(err)
	}
	h.Start()
	ln, err := holder.Listen(f.socket, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = holder.ServeListener(ctx, ln, h, nil) }()
	f.mu.Lock()
	f.host, f.cancel, f.done = h, cancel, done
	f.mu.Unlock()
	if f.auto {
		go f.supervise(h, ctx)
	}
}

// supervise 模拟守护进程的运行循环与服务管理器：收到排空 / 关停请求后（排空要等没有会话与命令）退出，再拉起下一代。
func (f *renewFarm) supervise(h *holder.Host, ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case mode := <-h.ShutdownRequests():
		if mode == holder.ShutdownDrain {
			for {
				if s, r := h.RunningWork(); s+r == 0 {
					break
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		}
		time.Sleep(30 * time.Millisecond) // 真实的守护进程在轮询间隔之后才退出：给应答留出送达的时间
		f.retire()
		time.Sleep(20 * time.Millisecond) // RestartSec
		f.mu.Lock()
		if f.stopped {
			f.mu.Unlock()
			return
		}
		f.gen++
		f.restarts++
		f.mu.Unlock()
		f.start()
	}
}

// retire 让当前这一代退出（关会话、停监听）。
func (f *renewFarm) retire() {
	f.mu.Lock()
	h, cancel, done := f.host, f.cancel, f.done
	f.host, f.cancel, f.done = nil, nil, nil
	f.mu.Unlock()
	if h == nil {
		return
	}
	cancel()
	<-done
	h.Close(false)
}

func (f *renewFarm) stop() {
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	f.retire()
}

func (f *renewFarm) current() *holder.Host {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.host
}

func (f *renewFarm) restartCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.restarts
}

func (f *renewFarm) dialCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dials
}

func (f *renewFarm) shutdownFrames() []holder.IPCShutdown {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]holder.IPCShutdown(nil), f.sent...)
}

func (f *renewFarm) setHook(h func(c holder.Conn) holder.Conn) {
	f.mu.Lock()
	f.hook = h
	f.mu.Unlock()
}

func (f *renewFarm) setStripCap(v bool) {
	f.mu.Lock()
	f.stripCap = v
	f.mu.Unlock()
}

// DialAdmin 经真实的 socketSource 连当前这一代守护进程，并记录客户端发出的关停帧。
func (f *renewFarm) DialAdmin(ctx context.Context) (*holder.Client, error) {
	f.mu.Lock()
	f.dials++
	strip, hook := f.stripCap, f.hook
	f.mu.Unlock()
	cli, err := (&socketSource{path: f.socket, version: f.version}).DialAdmin(ctx)
	if err != nil {
		return nil, err
	}
	conn := holder.Conn(&frameTap{Conn: cli.Conn, farm: f})
	if hook != nil {
		conn = hook(conn)
	}
	cli.Conn = conn
	if strip {
		var caps []string
		for _, c := range cli.Hello.Caps {
			if c != holder.CapDrainCtl {
				caps = append(caps, c)
			}
		}
		cli.Hello.Caps = caps
	}
	return cli, nil
}

// frameTap 记录客户端发出的关停帧（看清楚发的是条件式排空、普通排空还是撤销）。
type frameTap struct {
	holder.Conn
	farm *renewFarm
}

func (c *frameTap) Write(ctx context.Context, typ holder.MsgType, data []byte) error {
	if typ == holder.MsgText {
		if t, _ := termproto.ParseType(data); t == holder.TIPCShutdown {
			var m holder.IPCShutdown
			if json.Unmarshal(data, &m) == nil {
				c.farm.mu.Lock()
				c.farm.sent = append(c.farm.sent, m)
				c.farm.mu.Unlock()
			}
		}
	}
	return c.Conn.Write(ctx, typ, data)
}

// statusTap 在第 n 个状态应答被客户端读到之前调用 on(n)：用来在「Agent 看到空闲」与「请求送达」之间塞进一个会话。
type statusTap struct {
	holder.Conn
	mu sync.Mutex
	n  int
	on func(n int)
}

func (c *statusTap) Read(ctx context.Context) (holder.MsgType, []byte, error) {
	typ, data, err := c.Conn.Read(ctx)
	if err == nil && typ == holder.MsgText {
		if t, _ := termproto.ParseType(data); t == holder.TIPCStatusReply {
			c.mu.Lock()
			c.n++
			n := c.n
			c.mu.Unlock()
			c.on(n)
		}
	}
	return typ, data, err
}

// renewRig 把农场、记录文件、假时钟与换新执行者装在一起。
type renewRig struct {
	t       *testing.T
	farm    *renewFarm
	r       *holderRenewer
	dataDir string
	ctx     context.Context

	mu             sync.Mutex
	now            time.Time
	logs           []string
	managedCalls   int
	installedCalls int
	managed        func(pid int) (bool, string)
	installed      func(version string) error
}

type rigOptions struct {
	agentVersion, agentRev string
	gens                   func(gen int) (string, string)
	embedded               bool // 会话由 Agent 进程自己持有（非持久）；零值是持久的外置守护进程
	noAuto                 bool
	cfg                    *HolderRenewConfig // nil = 开启并取默认值
	off                    bool               // 不写同意文件
}

func newRenewRig(t *testing.T, o rigOptions) *renewRig {
	t.Helper()
	if o.gens == nil {
		// 第 0 代是旧版本；之后每一代都是新版本。
		o.gens = func(gen int) (string, string) {
			if gen == 0 {
				return rigOld, revOld
			}
			return rigNew, revNew
		}
	}
	if o.agentVersion == "" && o.agentRev == "" {
		o.agentVersion, o.agentRev = rigNew, revNew
	}
	farm := newRenewFarm(t, o.gens)
	farm.persistent = !o.embedded
	farm.auto = !o.noAuto
	farm.version = o.agentVersion
	farm.start()

	g := &renewRig{
		t: t, farm: farm, dataDir: t.TempDir(), ctx: context.Background(),
		now:       time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC),
		managed:   func(int) (bool, string) { return true, "" },
		installed: func(string) error { return nil },
	}
	g.r = newHolderRenewer(HolderRenewOptions{
		DataDir: g.dataDir,
		Managed: func(_ context.Context, pid int) (bool, string) {
			g.mu.Lock()
			g.managedCalls++
			fn := g.managed
			g.mu.Unlock()
			return fn(pid)
		},
		Installed: func(_ context.Context, version string) error {
			g.mu.Lock()
			g.installedCalls++
			fn := g.installed
			g.mu.Unlock()
			return fn(version)
		},
		Now: func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now },
		Timing: HolderRenewTiming{
			Initial: time.Millisecond, Every: time.Minute, Off: 30 * time.Second, Slow: 15 * time.Minute,
			DrainPoll: time.Minute, IdleRecheck: 10 * time.Minute,
			RestartWait: 5 * time.Second, RestartPoll: 5 * time.Millisecond,
		},
	}, farm, o.agentVersion, o.agentRev, func(format string, args ...any) {
		g.mu.Lock()
		g.logs = append(g.logs, fmt.Sprintf(format, args...))
		g.mu.Unlock()
	})
	if !o.off {
		cfg := HolderRenewConfig{}
		if o.cfg != nil {
			cfg = *o.cfg
		}
		if err := WriteHolderRenew(g.dataDir, cfg); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func (g *renewRig) step() time.Duration { return g.r.step(g.ctx) }

func (g *renewRig) advance(d time.Duration) {
	g.mu.Lock()
	g.now = g.now.Add(d)
	g.mu.Unlock()
}

func (g *renewRig) state() HolderRenewState {
	g.t.Helper()
	s, ok := ReadHolderRenewState(g.dataDir)
	if !ok {
		g.t.Fatal("应当有记录文件")
	}
	return s
}

func (g *renewRig) logText() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return strings.Join(g.logs, "\n")
}

func (g *renewRig) calls() (managed, installed int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.managedCalls, g.installedCalls
}

// idleLongEnough 连着走几个周期，让「连续空闲」累计到默认的 10 分钟；最后一步之前都应当还在等。
func (g *renewRig) waitThroughIdle() {
	g.t.Helper()
	g.step() // 第一次观察到空闲：起点
	if g.state().Code != renewCodeWaiting {
		g.t.Fatalf("刚开始观察就换了: %+v", g.state())
	}
	g.advance(5 * time.Minute)
	g.step()
	if g.state().Code != renewCodeWaiting {
		g.t.Fatalf("才空闲 5 分钟就换了: %+v", g.state())
	}
	g.advance(5 * time.Minute)
}

func openSession(t *testing.T, h *holder.Host, name string) string {
	t.Helper()
	s, err := h.Manager().Open(name, 24, 80)
	if err != nil {
		t.Fatalf("开会话: %v", err)
	}
	return s.SID
}

// endAllSessions 让所有会话的终端退出，并等守护进程确实不再把它们算作运行中。
func endAllSessions(f *renewFarm) {
	f.t.Helper()
	for _, term := range f.spawn.Terminals() {
		term.Exit(ptyhost.ExitStatus{})
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h := f.current(); h == nil || h.Manager().RunningCount() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatal("会话没有在 3 秒内结束")
}

// ---------- 演练 ----------

func TestRenewNeverTouchesAnythingWithoutConsent(t *testing.T) {
	g := newRenewRig(t, rigOptions{off: true})
	for i := 0; i < 3; i++ {
		if d := g.step(); d != 30*time.Second {
			t.Fatalf("没有同意时只应按 Off 间隔重读同意文件: %v", d)
		}
		g.advance(time.Hour)
	}
	if g.farm.dialCount() != 0 {
		t.Fatalf("没有同意时一次都不该去连守护进程: %d", g.farm.dialCount())
	}
	if _, ok := ReadHolderRenewState(g.dataDir); ok {
		t.Fatal("没有同意时不该留下任何记录")
	}
	if m, i := g.calls(); m+i != 0 {
		t.Fatalf("没有同意时不该执行任何外部核对: %d %d", m, i)
	}
}

func TestRenewRefusesBadSettings(t *testing.T) {
	g := newRenewRig(t, rigOptions{off: true})
	if err := os.WriteFile(HolderRenewPath(g.dataDir), []byte(`{"idle_minutes": 99999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	g.step()
	if s := g.state(); s.Code != renewCodeProblem || !strings.Contains(s.Detail, "24 小时") {
		t.Fatalf("设置不合规应如实说明: %+v", s)
	}
	if g.farm.dialCount() != 0 || g.farm.restartCount() != 0 {
		t.Fatal("设置不合规时不该去碰守护进程")
	}
}

func TestRenewHappyPathWithConditionalDrain(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	g.waitThroughIdle()
	if n := g.farm.restartCount(); n != 0 {
		t.Fatalf("空闲时长不够就换了: %d", n)
	}
	if frames := g.farm.shutdownFrames(); len(frames) != 0 {
		t.Fatalf("空闲时长不够时不该发任何关停帧: %+v", frames)
	}

	g.step() // 满 10 分钟：换
	s := g.state()
	if s.Code != renewCodeRenewed || s.RenewedTo != rigNew || s.Holder != rigNew {
		t.Fatalf("应当换新成功: %+v", s)
	}
	if s.Attempts != 0 || s.DrainSince != 0 || s.Target != "" {
		t.Fatalf("成功之后尝试记录与进行中的排空应清零: %+v", s)
	}
	if g.farm.restartCount() != 1 {
		t.Fatalf("应换过一次: %d", g.farm.restartCount())
	}
	frames := g.farm.shutdownFrames()
	if len(frames) != 1 || frames[0].Mode != holder.ShutdownDrain || !frames[0].IfIdle {
		t.Fatalf("较新的守护进程应走条件式排空（只发一帧，带 IfIdle）: %+v", frames)
	}
	if m, i := g.calls(); m != 1 || i != 1 {
		t.Fatalf("动手前应核对一次托管与一次已安装的程序: managed=%d installed=%d", m, i)
	}
	if log := g.logText(); !strings.Contains(log, "请求它换新") || !strings.Contains(log, "已换新到 "+rigNew) {
		t.Fatalf("日志里应有请求与完成: %s", log)
	}

	// 换完之后再检查：已经是同一份代码，什么都不做。
	g.advance(5 * time.Minute)
	g.step()
	if g.state().Code != renewCodeCurrent || g.farm.restartCount() != 1 {
		t.Fatalf("换完之后不该再动: %+v restarts=%d", g.state(), g.farm.restartCount())
	}
}

func TestRenewWaitsWhileAnySessionIsRunning(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	openSession(t, g.farm.current(), "build") // 没有人在看、也没有人刚操作过：静默升级会认为空闲，换新不行
	for i := 0; i < 6; i++ {
		g.step()
		if s := g.state(); s.Code != renewCodeWaiting || !strings.Contains(s.Detail, "1 个运行中的会话") {
			t.Fatalf("第 %d 轮：有会话在运行就必须等: %+v", i, s)
		}
		g.advance(15 * time.Minute)
	}
	if g.farm.restartCount() != 0 || len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("有会话在运行时绝不能动守护进程")
	}
	if m, i := g.calls(); m+i != 0 {
		t.Fatalf("忙的时候不该白白执行外部核对: %d %d", m, i)
	}

	// 会话结束之后，要重新连续空闲满 10 分钟才换。
	endAllSessions(g.farm)
	g.step()
	if g.state().Code != renewCodeWaiting {
		t.Fatalf("刚空闲就换了: %+v", g.state())
	}
	g.advance(10 * time.Minute)
	g.step()
	if g.state().Code != renewCodeRenewed {
		t.Fatalf("连续空闲满之后应当换: %+v", g.state())
	}
}

func TestRenewABusyMomentRestartsTheClock(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	g.step()
	g.advance(9 * time.Minute)
	openSession(t, g.farm.current(), "blip")
	g.step() // 不空闲：从头计时
	endAllSessions(g.farm)
	g.advance(time.Minute)
	g.step() // 刚恢复空闲：起点
	g.advance(9 * time.Minute)
	g.step()
	if g.state().Code != renewCodeWaiting || g.farm.restartCount() != 0 {
		t.Fatalf("中途忙过一次，之前攒的空闲时间不能算: %+v", g.state())
	}
	g.advance(time.Minute)
	g.step()
	if g.state().Code != renewCodeRenewed {
		t.Fatalf("从恢复空闲起满 10 分钟应当换: %+v", g.state())
	}
}

// 这是整个机制最关键的安全性质：Agent 看到空闲、到请求送达之间到来的会话不会被带走。
func TestRenewASessionArrivingAfterTheFreshStatusIsNotTaken(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	host := g.farm.current()
	g.waitThroughIdle()

	var opened sync.Once
	g.farm.setHook(func(c holder.Conn) holder.Conn {
		return &statusTap{Conn: c, on: func(n int) {
			// 第 2 个状态应答是动手前「最后一次确认」：在 Agent 读到它之后、请求发出之前，让一个会话进来。
			if n == 2 {
				opened.Do(func() { openSession(t, host, "late-arrival") })
			}
		}}
	})
	g.step()
	s := g.state()
	if s.Code != renewCodeWaiting || !strings.Contains(s.Detail, "有了会话或命令") {
		t.Fatalf("最后一刻来了会话，换新必须被守护进程拒绝并如实说明: %+v", s)
	}
	if s.Attempts != 0 || s.DrainSince != 0 {
		t.Fatalf("被拒绝的请求不占尝试次数、也不留下进行中的排空: %+v", s)
	}
	if host.Draining() {
		t.Fatal("守护进程不能因此进入排空")
	}
	if g.farm.restartCount() != 0 {
		t.Fatal("不能换")
	}
	if got := host.Manager().RunningCount(); got != 1 {
		t.Fatalf("新来的会话必须还在: %d", got)
	}
	if frames := g.farm.shutdownFrames(); len(frames) != 1 || !frames[0].IfIdle {
		t.Fatalf("应只发过一帧条件式排空: %+v", frames)
	}
	// 守护进程没有被「毒化」：会话结束、重新连续空闲之后照常换。
	g.farm.setHook(nil)
	endAllSessions(g.farm)
	g.advance(time.Minute)
	g.step()
	g.advance(10 * time.Minute)
	g.step()
	if g.state().Code != renewCodeRenewed {
		t.Fatalf("之后应当能正常换: %+v", g.state())
	}
}

func TestRenewLastLookCatchesASessionThatArrivedDuringThePreflight(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	host := g.farm.current()
	g.waitThroughIdle()
	// 核对托管与程序要执行外部命令，可能要几秒：这期间来的会话由「动手前最后一次状态」挡住，请求根本不发。
	g.mu.Lock()
	g.installed = func(string) error { openSession(t, host, "during-preflight"); return nil }
	g.mu.Unlock()
	g.step()
	if s := g.state(); s.Code != renewCodeWaiting || !strings.Contains(s.Detail, "最后一次确认") {
		t.Fatalf("应在最后一次确认时发现: %+v", s)
	}
	if len(g.farm.shutdownFrames()) != 0 || host.Draining() {
		t.Fatal("发现不空闲之后不能发任何请求")
	}
	if g.state().Attempts != 0 {
		t.Fatal("没发请求就不占尝试次数")
	}
}

func TestRenewOlderHolderGetsAPlainDrainAfterAFreshIdleCheck(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	g.farm.setStripCap(true) // 模拟较旧的守护进程：握手里没有 drain_ctl
	g.waitThroughIdle()
	g.step()
	s := g.state()
	if s.Code != renewCodeRenewed {
		t.Fatalf("旧守护进程应当用普通排空换新: %+v", s)
	}
	frames := g.farm.shutdownFrames()
	if len(frames) != 1 || frames[0].Mode != holder.ShutdownDrain || frames[0].IfIdle {
		t.Fatalf("旧守护进程不认条件式排空：只能发一个不带 IfIdle 的普通排空: %+v", frames)
	}
	if !strings.Contains(g.logText(), "普通排空") {
		t.Fatalf("日志要写明走的是哪条路径: %s", g.logText())
	}
}

func TestRenewPreflightRefusals(t *testing.T) {
	t.Run("不是由服务管理器托管", func(t *testing.T) {
		g := newRenewRig(t, rigOptions{})
		g.mu.Lock()
		g.managed = func(int) (bool, string) { return false, "单元的 MainPID 是 0" }
		g.mu.Unlock()
		g.waitThroughIdle()
		g.step()
		if s := g.state(); s.Code != renewCodeUnmanaged || !strings.Contains(s.Detail, "单元的 MainPID 是 0") {
			t.Fatalf("应如实说明: %+v", s)
		}
		if g.farm.restartCount() != 0 || len(g.farm.shutdownFrames()) != 0 {
			t.Fatal("退出后不会被拉起的守护进程绝不能请求它退出")
		}
		if _, i := g.calls(); i != 0 {
			t.Fatalf("没通过托管核对就不必再核对程序: %d", i)
		}
	})
	t.Run("磁盘上的程序没通过核对", func(t *testing.T) {
		g := newRenewRig(t, rigOptions{})
		g.mu.Lock()
		g.installed = func(string) error { return errors.New("磁盘上的程序自报版本是 v1.5.0") }
		g.mu.Unlock()
		g.waitThroughIdle()
		g.step()
		if s := g.state(); s.Code != renewCodeInstalled || !strings.Contains(s.Detail, "v1.5.0") {
			t.Fatalf("应如实说明: %+v", s)
		}
		if g.farm.restartCount() != 0 || len(g.farm.shutdownFrames()) != 0 {
			t.Fatal("拉起来的程序不对就不能让守护进程退出")
		}
	})
	t.Run("没有核对途径", func(t *testing.T) {
		g := newRenewRig(t, rigOptions{})
		g.r.opts.Managed = nil
		g.waitThroughIdle()
		g.step()
		if g.state().Code != renewCodeUnmanaged || len(g.farm.shutdownFrames()) != 0 {
			t.Fatalf("没有判断是否托管的途径就不动: %+v", g.state())
		}
		g2 := newRenewRig(t, rigOptions{})
		g2.r.opts.Installed = nil
		g2.waitThroughIdle()
		g2.step()
		if g2.state().Code != renewCodeInstalled || len(g2.farm.shutdownFrames()) != 0 {
			t.Fatalf("没有核对程序的途径就不动: %+v", g2.state())
		}
	})
}

func TestRenewLeavesAHolderThatIsNotBehindAlone(t *testing.T) {
	g := newRenewRig(t, rigOptions{gens: func(int) (string, string) { return rigNew, revNew }})
	for i := 0; i < 4; i++ {
		g.step()
		if g.state().Code != renewCodeCurrent {
			t.Fatalf("同一份代码不该等空闲、更不该换: %+v", g.state())
		}
		g.advance(10 * time.Minute)
	}
	if g.farm.restartCount() != 0 || len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("不落后就不动")
	}
	if m, i := g.calls(); m+i != 0 {
		t.Fatalf("不落后就不必做任何外部核对: %d %d", m, i)
	}
	// 守护进程比 Agent 还新（Agent 回退过）：同样不动。
	g2 := newRenewRig(t, rigOptions{agentVersion: rigOld, agentRev: revOld, gens: func(int) (string, string) { return rigNew, revNew }})
	g2.step()
	if g2.state().Code != renewCodeCurrent || len(g2.farm.shutdownFrames()) != 0 {
		t.Fatalf("守护进程更新时不动: %+v", g2.state())
	}
	// Agent 自己没有版本（非发布构建）：不判断。
	g3 := newRenewRig(t, rigOptions{})
	g3.r.version, g3.r.rev = "", ""
	g3.step()
	if g3.state().Code != renewCodeUnknown || len(g3.farm.shutdownFrames()) != 0 {
		t.Fatalf("没有版本信息不判断: %+v", g3.state())
	}
}

func TestRenewDoesNothingForAnEmbeddedHost(t *testing.T) {
	g := newRenewRig(t, rigOptions{embedded: true}) // 会话与 Agent 同生共死
	g.step()
	if s := g.state(); s.Code != renewCodeEmbedded {
		t.Fatalf("内嵌模式没有独立的守护进程: %+v", s)
	}
	if len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("内嵌的宿主不该被请求退出")
	}
}

func TestRenewReportsAMissingHolder(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	g.farm.retire() // 守护进程不在了
	g.farm.mu.Lock()
	g.farm.stopped = true
	g.farm.mu.Unlock()
	g.step()
	if s := g.state(); s.Code != renewCodeNoHolder || !strings.Contains(s.Detail, "连不上") {
		t.Fatalf("应如实报告: %+v", s)
	}
}

func TestRenewWaitsForAnUpgradeTransactionToFinish(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	if _, err := BeginUpgradeTxn(g.dataDir, UpgradeTxn{From: rigOld, To: rigNew, BinPath: "/x/bin", PrevPath: "/x/prev"},
		90*time.Second, 60*time.Second, TxnEnv{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		g.step()
		if s := g.state(); s.Code != renewCodeUpgrading {
			t.Fatalf("Agent 的升级事务没收尾时不换守护进程: %+v", s)
		}
		g.advance(15 * time.Minute)
	}
	if g.farm.restartCount() != 0 || len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("不该动")
	}
}

func TestRenewDoesNotJoinADrainItDidNotStart(t *testing.T) {
	g := newRenewRig(t, rigOptions{noAuto: true})
	host := g.farm.current()
	host.RequestShutdown(holder.ShutdownDrain) // 别人（例如所有者在本机 holder restart --drain）发起的
	g.step()
	if s := g.state(); s.Code != renewCodeForeign {
		t.Fatalf("别人发起的排空不插手: %+v", s)
	}
	if len(g.farm.shutdownFrames()) != 0 {
		t.Fatalf("不该发任何帧（更不能撤销别人的排空）: %+v", g.farm.shutdownFrames())
	}
	if !host.Draining() {
		t.Fatal("别人的排空必须原样保留")
	}
}

func TestRenewBudgetStopsAfterTwoFailedAttempts(t *testing.T) {
	// 守护进程每次被拉起仍是旧版本（磁盘上被拉起的程序不是 Agent 这一份）。
	g := newRenewRig(t, rigOptions{gens: func(int) (string, string) { return rigOld, revOld }})
	g.waitThroughIdle()
	for i := 1; i <= 2; i++ {
		g.step()
		s := g.state()
		if s.Code != renewCodeFailed || s.Attempts != i || !strings.Contains(s.Detail, "仍然是旧版本") {
			t.Fatalf("第 %d 次应记为失败: %+v", i, s)
		}
		if s.DrainSince != 0 {
			t.Fatalf("失败之后不该留着进行中的排空: %+v", s)
		}
		g.advance(15 * time.Minute)
	}
	if g.farm.restartCount() != 2 {
		t.Fatalf("应只换过两次: %d", g.farm.restartCount())
	}
	g.step()
	if s := g.state(); s.Code != renewCodePaused || s.Attempts != 2 {
		t.Fatalf("试满之后应当暂停: %+v", s)
	}
	for i := 0; i < 3; i++ {
		g.advance(time.Hour)
		g.step()
	}
	if g.farm.restartCount() != 2 {
		t.Fatalf("暂停之后不能再动: %d", g.farm.restartCount())
	}

	// 所有者重新 enable（清掉记录）：重新给一次机会。
	if err := ClearHolderRenewState(g.dataDir); err != nil {
		t.Fatal(err)
	}
	g.r.memTarget, g.r.memAttempts = "", 0 // 重启 Agent 之后的内存备份也是空的
	g.advance(15 * time.Minute)
	g.step() // 暂停期间不累计空闲：重新开始观察
	if g.farm.restartCount() != 2 {
		t.Fatalf("重新 enable 之后也要先重新观察连续空闲: %d", g.farm.restartCount())
	}
	g.advance(10 * time.Minute)
	g.step()
	if g.farm.restartCount() != 3 {
		t.Fatalf("重新 enable 之后应当再试: %d", g.farm.restartCount())
	}
}

func TestRenewBudgetStartsOverForANewAgentVersion(t *testing.T) {
	g := newRenewRig(t, rigOptions{gens: func(int) (string, string) { return rigOld, revOld }})
	g.waitThroughIdle()
	for i := 0; i < 2; i++ {
		g.step()
		g.advance(15 * time.Minute)
	}
	g.step()
	if g.state().Code != renewCodePaused {
		t.Fatalf("应已暂停: %+v", g.state())
	}
	// Agent 升到了更新的版本：目标变了，预算从头算。
	g.r.version, g.r.rev = "v1.8.0", "cccccccccccc"
	g.advance(15 * time.Minute)
	g.step() // 暂停期间不累计空闲：重新开始观察
	if g.state().Code == renewCodePaused {
		t.Fatalf("新的 Agent 版本不该继续停在暂停: %+v", g.state())
	}
	g.advance(10 * time.Minute)
	g.step()
	if s := g.state(); s.Code == renewCodePaused || g.farm.restartCount() != 3 {
		t.Fatalf("新的 Agent 版本应当重新开始: %+v restarts=%d", s, g.farm.restartCount())
	}
}

func TestRenewInMemoryBudgetSurvivesALostStateFile(t *testing.T) {
	g := newRenewRig(t, rigOptions{gens: func(int) (string, string) { return rigOld, revOld }})
	g.waitThroughIdle()
	for i := 0; i < 2; i++ {
		g.step()
		_ = ClearHolderRenewState(g.dataDir) // 记录文件被删（或读不清）：磁盘上的账没了
		g.advance(15 * time.Minute)
	}
	g.step()
	if g.farm.restartCount() != 2 {
		t.Fatalf("记录丢了，同一个进程也不能无限重试: restarts=%d", g.farm.restartCount())
	}
}

func TestRenewRefusesToActWhenItCannotRecordTheAttempt(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	g.waitThroughIdle()
	// 让记录文件的位置变成一个目录：写不进去。
	if err := os.Remove(HolderRenewStatePath(g.dataDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(HolderRenewStatePath(g.dataDir), 0o700); err != nil {
		t.Fatal(err)
	}
	g.step()
	if g.farm.restartCount() != 0 || len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("记不下账就不能动手")
	}
	if !strings.Contains(g.logText(), "无法写记录文件") {
		t.Fatalf("应写日志说明: %s", g.logText())
	}
	if g.r.attempts() != 0 {
		t.Fatalf("没动手就不占尝试次数: %d", g.r.attempts())
	}
}

// ---------- 进行中的排空：接上、超时撤销、卡住 ----------

func presetDrain(t *testing.T, g *renewRig, pid int, since time.Time, cancelable bool) {
	t.Helper()
	if err := WriteHolderRenewState(g.dataDir, HolderRenewState{
		At: since.Unix(), Code: renewCodeDraining, Detail: "x", Holder: rigOld, PID: pid,
		Target: g.r.target(), Attempts: 1, DrainSince: since.Unix(), DrainPID: pid, DrainCancelable: cancelable,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRenewResumeKeepsWaitingInsideTheDrainTimeout(t *testing.T) {
	g := newRenewRig(t, rigOptions{noAuto: true})
	host := g.farm.current()
	openSession(t, host, "long-job")
	host.RequestShutdown(holder.ShutdownDrain) // 我们的排空（会话还在跑，所以没退出）
	presetDrain(t, g, 1000, g.now.Add(-10*time.Minute), true)
	d := g.step()
	s := g.state()
	if s.Code != renewCodeDraining || !strings.Contains(s.Detail, "1 个会话") {
		t.Fatalf("超时之前应继续等，并如实说明: %+v", s)
	}
	if d != time.Minute {
		t.Fatalf("应按 DrainPoll 复查: %v", d)
	}
	if !host.Draining() || len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("超时之前不能撤销")
	}
}

func TestRenewCancelsItsOwnDrainAfterTheTimeout(t *testing.T) {
	g := newRenewRig(t, rigOptions{noAuto: true})
	host := g.farm.current()
	openSession(t, host, "long-job")
	host.RequestShutdown(holder.ShutdownDrain)
	presetDrain(t, g, 1000, g.now.Add(-31*time.Minute), true)
	g.step()
	s := g.state()
	if s.Code != renewCodeCancelled || s.DrainSince != 0 || s.DrainPID != 0 {
		t.Fatalf("超时应撤销排空并清掉进行中的记录: %+v", s)
	}
	if host.Draining() {
		t.Fatal("守护进程应已恢复接受新会话")
	}
	frames := g.farm.shutdownFrames()
	if len(frames) != 1 || frames[0].Mode != holder.ShutdownCancelDrain {
		t.Fatalf("应发一个撤销帧: %+v", frames)
	}
	if _, err := host.Manager().Open("after-cancel", 24, 80); err != nil {
		t.Fatalf("撤销之后应能开新会话: %v", err)
	}
	if !strings.Contains(g.logText(), "已撤销排空") {
		t.Fatalf("日志: %s", g.logText())
	}
}

func TestRenewSaysStuckWhenAnOlderHolderCannotCancel(t *testing.T) {
	g := newRenewRig(t, rigOptions{noAuto: true})
	g.farm.setStripCap(true)
	host := g.farm.current()
	openSession(t, host, "long-job")
	host.RequestShutdown(holder.ShutdownDrain)
	presetDrain(t, g, 1000, g.now.Add(-31*time.Minute), false)
	g.step()
	s := g.state()
	if s.Code != renewCodeStuck || !strings.Contains(s.Detail, "holder restart") {
		t.Fatalf("旧守护进程撤销不了，应如实说明并给出恢复办法: %+v", s)
	}
	if !host.Draining() {
		t.Fatal("撤销不了就不要假装撤销")
	}
	if len(g.farm.shutdownFrames()) != 0 {
		t.Fatalf("对旧守护进程不能发任何新协议的帧: %+v", g.farm.shutdownFrames())
	}
}

func TestRenewOnlyCancelsADrainTheRecordSaysWasAskedForConditionally(t *testing.T) {
	// 记录说当时发的是普通排空（守护进程没有条件排空的能力），可眼前这个守护进程其实会撤销（记录被手工改过，或与现实不一致）：
	// 撤销只给记录里有把握的那种排空——这里宁可如实说「卡住了」并给出恢复办法，也不替一个来历不清的排空发撤销帧。
	g := newRenewRig(t, rigOptions{noAuto: true})
	host := g.farm.current()
	openSession(t, host, "long-job")
	host.RequestShutdown(holder.ShutdownDrain)
	presetDrain(t, g, 1000, g.now.Add(-31*time.Minute), false)
	g.step()
	if s := g.state(); s.Code != renewCodeStuck || !strings.Contains(s.Detail, "holder restart") {
		t.Fatalf("记录里没有把握撤销，应如实说卡住并给出恢复办法: %+v", s)
	}
	if !host.Draining() || len(g.farm.shutdownFrames()) != 0 {
		t.Fatalf("不能发撤销帧: draining=%v frames=%+v", host.Draining(), g.farm.shutdownFrames())
	}
}

func TestRenewDoesNotCancelADrainWithADifferentPID(t *testing.T) {
	// 记录里是上一个守护进程的排空；现在连着的是另一个进程（已经换过了）：当作换新完成，绝不去撤销眼前这个的排空。
	g := newRenewRig(t, rigOptions{noAuto: true, gens: func(int) (string, string) { return rigNew, revNew }})
	host := g.farm.current()
	openSession(t, host, "someone-elses")
	host.RequestShutdown(holder.ShutdownDrain) // 眼前这个守护进程在排空，但不是我们发起的
	presetDrain(t, g, 4242, g.now.Add(-time.Hour), true)
	g.step()
	if s := g.state(); s.Code != renewCodeRenewed {
		t.Fatalf("进程号变了、新的已是最新：应记为换新完成: %+v", s)
	}
	if !host.Draining() || len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("不是自己发起的排空不能撤销")
	}
}

func TestRenewResumeAfterTheAgentRestartedMidRenewal(t *testing.T) {
	g := newRenewRig(t, rigOptions{gens: func(int) (string, string) { return rigNew, revNew }})
	presetDrain(t, g, 4242, g.now.Add(-time.Minute), true)
	g.step()
	s := g.state()
	if s.Code != renewCodeRenewed || s.RenewedTo != rigNew || s.DrainSince != 0 || s.Attempts != 0 {
		t.Fatalf("Agent 重启后接上进行中的换新: %+v", s)
	}
	if g.farm.restartCount() != 0 || len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("只是接上，不该再发请求")
	}
}

func TestRenewResumeDropsADrainThatNeverTookEffect(t *testing.T) {
	g := newRenewRig(t, rigOptions{noAuto: true})
	presetDrain(t, g, 1000, g.now.Add(-time.Minute), true) // 记录说在排空，守护进程其实没有
	g.step()
	s := g.state()
	if s.DrainSince != 0 || s.DrainPID != 0 {
		t.Fatalf("没有在排空的守护进程不该留着进行中的记录: %+v", s)
	}
	if s.Code != renewCodeWaiting {
		t.Fatalf("清掉之后按常规判断（这里是在等连续空闲）: %+v", s)
	}
	if !strings.Contains(g.logText(), "没有留下结果") {
		t.Fatalf("日志: %s", g.logText())
	}
}

// ---------- 日志不刷屏 ----------

func TestRenewWaitingDoesNotFloodTheLog(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	openSession(t, g.farm.current(), "busy")
	for i := 0; i < 8; i++ {
		g.step()
		g.advance(5 * time.Minute)
	}
	if n := strings.Count(g.logText(), "守护进程换新："); n != 1 {
		t.Fatalf("同一个「等空闲」的结论 40 分钟内只该写一次日志，实际 %d 次:\n%s", n, g.logText())
	}
	g.advance(time.Hour)
	g.step()
	if n := strings.Count(g.logText(), "守护进程换新："); n != 2 {
		t.Fatalf("过了一小时应再提醒一次: %d", n)
	}
	// 没有变化的记录也不该每个周期都重写磁盘：关键字段不变、不到 10 分钟时不写（内容里的时间戳不变就是没写）。
	before, err := os.ReadFile(HolderRenewStatePath(g.dataDir))
	if err != nil {
		t.Fatal(err)
	}
	g.advance(time.Minute)
	g.step()
	after, err := os.ReadFile(HolderRenewStatePath(g.dataDir))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("没有变化的记录不该重写:\n%s\n%s", before, after)
	}
}

// ---------- 接进 Agent：外置守护进程会启动换新执行者，内嵌不会 ----------

func TestAgentRunStartsTheRenewerForAnExternalHolder(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	// 换新不依赖 Hub 的连接：这里的 Hub 地址是连不上的，执行者照样应当在后台跑起来、读到守护进程、留下记录。
	target, _ := ParseServer("ws://127.0.0.1:1")
	id, err := LoadOrCreateIdentity(t.TempDir()) // 临时身份不做换新（见下一个用例），所以这里要用持久的身份
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{
		Server: target, Trust: TrustOptions{Insecure: true}, Identity: id,
		Version: rigNew, Rev: revNew,
		Holder: HolderExternal, HolderSocket: g.farm.socket,
		MinBackoff: 50 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
		HolderRenew: &HolderRenewOptions{
			DataDir:   g.dataDir,
			Managed:   func(context.Context, int) (bool, string) { return true, "" },
			Installed: func(context.Context, string) error { return nil },
			Timing:    HolderRenewTiming{Initial: 10 * time.Millisecond, Every: 20 * time.Millisecond, IdleRecheck: time.Minute},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	var s HolderRenewState
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var ok bool
		if s, ok = ReadHolderRenewState(g.dataDir); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Agent 没有在取消后退出（换新执行者必须跟着停）")
	}
	// 守护进程是旧版本、刚开始观察空闲：执行者应当已经看过它，并如实记下「在等连续空闲」，而不是立刻动手。
	if s.Code != renewCodeWaiting || s.Holder != rigOld {
		t.Fatalf("外置守护进程应由 Agent 里的换新执行者检查并留下记录: %+v", s)
	}
	if g.farm.restartCount() != 0 || len(g.farm.shutdownFrames()) != 0 {
		t.Fatal("刚开始观察空闲，不该动守护进程")
	}
}

func TestAgentRunWithATemporaryIdentityNeverStartsTheRenewer(t *testing.T) {
	g := newRenewRig(t, rigOptions{})
	target, _ := ParseServer("ws://127.0.0.1:1")
	a, err := New(Options{
		Server: target, Trust: TrustOptions{Insecure: true}, Identity: mustIdentity(t),
		Version: rigNew, Rev: revNew,
		Holder: HolderExternal, HolderSocket: g.farm.socket,
		MinBackoff: 50 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
		HolderRenew: &HolderRenewOptions{
			DataDir: g.dataDir,
			Timing:  HolderRenewTiming{Initial: time.Millisecond, Every: 5 * time.Millisecond},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_ = a.Run(ctx)
	if _, ok := ReadHolderRenewState(g.dataDir); ok || g.farm.dialCount() != 0 {
		t.Fatal("临时身份（前台运行）不是常驻服务，不该做守护进程换新")
	}
}

func TestAgentRunWithAnEmbeddedHostNeverStartsTheRenewer(t *testing.T) {
	dir := t.TempDir()
	if err := WriteHolderRenew(dir, HolderRenewConfig{}); err != nil {
		t.Fatal(err)
	}
	var called bool
	target, _ := ParseServer("ws://127.0.0.1:1")
	id, err := LoadOrCreateIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{
		Server: target, Trust: TrustOptions{Insecure: true}, Identity: id, Spawner: &ptyhost.FakeSpawner{},
		MinBackoff: 50 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
		HolderRenew: &HolderRenewOptions{
			DataDir:   dir,
			Managed:   func(context.Context, int) (bool, string) { called = true; return true, "" },
			Installed: func(context.Context, string) error { called = true; return nil },
			Timing:    HolderRenewTiming{Initial: time.Millisecond, Every: 5 * time.Millisecond},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_ = a.Run(ctx)
	if called {
		t.Fatal("内嵌模式没有独立的守护进程，不该启动换新")
	}
	if _, ok := ReadHolderRenewState(dir); ok {
		t.Fatal("内嵌模式不该留下换新记录")
	}
}
