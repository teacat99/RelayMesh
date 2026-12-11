package terminal

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「记录与保留」可以在界面里改（#363 第一步，只涉及 Hub）：
//   - 终端记录与模型运行记录的保留天数（界面设置优先于环境变量，null 恢复默认）；
//   - 记录加密开关（运行期切换，关闭后旧密文仍能读）；
//   - 手动清理 Hub 库里已结束的运行记录（先预览、带着预览的条数确认，服务端在事务里复核）。

const (
	retentionDaysPath = "/api/v1/terminal/prefs/retention-days"
	recordEncryptPath = "/api/v1/terminal/prefs/record-encrypt"
	prunePreviewPath  = "/api/v1/terminal/run-records/prune-preview"
	prunePath         = "/api/v1/terminal/run-records/prune"
	oneDay            = 24 * time.Hour
)

func bodyMap(t *testing.T, res apiResult, key string) map[string]any {
	t.Helper()
	m, _ := res.Body[key].(map[string]any)
	if m == nil {
		t.Fatalf("响应应带 %s: %d %s", key, res.Status, res.Raw)
	}
	return m
}

type runSeed struct {
	id    string
	state string
	age   time.Duration // 创建时间距「现在」多久；已结束的在创建 1 秒后结束
	ended bool
}

// seedRuns 往库里直接写运行记录（时间相对测试的假时钟）。
func seedRuns(t *testing.T, e *testEnv, seeds ...runSeed) {
	t.Helper()
	now := e.clock.Now()
	for _, s := range seeds {
		created := now.Add(-s.age).Truncate(time.Second)
		if err := e.store.CreateTerminalRun(context.Background(), runRow(s.id, s.state, s.ended, created)); err != nil {
			t.Fatalf("写入运行记录 %s: %v", s.id, err)
		}
	}
}

