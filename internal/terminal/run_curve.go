package terminal

import (
	"log"
	"sort"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 预设的资源曲线（#401 SDK、#407 CLI）在 Hub 这一侧的采集：运行监视把运行输出里的每一行 system/rm_stats（SDK 垫片写的，
// 或开了「记录资源占用」的 CLI 预设里主机守护进程写的，两边同一种行）按「预设 + 分钟」聚合成桶，落进库里。
//
// 数据怎么来、会不会丢：
//   - 垫片每隔几秒采一次桥进程组的资源，变化够大或离上一行满一分钟（心跳）才写一行；运行输出由 Agent 主机攒在运行日志里，
//     Hub 每 2 秒按偏移拉取、断线期间主机继续攒、重连后接着读——「断线重连补发」靠的就是这条已有的链路，不动 Agent 与协议。
//   - 老垫片没有心跳：运行活着、拉取正常、这一分钟没有新行，说明资源变化没超过垫片的写入阈值，按最近一行补齐这一分钟（样本数 0 的桶，
//     之后真实样本到了会整桶换掉；补齐的桶永远不会盖掉真实样本）。拉取失败的分钟不补——曲线上留空白，不画假数据。
//   - Hub 重启后监视从头重放同一段输出：桶按主键覆盖、样本多的一方为准（store.UpsertSDKCurveBuckets），不会重复计数。
//   - 主机日志只保留「开头 8 MiB + 结尾 256 KiB」，长运行 + 长断线 + 输出很多时中间会被丢（Hub 读到时标记 Gap）：那一段在曲线上就是空白，
//     缺口分钟数在读取接口里统计（GET /launchers/:id/curve 的 gap_minutes），并写一条日志，用真实数据判断要不要上「垫片自留历史」的方案 B。
const (
	// curveFutureSkew：采样时刻比 Hub 的现在还晚这么多，就当主机时钟走偏，按 Hub 的现在算（防一个坏时钟把桶写到「未来」去）。
	curveFutureSkew = 5 * time.Minute
	// curveKeepMinutes：内存里除了变过的桶，还留最近几分钟的——输出按页读，同一分钟的样本可能分在两页，别把它拆成两个半桶。
	curveKeepMinutes = 2
	// curvePruneEvery：清理超过 7 日的桶的间隔。
	curvePruneEvery = time.Hour
)

// launcherOfRun 返回一次运行属于哪个预设（#401）：只有预设发起的运行（调用方是 launcherRunCaller，线程是 launcher-<预设编号>）才有；
// 其它（会话页运行、系统唤醒）返回空串，不记资源曲线。
func launcherOfRun(caller, thread string) string {
	if caller != launcherRunCaller || !strings.HasPrefix(thread, launcherThreadPrefix) {
		return ""
	}
	return strings.TrimPrefix(thread, launcherThreadPrefix)
}

// curveAgg 把一次运行的 rm_stats 行按分钟聚合。只由这次运行的监视协程使用，不是并发安全的。
type curveAgg struct {
	launcher string
	run      string
	buckets  map[int64]*model.SDKCurveBucket // 分钟 → 桶（只留还在累积的与刚变过的）
	dirty    map[int64]struct{}              // 自上次 drain 以来变过的分钟
	last     *rmStats                        // 时间最晚的一条真实样本（补齐用）；nil = 还没有
	lastMS   int64
	maxMin   int64 // 见过的最大分钟（真实或补齐）
}

func newCurveAgg(launcher, run string) *curveAgg {
	return &curveAgg{launcher: launcher, run: run, buckets: make(map[int64]*model.SDKCurveBucket), dirty: make(map[int64]struct{})}
}

func minuteOfMS(ms int64) int64 { return ms / 60000 }

// add 折进一批样本（按出现顺序）。now 用来截断超前的时钟、丢弃已经超出保留期的旧点。
func (a *curveAgg) add(samples []rmStats, now time.Time) {
	nowMS := now.UnixMilli()
	oldest := minuteOfMS(nowMS) - store.SDKCurveRetentionMinutes
	for _, s := range samples {
		t := s.T
		if t <= 0 || t > nowMS+curveFutureSkew.Milliseconds() {
			t = nowMS
		}
		m := minuteOfMS(t)
		if m < oldest {
			continue
		}
		b := a.buckets[m]
		if b == nil {
			b = &model.SDKCurveBucket{LauncherID: a.launcher, Minute: m, RunID: a.run}
			a.buckets[m] = b
		}
		if b.Samples == 0 { // 新桶，或补齐的桶：整桶换成真实样本
			*b = model.SDKCurveBucket{LauncherID: a.launcher, Minute: m, RunID: a.run}
		}
		b.Samples++
		b.RSSMaxMB = max(b.RSSMaxMB, s.RSSMB)
		b.RSSSumMB += s.RSSMB
		b.ProcsMax = max(b.ProcsMax, s.Procs)
		b.CPUSum += s.CPUPct
		b.CPUMax = max(b.CPUMax, s.CPUPct)
		a.dirty[m] = struct{}{}
		a.maxMin = max(a.maxMin, m)
		if a.last == nil || t >= a.lastMS {
			cp := s
			a.last, a.lastMS = &cp, t
		}
	}
}

// carry 在「运行活着、这一轮拉取正常、读到了头」时调用：当前分钟还没有桶，就按最近一条真实样本补一个（样本数 0）。
// 还没有任何真实样本时什么都不补（不知道资源是多少）。
func (a *curveAgg) carry(now time.Time) {
	if a.last == nil {
		return
	}
	m := minuteOfMS(now.UnixMilli())
	if _, ok := a.buckets[m]; ok || m < minuteOfMS(a.lastMS) {
		return
	}
	a.buckets[m] = &model.SDKCurveBucket{
		LauncherID: a.launcher, Minute: m, RunID: a.run, Samples: 0,
		RSSMaxMB: a.last.RSSMB, RSSSumMB: a.last.RSSMB, ProcsMax: a.last.Procs, CPUSum: a.last.CPUPct, CPUMax: a.last.CPUPct,
	}
	a.dirty[m] = struct{}{}
	a.maxMin = max(a.maxMin, m)
}

// drain 取走自上次以来变过的桶（按分钟升序的拷贝），并丢掉内存里已经不会再变的旧桶。
func (a *curveAgg) drain() []model.SDKCurveBucket {
	if len(a.dirty) == 0 {
		return nil
	}
	rows := make([]model.SDKCurveBucket, 0, len(a.dirty))
	for m := range a.dirty {
		if b := a.buckets[m]; b != nil {
			rows = append(rows, *b)
		}
	}
	a.dirty = make(map[int64]struct{})
	sort.Slice(rows, func(i, j int) bool { return rows[i].Minute < rows[j].Minute })
	// 清理的基准是「数据流走到哪了」（见过的最大分钟），不是 Hub 的现在：补读历史（断线重连、Hub 重启后重放）时样本本来就比现在旧很多，
	// 按现在算会把刚写过的桶立刻清掉，同一分钟分在两页的样本就被拆成两个半桶。补齐的桶也会推进 maxMin，活着的运行里它们同样会被清走。
	cutoff := a.maxMin - curveKeepMinutes
	for m := range a.buckets {
		if m < cutoff {
			delete(a.buckets, m)
		}
	}
	return rows
}

// requeue 把落库失败的桶放回去，下一轮再写（桶已经被 drain 清出内存的，按这份拷贝补回）。
func (a *curveAgg) requeue(rows []model.SDKCurveBucket) {
	for i := range rows {
		r := rows[i]
		if cur := a.buckets[r.Minute]; cur == nil || cur.Samples < r.Samples {
			a.buckets[r.Minute] = &r
		}
		a.dirty[r.Minute] = struct{}{}
	}
}

// ---------- 运行监视里的接线 ----------

// curveFlush 把这次运行聚合好的桶写进库。carry 为真时先补齐当前分钟（只在运行活着、拉取正常、读到头的那一轮）。
// 写库失败只记一次日志，桶留着下一轮再写（曲线是旁路数据，不能影响运行本身）。
func (r *runWatcher) curveFlush(rw *runWatch, carry bool) {
	if rw.curve == nil {
		return
	}
	now := r.h.now()
	if carry {
		rw.curve.carry(now)
	}
	rows := rw.curve.drain()
	if len(rows) == 0 {
		return
	}
	if _, err := r.h.store.UpsertSDKCurveBuckets(r.h.bgCtx, rows); err != nil {
		rw.curve.requeue(rows)
		if !rw.curveLogged {
			rw.curveLogged = true
			log.Printf("[terminal] 运行 %s 的资源曲线写库失败（运行不受影响，下一轮重试）：%v", rw.t.RunID, err)
		}
	}
}

// curveGap 在运行输出出现缺口（主机日志里中间一段被丢掉）时记一条日志：资源曲线在这一段是空白（不画假数据）。
// 日志是「用真实数据判断要不要上垫片自留历史方案」的依据之一；每次运行只记一次，免得长运行刷屏。
func (r *runWatcher) curveGap(rw *runWatch) {
	// CLI 预设的运行也建聚合器（#407），但没有资源行的运行没有曲线可言：只有 SDK 运行、或已经读到过资源样本的运行才记这条日志。
	if rw.curve == nil || rw.curveGapLogged || (!rw.t.SDK && rw.curve.last == nil) {
		return
	}
	rw.curveGapLogged = true
	log.Printf("[terminal] 预设 %s 的运行 %s 的主机日志出现缺口（中间一段被主机丢掉）：资源曲线在这一段是空白", rw.curve.launcher, rw.t.RunID)
}
