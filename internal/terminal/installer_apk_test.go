package terminal

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/installer"
)

// Hub 自带的 Android 安装包（#414 / #415 一期）：
//   - /status 的 install.android 列出可下载的 APK（名字、大小、SHA-256、架构），界面据此给出下载地址与校验和；
//   - GET /i/:ticket/relaymesh-agent-android-{universal,arm64}.apk 与 Agent 二进制共用同一套票据、统一 404、限速与传输名额，
//     但只认发现窗口的票据（Android 的 Agent 随 App 更新，没有升级窗口）。

// newAndroidDistDir 造一个分发目录：一个 Agent 二进制、两个 APK（内容各不相同、够大到能测 Range），外加不该被分发的杂物。
func newAndroidDistDir(t *testing.T) (dir string, universal, arm64 []byte) {
	t.Helper()
	dir, _, _ = newDistDir(t)
	universal = bytes.Repeat([]byte("PK-universal-apk-"), 4096) // 约 68 KiB
	arm64 = bytes.Repeat([]byte("PK-arm64-apk-"), 2048)
	must := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must(installer.AndroidUniversalAPK, universal)
	must(installer.AndroidArm64APK, arm64)
	must(installer.AndroidUniversalAPK+".sig", []byte("sig"))
	must("app-debug.apk", []byte("not-served"))
	must("relaymesh-agent-android-x86_64.apk", []byte("not-served"))
	return dir, universal, arm64
}

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// androidStatus 取 /status 里的 install.android（没有这个字段返回 nil）。
func androidStatus(t *testing.T, inst map[string]any) []map[string]any {
	t.Helper()
	raw, ok := inst["android"]
	if !ok {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("install.android 应是数组: %v", raw)
	}
	out := make([]map[string]any, 0, len(list))
	for _, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			t.Fatalf("install.android 的元素应是对象: %v", it)
		}
		out = append(out, m)
	}
	return out
}

func TestInstallStatusListsAndroidApks(t *testing.T) {
	dir, universal, arm64 := newAndroidDistDir(t)
	e := newTestEnv(t, withAgentDist(dir))

	// 窗口关闭：APK 照样列出（界面要写「Hub 上有这个包」），只是没有票据、也就没有下载地址。
	inst := e.installStatus()
	if _, has := inst["ticket"]; has {
		t.Fatal("窗口关闭时不应有票据")
	}
	list := androidStatus(t, inst)
	if len(list) != 2 {
		t.Fatalf("应列出两个 APK（杂物与别的架构不算）: %v", inst["android"])
	}
	want := []struct {
		name string
		body []byte
		abis []string
	}{
		{installer.AndroidArm64APK, arm64, []string{"arm64-v8a"}},
		{installer.AndroidUniversalAPK, universal, []string{"arm64-v8a", "x86_64"}},
	}
	for i, w := range want {
		got := list[i]
		if got["name"] != w.name {
			t.Errorf("第 %d 个应是 %s（按名字排序），实际 %v", i, w.name, got["name"])
		}
		if size, _ := got["size"].(float64); int(size) != len(w.body) {
			t.Errorf("%s 的大小 = %v，想要 %d", w.name, got["size"], len(w.body))
		}
		if got["sha256"] != hexSHA256(w.body) {
			t.Errorf("%s 的 sha256 = %v，想要 %s", w.name, got["sha256"], hexSHA256(w.body))
		}
		abis, _ := got["abis"].([]any)
		if len(abis) != len(w.abis) {
			t.Errorf("%s 的架构 = %v，想要 %v", w.name, abis, w.abis)
			continue
		}
		for j, a := range w.abis {
			if abis[j] != a {
				t.Errorf("%s 的架构 = %v，想要 %v", w.name, abis, w.abis)
			}
		}
	}
	// 不该多出别的字段：路径、修改时间之类不外露。
	for k := range list[0] {
		if k != "name" && k != "size" && k != "sha256" && k != "abis" {
			t.Errorf("install.android 不该外露字段 %q", k)
		}
	}

	// 窗口开启：有票据，APK 列表不变，Agent 的 available 与 platforms 照旧。
	e.openDiscovery(e.admin())
	inst = e.installStatus()
	if inst["available"] != true {
		t.Fatalf("有 Agent 二进制时 available 应为 true: %v", inst)
	}
	if ticket, _ := inst["ticket"].(string); !ticketPattern.MatchString(ticket) {
		t.Fatalf("窗口开启后应有票据: %v", inst["ticket"])
	}
	if got := androidStatus(t, inst); len(got) != 2 {
		t.Fatalf("窗口开启后 APK 列表不变: %v", inst["android"])
	}
	if plats, _ := inst["platforms"].([]any); len(plats) != 2 {
		t.Errorf("platforms 应只含 Agent 的两个平台（APK 不算平台）: %v", inst["platforms"])
	}
}

