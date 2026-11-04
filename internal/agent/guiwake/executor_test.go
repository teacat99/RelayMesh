package guiwake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 不需要 Chrome 的执行器测试：授权闸门、幂等表、单任务闸门、错误映射与审计。
// 「端点」是一个本机的假 HTTP 服务，它只会告诉我们「有没有人来找过它」——被拒绝的请求必须一次都没有来。

const validIdem = "idem-0123456789abcdef"

// fakeCDP 是一个只会回答 /json/version 与 /json/list 的本机端点，并数着被访问了多少次。
type fakeCDP struct {
	srv  *httptest.Server
	hits atomic.Int32
	list http.HandlerFunc // 为空时返回空列表
}

func newFakeCDP(t *testing.T, list http.HandlerFunc) *fakeCDP {
	t.Helper()
	f := &fakeCDP{list: list}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		switch r.URL.Path {
		case "/json/version":
			_, _ = w.Write([]byte(`{"Browser":"Chrome/148.0.0.0"}`))
		case "/json/list":
			if f.list != nil {
				f.list(w, r)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCDP) endpoint(t *testing.T) string {
	return fmt.Sprintf("http://127.0.0.1:%d", portOfURL(t, f.srv.URL))
}

type execEnv struct {
	t   *testing.T
	dir string
	clk *fakeClock
	ex  *Executor
	cdp *fakeCDP
	n   uint32
}

func newExecEnv(t *testing.T, list http.HandlerFunc) *execEnv {
	t.Helper()
	x := &execEnv{t: t, dir: t.TempDir(), clk: newFakeClock(), cdp: newFakeCDP(t, list)}
	x.ex = New(Options{DataDir: x.dir, Timing: fastTiming(), Now: x.clk.now})
	return x
}

// allow 写同意文件：端点指向假端点，允许给定的动作。
func (x *execEnv) allow(ops ...string) {
	x.t.Helper()
	if err := WriteConsent(x.dir, Consent{Enabled: true, Endpoint: x.cdp.endpoint(x.t), Allow: ops}); err != nil {
		x.t.Fatal(err)
	}
}

func (x *execEnv) do(req termproto.GuiReq) termproto.GuiRes {
	x.t.Helper()
	x.n++
	req.T, req.Req = termproto.TGuiReq, 1000+x.n
	res := x.ex.Do(context.Background(), req)
	if res.T != termproto.TGuiRes || res.Req != req.Req {
		x.t.Fatalf("应答没有回显请求：%+v", res)
	}
	return res
}

func resumeReq(idem, text string) termproto.GuiReq {
	return termproto.GuiReq{Op: termproto.GuiOpResume, Idem: idem, Conv: idA, Text: text}
}

func newReq(idem, text string) termproto.GuiReq {
	return termproto.GuiReq{Op: termproto.GuiOpNew, Idem: idem, Repo: testRepo, Text: text}
}

func (x *execEnv) stateFileExists() bool {
	_, err := os.Stat(filepath.Join(x.dir, stateFileName))
	return err == nil
}

func (x *execEnv) auditLines() []string {
	b, err := os.ReadFile(filepath.Join(x.dir, auditFileName))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func seedState(t *testing.T, dir string, entries ...stateEntry) {
	t.Helper()
	raw, err := json.Marshal(stateFile{V: 1, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ---- 请求的形状：最先检查，不看同意文件，也不碰任何东西 ----

func TestDo_MalformedRequestsAreRejectedFirst(t *testing.T) {
	x := newExecEnv(t, nil) // 故意不写同意文件：形状错误应当先于「没有开启」被报告
	cases := map[string]termproto.GuiReq{
		"未知动作":        {Op: "launch", Idem: validIdem},
		"幂等键太短":       resumeReq("short", "hi"),
		"幂等键含非法字符":    resumeReq("idem with spaces 123456", "hi"),
		"会话编号不是 UUID": {Op: termproto.GuiOpResume, Idem: validIdem, Conv: "nope", Text: "hi"},
		"续聊缺幂等键":      {Op: termproto.GuiOpResume, Conv: idA, Text: "hi"},
		"续聊缺会话编号":     {Op: termproto.GuiOpResume, Idem: validIdem, Text: "hi"},
		"续聊文字为空":      resumeReq(validIdem, "   "),
		"续聊文字含换行":     resumeReq(validIdem, "a\nb"),
		"续聊文字含控制字符":   resumeReq(validIdem, "a\x07b"),
		"续聊文字含零宽字符":   resumeReq(validIdem, "a\u200bb"),
		"新建缺仓库":       {Op: termproto.GuiOpNew, Idem: validIdem, Text: "hi"},
		"新建带了会话编号":    {Op: termproto.GuiOpNew, Idem: validIdem, Repo: testRepo, Conv: idA, Text: "hi"},
		"新建仓库写法不对":    {Op: termproto.GuiOpNew, Idem: validIdem, Repo: "github.com/x/y", Text: "hi"},
		"探测带了文字":      {Op: termproto.GuiOpProbe, Text: "hi"},
		"探测带了仓库":      {Op: termproto.GuiOpProbe, Repo: testRepo},
	}
	for name, req := range cases {
		res := x.do(req)
		if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrBadRequest {
			t.Errorf("%s：得到 outcome=%s code=%s msg=%q", name, res.Outcome, res.Code, res.Msg)
		}
	}
	if x.stateFileExists() {
		t.Fatal("形状不对的请求不应登记进幂等表")
	}
	if x.cdp.hits.Load() != 0 {
		t.Fatal("形状不对的请求不应访问端点")
	}
	if got := len(x.auditLines()); got != len(cases) {
		t.Fatalf("每次调用都应当有一行审计：%d != %d", got, len(cases))
	}
}

// ---- 同意文件闸门 ----

func TestDo_NothingHappensWithoutAValidEnabledConsent(t *testing.T) {
	ep := newFakeCDP(t, nil)
	good := fmt.Sprintf(`{"enabled":true,"endpoint":"%s","allow":["probe","resume","new"]}`, ep.endpoint(t))
	cases := []struct {
		name string
		body string // 为空表示不写文件
		code string
	}{
		{"没有同意文件", "", termproto.GuiErrDisabled},
		{"enabled=false", strings.Replace(good, `"enabled":true`, `"enabled":false`, 1), termproto.GuiErrDisabled},
		{"未知字段", strings.Replace(good, `"allow"`, `"alow"`, 1), termproto.GuiErrDisabled},
		{"尾随内容", good + " {}", termproto.GuiErrDisabled},
		{"端点不合规", strings.Replace(good, "http://127.0.0.1", "http://localhost", 1), termproto.GuiErrBadEndpoint},
		{"选择器键写错", strings.Replace(good, `"allow"`, `"selectors":{"nope":"x"},"allow"`, 1), termproto.GuiErrSelectorInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := &execEnv{t: t, dir: t.TempDir(), clk: newFakeClock(), cdp: ep}
			x.ex = New(Options{DataDir: x.dir, Timing: fastTiming(), Now: x.clk.now})
			if c.body != "" {
				writeRaw(t, x.dir, c.body)
			}
			before := ep.hits.Load()
			for _, req := range []termproto.GuiReq{
				{Op: termproto.GuiOpProbe},
				resumeReq(validIdem, "hello"),
				newReq(validIdem+"-n", "hello"),
			} {
				res := x.do(req)
				if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != c.code {
					t.Errorf("%s：outcome=%s code=%s msg=%q，想要 not_sent/%s", req.Op, res.Outcome, res.Code, res.Msg, c.code)
				}
			}
			if ep.hits.Load() != before {
				t.Fatal("没有有效同意文件时不应访问端点")
			}
			if x.stateFileExists() {
				t.Fatal("没有有效同意文件时不应登记进幂等表")
			}
		})
	}
}

func TestDo_OnlyOwnerAllowedOperationsRun_AndARejectionDoesNotPoisonTheKey(t *testing.T) {
	x := newExecEnv(t, nil)
	x.allow(termproto.GuiOpProbe) // 缺省的只读授权
	for _, req := range []termproto.GuiReq{resumeReq(validIdem, "hello"), newReq(validIdem+"-n", "hello")} {
		res := x.do(req)
		if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrOpNotAllowed {
			t.Fatalf("%s：outcome=%s code=%s", req.Op, res.Outcome, res.Code)
		}
	}
	if x.cdp.hits.Load() != 0 || x.stateFileExists() {
		t.Fatal("没被允许的动作不应访问端点，也不应登记幂等键")
	}
	// 所有者之后放宽授权：同一个幂等键现在可以走到下一道关（这里是「没有页面」），说明上面的拒绝没有把它占掉
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)
	res := x.do(resumeReq(validIdem, "hello"))
	if res.Code != termproto.GuiErrNoPage {
		t.Fatalf("放宽授权后应当走到 no_page：%s/%s %s", res.Outcome, res.Code, res.Msg)
	}
	if x.cdp.hits.Load() == 0 {
		t.Fatal("放宽授权后应当访问了端点")
	}
	// new 仍然没被允许
	if res := x.do(newReq(validIdem+"-n", "hello")); res.Code != termproto.GuiErrOpNotAllowed {
		t.Fatalf("new 仍应被拒绝：%s", res.Code)
	}
}

// ---- 端点与页面 ----

func TestDo_NoEndpoint(t *testing.T) {
	x := newExecEnv(t, nil)
	l, err := net.Listen("tcp", "127.0.0.1:0") // 先占一个空闲端口再放掉：那个端口上没有服务
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	if err := WriteConsent(x.dir, Consent{Enabled: true, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", port), Allow: []string{"probe", "resume"}}); err != nil {
		t.Fatal(err)
	}
	for _, req := range []termproto.GuiReq{{Op: termproto.GuiOpProbe}, resumeReq(validIdem, "hello")} {
		res := x.do(req)
		if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrNoEndpoint {
			t.Fatalf("%s：outcome=%s code=%s msg=%q", req.Op, res.Outcome, res.Code, res.Msg)
		}
		if res.Probe == nil || res.Probe.Reachable || res.Probe.Selectors != SelectorsVersion {
			t.Fatalf("%s：应当带一份「不可达」的摘要：%+v", req.Op, res.Probe)
		}
		if !strings.Contains(res.Msg, "remote-debugging-port") {
			t.Fatalf("%s：应当告诉人怎么修：%q", req.Op, res.Msg)
		}
	}
}

func TestDo_EndpointThatMisbehavesIsACDPErrorNotACrash(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"返回 500":          func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) },
		"返回网页":            func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>not cdp</html>")) },
		"返回 JSON 对象而不是数组": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"error":"x"}`)) },
		"返回超大响应": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("[" + strings.Repeat(" ", maxListBytes+10) + "]"))
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			x := newExecEnv(t, h)
			x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)
			for _, req := range []termproto.GuiReq{{Op: termproto.GuiOpProbe}, resumeReq(validIdem, "hello")} {
				res := x.do(req)
				if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrCDP {
					t.Fatalf("%s：outcome=%s code=%s msg=%q", req.Op, res.Outcome, res.Code, res.Msg)
				}
			}
		})
	}
}

func TestDo_NoPageWhenNothingMatchesTheWindowRule(t *testing.T) {
	x := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"A1","type":"page","title":"Some Other Window","url":"vscode-file://vscode-app/x","webSocketDebuggerUrl":"ws://127.0.0.1:1/devtools/page/A1"},
			{"id":"A2","type":"service_worker","title":"Cursor Agents","url":"vscode-file://vscode-app/c:/cursor/resources/app/x","webSocketDebuggerUrl":"ws://127.0.0.1:1/devtools/page/A2"}]`))
	})
	x.allow(termproto.GuiOpProbe)
	res := x.do(termproto.GuiReq{Op: termproto.GuiOpProbe})
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrNoPage {
		t.Fatalf("只有标题对的 page 才算（service_worker 与别的窗口都不算）：%s/%s %s", res.Outcome, res.Code, res.Msg)
	}
	if res.Probe == nil || !res.Probe.Reachable || res.Probe.Pages != 0 || res.Probe.Browser != "Chrome/148.0.0.0" {
		t.Fatalf("应当带上「端点可达、0 个页面」的摘要：%+v", res.Probe)
	}
	if !strings.Contains(res.Msg, "2 个目标") {
		t.Fatalf("应当说明一共看到几个目标：%q", res.Msg)
	}
}

