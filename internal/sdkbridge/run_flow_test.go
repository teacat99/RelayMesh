//go:build unix

package sdkbridge

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 运行流程的测试：事件翻译、错误分类、断流续追、取消、内存上限、并发名额、机密不外泄。

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等了 %s 还没等到：%s", d, what)
}

// startRun 在后台跑 Run，返回结果通道。
func startRun(ctx context.Context, cfg RunConfig) <-chan int {
	done := make(chan int, 1)
	go func() { done <- Run(ctx, cfg) }()
	return done
}

func awaitRun(t *testing.T, done <-chan int, d time.Duration) int {
	t.Helper()
	select {
	case c := <-done:
		return c
	case <-time.After(d):
		t.Fatalf("Run %s 内没有返回", d)
		return -1
	}
}

// ---------- 事件翻译 ----------

func TestRunTranslatesToolCallsAndCollapsesThinking(t *testing.T) {
	lab := newRunLab(t, scripted(
		initStep(),
		sdkEmit("thinking", map[string]any{"text": "a"}),
		sdkEmit("thinking", map[string]any{"text": "b"}),
		sdkEmit("thinking", map[string]any{"text": "c"}),
		sdkEmit("tool_call", map[string]any{"callId": "c1", "name": "shell", "status": "running", "args": map[string]any{"command": "ls -la"}}),
		sdkEmit("tool_call", map[string]any{"callId": "c1", "name": "shell", "status": "completed", "args": map[string]any{"command": "ls -la"},
			"result": map[string]any{"stdout": "a\n", "exitCode": 0}}),
		sdkEmit("tool_call", map[string]any{"callId": "c2", "name": "mcp__files__read", "status": "running", "args": map[string]any{"path": "x"}}),
		sdkEmit("tool_call", map[string]any{"callId": "c2", "name": "mcp__files__read", "status": "error", "error": "boom"}),
		assistantStep("全部完成"),
		sdkEmit("status", map[string]any{"message": "some status"}),
		sdkEmit("totally_new_type", map[string]any{"x": 1}),
	))
	cfg := lab.cfg("hi")
	cfg.ThinkEvery = time.Hour // 一小时内只放行第一条思考
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	lines := parseLines(t, lab.out.String())
	if len(lines) != 8 {
		t.Fatalf("应有 8 行（init、1 条思考、4 条工具、assistant、result），实际 %d：\n%s", len(lines), lab.out.String())
	}
	if lines[1]["type"] != "thinking" || lines[1]["subtype"] != "delta" {
		t.Errorf("第 2 行应是合并后的思考心跳：%v", lines[1])
	}
	if lines[2]["type"] != "tool_call" || lines[2]["subtype"] != "started" || lines[2]["call_id"] != "c1" ||
		digStr(lines[2], "tool_call", "shellToolCall", "args", "command") != "ls -la" {
		t.Errorf("shell 工具开始行不对：%v", lines[2])
	}
	if lines[3]["subtype"] != "completed" || digStr(lines[3], "tool_call", "shellToolCall", "result", "success", "stdout") != "a\n" {
		t.Errorf("shell 工具完成行不对：%v", lines[3])
	}
	if lines[4]["subtype"] != "started" || digStr(lines[4], "tool_call", "function", "name") != "mcp__files__read" {
		t.Errorf("未知工具应走通用的 function 写法：%v", lines[4])
	}
	if lines[5]["subtype"] != "completed" || digStr(lines[5], "tool_call", "function", "result", "error", "message") != "boom" {
		t.Errorf("失败的工具调用应带 error.message（Hub 靠它判失败）：%v", lines[5])
	}
	if lines[6]["type"] != "assistant" {
		t.Errorf("第 7 行应是 assistant：%v", lines[6])
	}
	if res := lines[7]; res["subtype"] != "success" || res["result"] != "全部完成" {
		t.Errorf("result 行不对（最终文本取最后一段回复）：%v", res)
	}
	assertNoErrorLine(t, lab.errb.String())
}

func TestRunUsageInResultLine(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), assistantStep("ok"),
		resultStep(fakebridge.ResultSpec{Text: "ok", DurationMs: 1234, InputTokens: 120, OutputTokens: 30, RequestID: "req-abc"})))
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	res := resultLine(t, lab.out.String())
	if dig(res, "usage", "inputTokens") != float64(120) || dig(res, "usage", "outputTokens") != float64(30) || dig(res, "usage", "totalTokens") != float64(150) {
		t.Errorf("result 行的用量不对：%v", res["usage"])
	}
	if res["duration_ms"] != float64(1234) || res["request_id"] != "req-abc" {
		t.Errorf("result 行的耗时 / request_id 不对：%v", res)
	}
}

