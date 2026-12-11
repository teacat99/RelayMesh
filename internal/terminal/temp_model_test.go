package terminal

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 临时主机的模型访问（#352，用户 Q276 选 a）：
// 设置与令牌授权只放 Hub 内存、随主机一起消失；默认关、逐台手动开；Agent 本机一票否决照旧；不写库、不改库结构。

type tempExecFixture struct {
	env  *testEnv
	a    *fakeAgent
	sim  *hostSim
	adm  []string
	svc  *ExecService
	meta termproto.Meta
}

// newTempExecFixture 启用一台临时主机（走真实的发现 → 启用流程），接上假守护进程。
// 和 newExecFixture 不同：不替它打开模型访问——默认关闭正是要验证的初始状态。
func newTempExecFixture(t *testing.T, opts ...envOption) *tempExecFixture {
	t.Helper()
	env := newTestEnv(t, append([]envOption{withExec()}, opts...)...)
	meta := testMeta("temp-box")
	meta.Kind = termproto.KindTemporary
	a := env.enrollAgent(meta, "临时箱")
	sim := attachSim(a)
	f := &tempExecFixture{env: env, a: a, sim: sim, adm: env.admin(), svc: env.hub.Exec(), meta: meta}
	sim.reportHolder(false, true)
	eventually(t, 2*time.Second, "Hub 识别临时主机的 exec 能力", func() bool {
		ag := env.hub.onlineAgent(a.code)
		if ag == nil {
			return false
		}
		ok, _, _ := ag.execSupport()
		return ok
	})
	return f
}

func (f *tempExecFixture) setModel(t *testing.T, body map[string]any) apiResult {
	t.Helper()
	res := f.env.call("POST", "/api/v1/terminal/hosts/"+f.a.code+"/model", body, f.adm...)
	if res.Status != http.StatusOK {
		t.Fatalf("设置临时主机的模型访问失败: %d %s", res.Status, res.Raw)
	}
	return res
}

func (f *tempExecFixture) putToken(id uint, granted bool) apiResult {
	return f.env.call("PUT", "/api/v1/terminal/hosts/"+f.a.code+"/model-tokens", map[string]any{"credential_id": id, "granted": granted}, f.adm...)
}

func (f *tempExecFixture) mustPutToken(t *testing.T, id uint, granted bool) apiResult {
	t.Helper()
	res := f.putToken(id, granted)
	if res.Status != http.StatusOK {
		t.Fatalf("授权 / 收回令牌 %d（granted=%v）失败: %d %s", id, granted, res.Status, res.Raw)
	}
	return res
}

func (f *tempExecFixture) caller(c *model.MCPCredential) termexec.Caller {
	return termexec.Caller{
		CredentialID: c.ID, CredentialName: c.Name, Credential: c, Permissions: c.Permissions,
		TokenString: execToken, Source: "db_credential", RemoteIP: "10.0.0.5", UserAgent: "TestClient/1.0",
	}
}

func (f *tempExecFixture) targets(t *testing.T, c *model.MCPCredential) []termexec.Target {
	t.Helper()
	out, err := f.svc.Targets(context.Background(), f.caller(c), "")
	if err != nil {
		t.Fatal(err)
	}
	return out.(*termexec.TargetsResult).Targets
}

func (f *tempExecFixture) exec(c *model.MCPCredential, wait termexec.ExecRequest, cmd string) (*termexec.RunResult, error) {
	res, err := f.svc.Exec(context.Background(), f.caller(c), withTarget(wait, f.a.code, cmd))
	if err != nil {
		return nil, err
	}
	return res.(*termexec.RunResult), nil
}

// completeWith 让假主机对每个 run 立即成功结束；hangRuns 让它一直「在跑」（用来验证取消）。
func (f *tempExecFixture) completeWith(stdout string) {
	f.sim.onRun = func(s *hostSim, m termproto.Run) {
		s.started(m.ID)
		s.end(m.ID, termproto.RunExited, intp(0), stdout, "")
	}
}

func (f *tempExecFixture) hangRuns() {
	f.sim.onRun = func(s *hostSim, m termproto.Run) { s.started(m.ID) }
}

