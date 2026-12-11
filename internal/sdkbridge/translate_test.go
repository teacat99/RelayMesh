package sdkbridge

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// fakeClock 是可手动拨动的时钟（思考心跳合并用）。
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newTestTranslator(opts ...func(*TranslatorConfig)) (*Translator, *fakeClock) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	cfg := TranslatorConfig{SessionID: "agent-1", Model: "composer-2", Cwd: "/work", Now: clk.now}
	for _, o := range opts {
		o(&cfg)
	}
	return NewTranslator(cfg), clk
}

// feed 解开一条原始流消息再翻译，返回输出行（字符串）。
func feed(t *testing.T, tr *Translator, raw string) []string {
	t.Helper()
	m, err := ParseStreamMessage([]byte(raw))
	if err != nil {
		t.Fatalf("ParseStreamMessage(%s): %v", raw, err)
	}
	var out []string
	for _, l := range tr.Message(m) {
		out = append(out, string(l))
	}
	return out
}

func sdkMsg(typ, payload string) string {
	return `{"sdkMessage":{"type":"` + typ + `","message":` + payload + `},"offset":"o1"}`
}

// feedFlush 先翻译一条消息，再把攒着的助手文字交出去：助手文字是合并输出的（见 TranslatorConfig.FlushEvery），
// 单测要看到成品行时用它。
func feedFlush(t *testing.T, tr *Translator, raw string) []string {
	t.Helper()
	return append(feed(t, tr, raw), lineStrings(tr.Flush())...)
}

// delta 是一条真桥那样的助手文字增量（带数字偏移）。
func delta(off int, text string) string {
	b, _ := json.Marshal(text)
	return `{"sdkMessage":{"type":"assistant","message":{"type":"assistant","agent_id":"agent-1","run_id":"run-1",` +
		`"message":{"role":"assistant","content":[{"type":"text","text":` + string(b) + `}]}}},"offset":"` + strconv.Itoa(off) + `"}`
}

// play 像运行器那样处理一帧：先 Replayed 丢重放帧，再 Message 翻译。
func play(t *testing.T, tr *Translator, raw string) []string {
	t.Helper()
	m, err := ParseStreamMessage([]byte(raw))
	if err != nil {
		t.Fatalf("ParseStreamMessage(%s): %v", raw, err)
	}
	if tr.Replayed(m) {
		return nil
	}
	return lineStrings(tr.Message(m))
}

// textOf 取一行 assistant 输出里的文字。
func textOf(t *testing.T, line string) string {
	t.Helper()
	var p struct {
		Message struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(line), &p); err != nil || len(p.Message.Content) != 1 {
		t.Fatalf("不是一行 assistant 输出：%v\n%s", err, line)
	}
	return p.Message.Content[0].Text
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("行数 = %d，期望 %d\n got: %q\nwant: %q", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 行不一致\n got: %s\nwant: %s", i, got[i], want[i])
		}
	}
}

func TestInitOnlyOnce(t *testing.T) {
	tr, _ := newTestTranslator()
	got := tr.Init()
	if len(got) != 1 {
		t.Fatalf("Init() 行数 = %d", len(got))
	}
	want := `{"type":"system","subtype":"init","session_id":"agent-1","model":"composer-2","cwd":"/work"}`
	if string(got[0]) != want {
		t.Errorf("init 行\n got: %s\nwant: %s", got[0], want)
	}
	if again := tr.Init(); again != nil {
		t.Errorf("第二次 Init() 应返回 nil，得到 %q", again)
	}
}

func TestInitOmitsEmptyOptionalFields(t *testing.T) {
	tr, _ := newTestTranslator(func(c *TranslatorConfig) { c.Model, c.Cwd = "", "" })
	wantLines(t, lineStrings(tr.Init()), `{"type":"system","subtype":"init","session_id":"agent-1"}`)
}

func lineStrings(ls []Line) []string {
	var out []string
	for _, l := range ls {
		out = append(out, string(l))
	}
	return out
}

func TestSDKSystemInitIsDropped(t *testing.T) {
	tr, _ := newTestTranslator()
	got := feed(t, tr, sdkMsg("system", `{"subtype":"init","agent_id":"agent-1","run_id":"run-1","model":{"id":"composer-2"}}`))
	wantLines(t, got)
}

func TestAssistantTextBlocksJoined(t *testing.T) {
	tr, _ := newTestTranslator()
	got := feedFlush(t, tr, sdkMsg("assistant", `{"agent_id":"agent-1","run_id":"run-1","message":{"role":"assistant","content":[`+
		`{"type":"text","text":"你好，"},{"type":"tool_use","id":"t1","name":"shell","input":{"command":"ls"}},{"type":"text","text":"world <b>&</b>"}]}}`))
	wantLines(t, got, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"你好，world <b>&</b>"}]},"session_id":"agent-1"}`)
}

func TestAssistantTypelessBlocksCountAsText(t *testing.T) {
	// 没有 type 的块当文字（老写法 / 简写），type 是别的（图片等）的块不算。
	tr, _ := newTestTranslator()
	got := feedFlush(t, tr, sdkMsg("assistant", `{"message":{"role":"assistant","content":[{"text":"无类型的块"},{"type":"image","text":"不是文字"}]}}`))
	wantLines(t, got, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"无类型的块"}]},"session_id":"agent-1"}`)
}

func TestAssistantStringContentAndEmpty(t *testing.T) {
	tr, _ := newTestTranslator()
	got := feedFlush(t, tr, sdkMsg("assistant", `{"message":{"role":"assistant","content":"plain"}}`))
	wantLines(t, got, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"plain"}]},"session_id":"agent-1"}`)
	// 只有 tool_use 块、没有文字：不产出行（工具由 tool_call 事件体现）。
	wantLines(t, feedFlush(t, tr, sdkMsg("assistant", `{"message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"shell"}]}}`)))
	// 整段只有空白：不值得一行。
	wantLines(t, feedFlush(t, tr, sdkMsg("assistant", `{"message":{"role":"assistant","content":[{"type":"text","text":"  \n"}]}}`)))
}

