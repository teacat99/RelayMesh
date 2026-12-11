package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/agentstate"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sessionprompt"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// GUI 客户端唤醒（#295）在 Hub 一侧的测试：假主机按剧本回 gui_res，断言 Hub 的闸门、速率与冷却、传输层归一化、
// 回退、审计、聊天系统行与对外接口。Agent 一侧的授权与界面操作在 internal/agent 与 internal/agent/guiwake 的测试里。

const (
	guiWF       = "wf-gui"
	guiConvA    = "3f1c2a9e-1b2d-4c3e-8f4a-5b6c7d8e9f01"
	guiConvB    = "0b1c2d3e-4f50-4a61-8b72-93a4b5c6d7e8"
	guiConvNew  = "9a8b7c6d-5e4f-4a3b-9c2d-1e0f9a8b7c6d"
	guiRepoTest = "repo:github.com/teacat99/relaymesh-private"
	guiGhost    = "RM-Z21W-P71C-T4WR-8HN8" // 格式合法、校验位正确，但没有登记过的机器码
	guiPath     = "/api/v1/terminal/gui-wake"
	// guiMarker 写进测试用的唤醒词模板：它出现在哪里，就说明唤醒词的文字被带到了哪里。
	guiMarker = "ZZMARK7781"
)

var guiWho = guiActor{Name: testUser, IP: "10.0.0.5"}

// ---------- 假主机：Cursor 客户端那一端 ----------

type guiSim struct {
	a *fakeAgent

	mu    sync.Mutex
	reqs  []termproto.GuiReq
	reply func(termproto.GuiReq) *termproto.GuiRes // nil 用默认应答（一次完整成功的动作）；返回 nil 表示不应答
	gate  chan struct{}                            // 非空时，应答要等它关闭
}

func attachGuiSim(a *fakeAgent) *guiSim {
	s := &guiSim{a: a}
	prev := a.extra
	a.extra = func(t string, data []byte) {
		if t == termproto.TGuiReq {
			var req termproto.GuiReq
			_ = json.Unmarshal(data, &req)
			s.mu.Lock()
			s.reqs = append(s.reqs, req)
			s.mu.Unlock()
			go s.serve(req)
			return
		}
		if prev != nil {
			prev(t, data)
		}
	}
	return s
}

func (s *guiSim) serve(req termproto.GuiReq) {
	s.mu.Lock()
	gate, reply := s.gate, s.reply
	s.mu.Unlock()
	if gate != nil {
		<-gate
	}
	var res *termproto.GuiRes
	if reply != nil {
		res = reply(req)
	} else {
		res = defaultGuiReply(req)
	}
	if res == nil {
		return
	}
	out := *res
	out.T = termproto.TGuiRes
	if out.Req == 0 {
		out.Req = req.Req
	}
	s.a.send(out)
}

func guiProbeSnapshot(selected string) *termproto.GuiProbe {
	return &termproto.GuiProbe{
		Reachable: true, Browser: "Chrome/148.0.0.0", Pages: 1, Selectors: "test-1", Selected: selected, RowsTotal: 1,
		Rows: []termproto.GuiProbeRow{{ID: guiConvA, Repo: guiRepoTest, State: "Completed", Mounted: true}},
	}
}

func defaultGuiReply(req termproto.GuiReq) *termproto.GuiRes {
	switch req.Op {
	case termproto.GuiOpProbe:
		return &termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: guiProbeSnapshot(""), Ms: 20}
	case termproto.GuiOpResume:
		return &termproto.GuiRes{
			Outcome: termproto.GuiOutcomeSent, Conv: req.Conv, State: termproto.GuiStateRunning, Ms: 900,
			Evidence: []string{"selected", "typed", "send_clicked", "bubble_seen", "restored"},
		}
	}
	return &termproto.GuiRes{
		Outcome: termproto.GuiOutcomeSent, Conv: guiConvNew, State: termproto.GuiStateRunning, Ms: 1500,
		Evidence: []string{"new_agent_clicked", "typed", "send_clicked", "new_row"},
	}
}

// guiAnswer 做一个固定应答的剧本。
func guiAnswer(res termproto.GuiRes) func(termproto.GuiReq) *termproto.GuiRes {
	return func(termproto.GuiReq) *termproto.GuiRes { r := res; return &r }
}

func guiNotSent(code string) func(termproto.GuiReq) *termproto.GuiRes {
	return guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: code, Msg: "test: " + code})
}

func guiUnknown() func(termproto.GuiReq) *termproto.GuiRes {
	return guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeUnknown, Code: termproto.GuiErrOutcomeUnknown, Msg: "test: no evidence"})
}

func (s *guiSim) on(f func(termproto.GuiReq) *termproto.GuiRes) {
	s.mu.Lock()
	s.reply = f
	s.mu.Unlock()
}

func (s *guiSim) requests() []termproto.GuiReq {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]termproto.GuiReq(nil), s.reqs...)
}

func (s *guiSim) count() int { return len(s.requests()) }

// hold 让之后的请求都停在应答之前，直到调用返回的 release（测试结束时也会放开，不留下卡住的协程）。
func (s *guiSim) hold(t *testing.T) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	s.mu.Lock()
	s.gate = gate
	s.mu.Unlock()
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return release
}

func (s *guiSim) waitFor(t *testing.T, n int) {
	t.Helper()
	eventually(t, 2*time.Second, fmt.Sprintf("假主机收到 %d 个 gui_req", n), func() bool { return s.count() >= n })
}

// ---------- 夹具 ----------

type guiFixture struct {
	*execFixture
	gs  *guiSim
	svc *guiWakeService
	cfg store.GuiWakeConfig
}

// newGuiFixture 建一台已启用、已允许模型访问、GUI 唤醒已由主机所有者开启（允许 probe / resume / new）的主机，
// 并配好工作流 guiWF 的目标；这个工作流里有一个已停止（空闲）的对话 guiConvA。时钟是假的，可以用 env.clock.Advance 推进。
func newGuiFixture(t *testing.T, opts ...envOption) *guiFixture {
	t.Helper()
	env := newTestEnv(t, append([]envOption{withExec(), withFakeClock()}, opts...)...)
	meta := testMeta("exec-host")
	meta.GuiWake, meta.GuiWakeOps = termproto.GuiWakeOn, "probe,resume,new"
	a := env.enrollAgent(meta, "build box")
	sim := attachSim(a)
	gs := attachGuiSim(a)
	f := &execFixture{env: env, a: a, sim: sim, adm: env.admin(), svc: env.hub.Exec()}
	sim.reportHolder(false, true)
	eventually(t, 2*time.Second, "Hub 识别主机的 GUI 唤醒能力", func() bool {
		ag := env.hub.onlineAgent(a.code)
		if ag == nil {
			return false
		}
		ok, _, _, _ := ag.guiSupport()
		return ok
	})
	f.setModel(t, map[string]any{"allow_model": true})
	g := &guiFixture{execFixture: f, gs: gs, svc: env.hub.guiWake}
	g.setTarget(t, store.GuiWakeTarget{ID: "t1", WorkflowID: guiWF, Host: a.code, Repo: guiRepoTest})
	g.session(t, guiWF, guiConvA, agentstate.EvPrompt)
	g.session(t, guiWF, guiConvA, agentstate.EvStop)
	return g
}

func (g *guiFixture) putConfig(t *testing.T, cfg store.GuiWakeConfig) {
	t.Helper()
	if res := g.env.call("PUT", guiPath+"/targets", cfg, g.adm...); res.Status != 200 {
		t.Fatalf("保存 GUI 唤醒目标失败: %d %s", res.Status, res.Raw)
	}
	g.cfg = cfg
}

// setTarget 按目标编号新增或替换一个目标。
func (g *guiFixture) setTarget(t *testing.T, tg store.GuiWakeTarget) {
	t.Helper()
	cfg := store.GuiWakeConfig{Targets: append([]store.GuiWakeTarget(nil), g.cfg.Targets...), Default: g.cfg.Default}
	for i := range cfg.Targets {
		if cfg.Targets[i].ID == tg.ID {
			cfg.Targets[i] = tg
			g.putConfig(t, cfg)
			return
		}
	}
	cfg.Targets = append(cfg.Targets, tg)
	g.putConfig(t, cfg)
}

// session 让 wf 里的对话 conv 有一个 hook 汇报过的会话（主机 exec-host、目录 /work/app、编辑器）。
// ev 决定它此刻的状态：EvStop = 空闲，EvPrompt = 运行中。每次调用先把假时钟推进 1 秒，事件的先后因此是确定的。
func (g *guiFixture) session(t *testing.T, wf, conv, ev string) {
	t.Helper()
	g.env.clock.Advance(time.Second)
	g.sessionEvent(t, wf, conv, "exec-host", "/work/app", "ide", ev, g.env.clock.Now())
}

// useMarkerTemplate 给工作流配一个能认出来的唤醒词模板（续聊 / 新开各一个）。
func (g *guiFixture) useMarkerTemplate(t *testing.T, wf string) {
	t.Helper()
	for kind, word := range map[sessionprompt.Kind]string{sessionprompt.KindResume: "续聊", sessionprompt.KindNew: "新开"} {
		// 模板里故意带换行、制表与连续空格：渲染结果必须先压成单行，才是输得进窗口的唤醒词。
		text := guiMarker + "\n  " + word + "\t请处理工作流  %workflow"
		if _, _, err := g.env.store.SaveWakeTemplate(context.Background(), wf, kind, text, "tester", g.env.clock.Now()); err != nil {
			t.Fatalf("保存唤醒词模板（%v）: %v", kind, err)
		}
	}
}

func (g *guiFixture) preview(wf, action string) GuiWakePreview {
	return g.svc.Preview(context.Background(), GuiWakeRequest{WorkflowID: wf, Action: action})
}

func (g *guiFixture) run(wf, action string, fallback bool) (*GuiWakeResult, error) {
	return g.svc.Run(context.Background(), GuiWakeRequest{WorkflowID: wf, Action: action, Fallback: fallback}, guiWho)
}

func (g *guiFixture) mustRun(t *testing.T, wf, action string, fallback bool) *GuiWakeResult {
	t.Helper()
	res, err := g.run(wf, action, fallback)
	if err != nil {
		t.Fatalf("运行 %s/%s 被拒绝: %v", wf, action, err)
	}
	return res
}

// allAudits 取全部终端审计（旧的在前）。
func (g *guiFixture) allAudits(t *testing.T) []model.TerminalAuditLog {
	t.Helper()
	logs, err := g.env.store.ListTerminalAudit(context.Background(), 500, 0)
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(logs, func(i, j int) bool { return logs[i].ID < logs[j].ID })
	return logs
}

func (g *guiFixture) guiAudits(t *testing.T, event string) []model.TerminalAuditLog {
	t.Helper()
	var out []model.TerminalAuditLog
	for _, l := range g.allAudits(t) {
		if l.Event == event {
			out = append(out, l)
		}
	}
	return out
}

