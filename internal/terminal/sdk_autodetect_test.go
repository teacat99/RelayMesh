package terminal

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 后台自动检测（sdk_autodetect.go）。测试环境里维护循环的自动检测默认是关着的（testenv_test.go：它会混进「到达主机的
// 最后一条命令」之类的断言），所以这里直接调扫描入口 maybeAutoDetect，用假时钟推进时间，并用它的返回值（新开了几次探测）
// 做精确断言；只有 TestSDKAutoDetectIsDrivenByTheHubMaintenanceLoop 把开关打开，验证维护循环真的会调它。

func sdkPresetRun() map[string]any {
	return map[string]any{"workflow_id": "wf-sdk", "engine": "sdk"}
}

// scanAfter 把假时钟拨快 d，再以那一刻调一次扫描入口，返回这一次新开了几次探测。
func (f *execFixture) scanAfter(d time.Duration) int {
	f.env.clock.Advance(d)
	return f.env.hub.sdk.maybeAutoDetect(f.env.hub.now())
}

// waitCachedState 等某台主机缓存里的状态变成 want（只看缓存：probeNever 不会触发任何探测）。
func (f *execFixture) waitCachedState(t *testing.T, code, want string) {
	t.Helper()
	eventually(t, 5*time.Second, "缓存里这台主机的状态是 "+want, func() bool {
		h, serr := f.env.hub.sdk.Host(context.Background(), code, probeNever)
		return serr == nil && h.Status.State == want
	})
}

// addSDKHost 在执行夹具上再接入一台可管理的 Linux 主机（假守护进程 + 假垫片），并放开它的模型访问。
func (f *execFixture) addSDKHost(t *testing.T, name string) (*fakeAgent, *sdkSim) {
	t.Helper()
	a := f.env.enrollAgent(testMeta(name), name)
	hs := attachSim(a)
	hs.reportHolder(false, true)
	eventually(t, 2*time.Second, "Hub 识别 "+name+" 的 exec 能力", func() bool {
		ag := f.env.hub.onlineAgent(a.code)
		if ag == nil {
			return false
		}
		ok, _, _ := ag.execSupport()
		return ok
	})
	if res := f.env.call("POST", "/api/v1/terminal/hosts/"+a.code+"/model", map[string]any{"allow_model": true}, f.adm...); res.Status != 200 {
		t.Fatalf("放开 %s 的模型访问失败: %d %s", name, res.Status, res.Raw)
	}
	return a, attachSDKSimTo(t, hs)
}

// ---------- 扫描节奏与探测内容 ----------

