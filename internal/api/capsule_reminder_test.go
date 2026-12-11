package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 恢复胶囊提醒（#348）按工作流的接口：清单与单个判定、稍后提醒、提醒智能体、覆盖。

// capsuleTurnsOnly 把全局配置收窄成「只按轮数、n 轮到点、黄条打开」，方便精确造到点。
func capsuleTurnsOnly(t *testing.T, srv *Server, n int) {
	t.Helper()
	code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/notify/prefs", map[string]any{"capsule": map[string]any{
		"interval_on": false, "turns_on": true, "turns": n, "fixed_on": false, "event_on": false, "user_on": true,
	}})
	if code != http.StatusOK {
		t.Fatalf("设置全局配置失败：%d %s", code, raw)
	}
}

// capsuleSeed 给工作流造 n 轮进度。
func capsuleSeed(t *testing.T, st *store.Store, wf string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := st.CreateNoticeSession(context.Background(), store.CreateSessionInput{
			WorkflowID: wf, ProjectDirectory: "/proj", Title: "进度", Summary: "一步",
		}); err != nil {
			t.Fatalf("造会话失败：%v", err)
		}
	}
}

func capsuleReminderOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	r, ok := out["reminder"].(map[string]any)
	if !ok {
		t.Fatalf("响应里应有 reminder：%v", out)
	}
	return r
}

func TestCapsuleReminderAPIStatusAndList(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	capsuleTurnsOnly(t, srv, 2)
	capsuleSeed(t, st, "wf-a", 3)
	capsuleSeed(t, st, "wf-b", 1)

	// 单个判定。
	code, out, raw := ntfyCall(t, srv, http.MethodGet, "/api/v1/workflows/wf-a/capsule-reminder", nil)
	if code != http.StatusOK {
		t.Fatalf("GET：%d %s", code, raw)
	}
	r := capsuleReminderOf(t, out)
	if r["workflow_id"] != "wf-a" || r["status"] != "due" || r["user"] != true || r["agent"] != true || r["ntfy"] != false {
		t.Fatalf("3 轮、阈值 2：应到点，智能体与黄条出声、ntfy 没开：%s", raw)
	}
	facts, _ := r["facts"].(map[string]any)
	if facts["turns_since"] != float64(3) || facts["has_capsule"] != false {
		t.Fatalf("事实不对：%s", raw)
	}
	if txt, _ := r["user_text"].(string); !strings.Contains(txt, "要提醒智能体存一份吗？") || !strings.Contains(txt, "还没有恢复胶囊") {
		t.Fatalf("到点时应给出黄条文案：%s", raw)
	}
	if eff, _ := r["effective"].(map[string]any); eff["turns"] != float64(2) {
		t.Fatalf("应带上生效配置：%s", raw)
	}
	if _, has := r["override"]; has {
		t.Fatalf("没有覆盖时不该输出 override：%s", raw)
	}
	// 没到点的：没有 user_text。
	_, out, raw = ntfyCall(t, srv, http.MethodGet, "/api/v1/workflows/wf-b/capsule-reminder", nil)
	if r = capsuleReminderOf(t, out); r["status"] != "fresh" || r["user_text"] != nil || r["user"] != false {
		t.Fatalf("1 轮：应是 fresh、黄条不显示：%s", raw)
	}
	// 完全没有活动的工作流：idle，不是错误。
	code, out, raw = ntfyCall(t, srv, http.MethodGet, "/api/v1/workflows/wf-none/capsule-reminder", nil)
	if code != http.StatusOK || capsuleReminderOf(t, out)["status"] != "idle" {
		t.Fatalf("没有活动应是 idle：%d %s", code, raw)
	}

	// 清单：最近活跃的两个，到点的在前；未活动的不出现。
	code, out, raw = ntfyCall(t, srv, http.MethodGet, "/api/v1/capsule-reminders", nil)
	if code != http.StatusOK || out["enabled"] != true || out["window_days"] != float64(7) {
		t.Fatalf("清单：%d %s", code, raw)
	}
	items, _ := out["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("应只有两个活跃工作流：%s", raw)
	}
	first, second := items[0].(map[string]any), items[1].(map[string]any)
	if first["workflow_id"] != "wf-a" || first["status"] != "due" || second["workflow_id"] != "wf-b" || second["status"] != "fresh" {
		t.Fatalf("到点的应排在前面：%s", raw)
	}

	// 总开关关闭：清单仍列出，但都是 off。
	ntfyCall(t, srv, http.MethodPut, "/api/v1/notify/prefs", map[string]any{"capsule": map[string]any{"enabled": false}})
	_, out, raw = ntfyCall(t, srv, http.MethodGet, "/api/v1/capsule-reminders", nil)
	items, _ = out["items"].([]any)
	if out["enabled"] != false || len(items) != 2 || items[0].(map[string]any)["status"] != "off" {
		t.Fatalf("关闭总开关后应全部 off：%s", raw)
	}

	// 非法编号。
	if code, _, _ = ntfyCall(t, srv, http.MethodGet, "/api/v1/workflows/%20wf/capsule-reminder", nil); code != http.StatusBadRequest {
		t.Fatalf("带空白的编号应 400：%d", code)
	}
}

