package terminal

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// #426：手机上新建终端会话失败。生产核对出的事实：请求在手机网络卡顿（Wi-Fi / 代理切换）时被拖了约 29 秒才被设备处理，
// 而 Hub 只等 10 秒——用户看到失败，设备上却悄悄多出一个没人认领的 shell。下面验证三件事：
//   - 手机主机的等待期限更宽（OpenTimeout + MobileOpenAllowance），桌面主机不变；
//   - 真等不到时，504 的说明能区分「连接已经哑了」与「连接正常、对端处理慢」；
//   - 超时之后才建出来的会话会被 Hub 关掉（只关 Hub 自己放弃过的请求）。

func openSessionCall(e *testEnv, a *fakeAgent) apiResult {
	return e.call("POST", "/api/v1/terminal/hosts/"+a.code+"/sessions", map[string]any{"rows": 30, "cols": 100}, e.admin()...)
}

func TestAndroidOpenWaitsLongerThanDesktop(t *testing.T) {
	e := newTestEnv(t, withOpenTimeout(150*time.Millisecond), withMobileOpenAllowance(1500*time.Millisecond))

	t.Run("手机：应答迟到但在额外期限内，新建成功", func(t *testing.T) {
		e := e.sub(t)
		a := e.enrollAgent(androidTestMeta("pixel-slow"), "")
		a.mu.Lock()
		a.openDelay = 500 * time.Millisecond // 超过 OpenTimeout，小于 OpenTimeout + MobileOpenAllowance
		a.mu.Unlock()
		res := openSessionCall(e, a)
		if res.Status != http.StatusOK {
			t.Fatalf("手机主机应在额外期限内等到迟到的应答: %d %s", res.Status, res.Raw)
		}
		sess, _ := res.Body["session"].(map[string]any)
		if sid, _ := sess["sid"].(string); !termproto.ValidSessionID(sid) {
			t.Fatalf("应答应带会话: %s", res.Raw)
		}
	})

	t.Run("桌面：同样的迟到仍然超时（期限没变）", func(t *testing.T) {
		e := e.sub(t)
		a := e.enrollAgent(testMeta("desktop-slow"), "")
		a.mu.Lock()
		a.openDelay = 500 * time.Millisecond
		a.mu.Unlock()
		res := openSessionCall(e, a)
		if res.Status != http.StatusGatewayTimeout || res.str("code") != "agent_timeout" {
			t.Fatalf("桌面主机应在 OpenTimeout 后返回 504 agent_timeout: %d %s", res.Status, res.Raw)
		}
	})
}

func TestOpenTimeoutBodyDistinguishesQuietFromSlowLink(t *testing.T) {
	e := newTestEnv(t, withOpenTimeout(100*time.Millisecond), withMobileOpenAllowance(100*time.Millisecond))

	t.Run("连接还在应答：slow", func(t *testing.T) {
		e := e.sub(t)
		a := e.enrollAgent(androidTestMeta("pixel-busy"), "")
		a.mu.Lock()
		a.silentOpen = true
		a.mu.Unlock()
		res := openSessionCall(e, a)
		if res.Status != http.StatusGatewayTimeout || res.str("code") != "agent_timeout" {
			t.Fatalf("应返回 504 agent_timeout: %d %s", res.Status, res.Raw)
		}
		if res.str("link") != "slow" || !strings.Contains(res.str("error"), "连接还正常") {
			t.Fatalf("刚刚还在通信的连接应判为 slow 并写明连接正常: %s", res.Raw)
		}
	})

	t.Run("连接已经哑了：quiet", func(t *testing.T) {
		e := e.sub(t)
		a := e.enrollAgent(androidTestMeta("pixel-dead"), "")
		a.mu.Lock()
		a.silentOpen = true
		a.mu.Unlock()
		conn := e.hub.onlineAgent(a.code)
		if conn == nil {
			t.Fatal("主机应在线")
		}
		// 把「最近一次听到它」拨到一小时前：等价于连接静默失效（半开连接）已经很久。
		conn.aliveAt.Store(time.Now().Add(-time.Hour).UnixNano())
		res := openSessionCall(e, a)
		if res.Status != http.StatusGatewayTimeout || res.str("code") != "agent_timeout" {
			t.Fatalf("应返回 504 agent_timeout: %d %s", res.Status, res.Raw)
		}
		if res.str("link") != "quiet" || !strings.Contains(res.str("error"), "没收到它的任何数据") {
			t.Fatalf("长时间没有数据的连接应判为 quiet 并写明原因: %s", res.Raw)
		}
	})
}