func TestDo_AmbiguousPageIsNeverResolvedByPickingTheFirst(t *testing.T) {
	x := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"A1","type":"page","title":"Cursor Agents","url":"vscode-file://vscode-app/c:/cursor/resources/app/a","webSocketDebuggerUrl":"ws://127.0.0.1:1/devtools/page/A1"},
			{"id":"A2","type":"page","title":"Cursor Agents","url":"vscode-file://vscode-app/c:/cursor/resources/app/b","webSocketDebuggerUrl":"ws://127.0.0.1:1/devtools/page/A2"}]`))
	})
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)
	for _, req := range []termproto.GuiReq{{Op: termproto.GuiOpProbe}, resumeReq(validIdem, "hello")} {
		res := x.do(req)
		if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrAmbiguousPage {
			t.Fatalf("%s：%s/%s %s", req.Op, res.Outcome, res.Code, res.Msg)
		}
		if res.Probe == nil || res.Probe.Pages != 2 {
			t.Fatalf("%s：应当报告匹配到 2 个页面：%+v", req.Op, res.Probe)
		}
	}
}

func TestDo_ARejectedPageWithAForeignWebSocketAddressIsNotConnected(t *testing.T) {
	// 页面列表里的调试地址指向另一个端口：必须拒绝，而不是去连它
	x := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"A1","type":"page","title":"Cursor Agents","url":"vscode-file://vscode-app/c:/cursor/resources/app/a","webSocketDebuggerUrl":"ws://127.0.0.1:1/devtools/page/A1"}]`))
	})
	x.allow(termproto.GuiOpProbe)
	res := x.do(termproto.GuiReq{Op: termproto.GuiOpProbe})
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrCDP || !strings.Contains(res.Msg, "同一回环端口") {
		t.Fatalf("应当因调试地址不在同一端口而拒绝：%s/%s %q", res.Outcome, res.Code, res.Msg)
	}
}

