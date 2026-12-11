//go:build e2e && linux

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/terminal"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 真实 systemd 系统服务下的 Web 一键升级（方案见 .cursor/planning/2026-10-08-agent-web-upgrade-plan.md）。
//
// 与「升级窗口」那条演练不同，这里的升级由 Hub 下发请求、Agent 自己下载并交接给升级进程，
// 而交接靠的是 systemd-run 起一个脱离 Agent cgroup 的瞬态单元——只有真实的 systemd 才能验证它。
// 因此这个用例需要：RM_E2E_SYSTEMD=1、免密 sudo、以 systemd 为 PID 1 的 Linux；会在本机装卸两个系统服务与
// /usr/local/bin/relaymesh-agent。请只在一次性的容器里跑（scripts/e2e-systemd/run.sh 会准备好）。
//
// 要验证的承诺：
//  1. 主机所有者没有允许时，请求被拒绝；允许后，Agent 在几秒内向 Hub 声明能力；
//  2. 有活动会话时，没有确认的请求被拒绝（并带回会话摘要）；确认后升级完成，程序、版本、请求状态与主机上的结果记录都对；
//  3. 升级只重启 Agent：会话守护进程的进程号不变，里面的 Shell 原样存活（升级不打断正在运行的命令）；
//  4. 已经是服务端自带的版本时不再升级；
//  5. 新版本通过了自检却起不来：升级进程在超时后自动还原旧版本，请求以「已还原」收场，会话同样不受影响；
//  6. 升级进程在「程序已替换、还没确认」时被杀（断电、被 OOM 杀、被误杀的缩影）：升级事务日志留在半路，
//     接上线的新版本发现负责的进程没了，把事务确认下来并补上成功记录——不会留下谁也不管的半截升级。
//     （这一步需要第三个版本的程序：RM_E2E_AGENT_NEWER，scripts/e2e-systemd/run.sh 会准备好。）
//  7. 升级前预演（#336）：成功的升级之前，Agent 让新程序对真实的 Hub 做一次探测握手，日志里留着「探测握手，通过」；
//     预演没通过（新程序能跑、报对了版本，对服务端的探测握手却连不上）时不交接——已安装的程序、Agent 与守护进程的进程号都不变，
//     没有新的升级事务、没有暂存的程序，请求以 failed（verify，原因写明「升级前预演没有通过」）收场，会话原样存活。
//     坏版本的演练因此多了一个前提：它得能通过预演（只有「通过预演、装上之后才起不来」，才轮得到自动还原）。
//  8. 升级进度汇报（#338）：交接之后升级进程用升级票据把每一步汇报给 Hub——成功的升级在审计里留下 prepared、backed_up、swapped
//     （成功本身不汇报，Hub 只认新版本的握手），升级进程收尾后作业单与队列都不留在磁盘上；坏版本的升级一路汇报到 rolling_back，
//     不会出现 failed / interrupted。

// stageDist 往分发目录里放一个 Agent 程序，并写好 VERSION。先写临时文件再改名，Hub 永远不会读到半截文件。
func stageDist(t *testing.T, dist, asset, version string, content []byte) {
	t.Helper()
	tmp := filepath.Join(dist, ".stage-"+randHex(3))
	if err := os.WriteFile(tmp, content, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dist, asset)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "VERSION"), []byte(version+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// waitHostFor 与 waitHost 一样，但超时由调用方决定（等自动还原要一两分钟）。
func waitHostFor(t *testing.T, h *hub, code string, timeout time.Duration, what string, cond func(terminal.HostView) bool) terminal.HostView {
	t.Helper()
	var got terminal.HostView
	waitUntil(t, timeout, what, func() bool {
		v, ok := h.api.host(code)
		if ok && cond(v) {
			got = v
			return true
		}
		return false
	})
	return got
}

func installedVersion(t *testing.T, bin string) string {
	t.Helper()
	out, err := exec.Command(bin, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("%s version 失败: %v\n%s", bin, err, out)
	}
	return strings.TrimSpace(string(out))
}

// selfcheckReport 拼出 selfcheck 的结果行 JSON（RM-SELFCHECK 之后的部分）：probe 是探测结果，extra 是追加的字段（以逗号开头）。
func selfcheckReport(ver, probe, extra string) string {
	return fmt.Sprintf(`{"v":1,"version":%q,"protocol":%d,"os":"linux","arch":%q,"probe":%q%s}`, ver, termproto.ProtocolVersion, runtime.GOARCH, probe, extra)
}

// fakeAgentScript 返回一个只会回答 version 与 selfcheck 的假「新程序」（shell 脚本）：version 报 ver；selfcheck 打印结果行并以
// selfcheckExit 退出；其余任何子命令——比如被升级进程当成服务启动——都报错退出。
func fakeAgentScript(ver, report string, selfcheckExit int) string {
	return fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = version ]; then echo 'RelayMesh Agent %s'; exit 0; fi\nif [ \"$1\" = selfcheck ]; then echo 'RM-SELFCHECK %s'; exit %d; fi\necho 'boom: cannot start' >&2\nexit 1\n", ver, report, selfcheckExit)
}

