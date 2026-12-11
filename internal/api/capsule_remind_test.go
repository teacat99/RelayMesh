package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/capsule"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/notify"
)

// 恢复胶囊提醒里给用户看的两个渠道（#348）：后台扫描 → 黄条的 SSE 变化事件 / 通知闸 → ntfy。
// 判定本身由 capsule 包的表驱动测试覆盖，这里验证真实装配下的这条链路与它的几个取舍：
// 默认零成本、闸真的放行才记冷却、免打扰挡住的下一遍补发、会话静音、一遍的上限、不与同会话的 Agent 文本合并。

type capsuleRig struct {
	*gateRig
	r    *capsuleReminder
	base time.Time
}

func newCapsuleRig(t *testing.T) *capsuleRig {
	t.Helper()
	g := newGateRig(t)
	r := g.srv.capsuleRemind
	rig := &capsuleRig{gateRig: g, r: r, base: time.Now()}
	r.now = func() time.Time { return rig.base }
	return rig
}

// at 把「现在」设成 base 之后 d。
func (c *capsuleRig) at(d time.Duration) { c.r.now = func() time.Time { return c.base.Add(d) } }

// scan 以当前设定的「现在」扫一遍，返回这一遍推出的 ntfy 条数。
func (c *capsuleRig) scan() int {
	c.t.Helper()
	return c.r.scan(context.Background())
}

// seed 给工作流造 n 轮进度。
func (c *capsuleRig) seed(wf string, n int) {
	c.t.Helper()
	capsuleSeed(c.t, c.st, wf, n)
}

// configure 打开「按轮数 2 轮到点」，并按需打开黄条 / ntfy。
func (c *capsuleRig) configure(user, ntfyOn bool) {
	c.t.Helper()
	c.setPrefs(map[string]any{"capsule": map[string]any{
		"interval_on": false, "turns_on": true, "turns": 2, "fixed_on": false, "event_on": false,
		"user_on": user, "ntfy_on": ntfyOn,
	}})
	drainSSE(c.events)
}

// changes 取出（并清空）目前收到的 capsule_reminder_changed 事件的载荷文本。
func (c *capsuleRig) changes() []string {
	var out []string
	for _, m := range drainSSE(c.events) {
		if strings.HasPrefix(m, "event: capsule_reminder_changed\n") {
			out = append(out, m)
		}
	}
	return out
}

func TestCapsuleRemindDefaultConfigIsFree(t *testing.T) {
	c := newCapsuleRig(t)
	c.seed("wf-a", 5) // 默认：轮数 8 才到点，而且黄条与 ntfy 都没开
	if n := c.scan(); n != 0 {
		t.Fatalf("默认配置下不该推送：%d", n)
	}
	c.configure(false, false) // 规则到点，但两个给用户的渠道都关着：同样不扫
	if n := c.scan(); n != 0 {
		t.Fatalf("两个渠道都关着不该推送：%d", n)
	}
	c.expectQuiet("渠道都关着")
	if c.st.CapsuleTracker().Len() != 0 {
		t.Fatal("没出过声就不该留下状态")
	}
}

func TestCapsuleRemindNtfyOnceThenCooldown(t *testing.T) {
	c := newCapsuleRig(t)
	c.configure(false, true)
	c.seed("wf-a", 3)

	if n := c.scan(); n != 1 {
		t.Fatalf("到点应推一条：%d", n)
	}
	posts := c.fake.waitFor(t, 1)
	body := posts[0].Body
	if title, _ := body["title"].(string); title == "" || body["priority"] != float64(2) {
		t.Fatalf("应有标题、优先级取类型表里的 2 级：%v", body)
	}
	if msg, _ := body["message"].(string); !strings.Contains(msg, "恢复胶囊") {
		t.Fatalf("正文应说明恢复胶囊：%v", body)
	}
	if tags, _ := body["tags"].([]any); len(tags) != 1 || tags[0] != "pill" {
		t.Fatalf("标签应是 pill：%v", body)
	}
	if click, _ := body["click"].(string); !strings.Contains(click, "wf=wf-a") {
		t.Fatalf("点开应直达这个会话：%v", body)
	}
	if got := c.st.CapsuleTracker().Get("wf-a"); got.NtfyAt.IsZero() || !got.AgentAt.IsZero() {
		t.Fatalf("应只记 ntfy 渠道的冷却：%+v", got)
	}
	if got := c.notifies(); len(got) != 0 {
		t.Fatalf("这一类只有 ntfy 通道，浏览器不该弹通知：%+v", got)
	}

	// 冷却中：再扫不重复；冷却（默认 30 分钟）过后仍没存才再推。
	c.at(10 * time.Minute)
	if n := c.scan(); n != 0 {
		t.Fatalf("冷却中不该重复：%d", n)
	}
	c.at(31 * time.Minute)
	if n := c.scan(); n != 1 {
		t.Fatalf("冷却过后仍没存应再推：%d", n)
	}
	c.fake.waitFor(t, 2)
}