// ---- 幂等表 ----

func TestDo_ARequestKeyActsAtMostOnce_EvenForRejectedAttempts(t *testing.T) {
	x := newExecEnv(t, nil)
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)
	first := x.do(resumeReq(validIdem, "hello"))
	if first.Code != termproto.GuiErrNoPage {
		t.Fatalf("第一次：%s/%s", first.Outcome, first.Code)
	}
	hits := x.cdp.hits.Load()
	second := x.do(resumeReq(validIdem, "hello"))
	if second.Outcome != first.Outcome || second.Code != first.Code || !hasEvidence(second, "replayed") {
		t.Fatalf("同一个键应当原样重放并带 replayed：%+v", second)
	}
	if x.cdp.hits.Load() != hits {
		t.Fatal("重放不应再去访问端点")
	}
	// 换一个键才会重新尝试
	if third := x.do(resumeReq(validIdem+"-2", "hello")); hasEvidence(third, "replayed") || x.cdp.hits.Load() == hits {
		t.Fatalf("新键应当重新尝试：%+v", third)
	}
	// probe 不登记也不重放
	x.do(termproto.GuiReq{Op: termproto.GuiOpProbe})
	h := x.cdp.hits.Load()
	if r := x.do(termproto.GuiReq{Op: termproto.GuiOpProbe}); hasEvidence(r, "replayed") || x.cdp.hits.Load() == h {
		t.Fatal("probe 每次都应当真的去读")
	}
}