// upgradeReportSteps 读审计里某次升级请求收到的汇报步骤，按序号先后排列。管理员发起的升级，Hub 对升级进程汇报的每一步
// 记一条 agent_web_upgrade 审计，详情形如「step id=<请求编号> step=swapped seq=3」。
func upgradeReportSteps(t *testing.T, h *hub, jobID string) []string {
	t.Helper()
	var out struct {
		Logs []struct {
			Event  string `json:"event"`
			Detail string `json:"detail"`
		} `json:"logs"`
	}
	if c := h.api.call("GET", "/audit?limit=500", nil, &out); c != 200 {
		t.Fatalf("读取审计: HTTP %d", c)
	}
	type rec struct {
		seq  int
		step string
	}
	var recs []rec
	prefix := "step id=" + jobID + " step="
	for _, e := range out.Logs {
		if e.Event != terminal.EvWebUpgrade || !strings.HasPrefix(e.Detail, prefix) {
			continue
		}
		f := strings.Fields(strings.TrimPrefix(e.Detail, prefix))
		if len(f) < 2 || !strings.HasPrefix(f[1], "seq=") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(f[1], "seq="))
		if err != nil {
			continue
		}
		recs = append(recs, rec{n, f[0]})
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].seq < recs[j].seq })
	steps := make([]string, 0, len(recs))
	for _, r := range recs {
		steps = append(steps, r.step)
	}
	return steps
}

// hasInOrder 看 steps 里是否按先后顺序（可以夹着别的步骤）出现了 want 里的每一步。
func hasInOrder(steps []string, want ...string) bool {
	i := 0
	for _, s := range steps {
		if i < len(want) && s == want[i] {
			i++
		}
	}
	return i == len(want)
}

// waitReportSteps 等审计里出现按顺序的 want 步骤（汇报是升级进程在后台送出的，比请求的状态变化稍晚一点）。
func waitReportSteps(t *testing.T, h *hub, jobID string, want ...string) []string {
	t.Helper()
	var steps []string
	waitUntil(t, 20*time.Second, fmt.Sprintf("Hub 收到升级进程汇报的步骤 %v", want), func() bool {
		steps = upgradeReportSteps(t, h, jobID)
		return hasInOrder(steps, want...)
	})
	return steps
}

// journalHas 看某个单元的日志里有没有 want。日志里连「已连接并上线」这种一定会有的行都没有（容器里的 journald 没收到）时
// usable 为 false，调用方不应据此下结论。
func journalHas(unit, want string) (found, usable bool) {
	out, err := exec.Command("journalctl", "-u", unit, "--no-pager", "-o", "cat").CombinedOutput()
	if err != nil {
		return false, false
	}
	s := string(out)
	if !strings.Contains(s, "已连接并上线") {
		return false, false
	}
	return strings.Contains(s, want), true
}