func TestCapsuleRemindDNDDefersAndMuteSilences(t *testing.T) {
	c := newCapsuleRig(t)
	c.configure(false, true)
	c.seed("wf-a", 3)

	// 免打扰：闸不放行，不推也不记冷却；免打扰结束后的下一遍补发。
	c.setPrefs(map[string]any{"dnd": true})
	if n := c.scan(); n != 0 {
		t.Fatalf("免打扰中不该推：%d", n)
	}
	if !c.st.CapsuleTracker().Get("wf-a").NtfyAt.IsZero() {
		t.Fatal("没推出去就不该记冷却，否则免打扰结束后会被冷却挡住")
	}
	c.expectQuiet("免打扰")
	c.setPrefs(map[string]any{"dnd": false})
	c.at(time.Minute) // 事件编号含扫描时刻（同一时刻的重复事件会被闸当成重放），真实的下一遍总是晚一个间隔
	if n := c.scan(); n != 1 {
		t.Fatalf("免打扰结束后应补发：%d", n)
	}
	c.fake.waitFor(t, 1)

	// 会话静音：这个会话不再被推，别的会话照推。
	c.at(time.Hour)
	c.seed("wf-b", 3)
	c.setConversation("wf:wf-a", "muted")
	if n := c.scan(); n != 1 {
		t.Fatalf("wf-a 静音，只有 wf-b 该推：%d", n)
	}
	posts := c.fake.waitFor(t, 2)
	if len(posts) != 2 {
		t.Fatalf("应共 2 条：%d", len(posts))
	}
}

func TestCapsuleRemindSnoozedAndSaved(t *testing.T) {
	c := newCapsuleRig(t)
	c.configure(false, true)
	c.seed("wf-a", 3)
	c.st.CapsuleTracker().SetSnooze("wf-a", c.base.Add(2*time.Hour), c.base)
	if n := c.scan(); n != 0 {
		t.Fatalf("稍后提醒期间不该推：%d", n)
	}
	c.expectQuiet("静默")

	// 静默过后仍到点；保存了胶囊就不再到点。
	c.at(3 * time.Hour)
	cp := &model.WorkflowCheckpoint{WorkflowID: "wf-a", ContentJSON: "{}", CreatedAt: c.base.Add(3*time.Hour - time.Minute)}
	if err := c.st.SaveCheckpoint(context.Background(), cp); err != nil {
		t.Fatal(err)
	}
	if n := c.scan(); n != 0 {
		t.Fatalf("刚保存过胶囊，轮数从 0 起算，不该推：%d", n)
	}
}