func TestDo_AFinishedEntryIsReplayedWithItsStoredResult(t *testing.T) {
	x := newExecEnv(t, nil)
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)
	seedState(t, x.dir, stateEntry{Idem: validIdem, Op: termproto.GuiOpResume, At: x.clk.now().Unix(), Done: true,
		Res: &termproto.GuiRes{T: termproto.TGuiRes, Req: 7, Outcome: termproto.GuiOutcomeSent, Conv: idA, Evidence: []string{"row_clicked", "send_clicked"}}})
	res := x.do(resumeReq(validIdem, "a completely different text"))
	if res.Outcome != termproto.GuiOutcomeSent || res.Conv != idA || !hasEvidence(res, "row_clicked", "send_clicked", "replayed") {
		t.Fatalf("应当拿到原来的结果并带 replayed：%+v", res)
	}
	if res.Req == 7 {
		t.Fatal("应答应当回显这一次请求的编号，而不是旧的")
	}
	if x.cdp.hits.Load() != 0 {
		t.Fatal("重放不应访问端点")
	}
}

func TestDo_AnInterruptedEntryIsNeverRetriedWithinTheTTL(t *testing.T) {
	x := newExecEnv(t, nil)
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume, termproto.GuiOpNew)
	// 模拟 Agent 在动手中途被杀：有「已开始」条目，没有结果
	seedState(t, x.dir,
		stateEntry{Idem: validIdem, Op: termproto.GuiOpResume, At: x.clk.now().Unix()},
		stateEntry{Idem: validIdem + "-n", Op: termproto.GuiOpNew, At: x.clk.now().Unix()})
	for _, req := range []termproto.GuiReq{resumeReq(validIdem, "hello"), newReq(validIdem+"-n", "hello")} {
		res := x.do(req)
		if res.Outcome != termproto.GuiOutcomeUnknown || res.Code != termproto.GuiErrDuplicate {
			t.Fatalf("%s：应当是 unknown/duplicate（不回退成 not_sent）：%s/%s", req.Op, res.Outcome, res.Code)
		}
	}
	if x.cdp.hits.Load() != 0 {
		t.Fatal("被中断的键不应再去碰界面")
	}
	// 过了 TTL，条目被忘记，同一个键才能重新动手
	x.clk.advance(stateTTL + time.Minute)
	if res := x.do(resumeReq(validIdem, "hello")); res.Code != termproto.GuiErrNoPage || x.cdp.hits.Load() == 0 {
		t.Fatalf("超过 TTL 后应当重新尝试：%s/%s", res.Outcome, res.Code)
	}
}

