package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// CLI 预设的「记录资源占用」（#407）在 Hub 这一侧：run 帧什么时候带 stats_sec、读取接口、运行页里的资源数据。
// 采样本身在主机守护进程里（internal/agent/holder/runs_stats.go），曲线的聚合与落库复用 SDK 预设的那一套（run_curve.go）。

// 只有「CLI 命令 + 要记录 + 这次运行会被监视」三个条件同时成立才带采样间隔：缺任何一个，run 帧里都不出现 stats_sec。
func TestStatsSecondsForNeedsToggleCLICommandAndAWatchedRun(t *testing.T) {
	watched := runWatchTarget{Machine: "m", WorkflowID: "wf", Conversation: "chat-1"}
	for _, tc := range []struct {
		name   string
		in     headlessSubmit
		target runWatchTarget
		want   int
	}{
		{"开关开、CLI、被监视", headlessSubmit{ResourceStats: true}, watched, resourceStatsSeconds},
		{"开关没开", headlessSubmit{}, watched, 0},
		{"SDK 命令（采样归垫片）", headlessSubmit{ResourceStats: true}, runWatchTarget{Machine: "m", WorkflowID: "wf", Conversation: "chat-1", SDK: true}, 0},
		{"没有工作流编号：不监视", headlessSubmit{ResourceStats: true}, runWatchTarget{Machine: "m", Conversation: "chat-1"}, 0},
		{"没有对话、也不新开、也不看最近会话：不监视", headlessSubmit{ResourceStats: true}, runWatchTarget{Machine: "m", WorkflowID: "wf"}, 0},
		{"新开对话会被监视（要学对话编号）", headlessSubmit{ResourceStats: true}, runWatchTarget{Machine: "m", WorkflowID: "wf", Learn: true}, resourceStatsSeconds},
		{"最近会话会被监视（看一眼它接上了谁）", headlessSubmit{ResourceStats: true}, runWatchTarget{Machine: "m", WorkflowID: "wf", Peek: true}, resourceStatsSeconds},
	} {
		if got := statsSecondsFor(tc.in, tc.target); got != tc.want {
			t.Errorf("%s：statsSecondsFor = %d，想要 %d", tc.name, got, tc.want)
		}
	}
	if resourceStatsSeconds != 5 {
		t.Errorf("采样间隔要与 SDK 垫片的默认间隔（5 秒）一致，两边的曲线分辨率才相同：%d", resourceStatsSeconds)
	}
}

// watchable 是 start 的闸门，也是 statsSecondsFor 判断「有没有人读输出」的依据：两处必须是同一个判断。
func TestRunWatchTargetWatchableMatchesTheStartGate(t *testing.T) {
	for _, tc := range []struct {
		name string
		t    runWatchTarget
		want bool
	}{
		{"续聊指定对话", runWatchTarget{Machine: "m", WorkflowID: "w", Conversation: "c"}, true},
		{"新开对话", runWatchTarget{Machine: "m", WorkflowID: "w", Learn: true}, true},
		{"最近会话", runWatchTarget{Machine: "m", WorkflowID: "w", Peek: true}, true},
		{"没有主机", runWatchTarget{WorkflowID: "w", Conversation: "c"}, false},
		{"没有工作流", runWatchTarget{Machine: "m", Conversation: "c"}, false},
		{"三种对话来源都没有", runWatchTarget{Machine: "m", WorkflowID: "w"}, false},
	} {
		if got := tc.t.watchable(); got != tc.want {
			t.Errorf("%s：watchable() = %v，想要 %v", tc.name, got, tc.want)
		}
	}
	// start 对不可监视的目标什么都不做（没有协程、没有记录）。
	f := newExecFixture(t)
	f.svc.watch.start(runWatchTarget{RunID: "run-unwatchable", Machine: f.a.code, WorkflowID: "w"})
	if f.svc.watch.watching("run-unwatchable") {
		t.Fatal("不可监视的目标不该开始监视")
	}
}

