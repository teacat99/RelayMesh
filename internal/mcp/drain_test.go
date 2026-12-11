package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 排空（#307）：Hub 退出时，挂着的反馈等待立刻带着重启回执返回，而不是被连接断开顶掉。

type holdResult struct {
	out any
	err error
	at  time.Time
}

// startHold 在后台挂一次反馈等待（hold 秒），返回结果通道；等到它真的登记成等待者才返回。
func startHold(t *testing.T, srv *Server, sessionID string, hold int) <-chan holdResult {
	t.Helper()
	ch := make(chan holdResult, 1)
	go func() {
		out, err := srv.waitForFeedback(context.Background(), sessionID, hold)
		ch <- holdResult{out: out, err: err, at: time.Now()}
	}()
	waitUntil(t, "出现等待者", func() bool { return srv.HasActiveWaiter(sessionID) })
	return ch
}

func mustResult(t *testing.T, ch <-chan holdResult, within time.Duration) (string, time.Time) {
	t.Helper()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("等待返回了错误：%v", r.err)
		}
		s, ok := r.out.(string)
		if !ok {
			t.Fatalf("等待的结果应是文本，实际 %T", r.out)
		}
		return s, r.at
	case <-time.After(within):
		t.Fatalf("%v 内等待没有返回", within)
	}
	return "", time.Time{}
}

func TestDrain_WakesHeldWaitWithRestartReceipt(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	const wf = "wf-drain-wake"
	sess := newKeepaliveSession(t, srv, wf)
	res := startHold(t, srv, sess.ID, 30)

	begin := time.Now()
	rep := srv.Drain(context.Background(), DefaultDrainWait)
	if rep.Held != 1 || rep.Left != 0 {
		t.Fatalf("排空报告应是 held=1 left=0，实际 %+v", rep)
	}
	text, at := mustResult(t, res, 2*time.Second)
	if d := at.Sub(begin); d > time.Second {
		t.Fatalf("排空应在一秒内叫醒等待（挂起本来是 30 秒），实际 %v", d)
	}
	for _, want := range []string{
		"=== 等待回执 ===",
		"【服务更新】",
		"AwaitShell({ block_until_ms: 20000 })",
		`continue_feedback_session({ workflow_id: "` + wf + `" })`,
		"不计入「收尾宽限」",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("重启回执里应有 %q，实际：\n%s", want, text)
		}
	}
	for _, banned := range []string{"=== 反馈超时 ===", "=== 用户反馈 ===", "【收尾宽限】这是第"} {
		if strings.Contains(text, banned) {
			t.Fatalf("重启回执里不该有 %q（它不是空回执，也不是反馈）：\n%s", banned, text)
		}
	}
	cur, err := srv.store.GetFeedbackSession(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != "pending" || cur.NoFeedbackChecks != 0 {
		t.Fatalf("排空只结束这一轮等待：会话仍应 pending、空等次数不变，实际 status=%s checks=%d", cur.Status, cur.NoFeedbackChecks)
	}
	if srv.HasActiveWaiter(sess.ID) || srv.HeldWaits() != 0 {
		t.Fatal("返回后不该还有等待者")
	}
	if srv.GetLastKeepaliveTime(sess.ID) == nil {
		t.Fatal("没拿到回复就离开：要记下离开的时刻（界面据此显示「等待」）")
	}
}

// 回复恰好和排空撞在一起（回复已经入库、等待者还没来得及被通知）：交付的是回复，不是回执。
func TestDrain_DeliversAReplyThatRacesTheDrain(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	sess := newKeepaliveSession(t, srv, "wf-drain-race")
	res := startHold(t, srv, sess.ID, 30)

	submitReply(t, srv, sess.ID) // 只入库，不 NotifySessionCompleted：等待者此刻并不知道
	srv.Drain(context.Background(), DefaultDrainWait)

	text, _ := mustResult(t, res, 2*time.Second)
	if !strings.Contains(text, "=== 用户反馈 ===") || !strings.Contains(text, "收到") {
		t.Fatalf("应交付用户的回复，实际：\n%s", text)
	}
	if strings.Contains(text, "=== 等待回执 ===") {
		t.Fatalf("不该再发重启回执：\n%s", text)
	}
	cur, _ := srv.store.GetFeedbackSession(context.Background(), sess.ID)
	if !cur.ConsumedByAI {
		t.Fatal("交付之后应标记为已被智能体取走")
	}
	if got := srv.GetLastKeepaliveTime(sess.ID); got != nil {
		t.Fatalf("回复已经交付，不该留下空回执时刻：%v", got)
	}
}