func TestReplayedDropsFramesAtOrBelowTheHighWaterMark(t *testing.T) {
	tr, _ := newTestTranslator()
	at := func(off string) StreamMessage {
		m, err := ParseStreamMessage([]byte(`{"sdkMessage":{"type":"status","message":{"status":"RUNNING"}},"offset":"` + off + `"}`))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if tr.LastOffset() != "" {
		t.Fatalf("还没处理任何帧，LastOffset 应为空：%q", tr.LastOffset())
	}
	for _, off := range []string{"1", "2", "3"} {
		if tr.Replayed(at(off)) {
			t.Errorf("偏移 %s 是新帧，不该当重放", off)
		}
	}
	// 从头重放：1、2、3 都已经处理过。
	for _, off := range []string{"1", "2", "3", "2"} {
		if !tr.Replayed(at(off)) {
			t.Errorf("偏移 %s 不超过高水位 3，应当重放帧", off)
		}
	}
	if tr.Replayed(at("4")) {
		t.Error("偏移 4 超过高水位，是新帧")
	}
	if !tr.Replayed(at("4")) {
		t.Error("偏移 4 已经处理过，再来就是重放")
	}
	if tr.LastOffset() != "4" {
		t.Errorf("LastOffset = %q，想要 4", tr.LastOffset())
	}
	if tr.Replays() != 5 {
		t.Errorf("Replays = %d，想要 5（1、2、3、2、4 各丢一次）", tr.Replays())
	}
}

func TestReplayedNeverDropsFramesWithoutNumericOffset(t *testing.T) {
	// 偏移为空或不是数字的帧不参与去重：宁可重复，不可丢。
	tr, _ := newTestTranslator()
	for _, off := range []string{"", "o1", "abc", "-1", "1.5"} {
		m, err := ParseStreamMessage([]byte(`{"sdkMessage":{"type":"status","message":{"status":"RUNNING"}},"offset":"` + off + `"}`))
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if tr.Replayed(m) {
				t.Errorf("偏移 %q 不是数字，不该去重", off)
			}
		}
	}
	if tr.LastOffset() != "" || tr.Replays() != 0 {
		t.Errorf("没有数字偏移：LastOffset=%q Replays=%d", tr.LastOffset(), tr.Replays())
	}
	// 数字偏移之后再来非数字偏移，高水位不动。
	if m, _ := ParseStreamMessage([]byte(`{"sdkMessage":{"type":"status","message":{}},"offset":"7"}`)); tr.Replayed(m) {
		t.Fatal("偏移 7 是新帧")
	}
	if m, _ := ParseStreamMessage([]byte(`{"sdkMessage":{"type":"status","message":{}},"offset":"x"}`)); tr.Replayed(m) {
		t.Error("非数字偏移不该被当重放")
	}
	if tr.LastOffset() != "7" {
		t.Errorf("LastOffset = %q，想要 7", tr.LastOffset())
	}
}

func TestRepeatedDeltaContentIsNeverDeduped(t *testing.T) {
	// 真桥的助手文字是 token 级增量：「好」「好」「 is」「\n」会重复无数次。去重只能按偏移，不能按内容。
	tr, _ := newTestTranslator()
	for i := 1; i <= 5; i++ {
		wantLines(t, play(t, tr, delta(i, "好")))
	}
	got := lineStrings(tr.Flush())
	if len(got) != 1 || textOf(t, got[0]) != "好好好好好" {
		t.Fatalf("五个相同的增量应原样拼成一行：%q", got)
	}
	// 同样的偏移再来一遍（重放）才会被丢。
	for i := 1; i <= 5; i++ {
		wantLines(t, play(t, tr, delta(i, "好")))
	}
	wantLines(t, lineStrings(tr.Flush()))
}

func TestAssistantDeltasCoalescedUntilFlush(t *testing.T) {
	tr, _ := newTestTranslator()
	for i, s := range []string{"你", "好", "!"} {
		wantLines(t, play(t, tr, delta(i+1, s)))
	}
	got := lineStrings(tr.Flush())
	if len(got) != 1 || textOf(t, got[0]) != "你好!" {
		t.Fatalf("三个增量应合成一行 你好!：%q", got)
	}
	wantLines(t, lineStrings(tr.Flush())) // 没有攒着的了
}

func TestAssistantFlushesWhenBytesThresholdReached(t *testing.T) {
	tr, _ := newTestTranslator(func(c *TranslatorConfig) { c.FlushBytes = 6 })
	wantLines(t, play(t, tr, delta(1, "你"))) // 3 字节
	got := play(t, tr, delta(2, "好"))        // 恰好 6 字节：达到阈值就交出去
	if len(got) != 1 || textOf(t, got[0]) != "你好" {
		t.Fatalf("满 6 字节应合成一行：%q", got)
	}
	wantLines(t, play(t, tr, delta(3, "!"))) // 新的一段重新攒
	if got := lineStrings(tr.Flush()); len(got) != 1 || textOf(t, got[0]) != "!" {
		t.Errorf("余下的应是 !：%q", got)
	}
}

func TestAssistantFlushesWhenOldEnough(t *testing.T) {
	tr, clk := newTestTranslator(func(c *TranslatorConfig) { c.FlushEvery = 250 * time.Millisecond })
	wantLines(t, play(t, tr, delta(1, "a")))
	clk.t = clk.t.Add(249 * time.Millisecond)
	wantLines(t, play(t, tr, delta(2, "b"))) // 距第一个增量 249 毫秒：还不到
	clk.t = clk.t.Add(1 * time.Millisecond)
	got := play(t, tr, delta(3, "c")) // 恰好 250 毫秒：交出去，三个增量合成一行
	if len(got) != 1 || textOf(t, got[0]) != "abc" {
		t.Fatalf("满 250 毫秒应合成一行 abc：%q", got)
	}
	// 新的一段从它自己的第一个增量重新计时。
	clk.t = clk.t.Add(10 * time.Second)
	wantLines(t, play(t, tr, delta(4, "d")))
	clk.t = clk.t.Add(249 * time.Millisecond)
	wantLines(t, play(t, tr, delta(5, "e")))
}

func TestFlushStaleOnlyAfterFlushEvery(t *testing.T) {
	tr, clk := newTestTranslator(func(c *TranslatorConfig) { c.FlushEvery = 250 * time.Millisecond })
	wantLines(t, lineStrings(tr.FlushStale())) // 什么都没攒：不能出行
	wantLines(t, play(t, tr, delta(1, "a")))
	wantLines(t, lineStrings(tr.FlushStale()))
	clk.t = clk.t.Add(249 * time.Millisecond)
	wantLines(t, lineStrings(tr.FlushStale()))
	clk.t = clk.t.Add(1 * time.Millisecond)
	got := lineStrings(tr.FlushStale())
	if len(got) != 1 || textOf(t, got[0]) != "a" {
		t.Fatalf("攒满 250 毫秒应交出去：%q", got)
	}
	wantLines(t, lineStrings(tr.FlushStale())) // 已经交出，不重复
	wantLines(t, lineStrings(tr.Flush()))
}