func (f *tempExecFixture) hostJSON(t *testing.T) map[string]any {
	t.Helper()
	return hostViewOf(t, f.env, f.a.code)
}

func modelTokensOf(hv map[string]any) []uint {
	list, _ := hv["model_tokens"].([]any)
	out := make([]uint, 0, len(list))
	for _, v := range list {
		out = append(out, uint(v.(float64)))
	}
	return out
}

// ---------- 主流程 ----------

func TestTempHostModelAccessFlow(t *testing.T) {
	f := newTempExecFixture(t)
	f.completeWith("hi\n")
	tok := f.env.mkModelToken("模型甲", nil)

	// 默认：主机的模型访问是关的，也没有任何令牌被授权——模型根本看不到这台主机。
	hv := f.hostJSON(t)
	if hv["temporary"] != true || hv["allow_model"] != false || hv["model_paused"] != false || hv["default_for_new_models"] != "deny" {
		t.Fatalf("临时主机的默认模型状态不对: %v", hv)
	}
	if _, has := hv["model_tokens"]; has {
		t.Fatalf("没有授权时不应带 model_tokens: %v", hv)
	}
	if got := f.targets(t, tok); len(got) != 0 {
		t.Fatalf("没有授权的令牌不应看到临时主机: %+v", got)
	}
	_, err := f.exec(tok, waitSet(5), "id")
	wantCode(t, err, termexec.CodeHostNotFound)

	// 授权令牌（只放内存）：看得见了，但主机的模型访问还没打开 → host_model_off，命令没有下发。
	res := f.mustPutToken(t, tok.ID, true)
	host, _ := res.Body["host"].(map[string]any)
	if host == nil || !slices.Equal(modelTokensOf(host), []uint{tok.ID}) {
		t.Fatalf("响应里的主机应带上刚授权的令牌: %s", res.Raw)
	}
	if hosts := f.env.tokenHosts("模型甲"); len(hosts) != 0 {
		t.Fatalf("临时主机的授权不得写进令牌自己的（库内）主机名单，得到 %v", hosts)
	}
	tg := f.targets(t, tok)
	if len(tg) != 1 || tg[0].MachineCode != f.a.code || tg[0].Name != "临时箱" || tg[0].Usable || tg[0].Blocked != termexec.CodeHostOff {
		t.Fatalf("授权后应看到、但未打开 → host_model_off: %+v", tg)
	}
	_, err = f.exec(tok, waitSet(5), "id")
	wantCode(t, err, termexec.CodeHostOff)
	if f.sim.runCount() != 0 {
		t.Fatalf("被挡住的请求不应下发到主机")
	}

	// 打开主机的模型访问 → 能跑；运行记录照常写库（它记录的是发生过什么，不是授权状态）。
	f.setModel(t, map[string]any{"allow_model": true})
	got, err := f.exec(tok, waitSet(5), "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != model.RunSucceeded || got.Target != f.a.code || got.Stdout == nil || got.Stdout.Text != "hi\n" {
		t.Fatalf("结果 = %+v", got)
	}
	rec, err := f.env.store.GetTerminalRun(context.Background(), got.RunID)
	if err != nil || rec == nil || rec.Target != f.a.code || rec.CredentialName != "模型甲" || rec.State != model.RunSucceeded {
		t.Fatalf("运行记录 = %+v %v", rec, err)
	}
	if tg := f.targets(t, tok); len(tg) != 1 || !tg[0].Usable || tg[0].Blocked != "" {
		t.Fatalf("打开后应可用: %+v", tg)
	}

	// 主机列表如实反映（界面据此画开关与授权矩阵）。
	hv = f.hostJSON(t)
	if hv["allow_model"] != true || !slices.Equal(modelTokensOf(hv), []uint{tok.ID}) {
		t.Fatalf("主机视图 = %v", hv)
	}

	// 审计：授权、设置都留痕，并标明是临时主机；库里没有任何主机记录。
	eventually(t, 2*time.Second, "授权审计", func() bool { return auditHas(t, f.env, EvModelGrant, "reason=temp_grant") })
	eventually(t, 2*time.Second, "设置审计", func() bool {
		return auditHas(t, f.env, EvHostModel, "allow_model=true") && auditHas(t, f.env, EvHostModel, "temp=true")
	})
	if recs, _ := f.env.store.ListTerminalHosts(context.Background()); len(recs) != 0 {
		t.Fatalf("临时主机不得在库里留下主机记录: %d", len(recs))
	}
}

