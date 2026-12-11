package procstats

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCPUPercent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prev, cur uint64
		elapsed   time.Duration
		want      float64
	}{
		{"两秒里用了一秒 CPU", 100, 200, 2 * time.Second, 50},
		{"一秒里用了一整个核", 0, 100, time.Second, 100},
		{"多核可以超过 100", 100, 500, 2 * time.Second, 200},
		{"没有新增 CPU", 300, 300, time.Second, 0},
		{"间隔为 0 不除零", 0, 100, 0, 0},
		{"间隔为负按 0", 0, 100, -time.Second, 0},
		{"计数倒退（进程组换了）按 0", 500, 100, time.Second, 0},
		{"半秒里用了 25 个 tick", 10, 35, 500 * time.Millisecond, 50},
	} {
		got := CPUPercent(GroupStats{CPUTicks: tc.prev}, GroupStats{CPUTicks: tc.cur}, tc.elapsed)
		if got != tc.want {
			t.Errorf("%s：CPUPercent = %v，想要 %v", tc.name, got, tc.want)
		}
	}
}

func TestWorthEmitting(t *testing.T) {
	base := Sample{RSSKB: 100 << 10, Procs: 3, CPUPct: 20}
	same := base
	if WorthEmitting(base, same) {
		t.Errorf("什么都没变不该写")
	}
	for _, tc := range []struct {
		name string
		mut  func(*Sample)
		want bool
	}{
		{"进程数多一个", func(s *Sample) { s.Procs = 4 }, true},
		{"进程数少一个", func(s *Sample) { s.Procs = 2 }, true},
		{"内存多 15 MB 不够", func(s *Sample) { s.RSSKB += 15 << 10 }, false},
		{"内存正好多 16 MB", func(s *Sample) { s.RSSKB += 16 << 10 }, true},
		{"内存少 15 MB 不够", func(s *Sample) { s.RSSKB -= 15 << 10 }, false},
		{"内存正好少 16 MB", func(s *Sample) { s.RSSKB -= 16 << 10 }, true},
		{"CPU 多 9.9 个点不够", func(s *Sample) { s.CPUPct += 9.9 }, false},
		{"CPU 正好多 10 个点", func(s *Sample) { s.CPUPct += 10 }, true},
		{"CPU 少 9.9 个点不够", func(s *Sample) { s.CPUPct -= 9.9 }, false},
		{"CPU 正好少 10 个点", func(s *Sample) { s.CPUPct -= 10 }, true},
		{"只有峰值变了不写（峰值会在 result 里给）", func(s *Sample) { s.PeakKB += 500 << 10 }, false},
		{"只有会话存储变了不写", func(s *Sample) { s.StoreMB += 500 }, false},
		{"只有时间变了不写", func(s *Sample) { s.At = s.At.Add(time.Minute) }, false},
	} {
		cur := base
		tc.mut(&cur)
		if got := WorthEmitting(base, cur); got != tc.want {
			t.Errorf("%s：WorthEmitting = %v，想要 %v", tc.name, got, tc.want)
		}
	}
}

func TestKBToMB(t *testing.T) {
	for _, tc := range []struct{ kb, want int64 }{
		{-5, 0}, {0, 0}, {1, 1}, {1023, 1}, {1024, 1}, {1025, 2}, {2048, 2}, {1536 * 1024, 1536}, {1536*1024 + 1, 1537},
	} {
		if got := KBToMB(tc.kb); got != tc.want {
			t.Errorf("KBToMB(%d) = %d，想要 %d", tc.kb, got, tc.want)
		}
	}
}

func TestHeartbeatOf(t *testing.T) {
	for _, tc := range []struct{ in, want time.Duration }{
		{0, HeartbeatDefault}, {-1, 0}, {-time.Hour, 0}, {time.Second, time.Second}, {5 * time.Minute, 5 * time.Minute},
	} {
		if got := HeartbeatOf(tc.in); got != tc.want {
			t.Errorf("HeartbeatOf(%v) = %v，想要 %v", tc.in, got, tc.want)
		}
	}
}

