package terminal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 临时主机的授权只放在 Hub 内存里（#352）。凡是要判断「这把令牌能不能用这台主机」的地方，都得用
// 「有效凭据」与「合成的主机记录」，而不是只看数据库：漏改任何一处，授权就会在那一处悄悄失效，或者被绕过。
// 这个文件逐条覆盖「读输出」「令牌被修改」「主机重连对账」三条容易漏掉的路径。

// completeWithOutput 让假主机立即成功结束每个运行，并保存完整输出，使「读输出」可以被应答。
func (f *tempExecFixture) completeWithOutput(stdout string) {
	f.sim.onRun = func(s *hostSim, m termproto.Run) {
		s.started(m.ID)
		s.setOutput(m.ID, "stdout", []byte(stdout))
		s.setOutput(m.ID, "stderr", nil)
		s.end(m.ID, termproto.RunExited, intp(0), stdout, "")
	}
}

func (f *tempExecFixture) readOutput(c *model.MCPCredential, runID string) (*termexec.OutputPage, error) {
	out, err := f.svc.Run(context.Background(), f.caller(c), termexec.RunRequest{Action: "output", RunID: runID})
	if err != nil {
		return nil, err
	}
	return out.(*termexec.OutputPage), nil
}

// cancelsFor 统计假主机收到的、针对某个运行的取消；返回最后一条的原因。
func (f *tempExecFixture) cancelsFor(runID string) (n int, reason string) {
	f.sim.mu.Lock()
	defer f.sim.mu.Unlock()
	for _, c := range f.sim.cancels {
		if c.ID == runID {
			n++
			reason = c.Reason
		}
	}
	return n, reason
}

// startHungRun 授权令牌、打开主机，提交一个一直「在跑」的命令，并等到 Hub 确认它已经开始。
func (f *tempExecFixture) startHungRun(t *testing.T, tok *model.MCPCredential) string {
	t.Helper()
	f.hangRuns()
	f.mustPutToken(t, tok.ID, true)
	f.setModel(t, map[string]any{"allow_model": true})
	res, err := f.exec(tok, waitSet(0), "sleep 300")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "主机确认运行已开始", func() bool {
		lr := f.svc.liveRun(res.RunID)
		return lr != nil && lr.snapshot().StartedAt != nil
	})
	return res.RunID
}

func cancelByOf(lr *liveRun) string {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	return lr.cancelBy
}

// addTempHost 再启用一台临时主机（同样走真实的发现 → 启用流程），接上假守护进程。
func (f *tempExecFixture) addTempHost(t *testing.T, name string) (code string, sim *hostSim) {
	t.Helper()
	meta := testMeta(name)
	meta.Kind = termproto.KindTemporary
	a := f.env.enrollAgent(meta, name)
	sim = attachSim(a)
	sim.reportHolder(false, true)
	eventually(t, 2*time.Second, "Hub 识别第二台临时主机的 exec 能力", func() bool {
		ag := f.env.hub.onlineAgent(a.code)
		if ag == nil {
			return false
		}
		ok, _, _ := ag.execSupport()
		return ok
	})
	return a.code, sim
}

// 收回令牌对一台临时主机的授权，只取消它在这台主机上的运行；同一把令牌在别的主机上的运行不受影响。
func TestTempHostRevokeCancelsOnlyThatHostsRuns(t *testing.T) {
	f := newTempExecFixture(t)
	tok := f.env.mkModelToken("模型甲", nil)
	runA := f.startHungRun(t, tok)

	codeB, simB := f.addTempHost(t, "temp-box-2")
	simB.onRun = func(s *hostSim, m termproto.Run) { s.started(m.ID) }
	base := "/api/v1/terminal/hosts/" + codeB
	if r := f.env.call("PUT", base+"/model-tokens", map[string]any{"credential_id": tok.ID, "granted": true}, f.adm...); r.Status != 200 {
		t.Fatalf("授权第二台主机失败: %d %s", r.Status, r.Raw)
	}
	if r := f.env.call("POST", base+"/model", map[string]any{"allow_model": true}, f.adm...); r.Status != 200 {
		t.Fatalf("打开第二台主机失败: %d %s", r.Status, r.Raw)
	}
	out, err := f.svc.Exec(context.Background(), f.caller(tok), withTarget(waitSet(0), codeB, "sleep 300"))
	if err != nil {
		t.Fatal(err)
	}
	runB := out.(*termexec.RunResult).RunID
	eventually(t, 2*time.Second, "第二台主机确认运行已开始", func() bool {
		lr := f.svc.liveRun(runB)
		return lr != nil && lr.snapshot().StartedAt != nil
	})

	f.mustPutToken(t, tok.ID, false) // 只收回第一台主机
	lrA, lrB := f.svc.liveRun(runA), f.svc.liveRun(runB)
	if lrA == nil || lrB == nil {
		t.Fatalf("运行不应已经结束: A=%v B=%v", lrA != nil, lrB != nil)
	}
	if by := cancelByOf(lrA); by != cancelTokenChanged {
		t.Fatalf("第一台主机上的运行应被取消，实际 cancelBy=%q", by)
	}
	if by := cancelByOf(lrB); by != "" {
		t.Fatalf("第二台主机上的运行不应受影响，实际 cancelBy=%q", by)
	}
}

