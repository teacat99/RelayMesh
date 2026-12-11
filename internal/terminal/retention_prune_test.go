package terminal

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 手动清理 Hub 库里已结束的模型运行记录：先预览、带着预览的条数确认，服务端在事务里复核（#363 第一步）。

func previewPrune(t *testing.T, e *testEnv, days int) apiResult {
	t.Helper()
	res := e.call("GET", prunePreviewPath+"?older_than_days="+strconv.Itoa(days), nil, e.admin()...)
	if res.Status != http.StatusOK {
		t.Fatalf("预览 %d 天前: %d %s", days, res.Status, res.Raw)
	}
	return res
}

func confirmPrune(e *testEnv, cutoff any, expect any) apiResult {
	return e.call("POST", prunePath, map[string]any{"cutoff": cutoff, "expect_count": expect}, e.admin()...)
}

func TestRunPruneRoutesNeedUnlock(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	login := []string{"Authorization", humanAuth(testUser)}
	if res := e.call("GET", prunePreviewPath+"?older_than_days=7", nil, login...); res.Status != http.StatusForbidden || res.str("code") != "unlock_required" {
		t.Fatalf("预览没有解锁应 403: %d %s", res.Status, res.Raw)
	}
	body := map[string]any{"cutoff": e.clock.Now().Format(time.RFC3339Nano), "expect_count": 0}
	if res := e.call("POST", prunePath, body, login...); res.Status != http.StatusForbidden || res.str("code") != "unlock_required" {
		t.Fatalf("清理没有解锁应 403: %d %s", res.Status, res.Raw)
	}
}

func TestRunPrunePreviewRejectsBadDays(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	for _, raw := range []string{"", "-1", "abc", "1.5", strconv.Itoa(maxPruneDays + 1)} {
		res := e.call("GET", prunePreviewPath+"?older_than_days="+url.QueryEscape(raw), nil, e.admin()...)
		if res.Status != http.StatusBadRequest || res.str("code") != "bad_request" {
			t.Fatalf("older_than_days=%q 应 400: %d %s", raw, res.Status, res.Raw)
		}
	}
	for _, days := range []int{0, 1, maxPruneDays} {
		previewPrune(t, e, days)
	}
}

func TestRunPrunePreviewDescribesWhatWouldBeDeletedAndChangesNothing(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	seedRuns(t, e, retentionSeeds()...)

	res := previewPrune(t, e, 7)
	if res.Body["count"] != float64(3) || res.Body["sealed"] != float64(0) || res.Body["total"] != float64(6) || res.Body["active"] != float64(2) || res.Body["older_than_days"] != float64(7) {
		t.Fatalf("7 天前应有 3 条（共 6 条、其中 2 条没结束）: %s", res.Raw)
	}
	if res.Body["oldest"] == nil || res.Body["newest"] == nil {
		t.Fatalf("应带最早与最晚一条的时间: %s", res.Raw)
	}
	cutoff, err := time.Parse(time.RFC3339Nano, res.str("cutoff"))
	if err != nil {
		t.Fatalf("cutoff 应是 RFC3339 时间: %q %v", res.str("cutoff"), err)
	}
	if want := e.clock.Now().Add(-7 * oneDay); cutoff.Sub(want).Abs() > time.Second {
		t.Fatalf("cutoff 应是现在往前 7 天: %v 对 %v", cutoff, want)
	}

	// 30 天前没有已结束的；0 天前 = 所有已结束的（4 条），没结束的永远不算。
	if res = previewPrune(t, e, 30); res.Body["count"] != float64(0) || res.Body["oldest"] != nil {
		t.Fatalf("30 天前应是 0 条且没有最早时间: %s", res.Raw)
	}
	if res = previewPrune(t, e, 0); res.Body["count"] != float64(4) {
		t.Fatalf("0 天前应是全部 4 条已结束的: %s", res.Raw)
	}
	if ids := storedRunIDs(t, e); len(ids) != 6 {
		t.Fatalf("预览不应改任何数据: %v", ids)
	}
}

func TestRunPruneDeletesExactlyWhatWasPreviewedAndAudits(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	seedRuns(t, e, retentionSeeds()...)
	pv := previewPrune(t, e, 7)

	// 先读一次状态，让占用概况进入短期缓存（30 秒内不再重数）：清理之后返回的占用必须是重新数过的，而不是缓存里的旧数。
	st := e.call("GET", "/api/v1/terminal/status", nil, e.admin()...)
	if usage, _ := bodyMap(t, st, "run_storage")["usage"].(map[string]any); usage["total"] != float64(6) {
		t.Fatalf("清理前库里应有 6 条: %s", st.Raw)
	}

	res := confirmPrune(e, pv.str("cutoff"), pv.Body["count"])
	if res.Status != http.StatusOK || res.Body["deleted"] != float64(3) {
		t.Fatalf("按预览确认应删 3 条: %d %s", res.Status, res.Raw)
	}
	if ids := storedRunIDs(t, e); !sameIDs(ids, "fresh-d", "live-r", "wait-p") {
		t.Fatalf("只应删掉 3 条较老的已结束记录: %v", ids)
	}
	rs := bodyMap(t, res, "run_storage")
	if usage, _ := rs["usage"].(map[string]any); usage["total"] != float64(3) {
		t.Fatalf("返回的占用应已更新: %v", rs)
	}
	if d := auditDetails(e, EvRunPrune); len(d) != 1 || !hasDetailContaining(d, "deleted=3", "via=manual", "cutoff=") {
		t.Fatalf("应有 1 条清理审计: %v", d)
	}
	// 再确认一次同样的清理：已经没有了，条数对不上，一条不删。
	if res = confirmPrune(e, pv.str("cutoff"), pv.Body["count"]); res.Status != http.StatusConflict || res.str("code") != "prune_changed" || res.Body["count"] != float64(0) {
		t.Fatalf("重放同一个确认应 409 且当前条数为 0: %d %s", res.Status, res.Raw)
	}
}