// 整条链路：预设里勾了「记录资源占用」，run 帧带 stats_sec；没勾、SDK 引擎的都不带；命令一个字节都不变（开关只影响主机守护进程）。
func TestCLIPresetRunCarriesStatsSecOnlyWhenTheToggleIsOn(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF})
	f.completeWith("")
	f.saveLauncher(t, "stats", "记录资源", map[string]any{"workflow_id": launcherWF, "resource_stats": true})
	// SDK 预设带着 resource_stats 保存：规整时被清掉，run 帧里的 stats_sec 仍是 0（垫片自己采样）。
	f.saveLauncher(t, "sdk", "SDK", map[string]any{"workflow_id": launcherWF, "engine": "sdk", "conversation_id": "agent-1", "resource_stats": true})

	runOnce := func(id string, n int) termprotoRunView {
		t.Helper()
		plan, err := f.runLauncher(id)
		if err != nil {
			t.Fatalf("运行预设 %s：%v", id, err)
		}
		eventually(t, 2*time.Second, "假主机收到运行", func() bool { return f.sim.runCount() == n })
		run := f.sim.lastRun()
		f.waitRunFinal(t, plan.RunID)
		return termprotoRunView{Cmd: run.Cmd, StatsSec: run.StatsSec, SDK: isSDKCommand(run.Cmd)}
	}
	off := runOnce(id, 1)
	on := runOnce("stats", 2)
	sdk := runOnce("sdk", 3)

	if off.SDK || on.SDK || !sdk.SDK {
		t.Fatalf("夹具提交的命令引擎不对：off=%v on=%v sdk=%v", off.SDK, on.SDK, sdk.SDK)
	}
	if off.StatsSec != 0 {
		t.Errorf("没勾开关的 CLI 预设不该带 stats_sec：%d", off.StatsSec)
	}
	if on.StatsSec != resourceStatsSeconds {
		t.Errorf("勾了开关的 CLI 预设应带 stats_sec=%d，得到 %d", resourceStatsSeconds, on.StatsSec)
	}
	if sdk.StatsSec != 0 {
		t.Errorf("SDK 预设的 run 帧不该带 stats_sec（垫片自己采样）：%d", sdk.StatsSec)
	}
	if on.Cmd != off.Cmd {
		t.Errorf("开关不该改变命令（只有主机守护进程知道要采样）：\n on  %s\n off %s", on.Cmd, off.Cmd)
	}
}

// 没人读输出的运行不采样：直接提交（不经预设）时，没有工作流 / 对话的 CLI 运行即使要求记录也不带 stats_sec。
func TestSubmitHeadlessSkipsStatsWhenNobodyReadsTheOutput(t *testing.T) {
	f := newExecFixture(t)
	f.completeWith("")
	cmd, err := headlessCmd{Bin: "agent", ChatID: "chat-x", Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "go"}.build()
	if err != nil {
		t.Fatal(err)
	}
	submit := func(in headlessSubmit, n int) int {
		t.Helper()
		in.Caller, in.UserAgent, in.Machine, in.Cwd, in.Command, in.Description = launcherRunCaller, "test", f.a.code, "/work/app", cmd, "stats gating test"
		res, err := f.svc.submitHeadless(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, 2*time.Second, "假主机收到运行", func() bool { return f.sim.runCount() == n })
		got := f.sim.lastRun().StatsSec
		f.waitRunFinal(t, res.RunID)
		return got
	}
	if got := submit(headlessSubmit{ResourceStats: true, Workflow: "wf-nobody"}, 1); got != 0 {
		t.Errorf("有工作流但没有对话来源：不监视，不该采样：%d", got)
	}
	if got := submit(headlessSubmit{ResourceStats: true, Conversation: "chat-x"}, 2); got != 0 {
		t.Errorf("有对话但没有工作流：不监视，不该采样：%d", got)
	}
	if got := submit(headlessSubmit{ResourceStats: true, Workflow: "wf-nobody", Conversation: "chat-x"}, 3); got != resourceStatsSeconds {
		t.Errorf("有工作流也有对话：会被监视，应采样：%d", got)
	}
	if got := submit(headlessSubmit{Workflow: "wf-nobody", Conversation: "chat-x"}, 4); got != 0 {
		t.Errorf("没要求记录：不该采样：%d", got)
	}
}

