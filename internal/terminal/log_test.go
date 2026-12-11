package terminal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 设备日志读取（#427 第二增量）在 Hub 一侧：假主机按剧本回 log_data / log_denied，断言接口的状态码与错误码、限频、净化、审计与
// 「内容不落盘」。Agent 一侧的开关、读文件与净化在 internal/agent 的测试里。

// logSim 是假主机上设备日志这一端。
type logSim struct {
	a *fakeAgent

	mu    sync.Mutex
	reqs  []termproto.LogRead
	reply func(termproto.LogRead) any // nil 用默认应答；返回 nil 表示不应答
}

func attachLogSim(a *fakeAgent) *logSim {
	s := &logSim{a: a}
	prev := a.extra
	a.extra = func(t string, data []byte) {
		if t == termproto.TLogRead {
			var req termproto.LogRead
			_ = json.Unmarshal(data, &req)
			s.mu.Lock()
			s.reqs = append(s.reqs, req)
			reply := s.reply
			s.mu.Unlock()
			var out any
			if reply != nil {
				out = reply(req)
			} else {
				out = logData(req, "07-12 10:00:00 I/Boot: 启动", "07-12 10:00:05 I/KeepAlive: 巡检")
			}
			if out != nil {
				a.send(out)
			}
			return
		}
		if prev != nil {
			prev(t, data)
		}
	}
	return s
}

func logData(req termproto.LogRead, lines ...string) termproto.LogData {
	return termproto.LogData{T: termproto.TLogData, Req: req.Req, Src: req.Source(), Lines: lines, At: 1_700_000_000_000}
}

func logDenied(req termproto.LogRead, reason string) termproto.LogDenied {
	return termproto.LogDenied{T: termproto.TLogDenied, Req: req.Req, Reason: reason}
}

func (s *logSim) on(f func(termproto.LogRead) any) {
	s.mu.Lock()
	s.reply = f
	s.mu.Unlock()
}

func (s *logSim) requests() []termproto.LogRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]termproto.LogRead(nil), s.reqs...)
}

func logMeta(host, state string) termproto.Meta {
	m := testMeta(host)
	m.Env, m.Prov, m.LogRead = termproto.EnvAndroid, termproto.ProvNative, state
	return m
}

func logPath(code, query string) string {
	p := "/api/v1/terminal/hosts/" + code + "/logs"
	if query != "" {
		p += "?" + query
	}
	return p
}

// pastLogRateLimit 让时间越过同一台主机两次读取之间的最小间隔。
func pastLogRateLimit(e *testEnv) { e.clock.Advance(termproto.LogReadMinInterval + time.Second) }