// 资源行的字节是 Hub 解析器与主机日志里的契约：字段名、顺序、取整都钉死。
func TestLineGolden(t *testing.T) {
	s := Sample{At: time.UnixMilli(1700000000123), RSSKB: 300<<10 + 1, Procs: 4, CPUPct: 12.34, PeakKB: 512 << 10}
	got := string(Line(s, "agent-1"))
	const want = `{"type":"system","subtype":"rm_stats","session_id":"agent-1","t":1700000000123,"rss_mb":301,"procs":4,"cpu_pct":12.3,"peak_mb":512}`
	if got != want {
		t.Errorf("资源行变了：\n got %s\nwant %s", got, want)
	}
	if strings.HasSuffix(got, "\n") {
		t.Errorf("行尾不该带换行（由写出的一方加）：%q", got)
	}
	// 有会话存储大小才带 store_mb，并且排在 peak_mb 之后；没有（0 或负数）就不出现。
	s.StoreMB = 1500
	got = string(Line(s, "agent-1"))
	if !strings.HasSuffix(got, `"peak_mb":512,"store_mb":1500}`) {
		t.Errorf("store_mb 应该是最后一个字段：%s", got)
	}
	for _, v := range []int64{0, -3} {
		s.StoreMB = v
		if got = string(Line(s, "agent-1")); strings.Contains(got, "store_mb") {
			t.Errorf("StoreMB=%d 不该带 store_mb：%s", v, got)
		}
	}
	// 没有会话编号：session_id 是空串，仍是合法 JSON；CPU 只留一位小数。
	s.CPUPct = 99.96
	var m map[string]any
	if err := json.Unmarshal(Line(s, ""), &m); err != nil || m["session_id"] != "" || m["cpu_pct"] != 100.0 {
		t.Errorf("空会话编号 / 取整：%v %v", m, err)
	}
	// 不转义 HTML 字符：会话编号里即使有 < > & 也原样写出（与垫片的 marshalLine 一致）。
	if got = string(Line(s, "a<b>&c")); !strings.Contains(got, `"session_id":"a<b>&c"`) {
		t.Errorf("不该把 <>& 转义成 \\u003c：%s", got)
	}
}

// ---- Loop ----

// scriptedSampler 按顺序给出快照，用完后一直重复最后一个；ok=false 的位置由 failAt（从 1 起算的调用序号）指定。
type scriptedSampler struct {
	mu     sync.Mutex
	script []GroupStats
	calls  int
	failAt int
}

func (s *scriptedSampler) sample(int) (GroupStats, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.failAt > 0 && s.calls >= s.failAt {
		return GroupStats{}, false
	}
	i := s.calls - 1
	if i >= len(s.script) {
		i = len(s.script) - 1
	}
	return s.script[i], true
}

func (s *scriptedSampler) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// runLoop 在协程里跑循环；返回的 wait 等它退出（超时就判失败）。
func runLoop(t *testing.T, l Loop) (wait func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); l.Run() }()
	return func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("循环没有退出")
		}
	}
}

func TestLoopNoopWhenDisabled(t *testing.T) {
	var calls atomic.Int32
	smp := func(int) (GroupStats, bool) { calls.Add(1); return GroupStats{RSSKB: 1, Procs: 1}, true }
	emit := func(Sample) bool { t.Error("不该写行"); return true }
	runLoop(t, Loop{PGID: 1, Every: 0, Sampler: smp, Emit: emit})()
	runLoop(t, Loop{PGID: 1, Every: -time.Second, Sampler: smp, Emit: emit})()
	runLoop(t, Loop{PGID: 1, Every: time.Millisecond, Sampler: smp})() // Emit 为 nil
	if calls.Load() != 0 {
		t.Errorf("关着的循环不该采样：%d 次", calls.Load())
	}
}

