package termproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLogReadProblemAndDefaults(t *testing.T) {
	cases := []struct {
		name    string
		m       LogRead
		problem bool
		src     string
		lines   int
	}{
		{"零值走默认来源与默认行数", LogRead{}, false, LogSrcDevice, DefaultLogLines},
		{"agent 来源", LogRead{Src: LogSrcAgent, Max: 50}, false, LogSrcAgent, 50},
		{"行数封顶就是上限本身", LogRead{Max: MaxLogLines}, false, LogSrcDevice, MaxLogLines},
		{"超过上限不合规", LogRead{Max: MaxLogLines + 1}, true, "", 0},
		{"负数不合规", LogRead{Max: -1}, true, "", 0},
		{"不认识的来源不合规", LogRead{Src: "kernel"}, true, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.m.Problem() != ""; got != c.problem {
				t.Fatalf("Problem() = %q, 期望有问题=%v", c.m.Problem(), c.problem)
			}
			if c.problem {
				return
			}
			if c.m.Source() != c.src || c.m.Lines() != c.lines {
				t.Fatalf("Source/Lines = %s/%d，期望 %s/%d", c.m.Source(), c.m.Lines(), c.src, c.lines)
			}
		})
	}
}

func TestRedactLogLine(t *testing.T) {
	// 必须抹掉的：值不能再出现，键名与周围的字还在。
	secrets := []struct{ in, secret string }{
		{"请求头 Authorization: Bearer abcdefghijklmnop1234", "abcdefghijklmnop1234"},
		{"Authorization: Basic dXNlcjpwYXNzd29yZA==", "dXNlcjpwYXNzd29yZA"},
		{"connect token=eyJhbGciOiJIUzI1NiJ9 ok", "eyJhbGciOiJIUzI1NiJ9"},
		{"login password: hunter2hunter2", "hunter2hunter2"},
		{`config {"api_key":"sk-live-123456"}`, "sk-live-123456"},
		{"dial https://admin:s3cretpass@hub.example.com/x", "s3cretpass"},
		{"jwt part " + strings.Repeat("A1b2C3d4", 6), strings.Repeat("A1b2C3d4", 6)},
		{"cookie: session=abcd1234efgh5678", "abcd1234efgh5678"},
	}
	for _, c := range secrets {
		got := RedactLogLine(c.in)
		if strings.Contains(got, c.secret) {
			t.Errorf("没抹掉：%q → %q", c.in, got)
		}
		if !strings.Contains(got, "***") {
			t.Errorf("抹掉之后应留下 ***：%q → %q", c.in, got)
		}
		if again := RedactLogLine(got); again != got {
			t.Errorf("不幂等：%q → %q → %q", c.in, got, again)
		}
	}
	// 不能动的：设备日志里的普通行（中文、路径、时间、计数、普通英文词）。
	plain := []string{
		"07-12 10:20:31.123 I/KeepAlive: 巡检（闹钟）：拉起 Native，失败 2 次，退避 5 分钟",
		"I/AgentService: 原生库已启动",
		"W/PrivSupervisor: 授权被拒（USER）：su 返回 1，不再自动重试",
		"E/Agent: handshake failed: connection reset by peer",
		"basic settings applied; token expired at 10:00 看一眼",
		"files at /data/user/0/io.relaymesh.agent/files/agent/home/tmp/session-cache-directory-1234567890/x",
		"session cdc0 opened in 83ms (open=12 pty=61)",
		"",
	}
	for _, in := range plain {
		if got := RedactLogLine(in); got != in {
			t.Errorf("误抹了普通行：%q → %q", in, got)
		}
	}
}

func TestSanitizeLogLine(t *testing.T) {
	if got := SanitizeLogLine("a\x1b[31mb\u202ec\r\nd"); strings.ContainsAny(got, "\x1b\r\n\u202e") {
		t.Fatalf("控制字符与双向控制符应被去掉：%q", got)
	}
	long := strings.Repeat("长", MaxLogLineRunes+50)
	if got := SanitizeLogLine(long); len([]rune(got)) != MaxLogLineRunes {
		t.Fatalf("单行应封顶 %d 个字，实际 %d", MaxLogLineRunes, len([]rune(got)))
	}
}