func TestAssistantTextFlushedBeforeOtherEvents(t *testing.T) {
	tr, _ := newTestTranslator()
	wantLines(t, play(t, tr, delta(1, "先看看")))
	got := play(t, tr, `{"sdkMessage":{"type":"tool_call","message":{"call_id":"c1","name":"ls","status":"running"}},"offset":"2"}`)
	if len(got) != 2 || textOf(t, got[0]) != "先看看" || !strings.Contains(got[1], `"type":"tool_call"`) {
		t.Fatalf("工具调用开始前，攒着的文字要先交出去（先文字后工具）：%q", got)
	}
	// 思考心跳同理。
	wantLines(t, play(t, tr, delta(3, "再想想")))
	got = play(t, tr, `{"sdkMessage":{"type":"thinking","message":{"text":"hmm"}},"offset":"4"}`)
	if len(got) != 2 || textOf(t, got[0]) != "再想想" || !strings.Contains(got[1], `"type":"thinking"`) {
		t.Fatalf("思考心跳前也要先交出文字：%q", got)
	}
}

func TestSilentEventsDoNotFlushPendingText(t *testing.T) {
	// 不出行的事件（status、usage、未知类型、保活）不该把攒着的文字提前挤出去，也不能弄丢它。
	tr, _ := newTestTranslator()
	wantLines(t, play(t, tr, delta(1, "还在攒")))
	wantLines(t, play(t, tr, `{"sdkMessage":{"type":"status","message":{"status":"RUNNING","message":"hi"}},"offset":"2"}`))
	wantLines(t, play(t, tr, `{"sdkMessage":{"type":"usage","message":{"usage":{"inputTokens":"1"}}},"offset":"3"}`))
	wantLines(t, play(t, tr, `{"sdkMessage":{"type":"brand_new","message":{}},"offset":"4"}`))
	wantLines(t, play(t, tr, `{}`))
	if got := lineStrings(tr.Flush()); len(got) != 1 || textOf(t, got[0]) != "还在攒" {
		t.Fatalf("攒着的文字应原样保留：%q", got)
	}
}

func TestAssistantWhitespaceDeltasKeptInsideText(t *testing.T) {
	// 空格、换行本身就是一个增量；丢了它们，单词会粘在一起、段落会塌掉。
	tr, _ := newTestTranslator()
	for i, s := range []string{"a", " ", "b", "\n", "c"} {
		wantLines(t, play(t, tr, delta(i+1, s)))
	}
	got := lineStrings(tr.Flush())
	if len(got) != 1 || textOf(t, got[0]) != "a b\nc" {
		t.Fatalf("空白增量要原样保留：%q", got)
	}
	// 整段只有空白：不出行，但也不残留到下一段。
	wantLines(t, play(t, tr, delta(6, " ")))
	wantLines(t, play(t, tr, delta(7, "\n")))
	wantLines(t, lineStrings(tr.Flush()))
	wantLines(t, play(t, tr, delta(8, "x")))
	if got := lineStrings(tr.Flush()); len(got) != 1 || textOf(t, got[0]) != "x" {
		t.Errorf("只有空白的那段应被丢掉，不该混进下一段：%q", got)
	}
}

func TestTranslatorDefaultsAndExplicitSettings(t *testing.T) {
	c := NewTranslator(TranslatorConfig{}).cfg
	if c.FlushEvery != 250*time.Millisecond || c.FlushBytes != 2<<10 || c.MaxText != 32<<10 || c.MaxPayload != 8<<10 ||
		c.MaxTurn != 4*(32<<10) || c.ThinkEvery != time.Second || c.Now == nil {
		t.Errorf("默认值不对：%+v", c)
	}
	// MaxTurn 的默认值跟着 MaxText 走。
	if got := NewTranslator(TranslatorConfig{MaxText: 1000}).cfg.MaxTurn; got != 4000 {
		t.Errorf("MaxTurn 默认应是 4×MaxText：%d", got)
	}
	// 显式给的值不被默认值盖掉。
	c = NewTranslator(TranslatorConfig{FlushEvery: time.Second, FlushBytes: 7, MaxText: 100, MaxPayload: 50, MaxTurn: 55, ThinkEvery: 3 * time.Second}).cfg
	if c.FlushEvery != time.Second || c.FlushBytes != 7 || c.MaxText != 100 || c.MaxPayload != 50 || c.MaxTurn != 55 || c.ThinkEvery != 3*time.Second {
		t.Errorf("显式设置被改了：%+v", c)
	}
}

// 真桥（cursor-sdk-bridge 1.0.0 / SDK 1.5.4）一次最小运行的整条流，取自 P2 真实试跑（只把 agent / run / request 编号换成占位）。
var realBridgeStream = []string{
	`{"sdkMessage":{"type":"status","message":{"type":"status","agent_id":"agent-A","run_id":"run-A","status":"RUNNING"}},"offset":"1"}`,
	`{"sdkMessage":{"type":"assistant","message":{"type":"assistant","agent_id":"agent-A","run_id":"run-A","message":{"role":"assistant","content":[{"type":"text","text":"P"}]}}},"offset":"2"}`,
	`{"sdkMessage":{"type":"assistant","message":{"type":"assistant","agent_id":"agent-A","run_id":"run-A","message":{"role":"assistant","content":[{"type":"text","text":"ONG"}]}}},"offset":"3"}`,
	`{"sdkMessage":{"type":"usage","message":{"type":"usage","agent_id":"agent-A","run_id":"run-A","usage":{"inputTokens":6091,"outputTokens":53,"cacheReadTokens":5888,"cacheWriteTokens":0,"totalTokens":6144}}},"offset":"4"}`,
	`{"sdkMessage":{"type":"status","message":{"type":"status","agent_id":"agent-A","run_id":"run-A","status":"FINISHED"}},"offset":"5"}`,
	`{"result":{"agentId":"agent-A","runId":"run-A","status":"RUN_LIFECYCLE_STATUS_FINISHED","result":{"runId":"run-A","agentId":"agent-A","status":"RUN_LIFECYCLE_STATUS_FINISHED","result":"PONG","model":{"id":"gpt-5-mini"},"durationMs":"40003","createdAt":"2026-12-05T13:09:29.689Z","usage":{"inputTokens":"6091","outputTokens":"53","cacheReadTokens":"5888","totalTokens":"6144"},"requestId":"req-A"}},"offset":"6"}`,
	`{"done":{"agentId":"agent-A","runId":"run-A"},"offset":"7"}`,
}

