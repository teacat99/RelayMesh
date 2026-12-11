package terminal

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentrev"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimver"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// ---------- 假垫片：按命令里的子命令回不同的输出 ----------

type sdkSim struct {
	mu       sync.Mutex
	status   string
	check    string
	install  string
	rollback string
	shim     string // 安装垫片的脚本命令的输出
	agents   string // 会话查询（agents --json）的输出
	exit     map[string]int
	stderr   map[string]string // 各种类命令的 stderr（旧垫片的「不认识的参数」之类）
	// holds[种类] 依次拖住该种类的运行：先发 started 与进度输出，等 channel 关闭再结束；没有（或用完）就立刻结束。
	holds    map[string][]chan struct{}
	progress map[string]string
	cmds     []string
}

// sdkCmdKind 认出一条到达主机的命令是哪一种管理命令。
func sdkCmdKind(cmd string) string {
	switch {
	case strings.Contains(cmd, "bridge status --json"):
		return sdkKindStatus
	case strings.Contains(cmd, "bridge check --json"):
		return sdkOpCheck
	case strings.Contains(cmd, "bridge install --json"):
		return sdkOpInstall
	case strings.Contains(cmd, "bridge rollback --json"):
		return sdkOpRollback
	case strings.Contains(cmd, "RELAYMESH_SDK_INSTALL_BASE"):
		return sdkOpShimInstall
	case strings.Contains(cmd, ` agents --json `):
		return sdkKindSessions
	}
	return "other"
}

func (f *execFixture) attachSDKSim(t *testing.T) *sdkSim {
	t.Helper()
	return attachSDKSimTo(t, f.sim)
}

// attachSDKSimTo 把假垫片装在指定的假主机上（夹具自带的那台用 attachSDKSim；第二台主机用它）。
func attachSDKSimTo(t *testing.T, host *hostSim) *sdkSim {
	t.Helper()
	ss := &sdkSim{status: readFixture(t, "status-nobridge.json"), exit: map[string]int{}, stderr: map[string]string{}, holds: map[string][]chan struct{}{}, progress: map[string]string{}}
	host.onRun = func(s *hostSim, m termproto.Run) {
		kind := sdkCmdKind(m.Cmd)
		ss.mu.Lock()
		ss.cmds = append(ss.cmds, m.Cmd)
		out := map[string]string{sdkKindStatus: ss.status, sdkOpCheck: ss.check, sdkOpInstall: ss.install, sdkOpRollback: ss.rollback, sdkOpShimInstall: ss.shim, sdkKindSessions: ss.agents}[kind]
		code, prog, errText := ss.exit[kind], ss.progress[kind], ss.stderr[kind]
		var hold chan struct{}
		if hs := ss.holds[kind]; len(hs) > 0 {
			hold, ss.holds[kind] = hs[0], hs[1:]
		}
		ss.mu.Unlock()
		if hold != nil {
			s.setOutput(m.ID, "stdout", []byte(prog))
			s.started(m.ID)
			go func() {
				<-hold
				s.setOutput(m.ID, "stdout", []byte(prog+out))
				s.end(m.ID, termproto.RunExited, intp(code), prog+out, errText)
			}()
			return
		}
		s.setOutput(m.ID, "stdout", []byte(prog+out))
		s.started(m.ID)
		s.end(m.ID, termproto.RunExited, intp(code), prog+out, errText)
	}
	return ss
}

func (ss *sdkSim) set(f func()) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	f()
}

func (ss *sdkSim) count(kind string) int {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	n := 0
	for _, c := range ss.cmds {
		if sdkCmdKind(c) == kind {
			n++
		}
	}
	return n
}

func (ss *sdkSim) last(kind string) string {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	for i := len(ss.cmds) - 1; i >= 0; i-- {
		if sdkCmdKind(ss.cmds[i]) == kind {
			return ss.cmds[i]
		}
	}
	return ""
}

func (f *execFixture) sdkURL(suffix string) string {
	return "/api/v1/terminal/sdk/hosts/" + f.a.code + suffix
}

func (f *execFixture) sdkGet(suffix string) apiResult {
	return f.env.call("GET", f.sdkURL(suffix), nil, "Authorization", humanAuth(testUser))
}

func (f *execFixture) sdkPost(suffix string, body any) apiResult {
	return f.env.call("POST", f.sdkURL(suffix), body, "Authorization", humanAuth(testUser))
}

func sdkHostOf(t *testing.T, r apiResult) map[string]any {
	t.Helper()
	if r.Status != 200 {
		t.Fatalf("状态码 %d：%s", r.Status, r.Raw)
	}
	h, ok := r.Body["host"].(map[string]any)
	if !ok {
		t.Fatalf("没有 host：%s", r.Raw)
	}
	return h
}

func sdkStatusOf(t *testing.T, r apiResult) map[string]any {
	t.Helper()
	return sdkHostOf(t, r)["status"].(map[string]any)
}