// 第一次调用只定时；没到 10 分钟不扫描，恰好 10 分钟才扫描。扫描只在主机上跑一条只读的状态命令，结果进缓存（列表页看得到）。
func TestSDKAutoDetectProbesAHostWithAnSDKPresetReadOnly(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())
	sdk := f.env.hub.sdk

	armed := f.env.hub.now()
	if n := sdk.maybeAutoDetect(armed); n != 0 || sdk.autoScanAt.Load() != armed.Unix() {
		t.Fatalf("第一次调用只该定时、不扫描：新开 %d 次，定时 %d（期望 %d）", n, sdk.autoScanAt.Load(), armed.Unix())
	}
	if n := f.scanAfter(sdkAutoScanEvery - time.Second); n != 0 {
		t.Fatalf("没到 10 分钟不该扫描：新开 %d 次", n)
	}
	if n := f.scanAfter(time.Second); n != 1 {
		t.Fatalf("恰好 10 分钟应扫描并探测这台主机：新开 %d 次", n)
	}

	eventually(t, 5*time.Second, "探测命令到达主机", func() bool { return ss.count(sdkKindStatus) == 1 })
	want, _ := sdkStatusCommand(store.DefaultSDKBin)
	if run := f.sim.lastRun(); run.Cmd != want || run.Shell != "sh" {
		t.Fatalf("到达主机的命令 = %q（shell %q）", run.Cmd, run.Shell)
	}
	// 结果进了缓存：列表页只看缓存，也能看到这台主机核对过了。
	eventually(t, 5*time.Second, "列表（只看缓存）里是核对后的状态", func() bool {
		hosts, err := sdk.List(context.Background())
		return err == nil && len(hosts) == 1 && hosts[0].Status.State == SDKStateNoBridge && hosts[0].Status.CheckedAt != nil
	})

	// 只读：没有任何别的管理命令，也没有 SDK 桥自己的审计事件；留下的只是那一条（只读的）运行记录。
	for _, kind := range []string{sdkOpCheck, sdkOpInstall, sdkOpRollback, sdkOpShimInstall} {
		if n := ss.count(kind); n != 0 {
			t.Errorf("自动检测只该读：%s 命令到达主机 %d 次", kind, n)
		}
	}
	for _, ev := range []string{EvSDKCheck, EvSDKInstall, EvSDKRollback, EvSDKShimInstall} {
		if n := f.auditCount(t, ev); n != 0 {
			t.Errorf("自动检测不该写 %s 审计：%d 条", ev, n)
		}
	}
	runs := sdkRunsOf(t, f)
	if len(runs) != 1 || runs[0].State != model.RunSucceeded || !strings.Contains(runs[0].Description, "只读") {
		t.Fatalf("运行记录 = %+v", runs)
	}
}

// 每台主机每天核对一次：之后每 10 分钟的扫描都看到结果还新，不再敲门；差 10 分钟满一天不探测，满 24 小时才再核对。
func TestSDKAutoDetectChecksEachHostOncePerDayNotOnEveryScan(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())

	f.scanAfter(0) // 定时
	if n := f.scanAfter(sdkAutoScanEvery); n != 1 {
		t.Fatalf("首次扫描应探测：%d", n)
	}
	f.waitCachedState(t, f.a.code, SDKStateNoBridge)

	for i := 1; i < int(sdkAutoDetectAge/sdkAutoScanEvery); i++ {
		if n := f.scanAfter(sdkAutoScanEvery); n != 0 {
			t.Fatalf("距上次核对 %v 时不该再探测：新开 %d 次", time.Duration(i)*sdkAutoScanEvery, n)
		}
	}
	if n := ss.count(sdkKindStatus); n != 1 {
		t.Fatalf("一天之内只该核对一次，到达主机 %d 次", n)
	}
	if n := f.scanAfter(sdkAutoScanEvery); n != 1 {
		t.Fatalf("满 24 小时应再核对一次：新开 %d 次", n)
	}
	eventually(t, 5*time.Second, "第二次探测到达主机", func() bool { return ss.count(sdkKindStatus) == 2 })
}

// 核对失败（主机上的垫片报错）也算核对过：结果带着错误进缓存，当天不会每次扫描都去敲门。
func TestSDKAutoDetectDoesNotRetryAFailedProbeUntilTheNextDay(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	ss.set(func() { ss.status = "Segmentation fault\n" }) // 垫片崩了：回来的不是合法的状态
	f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())

	f.scanAfter(0)
	if n := f.scanAfter(sdkAutoScanEvery); n != 1 {
		t.Fatalf("首次扫描应探测：%d", n)
	}
	eventually(t, 5*time.Second, "探测到达主机", func() bool { return ss.count(sdkKindStatus) == 1 })
	f.waitCachedState(t, f.a.code, SDKStateError) // 出错的结果也进了缓存
	for i := 0; i < 5; i++ {
		if n := f.scanAfter(sdkAutoScanEvery); n != 0 {
			t.Fatalf("失败的核对当天不该每次扫描都重试：第 %d 次扫描新开 %d 次", i+1, n)
		}
	}
	if n := ss.count(sdkKindStatus); n != 1 {
		t.Fatalf("到达主机 %d 次", n)
	}
}