func TestRealBridgeStreamFixture(t *testing.T) {
	tr, _ := newTestTranslator()
	var lines []string
	var sr StreamResult
	for _, raw := range realBridgeStream {
		m, err := ParseStreamMessage([]byte(raw))
		if err != nil {
			t.Fatalf("真桥的帧解析失败：%v\n%s", err, raw)
		}
		if m.Kind == KindDone {
			break // 运行器遇到 done 就停
		}
		if tr.Replayed(m) {
			t.Fatalf("第一遍不该有重放帧：%s", raw)
		}
		if m.Kind == KindResult {
			sr = m.Result
		}
		lines = append(lines, lineStrings(tr.Message(m))...)
	}
	lines = append(lines, lineStrings(tr.Flush())...)
	lines = append(lines, string(tr.ResultLine(Outcome{Status: sr.Status, Result: sr.Result})))
	if len(lines) != 2 || textOf(t, lines[0]) != "PONG" {
		t.Fatalf("真桥的两个增量「P」「ONG」应合成一行 PONG，再接 result：%q", lines)
	}
	for _, want := range []string{`"subtype":"success"`, `"is_error":false`, `"result":"PONG"`, `"duration_ms":40003`, `"request_id":"req-A"`,
		`"inputTokens":6091`, `"cacheReadTokens":5888`, `"totalTokens":6144`} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("result 行缺 %s：%s", want, lines[1])
		}
	}
	if tr.LastOffset() != "6" {
		t.Errorf("done 之前处理到的最大偏移应是 6：%q", tr.LastOffset())
	}
	// 断流后若桥从头重放（不认 afterOffset）：整条流一帧都不该再产出。
	for _, raw := range realBridgeStream[:6] {
		m, _ := ParseStreamMessage([]byte(raw))
		if !tr.Replayed(m) {
			t.Errorf("重放帧没被丢掉：%s", raw)
		}
	}
}

func TestToolCallIdWithNewlineStaysOneLine(t *testing.T) {
	// 真桥的 call id 是「call_…\nfc_…」两段拼起来的，里面真有换行；输出行必须仍是单行合法 JSON。
	tr, _ := newTestTranslator()
	got := play(t, tr, `{"sdkMessage":{"type":"tool_call","message":{"call_id":"call_X\nfc_Y","name":"glob","status":"running","args":{"globPattern":"*"}}},"offset":"1"}`)
	if len(got) != 1 || strings.ContainsAny(got[0], "\r\n") || !json.Valid([]byte(got[0])) {
		t.Fatalf("应是一行合法 JSON：%q", got)
	}
	if !strings.Contains(got[0], `"call_id":"call_X\nfc_Y"`) || !strings.Contains(got[0], `"globToolCall":{"args":{"globPattern":"*"}}`) {
		t.Errorf("call id 与 glob 参数应原样保留：%s", got[0])
	}
}

func TestReplayedFirstFrameAtOffsetZeroIsNotAReplay(t *testing.T) {
	// 偏移从 0 起算的桥：第一帧不能因为「不超过初始高水位 0」被当成重放丢掉。
	tr, _ := newTestTranslator()
	m, _ := ParseStreamMessage([]byte(`{"sdkMessage":{"type":"status","message":{}},"offset":"0"}`))
	if tr.Replayed(m) {
		t.Fatal("偏移 0 的第一帧是新帧")
	}
	if tr.LastOffset() != "0" {
		t.Errorf("LastOffset = %q，想要 0", tr.LastOffset())
	}
	if !tr.Replayed(m) {
		t.Error("同一偏移再来一次才是重放")
	}
}

func TestLastTextIsTheCurrentTurnOnly(t *testing.T) {
	tr, _ := newTestTranslator()
	play(t, tr, delta(1, "第一段"))
	if tr.LastText() != "第一段" {
		t.Fatalf("LastText = %q", tr.LastText())
	}
	start := `{"sdkMessage":{"type":"tool_call","message":{"call_id":"c1","name":"ls","status":"running"}},"offset":"2"}`
	play(t, tr, start)
	if tr.LastText() != "" {
		t.Errorf("工具调用一开始，上一段就到此为止：%q", tr.LastText())
	}
	play(t, tr, delta(3, "第二段"))
	// 重放的 started（同一个 call id）不能把当前回合清掉。
	play(t, tr, strings.Replace(start, `"offset":"2"`, `"offset":"o-replay"`, 1))
	if tr.LastText() != "第二段" {
		t.Errorf("重放的 started 不该清掉回合：%q", tr.LastText())
	}
	// completed 不开新回合：工具之后的收尾话属于同一段。
	play(t, tr, `{"sdkMessage":{"type":"tool_call","message":{"call_id":"c1","name":"ls","status":"completed"}},"offset":"4"}`)
	play(t, tr, delta(5, "收尾"))
	if tr.LastText() != "第二段收尾" {
		t.Errorf("completed 之后的文字应接在当前回合后面：%q", tr.LastText())
	}
	// 回合里的文字包含空白增量（终局缺文本时兜底要原样）。
	tr2, _ := newTestTranslator()
	play(t, tr2, delta(1, "a"))
	play(t, tr2, delta(2, " "))
	play(t, tr2, delta(3, "b"))
	if tr2.LastText() != "a b" {
		t.Errorf("回合文字应含空白增量：%q", tr2.LastText())
	}
}

