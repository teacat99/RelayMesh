package terminal

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentrev"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 「升级级别」登记表（#301）：指纹只回答「代码变没变」，回答不了「这一变对这台主机有没有必要升」。
// 两边的指纹都登记在表里时，Hub 再按表看这段差异对这台主机的系统要不要升级：
//   - 一行要升级的都没有 → 不亮「可升级」，说明「代码有差异，已确认无需升级」；
//   - 有 → 照常提醒，并带上「升级后得到」；
//   - 任何一边没登记 → 回退到只比指纹 / 版本号，与引入登记表之前一样。

const (
	lv1 = "1111aaaa0001" // 基线：all
	lv2 = "2222bbbb0002" // none（只改注释）
	lv3 = "3333cccc0003" // 只有 Windows
	lv4 = "4444dddd0004" // all
	lvX = "9999ffff0009" // 没登记
)

const (
	noteBase = "基线"
	noteNone = "只改注释，无需升级"
	noteWin  = "Windows 的修复"
	noteAll  = "通用的新功能"
)

func levelHistory(t *testing.T) *agentrev.History {
	t.Helper()
	h := &agentrev.History{}
	for _, e := range []agentrev.Entry{
		{Rev: lv1, Bump: []string{agentrev.SystemAll}, Note: noteBase},
		{Rev: lv2, Bump: []string{agentrev.SystemNone}, Note: noteNone},
		{Rev: lv3, Bump: []string{agentrev.SystemWindows}, Note: noteWin},
		{Rev: lv4, Bump: []string{agentrev.SystemAll}, Note: noteAll},
	} {
		if err := h.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func TestJudgeUpgradeWithLevels(t *testing.T) {
	hist := levelHistory(t)
	const (
		latest = "v1.7.0"
		older  = "v1.6.0"
		newer  = "v1.8.0"
		sameDy = "v1.7.0-dev-20261016-aaaaaaa" // 与 v1.7.0-dev-20261016-bbbbbbb 无法比较先后
		hubDy  = "v1.7.0-dev-20261016-bbbbbbb"
	)
	cases := []struct {
		name                 string
		hist                 *agentrev.History
		goos                 string
		curVer, curRev       string
		latestVer, latestRev string
		avail                bool
		kind                 string
		confirmed            bool
		sameCode             bool
		notes                []string
	}{
		{"这段差异对这个系统一行要升级的都没有（只改注释）：已确认无需升级", hist, "windows", older, lv1, latest, lv2, false, "", true, false, []string{noteNone}},
		{"别的系统的改动（只有 Windows）：Linux 已确认无需升级", hist, "linux", older, lv2, latest, lv3, false, "", true, false, []string{noteWin}},
		{"别的系统的改动：macOS 也无需升级", hist, "darwin", older, lv2, latest, lv3, false, "", true, false, []string{noteWin}},
		{"同一段差异对 Windows 要升级：照常提醒并带上升级后得到什么", hist, "windows", older, lv2, latest, lv3, true, upgradeKindOlder, false, false, []string{noteWin}},
		{"跨好几行：Windows 得到两项，新的在前", hist, "windows", older, lv1, latest, lv4, true, upgradeKindOlder, false, false, []string{noteAll, noteWin}},
		{"跨好几行：Linux 只得到通用的那项（Windows 的修复和注释被跳过）", hist, "linux", older, lv1, latest, lv4, true, upgradeKindOlder, false, false, []string{noteAll}},
		{"不认识的系统：保守，只要不是 none 就算要升级", hist, "", older, lv1, latest, lv3, true, upgradeKindOlder, false, false, []string{noteWin}},
		{"不认识的系统：全是 none 才确认无需升级", hist, "", older, lv1, latest, lv2, false, "", true, false, []string{noteNone}},
		{"表说要升级、版本号也无法比较（同一天两次构建）：changed，带说明", hist, "windows", sameDy, lv2, hubDy, lv3, true, upgradeKindChanged, false, false, []string{noteWin}},
		{"表说要升级、但主机版本号更新：不拿较旧的版本号去「升级」（与没有登记表时一致）", hist, "windows", newer, lv2, latest, lv3, false, "", false, false, nil},
		{"主机在表里排在服务端自带的之后（服务端回退过）：不提醒，也不说「已确认」", hist, "windows", older, lv4, latest, lv1, false, "", false, false, nil},
		{"指纹一致：代码一致，不涉及登记表", hist, "windows", older, lv3, latest, lv3, false, "", false, true, nil},
		// —— 登记表没给出判断：回退到只比指纹 / 版本号 ——
		{"主机的指纹没登记：只比指纹，不带说明", hist, "windows", older, lvX, latest, lv3, true, upgradeKindOlder, false, false, nil},
		{"服务端自带的指纹没登记：只比指纹，不带说明", hist, "windows", older, lv1, latest, lvX, true, upgradeKindOlder, false, false, nil},
		{"没有登记表（nil）：与引入登记表之前一致", nil, "windows", older, lv1, latest, lv2, true, upgradeKindOlder, false, false, nil},
		{"主机没有指纹：回退到比版本号，登记表不参与", hist, "windows", older, "", latest, lv2, true, upgradeKindOlder, false, false, nil},
		{"服务端没有指纹：回退到比版本号，登记表不参与", hist, "windows", older, lv1, latest, "", true, upgradeKindOlder, false, false, nil},
	}
	for _, c := range cases {
		got := judgeUpgrade(c.hist, c.goos, c.curVer, c.curRev, c.latestVer, c.latestRev)
		want := upgradeVerdict{Available: c.avail, Kind: c.kind, SameCode: c.sameCode, ConfirmedByLevel: c.confirmed, Notes: c.notes}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s：得到 %+v，想要 %+v", c.name, got, want)
		}
	}
}

// 说明太多时只给最新的 maxUpgradeNotes 条，其余折成一句「另有 N 项更早的改动」。
func TestUpgradeNotesAreCapped(t *testing.T) {
	h := &agentrev.History{}
	if err := h.Append(agentrev.Entry{Rev: "a00000000000", Bump: []string{agentrev.SystemAll}, Note: "基线"}); err != nil {
		t.Fatal(err)
	}
	const extra = maxUpgradeNotes + 3
	for i := 0; i < extra; i++ {
		rev := fmt.Sprintf("b%011x", i)
		if err := h.Append(agentrev.Entry{Rev: rev, Bump: []string{agentrev.SystemAll}, Note: "第 " + string(rune('A'+i)) + " 项"}); err != nil {
			t.Fatal(err)
		}
	}
	last, _ := h.Last()
	got := judgeUpgrade(h, "linux", "v1.6.0", "a00000000000", "v1.7.0", last.Rev)
	if !got.Available || len(got.Notes) != maxUpgradeNotes+1 {
		t.Fatalf("应有 %d 条说明（含折叠的一句）: %+v", maxUpgradeNotes+1, got)
	}
	if got.Notes[0] != "第 "+string(rune('A'+extra-1))+" 项" {
		t.Errorf("新的在前: %q", got.Notes[0])
	}
	if want := "另有 3 项更早的改动"; got.Notes[maxUpgradeNotes] != want {
		t.Errorf("折叠的一句 = %q，想要 %q", got.Notes[maxUpgradeNotes], want)
	}
	if upgradeNotes(nil) != nil {
		t.Error("没有行就没有说明")
	}
}

func TestNotesSummary(t *testing.T) {
	notes := []string{"一", "二", "三", "四"}
	for _, c := range []struct {
		prefix string
		notes  []string
		max    int
		want   string
	}{
		{"，涉及：", notes, 3, "，涉及：一；二；三等 4 项"},
		{"，涉及：", notes[:2], 3, "，涉及：一；二"},
		{"", notes[:1], 1, "一"},
		{"，涉及：", nil, 3, ""},
		{"，涉及：", notes, 0, ""},
	} {
		if got := notesSummary(c.prefix, c.notes, c.max); got != c.want {
			t.Errorf("notesSummary(%q, %v, %d) = %q，想要 %q", c.prefix, c.notes, c.max, got, c.want)
		}
	}
}

func TestAgentGOOS(t *testing.T) {
	for _, c := range []struct {
		m    termproto.Meta
		want string
	}{
		{termproto.Meta{Plat: "windows-amd64", OS: "windows"}, "windows"},
		{termproto.Meta{Plat: "linux-arm64", OS: "OpenWrt 23.05.2"}, "linux"},
		{termproto.Meta{Plat: "darwin-arm64"}, "darwin"},
		{termproto.Meta{OS: "Ubuntu 24.04.2 LTS"}, "linux"},               // 旧 Agent 只报描述
		{termproto.Meta{Plat: "plan9-amd64", OS: "macOS 14.5"}, "darwin"}, // 平台名不认识就看描述
		{termproto.Meta{Plat: "freebsd-amd64", OS: "FreeBSD 14.0"}, ""},
		{termproto.Meta{}, ""},
	} {
		if got := agentGOOS(c.m); got != c.want {
			t.Errorf("agentGOOS(%+v) = %q，想要 %q", c.m, got, c.want)
		}
	}
}

// 主机视图：同一批服务端自带的 Agent，对不同系统的主机给出不同的判断。
func TestHostViewJudgesByLevel(t *testing.T) {
	dir, _, _ := newDistDir(t)
	writeDistVersion(t, dir, "v1.7.0")
	writeDistRev(t, dir, lv3) // 服务端自带的这一批是第 3 行：只有 Windows 要升级
	e := newTestEnv(t, withAgentDist(dir))
	e.hub.revs = levelHistory(t)

	enroll := func(host, osName, plat, ver, rev string) string {
		m := testMeta(host)
		m.OS, m.Plat, m.Ver, m.Rev = osName, plat, ver, rev
		return e.enrollAgent(m, host).code
	}

	// Linux 主机停在第 2 行：第 3 行只改了 Windows，已确认无需升级——这正是 #301 要消除的误亮。
	linux := hostViewOf(t, e, enroll("linux-box", "Ubuntu 24.04.2 LTS", "linux-amd64", "v1.6.0", lv2))
	if _, has := linux["upgrade_available"]; has || linux["up_to_date_by_level"] != true {
		t.Fatalf("Linux 主机应已确认无需升级: %v", linux)
	}
	if !reflect.DeepEqual(linux["upgrade_notes"], []any{noteWin}) {
		t.Fatalf("应带出已确认无需升级的那一行的说明: %v", linux["upgrade_notes"])
	}
	if _, has := linux["up_to_date_by_rev"]; has {
		t.Fatalf("指纹不同，不该说「代码一致」: %v", linux)
	}

	// Windows 主机停在同一行：同一段差异对它要升级。
	win := hostViewOf(t, e, enroll("win-box", "windows", "windows-amd64", "v1.6.0", lv2))
	if win["upgrade_available"] != true || win["upgrade_kind"] != "older" {
		t.Fatalf("Windows 主机应提醒升级: %v", win)
	}
	if !reflect.DeepEqual(win["upgrade_notes"], []any{noteWin}) {
		t.Fatalf("应带出升级后得到的说明: %v", win["upgrade_notes"])
	}
	if _, has := win["up_to_date_by_level"]; has {
		t.Fatalf("有可升级的更新时不该同时说「已确认无需升级」: %v", win)
	}

	// 指纹一致：照旧是「代码一致」，与登记表无关。
	same := hostViewOf(t, e, enroll("same-box", "windows", "windows-amd64", "v1.6.0", lv3))
	if same["up_to_date_by_rev"] != true || same["up_to_date_by_level"] != nil || same["upgrade_notes"] != nil {
		t.Fatalf("指纹一致应是「代码一致」: %v", same)
	}

	// 主机的指纹没登记（太老的 Agent / 开发构建）：回退到旧判断，不带说明。
	odd := hostViewOf(t, e, enroll("odd-box", "windows", "windows-amd64", "v1.6.0", lvX))
	if odd["upgrade_available"] != true || odd["upgrade_notes"] != nil || odd["up_to_date_by_level"] != nil {
		t.Fatalf("没登记的指纹应回退到旧判断: %v", odd)
	}

	// 没有指纹的旧 Agent：回退到比版本号。
	legacy := hostViewOf(t, e, enroll("legacy-box", "windows", "windows-amd64", "v1.6.0", ""))
	if legacy["upgrade_available"] != true || legacy["upgrade_kind"] != "older" || legacy["upgrade_notes"] != nil {
		t.Fatalf("没有指纹应回退到比版本号: %v", legacy)
	}

	// 离线之后判断照旧（系统改用主机记录里的描述）。
	om := testMeta("offline-box")
	om.OS, om.Plat, om.Ver, om.Rev = "Debian GNU/Linux 12 (bookworm)", "linux-amd64", "v1.6.0", lv2
	off := e.enrollAgent(om, "offline-box")
	off.close()
	eventually(t, 3*time.Second, "主机离线", func() bool { return e.hub.onlineAgent(off.code) == nil })
	v := hostViewOf(t, e, off.code)
	if v["online"] != false || v["up_to_date_by_level"] != true {
		t.Fatalf("离线的 Linux 主机也应已确认无需升级: %v", v)
	}
}

// Web 一键升级：已确认无需升级的主机不提供（说清楚原因，不发请求）；对它要升级的主机照常发请求。
func TestWebUpgradeJudgesByLevel(t *testing.T) {
	f := newWebUpgradeFixture(t, func(m *termproto.Meta) { m.Rev = lv2 })
	f.env.hub.revs = levelHistory(t)
	writeDistRev(t, f.env.hub.dist.Dir(), lv3)

	res := f.post(nil)
	if res.Status != http.StatusConflict || res.str("code") != "up_to_date" {
		t.Fatalf("已确认无需升级应以 up_to_date 拒绝: %d %s", res.Status, res.Raw)
	}
	msg := res.str("error")
	for _, want := range []string{"已确认这些差异对这台主机无需升级", noteWin, "升级窗口"} {
		if !strings.Contains(msg, want) {
			t.Errorf("提示里缺 %q: %s", want, msg)
		}
	}
	f.noRequestSent(t)

	// 服务端自带的 Agent 换成第 4 行（所有系统都要升级）：同一台 Linux 主机现在确实该升级，请求照常发出。
	g := newWebUpgradeFixture(t, func(m *termproto.Meta) { m.Rev = lv2 })
	g.env.hub.revs = levelHistory(t)
	writeDistRev(t, g.env.hub.dist.Dir(), lv4)
	g.request(t)
}

// 静默自动升级的检查与批准用同一个判断：已确认无需升级就是「已是最新」，而不是有新版本。
func TestAutoUpgradeJudgesByLevel(t *testing.T) {
	f := newAutoUpgradeFixture(t, func(m *termproto.Meta) { m.Rev = lv2 })
	f.env.hub.revs = levelHistory(t)
	writeDistRev(t, f.env.hub.dist.Dir(), lv3)
	f.setSwitch(t, true)
	if got := f.check(t); got.Status != termproto.AutoOfferUpToDate {
		t.Fatalf("Linux 主机已确认无需升级，应回答已是最新: %+v", got)
	}

	w := newAutoUpgradeFixture(t, func(m *termproto.Meta) { m.Rev, m.OS, m.Plat = lv2, "windows", "windows-amd64" })
	w.env.hub.revs = levelHistory(t)
	writeDistRev(t, w.env.hub.dist.Dir(), lv3)
	w.setSwitch(t, true)
	if got := w.check(t); got.Status != termproto.AutoOfferAvailable {
		t.Fatalf("Windows 主机对这一批要升级: %+v", got)
	}
}