func TestRunPruneRefusesWhenTheSetChangedSincePreview(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	seedRuns(t, e, retentionSeeds()...)
	pv := previewPrune(t, e, 7)

	// 预览之后又有一条老记录结束了：条数从 3 变成 4，必须重新预览，一条都不删。
	seedRuns(t, e, runSeed{"late-e", model.RunSucceeded, 12 * oneDay, true})
	res := confirmPrune(e, pv.str("cutoff"), pv.Body["count"])
	if res.Status != http.StatusConflict || res.str("code") != "prune_changed" || res.Body["count"] != float64(4) {
		t.Fatalf("应 409 prune_changed 且带回现在的 4 条: %d %s", res.Status, res.Raw)
	}
	if ids := storedRunIDs(t, e); len(ids) != 7 {
		t.Fatalf("条数对不上就一条都不能删: %v", ids)
	}
	if n := len(e.auditEvents(EvRunPrune)); n != 0 {
		t.Fatalf("没删就不应写审计: %d", n)
	}
	// 少报一条同样不行。
	if res = confirmPrune(e, pv.str("cutoff"), 2); res.Status != http.StatusConflict {
		t.Fatalf("少确认应 409: %d %s", res.Status, res.Raw)
	}

	// 重新预览（4 条）后确认才删。
	pv = previewPrune(t, e, 7)
	if pv.Body["count"] != float64(4) {
		t.Fatalf("重新预览应是 4 条: %s", pv.Raw)
	}
	if res = confirmPrune(e, pv.str("cutoff"), pv.Body["count"]); res.Status != http.StatusOK || res.Body["deleted"] != float64(4) {
		t.Fatalf("重新确认应删 4 条: %d %s", res.Status, res.Raw)
	}
}

func TestRunPruneRejectsBadRequests(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	seedRuns(t, e, retentionSeeds()...)
	pv := previewPrune(t, e, 7)
	future := e.clock.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)

	cases := []struct {
		name   string
		cutoff any
		expect any
		code   string
	}{
		{"缺少 expect_count", pv.str("cutoff"), nil, "bad_request"},
		{"expect_count 是负数", pv.str("cutoff"), -1, "bad_request"},
		{"缺少 cutoff", "", 3, "bad_cutoff"},
		{"cutoff 不是时间", "yesterday", 3, "bad_cutoff"},
		{"cutoff 晚于现在", future, 3, "bad_cutoff"},
	}
	for _, tc := range cases {
		res := confirmPrune(e, tc.cutoff, tc.expect)
		if res.Status != http.StatusBadRequest || res.str("code") != tc.code {
			t.Fatalf("%s: 应 400 %s: %d %s", tc.name, tc.code, res.Status, res.Raw)
		}
	}
	if ids := storedRunIDs(t, e); len(ids) != 6 {
		t.Fatalf("被拒绝的请求不应删任何记录: %v", ids)
	}
}

func TestRunPruneNeverDeletesRunsThatAreNotFinished(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	seedRuns(t, e, retentionSeeds()...)
	pv := previewPrune(t, e, 0)
	if pv.Body["count"] != float64(4) {
		t.Fatalf("0 天前应只算已结束的 4 条: %s", pv.Raw)
	}
	res := confirmPrune(e, pv.str("cutoff"), pv.Body["count"])
	if res.Status != http.StatusOK || res.Body["deleted"] != float64(4) {
		t.Fatalf("应删 4 条已结束的: %d %s", res.Status, res.Raw)
	}
	if ids := storedRunIDs(t, e); !sameIDs(ids, "live-r", "wait-p") {
		t.Fatalf("运行中与待批准的永远不删: %v", ids)
	}
}

// 预览是 0 条时确认 0 条是合法的：什么都不删，也不报错。
func TestRunPruneConfirmingZeroDeletesNothing(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	seedRuns(t, e, retentionSeeds()...)
	pv := previewPrune(t, e, 30)
	if pv.Body["count"] != float64(0) {
		t.Fatalf("30 天前应是 0 条: %s", pv.Raw)
	}
	res := confirmPrune(e, pv.str("cutoff"), 0)
	if res.Status != http.StatusOK || res.Body["deleted"] != float64(0) {
		t.Fatalf("确认 0 条应成功且不删任何记录: %d %s", res.Status, res.Raw)
	}
	if ids := storedRunIDs(t, e); len(ids) != 6 {
		t.Fatalf("不应删记录: %v", ids)
	}
}
