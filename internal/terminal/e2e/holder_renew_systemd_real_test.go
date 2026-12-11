//go:build e2e && linux

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/terminal"
)

// 真实 systemd 系统服务下的「守护进程空闲换新」（#337 / M4，Agent 升级改造 #333）。
//
// 守护进程换新的两条安全承诺——「有会话在跑绝不动」「空闲了之后换完仍然是一台好用的主机」——靠单元测试里的假系统无法证明：
// 需要真实的 systemd 去托管守护进程（Restart=always 把退出的守护进程拉起）、真实的 systemctl show 与已安装程序的 selfcheck 核对。
// 因此这些用例需要：RM_E2E_SYSTEMD=1、免密 sudo、以 systemd 为 PID 1 的 Linux；会在本机装卸两个系统服务与
// /usr/local/bin/relaymesh-agent。请只在一次性的容器里跑（scripts/e2e-systemd/run.sh 会准备好）。
//
// TestRealSystemdHolderRenew 要验证的承诺：
//  1. 升级 Agent 只换 Agent：守护进程仍是旧版本、进程号不变，会话里的 Shell 原样存活；
//  2. 同意是本机的：默认没有同意；在主机上 enable 之后，不需要重启任何服务，Agent 下一个周期就读到它；
//  3. 有运行中的会话时绝不换新：哪怕守护进程「落后」且已经超过了「连续空闲」所需的时长，status 也写明「有会话在跑」，进程号不变、Shell 存活；
//  4. 会话结束、守护进程连续完全空闲满设定的时长之后，Agent 请求条件式排空，守护进程退出，真实的 systemd 拉起装在磁盘上的新程序；
//     主机带着新版本的守护进程重新上线（带 drain_ctl 能力），Agent 没有被重启；记录写明「已换新」，尝试次数清零；
//  5. disable 立刻收回同意，并清掉记录。
//
// TestRealSystemdHolderRenewLegacyHolder 要验证的承诺：线上第一次换新面对的一定是「更早的守护进程」——它不认条件式排空，
// Agent 退回普通排空：同样在空闲时换成新版本，日志写明用的是普通排空。
// （需要一份更早代码构建的 Agent：RM_E2E_AGENT_LEGACY，scripts/e2e-systemd/run.sh 在设了 RM_E2E_LEGACY_REF 时会准备好。）

const (
	renewHolderUnit = "relaymesh-holder.service"
	renewAgentUnit  = "relaymesh-agent.service"
	renewInstalled  = "/usr/local/bin/relaymesh-agent"
)

// pollEvery 每隔 interval 检查一次 cond（比 waitUntil 的 50 毫秒轮询温和，适合每次要起一个外部命令的条件）。
func pollEvery(t *testing.T, timeout, interval time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("等待超时（%s）：%s", timeout, what)
		}
		time.Sleep(interval)
	}
}

type renewHost struct {
	h       *hub
	code    string
	dataDir string
	cfgDir  string
}

func requireRealSystemd(t *testing.T) {
	t.Helper()
	if os.Getenv("RM_E2E_SYSTEMD") != "1" {
		t.Skip("设置 RM_E2E_SYSTEMD=1 才会在本机安装 / 卸载真实的 systemd 系统服务（用 scripts/e2e-systemd/run.sh 在一次性容器里跑）")
	}
	if err := exec.Command("sudo", "-n", "true").Run(); err != nil {
		t.Skip("需要免密 sudo")
	}
	stateOut, _ := exec.Command("systemctl", "is-system-running").Output()
	if state := strings.TrimSpace(string(stateOut)); state != "running" && state != "degraded" {
		t.Skip("systemd 不是 PID 1 或未就绪: " + state)
	}
}

