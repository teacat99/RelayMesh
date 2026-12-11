package sdkbridge

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClassifyTransportText(t *testing.T) {
	for _, tc := range []struct {
		name         string
		text         string
		wantCode     string
		wantContains string
	}{
		{"ConnectError unavailable", "ConnectError: [unavailable] upstream connect error", "unavailable", "upstream connect error"},
		{"ConnectError aborted", "ConnectError: [aborted] The operation was aborted", "aborted", "aborted"},
		{"ConnectError deadline_exceeded", "ConnectError: [deadline_exceeded] timed out waiting", "deadline_exceeded", "timed out"},
		{"ConnectError 大小写不敏感", "connecterror: [UNAVAILABLE] gone", "unavailable", "gone"},
		{"ConnectError 冒号后没有空格", "ConnectError:[unavailable] gone", "unavailable", "gone"},
		{"RetriableError 带码", "Error: RetriableError: [aborted] stream closed", "aborted", "stream closed"},
		{"RetriableError 带资源耗尽码", "RetriableError: [resource_exhausted] slow down", "resource_exhausted", "slow down"},
		{"RetriableError 带内部错误码", "RetriableError: [internal] oops", "internal", "oops"},
		{"RetriableError 码不认识按 unavailable", "RetriableError: [teapot] short and stout", "unavailable", "short and stout"},
		{"RetriableError 没有码按 unavailable", "Error: RetriableError something odd", "unavailable", "something odd"},
		{"RetriableError 小写", "retriableerror: [aborted] x", "aborted", "x"},
		{"通讯失败的固定话术", "Something went wrong communicating with the server. Please try again.", "unavailable", "Please try again"},
		{"通讯失败话术大小写不敏感", "SOMETHING WENT WRONG COMMUNICATING WITH THE SERVER", "unavailable", "COMMUNICATING"},
		{"夹在多行文字里只取那一行", "我先看了一下代码。\nConnectError: [unavailable] 502 from edge\n然后就断了", "unavailable", "502 from edge"},
		{"行首行尾的空白被去掉", "  \t Something went wrong communicating with the server.  \n", "unavailable", "Something went wrong"},
	} {
		got, ok := ClassifyTransportText(tc.text)
		if !ok {
			t.Errorf("%s：应识别为传输故障：%q", tc.name, tc.text)
			continue
		}
		if got.Category != CatRetriable || got.Code != tc.wantCode || got.Cancelled {
			t.Errorf("%s：Failure = %+v，想要 可重试 + %s", tc.name, got, tc.wantCode)
		}
		if !strings.Contains(got.Message, tc.wantContains) || strings.ContainsAny(got.Message, "\r\n") {
			t.Errorf("%s：Message = %q，应是包含 %q 的单行", tc.name, got.Message, tc.wantContains)
		}
	}
}

func TestClassifyTransportTextRejects(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{"空串", ""},
		{"只有空白", " \n\t "},
		{"无关的失败文字", "I could not finish the refactor because the tests fail"},
		{"NonRetriableError 不是可重试", "NonRetriableError: [invalid_argument] bad flag"},
		{"ActionRequiredError 不是可重试", "ActionRequiredError: [unauthenticated] log in again"},
		{"别的 Connect 码不算传输故障", "ConnectError: [permission_denied] no"},
		{"unauthenticated 不算", "ConnectError: [unauthenticated] expired"},
		{"码在方括号外面", "ConnectError: unavailable"},
		{"只提到了 Retriable", "this is retriable but not an error type"},
		{"话术只有一半", "Something went wrong with the server"},
	} {
		if got, ok := ClassifyTransportText(tc.text); ok {
			t.Errorf("%s：不该识别为传输故障：%+v（%q）", tc.name, got, tc.text)
		}
	}
}

// 故障说明总在文字末尾：只看最后 8 KB，免得在一整段长回复上跑正则；末尾的认得，开头淹没在长文字前面的不认。
func TestClassifyTransportTextOnlyScansTail(t *testing.T) {
	filler := strings.Repeat("正常的输出内容。", 2000) // 远超 8 KB
	if len(filler) <= maxTransportScan {
		t.Fatalf("测试数据不够长：%d", len(filler))
	}
	if _, ok := ClassifyTransportText(filler + "\nConnectError: [unavailable] at the end"); !ok {
		t.Errorf("末尾的传输故障应被认出来")
	}
	if got, ok := ClassifyTransportText("ConnectError: [unavailable] at the start\n" + filler); ok {
		t.Errorf("淹没在 8 KB 之前的开头不该被认出：%+v", got)
	}
	// 8 KB 以内、离末尾不远的故障说明要认出来（不能把扫描窗口缩得比 8 KB 小）。
	if _, ok := ClassifyTransportText("ConnectError: [unavailable] in the middle\n" + strings.Repeat("x", 6000)); !ok {
		t.Errorf("离末尾 6000 字节、仍在 8 KB 窗口内的传输故障应被认出来")
	}
	// 截断点落在多字节字符中间也不能出错。
	for i := 0; i < 4; i++ {
		_, _ = ClassifyTransportText(strings.Repeat("字", maxTransportScan) + strings.Repeat("x", i) + "ConnectError: [aborted] edge")
	}
}

// 一行很长、故障说明在行尾时：Message 从匹配位置前一小段开始，说明不会被限长挤掉；多字节字符不会被从中间切开。
func TestClassifyTransportTextKeepsCauseOnLongLine(t *testing.T) {
	for _, prefix := range []string{strings.Repeat("a", 500), strings.Repeat("字", 100), strings.Repeat("字", 100) + "x", strings.Repeat("字", 100) + "xy"} {
		got, ok := ClassifyTransportText(prefix + " ConnectError: [unavailable] the actual cause")
		if !ok {
			t.Fatal("应识别")
		}
		if !strings.Contains(got.Message, "ConnectError: [unavailable] the actual cause") {
			t.Errorf("Message 丢了故障说明：%q", got.Message)
		}
		if !utf8.ValidString(got.Message) {
			t.Errorf("Message 不是合法的 UTF-8（多字节字符被切开了）：%q", got.Message)
		}
		// 匹配本身 44 个字符，之前最多 60 字节的上下文：总共不会超过 110 个字符（用字面量，不跟着常量走）。
		if n := len([]rune(got.Message)); n > 110 {
			t.Errorf("匹配之前的上下文应被限制在 60 字节内，Message 有 %d 个字符：%q", n, got.Message)
		}
	}
}

// Message 只是匹配到的那一行：前后的助手文字不能带进 stderr 末行（也不会被当成故障说明）。
func TestClassifyTransportTextOnlyTheMatchedLine(t *testing.T) {
	got, ok := ClassifyTransportText("我先看了一下代码。\nConnectError: [unavailable] 502 from edge\n然后就断了")
	if !ok {
		t.Fatal("应识别")
	}
	if got.Message != "ConnectError: [unavailable] 502 from edge" {
		t.Errorf("Message 应正好是匹配到的那一行：%q", got.Message)
	}
}

func TestClassifyTransportTextClipsLongLine(t *testing.T) {
	got, ok := ClassifyTransportText("RetriableError: [unavailable] " + strings.Repeat("很长的说明", 500))
	if !ok {
		t.Fatal("应识别")
	}
	if n := len([]rune(got.Message)); n > 405 {
		t.Errorf("Message 应被限长（stderr 末行别灌进整段回复）：%d 个字符", n)
	}
}