func TestLoopFirstSampleIsOnlyABaselineThenFirstRowAlwaysWritten(t *testing.T) {
	smp := &scriptedSampler{script: []GroupStats{{RSSKB: 4096, Procs: 2, CPUTicks: 0}}}
	rows := make(chan Sample, 8)
	done := make(chan struct{})
	wait := runLoop(t, Loop{PGID: 7, Every: 10 * time.Millisecond, Heartbeat: 0, Sampler: smp.sample, Done: done,
		Emit: func(s Sample) bool { rows <- s; return true }})
	var first Sample
	select {
	case first = <-rows:
	case <-time.After(5 * time.Second):
		t.Fatal("没等到第一行")
	}
	// 基线 + 至少一个 tick：采样至少两次才有第一行；什么都没变的快照也要写出第一行（last==nil）。
	if smp.callCount() < 2 {
		t.Errorf("第一次采样只作基线，第一行应来自第二次采样：采样 %d 次", smp.callCount())
	}
	if first.RSSKB != 4096 || first.Procs != 2 || first.PeakKB != 4096 || first.At.IsZero() {
		t.Errorf("第一行内容不对：%+v", first)
	}
	// 之后没有变化、心跳又关着：不再写。
	select {
	case s := <-rows:
		t.Errorf("什么都没变，不该再写：%+v", s)
	case <-time.After(120 * time.Millisecond):
	}
	close(done)
	wait()
}

func TestLoopHeartbeatWritesUnchangedRowsAtMostOncePerInterval(t *testing.T) {
	smp := &scriptedSampler{script: []GroupStats{{RSSKB: 4096, Procs: 1}}}
	rows := make(chan Sample, 64)
	done := make(chan struct{})
	wait := runLoop(t, Loop{PGID: 7, Every: 5 * time.Millisecond, Heartbeat: 60 * time.Millisecond, Sampler: smp.sample, Done: done,
		Emit: func(s Sample) bool { rows <- s; return true }})
	var got []Sample
	deadline := time.After(5 * time.Second)
	for len(got) < 3 {
		select {
		case s := <-rows:
			got = append(got, s)
		case <-deadline:
			t.Fatalf("心跳没有按期写行：只有 %d 行", len(got))
		}
	}
	close(done)
	wait()
	for i := 1; i < len(got); i++ {
		if gap := got[i].At.Sub(got[i-1].At); gap < 60*time.Millisecond {
			t.Errorf("第 %d 行与上一行只隔 %v，心跳间隔是 60ms", i, gap)
		}
	}
}

func TestLoopWritesChangesImmediatelyAndTracksPeak(t *testing.T) {
	// 进程数每个 tick 都变 → 每个 tick 都该写；内存 100 → 300 → 200 MB，峰值只升不降。
	smp := &scriptedSampler{script: []GroupStats{
		{RSSKB: 100 << 10, Procs: 1}, // 基线
		{RSSKB: 100 << 10, Procs: 2},
		{RSSKB: 300 << 10, Procs: 3},
		{RSSKB: 200 << 10, Procs: 4},
	}}
	rows := make(chan Sample, 8)
	wait := runLoop(t, Loop{PGID: 7, Every: 5 * time.Millisecond, Sampler: smp.sample,
		Emit: func(s Sample) bool {
			rows <- s
			return s.Procs < 4 // 第 3 行之后让循环自己退出
		}})
	wait()
	close(rows)
	var got []Sample
	for s := range rows {
		got = append(got, s)
	}
	if len(got) != 3 {
		t.Fatalf("应写 3 行，实际 %d：%+v", len(got), got)
	}
	wantPeak := []int64{100 << 10, 300 << 10, 300 << 10}
	wantRSS := []int64{100 << 10, 300 << 10, 200 << 10}
	for i, s := range got {
		if s.PeakKB != wantPeak[i] || s.RSSKB != wantRSS[i] {
			t.Errorf("第 %d 行：rss=%d peak=%d，想要 rss=%d peak=%d", i+1, s.RSSKB, s.PeakKB, wantRSS[i], wantPeak[i])
		}
	}
}