func TestTurnTextCapKeepsUTF8AndMarksTruncation(t *testing.T) {
	tr, _ := newTestTranslator(func(c *TranslatorConfig) { c.MaxTurn = 9 })
	play(t, tr, delta(1, "中文测")) // 恰好 9 字节：放得下，不算截断
	if tr.LastText() != "中文测" {
		t.Fatalf("恰好放满不该截断：%q", tr.LastText())
	}
	play(t, tr, delta(2, "试"))
	if tr.LastText() != "中文测"+truncatedNote {
		t.Fatalf("超出上限应截断并带说明：%q", tr.LastText())
	}
	play(t, tr, delta(3, "再来"))
	if tr.LastText() != "中文测"+truncatedNote {
		t.Errorf("已经截断，后面的不再累计：%q", tr.LastText())
	}
	// 上限落在一个汉字中间：退到字符边界。
	tr2, _ := newTestTranslator(func(c *TranslatorConfig) { c.MaxTurn = 10 })
	play(t, tr2, delta(1, "中文测试"))
	if got := tr2.LastText(); got != "中文测"+truncatedNote || !utf8.ValidString(got) {
		t.Errorf("上限落在字符中间应退到边界：%q", got)
	}
	// 退到边界之后还剩 1 字节空位：已经截断了，后面再短的增量也不能接上去。
	play(t, tr2, delta(2, "a"))
	if got := tr2.LastText(); got != "中文测"+truncatedNote {
		t.Errorf("截断之后一个字节也不该再累计：%q", got)
	}
	// 新回合（工具调用开始）解除截断。
	play(t, tr2, `{"sdkMessage":{"type":"tool_call","message":{"call_id":"c9","name":"ls","status":"running"}},"offset":"3"}`)
	play(t, tr2, delta(4, "新"))
	if tr2.LastText() != "新" {
		t.Errorf("新回合应从头累计、不再带截断说明：%q", tr2.LastText())
	}
}

func TestThinkingCoalescedPerSecond(t *testing.T) {
	tr, clk := newTestTranslator()
	think := sdkMsg("thinking", `{"text":"hmm","thinking_duration_ms":10}`)
	want := `{"type":"thinking","subtype":"delta","session_id":"agent-1"}`
	wantLines(t, feed(t, tr, think), want)
	clk.t = clk.t.Add(300 * time.Millisecond)
	wantLines(t, feed(t, tr, think)) // 一秒内的第二条被合并
	clk.t = clk.t.Add(800 * time.Millisecond)
	wantLines(t, feed(t, tr, think), want) // 距上一条输出已 1.1 秒
}

func TestToolCallKnownKindStartedAndCompleted(t *testing.T) {
	tr, _ := newTestTranslator()
	got := feed(t, tr, sdkMsg("tool_call", `{"call_id":"c1","name":"shell","status":"running","args":{"command":"ls -la"}}`))
	wantLines(t, got, `{"type":"tool_call","subtype":"started","call_id":"c1","tool_call":{"shellToolCall":{"args":{"command":"ls -la"}}},"session_id":"agent-1"}`)
	got = feed(t, tr, sdkMsg("tool_call", `{"call_id":"c1","name":"shell","status":"completed","args":{"command":"ls -la"},"result":{"stdout":"a\nb","exit_code":0}}`))
	wantLines(t, got, `{"type":"tool_call","subtype":"completed","call_id":"c1","tool_call":{"shellToolCall":{"args":{"command":"ls -la"},"result":{"success":{"stdout":"a\nb","exit_code":0}}}},"session_id":"agent-1"}`)
}

func TestToolCallErrorHasErrorKey(t *testing.T) {
	tr, _ := newTestTranslator()
	got := feed(t, tr, sdkMsg("tool_call", `{"call_id":"c2","name":"read","status":"error","args":{"path":"/nope"},"result":"no such file"}`))
	wantLines(t, got, `{"type":"tool_call","subtype":"completed","call_id":"c2","tool_call":{"readToolCall":{"args":{"path":"/nope"},"result":{"error":{"message":"no such file"}}}},"session_id":"agent-1"}`)
	// 结果不是字符串、而是 {message}：也能取到。
	got = feed(t, tr, sdkMsg("tool_call", `{"call_id":"c3","name":"edit","status":"error","result":{"message":"denied"}}`))
	wantLines(t, got, `{"type":"tool_call","subtype":"completed","call_id":"c3","tool_call":{"editToolCall":{"result":{"error":{"message":"denied"}}}},"session_id":"agent-1"}`)
	// 什么原因都没有：给一个通用的说明，保证 error 键在。
	got = feed(t, tr, sdkMsg("tool_call", `{"call_id":"c4","name":"grep","status":"error"}`))
	wantLines(t, got, `{"type":"tool_call","subtype":"completed","call_id":"c4","tool_call":{"grepToolCall":{"result":{"error":{"message":"工具调用失败"}}}},"session_id":"agent-1"}`)
}

func TestToolCallUnknownNameUsesFunctionForm(t *testing.T) {
	tr, _ := newTestTranslator()
	got := feed(t, tr, sdkMsg("tool_call", `{"call_id":"c5","name":"WebSearch","status":"running","args":{"q":"x"}}`))
	wantLines(t, got, `{"type":"tool_call","subtype":"started","call_id":"c5","tool_call":{"function":{"args":{"q":"x"},"name":"WebSearch"}},"session_id":"agent-1"}`)
	// 没有名字：用 tool 兜底，Hub 不会取到空名。
	got = feed(t, tr, sdkMsg("tool_call", `{"call_id":"c6","status":"running"}`))
	wantLines(t, got, `{"type":"tool_call","subtype":"started","call_id":"c6","tool_call":{"function":{"name":"tool"}},"session_id":"agent-1"}`)
}

func TestToolCallSnakeAndCamelKeys(t *testing.T) {
	tr, _ := newTestTranslator()
	a := feed(t, tr, sdkMsg("tool_call", `{"callId":"cc1","name":"ls","status":"running"}`))
	b := feed(t, tr, sdkMsg("tool_call", `{"call_id":"cc2","name":"ls","status":"running"}`))
	if len(a) != 1 || !strings.Contains(a[0], `"call_id":"cc1"`) || len(b) != 1 || !strings.Contains(b[0], `"call_id":"cc2"`) {
		t.Fatalf("两种写法都应认：a=%q b=%q", a, b)
	}
}

func TestToolCallReplayDedupedPerStatus(t *testing.T) {
	tr, _ := newTestTranslator()
	start := sdkMsg("tool_call", `{"call_id":"c7","name":"shell","status":"running"}`)
	done := sdkMsg("tool_call", `{"call_id":"c7","name":"shell","status":"completed","result":{}}`)
	if len(feed(t, tr, start)) != 1 {
		t.Fatal("started 第一次应产出")
	}
	wantLines(t, feed(t, tr, start)) // 重放的 started 丢弃
	if len(feed(t, tr, done)) != 1 {
		t.Fatal("completed 第一次应产出（与 started 的键不同）")
	}
	wantLines(t, feed(t, tr, done))
}