func auditCountOf(t *testing.T, e *testEnv, event string) int {
	t.Helper()
	logs, err := e.store.ListTerminalAudit(context.Background(), 500, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range logs {
		if l.Event == event {
			n++
		}
	}
	return n
}

// 重复设成当前值不算一次变化：不写审计、不重复取消（与持久主机一致，审计写入是同步的，可以直接数）。
func TestTempHostRepeatedSettingIsNotAChange(t *testing.T) {
	f := newTempExecFixture(t)
	f.setModel(t, map[string]any{"allow_model": true})
	if n := auditCountOf(t, f.env, EvHostModel); n != 1 {
		t.Fatalf("第一次打开应写 1 条审计，实际 %d", n)
	}
	f.setModel(t, map[string]any{"allow_model": true})
	f.setModel(t, map[string]any{"allow_model": true})
	if n := auditCountOf(t, f.env, EvHostModel); n != 1 {
		t.Fatalf("重复设成当前值不应再写审计，实际 %d 条", n)
	}
	f.setModel(t, map[string]any{"allow_model": false})
	f.setModel(t, map[string]any{"allow_model": false})
	if n := auditCountOf(t, f.env, EvHostModel); n != 2 {
		t.Fatalf("真正的变化各写 1 条（共 2 条），实际 %d", n)
	}
}

// 直接通过服务的设置接口暂停（而不是经「暂停开关」）也要取消这台主机上进行中的运行：与持久主机的语义一致。
func TestTempHostModelSettingsPauseCancelsRuns(t *testing.T) {
	f := newTempExecFixture(t)
	tok := f.env.mkModelToken("模型甲", nil)
	runID := f.startHungRun(t, tok)

	yes := true
	if _, err := f.svc.ModelSettings(context.Background(), f.a.code, store.HostModelUpdate{ModelPaused: &yes}, testUser, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	lr := f.svc.liveRun(runID)
	if lr == nil {
		t.Fatalf("运行不应已经结束")
	}
	if by := cancelByOf(lr); by != cancelPause {
		t.Fatalf("暂停应取消进行中的运行，实际 cancelBy=%q", by)
	}
	eventually(t, 2*time.Second, "取消送达主机", func() bool { n, reason := f.cancelsFor(runID); return n >= 1 && reason == cancelPause })
}

// 写着「全部主机」的令牌不需要逐台授权，本来就覆盖临时主机——但只覆盖「还活着」的：
// 主机到期之后它必须从这类令牌看到的列表里消失，不能留下一条指向已不存在的主机的陈旧条目。
func TestTempHostWildcardTokenSeesTempHostOnlyWhileAlive(t *testing.T) {
	f := newTempExecFixture(t, withFakeClock())
	f.completeWith("hi\n")
	all := f.env.mkModelToken("通配", func(c *model.MCPCredential) { c.TerminalHosts = model.StringList{"*"} })

	tg := f.targets(t, all)
	if len(tg) != 1 || tg[0].MachineCode != f.a.code || tg[0].Usable || tg[0].Blocked != termexec.CodeHostOff {
		t.Fatalf("通配令牌无需授权就能看到临时主机，但主机的模型访问还没打开: %+v", tg)
	}
	f.setModel(t, map[string]any{"allow_model": true})
	if tg = f.targets(t, all); len(tg) != 1 || !tg[0].Usable {
		t.Fatalf("打开后通配令牌应可用: %+v", tg)
	}

	f.env.clock.Advance(TempHostMaxAge + time.Minute)
	if tg = f.targets(t, all); len(tg) != 0 {
		t.Fatalf("到期的临时主机不应再出现在通配令牌的列表里: %+v", tg)
	}
}

// 读输出时重新检查授权：已经结束的运行，授权被收回、或主机的模型访问被关掉之后都读不到。
func TestTempHostOutputReadFollowsGrantAndSwitch(t *testing.T) {
	f := newTempExecFixture(t)
	f.completeWithOutput("out-1\n")
	tok := f.env.mkModelToken("模型甲", nil)
	f.mustPutToken(t, tok.ID, true)
	f.setModel(t, map[string]any{"allow_model": true})
	res, err := f.exec(tok, waitSet(5), "echo out-1")
	if err != nil {
		t.Fatal(err)
	}

	page, err := f.readOutput(tok, res.RunID)
	if err != nil || page.Text != "out-1\n" {
		t.Fatalf("被授权时应能读到输出: %+v %v", page, err)
	}

	f.mustPutToken(t, tok.ID, false)
	_, err = f.readOutput(tok, res.RunID)
	wantCode(t, err, termexec.CodeNotAllowed)

	f.mustPutToken(t, tok.ID, true)
	if page, err = f.readOutput(tok, res.RunID); err != nil || page.Text != "out-1\n" {
		t.Fatalf("重新授权后应又能读到: %+v %v", page, err)
	}
	f.setModel(t, map[string]any{"allow_model": false})
	_, err = f.readOutput(tok, res.RunID)
	wantCode(t, err, termexec.CodeHostOff)
}

// 令牌被修改后，进行中的运行按「新状态下还允许不允许」决定去留；
// 授予过这把令牌的临时主机也算它名单里的主机，所以无关紧要的修改不能把运行误杀。
func TestTempHostRunsFollowCredentialChanges(t *testing.T) {
	cases := []struct {
		name      string
		reason    string
		change    func(t *testing.T, f *tempExecFixture, tok *model.MCPCredential)
		cancelled bool
	}{
		{"改备注：授权不受影响", "updated", func(t *testing.T, f *tempExecFixture, tok *model.MCPCredential) {
			if _, err := f.env.store.UpdateCredential(context.Background(), tok.ID, map[string]any{"note": "改个备注"}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"令牌被停用", "updated", func(t *testing.T, f *tempExecFixture, tok *model.MCPCredential) {
			if _, err := f.env.store.UpdateCredential(context.Background(), tok.ID, map[string]any{"is_active": false}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"令牌被删除", "deleted", nil, true},
		{"令牌被重新生成", "regenerated", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTempExecFixture(t)
			tok := f.env.mkModelToken("模型甲", nil)
			runID := f.startHungRun(t, tok)
			if tc.change != nil {
				tc.change(t, f, tok)
			}
			f.svc.MCPCredentialChanged(context.Background(), tok.ID, tc.reason)

			lr := f.svc.liveRun(runID)
			if lr == nil {
				t.Fatalf("运行不应已经结束")
			}
			by := cancelByOf(lr)
			switch {
			case tc.cancelled && by != cancelTokenChanged:
				t.Fatalf("应因令牌变化取消，实际 cancelBy=%q", by)
			case !tc.cancelled && by != "":
				t.Fatalf("授权没变，运行不应被取消，实际 cancelBy=%q", by)
			}
			if tc.cancelled {
				eventually(t, 2*time.Second, "取消送达主机", func() bool { n, _ := f.cancelsFor(runID); return n >= 1 })
			}
		})
	}
}

// 主机重连后上报「仍在运行」的清单，Hub 对账时按「现在的主机记录」补做断线期间可能错过的取消。
// 临时主机的记录来自内存：授权还在、开关还开着 → 不能误取消；内存里的开关已经关掉（没有经过服务、
// 所以没有留下取消标记）→ 要补上取消。
func TestTempHostReconnectReconcileUsesInMemorySettings(t *testing.T) {
	f := newTempExecFixture(t)
	tok := f.env.mkModelToken("模型甲", nil)
	runID := f.startHungRun(t, tok)
	stranger := strings.Repeat("ab", 16)
	manifest := func(ids ...string) {
		brief := make([]termproto.RunBrief, 0, len(ids))
		for _, id := range ids {
			brief = append(brief, termproto.RunBrief{ID: id, Started: 1})
		}
		f.sim.a.send(termproto.Runs{T: termproto.TRuns, Running: brief})
	}
	// 同一条连接上的消息按顺序处理：哨兵（一个 Hub 不认识的运行）的取消到了，之前那份清单一定已经处理完。
	waitSentinel := func(id string) {
		eventually(t, 2*time.Second, "哨兵运行被要求取消", func() bool { n, _ := f.cancelsFor(id); return n >= 1 })
	}

	manifest(runID)
	manifest(stranger)
	waitSentinel(stranger)
	if n, _ := f.cancelsFor(runID); n != 0 {
		t.Fatalf("授权还在、开关还开着，对账不应取消这次运行（收到 %d 次取消）", n)
	}

	// 直接改内存里的开关，绕开服务（模拟「断线期间设置变了、取消标记没有留下」）。
	th, ok := f.env.hub.temps.get(f.a.code, f.env.hub.now())
	if !ok {
		t.Fatalf("临时主机应还在")
	}
	off := false
	th.Model.apply(store.HostModelUpdate{AllowModel: &off})
	manifest(runID)
	eventually(t, 2*time.Second, "对账补上取消", func() bool { n, _ := f.cancelsFor(runID); return n >= 1 })
	if _, reason := f.cancelsFor(runID); reason != cancelRevoked {
		t.Fatalf("取消原因应为 %q，实际 %q", cancelRevoked, reason)
	}
}
