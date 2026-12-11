package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 空闲升级（#335 M2）：静默自动升级除了要在允许的时间段内，还要等主机「空闲」才开始。
//
// 为什么要有它：时间段只能回答「几点可以动」，回答不了「现在有没有人在用」。一台开发机的 03:00 可能正有人熬夜，
// 一台构建机的整个时间段都可能在跑任务。默认只在空闲时开始，比靠所有者去猜一个时间段稳妥得多。
//
// 判定是在 Agent 本机做出的，用的是会话守护进程自己的报告（经管理端连接问 ipc_status，不会取代 Hub 那条控制连接），
// Hub 既不能替它判断、也不能让它跳过：
//
//   - 无法确认（守护进程连不上、没有应答）一律算「不空闲」——读不清楚的时候落在不升级的一侧；
//   - 有模型命令在运行：不空闲（有 AI 正在操作这台主机）；
//   - 会话与 Agent 同生共死（内嵌模式，Persistent 为 false）：只要有运行中的会话就不空闲，升级会结束它们——
//     与 Hub 在批准静默升级时的「忙」判断一致；
//   - 会话由独立的守护进程持有（Persistent 为 true）：Agent 重启不会碰会话，所以条件放宽——只要此刻没有人在看
//     （没有附着的查看者）、且最近一个空闲时长内没有人输入过，就算空闲；
//   - 空闲要「连续」成立满 IdleFor（默认 10 分钟）才开始：每次复查都重新采样，中途出现一次不空闲就从头计时；
//   - 为等空闲最多顺延 MaxDefer（默认 7 天），之后对这个版本只提示、不再静默升级——绝不强行。
//
// 关掉它（auto-upgrade enable --idle off）就回到只看时间段的旧行为。

// WorkSample 是一次对「这台主机现在有什么在运行」的观察。
type WorkSample struct {
	// Known 为 false 表示这次没能看清（原因在 Why）；此时其余字段都没有意义，一律算不空闲。
	Known bool
	Why   string
	// Persistent 表示会话由独立的守护进程持有：Agent 重启不影响它们。
	Persistent bool
	// Running 是运行中的会话数；Attached 是其中此刻有人在看的。
	Running  int
	Attached int
	// Runs 是运行中的模型命令数（terminal_exec 发起）。较旧的守护进程不报告它，按 0 算。
	Runs int
	// RunsKnown 为 true 表示守护进程确实报告了 Runs（哪怕是 0）；为 false 说明它太旧、没有这个字段。
	// 静默升级只重启 Agent、不碰守护进程，把「没报告」按 0 算没有风险；守护进程换新会结束命令，必须能确认没有命令在跑（见 busyForRenew）。
	RunsKnown bool
	// LastActive 是运行中的会话里最近一次交互（输入，或最后一个查看者离开）的时刻；零值表示没有。
	LastActive time.Time
}

// busy 返回主机此刻为什么不算空闲；空串表示此刻空闲。quiet 是「最近多久没人动过」的门槛。
func (w WorkSample) busy(now time.Time, quiet time.Duration) string {
	switch {
	case !w.Known:
		why := w.Why
		if why == "" {
			why = "没有拿到会话的状态"
		}
		return "无法确认这台主机是否空闲（" + why + "）"
	case w.Runs > 0:
		return fmt.Sprintf("有 %d 个模型命令正在运行", w.Runs)
	case !w.Persistent && w.Running > 0:
		return fmt.Sprintf("有 %d 个运行中的会话（会话与 Agent 同生共死，升级会结束它们）", w.Running)
	case w.Attached > 0:
		return fmt.Sprintf("有 %d 个会话此刻有人在看", w.Attached)
	case w.Persistent && !w.LastActive.IsZero() && now.Sub(w.LastActive) < quiet:
		return fmt.Sprintf("最近 %s内还有人在终端里操作过", describeSpan(quiet))
	}
	return ""
}

