package terminal

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 升级进程的进度汇报（Hub 侧，#338 / M5 切片 A）：POST /i/:ticket/report。
//   - 凭据只有升级窗口的票据；发现窗口的票据、错票据、关闭的窗口、总闸关闭、对不上的作业、不合规的请求体，
//     全部回同一个 404，无法借响应差异探测任何状态；
//   - 过程性步骤只更新进展（并让请求不会被标成「停滞」）；终态步骤（已还原 / 失败 / 放弃）把请求立刻收成失败；
//   - 序号单调：重放与乱序无害（回成功但不改变任何东西）；
//   - 成功没有对应的步骤：只认新版本自己的握手；
//   - 审计逐步记录（管理员发起的升级），票据不在其中。

func (f *webUpgradeFixture) postReport(ticket string, body any) apiResult {
	f.env.t.Helper()
	return f.env.call("POST", "/i/"+ticket+"/report", body) // 不带任何登录凭据：升级进程就是这样来的
}

func upgradeReportBody(id, step, detail string, seq int64) map[string]any {
	return map[string]any{"id": id, "step": step, "detail": detail, "seq": seq}
}

// requestAndTicket 发起一次升级，返回请求编号与升级窗口票据。
func (f *webUpgradeFixture) requestAndTicket(t *testing.T) (id, ticket string) {
	t.Helper()
	id = f.request(t)
	return id, f.frames()[0].Ticket
}

func (f *webUpgradeFixture) wantReportOK(ticket string, body any) {
	f.env.t.Helper()
	if res := f.postReport(ticket, body); res.Status != http.StatusNoContent {
		f.env.t.Fatalf("汇报应被接受（204），实际 %d %s", res.Status, res.Raw)
	}
}

func TestUpgradeReportAdvancesTheJobAndIsAudited(t *testing.T) {
	f := newWebUpgradeFixture(t, nil)
	e, a := f.env, f.agent
	id, ticket := f.requestAndTicket(t)

	// 升级进程的汇报比 Agent 的 handoff 帧先到也无妨：升级进程在跑，就说明交接早已完成。
	f.wantReportOK(ticket, upgradeReportBody(id, "prepared", "", 1))
	f.waitState("handoff")
	if j := f.job(); j["step"] != "prepared" {
		t.Fatalf("应记下最近一步: %v", j)
	}
	f.wantReportOK(ticket, upgradeReportBody(id, "backed_up", "", 2))
	f.wantReportOK(ticket, upgradeReportBody(id, "swapped", "", 3))
	f.wantReportOK(ticket, upgradeReportBody(id, "restarted", "已让服务管理器重启服务", 4))
	j := f.job()
	if j["step"] != "restarted" || j["step_detail"] != "已让服务管理器重启服务" || j["state"] != "handoff" {
		t.Fatalf("过程性步骤只更新进展，请求仍在进行: %v", j)
	}
	if !f.windowOpen() {
		t.Fatal("过程性步骤不应关闭升级窗口")
	}

	// 重放与乱序：回成功（对汇报方是幂等的），但什么都不改。
	f.wantReportOK(ticket, upgradeReportBody(id, "restarted", "重放", 4))
	f.wantReportOK(ticket, upgradeReportBody(id, "prepared", "乱序", 1))
	f.wantReportOK(ticket, upgradeReportBody(id, "rolled_back", "序号过旧的终态也不能生效", 2))
	j = f.job()
	if j["step"] != "restarted" || j["step_detail"] != "已让服务管理器重启服务" || j["state"] != "handoff" {
		t.Fatalf("序号不更大的汇报不应改变任何东西: %v", j)
	}

	// 成功仍只认新版本的握手；之后升级窗口随握手关闭，票据失效，迟到的汇报是 404。
	up := f.meta
	up.Ver = "v1.7.0"
	e.connectEnabled(a.priv, up)
	f.waitState("done")
	eventually(t, 2*time.Second, "升级窗口自动关闭", func() bool { return !f.windowOpen() })
	if res := f.postReport(ticket, upgradeReportBody(id, "restarted", "", 5)); res.Status != http.StatusNotFound {
		t.Fatalf("成功之后窗口已关闭，迟到的汇报应为 404: %d", res.Status)
	}

	// 审计：每个被接受的步骤一条（重放与乱序的不记），票据不在其中。
	eventually(t, 3*time.Second, "审计写入", func() bool { return auditHas(t, e, EvWebUpgrade, "step id="+id+" step=restarted seq=4") })
	var steps []string
	for _, l := range e.auditEvents(EvWebUpgrade) {
		if strings.HasPrefix(l.Detail, "step ") {
			steps = append(steps, l.Detail)
			if strings.Contains(l.Detail, ticket) {
				t.Fatalf("审计里不应出现票据: %+v", l)
			}
			if l.MachineCode != a.code || l.Actor != ActorSystem {
				t.Fatalf("步骤审计应记在这台主机名下、由系统记录: %+v", l)
			}
		}
	}
	if len(steps) != 4 {
		t.Fatalf("应有 4 条步骤审计（prepared / backed_up / swapped / restarted），实际 %d: %v", len(steps), steps)
	}
}

