package terminal

import (
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agentstate"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
)

// #381 P1：SDK 垫片（relaymesh-sdk-agent）输出的 stream-json 与错误行，必须被 Hub 现有的解析与分类原样认得。
// 这里不 mock 任何一边：翻译器真的把 SDK 桥的流消息翻成行，喂给真正的 streamParser；错误行喂给真正的 classifyRunExit。
// 改坏翻译映射（事件名、call_id、结果里的 success / error 键、result 的 subtype）或错误分类表，都会让这里失败。

// sdkRun 把一串 SDK 流消息经翻译器翻成 stream-json 输出（含开头的 init 与结尾的 result），返回整份输出。
func sdkRun(t *testing.T, outcome sdkbridge.Outcome, raws ...string) string {
	t.Helper()
	tr := sdkbridge.NewTranslator(sdkbridge.TranslatorConfig{SessionID: "sdk-agent-7", Model: "composer-2", Cwd: "/work"})
	var sb strings.Builder
	write := func(ls []sdkbridge.Line) {
		for _, l := range ls {
			sb.Write(l)
			sb.WriteByte('\n')
		}
	}
	write(tr.Init())
	for _, raw := range raws {
		m, err := sdkbridge.ParseStreamMessage([]byte(raw))
		if err != nil {
			t.Fatalf("ParseStreamMessage(%s): %v", raw, err)
		}
		write(tr.Message(m))
	}
	// 与运行器一致：翻译器会把相邻的助手文字增量合成一行，结束时、写 result 行之前必须 Flush，否则最后一段文字没有出口。
	write(tr.Flush())
	write([]sdkbridge.Line{tr.ResultLine(outcome)})
	return sb.String()
}

func sdkMsgRaw(typ, payload string) string {
	return `{"sdkMessage":{"type":"` + typ + `","message":` + payload + `}}`
}

func signalNames(sigs []runSignal) []string {
	out := make([]string, 0, len(sigs))
	for _, s := range sigs {
		n := s.Name
		if s.Tool != "" {
			n += ":" + s.Tool
		}
		if s.Status != "" {
			n += ":" + s.Status
		}
		out = append(out, n)
	}
	return out
}

func TestSDKBridgeTranslationFeedsHubStreamParser(t *testing.T) {
	out := sdkRun(t, sdkbridge.Outcome{Status: sdkbridge.StatusFinished, Result: sdkbridge.RunResult{Text: "all done"}},
		sdkMsgRaw("system", `{"subtype":"init","agent_id":"sdk-agent-7","run_id":"r1"}`), // SDK 自己的 init 不应重复
		sdkMsgRaw("thinking", `{"text":"hmm"}`),
		sdkMsgRaw("assistant", `{"message":{"role":"assistant","content":[{"type":"text","text":"let me look"}]}}`),
		sdkMsgRaw("tool_call", `{"call_id":"c1","name":"shell","status":"running","args":{"command":"ls"}}`),
		sdkMsgRaw("tool_call", `{"call_id":"c1","name":"shell","status":"completed","result":{"stdout":"x"}}`),
		sdkMsgRaw("tool_call", `{"call_id":"c2","name":"read","status":"running","args":{"path":"/a"}}`),
		sdkMsgRaw("tool_call", `{"call_id":"c2","name":"read","status":"error","result":"no such file"}`),
		sdkMsgRaw("tool_call", `{"call_id":"c3","name":"WebSearch","status":"running"}`),
		sdkMsgRaw("tool_call", `{"call_id":"c3","name":"WebSearch","status":"completed","result":{}}`),
		sdkMsgRaw("assistant", `{"message":{"role":"assistant","content":[{"type":"text","text":"finished"}]}}`),
	)
	var p streamParser
	sigs := p.Feed([]byte(out))
	got := signalNames(sigs)
	want := []string{
		agentstate.EvPrompt,
		agentstate.EvThought,
		agentstate.EvResponse,
		agentstate.EvToolStart + ":Shell",
		agentstate.EvToolEnd + ":Shell",
		agentstate.EvToolStart + ":Read",
		agentstate.EvToolFail + ":Read",
		agentstate.EvToolStart + ":WebSearch",
		agentstate.EvToolEnd + ":WebSearch",
		agentstate.EvResponse,
		agentstate.EvStop + ":" + agentstate.StopCompleted,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Hub 解析出的信号不对\n got: %q\nwant: %q\n输出：\n%s", got, want, out)
	}
	if sigs[0].Conv != "sdk-agent-7" {
		t.Errorf("init 里的 session_id 应成为 Hub 学到的对话编号：%q", sigs[0].Conv)
	}
	if p.InFlight() != 0 {
		t.Errorf("结束后不应有在途工具：%d", p.InFlight())
	}
}

