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

// SDK 预设的资源曲线（#401）在 Hub 这一侧：解析器交出每一行 rm_stats、按分钟聚合与补齐、重放幂等、读取接口的视图聚合，
// 以及监视 → 落库 → 读取 → 随预设删除的整条链路。

func rmStatsAt(tMS, rss int64, procs int, cpu float64) rmStats {
	return rmStats{T: tMS, RSSMB: rss, Procs: procs, CPUPct: cpu}
}

// minuteStartMS 返回 now 往前数 ago 分钟的那一分钟的起点（Unix 毫秒）。
func minuteStartMS(now time.Time, ago int) int64 {
	return (now.UnixMilli()/60000 - int64(ago)) * 60000
}

// ---------- 解析器 ----------

func TestStreamParserTakeStatsAllKeepsEveryLineInOrder(t *testing.T) {
	var p streamParser
	p.Feed([]byte(lnStats1 + "\n" + lnThink + "\n" + lnStats2 + "\n"))
	all := p.takeStatsAll()
	if len(all) != 2 || all[0].RSSMB != 321 || all[1].RSSMB != 350 || all[0].T != 1700000000123 {
		t.Fatalf("应按出现顺序交出两条 rm_stats：%+v", all)
	}
	if st := p.takeStats(); st == nil || st.RSSMB != 350 {
		t.Fatalf("takeStats 仍应是最新一条（运行页用）：%+v", st)
	}
	if p.takeStatsAll() != nil || p.takeStats() != nil {
		t.Fatal("取走之后两边都应清空")
	}
	// 半行不算，补全后才算。
	p.Feed([]byte(lnStats1[:50]))
	if p.takeStatsAll() != nil {
		t.Fatal("半行不该产生资源数据")
	}
	p.Feed([]byte(lnStats1[50:] + "\n"))
	if all := p.takeStatsAll(); len(all) != 1 || all[0].RSSMB != 321 {
		t.Fatalf("补全之后应读到：%+v", all)
	}
}

func TestStreamParserStatsAllIsBounded(t *testing.T) {
	var p streamParser
	n := 2*streamStatsKeep + 100
	var buf []byte
	for i := 1; i <= n; i++ {
		buf = append(buf, fmt.Sprintf(`{"type":"system","subtype":"rm_stats","session_id":"s","t":%d,"rss_mb":%d,"procs":1,"cpu_pct":0}`+"\n", 1700000000000+int64(i), i)...)
	}
	p.Feed(buf)
	if len(p.statsAll) > 2*streamStatsKeep+1 {
		t.Fatalf("没人来取时解析器自己也要有上限：%d", len(p.statsAll))
	}
	all := p.takeStatsAll()
	if len(all) != streamStatsKeep {
		t.Fatalf("一次最多交出最近的 %d 条：%d", streamStatsKeep, len(all))
	}
	if all[len(all)-1].RSSMB != int64(n) || all[0].RSSMB != int64(n-streamStatsKeep+1) {
		t.Fatalf("交出的应是最近的一批且保持顺序：首 %d 末 %d", all[0].RSSMB, all[len(all)-1].RSSMB)
	}
}

func TestLauncherOfRun(t *testing.T) {
	for _, tc := range []struct{ caller, thread, want string }{
		{launcherRunCaller, launcherThreadPrefix + "p-1", "p-1"},
		{launcherRunCaller, "p-1", ""},                       // 线程标签不对
		{sessionRunCaller, launcherThreadPrefix + "p-1", ""}, // 调用方不是预设运行
		{headlessCallerName, "", ""},                         // 系统唤醒
		{launcherRunCaller, launcherThreadPrefix, ""},        // 空编号
	} {
		if got := launcherOfRun(tc.caller, tc.thread); got != tc.want {
			t.Errorf("launcherOfRun(%q, %q) = %q，想要 %q", tc.caller, tc.thread, got, tc.want)
		}
	}
}

func TestRestoreTargetKnowsThePresetOfAnSDKRun(t *testing.T) {
	rec := model.TerminalRun{
		RunID: "r1", Target: "RM-X", WorkflowID: "wf", CredentialName: launcherRunCaller, Thread: launcherThreadPrefix + "p-9",
		Command: "relaymesh-sdk-agent -p --resume c1 --approve-mcps --trust --workspace '/w' --output-format stream-json --mode agent 'hi'",
	}
	tg, ok := restoreTarget(rec)
	if !ok || tg.Launcher != "p-9" || !tg.SDK {
		t.Fatalf("重启后应从运行记录认回预设：%+v ok=%v", tg, ok)
	}
	rec.CredentialName, rec.Thread = sessionRunCaller, ""
	if tg, ok = restoreTarget(rec); !ok || tg.Launcher != "" {
		t.Fatalf("会话页运行不属于任何预设：%+v", tg)
	}
}

// ---------- 聚合 ----------

func TestCurveAggBucketsSamplesPerMinute(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	m0 := minuteStartMS(now, 10)
	a := newCurveAgg("p1", "run-1")
	a.add([]rmStats{
		rmStatsAt(m0+1000, 300, 2, 10), rmStatsAt(m0+20_000, 500, 3, 30), rmStatsAt(m0+59_999, 400, 2, 20),
		rmStatsAt(m0+60_000, 100, 1, 5),
	}, now)
	rows := a.drain()
	if len(rows) != 2 {
		t.Fatalf("应有两个分钟桶：%+v", rows)
	}
	b0, b1 := rows[0], rows[1]
	if b0.Minute != m0/60000 || b1.Minute != m0/60000+1 {
		t.Fatalf("分钟不对：%d %d", b0.Minute, b1.Minute)
	}
	if b0.LauncherID != "p1" || b0.RunID != "run-1" || b0.Samples != 3 || b0.RSSMaxMB != 500 || b0.RSSSumMB != 1200 || b0.ProcsMax != 3 || b0.CPUSum != 60 || b0.CPUMax != 30 {
		t.Errorf("第一分钟的聚合不对：%+v", b0)
	}
	if b1.Samples != 1 || b1.RSSMaxMB != 100 || b1.ProcsMax != 1 || b1.CPUMax != 5 {
		t.Errorf("第二分钟的聚合不对：%+v", b1)
	}
	if again := a.drain(); again != nil {
		t.Errorf("没有新变化时 drain 应返回空：%+v", again)
	}
}