func TestUpgradeReportRolledBackFinishesTheJobWithoutWaitingForTheOldAgent(t *testing.T) {
	f := newWebUpgradeFixture(t, nil)
	e, a := f.env, f.agent
	id, ticket := f.requestAndTicket(t)

	f.wantReportOK(ticket, upgradeReportBody(id, "restarted", "", 1))
	f.wantReportOK(ticket, upgradeReportBody(id, "rolling_back", "新版本 v1.7.0 没有在 90 秒内连上服务端", 2))
	if j := f.job(); j["state"] != "handoff" || j["step"] != "rolling_back" {
		t.Fatalf("开始还原只是过程性步骤，请求还没有结束: %v", j)
	}
	f.wantReportOK(ticket, upgradeReportBody(id, "rolled_back", "新版本没有连上，已还原为旧版本 v1.6.0", 3))

	// 请求立刻收成失败，说明是已还原；不必等旧版本重新连上或等超时。
	j := f.job()
	if j["state"] != "failed" || j["rolled_back"] != true || j["code"] != "rolled_back" || j["detail"] != "新版本没有连上，已还原为旧版本 v1.6.0" {
		t.Fatalf("已还原应立刻收成失败: %v", j)
	}
	if f.windowOpen() {
		t.Fatal("请求结束后升级窗口应关闭")
	}
	eventually(t, 3*time.Second, "失败审计写入", func() bool { return auditHas(t, e, EvWebUpgrade, "failed id="+id+" code=rolled_back rolled_back=true") })

	// 之后的汇报是 404（窗口已关）；旧版本 Agent 重新上线也不会改变这个结果。
	if res := f.postReport(ticket, upgradeReportBody(id, "restarted", "", 4)); res.Status != http.StatusNotFound {
		t.Fatalf("结束之后的汇报应为 404: %d", res.Status)
	}
	e.connectEnabled(a.priv, f.meta)
	time.Sleep(100 * time.Millisecond)
	if j := f.job(); j["state"] != "failed" || j["rolled_back"] != true {
		t.Fatalf("旧版本重新上线不应改变已结束的请求: %v", j)
	}
	if n := len(e.auditEvents(EvWebUpgrade)); n < 1 {
		t.Fatal("应有审计")
	}
}

func TestUpgradeReportFailureAndInterruptionAreApplyFailures(t *testing.T) {
	for _, tc := range []struct{ step, detail string }{
		{"failed", "已还原旧版本，但它也没有连上服务端，需要人工检查"},
		{"interrupted", "无法保存旧版本，升级已放弃"},
	} {
		t.Run(tc.step, func(t *testing.T) {
			f := newWebUpgradeFixture(t, nil)
			id, ticket := f.requestAndTicket(t)
			f.wantReportOK(ticket, upgradeReportBody(id, "prepared", "", 1))
			f.wantReportOK(ticket, upgradeReportBody(id, tc.step, tc.detail, 2))
			j := f.job()
			if j["state"] != "failed" || j["code"] != "apply" || j["detail"] != tc.detail || j["rolled_back"] == true {
				t.Fatalf("%s 应收成 apply 失败（没有还原）: %v", tc.step, j)
			}
			if f.windowOpen() {
				t.Fatal("请求结束后升级窗口应关闭")
			}
		})
	}
}