func TestDo_IfTheKeyCannotBeRecordedNothingIsTouched(t *testing.T) {
	x := newExecEnv(t, nil)
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)
	// 状态文件的位置是个非空目录：登记写不进去
	if err := os.MkdirAll(filepath.Join(x.dir, stateFileName, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	res := x.do(resumeReq(validIdem, "hello"))
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrLocalIO {
		t.Fatalf("登记不了就宁可不动手：%s/%s %q", res.Outcome, res.Code, res.Msg)
	}
	if x.cdp.hits.Load() != 0 {
		t.Fatal("登记失败时不应访问端点")
	}
	// 只读的 probe 不依赖幂等表
	if res := x.do(termproto.GuiReq{Op: termproto.GuiOpProbe}); res.Code != termproto.GuiErrNoPage {
		t.Fatalf("probe 不受影响：%s/%s", res.Outcome, res.Code)
	}
}

// ---- 单任务闸门与取消 ----

func TestDo_OnlyOneActionAtATime(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	closeRelease := func() { once.Do(func() { close(release) }) }
	t.Cleanup(closeRelease)
	x := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte(`[]`))
	})
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)

	firstDone := make(chan termproto.GuiRes, 1)
	go func() {
		firstDone <- x.ex.Do(context.Background(), termproto.GuiReq{T: termproto.TGuiReq, Req: 1, Op: termproto.GuiOpProbe})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for len(x.ex.gate) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("第一个动作没有占住闸门")
		}
		time.Sleep(5 * time.Millisecond)
	}

	for _, req := range []termproto.GuiReq{{Op: termproto.GuiOpProbe}, resumeReq(validIdem, "hello")} {
		start := time.Now()
		res := x.do(req)
		if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrBusy {
			t.Fatalf("%s：第二个请求应当立刻得到 busy_host：%s/%s", req.Op, res.Outcome, res.Code)
		}
		if time.Since(start) > time.Second {
			t.Fatalf("%s：busy_host 应当立刻返回（不排队）", req.Op)
		}
	}
	closeRelease()
	if res := <-firstDone; res.Code != termproto.GuiErrNoPage {
		t.Fatalf("第一个动作应当正常走完：%s/%s", res.Outcome, res.Code)
	}
	if len(x.ex.gate) != 0 {
		t.Fatal("动作结束后闸门应当释放")
	}
	// 被 busy 拒绝的那个键已经登记：同一个键不会在闸门空出来之后偷偷再试一次
	if res := x.do(resumeReq(validIdem, "hello")); res.Code != termproto.GuiErrBusy || !hasEvidence(res, "replayed") {
		t.Fatalf("被 busy 拒绝的键应当原样重放：%s/%s %v", res.Outcome, res.Code, res.Evidence)
	}
	// 新键可以正常进行
	if res := x.do(resumeReq(validIdem+"-2", "hello")); res.Code != termproto.GuiErrNoPage {
		t.Fatalf("闸门空出来之后新键应当可以进行：%s/%s", res.Outcome, res.Code)
	}
}