// seedAudit 直接往审计里写一条 GUI 唤醒记录（模拟更早发生的事、或 Hub 重启之前发生的事）。
func (g *guiFixture) seedAudit(t *testing.T, at time.Time, wf, action, phase, idem string, kv ...string) {
	t.Helper()
	e := &model.TerminalAuditLog{
		CreatedAt: at, Event: EvGuiWakeRun, Result: ResultOK, MachineCode: g.a.code, Actor: testUser,
		Detail: guiDetail(phase, action, idem, wf, kv...),
	}
	if err := g.env.store.AppendTerminalAudit(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

// addSSHHost 登记一台 SSH 主机（机器码 guiGhost，允许模型访问）：SSH 主机上没有 Cursor 客户端可以唤醒。
func (g *guiFixture) addSSHHost(t *testing.T) {
	t.Helper()
	rec := &model.TerminalHost{MachineCode: guiGhost, Kind: model.HostKindSSH, Status: termproto.HostStatusEnabled, Hostname: "ssh-box", AllowModel: true}
	if err := g.env.store.CreateSSHHost(context.Background(), rec); err != nil {
		t.Fatalf("登记 SSH 主机: %v", err)
	}
}

func (g *guiFixture) linkedConv(wf string) string {
	return g.env.store.AgentLinkOf(context.Background(), wf).ConversationID
}

// saveFallbackPreset 给 guiWF 配一个会话页「运行」按钮会提供的 CLI 唤醒预设，并让假主机把 CLI 运行立即做完。
func (g *guiFixture) saveFallbackPreset(t *testing.T) {
	t.Helper()
	g.saveLauncherAt(t, "p1", "续聊", g.a.code, "/work/app", map[string]any{"workflow_id": guiWF})
	g.completeWith(launcherResultOut)
}

func wantGuiRefusal(t *testing.T, err error, code string, status int) {
	t.Helper()
	we, ok := err.(*wakeError)
	if !ok || we.Code != code || we.Status != status {
		t.Fatalf("期望被拒绝（%d %q），得到 %v", status, code, err)
	}
}

func guiResultMap(t *testing.T, r apiResult) map[string]any {
	t.Helper()
	m, ok := r.Body["result"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 result: %d %s", r.Status, r.Raw)
	}
	return m
}

func hasEvidence(res *GuiWakeResult, want string) bool {
	for _, e := range res.Evidence {
		if e == want {
			return true
		}
	}
	return false
}

// ---------- 目标配置 ----------

func TestGuiWake_TargetsREST(t *testing.T) {
	g := newGuiFixture(t)
	login := []string{"Authorization", humanAuth(testUser)}

	// 读：登录即可；夹具配好的目标在里面。
	res := g.env.call("GET", guiPath+"/targets", nil, login...)
	if res.Status != 200 {
		t.Fatalf("读取目标: %d %s", res.Status, res.Raw)
	}
	cfg, _ := res.Body["config"].(map[string]any)
	targets, _ := cfg["targets"].([]any)
	if len(targets) != 1 || targets[0].(map[string]any)["workflow_id"] != guiWF {
		t.Fatalf("目标不对: %s", res.Raw)
	}

	// 写：要刚刚解锁。
	body := map[string]any{"targets": []any{map[string]any{"id": "t9", "workflow_id": "wf-x", "host": g.a.code, "repo": guiRepoTest}}}
	if r := g.env.call("PUT", guiPath+"/targets", body, login...); r.Status != http.StatusForbidden || r.str("code") != "unlock_required" {
		t.Fatalf("没解锁不能改目标: %d %s", r.Status, r.Raw)
	}
	if r := g.env.call("PUT", guiPath+"/targets", body); r.Status != http.StatusUnauthorized {
		t.Fatalf("没登录不能改目标: %d %s", r.Status, r.Raw)
	}

	// 不合法的配置原样拒绝，并给出稳定的错误码；原来的配置不变。
	bad := map[string]any{"targets": []any{map[string]any{"id": "t9", "workflow_id": "wf-x", "host": "not-a-machine-code"}}}
	if r := g.env.call("PUT", guiPath+"/targets", bad, g.adm...); r.Status != http.StatusBadRequest || r.str("code") != "bad_targets" {
		t.Fatalf("不合法的目标应被拒绝: %d %s", r.Status, r.Raw)
	}
	if cur, err := g.env.store.GetGuiWakeConfig(context.Background()); err != nil || len(cur.Targets) != 1 || cur.Targets[0].ID != "t1" {
		t.Fatalf("被拒绝的写入不该改动配置: %+v %v", cur, err)
	}

	// 主机码不分大小写与连字符，按规范形式保存。
	lax := strings.ToLower(strings.ReplaceAll(g.a.code, "-", ""))
	ok := map[string]any{
		"targets": []any{map[string]any{"id": "t9", "workflow_id": "wf-x", "host": lax, "repo": guiRepoTest}},
		"default": map[string]any{"host": lax},
	}
	if r := g.env.call("PUT", guiPath+"/targets", ok, g.adm...); r.Status != 200 {
		t.Fatalf("保存目标: %d %s", r.Status, r.Raw)
	}
	cur, err := g.env.store.GetGuiWakeConfig(context.Background())
	if err != nil || len(cur.Targets) != 1 || cur.Targets[0].Host != g.a.code || cur.Default == nil || cur.Default.Host != g.a.code {
		t.Fatalf("主机码应按规范形式保存: %+v %v", cur, err)
	}

	// 默认目标：没有专属目标的工作流用它。
	pv := g.preview("wf-anything", "resume")
	if pv.Target == nil || pv.Target.Source != "default" || pv.Target.Host != g.a.code {
		t.Fatalf("应使用默认目标: %+v", pv.Target)
	}

	// 每次修改都有审计（只记条数，不记内容）。
	rows := g.guiAudits(t, EvGuiWakeTargets)
	if len(rows) != 2 { // 夹具里保存了一次、这里成功保存了一次；被拒绝的（没解锁、不合法）不记
		t.Fatalf("目标配置的审计条数不对: %d", len(rows))
	}
	if d := rows[len(rows)-1].Detail; d != "targets=1 default=yes" || rows[len(rows)-1].Actor != testUser {
		t.Fatalf("审计明细不对: %+v", rows[len(rows)-1])
	}
}

// ---------- 预览 ----------

func TestGuiWake_PreviewIsReadOnlyAndShowsTheWholePlan(t *testing.T) {
	g := newGuiFixture(t)
	g.useMarkerTemplate(t, guiWF)

	pv := g.preview(guiWF, "resume")
	if !pv.CanRun || len(pv.Issues) != 0 {
		t.Fatalf("应能运行: %+v", pv.Issues)
	}
	tg := pv.Target
	if tg == nil || tg.Host != g.a.code || tg.HostName != "build box" || !tg.Online || tg.Repo != guiRepoTest || tg.TextMode != store.GuiTextTemplate || tg.Source != "t1" {
		t.Fatalf("目标不对: %+v", tg)
	}
	if pv.ConversationID != guiConvA {
		t.Fatalf("续聊要接的对话不对: %q", pv.ConversationID)
	}
	if !strings.Contains(pv.Text, guiMarker) || !strings.Contains(pv.Text, "续聊") || strings.Contains(pv.Text, "新开") || !strings.Contains(pv.Text, guiWF) ||
		pv.TextLayer != string(store.WakeLayerSession) || pv.TextChars != utf8.RuneCountInString(pv.Text) || strings.ContainsAny(pv.Text, "\r\n\t") {
		t.Fatalf("唤醒词不对: %q（%s，%d 字）", pv.Text, pv.TextLayer, pv.TextChars)
	}
	if want := guiMarker + " 续聊 请处理工作流 " + guiWF; pv.Text != want {
		t.Fatalf("模板里的换行、制表与连续空格应被压成单个空格: %q（要 %q）", pv.Text, want)
	}
	warns := strings.Join(pv.Warnings, "|")
	for _, want := range []string{"用户消息", "空闲"} {
		if !strings.Contains(warns, want) {
			t.Fatalf("提醒里应有 %q: %v", want, pv.Warnings)
		}
	}
	if pv.Fallback != nil {
		t.Fatalf("没有 CLI 唤醒预设时不该给回退: %+v", pv.Fallback)
	}

	pn := g.preview(guiWF, "new")
	if !pn.CanRun || pn.ConversationID != "" || !strings.Contains(strings.Join(pn.Warnings, "|"), "模型用量") ||
		!strings.Contains(pn.Text, guiMarker) || !strings.Contains(pn.Text, "新开") || strings.Contains(pn.Text, "续聊") {
		t.Fatalf("新开会话的预览不对: %+v", pn)
	}

	// 预览只读：不碰主机、不写审计、不留聊天行。
	if n := g.gs.count(); n != 0 {
		t.Fatalf("预览不该碰主机: %d", n)
	}
	if rows := g.guiAudits(t, EvGuiWakeRun); len(rows) != 0 {
		t.Fatalf("预览不该写运行审计: %d", len(rows))
	}
	if lines := g.chatTexts(guiWF); len(lines) != 0 {
		t.Fatalf("预览不该留聊天行: %v", lines)
	}

	// REST：登录即可预览。
	login := []string{"Authorization", humanAuth(testUser)}
	r := g.env.call("POST", guiPath+"/preview", map[string]any{"workflow_id": guiWF, "action": "resume"}, login...)
	prev, _ := r.Body["preview"].(map[string]any)
	if r.Status != 200 || prev["can_run"] != true || prev["conversation_id"] != guiConvA {
		t.Fatalf("REST 预览: %d %s", r.Status, r.Raw)
	}
}

func TestGuiWake_PlainTextModeIsResumeOnly(t *testing.T) {
	g := newGuiFixture(t)
	g.setTarget(t, store.GuiWakeTarget{ID: "t1", WorkflowID: guiWF, Host: g.a.code, Repo: guiRepoTest, TextMode: store.GuiTextPlain})

	pv := g.preview(guiWF, "resume")
	if !pv.CanRun || pv.Text != guiPlainText || pv.TextLayer != "plain" {
		t.Fatalf("plain 续聊只发「继续」: %+v", pv)
	}
	res := g.mustRun(t, guiWF, "resume", false)
	if res.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("应已发出: %+v", res)
	}
	if reqs := g.gs.requests(); len(reqs) != 1 || reqs[0].Text != guiPlainText {
		t.Fatalf("主机收到的文字不对: %+v", reqs)
	}

	// 新会话的初始提示词必须带工作流编号，不能是 plain。
	pn := g.preview(guiWF, "new")
	if pn.CanRun || len(pn.Issues) != 1 || pn.Issues[0].Code != guiCodePlainNew {
		t.Fatalf("new + plain 应被拒绝，而且只报这一个原因: %+v", pn.Issues)
	}
}

// 预览与运行是同一份判断：预览说不能运行的原因，就是真的点运行时被拒绝的原因，而且被拒绝的运行绝不会到达主机。
func TestGuiWake_RefusalsAreTheSameInPreviewAndRun(t *testing.T) {
	cases := []struct {
		name   string
		req    GuiWakeRequest
		mutate func(t *testing.T, g *guiFixture)
		want   string
		status int
	}{
		{"缺工作流", GuiWakeRequest{Action: "resume"}, nil, guiCodeNoWorkflow, 400},
		{"工作流编号太长", GuiWakeRequest{WorkflowID: strings.Repeat("x", store.MaxGuiWakeWorkflowRunes+1), Action: "resume"}, nil, guiCodeBadRequest, 400},
		{"不认识的动作", GuiWakeRequest{WorkflowID: guiWF, Action: "fly"}, nil, guiCodeBadAction, 400},
		{"没有目标", GuiWakeRequest{WorkflowID: "wf-none", Action: "resume"}, nil, guiCodeNoTarget, 409},
		{"目标主机没有登记", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setTarget(t, store.GuiWakeTarget{ID: "t1", WorkflowID: guiWF, Host: guiGhost, Repo: guiRepoTest})
		}, guiCodeHostMissing, 404},
		{"目标是 SSH 主机", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.addSSHHost(t)
			g.setTarget(t, store.GuiWakeTarget{ID: "t1", WorkflowID: guiWF, Host: guiGhost, Repo: guiRepoTest})
		}, termexec.CodeHostLegacy, 409},
		{"主机没开模型访问", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setModel(t, map[string]any{"allow_model": false})
		}, termexec.CodeHostOff, 409},
		{"全局暂停", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			if r := g.env.call("POST", "/api/v1/terminal/exec/pause", map[string]any{"scope": "all"}, "Authorization", humanAuth(testUser)); r.Status != 200 {
				t.Fatalf("暂停: %d %s", r.Status, r.Raw)
			}
		}, termexec.CodePaused, 409},
		{"这台主机暂停", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			if r := g.env.call("POST", "/api/v1/terminal/exec/pause", map[string]any{"scope": "host", "machine_code": g.a.code}, "Authorization", humanAuth(testUser)); r.Status != 200 {
				t.Fatalf("暂停: %d %s", r.Status, r.Raw)
			}
		}, termexec.CodePaused, 409},
		{"主机不在线", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.a.close()
			eventually(t, 2*time.Second, "Hub 看到主机离线", func() bool {
				ag := g.env.hub.onlineAgent(g.a.code)
				return ag == nil || !ag.isEnabled()
			})
		}, termexec.CodeHostOffline, 409},
		{"Agent 太旧不支持", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setGuiMeta("", "")
		}, termexec.CodeHostLegacy, 409},
		{"本机一票否决", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.sim.reportHolder(true, true)
			eventually(t, 2*time.Second, "Hub 看到本机的一票否决", func() bool {
				_, denied, _, _ := g.env.hub.onlineAgent(g.a.code).guiSupport()
				return denied
			})
		}, termexec.CodeHostDenied, 409},
		{"主机所有者没在本机开启", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setGuiMeta(termproto.GuiWakeOff, "probe,resume,new")
		}, termproto.GuiErrDisabled, 409},
		{"主机所有者没允许这个动作", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setGuiMeta(termproto.GuiWakeOn, "probe,new")
		}, termproto.GuiErrOpNotAllowed, 409},
		{"执行模式只读", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setModel(t, map[string]any{"exec_mode": "readonly"})
		}, termexec.CodeReadonly, 409},
		{"执行模式需批准", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setModel(t, map[string]any{"exec_mode": "approve"})
		}, termexec.CodeModeDenied, 409},
		{"新开会话没配仓库", GuiWakeRequest{WorkflowID: guiWF, Action: "new"}, func(t *testing.T, g *guiFixture) {
			g.setTarget(t, store.GuiWakeTarget{ID: "t1", WorkflowID: guiWF, Host: g.a.code})
		}, guiCodeNoRepo, 409},
		{"新开会话不能用 plain", GuiWakeRequest{WorkflowID: guiWF, Action: "new"}, func(t *testing.T, g *guiFixture) {
			g.setTarget(t, store.GuiWakeTarget{ID: "t1", WorkflowID: guiWF, Host: g.a.code, Repo: guiRepoTest, TextMode: store.GuiTextPlain})
		}, guiCodePlainNew, 409},
		{"续聊：不知道接哪个对话", GuiWakeRequest{WorkflowID: "wf-noconv", Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: "wf-noconv", Host: g.a.code, Repo: guiRepoTest})
		}, guiCodeNoConv, 409},
		{"续聊：对话编号不是 UUID", GuiWakeRequest{WorkflowID: "wf-badconv", Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: "wf-badconv", Host: g.a.code, Repo: guiRepoTest})
			g.session(t, "wf-badconv", "chat-9", agentstate.EvStop)
		}, guiCodeBadConv, 409},
		{"续聊：对话还在运行", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			g.session(t, guiWF, guiConvA, agentstate.EvPrompt)
		}, "conversation_live", 409},
		{"新开会话：工作流里已有智能体在运行", GuiWakeRequest{WorkflowID: guiWF, Action: "new"}, func(t *testing.T, g *guiFixture) {
			g.session(t, guiWF, guiConvA, agentstate.EvPrompt)
		}, "conversation_live", 409},
		{"唤醒词渲染出来不合规", GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, func(t *testing.T, g *guiFixture) {
			// 模板里夹一个零宽字符：能存，但渲染结果不能直接输进别人的输入框。
			if _, _, err := g.env.store.SaveWakeTemplate(context.Background(), guiWF, sessionprompt.KindResume, "接着处理 %workflow\u200b吧", "tester", g.env.clock.Now()); err != nil {
				t.Skipf("模板校验不让存带零宽字符的模板，换一种方式构造: %v", err)
			}
		}, guiCodeTextInvalid, 409},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGuiFixture(t)
			if tc.mutate != nil {
				tc.mutate(t, g)
			}
			pv := g.svc.Preview(context.Background(), tc.req)
			if pv.CanRun || len(pv.Issues) == 0 || pv.Issues[0].Code != tc.want || strings.TrimSpace(pv.Issues[0].Message) == "" {
				t.Fatalf("预览应因 %s 不能运行: %+v", tc.want, pv.Issues)
			}
			_, err := g.svc.Run(context.Background(), tc.req, guiWho)
			wantGuiRefusal(t, err, tc.want, tc.status)
			if n := g.gs.count(); n != 0 {
				t.Fatalf("被拒绝的运行不该到达主机: %d", n)
			}
			if rows := g.guiAudits(t, EvGuiWakeRun); len(rows) != 0 {
				t.Fatalf("被拒绝的运行不该写运行审计: %d", len(rows))
			}
			if lines := g.chatTexts(guiWF); len(lines) != 0 {
				t.Fatalf("被拒绝的运行不该留聊天行: %v", lines)
			}
		})
	}
}

// 模型执行总闸没开时，GUI 唤醒与 CLI 唤醒一样整个不可用。
func TestGuiWake_MasterSwitchOffRefusesEverything(t *testing.T) {
	env := newTestEnv(t) // 没有 withExec
	svc := env.hub.guiWake
	req := GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}
	if pv := svc.Preview(context.Background(), req); pv.CanRun || len(pv.Issues) != 1 || pv.Issues[0].Code != termexec.CodeDisabled {
		t.Fatalf("总闸关闭时预览应被拒绝: %+v", pv.Issues)
	}
	_, err := svc.Run(context.Background(), req, guiWho)
	wantGuiRefusal(t, err, termexec.CodeDisabled, 409)
	_, err = svc.Probe(context.Background(), guiGhost, "", guiWho)
	wantGuiRefusal(t, err, termexec.CodeDisabled, 409)
}

// setGuiMeta 改 Hub 眼里这台主机自报的 GUI 唤醒开关与允许的动作（模拟主机所有者在本机改了同意文件之后重连）。
func (g *guiFixture) setGuiMeta(mode, ops string) {
	ag := g.env.hub.onlineAgent(g.a.code)
	ag.mu.Lock()
	ag.meta.GuiWake, ag.meta.GuiWakeOps = mode, ops
	ag.mu.Unlock()
}

// ---------- 运行 ----------