// busyForRenew 是守护进程换新（#337）用的严格判断，返回此刻为什么不适合换新；空串表示可以。
//
// 与 busy 的区别：静默升级只重启 Agent，会话由守护进程持有、不受影响，所以 busy 对独立守护进程放宽到「没人在看、最近没人输入」；
// 而守护进程换新要让它退出——退出的守护进程带走它持有的全部会话与模型命令。所以这里不留余地：
// 只要还有运行中的会话（不管有没有人在看）或模型命令，就不换；也不看「最近有没有人操作」——没有会话就没有可丢的东西。
// 守护进程太旧、报告里没有模型命令数时同样不换：看不见就不能说「没有」。
func (w WorkSample) busyForRenew() string {
	switch {
	case !w.Known:
		why := w.Why
		if why == "" {
			why = "没有拿到会话的状态"
		}
		return "无法确认守护进程是否空闲（" + why + "）"
	case !w.Persistent:
		return "会话由 Agent 进程自己持有（内嵌模式），没有独立的守护进程可换"
	case !w.RunsKnown:
		return "守护进程较旧，状态里没有正在运行的模型命令数，没法确认没有命令在跑"
	case w.Running > 0:
		return fmt.Sprintf("有 %d 个运行中的会话（换新会结束它们）", w.Running)
	case w.Runs > 0:
		return fmt.Sprintf("有 %d 个模型命令正在运行（换新会结束它们）", w.Runs)
	}
	return ""
}

// describeSpan 把一段时长整理成中文短语（「30 秒」「10 分钟」「2 小时」「1 小时 30 分钟」），给 status 与日志用。
// 一分钟以上按分钟取整：这里说的是复查间隔、空闲时长这类以分钟为粒度的量，不需要更细。
func describeSpan(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d/time.Second))
	}
	m := int((d + 30*time.Second) / time.Minute)
	switch {
	case m < 60:
		return fmt.Sprintf("%d 分钟", m)
	case m%60 == 0:
		return fmt.Sprintf("%d 小时", m/60)
	}
	return fmt.Sprintf("%d 小时 %d 分钟", m/60, m%60)
}

// sampleFromStatus 把守护进程的状态应答整理成一次观察。只看运行中的会话（已退出的会话不会被升级打断）。
func sampleFromStatus(st holder.IPCStatusReply) WorkSample {
	w := WorkSample{Known: true, Persistent: st.Hello.Persistent}
	if st.Runs != nil {
		w.Runs, w.RunsKnown = *st.Runs, true
	}
	for _, si := range st.Sessions {
		if si.State != termproto.SessionRunning {
			continue
		}
		w.Running++
		if si.Attached > 0 {
			w.Attached++
		}
		if si.Active > 0 {
			if at := time.Unix(si.Active, 0); at.After(w.LastActive) {
				w.LastActive = at
			}
		}
	}
	return w
}

// workProbeTimeout 是向守护进程问一次状态的最长时间：它在本机，正常是几毫秒；卡住就按「无法确认」处理。
const workProbeTimeout = 5 * time.Second

// adminDialer 是能以管理端身份连守护进程的来源。管理端连接只做查询，不会取代 Hub 那条控制连接。
type adminDialer interface {
	DialAdmin(ctx context.Context) (*holder.Client, error)
}

// workSample 向会话守护进程问一次「现在有什么在运行」。任何一步失败都返回 Known=false 的观察（算不空闲）。
func (a *Agent) workSample(ctx context.Context) WorkSample {
	d, ok := a.src.(adminDialer)
	if !ok {
		return WorkSample{Why: "这个 Agent 没有查看会话的途径"}
	}
	pctx, cancel := context.WithTimeout(ctx, workProbeTimeout)
	defer cancel()
	cli, err := d.DialAdmin(pctx)
	if err != nil {
		return WorkSample{Why: "会话守护进程连不上：" + oneLine(err)}
	}
	defer cli.Conn.Close()
	st, err := holder.Status(pctx, cli)
	if err != nil {
		return WorkSample{Why: "会话守护进程没有回答状态查询：" + oneLine(err)}
	}
	return sampleFromStatus(st)
}

// oneLine 把错误整理成一行短文字（写进 status 与日志，不能带换行，也不要太长）。
func oneLine(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	const max = 120
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}