// 授权被收回、开关被关、改成只读、被暂停：进行中的运行都要立刻取消，之后的请求都被挡住。
func TestTempHostRevocationCancelsRuns(t *testing.T) {
	cases := []struct {
		name   string
		revoke func(t *testing.T, f *tempExecFixture, tok *model.MCPCredential)
		blocks string // 之后的新请求应得到的错误码
	}{
		{"收回令牌授权", func(t *testing.T, f *tempExecFixture, tok *model.MCPCredential) { f.mustPutToken(t, tok.ID, false) }, termexec.CodeHostNotFound},
		{"关掉主机的模型访问", func(t *testing.T, f *tempExecFixture, _ *model.MCPCredential) {
			f.setModel(t, map[string]any{"allow_model": false})
		}, termexec.CodeHostOff},
		{"改成只读", func(t *testing.T, f *tempExecFixture, _ *model.MCPCredential) {
			f.setModel(t, map[string]any{"exec_mode": "readonly"})
		}, termexec.CodeReadonly},
		{"暂停这台主机", func(t *testing.T, f *tempExecFixture, _ *model.MCPCredential) {
			if err := f.svc.SetPaused(context.Background(), "host", f.a.code, true, testUser, "127.0.0.1"); err != nil {
				t.Fatal(err)
			}
		}, termexec.CodePaused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTempExecFixture(t)
			f.hangRuns()
			tok := f.env.mkModelToken("模型甲", nil)
			f.mustPutToken(t, tok.ID, true)
			f.setModel(t, map[string]any{"allow_model": true})
			if _, err := f.exec(tok, waitSet(0), "sleep 300"); err != nil {
				t.Fatal(err)
			}
			if n := f.svc.ActiveOnHost(f.a.code); n != 1 {
				t.Fatalf("应有 1 个进行中的运行，得到 %d", n)
			}
			if hv := f.hostJSON(t); hv["model_running"] != float64(1) {
				t.Fatalf("主机视图应显示 1 个进行中的运行: %v", hv)
			}

			tc.revoke(t, f, tok)
			eventually(t, 3*time.Second, "进行中的运行被取消", func() bool { return f.sim.cancelCount() >= 1 })
			_, err := f.exec(tok, waitSet(0), "id")
			wantCode(t, err, tc.blocks)
		})
	}
}

func TestTempHostExecModes(t *testing.T) {
	f := newTempExecFixture(t)
	tok := f.env.mkModelToken("模型甲", nil)
	f.mustPutToken(t, tok.ID, true)
	f.setModel(t, map[string]any{"allow_model": true, "exec_mode": "readonly"})

	_, err := f.exec(tok, waitSet(1), "id")
	wantCode(t, err, termexec.CodeReadonly)

	// 需人工批准：停在 awaiting_approval，批准后才下发（批准路径取的也是临时主机的记录）。
	f.setModel(t, map[string]any{"exec_mode": "approve"})
	f.completeWith("approved\n")
	res, err := f.exec(tok, waitSet(0), "echo approved")
	if err != nil {
		t.Fatal(err)
	}
	if res.State != model.RunAwaitingApproval || res.Mode != "approve" {
		t.Fatalf("需批准模式应停在 awaiting_approval: %+v", res)
	}
	if f.sim.runCount() != 0 {
		t.Fatalf("批准前不得下发")
	}
	if r := f.env.call("POST", "/api/v1/terminal/exec/runs/"+res.RunID+"/approve", nil, f.adm...); r.Status != http.StatusOK {
		t.Fatalf("批准失败: %d %s", r.Status, r.Raw)
	}
	eventually(t, 3*time.Second, "批准后下发并完成", func() bool {
		rec, _ := f.env.store.GetTerminalRun(context.Background(), res.RunID)
		return rec != nil && rec.State == model.RunSucceeded
	})

	// 改回 auto：直接放行。
	f.setModel(t, map[string]any{"exec_mode": "auto"})
	if got, err := f.exec(tok, waitSet(5), "echo auto"); err != nil || got.State != model.RunSucceeded {
		t.Fatalf("auto 模式应直接成功: %+v %v", got, err)
	}
}