func TestCurveAggClampsClockAndDropsAncientPoints(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	nowMin := now.UnixMilli() / 60000
	a := newCurveAgg("p1", "run-1")
	a.add([]rmStats{
		rmStatsAt(now.UnixMilli()+int64(time.Hour/time.Millisecond), 111, 1, 0), // 主机时钟快了一小时：按 Hub 的现在算
		rmStatsAt(0, 222, 1, 0),                            // 没有时间戳（不该发生）：按现在算
		rmStatsAt(now.UnixMilli()-8*24*3600*1000, 9, 1, 0), // 8 天前：超过保留期，不记
		rmStatsAt(now.UnixMilli()+2*60*1000, 333, 1, 0),    // 快 2 分钟：在容忍范围内，原样
	}, now)
	rows := a.drain()
	got := map[int64]model.SDKCurveBucket{}
	for _, r := range rows {
		got[r.Minute] = r
	}
	if len(got) != 2 {
		t.Fatalf("应有 2 个桶（现在的那一分钟 + 快 2 分钟的那一分钟）：%+v", rows)
	}
	if r := got[nowMin]; r.Samples != 2 || r.RSSMaxMB != 222 {
		t.Errorf("超前一小时与无时间戳的两条应落在现在这一分钟：%+v", r)
	}
	if r := got[nowMin+2]; r.Samples != 1 || r.RSSMaxMB != 333 {
		t.Errorf("容忍范围内的超前样本应原样：%+v", r)
	}
}

func TestCurveAggCumulativeAcrossPagesAndEvictsOldBuckets(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	m0 := minuteStartMS(now, 30)
	a := newCurveAgg("p1", "run-1")
	// 同一分钟的样本分在两页：第二次 drain 交出的是整桶（样本数累计），不是增量，库里「样本多的一方为准」才对得上。
	a.add([]rmStats{rmStatsAt(m0+1000, 100, 1, 0), rmStatsAt(m0+2000, 200, 1, 0)}, now)
	if rows := a.drain(); len(rows) != 1 || rows[0].Samples != 2 {
		t.Fatalf("第一页：%+v", rows)
	}
	a.add([]rmStats{rmStatsAt(m0+3000, 300, 1, 0)}, now)
	rows := a.drain()
	if len(rows) != 1 || rows[0].Samples != 3 || rows[0].RSSMaxMB != 300 || rows[0].RSSSumMB != 600 {
		t.Fatalf("第二页应交出整桶（3 个样本）：%+v", rows)
	}
	// 往后很多分钟之后，旧桶被清出内存（只留最近几分钟），内存不随运行时长增长。
	for i := 1; i <= 20; i++ {
		a.add([]rmStats{rmStatsAt(m0+int64(i)*60_000+1000, 100, 1, 0)}, now)
		a.drain()
	}
	if len(a.buckets) > curveKeepMinutes+2 {
		t.Errorf("旧桶应被清出内存：%d 个", len(a.buckets))
	}
}

func TestCurveAggCarryFillsTheCurrentMinuteOnlyAndRealSamplesReplaceIt(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	nowMin := now.UnixMilli() / 60000
	a := newCurveAgg("p1", "run-1")
	a.carry(now)
	if rows := a.drain(); len(rows) != 0 {
		t.Fatalf("还没有真实样本时不补（不知道资源是多少）：%+v", rows)
	}
	a.add([]rmStats{rmStatsAt(minuteStartMS(now, 3)+5000, 640, 4, 25)}, now)
	a.drain()
	a.carry(now)
	rows := a.drain()
	if len(rows) != 1 || rows[0].Minute != nowMin || rows[0].Samples != 0 || rows[0].RSSMaxMB != 640 || rows[0].RSSSumMB != 640 || rows[0].ProcsMax != 4 || rows[0].CPUMax != 25 || rows[0].RunID != "run-1" {
		t.Fatalf("应只补当前这一分钟（样本数 0，数字取最近一条真实样本）：%+v", rows)
	}
	a.carry(now)
	if rows := a.drain(); len(rows) != 0 {
		t.Fatalf("同一分钟不该补第二次：%+v", rows)
	}
	// 当前分钟里真实样本到了：整桶换成真实的，不与补齐的数字混在一起。
	// （now 正好是分钟的起点，所以「现在的这一分钟」里最早的样本时刻是 now + 1 秒；now - 1 秒是上一分钟。）
	a.add([]rmStats{rmStatsAt(now.UnixMilli()+1000, 700, 5, 40)}, now)
	rows = a.drain()
	if len(rows) != 1 || rows[0].Minute != nowMin || rows[0].Samples != 1 || rows[0].RSSMaxMB != 700 || rows[0].RSSSumMB != 700 || rows[0].ProcsMax != 5 || rows[0].CPUSum != 40 {
		t.Fatalf("真实样本应整桶换掉补齐的桶：%+v", rows)
	}
	// 已经有真实桶的分钟不补；Hub 时钟比最近一条样本还早（时钟回拨）也不补。
	a.carry(now)
	if rows := a.drain(); len(rows) != 0 {
		t.Fatalf("有真实桶的分钟不该补：%+v", rows)
	}
	a.carry(now.Add(-time.Hour))
	if rows := a.drain(); len(rows) != 0 {
		t.Fatalf("早于最近样本的分钟不该补：%+v", rows)
	}
}