func TestToolCallOversizedPayloadReplacedByNote(t *testing.T) {
	tr, _ := newTestTranslator(func(c *TranslatorConfig) { c.MaxPayload = 64 })
	big := `"` + strings.Repeat("x", 200) + `"`
	got := feed(t, tr, sdkMsg("tool_call", `{"call_id":"c8","name":"read","status":"completed","args":{"path":"/a"},"result":`+big+`}`))
	if len(got) != 1 {
		t.Fatalf("行数 = %d", len(got))
	}
	if !strings.Contains(got[0], `"result":{"success":{"bytes":202,"truncated":true}}`) {
		t.Errorf("超限的结果应换成说明对象：%s", got[0])
	}
	if !strings.Contains(got[0], `"args":{"path":"/a"}`) {
		t.Errorf("未超限的参数应原样保留：%s", got[0])
	}
}

func TestToolCallUnknownStatusIgnored(t *testing.T) {
	tr, _ := newTestTranslator()
	wantLines(t, feed(t, tr, sdkMsg("tool_call", `{"call_id":"c9","name":"shell","status":"weird"}`)))
	if tr.Ignored() != 1 {
		t.Errorf("Ignored() = %d，期望 1", tr.Ignored())
	}
}

func TestStatusMessageRemembersFailureText(t *testing.T) {
	tr, _ := newTestTranslator()
	wantLines(t, feed(t, tr, sdkMsg("status", `{"status":"RUNNING","agent_id":"agent-1","run_id":"run-1"}`)))
	if tr.FailureText() != "" {
		t.Errorf("没有文字的 status 不应登记")
	}
	wantLines(t, feed(t, tr, sdkMsg("status", `{"status":"ERROR","message":"rate limited, retry later"}`)))
	if tr.FailureText() != "rate limited, retry later" {
		t.Errorf("FailureText() = %q", tr.FailureText())
	}
}

func TestUnknownAndEmptyAndOtherEnvelopesIgnored(t *testing.T) {
	tr, _ := newTestTranslator()
	wantLines(t, feed(t, tr, sdkMsg("brand_new_type", `{"x":1}`)))
	wantLines(t, feed(t, tr, `{}`))                                                      // 保活
	wantLines(t, feed(t, tr, `{"interactionUpdate":{"type":"text-delta","update":{}}}`)) // 没请求过的信封
	wantLines(t, feed(t, tr, `{"someFutureEnvelope":{"a":1},"offset":"o2"}`))
	// 已知但对状态无意义的类型（user / task / request）静默丢弃，不算「未知」。
	wantLines(t, feed(t, tr, sdkMsg("user", `{"message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`)))
	wantLines(t, feed(t, tr, sdkMsg("task", `{"status":"running","text":"sub"}`)))
	if tr.Ignored() != 4 {
		t.Errorf("Ignored() = %d，期望 4（未知类型 1 + 保活 1 + 其他信封 2）", tr.Ignored())
	}
}

func TestUsageMessagesNestedAndFlat(t *testing.T) {
	tr, _ := newTestTranslator()
	feed(t, tr, sdkMsg("usage", `{"usage":{"inputTokens":"10","outputTokens":5,"totalTokens":15}}`))
	if u := tr.Usage(); u == nil || u.Input != 10 || u.Output != 5 || u.Total != 15 {
		t.Fatalf("嵌套写法的用量 = %+v", u)
	}
	feed(t, tr, sdkMsg("usage", `{"input_tokens":30,"output_tokens":9,"total_tokens":39}`))
	if u := tr.Usage(); u == nil || u.Input != 30 || u.Total != 39 {
		t.Fatalf("平铺写法（snake_case）的用量应取最近一条，得到 %+v", u)
	}
	feed(t, tr, sdkMsg("usage", `{"agent_id":"a"}`)) // 没有数字：不覆盖
	if u := tr.Usage(); u == nil || u.Input != 30 {
		t.Fatalf("空用量消息不应覆盖已有值：%+v", u)
	}
}

func TestResultLineSuccess(t *testing.T) {
	tr, _ := newTestTranslator()
	got := string(tr.ResultLine(Outcome{
		Status: StatusFinished,
		Result: RunResult{Text: "done", DurationMs: 1234, RequestID: "req-1", Usage: &TokenUsage{Input: 3, Output: 4, Total: 7}},
	}))
	want := `{"type":"result","subtype":"success","is_error":false,"duration_ms":1234,"result":"done","session_id":"agent-1","request_id":"req-1","usage":{"inputTokens":3,"outputTokens":4,"cacheReadTokens":0,"cacheWriteTokens":0,"totalTokens":7}}`
	if got != want {
		t.Errorf("成功的 result 行\n got: %s\nwant: %s", got, want)
	}
}

func TestResultLineErrorUsesStatusTextAndCode(t *testing.T) {
	tr, _ := newTestTranslator()
	feed(t, tr, sdkMsg("status", `{"status":"ERROR","message":"model is overloaded"}`))
	got := string(tr.ResultLine(Outcome{Status: StatusError, Result: RunResult{DurationMs: 9}, ErrorCode: "UPSTREAM_ERROR"}))
	want := `{"type":"result","subtype":"error","is_error":true,"duration_ms":9,"result":"","session_id":"agent-1","error":{"code":"UPSTREAM_ERROR","message":"model is overloaded"}}`
	if got != want {
		t.Errorf("失败的 result 行\n got: %s\nwant: %s", got, want)
	}
}

func TestResultLineCancelledAndExpired(t *testing.T) {
	tr, _ := newTestTranslator()
	cancelled := string(tr.ResultLine(Outcome{Status: StatusCancelled, Cancelled: true}))
	if !strings.Contains(cancelled, `"subtype":"cancelled","is_error":true`) {
		t.Errorf("取消应写 cancelled：%s", cancelled)
	}
	// 我们取消、但终局状态还没到：以 Cancelled 为准。
	byUs := string(tr.ResultLine(Outcome{Status: StatusRunning, Cancelled: true}))
	if !strings.Contains(byUs, `"subtype":"cancelled"`) {
		t.Errorf("Cancelled=true 应写 cancelled：%s", byUs)
	}
	// 终局状态是 CANCELLED、但不是我们取消的（Cancelled=false）：如实写 cancelled，不能当成普通失败。
	bySDK := string(tr.ResultLine(Outcome{Status: StatusCancelled}))
	if !strings.Contains(bySDK, `"subtype":"cancelled","is_error":true`) {
		t.Errorf("状态 CANCELLED 应写 cancelled：%s", bySDK)
	}
	expired := string(tr.ResultLine(Outcome{Status: StatusExpired}))
	if !strings.Contains(expired, `"subtype":"error","is_error":true`) {
		t.Errorf("EXPIRED 应按错误写：%s", expired)
	}
}