// ---------- 设置里的开关 ----------

// 关了「自动检测」：后台不扫描；打开页面（缓存过期本来会自动探测）也只给缓存；人点「刷新」照常探测。再打开又恢复。
func TestSDKAutoDetectOffStopsEveryAutomaticProbeButNotTheRefreshButton(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())

	if r := f.sdkSettingsPut(map[string]any{"detect": "off"}); r.Status != 200 {
		t.Fatalf("关闭自动检测：%d %s", r.Status, r.Raw)
	}
	f.scanAfter(0)
	if n := f.scanAfter(sdkAutoScanEvery); n != 0 {
		t.Fatalf("关了自动检测，后台扫描不该探测：%d", n)
	}
	st := sdkStatusOf(t, f.sdkGet(""))
	if st["state"] != SDKStateUnknown || ss.count(sdkKindStatus) != 0 || f.sim.runCount() != 0 {
		t.Fatalf("关了自动检测，打开页面不该自动探测：%v（到达主机 %d 次）", st, ss.count(sdkKindStatus))
	}
	if next, _ := st["next"].(string); !strings.Contains(next, "核对") {
		t.Fatalf("没有结果时要告诉人去点「核对」：%v", st)
	}

	// 人点了「刷新」：照常探测。
	if st := sdkStatusOf(t, f.sdkGet("?refresh=1")); st["state"] != SDKStateNoBridge || ss.count(sdkKindStatus) != 1 {
		t.Fatalf("手动刷新应照常探测：%v（到达主机 %d 次）", st, ss.count(sdkKindStatus))
	}
	// 缓存过期后再打开页面：仍不自动探测，给（旧的）缓存。
	f.env.clock.Advance(sdkStatusTTL + time.Second)
	if st := sdkStatusOf(t, f.sdkGet("")); st["state"] != SDKStateNoBridge || ss.count(sdkKindStatus) != 1 {
		t.Fatalf("关了自动检测，缓存过期也不该自动探测：%v（到达主机 %d 次）", st, ss.count(sdkKindStatus))
	}

	// 恢复：缓存过期的主机打开页面又会自动探测，后台到期的主机也会被核对。
	// （假时钟已拨过好几分钟，开头那枚解锁令牌早不够新了，重新解锁一次。）
	if r := f.env.call("PUT", sdkSettingsPath, map[string]any{"detect": "auto"}, f.env.admin()...); r.Status != 200 {
		t.Fatalf("恢复自动检测：%d %s", r.Status, r.Raw)
	}
	f.sdkGet("")
	if n := ss.count(sdkKindStatus); n != 2 {
		t.Fatalf("恢复后打开页面应自动探测过期的缓存：到达主机 %d 次", n)
	}
	if n := f.scanAfter(sdkAutoDetectAge); n != 1 {
		t.Fatalf("恢复后到期的主机应被后台核对：%d", n)
	}
	eventually(t, 5*time.Second, "后台核对到达主机", func() bool { return ss.count(sdkKindStatus) == 3 })
}

