package terminal

import (
	"context"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ---------- 自动检测（#384 二期，计划 §3.9）----------
//
// 打开 SDK 页时 Hub 会按需探测那台主机（hostView 的 probeIfStale）；这里是另一半：不打开页面时，也隔一阵子把
// 「有 SDK 预设的主机」上的垫片与桥核对一遍，让左栏的状态、「垫片有新版本」之类的提示不至于永远是「还没核对过」。
//
// 它只做一件事：在主机上跑一条**只读**的 `bridge status --json`（与打开页面时的探测是同一条命令、同一个单飞槽）。
// 不自动安装、不改任何文件、不推通知；不写 SDK 桥自己的审计事件（与打开页面时的探测一致），但它走的是同一条 Exec 管线，
// 所以和任何一次探测一样会留下一条运行记录与 exec 审计（调用方「SDK 桥管理」）。每台主机每天一次。
// 凡是页面打开时不会自动探测的主机，这里也不探测：需批准的主机（每次探测都要人去批准）、被闸门挡住的主机
// （离线 / 暂停 / 没开模型访问 / 只读 / 总闸关闭 / 不支持）。
//
// 设置里把「自动检测」关了，Hub 就不再替人去主机上核对：后台不扫描，打开页面也只给上次的结果（见 Host）；
// 人点「刷新 / 核对」照常执行。

const (
	// sdkAutoScanEvery 是后台扫描的间隔：一次扫描只读本地数据（设置、预设、主机清单），很轻，所以不必拉长。
	sdkAutoScanEvery = 10 * time.Minute
	// sdkAutoDetectAge 是一台主机的核对结果可以多久不更新：没有结果，或超过这个时间，就重新核对一次。
	// 探测不论成败都会写缓存（含「出错」状态），所以连不上的主机也只会一天试一次，不会每次扫描都去敲门。
	sdkAutoDetectAge = 24 * time.Hour
	// sdkAutoMaxPerScan 是一次扫描最多新开几次探测：主机很多时分批，剩下的留给下一次扫描。
	sdkAutoMaxPerScan = 8
)

// autoTick 是维护循环（每秒一次）调用的入口。
func (m *sdkManager) autoTick(now time.Time) {
	if m.autoOff.Load() {
		return
	}
	m.maybeAutoDetect(now)
}

// maybeAutoDetect 每 sdkAutoScanEvery 扫描一次，返回这一次新开了几次探测。没到时间就立刻返回 0；第一次调用只是定时、
// 不扫描——Hub 刚启动时 Agent 多半还没重连，立刻扫只会看到一片离线，白白占掉一个扫描名额。
// 只有维护循环（一个协程）会调它，所以上一次扫描的时间用简单的读写即可。
func (m *sdkManager) maybeAutoDetect(now time.Time) int {
	last := m.autoScanAt.Load()
	if last == 0 {
		m.autoScanAt.Store(now.Unix())
		return 0
	}
	if now.Unix()-last < int64(sdkAutoScanEvery/time.Second) {
		return 0
	}
	m.autoScanAt.Store(now.Unix())
	return m.autoDetect(m.h.bgCtx, now)
}

// autoDetect 扫描一遍并给到期的主机各开一次探测，返回新开了几次。探测是后台的：这里不等结果。
func (m *sdkManager) autoDetect(ctx context.Context, now time.Time) int {
	if m.detectOff(ctx) {
		return 0
	}
	pis := m.presetInfo(ctx)
	recs, err := m.h.hostRecords(ctx)
	if err != nil {
		return 0
	}
	limit := m.autoMax
	if limit <= 0 {
		limit = sdkAutoMaxPerScan
	}
	started := 0
	for _, rec := range recs {
		if started >= limit {
			break
		}
		if pis[rec.MachineCode].Count == 0 {
			continue
		}
		// 没启用 / 离线 / 暂停 / 没开模型访问 / 只读 / 总闸关闭 / 不支持：gate 与打开页面时用的是同一道，一并挡掉。
		if m.gate(ctx, rec) != nil {
			continue
		}
		if effectiveMode(rec.ExecMode, "") == model.TerminalModeApprove {
			continue
		}
		if !m.autoDue(rec.MachineCode, now) {
			continue
		}
		m.startProbe(rec)
		started++
	}
	return started
}

// detectOff 报告这一刻要不要「不替人探测」：设置里关了自动检测，或者读不到设置（人说过关的事，数据库偶尔出错时
// 不能当作没关；宁可这一轮不探测，下一轮再看）。「没存过设置」不是错误，读到的是默认值（自动检测开）。
func (m *sdkManager) detectOff(ctx context.Context) bool {
	s, err := m.h.store.GetTerminalSDKSettings(ctx)
	return err != nil || s.Detect == store.SDKDetectOff
}

// autoDue 判断这台主机现在该不该自动核对：没有进行中的操作或探测，并且没有结果、或结果已超过 sdkAutoDetectAge。
func (m *sdkManager) autoDue(machine string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	hs := m.hosts[machine]
	if hs == nil {
		return true
	}
	if hs.job != nil && !hs.job.isDone() {
		return false
	}
	if hs.probe != nil && !hs.probe.isDone() {
		return false
	}
	return hs.status == nil || now.Sub(hs.statusAt) >= sdkAutoDetectAge
}