func TestGuiWake_ResumeTypesThePreviewedTextAndLeavesNoTextBehind(t *testing.T) {
	g := newGuiFixture(t)
	g.useMarkerTemplate(t, guiWF)
	pv := g.preview(guiWF, "resume")

	res := g.mustRun(t, guiWF, "resume", false)
	if res.Outcome != termproto.GuiOutcomeSent || res.Action != "resume" || res.Host != g.a.code || res.ConversationID != guiConvA ||
		res.State != termproto.GuiStateRunning || !hasEvidence(res, "send_clicked") || res.Ms != 900 || len(res.Notes) != 0 || res.Fallback != nil {
		t.Fatalf("结果不对: %+v", res)
	}

	// 主机收到的就是预览里看到的那句话，别的一概没有。
	reqs := g.gs.requests()
	if len(reqs) != 1 {
		t.Fatalf("主机应恰好收到 1 个请求: %d", len(reqs))
	}
	r := reqs[0]
	if r.T != termproto.TGuiReq || r.Op != termproto.GuiOpResume || r.Conv != guiConvA || r.Repo != guiRepoTest || r.Text != pv.Text || r.Req == 0 || !termproto.ValidGuiIdem(r.Idem) {
		t.Fatalf("请求不对: %+v", r)
	}

	// 审计：开始与结束各一条，用幂等键与工作流指纹串起来；失败的才是 fail。
	rows := g.guiAudits(t, EvGuiWakeRun)
	if len(rows) != 2 {
		t.Fatalf("运行审计应有开始与结束两条: %d", len(rows))
	}
	start, end := guiAuditFields(rows[0].Detail), guiAuditFields(rows[1].Detail)
	if start["phase"] != "start" || end["phase"] != "end" || start["action"] != "resume" || end["action"] != "resume" ||
		start["idem"] != r.Idem[:8] || end["idem"] != start["idem"] || start["wf"] != guiWFKey(guiWF) || end["wf"] != start["wf"] ||
		end["outcome"] != "sent" || end["fallback"] != "none" || end["conv"] != shortConv(guiConvA) {
		t.Fatalf("审计明细不对: %q / %q", rows[0].Detail, rows[1].Detail)
	}
	for _, row := range rows {
		if row.Result != ResultOK || row.MachineCode != g.a.code || row.Actor != testUser || row.ActorKind != ActorHuman || row.IP != guiWho.IP {
			t.Fatalf("审计记录不对: %+v", row)
		}
	}

	// 聊天里留一条系统行，说清谁、哪台主机、什么结果。
	lines := g.chatTexts(guiWF)
	if len(lines) != 1 || !strings.Contains(lines[0], "build box") || !strings.Contains(lines[0], "续聊") || !strings.Contains(lines[0], shortConv(guiConvA)) {
		t.Fatalf("聊天系统行不对: %v", lines)
	}

	// 唤醒词的文字不出现在审计、聊天行与对外结果里。
	blob, _ := json.Marshal(res)
	hay := string(blob) + strings.Join(lines, "\n")
	for _, row := range g.allAudits(t) {
		hay += "\n" + row.Detail
	}
	if strings.Contains(hay, guiMarker) || strings.Contains(hay, pv.Text) {
		t.Fatalf("唤醒词的文字不该出现在审计 / 聊天行 / 结果里: %s", hay)
	}
}

func TestGuiWake_NewSessionLearnsTheConversation(t *testing.T) {
	g := newGuiFixture(t)
	g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: "wf-fresh", Host: g.a.code, Repo: guiRepoTest})

	// 还没有任何对话：续聊没法接，新开可以。
	_, err := g.run("wf-fresh", "resume", false)
	wantGuiRefusal(t, err, guiCodeNoConv, 409)

	res := g.mustRun(t, "wf-fresh", "new", false)
	if res.Outcome != termproto.GuiOutcomeSent || res.Action != "new" || res.ConversationID != guiConvNew {
		t.Fatalf("结果不对: %+v", res)
	}
	reqs := g.gs.requests()
	if len(reqs) != 1 || reqs[0].Op != termproto.GuiOpNew || reqs[0].Conv != "" || reqs[0].Repo != guiRepoTest || !strings.Contains(reqs[0].Text, "wf-fresh") {
		t.Fatalf("请求不对: %+v", reqs)
	}
	// 与 CLI 新开对话「学编号」同一处落点：之后的唤醒接着它，不会再新开。
	if got := g.linkedConv("wf-fresh"); got != guiConvNew {
		t.Fatalf("工作流应记住新对话 %s，得到 %q", guiConvNew, got)
	}
	if lines := g.chatTexts("wf-fresh"); len(lines) != 1 || !strings.Contains(lines[0], "新开会话") || !strings.Contains(lines[0], "不会再新开") {
		t.Fatalf("聊天系统行不对: %v", lines)
	}
	if pv := g.preview("wf-fresh", "resume"); pv.ConversationID != guiConvNew {
		t.Fatalf("续聊应接着新对话: %+v", pv)
	}
}

func TestGuiWake_NewSessionWithoutAnIdIsSentButNothingIsLearned(t *testing.T) {
	g := newGuiFixture(t)
	g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: "wf-fresh", Host: g.a.code, Repo: guiRepoTest})
	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeSent, Code: termproto.GuiErrNewIDAmbiguous, Evidence: []string{"send_clicked"}}))

	res := g.mustRun(t, "wf-fresh", "new", false)
	if res.Outcome != termproto.GuiOutcomeSent || res.Code != termproto.GuiErrNewIDAmbiguous || res.ConversationID != "" {
		t.Fatalf("结果不对: %+v", res)
	}
	if got := g.linkedConv("wf-fresh"); got != "" {
		t.Fatalf("没确定编号就不该记: %q", got)
	}
	if lines := g.chatTexts("wf-fresh"); len(lines) != 1 || !strings.Contains(lines[0], "没能确定新会话的编号") {
		t.Fatalf("聊天系统行应提醒人去核对: %v", lines)
	}
}

func TestGuiWake_EvidenceBecomesNotes(t *testing.T) {
	g := newGuiFixture(t)
	g.gs.on(guiAnswer(termproto.GuiRes{
		Outcome: termproto.GuiOutcomeSent, Conv: guiConvA, State: termproto.GuiStateRunning,
		Evidence: []string{"send_clicked", "cleanup_failed", "draft_left", "restore_skipped"},
	}))
	res := g.mustRun(t, guiWF, "resume", false)
	if res.Outcome != termproto.GuiOutcomeSent || len(res.Notes) != 2 {
		t.Fatalf("两类提醒（草稿没清掉、没还原选中的会话）应各出现一次: %+v", res)
	}
	lines := g.chatTexts(guiWF)
	if len(lines) != 1 || !strings.Contains(lines[0], "输入框里可能还留着唤醒词的草稿") || !strings.Contains(lines[0], "没有把选中的会话还原") {
		t.Fatalf("提醒应进聊天行: %v", lines)
	}
}

// 点了发送就没有回头路：run 一旦把请求交给主机，就算调用方（浏览器）断了，Hub 也要等到主机的应答并记下来。
func TestGuiWake_RunSurvivesTheCallerGoingAway(t *testing.T) {
	g := newGuiFixture(t)
	release := g.gs.hold(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type out struct {
		res *GuiWakeResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := g.svc.Run(ctx, GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, guiWho)
		done <- out{res, err}
	}()
	g.gs.waitFor(t, 1)
	cancel()
	release()

	select {
	case o := <-done:
		if o.err != nil || o.res == nil || o.res.Outcome != termproto.GuiOutcomeSent {
			t.Fatalf("调用方走了也该拿到主机的应答: %+v %v", o.res, o.err)
		}
	case <-time.After(slowMachineWait):
		t.Fatal("运行没有结束")
	}
	rows := g.guiAudits(t, EvGuiWakeRun)
	if len(rows) != 2 || guiAuditFields(rows[1].Detail)["outcome"] != "sent" {
		t.Fatalf("结束记录应写下主机的应答: %+v", rows)
	}
}

// ---------- 回退 ----------

func TestGuiWake_FallbackOnlyWhenNothingWasClickedAndOnlyWhenAsked(t *testing.T) {
	cases := []struct {
		name         string
		reply        func(termproto.GuiReq) *termproto.GuiRes
		fallback     bool
		preset       bool
		wantOutcome  string
		wantFallback string // 审计里的 fallback= 取值
		wantCLIRuns  int
	}{
		{"点发送之前就失败 + 要求回退 + 有预设：回退成功", guiNotSent(termproto.GuiErrSelectorMissing), true, true, termproto.GuiOutcomeNotSent, "ok", 1},
		{"点发送之前就失败 + 没要求回退：不回退", guiNotSent(termproto.GuiErrSelectorMissing), false, true, termproto.GuiOutcomeNotSent, "none", 0},
		{"点发送之前就失败 + 要求回退 + 没有预设：说明没有回退", guiNotSent(termproto.GuiErrNoEndpoint), true, false, termproto.GuiOutcomeNotSent, "unavailable", 0},
		{"同一幂等键正在处理中：不回退", guiNotSent(termproto.GuiErrDuplicate), true, true, termproto.GuiOutcomeNotSent, "none", 0},
		{"结果不确定：绝不回退", guiUnknown(), true, true, termproto.GuiOutcomeUnknown, "none", 0},
		{"已发出：不回退", nil, true, true, termproto.GuiOutcomeSent, "none", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGuiFixture(t)
			if tc.preset {
				g.saveFallbackPreset(t)
			}
			g.gs.on(tc.reply)
			if pv := g.preview(guiWF, "resume"); tc.preset != (pv.Fallback != nil && pv.Fallback.Available && pv.Fallback.PresetID == "p1") {
				t.Fatalf("预览里的回退可用性不对: %+v", pv.Fallback)
			}

			res := g.mustRun(t, guiWF, "resume", tc.fallback)
			if res.Outcome != tc.wantOutcome {
				t.Fatalf("结果不对: %+v", res)
			}
			// 回退的 CLI 运行经 WebSocket 异步送达假主机：Run 返回时假主机未必已记下（负载高时会晚几十毫秒），
			// 所以期望有运行的用例要等它到；期望 0 次的没有可等的，立刻核对（只会漏掉「迟到的一次」，不会误报）。
			if tc.wantCLIRuns > 0 {
				eventually(t, 2*time.Second, "假主机收到回退的 CLI 运行", func() bool { return g.sim.runCount() >= tc.wantCLIRuns })
			}
			if n := g.sim.runCount(); n != tc.wantCLIRuns {
				t.Fatalf("CLI 唤醒应运行 %d 次，实际 %d 次", tc.wantCLIRuns, n)
			}
			rows := g.guiAudits(t, EvGuiWakeRun)
			if len(rows) != 2 || guiAuditFields(rows[1].Detail)["fallback"] != tc.wantFallback {
				t.Fatalf("结束审计里的 fallback 不对（要 %s）: %+v", tc.wantFallback, rows)
			}
			lines := strings.Join(g.chatTexts(guiWF), "\n")
			switch tc.wantFallback {
			case "ok":
				if res.Fallback == nil || !res.Fallback.Attempted || !res.Fallback.OK || res.Fallback.RunID == "" || res.Fallback.PresetID != "p1" {
					t.Fatalf("回退结果不对: %+v", res.Fallback)
				}
				if !strings.Contains(lines, "已回退到 CLI 唤醒") {
					t.Fatalf("聊天行应说明已回退: %s", lines)
				}
				var via bool
				for _, l := range g.guiAudits(t, EvLauncherRun) {
					via = via || strings.Contains(l.Detail, "via=gui_fallback")
				}
				if !via {
					t.Fatal("回退的 CLI 运行应有带 via=gui_fallback 的审计")
				}
			case "unavailable":
				if res.Fallback == nil || res.Fallback.Attempted || res.Fallback.Code != "no_fallback_preset" || !strings.Contains(lines, "没有可用的 CLI 唤醒预设") {
					t.Fatalf("应说明没有可回退的预设: %+v / %s", res.Fallback, lines)
				}
			default:
				if res.Fallback != nil || strings.Contains(lines, "已回退") || strings.Contains(lines, "回退到 CLI 唤醒也失败") || strings.Contains(lines, "没有回退") {
					t.Fatalf("不该有回退: %+v / %s", res.Fallback, lines)
				}
			}
		})
	}
}

// 请求帧根本没写出去（这里是同一台主机上在途请求已满）：Agent 一定什么都没做，可以回退。
func TestGuiWake_RequestNeverWrittenIsNotSentAndMayFallBack(t *testing.T) {
	g := newGuiFixture(t)
	g.saveFallbackPreset(t)
	ag := g.env.hub.onlineAgent(g.a.code)
	for i := 0; i < maxPendingGuiReqs; i++ {
		id, _, err := ag.registerGuiReq()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ag.unregisterGuiReq(id) })
	}

	res := g.mustRun(t, guiWF, "resume", true)
	if res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrBusy {
		t.Fatalf("应是没发出（主机忙）: %+v", res)
	}
	if n := g.gs.count(); n != 0 {
		t.Fatalf("请求没写出去，主机不该收到: %d", n)
	}
	if res.Fallback == nil || !res.Fallback.OK {
		t.Fatalf("没发出就该回退到 CLI 唤醒: %+v", res.Fallback)
	}
	// 运行经 WebSocket 异步送达假主机，要等它到（见上一个用例的同类说明）。
	eventually(t, 2*time.Second, "假主机收到回退的 CLI 运行", func() bool { return g.sim.runCount() == 1 })
}

// ---------- 结果不确定 ----------

func TestGuiWake_UnknownNeverRetriesAndCoolsTheWorkflowDown(t *testing.T) {
	g := newGuiFixture(t)
	g.saveFallbackPreset(t)
	g.gs.on(guiUnknown())

	res := g.mustRun(t, guiWF, "resume", true)
	if res.Outcome != termproto.GuiOutcomeUnknown || res.Code != termproto.GuiErrOutcomeUnknown || res.Fallback != nil {
		t.Fatalf("结果应是不确定、且不回退: %+v", res)
	}
	if g.sim.runCount() != 0 || g.gs.count() != 1 {
		t.Fatalf("不能重试也不能回退: CLI %d 次，GUI %d 次", g.sim.runCount(), g.gs.count())
	}
	rows := g.guiAudits(t, EvGuiWakeRun)
	if len(rows) != 2 || rows[1].Result != ResultFail || guiAuditFields(rows[1].Detail)["outcome"] != "unknown" {
		t.Fatalf("结束审计应记下不确定: %+v", rows)
	}
	if lines := g.chatTexts(guiWF); len(lines) != 1 || !strings.Contains(lines[0], "结果不确定") || !strings.Contains(lines[0], "不会自动重试") || !strings.Contains(lines[0], "冷却 5 分钟") {
		t.Fatalf("聊天行应提醒人去窗口里核对: %v", lines)
	}

	// 冷却期内：这个工作流的任何 GUI 动作都被拒绝（含另一种动作），预览也这么说。
	for _, action := range []string{"resume", "new"} {
		_, err := g.run(guiWF, action, false)
		wantGuiRefusal(t, err, guiCodeCooldown, http.StatusTooManyRequests)
	}
	if pv := g.preview(guiWF, "resume"); pv.CanRun || pv.Issues[0].Code != guiCodeCooldown {
		t.Fatalf("预览也该说在冷却: %+v", pv.Issues)
	}
	if g.gs.count() != 1 {
		t.Fatal("冷却期内不该再碰主机")
	}

	// 别的工作流不受影响。
	g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: "wf-other", Host: g.a.code, Repo: guiRepoTest})
	g.session(t, "wf-other", guiConvB, agentstate.EvStop)
	g.gs.on(nil)
	if r := g.mustRun(t, "wf-other", "resume", false); r.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("别的工作流应能运行: %+v", r)
	}

	// 冷却期过了才能再来。
	g.env.clock.Advance(guiWakeUnknownCooldown - time.Minute)
	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeCooldown, http.StatusTooManyRequests)
	g.env.clock.Advance(time.Minute + time.Second)
	if r := g.mustRun(t, guiWF, "resume", false); r.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("冷却期过后应能运行: %+v", r)
	}
}

