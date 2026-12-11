//go:build unix

package sdkbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 这一组测试来自变异检查：把 run.go / translate.go 里的判断逐个改坏，凡是没有测试发现的，就补一条能抓住它的。
// 关心的都是边角：续哪个旧会话、取消之后等多久、流怎么收尾、名额什么时候还回去、诊断行会不会漏机密。

// seedAgent 造一条预先存在的智能体记录（假桥启动时从 agents.json 读）。时间戳用整秒，字符串序就是时间序。
func seedAgent(id, cwd string, sec int, archived bool) map[string]any {
	ts := time.Date(2026, 12, 1, 0, 0, sec, 0, time.UTC).Format(time.RFC3339)
	a := map[string]any{"agentId": id, "cwd": cwd, "createdAt": ts, "lastModified": ts}
	if archived {
		a["archived"] = true
	}
	return a
}

// seedAgents 把记录放进垫片给这个工作目录用的桥存储。
func seedAgents(t *testing.T, lab *runLab, agents ...map[string]any) {
	t.Helper()
	root := StateRootFor(lab.shimState, lab.ws)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(agents)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ---------- --continue 选哪个会话 ----------

func TestRunContinueSelection(t *testing.T) {
	const other = "/somewhere/else"
	cases := []struct {
		name  string
		sc    fakebridge.Scenario
		seed  func(ws string) []map[string]any
		want  string // 想续的智能体；空 = 一个也不该找到
		lists int    // 期望的 ListAgents 次数
	}{
		{"跳过已归档的（即使它最新）", fakebridge.Scenario{},
			func(ws string) []map[string]any {
				return []map[string]any{seedAgent("agent-old", ws, 10, false), seedAgent("agent-archived", ws, 50, true)}
			}, "agent-old", 1},
		{"桥不按目录筛的时候垫片自己再筛一遍", fakebridge.Scenario{ListIgnoresCwd: true},
			func(ws string) []map[string]any {
				return []map[string]any{seedAgent("agent-mine", ws, 10, false), seedAgent("agent-foreign", other, 50, false)}
			}, "agent-mine", 1},
		{"要翻页才找得到", fakebridge.Scenario{ListIgnoresCwd: true, ListPageSize: 1},
			func(ws string) []map[string]any {
				return []map[string]any{seedAgent("f1", other, 50, false), seedAgent("f2", other, 40, false), seedAgent("agent-mine", ws, 10, false)}
			}, "agent-mine", 3},
		{"最多翻 5 页，再深就当没有", fakebridge.Scenario{ListIgnoresCwd: true, ListPageSize: 1},
			func(ws string) []map[string]any {
				var out []map[string]any
				for i := 0; i < 5; i++ {
					out = append(out, seedAgent(fmt.Sprintf("f%d", i), other, 59-i, false))
				}
				return append(out, seedAgent("agent-too-deep", ws, 10, false))
			}, "", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, tc.sc)
			seedAgents(t, lab, tc.seed(lab.ws)...)
			cfg := lab.cfg("续接")
			cfg.Continue = true
			code := lab.runCfg(cfg)
			if got := lab.count(mList); got != tc.lists {
				t.Errorf("ListAgents 调了 %d 次，想要 %d", got, tc.lists)
			}
			if lab.count(mCreate) != 0 {
				t.Errorf("--continue 不能新建会话：%v", lab.methods())
			}
			if tc.want == "" {
				if code != ExitFailure {
					t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
				}
				if got := lastLine(lab.errb.String()); got != "No previous chats found." {
					t.Errorf("stderr 末行 = %q", got)
				}
				return
			}
			if code != ExitOK {
				t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
			}
			if got := initSession(t, lab.out.String()); got != tc.want {
				t.Errorf("--continue 续的是 %s，想要 %s", got, tc.want)
			}
			if res := lab.rpcBodies(mResume); len(res) != 1 || res[0]["agentId"] != tc.want {
				t.Errorf("ResumeAgent 的请求不对：%v", res)
			}
		})
	}
}

// ---------- 桥的不合格行为 ----------

func TestRunCreateAgentWithoutIDIsBridgeIncompatible(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{CreateNoID: true})
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "NonRetriableError: [bridge_incompatible] ", "没有返回 agentId")
	if lab.count(mSend) != 0 {
		t.Errorf("没有 agentId 就不该发消息：%v", lab.methods())
	}
	lab.assertBridgesGone()
}

