package holder

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/ptyhost"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 条件式排空与撤销排空（#337 M4：Agent 在主机完全空闲时让守护进程换新）。
//
// 这组用例守住的是「绝不结束任何运行中的会话或模型命令」：条件式排空只在两个管理器都空闲时才生效，
// 门一旦关上，正在创建中的会话与命令也只会被拒绝而不会混进来；没生效就把门原样打开。

func drainCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestHelloAdvertisesDrainControl(t *testing.T) {
	e := newHostEnv(t, true, "")
	adm := e.dial(t, RoleAdmin)
	if !HasCap(adm.client.Hello.Caps, CapDrainCtl) {
		t.Fatalf("守护进程应声明 %s，Agent 靠它决定能不能用条件式排空: %v", CapDrainCtl, adm.client.Hello.Caps)
	}
}

func TestDrainIfIdleDrainsAnIdleHolder(t *testing.T) {
	e := newHostEnv(t, true, "")
	adm := e.dial(t, RoleAdmin)
	reply, err := RequestDrainIfIdle(drainCtx(t), adm.client)
	if err != nil {
		t.Fatal(err)
	}
	if !reply.Accepted || !reply.Draining || reply.Reason != "" || reply.Sessions != 0 || reply.Runs != 0 {
		t.Fatalf("空闲的守护进程应接受排空: %+v", reply)
	}
	if !e.host.Draining() {
		t.Fatal("应进入排空状态")
	}
	select {
	case mode := <-e.host.ShutdownRequests():
		if mode != ShutdownDrain {
			t.Fatalf("运行循环应收到排空请求，实际 %q", mode)
		}
	case <-time.After(time.Second):
		t.Fatal("运行循环应收到排空请求")
	}
	// 门已经关上：新会话被拒绝。
	ctl := e.dial(t, RoleController)
	ctl.expect(termproto.TSessions)
	ctl.sendJSON(termproto.Open{T: termproto.TOpen, Req: "late", Rows: 24, Cols: 80})
	var failed termproto.OpenFailed
	if err := json.Unmarshal(ctl.expect(termproto.TOpenFailed), &failed); err != nil || failed.Req != "late" {
		t.Fatalf("排空之后应拒绝新会话: %+v %v", failed, err)
	}
}

func TestDrainIfIdleLeavesABusyHolderAlone(t *testing.T) {
	e := newHostEnv(t, true, "")
	ctl := e.dial(t, RoleController)
	ctl.expect(termproto.TSessions)
	ctl.open("busy")

	adm := e.dial(t, RoleAdmin)
	reply, err := RequestDrainIfIdle(drainCtx(t), adm.client)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Accepted || reply.Draining || reply.Reason != DrainBusy || reply.Sessions != 1 {
		t.Fatalf("有运行中的会话时不应排空: %+v", reply)
	}
	if e.host.Draining() {
		t.Fatal("没有排空，状态应原样")
	}
	select {
	case mode := <-e.host.ShutdownRequests():
		t.Fatalf("不应有关停请求交给运行循环: %q", mode)
	default:
	}
	// 门没有被留在关着的状态：还能新开会话，老会话也没被碰过。
	ctl.open("second")
	if got := e.host.Manager().RunningCount(); got != 2 {
		t.Fatalf("两个会话都应在运行: %d", got)
	}
}

func TestDrainIfIdleLeavesAnEmbeddedHostAlone(t *testing.T) {
	e := newHostEnv(t, false, "")
	adm := e.dial(t, RoleAdmin)
	reply, err := RequestDrainIfIdle(drainCtx(t), adm.client)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Accepted || reply.Draining || reply.Reason != DrainNotPersistent {
		t.Fatalf("内嵌的守护进程不响应排空: %+v", reply)
	}
	if e.host.Draining() {
		t.Fatal("内嵌的守护进程不应进入排空")
	}
}

func TestDrainIfIdleReportsADrainSomeoneElseStarted(t *testing.T) {
	e := newHostEnv(t, true, "")
	e.host.RequestShutdown(ShutdownDrain) // 比如所有者手动执行了 holder restart --drain
	adm := e.dial(t, RoleAdmin)
	reply, err := RequestDrainIfIdle(drainCtx(t), adm.client)
	if err != nil {
		t.Fatal(err)
	}
	// 没有生效（不是这次请求让它排空的），但如实说明它正在排空：调用方据此不去撤销别人发起的排空。
	if reply.Accepted || !reply.Draining || reply.Reason != DrainAlready {
		t.Fatalf("应如实说明已经在排空: %+v", reply)
	}
}