func TestLoopPeakHooksAreUsed(t *testing.T) {
	// 调用方自己保管峰值（垫片的 result 行要带它）：循环把每次的内存交给 NotePeak，并用 Peak() 的返回值填 PeakKB。
	smp := &scriptedSampler{script: []GroupStats{{RSSKB: 8 << 10, Procs: 1}, {RSSKB: 9 << 10, Procs: 2}}}
	var noted []int64
	var mu sync.Mutex
	rows := make(chan Sample, 4)
	wait := runLoop(t, Loop{PGID: 7, Every: 5 * time.Millisecond, Sampler: smp.sample,
		NotePeak: func(kb int64) { mu.Lock(); noted = append(noted, kb); mu.Unlock() },
		Peak:     func() int64 { return 777 },
		Emit:     func(s Sample) bool { rows <- s; return false }})
	wait()
	s := <-rows
	mu.Lock()
	defer mu.Unlock()
	if s.PeakKB != 777 {
		t.Errorf("PeakKB 应取自 Peak()：%d", s.PeakKB)
	}
	if len(noted) < 2 || noted[0] != 8<<10 || noted[1] != 9<<10 {
		t.Errorf("基线与第一个 tick 的内存都应交给 NotePeak：%v", noted)
	}
}

func TestLoopStopsOnDoneSamplerFailureAndEmitRefusal(t *testing.T) {
	// ① Done 关闭
	done := make(chan struct{})
	smp := &scriptedSampler{script: []GroupStats{{RSSKB: 1, Procs: 1}}}
	wait := runLoop(t, Loop{PGID: 7, Every: time.Hour, Sampler: smp.sample, Done: done, Emit: func(Sample) bool { return true }})
	close(done)
	wait()
	// ② 基线就采不了（非 Linux / 没有 /proc）：直接退出，不写行
	fail := &scriptedSampler{script: []GroupStats{{}}, failAt: 1}
	runLoop(t, Loop{PGID: 7, Every: time.Millisecond, Sampler: fail.sample, Emit: func(Sample) bool { t.Error("不该写行"); return true }})()
	if fail.callCount() != 1 {
		t.Errorf("基线失败后不该再采：%d 次", fail.callCount())
	}
	// ③ 运行中途采不了：退出
	mid := &scriptedSampler{script: []GroupStats{{RSSKB: 1, Procs: 1}, {RSSKB: 1, Procs: 2}}, failAt: 3}
	var rows atomic.Int32
	runLoop(t, Loop{PGID: 7, Every: 5 * time.Millisecond, Sampler: mid.sample, Emit: func(Sample) bool { rows.Add(1); return true }})()
	if rows.Load() != 1 {
		t.Errorf("第三次采样失败之前只有一行可写：%d", rows.Load())
	}
	// ④ Emit 说不能再写：退出，之后不再采样
	refuse := &scriptedSampler{script: []GroupStats{{RSSKB: 1, Procs: 1}, {RSSKB: 1, Procs: 2}, {RSSKB: 1, Procs: 3}}}
	runLoop(t, Loop{PGID: 7, Every: 5 * time.Millisecond, Sampler: refuse.sample, Emit: func(Sample) bool { return false }})()
	if refuse.callCount() != 2 {
		t.Errorf("Emit 拒绝后应立刻退出（基线 + 一个 tick = 2 次采样）：%d 次", refuse.callCount())
	}
}

func TestLoopCarriesCPUPercentBetweenSamples(t *testing.T) {
	// CPU tick 每次 +50（半个核·秒）；间隔很小所以百分比很大，这里只确认「有增长就大于 0、没有增长就是 0」。
	smp := &scriptedSampler{script: []GroupStats{{RSSKB: 1, Procs: 1, CPUTicks: 0}, {RSSKB: 1, Procs: 2, CPUTicks: 50}, {RSSKB: 1, Procs: 3, CPUTicks: 50}}}
	rows := make(chan Sample, 4)
	wait := runLoop(t, Loop{PGID: 7, Every: 10 * time.Millisecond, Sampler: smp.sample,
		Emit: func(s Sample) bool { rows <- s; return s.Procs < 3 }})
	wait()
	a, b := <-rows, <-rows
	if a.CPUPct <= 0 {
		t.Errorf("CPU 时间涨了，占用应大于 0：%+v", a)
	}
	if b.CPUPct != 0 {
		t.Errorf("CPU 时间没涨，占用应是 0：%+v", b)
	}
}