// termprotoRunView 是测试里从 run 帧摘出来的几个字段。
type termprotoRunView struct {
	Cmd      string
	StatsSec int
	SDK      bool
}

// 读取接口：开了「记录资源占用」的 CLI 预设返回曲线（engine=cli，没有内存上限）；没开的 CLI 预设仍是空曲线；保存时 SDK 预设的这个开关被清掉。
func TestLauncherCurveRESTServesCLIPresetsThatRecordResources(t *testing.T) {
	f := newExecFixture(t)
	saved := f.saveLauncher(t, "cli-on", "CLI 记录资源", map[string]any{"workflow_id": launcherWF, "resource_stats": true})
	f.saveLauncher(t, "cli-off", "CLI 不记录", map[string]any{"workflow_id": launcherWF})
	sdkSaved := f.saveLauncher(t, "sdk-1", "SDK", map[string]any{"workflow_id": launcherWF, "engine": "sdk", "resource_stats": true, "sdk": map[string]any{"rss_limit_mb": 2048}})

	// 保存的回包是整份偏好（prefs.launchers 里是全部预设）：按编号找到这条预设的 run。
	runOf := func(res apiResult, id string) map[string]any {
		t.Helper()
		prefs, _ := res.Body["prefs"].(map[string]any)
		list, _ := prefs["launchers"].([]any)
		for _, it := range list {
			if l, _ := it.(map[string]any); l != nil && l["id"] == id {
				if m, _ := l["run"].(map[string]any); m != nil {
					return m
				}
			}
		}
		t.Fatalf("保存的回包里没有预设 %s 的 run：%s", id, res.Raw)
		return nil
	}
	if runOf(saved, "cli-on")["resource_stats"] != true {
		t.Fatalf("CLI 预设应保存并回显 resource_stats：%s", saved.Raw)
	}
	if _, has := runOf(sdkSaved, "sdk-1")["resource_stats"]; has {
		t.Fatalf("SDK 预设保存时应清掉 resource_stats：%s", sdkSaved.Raw)
	}

	ctx := context.Background()
	nowMin := time.Now().Unix() / 60
	for _, id := range []string{"cli-on", "cli-off", "sdk-1"} {
		if _, err := f.env.store.UpsertSDKCurveBuckets(ctx, minuteRows(id, "run-1", nowMin-30, nowMin, 600)); err != nil {
			t.Fatal(err)
		}
	}
	on := f.curveGET("/api/v1/terminal/launchers/cli-on/curve?view=3h")
	pts, _ := on.Body["points"].([]any)
	if on.Status != 200 || on.Body["engine"] != "cli" || on.Body["limit_mb"] != float64(0) || len(pts) != 31 {
		t.Fatalf("开了记录的 CLI 预设应返回 engine=cli、没有上限、31 个分钟点：%d %s", on.Status, on.Raw)
	}
	off := f.curveGET("/api/v1/terminal/launchers/cli-off/curve?view=3h")
	if offPts, _ := off.Body["points"].([]any); off.Status != 200 || off.Body["engine"] != nil || len(offPts) != 0 {
		t.Fatalf("没开记录的 CLI 预设仍应是空曲线（即使库里有它的桶）：%d %s", off.Status, off.Raw)
	}
	sdk := f.curveGET("/api/v1/terminal/launchers/sdk-1/curve?view=3h")
	if sdk.Status != 200 || sdk.Body["engine"] != "sdk" || sdk.Body["limit_mb"] != float64(2048) {
		t.Fatalf("SDK 预设的曲线不变（引擎与上限）：%d %s", sdk.Status, sdk.Raw)
	}
}

