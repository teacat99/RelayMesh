package guiwake

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Cursor 进程指标（#320 阶段 1，同意文件里 maintain=observe）：只读地回答「Cursor 开着吗、开了多久、CPU 与内存多大」。
//
// 它不碰 Cursor、不发信号、不启动任何东西；只读进程表。主进程 = 命令行带 --remote-debugging-port=端口号（端口取自同意文件）
// 且祖先里没有带它的那个，进程树 = 主进程与它的全部后代。命令行只在各平台的读取器里短暂出现，读取器只留下「调试端口是多少」
// 这一个数字（RawProc.DebugPort），不留下路径与任何其它参数；指标里也没有它们。

// Maintain 档位（同意文件的 maintain 键）。更高的档位（通知、重启）还没有开放，写了会让同意文件无效（关闭）。
const (
	MaintainOff     = "off"     // 缺省：不读任何进程信息
	MaintainObserve = "observe" // 只读指标，随 probe 一并返回
)

// ErrProcUnsupported 表示这个平台读不了进程信息。
var ErrProcUnsupported = errors.New("这个平台读不了进程信息")

// RawProc 是平台读取器给出的一个进程的原始记录。
type RawProc struct {
	PID, PPID int
	Start     time.Time     // 进程启动时刻（读不到为零值）
	CPU       time.Duration // 累计 CPU 时间（用户态 + 内核态）
	RSS       uint64        // 常驻内存字节数
	DebugPort int           // 命令行里 --remote-debugging-port=端口号 的端口号；没有或读不到为 0
}

// ProcSource 读取本机全部进程的一份快照。
type ProcSource interface {
	List(ctx context.Context) ([]RawProc, error)
}

const debugPortFlag = "--remote-debugging-port="

// parseDebugPort 在命令行参数里找 --remote-debugging-port=端口号，返回端口号；没有或不合法返回 0。
// 只认等号写法：Chromium 的命令行解析不把下一个参数当作开关的值。
func parseDebugPort(args []string) int {
	for _, a := range args {
		v, ok := strings.CutPrefix(a, debugPortFlag)
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 65535 {
			return n
		}
	}
	return 0
}

// maxAncestorDepth 是 flaggedAncestor 沿父进程号最多往上找几层（防止进程号复用造出环，也防止一棵异常深的树拖慢一次采样）。
const maxAncestorDepth = 32

// flaggedAncestor 报告 p 的祖先里有没有另一个带着同一个端口的进程。只沿「父进程号」往上找；
// 父进程比子进程启动得更晚（两边的启动时间都读到时）说明父进程号被别的新进程复用了，到此为止，不把它当祖先。
func flaggedAncestor(byPID map[int]RawProc, p RawProc, port int) bool {
	cur := p
	for depth := 0; depth < maxAncestorDepth; depth++ {
		parent, ok := byPID[cur.PPID]
		if !ok || parent.PID == cur.PID || parent.PID == p.PID {
			return false // 没有父进程、父进程是自己、或者绕了一圈回到了起点（进程号复用造成的环）
		}
		if !cur.Start.IsZero() && !parent.Start.IsZero() && cur.Start.Before(parent.Start) {
			return false
		}
		if parent.DebugPort == port {
			return true
		}
		cur = parent
	}
	return false
}