func TestSDKBridgeParallelToolCallsKeepFlightsStraight(t *testing.T) {
	out := sdkRun(t, sdkbridge.Outcome{Status: sdkbridge.StatusFinished},
		sdkMsgRaw("tool_call", `{"call_id":"a","name":"grep","status":"running"}`),
		sdkMsgRaw("tool_call", `{"call_id":"b","name":"glob","status":"running"}`),
		sdkMsgRaw("tool_call", `{"call_id":"b","name":"glob","status":"completed","result":{}}`),
		sdkMsgRaw("tool_call", `{"call_id":"a","name":"grep","status":"completed","result":{}}`),
	)
	var p streamParser
	got := signalNames(p.Feed([]byte(out)))
	want := []string{
		agentstate.EvPrompt,
		agentstate.EvToolStart + ":Grep",
		agentstate.EvToolStart + ":Glob",
		agentstate.EvToolEnd + ":Glob",
		agentstate.EvToolStart + ":Grep", // 并行调用：Glob 结束后状态指回仍在途的 Grep
		agentstate.EvToolEnd + ":Grep",
		agentstate.EvStop + ":" + agentstate.StopCompleted,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("并行工具调用\n got: %q\nwant: %q", got, want)
	}
}

func TestSDKBridgeFailedAndCancelledRunsEndAsStopError(t *testing.T) {
	cases := map[string]sdkbridge.Outcome{
		"error":     {Status: sdkbridge.StatusError, Failure: sdkbridge.Failure{Message: "boom"}},
		"expired":   {Status: sdkbridge.StatusExpired},
		"cancelled": {Status: sdkbridge.StatusCancelled, Cancelled: true},
	}
	for name, o := range cases {
		out := sdkRun(t, o)
		var p streamParser
		got := signalNames(p.Feed([]byte(out)))
		want := agentstate.EvStop + ":" + agentstate.StopError
		if len(got) == 0 || got[len(got)-1] != want {
			t.Errorf("%s：最后一个信号应是 %s，得到 %q", name, want, got)
		}
	}
}

func TestSDKBridgeOutputIsRobustToHubChunking(t *testing.T) {
	// Hub 读输出的边界会落在一行中间：逐字节喂也要得到同样的信号序列。
	out := sdkRun(t, sdkbridge.Outcome{Status: sdkbridge.StatusFinished},
		sdkMsgRaw("assistant", `{"message":{"role":"assistant","content":[{"type":"text","text":"你好 \"quoted\" <tag>"}]}}`),
		sdkMsgRaw("tool_call", `{"call_id":"k1","name":"shell","status":"running","args":{"command":"echo 中文"}}`),
		sdkMsgRaw("tool_call", `{"call_id":"k1","name":"shell","status":"completed","result":"ok"}`),
	)
	var whole streamParser
	want := signalNames(whole.Feed([]byte(out)))
	var bytewise streamParser
	var got []runSignal
	for i := 0; i < len(out); i++ {
		got = append(got, bytewise.Feed([]byte{out[i]})...)
	}
	if strings.Join(signalNames(got), "\n") != strings.Join(want, "\n") {
		t.Fatalf("逐字节喂入的结果与整块喂入不同\n got: %q\nwant: %q", signalNames(got), want)
	}
}