func TestUpgradeReportKeepsTheJobFromGoingStalled(t *testing.T) {
	f := newWebUpgradeFixture(t, nil)
	e := f.env
	id, ticket := f.requestAndTicket(t)
	f.report(id, termproto.UpgradeStageHandoff, "", "")
	f.waitState("handoff")

	e.clock.Advance(4 * time.Minute)
	f.wantReportOK(ticket, upgradeReportBody(id, "swapped", "", 1))
	e.clock.Advance(4 * time.Minute) // 距开始 8 分钟，但距最近一次汇报只有 4 分钟
	if j := f.job(); j["stalled"] == true {
		t.Fatalf("升级进程一直在汇报，请求不该被标成停滞: %v", j)
	}
	e.clock.Advance(2 * time.Minute) // 距最近一次汇报 6 分钟：没有新进展了
	if j := f.job(); j["stalled"] != true {
		t.Fatalf("超过停滞阈值没有任何进展，应标成停滞: %v", j)
	}
}

// 所有拒绝都是同一个 404，响应体也一样：无法借差异探测票据是否存在、窗口是否开着、作业是什么状态。
func TestUpgradeReportEveryRefusalLooksTheSame(t *testing.T) {
	f := newWebUpgradeFixture(t, nil)
	e := f.env
	id, ticket := f.requestAndTicket(t)
	discTicket := e.openWindow() // 发现窗口的票据（管理员为接入新主机开的）：下载可用，汇报不可用

	post := func(ticket string, body []byte, contentType string) (int, string) {
		req, err := http.NewRequest("POST", e.srv.URL+"/i/"+ticket+"/report", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	ok := `{"id":"` + id + `","step":"swapped","seq":1}`
	cases := map[string]struct {
		ticket string
		body   string
	}{
		"错误的票据":      {strings.Repeat("f", 32), ok},
		"发现窗口的票据":    {discTicket, ok},
		"票据格式不对":     {"short", ok},
		"升级标识对不上":    {ticket, `{"id":"` + strings.Repeat("e", 32) + `","step":"swapped","seq":1}`},
		"升级标识缺失":     {ticket, `{"step":"swapped","seq":1}`},
		"步骤不认识":      {ticket, `{"id":"` + id + `","step":"teleported","seq":1}`},
		"成功不是汇报步骤":   {ticket, `{"id":"` + id + `","step":"confirmed","seq":1}`},
		"序号为零":       {ticket, `{"id":"` + id + `","step":"swapped","seq":0}`},
		"序号为负":       {ticket, `{"id":"` + id + `","step":"swapped","seq":-1}`},
		"不是 JSON":    {ticket, `garbage`},
		"空请求体":       {ticket, ``},
		"JSON 但类型不对": {ticket, `{"id":5,"step":[],"seq":"x"}`},
		"请求体超过上限":    {ticket, `{"id":"` + id + `","step":"swapped","seq":1,"detail":"` + strings.Repeat("x", termproto.MaxUpgradeReportBytes) + `"}`},
	}
	var wantBody string
	for name, c := range cases {
		st, body := post(c.ticket, []byte(c.body), "application/json")
		if st != http.StatusNotFound {
			t.Errorf("%s：应为 404，实际 %d %q", name, st, body)
		}
		if wantBody == "" {
			wantBody = body
		} else if body != wantBody {
			t.Errorf("%s：响应体与其他拒绝不一致 %q / %q", name, body, wantBody)
		}
	}
	// 被拒绝的请求不能改变作业。
	if j := f.job(); j["step"] != nil && j["step"] != "" {
		t.Fatalf("被拒绝的汇报不应留下任何进展: %v", j)
	}
	// 同样的内容经正确的票据与合规的请求体就能被接受：上面的 404 确实是因为各自的缺陷。
	if st, _ := post(ticket, []byte(ok), ""); st != http.StatusNoContent {
		t.Fatalf("对照组应被接受（Content-Type 不重要）: %d", st)
	}
}

func TestUpgradeReportIsRefusedWhenTheGateIsClosed(t *testing.T) {
	dir, _, _ := newDistDir(t)
	e := newTestEnv(t, withAgentDist(dir), withMode(ModeOff))
	now := e.hub.now()
	const code = "gate-closed-host"
	id := strings.Repeat("a", 32)
	win := e.hub.upgrades.open(code, "v1.6.0", now, DefaultUpgradeWindow)
	e.hub.webUpgrades.claim(&upgradeJob{id: id, code: code, from: "v1.6.0", to: "v1.7.0", state: UpgradeJobHandoff, started: now, updated: now}, now)

	res := e.call("POST", "/i/"+win.Ticket+"/report", upgradeReportBody(id, "swapped", "", 1))
	if res.Status != http.StatusNotFound {
		t.Fatalf("总闸关闭时应为 404，实际 %d", res.Status)
	}
	if v := e.hub.webUpgrades.view(code, now); v == nil || v.Step != "" {
		t.Fatalf("总闸关闭时不应记下任何进展: %+v", v)
	}
}

func TestUpgradeReportSharesTheDownloadRateLimit(t *testing.T) {
	f := newWebUpgradeFixture(t, nil)
	id, ticket := f.requestAndTicket(t)

	var accepted, limited int
	for i := 1; i <= installRatePerMinute+10; i++ {
		res := f.postReport(ticket, upgradeReportBody(id, "swapped", "", int64(i)))
		switch res.Status {
		case http.StatusNoContent:
			accepted++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("第 %d 次：意外的状态 %d", i, res.Status)
		}
	}
	// 限速按来源地址计、与 /i/ 的下载共用，每分钟 installRatePerMinute 次（假 Agent 不下载，所以这里的额度是满的）。
	if accepted != installRatePerMinute || limited != 10 {
		t.Fatalf("应每分钟最多 %d 次，其余 429: accepted=%d limited=%d", installRatePerMinute, accepted, limited)
	}
}

// 静默自动升级只记开始与结果，不逐步记审计（避免审计被步骤淹没）；但进展与终态照常生效。
func TestUpgradeReportOfAnAutoUpgradeIsNotAuditedStepByStep(t *testing.T) {
	f := newWebUpgradeFixture(t, nil)
	e, a := f.env, f.agent
	now := e.hub.now()
	win := e.hub.upgrades.open(a.code, "v1.6.0", now, DefaultUpgradeWindow)
	id := strings.Repeat("b", 32)
	e.hub.webUpgrades.claim(&upgradeJob{id: id, code: a.code, from: "v1.6.0", to: "v1.7.0", state: UpgradeJobHandoff, origin: UpgradeOriginAuto, started: now, updated: now}, now)

	f.wantReportOK(win.Ticket, upgradeReportBody(id, "swapped", "", 1))
	f.wantReportOK(win.Ticket, upgradeReportBody(id, "rolled_back", "新版本没有连上，已还原", 2))
	time.Sleep(150 * time.Millisecond) // 给「万一记了审计」留出写入的时间
	for _, l := range e.auditEvents(EvWebUpgrade) {
		if strings.HasPrefix(l.Detail, "step ") {
			t.Fatalf("自动升级不应逐步记审计: %+v", l)
		}
	}
	// 终态仍按自动升级的口径记（已还原单独成一类）。
	eventually(t, 3*time.Second, "自动升级的还原审计", func() bool {
		return len(e.auditEvents(EvAutoUpgradeRollback)) == 1
	})
	if j := e.hub.webUpgrades.view(a.code, e.hub.now()); j == nil || j.State != UpgradeJobFailed || !j.RolledBack || j.Step != "rolled_back" {
		t.Fatalf("终态应生效: %+v", j)
	}
}

// ---------- upgradeJobs.report 的状态机 ----------

func TestUpgradeJobsReportStateMachine(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	const code = "box"
	id := strings.Repeat("c", 32)
	newJobs := func(state string) *upgradeJobs {
		u := &upgradeJobs{}
		u.claim(&upgradeJob{id: id, code: code, from: "v1", to: "v2", state: state, started: now, updated: now}, now)
		return u
	}
	rep := func(step string, seq int64) termproto.UpgradeReport {
		return termproto.UpgradeReport{ID: id, Step: step, Seq: seq}
	}

	t.Run("作业不存在、编号对不上、已结束都被拒绝", func(t *testing.T) {
		u := newJobs(UpgradeJobHandoff)
		if _, out := u.report("other", rep("swapped", 1), now); out != reportRejected {
			t.Fatal("没有这台主机的作业应被拒绝")
		}
		if _, out := u.report(code, termproto.UpgradeReport{ID: strings.Repeat("d", 32), Step: "swapped", Seq: 1}, now); out != reportRejected {
			t.Fatal("编号对不上应被拒绝")
		}
		for _, terminal := range []string{UpgradeJobDone, UpgradeJobFailed} {
			u = newJobs(terminal)
			if _, out := u.report(code, rep("swapped", 1), now); out != reportRejected {
				t.Fatalf("%s 的作业不再接收汇报", terminal)
			}
		}
	})

	t.Run("序号必须严格递增", func(t *testing.T) {
		u := newJobs(UpgradeJobHandoff)
		if _, out := u.report(code, rep("swapped", 5), now); out != reportApplied {
			t.Fatal("第一条应生效")
		}
		for _, seq := range []int64{5, 4, 1} {
			if j, out := u.report(code, rep("restarted", seq), now); out != reportStale || j.step != "swapped" {
				t.Fatalf("序号 %d 不大于已记录的 5，应判为重放: out=%v step=%s", seq, out, j.step)
			}
		}
		if j, out := u.report(code, rep("restarted", 6), now); out != reportApplied || j.step != "restarted" || j.stepSeq != 6 {
			t.Fatalf("更大的序号应生效: %+v", j)
		}
	})

	t.Run("过程性步骤把停在交接之前的请求升到已交接，不会倒退", func(t *testing.T) {
		for state, want := range map[string]string{
			UpgradeJobRequested: UpgradeJobHandoff, UpgradeJobDownloading: UpgradeJobHandoff, UpgradeJobHandoff: UpgradeJobHandoff,
		} {
			u := newJobs(state)
			j, out := u.report(code, rep("prepared", 1), now)
			if out != reportApplied || j.state != want {
				t.Fatalf("%s → %s，实际 %s", state, want, j.state)
			}
		}
	})

	t.Run("终态步骤把请求收成失败，失败码沿用握手判定的写法", func(t *testing.T) {
		for step, want := range map[string]struct {
			code       string
			rolledBack bool
		}{
			"rolled_back": {termproto.UpgradeOutcomeRolledBack, true},
			"failed":      {termproto.UpgradeCodeApply, false},
			"interrupted": {termproto.UpgradeCodeApply, false},
		} {
			u := newJobs(UpgradeJobHandoff)
			j, out := u.report(code, termproto.UpgradeReport{ID: id, Step: step, Detail: "原因", Seq: 1}, now.Add(time.Second))
			if out != reportApplied || j.state != UpgradeJobFailed || j.failCode != want.code || j.rolledBack != want.rolledBack || j.detail != "原因" {
				t.Fatalf("%s: %+v", step, j)
			}
			if !j.updated.Equal(now.Add(time.Second)) {
				t.Fatalf("应刷新 updated: %v", j.updated)
			}
			// 结束之后不再接收。
			if _, out := u.report(code, rep("swapped", 2), now); out != reportRejected {
				t.Fatalf("%s 之后应拒绝后续汇报", step)
			}
		}
	})

	t.Run("过程性步骤刷新 updated，终态与成功判定互不干扰", func(t *testing.T) {
		u := newJobs(UpgradeJobHandoff)
		later := now.Add(4 * time.Minute)
		if j, out := u.report(code, rep("swapped", 1), later); out != reportApplied || !j.updated.Equal(later) {
			t.Fatalf("应刷新 updated: %+v", j)
		}
		// 新版本握手（成功）照常判定为完成。
		j, settled := u.settleOnline(code, termproto.Meta{Ver: "v2"}, later)
		if !settled || j.state != UpgradeJobDone {
			t.Fatalf("成功只认握手: %+v %v", j, settled)
		}
	})
}
