package terminal

import (
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 「最后在线」（#357）：库里的 last_seen_at 是「Hub 最后一次确认这台主机的 Agent 还连着」，不是「最后一次握手」。
// 以前只在握手 / 启用时写，连了很久才掉线的主机在 Web 上会被写成「最后在线 3 周前」。

func hostSeenAt(t *testing.T, e *testEnv, code string) time.Time {
	t.Helper()
	rec, err := e.store.GetTerminalHost(t.Context(), code)
	if err != nil || rec == nil || rec.LastSeenAt == nil {
		t.Fatalf("主机应有最后在线时间: %+v %v", rec, err)
	}
	return *rec.LastSeenAt
}

// 持久主机掉线时，最后在线写成掉线的时刻，而不是很久以前的那次启用 / 握手。
func TestDisconnectStampsLastSeen(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(testMeta("seen-box"), "")
	enrolled := hostSeenAt(t, e, a.code)

	e.clock.Advance(3 * time.Hour)
	wentOff := e.clock.Now()
	a.close()
	eventually(t, 3*time.Second, "掉线后最后在线推进到掉线的时刻", func() bool {
		rec, _ := e.store.GetTerminalHost(t.Context(), a.code)
		return rec != nil && rec.LastSeenAt != nil && rec.LastSeenAt.Sub(wentOff) > -time.Second
	})
	if got := hostSeenAt(t, e, a.code); got.Sub(enrolled) < 3*time.Hour-time.Second {
		t.Fatalf("最后在线应比启用时刻晚约 3 小时（掉线时刻）：启用 %v，现在 %v", enrolled, got)
	}
	if v := hostViewOf(t, e, a.code); v["online"] != false || v["last_seen_at"] == nil {
		t.Fatalf("离线主机的视图应带最后在线时间: %v", v)
	}
}

// 在线期间按间隔刷新（兜住 Hub 异常退出来不及走掉线收尾的情形）：没到间隔不写库，到了才写，刚写过又不再写。
func TestOnlineAgentRefreshesLastSeenOnSchedule(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	a := e.enrollAgent(testMeta("seen-beat"), "")
	ac := e.hub.onlineAgent(a.code)
	if ac == nil {
		t.Fatal("启用后应在线")
	}
	base := hostSeenAt(t, e, a.code)

	e.clock.Advance(seenRefreshEvery - time.Minute)
	ac.stampSeen(false)
	if got := hostSeenAt(t, e, a.code); !got.Equal(base) {
		t.Fatalf("没到间隔不应写库：%v → %v", base, got)
	}

	e.clock.Advance(2 * time.Minute) // 距上一次写入已超过一个间隔
	due := e.clock.Now()
	ac.stampSeen(false)
	first := hostSeenAt(t, e, a.code)
	if d := first.Sub(due); d < -time.Second || d > time.Second {
		t.Fatalf("到了间隔应写成此刻 %v，得到 %v", due, first)
	}

	e.clock.Advance(time.Minute)
	ac.stampSeen(false)
	if got := hostSeenAt(t, e, a.code); !got.Equal(first) {
		t.Fatalf("刚写过不应再写：%v → %v", first, got)
	}

	// 强制（连接结束）不受间隔限制。
	e.clock.Advance(time.Minute)
	forced := e.clock.Now()
	ac.stampSeen(true)
	if got := hostSeenAt(t, e, a.code); got.Sub(forced) < -time.Second {
		t.Fatalf("强制写入应推进到此刻 %v，得到 %v", forced, got)
	}
}

// 心跳驱动：对端应了心跳、且距上次写入已超过一个间隔，Hub 就把最后在线刷新进库——这是掉线收尾之外的另一条路，
// 兜住 Hub 被杀 / 断电来不及收尾的情形。心跳间隔压到几十毫秒，时钟用假时钟推进。
func TestPingLoopRefreshesLastSeen(t *testing.T) {
	e := newTestEnv(t, withFakeClock(), withPingInterval(40*time.Millisecond))
	a := e.enrollAgent(testMeta("seen-ping"), "")
	base := hostSeenAt(t, e, a.code)

	e.clock.Advance(seenRefreshEvery + time.Minute)
	want := e.clock.Now()
	eventually(t, 3*time.Second, "心跳把最后在线推进到此刻", func() bool {
		return hostSeenAt(t, e, a.code).Sub(want) > -time.Second
	})
	if got := hostSeenAt(t, e, a.code); got.Sub(base) < seenRefreshEvery {
		t.Fatalf("最后在线应推进了一个间隔以上：%v → %v", base, got)
	}
}

// 手机主机（env=android）的 Hub 侧心跳间隔是全局间隔的两倍，其余平台不变（#433）：手机常驻时 Hub 的心跳是稳态里唯一的
// 网络唤醒源。发心跳的循环与「连接是不是已经哑了」的判断共用 pingEvery，所以这里守住取值本身。
func TestPingEveryPerHost(t *testing.T) {
	h := &Hub{opts: Options{PingInterval: 15 * time.Second}}
	for _, c := range []struct {
		name string
		env  string
		want time.Duration
	}{
		{"桌面 / 服务器（没有声明运行环境）", "", 15 * time.Second},
		{"手机（env=android）", termproto.EnvAndroid, 30 * time.Second},
		{"将来的其它运行环境按全局间隔", "somewhere-else", 15 * time.Second},
	} {
		a := &agentConn{hub: h, meta: termproto.Meta{Env: c.env}}
		if got := a.pingEvery(); got != c.want {
			t.Errorf("%s：心跳间隔应为 %v，得到 %v", c.name, c.want, got)
		}
	}
}

// 真连接上数心跳：同一个 Hub 里，手机主机收到的心跳明显少于桌面主机（约一半），桌面主机的节奏不受影响。
// 两个连接共用同一个调度器与同一个时间窗口，比例对机器忙闲不敏感；只比窗口内的增量，不比总数（两台启用的先后不同）。
func TestAndroidHostIsPingedLessOftenThanDesktop(t *testing.T) {
	e := newTestEnv(t, withPingInterval(30*time.Millisecond))
	desktop := e.enrollAgent(testMeta("ping-desktop"), "")
	phoneMeta := testMeta("ping-phone")
	phoneMeta.Env = termproto.EnvAndroid
	phone := e.enrollAgent(phoneMeta, "")

	d0, p0 := desktop.pings.Load(), phone.pings.Load()
	const want = 24
	eventually(t, 10*time.Second, "桌面主机收到足够多的心跳", func() bool { return desktop.pings.Load()-d0 >= want })
	d, p := desktop.pings.Load()-d0, phone.pings.Load()-p0

	if p < 3 {
		t.Fatalf("手机主机在这段时间里应该也收到心跳（桌面 %d 次），得到 %d 次", d, p)
	}
	// 期望比例 1:2；若手机也按桌面的间隔发，比例会是 1:1。留足余量，只拦「没有区别」。
	if p*4 > d*3 {
		t.Fatalf("手机主机的心跳应明显少于桌面主机：桌面 %d 次，手机 %d 次", d, p)
	}
}

// 从没被启用的待启用 Agent 断开：没有库记录，也不会因此冒出一条记录。
func TestPendingAgentDisconnectCreatesNoHostRecord(t *testing.T) {
	e := newTestEnv(t)
	hdr := e.admin()
	e.openDiscovery(hdr)
	_, priv := newFakeIdentity(t)
	m := testMeta("never-enabled")
	a, _, err := e.dialAgent(priv, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.handshake(m); err != nil {
		t.Fatal(err)
	}
	a.start()
	eventually(t, 2*time.Second, "待启用", func() bool { return len(e.hub.pending.snapshot()) == 1 })

	a.close()
	eventually(t, 2*time.Second, "条目标记为离线", func() bool {
		s := e.hub.pending.snapshot()
		return len(s) == 1 && !s[0].OfflineAt.IsZero()
	})
	if rec, _ := e.store.GetTerminalHost(t.Context(), a.code); rec != nil {
		t.Fatalf("没被启用的主机不应有库记录: %+v", rec)
	}
}

// 已启用的主机重新连上（直接按已启用上线，走握手刷新的那条路），之后掉线：同样写成掉线的时刻。
// 上一个用例走的是「先待启用、后启用」的路径（enrollAgent）——DroidDeck 现场就是那条：启用时库记录里的最后在线 = 启用时刻，此后没有再握手。
func TestReconnectedHostDisconnectStampsLastSeen(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	m := testMeta("seen-reconnect")
	a := e.enrollAgent(m, "")
	a.close()
	eventually(t, 3*time.Second, "第一次连接结束", func() bool { return e.hub.onlineAgent(a.code) == nil })

	e.clock.Advance(30 * time.Minute)
	b := e.connectEnabled(a.priv, m)
	eventually(t, 3*time.Second, "重新上线", func() bool { return e.hub.onlineAgent(b.code) != nil })
	handshakeAt := hostSeenAt(t, e, b.code)

	e.clock.Advance(90 * time.Minute)
	gone := e.clock.Now()
	b.close()
	eventually(t, 3*time.Second, "离线", func() bool { return e.hub.onlineAgent(b.code) == nil })
	eventually(t, 3*time.Second, "最后在线是掉线时刻而不是握手时刻", func() bool {
		return hostSeenAt(t, e, b.code).Sub(gone) > -time.Second
	})
	if got := hostSeenAt(t, e, b.code); !got.After(handshakeAt.Add(time.Hour)) {
		t.Fatalf("最后在线仍停在握手时刻：握手 %v，现在 %v", handshakeAt, got)
	}
}