// sdkRunsOf 列出「SDK 桥管理」提交过的全部运行。
func sdkRunsOf(t *testing.T, f *execFixture) []model.TerminalRun {
	t.Helper()
	runs, err := f.env.store.ListTerminalRuns(context.Background(), store.RunFilter{CredentialName: sdkCaller, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

func (f *execFixture) auditsOf(t *testing.T, event string) []model.TerminalAuditLog {
	t.Helper()
	var out []model.TerminalAuditLog
	for _, a := range f.audits(t) {
		if a.Event == event {
			out = append(out, a)
		}
	}
	return out
}

// ---------- 探测 ----------

func TestSDKHostProbeRunsAReadOnlyStatusCommandThroughTheExecPipeline(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	h := sdkHostOf(t, f.sdkGet(""))
	st := h["status"].(map[string]any)
	if st["state"] != SDKStateNoBridge || st["run_id"] == nil || st["checked_at"] == nil {
		t.Fatalf("状态 = %v", st)
	}
	shim := st["shim"].(map[string]any)
	if shim["version"] != sdkshimver.Version || shim["hub_version"] != sdkshimver.Version {
		t.Fatalf("垫片 = %v", shim)
	}
	if h["name"] != "build box" || h["os"] != "linux" || h["online"] != true || h["mode"] != "auto" || h["bin"] != store.DefaultSDKBin || h["presets"] != float64(0) {
		t.Fatalf("主机卡片 = %v", h)
	}
	if si := h["shim_install"].(map[string]any); si["hub_version"] != sdkshimver.Version {
		t.Fatalf("shim_install = %v", si)
	}

	// 到达主机的命令是 Hub 固定生成的那一条，在 sh 里跑。
	want, _ := sdkStatusCommand(store.DefaultSDKBin)
	run := f.sim.lastRun()
	if run.Cmd != want || run.Shell != "sh" {
		t.Fatalf("命令 = %q shell=%q", run.Cmd, run.Shell)
	}
	rec := f.dbRun(t, run.ID)
	if rec.CredentialName != sdkCaller || rec.Thread != sdkThread || rec.PolicyMode != model.TerminalModeAuto || rec.State != model.RunSucceeded {
		t.Fatalf("运行记录 = %+v", rec)
	}
	if !strings.Contains(rec.Description, "只读") || rec.TimeoutSec != sdkOpTimeout(sdkKindStatus) || rec.TimeoutSec != 30 {
		t.Fatalf("描述 = %q，超时 = %d", rec.Description, rec.TimeoutSec)
	}
	// 走的是同一条 Exec 管线：有 exec_start 审计，调用方是「SDK 桥管理」。
	found := false
	for _, a := range f.auditsOf(t, EvExecStart) {
		if a.RunID == run.ID && a.Actor == sdkCaller {
			found = true
		}
	}
	if !found {
		t.Fatalf("缺少 exec_start 审计：%+v", f.audits(t))
	}
	if ss.count(sdkKindStatus) != 1 {
		t.Fatalf("探测次数 = %d", ss.count(sdkKindStatus))
	}
}

func TestSDKHostProbeUsesThePresetsBinAndCountsPresets(t *testing.T) {
	f := newExecFixture(t)
	f.attachSDKSim(t)
	f.saveLauncherAt(t, "psdk1", "SDK 一", f.a.code, "/work/app", map[string]any{"workflow_id": "wf-sdk", "engine": "sdk", "bin": "~/tools/my-shim"})
	f.saveLauncherAt(t, "psdk2", "SDK 二", f.a.code, "/work/app", map[string]any{"workflow_id": "wf-sdk", "engine": "sdk"})
	f.saveLauncherAt(t, "pcli", "CLI", f.a.code, "/work/app", map[string]any{"workflow_id": "wf-sdk", "bin": "/opt/agent"})
	h := sdkHostOf(t, f.sdkGet(""))
	if h["presets"] != float64(2) || h["bin"] != "~/tools/my-shim" {
		t.Fatalf("预设概况 = %v %v", h["presets"], h["bin"])
	}
	if cmd := f.sim.lastRun().Cmd; !strings.HasPrefix(cmd, "B=~/tools/my-shim;") {
		t.Fatalf("探测用的垫片路径不对：%s", cmd)
	}
}

func TestSDKStatusIsCachedRefreshIsThrottled(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	clock := f.env.clock

	f.sdkGet("")
	f.sdkGet("")
	if n := ss.count(sdkKindStatus); n != 1 {
		t.Fatalf("缓存有效期内不该再探测，探测了 %d 次", n)
	}
	clock.Advance(sdkStatusTTL + time.Second)
	f.sdkGet("")
	if n := ss.count(sdkKindStatus); n != 2 {
		t.Fatalf("缓存过期后应探测一次，共 %d 次", n)
	}

	// ?refresh=1 无视缓存；同一台主机 10 秒内只认一次。
	r := f.sdkGet("?refresh=1")
	if n := ss.count(sdkKindStatus); n != 3 || sdkHostOf(t, r)["throttled"] == true {
		t.Fatalf("手动刷新应执行：%d 次", n)
	}
	r = f.sdkGet("?refresh=1")
	if n := ss.count(sdkKindStatus); n != 3 || sdkHostOf(t, r)["throttled"] != true {
		t.Fatalf("10 秒内的第二次刷新应被节流：%d 次 %s", n, r.Raw)
	}
	if st := sdkStatusOf(t, r); st["state"] != SDKStateNoBridge {
		t.Fatalf("被节流时给的是缓存：%v", st)
	}
	clock.Advance(sdkRefreshGap + time.Second)
	f.sdkGet("?refresh=1")
	if n := ss.count(sdkKindStatus); n != 4 {
		t.Fatalf("间隔够了应再次执行：%d 次", n)
	}
}

func TestSDKConcurrentProbesShareOneRun(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	release := make(chan struct{})
	ss.set(func() { ss.holds[sdkKindStatus] = []chan struct{}{release} })

	var wg sync.WaitGroup
	results := make([]apiResult, 6)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = f.sdkGet("")
		}()
	}
	eventually(t, 3*time.Second, "探测命令到达主机", func() bool { return ss.count(sdkKindStatus) >= 1 })
	time.Sleep(200 * time.Millisecond) // 让其余请求都排进来
	close(release)
	wg.Wait()
	if n := ss.count(sdkKindStatus); n != 1 {
		t.Fatalf("并发的探测应合成一次，执行了 %d 次", n)
	}
	for i, r := range results {
		if st := sdkStatusOf(t, r); st["state"] != SDKStateNoBridge {
			t.Errorf("请求 %d 的状态 = %v", i, st)
		}
	}
}

func TestSDKProbeInterpretsTheHostsAnswers(t *testing.T) {
	f := newExecFixture(t, withFakeClock())
	ss := f.attachSDKSim(t)
	clock := f.env.clock
	try := func(out string, code int) map[string]any {
		ss.set(func() { ss.status = out; ss.exit[sdkKindStatus] = code })
		clock.Advance(sdkStatusTTL + time.Second)
		return sdkStatusOf(t, f.sdkGet(""))
	}
	if st := try(`{"rm_probe":"no_shim"}`+"\n", 0); st["state"] != SDKStateNoShim {
		t.Fatalf("没有垫片：%v", st)
	}
	if st := try("{\"rm_probe\":\"status_failed\",\"exit\":2}\nrelaymesh-sdk-agent 0.2.0-p2（实验版）\n", 0); st["state"] != SDKStateShimOld || st["reason"] != "no_bridge_command" {
		t.Fatalf("旧垫片：%v", st)
	}
	if st := try(readFixture(t, "status-envbridge.json"), 0); st["state"] != SDKStateReady {
		t.Fatalf("有桥：%v", st)
	}
	if st := try("Segmentation fault\n", 0); st["state"] != SDKStateError || st["reason"] != "unparseable" {
		t.Fatalf("乱码：%v", st)
	}
	// 结果被缓存：下一次不再执行（即便主机现在给的是另一个答案）。
	ss.set(func() { ss.status = `{"rm_probe":"no_shim"}` })
	if st := sdkStatusOf(t, f.sdkGet("")); st["state"] != SDKStateError {
		t.Fatalf("缓存内应沿用上一次的结果：%v", st)
	}
}

// ---------- 闸门：挡住时一律不提交运行，也不制造拒绝审计 ----------

func TestSDKGatesBlockWithoutSubmittingAnythingOrFloodingTheAudit(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	denies := func() int { return f.auditCount(t, EvExecDenied) }

	expect := func(what, reason string) {
		t.Helper()
		st := sdkStatusOf(t, f.sdkGet("?refresh=1"))
		if st["state"] != SDKStateBlocked || st["reason"] != reason || st["message"] == "" {
			t.Fatalf("%s：%v", what, st)
		}
		if ss.count(sdkKindStatus) != 0 || f.sim.runCount() != 0 || len(sdkRunsOf(t, f)) != 0 || denies() != 0 {
			t.Fatalf("%s：被挡住时不该提交运行或写拒绝审计（运行 %d，拒绝 %d）", what, f.sim.runCount(), denies())
		}
	}

	f.setModel(t, map[string]any{"allow_model": false})
	expect("没开模型访问", "host_model_off")
	if st := sdkStatusOf(t, f.sdkGet("")); st["next"] == nil || !strings.Contains(st["next"].(string), "模型访问") {
		t.Fatalf("应给出下一步：%v", st)
	}
	f.setModel(t, map[string]any{"allow_model": true, "exec_mode": "readonly"})
	expect("只读", "readonly")
	f.setModel(t, map[string]any{"exec_mode": "auto"})

	if r := f.env.call("POST", "/api/v1/terminal/exec/pause", map[string]any{"scope": "all"}, "Authorization", humanAuth(testUser)); r.Status != 200 {
		t.Fatalf("暂停：%d %s", r.Status, r.Raw)
	}
	expect("全局暂停", "paused")
	if r := f.env.call("POST", "/api/v1/terminal/exec/resume", map[string]any{"scope": "all"}, f.adm...); r.Status != 200 {
		t.Fatalf("恢复：%d %s", r.Status, r.Raw)
	}

	f.a.close()
	eventually(t, 3*time.Second, "主机离线", func() bool { return f.env.hub.onlineAgent(f.a.code) == nil })
	expect("离线", "host_offline")
	if h := sdkHostOf(t, f.sdkGet("")); h["online"] != false {
		t.Fatalf("离线的主机 online 应为 false：%v", h)
	}
}

func TestSDKOperationsOnBlockedHostsAreRefusedWith409(t *testing.T) {
	f := newExecFixture(t)
	f.attachSDKSim(t)
	f.setModel(t, map[string]any{"allow_model": false})
	r := f.sdkPost("/check", nil)
	if r.Status != 409 || r.Body["code"] != "sdk_blocked" || r.Body["reason"] != "host_model_off" || r.str("next") == "" {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if f.sim.runCount() != 0 {
		t.Fatal("被挡住时不该提交运行")
	}
	_, serr := f.env.hub.sdk.StartOp(context.Background(), f.a.code, sdkOpInstall, sdkOpParams{}, testUser, "1.2.3.4")
	if serr == nil || serr.Code != "sdk_blocked" || serr.Status != 409 {
		t.Fatalf("%+v", serr)
	}
}

func TestSDKUnsupportedHosts(t *testing.T) {
	f := newExecFixture(t)
	win, wsim := f.addWindowsHost(t, "powershell")
	r := f.env.call("GET", "/api/v1/terminal/sdk/hosts/"+win.code+"?refresh=1", nil, "Authorization", humanAuth(testUser))
	st := sdkStatusOf(t, r)
	if st["state"] != SDKStateUnsupported || !strings.Contains(st["message"].(string), "Windows") {
		t.Fatalf("Windows：%v", st)
	}
	if wsim.runCount() != 0 {
		t.Fatal("不支持的主机上不该执行任何命令")
	}
	r = f.env.call("POST", "/api/v1/terminal/sdk/hosts/"+win.code+"/check", nil, "Authorization", humanAuth(testUser))
	if r.Status != 409 || r.Body["code"] != "sdk_unsupported" {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}

	// 判定本身：各种主机。主机记录里的系统是一段「描述」（真实的 Agent 报「Debian GNU/Linux 13 (trixie)」这样的文字），不是 GOOS 本身；
	// 系统由 hostGOOS 的口径推（这里等价于 GOOSFromDescription）。
	for name, host := range map[string]model.TerminalHost{
		"ssh":         {Kind: model.HostKindSSH, OS: "linux"},
		"android":     {OS: "Android 14", Env: "android"},
		"freebsd":     {OS: "freebsd"},
		"freebsd 带版本": {OS: "FreeBSD 14.1-RELEASE"},
		"illumos":     {OS: "illumos"},
		"windows":     {OS: "Windows"},
		"windows 带版本": {OS: "Windows 11 Pro"},
	} {
		if unsupportedReason(host, agentrev.GOOSFromDescription(host.OS)) == "" {
			t.Errorf("%s 应不支持", name)
		}
	}
	for _, osName := range []string{
		"linux", "darwin", "Linux", "", // 简写与「没握手过」
		"Debian GNU/Linux 13 (trixie)", "Ubuntu 24.04.2 LTS", "Alpine Linux v3.20", "Fedora Linux 40 (Workstation Edition)", // 真实 Linux 的描述
		"macOS 14.5", "Darwin 23.5.0", // macOS
	} {
		if why := unsupportedReason(model.TerminalHost{OS: osName}, agentrev.GOOSFromDescription(osName)); why != "" {
			t.Errorf("OS=%q 应支持，得到 %q", osName, why)
		}
	}
}

// addSDKHostOS 在执行夹具上再接入一台指定系统描述与平台名的主机（假守护进程），放开模型访问，装上假垫片。
func (f *execFixture) addSDKHostOS(t *testing.T, name, osDesc, plat string) (*fakeAgent, *sdkSim) {
	t.Helper()
	meta := testMeta(name)
	meta.OS, meta.Plat = osDesc, plat
	a := f.env.enrollAgent(meta, name)
	sim := attachSim(a)
	sim.reportHolder(false, true)
	eventually(t, 2*time.Second, "Hub 识别主机的 exec 能力", func() bool {
		ag := f.env.hub.onlineAgent(a.code)
		if ag == nil {
			return false
		}
		ok, _, _ := ag.execSupport()
		return ok
	})
	if res := f.env.call("POST", "/api/v1/terminal/hosts/"+a.code+"/model", map[string]any{"allow_model": true}, f.adm...); res.Status != 200 {
		t.Fatalf("放开主机的模型访问失败: %d %s", res.Status, res.Raw)
	}
	return a, attachSDKSimTo(t, sim)
}

// 真实的 Agent 上报的系统是一段描述（「Debian GNU/Linux 13 (trixie)」），不是 "linux"：Hub 不能拿它直接比较，否则每台真实的 Linux 主机都会被判成
// 「没有官方桥可装」（#384 二期的 e2e 在实验主机上抓到过；单元测试里的假 Agent 一直报简写 "linux"，没有覆盖到）。
func TestSDKHostSystemDescriptionIsNotComparedWithGOOSDirectly(t *testing.T) {
	f := newExecFixture(t)
	for _, c := range []struct{ name, osDesc, plat string }{
		{"debian-old-agent", "Debian GNU/Linux 13 (trixie)", ""}, // 旧 Agent 只报描述
		{"ubuntu", "Ubuntu 24.04.2 LTS", "linux-amd64"},
		{"mac", "macOS 14.5", "darwin-arm64"},
		{"openwrt", "OpenWrt 23.05.2", "linux-arm64"},
	} {
		a, ss := f.addSDKHostOS(t, c.name, c.osDesc, c.plat)
		st := sdkStatusOf(t, f.env.call("GET", "/api/v1/terminal/sdk/hosts/"+a.code+"?refresh=1", nil, "Authorization", humanAuth(testUser)))
		if st["state"] != SDKStateNoBridge {
			t.Errorf("%s（OS=%q Plat=%q）应探测并读到「缺桥」，得到 %v", c.name, c.osDesc, c.plat, st)
		}
		if ss.count(sdkKindStatus) != 1 {
			t.Errorf("%s 应执行一次状态探测，实际 %d 次", c.name, ss.count(sdkKindStatus))
		}
	}

	// 描述里写着别的系统：不支持，不在它上面执行任何命令，原因里带着它报的系统
	a, ss := f.addSDKHostOS(t, "bsd", "FreeBSD 14.1-RELEASE", "freebsd-amd64")
	st := sdkStatusOf(t, f.env.call("GET", "/api/v1/terminal/sdk/hosts/"+a.code+"?refresh=1", nil, "Authorization", humanAuth(testUser)))
	if st["state"] != SDKStateUnsupported || !strings.Contains(st["message"].(string), "FreeBSD") {
		t.Errorf("FreeBSD 应不支持并点名系统：%v", st)
	}
	if ss.count(sdkKindStatus) != 0 {
		t.Errorf("不支持的主机上不该执行任何命令，实际 %d 次", ss.count(sdkKindStatus))
	}
}

// 「需批准」的主机：打开页面不自动探测（否则每次打开都弹一条批准）；点「核对」才提交，等批准期间页面立刻显示「等待批准」。
func TestSDKApproveModeNeverProbesByItselfAndShowsPendingApproval(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	f.setModel(t, map[string]any{"exec_mode": "approve"})

	st := sdkStatusOf(t, f.sdkGet(""))
	if st["state"] != SDKStateUnknown || f.sim.runCount() != 0 || len(sdkRunsOf(t, f)) != 0 {
		t.Fatalf("需批准的主机不该自动探测：%v", st)
	}

	started := time.Now()
	st = sdkStatusOf(t, f.sdkGet("?refresh=1"))
	if time.Since(started) > 5*time.Second {
		t.Fatalf("等批准不该让请求挂着：%v", time.Since(started))
	}
	if st["state"] != SDKStatePending || st["reason"] != "awaiting_approval" || !strings.Contains(st["message"].(string), "批准") {
		t.Fatalf("等批准：%v", st)
	}
	runs := sdkRunsOf(t, f)
	if len(runs) != 1 || runs[0].State != model.RunAwaitingApproval || f.sim.runCount() != 0 {
		t.Fatalf("应有一条等待批准的运行，且还没发给主机：%+v", runs)
	}
	// 再点一次不会重复提交（同一次探测还在等）。
	if st := sdkStatusOf(t, f.sdkGet("?refresh=1")); st["state"] != SDKStatePending {
		t.Fatalf("再次刷新：%v", st)
	}
	if len(sdkRunsOf(t, f)) != 1 {
		t.Fatalf("不该重复提交：%d", len(sdkRunsOf(t, f)))
	}

	if r := f.env.call("POST", "/api/v1/terminal/exec/runs/"+runs[0].RunID+"/approve", nil, f.adm...); r.Status != 200 {
		t.Fatalf("批准：%d %s", r.Status, r.Raw)
	}
	eventually(t, 10*time.Second, "批准后探测完成并写入缓存", func() bool {
		return sdkStatusOf(t, f.sdkGet(""))["state"] == SDKStateNoBridge
	})
	if ss.count(sdkKindStatus) != 1 || len(sdkRunsOf(t, f)) != 1 {
		t.Fatalf("批准后只执行一次：%d / %d", ss.count(sdkKindStatus), len(sdkRunsOf(t, f)))
	}

	// 在需批准的主机上点「核对」：请求立刻返回 202 与「等待批准」，不挂着等人。
	ss.set(func() { ss.check = sdkCheckOut(t, "", "1.5.5", true) })
	began := time.Now()
	r := f.sdkPost("/check", nil)
	job, _ := r.Body["job"].(map[string]any)
	if r.Status != 202 || job["state"] != sdkJobPending || !strings.Contains(job["message"].(string), "批准") || time.Since(began) > 5*time.Second {
		t.Fatalf("核对等批准：%d %s（%v）", r.Status, r.Raw, time.Since(began))
	}
	if ss.count(sdkOpCheck) != 0 {
		t.Fatal("没批准前核对命令不该到达主机")
	}
}

// 执行总闸关了（这里是清空了 Web 密码）：管理命令同样发不出去，状态说清原因。
func TestSDKGateFollowsTheExecMasterSwitch(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	f.env.creds.set("", "", nil)
	// 清空密码后整个终端 REST 都不可用（403），所以这里直接问管理者：它自己的闸门也必须跟着总闸走。
	sdk := f.env.hub.sdk
	h, serr := sdk.Host(context.Background(), f.a.code, probeForce)
	if serr != nil || h.Status.State != SDKStateBlocked || h.Status.Reason != "exec_disabled" || h.Status.Message == "" {
		t.Fatalf("总闸关闭：%+v %+v", h.Status, serr)
	}
	if _, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpCheck, sdkOpParams{}, testUser, ""); serr == nil || serr.Status != 409 || serr.Reason != "exec_disabled" {
		t.Fatalf("总闸关闭时操作应被拒绝：%+v", serr)
	}
	if ss.count(sdkKindStatus) != 0 || f.sim.runCount() != 0 {
		t.Fatal("总闸关闭时不该提交任何运行")
	}
}

// 管理者在入口处就把停用 / 屏蔽的主机当作「没有这台主机」；执行闸门自己也必须拒绝它（纵深防御：入口以后被改了，也不会替它放行）。
func TestSDKExecGateRefusesAHostThatIsNotEnabledOnItsOwn(t *testing.T) {
	f := newExecFixture(t)
	f.attachSDKSim(t)
	ctx := context.Background()
	rec, err := f.env.hub.hostRecord(ctx, f.a.code)
	if err != nil || rec == nil {
		t.Fatalf("读主机记录：%v %v", rec, err)
	}
	if code, msg := f.env.hub.exec.sdkGate(ctx, *rec); code != "" || msg != "" {
		t.Fatalf("启用的主机应放行：%q %q", code, msg)
	}
	for _, status := range []string{termproto.HostStatusDisabled, termproto.HostStatusBlocked} {
		r := *rec
		r.Status = status
		if code, msg := f.env.hub.exec.sdkGate(ctx, r); code != termexec.CodeNotAllowed || msg == "" {
			t.Fatalf("状态 %s 应被拒绝：%q %q", status, code, msg)
		}
	}
}

// ---------- 核对 ----------

func sdkCheckOut(t *testing.T, installed, latest string, update bool) string {
	t.Helper()
	return emit(t, "check", bridgeinst.CheckResult{
		Platform: "linux-amd64", Installed: installed, Latest: latest, UpdateAvailable: update, Verified: true,
		HashSources: []string{"builtin"}, Via: "api", CheckedAt: "2026-12-08T10:00:00Z",
		Probe: []bridgeinst.ProbeResult{{Source: "github", OK: true, Millis: 90}},
	})
}

func TestSDKCheckReturnsTheResultAndKeepsIt(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	ss.set(func() { ss.check = sdkCheckOut(t, "1.0.0", "1.5.5", true) })
	f.sdkGet("") // 先有一份状态缓存：核对不改变主机现状，不该让它作废

	r := f.sdkPost("/check", map[string]any{"probe": true})
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	job := r.Body["job"].(map[string]any)
	chk, _ := job["check"].(map[string]any)
	if job["kind"] != "check" || job["state"] != sdkJobSucceeded || chk["latest"] != "1.5.5" || chk["update_available"] != true || !strings.Contains(job["message"].(string), "有新版本 1.5.5") {
		t.Fatalf("任务 = %v", job)
	}
	cmd := ss.last(sdkOpCheck)
	if !strings.Contains(cmd, "bridge check --json --probe") || !strings.HasSuffix(cmd, "</dev/null") {
		t.Fatalf("命令 = %q", cmd)
	}
	rec := f.dbRun(t, job["run_id"].(string))
	if rec.CredentialName != sdkCaller || rec.Thread != sdkThread || !strings.Contains(rec.Description, "核对官方桥") || rec.TimeoutSec != 90 {
		t.Fatalf("运行记录 = %+v", rec)
	}

	// 结果保留在主机卡片上（跨任务）；不带 probe 的核对命令里没有 --probe；核对不让状态缓存作废（没有多出一次探测）。
	h := sdkHostOf(t, f.sdkGet(""))
	if ss.count(sdkKindStatus) != 1 {
		t.Fatalf("核对不该让状态缓存作废：探测了 %d 次", ss.count(sdkKindStatus))
	}
	if c, _ := h["check"].(map[string]any); c == nil || c["latest"] != "1.5.5" {
		t.Fatalf("卡片上应保留核对结果：%v", h["check"])
	}
	if j, _ := h["job"].(map[string]any); j == nil || j["state"] != sdkJobSucceeded {
		t.Fatalf("卡片上应保留最近一次任务：%v", h["job"])
	}
	f.sdkPost("/check", nil)
	if strings.Contains(ss.last(sdkOpCheck), "--probe") {
		t.Fatalf("没要探测就不该带 --probe：%q", ss.last(sdkOpCheck))
	}

	// 审计：每次核对一条结束记录，署名是登录的人。
	rows := f.auditsOf(t, EvSDKCheck)
	if len(rows) != 2 || rows[0].Actor != testUser || rows[0].ActorKind != ActorHuman || rows[0].MachineCode != f.a.code || rows[0].Result != ResultOK {
		t.Fatalf("核对审计 = %+v", rows)
	}
}

func TestSDKCheckFailureIsTranslatedForHumans(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	ss.set(func() {
		ss.check = emitFail(t, "check", &bridgeinst.Error{Code: bridgeinst.CodeNoNetwork, Message: "连不上 api.github.com"})
		ss.exit[sdkOpCheck] = 1
	})
	r := f.sdkPost("/check", nil)
	job := r.Body["job"].(map[string]any)
	if r.Status != 200 || job["state"] != sdkJobFailed || job["code"] != "no_network" || !strings.Contains(job["message"].(string), "访问不到下载源") || !strings.Contains(job["message"].(string), "api.github.com") || job["next"] == nil {
		t.Fatalf("%d %v", r.Status, job)
	}
	fail := 0
	for _, a := range f.auditsOf(t, EvSDKCheck) {
		if a.Result == ResultFail && strings.Contains(a.Detail, "no_network") {
			fail++
		}
	}
	if fail != 1 {
		t.Fatalf("失败应写一条 fail 审计：%+v", f.audits(t))
	}
}

func TestSDKCheckPassesConfiguredMirrorsAndHidesTheirPrefixesInTheRecord(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	ss.set(func() { ss.check = sdkCheckOut(t, "", "1.5.5", true) })
	if _, err := f.env.store.UpdateTerminalSDKSettings(context.Background(), func(s *store.TerminalSDKSettings) {
		s.Mirrors = []store.SDKMirror{{Name: "fast", Prefix: "https://mirror.example.com/s3cr3t-token-123/gh/"}}
	}); err != nil {
		t.Fatal(err)
	}
	r := f.sdkPost("/check", nil)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if cmd := ss.last(sdkOpCheck); !strings.Contains(cmd, "--mirror 'fast=https://mirror.example.com/s3cr3t-token-123/gh/'") {
		t.Fatalf("主机上应收到完整的镜像前缀：%q", cmd)
	}
	rec := f.dbRun(t, r.Body["job"].(map[string]any)["run_id"].(string))
	if strings.Contains(rec.Command, "s3cr3t-token-123") || !strings.Contains(rec.Command, "--mirror 'fast=https://mirror.example.com/…'") {
		t.Fatalf("存下来的命令里镜像前缀必须脱敏：%q", rec.Command)
	}
	for _, a := range f.audits(t) {
		if strings.Contains(a.Detail, "s3cr3t-token-123") {
			t.Fatalf("审计里不该有镜像令牌：%+v", a)
		}
	}
}

// ---------- 安装 / 回退（任务机制）----------

func sdkInstallOut(t *testing.T) string {
	t.Helper()
	return emit(t, "install", bridgeinst.InstallResult{
		Version: "1.5.5", Previous: "1.0.0", Source: "github", HashSources: []string{"builtin"}, Verified: true,
		Downloaded: 30 << 20, ElapsedMS: 4000, SelfCheck: bridgeinst.SelfCheckResult{BridgeVersion: "1.5.5", Protocol: "bridge.v1", Millis: 250},
	})
}

const sdkInstallProgress = `{"event":"phase","phase":"download","message":"下载 1.5.5（github）"}` + "\n" +
	`{"event":"progress","phase":"download","bytes":5242880,"total":31457280,"source":"github"}` + "\n"

func (f *execFixture) waitSDKJob(t *testing.T, want string) *SDKJobView {
	t.Helper()
	var v *SDKJobView
	eventually(t, 10*time.Second, "任务到达 "+want, func() bool {
		h, serr := f.env.hub.sdk.Host(context.Background(), f.a.code, probeNever)
		if serr != nil || h.Job == nil {
			return false
		}
		v = h.Job
		return v.State == want
	})
	return v
}

func TestSDKInstallJobTracksProgressThenRefreshesTheStatus(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	release := make(chan struct{})
	ss.set(func() {
		ss.install = sdkInstallOut(t)
		ss.holds[sdkOpInstall] = []chan struct{}{release}
		ss.progress[sdkOpInstall] = sdkInstallProgress
	})
	sdk := f.env.hub.sdk

	j, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpInstall, sdkOpParams{Version: "1.5.5", Source: "github"}, testUser, "10.0.0.9")
	if serr != nil {
		t.Fatal(serr)
	}
	eventually(t, 15*time.Second, "读到下载进度", func() bool {
		v := j.view()
		return v.State == sdkJobRunning && v.Progress != nil && v.Progress.Bytes == 5242880 && v.Progress.Total == 31457280 && v.Phase == "download"
	})
	if v := j.view(); !strings.Contains(v.Message, "下载 1.5.5") || v.FinishedAt != nil || v.RunID == "" {
		t.Fatalf("进行中的任务 = %+v", v)
	}
	if cmd := ss.last(sdkOpInstall); !strings.Contains(cmd, "bridge install --json --version 1.5.5 --source github") {
		t.Fatalf("命令 = %q", cmd)
	}

	// 进行中不再另外探测，也不允许再开别的操作。
	if _, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpRollback, sdkOpParams{}, testUser, ""); serr == nil || serr.Status != 409 || serr.Code != "sdk_busy" {
		t.Fatalf("同一台主机同时只能有一个操作：%+v", serr)
	}
	before := ss.count(sdkKindStatus)
	f.sdkGet("?refresh=1")
	if ss.count(sdkKindStatus) != before {
		t.Fatal("安装进行中不该另外探测")
	}

	// 安装完成后，主机上现在有桥了：缓存作废，Hub 自动重新核对一次。
	ss.set(func() { ss.status = shimEnvelope(t, installedBridge(), nil) })
	close(release)
	<-j.done
	v := j.view()
	if v.State != sdkJobSucceeded || v.Install == nil || v.Install.Version != "1.5.5" || v.Install.Previous != "1.0.0" || v.FinishedAt == nil {
		t.Fatalf("完成的任务 = %+v", v)
	}
	if rec := f.dbRun(t, v.RunID); rec.TimeoutSec != 900 || rec.CredentialName != sdkCaller || !strings.Contains(rec.Description, "安装 / 更新官方 SDK 桥") {
		t.Fatalf("安装的运行记录 = %+v", rec)
	}
	eventually(t, 10*time.Second, "安装后自动重新核对", func() bool {
		h, _ := sdk.Host(context.Background(), f.a.code, probeNever)
		return h.Status.State == SDKStateReady && h.Status.Bridge != nil && h.Status.Bridge.Version == "1.0.0"
	})

	var start, end *model.TerminalAuditLog
	rows := f.auditsOf(t, EvSDKInstall)
	for i := range rows {
		switch {
		case strings.HasPrefix(rows[i].Detail, "start install"):
			start = &rows[i]
		case strings.HasPrefix(rows[i].Detail, "end install"):
			end = &rows[i]
		}
	}
	if len(rows) != 2 || start == nil || end == nil {
		t.Fatalf("安装应有开始与结束各一条审计：%+v", rows)
	}
	if !strings.Contains(start.Detail, "version=1.5.5") || !strings.Contains(start.Detail, "source=github") || start.Actor != testUser || start.IP != "10.0.0.9" || start.ActorKind != ActorHuman {
		t.Fatalf("开始审计 = %+v", start)
	}
	if !strings.Contains(end.Detail, "version=1.5.5") || end.Result != ResultOK || end.RunID == "" {
		t.Fatalf("结束审计 = %+v", end)
	}
}