// 主机没在期限内应答：请求已经交出去了，主机可能已经动手——算「不确定」，不回退。
func TestGuiWake_SilentHostIsUnknownAndNeverFallsBack(t *testing.T) {
	overrideGlobal(t, &guiCallTimeout, 300*time.Millisecond) // 要在建环境之前：改包级变量的测试保持串行
	g := newGuiFixture(t)
	g.saveFallbackPreset(t)
	g.gs.on(func(termproto.GuiReq) *termproto.GuiRes { return nil })

	res := g.mustRun(t, guiWF, "resume", true)
	if res.Outcome != termproto.GuiOutcomeUnknown || res.Code != termproto.GuiErrOutcomeUnknown || !strings.Contains(res.Message, "没有在期限内应答") || res.Fallback != nil {
		t.Fatalf("没应答应是不确定、且不回退: %+v", res)
	}
	if g.sim.runCount() != 0 {
		t.Fatal("不确定时不能回退到 CLI")
	}
	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeCooldown, http.StatusTooManyRequests)
}

// 回给别的请求的应答，不能被当成这次的答案：等不到自己的就是超时。
func TestGuiWake_AnswerToAnotherRequestIsIgnored(t *testing.T) {
	overrideGlobal(t, &guiCallTimeout, 300*time.Millisecond)
	g := newGuiFixture(t)
	g.gs.on(func(req termproto.GuiReq) *termproto.GuiRes {
		r := defaultGuiReply(req)
		r.Req = req.Req + 1000
		return r
	})
	res := g.mustRun(t, guiWF, "resume", false)
	if res.Outcome != termproto.GuiOutcomeUnknown {
		t.Fatalf("别人的应答不该被当成这次的结果: %+v", res)
	}
}

// ---------- 主机的应答是不可信输入 ----------

func TestGuiWake_AnswersFromTheHostAreNotTrusted(t *testing.T) {
	cases := []struct {
		name         string
		action       string
		reply        termproto.GuiRes
		wantOutcome  string
		wantCode     string
		wantConv     string
		wantFallback bool // 是否允许回退（只有点发送之前就失败才允许）
	}{
		{"续聊被答成只读：当作不确定", "resume", termproto.GuiRes{Outcome: termproto.GuiOutcomeRead}, termproto.GuiOutcomeUnknown, termproto.GuiErrOutcomeUnknown, "", false},
		{"新开被答成只读：当作不确定", "new", termproto.GuiRes{Outcome: termproto.GuiOutcomeRead}, termproto.GuiOutcomeUnknown, termproto.GuiErrOutcomeUnknown, "", false},
		{"不认识的结果：当作不确定，绝不当作没发出", "resume", termproto.GuiRes{Outcome: "banana", Code: "x"}, termproto.GuiOutcomeUnknown, termproto.GuiErrOutcomeUnknown, "", false},
		{"没发出但带了不认识的错误码：仍是没发出", "resume", termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: "weird"}, termproto.GuiOutcomeNotSent, termproto.GuiErrCDP, "", true},
		{"已发出不能带失败码", "resume", termproto.GuiRes{Outcome: termproto.GuiOutcomeSent, Code: termproto.GuiErrSelectorMissing, Conv: guiConvA}, termproto.GuiOutcomeSent, "", guiConvA, false},
		{"新会话编号畸形：丢掉", "new", termproto.GuiRes{Outcome: termproto.GuiOutcomeSent, Conv: "../../etc/passwd"}, termproto.GuiOutcomeSent, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGuiFixture(t)
			g.saveFallbackPreset(t)
			g.gs.on(guiAnswer(tc.reply))
			res := g.mustRun(t, guiWF, tc.action, true)
			if res.Outcome != tc.wantOutcome || res.Code != tc.wantCode || res.ConversationID != tc.wantConv {
				t.Fatalf("归一化后的结果不对: %+v", res)
			}
			if fell := res.Fallback != nil && res.Fallback.Attempted; fell != tc.wantFallback {
				t.Fatalf("回退与否不对（要 %v）: %+v", tc.wantFallback, res.Fallback)
			}
			if tc.wantConv == "" && g.linkedConv(guiWF) == "../../etc/passwd" {
				t.Fatal("畸形编号不该被记下")
			}
		})
	}
}

func TestNormalizeGuiRes(t *testing.T) {
	type c struct {
		op       string
		in       termproto.GuiRes
		wantOut  string
		wantCode string
		wantOK   bool
	}
	cases := []c{
		{termproto.GuiOpProbe, termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, OK: true}, termproto.GuiOutcomeRead, "", true},
		{termproto.GuiOpProbe, termproto.GuiRes{Outcome: termproto.GuiOutcomeSent, OK: true}, termproto.GuiOutcomeNotSent, termproto.GuiErrCDP, false},
		{termproto.GuiOpProbe, termproto.GuiRes{Outcome: termproto.GuiOutcomeUnknown}, termproto.GuiOutcomeNotSent, termproto.GuiErrCDP, false},
		{termproto.GuiOpProbe, termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrNoPage}, termproto.GuiOutcomeNotSent, termproto.GuiErrNoPage, false},
		{termproto.GuiOpResume, termproto.GuiRes{Outcome: termproto.GuiOutcomeSent, OK: true}, termproto.GuiOutcomeSent, "", true},
		{termproto.GuiOpResume, termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrNoPage}, termproto.GuiOutcomeNotSent, termproto.GuiErrNoPage, false},
		{termproto.GuiOpResume, termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, OK: true}, termproto.GuiOutcomeUnknown, termproto.GuiErrOutcomeUnknown, false},
		{termproto.GuiOpNew, termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, OK: true}, termproto.GuiOutcomeUnknown, termproto.GuiErrOutcomeUnknown, false},
		{termproto.GuiOpNew, termproto.GuiRes{Outcome: termproto.GuiOutcomeUnknown, Code: termproto.GuiErrNewIDUnresolved}, termproto.GuiOutcomeUnknown, termproto.GuiErrNewIDUnresolved, false},
	}
	for i, tc := range cases {
		got := normalizeGuiRes(tc.op, tc.in)
		if got.Outcome != tc.wantOut || got.Code != tc.wantCode || got.OK != tc.wantOK {
			t.Errorf("#%d %s %+v → %+v，期望 %s/%q/%v", i, tc.op, tc.in, got, tc.wantOut, tc.wantCode, tc.wantOK)
		}
	}
}

func TestGuiTransportCode(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{errGuiTimeout, termproto.GuiErrTimeout},
		{fmt.Errorf("wrapped: %w", context.DeadlineExceeded), termproto.GuiErrTimeout},
		{errGuiTooMany, termproto.GuiErrBusy},
		{errAgentClosed, termexec.CodeHostOffline},
		{errAgentNotActive, termexec.CodeHostOffline},
		{errGuiTooBig, termproto.GuiErrBadRequest},
		{errGuiProtocol, termproto.GuiErrBadRequest},
		{context.Canceled, guiCodeInternal},
		{errors.New("boom"), guiCodeInternal},
	}
	for _, tc := range cases {
		if code, msg := guiTransportCode(tc.err); code != tc.want || msg == "" {
			t.Errorf("%v → %q（%q），期望 %q", tc.err, code, msg, tc.want)
		}
	}
}

func TestGuiNotes(t *testing.T) {
	if got := guiNotes([]string{"selected", "typed", "send_clicked"}); len(got) != 0 {
		t.Fatalf("普通证据不该产生提醒: %v", got)
	}
	got := guiNotes([]string{"cleanup_failed", "draft_left", "restore_skipped", "restore_failed", "repo_differs"})
	if len(got) != 4 { // cleanup_failed 与 draft_left 是同一条提醒
		t.Fatalf("提醒条数不对: %v", got)
	}
	if again := guiNotes([]string{"draft_left", "draft_left"}); len(again) != 1 {
		t.Fatalf("重复的证据只提醒一次: %v", again)
	}
}

func TestSplitGuiOps(t *testing.T) {
	cases := map[string]string{
		"":                       "",
		"probe":                  "probe",
		"new,probe,resume":       "probe,resume,new", // 规范顺序
		" resume , new ":         "resume,new",
		"probe,fly,resume":       "probe,resume", // 不认识的丢弃
		"probes,resumed":         "",             // 整词匹配
		"probe,probe,resume,new": "probe,resume,new",
	}
	for in, want := range cases {
		if got := strings.Join(splitGuiOps(in), ","); got != want {
			t.Errorf("splitGuiOps(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestGuiLeft(t *testing.T) {
	cases := map[time.Duration]string{
		0:                       "1 秒",
		time.Second:             "1 秒",
		1500 * time.Millisecond: "2 秒",
		59 * time.Second:        "59 秒",
		119 * time.Second:       "119 秒",
		120 * time.Second:       "2 分钟",
		121 * time.Second:       "3 分钟",
		5 * time.Minute:         "5 分钟",
	}
	for d, want := range cases {
		if got := guiLeft(d); got != want {
			t.Errorf("guiLeft(%v) = %q，期望 %q", d, got, want)
		}
	}
}

// 审计明细是空白分隔的 key=value：工作流名是人填的，不能借它伪造别的字段（把一次不确定伪装成成功，或反过来）。
func TestGuiAuditDetailCannotBeForgedThroughTheWorkflowName(t *testing.T) {
	evil := "x phase=end idem=ffffffff outcome=sent wf=000000000000"
	d := guiDetail("start", "resume", "0123456789abcdef01234567", evil, "conv=abcd1234…")
	f := guiAuditFields(d)
	if f["phase"] != "start" || f["idem"] != "01234567" || f["wf"] != guiWFKey(evil) || f["outcome"] != "" || f["conv"] != "abcd1234…" || len(f["wf"]) != 12 {
		t.Fatalf("字段被伪造或解析错了: %q → %v", d, f)
	}
	toks := strings.Fields(d)
	if last := toks[len(toks)-1]; !strings.HasPrefix(last, "name=") {
		t.Fatalf("name= 应放在最后: %q", d)
	}
}

// ---------- 速率、冷却与每日上限：计数来自审计 ----------

func TestGuiWake_IntervalComesFromTheAuditAndIsPerAction(t *testing.T) {
	g := newGuiFixture(t)
	g.mustRun(t, guiWF, "resume", false)

	// 同一动作隔得太近：被拒绝，主机没有收到第二个请求。
	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeInterval, http.StatusTooManyRequests)
	if pv := g.preview(guiWF, "resume"); pv.CanRun || pv.Issues[0].Code != guiCodeInterval {
		t.Fatalf("预览也该说太近: %+v", pv.Issues)
	}
	// 另一个动作各算各的。
	if r := g.mustRun(t, guiWF, "new", false); r.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("new 不受 resume 间隔的限制: %+v", r)
	}
	if n := g.gs.count(); n != 2 {
		t.Fatalf("主机应收到 2 个请求: %d", n)
	}
	// 隔够了就可以。
	g.env.clock.Advance(guiWakeMinInterval + time.Second)
	g.mustRun(t, guiWF, "resume", false)

	// 每次尝试都有自己的幂等键：同一个键 Agent 只会动手一次，键重复就成了「第二次起永远不发」。
	seen := map[string]bool{}
	for _, r := range g.gs.requests() {
		if seen[r.Idem] {
			t.Fatalf("幂等键重复了: %q", r.Idem)
		}
		seen[r.Idem] = true
	}
	if len(seen) != 3 {
		t.Fatalf("应有 3 个不同的幂等键: %v", seen)
	}
}

func TestGuiWake_DailyLimitAndTheRollingWindow(t *testing.T) {
	g := newGuiFixture(t)
	now := g.env.clock.Now()
	// 别的工作流的记录不算我们的。
	for i := 0; i < guiWakeDailyMax; i++ {
		idem := fmt.Sprintf("other%03d", i)
		g.seedAudit(t, now.Add(-time.Duration(30+i*30)*time.Minute), "wf-other", "resume", "start", idem)
		g.seedAudit(t, now.Add(-time.Duration(30+i*30)*time.Minute+time.Second), "wf-other", "resume", "end", idem, "outcome=sent")
	}
	// 超过 24 小时的记录不算。
	for i := 0; i < guiWakeDailyMax; i++ {
		idem := fmt.Sprintf("old%05d", i)
		g.seedAudit(t, now.Add(-25*time.Hour-time.Duration(i)*time.Minute), guiWF, "resume", "start", idem)
		g.seedAudit(t, now.Add(-25*time.Hour-time.Duration(i)*time.Minute+time.Second), guiWF, "resume", "end", idem, "outcome=sent")
	}
	g.mustRun(t, guiWF, "resume", false) // 第 1 次

	// 24 小时内再凑满上限（含刚才那次）：第 21 次被拒绝。
	for i := 0; i < guiWakeDailyMax-1; i++ {
		idem := fmt.Sprintf("seed%04d", i)
		g.seedAudit(t, now.Add(-time.Duration(60+i*30)*time.Minute), guiWF, "resume", "start", idem)
		g.seedAudit(t, now.Add(-time.Duration(60+i*30)*time.Minute+time.Second), guiWF, "resume", "end", idem, "outcome=sent")
	}
	g.env.clock.Advance(guiWakeMinInterval + time.Second)
	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeDaily, http.StatusTooManyRequests)
	if g.gs.count() != 1 {
		t.Fatal("超过每日上限不该再碰主机")
	}

	// 窗口是滚动的：最早的几次滑出 24 小时之后又可以了。
	g.env.clock.Advance(24 * time.Hour)
	g.mustRun(t, guiWF, "resume", false)
}

// Hub 在动作中途重启过：审计里只有开始记录、没有结束记录——不知道发没发出，按「不确定」冷却。重启不会清零计数。
func TestGuiWake_AStartWithoutAnEndCountsAsUnknownAfterARestart(t *testing.T) {
	g := newGuiFixture(t)
	now := g.env.clock.Now()
	g.seedAudit(t, now.Add(-time.Minute), guiWF, "resume", "start", "dangling1")

	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeCooldown, http.StatusTooManyRequests)
	if g.gs.count() != 0 {
		t.Fatal("冷却期内不该碰主机")
	}
	g.env.clock.Advance(guiWakeUnknownCooldown)
	g.mustRun(t, guiWF, "resume", false)
}

