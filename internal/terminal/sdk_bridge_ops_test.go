package terminal

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ---------- 夹具 ----------

// withSDKShims 给 Hub 一个带垫片分发包的 agent-dist 目录：「装垫片」要求 Hub 自己有垫片可分发。
func withSDKShims(t *testing.T) envOption {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "relaymesh-sdk-agent-linux-amd64"), []byte("shim-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	return withAgentDist(dir)
}

// withPublicBase 模拟环境变量 / 设置页「对外地址」给出的 Hub 对外地址。
func withPublicBase(url, source string) envOption {
	return func(o *Options, _ *testEnv) {
		o.PublicBase = func(context.Context) (string, string) { return url, source }
	}
}

const sdkSettingsPath = "/api/v1/terminal/sdk/settings"

func (f *execFixture) sdkAdminPost(suffix string, body any) apiResult {
	return f.env.call("POST", f.sdkURL(suffix), body, f.adm...)
}

func (f *execFixture) sdkSettingsGet() apiResult {
	return f.env.call("GET", sdkSettingsPath, nil, "Authorization", humanAuth(testUser))
}

func (f *execFixture) sdkSettingsPut(body any) apiResult {
	return f.env.call("PUT", sdkSettingsPath, body, f.adm...)
}

func (f *execFixture) sdkStored(t *testing.T) store.TerminalSDKSettings {
	t.Helper()
	s, err := f.env.store.GetTerminalSDKSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// staleUnlocks 让现有的解锁令牌都变成「很久以前解锁的」（测试结束自动恢复）。
func (f *execFixture) staleUnlocks(t *testing.T) {
	t.Helper()
	f.env.hub.SetFreshUnlockWindow(-time.Second)
	t.Cleanup(func() { f.env.hub.SetFreshUnlockWindow(0) })
}

// rawBody 发一个原样给定请求体的请求（call 只会发合法 JSON）。
func (f *execFixture) rawBody(t *testing.T, method, path, body string, headers ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, f.env.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

type sdkWriteRoute struct {
	name, method, path, event string
	body                      any
	machine                   bool // 路径里带机器码（审计会写机器码）
}

// sdkWriteRoutes 是所有「写主机文件 / 写设置」的接口：都要刚解锁。
func (f *execFixture) sdkWriteRoutes() []sdkWriteRoute {
	return []sdkWriteRoute{
		{"安装桥", "POST", f.sdkURL("/install"), EvSDKInstall, map[string]any{}, true},
		{"回退桥", "POST", f.sdkURL("/rollback"), EvSDKRollback, nil, true},
		{"安装垫片", "POST", f.sdkURL("/shim-install"), EvSDKShimInstall, nil, true},
		{"保存设置", "PUT", sdkSettingsPath, EvSDKSettings, map[string]any{"detect": "off"}, false},
		{"保存 Key", "PUT", sdkKeyPath, EvSDKKeySet, map[string]any{"key": keyCanary}, false},
		{"清除 Key", "DELETE", sdkKeyPath, EvSDKKeyDelete, nil, false},
	}
}

// ---------- 刚解锁 ----------

func TestSDKWriteRoutesRefuseWithoutAnUnlockToken(t *testing.T) {
	f := newExecFixture(t, withSDKShims(t), withPublicBase("https://hub.example.com", "env"))
	f.attachSDKSim(t)
	login := []string{"Authorization", humanAuth(testUser)}
	for _, rt := range f.sdkWriteRoutes() {
		r := f.env.call(rt.method, rt.path, rt.body, login...)
		if r.Status != 403 || r.str("code") != "unlock_required" {
			t.Errorf("%s：没有解锁令牌应 403 unlock_required：%d %s", rt.name, r.Status, r.Raw)
		}
	}
	// 路由组的守卫先于处理函数：没有解锁令牌时，连写错的机器码都不该说（先 403 unlock_required，不是 400 bad_machine_code）。
	for _, suffix := range []string{"/install", "/rollback", "/shim-install"} {
		r := f.env.call("POST", "/api/v1/terminal/sdk/hosts/not-a-code"+suffix, nil, login...)
		if r.Status != 403 || r.str("code") != "unlock_required" {
			t.Errorf("%s：没有解锁令牌时机器码格式不该先被检查：%d %s", suffix, r.Status, r.Raw)
		}
	}
	if f.sim.runCount() != 0 {
		t.Fatal("没有解锁令牌时不该有任何运行")
	}
	if s := f.sdkStored(t); s.Detect != "" {
		t.Fatalf("设置不该被改：%+v", s)
	}
}

func TestSDKWriteRoutesNeedAFreshUnlockAndAuditTheRefusal(t *testing.T) {
	f := newExecFixture(t, withSDKShims(t), withPublicBase("https://hub.example.com", "env"))
	f.attachSDKSim(t)
	f.staleUnlocks(t)
	for _, rt := range f.sdkWriteRoutes() {
		r := f.env.call(rt.method, rt.path, rt.body, f.adm...)
		if r.Status != 403 || r.str("code") != "unlock_fresh_required" || r.Body["fresh_window_seconds"] == nil || r.str("error") == "" {
			t.Errorf("%s：令牌太旧应 403 unlock_fresh_required：%d %s", rt.name, r.Status, r.Raw)
			continue
		}
		rows := f.auditsOf(t, rt.event)
		if len(rows) != 1 {
			t.Errorf("%s：应写一条拒绝审计：%+v", rt.name, rows)
			continue
		}
		a := rows[0]
		wantMachine := ""
		if rt.machine {
			wantMachine = f.a.code
		}
		if a.Result != ResultDeny || a.Actor != testUser || a.ActorKind != ActorHuman || a.MachineCode != wantMachine || !strings.Contains(a.Detail, "not fresh") {
			t.Errorf("%s：拒绝审计 = %+v", rt.name, a)
		}
	}
	if f.sim.runCount() != 0 {
		t.Fatal("令牌太旧时不该有任何运行")
	}
	if s := f.sdkStored(t); s.Detect != "" {
		t.Fatalf("令牌太旧时设置不该被改：%+v", s)
	}

	// 令牌够新时同样的请求放行（同一个令牌，只是窗口恢复了）。
	f.env.hub.SetFreshUnlockWindow(0)
	if r := f.sdkSettingsPut(map[string]any{"detect": "off"}); r.Status != 200 {
		t.Fatalf("令牌够新应放行：%d %s", r.Status, r.Raw)
	}
}

// ---------- 安装 / 回退 / 装垫片 ----------

func TestSDKInstallRouteReturnsQuicklyWithTheRunningJob(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	release := make(chan struct{})
	ss.set(func() {
		ss.install = sdkInstallOut(t)
		ss.holds[sdkOpInstall] = []chan struct{}{release}
		ss.progress[sdkOpInstall] = sdkInstallProgress
	})

	start := time.Now()
	r := f.sdkAdminPost("/install", map[string]any{"version": " 1.5.5 ", "source": " github "})
	elapsed := time.Since(start)
	if r.Status != http.StatusAccepted {
		t.Fatalf("安装还在进行应回 202：%d %s", r.Status, r.Raw)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("安装的请求只该等一小会儿，却等了 %v", elapsed)
	}
	job, _ := r.Body["job"].(map[string]any)
	if job["kind"] != sdkOpInstall || job["state"] != sdkJobRunning || job["id"] == "" {
		t.Fatalf("任务 = %v", job)
	}
	// 到达主机的是 Hub 固定生成的那一条（版本号去了空白）。
	want, _ := sdkInstallCommand(store.DefaultSDKBin, sdkInstallOpts{Version: "1.5.5", Source: "github"}, nil)
	if got := ss.last(sdkOpInstall); got != want {
		t.Fatalf("命令 = %q，期望 %q", got, want)
	}

	// 同一台主机同时只有一个操作；卡片带着这次任务。
	if b := f.sdkAdminPost("/rollback", nil); b.Status != http.StatusConflict || b.str("code") != "sdk_busy" {
		t.Fatalf("同一台主机同时只能有一个操作：%d %s", b.Status, b.Raw)
	}
	if h := sdkHostOf(t, f.sdkGet("")); h["job"] == nil || h["job"].(map[string]any)["kind"] != sdkOpInstall {
		t.Fatalf("卡片应带着进行中的安装：%v", h["job"])
	}

	close(release)
	if v := f.waitSDKJob(t, sdkJobSucceeded); v.Kind != sdkOpInstall || v.Install == nil || v.Install.Version != "1.5.5" {
		t.Fatalf("完成的任务 = %+v", v)
	}
	// 任务状态先翻成「完成」，「结束」那条审计随后才写（先写缓存、再写审计），所以要等它出现，不能状态一变就数。
	var rows []model.TerminalAuditLog
	eventually(t, 10*time.Second, "安装的开始与结束审计", func() bool {
		rows = f.auditsOf(t, EvSDKInstall)
		return len(rows) >= 2
	})
	starts, ends := 0, 0
	for _, a := range rows {
		switch {
		case strings.HasPrefix(a.Detail, "start ") && strings.Contains(a.Detail, "version=1.5.5") && strings.Contains(a.Detail, "source=github"):
			starts++
		case strings.HasPrefix(a.Detail, "end ") && a.Result == ResultOK:
			ends++
		}
	}
	if starts != 1 || ends != 1 || len(rows) != 2 {
		t.Fatalf("应有开始与结束各一条审计：%+v", rows)
	}
}

func TestSDKInstallRouteRejectsBadInputBeforeAnythingRuns(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	for name, body := range map[string]any{
		"版本号注入":  map[string]any{"version": "1.5.5; rm -rf /"},
		"版本号乱写":  map[string]any{"version": "latest"},
		"下载源注入":  map[string]any{"source": "$(id)"},
		"字段类型不对": map[string]any{"version": 5},
	} {
		if r := f.sdkAdminPost("/install", body); r.Status != 400 || r.str("code") != "bad_request" {
			t.Errorf("%s：%d %s", name, r.Status, r.Raw)
		}
	}
	if st, raw := f.rawBody(t, "POST", f.sdkURL("/install"), "{not json", f.adm...); st != 400 || !strings.Contains(raw, "bad_request") {
		t.Errorf("不是 JSON：%d %s", st, raw)
	}
	if r := f.env.call("POST", "/api/v1/terminal/sdk/hosts/not-a-code/install", nil, f.adm...); r.Status != 400 || r.str("code") != "bad_machine_code" {
		t.Errorf("机器码格式不对：%d %s", r.Status, r.Raw)
	}
	other := []byte(f.a.code)
	if other[len(other)-1] == '0' {
		other[len(other)-1] = '1'
	} else {
		other[len(other)-1] = '0'
	}
	for _, suffix := range []string{"/install", "/rollback", "/shim-install"} {
		if r := f.env.call("POST", "/api/v1/terminal/sdk/hosts/"+string(other)+suffix, nil, f.adm...); r.Status != 404 || r.str("code") != "host_not_found" {
			t.Errorf("未知主机 %s：%d %s", suffix, r.Status, r.Raw)
		}
	}
	if ss.count(sdkOpInstall) != 0 || f.sim.runCount() != 0 {
		t.Fatal("这些请求都不该产生运行")
	}
	// 不写请求体 = 装最新版。
	ss.set(func() { ss.install = sdkInstallOut(t) })
	if r := f.sdkAdminPost("/install", nil); r.Status != 200 {
		t.Fatalf("没有请求体应装最新版：%d %s", r.Status, r.Raw)
	}
	want, _ := sdkInstallCommand(store.DefaultSDKBin, sdkInstallOpts{}, nil)
	if got := ss.last(sdkOpInstall); got != want {
		t.Fatalf("命令 = %q，期望 %q", got, want)
	}
}

func TestSDKRollbackRouteRunsAndReports(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	ss.set(func() { ss.rollback = emit(t, "rollback", bridgeinst.RollbackResult{From: "1.5.5", To: "1.0.0"}) })
	r := f.sdkAdminPost("/rollback", nil)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	job, _ := r.Body["job"].(map[string]any)
	rb, _ := job["rollback"].(map[string]any)
	if job["kind"] != sdkOpRollback || job["state"] != sdkJobSucceeded || rb == nil || !strings.Contains(r.Raw, "1.0.0") {
		t.Fatalf("任务 = %v", job)
	}
	want, _ := sdkRollbackCommand(store.DefaultSDKBin)
	if got := ss.last(sdkOpRollback); got != want {
		t.Fatalf("命令 = %q，期望 %q", got, want)
	}
	if rows := f.auditsOf(t, EvSDKRollback); len(rows) != 2 {
		t.Fatalf("回退应有开始与结束各一条审计：%+v", rows)
	}
}

func TestSDKShimInstallRouteNeedsAConfiguredHubAddressAndShimsToDistribute(t *testing.T) {
	f := newExecFixture(t)
	f.attachSDKSim(t)
	r := f.sdkAdminPost("/shim-install", nil)
	if r.Status != 409 || r.str("code") != "hub_url_missing" || r.str("next") == "" {
		t.Fatalf("没有 Hub 地址：%d %s", r.Status, r.Raw)
	}
	if p := f.sdkSettingsPut(map[string]any{"hub_url": "https://hub.example.com"}); p.Status != 200 {
		t.Fatal(p.Raw)
	}
	r = f.sdkAdminPost("/shim-install", nil)
	if r.Status != 409 || r.str("code") != "shim_unavailable" || r.str("next") == "" {
		t.Fatalf("Hub 没有垫片可分发：%d %s", r.Status, r.Raw)
	}
	if f.sim.runCount() != 0 {
		t.Fatal("这两种情况都不该产生运行")
	}
	if rows := f.auditsOf(t, EvSDKShimInstall); len(rows) != 0 {
		t.Fatalf("没有开始的操作不写审计：%+v", rows)
	}
}

func TestSDKShimInstallRouteUsesOnlyTheConfiguredAddress(t *testing.T) {
	f := newExecFixture(t, withSDKShims(t), withPublicBase("https://env.example.com/", "env"))
	ss := f.attachSDKSim(t)
	ss.set(func() { ss.shim = "垫片已安装\n" })

	// 请求头（Host / X-Forwarded-*）是调用方可控的：不能影响主机拿到的地址。
	hdr := append(append([]string{}, f.adm...), "X-Forwarded-Host", "evil.example.com", "X-Forwarded-Proto", "https")
	r := f.env.call("POST", f.sdkURL("/shim-install"), nil, hdr...)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if job, _ := r.Body["job"].(map[string]any); job["kind"] != sdkOpShimInstall || job["state"] != sdkJobSucceeded {
		t.Fatalf("任务 = %v", job)
	}
	want, _ := sdkShimInstallCommand("https://env.example.com")
	if got := ss.last(sdkOpShimInstall); got != want || strings.Contains(got, "evil") {
		t.Fatalf("命令 = %q，期望 %q", got, want)
	}

	// SDK 设置里填了地址，优先于环境变量。
	if p := f.sdkSettingsPut(map[string]any{"hub_url": "https://sdk.example.com/hub/"}); p.Status != 200 {
		t.Fatal(p.Raw)
	}
	if r := f.sdkAdminPost("/shim-install", nil); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	want, _ = sdkShimInstallCommand("https://sdk.example.com/hub")
	if got := ss.last(sdkOpShimInstall); got != want {
		t.Fatalf("命令 = %q，期望 %q", got, want)
	}
	if rows := f.auditsOf(t, EvSDKShimInstall); len(rows) != 4 {
		t.Fatalf("两次安装应各有开始与结束一条审计：%+v", rows)
	}
}

func TestSDKWaitDurationsFollowTheKindOfOperation(t *testing.T) {
	for kind, want := range map[string]time.Duration{
		sdkOpCheck:       25 * time.Second,
		sdkOpInstall:     3 * time.Second,
		sdkOpRollback:    10 * time.Second,
		sdkOpShimInstall: 5 * time.Second,
		"其他":             25 * time.Second,
	} {
		if got := sdkWaitFor(kind); got != want {
			t.Errorf("%s 同步等 %v，期望 %v", kind, got, want)
		}
	}
}

// ---------- 设置 ----------

func TestSDKSettingsViewNeverShowsMirrorPrefixes(t *testing.T) {
	f := newExecFixture(t)
	// 什么都没设：镜像是空数组（不是 null），自动检测开，没有 Hub 地址。
	r := f.sdkSettingsGet()
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	set, _ := r.Body["settings"].(map[string]any)
	if ms, ok := set["mirrors"].([]any); !ok || len(ms) != 0 || set["detect"] != "auto" || set["hub_url"] != "" {
		t.Fatalf("默认设置 = %v", set)
	}
	if hub, _ := r.Body["hub"].(map[string]any); hub["source"] != "none" || hub["install_ok"] != false || hub["ticket_ok"] != false || hub["note"] == nil {
		t.Fatalf("没有地址时的 hub = %v", r.Body["hub"])
	}

	if _, err := f.env.store.UpdateTerminalSDKSettings(context.Background(), func(s *store.TerminalSDKSettings) {
		s.Mirrors = []store.SDKMirror{
			{Name: "fast", Prefix: "https://mirror.example.com/s3cr3t-token/gh/"},
			{Name: "plain", Prefix: "https://plain.example.org/"},
		}
		s.Detect = store.SDKDetectOff
		s.HubURL = "https://hub.example.com/relay"
	}); err != nil {
		t.Fatal(err)
	}
	r = f.sdkSettingsGet()
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if strings.Contains(r.Raw, "s3cr3t-token") || strings.Contains(r.Raw, "/gh/") || strings.Contains(r.Raw, "prefix") {
		t.Fatalf("响应里不该有镜像前缀：%s", r.Raw)
	}
	set, _ = r.Body["settings"].(map[string]any)
	ms, _ := set["mirrors"].([]any)
	if len(ms) != 2 {
		t.Fatalf("镜像 = %v", set["mirrors"])
	}
	if m := ms[0].(map[string]any); m["name"] != "fast" || m["origin"] != "https://mirror.example.com" || m["has_path"] != true {
		t.Fatalf("带路径的镜像 = %v", m)
	}
	if m := ms[1].(map[string]any); m["name"] != "plain" || m["origin"] != "https://plain.example.org" || m["has_path"] != false {
		t.Fatalf("不带路径的镜像 = %v", m)
	}
	if set["detect"] != "off" || set["hub_url"] != "https://hub.example.com/relay" {
		t.Fatalf("设置 = %v", set)
	}
	hub, _ := r.Body["hub"].(map[string]any)
	if hub["url"] != "https://hub.example.com/relay" || hub["source"] != "settings" || hub["install_ok"] != true || hub["ticket_ok"] != true {
		t.Fatalf("hub = %v", hub)
	}
	if lim, _ := r.Body["limits"].(map[string]any); lim["max_mirrors"] != float64(store.MaxSDKMirrors) {
		t.Fatalf("limits = %v", r.Body["limits"])
	}
}

func TestSDKSettingsSaveValidatesKeepsPrefixesAndAuditsWithoutAddresses(t *testing.T) {
	f := newExecFixture(t)

	// 1. 新增镜像、关自动检测、填地址。
	r := f.sdkSettingsPut(map[string]any{
		"mirrors": []map[string]any{{"name": "fast", "prefix": "https://mirror.example.com/s3cr3t-token/gh"}},
		"detect":  "off", "hub_url": "https://hub.example.com/relay/",
	})
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	s := f.sdkStored(t)
	if len(s.Mirrors) != 1 || s.Mirrors[0].Prefix != "https://mirror.example.com/s3cr3t-token/gh/" || s.Detect != store.SDKDetectOff || s.HubURL != "https://hub.example.com/relay" {
		t.Fatalf("保存的设置 = %+v", s)
	}
	if strings.Contains(r.Raw, "s3cr3t-token") {
		t.Fatalf("响应里不该有镜像前缀：%s", r.Raw)
	}
	// 保存成功后返回的是与 GET 相同的内容（界面直接用它刷新）：保存后的设置、生效的 Hub 地址、上限。
	set, _ := r.Body["settings"].(map[string]any)
	ms, _ := set["mirrors"].([]any)
	hub, _ := r.Body["hub"].(map[string]any)
	if len(ms) != 1 || ms[0].(map[string]any)["name"] != "fast" || set["detect"] != "off" || set["hub_url"] != "https://hub.example.com/relay" ||
		hub["url"] != "https://hub.example.com/relay" || hub["source"] != "settings" || r.Body["limits"] == nil {
		t.Fatalf("保存成功的响应 = %s", r.Raw)
	}
	rows := f.auditsOf(t, EvSDKSettings)
	if len(rows) != 1 || rows[0].Result != ResultOK || rows[0].Actor != testUser || rows[0].ActorKind != ActorHuman || rows[0].MachineCode != "" {
		t.Fatalf("审计 = %+v", rows)
	}
	if want := "changed=mirrors,detect,hub_url mirrors=1 detect=off hub_url=set"; rows[0].Detail != want {
		t.Fatalf("审计详情 = %q，期望 %q", rows[0].Detail, want)
	}
	for _, a := range f.audits(t) {
		if strings.Contains(a.Detail, "s3cr3t-token") || strings.Contains(a.Detail, "mirror.example.com") || strings.Contains(a.Detail, "hub.example.com") {
			t.Fatalf("审计里不该有任何地址：%+v", a)
		}
	}

	// 2. 不写前缀 = 沿用同名镜像原来的前缀（名字不分大小写、两端的空白不算）；顺手新增一个。
	if r := f.sdkSettingsPut(map[string]any{"mirrors": []map[string]any{{"name": "  FAST "}, {"name": "two", "prefix": "https://two.example.org/"}}}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	s = f.sdkStored(t)
	if len(s.Mirrors) != 2 || s.Mirrors[0].Name != "FAST" || s.Mirrors[0].Prefix != "https://mirror.example.com/s3cr3t-token/gh/" || s.Mirrors[1].Prefix != "https://two.example.org/" {
		t.Fatalf("沿用前缀后的设置 = %+v", s)
	}

	// 3. 只改一项，其余不动。
	if r := f.sdkSettingsPut(map[string]any{"detect": "auto"}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if s = f.sdkStored(t); len(s.Mirrors) != 2 || s.Detect != store.SDKDetectAuto || s.HubURL != "https://hub.example.com/relay" {
		t.Fatalf("只改自动检测后的设置 = %+v", s)
	}

	// 4. 不合法的请求 400，并且什么都不改、不写成功审计。
	many := make([]map[string]any, 0, store.MaxSDKMirrors+1)
	for i := 0; i <= store.MaxSDKMirrors; i++ {
		many = append(many, map[string]any{"name": "m" + string(rune('a'+i)), "prefix": "https://m" + string(rune('a'+i)) + ".example.org/"})
	}
	before := f.sdkStored(t)
	for name, body := range map[string]map[string]any{
		"没有可沿用的前缀":   {"mirrors": []map[string]any{{"name": "ghost"}}},
		"http 前缀":    {"mirrors": []map[string]any{{"name": "bad", "prefix": "http://x.example.com/"}}},
		"保留名":        {"mirrors": []map[string]any{{"name": "github", "prefix": "https://x.example.com/"}}},
		"内网地址":       {"mirrors": []map[string]any{{"name": "lan", "prefix": "https://10.0.0.1/"}}},
		"重名（不分大小写）":  {"mirrors": []map[string]any{{"name": "a", "prefix": "https://a.example.com/"}, {"name": "A", "prefix": "https://b.example.com/"}}},
		"镜像太多":       {"mirrors": many},
		"检测开关乱写":     {"detect": "maybe"},
		"Hub 地址不是网址": {"hub_url": "javascript:alert(1)"},
		"Hub 地址带账号":  {"hub_url": "https://u:p@hub.example.com"},
		"什么都没有要改":    {},
	} {
		r := f.sdkSettingsPut(body)
		if r.Status != 400 || r.str("code") != "bad_request" || r.str("error") == "" {
			t.Errorf("%s：应 400：%d %s", name, r.Status, r.Raw)
		}
		if got := f.sdkStored(t); !reflect.DeepEqual(got, before) {
			t.Fatalf("%s：被拒绝的请求不该改动设置：%+v → %+v", name, before, got)
		}
		if name == "没有可沿用的前缀" && !strings.Contains(r.str("error"), "ghost") {
			t.Errorf("错误里应点名镜像：%s", r.Raw)
		}
	}
	if st, raw := f.rawBody(t, "PUT", sdkSettingsPath, "{not json", f.adm...); st != 400 || !strings.Contains(raw, "bad_request") {
		t.Errorf("不是 JSON：%d %s", st, raw)
	}
	if rows := f.auditsOf(t, EvSDKSettings); len(rows) != 3 {
		t.Fatalf("只有 3 次成功的保存该有审计：%+v", rows)
	}

	// 5. 清空地址与镜像。
	if r := f.sdkSettingsPut(map[string]any{"hub_url": "", "mirrors": []map[string]any{}}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if s = f.sdkStored(t); s.HubURL != "" || len(s.Mirrors) != 0 {
		t.Fatalf("清空后的设置 = %+v", s)
	}
}

func TestSDKHubAddressComesOnlyFromConfiguration(t *testing.T) {
	f := newExecFixture(t)
	hub := f.env.hub
	type row struct {
		name             string
		settings         string
		baseURL, baseSrc string
		wantURL, wantSrc string
		install, ticket  bool
		noteHas          string // 期望 Note 含的片段；空 = 必须没有 Note
	}
	for _, c := range []row{
		{"什么都没配", "", "", "", "", "none", false, false, "对外地址"},
		{"环境变量", "", "https://env.example.com/", "env", "https://env.example.com", "env", true, true, ""},
		{"设置页的对外地址", "", "https://oauth.example.com", "oauth", "https://oauth.example.com", "oauth", true, true, ""},
		{"SDK 设置优先于环境变量", "https://sdk.example.com/hub/", "https://env.example.com", "env", "https://sdk.example.com/hub", "settings", true, true, ""},
		{"环境变量不合法就当没有", "", "ftp://env.example.com", "env", "", "none", false, false, "不合法"},
		{"带查询串不合法", "", "https://env.example.com/?x=1", "env", "", "none", false, false, "不合法"},
		{"http 能装垫片但不能送 Key", "http://192.168.1.5:18775", "", "", "http://192.168.1.5:18775", "settings", true, false, "https"},
		{"环回地址的 http 也能送 Key", "http://127.0.0.1:18794", "", "", "http://127.0.0.1:18794", "settings", true, true, ""},
		{"未知的来源名按环境变量算", "", "https://x.example.com", "weird", "https://x.example.com", "env", true, true, ""},
	} {
		hub.opts.PublicBase = nil
		if c.baseURL != "" {
			url, src := c.baseURL, c.baseSrc
			hub.opts.PublicBase = func(context.Context) (string, string) { return url, src }
		}
		got := hub.sdkHubAddr(context.Background(), store.TerminalSDKSettings{HubURL: c.settings})
		if got.URL != c.wantURL || got.Source != c.wantSrc || got.InstallOK != c.install || got.TicketOK != c.ticket {
			t.Errorf("%s：%+v", c.name, got)
		}
		if (c.noteHas == "") != (got.Note == "") || !strings.Contains(got.Note, c.noteHas) {
			t.Errorf("%s：说明 = %q，期望含 %q", c.name, got.Note, c.noteHas)
		}
	}

	// 请求头不影响结果：什么都没配时，带上伪造的 X-Forwarded-* 也推导不出地址。
	hub.opts.PublicBase = nil
	r := f.env.call("GET", sdkSettingsPath, nil, "Authorization", humanAuth(testUser), "X-Forwarded-Host", "evil.example.com", "X-Forwarded-Proto", "https")
	h, _ := r.Body["hub"].(map[string]any)
	if r.Status != 200 || h["url"] != nil || h["source"] != "none" || strings.Contains(r.Raw, "evil") {
		t.Fatalf("不该按请求头推导地址：%d %s", r.Status, r.Raw)
	}
}

func TestSDKLoopbackHostTable(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost":          true,
		"LOCALHOST":          true,
		"localhost.":         true,
		"foo.localhost":      true,
		"127.0.0.1":          true,
		"127.1.2.3":          true,
		"::1":                true,
		"[::1]":              true,
		"[localhost]":        false,
		"0.0.0.0":            false,
		"192.168.1.5":        false,
		"10.0.0.1":           false,
		"example.com":        false,
		"localhost.evil.com": false,
		"notlocalhost":       false,
		"":                   false,
	} {
		if got := sdkLoopbackHost(host); got != want {
			t.Errorf("sdkLoopbackHost(%q) = %v，期望 %v", host, got, want)
		}
	}
}

// goFuncBody 取一个顶层函数的函数体原文（含花括号）。
func goFuncBody(t *testing.T, path, name string) string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name && fn.Body != nil {
			return string(src[fset.Position(fn.Body.Lbrace).Offset : fset.Position(fn.Body.Rbrace).Offset+1])
		}
	}
	t.Fatalf("%s 里没有函数 %s", path, name)
	return ""
}

// Hub 说「能送 Key」的地址，垫片必须也肯收：垫片是独立的 main 包不能直接引用，就逐字对照两个函数体，
// 谁改了一边另一边没跟上，这里立刻报错（两份的口径必须一致，否则票据会被送到垫片拒绝的地址、或被 Hub 误判成不能送）。
func TestSDKLoopbackHostStaysInStepWithTheShim(t *testing.T) {
	hub := goFuncBody(t, "sdk_settings.go", "sdkLoopbackHost")
	shim := goFuncBody(t, filepath.Join("..", "..", "cmd", "relaymesh-sdk-agent", "keyticket.go"), "isLoopbackHost")
	if hub != shim {
		t.Fatalf("sdkLoopbackHost 与垫片的 isLoopbackHost 不一致：\nHub：%s\n垫片：%s", hub, shim)
	}
}
