package sdkbridge

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// ---------- 手搓 protobuf（测试里不引入 protobuf 依赖） ----------

func pbVarint(field, v uint64) []byte {
	b := binary.AppendUvarint(nil, field<<3)
	return binary.AppendUvarint(b, v)
}

func pbBytes(field uint64, data []byte) []byte {
	b := binary.AppendUvarint(nil, field<<3|2)
	b = binary.AppendUvarint(b, uint64(len(data)))
	return append(b, data...)
}

func pbDuration(secs, nanos uint64) []byte {
	return append(pbVarint(1, secs), pbVarint(2, nanos)...)
}

func pbDetails(requestID string, code uint64, msg, help, provider string, retry []byte) []byte {
	var b []byte
	if requestID != "" {
		b = append(b, pbBytes(1, []byte(requestID))...)
	}
	if code != 0 {
		b = append(b, pbVarint(2, code)...)
	}
	if msg != "" {
		b = append(b, pbBytes(3, []byte(msg))...)
	}
	if help != "" {
		b = append(b, pbBytes(4, []byte(help))...)
	}
	if provider != "" {
		b = append(b, pbBytes(5, []byte(provider))...)
	}
	if retry != nil {
		b = append(b, pbBytes(6, retry)...)
	}
	return b
}

func TestNormalizeSDKCodeForms(t *testing.T) {
	cases := map[string]string{
		"RATE_LIMIT_EXCEEDED":                "RATE_LIMIT_EXCEEDED",
		"SDK_ERROR_CODE_RATE_LIMIT_EXCEEDED": "RATE_LIMIT_EXCEEDED",
		"sdk_error_code_unauthorized":        "UNAUTHORIZED",
		" upstream_error ":                   "UPSTREAM_ERROR",
		"18":                                 "RATE_LIMIT_EXCEEDED",
		"1":                                  "UNAUTHORIZED",
		"21":                                 "CLIENT_CANCELLED",
		"0":                                  "",
		"":                                   "",
		"UNSPECIFIED":                        "",
		"SDK_ERROR_CODE_UNSPECIFIED":         "",
		"999":                                "",
		"BRAND_NEW_CODE":                     "",
	}
	for in, want := range cases {
		if got := normalizeSDKCode(in); got != want {
			t.Errorf("normalizeSDKCode(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestDecodeSDKErrorDetailsFromDebugJSON(t *testing.T) {
	debug := json.RawMessage(`{"requestId":"req-1","sdkErrorCode":"SDK_ERROR_CODE_RATE_LIMIT_EXCEEDED","message":"slow down","helpUrl":"https://x/y","provider":"anthropic","retryAfter":"3.5s"}`)
	d, ok := decodeSDKErrorDetails(debug, "")
	if !ok {
		t.Fatal("应解出详情")
	}
	if d.Code != "RATE_LIMIT_EXCEEDED" || d.RequestID != "req-1" || d.Message != "slow down" || d.HelpURL != "https://x/y" || d.Provider != "anthropic" {
		t.Errorf("字段：%+v", d)
	}
	if d.RetryAfter != 3500*time.Millisecond {
		t.Errorf("RetryAfter = %v", d.RetryAfter)
	}
}

func TestDecodeSDKErrorDetailsDebugVariants(t *testing.T) {
	// snake_case 键、数字枚举、Duration 写成 {seconds,nanos}。
	d, ok := decodeSDKErrorDetails(json.RawMessage(`{"request_id":"r2","sdk_error_code":18,"retry_after":{"seconds":"2","nanos":500000000}}`), "")
	if !ok || d.Code != "RATE_LIMIT_EXCEEDED" || d.RequestID != "r2" || d.RetryAfter != 2500*time.Millisecond {
		t.Errorf("snake_case / 数字枚举 / 对象 Duration：%+v ok=%v", d, ok)
	}
	// 码缺失但有文字：仍然算解出（Code 为空）。
	d, ok = decodeSDKErrorDetails(json.RawMessage(`{"message":"only text"}`), "")
	if !ok || d.Code != "" || d.Message != "only text" {
		t.Errorf("只有文字：%+v ok=%v", d, ok)
	}
	// 没有任何有用字段。
	if _, ok = decodeSDKErrorDetails(json.RawMessage(`{"unrelated":1}`), ""); ok {
		t.Errorf("没有有用字段不应算解出")
	}
	if _, ok = decodeSDKErrorDetails(nil, ""); ok {
		t.Errorf("空输入不应算解出")
	}
}

func TestDecodeSDKErrorDetailsFromProtobuf(t *testing.T) {
	raw := pbDetails("req-pb", 18, "from protobuf", "https://help", "openai", pbDuration(7, 250_000_000))
	for name, enc := range map[string]string{
		"std padded":   base64.StdEncoding.EncodeToString(raw),
		"std raw":      base64.RawStdEncoding.EncodeToString(raw),
		"url safe raw": base64.RawURLEncoding.EncodeToString(raw),
	} {
		d, ok := decodeSDKErrorDetails(nil, enc)
		if !ok {
			t.Errorf("%s：应解出", name)
			continue
		}
		if d.Code != "RATE_LIMIT_EXCEEDED" || d.RequestID != "req-pb" || d.Message != "from protobuf" || d.HelpURL != "https://help" || d.Provider != "openai" {
			t.Errorf("%s：字段 %+v", name, d)
		}
		if d.RetryAfter != 7*time.Second+250*time.Millisecond {
			t.Errorf("%s：RetryAfter = %v", name, d.RetryAfter)
		}
	}
}

func TestDecodeSDKErrorDetailsDebugWinsProtobufFills(t *testing.T) {
	pb := base64.StdEncoding.EncodeToString(pbDetails("req-pb", 19, "pb text", "", "prov", nil))
	// debug 有文字没码：码从 protobuf 补，文字以 debug 为准。
	d, ok := decodeSDKErrorDetails(json.RawMessage(`{"message":"debug text"}`), pb)
	if !ok || d.Code != "UPSTREAM_ERROR" || d.Message != "debug text" || d.RequestID != "req-pb" || d.Provider != "prov" {
		t.Errorf("合并结果：%+v ok=%v", d, ok)
	}
}

func TestDecodeSDKErrorDetailsProtobufRobustness(t *testing.T) {
	good := pbDetails("r", 20, "m", "", "", nil)
	// 每一种截断都不能 panic，也不能返回越界的东西。
	for i := 0; i <= len(good); i++ {
		d, ok := decodeSDKErrorDetailsProto(good[:i])
		_ = d
		_ = ok
	}
	// 未知字段（varint / fixed64 / fixed32 / 长度前缀）被跳过，已知字段照取。
	mixed := append([]byte{}, pbVarint(15, 99)...)
	mixed = append(mixed, binary.AppendUvarint(nil, 14<<3|1)...)
	mixed = append(mixed, make([]byte, 8)...)
	mixed = append(mixed, binary.AppendUvarint(nil, 13<<3|5)...)
	mixed = append(mixed, make([]byte, 4)...)
	mixed = append(mixed, pbBytes(12, []byte("skip me"))...)
	mixed = append(mixed, pbBytes(3, []byte("kept"))...)
	d, ok := decodeSDKErrorDetailsProto(mixed)
	if !ok || d.Message != "kept" {
		t.Errorf("未知字段应被跳过：%+v ok=%v", d, ok)
	}
	// 长度前缀声称比实际长：到此为止，返回已解出的部分。
	bad := append(pbBytes(1, []byte("rid")), binary.AppendUvarint(nil, 3<<3|2)...)
	bad = append(bad, binary.AppendUvarint(nil, 1000)...)
	bad = append(bad, 'x')
	d, ok = decodeSDKErrorDetailsProto(bad)
	if !ok || d.RequestID != "rid" || d.Message != "" {
		t.Errorf("越界长度：%+v ok=%v", d, ok)
	}
	// 完全是垃圾（线型 3 / 4 已废弃）。
	if _, ok := decodeSDKErrorDetailsProto([]byte{0x0b, 0x0c, 0xff}); ok {
		t.Errorf("垃圾不应算解出")
	}
	if _, ok := decodeSDKErrorDetails(nil, "!!!not-base64!!!"); ok {
		t.Errorf("坏的 base64 不应算解出")
	}
}

func TestClassifySDKTable(t *testing.T) {
	cases := []struct {
		code string
		cat  string
		conn string
	}{
		{"UNAUTHORIZED", CatActionRequired, "unauthenticated"},
		{"API_KEY_NOT_FOUND", CatActionRequired, "unauthenticated"},
		{"PLAN_REQUIRED", CatActionRequired, "permission_denied"},
		{"ROLE_FORBIDDEN", CatActionRequired, "permission_denied"},
		{"FEATURE_UNAVAILABLE", CatActionRequired, "permission_denied"},
		{"USAGE_LIMIT_EXCEEDED", CatActionRequired, "resource_exhausted"},
		{"VALIDATION_ERROR", CatNonRetriable, "invalid_argument"},
		{"INVALID_MODEL", CatNonRetriable, "invalid_argument"},
		{"INVALID_BRANCH_NAME", CatNonRetriable, "invalid_argument"},
		{"REPOSITORY_REQUIRED", CatNonRetriable, "failed_precondition"},
		{"REPOSITORY_ACCESS", CatNonRetriable, "failed_precondition"},
		{"PR_RESOLUTION_FAILED", CatNonRetriable, "failed_precondition"},
		{"AGENT_NOT_FOUND", CatNonRetriable, "not_found"},
		{"RUN_NOT_FOUND", CatNonRetriable, "not_found"},
		{"AGENT_ARCHIVED", CatNonRetriable, "failed_precondition"},
		{"AGENT_BUSY", CatNonRetriable, "failed_precondition"},
		{"RUN_NOT_CANCELLABLE", CatNonRetriable, "failed_precondition"},
		{"RATE_LIMIT_EXCEEDED", CatRetriable, "resource_exhausted"},
		{"UPSTREAM_ERROR", CatRetriable, "unavailable"},
		{"INTERNAL_ERROR", CatRetriable, "internal"},
	}
	for _, c := range cases {
		f := ClassifySDK(c.code, "详情", 0)
		if f.Category != c.cat || f.Code != c.conn || f.Cancelled {
			t.Errorf("%s → %+v，期望 %s/%s", c.code, f, c.cat, c.conn)
		}
		if !strings.Contains(f.Message, c.code) || !strings.Contains(f.Message, "详情") {
			t.Errorf("%s：说明里应带 SDK 原码与详情：%q", c.code, f.Message)
		}
	}
	// 表里每个码都要有归类（CLIENT_CANCELLED 例外：它是取消）。
	for _, name := range sdkErrorCodeNames {
		if name == "CLIENT_CANCELLED" {
			continue
		}
		if _, ok := sdkCodeClass[name]; !ok {
			t.Errorf("SDK 错误码 %s 没有归类", name)
		}
	}
}

func TestClassifySDKSpecialCases(t *testing.T) {
	if f := ClassifySDK("CLIENT_CANCELLED", "bye", 0); !f.Cancelled || f.Category != "" {
		t.Errorf("CLIENT_CANCELLED 应当作取消：%+v", f)
	}
	f := ClassifySDK("SDK_ERROR_CODE_RATE_LIMIT_EXCEEDED", "", 90*time.Second)
	if !strings.Contains(f.Message, "建议等 1m30s 后重试") {
		t.Errorf("可重试类应带建议等待时间：%q", f.Message)
	}
	if f := ClassifySDK("INVALID_MODEL", "x", 90*time.Second); strings.Contains(f.Message, "建议等") {
		t.Errorf("不可重试类不该带等待建议：%q", f.Message)
	}
	// 没有码、但文字像瞬时网络故障。
	if f := ClassifySDK("", "Network request failed: ECONNRESET", 0); f.Category != CatRetriable || f.Code != "unavailable" {
		t.Errorf("网络故障应按可重试：%+v", f)
	}
	// 网关错误的状态码要单独出现才算；夹在别的数字里（请求编号）不算。
	for _, msg := range []string{"HTTP 503 from upstream", "got 502", "status=504,", "503"} {
		if f := ClassifySDK("", msg, 0); f.Category != CatRetriable {
			t.Errorf("%q 应按可重试：%+v", msg, f)
		}
	}
	for _, msg := range []string{"request 15031234 rejected", "error id a503b", "code 5030"} {
		if f := ClassifySDK("", msg, 0); f.Category != "" {
			t.Errorf("%q 不应按可重试：%+v", msg, f)
		}
	}
	// 什么都认不出：没有类别（Hub 只通知、不自动续跑）。
	if f := ClassifySDK("", "something odd happened", 0); f.Category != "" || f.Code != "" || f.Message != "something odd happened" {
		t.Errorf("认不出时不给类别：%+v", f)
	}
	if f := ClassifySDK("", "  ", 0); f.Category != "" || f.Message == "" {
		t.Errorf("空文字也要有说明：%+v", f)
	}
	if f := ClassifySDK("NEW_FUTURE_CODE", "hm", 0); f.Category != "" {
		t.Errorf("未知码不应臆造类别：%+v", f)
	}
}

func TestFailureErrorLineFormat(t *testing.T) {
	cases := []struct {
		f    Failure
		want string
	}{
		{Failure{Category: CatRetriable, Code: "unavailable", Message: "upstream down"}, "RetriableError: [unavailable] upstream down"},
		{Failure{Category: CatActionRequired, Message: "no code"}, "ActionRequiredError: no code"},
		{Failure{Message: "plain text"}, "plain text"},
		{Failure{Category: CatNonRetriable, Code: "not_found", Message: "multi\nline\r\ntext   spaced"}, "NonRetriableError: [not_found] multi line text spaced"},
	}
	for _, c := range cases {
		if got := c.f.ErrorLine(); got != c.want {
			t.Errorf("ErrorLine() = %q，期望 %q", got, c.want)
		}
	}
	long := Failure{Category: CatRetriable, Code: "internal", Message: strings.Repeat("长", 1000)}.ErrorLine()
	if n := len([]rune(long)); n > len("RetriableError: [internal] ")+401 {
		t.Errorf("说明应被限长，得到 %d 个字符", n)
	}
	if strings.ContainsAny(long, "\n\r") {
		t.Errorf("末行必须是单行")
	}
}

type fakeNetErr struct{ timeout bool }

func (e fakeNetErr) Error() string   { return "fake net error" }
func (e fakeNetErr) Timeout() bool   { return e.timeout }
func (e fakeNetErr) Temporary() bool { return false }

var _ net.Error = fakeNetErr{}

func TestClassifySentinels(t *testing.T) {
	cases := []struct {
		err  error
		cat  string
		code string
	}{
		{ErrBridgeMissing, CatActionRequired, CodeBridgeMissing},
		{ErrBridgeIncompat, CatNonRetriable, CodeBridgeIncompat},
		{ErrNoKey, CatActionRequired, CodeKeyMissing},
		{ErrKeyFile, CatActionRequired, CodeKeyFileInvalid},
		{ErrKeyTicketDenied, CatActionRequired, CodeKeyTicketDenied},
		{ErrKeyTicketUnavailable, CatRetriable, "unavailable"},
		{ErrMemoryLimit, CatRetriable, CodeMemoryLimit}, // #400：内存回落后接着原对话续跑一般续得上，所以可重试
		{ErrQueueTimeout, CatRetriable, CodeQueueTimeout},
		{ErrNoPreviousChats, "", ""}, // 裸的一行，不带类别与码（见 Classify 里的说明）
		{ErrSessionNotFound, CatActionRequired, "not_found"},
		{fmt.Errorf("%w：agent-x（换了目录）", ErrSessionNotFound), CatActionRequired, "not_found"},
		{ErrBridgeStartTimeout, CatRetriable, CodeBridgeStartTimeout},
		{ErrBridgeExited, CatRetriable, CodeBridgeCrashed},
		{ErrStreamTruncated, CatRetriable, "unavailable"},
		{ErrStreamIdle, CatRetriable, "unavailable"},
		{ErrFrameTooLarge, CatNonRetriable, CodeBridgeIncompat},
		{ErrCompressedFrame, CatNonRetriable, CodeBridgeIncompat},
		{ErrBadContentType, CatNonRetriable, CodeBridgeIncompat},
		{&TransportError{Op: "X/Y", Err: io.EOF}, CatRetriable, "unavailable"},
		{fakeNetErr{}, CatRetriable, "unavailable"},
	}
	for _, c := range cases {
		f := Classify(c.err)
		if f.Category != c.cat || f.Code != c.code || f.Cancelled {
			t.Errorf("Classify(%v) = %+v，期望 %s/%s", c.err, f, c.cat, c.code)
		}
		// 包了一层也要认得。
		w := Classify(fmt.Errorf("外层：%w", c.err))
		if w.Category != c.cat || w.Code != c.code {
			t.Errorf("包装后的 Classify(%v) = %+v", c.err, w)
		}
	}
	if f := Classify(context.Canceled); !f.Cancelled {
		t.Errorf("context.Canceled 应当作取消：%+v", f)
	}
	if f := Classify(fmt.Errorf("x: %w", context.Canceled)); !f.Cancelled {
		t.Errorf("包装的取消也应认得：%+v", f)
	}
	if f := Classify(nil); f != (Failure{}) {
		t.Errorf("nil 应得空 Failure：%+v", f)
	}
	if f := Classify(errors.New("mystery")); f.Category != "" || f.Message != "mystery" {
		t.Errorf("认不出的错误不给类别：%+v", f)
	}
	if f := Classify(os.ErrPermission); f.Category != "" {
		t.Errorf("权限错误不该被当成网络故障：%+v", f)
	}
}

func TestClassifyConnectErrors(t *testing.T) {
	// 带 SDK 详情：按 SDK 码，且带上 request_id。
	f := Classify(&ConnectError{Code: "internal", Message: "m", SDK: &SDKErrorDetails{Code: "RATE_LIMIT_EXCEEDED", Message: "slow", RequestID: "req-7", RetryAfter: 5 * time.Second}})
	if f.Category != CatRetriable || f.Code != "resource_exhausted" || !strings.Contains(f.Message, "request_id req-7") || !strings.Contains(f.Message, "建议等 5s") {
		t.Errorf("SDK 详情优先：%+v", f)
	}
	// SDK 详情里是取消。
	if f := Classify(&ConnectError{Code: "canceled", SDK: &SDKErrorDetails{Code: "CLIENT_CANCELLED"}}); !f.Cancelled {
		t.Errorf("CLIENT_CANCELLED 应是取消：%+v", f)
	}
	// 只有 Connect 码。
	cases := []struct {
		code string
		cat  string
	}{
		{"unauthenticated", CatActionRequired},
		{"permission_denied", CatActionRequired},
		{"invalid_argument", CatNonRetriable},
		{"not_found", CatNonRetriable},
		{"failed_precondition", CatNonRetriable},
		{"unimplemented", CatNonRetriable},
		{"resource_exhausted", CatRetriable},
		{"unavailable", CatRetriable},
		{"deadline_exceeded", CatRetriable},
		{"aborted", CatRetriable},
	}
	for _, c := range cases {
		f := Classify(&ConnectError{Code: c.code, Message: "msg"})
		if f.Category != c.cat || f.Code != c.code {
			t.Errorf("Connect 码 %s → %+v，期望类别 %s", c.code, f, c.cat)
		}
	}
	if f := Classify(&ConnectError{Code: "canceled"}); !f.Cancelled {
		t.Errorf("canceled 应是取消：%+v", f)
	}
	// internal / unknown：只有文字像瞬时故障才算可重试，否则不给类别并写明桥返回了什么。
	if f := Classify(&ConnectError{Code: "internal", Message: "fetch failed"}); f.Category != CatRetriable {
		t.Errorf("internal + 网络文字应可重试：%+v", f)
	}
	f = Classify(&ConnectError{Code: "internal", Message: "weird bug"})
	if f.Category != "" || !strings.Contains(f.Message, "internal") || !strings.Contains(f.Message, "weird bug") {
		t.Errorf("internal + 普通文字应无类别：%+v", f)
	}
	// SDK 码未分类（未知新码）时回退到 Connect 码。
	f = Classify(&ConnectError{Code: "unavailable", Message: "later", SDK: &SDKErrorDetails{Code: "", Message: "x"}})
	if f.Category != CatRetriable {
		t.Errorf("没有 SDK 码时回退到 Connect 码：%+v", f)
	}
}