// 没有 APK 时 /status 不带 android 字段（界面据此回退到 GitHub）；只放了 APK、没有 Agent 二进制的目录，
// available 仍是 false，但 APK 与票据都在——Hub 的 APK 下载不依赖 Agent 二进制。
func TestInstallStatusAndroidIsIndependentOfAgentBinaries(t *testing.T) {
	// 公钥指纹要真的设上，「有 Agent 时给、只有 APK 时不给」才分得出来（没设时两边都是空的）。
	spki := "sha256//" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	dir, _, _ := newDistDir(t) // 只有 Agent
	e := newTestEnv(t, withAgentDist(dir))
	e.hub.SetTLSSPKI(spki)
	e.openDiscovery(e.admin())
	inst := e.installStatus()
	if _, has := inst["android"]; has {
		t.Fatalf("没有 APK 时不应返回 android: %v", inst["android"])
	}
	if inst["available"] != true {
		t.Fatalf("available 不受影响: %v", inst)
	}
	if inst["spki_pin"] != spki {
		t.Fatalf("有 Agent 二进制时应返回公钥指纹: %v", inst["spki_pin"])
	}

	apkOnly := t.TempDir()
	if err := os.WriteFile(filepath.Join(apkOnly, installer.AndroidArm64APK), []byte("apk-only"), 0o644); err != nil {
		t.Fatal(err)
	}
	e = newTestEnv(t, withAgentDist(apkOnly))
	e.hub.SetTLSSPKI(spki)
	e.openDiscovery(e.admin())
	inst = e.installStatus()
	if inst["available"] != false {
		t.Fatalf("只有 APK 时 available 应为 false（没有 Agent 二进制）: %v", inst)
	}
	if got := androidStatus(t, inst); len(got) != 1 || got[0]["name"] != installer.AndroidArm64APK {
		t.Fatalf("只有 APK 的目录也应列出它: %v", inst["android"])
	}
	ticket, _ := inst["ticket"].(string)
	if !ticketPattern.MatchString(ticket) {
		t.Fatalf("有 APK 可下载时窗口开启应发票据: %v", inst["ticket"])
	}
	if _, has := inst["spki_pin"]; has {
		t.Error("公钥指纹只服务于 Agent 的安装脚本，只有 APK 时不返回")
	}
	if _, has := inst["platforms"]; has {
		t.Errorf("只有 APK 时不该有平台列表: %v", inst["platforms"])
	}
	// 目录里什么都没有：不发票据，也没有 android。
	e = newTestEnv(t, withAgentDist(t.TempDir()))
	e.openDiscovery(e.admin())
	inst = e.installStatus()
	if _, has := inst["ticket"]; has {
		t.Error("没有任何可分发的东西时不应发票据")
	}
	if _, has := inst["android"]; has {
		t.Error("没有任何可分发的东西时不应有 android")
	}
}