func TestDo_CancellingTheContextEndsTheActionPromptlyAndFreesTheGate(t *testing.T) {
	started := make(chan struct{}, 1)
	x := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	})
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	start := time.Now()
	res := x.ex.Do(ctx, termproto.GuiReq{T: termproto.TGuiReq, Req: 5, Op: termproto.GuiOpResume, Idem: validIdem, Conv: idA, Text: "hello"})
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrTimeout {
		t.Fatalf("取消应当映射成 not_sent/timeout（还没点发送）：%s/%s", res.Outcome, res.Code)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("取消之后应当很快结束")
	}
	if len(x.ex.gate) != 0 {
		t.Fatal("闸门应当释放")
	}
}

func TestDo_TheTotalDeadlineAppliesEvenWhenTheEndpointNeverAnswers(t *testing.T) {
	x := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	tm := fastTiming()
	tm.Total = 150 * time.Millisecond
	x.ex = New(Options{DataDir: x.dir, Timing: tm})
	x.allow(termproto.GuiOpResume)
	start := time.Now()
	res := x.do(resumeReq(validIdem, "hello"))
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrTimeout || time.Since(start) > 3*time.Second {
		t.Fatalf("总时限应当生效：%s/%s（%v）", res.Outcome, res.Code, time.Since(start))
	}
}

// ---- 隐私与审计 ----