func TestRunIgnoresUnparsableFrames(t *testing.T) {
	// 桥偶尔吐出认不出的帧（非 JSON / 非对象）：忽略它们，运行照常完成，不能因此断流重追或失败。
	lab := newRunLab(t, scripted(initStep(),
		fakebridge.Step{Raw: `[1,2,3]`}, fakebridge.Step{Raw: `"just a string"`}, fakebridge.Step{Raw: `{not json`},
		assistantStep("怪帧之后"), resultStep(fakebridge.ResultSpec{Text: "怪帧之后"})))
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	lines := parseLines(t, lab.out.String())
	if len(lines) != 3 || lines[1]["type"] != "assistant" || lines[2]["subtype"] != "success" {
		t.Errorf("stdout 应是 init / assistant / result：\n%s", lab.out.String())
	}
	assertNoErrorLine(t, lab.errb.String())
	if lab.count(mObserve) != 0 {
		t.Errorf("怪帧不是断流，不该 ObserveRun：%v", lab.methods())
	}
}

func TestRunStopsReadingAtDoneFrame(t *testing.T) {
	// 终局与 done 之后桥不关流：垫片认 done，立刻收尾，不能等到空闲超时。
	lab := newRunLab(t, fakebridge.Scenario{HoldAfterDone: true})
	done := startRun(context.Background(), lab.cfg("hi"))
	if code := awaitRun(t, done, 20*time.Second); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "success" {
		t.Errorf("result 行不对：%v", res)
	}
	lab.assertBridgesGone()
}

// ---------- 取消的细节 ----------

func TestRunCancelWaitsForTerminalResultWithinDrain(t *testing.T) {
	// CancelRun 之后桥要过一会儿才给终局：在 CancelDrain 之内必须等，终局里的文字要进 result 行。
	lab := newRunLab(t, scripted(initStep(), assistantStep("working"), fakebridge.Step{WaitCancel: true},
		fakebridge.Step{SleepMs: 600}, resultStep(fakebridge.ResultSpec{Status: "CANCELLED", Text: "收尾文字"})))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startRun(ctx, lab.cfg("hi"))
	waitFor(t, 15*time.Second, "运行开始产出 working", func() bool { return strings.Contains(lab.out.String(), "working") })
	cancel()
	if code := awaitRun(t, done, 30*time.Second); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "cancelled" || res["result"] != "收尾文字" {
		t.Errorf("应等到桥给的终局（带它的文字）：%v", res)
	}
	if strings.Contains(lab.errb.String(), "没有等到运行终局") {
		t.Errorf("终局在 CancelDrain 之内到了，不该说没等到：\n%s", lab.errb.String())
	}
}

func TestRunCancelWithoutTerminalResultDoesNotRecover(t *testing.T) {
	// 取消之后桥把流断了、也没有终局：这是我们自己要的结果，不能当成「意外断流」去 ObserveRun。
	lab := newRunLab(t, scripted(initStep(), assistantStep("working"), fakebridge.Step{WaitCancel: true},
		fakebridge.Step{Drop: true}, fakebridge.Step{Hang: true}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startRun(ctx, lab.cfg("hi"))
	waitFor(t, 15*time.Second, "运行开始产出 working", func() bool { return strings.Contains(lab.out.String(), "working") })
	cancel()
	if code := awaitRun(t, done, 30*time.Second); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	if lab.count(mObserve) != 0 {
		t.Errorf("用户取消之后不该再 ObserveRun：%v", lab.methods())
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "cancelled" {
		t.Errorf("result 行应是 cancelled：%v", res)
	}
	assertNoErrorLine(t, lab.errb.String())
	lab.assertBridgesGone()
}

func TestRunMemoryLimitWithoutTerminalResultStillReportsMemory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("内存看门狗只在 Linux 上按进程组统计")
	}
	lab := newRunLab(t, scripted(initStep(), assistantStep("started"), fakebridge.Step{WaitCancel: true},
		fakebridge.Step{Drop: true}, fakebridge.Step{Hang: true}))
	cfg := lab.cfg("hi")
	cfg.RSSLimitKB, cfg.WatchEvery = 1024, 30*time.Millisecond
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "RetriableError: [local_memory_limit] ", "RELAYMESH_SDK_RSS_LIMIT_MB")
	if lab.count(mObserve) != 0 {
		t.Errorf("内存超限收掉的运行不该再 ObserveRun：%v", lab.methods())
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "error" {
		t.Errorf("内存超限是失败，result 行应是 error：%v", res)
	}
}

func TestRunCancelWhileQueuedExitsCancelled(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	hold, err := AcquireSlot(context.Background(), filepath.Join(lab.shimState, "slots"), 1, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := lab.cfg("hi")
	cfg.MaxRuns, cfg.QueueWait = 1, time.Minute
	done := startRun(ctx, cfg)
	waitFor(t, 15*time.Second, "垫片在排队", func() bool { return strings.Contains(lab.errb.String(), "并发名额已满") })
	cancel()
	if code := awaitRun(t, done, 20*time.Second); code != ExitCancelled {
		t.Fatalf("排队时被取消，退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	assertNoErrorLine(t, lab.errb.String())
	if !strings.Contains(lab.errb.String(), "已取消") {
		t.Errorf("stderr 应有「已取消」：\n%s", lab.errb.String())
	}
	if lab.out.String() != "" {
		t.Errorf("还没开始运行，stdout 应为空：%q", lab.out.String())
	}
	lab.assertNoBridgeStarted()
}

// ---------- 终局的判定 ----------

func TestRunExpiredResultExplainsItself(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), resultStep(fakebridge.ResultSpec{Status: "EXPIRED"})))
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	if last := lastLine(lab.errb.String()); !strings.Contains(last, "运行已过期") {
		t.Errorf("过期的运行要有一句说明，stderr 末行 = %q", last)
	}
	res := resultLine(t, lab.out.String())
	if res["subtype"] != "error" || !strings.Contains(digStr(res, "error", "message"), "运行已过期") {
		t.Errorf("result 行应是带说明的 error：%v", res)
	}
}

func TestRunClientCancelledErrorCodeExitsAsCancelled(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), resultStep(fakebridge.ResultSpec{Status: "ERROR", ErrorCode: "CLIENT_CANCELLED", ErrorMessage: "aborted by client"})))
	if code := lab.run("hi"); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	assertNoErrorLine(t, lab.errb.String())
	if res := resultLine(t, lab.out.String()); res["subtype"] != "cancelled" || res["is_error"] != true {
		t.Errorf("result 行应是 cancelled：%v", res)
	}
}