func TestLogDataSanitized(t *testing.T) {
	// 来源只认已知值；未知回落到设备日志。
	if got := (LogData{Src: "kernel"}).Sanitized().Src; got != LogSrcDevice {
		t.Fatalf("未知来源应回落到 device，实际 %q", got)
	}
	if got := (LogData{Src: LogSrcAgent}).Sanitized().Src; got != LogSrcAgent {
		t.Fatalf("agent 来源应保留，实际 %q", got)
	}
	// 超过行数上限：保留尾部（最新的）并标 Truncated。
	var in []string
	for i := 0; i < MaxLogLines+30; i++ {
		in = append(in, "行"+string(rune('a'+i%26)))
	}
	in[len(in)-1] = "最新一行"
	out := (LogData{Lines: in}).Sanitized()
	if len(out.Lines) != MaxLogLines || !out.Truncated || out.Lines[len(out.Lines)-1] != "最新一行" {
		t.Fatalf("应保留最新的 %d 行并标 Truncated：len=%d truncated=%v last=%q", MaxLogLines, len(out.Lines), out.Truncated, out.Lines[len(out.Lines)-1])
	}
	// 净化后变空的行丢掉；令牌被抹掉。
	out = (LogData{Lines: []string{"\x00\x01", "token=abcd1234", "正常"}}).Sanitized()
	if len(out.Lines) != 2 || strings.Contains(out.Lines[0], "abcd1234") || out.Lines[1] != "正常" {
		t.Fatalf("空行应丢、令牌应抹：%q", out.Lines)
	}
	if out.T != TLogData {
		t.Fatalf("净化后的类型应是 %s，实际 %q", TLogData, out.T)
	}
}

func TestLogDeniedSanitized(t *testing.T) {
	for _, r := range []string{LogDeniedOff, LogDeniedUnsupported, LogDeniedBusy, LogDeniedBad, LogDeniedError} {
		if got := (LogDenied{Reason: r}).Sanitized().Reason; got != r {
			t.Errorf("已知原因 %q 应原样保留，实际 %q", r, got)
		}
	}
	if got := (LogDenied{Reason: "<script>"}).Sanitized().Reason; got != LogDeniedError {
		t.Fatalf("未知原因应回落到 error，实际 %q", got)
	}
}

func TestMetaLogReadSanitized(t *testing.T) {
	for _, v := range []string{LogReadOn, LogReadOff} {
		if got := (Meta{LogRead: v}).Sanitized().LogRead; got != v {
			t.Errorf("%q 应保留，实际 %q", v, got)
		}
	}
	for _, v := range []string{"", "yes", "ON", "true"} {
		if got := (Meta{LogRead: v}).Sanitized().LogRead; got != "" {
			t.Errorf("%q 不是合法取值，应被清空，实际 %q", v, got)
		}
	}
}

func TestLogFramesWireShape(t *testing.T) {
	b, err := Marshal(LogRead{T: TLogRead, Req: 7, Src: LogSrcAgent, Max: 20})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"t":"log_read","req":7,"src":"agent","max":20}` {
		t.Fatalf("log_read 线上形状变了：%s", b)
	}
	b, _ = Marshal(LogDenied{T: TLogDenied, Req: 7, Reason: LogDeniedOff})
	if string(b) != `{"t":"log_denied","req":7,"reason":"off"}` {
		t.Fatalf("log_denied 线上形状变了：%s", b)
	}
	b, _ = Marshal(LogData{T: TLogData, Req: 7, Src: LogSrcDevice, Lines: []string{"a"}, At: 5})
	var back LogData
	if err := json.Unmarshal(b, &back); err != nil || back.Src != LogSrcDevice || len(back.Lines) != 1 || back.At != 5 {
		t.Fatalf("log_data 往返失败：%s err=%v back=%+v", b, err, back)
	}
	b, _ = Marshal(Meta{LogRead: LogReadOn})
	if !strings.Contains(string(b), `"log_read":"on"`) {
		t.Fatalf("Meta 里的 log_read 键名变了：%s", b)
	}
}