// 读不到设置（这里用已取消的上下文模拟读库出错）时当作「关了」：人说过关的事，数据库偶尔出错不能当作没关；
// 从没存过设置不算出错，读到的是默认值（开）。
func TestSDKDetectOffTreatsUnreadableSettingsAsOff(t *testing.T) {
	f := newExecFixture(t)
	sdk := f.env.hub.sdk
	if sdk.detectOff(context.Background()) {
		t.Fatal("从没存过设置：自动检测默认是开的")
	}
	if r := f.sdkSettingsPut(map[string]any{"detect": "off"}); r.Status != 200 {
		t.Fatalf("关闭自动检测：%d %s", r.Status, r.Raw)
	}
	if !sdk.detectOff(context.Background()) {
		t.Fatal("设置里关了，应读到「关」")
	}
	if r := f.env.call("PUT", sdkSettingsPath, map[string]any{"detect": "auto"}, f.env.admin()...); r.Status != 200 {
		t.Fatalf("恢复自动检测：%d %s", r.Status, r.Raw)
	}
	if sdk.detectOff(context.Background()) {
		t.Fatal("恢复后应读到「开」")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !sdk.detectOff(ctx) {
		t.Fatal("读不到设置时应当作「关了」（这一轮不探测）")
	}
	if n := sdk.autoDetect(ctx, f.env.hub.now()); n != 0 {
		t.Fatalf("读不到设置时扫描不该探测：%d", n)
	}
}

// ---------- 哪些主机不探测 ----------

func TestSDKAutoDetectSkipsHostsThatCannotOrShouldNotBeProbed(t *testing.T) {
	type tc struct {
		name string
		// noSDKPreset：夹具不预先保存 SDK 预设（block 之后再决定）。
		noSDKPreset bool
		block       func(t *testing.T, f *execFixture)
		unblock     func(t *testing.T, f *execFixture) // nil = 没法恢复（只验证被跳过）
	}
	pause := func(path string) func(t *testing.T, f *execFixture) {
		return func(t *testing.T, f *execFixture) {
			t.Helper()
			if r := f.env.call("POST", path, map[string]any{"scope": "all"}, f.adm...); r.Status != 200 {
				t.Fatalf("%s：%d %s", path, r.Status, r.Raw)
			}
		}
	}
	withModel := func(body map[string]any) func(t *testing.T, f *execFixture) {
		return func(t *testing.T, f *execFixture) { t.Helper(); f.setModel(t, body) }
	}
	cases := []tc{
		{name: "没有任何预设", noSDKPreset: true, block: func(*testing.T, *execFixture) {},
			unblock: func(t *testing.T, f *execFixture) {
				f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())
			}},
		{name: "只有 CLI 预设", noSDKPreset: true,
			block: func(t *testing.T, f *execFixture) {
				f.saveLauncherAt(t, "pcli", "CLI 预设", f.a.code, "/work/app", map[string]any{"workflow_id": "wf-sdk", "bin": "/opt/agent"})
			},
			unblock: func(t *testing.T, f *execFixture) {
				f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())
			}},
		{name: "没开模型访问", block: withModel(map[string]any{"allow_model": false}), unblock: withModel(map[string]any{"allow_model": true})},
		{name: "只读", block: withModel(map[string]any{"exec_mode": "readonly"}), unblock: withModel(map[string]any{"exec_mode": "auto"})},
		{name: "需批准（每次探测都要人去批准）", block: withModel(map[string]any{"exec_mode": "approve"}), unblock: withModel(map[string]any{"exec_mode": "auto"})},
		{name: "全局暂停", block: pause("/api/v1/terminal/exec/pause"), unblock: pause("/api/v1/terminal/exec/resume")},
		{name: "执行总闸关闭", block: func(t *testing.T, f *execFixture) { f.env.creds.set("", "", nil) }},
		{name: "主机离线", block: func(t *testing.T, f *execFixture) {
			f.a.close()
			eventually(t, 3*time.Second, "主机离线", func() bool { return f.env.hub.onlineAgent(f.a.code) == nil })
		}},
		{name: "主机已停用", block: func(t *testing.T, f *execFixture) {
			if r := f.env.call("POST", "/api/v1/terminal/hosts/"+f.a.code+"/disable", nil, f.adm...); r.Status != 200 {
				t.Fatalf("停用：%d %s", r.Status, r.Raw)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newExecFixture(t, withFakeClock())
			ss := f.attachSDKSim(t)
			if !c.noSDKPreset {
				f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())
			}
			c.block(t, f)

			f.scanAfter(0)
			if n := f.scanAfter(sdkAutoScanEvery); n != 0 {
				t.Fatalf("不该探测：新开 %d 次", n)
			}
			if f.sim.runCount() != 0 || ss.count(sdkKindStatus) != 0 || len(sdkRunsOf(t, f)) != 0 {
				t.Fatalf("不该提交任何运行：到达主机 %d 次，运行记录 %d 条", f.sim.runCount(), len(sdkRunsOf(t, f)))
			}
			if c.unblock == nil {
				return
			}
			// 对照：条件解除后，同一台主机下一次扫描就会被探测——证明上面确实是这个条件挡住的。
			c.unblock(t, f)
			if n := f.scanAfter(sdkAutoScanEvery); n != 1 {
				t.Fatalf("条件解除后应被探测：新开 %d 次", n)
			}
			eventually(t, 5*time.Second, "探测到达主机", func() bool { return ss.count(sdkKindStatus) == 1 })
		})
	}
}