// store_mb 从解析器一路流到运行页的资源视图；没带的行不会有这个字段（接口形状对 SDK 运行一个字节都不变）。
func TestRMStatsStoreMBFlowsFromParserToViews(t *testing.T) {
	const withStore = `{"type":"system","subtype":"rm_stats","session_id":"other-conv","t":1700000000123,"rss_mb":321,"procs":4,"cpu_pct":12.5,"peak_mb":400,"store_mb":37}`
	var p streamParser
	if sigs := p.Feed([]byte(withStore + "\n")); len(sigs) != 0 {
		t.Fatalf("带 store_mb 的资源行也不产生状态信号（不会改写已学到的对话编号）：%+v", sigs)
	}
	st := p.takeStats()
	if st == nil || st.StoreMB != 37 || st.RSSMB != 321 {
		t.Fatalf("store_mb 解析不对：%+v", st)
	}
	if v := st.view(true, time.Unix(1700000500, 0)); v.StoreMB != 37 || !v.Live {
		t.Fatalf("实时视图应带 store_mb：%+v", v)
	}
	if v := extractRunSDK(withStore + "\n"); v == nil || v.StoreMB != 37 || v.RSSMB != 321 || v.PeakMB != 400 {
		t.Fatalf("终局提取应带 store_mb：%+v", v)
	}

	// 没带 store_mb 的行（SDK 垫片、还没量到的最初几行）：视图里是 0，JSON 里没有这个字段。
	v := extractRunSDK(lnStats1 + "\n")
	if v == nil || v.StoreMB != 0 {
		t.Fatalf("没带 store_mb 的行：%+v", v)
	}
	if b, _ := json.Marshal(v); strings.Contains(string(b), "store_mb") {
		t.Fatalf("StoreMB 为 0 时不该出现在 JSON 里：%s", b)
	}
	b, _ := json.Marshal(RunSDKView{RSSMB: 1, StoreMB: 5})
	if !strings.Contains(string(b), `"store_mb":5`) {
		t.Fatalf("StoreMB 应以 store_mb 输出：%s", b)
	}

	// 类型不对的 store_mb：整行当没看见（与别的数字字段同一个规矩）。
	var q streamParser
	q.Feed([]byte(`{"type":"system","subtype":"rm_stats","rss_mb":5,"store_mb":"big"}` + "\n"))
	if q.takeStats() != nil {
		t.Fatal("store_mb 类型不对的行不该产生资源数据")
	}
}

// 运行页的资源数据只看输出、不看引擎：CLI 运行的输出里有守护进程写的资源行，现状里就带资源与存储大小；引擎标记仍只看命令。
func TestRunViewShowsResourcesForCLIRunsThatCarryStats(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "resource_stats": true})
	f.completeWith(cliStatsRunOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	rv := f.env.hub.guardian.runViewOf(context.Background(), *f.waitRunFinal(t, plan.RunID), time.Now())
	if rv.Engine != "" {
		t.Fatalf("CLI 运行的引擎标记仍是空：%+v", rv)
	}
	if rv.SDK == nil || rv.SDK.RSSMB != 350 || rv.SDK.Procs != 5 || rv.SDK.PeakMB != 420 || rv.SDK.StoreMB != 37 || rv.SDK.Live {
		t.Fatalf("CLI 运行的现状应带最后一条资源行（含 store_mb）：%+v", rv.SDK)
	}

	// 没有资源行的 CLI 运行（没开开关、旧主机）：现状里没有资源数据。
	plain, pid := launcherFixture(t, map[string]any{"workflow_id": launcherWF})
	plain.completeWith(launcherResultOut)
	plainPlan, err := plain.runLauncher(pid)
	if err != nil {
		t.Fatal(err)
	}
	prv := plain.env.hub.guardian.runViewOf(context.Background(), *plain.waitRunFinal(t, plainPlan.RunID), time.Now())
	if prv.SDK != nil {
		t.Fatalf("没有资源行就没有资源数据：%+v", prv.SDK)
	}
}

// 守护进程写进 CLI 输出的资源行：init 之后、result 之前，带运行起点的对话存储大小。
const cliStatsRunOut = `{"type":"system","subtype":"init","session_id":"chat-9"}` + "\n" +
	`{"type":"system","subtype":"rm_stats","session_id":"chat-9","t":1700000000123,"rss_mb":321,"procs":4,"cpu_pct":12.5,"peak_mb":400,"store_mb":37}` + "\n" +
	`{"type":"system","subtype":"rm_stats","session_id":"chat-9","t":1700000005123,"rss_mb":350,"procs":5,"cpu_pct":3,"peak_mb":420,"store_mb":37}` + "\n" +
	`{"type":"result","subtype":"success","is_error":false,"result":"做完了","session_id":"chat-9"}` + "\n"