func TestResultLineFallsBackToLastTextAndUsageMessage(t *testing.T) {
	tr, _ := newTestTranslator()
	feed(t, tr, sdkMsg("assistant", `{"message":{"role":"assistant","content":[{"type":"text","text":"final words"}]}}`))
	feed(t, tr, sdkMsg("usage", `{"usage":{"inputTokens":1,"outputTokens":2,"totalTokens":3}}`))
	got := string(tr.ResultLine(Outcome{Status: StatusFinished}))
	if !strings.Contains(got, `"result":"final words"`) {
		t.Errorf("终局没有文本时应取最近一段助手文字：%s", got)
	}
	if !strings.Contains(got, `"usage":{"inputTokens":1,"outputTokens":2,`) {
		t.Errorf("终局没有用量时应取最近一条 usage 消息：%s", got)
	}
	// 终局自带用量时以终局为准。
	got = string(tr.ResultLine(Outcome{Status: StatusFinished, Result: RunResult{Usage: &TokenUsage{Input: 100, Total: 100}}}))
	if !strings.Contains(got, `"inputTokens":100`) {
		t.Errorf("终局自带用量应优先：%s", got)
	}
}

func TestLimitTextKeepsUTF8Valid(t *testing.T) {
	tr, _ := newTestTranslator(func(c *TranslatorConfig) { c.MaxText = 10 })
	got := feedFlush(t, tr, sdkMsg("assistant", `{"message":{"role":"assistant","content":[{"type":"text","text":"中文测试内容很长很长很长"}]}}`))
	if len(got) != 1 {
		t.Fatalf("行数 = %d", len(got))
	}
	var parsed struct {
		Message struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(got[0]), &parsed); err != nil {
		t.Fatalf("输出不是合法 JSON：%v\n%s", err, got[0])
	}
	text := parsed.Message.Content[0].Text
	if !utf8.ValidString(text) {
		t.Errorf("截断后的文本不是合法 UTF-8：%q", text)
	}
	if !strings.HasSuffix(text, truncatedNote) {
		t.Errorf("截断的文本应带说明后缀：%q", text)
	}
}

func TestLimitTextCutsOnRuneBoundaries(t *testing.T) {
	// 编码成 JSON 时，无效的 UTF-8 会被悄悄换成 U+FFFD，所以只看输出行合不合法抓不到「把字符切断」：这里直接看裁出来的文本。
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"短于上限原样返回", "短", 10, "短"},
		{"恰好等于上限原样返回", "abcdefghij", 10, "abcdefghij"},
		{"ASCII 超限直接裁", "abcdefghijklmno", 10, "abcdefghij" + truncatedNote},
		{"三字节字符被切在中间：退到字符边界", "中文测试内容", 10, "中文测" + truncatedNote},
		{"上限正好落在字符边界", "中文测试内容", 9, "中文测" + truncatedNote},
		{"四字节字符被切在中间", "😀😀😀😀", 10, "😀😀" + truncatedNote},
		{"上限比第一个字符还小：只剩说明", "中文", 1, truncatedNote},
	}
	for _, c := range cases {
		tr, _ := newTestTranslator(func(cfg *TranslatorConfig) { cfg.MaxText = c.max })
		got := tr.limitText(c.in)
		if got != c.want {
			t.Errorf("%s：limitText(%q, %d) = %q，想要 %q", c.name, c.in, c.max, got, c.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s：结果不是合法 UTF-8：%q", c.name, got)
		}
	}
}

func TestEveryOutputLineIsSingleLineJSON(t *testing.T) {
	tr, _ := newTestTranslator()
	lines := tr.Init()
	for _, raw := range []string{
		sdkMsg("assistant", `{"message":{"role":"assistant","content":[{"type":"text","text":"a\nb\r\nc\u2028d"}]}}`),
		sdkMsg("tool_call", `{"call_id":"x","name":"shell","status":"completed","args":{"command":"echo\n1"},"result":"multi\nline"}`),
	} {
		m, _ := ParseStreamMessage([]byte(raw))
		lines = append(lines, tr.Message(m)...)
	}
	lines = append(lines, tr.ResultLine(Outcome{Status: StatusFinished, Result: RunResult{Text: "x\ny"}}))
	for _, l := range lines {
		if strings.ContainsAny(string(l), "\n\r") {
			t.Errorf("输出行里不能有原始换行：%q", l)
		}
		if !json.Valid(l) {
			t.Errorf("输出行不是合法 JSON：%q", l)
		}
	}
}