func TestCapsuleRemindBarTransitions(t *testing.T) {
	c := newCapsuleRig(t)
	c.configure(true, false) // 只开黄条
	c.seed("wf-a", 3)

	if n := c.scan(); n != 0 {
		t.Fatalf("只开黄条不该推 ntfy：%d", n)
	}
	got := c.changes()
	if len(got) != 1 || !strings.Contains(got[0], `"workflow_id":"wf-a"`) || !strings.Contains(got[0], `"due":true`) {
		t.Fatalf("进入「该显示」应广播一次：%v", got)
	}
	// 没变化不再广播。
	c.scan()
	if got := c.changes(); len(got) != 0 {
		t.Fatalf("状态没变不该重复广播：%v", got)
	}
	// 被「稍后提醒」收起来：广播离开。
	c.st.CapsuleTracker().SetSnooze("wf-a", c.base.Add(time.Hour), c.base)
	c.scan()
	got = c.changes()
	if len(got) != 1 || !strings.Contains(got[0], `"due":false`) {
		t.Fatalf("被静默应广播离开：%v", got)
	}
	// 静默结束又到点：再广播进入。
	c.at(2 * time.Hour)
	c.scan()
	if got = c.changes(); len(got) != 1 || !strings.Contains(got[0], `"due":true`) {
		t.Fatalf("静默结束应再次进入：%v", got)
	}
	// 关掉黄条：之前显示着的要收起来（页面据此隐藏）。
	c.configure(false, false)
	c.scan()
	if got = c.changes(); len(got) != 1 || !strings.Contains(got[0], `"due":false`) {
		t.Fatalf("关掉渠道应广播离开：%v", got)
	}
}

// 只扫最近 capsuleScanWindow 内有活动的会话：更久没动静的不会每分钟被算一遍，也不会出现在黄条与推送里。
func TestCapsuleRemindOnlyScansRecentlyActive(t *testing.T) {
	c := newCapsuleRig(t)
	c.configure(true, true)
	c.seed("wf-old", 3)
	c.seed("wf-new", 3)
	stale := c.base.Add(-(capsuleScanWindow + time.Hour))
	if err := c.st.DB().Model(&model.FeedbackSession{}).Where("workflow_id = ?", "wf-old").Update("created_at", stale).Error; err != nil {
		t.Fatalf("回改会话时间失败：%v", err)
	}

	if n := c.scan(); n != 1 {
		t.Fatalf("只有最近活跃的 wf-new 该推：%d", n)
	}
	posts := c.fake.waitFor(t, 1)
	if click, _ := posts[0].Body["click"].(string); !strings.Contains(click, "wf=wf-new") {
		t.Fatalf("推送应指向 wf-new：%v", posts[0].Body)
	}
	got := c.changes()
	if len(got) != 1 || !strings.Contains(got[0], `"workflow_id":"wf-new"`) {
		t.Fatalf("黄条只该为 wf-new 出现：%v", got)
	}
	if !c.st.CapsuleTracker().Get("wf-old").NtfyAt.IsZero() {
		t.Fatal("没被扫到的会话不该留下提醒记录")
	}
}

func TestCapsuleRemindPerWorkflowOverrideEnablesChannel(t *testing.T) {
	c := newCapsuleRig(t)
	// 全局两个渠道都关；只给 wf-b 单独打开 ntfy。
	c.configure(false, false)
	c.seed("wf-a", 3)
	c.seed("wf-b", 3)
	if code, _, raw := ntfyCall(t, c.srv, http.MethodPut, "/api/v1/workflows/wf-b/capsule-reminder/override", map[string]any{"ntfy_on": true}); code != http.StatusOK {
		t.Fatalf("设置覆盖失败：%d %s", code, raw)
	}
	drainSSE(c.events)
	if n := c.scan(); n != 1 {
		t.Fatalf("只有 wf-b 该推：%d", n)
	}
	posts := c.fake.waitFor(t, 1)
	if click, _ := posts[0].Body["click"].(string); !strings.Contains(click, "wf=wf-b") {
		t.Fatalf("推送应指向 wf-b：%v", posts[0].Body)
	}
}

func TestCapsuleRemindCapsPushesPerScan(t *testing.T) {
	c := newCapsuleRig(t)
	c.configure(false, true)
	for i := 0; i < 7; i++ {
		c.seed(fmt.Sprintf("wf-%d", i), 3)
	}
	if n := c.scan(); n != capsuleMaxPushPerScan {
		t.Fatalf("一遍最多推 %d 条：%d", capsuleMaxPushPerScan, n)
	}
	if n := c.scan(); n != 2 {
		t.Fatalf("剩下的下一遍补完（已推的在冷却里）：%d", n)
	}
	if n := c.scan(); n != 0 {
		t.Fatalf("全部推完后不再有：%d", n)
	}
	c.fake.waitFor(t, 7)
}