// 运行结束时守护进程补写的收尾行（#407）：result 之后恰好一行 system/rm_stats。Hub 只留输出末尾 2 KiB 的预览，周期性的资源行
// 常常被长输出挤出去，结束后的「资源（最后一次）」就靠这一行；它排在 result 之后，既不能把回复挤掉，也不能被当成「最后一条回复」。
const cliClosingStatsRunOut = `{"type":"system","subtype":"init","session_id":"chat-9"}` + "\n" +
	`{"type":"system","subtype":"rm_stats","session_id":"chat-9","t":1700000000123,"rss_mb":321,"procs":4,"cpu_pct":12.5,"peak_mb":400,"store_mb":37}` + "\n" +
	`{"type":"result","subtype":"success","is_error":false,"result":"做完了","session_id":"chat-9"}` + "\n" +
	`{"type":"system","subtype":"rm_stats","session_id":"chat-9","t":1700000009123,"rss_mb":512,"procs":3,"cpu_pct":0.5,"peak_mb":530,"store_mb":37}` + "\n"

func TestRunViewTakesTheClosingStatsRowAfterResult(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "resource_stats": true})
	f.completeWith(cliClosingStatsRunOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	rv := f.env.hub.guardian.runViewOf(context.Background(), *f.waitRunFinal(t, plan.RunID), time.Now())
	if rv.Reply != "做完了" {
		t.Fatalf("result 之后的资源行不是回复，回复仍应取 result 事件：%q", rv.Reply)
	}
	if rv.SDK == nil || rv.SDK.RSSMB != 512 || rv.SDK.Procs != 3 || rv.SDK.PeakMB != 530 || rv.SDK.StoreMB != 37 || rv.SDK.Live {
		t.Fatalf("现状应带 result 之后那条收尾行（最后一次的数字，而不是开头那条）：%+v", rv.SDK)
	}
}

// 没有执行服务的 Hub 上，运行中的 CLI 记录也能整理成现状：没有实时数据，也不 panic。
//
// 用一个零值 Hub（exec 本来就是 nil），不去改带着 Agent 连接的夹具 Hub：旧写法是把夹具 Hub 的 exec 置空、
// 清理里再还原，而 Agent 连接收尾时会读 hub.exec，两者之间没有同步，-race 在负载下会报数据竞争
// （同一个包里并行的其它用例也会被连带标成失败）。
func TestRunViewOfActiveCLIRunWithoutExecService(t *testing.T) {
	g := &guardService{h: &Hub{}}

	cmd, err := headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "hi"}.build()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rec := model.TerminalRun{RunID: "r-live-cli", State: model.RunRunning, Command: cmd, CreatedAt: now, StartedAt: &now}
	rv := g.runViewOf(context.Background(), rec, now)
	if !rv.Active || rv.Engine != "" || rv.SDK != nil {
		t.Fatalf("没有执行服务时 CLI 运行应没有引擎标记与资源数据：%+v", rv)
	}
}