// pickTree 在全部进程里找主进程与它的进程树；树的第一个元素是主进程。
// 状态：running（找到唯一的主进程）/ not_found / ambiguous（有多个互不相干的主进程，不挑一个）。
func pickTree(all []RawProc, port int) ([]RawProc, string) {
	byPID := make(map[int]RawProc, len(all))
	children := make(map[int][]int, len(all))
	for _, p := range all {
		byPID[p.PID] = p
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	var roots []RawProc
	for _, p := range all {
		if p.DebugPort != port || port <= 0 {
			continue
		}
		if flaggedAncestor(byPID, p, port) {
			// 祖先里已经有带着这个端口的进程：它才是主进程，这个是它的子孙。只看直接的父进程不够——
			// Chromium 系（Electron、Chrome）在 Linux 上的 zygote 自己不带开关，它 fork 出来的渲染进程却带着。
			continue
		}
		roots = append(roots, p)
	}
	switch len(roots) {
	case 0:
		return nil, termproto.GuiProcNotFound
	case 1:
	default:
		return nil, termproto.GuiProcAmbiguous
	}
	root := roots[0]
	tree := []RawProc{root}
	seen := map[int]bool{root.PID: true}
	queue := []int{root.PID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		parent := byPID[id]
		for _, cid := range children[id] {
			if seen[cid] {
				continue
			}
			c := byPID[cid]
			// 子进程不可能比父进程更早启动：Windows 不更新「父进程号」，父进程退出后进程号被别的进程复用时，
			// 孤儿会被错认成新占用者的子进程。两边的启动时间都读到时，用它排除这种误认。
			if !c.Start.IsZero() && !parent.Start.IsZero() && c.Start.Before(parent.Start) {
				continue
			}
			seen[cid] = true
			tree = append(tree, c)
			queue = append(queue, cid)
		}
	}
	return tree, termproto.GuiProcRunning
}

// procKey 唯一标识一个进程（进程号会被复用，所以带上启动时刻）。
type procKey struct {
	pid   int
	start int64 // 启动时刻的 UnixNano；读不到为 0
}

func keyOf(p RawProc) procKey {
	k := procKey{pid: p.PID}
	if !p.Start.IsZero() {
		k.start = p.Start.UnixNano()
	}
	return k
}

// procStartTolerance 是「同一个进程在两次读数里启动时刻允许差多少」。各平台给出的启动时刻并不逐次精确：
// Linux 是「开机时刻（秒）+ 节拍数」，开机时刻在系统校时后会差一秒；macOS 是「现在 - ps 的 etime」，etime 只到秒；
// 不归并的话，同一个进程在下一次采样里就成了另一把钥匙，它的 CPU 增量会整个丢掉。
// 进程号在两秒之内被另一个新进程复用不会发生，所以这个容差不会把两个不同的进程并成一个。
const procStartTolerance = 2 * time.Second

// canonKey 给进程一把稳定的钥匙：上一份采样里有同进程号、启动时刻相差不超过容差的，就沿用它的钥匙。
func canonKey(prev *procSample, p RawProc) procKey {
	k := keyOf(p)
	if prev == nil || k.start == 0 {
		return k
	}
	for pk := range prev.cpu {
		if pk.pid != k.pid || pk.start == 0 {
			continue
		}
		d := pk.start - k.start
		if d < 0 {
			d = -d
		}
		if d <= int64(procStartTolerance) {
			return pk
		}
	}
	return k
}

// portFromCommandLine 在一整条命令行文本里找 --remote-debugging-port=端口号（Windows 与 macOS 的读取器拿到的是整条文本）；
// 开关必须在一个词的开头（行首、空白或引号之后）。没有或不合法返回 0。只返回端口号，命令行的其它内容调用方不留。
func portFromCommandLine(cmd string) int {
	rest := cmd
	for {
		i := strings.Index(rest, debugPortFlag)
		if i < 0 {
			return 0
		}
		if i == 0 || rest[i-1] == ' ' || rest[i-1] == '\t' || rest[i-1] == '"' {
			j := i + len(debugPortFlag)
			k := j
			for k < len(rest) && rest[k] >= '0' && rest[k] <= '9' {
				k++
			}
			if n, err := strconv.Atoi(rest[j:k]); err == nil && n > 0 && n <= 65535 {
				return n
			}
		}
		rest = rest[i+len(debugPortFlag):]
	}
}

// procSample 是某一时刻整棵进程树的数据。
type procSample struct {
	at    time.Time
	cpu   map[procKey]time.Duration
	rss   uint64
	procs int
}

// cpuBetween 返回两次采样之间整棵树花掉的 CPU 时间与经过的墙钟时间。
// 两次都在树里的进程取增量；新出现的进程只有在「确实启动于上一次采样之后」时才把它的累计 CPU 算进来（那些 CPU 都花在这个区间里）；
// 启动时间读不到、或者早就在运行却第一次进树的进程不算——宁可少算，不把一个长期积累的数字误当作这一个区间的消耗。
// 区间里退出的进程最后那一小段 CPU 看不到，指标因此略偏低。
func cpuBetween(prev, cur procSample) (cpu, wall time.Duration) {
	wall = cur.at.Sub(prev.at)
	if wall <= 0 {
		return 0, 0
	}
	for k, c := range cur.cpu {
		if p, ok := prev.cpu[k]; ok {
			if c > p {
				cpu += c - p
			}
			continue
		}
		if k.start != 0 && !time.Unix(0, k.start).Before(prev.at) {
			cpu += c
		}
	}
	return cpu, wall
}

// 采样参数。阶段 1 只有观察，不做任何决策，所以这些值是常量；以后要按阈值判断时再进同意文件。
const (
	defaultProcInterval = 60 * time.Second // 后台采样间隔
	defaultProcWindow   = 20 * time.Minute // CPU 平均值的窗口
	procListTimeout     = 10 * time.Second // 读一次进程表的时限
)

// procSampler 周期性地采样 Cursor 进程树，并随 probe 给出摘要。
type procSampler struct {
	src      ProcSource
	now      func() time.Time
	interval time.Duration
	window   time.Duration

	sampMu sync.Mutex // 同一时刻只有一个在读进程表

	mu        sync.Mutex
	port      int
	rootKey   procKey
	rootStart time.Time
	samples   []procSample
	state     string // 最近一次采样的结论
	count     int    // ambiguous 时的候选个数（给备注用）
	lastAt    time.Time
}

func newProcSampler(src ProcSource, now func() time.Time, interval, window time.Duration) *procSampler {
	if now == nil {
		now = time.Now
	}
	if interval <= 0 {
		interval = defaultProcInterval
	}
	if window <= 0 {
		window = defaultProcWindow
	}
	return &procSampler{src: src, now: now, interval: interval, window: window}
}

// reset 丢掉全部已有的采样（同意文件里关了观察、换了端口，或者主进程换了一个）。
func (s *procSampler) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resetLocked()
}