// 计划模式的方案只在 createPlan 的参数里：翻成一条助手文字，紧跟在工具调用行后面；Hub 的回复里就有方案本身。
func TestCreatePlanBecomesAssistantText(t *testing.T) {
	const plan = "# 方案\n1. 读代码\n2. 改它\n```go\nfmt.Println(\"x\")\n```"
	planJSON, _ := json.Marshal(plan)
	toolMsg := func(id, name, status, argsKey, args string) string {
		return sdkMsg("tool_call", `{"call_id":"`+id+`","name":"`+name+`","status":"`+status+`","`+argsKey+`":`+args+`}`)
	}
	args := `{"plan":` + string(planJSON) + `,"name":"重构","todos":[{"id":"1"}]}`

	t.Run("started 里就有方案：工具行之后紧跟一行助手文字", func(t *testing.T) {
		tr, _ := newTestTranslator()
		got := feed(t, tr, toolMsg("p1", "createPlan", "running", "args", args))
		if len(got) != 2 || !strings.Contains(got[0], `"subtype":"started"`) || !strings.Contains(got[0], `"function":{"args":`) || !strings.Contains(got[0], `"name":"createPlan"`) {
			t.Fatalf("应当是工具行 + 助手行：%q", got)
		}
		if textOf(t, got[1]) != plan || !strings.Contains(got[1], `"type":"assistant"`) || !strings.Contains(got[1], `"session_id":"agent-1"`) {
			t.Errorf("助手行应带完整方案正文：%s", got[1])
		}
		// completed 里再出现同一份方案：只出工具行（方案已经出过）。
		got = feed(t, tr, toolMsg("p1", "createPlan", "completed", "args", args))
		if len(got) != 1 || !strings.Contains(got[0], `"subtype":"completed"`) {
			t.Errorf("同一次调用里的方案只出一次：%q", got)
		}
		// 重放 started：什么都不出。
		wantLines(t, feed(t, tr, toolMsg("p1", "createPlan", "running", "args", args)))
		// 方案也计入当前回合：运行被取消时终局拿它兜底。
		if tr.LastText() != plan {
			t.Errorf("LastText = %q", tr.LastText())
		}
	})

	t.Run("方案在 completed 才出现", func(t *testing.T) {
		tr, _ := newTestTranslator()
		if got := feed(t, tr, toolMsg("p2", "createPlan", "running", "args", `{}`)); len(got) != 1 {
			t.Fatalf("started 没有方案时只有工具行：%q", got)
		}
		got := feed(t, tr, toolMsg("p2", "createPlan", "completed", "args", args))
		if len(got) != 2 || textOf(t, got[1]) != plan {
			t.Errorf("completed 里第一次出现的方案要翻出来：%q", got)
		}
	})

	t.Run("名字与参数的写法", func(t *testing.T) {
		for _, tc := range []struct{ name, key, args string }{
			{"create_plan", "args", `{"plan":"A"}`},
			{"CreatePlan", "args", `{"plan":"A"}`},
			{" createplan ", "args", `{"plan":"A"}`},
			{"createPlan", "arguments", `{"plan":"A"}`},
			{"createPlan", "input", `{"plan":"A"}`},
			{"createPlan", "arguments", `"{\"plan\":\"A\"}"`}, // 参数是「JSON 对象的字符串」
			{"createPlan", "args", `{"plan":"  A \n"}`},       // 前后空白去掉
		} {
			tr, _ := newTestTranslator()
			got := feed(t, tr, toolMsg("pn", tc.name, "running", tc.key, tc.args))
			if len(got) != 2 || textOf(t, got[1]) != "A" {
				t.Errorf("%s / %s / %s：应翻出方案 A：%q", tc.name, tc.key, tc.args, got)
			}
		}
	})

	t.Run("不该翻的", func(t *testing.T) {
		for name, tc := range map[string]struct{ tool, args string }{
			"别的工具带 plan 参数": {"shell", `{"plan":"A"}`},
			"没有参数":          {"createPlan", ``},
			"plan 为空":       {"createPlan", `{"plan":""}`},
			"plan 只有空白":     {"createPlan", `{"plan":"  \n "}`},
			"plan 不是字符串":    {"createPlan", `{"plan":{"a":1}}`},
			"参数不是对象":        {"createPlan", `[1,2]`},
			"参数是坏的字符串":      {"createPlan", `"not json"`},
		} {
			tr, _ := newTestTranslator()
			payload := `{"call_id":"px","name":"` + tc.tool + `","status":"running"`
			if tc.args != "" {
				payload += `,"args":` + tc.args
			}
			got := feed(t, tr, sdkMsg("tool_call", payload+`}`))
			if len(got) != 1 || !strings.Contains(got[0], `"type":"tool_call"`) {
				t.Errorf("%s：只该有工具行：%q", name, got)
			}
		}
	})

	t.Run("先交出攒着的文字，顺序是 文字 → 工具行 → 方案", func(t *testing.T) {
		tr, _ := newTestTranslator()
		wantLines(t, play(t, tr, delta(1, "我来出方案")))
		got := play(t, tr, `{"sdkMessage":{"type":"tool_call","message":{"call_id":"p3","name":"createPlan","status":"running","args":{"plan":"P"}}},"offset":"2"}`)
		if len(got) != 3 || textOf(t, got[0]) != "我来出方案" || !strings.Contains(got[1], `"type":"tool_call"`) || textOf(t, got[2]) != "P" {
			t.Fatalf("顺序不对：%q", got)
		}
	})

	t.Run("不同调用里的同一份方案各出一次", func(t *testing.T) {
		tr, _ := newTestTranslator()
		a := feed(t, tr, toolMsg("pa", "createPlan", "running", "args", `{"plan":"同一份"}`))
		b := feed(t, tr, toolMsg("pb", "createPlan", "running", "args", `{"plan":"同一份"}`))
		if len(a) != 2 || len(b) != 2 {
			t.Errorf("a=%q b=%q", a, b)
		}
	})

	t.Run("方案里意外带出的机密照样被抹掉", func(t *testing.T) {
		tr, _ := newTestTranslator(func(c *TranslatorConfig) { c.Redact = NewRedactor("key_SUPERSECRET0123456789") })
		got := feed(t, tr, toolMsg("ps", "createPlan", "running", "args", `{"plan":"用 key_SUPERSECRET0123456789 调用"}`))
		if len(got) != 2 || strings.Contains(got[0]+got[1], "key_SUPERSECRET0123456789") || !json.Valid([]byte(got[1])) {
			t.Errorf("机密没抹掉或行不是合法 JSON：%q", got)
		}
	})

	t.Run("过长的方案按单段文本上限截断且不切坏中文", func(t *testing.T) {
		tr, _ := newTestTranslator(func(c *TranslatorConfig) { c.MaxText = 50 })
		long := strings.Repeat("方案内容", 100)
		got := feed(t, tr, toolMsg("pl", "createPlan", "running", "args", `{"plan":"`+long+`"}`))
		if len(got) != 2 {
			t.Fatalf("行数 = %d", len(got))
		}
		text := textOf(t, got[1])
		if !strings.HasSuffix(text, truncatedNote) || !utf8.ValidString(text) || len(text) > 50+len(truncatedNote) {
			t.Errorf("应截断并标注：%q", text)
		}
	})

	t.Run("每一行仍是单行 JSON", func(t *testing.T) {
		tr, _ := newTestTranslator()
		for _, l := range feed(t, tr, toolMsg("pj", "createPlan", "running", "args", args)) {
			if strings.ContainsAny(l, "\n\r") || !json.Valid([]byte(l)) {
				t.Errorf("不是单行 JSON：%q", l)
			}
		}
	})
}
