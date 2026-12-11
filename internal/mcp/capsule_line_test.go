package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/capsule"
	"github.com/teacat99/RelayMesh/v2/internal/notify"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 恢复胶囊主动提醒（#348）在回执头与收件箱里的 capsule: 行。

// setCapsulePrefs 改全局的恢复胶囊提醒配置。
func setCapsulePrefs(t *testing.T, srv *Server, mut func(s *capsule.Settings)) {
	t.Helper()
	_, err := srv.store.UpdateNotifyPrefs(context.Background(), func(cur notify.Prefs) (notify.Prefs, error) {
		s := cur.CapsuleSettings()
		mut(&s)
		cur.Capsule = &s
		return cur, nil
	})
	if err != nil {
		t.Fatalf("写恢复胶囊配置失败：%v", err)
	}
}

// onlyTurns 把配置收窄成「只按轮数」：n 轮到点，其余规则都关，方便精确造到点。
func onlyTurns(n int) func(s *capsule.Settings) {
	return func(s *capsule.Settings) {
		s.IntervalOn, s.TurnsOn, s.FixedOn, s.EventOn = false, true, false, false
		s.Turns = n
	}
}

func capsuleLineOf(text string) string { return gateLine(text, capsule.LinePrefix) }

func saveCapsule(t *testing.T, srv *Server, wf, objective string) {
	t.Helper()
	callToolJSON(t, srv, "workflow_context", map[string]any{
		"action": "checkpoint_save", "workflow_id": wf,
		"checkpoint": map[string]any{"objective": objective, "next_actions": []string{"继续"}},
	})
}

func TestCapsuleLineSilentByDefault(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-capsule-quiet"
	if got := seedRound(t, srv, wf); capsuleLineOf(got) != "" {
		t.Fatalf("刚开工不该有提醒：\n%s", got)
	}
	enableAsync(t, srv, wf)
	if got := gateNotice(t, srv, wf); capsuleLineOf(got) != "" {
		t.Fatalf("两轮、几秒钟，默认配置下不该有提醒：\n%s", got)
	}
	if srv.store.CapsuleTracker().Len() != 0 {
		t.Fatal("没出过声就不该留下任何提醒状态")
	}
}

// 轮数到点 → 回执头多一行；冷却里不重复；保存胶囊后冷却作废、下一次到点马上能再提醒。
func TestCapsuleLineTurnsCooldownAndReset(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-capsule-turns"
	setCapsulePrefs(t, srv, onlyTurns(2))

	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	r2 := gateNotice(t, srv, wf)
	line := capsuleLineOf(r2)
	if line == "" {
		t.Fatalf("第 2 轮到点，回执头应有 capsule: 行：\n%s", r2)
	}
	for _, want := range []string{"还没有恢复胶囊", `workflow_context(action: "checkpoint_save")`, "第一份", "保存后本提示自动消失"} {
		if !strings.Contains(line, want) {
			t.Errorf("提醒行缺少 %q：%s", want, line)
		}
	}
	if n := len([]rune(line)); n > len([]rune(capsule.LinePrefix))+capsule.LineMaxRunes {
		t.Errorf("提醒行超长（%d）：%s", n, line)
	}
	if srv.store.CapsuleTracker().Get(wf).AgentAt.IsZero() {
		t.Fatal("出过声就该记下「已提醒智能体」")
	}

	// 冷却中：同一个工作流再来回执，不重复。
	if got := gateNotice(t, srv, wf); capsuleLineOf(got) != "" {
		t.Fatalf("冷却中不该重复提醒：\n%s", got)
	}

	// 保存之后：冷却作废，积累到下一个 2 轮就能马上再提醒；之前不提醒。
	saveCapsule(t, srv, wf, "目标")
	if got := gateNotice(t, srv, wf); capsuleLineOf(got) != "" {
		t.Fatalf("保存后第 1 轮不该提醒：\n%s", got)
	}
	r5 := gateNotice(t, srv, wf)
	line = capsuleLineOf(r5)
	if line == "" {
		t.Fatalf("保存后再积累 2 轮应马上能提醒（提醒之后保存过 → 冷却作废）：\n%s", r5)
	}
	if !strings.Contains(line, "一份新的") || strings.Contains(line, "还没有恢复胶囊") {
		t.Errorf("有胶囊时应提示「一份新的」：%s", line)
	}
}