func storedRunIDs(t *testing.T, e *testEnv) map[string]bool {
	t.Helper()
	rows, err := e.store.ListTerminalRuns(context.Background(), store.RunFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range rows {
		ids[r.RunID] = true
	}
	return ids
}

func sameIDs(got map[string]bool, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, id := range want {
		if !got[id] {
			return false
		}
	}
	return true
}

// retentionSeeds：3 条较老的已结束记录（20 / 15 / 9 天前）、1 条新的（2 天前），再加 2 条老的但没结束的（运行中、待批准）。
func retentionSeeds() []runSeed {
	return []runSeed{
		{"old-a", model.RunSucceeded, 20 * oneDay, true},
		{"old-b", model.RunFailed, 15 * oneDay, true},
		{"old-c", model.RunSucceeded, 9 * oneDay, true},
		{"fresh-d", model.RunSucceeded, 2 * oneDay, true},
		{"live-r", model.RunRunning, 20 * oneDay, false},
		{"wait-p", model.RunAwaitingApproval, 20 * oneDay, false},
	}
}

func auditDetails(e *testEnv, event string) []string {
	var out []string
	for _, l := range e.auditEvents(event) {
		out = append(out, l.Detail)
	}
	return out
}

func hasDetailContaining(details []string, parts ...string) bool {
	for _, d := range details {
		ok := true
		for _, p := range parts {
			if !strings.Contains(d, p) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func policyPushes(a *fakeAgent) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.policies)
}

// ---------- 保留天数 ----------

func TestRetentionDaysNeedsUnlockAndRejectsBadValues(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	login := []string{"Authorization", humanAuth(testUser)}
	if res := e.call("PUT", retentionDaysPath, map[string]any{"record_days": 30}, login...); res.Status != http.StatusForbidden || res.str("code") != "unlock_required" {
		t.Fatalf("没有解锁不应能修改: %d %s", res.Status, res.Raw)
	}
	hdr := e.admin()
	bad := []map[string]any{
		{},
		{"record_days": -1},
		{"record_days": store.MaxRecordDays + 1},
		{"record_days": "abc"},
		{"record_days": 1.5},
		{"record_days": true},
		{"run_days": 0},
		{"run_days": -3},
		{"run_days": store.MaxRunDays + 1},
		{"run_days": "7"},
		// 一项合法、一项不合法：整体拒绝，合法的那项也不能生效。
		{"record_days": 30, "run_days": 0},
	}
	for _, body := range bad {
		res := e.call("PUT", retentionDaysPath, body, hdr...)
		if res.Status != http.StatusBadRequest || res.str("code") != "bad_prefs" {
			t.Fatalf("%v 应 400 bad_prefs: %d %s", body, res.Status, res.Raw)
		}
	}
	p := prefsOf(t, e)
	if p["record_days"] != nil || p["run_days"] != nil {
		t.Fatalf("被拒绝的修改不应生效: %v", p)
	}
	if n := len(e.auditEvents(EvRecordPolicy)) + len(e.auditEvents(EvRunRetention)); n != 0 {
		t.Fatalf("被拒绝的修改不应写审计: %d", n)
	}
}

func TestRecordDaysPrefOverridesEnvIsPushedAuditedAndRestorable(t *testing.T) {
	e := newTestEnv(t, func(o *Options, _ *testEnv) { o.RecordRetentionDays = 90 })
	meta := testMeta("days-host")
	a := e.enrollAgent(meta, "")
	if p := approvedPolicy(a); p.RecRetentionDays != 90 {
		t.Fatalf("没设置时应沿用环境变量的 90 天: %+v", p)
	}
	hdr := e.admin()
	put := func(body map[string]any) apiResult {
		t.Helper()
		res := e.call("PUT", retentionDaysPath, body, hdr...)
		if res.Status != http.StatusOK {
			t.Fatalf("PUT %v: %d %s", body, res.Status, res.Raw)
		}
		return res
	}

	res := put(map[string]any{"record_days": 30})
	ret := bodyMap(t, res, "retention")
	if ret["record_days"] != float64(30) || ret["record_days_source"] != "ui" || ret["record_days_default"] != float64(90) {
		t.Fatalf("设置 30 天后: %v", ret)
	}
	if bodyMap(t, res, "prefs")["record_days"] != float64(30) {
		t.Fatalf("偏好应带 record_days=30: %s", res.Raw)
	}
	eventually(t, 2*time.Second, "在线主机收到 30 天", func() bool {
		p, ok := lastPolicy(a)
		return ok && p.RecRetentionDays == 30
	})
	if d := auditDetails(e, EvRecordPolicy); len(d) != 1 || d[0] != "record_days=30" {
		t.Fatalf("应有 1 条审计 record_days=30: %v", d)
	}

	// 重复提交同一个值：不再审计、不再下发。
	pushed := policyPushes(a)
	put(map[string]any{"record_days": 30})
	if n := len(e.auditEvents(EvRecordPolicy)); n != 1 {
		t.Fatalf("重复设置不应再审计: %d", n)
	}
	if got := policyPushes(a); got != pushed {
		t.Fatalf("重复设置不应再下发策略: %d → %d", pushed, got)
	}

	// 显式的 0（不额外限制）与「没设置」不同：前者覆盖环境变量的 90。
	res = put(map[string]any{"record_days": 0})
	ret = bodyMap(t, res, "retention")
	if ret["record_days"] != float64(0) || ret["record_days_source"] != "ui" {
		t.Fatalf("显式 0 应覆盖环境变量: %v", ret)
	}
	if bodyMap(t, res, "prefs")["record_days"] != float64(0) {
		t.Fatalf("偏好里的 0 应保留（不是未设置）: %s", res.Raw)
	}
	eventually(t, 2*time.Second, "在线主机收到「不额外限制」", func() bool {
		p, ok := lastPolicy(a)
		return ok && p.RecRetentionDays == 0 && p.Terminal
	})

	// null 恢复默认：回到环境变量的 90。
	res = put(map[string]any{"record_days": nil})
	ret = bodyMap(t, res, "retention")
	if ret["record_days"] != float64(90) || ret["record_days_source"] != "env" {
		t.Fatalf("恢复默认应回到环境变量: %v", ret)
	}
	if bodyMap(t, res, "prefs")["record_days"] != nil {
		t.Fatalf("恢复默认后偏好应是未设置: %s", res.Raw)
	}
	eventually(t, 2*time.Second, "在线主机收到 90 天", func() bool {
		p, ok := lastPolicy(a)
		return ok && p.RecRetentionDays == 90
	})
	d := auditDetails(e, EvRecordPolicy)
	if len(d) != 3 || !hasDetailContaining(d, "record_days=30") || !hasDetailContaining(d, "record_days=0") || !hasDetailContaining(d, "record_days=default") {
		t.Fatalf("三次真实变化应各有 1 条审计: %v", d)
	}

	// 重连的 welcome 取偏好，而不是环境变量。
	put(map[string]any{"record_days": 14})
	a.close()
	eventually(t, 2*time.Second, "离线", func() bool { return e.hub.onlineAgent(a.code) == nil })
	b := e.connectEnabled(a.priv, meta)
	if p := b.welcome.Policy; p.RecRetentionDays != 14 {
		t.Fatalf("重连的 welcome 应带偏好里的 14 天: %+v", p)
	}
}

func TestRecordDaysPrefDrivesTheSessionIndexKeep(t *testing.T) {
	e := newTestEnv(t)
	before := bodyMap(t, e.call("GET", "/api/v1/terminal/status", nil, "Authorization", humanAuth(testUser)), "retention")
	defaultIndex, _ := before["index_days"].(float64)
	if defaultIndex <= 3 {
		t.Fatalf("默认的清单保留期应大于 3 天，本测试才有意义: %v", before)
	}
	res := e.call("PUT", retentionDaysPath, map[string]any{"record_days": 3}, e.admin()...)
	if res.Status != http.StatusOK {
		t.Fatalf("设置: %d %s", res.Status, res.Raw)
	}
	if got := bodyMap(t, res, "retention")["index_days"]; got != float64(3) {
		t.Fatalf("已结束会话清单的保留期应取更短的 3 天: %v", got)
	}
	res = e.call("PUT", retentionDaysPath, map[string]any{"record_days": nil}, e.admin()...)
	if got := bodyMap(t, res, "retention")["index_days"]; got != defaultIndex {
		t.Fatalf("恢复默认后应回到 %v: %v", defaultIndex, got)
	}
}

func TestRetentionDaysAbsentMeansUnchangedAndNullRestoresDefault(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	hdr := e.admin()
	put := func(body map[string]any) map[string]any {
		t.Helper()
		res := e.call("PUT", retentionDaysPath, body, hdr...)
		if res.Status != http.StatusOK {
			t.Fatalf("PUT %v: %d %s", body, res.Status, res.Raw)
		}
		return bodyMap(t, res, "retention")
	}

	ret := put(map[string]any{"record_days": 14, "run_days": 21})
	if ret["record_days"] != float64(14) || ret["run_days"] != float64(21) || ret["record_days_source"] != "ui" || ret["run_days_source"] != "ui" {
		t.Fatalf("两项一起设置: %v", ret)
	}
	// 模型执行页的状态里的保留天数也跟着变（它们都从同一个出口取值）。
	if st := e.call("GET", "/api/v1/terminal/exec/status", nil, "Authorization", humanAuth(testUser)); st.Body["retention_days"] != float64(21) {
		t.Fatalf("exec 状态里的保留天数应是 21: %d %s", st.Status, st.Raw)
	}
	// 只写 run_days：没写的 record_days 保持不变。
	ret = put(map[string]any{"run_days": 45})
	if ret["record_days"] != float64(14) || ret["run_days"] != float64(45) {
		t.Fatalf("没写的项不应变化: %v", ret)
	}
	// 只把 record_days 恢复默认：run_days 保持。
	ret = put(map[string]any{"record_days": nil})
	if ret["record_days"] != float64(0) || ret["record_days_source"] != "env" || ret["run_days"] != float64(45) || ret["run_days_source"] != "ui" {
		t.Fatalf("null 只恢复自己那一项: %v", ret)
	}
	ret = put(map[string]any{"run_days": nil})
	if ret["run_days"] != float64(store.DefaultRunDays) || ret["run_days_source"] != "env" || ret["run_days_default"] != float64(store.DefaultRunDays) {
		t.Fatalf("run_days 恢复默认 30 天: %v", ret)
	}
}

func TestShorteningRunRetentionAsksForConfirmationThenPrunesOnlyFinishedRuns(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	seedRuns(t, e, retentionSeeds()...)
	hdr := e.admin()
	put := func(body map[string]any) apiResult {
		t.Helper()
		return e.call("PUT", retentionDaysPath, body, hdr...)
	}

	// 改成 7 天会让 3 条已结束的进入清理范围：先拒绝，把条数与范围带回去，什么都不保存。
	res := put(map[string]any{"run_days": 7})
	if res.Status != http.StatusConflict || res.str("code") != "prune_confirm_required" || res.Body["would_delete"] != float64(3) || res.Body["run_days"] != float64(7) {
		t.Fatalf("应 409 并要求确认 3 条: %d %s", res.Status, res.Raw)
	}
	if res.str("cutoff") == "" || res.Body["oldest"] == nil || res.Body["newest"] == nil {
		t.Fatalf("应带回截止时间与最早最晚: %s", res.Raw)
	}
	if p := prefsOf(t, e); p["run_days"] != nil {
		t.Fatalf("没确认就不应保存: %v", p)
	}
	if n := len(e.auditEvents(EvRunRetention)); n != 0 {
		t.Fatalf("没确认就不应写审计: %d", n)
	}
	if ids := storedRunIDs(t, e); len(ids) != 6 {
		t.Fatalf("没确认就不应删任何记录: %v", ids)
	}

	// 少确认 / 多确认一条都不行：必须与服务端现算的条数一致。
	for _, wrong := range []int{1, 2, 4} {
		res = put(map[string]any{"run_days": 7, "confirm_prune": wrong})
		if res.Status != http.StatusConflict || res.str("code") != "prune_confirm_required" {
			t.Fatalf("确认 %d 条（实际 3 条）应仍然 409: %d %s", wrong, res.Status, res.Raw)
		}
	}
	if ids := storedRunIDs(t, e); len(ids) != 6 {
		t.Fatalf("确认的条数不对就不应删任何记录: %v", ids)
	}

	// 带着正确的条数确认：保存新天数并立刻清理，只删已结束的；运行中与待批准的永远不动。
	res = put(map[string]any{"run_days": 7, "confirm_prune": 3})
	if res.Status != http.StatusOK || res.Body["pruned"] != float64(3) {
		t.Fatalf("确认后应保存并清理 3 条: %d %s", res.Status, res.Raw)
	}
	if ids := storedRunIDs(t, e); !sameIDs(ids, "fresh-d", "live-r", "wait-p") {
		t.Fatalf("只应删掉 3 条较老的已结束记录: %v", ids)
	}
	ret := bodyMap(t, res, "retention")
	if ret["run_days"] != float64(7) || ret["run_days_source"] != "ui" {
		t.Fatalf("新天数应已生效: %v", ret)
	}
	rs := bodyMap(t, res, "run_storage")
	if usage, _ := rs["usage"].(map[string]any); usage["total"] != float64(3) {
		t.Fatalf("占用应已更新: %v", rs)
	}
	if d := auditDetails(e, EvRunRetention); len(d) != 1 || d[0] != "run_days=7 would_prune=3" {
		t.Fatalf("应有 1 条保留期审计: %v", d)
	}
	if d := auditDetails(e, EvRunPrune); len(d) != 1 || !hasDetailContaining(d, "deleted=3", "via=retention") {
		t.Fatalf("应有 1 条清理审计（途径 retention）: %v", d)
	}

	// 重复提交同一个值：不再审计、不再清理。
	res = put(map[string]any{"run_days": 7})
	if res.Status != http.StatusOK || res.Body["pruned"] != nil {
		t.Fatalf("重复设置同一个值: %d %s", res.Status, res.Raw)
	}
	if n := len(e.auditEvents(EvRunRetention)) + len(e.auditEvents(EvRunPrune)); n != 2 {
		t.Fatalf("重复设置不应再写审计: %d", n)
	}
	// 放长不需要确认；恢复默认（30 天）比 60 短，但已经没有超过 30 天的已结束记录，也不需要确认。
	for _, body := range []map[string]any{{"run_days": 60}, {"run_days": nil}} {
		res = put(body)
		if res.Status != http.StatusOK || res.Body["pruned"] != nil {
			t.Fatalf("%v 不应要求确认也不应清理: %d %s", body, res.Status, res.Raw)
		}
	}
	if ids := storedRunIDs(t, e); !sameIDs(ids, "fresh-d", "live-r", "wait-p") {
		t.Fatalf("放长与恢复默认不应删记录: %v", ids)
	}
}

// 放长不是「改短」：哪怕库里已经有比新天数还老的已结束记录，也不用确认、不立刻清理（留给每天的定时清理）。
func TestLengtheningRunRetentionNeverAsksForConfirmationOrPrunes(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	seedRuns(t, e, runSeed{"ancient", model.RunSucceeded, 100 * oneDay, true})
	res := e.call("PUT", retentionDaysPath, map[string]any{"run_days": 60}, e.admin()...)
	if res.Status != http.StatusOK || res.Body["pruned"] != nil || res.Body["prune_deferred"] != nil {
		t.Fatalf("放长不应要求确认也不应清理: %d %s", res.Status, res.Raw)
	}
	if ids := storedRunIDs(t, e); !sameIDs(ids, "ancient") {
		t.Fatalf("放长不应删记录: %v", ids)
	}
}

// 提交同一个天数不是「改短」：之后又出现了比它还老的已结束记录（比如时钟走过了），也不用确认。
func TestResubmittingTheSameRunRetentionNeedsNoConfirmation(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	hdr := e.admin()
	if res := e.call("PUT", retentionDaysPath, map[string]any{"run_days": 7}, hdr...); res.Status != http.StatusOK {
		t.Fatalf("设置 7 天: %d %s", res.Status, res.Raw)
	}
	seedRuns(t, e, runSeed{"aged", model.RunSucceeded, 10 * oneDay, true})
	res := e.call("PUT", retentionDaysPath, map[string]any{"run_days": 7}, hdr...)
	if res.Status != http.StatusOK || res.Body["pruned"] != nil {
		t.Fatalf("同一个天数不应要求确认: %d %s", res.Status, res.Raw)
	}
	if ids := storedRunIDs(t, e); !sameIDs(ids, "aged") {
		t.Fatalf("同一个天数不应删记录: %v", ids)
	}
}