func TestDo_NoStoredFileEverContainsTheText(t *testing.T) {
	const secret = "绝密短语-不要出现在任何文件里-7f3a"
	x := newExecEnv(t, nil)
	x.allow(termproto.GuiOpProbe, termproto.GuiOpResume)
	x.do(resumeReq(validIdem, secret))               // 走到 no_page，已登记
	x.do(resumeReq(validIdem, secret))               // 重放
	x.do(resumeReq(validIdem+"-b", secret+"\n"))     // 形状不对
	x.do(newReq(validIdem+"-n", secret))             // 没被允许
	x.do(termproto.GuiReq{Op: termproto.GuiOpProbe}) // 读

	entries, err := os.ReadDir(x.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(x.dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "绝密") {
			t.Fatalf("%s 里出现了唤醒词：%s", e.Name(), raw)
		}
	}
	lines := x.auditLines()
	if len(lines) != 5 {
		t.Fatalf("5 次调用应当有 5 行审计，得到 %d：%v", len(lines), lines)
	}
	wantCodes := []string{"no_page", "no_page", "bad_request", "op_not_allowed", "no_page"}
	for i, l := range lines {
		if !strings.Contains(l, " code="+wantCodes[i]+" ") {
			t.Errorf("第 %d 行应当记录 %s：%s", i+1, wantCodes[i], l)
		}
	}
}

func TestDo_ResultsNeverEchoTheRequestText(t *testing.T) {
	const secret = "绝密短语-结果里也不要出现-9c1d"
	x := newExecEnv(t, nil)
	x.allow(termproto.GuiOpResume)
	for _, req := range []termproto.GuiReq{
		resumeReq(validIdem, secret),
		resumeReq(validIdem, secret), // 重放
		resumeReq("short", secret),   // bad_request
		newReq(validIdem+"-n", secret),
	} {
		raw, _ := json.Marshal(x.do(req))
		if strings.Contains(string(raw), "绝密") {
			t.Fatalf("应答里出现了唤醒词：%s", raw)
		}
	}
}

func TestDo_AnErrorMessageNeverCarriesAnUnboundedForeignString(t *testing.T) {
	// 端点返回一个很长的、带控制字符的页面标题：它只可能出现在「没有页面」的说明里，且被截断到 Msg 上限之内
	long := strings.Repeat("标题", 500) + "\x1b[31m"
	body, _ := json.Marshal([]map[string]string{{"id": "A", "type": "page", "title": long, "url": "x"}})
	x := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) })
	x.allow(termproto.GuiOpProbe)
	res := x.do(termproto.GuiReq{Op: termproto.GuiOpProbe})
	if res.Code != termproto.GuiErrNoPage {
		t.Fatalf("%s/%s", res.Outcome, res.Code)
	}
	if strings.Contains(res.Msg, "标题标题") || strings.ContainsRune(res.Msg, 0x1b) {
		t.Fatalf("不应回显端点里的页面标题：%q", res.Msg)
	}
}