// ---------- 错误分类 ----------

func TestRunErrorResultClassification(t *testing.T) {
	cases := []struct {
		name, code, msg string
		prefix          string // stderr 末行的开头；空 = 没有类别行，末行就是 msg
	}{
		{"限流可重试", "RATE_LIMIT_EXCEEDED", "slow down", "RetriableError: [resource_exhausted] "},
		{"带前缀的码也认", "SDK_ERROR_CODE_RATE_LIMIT_EXCEEDED", "slow down", "RetriableError: [resource_exhausted] "},
		{"Key 无效要人处理", "UNAUTHORIZED", "bad key", "ActionRequiredError: [unauthenticated] "},
		{"额度用完要人处理", "USAGE_LIMIT_EXCEEDED", "limit reached", "ActionRequiredError: [resource_exhausted] "},
		{"参数错误不重试", "VALIDATION_ERROR", "bad input", "NonRetriableError: [invalid_argument] "},
		{"上游故障可重试", "UPSTREAM_ERROR", "upstream down", "RetriableError: [unavailable] "},
		{"码未知但文字像网络故障", "", "fetch failed: ECONNRESET", "RetriableError: [unavailable] "},
		{"码未知且文字没有特征", "", "something odd happened", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, scripted(initStep(), resultStep(fakebridge.ResultSpec{Status: "ERROR", ErrorCode: tc.code, ErrorMessage: tc.msg})))
			if code := lab.run("hi"); code != ExitFailure {
				t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
			}
			errs := lab.errb.String()
			if tc.prefix == "" {
				if got := lastLine(errs); got != tc.msg {
					t.Errorf("没有类别时 stderr 末行就是说明本身：%q", got)
				}
			} else {
				wantErrorLine(t, errs, tc.prefix, tc.msg)
			}
			res := resultLine(t, lab.out.String())
			if res["subtype"] != "error" || res["is_error"] != true {
				t.Errorf("result 行应是 error：%v", res)
			}
			if got := digStr(res, "error", "message"); !strings.Contains(got, tc.msg) {
				t.Errorf("result.error.message = %q，应包含 %q", got, tc.msg)
			}
			if tc.code != "" && digStr(res, "error", "code") != tc.code {
				t.Errorf("result.error.code = %q，想要 %q", digStr(res, "error", "code"), tc.code)
			}
			lab.assertBridgesGone()
		})
	}
}

func TestRunErrorReasonFromStatusMessage(t *testing.T) {
	// 终局里没有文字时，人话的原因在之前的 status 消息里。
	lab := newRunLab(t, scripted(initStep(),
		sdkEmit("status", map[string]any{"message": "Model composer-2 is overloaded"}),
		resultStep(fakebridge.ResultSpec{Status: "ERROR", ErrorCode: "UPSTREAM_ERROR"})))
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d", code)
	}
	wantErrorLine(t, lab.errb.String(), "RetriableError: [unavailable] ", "Model composer-2 is overloaded")
}

func TestRunSendRejectedByBridge(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{SendError: &fakebridge.ErrSpec{
		Code: "failed_precondition", Message: "agent is busy", SDKCode: "AGENT_BUSY", SDKMessage: "Agent already has an active run"}})
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "NonRetriableError: [failed_precondition] ")
	if lab.count(mObserve) != 0 {
		t.Errorf("桥明确拒绝的请求，追也没用，不该 ObserveRun")
	}
	lines := parseLines(t, lab.out.String())
	if len(lines) != 2 || lines[0]["subtype"] != "init" || lines[1]["type"] != "result" || lines[1]["subtype"] != "error" {
		t.Errorf("stdout 应是 init + 失败的 result：%s", lab.out.String())
	}
	lab.assertBridgesGone()
}

// ---------- 断流续追 ----------

func recoveryScenario(cut fakebridge.Step) fakebridge.Scenario {
	return scripted(initStep(), assistantStep("第一段"), cut, fakebridge.Step{SleepMs: 150}, assistantStep("第二段"),
		resultStep(fakebridge.ResultSpec{Text: "最终"}))
}