func (s *procSampler) resetLocked() {
	s.samples = nil
	s.rootKey = procKey{}
	s.rootStart = time.Time{}
	s.state = ""
	s.count = 0
	s.lastAt = time.Time{}
}

// sample 读一次进程表并记下一份采样。
func (s *procSampler) sample(ctx context.Context, port int) {
	s.sampMu.Lock()
	defer s.sampMu.Unlock()

	lctx, cancel := context.WithTimeout(ctx, procListTimeout)
	defer cancel()
	all, err := s.src.List(lctx)
	at := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port != port {
		s.resetLocked()
		s.port = port
	}
	s.lastAt = at
	switch {
	case errors.Is(err, ErrProcUnsupported):
		s.samples, s.state = nil, termproto.GuiProcUnsupported
		return
	case err != nil:
		s.samples, s.state = nil, termproto.GuiProcError
		return
	}
	tree, st := pickTree(all, port)
	if st != termproto.GuiProcRunning {
		s.samples, s.state = nil, st
		s.count = 0
		if st == termproto.GuiProcAmbiguous {
			for _, p := range all {
				if p.DebugPort == port {
					s.count++
				}
			}
		}
		return
	}
	root := tree[0]
	var prev *procSample
	if n := len(s.samples); n > 0 {
		prev = &s.samples[n-1]
	}
	if k := canonKey(prev, root); k != s.rootKey {
		s.samples = nil // 主进程换了（Cursor 重启过）：旧的采样与它无关
		prev = nil
		s.rootKey = k
		s.rootStart = root.Start
	}
	smp := procSample{at: at, cpu: make(map[procKey]time.Duration, len(tree)), procs: len(tree)}
	for _, p := range tree {
		smp.cpu[canonKey(prev, p)] = p.CPU
		smp.rss += p.RSS
	}
	s.samples = append(s.samples, smp)
	// 只留窗口内的采样再加一份作为区间起点；再给个条数上限，防止时钟乱跳时无限增长
	cut := 0
	for cut+1 < len(s.samples) && at.Sub(s.samples[cut+1].at) > s.window {
		cut++
	}
	if cut > 0 {
		s.samples = append([]procSample(nil), s.samples[cut:]...)
	}
	if over := len(s.samples) - 200; over > 0 {
		s.samples = append([]procSample(nil), s.samples[over:]...)
	}
	s.state = termproto.GuiProcRunning
}

// summary 给出此刻的指标。最近一次采样距今超过半个间隔就先补采一次，让 probe 看到的是新鲜数据。
func (s *procSampler) summary(ctx context.Context, port int) *termproto.GuiProc {
	s.mu.Lock()
	fresh := s.port == port && s.state != "" && s.now().Sub(s.lastAt) < s.interval/2
	s.mu.Unlock()
	if !fresh {
		s.sample(ctx, port)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	switch s.state {
	case termproto.GuiProcNotFound:
		return &termproto.GuiProc{State: s.state, Note: fmt.Sprintf("没有进程带着调试端口 %d 启动：Cursor 没开，或者没有用 --remote-debugging-port 启动", port)}
	case termproto.GuiProcAmbiguous:
		return &termproto.GuiProc{State: s.state, Note: fmt.Sprintf("有 %d 个互不相干的进程带着调试端口 %d，不挑一个", s.count, port)}
	case termproto.GuiProcUnsupported:
		return &termproto.GuiProc{State: s.state, Note: "这个平台暂时读不了进程信息"}
	case termproto.GuiProcRunning:
	default:
		return &termproto.GuiProc{State: termproto.GuiProcError, Note: "读取进程信息失败"}
	}

	last := s.samples[len(s.samples)-1]
	out := &termproto.GuiProc{
		State: termproto.GuiProcRunning, Procs: last.procs, RSSMB: int(last.rss >> 20),
	}
	if !s.rootStart.IsZero() && now.After(s.rootStart) {
		out.UptimeSec = int64(now.Sub(s.rootStart) / time.Second)
	}
	var cpuSum, wallSum time.Duration
	var lastCPU, lastWall time.Duration
	inWindow := 1
	for i := 1; i < len(s.samples); i++ {
		c, w := cpuBetween(s.samples[i-1], s.samples[i])
		if w <= 0 || now.Sub(s.samples[i-1].at) > s.window { // 只算整段都落在窗口里的区间
			continue
		}
		cpuSum += c
		wallSum += w
		lastCPU, lastWall = c, w
		inWindow++
	}
	if wallSum <= 0 {
		out.State = termproto.GuiProcWarming
		out.Note = "刚开始采样，CPU 要等下一个采样间隔才能算出来"
		out.Samples = len(s.samples)
		return out
	}
	out.CPUAvg = 100 * float64(cpuSum) / float64(wallSum)
	if lastWall > 0 {
		out.CPUNow = 100 * float64(lastCPU) / float64(lastWall)
	}
	out.WindowSec = int(wallSum / time.Second)
	out.Samples = inWindow
	return out
}