// TestSDKBridgeErrorLinesAreRecognizedByHubClassifier：垫片打在 stderr 末行的错误，必须被 classifyRunExit 认成对应的类别，
// 并且括号里的码要么是 Hub 有中文说明的 Connect 码，要么是垫片自造的本地码（Hub 显示成「错误码 xxx」）。
func TestSDKBridgeErrorLinesAreRecognizedByHubClassifier(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		class RunExitClass
		retry bool
		known bool // 括号里的码在 Hub 的中文说明表里
	}{
		{"限流可重试", &sdkbridge.ConnectError{Code: "resource_exhausted", SDK: &sdkbridge.SDKErrorDetails{Code: "RATE_LIMIT_EXCEEDED", Message: "slow down"}}, ExitRetriable, true, true},
		{"上游故障可重试", &sdkbridge.ConnectError{Code: "unavailable", SDK: &sdkbridge.SDKErrorDetails{Code: "UPSTREAM_ERROR"}}, ExitRetriable, true, true},
		{"登录失效要人处理", &sdkbridge.ConnectError{Code: "unauthenticated", SDK: &sdkbridge.SDKErrorDetails{Code: "UNAUTHORIZED"}}, ExitActionRequired, false, true},
		{"套餐不足要人处理", &sdkbridge.ConnectError{Code: "permission_denied", SDK: &sdkbridge.SDKErrorDetails{Code: "PLAN_REQUIRED"}}, ExitActionRequired, false, true},
		{"额度用尽要人处理", &sdkbridge.ConnectError{Code: "resource_exhausted", SDK: &sdkbridge.SDKErrorDetails{Code: "USAGE_LIMIT_EXCEEDED"}}, ExitActionRequired, false, true},
		{"模型无效不重试", &sdkbridge.ConnectError{Code: "invalid_argument", SDK: &sdkbridge.SDKErrorDetails{Code: "INVALID_MODEL"}}, ExitNonRetriable, false, true},
		{"智能体不存在不重试", &sdkbridge.ConnectError{Code: "not_found", SDK: &sdkbridge.SDKErrorDetails{Code: "AGENT_NOT_FOUND"}}, ExitNonRetriable, false, true},
		{"桥缺失要人处理", sdkbridge.ErrBridgeMissing, ExitActionRequired, false, false},
		{"桥版本不兼容不重试", sdkbridge.ErrBridgeIncompat, ExitNonRetriable, false, false},
		{"没有 Key 要人处理", sdkbridge.ErrNoKey, ExitActionRequired, false, true},
		{"Key 文件不安全要人处理", sdkbridge.ErrKeyFile, ExitActionRequired, false, false},
		{"桥崩溃可重试", sdkbridge.ErrBridgeExited, ExitRetriable, true, false},
		{"内存超限可重试", sdkbridge.ErrMemoryLimit, ExitRetriable, true, false}, // #400
		{"排队超时可重试", sdkbridge.ErrQueueTimeout, ExitRetriable, true, false},
		{"流断了可重试", sdkbridge.ErrStreamTruncated, ExitRetriable, true, true},
	}
	for _, c := range cases {
		f := sdkbridge.Classify(c.err)
		line := f.ErrorLine()
		rec := model.TerminalRun{State: model.RunFailed, PreviewTail: "{\"type\":\"result\"}\n某些诊断\n" + line + "\n", Command: "relaymesh-sdk-agent -p --resume x"}
		got := classifyRunExit(rec)
		if got.Class != c.class || got.Retry != c.retry {
			t.Errorf("%s：Hub 分成 %s（retry=%v），期望 %s（retry=%v）；错误行：%s", c.name, got.Class, got.Retry, c.class, c.retry, line)
		}
		if _, ok := cliCodeText[got.Code]; ok != c.known {
			t.Errorf("%s：码 %q 在 Hub 说明表里 = %v，期望 %v", c.name, got.Code, ok, c.known)
		}
		if strings.Contains(line, "\n") {
			t.Errorf("%s：错误行必须单行：%q", c.name, line)
		}
	}
}

func TestSDKBridgeNoPreviousChatsLineIsRecognizedForContinue(t *testing.T) {
	line := sdkbridge.Classify(sdkbridge.ErrNoPreviousChats).ErrorLine()
	if !hasNoPreviousChats(line + "\n") {
		t.Fatalf("Hub 应认得垫片打的这一行：%q", line)
	}
	exit := 1
	rec := model.TerminalRun{State: model.RunFailed, ExitCode: &exit, PreviewTail: line + "\n",
		Command: "relaymesh-sdk-agent -p --continue --approve-mcps --trust --workspace '/w' --output-format stream-json 'hi'"}
	got := classifyRunExit(rec)
	if got.Class != ExitActionRequired || got.Retry || got.Text != noPreviousChatsText {
		t.Errorf("--continue 找不到旧对话应归「要人处理」并给出专门说明：%+v", got)
	}
	// 命令里没有 --continue 时不套用专门说明（只会落到「未知」，只通知不重试）。
	rec.Command = "relaymesh-sdk-agent -p --resume abc --workspace '/w' --output-format stream-json 'hi'"
	if got := classifyRunExit(rec); got.Class != ExitUnknown || got.Retry {
		t.Errorf("非 --continue 的运行不该套用：%+v", got)
	}
}

func TestSDKBridgeMultilineMessageStillOneRecognizedLine(t *testing.T) {
	f := sdkbridge.Classify(&sdkbridge.ConnectError{Code: "internal", Message: "line1\nline2\r\nline3", SDK: &sdkbridge.SDKErrorDetails{Code: "INTERNAL_ERROR"}})
	rec := model.TerminalRun{State: model.RunFailed, PreviewTail: "noise\n" + f.ErrorLine() + "\n"}
	got := classifyRunExit(rec)
	if got.Class != ExitRetriable || got.Code != "internal" {
		t.Errorf("多行说明应压成一行再被认出：%+v", got)
	}
	if !strings.Contains(got.Raw, "line1 line2 line3") {
		t.Errorf("原行应是压平后的：%q", got.Raw)
	}
}