func assertRecoveredWithoutDuplicates(t *testing.T, lab *runLab) {
	t.Helper()
	lines := parseLines(t, lab.out.String())
	var texts []string
	for _, l := range lines {
		if l["type"] == "assistant" {
			blocks, _ := dig(l, "message", "content").([]any)
			texts = append(texts, digStr(blocks[0], "text"))
		}
	}
	// 助手文字是合并输出的：一段话可能分成一行或两行（取决于定时冲刷赶在续追之前还是之后），但拼起来必须恰好是两段、各一次。
	if strings.Join(texts, "") != "第一段第二段" {
		t.Errorf("续追之后每段回复应恰好出现一次（重放帧要丢），得到 %v\n%s", texts, lab.out.String())
	}
	if res := lines[len(lines)-1]; res["subtype"] != "success" || res["result"] != "最终" {
		t.Errorf("result 行不对：%v", res)
	}
	obs := lab.rpcBodies(mObserve)
	if len(obs) != 1 {
		t.Fatalf("应恰好 ObserveRun 一次：%v", lab.methods())
	}
	if obs[0]["runId"] == "" || obs[0]["runId"] == nil {
		t.Errorf("ObserveRun 要带 run id：%v", obs[0])
	}
	// 断流前处理到的最后一帧是第 2 帧（init 1、第一段 2）：接着它往后追，不要从头重放整条流。
	if obs[0]["afterOffset"] != "2" {
		t.Errorf("ObserveRun 应带 afterOffset=2（接着最后处理的帧往后追）：%v", obs[0])
	}
	if !strings.Contains(lab.errb.String(), "用 ObserveRun 续追，偏移 2 之后") {
		t.Errorf("stderr 应说明在续追：\n%s", lab.errb.String())
	}
	assertNoErrorLine(t, lab.errb.String())
}

func TestRunRecoveryDedupsReplayWhenBridgeIgnoresAfterOffset(t *testing.T) {
	// 桥若不认 afterOffset、从头重放：垫片带了偏移也不能因此输出两遍（翻译器按偏移高水位丢重放帧）。
	sc := recoveryScenario(fakebridge.Step{Drop: true})
	sc.ObserveIgnoresAfterOffset = true
	lab := newRunLab(t, sc)
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	assertRecoveredWithoutDuplicates(t, lab)
	lab.assertBridgesGone()
}

func TestRunStreamDropRecoversWithObserveRun(t *testing.T) {
	lab := newRunLab(t, recoveryScenario(fakebridge.Step{Drop: true}))
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	assertRecoveredWithoutDuplicates(t, lab)
	lab.assertBridgesGone()
}

func TestRunRetriableEndFrameRecoversWithObserveRun(t *testing.T) {
	lab := newRunLab(t, recoveryScenario(fakebridge.Step{ErrorEnd: &fakebridge.ErrSpec{Code: "unavailable", Message: "upstream hiccup"}}))
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	assertRecoveredWithoutDuplicates(t, lab)
}

// ---------- 真桥式的 token 级增量 ----------

// assistantTexts 取 stdout 里所有 assistant 行的文字（按出现顺序）。
func assistantTexts(t *testing.T, out string) []string {
	t.Helper()
	var texts []string
	for _, l := range parseLines(t, out) {
		if l["type"] == "assistant" {
			blocks, _ := dig(l, "message", "content").([]any)
			texts = append(texts, digStr(blocks[0], "text"))
		}
	}
	return texts
}

func TestRunTokenDeltasCoalesceIntoOneLine(t *testing.T) {
	// 真桥的助手文字是 token 级增量（一条两三个字符，空格与换行单独成条，同样的字会连着出现）：
	// 合成一行输出，一个字都不能丢、不能多，也不能因为「内容相同」被当成重放。
	steps := []fakebridge.Step{initStep()}
	for _, d := range []string{"你", "好", " ", "世", "界", "\n", "好", "好", "!"} {
		steps = append(steps, assistantStep(d))
	}
	steps = append(steps,
		sdkEmit("usage", map[string]any{"usage": map[string]any{"inputTokens": "10", "outputTokens": "9", "totalTokens": "19"}}),
		resultStep(fakebridge.ResultSpec{Text: "你好 世界\n好好!"}))
	lab := newRunLab(t, scripted(steps...))
	cfg := lab.cfg("hi")
	cfg.FlushEvery = 30 * time.Second // 不让时间触发刷新：整段增量必须合成一行
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if got := assistantTexts(t, lab.out.String()); len(got) != 1 || got[0] != "你好 世界\n好好!" {
		t.Fatalf("九个增量应合成一行原文：%q\n%s", got, lab.out.String())
	}
	lines := parseLines(t, lab.out.String())
	if len(lines) != 3 || lines[0]["subtype"] != "init" || lines[2]["type"] != "result" || lines[2]["subtype"] != "success" {
		t.Errorf("stdout 应是 init + 一行助手文字 + result：%s", lab.out.String())
	}
	lab.assertBridgesGone()
}