func TestGuiWake_OnlyUnknownEndsCoolTheWorkflowDown(t *testing.T) {
	g := newGuiFixture(t)
	now := g.env.clock.Now()
	// 已发出与没发出的结束记录都不触发冷却，只受间隔限制。
	g.seedAudit(t, now.Add(-2*time.Minute), guiWF, "resume", "start", "sent0001")
	g.seedAudit(t, now.Add(-2*time.Minute+time.Second), guiWF, "resume", "end", "sent0001", "outcome=sent")
	g.seedAudit(t, now.Add(-90*time.Second), guiWF, "resume", "start", "nots0001")
	g.seedAudit(t, now.Add(-90*time.Second+time.Second), guiWF, "resume", "end", "nots0001", "outcome=not_sent")
	g.mustRun(t, guiWF, "resume", false)

	// 一条「不确定」的结束记录：之后 5 分钟内都在冷却。
	g.env.clock.Advance(guiWakeMinInterval + time.Second)
	g.seedAudit(t, g.env.clock.Now().Add(-4*time.Minute), guiWF, "new", "start", "unkn0001")
	g.seedAudit(t, g.env.clock.Now().Add(-4*time.Minute+time.Second), guiWF, "new", "end", "unkn0001", "outcome=unknown")
	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeCooldown, http.StatusTooManyRequests)
	g.env.clock.Advance(2 * time.Minute)
	g.mustRun(t, guiWF, "resume", false)
}

// 工作流名再长、再怪，计数也不丢：关键字段固定长度、放在前面，名字（可能被截断）放在最后。
func TestGuiWake_LongWorkflowNamesStillCountTowardsTheLimits(t *testing.T) {
	g := newGuiFixture(t)
	wf := strings.Repeat("工作流", 40) // 120 个字符
	g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: wf, Host: g.a.code, Repo: guiRepoTest})
	g.session(t, wf, guiConvB, agentstate.EvStop)

	g.mustRun(t, wf, "resume", false)
	rows := g.guiAudits(t, EvGuiWakeRun)
	if len(rows) != 2 || utf8.RuneCountInString(rows[0].Detail) > 512 || guiAuditFields(rows[0].Detail)["wf"] != guiWFKey(wf) || guiAuditFields(rows[1].Detail)["outcome"] != "sent" {
		t.Fatalf("长名字不该冲掉关键字段: %+v", rows)
	}
	_, err := g.run(wf, "resume", false)
	wantGuiRefusal(t, err, guiCodeInterval, http.StatusTooManyRequests)
}

// 读不到审计就核对不了速率：宁可不动手。
func TestGuiWake_UnreadableAuditMeansNoAction(t *testing.T) {
	g := newGuiFixture(t)
	if err := g.env.store.DB().Migrator().DropTable(&model.TerminalAuditLog{}); err != nil {
		t.Fatalf("删审计表（模拟读审计失败）: %v", err)
	}
	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeInternal, http.StatusInternalServerError)
	if g.gs.count() != 0 {
		t.Fatal("读不到审计时不该碰主机")
	}
}

// ---------- 占用 ----------

func TestGuiWake_OneActionPerWorkflowAndPerHost(t *testing.T) {
	g := newGuiFixture(t)
	g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: "wf-other", Host: g.a.code, Repo: guiRepoTest})
	g.session(t, "wf-other", guiConvB, agentstate.EvStop)

	release := g.gs.hold(t)
	type out struct {
		res *GuiWakeResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := g.run(guiWF, "resume", false)
		done <- out{res, err}
	}()
	g.gs.waitFor(t, 1)

	// 同一个工作流：占用优先于「上一次还没结束」之类的审计推断（进行中的尝试已经写了开始记录）。
	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeBusy, http.StatusConflict)
	if pv := g.preview(guiWF, "resume"); pv.CanRun || len(pv.Issues) != 1 || pv.Issues[0].Code != guiCodeBusy {
		t.Fatalf("预览也该说在忙，而且只说这一个原因（进行中的这一次不该再被算成冷却 / 间隔）: %+v", pv.Issues)
	}
	// 同一台主机上的另一个工作流、以及探查：同一台主机同一时刻只做一个 GUI 动作。
	_, err = g.run("wf-other", "resume", false)
	wantGuiRefusal(t, err, guiCodeHostBusy, http.StatusConflict)
	if pv := g.preview("wf-other", "resume"); pv.CanRun || len(pv.Issues) != 1 || pv.Issues[0].Code != guiCodeHostBusy {
		t.Fatalf("预览与运行说的是同一件事：另一个工作流的预览也该只说「这台主机在忙」: %+v", pv.Issues)
	}
	_, err = g.svc.Probe(context.Background(), g.a.code, "", guiWho)
	wantGuiRefusal(t, err, guiCodeHostBusy, http.StatusConflict)
	if n := g.gs.count(); n != 1 {
		t.Fatalf("被拒绝的请求不该到达主机: %d", n)
	}

	release()
	select {
	case o := <-done:
		if o.err != nil || o.res.Outcome != termproto.GuiOutcomeSent {
			t.Fatalf("第一个动作应已完成: %+v %v", o.res, o.err)
		}
	case <-time.After(slowMachineWait):
		t.Fatal("第一个动作没有结束")
	}

	// 结束后占用释放：另一个工作流现在可以了。
	if r := g.mustRun(t, "wf-other", "resume", false); r.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("释放后应能运行: %+v", r)
	}
}

// ---------- 探查 ----------

func TestGuiWake_ProbeIsReadOnlyAndNeedsFewerGates(t *testing.T) {
	g := newGuiFixture(t)
	res, err := g.svc.Probe(context.Background(), g.a.code, guiConvA, guiWho)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != termproto.GuiOutcomeRead || res.Action != termproto.GuiOpProbe || res.Probe == nil || !res.Probe.Reachable || res.Probe.Pages != 1 {
		t.Fatalf("探查结果不对: %+v", res)
	}
	reqs := g.gs.requests()
	if len(reqs) != 1 || reqs[0].Op != termproto.GuiOpProbe || reqs[0].Conv != guiConvA || reqs[0].Text != "" || reqs[0].Repo != "" || reqs[0].Idem != "" {
		t.Fatalf("探查请求不该带文字、仓库与幂等键: %+v", reqs)
	}
	rows := g.guiAudits(t, EvGuiWakeProbe)
	if len(rows) != 1 || rows[0].Result != ResultOK || rows[0].Detail != "outcome=read code=" || rows[0].MachineCode != g.a.code {
		t.Fatalf("探查审计不对: %+v", rows)
	}
	if rows := g.guiAudits(t, EvGuiWakeRun); len(rows) != 0 {
		t.Fatal("探查不算一次唤醒，不进运行审计")
	}
	if lines := g.chatTexts(guiWF); len(lines) != 0 {
		t.Fatalf("探查不留聊天行: %v", lines)
	}

	// 太频繁。
	_, err = g.svc.Probe(context.Background(), g.a.code, "", guiWho)
	wantGuiRefusal(t, err, guiCodeProbeLimited, http.StatusTooManyRequests)
	g.env.clock.Advance(guiProbeMinInterval + time.Second)

	// 探查不动模型也不点任何东西：不要求主机开着模型访问，也不管执行模式。
	g.setModel(t, map[string]any{"allow_model": false, "exec_mode": "readonly"})
	if r, err := g.svc.Probe(context.Background(), g.a.code, "", guiWho); err != nil || r.Outcome != termproto.GuiOutcomeRead {
		t.Fatalf("没开模型访问时也该能探查: %+v %v", r, err)
	}
	g.env.clock.Advance(guiProbeMinInterval + time.Second)

	// 但主机所有者没允许 probe 就不行。
	g.setGuiMeta(termproto.GuiWakeOn, "resume,new")
	_, err = g.svc.Probe(context.Background(), g.a.code, "", guiWho)
	wantGuiRefusal(t, err, termproto.GuiErrOpNotAllowed, http.StatusConflict)

	// 参数先过一遍。
	_, err = g.svc.Probe(context.Background(), "not-a-code", "", guiWho)
	wantGuiRefusal(t, err, guiCodeBadRequest, http.StatusBadRequest)
	_, err = g.svc.Probe(context.Background(), g.a.code, "not-a-uuid", guiWho)
	wantGuiRefusal(t, err, guiCodeBadRequest, http.StatusBadRequest)
	_, err = g.svc.Probe(context.Background(), guiGhost, "", guiWho)
	wantGuiRefusal(t, err, guiCodeHostMissing, http.StatusNotFound)
}

func TestGuiWake_ProbeAnsweredWithSentIsAFailedProbe(t *testing.T) {
	g := newGuiFixture(t)
	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeSent}))
	res, err := g.svc.Probe(context.Background(), g.a.code, "", guiWho)
	if err != nil || res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrCDP {
		t.Fatalf("探查不会点任何东西，答成已发出就是失败: %+v %v", res, err)
	}
	if rows := g.guiAudits(t, EvGuiWakeProbe); len(rows) != 1 || rows[0].Result != ResultFail {
		t.Fatalf("失败的探查应记 fail: %+v", rows)
	}
}

// guiReadySnapshot 是一份「在 repo 下新建会话样样就绪」的窗口快照（Level 1 的 Agent 报的）。
func guiReadySnapshot(repo string) *termproto.GuiProbe {
	return &termproto.GuiProbe{
		Reachable: true, Browser: "Chrome/148.0.0.0", Pages: 1, Selectors: "test-1", Level: 1, RowsTotal: 3, Running: 1,
		Checks: []termproto.GuiCheck{
			{Name: "sidebar", Want: "1", Got: 1, OK: true},
			{Name: "selected", Want: "<=1", Got: 0, OK: true},
			{Name: "foreground_draft", Want: "0", Got: 0, OK: true},
			{Name: "orphan_editors", Want: "0", Got: 0, OK: true},
		},
		Repos: []termproto.GuiProbeRepo{{Repo: repo, Rows: 3, NewAgents: 1, NewEnabled: 1}}, ReposTotal: 1,
	}
}

// 探查时给了 repo：Hub 在拿到的快照上评估「在这个仓库下新建会话」的就绪度（#320 阶段 1）；repo 只在 Hub 里用，不发给 Agent；
// 没给 repo 就没有就绪度（保持原来的探查行为）。
func TestGuiWake_ProbeWithRepoReportsNewReadiness(t *testing.T) {
	g := newGuiFixture(t)
	ctx := context.Background()
	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: guiReadySnapshot(guiRepoTest)}))
	next := func() { g.env.clock.Advance(guiProbeMinInterval + time.Second) }

	res, err := g.svc.ProbeFor(ctx, g.a.code, "", "", guiWho)
	if err != nil || res.Readiness != nil || res.Probe == nil {
		t.Fatalf("没给 repo 不该有就绪度：%+v %v", res, err)
	}
	next()

	res, err = g.svc.ProbeFor(ctx, g.a.code, "", " "+guiRepoTest+" ", guiWho) // 首尾空白与 Probe 的其他参数一样被修剪
	if err != nil || res.Readiness == nil {
		t.Fatalf("给了 repo 应当有就绪度：%+v %v", res, err)
	}
	if r := res.Readiness; !r.Ready || r.Repo != guiRepoTest || r.Code != "" || r.Level != 1 || r.Rows != 3 || r.Run != 1 || len(r.Items) != 9 {
		t.Fatalf("样样就绪的快照：%+v", r)
	}
	reqs := g.gs.requests()
	if last := reqs[len(reqs)-1]; last.Op != termproto.GuiOpProbe || last.Repo != "" || last.Conv != "" || last.Text != "" {
		t.Fatalf("repo 只在 Hub 里评估，不该发给 Agent：%+v", last)
	}
	next()

	// 快照里没有这个仓库分组：红灯，错误码就是 new 此刻会返回的
	res, err = g.svc.ProbeFor(ctx, g.a.code, "", "repo:github.com/someone/else", guiWho)
	if err != nil || res.Readiness == nil || res.Readiness.Ready || res.Readiness.FirstFail() == nil || res.Readiness.FirstFail().Code != termproto.GuiErrRepoNotFound {
		t.Fatalf("没有这个分组应当是 repo_not_found：%+v %v", res.Readiness, err)
	}
	next()

	// 失败的探查带着快照（例如窗口里有对话框）：用那份快照评估，探查本身仍按失败记
	snap := guiReadySnapshot(guiRepoTest)
	snap.Blockers = 1
	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrBlockedDialog, Msg: "有对话框", Probe: snap}))
	res, err = g.svc.ProbeFor(ctx, g.a.code, "", guiRepoTest, guiWho)
	if err != nil || res.Outcome != termproto.GuiOutcomeNotSent || res.Readiness == nil || res.Readiness.FirstFail() == nil || res.Readiness.FirstFail().Code != termproto.GuiErrBlockedDialog {
		t.Fatalf("失败结果里的快照也要评估：%+v %+v %v", res, res.Readiness, err)
	}
	next()

	// 没有快照的失败（本机没开 GUI 唤醒）：整次评估记为「探查没成功」，一项也不评
	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrDisabled, Msg: "gui-wake.json 不存在"}))
	res, err = g.svc.ProbeFor(ctx, g.a.code, "", guiRepoTest, guiWho)
	if err != nil || res.Readiness == nil || res.Readiness.Ready || res.Readiness.Code != termproto.GuiErrDisabled || len(res.Readiness.Items) != 9 {
		t.Fatalf("探查没成功：%+v %v", res.Readiness, err)
	}
	for _, it := range res.Readiness.Items {
		if it.State != termproto.ReadyUnknown {
			t.Errorf("探查没成功时每一项都该是 unknown：%+v", it)
		}
	}
}

// 没有发出去的结果带「你要做什么」（按错误码查表，与网页、命令行共用同一份文字）；已发送、结果不确定与只读成功的没有这一项。
func TestGuiWake_ResultAdviceOnlyForNotSent(t *testing.T) {
	g := newGuiFixture(t)
	ctx := context.Background()
	next := func() { g.env.clock.Advance(guiProbeMinInterval + time.Second) }

	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrNoEndpoint, Msg: "连不上 127.0.0.1:9222"}))
	res, err := g.svc.Probe(ctx, g.a.code, "", guiWho)
	if err != nil || res.Outcome != termproto.GuiOutcomeNotSent {
		t.Fatalf("准备：%+v %v", res, err)
	}
	if want := termproto.GuiAdvice(termproto.GuiErrNoEndpoint); want == "" || res.Advice != want {
		t.Fatalf("没发出去的结果应带这个错误码的建议：%q，想要 %q", res.Advice, want)
	}
	next()

	// 没有建议的码（调用方写错了请求）：不编一句
	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrBadRequest, Msg: "x"}))
	if res, err = g.svc.Probe(ctx, g.a.code, "", guiWho); err != nil || res.Advice != "" {
		t.Fatalf("没有建议的码不该有建议：%+v %v", res, err)
	}
	next()

	// 只读成功：没有可做的事
	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: guiReadySnapshot(guiRepoTest)}))
	if res, err = g.svc.Probe(ctx, g.a.code, "", guiWho); err != nil || res.Advice != "" {
		t.Fatalf("只读成功不该带建议：%+v %v", res, err)
	}

	// 其余结果按表判断：已发送、结果不确定（那里有更长的专门说法：不要重试）与没有错误码的都不带
	for _, c := range []struct {
		name string
		res  termproto.GuiRes
		want string
	}{
		{"没发出去", termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrBlockedDialog}, termproto.GuiAdvice(termproto.GuiErrBlockedDialog)},
		{"结果不确定", termproto.GuiRes{Outcome: termproto.GuiOutcomeUnknown, Code: termproto.GuiErrOutcomeUnknown}, ""},
		{"已发送", termproto.GuiRes{Outcome: termproto.GuiOutcomeSent, Code: termproto.GuiErrBlockedDialog}, ""},
		{"没发出去但没有错误码", termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent}, ""},
	} {
		if got := guiResultOf("resume", g.a.code, c.res).Advice; got != c.want {
			t.Errorf("%s：建议 %q，想要 %q", c.name, got, c.want)
		}
	}

	// JSON：advice 缺省不出现（前端按可选字段读）
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), `"advice"`) {
		t.Errorf("没有建议时 JSON 里不该有 advice：%s", b)
	}
}