func TestLogReadRoundTripAuditsAndNeverStoresContent(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(logMeta("pixel", termproto.LogReadOn), "")
	sim := attachLogSim(a)
	hdr := e.admin()

	// 主机视图里带着 Agent 自报的状态。
	res := e.call("GET", "/api/v1/terminal/hosts", nil, hdr...)
	hosts, _ := res.Body["hosts"].([]any)
	found := false
	for _, h := range hosts {
		if m, ok := h.(map[string]any); ok && m["machine_code"] == a.code {
			found = true
			if m["log_read"] != "on" {
				t.Fatalf("主机视图应带 log_read=on: %v", m["log_read"])
			}
		}
	}
	if !found {
		t.Fatalf("主机列表里没有这台主机: %s", res.Raw)
	}

	code, h, body := e.callRaw("GET", logPath(a.code, "src=device&max=5"), hdr...)
	if code != http.StatusOK {
		t.Fatalf("读取失败: %d %s", code, body)
	}
	if h.Get("Cache-Control") != "no-store" {
		t.Fatalf("日志内容不得被缓存: %q", h.Get("Cache-Control"))
	}
	var out struct {
		Src       string   `json:"src"`
		Lines     []string `json:"lines"`
		Truncated bool     `json:"truncated"`
		At        int64    `json:"at"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Src != "device" || len(out.Lines) != 2 || out.At == 0 || out.Lines[1] != "07-12 10:00:05 I/KeepAlive: 巡检" {
		t.Fatalf("响应不对: %s (%v)", body, err)
	}
	if reqs := sim.requests(); len(reqs) != 1 || reqs[0].Src != "device" || reqs[0].Max != 5 {
		t.Fatalf("主机应收到 src=device max=5: %+v", reqs)
	}

	// 审计只记谁、哪台主机、来源、行数与结果，绝不含内容。
	evs := e.auditEvents(EvAgentLogRead)
	if len(evs) != 1 || evs[0].Actor != testUser || evs[0].MachineCode != a.code || evs[0].Detail != "src=device lines=2 truncated=false result=ok" {
		t.Fatalf("审计不对: %+v", evs)
	}
	if strings.Contains(evs[0].Detail, "KeepAlive") {
		t.Fatal("审计不得带日志内容")
	}
	// 内容只经过内存：整个数据库里找不到日志文字。
	if dump := dumpAllTables(t, e.store); strings.Contains(dump, "KeepAlive") || strings.Contains(dump, "10:00:05") {
		t.Fatal("设备日志的内容不该进数据库")
	}

	// 默认来源与默认行数：不带参数。
	pastLogRateLimit(e)
	if code, _, body := e.callRaw("GET", logPath(a.code, ""), hdr...); code != http.StatusOK {
		t.Fatalf("不带参数应读默认来源: %d %s", code, body)
	}
	if reqs := sim.requests(); len(reqs) != 2 || reqs[1].Src != "" || reqs[1].Max != 0 {
		t.Fatalf("不带参数时请求里不该带来源与行数: %+v", reqs)
	}
}

func TestLogReadMapsAgentRefusalsToStableCodes(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(logMeta("pixel", termproto.LogReadOff), "")
	sim := attachLogSim(a)
	hdr := e.admin()

	cases := []struct {
		reason string
		status int
		code   string
	}{
		{termproto.LogDeniedOff, http.StatusForbidden, "log_read_off"},
		{termproto.LogDeniedUnsupported, http.StatusNotFound, "log_unsupported"},
		{termproto.LogDeniedBusy, http.StatusTooManyRequests, "log_busy"},
		{termproto.LogDeniedBad, http.StatusBadGateway, "agent_refused"},
		{termproto.LogDeniedError, http.StatusBadGateway, "log_read_failed"},
	}
	for i, tc := range cases {
		reason := tc.reason
		sim.on(func(req termproto.LogRead) any { return logDenied(req, reason) })
		pastLogRateLimit(e)
		res := e.call("GET", logPath(a.code, "src=agent"), nil, hdr...)
		if res.Status != tc.status || res.str("code") != tc.code || res.str("error") == "" {
			t.Fatalf("%d. 拒绝原因 %s 应得 %d/%s，实际 %d %s", i, tc.reason, tc.status, tc.code, res.Status, res.Raw)
		}
	}
	// 被拒绝的读取也记审计（谁试过），内容当然没有。
	evs := e.auditEvents(EvAgentLogRead)
	if len(evs) != len(cases) {
		t.Fatalf("每次被拒绝的读取都该记一条审计: %d 条", len(evs))
	}
	for _, ev := range evs {
		if !strings.HasPrefix(ev.Detail, "src=agent result=denied reason=") {
			t.Fatalf("拒绝的审计详情: %q", ev.Detail)
		}
	}
}

func TestLogReadValidatesParametersAndCapability(t *testing.T) {
	e := newTestEnv(t)
	a := e.enrollAgent(logMeta("pixel", termproto.LogReadOn), "")
	sim := attachLogSim(a)
	plain := e.enrollAgent(testMeta("desktop"), "") // 桌面主机不声明这项能力
	plainSim := attachLogSim(plain)
	hdr := e.admin()

	for _, q := range []string{"src=kernel", "max=abc", "max=501", "max=-1"} {
		res := e.call("GET", logPath(a.code, q), nil, hdr...)
		if res.Status != http.StatusBadRequest || res.str("code") != "log_bad_request" {
			t.Fatalf("%s 应得 400/log_bad_request，实际 %d %s", q, res.Status, res.Raw)
		}
	}
	if n := len(sim.requests()); n != 0 {
		t.Fatalf("参数不对的请求不该发到主机: %d", n)
	}

	res := e.call("GET", logPath(plain.code, ""), nil, hdr...)
	if res.Status != http.StatusNotFound || res.str("code") != "log_unsupported" {
		t.Fatalf("没有声明能力的主机应得 404/log_unsupported，实际 %d %s", res.Status, res.Raw)
	}
	if n := len(plainSim.requests()); n != 0 {
		t.Fatalf("没有声明能力的主机不该收到请求: %d", n)
	}
	if n := len(e.auditEvents(EvAgentLogRead)); n != 0 {
		t.Fatalf("没有走到主机的请求不记审计: %d", n)
	}

	// 不存在的主机 / 格式不对的机器码。
	if res := e.call("GET", logPath("RM-ZZZZ-ZZZZ-ZZZZ-ZZZZ", ""), nil, hdr...); res.Status != http.StatusBadRequest && res.Status != http.StatusConflict && res.Status != http.StatusNotFound {
		t.Fatalf("不存在的主机应被拒绝: %d %s", res.Status, res.Raw)
	}
}

// 需要解锁：只有登录没有解锁拿不到日志，也不会发到主机。
func TestLogReadRequiresUnlock(t *testing.T) {
	e := newTestEnv(t)
	a := e.enrollAgent(logMeta("pixel", termproto.LogReadOn), "")
	sim := attachLogSim(a)

	res := e.call("GET", logPath(a.code, ""), nil, "Authorization", humanAuth(testUser))
	if res.Status == http.StatusOK || len(sim.requests()) != 0 {
		t.Fatalf("没有解锁不该读到日志: %d %s（主机收到 %d 个请求）", res.Status, res.Raw, len(sim.requests()))
	}
	if res := e.call("GET", logPath(a.code, ""), nil); res.Status == http.StatusOK {
		t.Fatalf("没有登录更不行: %d", res.Status)
	}
}

func TestLogReadIsRateLimitedPerHost(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(logMeta("pixel", termproto.LogReadOn), "")
	b := e.enrollAgent(logMeta("pixel-2", termproto.LogReadOn), "")
	attachLogSim(a)
	attachLogSim(b)
	hdr := e.admin()

	if code, _, body := e.callRaw("GET", logPath(a.code, ""), hdr...); code != http.StatusOK {
		t.Fatalf("第一次应成功: %d %s", code, body)
	}
	code, h, body := e.callRaw("GET", logPath(a.code, ""), hdr...)
	if code != http.StatusTooManyRequests || h.Get("Retry-After") == "" {
		t.Fatalf("紧接着的第二次应被限频并带 Retry-After: %d %v %s", code, h, body)
	}
	var out struct {
		Code       string `json:"code"`
		RetryAfter int    `json:"retry_after"`
	}
	if json.Unmarshal(body, &out) != nil || out.Code != "rate_limited" || out.RetryAfter < 1 || out.RetryAfter > int(termproto.LogReadMinInterval/time.Second)+1 {
		t.Fatalf("限频应答不对: %s", body)
	}
	// 另一台主机不受影响；被限频的请求不记审计也不发到主机。
	if code, _, body := e.callRaw("GET", logPath(b.code, ""), hdr...); code != http.StatusOK {
		t.Fatalf("另一台主机不该被限频: %d %s", code, body)
	}
	if n := len(e.auditEvents(EvAgentLogRead)); n != 2 {
		t.Fatalf("两次成功的读取各记一条，被限频的不记: %d", n)
	}
	// 间隔过去之后恢复。
	pastLogRateLimit(e)
	if code, _, body := e.callRaw("GET", logPath(a.code, ""), hdr...); code != http.StatusOK {
		t.Fatalf("间隔过后应恢复: %d %s", code, body)
	}
}

func TestLogReadTimesOutWhenTheHostStaysSilent(t *testing.T) {
	overrideGlobal(t, &logCallTimeout, 200*time.Millisecond)
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(logMeta("pixel", termproto.LogReadOn), "")
	sim := attachLogSim(a)
	sim.on(func(termproto.LogRead) any { return nil }) // 不应答
	hdr := e.admin()

	res := e.call("GET", logPath(a.code, ""), nil, hdr...)
	if res.Status != http.StatusGatewayTimeout || res.str("code") != "log_timeout" {
		t.Fatalf("主机不应答应得 504/log_timeout: %d %s", res.Status, res.Raw)
	}
	evs := e.auditEvents(EvAgentLogRead)
	if len(evs) != 1 || evs[0].Detail != "src=device result=timeout" {
		t.Fatalf("超时也记一条审计: %+v", evs)
	}
	// 在途登记已清理：主机恢复应答之后，越过限频间隔的请求照常成功。
	sim.on(nil)
	pastLogRateLimit(e)
	if code, _, body := e.callRaw("GET", logPath(a.code, ""), hdr...); code != http.StatusOK {
		t.Fatalf("超时之后应能再读: %d %s", code, body)
	}
}

// Agent 的回包是不可信输入：Hub 再净化一遍——控制字符与令牌被抹掉、行数封顶、未知来源回落。
func TestLogReadSanitizesWhatTheHostSends(t *testing.T) {
	e := newTestEnv(t)
	a := e.enrollAgent(logMeta("pixel", termproto.LogReadOn), "")
	sim := attachLogSim(a)
	hdr := e.admin()

	lines := []string{"esc \x1b[31mred\x1b[0m", "connect token=eyJhbGciOiJIUzI1NiJ9abc ok", "\x00\x01", "bidi \u202eevil"}
	for i := 0; i < 600; i++ {
		lines = append(lines, fmt.Sprintf("行 %d", i))
	}
	sim.on(func(req termproto.LogRead) any {
		d := logData(req, lines...)
		d.Src = "kernel"
		return d
	})
	code, _, body := e.callRaw("GET", logPath(a.code, "max=500"), hdr...)
	if code != http.StatusOK {
		t.Fatalf("读取失败: %d %s", code, body)
	}
	var out struct {
		Src       string   `json:"src"`
		Lines     []string `json:"lines"`
		Truncated bool     `json:"truncated"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(out.Lines, "\n")
	for _, bad := range []string{"\x1b", "\x00", "\u202e", "eyJhbGciOiJIUzI1NiJ9abc"} {
		if strings.Contains(all, bad) {
			t.Fatalf("不该出现 %q: %.200q", bad, all)
		}
	}
	if len(out.Lines) != termproto.MaxLogLines || !out.Truncated || out.Src != "device" || out.Lines[len(out.Lines)-1] != "行 599" {
		t.Fatalf("应封顶 %d 行、保留最新的、标截断、来源回落 device: %d 行 truncated=%v src=%q last=%q",
			termproto.MaxLogLines, len(out.Lines), out.Truncated, out.Src, out.Lines[len(out.Lines)-1])
	}
}

func TestLogReadOfflineHostIsAConflict(t *testing.T) {
	e := newTestEnv(t)
	a := e.enrollAgent(logMeta("pixel", termproto.LogReadOn), "")
	attachLogSim(a)
	hdr := e.admin()
	a.close()
	eventually(t, 3*time.Second, "Hub 看到主机离线", func() bool { return e.hub.onlineAgent(a.code) == nil })
	res := e.call("GET", logPath(a.code, ""), nil, hdr...)
	if res.Status != http.StatusConflict || res.str("code") != "host_offline" {
		t.Fatalf("离线主机应得 409/host_offline: %d %s", res.Status, res.Raw)
	}
}

// 握手里自报的状态被净化：只认 on / off，别的当作不支持。
func TestLogReadStateFromTheHandshakeIsSanitized(t *testing.T) {
	e := newTestEnv(t)
	hostile := e.enrollAgent(logMeta("pixel", "<script>"), "")
	attachLogSim(hostile)
	hdr := e.admin()
	res := e.call("GET", logPath(hostile.code, ""), nil, hdr...)
	if res.Status != http.StatusNotFound || res.str("code") != "log_unsupported" {
		t.Fatalf("不认识的状态应按不支持处理: %d %s", res.Status, res.Raw)
	}
}