// startRenewHost 启动 Hub，用 installBin 把主机装成系统服务（Agent + 守护进程两个单元）并启用，等到主机上线、守护进程就绪。
func startRenewHost(t *testing.T, hubBin, installBin string) *renewHost {
	t.Helper()
	h := startHub(t, hubBin)
	r := &renewHost{h: h, dataDir: "/var/lib/rmh-e2e-" + randHex(3)}
	r.cfgDir = r.dataDir + "-cfg"
	t.Cleanup(func() {
		if t.Failed() {
			for _, u := range []string{renewAgentUnit, renewHolderUnit} {
				out, _ := exec.Command("journalctl", "-u", u, "-n", "60", "--no-pager", "-o", "cat").CombinedOutput()
				t.Logf("---- %s 日志 ----\n%s", u, out)
			}
			if st, ok := agent.ReadHolderRenewState(r.dataDir); ok {
				t.Logf("---- 换新记录 ----\n%+v", st)
			}
		}
		bin := renewInstalled
		if _, err := os.Stat(bin); err != nil {
			bin = installBin
		}
		_, _ = sudo(t, bin, "uninstall", "--purge", "--yes", "--data-dir", r.dataDir, "--config-dir", r.cfgDir)
		_, _ = sudo(t, "rm", "-rf", r.dataDir, r.cfgDir)
	})

	if c := h.api.call("POST", "/discovery", map[string]any{}, nil); c != 200 {
		t.Fatalf("打开发现窗口失败: HTTP %d", c)
	}
	mustSudo(t, installBin, "install", "--server", h.agentURL(), "--pin", h.pin, "--data-dir", r.dataDir, "--config-dir", r.cfgDir)
	for _, u := range []string{renewHolderUnit, renewAgentUnit} {
		waitUntil(t, 20*time.Second, u+" 处于 active", func() bool { return unitActive(u) })
	}
	waitUntil(t, 30*time.Second, "发现待启用主机", func() bool {
		p := h.api.hosts().Pending
		if len(p) == 1 {
			r.code = p[0].MachineCode
			return true
		}
		return false
	})
	if c := h.api.call("POST", "/hosts/"+r.code+"/enable", map[string]any{}, nil); c != 200 {
		t.Fatalf("启用主机失败: HTTP %d", c)
	}
	return r
}

func (r *renewHost) ready(v terminal.HostView) bool {
	return v.Online && v.Holder != nil && v.Holder.State == "ready" && v.Holder.Persistent
}

func (r *renewHost) status(t *testing.T) string {
	t.Helper()
	return mustSudo(t, renewInstalled, "holder", "auto-renew", "status", "--data-dir", r.dataDir)
}

func (r *renewHost) enable(t *testing.T) {
	t.Helper()
	out := mustSudo(t, renewInstalled, "holder", "auto-renew", "enable", "--idle-minutes", "1", "--drain-minutes", "5", "--data-dir", r.dataDir)
	if !strings.Contains(out, "已开启守护进程自动换新") {
		t.Fatalf("enable 的输出不对:\n%s", out)
	}
}

// upgradeAgentOnly 用 newBin 升级 Agent（与升级窗口里的命令同一条路径）：只重启 Agent，守护进程不动。
func (r *renewHost) upgradeAgentOnly(t *testing.T, newBin, newVer string) {
	t.Helper()
	holderPID := unitMainPID(t, renewHolderUnit)
	mustSudo(t, newBin, "upgrade", "--data-dir", r.dataDir)
	v := waitHostFor(t, r.h, r.code, 60*time.Second, "升级后主机带着新版本的 Agent 重新上线", func(v terminal.HostView) bool {
		return r.ready(v) && v.AgentVersion == newVer
	})
	if now := unitMainPID(t, renewHolderUnit); now != holderPID {
		t.Fatalf("升级 Agent 不应重启守护进程（进程号 %d → %d）", holderPID, now)
	}
	if v.Holder.Version == newVer {
		t.Fatalf("前提：守护进程应仍是旧版本，实际 %q", v.Holder.Version)
	}
}