func TestRealSystemdWebUpgrade(t *testing.T) {
	if os.Getenv("RM_E2E_SYSTEMD") != "1" {
		t.Skip("设置 RM_E2E_SYSTEMD=1 才会在本机安装 / 卸载真实的 systemd 系统服务（用 scripts/e2e-systemd/run.sh 在一次性容器里跑）")
	}
	hubBin, _ := binaries(t)
	oldBin, newBin := os.Getenv("RM_E2E_AGENT_OLD"), os.Getenv("RM_E2E_AGENT_NEW")
	if oldBin == "" || newBin == "" {
		t.Skip("设置 RM_E2E_AGENT_OLD / RM_E2E_AGENT_NEW 为两个不同版本的 relaymesh-agent 后运行")
	}
	if err := exec.Command("sudo", "-n", "true").Run(); err != nil {
		t.Skip("需要免密 sudo")
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("需要 systemd-run")
	}
	stateOut, _ := exec.Command("systemctl", "is-system-running").Output()
	if state := strings.TrimSpace(string(stateOut)); state != "running" && state != "degraded" {
		t.Skip("systemd 不是 PID 1 或未就绪: " + state)
	}
	const oldVer, newVer, badVer = "v1.6.0", "v1.7.0", "v1.8.0-bad"
	const installed = "/usr/local/bin/relaymesh-agent"
	asset := "relaymesh-agent-linux-" + runtime.GOARCH

	// 服务端自带的分发目录：先放好「新版本」。
	dist := t.TempDir()
	newBytes, err := os.ReadFile(newBin)
	if err != nil {
		t.Fatal(err)
	}
	stageDist(t, dist, asset, newVer, newBytes)
	h := startHub(t, hubBin, "RELAYMESH_AGENT_DIST_DIR="+dist)

	dataDir := "/var/lib/rmh-e2e-" + randHex(3)
	cfgDir := dataDir + "-cfg"
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("journalctl", "-u", "relaymesh-agent.service", "-n", "40", "--no-pager").CombinedOutput()
			t.Logf("---- relaymesh-agent.service 日志 ----\n%s", out)
			upOut, _ := exec.Command("journalctl", "-u", "relaymesh-agent-upgrade-*", "-n", "60", "--no-pager").CombinedOutput()
			t.Logf("---- 瞬态升级单元（升级进程）日志 ----\n%s", upOut)
			if b, err := os.ReadFile(filepath.Join(dataDir, "upgrade", "last.json")); err == nil {
				t.Logf("---- 主机上的升级结果记录 ----\n%s", b)
			}
			if b, err := os.ReadFile(agent.UpgradeTxnPath(dataDir)); err == nil {
				t.Logf("---- 主机上的升级事务日志 ----\n%s", b)
			}
		}
		bin := installed
		if _, err := os.Stat(bin); err != nil {
			bin = oldBin
		}
		_, _ = sudo(t, bin, "uninstall", "--purge", "--yes", "--data-dir", dataDir, "--config-dir", cfgDir)
		_, _ = sudo(t, "rm", "-rf", dataDir, cfgDir)
	})

	// —— 1. 安装旧版本（系统服务，守护进程独立单元），启用主机 ——
	if c := h.api.call("POST", "/discovery", map[string]any{}, nil); c != 200 {
		t.Fatalf("打开发现窗口失败: HTTP %d", c)
	}
	mustSudo(t, oldBin, "install", "--server", h.agentURL(), "--pin", h.pin, "--data-dir", dataDir, "--config-dir", cfgDir)
	for _, u := range []string{"relaymesh-holder.service", "relaymesh-agent.service"} {
		waitUntil(t, 20*time.Second, u+" 处于 active", func() bool { return unitActive(u) })
	}
	var code string
	waitUntil(t, 30*time.Second, "发现待启用主机", func() bool {
		p := h.api.hosts().Pending
		if len(p) == 1 {
			code = p[0].MachineCode
			return true
		}
		return false
	})
	if c := h.api.call("POST", "/hosts/"+code+"/enable", map[string]any{}, nil); c != 200 {
		t.Fatalf("启用主机失败: HTTP %d", c)
	}
	v := waitHost(t, h, code, "旧版本主机上线、守护进程就绪、声明了一键升级能力", func(v terminal.HostView) bool {
		return v.Online && v.Holder != nil && v.Holder.State == "ready" && v.Holder.Persistent && v.WebUpgrade != ""
	})
	if v.AgentVersion != oldVer {
		t.Fatalf("前提：主机应报告旧版本 %s，实际 %q", oldVer, v.AgentVersion)
	}
	if v.WebUpgrade != "off" {
		t.Fatalf("主机所有者还没有允许，Agent 应声明 off，实际 %q", v.WebUpgrade)
	}
	if !v.UpgradeAvailable || v.LatestAgentVersion != newVer {
		t.Fatalf("旧版本主机应被提醒升级: available=%v latest=%q", v.UpgradeAvailable, v.LatestAgentVersion)
	}

	var rejected struct {
		Code     string                       `json:"code"`
		Sessions *terminal.WebUpgradeSessions `json:"sessions"`
	}
	post := func(body any, out any) int { return h.api.call("POST", "/hosts/"+code+"/web-upgrade", body, out) }

	// —— 2. 主机所有者没有允许：请求被拒绝，界面据此提示去主机上开启 ——
	if c := post(nil, &rejected); c != 409 || rejected.Code != "not_allowed" {
		t.Fatalf("没有允许时应被拒绝: HTTP %d code=%q", c, rejected.Code)
	}

	// 主机所有者在本机允许：开关只能在主机上改，Agent 盯着它，几秒内重新握手并向 Hub 声明 on。
	mustSudo(t, installed, "web-upgrade", "on", "--data-dir", dataDir)
	waitHost(t, h, code, "Agent 向 Hub 声明已允许从 Web 升级", func(v terminal.HostView) bool {
		return v.Online && v.WebUpgrade == "on" && v.Holder != nil && v.Holder.State == "ready"
	})

	// 一个正在运行的 Shell 会话，带着只在这个 Shell 里存在的变量。
	sess := h.api.openSession(code, "web-upgrade-e2e")
	marker := "kept-" + randHex(4)
	tc := h.api.attach(h, code, sess.SID, 0)
	tc.send("export RM_MARK=" + marker + "; echo SH:$$:END\r")
	tc.waitFor(fmt.Sprintf("SH:%d:END", sess.PID), 10*time.Second)
	tc.close()
	holderPID := unitMainPID(t, "relaymesh-holder.service")
	agentPID := unitMainPID(t, "relaymesh-agent.service")

	assertSessionIntact := func(step string) {
		t.Helper()
		waitHost(t, h, code, step+"：主机重新上线", func(v terminal.HostView) bool {
			return v.Online && v.Holder != nil && v.Holder.State == "ready"
		})
		if !pidAlive(sess.PID) {
			t.Fatalf("%s：Shell(%d) 应继续存活", step, sess.PID)
		}
		if now := unitMainPID(t, "relaymesh-holder.service"); now != holderPID {
			t.Fatalf("%s：会话守护进程不应被重启（进程号 %d → %d）", step, holderPID, now)
		}
		tc := h.api.attach(h, code, sess.SID, 0)
		defer tc.close()
		tc.waitFor(fmt.Sprintf("SH:%d:END", sess.PID), 10*time.Second)
		tc.send("echo VAR:$RM_MARK:END\r")
		tc.waitFor("VAR:"+marker+":END", 10*time.Second) // Shell 变量还在：是升级之前的那个 Shell
	}

	// —— 3. 有活动会话：没有确认的请求被拒绝，并带回会话摘要；被拒绝的请求不留下记录 ——
	rejected.Sessions = nil
	if c := post(nil, &rejected); c != 409 || rejected.Code != "sessions_active" || rejected.Sessions == nil {
		t.Fatalf("有活动会话时应要求确认: HTTP %d code=%q sessions=%+v", c, rejected.Code, rejected.Sessions)
	}
	if rejected.Sessions.Running < 1 || !rejected.Sessions.Persistent {
		t.Fatalf("会话摘要应说明有运行中的会话、且由守护进程持有: %+v", rejected.Sessions)
	}
	if hv, _ := h.api.host(code); hv.UpgradeJob != nil {
		t.Fatalf("被拒绝的请求不应留下升级记录: %+v", hv.UpgradeJob)
	}

	// —— 4. 确认后升级：Hub 下发 → Agent 下载校验 → systemd-run 交接 → 新版本上线 ——
	var accepted struct {
		UpgradeJob *terminal.UpgradeJobView `json:"upgrade_job"`
	}
	if c := post(map[string]any{"confirm_sessions": true}, &accepted); c != 200 || accepted.UpgradeJob == nil {
		t.Fatalf("确认后应接受请求: HTTP %d", c)
	}
	if j := accepted.UpgradeJob; j.From != oldVer || j.To != newVer {
		t.Fatalf("请求应是 %s → %s: %+v", oldVer, newVer, j)
	}
	got := waitHostFor(t, h, code, 120*time.Second, "升级完成：主机带着新版本回来、请求以 done 收场", func(v terminal.HostView) bool {
		return v.Online && v.AgentVersion == newVer && v.UpgradeJob != nil && v.UpgradeJob.State == terminal.UpgradeJobDone
	})
	if got.UpgradeAvailable {
		t.Fatal("升级后不应再提醒升级")
	}
	// 升级进程在换上新程序、重启 Agent 之前，就已用升级票据把「接手、备份、替换」逐步汇报给了 Hub（#338）；
	// 成功本身不汇报：窗口在新版本握手时就关了，Hub 认的是握手。
	okSteps := waitReportSteps(t, h, got.UpgradeJob.ID, termproto.UpgradeStepPrepared, termproto.UpgradeStepBackedUp, termproto.UpgradeStepSwapped)
	for _, s := range okSteps {
		if termproto.UpgradeStepTerminal(s) {
			t.Fatalf("成功的升级不应收到终态汇报: %v", okSteps)
		}
	}
	if !termproto.ValidUpgradeStep(got.UpgradeJob.Step) {
		t.Fatalf("请求的状态里应带着最近一步汇报，实际 %q", got.UpgradeJob.Step)
	}
	// 成功的结果记录由升级进程在确认新版本连上之后才写下（Hub 靠版本变化就知道完成了；记录随 Agent 下一次握手带给 Hub），
	// 所以这里直接看主机上的文件。
	waitUntil(t, 20*time.Second, "主机上留下了升级成功的记录", func() bool {
		n := agent.ReadUpgradeNote(dataDir)
		return n != nil && n.Outcome == termproto.UpgradeOutcomeOK && n.From == oldVer && n.To == newVer
	})
	if out := installedVersion(t, installed); !strings.Contains(out, newVer) {
		t.Fatalf("已安装的程序应是新版本，实际 %q", out)
	}
	// 升级前预演真的跑了，而且是新程序对真实 Hub 做的探测握手（旧版本 Agent 把结论写在它的日志里）。
	wantRehearsal := "升级前预演：新程序 " + newVer + " 对服务端做了探测握手，通过（服务端判定这台主机为 enabled）"
	if found, usable := journalHas("relaymesh-agent.service", wantRehearsal); usable && !found {
		t.Fatalf("Agent 的日志里应有预演通过的记录 %q", wantRehearsal)
	} else if !usable {
		t.Log("容器里的 journald 没有收到 Agent 的日志，跳过「预演通过」的日志核对")
	}
	if now := unitMainPID(t, "relaymesh-agent.service"); now == agentPID || !unitActive("relaymesh-agent.service") {
		t.Fatalf("Agent 应已被重启并在运行（进程号 %d → %d）", agentPID, now)
	}
	assertSessionIntact("升级后")
	// 瞬态的升级单元用的是 --collect：结束后不留痕迹。
	waitUntil(t, 20*time.Second, "瞬态升级单元已被回收", func() bool {
		out, _ := exec.Command("systemctl", "list-units", "--all", "--no-legend", "relaymesh-agent-upgrade-*").Output()
		return strings.TrimSpace(string(out)) == ""
	})
	// 升级进程收尾后，作业单（里面有一次性票据）与上报队列都不该留在磁盘上。
	upgradeDir := agent.UpgradeDir(dataDir)
	for _, p := range []string{agent.UpgradeJobPath(upgradeDir), filepath.Join(upgradeDir, "report-queue.json")} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("成功的升级收尾后不应留下 %s", p)
		}
	}
	// 升级完成后开关仍然保持（升级不替主机所有者改主意）。
	if got.WebUpgrade != "on" {
		t.Fatalf("升级后允许开关应保持 on，实际 %q", got.WebUpgrade)
	}

	// —— 5. 已经是服务端自带的版本：不再升级 ——
	rejected.Code = ""
	if c := post(map[string]any{"confirm_sessions": true}, &rejected); c != 409 || rejected.Code != "up_to_date" {
		t.Fatalf("已是最新时应拒绝: HTTP %d code=%q", c, rejected.Code)
	}

	// —— 5b. 升级前预演没通过：新程序能跑、报对了版本，对服务端的探测握手却连不上 → 不交接，什么都不动 ——
	// 用一个「version 正常、selfcheck 报告连不上服务端」的脚本来演：Agent 在交接之前对新程序运行 selfcheck，
	// 失败的结果行加退出码 1，与新程序真的连不上服务端时一模一样（真实的探测握手见 internal/terminal 的 TestLive* 与下面成功的几次升级）。
	waitUntil(t, 60*time.Second, "上一次升级的事务已收尾", func() bool {
		txn, ok, err := agent.ReadUpgradeTxn(dataDir)
		return err == nil && ok && txn.Terminal()
	})
	const noRehearsalVer = "v1.7.5-norehearsal"
	stageDist(t, dist, asset, noRehearsalVer, []byte(fakeAgentScript(noRehearsalVer, selfcheckReport(noRehearsalVer, "failed", `,"class":"connect","detail":"拨号失败: x509: certificate signed by unknown authority"`), 1)))
	waitHost(t, h, code, "Hub 看到更新的自带版本", func(v terminal.HostView) bool { return v.UpgradeAvailable && v.LatestAgentVersion == noRehearsalVer })
	agentBeforeRehearsal := unitMainPID(t, "relaymesh-agent.service")
	holderBeforeRehearsal := unitMainPID(t, "relaymesh-holder.service")
	txnBefore, txnBeforeOK, _ := agent.ReadUpgradeTxn(dataDir)
	if c := post(map[string]any{"confirm_sessions": true}, &accepted); c != 200 || accepted.UpgradeJob == nil {
		t.Fatalf("发起升级失败: HTTP %d", c)
	}
	refusedByRehearsal := waitHostFor(t, h, code, 60*time.Second, "预演没通过：请求以 failed 收场，没有交接", func(v terminal.HostView) bool {
		return v.Online && v.UpgradeJob != nil && v.UpgradeJob.State == terminal.UpgradeJobFailed && v.UpgradeJob.To == noRehearsalVer
	})
	if j := refusedByRehearsal.UpgradeJob; j.Code != termproto.UpgradeCodeVerify || j.RolledBack ||
		!strings.Contains(j.Detail, "升级前预演没有通过") || !strings.Contains(j.Detail, "连不上服务端") || !strings.Contains(j.Detail, "没有改动任何东西") {
		t.Fatalf("预演没通过应以 verify 失败、写明原因、且不是「已还原」: %+v", j)
	}
	if out := installedVersion(t, installed); !strings.Contains(out, newVer) {
		t.Fatalf("预演没通过时已安装的程序应纹丝不动（仍是 %s），实际 %q", newVer, out)
	}
	if now := unitMainPID(t, "relaymesh-agent.service"); now != agentBeforeRehearsal {
		t.Fatalf("预演没通过时 Agent 不应被重启（进程号 %d → %d）", agentBeforeRehearsal, now)
	}
	if now := unitMainPID(t, "relaymesh-holder.service"); now != holderBeforeRehearsal {
		t.Fatalf("预演没通过时守护进程不应被重启（进程号 %d → %d）", holderBeforeRehearsal, now)
	}
	if txnAfter, ok, _ := agent.ReadUpgradeTxn(dataDir); ok != txnBeforeOK || txnAfter.From != txnBefore.From || txnAfter.To != txnBefore.To || txnAfter.State != txnBefore.State {
		t.Fatalf("预演没通过时不应有新的升级事务: 前 %+v 后 %+v", txnBefore, txnAfter)
	}
	if ents, err := os.ReadDir(agent.UpgradeDir(dataDir)); err == nil {
		for _, ent := range ents {
			if info, ierr := ent.Info(); ierr == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
				t.Fatalf("预演没通过后不应留下暂存的程序: %s", ent.Name())
			}
		}
	}
	assertSessionIntact("预演没通过后")

	// —— 6. 坏版本：能通过 version 与升级前预演，装上之后却起不来 → 超时自动还原旧版本 ——
	// （预演只回答「新程序现在能不能连上服务端」；通过预演、却在服务单元的环境里起不来，正是预演兜不住、要靠自动还原兜底的那一类。）
	stageDist(t, dist, asset, badVer, []byte(fakeAgentScript(badVer, selfcheckReport(badVer, "probe_ok", `,"status":"enabled"`), 0)))
	waitHost(t, h, code, "Hub 看到更新的自带版本", func(v terminal.HostView) bool { return v.UpgradeAvailable && v.LatestAgentVersion == badVer })
	holderBefore := unitMainPID(t, "relaymesh-holder.service")
	if c := post(map[string]any{"confirm_sessions": true}, &accepted); c != 200 || accepted.UpgradeJob == nil {
		t.Fatalf("发起坏版本升级失败: HTTP %d", c)
	}
	failed := waitHostFor(t, h, code, 240*time.Second, "新版本起不来：自动还原，请求以 failed（已还原）收场", func(v terminal.HostView) bool {
		return v.Online && v.AgentVersion == newVer && v.UpgradeJob != nil && v.UpgradeJob.State == terminal.UpgradeJobFailed
	})
	if !failed.UpgradeJob.RolledBack {
		t.Fatalf("请求应标明已还原: %+v", failed.UpgradeJob)
	}
	// 汇报一路到「开始还原」：旧版本重新连上后 Hub 可能已用握手收了尾，之后的 rolled_back 汇报有可能被拒收，所以只要求到 rolling_back；
	// 但已还原的升级绝不该汇报 failed / interrupted。
	badSteps := waitReportSteps(t, h, failed.UpgradeJob.ID, termproto.UpgradeStepPrepared, termproto.UpgradeStepBackedUp, termproto.UpgradeStepSwapped, termproto.UpgradeStepRollingBack)
	for _, s := range badSteps {
		if s == termproto.UpgradeStepFailed || s == termproto.UpgradeStepInterrupted {
			t.Fatalf("已还原的升级不应汇报 failed / interrupted: %v", badSteps)
		}
	}
	if failed.LastUpgrade == nil || failed.LastUpgrade.Outcome != termproto.UpgradeOutcomeRolledBack {
		t.Fatalf("主机上的升级结果记录应是已还原: %+v", failed.LastUpgrade)
	}
	if out := installedVersion(t, installed); !strings.Contains(out, newVer) {
		t.Fatalf("还原后已安装的程序应仍是 %s，实际 %q", newVer, out)
	}
	if !unitActive("relaymesh-agent.service") {
		t.Fatal("还原后 Agent 服务应在运行")
	}
	if now := unitMainPID(t, "relaymesh-holder.service"); now != holderBefore {
		t.Fatalf("坏版本折腾期间守护进程不应被重启（进程号 %d → %d）", holderBefore, now)
	}
	assertSessionIntact("还原后")

	// —— 6b. 升级进程在「程序已替换、还没确认」时被杀：新版本接手，把半截的事务确认下来 ——
	// 做法：升级到一个更新的好版本；等升级进程把程序换好、新版本进程被拉起，立刻把整个瞬态升级单元冻住（SIGSTOP），
	// 这样它必然没来得及确认；新版本连上 Hub 之后再 SIGKILL 它——负责的进程没了，事务停在半路。
	// 随后新版本里常驻的恢复逻辑应发现「负责的进程没了、而自己已经连上 Hub」，把事务收尾为 confirmed 并补写成功记录。
	if newerBin := os.Getenv("RM_E2E_AGENT_NEWER"); newerBin == "" {
		t.Log("没有设置 RM_E2E_AGENT_NEWER，跳过「升级进程中途被杀」的演练")
	} else {
		const newerVer = "v1.9.0"
		newerBytes, err := os.ReadFile(newerBin)
		if err != nil {
			t.Fatal(err)
		}
		// 上一次（坏版本）的升级进程可能还在收尾：它要等旧版本重新连上，才把事务记成「已还原」。事务没收尾时 Agent 会拒绝新的升级
		// （PendingUpgradeTxn：主机现在不适合升级），所以先等它收尾——就像用户看到「稍后再试」之后做的那样。
		// （第一版演练没等，新的请求恰好撞上它的收尾，在后面被悄悄拒绝，网页上只剩一个没有结果的升级。）
		waitUntil(t, 90*time.Second, "上一次升级的事务已收尾", func() bool {
			txn, ok, err := agent.ReadUpgradeTxn(dataDir)
			return err == nil && ok && txn.Terminal()
		})
		stageDist(t, dist, asset, newerVer, newerBytes)
		waitHost(t, h, code, "Hub 看到更新的自带版本", func(v terminal.HostView) bool { return v.UpgradeAvailable && v.LatestAgentVersion == newerVer })
		agentBefore := unitMainPID(t, "relaymesh-agent.service")
		holderBefore := unitMainPID(t, "relaymesh-holder.service")
		if c := post(map[string]any{"confirm_sessions": true}, &accepted); c != 200 || accepted.UpgradeJob == nil {
			t.Fatalf("发起升级失败: HTTP %d", c)
		}
		var upgradeUnit string
		waitUntil(t, 90*time.Second, "新版本进程已被拉起、升级进程正等它连上 Hub", func() bool {
			txn, ok, err := agent.ReadUpgradeTxn(dataDir)
			if err != nil || !ok || txn.To != newerVer || txn.State != agent.TxnRestarted {
				return false
			}
			if p := unitMainPID(t, "relaymesh-agent.service"); p == 0 || p == agentBefore { // 0 是 restart 期间的空档
				return false
			}
			out, _ := exec.Command("systemctl", "list-units", "--all", "--no-legend", "--plain", "relaymesh-agent-upgrade-*").Output()
			fields := strings.Fields(string(out))
			if len(fields) == 0 {
				return false
			}
			if exec.Command("systemctl", "kill", "--signal=SIGSTOP", fields[0]).Run() != nil {
				return false
			}
			upgradeUnit = fields[0]
			return true
		})
		waitHostFor(t, h, code, 90*time.Second, "新版本连上了 Hub（升级进程已被冻住，事务还没收尾）", func(v terminal.HostView) bool {
			return v.Online && v.AgentVersion == newerVer
		})
		if txn, ok, err := agent.ReadUpgradeTxn(dataDir); err != nil || !ok || txn.Terminal() {
			t.Fatalf("负责的升级进程还活着（只是被冻住）时，事务不应已被收尾: %+v ok=%v err=%v", txn, ok, err)
		}
		mustSudo(t, "systemctl", "kill", "--signal=SIGKILL", upgradeUnit)
		var closed agent.UpgradeTxn
		waitUntil(t, 90*time.Second, "新版本把没收尾的事务确认下来，并补写了成功记录", func() bool {
			txn, ok, err := agent.ReadUpgradeTxn(dataDir)
			n := agent.ReadUpgradeNote(dataDir)
			if err != nil || !ok || txn.State != agent.TxnConfirmed || n == nil || n.Outcome != termproto.UpgradeOutcomeOK || n.To != newerVer {
				return false
			}
			closed = txn
			return true
		})
		if closed.From != newVer || closed.To != newerVer {
			t.Fatalf("被收尾的应是 %s → %s 这一次: %+v", newVer, newerVer, closed)
		}
		wantRehearsalNewer := "升级前预演：新程序 " + newerVer + " 对服务端做了探测握手，通过（服务端判定这台主机为 enabled）"
		if found, usable := journalHas("relaymesh-agent.service", wantRehearsalNewer); usable && !found {
			t.Fatalf("Agent 的日志里应有预演通过的记录 %q", wantRehearsalNewer)
		}
		if out := installedVersion(t, installed); !strings.Contains(out, newerVer) {
			t.Fatalf("已安装的程序应是 %s，实际 %q", newerVer, out)
		}
		if !unitActive("relaymesh-agent.service") {
			t.Fatal("事务收尾后 Agent 服务应在运行")
		}
		if now := unitMainPID(t, "relaymesh-holder.service"); now != holderBefore {
			t.Fatalf("升级进程被杀期间守护进程不应被重启（进程号 %d → %d）", holderBefore, now)
		}
		// 收尾是「确认」，不该再重启一次 Agent：它仍是连上 Hub 的那个进程。
		pidAfter := unitMainPID(t, "relaymesh-agent.service")
		time.Sleep(8 * time.Second)
		if again := unitMainPID(t, "relaymesh-agent.service"); again != pidAfter {
			t.Fatalf("确认事务不应重启 Agent（进程号 %d → %d）", pidAfter, again)
		}
		assertSessionIntact("升级进程被杀后")
	}

	// —— 7. 卸载：两个单元与进程都消失 ——
	out := mustSudo(t, installed, "uninstall", "--purge", "--yes", "--data-dir", dataDir, "--config-dir", cfgDir)
	for _, u := range []string{"relaymesh-agent.service", "relaymesh-holder.service"} {
		if unitActive(u) {
			t.Fatalf("卸载后 %s 不应还在运行", u)
		}
		if _, err := os.Stat("/etc/systemd/system/" + u); err == nil {
			t.Fatalf("卸载后 %s 的单元文件应被删除\n%s", u, out)
		}
	}
}