func TestCapsuleReminderAPISnooze(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	capsuleTurnsOnly(t, srv, 2)
	capsuleSeed(t, st, "wf-a", 3)
	events := listenSSE(t, srv)
	snooze := func(body any) (int, map[string]any, string) {
		return ntfyCall(t, srv, http.MethodPost, "/api/v1/workflows/wf-a/capsule-reminder/snooze", body)
	}

	code, out, raw := snooze(map[string]any{"minutes": 60})
	if code != http.StatusOK {
		t.Fatalf("snooze：%d %s", code, raw)
	}
	r := capsuleReminderOf(t, out)
	if r["hold"] != "snoozed" || r["user"] != false || r["agent"] != false {
		t.Fatalf("稍后提醒后应被静默、各渠道不出声：%s", raw)
	}
	long, _ := r["hold_until"].(string)
	if state, _ := r["state"].(map[string]any); state["snooze_until"] == nil {
		t.Fatalf("应记下静默到何时：%s", raw)
	}
	if !sawEvent(drainSSE(events), "capsule_reminder_changed") {
		t.Fatal("应广播 capsule_reminder_changed")
	}

	// 用户重新选一个更短的：以这次为准（不是只延长）。
	_, out, _ = snooze(map[string]any{"minutes": 5})
	short, _ := capsuleReminderOf(t, out)["hold_until"].(string)
	tLong, errLong := time.Parse(time.RFC3339Nano, long)
	tShort, errShort := time.Parse(time.RFC3339Nano, short)
	if errLong != nil || errShort != nil || !tShort.Before(tLong) {
		t.Fatalf("先选 60 分钟再选 5 分钟，静默应缩短到更早（不是只延长）：%q → %q", long, short)
	}
	_, out, _ = snooze(map[string]any{"minutes": 120})
	if capsuleReminderOf(t, out)["hold_until"] == short {
		t.Fatal("再选一个时间应以最新的为准")
	}

	// 今天不再提醒：静默到当地（配置时区）当天结束。
	code, out, raw = snooze(map[string]any{"until_end_of_day": true})
	if code != http.StatusOK || capsuleReminderOf(t, out)["hold"] != "snoozed" {
		t.Fatalf("until_end_of_day：%d %s", code, raw)
	}

	// 取消：minutes=0。
	code, out, raw = snooze(map[string]any{"minutes": 0})
	r = capsuleReminderOf(t, out)
	if code != http.StatusOK || r["hold"] != nil || r["status"] != "due" || r["user"] != true {
		t.Fatalf("minutes=0 应取消静默、恢复提醒：%d %s", code, raw)
	}

	// 参数校验：必须二选一、范围内；被拒绝的不改状态。
	for name, body := range map[string]any{
		"都没给":            map[string]any{},
		"两个都给":           map[string]any{"minutes": 5, "until_end_of_day": true},
		"负数":             map[string]any{"minutes": -1},
		"超过七天":           map[string]any{"minutes": 7*24*60 + 1},
		"until 为假且没有分钟数": map[string]any{"until_end_of_day": false},
		"类型不对":           map[string]any{"minutes": "60"},
	} {
		if code, _, raw := snooze(body); code != http.StatusBadRequest {
			t.Errorf("%s 应 400：%d %s", name, code, raw)
		}
	}
	if code, _, _ := snooze(map[string]any{"minutes": 7 * 24 * 60}); code != http.StatusOK {
		t.Error("正好七天应合法")
	}
	// 越界给的是「范围」提示（而不是别的校验顺带拦下）：负数与超过七天说的是同一句。
	for _, minutes := range []int{-1, 7*24*60 + 1} {
		if _, _, raw := snooze(map[string]any{"minutes": minutes}); !strings.Contains(raw, "0~10080") {
			t.Errorf("minutes=%d 应提示合法范围 0~10080：%s", minutes, raw)
		}
	}
}