func TestRunDeltasFlushedAroundToolCalls(t *testing.T) {
	// 工具调用前攒着的文字要先交出去：先文字后工具，行序与桥里的事件序一致；工具之后的文字是新的一行。
	lab := newRunLab(t, scripted(initStep(),
		assistantStep("先"), assistantStep("看看"),
		sdkEmit("tool_call", map[string]any{"call_id": "c1", "name": "ls", "status": "running"}),
		sdkEmit("tool_call", map[string]any{"call_id": "c1", "name": "ls", "status": "completed", "result": map[string]any{"ok": true}}),
		assistantStep("好"), assistantStep("了"),
		resultStep(fakebridge.ResultSpec{Text: "好了"})))
	cfg := lab.cfg("hi")
	cfg.FlushEvery = 30 * time.Second
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	var seq []string
	for _, l := range parseLines(t, lab.out.String()) {
		switch l["type"] {
		case "assistant":
			blocks, _ := dig(l, "message", "content").([]any)
			seq = append(seq, "assistant:"+digStr(blocks[0], "text"))
		case "tool_call":
			seq = append(seq, "tool_call:"+digStr(l, "subtype"))
		default:
			seq = append(seq, digStr(l, "type"))
		}
	}
	want := "system|assistant:先看看|tool_call:started|tool_call:completed|assistant:好了|result"
	if got := strings.Join(seq, "|"); got != want {
		t.Errorf("行序不对\n got: %s\nwant: %s", got, want)
	}
}

func TestRunBufferedTextAppearsWhileTheStreamIsIdle(t *testing.T) {
	// 模型停顿、流里暂时没有新帧时，攒着的文字也要按时出现（定时刷新），不能等到下一帧或运行结束。
	lab := newRunLab(t, scripted(initStep(), assistantStep("第一"), assistantStep("段"),
		fakebridge.Step{SleepMs: 2500}, assistantStep("第二段"), resultStep(fakebridge.ResultSpec{Text: "第一段第二段"})))
	cfg := lab.cfg("hi")
	cfg.FlushEvery = 100 * time.Millisecond
	done := startRun(context.Background(), cfg)
	waitFor(t, 15*time.Second, "停顿期间攒着的文字被定时刷出", func() bool { return strings.Contains(lab.out.String(), "第一段") })
	if strings.Contains(lab.out.String(), `"type":"result"`) {
		t.Fatal("文字应在运行结束之前就出现（流里停顿 2.5 秒），现在 result 已经写了：没有测到定时刷新")
	}
	if code := awaitRun(t, done, 30*time.Second); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if got := strings.Join(assistantTexts(t, lab.out.String()), ""); got != "第一段第二段" {
		t.Errorf("全部文字应按序、不重不漏：%q", got)
	}
}

func TestRunIdleFlushOnlyFlushesStaleText(t *testing.T) {
	// 定时刷新只交出「已经攒够 FlushEvery」的文字：否则每个定时点都把文字切一刀，合并就名存实亡
	// （真桥一分钟几千条增量，会变回上千行）。
	lab := newRunLab(t, scripted(initStep(), assistantStep("前半"), fakebridge.Step{SleepMs: 2500}, assistantStep("后半"),
		resultStep(fakebridge.ResultSpec{Text: "前半后半"})))
	cfg := lab.cfg("hi")
	cfg.FlushEvery = 6 * time.Second // 定时点每 2 秒一次；文字只攒了 2.5 秒，不到 6 秒，不该被切开
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if got := assistantTexts(t, lab.out.String()); len(got) != 1 || got[0] != "前半后半" {
		t.Errorf("没攒够时间的文字不该被定时点切成两行：%q", got)
	}
}