func TestExecutor_RejectsAMissingDataDirInsteadOfWritingToTheWorkingDirectory(t *testing.T) {
	// DataDir 为空时：不会去读当前目录里的同名同意文件，也不会往当前目录里写任何东西
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(ConsentFileName, []byte(`{"enabled":true,"endpoint":"http://127.0.0.1:9222","allow":["resume"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ex := New(Options{DataDir: "", Timing: fastTiming()})
	res := ex.Do(context.Background(), termproto.GuiReq{T: termproto.TGuiReq, Req: 1, Op: termproto.GuiOpProbe})
	if res.Code != termproto.GuiErrDisabled {
		t.Fatalf("数据目录为空时应当视为没有开启：%s/%s", res.Outcome, res.Code)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != ConsentFileName {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("当前目录里不应多出任何文件（状态表、审计日志都不该落到这里）：%v", names)
	}
	// 幂等表在没有数据目录时一律拒绝登记（宁可不动手）
	if _, started, err := newStateStore("", time.Now).begin("k", termproto.GuiOpResume); started || !errors.Is(err, errStateWrite) {
		t.Fatalf("没有数据目录时不应登记成功：%v %v", started, err)
	}
	if err := newAuditLog("").write(auditEntry{At: time.Now()}); err == nil {
		t.Fatal("没有数据目录时审计日志应当拒绝写入")
	}
}

// 至多一次语义的另一半：点了发送之后，任何「意思是还没发」的错误码都不能原样报告——Hub 看到 not_sent 类的码，
// 会以为没发而回退到别的唤醒方式，同一条消息就可能发两遍。所以点了发送之后失败一律是 unknown，
// 并且只有「没拿到结果」（timeout / cdp_error）与「发出去了但认不出新会话」（new_id_unresolved）如实保留，其余统一成 outcome_unknown。
// 这里把每一个稳定错误码都过一遍（清单与 termproto 里的常量同步），不只测流程里碰巧会走到的那几个。
func TestFail_AfterTheClickNoErrorCodeStillMeansNotSent(t *testing.T) {
	codes := []string{
		termproto.GuiErrBadRequest, termproto.GuiErrDisabled, termproto.GuiErrOpNotAllowed, termproto.GuiErrDenied, termproto.GuiErrBusy,
		termproto.GuiErrBadEndpoint, termproto.GuiErrNoEndpoint, termproto.GuiErrNoPage, termproto.GuiErrAmbiguousPage,
		termproto.GuiErrSelectorInvalid, termproto.GuiErrSelectorMissing, termproto.GuiErrSelectorAmbiguous,
		termproto.GuiErrNoSuchConversation, termproto.GuiErrRepoMismatch, termproto.GuiErrRepoNotFound, termproto.GuiErrNotSelected, termproto.GuiErrShellNotMounted,
		termproto.GuiErrConversationBusy, termproto.GuiErrConversationStateUnknown, termproto.GuiErrDraftPresent, termproto.GuiErrForegroundDraft, termproto.GuiErrBlockedDialog,
		termproto.GuiErrFocusFailed, termproto.GuiErrInputFailed, termproto.GuiErrSendDisabled,
		termproto.GuiErrNewAgentMissing, termproto.GuiErrNewAgentAmbiguous, termproto.GuiErrNewAgentDisabled, termproto.GuiErrNewComposerMissing,
		termproto.GuiErrNewIDUnresolved, termproto.GuiErrNewIDAmbiguous,
		termproto.GuiErrLocalIO, termproto.GuiErrOutcomeUnknown, termproto.GuiErrDuplicate, termproto.GuiErrTimeout, termproto.GuiErrCDP,
	}
	kept := map[string]bool{termproto.GuiErrTimeout: true, termproto.GuiErrCDP: true, termproto.GuiErrNewIDUnresolved: true}
	req := termproto.GuiReq{Op: termproto.GuiOpResume, Idem: validIdem, Conv: idA, Text: "hello"}
	for _, code := range codes {
		if !termproto.ValidGuiErr(code) {
			t.Fatalf("清单里有不是稳定码的值：%q", code)
		}

		// 还没点发送：原样报告，not_sent（Hub 可以回退；唯一的例外是 duplicate——「同一个键正在处理」永远不回退）。
		res := newOp(nil, nil, req).fail(code, "x")
		if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != code || res.SafeToFallback() != (code != termproto.GuiErrDuplicate) {
			t.Fatalf("%s：还没点发送应原样报告 not_sent，得到 %s/%s（可回退=%t）", code, res.Outcome, res.Code, res.SafeToFallback())
		}

		// 点了发送：一律 unknown，永远不许回退。
		o := newOp(nil, nil, req)
		o.submitted = true
		res = o.fail(code, "x")
		want := termproto.GuiErrOutcomeUnknown
		if kept[code] {
			want = code
		}
		if res.Outcome != termproto.GuiOutcomeUnknown || res.Code != want || res.SafeToFallback() {
			t.Fatalf("%s：点了发送之后应是 unknown/%s，得到 %s/%s", code, want, res.Outcome, res.Code)
		}
		if !strings.Contains(res.Msg, "点了发送之后出错") {
			t.Fatalf("%s：说明里应写明是点了发送之后出的错：%q", code, res.Msg)
		}
	}
}