func TestCurveAggRequeueRetriesFailedWrites(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	a := newCurveAgg("p1", "run-1")
	a.add([]rmStats{rmStatsAt(minuteStartMS(now, 2)+1000, 100, 1, 0), rmStatsAt(minuteStartMS(now, 1)+1000, 200, 1, 0)}, now)
	rows := a.drain()
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	a.requeue(rows) // 写库失败：放回去
	again := a.drain()
	if len(again) != 2 || again[0].Samples != 1 || again[1].RSSMaxMB != 200 {
		t.Fatalf("放回去的桶下一轮应原样再交出：%+v", again)
	}

	// 放回去的旧一份不能压掉内存里更新的：交出之后同一分钟又来了样本（内存里已经是 2 个），那一份写库失败、放回的是只有 1 个样本的旧份。
	b := newCurveAgg("p1", "run-1")
	m := minuteStartMS(now, 1)
	b.add([]rmStats{rmStatsAt(m+1000, 100, 1, 0)}, now)
	old := b.drain()
	b.add([]rmStats{rmStatsAt(m+2000, 300, 2, 10)}, now)
	b.requeue(old)
	if got := b.drain(); len(got) != 1 || got[0].Samples != 2 || got[0].RSSMaxMB != 300 {
		t.Fatalf("放回去的旧份不该盖掉内存里样本更多的桶：%+v", got)
	}

	// 内存里的桶已经被清出去了（数据流走远了）：放回去的整份原样恢复，不丢样本。
	c := newCurveAgg("p1", "run-1")
	far := minuteStartMS(now, 5)
	c.add([]rmStats{rmStatsAt(far+1000, 100, 1, 0), rmStatsAt(far+2000, 400, 2, 5)}, now)
	evicted := c.drain()
	c.add([]rmStats{rmStatsAt(minuteStartMS(now, 0)+1000, 50, 1, 0)}, now)
	c.drain() // 数据流走到了现在，五分钟前的桶不再留在内存里
	c.requeue(evicted)
	if got := c.drain(); len(got) != 1 || got[0].Minute != far/60000 || got[0].Samples != 2 || got[0].RSSMaxMB != 400 {
		t.Fatalf("被清出内存的桶写库失败后应整份恢复：%+v", got)
	}
}

// 重放（Hub 重启后监视从头读同一段输出）：同一批样本两次聚合得到同样的桶，落库按「样本多的一方为准」不重复计数。
func TestCurveReplayIsIdempotentThroughTheStore(t *testing.T) {
	f := newExecFixture(t)
	st := f.env.store
	ctx := context.Background()
	now := time.Now()
	m0 := minuteStartMS(now, 20)
	samples := []rmStats{rmStatsAt(m0+1000, 300, 2, 10), rmStatsAt(m0+30_000, 500, 3, 30), rmStatsAt(m0+61_000, 200, 1, 5)}
	run := func() {
		a := newCurveAgg("p-replay", "run-1")
		a.add(samples, now)
		if _, err := st.UpsertSDKCurveBuckets(ctx, a.drain()); err != nil {
			t.Fatal(err)
		}
	}
	run()
	run() // 重放
	rows, err := st.SDKCurveRows(ctx, "p-replay", 0, 1<<40)
	if err != nil || len(rows) != 2 || rows[0].Samples != 2 || rows[1].Samples != 1 {
		t.Fatalf("重放不该重复计数：%+v err=%v", rows, err)
	}
	// 主机日志被丢了一截之后的重放（只剩一个样本）：不能把已有的完整数据冲掉。
	a := newCurveAgg("p-replay", "run-1")
	a.add(samples[:1], now)
	if _, err := st.UpsertSDKCurveBuckets(ctx, a.drain()); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.SDKCurveRows(ctx, "p-replay", 0, 1<<40)
	if rows[0].Samples != 2 || rows[0].RSSMaxMB != 500 {
		t.Fatalf("样本变少的重放不该冲掉已有的完整桶：%+v", rows[0])
	}
}

// ---------- 读取：视图聚合 ----------

func fixedNow() time.Time { return time.UnixMilli(1_800_000_000_000 + 17_000) }

func minuteRows(launcher, run string, from, to int64, maxMB int64) []model.SDKCurveBucket {
	var rows []model.SDKCurveBucket
	for m := from; m <= to; m++ {
		rows = append(rows, model.SDKCurveBucket{
			LauncherID: launcher, Minute: m, RunID: run, Samples: 2, RSSMaxMB: maxMB + m%7, RSSSumMB: 2 * maxMB, ProcsMax: 2, CPUSum: 20, CPUMax: 15,
		})
	}
	return rows
}

func TestCurveWindowShapes(t *testing.T) {
	now := fixedNow()
	nowMin := now.Unix() / 60
	for _, tc := range []struct {
		view      string
		wantStep  int
		wantCount int64
	}{{"3h", 1, 180}, {"24h", 5, 288}, {"7d", 30, 336}} {
		spec := curveViews[tc.view]
		from, to := curveWindow(spec, now)
		if spec.StepMin != tc.wantStep {
			t.Errorf("%s 步长 = %d，想要 %d", tc.view, spec.StepMin, tc.wantStep)
		}
		if from%int64(spec.StepMin) != 0 || (to+1)%int64(spec.StepMin) != 0 {
			t.Errorf("%s 窗口应与步长对齐：%d..%d", tc.view, from, to)
		}
		if to < nowMin || to-nowMin >= int64(spec.StepMin) {
			t.Errorf("%s 的终点应是「现在」所在的点的最后一分钟：now=%d to=%d", tc.view, nowMin, to)
		}
		if n := (to - from + 1) / int64(spec.StepMin); n != tc.wantCount {
			t.Errorf("%s 窗口应有 %d 个点，实际 %d", tc.view, tc.wantCount, n)
		}
	}
}

func TestBuildCurveViewPointCountsNeverExceedTheViewLimit(t *testing.T) {
	now := fixedNow()
	nowMin := now.Unix() / 60
	// 灌满 8 天每一分钟（比 7 日保留期还多）：每个视图的点数都不能超过上限，且最后一个点是「现在」所在的那个。
	rows := minuteRows("p", "run-1", nowMin-8*24*60, nowMin, 400)
	for view, limit := range map[string]int{"3h": 180, "24h": 288, "7d": 336} {
		spec := curveViews[view]
		v := buildCurveView("p", spec, now, rows, 4096, "sdk")
		if len(v.Points) == 0 || len(v.Points) > limit {
			t.Errorf("%s：点数 %d，上限 %d", view, len(v.Points), limit)
		}
		if len(v.Points) != limit {
			t.Errorf("%s：每分钟都有数据时应正好 %d 个点，实际 %d", view, limit, len(v.Points))
		}
		last := v.Points[len(v.Points)-1]
		if last.T != alignDown(nowMin, spec.StepMin)*60000 {
			t.Errorf("%s：最后一个点应是现在所在的点：%d", view, last.T)
		}
		if v.StepMin != spec.StepMin || v.View != view || v.LimitMB != 4096 || v.Engine != "sdk" || v.RetentionDays != 7 {
			t.Errorf("%s：视图元数据不对：%+v", view, v)
		}
		for i := 1; i < len(v.Points); i++ {
			if v.Points[i].T-v.Points[i-1].T != int64(spec.StepMin)*60000 {
				t.Errorf("%s：点之间应恰好相隔一个步长：%d", view, i)
				break
			}
		}
	}
}