func TestSDKInstallFailureKeepsTheReasonAndStillRefreshes(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	ss.set(func() {
		ss.install = emitFail(t, "install", &bridgeinst.Error{Code: bridgeinst.CodeHashMismatch, Message: "下载的文件校验和不符"})
		ss.exit[sdkOpInstall] = 1
	})
	j, serr := f.env.hub.sdk.StartOp(context.Background(), f.a.code, sdkOpInstall, sdkOpParams{}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	<-j.done
	v := j.view()
	if v.State != sdkJobFailed || v.Code != "hash_mismatch" || !strings.Contains(v.Message, "校验和不符") || v.Next == "" || v.Install != nil {
		t.Fatalf("%+v", v)
	}
	eventually(t, 5*time.Second, "失败后也重新核对（现状可能已变）", func() bool { return ss.count(sdkKindStatus) >= 1 })
	fail := false
	for _, a := range f.auditsOf(t, EvSDKInstall) {
		if a.Result == ResultFail && strings.Contains(a.Detail, "code=hash_mismatch") {
			fail = true
		}
	}
	if !fail {
		t.Fatalf("失败审计缺失：%+v", f.audits(t))
	}
}

func TestSDKRollbackAndShimInstallUseTheirOwnCommands(t *testing.T) {
	f := newExecFixture(t, withSDKShims(t)) // 装垫片要求 Hub 自己有垫片可分发
	ss := f.attachSDKSim(t)
	ss.set(func() {
		ss.rollback = emit(t, "rollback", bridgeinst.RollbackResult{From: "1.5.5", To: "1.0.0"})
		ss.shim = "垫片已安装\n"
	})
	sdk := f.env.hub.sdk
	j, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpRollback, sdkOpParams{}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	<-j.done
	if v := j.view(); v.State != sdkJobSucceeded || v.Rollback == nil || v.Rollback.To != "1.0.0" || !strings.Contains(ss.last(sdkOpRollback), "bridge rollback --json") || f.dbRun(t, v.RunID).TimeoutSec != 60 {
		t.Fatalf("%+v", v)
	}

	if _, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpShimInstall, sdkOpParams{}, testUser, ""); serr == nil || serr.Status != 400 {
		t.Fatalf("没有 Hub 地址不能装垫片：%+v", serr)
	}
	j, serr = sdk.StartOp(context.Background(), f.a.code, sdkOpShimInstall, sdkOpParams{Hub: "https://hub.example.com"}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	<-j.done
	if v := j.view(); v.State != sdkJobSucceeded || !strings.Contains(ss.last(sdkOpShimInstall), "RELAYMESH_SDK_INSTALL_BASE='https://hub.example.com'") || f.dbRun(t, v.RunID).TimeoutSec != 300 {
		t.Fatalf("%+v %q", v, ss.last(sdkOpShimInstall))
	}
	if _, serr := sdk.StartOp(context.Background(), f.a.code, "format-disk", sdkOpParams{}, testUser, ""); serr == nil || serr.Status != 400 {
		t.Fatalf("不认识的操作必须被拒绝：%+v", serr)
	}
}

func TestSDKOperationInputsAreValidatedBeforeAnythingRuns(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	sdk := f.env.hub.sdk
	for name, p := range map[string]sdkOpParams{
		"版本号注入": {Version: "1.5.5; rm -rf /"},
		"版本号乱写": {Version: "latest"},
		"下载源注入": {Source: "$(id)"},
		"下载源过长": {Source: strings.Repeat("a", 40)},
	} {
		if _, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpInstall, p, testUser, ""); serr == nil || serr.Status != 400 {
			t.Errorf("%s：%+v", name, serr)
		}
	}
	if ss.count(sdkOpInstall) != 0 || f.sim.runCount() != 0 {
		t.Fatal("参数不合法时不该有任何运行")
	}
	// 被拒绝的请求不占用「同一台主机一个操作」的名额。
	ss.set(func() { ss.check = sdkCheckOut(t, "", "1.5.5", true) })
	if _, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpCheck, sdkOpParams{}, testUser, ""); serr != nil {
		t.Fatalf("被拒绝的安装不该留下占位：%+v", serr)
	}
}