func hasCap(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

func TestRealSystemdHolderRenew(t *testing.T) {
	requireRealSystemd(t)
	hubBin, _ := binaries(t)
	oldBin, newBin := os.Getenv("RM_E2E_AGENT_OLD"), os.Getenv("RM_E2E_AGENT_NEW")
	if oldBin == "" || newBin == "" {
		t.Skip("设置 RM_E2E_AGENT_OLD / RM_E2E_AGENT_NEW 为两个不同版本的 relaymesh-agent 后运行")
	}
	const oldVer, newVer = "v1.6.0", "v1.7.0"

	r := startRenewHost(t, hubBin, oldBin)
	h, code := r.h, r.code
	v := waitHost(t, h, code, "旧版本主机上线、守护进程就绪", r.ready)
	if v.AgentVersion != oldVer || v.Holder.Version != oldVer {
		t.Fatalf("前提：Agent 与守护进程都应是 %s，实际 %q / %q", oldVer, v.AgentVersion, v.Holder.Version)
	}
	if !hasCap(v.Holder.Caps, "drain_ctl") {
		t.Fatalf("前提：这份代码构建的守护进程应声明 drain_ctl: %v", v.Holder.Caps)
	}
	holderPID := unitMainPID(t, renewHolderUnit)

	// —— 1. 一个运行中的 Shell 会话；然后只升级 Agent：守护进程变成「落后」的旧版本，会话原样存活 ——
	sess := h.api.openSession(code, "renew-e2e")
	tc := h.api.attach(h, code, sess.SID, 0)
	marker := "kept-" + randHex(4)
	tc.send("export RM_MARK=" + marker + "; echo SH:$$:END\r")
	tc.waitFor(fmt.Sprintf("SH:%d:END", sess.PID), 10*time.Second)
	tc.close()

	r.upgradeAgentOnly(t, newBin, newVer)
	agentPID := unitMainPID(t, renewAgentUnit)
	if !pidAlive(sess.PID) {
		t.Fatalf("升级 Agent 之后 Shell(%d) 应继续存活", sess.PID)
	}

	// —— 2. 默认没有同意：开启之前 status 说明未开启 ——
	if out := r.status(t); !strings.Contains(out, "守护进程自动换新: 未开启（默认）") {
		t.Fatalf("默认应未开启:\n%s", out)
	}
	if _, ok := agent.ReadHolderRenewState(r.dataDir); ok {
		t.Fatal("没有同意时 Agent 不该留下换新记录")
	}

	// —— 3. 开启（不重启任何服务）；有会话在跑：Agent 读到同意、判断落后，但因为有会话而不动 ——
	r.enable(t)
	pollEvery(t, 110*time.Second, 2*time.Second, "status 写明有运行中的会话所以暂不换新", func() bool {
		out := r.status(t)
		return strings.Contains(out, "运行中的会话") && strings.Contains(out, "暂不换新")
	})
	// 观察窗口比「连续空闲 1 分钟」还长：忙的时候，时间再久也不能换。
	until := time.Now().Add(75 * time.Second)
	for time.Now().Before(until) {
		if p := unitMainPID(t, renewHolderUnit); p != holderPID {
			t.Fatalf("有会话在跑，守护进程不应被换新（进程号 %d → %d）", holderPID, p)
		}
		if !pidAlive(sess.PID) {
			t.Fatalf("有会话在跑，Shell(%d) 应继续存活", sess.PID)
		}
		time.Sleep(3 * time.Second)
	}
	tc2 := h.api.attach(h, code, sess.SID, 0)
	tc2.waitFor(fmt.Sprintf("SH:%d:END", sess.PID), 10*time.Second)
	tc2.send("echo VAR:$RM_MARK:END\r")
	tc2.waitFor("VAR:"+marker+":END", 10*time.Second) // Shell 变量还在：还是升级之前的那个 Shell
	if st, ok := agent.ReadHolderRenewState(r.dataDir); !ok || st.Code != "waiting_idle" || st.Attempts != 0 {
		t.Fatalf("忙的时候应停在等待空闲，没有请求过换新: %+v ok=%v", st, ok)
	}

	// —— 4. 会话结束：守护进程完全空闲，连续满 1 分钟之后换新 ——
	tc2.send("exit\r")
	tc2.close()
	pollEvery(t, 5*time.Minute, 2*time.Second, "守护进程被换新（进程号变了、单元 active）", func() bool {
		p := unitMainPID(t, renewHolderUnit)
		return p != 0 && p != holderPID && unitActive(renewHolderUnit)
	})
	v = waitHostFor(t, h, code, 90*time.Second, "换新之后主机重新上线，守护进程是新版本", func(v terminal.HostView) bool {
		return r.ready(v) && v.Holder.Version == newVer && v.AgentVersion == newVer
	})
	if !hasCap(v.Holder.Caps, "drain_ctl") {
		t.Fatalf("换上的守护进程应声明 drain_ctl: %v", v.Holder.Caps)
	}
	if now := unitMainPID(t, renewAgentUnit); now != agentPID {
		t.Fatalf("换新守护进程不应重启 Agent（进程号 %d → %d）", agentPID, now)
	}
	pollEvery(t, 60*time.Second, 2*time.Second, "记录写明已换新、尝试次数清零", func() bool {
		st, ok := agent.ReadHolderRenewState(r.dataDir)
		return ok && st.Code == "renewed" && st.RenewedTo == newVer && st.Attempts == 0 && st.DrainSince == 0
	})
	out := r.status(t)
	for _, want := range []string{"守护进程自动换新: 已开启", "换到 " + newVer} {
		if !strings.Contains(out, want) {
			t.Fatalf("status 应有 %q:\n%s", want, out)
		}
	}
	if found, usable := journalHas(renewAgentUnit, "条件式排空"); usable && !found {
		t.Fatal("Agent 日志应写明请求的是条件式排空")
	}

	// —— 5. 收回：立刻关闭，并清掉记录 ——
	mustSudo(t, renewInstalled, "holder", "auto-renew", "disable", "--data-dir", r.dataDir)
	if out := r.status(t); !strings.Contains(out, "守护进程自动换新: 未开启（默认）") {
		t.Fatalf("收回后应未开启:\n%s", out)
	}
	if _, ok := agent.ReadHolderRenewState(r.dataDir); ok {
		t.Fatal("收回后记录应已清掉")
	}
}

func TestRealSystemdHolderRenewLegacyHolder(t *testing.T) {
	requireRealSystemd(t)
	hubBin, _ := binaries(t)
	legacyBin, newBin := os.Getenv("RM_E2E_AGENT_LEGACY"), os.Getenv("RM_E2E_AGENT_NEW")
	if legacyBin == "" || newBin == "" {
		t.Skip("设置 RM_E2E_AGENT_LEGACY（更早代码构建的 Agent，scripts/e2e-systemd/run.sh 在设了 RM_E2E_LEGACY_REF 时准备）与 RM_E2E_AGENT_NEW 后运行")
	}
	const legacyVer, newVer = "v1.5.0", "v1.7.0"

	r := startRenewHost(t, hubBin, legacyBin)
	h, code := r.h, r.code
	v := waitHost(t, h, code, "更早版本的主机上线、守护进程就绪", r.ready)
	if v.AgentVersion != legacyVer || v.Holder.Version != legacyVer {
		t.Fatalf("前提：Agent 与守护进程都应是 %s，实际 %q / %q", legacyVer, v.AgentVersion, v.Holder.Version)
	}
	if hasCap(v.Holder.Caps, "drain_ctl") {
		t.Fatalf("前提：更早的守护进程不该声明 drain_ctl: %v", v.Holder.Caps)
	}
	holderPID := unitMainPID(t, renewHolderUnit)

	r.upgradeAgentOnly(t, newBin, newVer)
	agentPID := unitMainPID(t, renewAgentUnit)

	r.enable(t)
	pollEvery(t, 5*time.Minute, 2*time.Second, "更早的守护进程在空闲后被换新（进程号变了、单元 active）", func() bool {
		p := unitMainPID(t, renewHolderUnit)
		return p != 0 && p != holderPID && unitActive(renewHolderUnit)
	})
	v = waitHostFor(t, h, code, 90*time.Second, "换新之后主机重新上线，守护进程是新版本", func(v terminal.HostView) bool {
		return r.ready(v) && v.Holder.Version == newVer && v.AgentVersion == newVer
	})
	if !hasCap(v.Holder.Caps, "drain_ctl") {
		t.Fatalf("换上的守护进程应声明 drain_ctl: %v", v.Holder.Caps)
	}
	if now := unitMainPID(t, renewAgentUnit); now != agentPID {
		t.Fatalf("换新守护进程不应重启 Agent（进程号 %d → %d）", agentPID, now)
	}
	pollEvery(t, 60*time.Second, 2*time.Second, "记录写明已换新、尝试次数清零", func() bool {
		st, ok := agent.ReadHolderRenewState(r.dataDir)
		return ok && st.Code == "renewed" && st.RenewedTo == newVer && st.Attempts == 0
	})
	if found, usable := journalHas(renewAgentUnit, "普通排空"); usable && !found {
		t.Fatal("对更早的守护进程，Agent 日志应写明用的是普通排空")
	}
}
