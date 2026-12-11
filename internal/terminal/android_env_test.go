package terminal

import (
	"net/http"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Android 原生 Agent（#355）：握手里的运行环境（env）与权限提供者（prov）。
//   - 待启用列表、主机视图都带出它们，管理员核对机器码时多一条线索；
//   - 落库：离线主机照样知道自己是 Android，重新上线时跟着这次握手刷新（同一个身份换了环境就该清掉）；
//   - Android App 里的 Agent 由 App 自己更新：Hub 不判断「可升级」、不开升级窗口、不接受 Web 一键升级。

func androidTestMeta(host string) termproto.Meta {
	m := testMeta(host)
	m.OS, m.Arch, m.Plat = "Android 14 (API 34)", "arm64", "android-arm64"
	m.Env, m.Prov = termproto.EnvAndroid, termproto.ProvNative
	m.Ver, m.Rev = "v1.6.0", revB
	return m
}

func TestAndroidEnvShowsInPendingAndHostViews(t *testing.T) {
	e := newTestEnv(t)
	m := androidTestMeta("pixel-8")

	// 待启用：发现列表里的条目已经带着 env / prov。
	_, priv := newFakeIdentity(t)
	hdr := e.admin()
	e.openDiscovery(hdr)
	a, _, err := e.dialAgent(priv, m, nil)
	if err != nil {
		t.Fatalf("拨号失败: %v", err)
	}
	if err := a.handshake(m); err != nil {
		t.Fatalf("握手失败: %v", err)
	}
	a.start()
	t.Cleanup(a.close)
	eventually(t, 3*time.Second, "待启用条目带着 env / prov", func() bool {
		res := e.call("GET", "/api/v1/terminal/hosts", nil, "Authorization", humanAuth(testUser))
		pend, _ := res.Body["pending"].([]any)
		for _, p := range pend {
			if v, ok := p.(map[string]any); ok && v["machine_code"] == a.code {
				return v["env"] == termproto.EnvAndroid && v["prov"] == termproto.ProvNative
			}
		}
		return false
	})

	// 启用之后：主机视图带着，并且已经落库（不只是在线连接里的内存状态）。
	if res := e.call("POST", "/api/v1/terminal/hosts/"+a.code+"/enable", map[string]any{"remark": "手机"}, hdr...); res.Status != http.StatusOK {
		t.Fatalf("启用失败: %d %s", res.Status, res.Raw)
	}
	eventually(t, 3*time.Second, "Hub 登记为在线", func() bool { return e.hub.onlineAgent(a.code) != nil })
	v := hostViewOf(t, e, a.code)
	if v["env"] != termproto.EnvAndroid || v["prov"] != termproto.ProvNative {
		t.Fatalf("主机视图应带着 env / prov: %v", v)
	}
	rec, err := e.store.GetTerminalHost(t.Context(), a.code)
	if err != nil || rec == nil {
		t.Fatalf("读取主机记录失败: %v %v", rec, err)
	}
	if rec.Env != termproto.EnvAndroid || rec.Prov != termproto.ProvNative {
		t.Fatalf("env / prov 应落库: %+v", rec)
	}
}

func TestAndroidEnvForPlainHostsStaysEmpty(t *testing.T) {
	e := newTestEnv(t)
	v := hostViewOf(t, e, e.enrollAgent(testMeta("plain-box"), "").code)
	if _, has := v["env"]; has {
		t.Fatalf("普通主机不应有 env: %v", v)
	}
	if _, has := v["prov"]; has {
		t.Fatalf("普通主机不应有 prov: %v", v)
	}
}

// 自报的 env / prov 在握手时被净化：不认识的环境丢弃，不认识的提供者丢弃，非 Android 环境不带提供者。
func TestAndroidEnvIsSanitizedAtHandshake(t *testing.T) {
	e := newTestEnv(t)
	cases := []struct {
		name         string
		env, prov    string
		wantEnv      string
		wantProvider string
	}{
		{"未知环境", "windows-phone", termproto.ProvNative, "", ""},
		{"Android 的未知提供者", termproto.EnvAndroid, "root-me-please", termproto.EnvAndroid, ""},
		{"没有环境却带了提供者", "", termproto.ProvSU, "", ""},
		{"shizuku 提供者", termproto.EnvAndroid, termproto.ProvShizuku, termproto.EnvAndroid, termproto.ProvShizuku},
	}
	for i, c := range cases {
		m := testMeta("sanitize-" + string(rune('a'+i)))
		m.Env, m.Prov = c.env, c.prov
		v := hostViewOf(t, e, e.enrollAgent(m, c.name).code)
		got := func(k string) string { s, _ := v[k].(string); return s }
		if got("env") != c.wantEnv || got("prov") != c.wantProvider {
			t.Errorf("%s：得到 env=%q prov=%q，想要 env=%q prov=%q", c.name, got("env"), got("prov"), c.wantEnv, c.wantProvider)
		}
	}
}

// 离线主机照样知道自己是 Android；同一个身份之后以普通进程上线（例如 Termux 里跑了 Linux 版），落库的环境跟着刷新。
func TestAndroidEnvPersistsForOfflineHostsAndRefreshesOnReconnect(t *testing.T) {
	e := newTestEnv(t)
	m := androidTestMeta("persist-phone")
	a := e.enrollAgent(m, "")

	a.close()
	eventually(t, 3*time.Second, "主机离线", func() bool { return e.hub.onlineAgent(a.code) == nil })
	off := hostViewOf(t, e, a.code)
	if off["online"] != false || off["env"] != termproto.EnvAndroid || off["prov"] != termproto.ProvNative {
		t.Fatalf("离线主机应带着落库的 env / prov: %v", off)
	}

	plain := testMeta("persist-phone")
	b := e.connectEnabled(a.priv, plain)
	// 握手完成只说明客户端读到了 welcome：Hub 写出 welcome 之后才把握手里的 env / prov 落库、再登记在线（bringOnline）。
	// 不等「在线」就关连接，紧接着的「已离线」检查会在 Hub 还没登记时就成立，读到的是落库之前的旧环境
	// （整套回归里与别的包并行时失败过一次）。登记在线发生在落库之后，所以等到在线再关，读到的就一定是新值
	eventually(t, 3*time.Second, "主机以普通进程再次上线", func() bool { return e.hub.onlineAgent(a.code) != nil })
	b.close()
	eventually(t, 3*time.Second, "主机再次离线", func() bool { return e.hub.onlineAgent(a.code) == nil })
	back := hostViewOf(t, e, a.code)
	if _, has := back["env"]; has {
		t.Fatalf("换成普通进程上线后应清掉 env: %v", back)
	}
	if _, has := back["prov"]; has {
		t.Fatalf("换成普通进程上线后应清掉 prov: %v", back)
	}

	// 反过来：库里没有 env 的主机（例如登记在 Hub 加上这两列之前的身份）带着 Android 环境上线，握手把它写进库。
	c := e.connectEnabled(a.priv, m)
	eventually(t, 3*time.Second, "主机带着 Android 环境第三次上线", func() bool { return e.hub.onlineAgent(a.code) != nil })
	c.close()
	eventually(t, 3*time.Second, "主机第三次离线", func() bool { return e.hub.onlineAgent(a.code) == nil })
	again := hostViewOf(t, e, a.code)
	if again["env"] != termproto.EnvAndroid || again["prov"] != termproto.ProvNative {
		t.Fatalf("握手应把 env / prov 写进库: %v", again)
	}
}

// Android 主机：Hub 自带的 Agent 版本再新、指纹再不同，也不提示「可升级」，不开升级窗口，也不接受一键升级。
func TestAndroidHostIsNeverOfferedAnUpgrade(t *testing.T) {
	f := newWebUpgradeFixture(t, func(m *termproto.Meta) {
		a := androidTestMeta("web-upgrade-phone")
		*m = a
		m.WebUpgrade = termproto.WebUpgradeOn // 就算它（不该地）声明了一键升级能力，Hub 也不接受
	})
	e, a := f.env, f.agent
	writeDistRev(t, f.env.hub.dist.Dir(), revA) // 与主机的指纹（revB）不同

	v := hostViewOf(t, e, a.code)
	for _, k := range []string{"upgrade_available", "upgrade_kind", "latest_agent_version", "latest_agent_rev", "up_to_date_by_rev", "up_to_date_by_level", "upgrade_notes", "upgrade_window", "upgrade_job"} {
		if val, has := v[k]; has {
			t.Errorf("Android 主机的视图不应带 %s: %v", k, val)
		}
	}
	if v["env"] != termproto.EnvAndroid {
		t.Fatalf("视图应带着 env，界面靠它换提示: %v", v)
	}

	res := e.call("POST", "/api/v1/terminal/hosts/"+a.code+"/upgrade-window", nil, e.admin()...)
	if res.Status != http.StatusConflict || res.str("code") != "android_app" {
		t.Fatalf("Android 主机开升级窗口应以 android_app 拒绝: %d %s", res.Status, res.Raw)
	}
	res = f.post(nil)
	if res.Status != http.StatusConflict || res.str("code") != "android_app" {
		t.Fatalf("Android 主机一键升级应以 android_app 拒绝: %d %s", res.Status, res.Raw)
	}
	f.noRequestSent(t)
}