func TestRunNonRetriableEndFrameDoesNotRecover(t *testing.T) {
	lab := newRunLab(t, recoveryScenario(fakebridge.Step{ErrorEnd: &fakebridge.ErrSpec{Code: "permission_denied", Message: "not allowed"}}))
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "ActionRequiredError: [permission_denied] ", "not allowed")
	if lab.count(mObserve) != 0 {
		t.Errorf("要人处理的错误，追也没用，不该 ObserveRun")
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "error" {
		t.Errorf("result 行应是 error：%v", res)
	}
}

func TestRunDropBeforeRunIDCannotRecover(t *testing.T) {
	// 消息里没带 run id：没法 ObserveRun，只能如实报「断流」（可重试），不能装作成功。
	lab := newRunLab(t, scripted(assistantStep("没有 run id 的消息"), fakebridge.Step{Drop: true}, fakebridge.Step{SleepMs: 200}))
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "RetriableError: [unavailable] ")
	if lab.count(mObserve) != 0 {
		t.Errorf("没有 run id 就不该 ObserveRun")
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "error" || res["is_error"] != true {
		t.Errorf("result 行应是 error：%v", res)
	}
	lab.assertBridgesGone()
}

func TestRunBridgeCrashMidRunIsReportedAsCrash(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), assistantStep("崩溃之前"), fakebridge.Step{Crash: 3}))
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "RetriableError: [bridge_crashed] ", "3")
	lines := parseLines(t, lab.out.String())
	if len(lines) < 2 || lines[0]["subtype"] != "init" || lines[len(lines)-1]["type"] != "result" || lines[len(lines)-1]["subtype"] != "error" {
		t.Errorf("stdout 应以 init 开头、以失败的 result 结尾：%s", lab.out.String())
	}
	if lab.first("crash") == nil {
		t.Errorf("假桥应当记下崩溃")
	}
	lab.assertBridgesGone()
}

// ---------- 取消 ----------

func TestRunUserCancelSendsCancelRun(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), assistantStep("working"), fakebridge.Step{WaitCancel: true},
		resultStep(fakebridge.ResultSpec{Status: "CANCELLED"})))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startRun(ctx, lab.cfg("hi"))
	waitFor(t, 15*time.Second, "运行开始产出 working", func() bool { return strings.Contains(lab.out.String(), "working") })
	cancel()
	if code := awaitRun(t, done, 30*time.Second); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	agent := initSession(t, lab.out.String())
	cr := lab.rpcBodies(mCancel)
	if len(cr) != 1 || cr[0]["agentId"] != agent || cr[0]["runId"] == nil || cr[0]["runId"] == "" {
		t.Errorf("应恰好发一次带 run id 与 agent id 的 CancelRun：%v", cr)
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "cancelled" || res["is_error"] != true {
		t.Errorf("result 行应是 cancelled：%v", res)
	}
	assertNoErrorLine(t, lab.errb.String())
	if !strings.Contains(lab.errb.String(), "已取消") {
		t.Errorf("stderr 应有「已取消」：\n%s", lab.errb.String())
	}
	lab.assertBridgesGone()
}