// 主机日志出现缺口时的那条日志（curveGap）只给「有曲线可言」的运行：SDK 运行，或已经读到过资源样本的运行。
// #407 之后所有预设发起的运行都建聚合器，没有资源行的 CLI 运行（没开开关 / 旧主机）不该为一段并不存在的曲线刷日志；
// 这样的运行没记就不打「已记过」的标记——之后读到样本再出缺口，仍然要记一次。
func TestCurveGapLogsOnlyForRunsThatHaveACurve(t *testing.T) {
	f := newExecFixture(t, withLogCapture())
	gapLogged := func(rw *runWatch) bool {
		f.env.logs.Reset()
		f.svc.watch.curveGap(rw)
		return strings.Contains(f.env.logs.String(), "资源曲线在这一段是空白")
	}

	quiet := &runWatch{t: runWatchTarget{RunID: "r-quiet", Launcher: "p"}, curve: newCurveAgg("p", "r-quiet")}
	if gapLogged(quiet) || quiet.curveGapLogged {
		t.Fatal("没有资源行的 CLI 运行不该记缺口日志，也不该打「已记过」的标记")
	}
	quiet.curve.add([]rmStats{rmStatsAt(time.Now().UnixMilli()-5000, 300, 2, 1)}, time.Now())
	if !gapLogged(quiet) {
		t.Fatal("读到过资源样本之后，同一次运行再出缺口应记一条日志")
	}
	if gapLogged(quiet) {
		t.Fatal("每次运行只记一次，免得长运行刷屏")
	}

	sdk := &runWatch{t: runWatchTarget{RunID: "r-sdk", Launcher: "p", SDK: true}, curve: newCurveAgg("p", "r-sdk")}
	if !gapLogged(sdk) {
		t.Fatal("SDK 运行（垫片一定会采样）出缺口应记日志，即使还没读到样本")
	}
	if gapLogged(&runWatch{t: runWatchTarget{RunID: "r-plain", SDK: true}}) {
		t.Fatal("没有聚合器（不是预设发起的运行）不记曲线缺口")
	}
}

// 运行中的 CLI 预设运行：运行页的现状读监视实时读到的最新一条资源数据（含运行起点的对话存储大小），与 SDK 运行走同一条路径。
func TestRunViewShowsLiveResourcesForActiveCLIRun(t *testing.T) {
	f := watchFixture(t)
	out, runID := f.submitWatchedEngineThread(t, launcherThreadPrefix+"p-cli-live", false)
	out.add(jsonLine("system", "init"),
		fmt.Sprintf(`{"type":"system","subtype":"rm_stats","session_id":"s","t":%d,"rss_mb":321,"procs":2,"cpu_pct":1,"peak_mb":330,"store_mb":12}`, time.Now().UnixMilli()))

	var live *RunSDKView
	var active bool
	var engine string
	eventually(t, 3*time.Second, "运行页的现状里有实时资源", func() bool {
		rv := f.env.hub.guardian.runViewOf(context.Background(), *f.dbRun(t, runID), time.Now())
		live, active, engine = rv.SDK, rv.Active, rv.Engine
		return live != nil
	})
	if !active || engine != "" || live.RSSMB != 321 || live.Procs != 2 || live.PeakMB != 330 || live.StoreMB != 12 || !live.Live {
		t.Fatalf("运行中的 CLI 运行应带实时资源（含 store_mb），引擎标记仍为空：active=%v engine=%q %+v", active, engine, live)
	}
	out.finishRun(termproto.RunExited, 0)
	eventually(t, 4*time.Second, "监视退出", func() bool { return !f.svc.watch.watching(runID) })
}

// 采样间隔有协议上限：内部提交的值也被收进 [0, MaxRunStatsSec]（负数 = 不采样）；MCP 的 terminal_exec 没有这个参数，所以模型指定不了。
func TestExecClampsStatsSecondsIntoTheProtocolRange(t *testing.T) {
	f := newExecFixture(t)
	f.completeWith("")
	for i, tc := range []struct{ in, want int }{{999, termproto.MaxRunStatsSec}, {-5, 0}, {7, 7}, {0, 0}} {
		req := waitSet(5)
		req.Target, req.Command, req.Description = f.a.code, "echo hi", "stats clamp"
		req.StatsSeconds = tc.in
		if _, err := f.exec(t, f.caller(nil), req); err != nil {
			t.Fatalf("StatsSeconds=%d：%v", tc.in, err)
		}
		eventually(t, 2*time.Second, "假主机收到运行", func() bool { return f.sim.runCount() == i+1 })
		if got := f.sim.lastRun().StatsSec; got != tc.want {
			t.Errorf("StatsSeconds=%d：run 帧的 stats_sec = %d，想要 %d", tc.in, got, tc.want)
		}
	}
}