// 冷却只管智能体这个渠道：网页黄条常亮（user_on）并不意味着智能体该被反复提醒——
// 判断依据是「智能体渠道此刻要不要出声」，不是「有没有任何渠道要出声」。
func TestCapsuleLineCooldownHoldsWhileUserBarIsOn(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-capsule-userbar"
	setCapsulePrefs(t, srv, func(s *capsule.Settings) {
		onlyTurns(2)(s)
		s.UserOn = true
	})
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	if got := gateNotice(t, srv, wf); capsuleLineOf(got) == "" {
		t.Fatalf("第 2 轮到点，智能体应被提醒一次：\n%s", got)
	}
	if got := gateNotice(t, srv, wf); capsuleLineOf(got) != "" {
		t.Fatalf("智能体渠道在冷却里，黄条亮着也不该再提醒智能体：\n%s", got)
	}
	if srv.store.CapsuleTracker().Get(wf).AgentAt.IsZero() {
		t.Fatal("第一次提醒应记下「已提醒智能体」")
	}
}

// 提醒行出现在回执头里的固定位置：checkpoint: 之后、tasks: 之前（有这些行时）。
func TestCapsuleLinePlacementInHeader(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-capsule-place"
	setCapsulePrefs(t, srv, onlyTurns(2))
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	saveCapsule(t, srv, wf, "目标")
	gateNotice(t, srv, wf)
	r := gateNotice(t, srv, wf)
	iCp, iCap := strings.Index(r, "\ncheckpoint: "), strings.Index(r, "\n"+capsule.LinePrefix)
	if iCp < 0 || iCap < iCp {
		t.Fatalf("capsule: 应紧跟在 checkpoint: 之后（%d %d）：\n%s", iCp, iCap, r)
	}
	if iTasks := strings.Index(r, "\ntasks:"); iTasks >= 0 && iTasks < iCap {
		t.Fatalf("capsule: 应在 tasks: 之前：\n%s", r)
	}
	if strings.Count(r, "\n"+capsule.LinePrefix) != 1 {
		t.Fatalf("一次回执只该有一行：\n%s", r)
	}
}

