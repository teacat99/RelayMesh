package sdkbridge

import (
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/procstats"
)

// 资源行（#384 §3.3）：垫片每隔几秒采一次桥进程组的内存、进程数与 CPU，写成一行 system/rm_stats，
// Hub 据此在「运行」页显示这次运行占了多少资源；运行结束时 result 行再带上峰值（peak_mb）。
// #401 起 Hub 把这些行按分钟存成 7 日的资源曲线，所以变化不大时也至少每分钟写一行（心跳，见 procstats.HeartbeatDefault）。
// 只在 Linux 上有数据（读 /proc）；其它平台没有这些行，也没有 peak_mb。
//
// #407 起采样与「写不写这一行」的规则搬进了共用包 internal/procstats（会话守护进程在 CLI 运行里也用它），这里只剩与垫片运行器
// 相连的部分：峰值、写行的锁与「流已结束」的判断。

// GroupStats 是桥进程组某一刻的资源快照。
type GroupStats = procstats.GroupStats

// StatsSample 是一行 rm_stats 的内容。
type StatsSample = procstats.Sample

// heartbeatOf 把配置值换成实际间隔：0 = 默认，负数 = 关。
func heartbeatOf(cfg time.Duration) time.Duration { return procstats.HeartbeatOf(cfg) }

// kbToMB 把 KB 换成 MB（向上取整，0 仍是 0）；result 行的 peak_mb 用它。
func kbToMB(kb int64) int64 { return procstats.KBToMB(kb) }

// groupStats 汇总进程组 pgid 的内存、进程数与 CPU 时间；本平台采不了（非 Linux）时 ok=false。
func groupStats(pgid int) (GroupStats, bool) { return procstats.Group(pgid) }

// groupRSSKB 汇总进程组 pgid 里所有进程的常驻内存（KB）。ok=false 表示本机读不了 /proc（内存看门狗不可用，靠并发槽与运行超时兜底）。
func groupRSSKB(pgid int) (int64, bool) {
	s, ok := groupStats(pgid)
	return s.RSSKB, ok
}

// notePeak 记下统计循环见过的内存峰值。
func (r *runner) notePeak(kb int64) {
	for {
		cur := r.statsPeakKB.Load()
		if kb <= cur || r.statsPeakKB.CompareAndSwap(cur, kb) {
			return
		}
	}
}

// statsLoop 每隔 every 采一次桥进程组的资源，变化够大、或者离上一行已经过了一个心跳间隔（默认 1 分钟，#401）才写一行 rm_stats；
// 运行的流结束就退出。第一次采样只作 CPU 的基线（所以不满一个间隔的运行没有 rm_stats 行，只在 result 里带峰值）；本平台采不了就直接退出。
func (r *runner) statsLoop(pgid int, every time.Duration) {
	procstats.Loop{
		PGID: pgid, Every: every, Heartbeat: heartbeatOf(r.cfg.StatsHeartbeat),
		Sampler: r.cfg.StatsSampler, Done: r.streamDone,
		NotePeak: r.notePeak, Peak: r.statsPeakKB.Load,
		Emit: func(s StatsSample) bool {
			r.trMu.Lock()
			defer r.trMu.Unlock()
			select {
			case <-r.streamDone: // 运行已经收尾：result 行马上写，不再往它后面添行
				return false
			default:
			}
			r.writeLine(r.tr.StatsLine(s))
			return true
		},
	}.Run()
}
