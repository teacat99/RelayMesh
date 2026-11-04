//go:build linux

package guiwake

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 真 Chrome（无头）+ 假页面上的守卫测试：窗口识别、选择器覆盖、重启后的幂等、并发。

// openExtraFakePage 在同一个 Chrome 里再开一个同样的假页面，返回关闭它的函数（会等到页面真的从列表里消失）。
func (s *scene) openExtraFakePage() (closeIt func()) {
	s.t.Helper()
	req, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("http://127.0.0.1:%d/json/new?%s/fake-agents.html", s.env.port, s.env.srv.URL), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("新开第二个页面失败：%v", err)
	}
	var tg Target
	if err := json.NewDecoder(resp.Body).Decode(&tg); err != nil {
		s.t.Fatalf("解析第二个页面失败：%v", err)
	}
	_ = resp.Body.Close()
	// 等页面真的加载完（列表里它的标题与地址变成假页面的），否则它还是 about:blank，不会被识别
	ep := newEndpoint(s.env.port)
	loaded := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !loaded; time.Sleep(20 * time.Millisecond) {
		ts, err := ep.list(context.Background())
		if err != nil {
			continue
		}
		for _, t := range ts {
			if t.ID == tg.ID && t.Title == "Cursor Agents" && strings.HasPrefix(t.URL, s.env.srv.URL) {
				loaded = true
			}
		}
	}
	if !loaded {
		s.t.Fatal("第二个页面没有加载出来")
	}
	closed := false
	closeIt = func() {
		if closed {
			return
		}
		closed = true
		if r, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/close/%s", s.env.port, tg.ID)); err == nil {
			_ = r.Body.Close()
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ts, err := ep.list(context.Background())
			gone := err == nil
			for _, t := range ts {
				if t.ID == tg.ID {
					gone = false
				}
			}
			if gone {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	s.t.Cleanup(closeIt)
	return closeIt
}

func TestGuard_NoPageWhenTheWindowTitleDoesNotMatch(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA)})
	s.writeConsent(Consent{Enabled: true, Allow: allOps(), Page: &PageSpec{Title: "Some Other Window",
		URLPattern: "^" + regexpQuote(s.env.srv.URL) + "/fake-agents\\.html"}})
	for _, res := range []termproto.GuiRes{s.probe(""), s.resume(idA, "hello")} {
		mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrNoPage)
		if res.Probe == nil || !res.Probe.Reachable || res.Probe.Pages != 0 {
			t.Fatalf("应当带上「端点可达、0 个页面」：%+v", res.Probe)
		}
	}
	if len(s.state().Sent) != 0 {
		t.Fatal("没有匹配的页面时什么都不该发生")
	}
}

func TestGuard_NoPageWhenTheAddressDoesNotMatch(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA)})
	s.writeConsent(Consent{Enabled: true, Allow: allOps(), Page: &PageSpec{URLPattern: `^vscode-file://`}})
	mustOutcome(t, s.resume(idA, "hello"), termproto.GuiOutcomeNotSent, termproto.GuiErrNoPage)
	if len(s.state().Sent) != 0 {
		t.Fatal("地址对不上时什么都不该发生")
	}
}

func TestGuard_TwoMatchingPagesAreAmbiguousAndNeitherIsTouched(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA)})
	closeIt := s.openExtraFakePage()
	for _, res := range []termproto.GuiRes{s.probe(""), s.resume(idA, "hello"), s.newConv(testRepo, "hello")} {
		mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrAmbiguousPage)
		if res.Probe == nil || res.Probe.Pages != 2 {
			t.Fatalf("应当报告匹配到 2 个页面：%+v", res.Probe)
		}
	}
	if len(s.state().Sent) != 0 {
		t.Fatal("有歧义时不应在任何页面里动手")
	}
	closeIt()
	// 第二个页面关掉之后恢复正常
	if res := s.resume(idA, "hello"); res.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("恢复之后应当可以续聊：%s/%s %s", res.Outcome, res.Code, res.Msg)
	}
}

