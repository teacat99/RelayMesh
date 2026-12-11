package sdkbridge

import (
	"encoding/json"
	"testing"
)

func TestParseRunStatusForms(t *testing.T) {
	cases := []struct {
		in   string
		want RunStatus
	}{
		{`"FINISHED"`, StatusFinished},
		{`"RUN_LIFECYCLE_STATUS_ERROR"`, StatusError},
		{`"run_lifecycle_status_cancelled"`, StatusCancelled},
		{`" expired "`, StatusExpired},
		{`3`, StatusFinished},
		{`"4"`, StatusError},
		{`2`, StatusRunning},
		{`1`, StatusCreating},
		{`0`, StatusUnknown},
		{`99`, StatusUnknown},
		{`"SOMETHING_NEW"`, StatusUnknown},
		{`null`, StatusUnknown},
	}
	for _, c := range cases {
		if got := parseRunStatus(json.RawMessage(c.in)); got != c.want {
			t.Errorf("parseRunStatus(%s) = %q，期望 %q", c.in, got, c.want)
		}
	}
	if got := parseRunStatus(nil); got != StatusUnknown {
		t.Errorf("空输入应为未知，得到 %q", got)
	}
}

func TestRunStatusTerminal(t *testing.T) {
	for _, s := range []RunStatus{StatusFinished, StatusError, StatusCancelled, StatusExpired} {
		if !s.Terminal() {
			t.Errorf("%s 应是终态", s)
		}
	}
	for _, s := range []RunStatus{StatusUnknown, StatusCreating, StatusRunning} {
		if s.Terminal() {
			t.Errorf("%q 不应是终态", s)
		}
	}
}

func TestFlexInt(t *testing.T) {
	cases := map[string]int64{`12`: 12, `"34"`: 34, `1.9`: 1, `""`: 0, `null`: 0, `"abc"`: 0, `-5`: -5, `"9007199254740993"`: 9007199254740993}
	for in, want := range cases {
		if got := flexInt([]byte(in)); got != want {
			t.Errorf("flexInt(%s) = %d，期望 %d", in, got, want)
		}
	}
}

func TestParseObjRejectsNonObjects(t *testing.T) {
	for _, in := range []string{``, `null`, `[]`, `"s"`, `12`, `{bad`} {
		if _, ok := parseObj([]byte(in)); ok {
			t.Errorf("parseObj(%q) 不应成功", in)
		}
	}
	o, ok := parseObj([]byte(`{"a":"x","b":7,"c":{"d":1}}`))
	if !ok || o.str("a") != "x" || o.num("b") != 7 || o.sub("c").num("d") != 1 {
		t.Errorf("解析与取值不对：%v", o)
	}
	var nilObj obj
	if nilObj.str("a") != "" || nilObj.num("a") != 0 || nilObj.sub("a") != nil {
		t.Errorf("nil 对象取值应得零值")
	}
}

func TestParseStreamMessageKinds(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		kind StreamKind
	}{
		{"sdk camel", `{"sdkMessage":{"type":"assistant","message":{"agent_id":"a"}},"offset":"7"}`, KindSDK},
		{"sdk snake", `{"sdk_message":{"type":"thinking","message":{}}}`, KindSDK},
		{"result", `{"result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_FINISHED","result":{"status":"FINISHED","result":"hi"}}}`, KindResult},
		{"done", `{"done":{"agentId":"a","runId":"r"}}`, KindDone},
		{"keepalive object", `{}`, KindEmpty},
		{"keepalive with offset only", `{"offset":"9"}`, KindEmpty},
		{"interaction", `{"interactionUpdate":{"type":"text-delta","update":{}}}`, KindOther},
		{"future envelope", `{"futureThing":{"x":1}}`, KindOther},
	}
	for _, c := range cases {
		m, err := ParseStreamMessage([]byte(c.raw))
		if err != nil {
			t.Errorf("%s：%v", c.name, err)
			continue
		}
		if m.Kind != c.kind {
			t.Errorf("%s：Kind = %d，期望 %d", c.name, m.Kind, c.kind)
		}
	}
	if _, err := ParseStreamMessage([]byte(`not json`)); err == nil {
		t.Errorf("坏 JSON 应返回错误")
	}
	if _, err := ParseStreamMessage(nil); err == nil {
		t.Errorf("空载荷应返回错误（保活由上层先过滤）")
	}
}

func TestParseStreamMessageSDKFields(t *testing.T) {
	m, err := ParseStreamMessage([]byte(`{"sdkMessage":{"type":"tool_call","message":{"agent_id":"ag","run_id":"ru","call_id":"c1"}},"offset":"42"}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.SDKType != "tool_call" || m.AgentID != "ag" || m.RunID != "ru" || m.Offset != "42" || m.SDK.str("call_id") != "c1" {
		t.Errorf("字段不对：%+v", m)
	}
}

func TestParseStreamMessageResultFields(t *testing.T) {
	raw := `{"result":{"agentId":"ag","runId":"ru","errorCode":"UPSTREAM_ERROR","result":{` +
		`"runId":"ru","agentId":"ag","status":"RUN_LIFECYCLE_STATUS_ERROR","result":"partial","durationMs":"1500",` +
		`"model":{"id":"composer-2"},"usage":{"inputTokens":"11","outputTokens":22,"cacheReadTokens":3,"cacheWriteTokens":4,"totalTokens":33,"reasoningTokens":5},` +
		`"errorMessage":"boom","requestId":"req-9","errorCode":"UPSTREAM_ERROR"}}}`
	m, err := ParseStreamMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	r := m.Result
	if m.Kind != KindResult || r.Status != StatusError {
		t.Fatalf("终局的状态应从嵌套结果补出来：kind=%d status=%q", m.Kind, r.Status)
	}
	if r.ErrorCode != "UPSTREAM_ERROR" || r.AgentID != "ag" || r.RunID != "ru" {
		t.Errorf("信封字段：%+v", r)
	}
	rr := r.Result
	if rr.Text != "partial" || rr.DurationMs != 1500 || rr.Model != "composer-2" || rr.ErrorMessage != "boom" || rr.RequestID != "req-9" {
		t.Errorf("嵌套结果字段：%+v", rr)
	}
	if rr.Usage == nil || rr.Usage.Input != 11 || rr.Usage.Output != 22 || rr.Usage.CacheRead != 3 || rr.Usage.CacheWrite != 4 || rr.Usage.Total != 33 || rr.Usage.Reasoning != 5 {
		t.Errorf("用量：%+v", rr.Usage)
	}
}

func TestParseStreamMessageResultEnvelopeStatusWins(t *testing.T) {
	m, _ := ParseStreamMessage([]byte(`{"result":{"status":3,"result":{"status":4}}}`))
	if m.Result.Status != StatusFinished {
		t.Errorf("信封里有状态时以信封为准，得到 %q", m.Result.Status)
	}
}

func TestTokenUsageAddAndZero(t *testing.T) {
	var u TokenUsage
	if !u.IsZero() {
		t.Errorf("零值应为空")
	}
	u.Add(TokenUsage{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4, Total: 5, Reasoning: 6})
	u.Add(TokenUsage{Input: 10, Total: 10})
	if want := (TokenUsage{Input: 11, Output: 2, CacheRead: 3, CacheWrite: 4, Total: 15, Reasoning: 6}); u != want || u.IsZero() {
		t.Errorf("累加结果不对（每个字段都要各加各的）：%+v，想要 %+v", u, want)
	}
}