// 「今天不再提醒」到当地当天结束：「当地」是配置里的时区（空才是服务器本地），不是 UTC。
func TestCapsuleReminderAPISnoozeEndOfDayUsesConfiguredZone(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Skipf("这台机器没有时区库：%v", err)
	}
	srv, st := newNtfyTestServer(t, nil)
	capsuleSeed(t, st, "wf-a", 3)
	code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/notify/prefs", map[string]any{"capsule": map[string]any{
		"interval_on": false, "turns_on": true, "turns": 2, "fixed_on": false, "event_on": false, "user_on": true,
		"timezone": "Asia/Kolkata",
	}})
	if code != http.StatusOK {
		t.Fatalf("设置时区失败：%d %s", code, raw)
	}
	nextMidnight := func(n time.Time) time.Time {
		n = n.In(loc)
		return time.Date(n.Year(), n.Month(), n.Day()+1, 0, 0, 0, 0, loc)
	}
	before := time.Now()
	code, out, raw := ntfyCall(t, srv, http.MethodPost, "/api/v1/workflows/wf-a/capsule-reminder/snooze", map[string]any{"until_end_of_day": true})
	after := time.Now()
	if code != http.StatusOK {
		t.Fatalf("until_end_of_day：%d %s", code, raw)
	}
	hold, _ := capsuleReminderOf(t, out)["hold_until"].(string)
	got, err := time.Parse(time.RFC3339Nano, hold)
	if err != nil {
		t.Fatalf("hold_until 不是时间：%q", hold)
	}
	if !got.Equal(nextMidnight(before)) && !got.Equal(nextMidnight(after)) {
		t.Fatalf("应静默到加尔各答（UTC+5:30）当天结束 %s，实际 %s", nextMidnight(before).UTC().Format(time.RFC3339), got.UTC().Format(time.RFC3339))
	}
}

func TestCapsuleReminderAPINudge(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	capsuleTurnsOnly(t, srv, 2)
	capsuleSeed(t, st, "wf-a", 3)
	events := listenSSE(t, srv)

	code, out, raw := ntfyCall(t, srv, http.MethodPost, "/api/v1/workflows/wf-a/capsule-reminder/nudge", nil)
	if code != http.StatusOK || out["delivered"] != "queued" {
		t.Fatalf("没有在等回复的轮次时应排进收件箱：%d %s", code, raw)
	}
	// 收件箱里是以用户名义的提醒，写明现状与怎么存。
	items, _ := inboxItems(t, srv, "wf-a")
	if len(items) != 1 {
		t.Fatalf("收件箱应有一条：%+v", items)
	}
	text, _ := items[0]["response_text"].(string)
	for _, want := range []string{"【恢复胶囊提醒】", "这个会话还没有恢复胶囊", `workflow_context(action: "checkpoint_save")`, "保存完不用特意回复"} {
		if !strings.Contains(text, want) {
			t.Errorf("提醒正文缺少 %q：%s", want, text)
		}
	}
	// 记下已提醒、并静默一个冷却周期（黄条先收起来）。
	r := capsuleReminderOf(t, out)
	state, _ := r["state"].(map[string]any)
	if state["agent_at"] == nil || state["snooze_until"] == nil || r["hold"] != "snoozed" || r["user"] != false {
		t.Fatalf("提醒后应记冷却并静默：%s", raw)
	}
	if !sawEvent(drainSSE(events), "capsule_reminder_changed") {
		t.Fatal("应广播 capsule_reminder_changed")
	}

	// 没有任何活动的工作流：没有可提醒的对象。
	if code, _, raw := ntfyCall(t, srv, http.MethodPost, "/api/v1/workflows/wf-ghost/capsule-reminder/nudge", nil); code != http.StatusNotFound {
		t.Fatalf("没有活动应 404：%d %s", code, raw)
	}
	if items, _ := inboxItems(t, srv, "wf-ghost"); len(items) != 0 {
		t.Fatalf("404 时不该往收件箱里塞东西：%+v", items)
	}
	if code, _, _ := ntfyCall(t, srv, http.MethodPost, "/api/v1/workflows/%20wf/capsule-reminder/nudge", nil); code != http.StatusBadRequest {
		t.Fatalf("非法编号应 400：%d", code)
	}
}