func TestInstallServesAndroidApk(t *testing.T) {
	dir, universal, arm64 := newAndroidDistDir(t)
	e := newTestEnv(t, withAgentDist(dir))
	ticket := e.openWindow()
	base := "/i/" + ticket + "/"

	st, hdr, body := e.callRaw("GET", base+installer.AndroidUniversalAPK)
	if st != http.StatusOK || !bytes.Equal(body, universal) {
		t.Fatalf("通用包字节不一致: %d len=%d", st, len(body))
	}
	if got := hdr.Get("Content-Type"); got != "application/vnd.android.package-archive" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := hdr.Get("Content-Disposition"); got != `attachment; filename="`+installer.AndroidUniversalAPK+`"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	if hdr.Get("Cache-Control") != "no-store" || hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("响应头不对: %v", hdr)
	}
	if hdr.Get("Accept-Ranges") != "bytes" {
		t.Error("应声明支持 Range（手机下载管理器断点续传）")
	}
	// 下载下来的内容与 /status 里给界面核对的 SHA-256 一致。
	if got := hexSHA256(body); got != androidStatus(t, e.installStatus())[1]["sha256"] {
		t.Errorf("下载内容的 SHA-256 与 /status 不一致: %s", got)
	}

	st, _, body = e.callRaw("GET", base+installer.AndroidArm64APK)
	if st != http.StatusOK || !bytes.Equal(body, arm64) {
		t.Fatalf("arm64 包字节不一致: %d len=%d", st, len(body))
	}
	st, hdr, body = e.callRaw("GET", base+installer.AndroidUniversalAPK, "Range", "bytes=10-19")
	if st != http.StatusPartialContent || !bytes.Equal(body, universal[10:20]) || !strings.HasPrefix(hdr.Get("Content-Range"), "bytes 10-19/") {
		t.Fatalf("Range 应返回 206 与对应字节: %d %q %v", st, body, hdr)
	}
	st, hdr, body = e.callRaw("HEAD", base+installer.AndroidArm64APK)
	if st != http.StatusOK || len(body) != 0 || hdr.Get("Content-Length") != strconv.Itoa(len(arm64)) {
		t.Fatalf("HEAD: %d len=%d CL=%s", st, len(body), hdr.Get("Content-Length"))
	}
	// Agent 二进制的类型不受影响。
	if _, hdr, _ = e.callRaw("GET", base+"relaymesh-agent-linux-amd64"); hdr.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("Agent 二进制应仍是字节流，实际 %q", hdr.Get("Content-Type"))
	}
}

// APK 与 Agent 共用的下载路径不能因为多了 APK 而变样：Agent 的校验文件不含 APK；
// 没放对应文件、名字不在白名单、带签名 / 备份后缀、路径穿越，都是与别的失败完全相同的 404。
func TestInstallAndroidApkFailuresLookLikeEveryOtherFailure(t *testing.T) {
	dir, _, _ := newAndroidDistDir(t)
	e := newTestEnv(t, withAgentDist(dir))
	good := e.openWindow()
	base := "/i/" + good + "/"

	_, _, sums := e.callRaw("GET", base+"checksums.txt")
	if strings.Contains(string(sums), "android") || strings.Contains(string(sums), ".apk") {
		t.Fatalf("Agent 的校验文件里不该有 APK：\n%s", sums)
	}

	// 基准：一个普通的失败（错误票据）的响应体。
	_, _, wantRaw := e.callRaw("GET", "/i/"+strings.Repeat("0", 32)+"/install.sh")
	wantBody := string(wantRaw)
	probes := []string{
		"/i/" + strings.Repeat("0", 32) + "/" + installer.AndroidUniversalAPK, // 错误票据
		"/i/" + strings.ToUpper(good) + "/" + installer.AndroidUniversalAPK,   // 票据大小写不同
		base + installer.AndroidUniversalAPK + ".sig",                         // 签名文件
		base + "app-debug.apk",                           // 目录里的别的 APK
		base + "relaymesh-agent-android-x86_64.apk",      // 不在白名单的变体
		base + "relaymesh-agent-android-armeabi-v7a.apk", // 32 位 ARM 不提供
		base + "relaymesh-agent-android-UNIVERSAL.apk",   // 大小写变体
		base + "..%2F" + installer.AndroidUniversalAPK,   // 路径穿越（编码斜杠）
	}
	for _, p := range probes {
		st, hdr, body := e.callRaw("GET", p)
		if st != http.StatusNotFound {
			t.Errorf("%s：应为 404，实际 %d", p, st)
			continue
		}
		if strings.Contains(string(body), "PK-") {
			t.Errorf("%s：泄露了文件内容", p)
		}
		if strings.Contains(p, "..%2F") {
			continue // 匹配不到路由，由全站默认的 404 处理
		}
		if string(body) != wantBody {
			t.Errorf("%s：响应体与其他失败不一致（会泄露状态）: %q vs %q", p, body, wantBody)
		}
		if hdr.Get("Cache-Control") != "no-store" {
			t.Errorf("%s：失败响应也不应被缓存", p)
		}
	}

	// 白名单里的名字、目录里却没有这个文件：同样的 404。
	if err := os.Remove(filepath.Join(dir, installer.AndroidArm64APK)); err != nil {
		t.Fatal(err)
	}
	if st, _, body := e.callRaw("GET", base+installer.AndroidArm64APK); st != http.StatusNotFound || string(body) != wantBody {
		t.Errorf("文件不存在应是同样的 404: %d %q", st, body)
	}
	// 窗口关闭后，连「正确」的票据也是同样的 404。
	e.call("DELETE", "/api/v1/terminal/discovery", nil, e.admin()...)
	if st, _, body := e.callRaw("GET", base+installer.AndroidUniversalAPK); st != http.StatusNotFound || string(body) != wantBody {
		t.Errorf("窗口关闭后应是同样的 404: %d %q", st, body)
	}
}

// 某台主机的升级窗口票据能取 Agent 二进制，但取不了 APK：Android 的 Agent 随 App 更新，没有升级窗口；
// 放开它等于让一张只对一台主机有效的票据多出一条不该有的下载路径。
func TestInstallAndroidApkRefusesUpgradeWindowTickets(t *testing.T) {
	dir, _, _ := newAndroidDistDir(t)
	e := newTestEnv(t, withAgentDist(dir))
	now := e.hub.now()
	win := e.hub.upgrades.open("some-linux-host", "v1.6.0", now, DefaultUpgradeWindow)
	if !ticketPattern.MatchString(win.Ticket) {
		t.Fatalf("测试前提：升级窗口应有票据: %q", win.Ticket)
	}
	if st, _, body := e.callRaw("GET", "/i/"+win.Ticket+"/relaymesh-agent-linux-amd64"); st != http.StatusOK || len(body) == 0 {
		t.Fatalf("对照：升级票据应能取 Agent 二进制: %d", st)
	}
	_, _, wantRaw := e.callRaw("GET", "/i/"+strings.Repeat("0", 32)+"/install.sh")
	wantBody := string(wantRaw)
	for _, name := range []string{installer.AndroidUniversalAPK, installer.AndroidArm64APK} {
		st, _, body := e.callRaw("GET", "/i/"+win.Ticket+"/"+name)
		if st != http.StatusNotFound || string(body) != wantBody {
			t.Errorf("升级票据取 %s 应是统一的 404: %d %q", name, st, body)
		}
	}
	// 同一张票据在发现窗口开启之后依然取不了（发现窗口的票据是另一张）。
	disc := e.openWindow()
	if disc == win.Ticket {
		t.Fatal("测试前提：发现窗口与升级窗口的票据应不同")
	}
	if st, _, _ := e.callRaw("GET", "/i/"+win.Ticket+"/"+installer.AndroidUniversalAPK); st != http.StatusNotFound {
		t.Errorf("升级票据仍不该能取 APK，实际 %d", st)
	}
	if st, _, _ := e.callRaw("GET", "/i/"+disc+"/"+installer.AndroidUniversalAPK); st != http.StatusOK {
		t.Errorf("发现窗口的票据应能取 APK，实际 %d", st)
	}
}

func TestInstallAndroidApkRefusedWhenGateClosed(t *testing.T) {
	dir, _, _ := newAndroidDistDir(t)
	e := newTestEnv(t, withAgentDist(dir), withMode(ModeOff))
	e.hub.disc.open(e.hub.now(), time.Minute)
	ticket := e.hub.currentInstallTicket()
	if !ticketPattern.MatchString(ticket) {
		t.Fatal("测试前提：窗口应已开启")
	}
	if st, _, _ := e.callRaw("GET", "/i/"+ticket+"/"+installer.AndroidUniversalAPK); st != http.StatusNotFound {
		t.Fatalf("总闸关闭时应为 404，实际 %d", st)
	}
}

// APK 与 Agent 二进制共用同一个传输名额（它是整个下载里最大的文件，更不能绕开并发上限）与同一个限速。
func TestInstallAndroidApkSharesTransferCapAndRateLimit(t *testing.T) {
	dir, _, _ := newAndroidDistDir(t)
	e := newTestEnv(t, withAgentDist(dir), withFakeClock())
	ticket := e.openWindow()

	for i := 0; i < cap(e.hub.installSem); i++ {
		e.hub.installSem <- struct{}{}
	}
	st, hdr, _ := e.callRaw("GET", "/i/"+ticket+"/"+installer.AndroidUniversalAPK)
	if st != http.StatusServiceUnavailable || hdr.Get("Retry-After") == "" {
		t.Fatalf("传输名额占满时应 503 并带 Retry-After，实际 %d", st)
	}
	for i := 0; i < cap(e.hub.installSem); i++ {
		<-e.hub.installSem
	}
	if st, _, _ := e.callRaw("GET", "/i/"+ticket+"/"+installer.AndroidUniversalAPK); st != http.StatusOK {
		t.Fatalf("名额释放后应恢复，实际 %d", st)
	}

	// 限速：与别的下载同一个计数，超过每分钟的额度后连 APK 也是 429。
	var limited int
	for i := 0; i < installRatePerMinute+10; i++ {
		if st, _, _ := e.callRaw("HEAD", "/i/"+ticket+"/"+installer.AndroidArm64APK); st == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited == 0 {
		t.Fatal("APK 下载也应受每来源每分钟的限速约束")
	}
	e.clock.Advance(61 * time.Second)
	if st, _, _ := e.callRaw("GET", "/i/"+ticket+"/"+installer.AndroidArm64APK); st != http.StatusOK {
		t.Fatalf("窗口滚动后应恢复，实际 %d", st)
	}
}

func TestInstallAndroidDownloadsAreAudited(t *testing.T) {
	dir, universal, _ := newAndroidDistDir(t)
	e := newTestEnv(t, withAgentDist(dir))
	ticket := e.openWindow()

	e.callRaw("GET", "/i/"+ticket+"/"+installer.AndroidUniversalAPK)
	res := e.call("GET", "/api/v1/terminal/audit?limit=100", nil, "Authorization", humanAuth(testUser))
	if res.Status != http.StatusOK {
		t.Fatalf("audit: %d", res.Status)
	}
	if !strings.Contains(res.Raw, "name="+installer.AndroidUniversalAPK) || !strings.Contains(res.Raw, "size="+strconv.Itoa(len(universal))) {
		t.Errorf("审计明细应含 APK 的文件名与大小: %s", res.Raw)
	}
	if strings.Contains(res.Raw, ticket) {
		t.Error("审计里不能出现票据")
	}
}