func TestRunCancelledBySomeoneElseIsAFailure(t *testing.T) {
	// 终局是 CANCELLED，但不是我们取消的（别的客户端动了这次运行）：是失败，不是用户取消；result 行仍如实写 cancelled。
	lab := newRunLab(t, scripted(initStep(), resultStep(fakebridge.ResultSpec{Status: "CANCELLED"})))
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	if got := lastLine(lab.errb.String()); got != "运行被取消（不是本垫片发起的）" {
		t.Errorf("stderr 末行 = %q", got)
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "cancelled" || res["is_error"] != true {
		t.Errorf("result 行应如实写 cancelled：%v", res)
	}
}

// ---------- 断流续追的上限与诊断 ----------

func TestRunRecoveryGivesUpAfterThreeAttempts(t *testing.T) {
	// 流断了，桥也不给终局、也不再推任何东西：ObserveRun 最多追 3 次，每次空闲超时就放弃，不能无限追下去。
	lab := newRunLab(t, scripted(initStep(), assistantStep("只有这一段"), fakebridge.Step{Drop: true}, fakebridge.Step{Hang: true}))
	cfg := lab.cfg("hi")
	cfg.IdleTimeout = 300 * time.Millisecond
	began := time.Now()
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	if d := time.Since(began); d > 30*time.Second {
		t.Errorf("放弃续追用了 %s，太久（空闲超时没生效？）", d)
	}
	if got := lab.count(mObserve); got != 3 {
		t.Errorf("ObserveRun 应恰好追 3 次，实际 %d 次", got)
	}
	for _, want := range []string{"（第 1 次）", "（第 2 次）", "（第 3 次）"} {
		if !strings.Contains(lab.errb.String(), want) {
			t.Errorf("stderr 应记下 %s：\n%s", want, lab.errb.String())
		}
	}
	wantErrorLine(t, lab.errb.String(), "RetriableError: ")
	if res := resultLine(t, lab.out.String()); res["subtype"] != "error" {
		t.Errorf("result 行应是 error：%v", res)
	}
	lab.assertBridgesGone()
}

func TestRunDiagnosticLinesAreRedacted(t *testing.T) {
	// 续追的诊断行里会带上流中断的原因；原因里若回显了 Key，必须被抹掉。
	lab := newRunLab(t, recoveryScenario(fakebridge.Step{ErrorEnd: &fakebridge.ErrSpec{Code: "unavailable", Message: "upstream hiccup near " + testKey}}))
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	errs := lab.errb.String()
	if !strings.Contains(errs, "流中断") {
		t.Fatalf("stderr 应有续追的诊断行：\n%s", errs)
	}
	if strings.Contains(errs, testKey) {
		t.Errorf("诊断行把 Key 写出来了：\n%s", errs)
	}
	if !strings.Contains(errs, "upstream hiccup near ***") {
		t.Errorf("诊断行应保留原因、只抹掉 Key：\n%s", errs)
	}
}

// ---------- 并发名额与状态目录 ----------

func TestRunStartFailureReleasesTheSlot(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("hi")
	cfg.MaxRuns, cfg.QueueWait = 1, 300*time.Millisecond
	cfg.BridgeBin = filepath.Join(lab.dir, "no-such-bridge")
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "ActionRequiredError: [bridge_missing] ")

	lab.out, lab.errb = &syncBuf{}, &syncBuf{}
	cfg = lab.cfg("hi")
	cfg.MaxRuns, cfg.QueueWait = 1, 300*time.Millisecond
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("启动失败的那次运行没有把名额还回去，下一次排不上：退出码 = %d\n%s", code, lab.errb.String())
	}
}