func TestCapsuleReminderAPIOverride(t *testing.T) {
	srv, st := newNtfyTestServer(t, nil)
	capsuleTurnsOnly(t, srv, 2)
	capsuleSeed(t, st, "wf-a", 3)
	events := listenSSE(t, srv)
	put := func(wf string, body any) (int, map[string]any, string) {
		return ntfyCall(t, srv, http.MethodPut, "/api/v1/workflows/"+wf+"/capsule-reminder/override", body)
	}

	// 这个工作流单独把轮数阈值提到 50：不再到点；全局不变。
	code, out, raw := put("wf-a", map[string]any{"turns": 50})
	if code != http.StatusOK {
		t.Fatalf("PUT override：%d %s", code, raw)
	}
	r := capsuleReminderOf(t, out)
	ov, _ := r["override"].(map[string]any)
	if r["status"] != "fresh" || ov["turns"] != float64(50) {
		t.Fatalf("覆盖后应不再到点并回显覆盖：%s", raw)
	}
	if eff, _ := r["effective"].(map[string]any); eff["turns"] != float64(50) {
		t.Fatalf("生效配置应是覆盖后的：%s", raw)
	}
	seen := drainSSE(events)
	if !sawEvent(seen, "notify_prefs_updated") || !sawEvent(seen, "capsule_reminder_changed") {
		t.Fatalf("覆盖应广播偏好与提醒两个事件：%v", seen)
	}
	_, prefsOut, _ := ntfyCall(t, srv, http.MethodGet, "/api/v1/notify/prefs", nil)
	if ovs, _ := notifyPrefsOf(t, prefsOut)["capsule_overrides"].(map[string]any); ovs["wf-a"] == nil {
		t.Fatalf("偏好里应出现 capsule_overrides：%v", prefsOut)
	}

	// 整体替换而不是合并：再 PUT 一个别的字段，旧的 turns 不再保留。
	_, out, raw = put("wf-a", map[string]any{"agent_on": false})
	r = capsuleReminderOf(t, out)
	ov, _ = r["override"].(map[string]any)
	if ov["agent_on"] != false || ov["turns"] != nil || r["status"] != "due" || r["agent"] != false {
		t.Fatalf("PUT 应整体替换覆盖（turns 回到全局的 2，智能体渠道关）：%s", raw)
	}

	// 越界 / 未知字段 / 类型不对：400，不改已有覆盖。
	for name, body := range map[string]any{
		"轮数太小": map[string]any{"turns": 1},
		"间隔太小": map[string]any{"interval_minutes": 5},
		"间隔太大": map[string]any{"interval_minutes": 100000},
		"类型不对": map[string]any{"user_on": "yes"},
	} {
		if code, _, raw := put("wf-a", body); code != http.StatusBadRequest {
			t.Errorf("%s 应 400：%d %s", name, code, raw)
		}
	}
	_, out, _ = ntfyCall(t, srv, http.MethodGet, "/api/v1/workflows/wf-a/capsule-reminder", nil)
	if ov, _ := capsuleReminderOf(t, out)["override"].(map[string]any); ov["agent_on"] != false {
		t.Fatalf("被拒绝的请求不该改动已有覆盖：%v", out)
	}

	// 空对象 = 清除；DELETE 也清除（没有覆盖时同样成功）。
	_, out, raw = put("wf-a", map[string]any{})
	if r = capsuleReminderOf(t, out); r["override"] != nil || r["agent"] != true {
		t.Fatalf("空对象应清除覆盖：%s", raw)
	}
	put("wf-a", map[string]any{"user_on": false})
	for i := 0; i < 2; i++ {
		code, out, raw = ntfyCall(t, srv, http.MethodDelete, "/api/v1/workflows/wf-a/capsule-reminder/override", nil)
		if code != http.StatusOK || capsuleReminderOf(t, out)["override"] != nil {
			t.Fatalf("DELETE（第 %d 次）：%d %s", i+1, code, raw)
		}
	}
	_, prefsOut, _ = ntfyCall(t, srv, http.MethodGet, "/api/v1/notify/prefs", nil)
	if _, has := notifyPrefsOf(t, prefsOut)["capsule_overrides"]; has {
		t.Fatalf("清除后偏好里不该再有 capsule_overrides：%v", prefsOut)
	}
	if code, _, _ := put("%20wf", map[string]any{"turns": 5}); code != http.StatusBadRequest {
		t.Fatalf("非法编号应 400：%d", code)
	}
}

func TestCapsuleReminderListIsHeavyGET(t *testing.T) {
	if !isHeavyGETRoute("/api/v1/capsule-reminders") {
		t.Fatal("设置页清单要逐个工作流现算事实，应在重 GET 白名单里")
	}
	if isHeavyGETRoute("/api/v1/workflows/:workflow_id/capsule-reminder") {
		t.Fatal("会话页黄条读的单个判定是轻量请求，不该进重道")
	}
}