func TestCancelDrainResumesNormalOperation(t *testing.T) {
	e := newHostEnv(t, true, "")
	ctl := e.dial(t, RoleController)
	ctl.expect(termproto.TSessions)
	info := ctl.open("old")
	e.host.RequestShutdown(ShutdownDrain)
	if !e.host.Draining() {
		t.Fatal("前提：应处于排空状态")
	}

	adm := e.dial(t, RoleAdmin)
	reply, err := CancelDrain(drainCtx(t), adm.client)
	if err != nil {
		t.Fatal(err)
	}
	if !reply.Accepted || reply.Draining || reply.Sessions != 1 {
		t.Fatalf("撤销应生效: %+v", reply)
	}
	if e.host.Draining() {
		t.Fatal("撤销之后不应再处于排空状态")
	}
	// 老会话还在，新会话又能开了。
	ctl.open("after")
	if got := e.host.Manager().RunningCount(); got != 2 {
		t.Fatalf("撤销之后应能新开会话: %d", got)
	}
	_ = info
}

func TestCancelDrainWhenNotDrainingChangesNothing(t *testing.T) {
	e := newHostEnv(t, true, "")
	adm := e.dial(t, RoleAdmin)
	reply, err := CancelDrain(drainCtx(t), adm.client)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Accepted || reply.Draining || reply.Reason != DrainNotDraining {
		t.Fatalf("没在排空时撤销应说明没有可撤销的: %+v", reply)
	}
}

// 旧守护进程没有声明 drain_ctl：它不认 IfIdle、会无条件排空，所以客户端必须一个帧都不发。
func TestDrainControlNeedsTheCapability(t *testing.T) {
	for name, call := range map[string]func(context.Context, *Client) (IPCDrainReply, error){
		"条件式排空": RequestDrainIfIdle,
		"撤销排空":  CancelDrain,
	} {
		t.Run(name, func(t *testing.T) {
			c, s := NewPipe()
			defer c.Close()
			defer s.Close()
			old := &Client{Conn: c, Hello: IPCHello{Caps: []string{CapPTY, CapPolicy, CapDrain}}}
			if _, err := call(drainCtx(t), old); !errors.Is(err, ErrDrainCtlUnsupported) {
				t.Fatalf("对旧守护进程应返回 ErrDrainCtlUnsupported，实际 %v", err)
			}
			rctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			if _, _, err := s.Read(rctx); err == nil {
				t.Fatal("没有声明 drain_ctl 的守护进程不应收到任何帧（它会把 IfIdle 当成无条件排空）")
			}
		})
	}
}