// 胶囊提醒不会被 ntfy 的聚合并进同一会话的 Agent 文本里（也不会把它们吞掉）：各自成一条。
func TestCapsuleRemindNotMergedWithAgentText(t *testing.T) {
	c := newCapsuleRig(t)
	c.configure(false, true)
	c.seed("wf-a", 3)
	// 同一会话先来一条 Agent 文本（走真实的闸），紧接着胶囊提醒。
	c.enableAsync("wf-a")
	if w := c.mcp("interactive_feedback", map[string]any{
		"workflow_id": "wf-a", "summary": "进度播报", "title": "播报", "project_directory": "/proj", "wait": false,
	}); w.Code != http.StatusOK {
		t.Fatalf("发进度失败：%d %s", w.Code, w.Body.String())
	}
	c.scan()
	posts := c.fake.waitFor(t, 2)
	var sawCapsule, sawAgent bool
	for _, p := range posts {
		msg, _ := p.Body["message"].(string)
		switch {
		case strings.Contains(msg, "恢复胶囊"):
			sawCapsule = true
			if strings.Contains(msg, "条新消息") {
				t.Errorf("胶囊提醒不该被合并成「N 条新消息」：%v", p.Body)
			}
		case strings.Contains(msg, "进度播报") || strings.Contains(msg, "播报"):
			sawAgent = true
		}
	}
	if !sawCapsule || !sawAgent {
		t.Fatalf("两条应各自成一条（胶囊提醒与 Agent 文本）：%+v", posts)
	}
}

func TestCapsuleRemindStartStop(t *testing.T) {
	c := newCapsuleRig(t)
	c.configure(true, false)
	c.seed("wf-a", 3)
	c.r.now = time.Now
	c.r.tick = 20 * time.Millisecond
	c.r.start()
	c.r.start() // 重复调用无副作用
	deadline := time.Now().Add(3 * time.Second)
	for len(c.changes()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("后台协程应在几个间隔内发现到点并广播")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.r.stop()
	c.r.stop() // 重复停止无副作用
}

// 偏好里没有任何一处打开「给用户看的」渠道就不必扫：这是默认配置零成本的依据。
func TestCapsuleUserFacing(t *testing.T) {
	yes, no := true, false
	prefsWith := func(g *capsule.Settings, ov map[string]capsule.Override) notify.Prefs {
		return notify.Prefs{Capsule: g, CapsuleOverrides: ov}
	}
	cases := []struct {
		name string
		p    notify.Prefs
		want bool
	}{
		{"默认配置", notify.Prefs{}, false},
		{"全局开黄条", prefsWith(&capsule.Settings{Enabled: true, UserOn: true}, nil), true},
		{"全局开 ntfy", prefsWith(&capsule.Settings{Enabled: true, NtfyOn: true}, nil), true},
		{"总开关关着时全局渠道不算", prefsWith(&capsule.Settings{Enabled: false, UserOn: true, NtfyOn: true}, nil), false},
		{"某个会话单独打开黄条", prefsWith(nil, map[string]capsule.Override{"wf-a": {UserOn: &yes}}), true},
		{"某个会话单独打开 ntfy", prefsWith(nil, map[string]capsule.Override{"wf-a": {NtfyOn: &yes}}), true},
		{"覆盖里只是关掉不算", prefsWith(nil, map[string]capsule.Override{"wf-a": {UserOn: &no, NtfyOn: &no}}), false},
		{"覆盖只改了间隔不算", prefsWith(nil, map[string]capsule.Override{"wf-a": {}}), false},
		// 总开关关着、渠道开着：只有某个会话把总开关打开，它继承全局的渠道，同样要扫。
		{"覆盖只打开总开关并继承全局渠道", prefsWith(&capsule.Settings{Enabled: false, UserOn: true}, map[string]capsule.Override{"wf-a": {Enabled: &yes}}), true},
		{"覆盖打开总开关但全局渠道都关着", prefsWith(&capsule.Settings{Enabled: false}, map[string]capsule.Override{"wf-a": {Enabled: &yes}}), false},
	}
	for _, c := range cases {
		if got := capsuleUserFacing(c.p); got != c.want {
			t.Errorf("%s：期望 %v，实际 %v", c.name, c.want, got)
		}
	}
}