func TestBuildCurveViewAggregatesPeakAverageAndBounds(t *testing.T) {
	now := fixedNow()
	spec := curveViews["24h"]
	_, toMin := curveWindow(spec, now)
	start := alignDown(toMin-60, 5) // 窗口里某个 5 分钟段的起点
	rows := []model.SDKCurveBucket{
		{LauncherID: "p", Minute: start, RunID: "r", Samples: 2, RSSMaxMB: 300, RSSSumMB: 500, ProcsMax: 2, CPUSum: 20, CPUMax: 15},     // 平均 250
		{LauncherID: "p", Minute: start + 1, RunID: "r", Samples: 1, RSSMaxMB: 900, RSSSumMB: 900, ProcsMax: 5, CPUSum: 80, CPUMax: 80}, // 平均 900
		{LauncherID: "p", Minute: start + 4, RunID: "r", Samples: 4, RSSMaxMB: 100, RSSSumMB: 200, ProcsMax: 1, CPUSum: 4, CPUMax: 2},   // 平均 50
	}
	v := buildCurveView("p", spec, now, rows, 0, "sdk")
	if len(v.Points) != 1 {
		t.Fatalf("同一个 5 分钟段只该有一个点：%+v", v.Points)
	}
	p := v.Points[0]
	if p.T != start*60000 || p.PeakMB != 900 || p.Procs != 5 || p.CPUPeak != 80 || p.Filled {
		t.Errorf("峰值取最大：%+v", p)
	}
	// 平均 = 各分钟平均的平均：(250 + 900 + 50) / 3 = 400；CPU 平均 = (10 + 80 + 1) / 3 = 30.3
	if p.AvgMB != 400 || p.CPUAvg != 30.3 {
		t.Errorf("平均应是各分钟平均的平均：avg=%v cpu=%v", p.AvgMB, p.CPUAvg)
	}
	if v.LimitMB != 0 {
		t.Errorf("没有上限时 limit_mb 应是 0：%d", v.LimitMB)
	}
}

func TestBuildCurveViewRunBoundariesGapsAndFilledPoints(t *testing.T) {
	now := fixedNow()
	nowMin := now.Unix() / 60
	base := nowMin - 100
	var rows []model.SDKCurveBucket
	rows = append(rows, minuteRows("p", "run-1", base, base+10, 300)...)
	rows = append(rows, minuteRows("p", "run-1", base+15, base+20, 300)...) // 同一次运行里缺了 4 分钟：算缺口
	rows = append(rows, minuteRows("p", "run-2", base+40, base+45, 500)...) // 换了运行：画边界，两次运行之间的空档不算缺口
	for i := range rows {
		if rows[i].RunID == "run-2" && rows[i].Minute >= base+44 {
			rows[i].Samples, rows[i].RSSSumMB, rows[i].RSSMaxMB = 0, 500, 500 // 最后两分钟是补齐的
		}
	}
	v := buildCurveView("p", curveViews["3h"], now, rows, 2048, "sdk")
	if v.GapMinutes != 4 {
		t.Errorf("缺口分钟数应是 4（同一次运行里缺的）：%d", v.GapMinutes)
	}
	if len(v.Runs) != 1 || v.Runs[0].RunID != "run-2" || v.Runs[0].T != (base+40)*60000 {
		t.Errorf("运行边界应只有换运行的那一处：%+v", v.Runs)
	}
	var filled, real int
	for _, p := range v.Points {
		if p.Filled {
			filled++
		} else {
			real++
		}
	}
	if filled != 2 || real != 11+6+4 {
		t.Errorf("补齐的点 %d（想要 2）、真实的点 %d（想要 21）", filled, real)
	}
	b, _ := json.Marshal(v)
	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil || back["limit_mb"] != float64(2048) || back["gap_minutes"] != float64(4) {
		t.Errorf("JSON 字段不对：%s", b)
	}
}

func TestBuildCurveViewEmptyIsJSONArraysNotNull(t *testing.T) {
	v := buildCurveView("p", curveViews["3h"], fixedNow(), nil, 0, "")
	b, _ := json.Marshal(v)
	var back map[string]json.RawMessage
	_ = json.Unmarshal(b, &back)
	if string(back["points"]) != "[]" || string(back["runs"]) != "[]" {
		t.Errorf("空曲线的 points / runs 应是 []（界面不用判 null）：%s", b)
	}
	// 窗口之外的桶被忽略。
	nowMin := fixedNow().Unix() / 60
	out := minuteRows("p", "r", nowMin-1000, nowMin-500, 100)
	if v := buildCurveView("p", curveViews["3h"], fixedNow(), out, 0, "sdk"); len(v.Points) != 0 {
		t.Errorf("窗口之外的桶不该出现：%d 个点", len(v.Points))
	}
}

// ---------- 整条链路：REST 读取、随预设删除、监视落库 ----------

func (f *execFixture) curveGET(path string) apiResult {
	return f.env.call("GET", path, nil, "Authorization", humanAuth(testUser))
}