// Windows 主机暂不支持 Hub 一键管理：就算上面有 SDK 预设，后台也不去探测它；能探测的那台照常被核对。
func TestSDKAutoDetectSkipsUnsupportedHostsButStillProbesTheOthers(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	win, wsim := f.addWindowsHost(t, "powershell")
	f.saveLauncherAt(t, "psdk-w", "Windows 上的 SDK 预设", win.code, `C:\work`, sdkPresetRun())
	f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())

	f.scanAfter(0)
	if n := f.scanAfter(sdkAutoScanEvery); n != 1 {
		t.Fatalf("只有支持的那台该被探测：新开 %d 次", n)
	}
	eventually(t, 5*time.Second, "支持的主机被核对", func() bool { return ss.count(sdkKindStatus) == 1 })
	if wsim.runCount() != 0 {
		t.Fatalf("Windows 主机上不该执行任何命令：%d 次", wsim.runCount())
	}
}

// ---------- 进行中的任务 ----------

// 主机上有操作在进行（这里是安装被拖住）：就算还没有核对结果，也不在它旁边另开探测。
func TestSDKAutoDetectLeavesAHostAloneWhileAnOperationIsRunning(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())
	sdk := f.env.hub.sdk
	f.scanAfter(0)

	release := make(chan struct{})
	ss.set(func() {
		ss.install = sdkInstallOut(t)
		ss.holds[sdkOpInstall] = []chan struct{}{release}
	})
	j, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpInstall, sdkOpParams{Version: "1.5.5", Source: "github"}, testUser, "10.0.0.9")
	if serr != nil {
		t.Fatal(serr)
	}
	eventually(t, 5*time.Second, "安装命令到达主机", func() bool { return ss.count(sdkOpInstall) == 1 })
	if n := f.scanAfter(sdkAutoScanEvery); n != 0 {
		t.Fatalf("安装进行中不该探测：新开 %d 次", n)
	}
	if n := ss.count(sdkKindStatus); n != 0 {
		t.Fatalf("安装进行中不该有探测到达主机：%d 次", n)
	}
	close(release)
	<-j.done
}

// 上一次探测还没回来：不再开新的（也不把「加入已有探测」算成新开）。
func TestSDKAutoDetectDoesNotStartASecondProbeWhileOneIsInFlight(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())
	release := make(chan struct{})
	ss.set(func() { ss.holds[sdkKindStatus] = []chan struct{}{release} })

	f.scanAfter(0)
	if n := f.scanAfter(sdkAutoScanEvery); n != 1 {
		t.Fatalf("首次扫描应探测：%d", n)
	}
	eventually(t, 5*time.Second, "探测到达主机（被拖住）", func() bool { return ss.count(sdkKindStatus) == 1 })
	if n := f.scanAfter(sdkAutoScanEvery); n != 0 {
		t.Fatalf("上一次探测还没回来，不该再开：新开 %d 次", n)
	}
	close(release)
	f.waitCachedState(t, f.a.code, SDKStateNoBridge)
	if n := ss.count(sdkKindStatus); n != 1 {
		t.Fatalf("到达主机 %d 次", n)
	}
}

// ---------- 分批 ----------