func TestRunQueueWaitDefaultsToLongWait(t *testing.T) {
	// 不设排队时限时用默认的（半小时），而不是「不等」：名额被占着，垫片要一直排队到名额放出来。
	lab := newRunLab(t, fakebridge.Scenario{})
	hold, err := AcquireSlot(context.Background(), filepath.Join(lab.shimState, "slots"), 1, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	cfg := lab.cfg("hi")
	cfg.MaxRuns = 1 // QueueWait 不设
	done := startRun(context.Background(), cfg)
	waitFor(t, 15*time.Second, "垫片在排队", func() bool { return strings.Contains(lab.errb.String(), "并发名额已满") })
	select {
	case code := <-done:
		t.Fatalf("名额被占着，垫片不该放弃排队，却以退出码 %d 返回了\n%s", code, lab.errb.String())
	case <-time.After(800 * time.Millisecond):
	}
	hold()
	if code := awaitRun(t, done, 30*time.Second); code != ExitOK {
		t.Fatalf("名额放出来之后退出码 = %d\n%s", code, lab.errb.String())
	}
}

func TestRunQueueWaitDefaultIsHalfAnHourAndEnforced(t *testing.T) {
	// 没设排队时限时用默认的 30 分钟（文档 §13.6），而且到点真的会放弃：不能无限排下去。
	if defaultQueueWait != 30*time.Minute {
		t.Fatalf("defaultQueueWait = %s，文档写的是 30 分钟", defaultQueueWait)
	}
	old := defaultQueueWait
	defaultQueueWait = 500 * time.Millisecond // 缩短，才测得到「到点放弃」
	t.Cleanup(func() { defaultQueueWait = old })

	lab := newRunLab(t, fakebridge.Scenario{})
	hold, err := AcquireSlot(context.Background(), filepath.Join(lab.shimState, "slots"), 1, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := lab.cfg("hi")
	cfg.MaxRuns = 1 // QueueWait 不设
	done := startRun(ctx, cfg)
	if code := awaitRun(t, done, 15*time.Second); code != ExitFailure {
		t.Fatalf("排队超过默认时限，退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "RetriableError: [local_queue_timeout] ")
	lab.assertNoBridgeStarted()
}

func TestRunBridgeStateIsSeparatedPerWorkspace(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	ws2 := filepath.Join(lab.dir, "ws-two")
	if err := os.MkdirAll(ws2, 0o700); err != nil {
		t.Fatal(err)
	}
	if code := lab.run("一"); code != ExitOK {
		t.Fatalf("第一个工作目录退出码 = %d\n%s", code, lab.errb.String())
	}
	lab.out, lab.errb = &syncBuf{}, &syncBuf{}
	cfg := lab.cfg("二")
	cfg.Workspace = ws2
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("第二个工作目录退出码 = %d\n%s", code, lab.errb.String())
	}
	var roots []string
	for _, r := range lab.records() {
		if r["kind"] == "start" {
			roots = append(roots, digStr(r, "stateRoot"))
		}
	}
	want := []string{StateRootFor(lab.shimState, lab.ws), StateRootFor(lab.shimState, ws2)}
	if !reflect.DeepEqual(roots, want) {
		t.Fatalf("桥的状态目录应按工作目录分开：\n got %v\nwant %v", roots, want)
	}
	for _, root := range roots {
		if _, err := os.Stat(filepath.Join(root, "agents.json")); err != nil {
			t.Errorf("状态目录 %s 里应有这个工作目录自己的智能体记录：%v", root, err)
		}
	}
}