func TestCapsuleLineSwitches(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, srv *Server, wf string)
	}{
		{"总开关关", func(t *testing.T, srv *Server, wf string) {
			setCapsulePrefs(t, srv, func(s *capsule.Settings) { onlyTurns(2)(s); s.Enabled = false })
		}},
		{"智能体渠道关", func(t *testing.T, srv *Server, wf string) {
			setCapsulePrefs(t, srv, func(s *capsule.Settings) { onlyTurns(2)(s); s.AgentOn = false })
		}},
		{"这个工作流单独关智能体渠道", func(t *testing.T, srv *Server, wf string) {
			setCapsulePrefs(t, srv, onlyTurns(2))
			off := false
			if _, err := srv.store.UpdateNotifyPrefs(context.Background(), func(cur notify.Prefs) (notify.Prefs, error) {
				cur.CapsuleOverrides = map[string]capsule.Override{wf: {AgentOn: &off}}
				return cur, nil
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"这个工作流被「稍后提醒」", func(t *testing.T, srv *Server, wf string) {
			setCapsulePrefs(t, srv, onlyTurns(2))
			srv.store.CapsuleTracker().Snooze(wf, time.Now().Add(time.Hour), time.Now())
		}},
		{"轮数阈值调高", func(t *testing.T, srv *Server, wf string) {
			setCapsulePrefs(t, srv, onlyTurns(50))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := setupTestMCPServer(t)
			const wf = "wf-capsule-sw"
			c.setup(t, srv, wf)
			seedRound(t, srv, wf)
			enableAsync(t, srv, wf)
			for i := 0; i < 3; i++ {
				if got := gateNotice(t, srv, wf); capsuleLineOf(got) != "" {
					t.Fatalf("不该提醒：\n%s", got)
				}
			}
		})
	}

	t.Run("工作流单独把阈值改小：只影响它", func(t *testing.T) {
		srv := setupTestMCPServer(t)
		setCapsulePrefs(t, srv, onlyTurns(50))
		two := 2
		if _, err := srv.store.UpdateNotifyPrefs(context.Background(), func(cur notify.Prefs) (notify.Prefs, error) {
			cur.CapsuleOverrides = map[string]capsule.Override{"wf-strict": {Turns: &two}}
			return cur, nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, wf := range []string{"wf-strict", "wf-relaxed"} {
			seedRound(t, srv, wf)
			enableAsync(t, srv, wf)
		}
		strict, relaxed := gateNotice(t, srv, "wf-strict"), gateNotice(t, srv, "wf-relaxed")
		if capsuleLineOf(strict) == "" {
			t.Fatalf("单独调小阈值的工作流应到点：\n%s", strict)
		}
		if capsuleLineOf(relaxed) != "" {
			t.Fatalf("别的工作流仍按全局阈值，不该到点：\n%s", relaxed)
		}
	})
}

// 时间类规则：不用拨数据库，直接给 capsuleHeaderLine 一个「现在」。
func TestCapsuleHeaderLineByTime(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-capsule-time"
	ctx := context.Background()
	seedRound(t, srv, wf)
	now := time.Now()

	if got := srv.capsuleHeaderLine(ctx, wf, now.Add(60*time.Minute)); got != "" {
		t.Fatalf("1 小时：默认间隔 2 小时，不该到点：%s", got)
	}
	got := srv.capsuleHeaderLine(ctx, wf, now.Add(3*time.Hour))
	if !strings.HasPrefix(got, capsule.LinePrefix) || !strings.Contains(got, "3 小时") {
		t.Fatalf("3 小时没存过胶囊应到点并写明时长：%q", got)
	}
	// 同一时刻再算：已在冷却里。
	if again := srv.capsuleHeaderLine(ctx, wf, now.Add(3*time.Hour)); again != "" {
		t.Fatalf("冷却中不该重复：%q", again)
	}
	// 冷却（默认 30 分钟）过后仍没存：再提醒。
	if later := srv.capsuleHeaderLine(ctx, wf, now.Add(3*time.Hour+31*time.Minute)); later == "" {
		t.Fatal("冷却过后仍没存应再次提醒")
	}
}

func TestCapsuleHeaderLineGuards(t *testing.T) {
	srv := setupTestMCPServer(t)
	ctx := context.Background()
	for _, wf := range []string{"", "   ", "wf-never-seen"} {
		if got := srv.capsuleHeaderLine(ctx, wf, time.Now().Add(100*time.Hour)); got != "" {
			t.Fatalf("没有活动的工作流（%q）不该提醒：%q", wf, got)
		}
	}
	// 库里读偏好失败时软失败：关掉库之后返回空串、不 panic。
	broken := setupTestMCPServer(t)
	seedRound(t, broken, "wf-x")
	_ = broken.store.Close()
	if got := broken.capsuleHeaderLine(ctx, "wf-x", time.Now().Add(100*time.Hour)); got != "" {
		t.Fatalf("库不可用时应软失败：%q", got)
	}
}

// 收件箱：到点时在最前面（追踪块之后、inbox: 正文之前）有一行；与回执头共用冷却，不会两头各提醒一遍。
func TestCapsuleLineInInboxSharesCooldown(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-capsule-inbox"
	ctx := context.Background()
	setCapsulePrefs(t, srv, onlyTurns(2))
	seedRound(t, srv, wf)
	enableAsync(t, srv, wf)
	// 直接造一轮进度（不走回执，免得回执头先把提醒用掉）。
	if _, err := srv.store.CreateNoticeSession(ctx, store.CreateSessionInput{WorkflowID: wf, ProjectDirectory: asyncTestProject, Title: "进度", Summary: "一步"}); err != nil {
		t.Fatal(err)
	}

	inbox := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	line := capsuleLineOf(inbox)
	if line == "" {
		t.Fatalf("收件箱应有 capsule: 行：\n%s", inbox)
	}
	if iCap, iInbox := strings.Index(inbox, capsule.LinePrefix), strings.Index(inbox, "inbox: workflow_id="); iCap != 0 || iInbox < iCap {
		t.Fatalf("没有追踪块时 capsule: 应在最前面、inbox: 正文之前（%d %d）：\n%s", iCap, iInbox, inbox)
	}
	// 同一份冷却：紧接着的回执头与再读一次收件箱都不再提醒。
	if got := gateNotice(t, srv, wf); capsuleLineOf(got) != "" {
		t.Fatalf("收件箱已经提醒过，回执头不该再来一遍：\n%s", got)
	}
	if got := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf}); capsuleLineOf(got) != "" {
		t.Fatalf("再读收件箱不该重复：\n%s", got)
	}
}

// 追踪块在前、capsule: 紧随其后（异步会话里两者都可能出现）。
func TestCapsuleLineAfterTrackingLinesInInbox(t *testing.T) {
	srv := setupTestMCPServer(t)
	const wf = "wf-capsule-track"
	ctx := context.Background()
	setCapsulePrefs(t, srv, onlyTurns(2))
	seedTrackingScene(t, srv, wf) // 内含多轮回执：先把冷却清掉，再单独看收件箱
	srv.store.CapsuleTracker().Forget(wf)
	if _, err := srv.store.CreateNoticeSession(ctx, store.CreateSessionInput{WorkflowID: wf, ProjectDirectory: asyncTestProject, Title: "进度", Summary: "又一步"}); err != nil {
		t.Fatal(err)
	}
	inbox := gateCall(t, srv, "workflow_context", map[string]any{"action": "inbox", "workflow_id": wf})
	iTrack, iCap, iInbox := strings.LastIndex(inbox, "track: "), strings.Index(inbox, capsule.LinePrefix), strings.Index(inbox, "inbox: workflow_id=")
	if iTrack < 0 || iCap < iTrack || iInbox < iCap {
		t.Fatalf("顺序应是 track: → capsule: → inbox:（%d %d %d）：\n%s", iTrack, iCap, iInbox, inbox)
	}
}