// 一次扫描最多新开 autoMax 次探测，剩下的留给下一次扫描；每台主机最终各被核对一次。
func TestSDKAutoDetectProbesAtMostAFewHostsPerScan(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss1 := f.attachSDKSim(t)
	b, ss2 := f.addSDKHost(t, "second box")
	f.saveLauncherAt(t, "psdk-a", "SDK A", f.a.code, "/work/app", sdkPresetRun())
	f.saveLauncherAt(t, "psdk-b", "SDK B", b.code, "/work/app", sdkPresetRun())
	f.env.hub.sdk.autoMax = 1

	f.scanAfter(0)
	if n := f.scanAfter(sdkAutoScanEvery); n != 1 {
		t.Fatalf("每次扫描最多 1 次：第一次新开 %d 次", n)
	}
	eventually(t, 5*time.Second, "第一台被探测", func() bool { return ss1.count(sdkKindStatus)+ss2.count(sdkKindStatus) == 1 })
	// 另一台还没核对，但扫描的节奏照旧：上一次扫描之后不满 10 分钟不扫，满了才扫。
	if n := f.scanAfter(sdkAutoScanEvery - time.Second); n != 0 {
		t.Fatalf("上一次扫描后不满 10 分钟不该再扫：新开 %d 次", n)
	}
	if n := f.scanAfter(time.Second); n != 1 {
		t.Fatalf("第二次扫描应轮到另一台：新开 %d 次", n)
	}
	eventually(t, 5*time.Second, "两台各被探测一次", func() bool { return ss1.count(sdkKindStatus) == 1 && ss2.count(sdkKindStatus) == 1 })
	if n := f.scanAfter(sdkAutoScanEvery); n != 0 {
		t.Fatalf("两台都核对过了，第三次扫描不该再探测：%d", n)
	}
}

// 默认的批量足够大：几台主机在同一次扫描里一起被核对。
func TestSDKAutoDetectProbesAllDueHostsInOneScanByDefault(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss1 := f.attachSDKSim(t)
	b, ss2 := f.addSDKHost(t, "second box")
	f.saveLauncherAt(t, "psdk-a", "SDK A", f.a.code, "/work/app", sdkPresetRun())
	f.saveLauncherAt(t, "psdk-b", "SDK B", b.code, "/work/app", sdkPresetRun())

	f.scanAfter(0)
	if n := f.scanAfter(sdkAutoScanEvery); n != 2 {
		t.Fatalf("默认一次扫描应把两台一起探测：新开 %d 次", n)
	}
	eventually(t, 5*time.Second, "两台各被探测一次", func() bool { return ss1.count(sdkKindStatus) == 1 && ss2.count(sdkKindStatus) == 1 })
}

// 手册与界面写的是「每 10 分钟看一遍、每台主机每天核对一次、一次最多 8 台」：改常量要同时改文档与界面文案。
func TestSDKAutoDetectConstantsMatchTheDocumentedBehaviour(t *testing.T) {
	if sdkAutoScanEvery != 10*time.Minute || sdkAutoDetectAge != 24*time.Hour || sdkAutoMaxPerScan != 8 {
		t.Fatalf("扫描间隔 %v、核对间隔 %v、每次上限 %d（文档写的是 10 分钟 / 24 小时 / 8 台）", sdkAutoScanEvery, sdkAutoDetectAge, sdkAutoMaxPerScan)
	}
}

