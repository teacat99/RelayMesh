package store

import (
	"context"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// SDK 资源曲线的存取（#401）：分钟桶按「预设 + 分钟」幂等写入、样本多的一方为准、补齐的桶不盖真实样本、
// 超过 7 日的清理、预设已不存在的兜底清理、删预设时同一事务里删曲线。

func bucket(launcher string, minute int64, samples int, maxMB int64) model.SDKCurveBucket {
	return model.SDKCurveBucket{
		LauncherID: launcher, Minute: minute, RunID: "run-1", Samples: samples,
		RSSMaxMB: maxMB, RSSSumMB: maxMB * int64(max(samples, 1)), ProcsMax: 2, CPUSum: 10 * float64(max(samples, 1)), CPUMax: 10,
	}
}

func curveRows(t *testing.T, st *Store, launcher string) map[int64]model.SDKCurveBucket {
	t.Helper()
	rows, err := st.SDKCurveRows(context.Background(), launcher, 0, 1<<40)
	if err != nil {
		t.Fatalf("读曲线: %v", err)
	}
	out := make(map[int64]model.SDKCurveBucket, len(rows))
	for _, r := range rows {
		out[r.Minute] = r
	}
	return out
}

func TestSDKCurveUpsertIsIdempotentAndOrdered(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	in := []model.SDKCurveBucket{bucket("p1", 300, 3, 700), bucket("p1", 100, 2, 500), bucket("p1", 200, 1, 600)}
	if n, err := st.UpsertSDKCurveBuckets(ctx, in); err != nil || n != 3 {
		t.Fatalf("首次写入：n=%d err=%v", n, err)
	}
	// 同一批再写一遍（Hub 重启后监视重放同一段输出）：内容不变、不多行。
	if _, err := st.UpsertSDKCurveBuckets(ctx, in); err != nil {
		t.Fatalf("重放写入: %v", err)
	}
	rows, err := st.SDKCurveRows(ctx, "p1", 0, 1000)
	if err != nil || len(rows) != 3 {
		t.Fatalf("重放不该多出行：%d err=%v", len(rows), err)
	}
	if rows[0].Minute != 100 || rows[1].Minute != 200 || rows[2].Minute != 300 {
		t.Errorf("应按分钟升序：%v", []int64{rows[0].Minute, rows[1].Minute, rows[2].Minute})
	}
	if rows[2].RSSMaxMB != 700 || rows[2].Samples != 3 || rows[2].RunID != "run-1" {
		t.Errorf("字段应原样存取：%+v", rows[2])
	}
	// 范围读取：只返回窗口内的、只返回这个预设的。
	if _, err := st.UpsertSDKCurveBuckets(ctx, []model.SDKCurveBucket{bucket("p2", 200, 1, 10)}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.SDKCurveRows(ctx, "p1", 150, 250)
	if len(got) != 1 || got[0].Minute != 200 || got[0].LauncherID != "p1" {
		t.Errorf("范围读取不对：%+v", got)
	}
	// 区间两端都包含：窗口最左 / 最右的那个点不能丢（视图的第一个与最后一个点）。
	for _, tc := range []struct {
		from, to int64
		want     []int64
	}{
		{100, 100, []int64{100}},
		{300, 300, []int64{300}},
		{100, 300, []int64{100, 200, 300}},
		{101, 299, []int64{200}},
		{201, 299, nil},
	} {
		rs, err := st.SDKCurveRows(ctx, "p1", tc.from, tc.to)
		if err != nil {
			t.Fatal(err)
		}
		var minutes []int64
		for _, r := range rs {
			minutes = append(minutes, r.Minute)
		}
		if len(minutes) != len(tc.want) {
			t.Errorf("区间 [%d, %d]：想要 %v，读到 %v", tc.from, tc.to, tc.want, minutes)
			continue
		}
		for i := range minutes {
			if minutes[i] != tc.want[i] {
				t.Errorf("区间 [%d, %d]：想要 %v，读到 %v", tc.from, tc.to, tc.want, minutes)
				break
			}
		}
	}
}

func TestSDKCurveMoreSamplesWinAndCarriedNeverOverwrites(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	put := func(b model.SDKCurveBucket) {
		t.Helper()
		if _, err := st.UpsertSDKCurveBuckets(ctx, []model.SDKCurveBucket{b}); err != nil {
			t.Fatal(err)
		}
	}
	put(bucket("p", 10, 5, 800))
	put(bucket("p", 10, 3, 100)) // 重放时主机日志已经丢了一截：样本变少，不能把完整的冲掉
	if r := curveRows(t, st, "p")[10]; r.Samples != 5 || r.RSSMaxMB != 800 {
		t.Errorf("样本少的一方不该盖掉样本多的：%+v", r)
	}
	put(bucket("p", 10, 7, 900)) // 样本多的一方为准
	if r := curveRows(t, st, "p")[10]; r.Samples != 7 || r.RSSMaxMB != 900 {
		t.Errorf("样本多的一方应换掉旧的：%+v", r)
	}
	put(bucket("p", 10, 7, 950)) // 样本数相同的真实样本：换成新的
	if r := curveRows(t, st, "p")[10]; r.RSSMaxMB != 950 {
		t.Errorf("样本数相同的真实样本应换成后来的：%+v", r)
	}
	put(bucket("p", 10, 0, 1)) // 补齐的桶永远不盖已有的行
	if r := curveRows(t, st, "p")[10]; r.Samples != 7 || r.RSSMaxMB != 950 {
		t.Errorf("补齐的桶不该盖掉真实样本：%+v", r)
	}
	// 补齐的桶：没有已有行时可以插入；已有补齐的行时不覆盖；真实样本一来整桶换掉。
	put(bucket("p", 20, 0, 400))
	put(bucket("p", 20, 0, 999))
	if r := curveRows(t, st, "p")[20]; r.Samples != 0 || r.RSSMaxMB != 400 {
		t.Errorf("补齐的桶只在没有行时插入，不覆盖已有的补齐桶：%+v", r)
	}
	put(bucket("p", 20, 1, 450))
	if r := curveRows(t, st, "p")[20]; r.Samples != 1 || r.RSSMaxMB != 450 {
		t.Errorf("真实样本应整桶换掉补齐的桶：%+v", r)
	}
	// 批内同一个桶出现多次：留更好的那个。
	if _, err := st.UpsertSDKCurveBuckets(ctx, []model.SDKCurveBucket{bucket("p", 30, 1, 10), bucket("p", 30, 4, 40), bucket("p", 30, 2, 20)}); err != nil {
		t.Fatal(err)
	}
	if r := curveRows(t, st, "p")[30]; r.Samples != 4 || r.RSSMaxMB != 40 {
		t.Errorf("批内重复应留样本最多的：%+v", r)
	}
	// 无效行（没有预设编号 / 分钟非正）被忽略，不报错。
	if n, err := st.UpsertSDKCurveBuckets(ctx, []model.SDKCurveBucket{{Minute: 5}, {LauncherID: "p"}}); err != nil || n != 0 {
		t.Errorf("无效行应被忽略：n=%d err=%v", n, err)
	}
}

func TestSDKCurveUpsertManyRowsAcrossChunks(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	var rows []model.SDKCurveBucket
	for m := int64(1); m <= 1300; m++ { // 超过一次查询（400）与一次写入（200）的块
		rows = append(rows, bucket("a", m, 1, m), bucket("b", m, 2, 2*m))
	}
	if n, err := st.UpsertSDKCurveBuckets(ctx, rows); err != nil || n != 2600 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := curveRows(t, st, "a"); len(got) != 1300 || got[1300].RSSMaxMB != 1300 {
		t.Errorf("a：%d 行", len(got))
	}
	if got := curveRows(t, st, "b"); len(got) != 1300 || got[777].RSSMaxMB != 1554 {
		t.Errorf("b：%d 行", len(got))
	}
	// 再放一遍：只有样本数不少于已有的才写（这里相同 → 全部重写一遍，行数不变）。
	if _, err := st.UpsertSDKCurveBuckets(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if got := curveRows(t, st, "a"); len(got) != 1300 {
		t.Errorf("重放后 a 应仍是 1300 行：%d", len(got))
	}
}

func TestSDKCurvePruneRetention(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	now := int64(10_000_000)
	var rows []model.SDKCurveBucket
	for _, m := range []int64{now - SDKCurveRetentionMinutes - 5, now - SDKCurveRetentionMinutes - 1, now - SDKCurveRetentionMinutes, now - 10, now} {
		rows = append(rows, bucket("p", m, 1, 1), bucket("q", m, 1, 1))
	}
	if _, err := st.UpsertSDKCurveBuckets(ctx, rows); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneSDKCurve(ctx, now-SDKCurveRetentionMinutes)
	if err != nil || n != 4 {
		t.Fatalf("应删掉两个预设各 2 个超过 7 日的桶：n=%d err=%v", n, err)
	}
	for _, id := range []string{"p", "q"} {
		got := curveRows(t, st, id)
		if len(got) != 3 {
			t.Errorf("%s 应剩 3 个桶：%d", id, len(got))
		}
		if _, ok := got[now-SDKCurveRetentionMinutes]; !ok {
			t.Errorf("正好 7 日整的桶应保留（只删更早的）")
		}
	}
}

func TestSDKCurveDeletedWithThePresetInTheSameTransaction(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	for _, id := range []string{"h-1", "h-2"} {
		l := okHeadless(id, "预设 "+id)
		l.Run.Engine = HeadlessEngineSDK
		if _, _, err := st.UpsertTerminalLauncher(ctx, l); err != nil {
			t.Fatalf("建预设 %s: %v", id, err)
		}
		if _, err := st.UpsertSDKCurveBuckets(ctx, []model.SDKCurveBucket{bucket(id, 1, 1, 1), bucket(id, 2, 1, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.DeleteTerminalLauncher(ctx, "h-1"); err != nil {
		t.Fatal(err)
	}
	if got := curveRows(t, st, "h-1"); len(got) != 0 {
		t.Errorf("删预设后它的曲线数据应一起没了：%d 行", len(got))
	}
	if got := curveRows(t, st, "h-2"); len(got) != 2 {
		t.Errorf("别的预设的曲线不该动：%d 行", len(got))
	}
	// 删不存在的预设：报不存在，不碰任何曲线数据。
	if _, _, err := st.DeleteTerminalLauncher(ctx, "h-1"); err == nil {
		t.Fatal("重复删除应报不存在")
	}
	if got := curveRows(t, st, "h-2"); len(got) != 2 {
		t.Errorf("删除失败不该动曲线：%d 行", len(got))
	}
}

func TestSDKCurveOrphanPruneAndDelete(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	l := okHeadless("alive", "活着的预设")
	l.Run.Engine = HeadlessEngineSDK
	if _, _, err := st.UpsertTerminalLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertSDKCurveBuckets(ctx, []model.SDKCurveBucket{bucket("alive", 1, 1, 1), bucket("ghost", 1, 1, 1), bucket("ghost", 2, 1, 1), bucket("ghost2", 1, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneOrphanSDKCurve(ctx)
	if err != nil || n != 3 {
		t.Fatalf("应删掉两个已不存在的预设的 3 个桶：n=%d err=%v", n, err)
	}
	if len(curveRows(t, st, "alive")) != 1 || len(curveRows(t, st, "ghost")) != 0 {
		t.Errorf("兜底清理结果不对")
	}
	if n, err := st.PruneOrphanSDKCurve(ctx); err != nil || n != 0 {
		t.Errorf("没有孤儿时什么都不删：n=%d err=%v", n, err)
	}
	// 单独按预设删。
	if _, err := st.UpsertSDKCurveBuckets(ctx, []model.SDKCurveBucket{bucket("alive", 2, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	if n, err := st.DeleteSDKCurve(ctx, "alive"); err != nil || n != 2 {
		t.Errorf("DeleteSDKCurve：n=%d err=%v", n, err)
	}
}

func TestSDKCurveBucketAverages(t *testing.T) {
	real := model.SDKCurveBucket{Samples: 4, RSSMaxMB: 300, RSSSumMB: 800, CPUSum: 60, CPUMax: 30}
	if got := real.AvgRSSMB(); got != 200 {
		t.Errorf("平均内存 = %v，想要 200", got)
	}
	if got := real.AvgCPU(); got != 15 {
		t.Errorf("平均 CPU = %v，想要 15", got)
	}
	carried := model.SDKCurveBucket{Samples: 0, RSSMaxMB: 300, RSSSumMB: 300, CPUSum: 12, CPUMax: 12}
	if carried.AvgRSSMB() != 300 || carried.AvgCPU() != 12 {
		t.Errorf("补齐桶的平均就是它自己的值：%v %v", carried.AvgRSSMB(), carried.AvgCPU())
	}
}