func TestLoopOnSampleSeesEverySampleEvenWhenNotWritten(t *testing.T) {
	// 第 2 个快照起每个 tick 都没变化（不值得写）：OnSample 仍要拿到它们——运行收尾时补写的收尾行靠的就是「最近一次采样」。
	smp := &scriptedSampler{script: []GroupStats{
		{RSSKB: 100 << 10, Procs: 2}, // 基线
		{RSSKB: 100 << 10, Procs: 2}, // 第 1 个 tick：第一行总是写
		{RSSKB: 101 << 10, Procs: 2}, // 变化不够大：不写
		{RSSKB: 102 << 10, Procs: 2}, // 不写
	}}
	var mu sync.Mutex
	var seen, wrote []Sample
	enough := make(chan struct{})
	done := make(chan struct{})
	wait := runLoop(t, Loop{PGID: 7, Every: 5 * time.Millisecond, Heartbeat: 0, Sampler: smp.sample, Done: done,
		OnSample: func(s Sample) {
			mu.Lock()
			seen = append(seen, s)
			if len(seen) == 3 {
				close(enough)
			}
			mu.Unlock()
		},
		Emit: func(s Sample) bool { mu.Lock(); wrote = append(wrote, s); mu.Unlock(); return true }})
	select {
	case <-enough:
	case <-time.After(5 * time.Second):
		t.Fatal("OnSample 没有收到三次采样")
	}
	close(done)
	wait()
	mu.Lock()
	defer mu.Unlock()
	if len(wrote) != 1 {
		t.Fatalf("只有第一行该写出去：%d 行", len(wrote))
	}
	if len(seen) < 3 || seen[2].RSSKB != 102<<10 {
		t.Errorf("OnSample 应在不写的 tick 上也被调用，并带着最新的采样：%+v", seen)
	}
	if seen[0].At != wrote[0].At {
		t.Errorf("同一次采样交给 OnSample 与 Emit 的应是同一个：%v %v", seen[0].At, wrote[0].At)
	}
	for i := 1; i < len(seen); i++ {
		if seen[i].PeakKB < seen[i-1].PeakKB {
			t.Errorf("峰值只升不降：%+v", seen)
		}
	}
}

func TestLoopOnSampleSkipsEmptyProcessGroup(t *testing.T) {
	// 进程组空了（Procs == 0：进程已经退出、收尾还没到）不是有意义的采样：不交给 OnSample，免得收尾行写出「0 MB、0 个进程」。
	smp := &scriptedSampler{script: []GroupStats{
		{RSSKB: 64 << 10, Procs: 3}, // 基线
		{RSSKB: 64 << 10, Procs: 3},
		{}, // 进程组空了
		{},
	}}
	var mu sync.Mutex
	var seen []Sample
	done := make(chan struct{})
	wait := runLoop(t, Loop{PGID: 7, Every: 5 * time.Millisecond, Sampler: smp.sample, Done: done,
		OnSample: func(s Sample) { mu.Lock(); seen = append(seen, s); mu.Unlock() },
		Emit:     func(Sample) bool { return true }})
	deadline := time.After(5 * time.Second)
	for smp.callCount() < 5 {
		select {
		case <-deadline:
			t.Fatal("采样次数不够")
		case <-time.After(5 * time.Millisecond):
		}
	}
	close(done)
	wait()
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0].Procs != 3 {
		t.Errorf("只有进程组里还有进程的采样才交给 OnSample：%+v", seen)
	}
}