// autoDue 的判断逐种情况：没有记录、没有结果、结果被清掉、新旧（含刚好一天的边界）、操作 / 探测在进行或已结束。
func TestSDKAutoDueDecisions(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	sdk := f.env.hub.sdk
	now := f.env.hub.now()
	running := func() *sdkJob { return sdk.newJob(sdkKindStatus, "m", "") }
	finished := func() *sdkJob {
		j := sdk.newJob(sdkKindStatus, "m", "")
		j.close()
		return j
	}
	status := &SDKStatusView{State: SDKStateNoBridge}
	cases := []struct {
		name string
		set  func(hs *sdkHost) // nil = 没有这台主机的记录
		want bool
	}{
		{"从没接触过这台主机", nil, true},
		{"有记录但没有结果", func(*sdkHost) {}, true},
		{"结果被清掉了（装完桥之后），时间戳还新", func(hs *sdkHost) { hs.status, hs.statusAt = nil, now }, true},
		{"结果刚出", func(hs *sdkHost) { hs.status, hs.statusAt = status, now }, false},
		{"结果差 1 秒满一天", func(hs *sdkHost) { hs.status, hs.statusAt = status, now.Add(-sdkAutoDetectAge+time.Second) }, false},
		{"结果刚好满一天", func(hs *sdkHost) { hs.status, hs.statusAt = status, now.Add(-sdkAutoDetectAge) }, true},
		{"结果很旧", func(hs *sdkHost) { hs.status, hs.statusAt = status, now.Add(-72*time.Hour) }, true},
		{"操作在进行（还没有结果）", func(hs *sdkHost) { hs.job = running() }, false},
		{"操作结束了", func(hs *sdkHost) { hs.job = finished() }, true},
		{"探测在进行（还没有结果）", func(hs *sdkHost) { hs.probe = running() }, false},
		{"探测结束了", func(hs *sdkHost) { hs.probe = finished() }, true},
		{"操作在进行，结果又很旧", func(hs *sdkHost) { hs.status, hs.statusAt, hs.job = status, now.Add(-72*time.Hour), running() }, false},
		{"探测在进行，结果又很旧", func(hs *sdkHost) { hs.status, hs.statusAt, hs.probe = status, now.Add(-72*time.Hour), running() }, false},
	}
	for i, c := range cases {
		machine := "m-" + strconv.Itoa(i)
		if c.set != nil {
			sdk.mu.Lock()
			c.set(sdk.hostLocked(machine))
			sdk.mu.Unlock()
		}
		if got := sdk.autoDue(machine, now); got != c.want {
			t.Errorf("%s：autoDue = %v，期望 %v", c.name, got, c.want)
		}
	}
}

// ---------- 接入维护循环 ----------

// 维护循环（真实的 1 秒定时器）每次都会调自动检测的入口：先定时，假时钟拨过 10 分钟后去探测；
// 测试专用的开关关着时入口什么都不做（连定时都不定）。
func TestSDKAutoDetectIsDrivenByTheHubMaintenanceLoop(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	f.saveLauncherAt(t, "psdk-a", "SDK 预设", f.a.code, "/work/app", sdkPresetRun())
	sdk := f.env.hub.sdk

	sdk.autoTick(f.env.hub.now())
	if sdk.autoScanAt.Load() != 0 {
		t.Fatal("开关关着时入口不该做任何事（连定时都不定）")
	}

	sdk.autoOff.Store(false)
	eventually(t, 5*time.Second, "维护循环调了自动检测并定好时", func() bool { return sdk.autoScanAt.Load() != 0 })
	f.env.clock.Advance(sdkAutoScanEvery)
	eventually(t, 5*time.Second, "到点后维护循环探测了这台主机", func() bool { return ss.count(sdkKindStatus) == 1 })
	f.waitCachedState(t, f.a.code, SDKStateNoBridge)
}

// 生产里的开关恒为打开（autoOff 的零值）：新建的管理者不会替测试之外的任何人关掉自动检测。
func TestSDKAutoDetectIsOnByDefault(t *testing.T) {
	if m := newSDKManager(nil); m.autoOff.Load() || m.autoMax != 0 || m.autoScanAt.Load() != 0 {
		t.Fatalf("新建管理者的自动检测状态应是「开、默认批量、未定时」：off=%v max=%d at=%d", m.autoOff.Load(), m.autoMax, m.autoScanAt.Load())
	}
}
