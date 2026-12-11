//go:build unix

package sdkbridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 并发的逻辑验证（用户 #20291：至少支持 8 路并发、不设硬上限，出问题再反馈）。
// 全部用假桥，不花任何额度；真实 8 路的内存数据之后取自本机生产，不在这里量。
//
// 要守住的三件事：
//  1. 默认不限并发：8 个运行同时起，8 个桥同时活着，互不排队；
//  2. 并发上限只是用户自己设的软上限：设了 N，超出的排队，同时活着的桥不超过 N；
//  3. 一个运行出问题（这里是内存超限）只影响它自己，其余运行照常跑完。

// concurrentRun 是 launchRuns 里一个运行的结果。
type concurrentRun struct {
	ws        string
	code      int
	out, errb *syncBuf
}

// launchRuns 同时起 n 个运行：各有各的工作目录与输出缓冲，共用同一个垫片状态目录；tweak 可以改某一个运行的配置。
// 全部返回后才返回；90 秒还没有全部返回就当作挂死。
func (l *runLab) launchRuns(t *testing.T, n int, tweak func(i int, cfg *RunConfig)) []concurrentRun {
	t.Helper()
	runs := make([]concurrentRun, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		ws := filepath.Join(l.dir, fmt.Sprintf("ws-%02d", i))
		if err := os.MkdirAll(ws, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg := l.cfg(fmt.Sprintf("prompt-%02d", i))
		cfg.Workspace = ws
		out, errb := &syncBuf{}, &syncBuf{}
		cfg.Stdout, cfg.Stderr = out, errb
		if tweak != nil {
			tweak(i, &cfg)
		}
		runs[i] = concurrentRun{ws: ws, out: out, errb: errb}
		wg.Add(1)
		go func(i int, cfg RunConfig) {
			defer wg.Done()
			runs[i].code = Run(context.Background(), cfg)
		}(i, cfg)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		t.Fatalf("%d 个并发运行 90 秒没有全部结束", n)
	}
	return runs
}

// bridgeShape 是按桥进程汇总的假桥日志：一个桥进程服务了几个智能体、在哪个目录、用的哪个私有临时目录、活了多久。
type bridgeShape struct {
	cwd, tmpdir string
	tmpEntries  int     // 启动时私有临时目录里已有的东西（应当是 0：上一个用过它的桥什么也没留下）
	startNs     float64 // 桥启动与退出的时间戳；没有 exit 记录的算一直活着
	exitNs      float64
	creates     int
	sends       int
	agentCwd    string // CreateAgent 里的 local.cwd
}

func (s *bridgeShape) overlaps(o *bridgeShape) bool {
	end := func(x *bridgeShape) float64 {
		if x.exitNs == 0 {
			return 1e30
		}
		return x.exitNs
	}
	return s.startNs < end(o) && o.startNs < end(s)
}

func (l *runLab) bridgeShapes() map[int]*bridgeShape {
	out := map[int]*bridgeShape{}
	get := func(r map[string]any) *bridgeShape {
		pid, _ := r["pid"].(float64)
		s := out[int(pid)]
		if s == nil {
			s = &bridgeShape{}
			out[int(pid)] = s
		}
		return s
	}
	for _, r := range l.records() {
		switch r["kind"] {
		case "start":
			s := get(r)
			s.cwd, _ = r["cwd"].(string)
			s.tmpdir, _ = r["tmpdir"].(string)
			s.startNs, _ = r["tsNano"].(float64)
			if entries, ok := r["tmpEntries"].([]any); ok {
				s.tmpEntries = len(entries)
			}
		case "exit":
			get(r).exitNs, _ = r["tsNano"].(float64)
		case "rpc":
			s := get(r)
			switch r["method"] {
			case mCreate:
				s.creates++
				if cwds, _ := dig(r["body"], "options", "local", "cwd").([]any); len(cwds) == 1 {
					s.agentCwd, _ = cwds[0].(string)
				}
			case mSend:
				s.sends++
			}
		}
	}
	return out
}

func mustSucceed(t *testing.T, i int, r concurrentRun) {
	t.Helper()
	if r.code != ExitOK {
		t.Errorf("运行 %d 退出码 = %d，想要 %d：\n%s", i, r.code, ExitOK, r.errb.String())
		return
	}
	if res := resultLine(t, r.out.String()); res["subtype"] != "success" {
		t.Errorf("运行 %d 的 result 行不是 success：%v", i, res)
	}
}

func queuedCount(runs []concurrentRun) int {
	n := 0
	for _, r := range runs {
		if strings.Contains(r.errb.String(), "并发名额已满") {
			n++
		}
	}
	return n
}

// wantIsolatedBridges 核对：每个运行一个自己的桥进程、一个智能体、自己的工作目录——项目之间不共享智能体内存；
// 私有临时目录来自状态目录里的目录池：同时活着的桥绝不共用一个，排队的运行可以复用前一个桥释放出来的，但那时它必须是空的。
func wantIsolatedBridges(t *testing.T, lab *runLab, runs []concurrentRun) {
	t.Helper()
	shapes := lab.bridgeShapes()
	if len(shapes) != len(runs) {
		t.Fatalf("%d 个运行应该各起一个桥，实际 %d 个桥进程", len(runs), len(shapes))
	}
	wantCwd := map[string]bool{}
	for _, r := range runs {
		wantCwd[r.ws] = true
	}
	seenCwd := map[string]bool{}
	pids := make([]int, 0, len(shapes))
	for pid := range shapes {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	for _, pid := range pids {
		s := shapes[pid]
		if s.creates != 1 || s.sends != 1 {
			t.Errorf("桥 %d 应该只服务一个智能体、发一次消息，实际 CreateAgent %d 次、Send %d 次", pid, s.creates, s.sends)
		}
		if !wantCwd[s.cwd] || s.cwd != s.agentCwd {
			t.Errorf("桥 %d 的工作目录 %q 与它的智能体目录 %q 不一致，或不是某个运行的工作目录", pid, s.cwd, s.agentCwd)
		}
		if seenCwd[s.cwd] {
			t.Errorf("两个桥共用了工作目录 %q", s.cwd)
		}
		seenCwd[s.cwd] = true
		if s.tmpdir == "" {
			t.Errorf("桥 %d 没有私有 TMPDIR", pid)
		}
		if s.tmpEntries != 0 {
			t.Errorf("桥 %d 启动时它的私有 TMPDIR %q 里已有 %d 个东西，上一个用过它的桥留下了残余", pid, s.tmpdir, s.tmpEntries)
		}
		for _, other := range pids {
			if other > pid && s.overlaps(shapes[other]) && s.tmpdir == shapes[other].tmpdir {
				t.Errorf("桥 %d 与桥 %d 同时活着，却共用了私有 TMPDIR %q", pid, other, s.tmpdir)
			}
		}
	}
}

func TestRunEightWayConcurrencyIsUnlimitedByDefault(t *testing.T) {
	const n = 8
	lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 2000}, assistantStep("done")))
	runs := lab.launchRuns(t, n, nil) // MaxRuns 的零值 = 不限制

	for i, r := range runs {
		mustSucceed(t, i, r)
	}
	if q := queuedCount(runs); q != 0 {
		t.Errorf("没有设并发上限，不该有运行排队，实际 %d 个", q)
	}
	if peak := peakBridgeOverlap(lab.records()); peak != n {
		t.Errorf("%d 个运行应该同时各有一个桥活着，实测峰值 %d", n, peak)
	}
	wantIsolatedBridges(t, lab, runs)
	lab.assertBridgesGone()
}