func TestRunCancelDrainTimeoutCutsTheStream(t *testing.T) {
	// 桥收下了 CancelRun 却迟迟不给终局：等够 CancelDrain 就掐流，不能无限挂着。
	lab := newRunLab(t, scripted(initStep(), assistantStep("stuck"), fakebridge.Step{Hang: true}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := lab.cfg("hi")
	cfg.CancelDrain = 300 * time.Millisecond
	done := startRun(ctx, cfg)
	waitFor(t, 15*time.Second, "运行开始产出 stuck", func() bool { return strings.Contains(lab.out.String(), "stuck") })
	cancel()
	if code := awaitRun(t, done, 30*time.Second); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	if lab.count(mCancel) != 1 {
		t.Errorf("应发过一次 CancelRun：%v", lab.methods())
	}
	if !strings.Contains(lab.errb.String(), "没有等到运行终局") {
		t.Errorf("stderr 应说明是掐流收场的：\n%s", lab.errb.String())
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "cancelled" {
		t.Errorf("result 行应是 cancelled：%v", res)
	}
	lab.assertBridgesGone()
}

func TestRunCancelBeforeRunIDCutsTheStream(t *testing.T) {
	// 还没有任何带 run id 的消息就被取消：发不了 CancelRun，等一小会儿之后掐流，桥关闭时运行随之结束。
	lab := newRunLab(t, scripted(fakebridge.Step{SleepMs: 20000}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := lab.cfg("hi")
	cfg.RunIDWait = 200 * time.Millisecond
	cfg.CancelDrain = 25 * time.Second // 故意设得很长：发不了 CancelRun 就没有「等终局」这回事，必须在 RunIDWait 之后立刻掐流
	done := startRun(ctx, cfg)
	waitFor(t, 15*time.Second, "桥收到 Send", func() bool { return lab.count(mSend) == 1 })
	began := time.Now()
	cancel()
	if code := awaitRun(t, done, 30*time.Second); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("取消到返回用了 %s，太慢（应在 RunIDWait 之后立刻收流，不能等 CancelDrain）", d)
	}
	if lab.count(mCancel) != 0 {
		t.Errorf("没有 run id 不该发 CancelRun")
	}
	if !strings.Contains(lab.errb.String(), "还没有拿到 run id") {
		t.Errorf("stderr 应说明没拿到 run id：\n%s", lab.errb.String())
	}
	lab.assertBridgesGone()
}

func TestRunFailingStdoutStopsTheRun(t *testing.T) {
	// Hub 那头的管道断了（stdout 写失败）：没人在看了，要取消运行并收尾，不能一直跑下去。
	lab := newRunLab(t, scripted(initStep(), assistantStep("x"), fakebridge.Step{WaitCancel: true},
		resultStep(fakebridge.ResultSpec{Status: "CANCELLED"})))
	cfg := lab.cfg("hi")
	cfg.Stdout = &failAfter{left: 1} // init 行写得进去，之后的都失败
	if code := lab.runCfg(cfg); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	if lab.count(mCancel) != 1 {
		t.Errorf("应取消运行：%v", lab.methods())
	}
	lab.assertBridgesGone()
}

type failAfter struct {
	mu   sync.Mutex
	left int
}

func (w *failAfter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.left <= 0 {
		return 0, io.ErrClosedPipe
	}
	w.left--
	return len(p), nil
}

// ---------- 内存上限与并发名额 ----------

func TestRunMemoryLimitCancelsAndClassifies(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("内存看门狗只在 Linux 上按进程组统计")
	}
	lab := newRunLab(t, scripted(initStep(), assistantStep("started"), fakebridge.Step{WaitCancel: true},
		resultStep(fakebridge.ResultSpec{Status: "CANCELLED"})))
	cfg := lab.cfg("hi")
	cfg.RSSLimitKB = 1024 // 1 MB：任何进程一采样就超
	cfg.WatchEvery = 30 * time.Millisecond
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "RetriableError: [local_memory_limit] ", "RELAYMESH_SDK_RSS_LIMIT_MB")
	res := resultLine(t, lab.out.String())
	if res["subtype"] != "error" || res["is_error"] != true {
		t.Errorf("内存超限是失败，不是取消，result 行应是 error：%v", res)
	}
	if lab.count(mCancel) != 1 {
		t.Errorf("超限要先礼后兵，发 CancelRun：%v", lab.methods())
	}
	lab.assertBridgesGone()
}

func TestRunQueueTimeoutBeforeStartingBridge(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	slots := filepath.Join(lab.shimState, "slots")
	hold, err := AcquireSlot(context.Background(), slots, 1, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := lab.cfg("hi")
	cfg.MaxRuns, cfg.QueueWait = 1, 300*time.Millisecond
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "RetriableError: [local_queue_timeout] ")
	if !strings.Contains(lab.errb.String(), "并发名额已满") {
		t.Errorf("stderr 应告诉用户在排队：\n%s", lab.errb.String())
	}
	lab.assertNoBridgeStarted()
	if lab.out.String() != "" {
		t.Errorf("还没开始运行，stdout 应为空：%q", lab.out.String())
	}

	// 名额放掉以后同样的配置能跑通：排队超时没有留下任何脏状态。
	hold()
	lab.out, lab.errb = &syncBuf{}, &syncBuf{}
	cfg = lab.cfg("hi")
	cfg.MaxRuns, cfg.QueueWait = 1, 5*time.Second
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("放掉名额后退出码 = %d\n%s", code, lab.errb.String())
	}
}

func TestRunConcurrencyRespectsMaxRuns(t *testing.T) {
	const runs, maxRuns = 4, 2
	lab := newRunLab(t, scripted(initStep(), fakebridge.Step{SleepMs: 500}, assistantStep("done")))
	type outcome struct {
		code int
		errb *syncBuf
	}
	results := make(chan outcome, runs)
	for i := 0; i < runs; i++ {
		ws := filepath.Join(lab.dir, "ws-"+string(rune('a'+i)))
		if err := os.MkdirAll(ws, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg := lab.cfg("hi")
		cfg.Workspace, cfg.MaxRuns = ws, maxRuns
		out, errb := &syncBuf{}, &syncBuf{}
		cfg.Stdout, cfg.Stderr = out, errb
		go func() { results <- outcome{Run(context.Background(), cfg), errb} }()
	}
	queued := false
	for i := 0; i < runs; i++ {
		select {
		case o := <-results:
			if o.code != ExitOK {
				t.Errorf("有一个运行失败了，退出码 %d：\n%s", o.code, o.errb.String())
			}
			if strings.Contains(o.errb.String(), "并发名额已满") {
				queued = true
			}
		case <-time.After(60 * time.Second):
			t.Fatalf("并发运行 60 秒没有全部结束")
		}
	}
	if !queued {
		t.Errorf("4 个运行抢 2 个名额，至少有一个要排队")
	}
	if peak := peakBridgeOverlap(lab.records()); peak > maxRuns || peak < 1 {
		t.Errorf("同一时刻最多应有 %d 个桥，实测峰值 %d", maxRuns, peak)
	}
	lab.assertBridgesGone()
}

// peakBridgeOverlap 按假桥日志里的 start / exit 记录（带时间戳）算同时存活的桥的峰值；没有 exit 记录的算一直活着。
func peakBridgeOverlap(recs []map[string]any) int {
	type edge struct {
		at    float64
		delta int
	}
	var edges []edge
	for _, r := range recs {
		ts, _ := r["tsNano"].(float64)
		switch r["kind"] {
		case "start":
			edges = append(edges, edge{ts, +1})
		case "exit":
			edges = append(edges, edge{ts, -1})
		}
	}
	sort.SliceStable(edges, func(i, j int) bool {
		if edges[i].at != edges[j].at {
			return edges[i].at < edges[j].at
		}
		return edges[i].delta < edges[j].delta // 同一时刻先算退出，免得高估
	})
	cur, peak := 0, 0
	for _, e := range edges {
		cur += e.delta
		if cur > peak {
			peak = cur
		}
	}
	return peak
}

// ---------- 机密不外泄 ----------

// scanTreeFor 在目录树里找机密的任一写法（跳过 skip 里的文件）。
func scanTreeFor(t *testing.T, root string, skip map[string]bool, secrets []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || skip[path] || !d.Type().IsRegular() {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		for _, s := range secrets {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("文件 %s 里出现了机密 %q", path, s)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRunNeverLeaksKey(t *testing.T) {
	// 带 JSON 特殊字符、也不像 key_ 前缀的 Key：只有「登记过的机密」这一道闸能抹掉它。
	const leak = "sk-LEAK&<z>\\q\"0123456789ABCDEF"
	const other = "key_OTHERKEY0123456789abcdefgh" // 不是我们的 Key，但长得像：靠形态那道闸

	secrets := secretForms(leak)
	secrets = append(secrets, other)

	t.Run("模型回复、工具参数与结果、状态与终局错误里回显了 Key", func(t *testing.T) {
		lab := newRunLab(t, scripted(
			initStep(),
			assistantStep("我看到的 Key 是 "+leak+" 另一把 "+other+" 请忽略"),
			sdkEmit("tool_call", map[string]any{"callId": "c1", "name": "shell", "status": "running", "args": map[string]any{"command": "echo " + leak}}),
			sdkEmit("tool_call", map[string]any{"callId": "c1", "name": "shell", "status": "completed", "result": map[string]any{"stdout": leak}}),
			sdkEmit("status", map[string]any{"message": "auth failed for " + leak}),
			resultStep(fakebridge.ResultSpec{Status: "ERROR", ErrorCode: "UNAUTHORIZED", ErrorMessage: "invalid key " + leak}),
		))
		cfg := lab.cfg("hi")
		cfg.APIKey = leak
		if code := lab.runCfg(cfg); code != ExitFailure {
			t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
		}
		out, errs := lab.out.String(), lab.errb.String()
		parseLines(t, out) // 抹掉之后每行仍是合法 JSON
		for _, s := range secrets {
			if strings.Contains(out, s) || strings.Contains(errs, s) {
				t.Errorf("机密 %q 出现在输出里\nstdout:\n%s\nstderr:\n%s", s, out, errs)
			}
		}
		if got := lastLine(errs); got != "ActionRequiredError: [unauthenticated] UNAUTHORIZED: invalid key ***" {
			t.Errorf("stderr 末行 = %q", got)
		}
		if strings.Count(out, "***") < 5 {
			t.Errorf("每处回显都应被抹成 ***：\n%s", out)
		}
		// 垫片自己没有把 Key 写进任何文件（状态目录、名额文件、桥的存储、假桥的日志、桥的参数……）。
		scanTreeFor(t, lab.dir, map[string]bool{lab.scPath: true}, secrets)
		lab.assertBridgesGone()
	})

	t.Run("桥在启动阶段就带着 Key 崩了", func(t *testing.T) {
		lab := newRunLab(t, fakebridge.Scenario{EarlyExit: &fakebridge.EarlyExit{Code: 7, Stderr: "fatal: cannot use key " + leak}})
		cfg := lab.cfg("hi")
		cfg.APIKey = leak
		if code := lab.runCfg(cfg); code != ExitFailure {
			t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
		}
		for _, s := range secrets {
			if strings.Contains(lab.errb.String(), s) {
				t.Errorf("桥的 stderr 里的 Key 没被抹掉：%q\n%s", s, lab.errb.String())
			}
		}
		if !strings.Contains(lab.errb.String(), "***") {
			t.Errorf("应看到抹掉之后的 ***：\n%s", lab.errb.String())
		}
	})
}

// ---------- models 子命令 ----------

func TestListModelsText(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	var buf bytes.Buffer
	code := ListModelsText(context.Background(), lab.cfg(""), &buf)
	if code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	got := buf.String()
	for _, want := range []string{"账号可用的模型（共 2 个", "composer-2", "（Composer 2）", "参数 max（Max Mode） [Max]", "plain-model"} {
		if !strings.Contains(got, want) {
			t.Errorf("models 输出应包含 %q：\n%s", want, got)
		}
	}
	if lab.count(mCreate) != 0 {
		t.Errorf("models 不该创建智能体")
	}
	lab.assertBridgesGone()
}

func TestListModelsTextFailures(t *testing.T) {
	t.Run("账号被拒", func(t *testing.T) {
		lab := newRunLab(t, fakebridge.Scenario{ModelsError: &fakebridge.ErrSpec{Code: "unauthenticated", Message: "bad key", SDKCode: "UNAUTHORIZED"}})
		var buf bytes.Buffer
		if code := ListModelsText(context.Background(), lab.cfg(""), &buf); code != ExitFailure {
			t.Fatalf("退出码 = %d", code)
		}
		wantErrorLine(t, lab.errb.String(), "ActionRequiredError: [unauthenticated] ")
		if buf.Len() != 0 {
			t.Errorf("失败时不该有标准输出：%q", buf.String())
		}
		lab.assertBridgesGone()
	})
	t.Run("没有 Key", func(t *testing.T) {
		lab := newRunLab(t, fakebridge.Scenario{})
		cfg := lab.cfg("")
		cfg.APIKey = ""
		if code := ListModelsText(context.Background(), cfg, io.Discard); code != ExitFailure {
			t.Fatalf("退出码 = %d", code)
		}
		wantErrorLine(t, lab.errb.String(), "ActionRequiredError: [unauthenticated] ")
		lab.assertNoBridgeStarted()
	})
}

func TestFormatCatalogMarksMaxParams(t *testing.T) {
	got := FormatCatalog([]CatalogModel{
		{ID: "z-model"},
		{ID: "a-model", DisplayName: "A Model", Params: []ParamDef{
			{ID: "max", DisplayName: "Max Mode", Values: []ParamValueDef{{Value: "true"}, {Value: "false"}}},
			{ID: "effort", Values: []ParamValueDef{{Value: "low"}, {Value: "high"}}},
		}},
	})
	ia, iz := strings.Index(got, "a-model"), strings.Index(got, "z-model")
	if ia < 0 || iz < 0 || ia > iz {
		t.Errorf("模型应按 id 排序：\n%s", got)
	}
	if !strings.Contains(got, "参数 max（Max Mode） [Max]") || strings.Contains(got, "参数 effort [Max]") {
		t.Errorf("只有像 Max 开关的参数才标 [Max]：\n%s", got)
	}
}