func TestLauncherCurveRESTReadsDeletesWithPresetAndRejectsBadInput(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "engine": "sdk", "sdk": map[string]any{"rss_limit_mb": 3072}})
	f.saveLauncher(t, "cli1", "CLI 预设", map[string]any{"workflow_id": launcherWF})
	ctx := context.Background()
	now := time.Now()
	nowMin := now.Unix() / 60
	if _, err := f.env.store.UpsertSDKCurveBuckets(ctx, minuteRows(id, "run-1", nowMin-30, nowMin, 600)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.store.UpsertSDKCurveBuckets(ctx, minuteRows("cli1", "run-1", nowMin-5, nowMin, 600)); err != nil {
		t.Fatal(err)
	}

	path := "/api/v1/terminal/launchers/" + id + "/curve"
	if res := f.env.call("GET", path+"?view=3h", nil); res.Status != 401 {
		t.Fatalf("没登录应 401：%d %s", res.Status, res.Raw)
	}
	res := f.curveGET(path + "?view=3h")
	if res.Status != 200 {
		t.Fatalf("读曲线失败：%d %s", res.Status, res.Raw)
	}
	pts, _ := res.Body["points"].([]any)
	if res.Body["engine"] != "sdk" || res.Body["limit_mb"] != float64(3072) || res.Body["view"] != "3h" || res.Body["step_min"] != float64(1) || len(pts) != 31 {
		t.Fatalf("返回内容不对（SDK 预设、上限 3072、31 个分钟点）：%s", res.Raw)
	}
	if def := f.curveGET(path); def.Status != 200 || def.Body["view"] != "3h" {
		t.Fatalf("不带 view 默认 3h：%d %s", def.Status, def.Raw)
	}
	for _, view := range []string{"24h", "7d"} {
		if r := f.curveGET(path + "?view=" + view); r.Status != 200 || r.Body["view"] != view {
			t.Fatalf("%s 视图：%d %s", view, r.Status, r.Raw)
		}
	}
	if bad := f.curveGET(path + "?view=1y"); bad.Status != 400 || bad.Body["code"] != "bad_view" {
		t.Fatalf("不认识的视图应 400：%d %s", bad.Status, bad.Raw)
	}
	if missing := f.curveGET("/api/v1/terminal/launchers/no-such/curve"); missing.Status != 404 || missing.Body["code"] != "launcher_not_found" {
		t.Fatalf("不存在的预设应 404：%d %s", missing.Status, missing.Raw)
	}
	// 没开「记录资源占用」的 CLI 预设没有曲线：返回空曲线（界面不给入口，但接口不该炸）。
	cli := f.curveGET("/api/v1/terminal/launchers/cli1/curve")
	if cli.Status != 200 || cli.Body["engine"] != nil {
		t.Fatalf("CLI 预设应返回空曲线、不带 engine：%d %s", cli.Status, cli.Raw)
	}
	if cp, _ := cli.Body["points"].([]any); len(cp) != 0 {
		t.Fatalf("CLI 预设不该有点：%s", cli.Raw)
	}

	// 删预设：曲线数据在同一个事务里一起删；别的预设的不动。
	if del := f.env.call("DELETE", "/api/v1/terminal/launchers/"+id, nil, f.adm...); del.Status != 200 {
		t.Fatalf("删预设失败：%d %s", del.Status, del.Raw)
	}
	if rows, _ := f.env.store.SDKCurveRows(ctx, id, 0, 1<<40); len(rows) != 0 {
		t.Fatalf("删预设之后它的曲线数据应一起没了：%d 行", len(rows))
	}
	if rows, _ := f.env.store.SDKCurveRows(ctx, "cli1", 0, 1<<40); len(rows) == 0 {
		t.Fatal("别的预设的曲线数据不该被删")
	}
	if gone := f.curveGET(path); gone.Status != 404 {
		t.Fatalf("预设删掉之后读曲线应 404：%d", gone.Status)
	}
}

func TestMaybePruneCurveRunsHourlyAndDropsOldAndOrphanBuckets(t *testing.T) {
	f := newExecFixture(t)
	ctx := context.Background()
	f.saveLauncher(t, "keep", "活着", map[string]any{"workflow_id": launcherWF, "engine": "sdk"})
	now := time.Now()
	nowMin := now.Unix() / 60
	rows := append(minuteRows("keep", "r", nowMin-store.SDKCurveRetentionMinutes-3, nowMin-store.SDKCurveRetentionMinutes-1, 100), minuteRows("keep", "r", nowMin-5, nowMin, 100)...)
	rows = append(rows, minuteRows("ghost", "r", nowMin-5, nowMin, 100)...)
	if _, err := f.env.store.UpsertSDKCurveBuckets(ctx, rows); err != nil {
		t.Fatal(err)
	}
	h := f.env.hub
	// 测试环境把清理闸门默认关着（见 newTestEnv），后台维护循环用的是真实时钟，一小时之内不会来清。这里把传给 maybePruneCurve 的
	// 时刻整体往后推两小时：第一次调用必然越过闸门，调用之后「上次清理」落在真实时钟的两小时之后，维护循环更不会插进来——
	// 不去改闸门本身，就没有「放开闸门」与「调用」之间被维护循环抢先清掉、本用例读到半截结果的空档。
	at := now.Add(2 * time.Hour)
	h.maybePruneCurve(at)
	left, _ := f.env.store.SDKCurveRows(ctx, "keep", 0, 1<<40)
	ghost, _ := f.env.store.SDKCurveRows(ctx, "ghost", 0, 1<<40)
	if len(left) != 6 || len(ghost) != 0 {
		t.Fatalf("应删掉 7 日之前的 3 个桶与已不存在的预设的桶：keep 剩 %d（想要 6）、ghost 剩 %d", len(left), len(ghost))
	}
	// 一小时之内不再清理：新放进去的孤儿桶还在；过了一小时再清。
	if _, err := f.env.store.UpsertSDKCurveBuckets(ctx, minuteRows("ghost", "r", nowMin, nowMin, 100)); err != nil {
		t.Fatal(err)
	}
	h.maybePruneCurve(at.Add(59 * time.Minute))
	if g, _ := f.env.store.SDKCurveRows(ctx, "ghost", 0, 1<<40); len(g) != 1 {
		t.Fatalf("一小时之内不该再清理：%d", len(g))
	}
	h.maybePruneCurve(at.Add(61 * time.Minute))
	if g, _ := f.env.store.SDKCurveRows(ctx, "ghost", 0, 1<<40); len(g) != 0 {
		t.Fatalf("过了一小时应再清理一次：%d", len(g))
	}
	if left, _ = f.env.store.SDKCurveRows(ctx, "keep", 0, 1<<40); len(left) != 6 {
		t.Fatalf("清理不该动还在的预设的近期桶：keep 剩 %d（想要 6）", len(left))
	}
}