func TestLateOpenedSessionIsKilledButUnknownOneIsNot(t *testing.T) {
	e := newTestEnv(t, withOpenTimeout(100*time.Millisecond))
	hdr := e.admin()
	a := e.enrollAgent(testMeta("late-host"), "")
	a.mu.Lock()
	a.openDelay = 400 * time.Millisecond // Hub 100ms 放弃，设备 400ms 才建好并应答
	a.mu.Unlock()

	res := e.call("POST", "/api/v1/terminal/hosts/"+a.code+"/sessions", map[string]any{"rows": 30, "cols": 100}, hdr...)
	if res.Status != http.StatusGatewayTimeout {
		t.Fatalf("应超时: %d %s", res.Status, res.Raw)
	}
	eventually(t, 3*time.Second, "Hub 向设备发出 kill，关掉那个迟到建好、无人认领的会话", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.opens) == 1 && len(a.killed) == 1 && len(a.sessions) == 0
	})
	eventually(t, 2*time.Second, "Hub 的会话清单里也没有它", func() bool {
		conn := e.hub.onlineAgent(a.code)
		return conn != nil && len(conn.sessionList()) == 0
	})

	// 对照：Hub 从没发过的 req 带着一个真实存在的会话回来 opened，不能被当成「迟到的」去关掉。
	a.mu.Lock()
	a.openDelay = 0
	a.mu.Unlock()
	sid := e.openSession(a, hdr, "keep-me")
	info := termproto.SessionInfo{SID: sid, State: termproto.SessionRunning, Rows: 30, Cols: 100, Shell: "/bin/sh", PID: 4242, Created: time.Now().Unix(), Rec: termproto.RecOn}
	a.send(termproto.Opened{T: termproto.TOpened, Req: "00000000deadbeef", Session: info})
	time.Sleep(300 * time.Millisecond) // 给 Hub 处理这一帧（以及它若要发 kill 帧）留出时间
	a.mu.Lock()
	_, still := a.sessions[sid]
	nKilled := len(a.killed)
	a.mu.Unlock()
	if !still || nKilled != 1 {
		t.Fatalf("不是 Hub 放弃过的请求，对应的会话不能被关掉（会话仍在=%v，累计 kill=%d）", still, nKilled)
	}
}

func TestAbandonedOpenMemoryIsBoundedAndExpires(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(testMeta("memory-host"), "")
	conn := e.hub.onlineAgent(a.code)
	if conn == nil {
		t.Fatal("主机应在线")
	}

	remember := func(req string) {
		conn.mu.Lock()
		conn.rememberAbandonedLocked(req)
		conn.mu.Unlock()
	}
	size := func() int {
		conn.mu.Lock()
		defer conn.mu.Unlock()
		return len(conn.abandoned)
	}

	for i := 0; i < maxAbandonedOpens+8; i++ {
		remember(randHex(8))
		e.clock.Advance(time.Millisecond)
	}
	if n := size(); n != maxAbandonedOpens {
		t.Fatalf("记忆应封顶在 %d 条（丢最早的）: %d", maxAbandonedOpens, n)
	}

	e.clock.Advance(abandonedOpenTTL + time.Second)
	remember(randHex(8))
	if n := size(); n != 1 {
		t.Fatalf("过期的记忆应在下一次记录时被清掉，只剩新的一条: %d", n)
	}
}

func TestOpenTimeoutErrorKeepsSentinelAndLinkVerdict(t *testing.T) {
	te := &openTimeoutError{Waited: 30 * time.Second, Dead: true}
	if !errors.Is(te, errOpenTimeout) {
		t.Fatal("带现场的超时错误必须仍然满足 errors.Is(err, errOpenTimeout)（SSH 网关等调用方靠它分流）")
	}
	if got := openTimeoutBody(errOpenTimeout); got["code"] != "agent_timeout" || got["link"] != nil {
		t.Fatalf("拿不到现场时只给通用说明、不带 link: %v", got)
	}

	ping := 15 * time.Second
	if (linkState{Quiet: ping + 5*time.Second}).looksDead(ping) {
		t.Fatal("刚好等于「一个心跳间隔 + 5 秒余量」不算哑")
	}
	if !(linkState{Quiet: ping + 6*time.Second}).looksDead(ping) {
		t.Fatal("超过「一个心跳间隔 + 5 秒余量」没有任何数据，应判为哑")
	}
}