// 用户取消了会话：同样交付取消，不发重启回执。
func TestDrain_DeliversACancellation(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	sess := newKeepaliveSession(t, srv, "wf-drain-cancel")
	res := startHold(t, srv, sess.ID, 30)

	if _, err := srv.store.CancelFeedbackSession(context.Background(), sess.ID); err != nil {
		t.Fatal(err)
	}
	srv.Drain(context.Background(), DefaultDrainWait)

	text, _ := mustResult(t, res, 2*time.Second)
	if !strings.Contains(text, "=== 取消反馈 ===") || strings.Contains(text, "=== 等待回执 ===") {
		t.Fatalf("应交付取消，实际：\n%s", text)
	}
}

// 排空开始之后才进来的等待：不挂，直接拿到回执；闸打开后不会有新的等待者留下。
func TestDrain_NewWaitsAfterTheDrainStartedGetTheReceiptAtOnce(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	sess := newKeepaliveSession(t, srv, "wf-drain-late")
	if !srv.BeginDrain() || !srv.Draining() {
		t.Fatal("第一次 BeginDrain 应打开闸")
	}
	if srv.BeginDrain() {
		t.Fatal("闸只会打开一次：第二次 BeginDrain 应返回 false")
	}

	start := time.Now()
	out, err := srv.waitForFeedback(context.Background(), sess.ID, 30)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("排空期间进来的等待应立刻返回，实际 %v", d)
	}
	if text, _ := out.(string); !strings.Contains(text, "=== 等待回执 ===") || !strings.Contains(text, "【服务更新】") {
		t.Fatalf("应是重启回执，实际：\n%v", out)
	}
	if srv.HeldWaits() != 0 {
		t.Fatal("不该留下等待者")
	}
}