// Agent 本机的 --deny-model-exec 一票否决对临时主机同样有效，Hub 上的开关与授权都越不过它。
func TestTempHostAgentVetoStillApplies(t *testing.T) {
	f := newTempExecFixture(t)
	tok := f.env.mkModelToken("模型甲", nil)
	f.mustPutToken(t, tok.ID, true)
	f.setModel(t, map[string]any{"allow_model": true})
	f.sim.reportHolder(true, true)
	eventually(t, 2*time.Second, "Hub 看到 deny_exec", func() bool {
		_, denied, _ := f.env.hub.onlineAgent(f.a.code).execSupport()
		return denied
	})
	_, err := f.exec(tok, waitSet(1), "id")
	wantCode(t, err, termexec.CodeHostDenied)
	if f.sim.runCount() != 0 {
		t.Fatalf("被否决的请求不应下发到主机")
	}
}

// 「全部主机」令牌本来就包含每一台主机：不必逐个授权，但主机自己的开关（默认关）照样管着它。
func TestTempHostWildcardToken(t *testing.T) {
	f := newTempExecFixture(t)
	f.completeWith("ok\n")
	wild := f.env.mkModelToken("通配", func(c *model.MCPCredential) { c.TerminalHosts = model.StringList{"*"} })

	tg := f.targets(t, wild)
	if len(tg) != 1 || tg[0].Usable || tg[0].Blocked != termexec.CodeHostOff {
		t.Fatalf("通配令牌看得到、但主机默认关: %+v", tg)
	}
	f.setModel(t, map[string]any{"allow_model": true})
	if got, err := f.exec(wild, waitSet(5), "echo ok"); err != nil || got.State != model.RunSucceeded {
		t.Fatalf("通配令牌应能用已打开的临时主机: %+v %v", got, err)
	}
	if hv := f.hostJSON(t); len(modelTokensOf(hv)) != 0 {
		t.Fatalf("通配令牌不需要（也不产生）逐个授权: %v", hv)
	}
}

// ---------- 授予「全部」：预览与执行 ----------

func TestTempHostGrantAllAndPreview(t *testing.T) {
	f := newTempExecFixture(t)
	seedModelTokens(f.env) // 普通 / 已有其他主机 / 通配 / 能力URL / 无终端权限
	login := []string{"Authorization", humanAuth(testUser)}
	path := "/api/v1/terminal/hosts/" + f.a.code + "/grant-models"

	// 预览（登录即可）：只算会改动谁，什么也不写。
	res := f.env.call("GET", path, nil, login...)
	if res.Status != http.StatusOK {
		t.Fatalf("预览失败: %d %s", res.Status, res.Raw)
	}
	if got := grantedNames(t, res.Body); !slices.Equal(got, []string{"已有其他主机", "普通"}) {
		t.Fatalf("预览应列出（已有其他主机、普通），得到 %v", got)
	}
	if hv := f.hostJSON(t); len(modelTokensOf(hv)) != 0 {
		t.Fatalf("预览不得改动授权: %v", hv)
	}

	// 执行需要解锁；执行后只放内存，库内名单一个字都不动。
	if r := f.env.call("POST", path, nil, login...); r.Status != http.StatusForbidden || r.str("code") != "unlock_required" {
		t.Fatalf("授予全部必须解锁: %d %s", r.Status, r.Raw)
	}
	res = f.env.call("POST", path, nil, f.adm...)
	if res.Status != http.StatusOK {
		t.Fatalf("授予失败: %d %s", res.Status, res.Raw)
	}
	if got := grantedNames(t, res.Body); !slices.Equal(got, []string{"已有其他主机", "普通"}) {
		t.Fatalf("授予结果 = %v", got)
	}
	if hv := f.hostJSON(t); len(modelTokensOf(hv)) != 2 {
		t.Fatalf("主机视图应带 2 把被授权的令牌: %v", hv)
	}
	if hosts := f.env.tokenHosts("普通"); len(hosts) != 0 {
		t.Fatalf("普通令牌的库内名单不得被改写: %v", hosts)
	}
	if hosts := f.env.tokenHosts("已有其他主机"); !slices.Equal(hosts, []string{"RM-OTHER-0001"}) {
		t.Fatalf("既有条目应保持原样: %v", hosts)
	}
	eventually(t, 2*time.Second, "批量授权审计", func() bool { return auditHas(t, f.env, EvModelGrant, "reason=temp_manual granted=2") })

	// 再来一次：没有新的令牌可授，不重复写审计。
	res = f.env.call("POST", path, nil, f.adm...)
	if got := grantedNames(t, res.Body); len(got) != 0 {
		t.Fatalf("第二次应当什么也不授予: %v", got)
	}

	// 授权后，普通令牌看得见这台主机（主机的开关另算）。
	creds, _ := f.env.store.ListCredentials(context.Background())
	for i := range creds {
		if creds[i].Name == "普通" {
			if tg := f.targets(t, &creds[i]); len(tg) != 1 || tg[0].MachineCode != f.a.code {
				t.Fatalf("普通令牌应看到临时主机: %+v", tg)
			}
		}
	}
}