// submitWatchedSDKThread 与 submitWatchedSDK 相同，只是运行带着线程标签（预设发起的运行才有，见 launcherOfRun）。
func (f *execFixture) submitWatchedSDKThread(t *testing.T, thread string) (*watchOut, string) {
	t.Helper()
	return f.submitWatchedEngineThread(t, thread, true)
}

// submitWatchedEngineThread 提交一次带线程标签的运行；sdkEngine 决定命令是 SDK 引擎还是 CLI 引擎（预设可以是两种引擎）。
func (f *execFixture) submitWatchedEngineThread(t *testing.T, thread string, sdkEngine bool) (*watchOut, string) {
	t.Helper()
	out := &watchOut{f: f}
	idCh := make(chan string, 1)
	f.sim.onRun = func(s *hostSim, m termproto.Run) {
		out.setID(m.ID)
		s.started(m.ID)
		idCh <- m.ID
	}
	hc := headlessCmd{Bin: "agent", ChatID: watchConv, Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "continue"}
	if sdkEngine {
		sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: watchWF}.EffectiveSDK()
		hc = headlessCmd{Bin: store.DefaultSDKBin, ChatID: watchConv, Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "continue", SDK: &sdk}
	}
	cmd, err := hc.build()
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.submitHeadless(context.Background(), headlessSubmit{
		Caller: launcherRunCaller, UserAgent: "test", Machine: f.a.code, Workflow: watchWF, Conversation: watchConv,
		Cwd: "/work/app", Command: cmd, Description: "watch sdk curve test", Thread: thread,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-idCh:
		if id != res.RunID {
			t.Fatalf("run id mismatch %s vs %s", id, res.RunID)
		}
	case <-time.After(slowMachineWait):
		t.Fatal("假主机没有收到运行")
	}
	return out, res.RunID
}

func TestRunWatchRecordsCurveBucketsForPresetRunsAndFillsTheCurrentMinute(t *testing.T) {
	f := watchFixture(t)
	out, runID := f.submitWatchedSDKThread(t, launcherThreadPrefix+"p-curve")
	ctx := context.Background()
	rowsOf := func() []model.SDKCurveBucket {
		r, _ := f.env.store.SDKCurveRows(ctx, "p-curve", 0, 1<<40)
		return r
	}
	now := time.Now()
	base := minuteStartMS(now, 5) // 五分钟前的那一整分钟
	line := func(offsetMS, rss int64, procs int, cpu float64) string {
		return fmt.Sprintf(`{"type":"system","subtype":"rm_stats","session_id":"s","t":%d,"rss_mb":%d,"procs":%d,"cpu_pct":%v,"peak_mb":%d}`, base+offsetMS, rss, procs, cpu, rss)
	}
	out.add(jsonLine("system", "init"), line(5_000, 300, 2, 10), line(25_000, 500, 3, 30))

	var real model.SDKCurveBucket
	eventually(t, 3*time.Second, "同一分钟的两行样本聚成一个桶落库", func() bool {
		for _, r := range rowsOf() {
			if r.Minute == base/60000 && r.Samples == 2 {
				real = r
				return true
			}
		}
		return false
	})
	if real.RunID != runID || real.RSSMaxMB != 500 || real.RSSSumMB != 800 || real.ProcsMax != 3 || real.CPUMax != 30 {
		t.Fatalf("桶的内容不对：%+v", real)
	}

	// 老垫片没有心跳：运行活着、拉取正常、当前这一分钟没有新行，就按最近一行补齐（样本数 0）。
	var carried model.SDKCurveBucket
	eventually(t, 3*time.Second, "当前分钟被补齐", func() bool {
		for _, r := range rowsOf() {
			if r.Samples == 0 {
				carried = r
				return true
			}
		}
		return false
	})
	if carried.RunID != runID || carried.RSSMaxMB != 500 || carried.ProcsMax != 3 || carried.Minute < base/60000+1 {
		t.Fatalf("补齐的桶应取最近一条真实样本的数字：%+v", carried)
	}

	// 运行结束：监视退出，之后不再有新桶（收尾读尾巴不补齐）。
	out.finishRun(termproto.RunExited, 0)
	eventually(t, 4*time.Second, "监视退出", func() bool { return !f.svc.watch.watching(runID) })
	n := len(rowsOf())
	time.Sleep(150 * time.Millisecond)
	if after := len(rowsOf()); after != n {
		t.Fatalf("运行结束之后不该再多出桶：%d → %d", n, after)
	}
}