func TestGuard_SelectorOverridesReachThePageScripts(t *testing.T) {
	t.Run("改了「已完成」的文案之后，旧文案不再被当作已停止", func(t *testing.T) {
		s := newScene(t, map[string]any{"convs": convsCfg(idA)})
		s.writeConsent(Consent{Enabled: true, Allow: allOps(), Selectors: map[string]string{"stateDone": "Finished"}})
		res := s.resume(idA, "hello")
		mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrConversationStateUnknown)
		if len(s.state().Sent) != 0 {
			t.Fatal("读不懂状态时不应发送")
		}
	})
	t.Run("覆盖后的 New Agent 选择器匹配不到：new_agent_missing", func(t *testing.T) {
		s := newScene(t, map[string]any{"convs": convsCfg(idA)})
		s.writeConsent(Consent{Enabled: true, Allow: allOps(), Selectors: map[string]string{"newAgent": "button.does-not-exist"}})
		mustOutcome(t, s.newConv(testRepo, "hello"), termproto.GuiOutcomeNotSent, termproto.GuiErrNewAgentMissing)
		if len(s.state().Sent) != 0 {
			t.Fatal("找不到按钮时不应发送")
		}
	})
	t.Run("覆盖值不是合法的 CSS：selector_invalid，并指出是哪一项", func(t *testing.T) {
		s := newScene(t, map[string]any{"convs": convsCfg(idA)})
		s.writeConsent(Consent{Enabled: true, Allow: allOps(), Selectors: map[string]string{"row": "div["}})
		for _, res := range []termproto.GuiRes{s.probe(""), s.resume(idA, "hello")} {
			mustOutcome(t, res, termproto.GuiOutcomeNotSent, termproto.GuiErrSelectorInvalid)
			if !strings.Contains(res.Msg, "row") {
				t.Fatalf("应当指出写错的是哪一项：%q", res.Msg)
			}
		}
		if len(s.state().Sent) != 0 {
			t.Fatal("选择器写错时不应发送")
		}
	})
	t.Run("侧栏选择器匹配不到：不动手", func(t *testing.T) {
		s := newScene(t, map[string]any{"convs": convsCfg(idA)})
		s.writeConsent(Consent{Enabled: true, Allow: allOps(), Selectors: map[string]string{"sidebar": "#no-such-sidebar"}})
		res := s.resume(idA, "hello")
		if res.Outcome != termproto.GuiOutcomeNotSent {
			t.Fatalf("侧栏找不到时不应动手：%s/%s", res.Outcome, res.Code)
		}
		if len(s.state().Sent) != 0 {
			t.Fatal("侧栏找不到时不应发送")
		}
	})
}

func TestGuard_ARestartedAgentStillReplaysAKeyThatAlreadySent(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA)})
	req := termproto.GuiReq{Op: termproto.GuiOpResume, Idem: s.idem(), Conv: idA, Text: "hello once"}
	first := s.do(req)
	mustOutcome(t, first, termproto.GuiOutcomeSent, "")
	if n := len(s.state().Sent); n != 1 {
		t.Fatalf("第一次应当发出 1 条：%d", n)
	}

	// 「重启」：新的执行器、同一个数据目录
	s.ex = New(Options{DataDir: s.dir, Timing: fastTiming()})
	again := s.do(req)
	if again.Outcome != termproto.GuiOutcomeSent || !hasEvidence(again, "replayed") {
		t.Fatalf("重启后同一个键应当原样重放：%+v", again)
	}
	if n := len(s.state().Sent); n != 1 {
		t.Fatalf("重放不应再发一次：页面里有 %d 条", n)
	}
	// 文字不同也一样：键才是身份
	req.Text = "something else entirely"
	if r := s.do(req); !hasEvidence(r, "replayed") || len(s.state().Sent) != 1 {
		t.Fatalf("同键不同文字也不应再发：%+v", r)
	}
}

func TestGuard_ConcurrentRequestsNeverSendMoreThanTheyReport(t *testing.T) {
	s := newScene(t, map[string]any{"convs": convsCfg(idA, idB)})
	const n = 6
	results := make([]termproto.GuiRes, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			conv := idA
			if i%2 == 1 {
				conv = idB
			}
			results[i] = s.ex.Do(context.Background(), termproto.GuiReq{T: termproto.TGuiReq, Req: uint32(100 + i), Op: termproto.GuiOpResume,
				Idem: fmt.Sprintf("concurrent-%02d-padding-padding", i), Conv: conv, Text: fmt.Sprintf("text %d", i)})
		}(i)
	}
	close(start)
	wg.Wait()

	sent, busy := 0, 0
	for i, r := range results {
		switch {
		case r.Outcome == termproto.GuiOutcomeSent:
			sent++
		case r.Outcome == termproto.GuiOutcomeNotSent && r.Code == termproto.GuiErrBusy:
			busy++
		default:
			t.Errorf("第 %d 个请求得到意外的结果：%s/%s %s", i, r.Outcome, r.Code, r.Msg)
		}
	}
	if sent < 1 {
		t.Fatal("至少应当有一个请求成功")
	}
	if got := len(s.state().Sent); got != sent {
		t.Fatalf("页面里实际收到 %d 条，但报告 sent 的有 %d 个——报告与事实不符", got, sent)
	}
	if sent+busy != n {
		t.Fatalf("sent=%d busy=%d，合计应为 %d", sent, busy, n)
	}
}