// idleRecheck 是等空闲期间两次复查的间隔：默认是空闲时长的一半，夹在 30 秒到 5 分钟之间
// （10 分钟的默认值就是每 5 分钟一次）。每次复查都是一次本机采样，加上向 Hub 的一次检查（Hub 只在内存里回答）。
func (t autoCheckTiming) idleRecheck(idleFor time.Duration) time.Duration {
	if t.IdleRecheck > 0 {
		return t.IdleRecheck
	}
	d := idleFor / 2
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	if d < 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

// idleTracker 记录「连续空闲」的起点，以及为等空闲对哪个版本已经顺延了多久。只在内存里：
// Agent 重启之后从头计时（顺延期限也重新算——宁可多等，不会因此强行升级）。
type idleTracker struct {
	mu    sync.Mutex
	since time.Time // 本轮连续空闲的起点；零值表示当前不在连续空闲中
	last  time.Time // 上一次采样的时刻

	deferVersion string    // 正在为哪个版本顺延
	deferSince   time.Time // 对这个版本第一次因为「不空闲」而顺延的时刻
}

// observe 记一次采样，返回当前已经连续空闲了多久（不空闲时为 0）。
// 两次采样之间隔了超过 maxGap，中间发生了什么没有证据，不能算连续，从这次重新起算。
func (t *idleTracker) observe(now time.Time, idle bool, maxGap time.Duration) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !idle {
		t.since, t.last = time.Time{}, now
		return 0
	}
	if t.since.IsZero() || now.Before(t.last) || now.Sub(t.last) > maxGap {
		t.since = now
	}
	t.last = now
	return now.Sub(t.since)
}

// noteDeferred 记下「为了等空闲，对 version 顺延了一次」，返回对这个版本最早一次顺延的时刻（换了版本就重新开始）。
func (t *idleTracker) noteDeferred(version string, now time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.deferVersion != version || t.deferSince.IsZero() {
		t.deferVersion, t.deferSince = version, now
	}
	return t.deferSince
}

// expired 判断对 version 的顺延是否已经超过 max（从未顺延过则没有超过）。
func (t *idleTracker) expired(version string, now time.Time, max time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.deferVersion == version && !t.deferSince.IsZero() && now.Sub(t.deferSince) >= max
}

// clearDeferred 在放行之后清掉顺延记录（之后要是又为别的原因要重新等空闲，从头算期限）。
func (t *idleTracker) clearDeferred() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.deferVersion, t.deferSince = "", time.Time{}
}

// idleGate 是 install() 里的空闲关卡：主机要连续空闲满 set.IdleFor 才放行。
// ready 为 false 时 wait 是距下一个周期的间隔（等空闲时是复查间隔；顺延期限已到则回到常规检查周期）。
//
// 它排在时间段与主机状态（关机 / 重启）判断之后、向 Hub 要批准之前：等待期间不白占 Hub 的批准名额，
// 也不计入「同一版本最多试两次」的尝试预算（顺延不是失败）。
func (c *autoChecker) idleGate(ctx context.Context, t autoCheckTiming, set AutoSettings, version string) (wait time.Duration, ready bool) {
	now := c.cfg.now()
	days := int(set.MaxDefer / (24 * time.Hour))
	if c.idle.expired(version, now, set.MaxDefer) {
		c.concludeInstall(autoInstallIdleExpired, fmt.Sprintf(
			"新版本 %s 为等主机空闲已经顺延了 %d 天以上，静默升级不再为它等下去，也不会强行升级；请在 Web 上手动升级，或在本机执行 auto-upgrade enable --idle off 取消空闲判断。出现更新的版本会重新开始等", version, days))
		return t.Every, false
	}

	recheck := t.idleRecheck(set.IdleFor)
	sample := WorkSample{Why: "这个 Agent 没有查看会话的途径"}
	if c.work != nil {
		sample = c.work(ctx)
	}
	busy := sample.busy(now, set.IdleFor)
	idleFor := c.idle.observe(now, busy == "", 3*recheck)
	if busy == "" && idleFor >= set.IdleFor {
		c.idle.clearDeferred()
		return 0, true
	}

	c.idle.noteDeferred(version, now)
	var detail string
	if busy != "" {
		detail = fmt.Sprintf("新版本 %s 暂缓升级：%s；等主机连续空闲满 %s才开始，每 %s复查一次（最长顺延 %d 天，之后只提示、不强行升级）",
			version, busy, describeSpan(set.IdleFor), describeSpan(recheck), days)
	} else {
		detail = fmt.Sprintf("新版本 %s：主机现在空闲，正在观察是否连续空闲满 %s，满了就开始升级（每 %s复查一次）",
			version, describeSpan(set.IdleFor), describeSpan(recheck))
	}
	c.concludeInstall(autoInstallWaitingIdle, detail)
	return recheck, false
}
