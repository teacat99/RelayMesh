// Package procstats 是「进程组资源采样 + system/rm_stats 行」的共用部分（#384 §3.3、#401、#407）。
//
// 两处在用：Cursor SDK 垫片（internal/sdkbridge）采桥进程组，主机上的会话守护进程（internal/agent/holder）在 Hub 打开了
// 「记录资源占用」的 CLI 预设运行里采运行进程组。两边写出的 system/rm_stats 行字节一致，Hub 的解析、按分钟聚合与 7 日曲线不分引擎。
//
// 只在 Linux 上有数据（读 /proc）；其它平台 Group 恒返回 false，Loop 在第一次采样就退出，等于没有这个功能。
package procstats

import (
	"bytes"
	"encoding/json"
	"math"
	"time"
)

// ClockTicksPerSecond 是 Linux 的 USER_HZ：所有 Go 支持的 Linux 架构上都是 100（用户态可见的值与内核 HZ 配置无关）。
const ClockTicksPerSecond = 100

// GroupStats 是进程组某一刻的资源快照。
type GroupStats struct {
	RSSKB    int64  // 常驻内存合计（KB）
	Procs    int    // 进程数
	CPUTicks uint64 // 累计 CPU 时间（utime + stime + 已回收子进程的 cutime + cstime，单位 clock tick）
}

// Sample 是一行 rm_stats 的内容。
type Sample struct {
	At     time.Time
	RSSKB  int64
	Procs  int
	CPUPct float64 // 上一次采样以来的 CPU 占用（百分比，多核可以超过 100）
	PeakKB int64   // 到目前为止的内存峰值
	// StoreMB 是这次运行起点的会话存储大小（MB，向上取整；#407，只有守护进程在 CLI 运行里量得到时才带）。0 = 没有数据，行里不带 store_mb。
	StoreMB int64
}

// 两行 rm_stats 之间的最小变化：低于它们就不写，免得 Hub 的日志被「几乎没变」的行灌满。
const (
	MinRSSDeltaKB = 16 << 10 // 16 MB
	MinCPUDelta   = 10.0     // 10 个百分点
)

// HeartbeatDefault 是「至少隔多久写一行」（#401）：Hub 把 rm_stats 按分钟聚合成资源曲线，变化不大的运行如果一直不写行，
// 曲线上就只有零星几个点。1 分钟 = 曲线最细的一档（3 小时视图每分钟一点）；一分钟一行，7 天也只有 1 万行，主机日志里一行约 120 字节。
// 老垫片没有这个心跳：Hub 对「运行活着、拉取正常、这一分钟没有新行」的分钟按上一行补齐（没写 = 变化没超过上面的阈值），所以两边都能用。
const HeartbeatDefault = time.Minute

// HeartbeatOf 把配置值换成实际间隔：0 = 默认，负数 = 关（返回 0）。
func HeartbeatOf(cfg time.Duration) time.Duration {
	switch {
	case cfg < 0:
		return 0
	case cfg == 0:
		return HeartbeatDefault
	}
	return cfg
}

// CPUPercent 由两次快照的 CPU 时间差与间隔算出占用百分比；间隔不正、计数倒退（进程组换了）都按 0。
func CPUPercent(prev, cur GroupStats, elapsed time.Duration) float64 {
	if elapsed <= 0 || cur.CPUTicks < prev.CPUTicks {
		return 0
	}
	secs := float64(cur.CPUTicks-prev.CPUTicks) / ClockTicksPerSecond
	return secs / elapsed.Seconds() * 100
}

// WorthEmitting 判断相对上一次写出的那一行，这一行值不值得写：进程数变了、内存变化够大、CPU 变化够大。
func WorthEmitting(last, cur Sample) bool {
	if cur.Procs != last.Procs {
		return true
	}
	d := cur.RSSKB - last.RSSKB
	if d < 0 {
		d = -d
	}
	if d >= MinRSSDeltaKB {
		return true
	}
	return math.Abs(cur.CPUPct-last.CPUPct) >= MinCPUDelta
}

// KBToMB 把 KB 换成 MB（向上取整，0 与负数都是 0）。
func KBToMB(kb int64) int64 {
	if kb <= 0 {
		return 0
	}
	return (kb + 1023) / 1024
}