// ---------- REST 校验 ----------

func TestTempHostModelTokenREST(t *testing.T) {
	f := newTempExecFixture(t)
	tok := f.env.mkModelToken("模型甲", nil)
	noTerm := f.env.mkModelToken("无终端", func(c *model.MCPCredential) { c.Permissions = model.Permissions{Feedback: true} })
	persistent := f.env.enrollAgent(testMeta("persist-box"), "持久")
	base := "/api/v1/terminal/hosts/"

	// 需要解锁。
	login := []string{"Authorization", humanAuth(testUser)}
	if r := f.env.call("PUT", base+f.a.code+"/model-tokens", map[string]any{"credential_id": tok.ID, "granted": true}, login...); r.Status != http.StatusForbidden || r.str("code") != "unlock_required" {
		t.Fatalf("授权令牌必须解锁: %d %s", r.Status, r.Raw)
	}
	// 缺字段。
	if r := f.env.call("PUT", base+f.a.code+"/model-tokens", map[string]any{"credential_id": tok.ID}, f.adm...); r.Status != http.StatusBadRequest {
		t.Fatalf("缺 granted 应 400: %d %s", r.Status, r.Raw)
	}
	if r := f.env.call("PUT", base+f.a.code+"/model-tokens", map[string]any{"granted": true}, f.adm...); r.Status != http.StatusBadRequest {
		t.Fatalf("缺 credential_id 应 400: %d %s", r.Status, r.Raw)
	}
	// 令牌不存在 / 没有终端权限。
	if r := f.putToken(999999, true); r.Status != http.StatusNotFound || r.str("code") != "credential_not_found" {
		t.Fatalf("不存在的令牌应 404 credential_not_found: %d %s", r.Status, r.Raw)
	}
	if r := f.putToken(noTerm.ID, true); r.Status != http.StatusBadRequest || r.str("code") != "bad_request" {
		t.Fatalf("没有终端权限的令牌应 400: %d %s", r.Status, r.Raw)
	}
	// 持久主机：令牌授权写在令牌自己的主机名单里，这个接口不适用。
	if r := f.env.call("PUT", base+persistent.code+"/model-tokens", map[string]any{"credential_id": tok.ID, "granted": true}, f.adm...); r.Status != http.StatusConflict || r.str("code") != "temp_only" {
		t.Fatalf("持久主机应 409 temp_only: %d %s", r.Status, r.Raw)
	}
	// 主机不存在。
	if r := f.env.call("PUT", base+"RM-AAAA-BBBB-CCCC-DDDD/model-tokens", map[string]any{"credential_id": tok.ID, "granted": true}, f.adm...); r.Status != http.StatusNotFound || r.str("code") != "host_not_found" {
		t.Fatalf("不存在的主机应 404: %d %s", r.Status, r.Raw)
	}
	if hv := f.hostJSON(t); len(modelTokensOf(hv)) != 0 {
		t.Fatalf("所有被拒绝的请求都不应改变授权: %v", hv)
	}

	// 幂等：重复授权、重复收回都成功，也只在第一次留审计。
	f.mustPutToken(t, tok.ID, true)
	f.mustPutToken(t, tok.ID, true)
	f.mustPutToken(t, tok.ID, false)
	f.mustPutToken(t, tok.ID, false)
	if hv := f.hostJSON(t); len(modelTokensOf(hv)) != 0 {
		t.Fatalf("收回后应为空: %v", hv)
	}
	n := 0
	logs, _ := f.env.store.ListTerminalAudit(context.Background(), 200, 0)
	for _, l := range logs {
		if l.Event == EvModelGrant && l.MachineCode == f.a.code {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("授权与收回各留一条审计，得到 %d 条", n)
	}

	// 「新模型默认授予」对临时主机没有意义：allow 被拒绝，deny 是无害的空操作；持久主机不受影响。
	if r := f.env.call("POST", base+f.a.code+"/model", map[string]any{"default_for_new_models": "allow"}, f.adm...); r.Status != http.StatusBadRequest || r.str("code") != "bad_request" {
		t.Fatalf("临时主机不支持默认授予 allow: %d %s", r.Status, r.Raw)
	}
	if r := f.env.call("POST", base+f.a.code+"/model", map[string]any{"default_for_new_models": "deny"}, f.adm...); r.Status != http.StatusOK {
		t.Fatalf("deny 应是无害的空操作: %d %s", r.Status, r.Raw)
	}
	if r := f.env.call("POST", base+persistent.code+"/model", map[string]any{"default_for_new_models": "allow"}, f.adm...); r.Status != http.StatusOK {
		t.Fatalf("持久主机的默认授予不受影响: %d %s", r.Status, r.Raw)
	}
	// 不是临时也不存在的主机，设置模型访问仍然是 404。
	if r := f.env.call("POST", base+"RM-AAAA-BBBB-CCCC-DDDD/model", map[string]any{"allow_model": true}, f.adm...); r.Status != http.StatusNotFound {
		t.Fatalf("不存在的主机应 404: %d %s", r.Status, r.Raw)
	}
}

// ---------- 随主机消失 ----------

// 主机满 24 小时：授权在那一刻起失效（不必等清理），清理时取消进行中的运行并断开连接。
func TestTempHostExpiryRemovesModelAccessAndCancelsRuns(t *testing.T) {
	f := newTempExecFixture(t, withFakeClock())
	f.hangRuns()
	tok := f.env.mkModelToken("模型甲", nil)
	f.mustPutToken(t, tok.ID, true)
	f.setModel(t, map[string]any{"allow_model": true})
	if _, err := f.exec(tok, waitSet(0), "sleep 300"); err != nil {
		t.Fatal(err)
	}

	f.env.clock.Advance(TempHostMaxAge + time.Minute)
	if got := f.targets(t, tok); len(got) != 0 {
		t.Fatalf("过期的临时主机不应再被看到: %+v", got)
	}
	_, err := f.exec(tok, waitSet(0), "id")
	wantCode(t, err, termexec.CodeHostNotFound)
	if codes := f.env.hub.temps.grantedCodes(tok.ID, f.env.hub.now()); len(codes) != 0 {
		t.Fatalf("过期主机的授权应一起失效: %v", codes)
	}
	if rec, err := f.env.hub.hostRecord(context.Background(), f.a.code); err != nil || rec != nil {
		t.Fatalf("过期后取不到主机记录: %+v %v", rec, err)
	}

	f.env.hub.maintain()
	eventually(t, 3*time.Second, "清理时取消进行中的模型运行", func() bool { return f.sim.cancelCount() >= 1 })
	if code := f.a.waitClosed(4 * time.Second); code != termproto.CloseDisabled {
		t.Fatalf("过期的临时主机应被断开: %d", code)
	}
}

// 短暂断线（宽限期内）重连：设置与授权原样保留；离线超过宽限期：一起消失。
func TestTempHostModelSettingsSurviveShortReconnectButNotExpiry(t *testing.T) {
	f := newTempExecFixture(t, withFakeClock())
	ctx := context.Background()
	tok := f.env.mkModelToken("模型甲", nil)
	f.mustPutToken(t, tok.ID, true)
	f.setModel(t, map[string]any{"allow_model": true, "exec_mode": "approve"})

	f.a.close()
	eventually(t, 2*time.Second, "离线", func() bool { return f.env.hub.onlineAgent(f.a.code) == nil })
	f.env.clock.Advance(3 * time.Minute)
	b := f.env.connectEnabled(f.a.priv, f.meta)
	rec, err := f.env.hub.hostRecord(ctx, f.a.code)
	if err != nil || rec == nil || !rec.AllowModel || rec.ExecMode != model.TerminalModeApprove {
		t.Fatalf("宽限期内重连应保留设置: %+v %v", rec, err)
	}
	if !f.env.hub.effectiveCredential(tok).AllowsTerminalHost(f.a.code) {
		t.Fatalf("宽限期内重连应保留令牌授权")
	}

	b.close()
	eventually(t, 2*time.Second, "再次离线", func() bool { return f.env.hub.onlineAgent(f.a.code) == nil })
	f.env.clock.Advance(TempHostIdle + time.Minute)
	if rec, _ := f.env.hub.hostRecord(ctx, f.a.code); rec != nil {
		t.Fatalf("离线超过宽限期后主机应已消失: %+v", rec)
	}
	if f.env.hub.effectiveCredential(tok).AllowsTerminalHost(f.a.code) {
		t.Fatalf("离线超过宽限期后令牌授权应一起消失")
	}
}

// 管理员停用 / 删除临时主机：进行中的运行取消，授权消失。
func TestTempHostDisableCancelsRunsAndDropsAccess(t *testing.T) {
	f := newTempExecFixture(t)
	f.hangRuns()
	tok := f.env.mkModelToken("模型甲", nil)
	f.mustPutToken(t, tok.ID, true)
	f.setModel(t, map[string]any{"allow_model": true})
	if _, err := f.exec(tok, waitSet(0), "sleep 300"); err != nil {
		t.Fatal(err)
	}
	if r := f.env.call("POST", "/api/v1/terminal/hosts/"+f.a.code+"/disable", nil, f.adm...); r.Status != http.StatusOK {
		t.Fatalf("停用失败: %d %s", r.Status, r.Raw)
	}
	eventually(t, 3*time.Second, "停用时取消进行中的模型运行", func() bool { return f.sim.cancelCount() >= 1 })
	_, err := f.exec(tok, waitSet(0), "id")
	wantCode(t, err, termexec.CodeHostNotFound)
	if codes := f.env.hub.temps.grantedCodes(tok.ID, f.env.hub.now()); len(codes) != 0 {
		t.Fatalf("停用后授权应一起消失: %v", codes)
	}
}

// ---------- 记录合成与有效凭据 ----------

func TestTempHostRecordsMergeWithPersistentHosts(t *testing.T) {
	f := newTempExecFixture(t)
	persistent := f.env.enrollAgent(testMeta("persist-box"), "持久")
	ctx := context.Background()
	h := f.env.hub

	recs, err := h.hostRecords(ctx)
	if err != nil || len(recs) != 2 || recs[0].MachineCode != persistent.code || recs[1].MachineCode != f.a.code {
		t.Fatalf("持久主机在前、临时主机在后: %+v %v", recs, err)
	}
	got, err := h.hostRecord(ctx, persistent.code)
	if err != nil || got == nil || got.ID == 0 {
		t.Fatalf("持久主机应取到库里的记录: %+v %v", got, err)
	}
	tmp, err := h.hostRecord(ctx, f.a.code)
	if err != nil || tmp == nil || tmp.ID != 0 {
		t.Fatalf("临时主机应取到合成的记录（没有库 ID）: %+v %v", tmp, err)
	}
	if tmp.Status != termproto.HostStatusEnabled || tmp.Kind != model.HostKindAgent || tmp.Remark != "临时箱" || tmp.AllowModel || tmp.ModelPaused || tmp.ExecMode != "" || tmp.DefaultForNewModels != model.HostDefaultDeny {
		t.Fatalf("合成记录的默认值不对: %+v", tmp)
	}
	if none, err := h.hostRecord(ctx, "RM-AAAA-BBBB-CCCC-DDDD"); err != nil || none != nil {
		t.Fatalf("不存在应返回 (nil, nil): %+v %v", none, err)
	}
	// 设置变化即刻反映在合成记录上。
	f.setModel(t, map[string]any{"allow_model": true, "exec_mode": "readonly"})
	if r, _ := h.hostRecord(ctx, f.a.code); r == nil || !r.AllowModel || r.ExecMode != model.TerminalModeReadonly {
		t.Fatalf("合成记录应反映新设置: %+v", r)
	}
}

func TestEffectiveCredentialNeverMutatesTheOriginal(t *testing.T) {
	f := newTempExecFixture(t)
	h := f.env.hub
	tok := f.env.mkModelToken("模型甲", func(c *model.MCPCredential) { c.TerminalHosts = model.StringList{"RM-OTHER-0001"} })
	other := f.env.mkModelToken("模型乙", nil)

	if h.effectiveCredential(nil) != nil {
		t.Fatalf("nil 应原样返回 nil")
	}
	if h.effectiveCredential(tok) != tok {
		t.Fatalf("没有任何临时授权时应原样返回，不拷贝")
	}
	f.mustPutToken(t, tok.ID, true)
	eff := h.effectiveCredential(tok)
	if eff == tok {
		t.Fatalf("有临时授权时应返回副本")
	}
	if !slices.Equal([]string(eff.TerminalHosts), []string{"RM-OTHER-0001", f.a.code}) || !eff.AllowsTerminalHost(f.a.code) || !eff.AllowsTerminalHost("RM-OTHER-0001") {
		t.Fatalf("副本应在库内名单之后追加临时主机: %v", eff.TerminalHosts)
	}
	if !slices.Equal([]string(tok.TerminalHosts), []string{"RM-OTHER-0001"}) || tok.AllowsTerminalHost(f.a.code) {
		t.Fatalf("原对象不得被改动: %v", tok.TerminalHosts)
	}
	if h.effectiveCredential(other) != other || other.AllowsTerminalHost(f.a.code) {
		t.Fatalf("没被授权的令牌不受影响")
	}
}

// ---------- 内存条目的语义 ----------

func TestTempModelSemantics(t *testing.T) {
	var nilM *tempModel
	if a, m, p := nilM.snapshot(); a || m != "" || p {
		t.Fatalf("nil 接收者应读到默认值")
	}
	yes := true
	if nilM.apply(store.HostModelUpdate{AllowModel: &yes}) || nilM.setToken(1, true) || nilM.has(1) || nilM.tokenIDs() != nil {
		t.Fatalf("nil 接收者的写入什么也不做、读到空")
	}

	m := &tempModel{}
	no, readonly, approve := false, model.TerminalModeReadonly, model.TerminalModeApprove
	if m.apply(store.HostModelUpdate{AllowModel: &no}) {
		t.Fatalf("设成当前值不算变化")
	}
	if !m.apply(store.HostModelUpdate{AllowModel: &yes, ExecMode: &readonly}) {
		t.Fatalf("应有变化")
	}
	if a, mode, p := m.snapshot(); !a || mode != readonly || p {
		t.Fatalf("snapshot = %v %q %v", a, mode, p)
	}
	if m.apply(store.HostModelUpdate{AllowModel: &yes, ExecMode: &readonly}) {
		t.Fatalf("重复设置不算变化")
	}
	if !m.apply(store.HostModelUpdate{ExecMode: &approve, ModelPaused: &yes}) {
		t.Fatalf("应有变化")
	}
	if a, mode, p := m.snapshot(); !a || mode != approve || !p {
		t.Fatalf("snapshot = %v %q %v", a, mode, p)
	}

	if !m.setToken(9, true) || m.setToken(9, true) || !m.setToken(3, true) || !m.setToken(5, true) {
		t.Fatalf("重复授权不算变化")
	}
	if !slices.Equal(m.tokenIDs(), []uint{3, 5, 9}) || !m.has(5) || m.has(4) {
		t.Fatalf("tokenIDs 应升序: %v", m.tokenIDs())
	}
	if !m.setToken(5, false) || m.setToken(5, false) || m.setToken(77, false) {
		t.Fatalf("重复收回、收回没授权过的都不算变化")
	}
	if !slices.Equal(m.tokenIDs(), []uint{3, 9}) {
		t.Fatalf("tokenIDs = %v", m.tokenIDs())
	}
}