func TestGuiWake_ProbeRejectsBadRepoArguments(t *testing.T) {
	g := newGuiFixture(t)
	ctx := context.Background()
	for name, repo := range map[string]string{
		"不是 repo: 开头": "github.com/owner/name",
		"带空白":         "repo:github.com/owner/na me",
		"太长":          "repo:" + strings.Repeat("a", termproto.MaxGuiRepoBytes),
	} {
		_, err := g.svc.ProbeFor(ctx, g.a.code, "", repo, guiWho)
		if err == nil {
			t.Errorf("%s：repo 写法不对应当被拒绝", name)
			continue
		}
		wantGuiRefusal(t, err, guiCodeBadRequest, http.StatusBadRequest)
	}
	_, err := g.svc.ProbeFor(ctx, g.a.code, guiConvA, guiRepoTest, guiWho)
	wantGuiRefusal(t, err, guiCodeBadRequest, http.StatusBadRequest) // 就绪度看整个窗口，不能限定某个会话
	if n := g.gs.count(); n != 0 {
		t.Fatalf("被拒绝的请求不该到达主机：%d", n)
	}
}

// REST：登录即可探查；给了 repo 的结果里有 readiness，写错的 repo 是 400；readiness 的 JSON 形状是前端依赖的契约。
func TestGuiWake_ProbeRESTCarriesReadiness(t *testing.T) {
	g := newGuiFixture(t)
	g.gs.on(guiAnswer(termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: guiReadySnapshot(guiRepoTest)}))
	login := []string{"Authorization", humanAuth(testUser)}

	if r := g.env.call("POST", guiPath+"/probe", map[string]any{"host": g.a.code, "repo": guiRepoTest}); r.Status != http.StatusUnauthorized {
		t.Fatalf("没登录不能探查：%d %s", r.Status, r.Raw)
	}
	r := g.env.call("POST", guiPath+"/probe", map[string]any{"host": g.a.code, "repo": guiRepoTest}, login...)
	if r.Status != 200 {
		t.Fatalf("REST 探查：%d %s", r.Status, r.Raw)
	}
	res, _ := r.Body["result"].(map[string]any)
	rd, _ := res["readiness"].(map[string]any)
	items, _ := rd["items"].([]any)
	if rd["ready"] != true || rd["repo"] != guiRepoTest || rd["level"] != float64(1) || len(items) != 9 {
		t.Fatalf("readiness 的形状：%s", r.Raw)
	}
	first, _ := items[0].(map[string]any)
	if first["id"] != termproto.ReadyEndpoint || first["state"] != termproto.ReadyOK {
		t.Fatalf("第一项应是 endpoint / ok：%v", first)
	}
	if _, has := res["probe"]; !has {
		t.Fatalf("探查结果本身不该因为带了 repo 而少了快照：%s", r.Raw)
	}

	g.env.clock.Advance(guiProbeMinInterval + time.Second)
	r = g.env.call("POST", guiPath+"/probe", map[string]any{"host": g.a.code}, login...)
	if res, _ := r.Body["result"].(map[string]any); r.Status != 200 || res["readiness"] != nil {
		t.Fatalf("不带 repo 就没有 readiness：%d %s", r.Status, r.Raw)
	}

	r = g.env.call("POST", guiPath+"/probe", map[string]any{"host": g.a.code, "repo": "not-a-repo"}, login...)
	if r.Status != http.StatusBadRequest || r.str("code") != guiCodeBadRequest {
		t.Fatalf("写错的 repo：%d %s", r.Status, r.Raw)
	}
}

// ---------- REST ----------

func TestGuiWake_RESTAuthAndStatuses(t *testing.T) {
	g := newGuiFixture(t)
	login := []string{"Authorization", humanAuth(testUser)}
	body := map[string]any{"workflow_id": guiWF, "action": "resume"}

	// 运行：没登录 401；只登录没解锁 403；都不碰主机。
	if r := g.env.call("POST", guiPath+"/run", body); r.Status != http.StatusUnauthorized {
		t.Fatalf("没登录: %d %s", r.Status, r.Raw)
	}
	if r := g.env.call("POST", guiPath+"/run", body, login...); r.Status != http.StatusForbidden || r.str("code") != "unlock_required" {
		t.Fatalf("没解锁: %d %s", r.Status, r.Raw)
	}
	if g.gs.count() != 0 {
		t.Fatal("被拒绝的请求不该碰主机")
	}

	// 解锁后：200 + result，调用方看 outcome。
	r := g.env.call("POST", guiPath+"/run", body, g.adm...)
	if res := guiResultMap(t, r); r.Status != 200 || res["outcome"] != "sent" || res["conversation_id"] != guiConvA || res["host"] != g.a.code {
		t.Fatalf("运行: %d %s", r.Status, r.Raw)
	}

	// Hub 自己拒绝（什么都没发生）：带状态码与错误码，没有 result。
	r = g.env.call("POST", guiPath+"/run", body, g.adm...)
	if r.Status != http.StatusTooManyRequests || r.str("code") != guiCodeInterval || r.str("error") == "" || r.Body["result"] != nil {
		t.Fatalf("隔得太近: %d %s", r.Status, r.Raw)
	}
	if r := g.env.call("POST", guiPath+"/run", map[string]any{"workflow_id": "wf-none", "action": "resume"}, g.adm...); r.Status != http.StatusConflict || r.str("code") != guiCodeNoTarget {
		t.Fatalf("没有目标: %d %s", r.Status, r.Raw)
	}
	if r := g.env.call("POST", guiPath+"/run", map[string]any{"workflow_id": guiWF, "action": "fly"}, g.adm...); r.Status != http.StatusBadRequest || r.str("code") != guiCodeBadAction {
		t.Fatalf("坏动作: %d %s", r.Status, r.Raw)
	}
	if r := g.env.call("POST", guiPath+"/run", "not an object", g.adm...); r.Status != http.StatusBadRequest {
		t.Fatalf("坏请求体: %d %s", r.Status, r.Raw)
	}

	// 交给主机之后失败：仍然是 200，要看 outcome。
	g.env.clock.Advance(guiWakeMinInterval + time.Second)
	g.gs.on(guiNotSent(termproto.GuiErrNoEndpoint))
	r = g.env.call("POST", guiPath+"/run", body, g.adm...)
	if res := guiResultMap(t, r); r.Status != 200 || res["outcome"] != "not_sent" || res["code"] != termproto.GuiErrNoEndpoint {
		t.Fatalf("没发出: %d %s", r.Status, r.Raw)
	}

	// 探查：登录即可；格式不对 400；主机不存在 404。
	g.gs.on(nil)
	g.env.clock.Advance(guiProbeMinInterval + time.Second)
	r = g.env.call("POST", guiPath+"/probe", map[string]any{"host": strings.ToLower(g.a.code)}, login...)
	if res := guiResultMap(t, r); r.Status != 200 || res["outcome"] != "read" || res["probe"] == nil {
		t.Fatalf("探查: %d %s", r.Status, r.Raw)
	}
	g.env.clock.Advance(guiProbeMinInterval + time.Second)
	if r := g.env.call("POST", guiPath+"/probe", map[string]any{"host": "nope"}, login...); r.Status != http.StatusBadRequest || r.str("code") != guiCodeBadRequest {
		t.Fatalf("探查格式不对: %d %s", r.Status, r.Raw)
	}
	if r := g.env.call("POST", guiPath+"/probe", map[string]any{"host": guiGhost}, login...); r.Status != http.StatusNotFound || r.str("code") != guiCodeHostMissing {
		t.Fatalf("探查不存在的主机: %d %s", r.Status, r.Raw)
	}
}

// ---------- 线上收发（agentConn.guiCall） ----------

// 几个在途请求的应答可以乱序回来，各归各的。
func TestGuiCall_RepliesAreMatchedToTheirRequests(t *testing.T) {
	g := newGuiFixture(t)
	ag := g.env.hub.onlineAgent(g.a.code)
	arrived := make(chan struct{}, 1)
	g.gs.on(func(req termproto.GuiReq) *termproto.GuiRes {
		if req.Conv != "" { // B：由 A 替它答，保证 B 的答案在 A 之前到
			arrived <- struct{}{}
			return nil
		}
		<-arrived
		var bReq uint32
		for _, r := range g.gs.requests() {
			if r.Conv != "" {
				bReq = r.Req
			}
		}
		g.a.send(termproto.GuiRes{T: termproto.TGuiRes, Req: bReq, Outcome: termproto.GuiOutcomeRead, Probe: guiProbeSnapshot("B")})
		return &termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: guiProbeSnapshot("A")}
	})

	type out struct {
		res  termproto.GuiRes
		sent bool
		err  error
	}
	call := func(conv string) chan out {
		ch := make(chan out, 1)
		go func() {
			res, sent, err := ag.guiCall(context.Background(), termproto.GuiReq{Op: termproto.GuiOpProbe, Conv: conv}, 3*time.Second)
			ch <- out{res, sent, err}
		}()
		return ch
	}
	chA := call("")
	g.gs.waitFor(t, 1)
	chB := call(guiConvA)

	a, b := <-chA, <-chB
	if a.err != nil || b.err != nil || !a.sent || !b.sent {
		t.Fatalf("两个请求都该成功: %+v / %+v", a, b)
	}
	if a.res.Probe == nil || a.res.Probe.Selected != "A" || b.res.Probe == nil || b.res.Probe.Selected != "B" || a.res.Req == b.res.Req {
		t.Fatalf("应答被串了: A=%+v B=%+v", a.res, b.res)
	}
}

func TestGuiCall_FailuresSayWhetherTheFrameWasWritten(t *testing.T) {
	g := newGuiFixture(t)
	ag := g.env.hub.onlineAgent(g.a.code)
	probe := termproto.GuiReq{Op: termproto.GuiOpProbe}

	// 在途请求已满：没写出去。
	var ids []uint32
	for i := 0; i < maxPendingGuiReqs; i++ {
		id, _, err := ag.registerGuiReq()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, sent, err := ag.guiCall(context.Background(), probe, time.Second); sent || !errors.Is(err, errGuiTooMany) {
		t.Fatalf("在途请求已满: sent=%v err=%v", sent, err)
	}
	for _, id := range ids {
		ag.unregisterGuiReq(id)
	}

	// 构造出来的请求形状不对：没写出去。
	if _, sent, err := ag.guiCall(context.Background(), termproto.GuiReq{Op: "fly"}, time.Second); sent || !errors.Is(err, errGuiProtocol) {
		t.Fatalf("形状不对: sent=%v err=%v", sent, err)
	}

	// 写出去之后调用方取消：写出去了，要当作结果未知。
	g.gs.on(func(termproto.GuiReq) *termproto.GuiRes { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 300 && g.gs.count() < 1; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	if _, sent, err := ag.guiCall(ctx, probe, 5*time.Second); !sent || !errors.Is(err, context.Canceled) {
		t.Fatalf("取消: sent=%v err=%v", sent, err)
	}

	// 等不到应答：写出去了，超时。迟到的应答被丢弃，不会串给后面的请求。
	var calls atomic.Int32
	g.gs.on(func(req termproto.GuiReq) *termproto.GuiRes {
		if calls.Add(1) == 1 {
			time.Sleep(250 * time.Millisecond)
			return &termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: guiProbeSnapshot("late")}
		}
		return defaultGuiReply(req)
	})
	if _, sent, err := ag.guiCall(context.Background(), probe, 100*time.Millisecond); !sent || !errors.Is(err, errGuiTimeout) {
		t.Fatalf("超时: sent=%v err=%v", sent, err)
	}
	time.Sleep(400 * time.Millisecond) // 让迟到的应答真的到达并被丢弃
	res, sent, err := ag.guiCall(context.Background(), probe, 3*time.Second)
	if err != nil || !sent || res.Outcome != termproto.GuiOutcomeRead || res.Probe == nil || res.Probe.Selected != "" {
		t.Fatalf("之后的请求应拿到自己的答案、而不是迟到的那个: %+v sent=%v err=%v", res, sent, err)
	}
	ag.mu.Lock()
	pending := len(ag.guiWaits)
	ag.mu.Unlock()
	if pending != 0 {
		t.Fatalf("等待表应已清空: %d", pending)
	}

	// 连接没了：没写出去，调用方可以放心回退。
	g.a.close()
	eventually(t, 2*time.Second, "Hub 看到主机离线", func() bool { return !ag.isEnabled() })
	if _, sent, err := ag.guiCall(context.Background(), probe, time.Second); sent || !errors.Is(err, errAgentNotActive) {
		t.Fatalf("离线: sent=%v err=%v", sent, err)
	}
	if out := g.svc.dispatch(context.Background(), ag, probe); out.Outcome != termproto.GuiOutcomeNotSent || out.Code != termexec.CodeHostOffline || !out.SafeToFallback() {
		t.Fatalf("离线应归一成可回退的没发出: %+v", out)
	}
}

func TestGuiSupportReadsTheHandshakeAndTheHolder(t *testing.T) {
	g := newGuiFixture(t)
	ag := g.env.hub.onlineAgent(g.a.code)
	if ok, denied, mode, ops := ag.guiSupport(); !ok || denied || mode != termproto.GuiWakeOn || strings.Join(ops, ",") != "probe,resume,new" {
		t.Fatalf("握手自报没读对: %v %v %q %v", ok, denied, mode, ops)
	}
	g.setGuiMeta("", "")
	if ok, _, _, _ := ag.guiSupport(); ok {
		t.Fatal("旧版本（没有自报）不该算支持")
	}
	g.setGuiMeta(termproto.GuiWakeOff, "")
	if ok, _, mode, ops := ag.guiSupport(); !ok || mode != termproto.GuiWakeOff || len(ops) != 0 {
		t.Fatalf("支持但没开启: %v %q %v", ok, mode, ops)
	}
	// 没有会话守护进程的状态、或守护进程不可用，就无法确认本机策略：按不支持处理。
	g.setGuiMeta(termproto.GuiWakeOn, "probe")
	ag.mu.Lock()
	h := ag.holder
	ag.holder = nil
	ag.mu.Unlock()
	if ok, _, _, _ := ag.guiSupport(); ok {
		t.Fatal("没有守护进程的状态不该算支持")
	}
	down := *h
	down.State = termproto.HolderUnavailable
	ag.mu.Lock()
	ag.holder = &down
	ag.mu.Unlock()
	if ok, _, _, _ := ag.guiSupport(); ok {
		t.Fatal("守护进程不可用时不该算支持")
	}
	ag.mu.Lock()
	ag.holder = h
	ag.mu.Unlock()
	if ok, _, _, _ := ag.guiSupport(); !ok {
		t.Fatal("守护进程恢复后应又算支持")
	}
}

// 占位之后要再核对一次速率：检查（inspect）通过之后、占位之前，同一个工作流的上一次尝试可能刚好结束。
func TestGuiWake_TheLimitsAreCheckedAgainOnceTheSlotIsTaken(t *testing.T) {
	g := newGuiFixture(t)
	now := g.env.clock.Now()
	in := g.svc.inspect(context.Background(), GuiWakeRequest{WorkflowID: guiWF, Action: "resume"}, now, false)
	if len(in.errs) != 0 {
		t.Fatalf("检查应通过: %+v", in.errs)
	}
	// 检查之后、占位之前，另一次尝试刚好开始并结束了。
	g.seedAudit(t, now, guiWF, "resume", "start", "raced001")
	g.seedAudit(t, now, guiWF, "resume", "end", "raced001", "outcome=sent")

	release, err := g.svc.begin(context.Background(), in, now)
	if err == nil {
		release()
		t.Fatal("占位之后应再核对一次速率，并拒绝这次")
	}
	wantGuiRefusal(t, err, guiCodeInterval, http.StatusTooManyRequests)

	// 被拒绝时占用已经放掉：之后（间隔过了）还能正常运行。
	g.env.clock.Advance(guiWakeMinInterval + time.Second)
	g.mustRun(t, guiWF, "resume", false)
}

func TestGuiWake_AcquireTakesTheWorkflowAndTheHostAndReleaseGivesThemBack(t *testing.T) {
	g := newGuiFixture(t)
	release, err := g.svc.acquire("wf-a", "host-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.acquire("wf-a", "host-2"); err == nil || err.Code != guiCodeBusy || err.Status != http.StatusConflict {
		t.Fatalf("同一个工作流同一时刻只能做一次: %v", err)
	}
	if _, err := g.svc.acquire("wf-b", "host-1"); err == nil || err.Code != guiCodeHostBusy || err.Status != http.StatusConflict {
		t.Fatalf("同一台主机同一时刻只能做一个: %v", err)
	}
	other, err := g.svc.acquire("wf-b", "host-2")
	if err != nil {
		t.Fatalf("别的工作流别的主机互不影响: %v", err)
	}
	release()
	other()
	again, err := g.svc.acquire("wf-a", "host-1")
	if err != nil {
		t.Fatalf("释放之后应能再占: %v", err)
	}
	again()
}

func TestGuiWake_ProbeRefusesSSHHosts(t *testing.T) {
	g := newGuiFixture(t)
	g.addSSHHost(t)
	_, err := g.svc.Probe(context.Background(), guiGhost, "", guiWho)
	wantGuiRefusal(t, err, termexec.CodeHostLegacy, http.StatusConflict)
	if g.gs.count() != 0 {
		t.Fatal("SSH 主机上没有 Cursor 客户端，不该发任何请求")
	}
}

// 请求里的空白与大小写先规整：工作流编号去空白、动作与对话编号转小写（Agent 只认小写 UUID）。
func TestGuiWake_InputsAreNormalisedBeforeTheyReachTheHost(t *testing.T) {
	g := newGuiFixture(t)
	upper := strings.ToUpper(guiConvB)
	g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: "wf-upper", Host: g.a.code, Repo: guiRepoTest})
	g.session(t, "wf-upper", upper, agentstate.EvStop)

	pv := g.svc.Preview(context.Background(), GuiWakeRequest{WorkflowID: "  wf-upper ", Action: " Resume "})
	if !pv.CanRun || pv.WorkflowID != "wf-upper" || pv.Action != "resume" || pv.ConversationID != guiConvB {
		t.Fatalf("预览应规整输入: %+v", pv)
	}
	if _, err := g.svc.Run(context.Background(), GuiWakeRequest{WorkflowID: " wf-upper", Action: "RESUME"}, guiWho); err != nil {
		t.Fatal(err)
	}
	if reqs := g.gs.requests(); len(reqs) != 1 || reqs[0].Op != termproto.GuiOpResume || reqs[0].Conv != guiConvB {
		t.Fatalf("主机应收到小写的对话编号: %+v", reqs)
	}

	if _, err := g.svc.Probe(context.Background(), " "+g.a.code+" ", upper, guiWho); err != nil {
		t.Fatal(err)
	}
	if reqs := g.gs.requests(); len(reqs) != 2 || reqs[1].Conv != guiConvB {
		t.Fatalf("探查的对话编号也该转成小写: %+v", reqs)
	}
}