// lineStats 是资源行 system/rm_stats：官方 CLI 没有这种行，Hub 的解析器认得它、其它读者会当成未知的 system 行忽略。
// 垫片（sdkbridge.Translator.StatsLine）直接用 Line，两边的字节是同一份；store_mb 是可选的，没有就不带（垫片没有它）。
type lineStats struct {
	Type      string  `json:"type"`
	Subtype   string  `json:"subtype"`
	SessionID string  `json:"session_id"`
	T         int64   `json:"t"` // 采样时刻（Unix 毫秒）
	RSSMB     int64   `json:"rss_mb"`
	Procs     int     `json:"procs"`
	CPUPct    float64 `json:"cpu_pct"`
	PeakMB    int64   `json:"peak_mb"`
	StoreMB   int64   `json:"store_mb,omitempty"`
}

// Line 返回一行资源行（system/rm_stats；不带换行，由写出的一方加）。内存按 MB 向上取整（不足 1 MB 也记 1），CPU 保留一位小数。
// sessionID 是这次运行的对话编号（不知道就是空串）。
func Line(s Sample, sessionID string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(lineStats{
		Type: "system", Subtype: "rm_stats", SessionID: sessionID,
		T: s.At.UnixMilli(), RSSMB: KBToMB(s.RSSKB), Procs: s.Procs,
		CPUPct: math.Round(s.CPUPct*10) / 10, PeakMB: KBToMB(s.PeakKB), StoreMB: max(s.StoreMB, 0),
	}); err != nil {
		return nil
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// Loop 每隔 Every 采一次进程组的资源；变化够大、或者离上一行已经过了一个心跳间隔才调用 Emit。
// 第一次采样只作 CPU 的基线（所以不满一个间隔的运行没有资源行）；本平台采不了、Emit 返回 false、或者 Done 关闭，循环就退出。
type Loop struct {
	PGID int
	// Every 是采样间隔；<= 0 时 Run 什么都不做。
	Every time.Duration
	// Heartbeat 是实际的「至少隔多久写一行」（已经过 HeartbeatOf 换算）；0 = 只在变化够大时才写。
	Heartbeat time.Duration
	// Sampler 取一次快照；nil = Group（读 /proc）。只给测试替换。
	Sampler func(pgid int) (GroupStats, bool)
	// Done 关闭表示运行的输出流已经结束，不会再有新行了。
	Done <-chan struct{}
	// NotePeak / Peak 让调用方自己保管内存峰值（垫片的 result 行要带它，看门狗也会更新它）；都为 nil 时循环自己记。
	NotePeak func(kb int64)
	Peak     func() int64
	// Emit 写出一行；返回 false 表示不能再写了（运行已经收尾），循环随即退出。
	Emit func(Sample) bool
	// OnSample 在每次采到「进程组里还有进程」的样本之后调用，不管这一行值不值得写、能不能写：调用方用它记下最近一次采样，
	// 运行收尾时补写一行收尾行（#407：周期性的资源行很容易被运行自己的长输出挤出结尾预览）。进程组已经空了的样本不会交给它。nil = 不调用。
	OnSample func(Sample)
}

// Run 在调用方的协程里跑循环，直到退出条件之一出现。
func (l Loop) Run() {
	if l.Every <= 0 || l.Emit == nil {
		return
	}
	sample := l.Sampler
	if sample == nil {
		sample = Group
	}
	var own int64
	note := func(kb int64) {
		if l.NotePeak != nil {
			l.NotePeak(kb)
		} else if kb > own {
			own = kb
		}
	}
	peak := func() int64 {
		if l.Peak != nil {
			return l.Peak()
		}
		return own
	}
	prev, ok := sample(l.PGID)
	if !ok {
		return
	}
	note(prev.RSSKB)
	prevAt := time.Now()
	var last *Sample
	tk := time.NewTicker(l.Every)
	defer tk.Stop()
	for {
		select {
		case <-l.Done:
			return
		case <-tk.C:
		}
		cur, ok := sample(l.PGID)
		if !ok {
			return
		}
		now := time.Now()
		note(cur.RSSKB)
		s := Sample{At: now, RSSKB: cur.RSSKB, Procs: cur.Procs, CPUPct: CPUPercent(prev, cur, now.Sub(prevAt)), PeakKB: peak()}
		prev, prevAt = cur, now
		if l.OnSample != nil && cur.Procs > 0 {
			l.OnSample(s)
		}
		if last != nil && !WorthEmitting(*last, s) && !(l.Heartbeat > 0 && now.Sub(last.At) >= l.Heartbeat) {
			continue
		}
		if !l.Emit(s) {
			return
		}
		last = &s
	}
}