// continue_feedback_session 在挂起前已经记了一次空等（次数 +1、时长累加）：被排空提前叫醒就要退掉，一次重启不能白白用掉一次收尾宽限。
func TestDrain_ContinueRefundsTheCountedKeepalive(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	srv.cfg.FeedbackTimeoutSeconds = 5 // 测试覆盖：这次挂 5 秒（排空要在它自然结束之前叫醒）
	const wf = "wf-drain-continue"
	sess := newKeepaliveSession(t, srv, wf)
	before, err := srv.store.GetFeedbackSession(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(map[string]string{"workflow_id": wf})
	res := make(chan holdResult, 1)
	go func() {
		out, err := srv.handleContinueFeedbackSession(context.Background(), raw)
		res <- holdResult{out: out, err: err, at: time.Now()}
	}()
	waitUntil(t, "continue 挂起", func() bool { return srv.HasActiveWaiter(sess.ID) })

	mid, _ := srv.store.GetFeedbackSession(context.Background(), sess.ID)
	if mid.NoFeedbackChecks != before.NoFeedbackChecks+1 || mid.TimeoutSeconds != before.TimeoutSeconds+5 {
		t.Fatalf("挂起期间应已记一次空等（次数 +1、时长 +5），实际 checks %d→%d timeout %d→%d", before.NoFeedbackChecks, mid.NoFeedbackChecks, before.TimeoutSeconds, mid.TimeoutSeconds)
	}

	begin := time.Now()
	srv.Drain(context.Background(), DefaultDrainWait)
	text, at := mustResult(t, res, 2*time.Second)
	if d := at.Sub(begin); d > time.Second {
		t.Fatalf("应被排空提前叫醒（本来要挂 5 秒），实际 %v", d)
	}
	if !strings.Contains(text, "【服务更新】") {
		t.Fatalf("应是重启回执：\n%s", text)
	}
	after, _ := srv.store.GetFeedbackSession(context.Background(), sess.ID)
	if after.NoFeedbackChecks != before.NoFeedbackChecks || after.TimeoutSeconds != before.TimeoutSeconds {
		t.Fatalf("排空叫醒后要把这次空等退掉：checks %d→%d timeout %d→%d", before.NoFeedbackChecks, after.NoFeedbackChecks, before.TimeoutSeconds, after.TimeoutSeconds)
	}
	if after.Status != "pending" {
		t.Fatalf("会话仍应 pending，实际 %s", after.Status)
	}
}

// 排空开始之后才到的 continue：记一次、退一次，净值为零，并且立刻拿到回执。
func TestDrain_ContinueDuringDrainNetsToZero(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	srv.cfg.FeedbackTimeoutSeconds = 5
	const wf = "wf-drain-continue-late"
	sess := newKeepaliveSession(t, srv, wf)
	before, _ := srv.store.GetFeedbackSession(context.Background(), sess.ID)
	srv.BeginDrain()

	raw, _ := json.Marshal(map[string]string{"workflow_id": wf})
	start := time.Now()
	out, err := srv.handleContinueFeedbackSession(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("应立刻返回，实际 %v", d)
	}
	if text, _ := out.(string); !strings.Contains(text, "【服务更新】") {
		t.Fatalf("应是重启回执：\n%v", out)
	}
	after, _ := srv.store.GetFeedbackSession(context.Background(), sess.ID)
	if after.NoFeedbackChecks != before.NoFeedbackChecks || after.TimeoutSeconds != before.TimeoutSeconds {
		t.Fatalf("净值应为零：checks %d→%d timeout %d→%d", before.NoFeedbackChecks, after.NoFeedbackChecks, before.TimeoutSeconds, after.TimeoutSeconds)
	}
}

// 多个等待同时挂着：全部醒来、各自拿到回执，排空等到它们都收尾才返回。
func TestDrain_WakesEveryHeldWait(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	const n = 6
	chans := make([]<-chan holdResult, 0, n)
	for i := 0; i < n; i++ {
		sess := newKeepaliveSession(t, srv, "wf-drain-many-"+string(rune('a'+i)))
		chans = append(chans, startHold(t, srv, sess.ID, 30))
	}
	if got := srv.HeldWaits(); got != n {
		t.Fatalf("应挂着 %d 个等待，实际 %d", n, got)
	}
	rep := srv.Drain(context.Background(), DefaultDrainWait)
	if rep.Held != n || rep.Left != 0 {
		t.Fatalf("排空报告应是 held=%d left=0，实际 %+v", n, rep)
	}
	for i, ch := range chans {
		if text, _ := mustResult(t, ch, 2*time.Second); !strings.Contains(text, "【服务更新】") {
			t.Fatalf("第 %d 个等待应拿到重启回执：\n%s", i, text)
		}
	}
}

// 没有等待时排空立刻完成；可重复调用。
func TestDrain_WithoutHeldWaitsReturnsAtOnce(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	start := time.Now()
	for i := 0; i < 2; i++ {
		rep := srv.Drain(context.Background(), DefaultDrainWait)
		if rep.Held != 0 || rep.Left != 0 {
			t.Fatalf("第 %d 次排空报告应全为 0，实际 %+v", i+1, rep)
		}
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("没有等待时不该花时间，实际 %v", d)
	}
}

// 等不到收尾的（模拟一个卡住不返回的等待）：到上限就放弃，把剩下的个数报出来；ctx 取消同理。
func TestDrain_GivesUpAtTheLimit(t *testing.T) {
	srv := setupRealTimeMCPServer(t)
	ch := srv.registerSessionWaiter("sess-stuck", 30) // 只登记、永不注销
	defer srv.unregisterSessionWaiter("sess-stuck", ch)

	start := time.Now()
	rep := srv.Drain(context.Background(), 60*time.Millisecond)
	if rep.Left != 1 || rep.Held != 1 {
		t.Fatalf("应报告还剩 1 个，实际 %+v", rep)
	}
	if d := time.Since(start); d < 50*time.Millisecond || d > time.Second {
		t.Fatalf("应等到上限（约 60ms）就放弃，实际 %v", d)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start = time.Now()
	rep = srv.Drain(ctx, 5*time.Second)
	if rep.Left != 1 {
		t.Fatalf("ctx 已取消也要报告剩余，实际 %+v", rep)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("ctx 取消后应立刻返回，实际 %v", d)
	}
}