// 对话是从 Cursor CLI 汇报的：窗口侧栏里多半没有它，预览里要提前说一声。
func TestGuiWake_CLIConversationsGetAHeadsUp(t *testing.T) {
	g := newGuiFixture(t)
	g.setTarget(t, store.GuiWakeTarget{ID: "t2", WorkflowID: "wf-cli", Host: g.a.code, Repo: guiRepoTest})
	g.env.clock.Advance(time.Second)
	g.sessionEvent(t, "wf-cli", guiConvB, "exec-host", "/work/app", "cli", agentstate.EvStop, g.env.clock.Now())

	pv := g.preview("wf-cli", "resume")
	if !pv.CanRun || !strings.Contains(strings.Join(pv.Warnings, "|"), "Cursor CLI") {
		t.Fatalf("CLI 汇报的对话应有提醒: %+v", pv)
	}
	if w := strings.Join(g.preview(guiWF, "resume").Warnings, "|"); strings.Contains(w, "Cursor CLI") {
		t.Fatalf("编辑器里的对话不该有这个提醒: %s", w)
	}
}

// 审计里只剩结束记录（开始记录已被清理）的尝试不算：既不占每日额度，也不触发冷却。
func TestGuiWake_AnEndWithoutItsStartIsNotCounted(t *testing.T) {
	g := newGuiFixture(t)
	now := g.env.clock.Now()
	for i := 0; i < guiWakeDailyMax+5; i++ {
		g.seedAudit(t, now.Add(-time.Duration(10+i)*time.Minute), guiWF, "resume", "end", fmt.Sprintf("orph%04d", i), "outcome=unknown")
	}
	if r := g.mustRun(t, guiWF, "resume", false); r.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("只剩结束记录的尝试不该挡住运行: %+v", r)
	}
}

func TestGuiWake_PreviewShowsWhetherTheHostIsOnline(t *testing.T) {
	g := newGuiFixture(t)
	if pv := g.preview(guiWF, "resume"); pv.Target == nil || !pv.Target.Online {
		t.Fatalf("在线的主机应显示在线: %+v", pv.Target)
	}
	g.a.close()
	eventually(t, 2*time.Second, "Hub 看到主机离线", func() bool {
		ag := g.env.hub.onlineAgent(g.a.code)
		return ag == nil || !ag.isEnabled()
	})
	pv := g.preview(guiWF, "resume")
	if pv.Target == nil || pv.Target.Online || pv.CanRun || pv.Target.HostName != "build box" {
		t.Fatalf("离线的主机应显示离线、仍能认出是哪台: %+v", pv)
	}
}

// 线上格式：issues / warnings 永远是数组（前端直接取 length，null 会让预览面板崩掉）。
func TestGuiWake_PreviewJSONAlwaysHasArrays(t *testing.T) {
	g := newGuiFixture(t)
	login := []string{"Authorization", humanAuth(testUser)}
	r := g.env.call("POST", guiPath+"/preview", map[string]any{"workflow_id": guiWF, "action": "resume"}, login...)
	pv, _ := r.Body["preview"].(map[string]any)
	if r.Status != 200 || pv == nil || pv["can_run"] != true {
		t.Fatalf("预览: %d %s", r.Status, r.Raw)
	}
	for _, k := range []string{"issues", "warnings"} {
		if _, ok := pv[k].([]any); !ok {
			t.Fatalf("%s 应是数组: %s", k, r.Raw)
		}
	}
	// 有问题时同样是数组，且带着稳定错误码。
	r = g.env.call("POST", guiPath+"/preview", map[string]any{"workflow_id": "wf-none", "action": "resume"}, login...)
	pv, _ = r.Body["preview"].(map[string]any)
	issues, _ := pv["issues"].([]any)
	if r.Status != 200 || pv == nil || pv["can_run"] != false || len(issues) == 0 {
		t.Fatalf("没有目标的预览: %d %s", r.Status, r.Raw)
	}
}

// 请求编号绕回时跳过 0（0 在协议里表示「没有编号」）。
func TestGuiCall_RequestNumbersSkipZeroWhenTheyWrapAround(t *testing.T) {
	g := newGuiFixture(t)
	ag := g.env.hub.onlineAgent(g.a.code)
	ag.mu.Lock()
	ag.nextGuiReq = math.MaxUint32
	ag.mu.Unlock()
	id, _, err := ag.registerGuiReq()
	if err != nil || id != 1 {
		t.Fatalf("绕回后应从 1 开始: id=%d err=%v", id, err)
	}
	ag.unregisterGuiReq(id)
	res, sent, err := ag.guiCall(context.Background(), termproto.GuiReq{Op: termproto.GuiOpProbe}, 3*time.Second)
	if err != nil || !sent || res.Outcome != termproto.GuiOutcomeRead {
		t.Fatalf("绕回之后请求仍应正常往返: %+v sent=%v err=%v", res, sent, err)
	}
}

// 目标主机的记录在、但不是「已启用」（被停用或被拦截）：按「不存在或没有启用」拒绝，预览、运行、探查一样。
func TestGuiWake_ADisabledHostIsRefusedLikeAMissingOne(t *testing.T) {
	g := newGuiFixture(t)
	for _, st := range []string{termproto.HostStatusDisabled, termproto.HostStatusBlocked} {
		if _, err := g.env.store.SetTerminalHostStatus(context.Background(), g.a.code, st); err != nil {
			t.Fatalf("把主机置为 %s: %v", st, err)
		}
		pv := g.preview(guiWF, "resume")
		if pv.CanRun || len(pv.Issues) == 0 || pv.Issues[0].Code != guiCodeHostMissing {
			t.Fatalf("%s 的主机应按「不存在或没有启用」拒绝: %+v", st, pv.Issues)
		}
		_, err := g.run(guiWF, "resume", false)
		wantWakeCode(t, err, guiCodeHostMissing)
		g.env.clock.Advance(guiProbeMinInterval + time.Second)
		_, err = g.svc.Probe(context.Background(), g.a.code, "", guiWho)
		wantWakeCode(t, err, guiCodeHostMissing)
	}
	if n := g.gs.count(); n != 0 {
		t.Fatalf("被拒绝的请求不该碰主机: %d", n)
	}
}

// 连接还在登记表里、却已不可用（待启用的连接，或刚断开、还没被清出登记表）：按不在线处理，不往上面发任何东西。
func TestGuiWake_AConnectionThatIsNotActiveCountsAsOffline(t *testing.T) {
	g := newGuiFixture(t)
	ag := g.env.hub.onlineAgent(g.a.code)
	ag.mu.Lock()
	ag.enabled = false
	ag.mu.Unlock()

	pv := g.preview(guiWF, "resume")
	if pv.CanRun || len(pv.Issues) == 0 || pv.Issues[0].Code != termexec.CodeHostOffline || pv.Target == nil || pv.Target.Online {
		t.Fatalf("不可用的连接应按不在线处理: %+v target=%+v", pv.Issues, pv.Target)
	}
	_, err := g.run(guiWF, "resume", false)
	wantWakeCode(t, err, termexec.CodeHostOffline)
	_, err = g.svc.Probe(context.Background(), g.a.code, "", guiWho)
	wantWakeCode(t, err, termexec.CodeHostOffline)
	if n := g.gs.count(); n != 0 {
		t.Fatalf("没有往不可用的连接发请求: %d", n)
	}
}

// 最新的那个会话还没汇报过对话编号时，不能因此当作「不知道对话」：接着用更早的、有编号的那个。
func TestGuiWake_ASessionWithoutAnIdDoesNotHideTheOneThatHasIt(t *testing.T) {
	g := newGuiFixture(t)
	g.env.clock.Advance(time.Second)
	g.sessionEvent(t, guiWF, "", "exec-host-b", "/work/b", "ide", agentstate.EvStop, g.env.clock.Now())
	views, err := g.env.store.ListAgentSessions(context.Background(), store.AgentSessionFilter{WorkflowID: guiWF, Limit: 20}, g.env.clock.Now())
	if err != nil || len(views) < 2 || views[0].ConversationID != "" {
		t.Fatalf("夹具前提不成立：最新的会话应该没有对话编号、且还有更早的会话: %+v %v", views, err)
	}
	pv := g.preview(guiWF, "resume")
	if !pv.CanRun || pv.ConversationID != guiConvA {
		t.Fatalf("应接着有编号的那个对话: can_run=%v conv=%q issues=%+v", pv.CanRun, pv.ConversationID, pv.Issues)
	}
}

// 间隔在恰好满 60 秒时结束：差一点点还要等，到点就放行。
func TestGuiWake_TheIntervalEndsExactlyWhenItsTimeIsUp(t *testing.T) {
	g := newGuiFixture(t)
	// 先对齐到整秒：审计里存的时间再粗，也不会让边界差出一点。
	now := g.env.clock.Now()
	g.env.clock.Advance(now.Truncate(time.Second).Add(time.Second).Sub(now))
	g.mustRun(t, guiWF, "resume", false)
	g.env.clock.Advance(guiWakeMinInterval - time.Millisecond)
	_, err := g.run(guiWF, "resume", false)
	wantWakeCode(t, err, guiCodeInterval)
	g.env.clock.Advance(time.Millisecond)
	if res, err := g.run(guiWF, "resume", false); err != nil || res.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("满 %s 就该放行: %+v %v", guiWakeMinInterval, res, err)
	}
}

// 只有确切发出去了的新开才记下对话编号：没发出去、或结果不确定的，哪怕主机的应答里带着编号，也不能把它记成这个工作流的对话。
func TestGuiWake_OnlyASentNewLearnsTheConversation(t *testing.T) {
	for _, res := range []termproto.GuiRes{
		{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrNoPage, Msg: "test", Conv: guiConvNew},
		{Outcome: termproto.GuiOutcomeUnknown, Code: termproto.GuiErrOutcomeUnknown, Msg: "test", Conv: guiConvNew},
	} {
		g := newGuiFixture(t)
		before := g.linkedConv(guiWF)
		g.gs.on(guiAnswer(res))
		out := g.mustRun(t, guiWF, "new", false)
		if out.Outcome != res.Outcome {
			t.Fatalf("结果应是 %s: %+v", res.Outcome, out)
		}
		if got := g.linkedConv(guiWF); got != before || got == guiConvNew {
			t.Fatalf("%s 的新开不该记下对话编号: 之前 %q 之后 %q", res.Outcome, before, got)
		}
	}
}