// IfIdle 只和 drain 搭配有意义：别的组合（比如 now）一律拒绝，绝不能因为多带了一个字段就变成无条件的关停。
func TestIfIdleCannotTurnIntoAnUnconditionalShutdown(t *testing.T) {
	e := newHostEnv(t, true, "")
	ctl := e.dial(t, RoleController)
	ctl.expect(termproto.TSessions)
	ctl.open("precious")

	adm := e.dial(t, RoleAdmin)
	adm.sendJSON(IPCShutdown{T: TIPCShutdown, Mode: ShutdownNow, IfIdle: true})
	var reply IPCDrainReply
	if err := json.Unmarshal(adm.expect(TIPCDrainReply), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Accepted || reply.Reason != DrainUnsupported || reply.Sessions != 1 {
		t.Fatalf("IfIdle 搭配 now 应被拒绝: %+v", reply)
	}
	select {
	case mode := <-e.host.ShutdownRequests():
		t.Fatalf("不应有任何关停请求: %q", mode)
	default:
	}
	if got := e.host.Manager().RunningCount(); got != 1 {
		t.Fatalf("会话不能受任何影响: %d", got)
	}
}

// 条件式排空与撤销只属于管理端（结果要回给对方）：控制端连接上带这些的请求被忽略，
// 否则 IfIdle 会被当成普通的无条件排空。
func TestControllerConnectionCannotUseDrainControl(t *testing.T) {
	e := newHostEnv(t, true, "")
	ctl := e.dial(t, RoleController)
	ctl.expect(termproto.TSessions)
	ctl.sendJSON(IPCShutdown{T: TIPCShutdown, Mode: ShutdownDrain, IfIdle: true})
	ctl.sendJSON(IPCShutdown{T: TIPCShutdown, Mode: ShutdownCancelDrain})
	// 帧按顺序处理：收到这条的回应，说明前两条已经处理完了。
	ctl.sendJSON(termproto.Envelope{T: TIPCList})
	ctl.expect(termproto.TSessions)
	if e.host.Draining() {
		t.Fatal("控制端连接上的 IfIdle 不能让守护进程进入排空")
	}
	select {
	case mode := <-e.host.ShutdownRequests():
		t.Fatalf("不应有关停请求: %q", mode)
	default:
	}
}

// 关键的原子性：条件式排空接受了，就一定没有运行中的会话；会话创建成功了，就一定没有接受排空。
// 并发地「新建会话」与「条件式排空」赛跑很多轮，两个方向都不许出现例外（竞态检测下也要干净）。
func TestManagerDrainIfIdleIsAtomicAgainstOpen(t *testing.T) {
	for i := 0; i < 300; i++ {
		e := newTestEnv(t, Limits{})
		var (
			wg       sync.WaitGroup
			accepted bool
			openErr  error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, openErr = e.mgr.Open("racer", 24, 80)
		}()
		go func() {
			defer wg.Done()
			accepted, _ = e.mgr.DrainIfIdle()
		}()
		wg.Wait()

		running := e.mgr.RunningCount()
		switch {
		case accepted && running != 0:
			t.Fatalf("第 %d 轮：接受排空之后不应有运行中的会话（%d 个）", i, running)
		case accepted && openErr == nil:
			t.Fatalf("第 %d 轮：会话创建成功的同时排空也被接受了", i)
		case !accepted && openErr != nil && !errors.Is(openErr, ErrDraining):
			t.Fatalf("第 %d 轮：创建失败应只是因为排空的门：%v", i, openErr)
		}
		e.mgr.mu.Lock()
		doorClosed := e.mgr.draining
		e.mgr.mu.Unlock()
		if !accepted && doorClosed {
			t.Fatalf("第 %d 轮：没有接受排空，门必须是开着的", i)
		}
		if accepted && !doorClosed {
			t.Fatalf("第 %d 轮：接受了排空，门必须是关着的", i)
		}
	}
}

// 清点完运行中的会话之后才到来的新会话必须进不来：门是先关的，所以这条缝隙里没有东西能混进去。
// （把「先关门再清点」改成「先清点再关门」，这个用例会红——这正是赛跑用例压不出来的那个窗口。）
func TestManagerDrainIfIdleClosesTheDoorBeforeItCounts(t *testing.T) {
	e := newTestEnv(t, Limits{})
	var sneakyErr error
	e.mgr.afterIdleCount = func() { _, sneakyErr = e.mgr.Open("sneaky", 24, 80) }
	ok, running := e.mgr.DrainIfIdle()
	if !ok || running != 0 {
		t.Fatalf("空闲时应接受排空: ok=%v running=%d", ok, running)
	}
	if !errors.Is(sneakyErr, ErrDraining) {
		t.Fatalf("清点之后到来的新会话必须被拒绝，实际 %v", sneakyErr)
	}
	if got := e.mgr.RunningCount(); got != 0 {
		t.Fatalf("接受排空之后不应有运行中的会话: %d", got)
	}
}

// 创建到一半的会话（已通过第一道门禁、正在启动终端，还没登记）：排空接受之后它在登记那一步被拒绝，
// 刚启动的终端被终止，不会留下一个「已在排空却又多出会话」的守护进程。
func TestDrainIfIdleRefusesAnOpenThatIsStillBeingPrepared(t *testing.T) {
	gs := &gatedSpawner{inner: &ptyhost.FakeSpawner{}, entered: make(chan struct{}), release: make(chan struct{})}
	mgr := NewManager(ManagerOptions{
		Spawner: gs,
		Shell: func(rows, cols uint16) (ptyhost.Spec, error) {
			return ptyhost.Spec{Path: "/bin/fakeshell", Rows: rows, Cols: cols}, nil
		},
	})
	t.Cleanup(func() { mgr.Shutdown(2 * time.Second) })

	openErr := make(chan error, 1)
	go func() {
		_, err := mgr.Open("mid-flight", 24, 80)
		openErr <- err
	}()
	select {
	case <-gs.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Open 应走到启动终端这一步")
	}
	if ok, running := mgr.DrainIfIdle(); !ok || running != 0 {
		t.Fatalf("创建到一半时还没有运行中的会话，应接受排空: ok=%v running=%d", ok, running)
	}
	close(gs.release)
	select {
	case err := <-openErr:
		if !errors.Is(err, ErrDraining) {
			t.Fatalf("排空之后，创建到一半的会话应在登记时被拒绝，实际 %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Open 应返回")
	}
	if got := mgr.RunningCount(); got != 0 {
		t.Fatalf("不应有运行中的会话: %d", got)
	}
	if terms := gs.inner.Terminals(); len(terms) != 1 || !terms[0].IsClosed() {
		t.Fatalf("登记被拒时刚启动的终端必须被终止: %d 个终端", len(terms))
	}
}

// gatedSpawner 在 Spawn 里停住，直到测试放行：用来把一次新建会话卡在「已通过第一道门禁、尚未登记」的位置。
type gatedSpawner struct {
	inner   *ptyhost.FakeSpawner
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedSpawner) Spawn(spec ptyhost.Spec) (ptyhost.Terminal, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.release
	return g.inner.Spawn(spec)
}

// ---------- 运行循环：真的退出 / 真的不退出 ----------

func TestRunDrainIfIdleExitsPromptlyWhenNothingRuns(t *testing.T) {
	dataDir := shortDataDir(t)
	opts, _ := fakeRunOptions(dataDir)
	socket, _, wait := startRun(t, opts)
	adm := dialRole(t, socket, RoleAdmin)
	reply, err := RequestDrainIfIdle(drainCtx(t), adm)
	if err != nil {
		t.Fatal(err)
	}
	if !reply.Accepted {
		t.Fatalf("空闲时应接受: %+v", reply)
	}
	exited := make(chan error, 1)
	go func() { exited <- wait() }()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("排空完成应干净退出: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("没有任何会话和命令，条件式排空之后守护进程应很快退出")
	}
}

// 撤销排空之后守护进程必须真的继续活着：运行循环不能还在等着「归零就退出」。
func TestRunCancelDrainKeepsTheHolderAlive(t *testing.T) {
	dataDir := shortDataDir(t)
	opts, spawn := fakeRunOptions(dataDir)
	socket, _, wait := startRun(t, opts)
	ctl := dialRole(t, socket, RoleController)
	openOver(t, ctl)

	// 旧式的、无条件的排空（比如所有者手动执行了 holder restart --drain）。
	adm := dialRole(t, socket, RoleAdmin)
	if err := SendShutdown(drainCtx(t), adm.Conn, ShutdownDrain); err != nil {
		t.Fatal(err)
	}
	eventually(t, "守护进程进入排空", func() bool {
		a := dialRole(t, socket, RoleAdmin)
		st, err := Status(drainCtx(t), a)
		return err == nil && st.Draining
	})

	cancelAdm := dialRole(t, socket, RoleAdmin)
	reply, err := CancelDrain(drainCtx(t), cancelAdm)
	if err != nil {
		t.Fatal(err)
	}
	if !reply.Accepted || reply.Draining {
		t.Fatalf("撤销应生效: %+v", reply)
	}

	// 最后一个会话结束——换作没撤销，这时守护进程就该退出了。
	spawn.Terminals()[0].Exit(ptyhost.ExitStatus{})
	exited := make(chan error, 1)
	go func() { exited <- wait() }()
	select {
	case <-exited:
		t.Fatal("排空已撤销，守护进程不应因为会话归零而退出")
	case <-time.After(1500 * time.Millisecond): // 三个轮询间隔
	}
	st, err := Status(drainCtx(t), dialRole(t, socket, RoleAdmin))
	if err != nil || st.Draining {
		t.Fatalf("撤销之后状态应回到正常: %+v %v", st, err)
	}
	// 新会话又能开了。
	ctl2 := dialRole(t, socket, RoleController)
	if sid := openOver(t, ctl2); sid == "" {
		t.Fatal("撤销排空之后应能新开会话")
	}
}