func TestSDKWaitingForAnOperationDoesNotTieItToTheRequest(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	release := make(chan struct{})
	ss.set(func() { ss.check = sdkCheckOut(t, "", "1.5.5", true); ss.holds[sdkOpCheck] = []chan struct{}{release} })
	sdk := f.env.hub.sdk
	j, serr := sdk.StartOp(context.Background(), f.a.code, sdkOpCheck, sdkOpParams{}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 调用方（浏览器）已经走了
	began := time.Now()
	if v := sdk.WaitOp(ctx, j); v.State != sdkJobRunning && v.State != sdkJobPending {
		t.Fatalf("调用方走了应立刻返回进行中的快照：%+v", v)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("调用方走了就不该继续等：等了 %v", took)
	}
	close(release)
	if v := f.waitSDKJob(t, sdkJobSucceeded); v.Check == nil || v.Check.Latest != "1.5.5" {
		t.Fatalf("任务应继续跑完：%+v", v)
	}
}

// 安装进行时若还有一次更早开始的探测没回来：它看到的是旧现状，回来之后不能盖掉安装后的新现状。
func TestSDKProbeStartedBeforeAnInstallNeverOverwritesTheFreshStatus(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	stale := make(chan struct{})
	ss.set(func() {
		ss.holds[sdkKindStatus] = []chan struct{}{stale} // 只拖住第一次探测
		ss.install = sdkInstallOut(t)
	})
	first := make(chan apiResult, 1)
	go func() { first <- f.sdkGet("") }()
	eventually(t, 5*time.Second, "旧探测到达主机", func() bool { return ss.count(sdkKindStatus) == 1 })

	// 这时装好了桥：之后的探测应看到「有桥」。
	ss.set(func() { ss.status = shimEnvelope(t, installedBridge(), nil) })
	j, serr := f.env.hub.sdk.StartOp(context.Background(), f.a.code, sdkOpInstall, sdkOpParams{}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	<-j.done
	sdk := f.env.hub.sdk
	eventually(t, 10*time.Second, "安装后的重新核对", func() bool {
		h, _ := sdk.Host(context.Background(), f.a.code, probeNever)
		return h.Status.State == SDKStateReady
	})

	close(stale) // 旧探测现在才回来（报告的是没有桥）
	if st := sdkStatusOf(t, <-first); st["state"] != SDKStateNoBridge {
		t.Fatalf("等着旧探测的调用方拿到的是它自己的结果：%v", st)
	}
	h, _ := sdk.Host(context.Background(), f.a.code, probeNever)
	if h.Status.State != SDKStateReady {
		t.Fatalf("旧探测不该盖掉新现状：%+v", h.Status)
	}
}

func TestSDKManagerShutsDownWithTheHub(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	release := make(chan struct{})
	ss.set(func() { ss.install = sdkInstallOut(t); ss.holds[sdkOpInstall] = []chan struct{}{release} })
	j, serr := f.env.hub.sdk.StartOp(context.Background(), f.a.code, sdkOpInstall, sdkOpParams{}, testUser, "")
	if serr != nil {
		t.Fatal(serr)
	}
	eventually(t, 5*time.Second, "任务在运行", func() bool { return j.view().RunID != "" })
	defer close(release)

	f.env.hub.cancel()
	done := make(chan struct{})
	go func() {
		f.env.hub.sdk.shutdown(8 * time.Second)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("管理任务没有随 Hub 关闭而收尾")
	}
	if v := j.view(); v.State != sdkJobFailed || v.Code != "interrupted" || !strings.Contains(v.Message, "不再跟踪") {
		t.Fatalf("被打断的任务应以失败收尾并说明原因：%+v", v)
	}
	if _, serr := f.env.hub.sdk.StartOp(context.Background(), f.a.code, sdkOpCheck, sdkOpParams{}, testUser, ""); serr == nil || serr.Code != "closing" {
		t.Fatalf("关闭后不该再接新任务：%+v", serr)
	}
}

// ---------- REST ----------

func TestSDKRoutesRequireALoggedInHuman(t *testing.T) {
	f := newExecFixture(t)
	f.attachSDKSim(t)
	for _, c := range [][2]string{
		{"GET", "/api/v1/terminal/sdk/hosts"}, {"GET", f.sdkURL("")}, {"POST", f.sdkURL("/check")},
	} {
		if r := f.env.call(c[0], c[1], nil); r.Status != 401 {
			t.Errorf("%s %s 没登录应 401，得到 %d", c[0], c[1], r.Status)
		}
		if r := f.env.call(c[0], c[1], nil, "Authorization", "Bearer "+execToken); r.Status != 401 {
			t.Errorf("%s %s 用 MCP 令牌应 401，得到 %d", c[0], c[1], r.Status)
		}
	}
	if f.sim.runCount() != 0 {
		t.Fatal("未授权的请求不该触发任何运行")
	}
}

func TestSDKRoutesRejectBadOrUnknownHosts(t *testing.T) {
	f := newExecFixture(t)
	f.attachSDKSim(t)
	auth := []string{"Authorization", humanAuth(testUser)}
	if r := f.env.call("GET", "/api/v1/terminal/sdk/hosts/not-a-code", nil, auth...); r.Status != 400 {
		t.Errorf("机器码格式不对应 400：%d %s", r.Status, r.Raw)
	}
	other := []byte(f.a.code)
	if other[len(other)-1] == '0' {
		other[len(other)-1] = '1'
	} else {
		other[len(other)-1] = '0'
	}
	unknown := "/api/v1/terminal/sdk/hosts/" + string(other)
	if r := f.env.call("GET", unknown, nil, auth...); r.Status != 404 || r.Body["code"] != "host_not_found" {
		t.Errorf("未知主机应 404：%d %s", r.Status, r.Raw)
	}
	if r := f.env.call("POST", unknown+"/check", nil, auth...); r.Status != 404 {
		t.Errorf("未知主机的核对应 404：%d %s", r.Status, r.Raw)
	}
	if r := f.sdkPost("/check", map[string]any{"probe": "yes"}); r.Status != 400 {
		t.Errorf("请求体类型不对应 400：%d %s", r.Status, r.Raw)
	}
	if f.sim.runCount() != 0 {
		t.Fatal("这些请求都不该产生运行")
	}
}

func TestSDKHostsListIsCacheOnlyAndShowsEveryEnabledHost(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	win, _ := f.addWindowsHost(t, "powershell")
	auth := []string{"Authorization", humanAuth(testUser)}

	r := f.env.call("GET", "/api/v1/terminal/sdk/hosts", nil, auth...)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	hub := r.Body["hub"].(map[string]any)
	if hub["shim_version"] != sdkshimver.Version {
		t.Fatalf("hub = %v", hub)
	}
	byCode := map[string]map[string]any{}
	for _, h := range r.Body["hosts"].([]any) {
		m := h.(map[string]any)
		byCode[m["machine_code"].(string)] = m
	}
	if len(byCode) != 2 || byCode[f.a.code]["status"].(map[string]any)["state"] != SDKStateUnknown || byCode[win.code]["status"].(map[string]any)["state"] != SDKStateUnsupported {
		t.Fatalf("列表 = %s", r.Raw)
	}
	if ss.count(sdkKindStatus) != 0 || f.sim.runCount() != 0 {
		t.Fatal("列表只看缓存，不在任何主机上执行命令")
	}
	// 某台主机探测过之后，列表里就是缓存的结果。
	f.sdkGet("")
	r = f.env.call("GET", "/api/v1/terminal/sdk/hosts", nil, auth...)
	for _, h := range r.Body["hosts"].([]any) {
		m := h.(map[string]any)
		if m["machine_code"] == f.a.code && m["status"].(map[string]any)["state"] != SDKStateNoBridge {
			t.Fatalf("列表应显示缓存的结果：%v", m["status"])
		}
	}
	if ss.count(sdkKindStatus) != 1 {
		t.Fatalf("列表不该再触发探测：%d", ss.count(sdkKindStatus))
	}
}

// 列表是只看缓存的：别的页面在探测时，列表不该跟着等，也不该把「进行中的探测」当成结果。
func TestSDKListNeverWaitsForAProbe(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	release := make(chan struct{})
	ss.set(func() { ss.holds[sdkKindStatus] = []chan struct{}{release} })
	first := make(chan apiResult, 1)
	go func() { first <- f.sdkGet("") }()
	eventually(t, 5*time.Second, "探测在主机上进行", func() bool { return ss.count(sdkKindStatus) == 1 })

	began := time.Now()
	r := f.env.call("GET", "/api/v1/terminal/sdk/hosts", nil, "Authorization", humanAuth(testUser))
	if took := time.Since(began); r.Status != 200 || took > 3*time.Second {
		t.Fatalf("列表不该等探测：%d，等了 %v", r.Status, took)
	}
	for _, h := range r.Body["hosts"].([]any) {
		if st := h.(map[string]any)["status"].(map[string]any); st["state"] != SDKStateUnknown {
			t.Fatalf("探测还没回来，列表只能给「还没核对」：%v", st)
		}
	}
	close(release)
	if st := sdkStatusOf(t, <-first); st["state"] != SDKStateNoBridge {
		t.Fatalf("探测回来后的状态 = %v", st)
	}
}

func TestSDKDisabledHostsAreNotManaged(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	if r := f.env.call("POST", "/api/v1/terminal/hosts/"+f.a.code+"/disable", nil, f.adm...); r.Status != 200 {
		t.Fatalf("停用：%d %s", r.Status, r.Raw)
	}
	auth := []string{"Authorization", humanAuth(testUser)}
	if r := f.env.call("GET", "/api/v1/terminal/sdk/hosts", nil, auth...); r.Status != 200 || len(r.Body["hosts"].([]any)) != 0 {
		t.Fatalf("停用的主机不该出现在列表里：%d %s", r.Status, r.Raw)
	}
	if r := f.sdkGet(""); r.Status != 404 {
		t.Fatalf("停用的主机查看应 404：%d %s", r.Status, r.Raw)
	}
	if r := f.sdkPost("/check", nil); r.Status != 404 {
		t.Fatalf("停用的主机核对应 404：%d %s", r.Status, r.Raw)
	}
	if ss.count(sdkKindStatus) != 0 || f.sim.runCount() != 0 {
		t.Fatal("停用的主机上不该执行任何命令")
	}
}

func TestSDKViewsNeverCarryUnsanitizedHostText(t *testing.T) {
	f := newExecFixture(t)
	ss := f.attachSDKSim(t)
	evil := "\u202eevil\x07" + strings.Repeat("x", 2000)
	ss.set(func() {
		ss.status = shimEnvelope(t, installedBridge(), func(m map[string]any) {
			m["key"] = map[string]any{"ready": false, "source": "none", "problem": evil}
			m["hazards"] = []map[string]any{{"code": "c" + evil, "message": evil}}
			m["capabilities"] = []string{"bridge-install-v1", evil}
		})
	})
	raw, _ := json.Marshal(sdkStatusOf(t, f.sdkGet("")))
	s := string(raw)
	if strings.ContainsRune(s, '\u202e') || strings.Contains(s, `\u0007`) || len(s) > 6000 {
		t.Fatalf("主机给的文字必须净化并限长（长度 %d）：%.300s", len(s), s)
	}
}