func TestRunSoftLimitOfEightQueuesTheRest(t *testing.T) {
	const total, limit = 12, 8
	lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 2000}, assistantStep("done")))
	runs := lab.launchRuns(t, total, func(_ int, cfg *RunConfig) { cfg.MaxRuns = limit })

	for i, r := range runs {
		mustSucceed(t, i, r)
	}
	if q := queuedCount(runs); q != total-limit {
		t.Errorf("%d 个运行抢 %d 个名额，应该恰好 %d 个排队，实际 %d 个", total, limit, total-limit, q)
	}
	if peak := peakBridgeOverlap(lab.records()); peak != limit {
		t.Errorf("同一时刻最多 %d 个桥、并且应该用满，实测峰值 %d", limit, peak)
	}
	wantIsolatedBridges(t, lab, runs) // 排队的运行也各起自己的桥：名额释放后才起，不共用
	lab.assertBridgesGone()
}

func TestRunOneOverTheMemoryLimitDoesNotDragTheOthers(t *testing.T) {
	const n, victim = 8, 3
	// 其余运行：睡一会儿再正常结束。越界的那个用另一个假桥场景：等 CancelRun，看门狗一取消它就以 CANCELLED 收场（桥的
	// 取消语义和真桥一样）。两边共用同一个垫片状态目录——私有临时目录池也共用，越界运行的收尾不能动到别人的目录。
	lab := newRunLab(t, scripted(initStep(), assistantStep("started"), fakebridge.Step{SleepMs: 2500}, assistantStep("done")))
	vlab := newRunLab(t, scripted(initStep(), assistantStep("started"), fakebridge.Step{WaitCancel: true},
		resultStep(fakebridge.ResultSpec{Status: "CANCELLED"})))
	runs := lab.launchRuns(t, n, func(i int, cfg *RunConfig) {
		cfg.WatchEvery = 30 * time.Millisecond
		cfg.RSSLimitKB = 4 << 20 // 4 GB：看门狗开着，但谁也不会碰到
		if i == victim {
			vc := vlab.cfg("")
			cfg.BaseEnv, cfg.BridgeBin = vc.BaseEnv, vc.BridgeBin
			cfg.RSSLimitKB = 1024 // 1 MB：一采样就超
		}
	})

	ok := make([]concurrentRun, 0, n-1)
	for i, r := range runs {
		if i == victim {
			continue
		}
		mustSucceed(t, i, r)
		ok = append(ok, r)
	}
	v := runs[victim]
	if v.code != ExitFailure {
		t.Errorf("内存超限的运行退出码 = %d，想要 %d：\n%s", v.code, ExitFailure, v.errb.String())
	}
	wantErrorLine(t, v.errb.String(), "RetriableError: [local_memory_limit] ", "RELAYMESH_SDK_RSS_LIMIT_MB")
	if peak := peakBridgeOverlap(lab.records()); peak != n-1 {
		t.Errorf("其余 %d 个运行应该同时在跑，实测桥的峰值 %d", n-1, peak)
	}
	// 越界的运行一定是在别人还没结束的时候被取消的：它的桥在其余桥的存活期里就已经退出了。
	vs, others := vlab.bridgeShapes(), lab.bridgeShapes()
	if len(vs) != 1 {
		t.Fatalf("越界的运行应该只起一个桥，实际 %d 个", len(vs))
	}
	for _, vb := range vs {
		for pid, o := range others {
			if !vb.overlaps(o) || vb.exitNs == 0 || vb.exitNs >= o.exitNs {
				t.Errorf("越界运行的桥应在桥 %d 结束之前就已被取消并退出（它的存活期要与别人重叠）：victim=%+v other=%+v", pid, *vb, *o)
			}
		}
	}
	wantIsolatedBridges(t, lab, ok)
	lab.assertBridgesGone()
	vlab.assertBridgesGone()
}