func TestRunWatchDoesNotRecordCurveForNonPresetRuns(t *testing.T) {
	f := watchFixture(t)
	out, runID := f.submitWatchedSDKThread(t, "") // 没有线程标签：不是预设发起的运行
	now := time.Now()
	out.add(jsonLine("system", "init"), fmt.Sprintf(`{"type":"system","subtype":"rm_stats","session_id":"s","t":%d,"rss_mb":321,"procs":2,"cpu_pct":1}`, now.UnixMilli()))
	eventually(t, 3*time.Second, "运行页的实时资源照常有", func() bool { return f.svc.watch.sdkView(runID) != nil })
	time.Sleep(100 * time.Millisecond)
	var n int64
	if err := f.env.store.DB().Model(&model.SDKCurveBucket{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("非预设运行不该记曲线：n=%d err=%v", n, err)
	}
	out.finishRun(termproto.RunExited, 0)
	eventually(t, 4*time.Second, "监视退出", func() bool { return !f.svc.watch.watching(runID) })
}

// 曲线是旁路数据：写库失败不影响运行，桶也不能丢——留在内存里，下一轮读取时原样再写（这里用「表暂时不可用」模拟写失败）。
func TestCurveFlushKeepsBucketsWhenTheWriteFailsAndRetriesNextRound(t *testing.T) {
	f := newExecFixture(t)
	db := f.env.store.DB()
	ctx := context.Background()
	now := time.Now()
	rw := &runWatch{t: runWatchTarget{RunID: "run-flush"}, curve: newCurveAgg("p-flush", "run-flush")}
	rw.curve.add([]rmStats{rmStatsAt(minuteStartMS(now, 3)+1000, 400, 2, 5), rmStatsAt(minuteStartMS(now, 3)+9000, 450, 3, 8)}, now)

	if err := db.Migrator().DropTable(&model.SDKCurveBucket{}); err != nil {
		t.Fatal(err)
	}
	f.svc.watch.curveFlush(rw, false) // 写失败：不 panic、不丢桶
	if !rw.curveLogged {
		t.Error("写库失败应记一条日志（只记一次）")
	}
	if err := db.AutoMigrate(&model.SDKCurveBucket{}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := f.env.store.SDKCurveRows(ctx, "p-flush", 0, 1<<40); len(rows) != 0 {
		t.Fatalf("表不可用时不该有行：%+v", rows)
	}
	f.svc.watch.curveFlush(rw, false) // 下一轮：同一个桶原样写进去
	rows, err := f.env.store.SDKCurveRows(ctx, "p-flush", 0, 1<<40)
	if err != nil || len(rows) != 1 || rows[0].Samples != 2 || rows[0].RSSMaxMB != 450 || rows[0].RunID != "run-flush" {
		t.Fatalf("下一轮应把失败那一轮的桶补写进去：%+v err=%v", rows, err)
	}
	f.svc.watch.curveFlush(rw, false) // 没有新数据：不重复写、不出错
	if rows, _ := f.env.store.SDKCurveRows(ctx, "p-flush", 0, 1<<40); len(rows) != 1 {
		t.Fatalf("没有新数据时不该多出行：%+v", rows)
	}
}

// rmStatsLine 是垫片写进运行日志的一行资源数据（system/rm_stats）。
func rmStatsLine(tMS, rss int64, procs int, cpu float64) string {
	return fmt.Sprintf(`{"type":"system","subtype":"rm_stats","session_id":"s","t":%d,"rss_mb":%d,"procs":%d,"cpu_pct":%v,"peak_mb":%d}`, tMS, rss, procs, cpu, rss)
}

// CLI 引擎的预设（#407）：开了「记录资源占用」之后，主机守护进程往输出里加同样的 rm_stats 行，进曲线的路径与 SDK 预设完全相同；
// 运行页的实时资源里还带着运行起点的对话存储大小（store_mb）。
func TestRunWatchRecordsCurveForCLIPresetRunsThatCarryStats(t *testing.T) {
	f := watchFixture(t)
	out, runID := f.submitWatchedEngineThread(t, launcherThreadPrefix+"p-cli-curve", false)
	ctx := context.Background()
	base := minuteStartMS(time.Now(), 5)
	line := func(offsetMS, rss int64, procs int, cpu float64, storeMB int) string {
		l := fmt.Sprintf(`{"type":"system","subtype":"rm_stats","session_id":"s","t":%d,"rss_mb":%d,"procs":%d,"cpu_pct":%v,"peak_mb":%d`, base+offsetMS, rss, procs, cpu, rss)
		if storeMB > 0 {
			l += fmt.Sprintf(`,"store_mb":%d`, storeMB)
		}
		return l + "}"
	}
	out.add(jsonLine("system", "init"), line(5_000, 300, 2, 10, 37), line(25_000, 500, 3, 30, 0))

	var real model.SDKCurveBucket
	eventually(t, 3*time.Second, "CLI 预设的两行样本聚成一个桶落库", func() bool {
		rows, _ := f.env.store.SDKCurveRows(ctx, "p-cli-curve", 0, 1<<40)
		for _, r := range rows {
			if r.Minute == base/60000 && r.Samples == 2 {
				real = r
				return true
			}
		}
		return false
	})
	if real.RunID != runID || real.RSSMaxMB != 500 || real.RSSSumMB != 800 || real.ProcsMax != 3 || real.CPUMax != 30 {
		t.Fatalf("桶的内容不对：%+v", real)
	}

	// 实时资源跟着最新一行走：第二行没带 store_mb（主机量存储大小是异步的，最初的几行可能还没有），所以此刻的视图里没有；
	// 量到之后的每一行都带着它，带 store_mb 的行成为最新一行时视图里就有了。
	eventually(t, 3*time.Second, "运行页的实时资源有了", func() bool { v := f.svc.watch.sdkView(runID); return v != nil && v.RSSMB == 500 })
	if v := f.svc.watch.sdkView(runID); v.StoreMB != 0 {
		t.Fatalf("最新一行没带 store_mb，实时资源里不该有：%+v", v)
	}
	out.add(line(35_000, 520, 3, 1, 37))
	eventually(t, 3*time.Second, "带 store_mb 的行成为最新一行", func() bool { v := f.svc.watch.sdkView(runID); return v != nil && v.RSSMB == 520 && v.StoreMB == 37 })

	out.finishRun(termproto.RunExited, 0)
	eventually(t, 4*time.Second, "监视退出", func() bool { return !f.svc.watch.watching(runID) })
}

// 没有资源行的 CLI 预设运行（没开开关、旧主机、非 Linux 主机）：什么都不记——没有桶，也不会在没有样本时补齐当前分钟。
func TestRunWatchRecordsNothingForCLIPresetRunsWithoutStats(t *testing.T) {
	f := watchFixture(t)
	out, runID := f.submitWatchedEngineThread(t, launcherThreadPrefix+"p-cli-quiet", false)
	out.add(jsonLine("system", "init"), jsonLine("assistant", ""))
	// 多等几轮：监视每 15 毫秒一轮，每轮读到头都会走「补齐当前分钟」的分支；没有真实样本时它必须什么都不做。
	time.Sleep(200 * time.Millisecond)
	out.finishRun(termproto.RunExited, 0)
	eventually(t, 4*time.Second, "监视退出", func() bool { return !f.svc.watch.watching(runID) })
	var n int64
	if err := f.env.store.DB().Model(&model.SDKCurveBucket{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("没有资源行的 CLI 预设运行不该记任何桶：n=%d err=%v", n, err)
	}
	if v := f.svc.watch.sdkView(runID); v != nil {
		t.Fatalf("没有资源行就没有实时资源：%+v", v)
	}
}

// 补齐只在「这一轮读到了日志末尾」时做：后面还有积压没读（或读失败）就不知道这一分钟的真实情况，宁可空白也不画假数据。
// 直接按轮驱动 poll（不开监视协程），第一轮刻意读不完，第二轮读到头。
func TestCurveCarriesOnlyWhenTheRoundReadToTheEnd(t *testing.T) {
	f := watchFixture(t)
	r := f.svc.watch
	ctx := context.Background()
	const runID = "run-carry-round"
	now := time.Now()
	base := minuteStartMS(now, 5)
	pad := `{"type":"zz_pad","pad":"` + strings.Repeat("a", 1000) + `"}` + "\n" // 约 1 KiB 一行、解析器不认识的类型
	need := runWatchPages*runWatchPageBytes + 3*runWatchPageBytes/2             // 一轮最多读 8 页：再多出一页半
	data := rmStatsLine(base+5_000, 300, 2, 10) + "\n" + strings.Repeat(pad, need/len(pad)+1)
	f.sim.setOutput(runID, "stdout", []byte(data))
	rw := &runWatch{t: runWatchTarget{RunID: runID, Machine: f.a.code, SDK: true, Launcher: "p-carry-round"}, curve: newCurveAgg("p-carry-round", runID)}
	rowsOf := func() []model.SDKCurveBucket {
		rows, _ := f.env.store.SDKCurveRows(ctx, "p-carry-round", 0, 1<<40)
		return rows
	}

	r.poll(ctx, rw)
	if rw.off >= uint64(len(data)) {
		t.Fatalf("测试数据不够大，第一轮就读到头了：off=%d len=%d", rw.off, len(data))
	}
	if rows := rowsOf(); len(rows) != 1 || rows[0].Minute != base/60000 || rows[0].Samples != 1 {
		t.Fatalf("第一轮没读到头：只该有真实样本的桶，不能补齐当前分钟：%+v", rows)
	}
	r.poll(ctx, rw)
	if rw.off != uint64(len(data)) {
		t.Fatalf("第二轮应读到头：off=%d len=%d", rw.off, len(data))
	}
	var carried *model.SDKCurveBucket
	for _, row := range rowsOf() {
		if row.Samples == 0 {
			carried = &row
		}
	}
	if carried == nil || carried.RSSMaxMB != 300 || carried.Minute < now.Unix()/60 {
		t.Fatalf("读到头之后才补齐当前分钟（取最近一条真实样本的数字）：%+v", rowsOf())
	}
}

// 运行终结后收尾读尾巴：读到的样本落库，但不再「补齐」当前分钟——运行已经没了，补出来的就是假数据。
func TestCurveFinishPersistsTheTailButNeverCarryFills(t *testing.T) {
	f := watchFixture(t)
	r := f.svc.watch
	ctx := context.Background()
	const runID = "run-finish-tail"
	now := time.Now()
	base := minuteStartMS(now, 5)
	f.sim.setOutput(runID, "stdout", []byte(rmStatsLine(base+5_000, 300, 2, 10)+"\n"+rmStatsLine(base+25_000, 500, 3, 30)+"\n"))
	rw := &runWatch{t: runWatchTarget{RunID: runID, Machine: f.a.code, SDK: true, Launcher: "p-finish-tail"}, curve: newCurveAgg("p-finish-tail", runID)}
	r.finish(ctx, rw, model.TerminalRun{RunID: runID, State: model.RunSucceeded})
	rows, err := f.env.store.SDKCurveRows(ctx, "p-finish-tail", 0, 1<<40)
	if err != nil || len(rows) != 1 || rows[0].Minute != base/60000 || rows[0].Samples != 2 || rows[0].RSSMaxMB != 500 {
		t.Fatalf("收尾读到的尾巴应落库、且不补齐当前分钟：%+v err=%v", rows, err)
	}
}

// 收尾时读尾巴的时限用完（主机不可达，一页都没读）：之前几轮读到、还没来得及落库的桶仍然要落库，不能随监视一起丢掉。
func TestCurveFinishFlushesWhatWasReadEvenWhenTheTailCannotBeRead(t *testing.T) {
	f := watchFixture(t)
	r := f.svc.watch
	r.timing.FinalRead = 0 // drain 一页都不读
	ctx := context.Background()
	now := time.Now()
	rw := &runWatch{t: runWatchTarget{RunID: "run-finish-flush", Machine: f.a.code, SDK: true, Launcher: "p-finish-flush"}, curve: newCurveAgg("p-finish-flush", "run-finish-flush")}
	rw.curve.add([]rmStats{rmStatsAt(minuteStartMS(now, 4)+3_000, 410, 2, 12)}, now)
	r.finish(ctx, rw, model.TerminalRun{RunID: "run-finish-flush", State: model.RunFailed})
	rows, err := f.env.store.SDKCurveRows(ctx, "p-finish-flush", 0, 1<<40)
	if err != nil || len(rows) != 1 || rows[0].Samples != 1 || rows[0].RSSMaxMB != 410 {
		t.Fatalf("收尾必须把内存里还没落库的桶写进去：%+v err=%v", rows, err)
	}
}

// 清理由每秒一次的维护循环驱动（不是只有单元测试里直接调的那个函数）：没有对应预设的残留桶被它清掉。
func TestMaintainRunsTheCurvePrune(t *testing.T) {
	f := newExecFixture(t)
	ctx := context.Background()
	nowMin := time.Now().Unix() / 60
	if _, err := f.env.store.UpsertSDKCurveBuckets(ctx, minuteRows("ghost-maintain", "r", nowMin-5, nowMin, 100)); err != nil {
		t.Fatal(err)
	}
	h := f.env.hub
	h.curvePrunedAt.Store(0) // 「每小时一次」的闸门放开：维护这一次必须去清理
	h.maintain()
	// 放开闸门之后，每秒一次的后台维护循环也可能抢在这次 h.maintain() 之前拿到清理的名额（名额先占、清理后做），
	// 这时 h.maintain() 里的清理会直接返回、桶要等后台那一次做完才没——所以等它发生，而不是调用一返回就查。
	eventually(t, 5*time.Second, "维护应清理没有对应预设的残留桶", func() bool {
		g, _ := f.env.store.SDKCurveRows(ctx, "ghost-maintain", 0, 1<<40)
		return len(g) == 0
	})
}