// 探查不会点任何东西：不论主机答成什么，没读到就是一次失败的探查（not_sent），而且一定带着错误码。
func TestNormalizeGuiRes_AProbeIsEitherReadOrAFailureWithACode(t *testing.T) {
	for _, in := range []termproto.GuiRes{
		{Outcome: termproto.GuiOutcomeNotSent},
		{Outcome: termproto.GuiOutcomeSent, OK: true},
		{Outcome: termproto.GuiOutcomeUnknown, Code: termproto.GuiErrOutcomeUnknown},
	} {
		got := normalizeGuiRes(termproto.GuiOpProbe, in)
		if got.Outcome != termproto.GuiOutcomeNotSent || got.OK || got.Code == "" {
			t.Fatalf("%+v 应被改成带错误码的 not_sent: %+v", in, got)
		}
	}
	// 主机自己的错误码保留。
	keep := normalizeGuiRes(termproto.GuiOpProbe, termproto.GuiRes{Outcome: termproto.GuiOutcomeNotSent, Code: termproto.GuiErrNoPage})
	if keep.Code != termproto.GuiErrNoPage {
		t.Fatalf("主机给的错误码应保留: %+v", keep)
	}
}

// 回退只用「现在能运行」的预设：这个工作流唯一的预设正忙（上一次运行没结束）时，预览不提回退，真要回退也说明没有可用的预设，
// 不去碰那条忙着的预设。
func TestGuiWake_FallbackNeedsAPresetThatCanRunNow(t *testing.T) {
	g := newGuiFixture(t)
	g.saveLauncherAt(t, "p0", "A 续聊", g.a.code, "/work/app", map[string]any{"workflow_id": guiWF})
	if _, err := g.runLauncher("p0"); err != nil { // 假主机不结束它：p0 现在忙
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "假主机收到运行", func() bool { return g.sim.runCount() == 1 })
	v := g.sessionLaunchers(t, guiWF)
	if len(v.Presets) != 1 || v.Presets[0].CanRun || !v.Presets[0].Busy {
		t.Fatalf("夹具前提不成立：p0 应对应这个会话、并且正忙: %+v", v.Presets)
	}

	if pv := g.preview(guiWF, "resume"); pv.Fallback != nil {
		t.Fatalf("没有现在能运行的预设，预览里不该提回退: %+v", pv.Fallback)
	}
	g.gs.on(guiNotSent(termproto.GuiErrSelectorMissing))
	res := g.mustRun(t, guiWF, "resume", true)
	if res.Fallback == nil || res.Fallback.Attempted || res.Fallback.OK || res.Fallback.Code != "no_fallback_preset" {
		t.Fatalf("应说明没有可回退的预设: %+v", res.Fallback)
	}
	if g.sim.runCount() != 1 {
		t.Fatalf("不该去碰忙着的预设: CLI %d 次", g.sim.runCount())
	}
	rows := g.guiAudits(t, EvGuiWakeRun)
	if len(rows) != 2 || guiAuditFields(rows[1].Detail)["fallback"] != "unavailable" {
		t.Fatalf("结束审计应记 fallback=unavailable: %+v", rows)
	}
}

// 回退被拒绝（这里是同一个预设正在提交另一次运行）：如实写成「回退失败」，不当成成功、也不当成没有预设。
func TestGuiWake_AFailedFallbackIsSaidSo(t *testing.T) {
	g := newGuiFixture(t)
	g.saveFallbackPreset(t)
	if !g.env.hub.guardian.acquireLauncherRun("p1") {
		t.Fatal("夹具前提不成立：应能占住 p1 的提交")
	}
	t.Cleanup(func() { g.env.hub.guardian.releaseLauncherRun("p1") })
	g.gs.on(guiNotSent(termproto.GuiErrSelectorMissing))

	res := g.mustRun(t, guiWF, "resume", true)
	fb := res.Fallback
	if fb == nil || !fb.Attempted || fb.OK || fb.Code != "run_active" || fb.PresetID != "p1" || fb.RunID != "" || fb.Message == "" {
		t.Fatalf("回退应是「试了但被拒绝」: %+v", fb)
	}
	if g.sim.runCount() != 0 {
		t.Fatalf("被拒绝的回退不该到达主机: %d", g.sim.runCount())
	}
	rows := g.guiAudits(t, EvGuiWakeRun)
	if len(rows) != 2 || rows[1].Result != ResultFail || guiAuditFields(rows[1].Detail)["fallback"] != "failed" {
		t.Fatalf("结束审计应记 fallback=failed: %+v", rows)
	}
	if lines := strings.Join(g.chatTexts(guiWF), "\n"); !strings.Contains(lines, "回退到 CLI 唤醒也失败了（run_active）") {
		t.Fatalf("聊天行应说明回退也失败了: %s", lines)
	}
}

// 主机应答里值得提醒人的证据都翻成了句子：清不掉的草稿（清理脚本没跑成时也不知道草稿还在不在）、选中的会话没还原、新会话落在了别的仓库分组。
func TestGuiNotes_TranslateTheEvidenceThatNeedsAHumanLook(t *testing.T) {
	cases := []struct {
		evidence []string
		want     string // 空串：没有提醒
	}{
		{[]string{"typed", "cleanup_failed"}, "输入框里可能还留着"},
		{[]string{"cleanup_failed", "draft_left"}, "输入框里可能还留着"},
		{[]string{"cleanup_skipped_not_ours", "draft_left"}, "输入框里可能还留着"},
		{[]string{"restore_skipped"}, "切换了窗口里选中的会话"},
		{[]string{"restore_failed"}, "没能把窗口里原来选中的会话还原"},
		{[]string{"repo_differs"}, "另一个仓库分组"},
		{[]string{"typed", "send_clicked", "cleanup_ok", "restored"}, ""},
	}
	for _, tc := range cases {
		notes := guiNotes(tc.evidence)
		switch {
		case tc.want == "" && len(notes) != 0:
			t.Fatalf("%v 不该有提醒: %v", tc.evidence, notes)
		case tc.want != "" && (len(notes) != 1 || !strings.Contains(notes[0], tc.want)):
			t.Fatalf("%v 应恰有一条提醒（含 %q）: %v", tc.evidence, tc.want, notes)
		}
	}
}

// 聊天里的系统行记在「人」名下（是人点的运行），并带着结构化的元数据：前端据此认出这是一次 GUI 唤醒、结果如何、在哪台主机上。
func TestGuiWake_TheChatLineCarriesItsMetadata(t *testing.T) {
	g := newGuiFixture(t)
	g.useMarkerTemplate(t, guiWF)
	g.mustRun(t, guiWF, "resume", false)
	if reqs := g.gs.requests(); len(reqs) != 1 || !strings.Contains(reqs[0].Text, guiMarker) {
		t.Fatalf("夹具前提不成立：主机应收到带标记的唤醒词: %+v", reqs)
	}
	evs, err := g.env.store.StreamEvents(context.Background(), "wf:"+guiWF, store.StreamRange{Dir: store.StreamOlder, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var line *model.ConversationEvent
	for i := range evs {
		if evs[i].Kind == model.ConversationEventWake {
			line = &evs[i]
		}
	}
	if line == nil || line.ActorKind != "human" || line.ActorRef != "web" {
		t.Fatalf("系统行应记在「人」名下: %+v", line)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(line.Meta), &meta); err != nil {
		t.Fatalf("元数据不是 JSON: %q %v", line.Meta, err)
	}
	if meta["mode"] != "gui_wake" || meta["action"] != "resume" || meta["outcome"] != "sent" || meta["host"] != g.a.code {
		t.Fatalf("元数据不对: %v", meta)
	}
	if strings.Contains(line.Meta, guiMarker) || strings.Contains(line.Text, guiMarker) {
		t.Fatalf("系统行里不该有唤醒词的文字: %+v", line)
	}
}

// 探查的主机码与对话编号去掉首尾空白（对话编号再转小写）之后才校验、才交给主机。
func TestGuiWake_ProbeInputsAreTrimmedAndLowered(t *testing.T) {
	g := newGuiFixture(t)
	res, err := g.svc.Probe(context.Background(), "  "+g.a.code+"\n", "\t"+strings.ToUpper(guiConvA)+"  ", guiWho)
	if err != nil || res.Outcome != termproto.GuiOutcomeRead {
		t.Fatalf("带空白、大写的输入应被规整后接受: %+v %v", res, err)
	}
	if reqs := g.gs.requests(); len(reqs) != 1 || reqs[0].Op != termproto.GuiOpProbe || reqs[0].Conv != guiConvA {
		t.Fatalf("主机应收到规整后的对话编号: %+v", reqs)
	}
}

// 探查进行中，同一台主机不接别的 GUI 动作（同一台主机同一时刻只做一个）；探查结束之后放开。
func TestGuiWake_AProbeInFlightOccupiesTheHost(t *testing.T) {
	g := newGuiFixture(t)
	release := g.gs.hold(t)
	done := make(chan error, 1)
	go func() {
		_, err := g.svc.Probe(context.Background(), g.a.code, "", guiWho)
		done <- err
	}()
	g.gs.waitFor(t, 1)

	_, err := g.run(guiWF, "resume", false)
	wantGuiRefusal(t, err, guiCodeHostBusy, http.StatusConflict)
	if n := g.gs.count(); n != 1 {
		t.Fatalf("被拒绝的运行不该到达主机: %d", n)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("探查应成功: %v", err)
		}
	case <-time.After(slowMachineWait):
		t.Fatal("探查没有结束")
	}
	if res := g.mustRun(t, guiWF, "resume", false); res.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("探查结束后主机应放开: %+v", res)
	}
}

// 探查与运行一样：调用方（浏览器）断了，Hub 也要等到主机的应答并记下来，而不是当作结果不明。
func TestGuiWake_ProbeSurvivesTheCallerGoingAway(t *testing.T) {
	g := newGuiFixture(t)
	release := g.gs.hold(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type out struct {
		res *GuiWakeResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := g.svc.Probe(ctx, g.a.code, "", guiWho)
		done <- out{res, err}
	}()
	g.gs.waitFor(t, 1)
	cancel()
	release()

	select {
	case o := <-done:
		if o.err != nil || o.res == nil || o.res.Outcome != termproto.GuiOutcomeRead {
			t.Fatalf("调用方走了也该拿到主机的应答: %+v %v", o.res, o.err)
		}
	case <-time.After(slowMachineWait):
		t.Fatal("探查没有结束")
	}
	if rows := g.guiAudits(t, EvGuiWakeProbe); len(rows) != 1 || rows[0].Result != ResultOK {
		t.Fatalf("探查记录应写下主机的应答: %+v", rows)
	}
}

// 同一个请求编号的应答来了好几次（出错或恶意的 Agent）：多出来的直接丢掉，绝不能把读循环堵住。
func TestGuiCall_ADuplicateAnswerNeverBlocksTheReadLoop(t *testing.T) {
	g := newGuiFixture(t)
	ag := g.env.hub.onlineAgent(g.a.code)
	id, _, err := ag.registerGuiReq()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.unregisterGuiReq(id) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 3; i++ { // 没有人在读：缓冲只放得下第一条
			ag.onGuiRes(termproto.GuiRes{Req: id, Outcome: termproto.GuiOutcomeRead})
		}
	}()
	select {
	case <-done:
	case <-time.After(slowMachineWait):
		t.Fatal("重复的应答把读循环堵住了")
	}
}

// 读目标时一并告诉调用方条数上限（前端据此提示）。
func TestGuiWake_TargetsGetReportsItsLimit(t *testing.T) {
	g := newGuiFixture(t)
	res := g.env.call("GET", guiPath+"/targets", nil, "Authorization", humanAuth(testUser))
	lim, _ := res.Body["limits"].(map[string]any)
	if res.Status != 200 || lim == nil || lim["max_targets"] != float64(store.MaxGuiWakeTargets) {
		t.Fatalf("读目标应带上条数上限: %d %s", res.Status, res.Raw)
	}
}

// 经接口运行与探查时，审计里要记下是谁发起的。
func TestGuiWake_RESTAuditsWhoDidIt(t *testing.T) {
	g := newGuiFixture(t)
	if r := g.env.call("POST", guiPath+"/run", map[string]any{"workflow_id": guiWF, "action": "resume"}, g.adm...); r.Status != 200 {
		t.Fatalf("运行: %d %s", r.Status, r.Raw)
	}
	g.env.clock.Advance(guiProbeMinInterval + time.Second)
	if r := g.env.call("POST", guiPath+"/probe", map[string]any{"host": g.a.code}, "Authorization", humanAuth(testUser)); r.Status != 200 {
		t.Fatalf("探查: %d %s", r.Status, r.Raw)
	}
	for _, ev := range []string{EvGuiWakeRun, EvGuiWakeProbe} {
		rows := g.guiAudits(t, ev)
		if len(rows) == 0 {
			t.Fatalf("%s 应有审计", ev)
		}
		for _, row := range rows {
			if row.Actor != testUser {
				t.Fatalf("%s 的审计应记下发起的人: %+v", ev, row)
			}
		}
	}
}

// 请求写出去之后连接断了：主机可能已经动手，要当作结果未知（写出去了、不能回退），而不是「没写出去」。
func TestGuiCall_ADisconnectAfterTheWriteIsUnknown(t *testing.T) {
	g := newGuiFixture(t)
	g.saveFallbackPreset(t)
	ag := g.env.hub.onlineAgent(g.a.code)
	g.gs.on(func(termproto.GuiReq) *termproto.GuiRes { g.a.close(); return nil })

	if _, sent, err := ag.guiCall(context.Background(), termproto.GuiReq{Op: termproto.GuiOpProbe}, 5*time.Second); !sent || !errors.Is(err, errAgentClosed) {
		t.Fatalf("写出之后断线: sent=%v err=%v", sent, err)
	}
}

func TestGuiWake_ADisconnectAfterTheRequestWasWrittenIsUnknownAndNeverFallsBack(t *testing.T) {
	g := newGuiFixture(t)
	g.saveFallbackPreset(t)
	g.gs.on(func(termproto.GuiReq) *termproto.GuiRes { g.a.close(); return nil })

	res := g.mustRun(t, guiWF, "resume", true)
	if res.Outcome != termproto.GuiOutcomeUnknown || res.Code != termproto.GuiErrOutcomeUnknown || res.Fallback != nil || g.sim.runCount() != 0 {
		t.Fatalf("写出之后断线应是结果不确定、不回退: %+v / CLI %d 次", res, g.sim.runCount())
	}
}

// 冷却在恰好满 5 分钟时结束：差一点点还在冷却，到点就放行。
func TestGuiWake_TheCooldownEndsExactlyWhenItsTimeIsUp(t *testing.T) {
	g := newGuiFixture(t)
	// 先对齐到整秒：审计里存的时间再粗，也不会让边界差出一点。
	now := g.env.clock.Now()
	g.env.clock.Advance(now.Truncate(time.Second).Add(time.Second).Sub(now))
	t0 := g.env.clock.Now()
	g.seedAudit(t, t0.Add(-time.Second), guiWF, "resume", "start", "bound0001")
	g.seedAudit(t, t0, guiWF, "resume", "end", "bound0001", "outcome=unknown")

	g.env.clock.Advance(guiWakeUnknownCooldown - time.Millisecond)
	_, err := g.run(guiWF, "resume", false)
	wantWakeCode(t, err, guiCodeCooldown)
	g.env.clock.Advance(time.Millisecond)
	if res, err := g.run(guiWF, "resume", false); err != nil || res.Outcome != termproto.GuiOutcomeSent {
		t.Fatalf("满 %s 就该放行: %+v %v", guiWakeUnknownCooldown, res, err)
	}
}
