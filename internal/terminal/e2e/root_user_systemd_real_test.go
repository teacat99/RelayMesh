//go:build e2e && linux

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/terminal"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// root 用 `install --user` 把 Agent 与守护进程装进「自己的用户管理器」（#413）。
//
// 一个人用的机器上很常见：用户一直以 root 登录，又不想往 /etc 里写东西，于是 `sudo` 都不用、直接 `relaymesh-agent install --user`。
// 此时两个单元在 /root/.config/systemd/user/ 里，由 root 的 user@0.service 托管，系统级的 systemd 里根本没有它们。
// 过去 Web 一键升级、远程卸载、守护进程空闲换新三处都把「是 root」当成了「单元装在系统级」，去系统级找单元，找不到：
//   - Agent 不向 Hub 声明「能从 Web 升级」，界面上就没有升级入口；
//   - 守护进程换新的托管核对永远问错一级，永远是「不是由服务管理器托管的」，同意了也不换。
//
// 单元测试用假的 systemd 证明了「按单元装在哪一级去问」的判断；这个用例用真实的 systemd 证明三件事真的成立：
//  1. 装在 root 用户级的主机（系统级没有这两个单元）也向 Hub 声明了 Web 一键升级的能力；
//  2. 从 Web 升级：Hub 下发 → Agent 下载校验 → 用 `systemd-run --user` 交接 → 新版本上线；升级只重启 Agent，守护进程的进程号不变、
//     里面的 Shell 原样存活；
//  3. 守护进程空闲换新：同意之后，落后的守护进程在连续空闲满设定的时长后被换成新版本（真实的用户级 systemd 把它拉起来），Agent 不重启。
//
// 需要：RM_E2E_SYSTEMD=1、免密 sudo、root、以 systemd 为 PID 1 的 Linux、systemd-logind（容器镜像里的 libpam-systemd）。
// 会在本机给 root 开启 linger、装卸用户级服务与 ~/.local/bin/relaymesh-agent，请只在一次性的容器里跑（scripts/e2e-systemd/run.sh 会准备好）。

const (
	rootUserAgentUnit  = "relaymesh-agent.service"
	rootUserHolderUnit = "relaymesh-holder.service"
	rootRuntimeDir     = "/run/user/0"
	rootLingerFile     = "/var/lib/systemd/linger/root"
)

// rootUserCtl 对 root 自己的用户管理器运行 systemctl --user（XDG_RUNTIME_DIR 由 ensureRootUserManager 设进环境）。
func rootUserCtl(args ...string) (string, error) {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func rootUserUnitActive(unit string) bool {
	out, _ := rootUserCtl("is-active", unit)
	return out == "active"
}

func rootUserUnitMainPID(t *testing.T, unit string) int {
	t.Helper()
	out, err := rootUserCtl("show", "-p", "MainPID", "--value", unit)
	if err != nil {
		t.Fatalf("读取用户级 %s 主进程号失败: %v\n%s", unit, err, out)
	}
	n, _ := strconv.Atoi(out)
	return n
}

// ensureRootUserManager 让 root 有一个在运行的用户管理器（user@0.service）：开启 linger，设好 XDG_RUNTIME_DIR，等 systemctl --user 可用。
// 用例结束时，linger 原来没开的话关回去。
func ensureRootUserManager(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(rootLingerFile); err != nil {
		if out, err := exec.Command("loginctl", "enable-linger", "root").CombinedOutput(); err != nil {
			t.Fatalf("给 root 开启 linger 失败（测试机镜像要装 libpam-systemd，见 scripts/e2e-systemd/Dockerfile）: %v\n%s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("loginctl", "disable-linger", "root").Run() })
	}
	t.Setenv("XDG_RUNTIME_DIR", rootRuntimeDir)
	pollEvery(t, 40*time.Second, time.Second, "root 的用户管理器就绪（systemctl --user is-system-running）", func() bool {
		out, _ := rootUserCtl("is-system-running")
		return out == "running" || out == "degraded"
	})
}

func TestRealSystemdRootUserScope(t *testing.T) {
	requireRealSystemd(t)
	if os.Geteuid() != 0 {
		t.Skip("需要以 root 运行（一次性容器里默认就是）")
	}
	hubBin, _ := binaries(t)
	oldBin, newBin := os.Getenv("RM_E2E_AGENT_OLD"), os.Getenv("RM_E2E_AGENT_NEW")
	if oldBin == "" || newBin == "" {
		t.Skip("设置 RM_E2E_AGENT_OLD / RM_E2E_AGENT_NEW 为两个不同版本的 relaymesh-agent 后运行")
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("需要 systemd-run")
	}
	const oldVer, newVer = "v1.6.0", "v1.7.0"
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(home, ".local", "bin", "relaymesh-agent")
	asset := "relaymesh-agent-linux-" + runtime.GOARCH

	ensureRootUserManager(t)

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
			for _, u := range []string{rootUserAgentUnit, rootUserHolderUnit} {
				out, _ := exec.Command("journalctl", "--user-unit", u, "-n", "60", "--no-pager", "-o", "cat").CombinedOutput()
				t.Logf("---- 用户级 %s 日志 ----\n%s", u, out)
			}
			upOut, _ := exec.Command("journalctl", "--user-unit", "relaymesh-agent-upgrade-*", "-n", "60", "--no-pager", "-o", "cat").CombinedOutput()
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
		_, _ = sudo(t, bin, "uninstall", "--user", "--purge", "--yes", "--data-dir", dataDir, "--config-dir", cfgDir)
		_, _ = sudo(t, "rm", "-rf", dataDir, cfgDir)
	})

	// —— 1. root 以 --user 装旧版本：单元在 root 的用户管理器里，系统级一个都没有 ——
	if c := h.api.call("POST", "/discovery", map[string]any{}, nil); c != 200 {
		t.Fatalf("打开发现窗口失败: HTTP %d", c)
	}
	mustSudo(t, oldBin, "install", "--user", "--server", h.agentURL(), "--pin", h.pin, "--data-dir", dataDir, "--config-dir", cfgDir)
	for _, u := range []string{rootUserHolderUnit, rootUserAgentUnit} {
		u := u
		pollEvery(t, 30*time.Second, time.Second, "用户级 "+u+" 处于 active", func() bool { return rootUserUnitActive(u) })
		if unitActive(u) {
			t.Fatalf("前提：这台主机只装在 root 的用户级里，系统级不该有 %s 在运行", u)
		}
		if _, err := os.Stat(filepath.Join("/etc/systemd/system", u)); err == nil {
			t.Fatalf("前提：系统级不该有 %s 的单元文件", u)
		}
		if _, err := os.Stat(filepath.Join(home, ".config", "systemd", "user", u)); err != nil {
			t.Fatalf("前提：用户级单元文件应在 ~/.config/systemd/user/%s: %v", u, err)
		}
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

	// —— 2. 声明能力：#413 之前 Agent 在这里根本不声明 Web 一键升级（WebUpgrade 为空），界面上没有升级入口 ——
	v := waitHost(t, h, code, "旧版本主机上线、守护进程就绪、声明了 Web 一键升级的能力（装在 root 用户级也一样）", func(v terminal.HostView) bool {
		return v.Online && v.Holder != nil && v.Holder.State == "ready" && v.Holder.Persistent && v.WebUpgrade != ""
	})
	if v.AgentVersion != oldVer {
		t.Fatalf("前提：主机应报告旧版本 %s，实际 %q", oldVer, v.AgentVersion)
	}
	if v.WebUpgrade != "off" {
		t.Fatalf("主机所有者还没有允许，Agent 应声明 off，实际 %q", v.WebUpgrade)
	}

	// 主机所有者在本机允许（走的是 installedScope：root 先找系统级、再找用户级）。
	mustSudo(t, installed, "web-upgrade", "on", "--data-dir", dataDir)
	waitHost(t, h, code, "Agent 向 Hub 声明已允许从 Web 升级", func(v terminal.HostView) bool {
		return v.Online && v.WebUpgrade == "on" && v.Holder != nil && v.Holder.State == "ready"
	})

	// 一个正在运行的 Shell 会话，带着只在这个 Shell 里存在的变量。
	sess := h.api.openSession(code, "root-user-scope-e2e")
	marker := "kept-" + randHex(4)
	tc := h.api.attach(h, code, sess.SID, 0)
	tc.send("export RM_MARK=" + marker + "; echo SH:$$:END\r")
	tc.waitFor(fmt.Sprintf("SH:%d:END", sess.PID), 10*time.Second)
	tc.close()
	holderPID := rootUserUnitMainPID(t, rootUserHolderUnit)
	agentPID := rootUserUnitMainPID(t, rootUserAgentUnit)

	// —— 3. 从 Web 升级：Hub 下发 → Agent 下载校验 → systemd-run --user 交接 → 新版本上线 ——
	var accepted struct {
		UpgradeJob *terminal.UpgradeJobView `json:"upgrade_job"`
	}
	if c := h.api.call("POST", "/hosts/"+code+"/web-upgrade", map[string]any{"confirm_sessions": true}, &accepted); c != 200 || accepted.UpgradeJob == nil {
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
	waitUntil(t, 20*time.Second, "主机上留下了升级成功的记录", func() bool {
		n := agent.ReadUpgradeNote(dataDir)
		return n != nil && n.Outcome == termproto.UpgradeOutcomeOK && n.From == oldVer && n.To == newVer
	})
	if out := installedVersion(t, installed); !strings.Contains(out, newVer) {
		t.Fatalf("已安装的程序应是新版本，实际 %q", out)
	}
	if now := rootUserUnitMainPID(t, rootUserAgentUnit); now == agentPID || !rootUserUnitActive(rootUserAgentUnit) {
		t.Fatalf("Agent 应已被重启并在运行（进程号 %d → %d）", agentPID, now)
	}
	if now := rootUserUnitMainPID(t, rootUserHolderUnit); now != holderPID {
		t.Fatalf("升级只重启 Agent，守护进程的进程号不该变（%d → %d）", holderPID, now)
	}
	if !pidAlive(sess.PID) {
		t.Fatalf("升级之后 Shell(%d) 应继续存活", sess.PID)
	}
	tc2 := h.api.attach(h, code, sess.SID, 0)
	tc2.waitFor(fmt.Sprintf("SH:%d:END", sess.PID), 10*time.Second)
	tc2.send("echo VAR:$RM_MARK:END\r")
	tc2.waitFor("VAR:"+marker+":END", 10*time.Second) // Shell 变量还在：是升级之前的那个 Shell
	// 瞬态的升级单元落在 root 的用户管理器里，用的是 --collect：结束后不留痕迹。
	pollEvery(t, 20*time.Second, time.Second, "瞬态升级单元已被回收", func() bool {
		out, _ := rootUserCtl("list-units", "--all", "--no-legend", "relaymesh-agent-upgrade-*")
		return out == ""
	})
	// 升级只换了 Agent，没有系统级的单元冒出来。
	for _, u := range []string{rootUserHolderUnit, rootUserAgentUnit} {
		if unitActive(u) {
			t.Fatalf("升级之后系统级不该出现 %s", u)
		}
	}

	// —— 4. 守护进程空闲换新：守护进程还是旧版本（落后）；会话结束、连续空闲满 1 分钟之后，被换成新版本 ——
	behind := waitHost(t, h, code, "新版本的 Agent 重新接上守护进程", func(v terminal.HostView) bool {
		return v.Online && v.AgentVersion == newVer && v.Holder != nil && v.Holder.State == "ready" && v.Holder.Persistent
	})
	if behind.Holder.Version == newVer {
		t.Fatalf("前提：升级只换 Agent，守护进程应仍是旧版本，实际 %q", behind.Holder.Version)
	}
	out := mustSudo(t, installed, "holder", "auto-renew", "enable", "--idle-minutes", "1", "--drain-minutes", "5", "--data-dir", dataDir)
	if !strings.Contains(out, "已开启守护进程自动换新") {
		t.Fatalf("enable 的输出不对:\n%s", out)
	}
	tc2.send("exit\r")
	tc2.close()
	pollEvery(t, 5*time.Minute, 2*time.Second, "守护进程被换新（用户级单元的进程号变了、单元 active）", func() bool {
		p := rootUserUnitMainPID(t, rootUserHolderUnit)
		return p != 0 && p != holderPID && rootUserUnitActive(rootUserHolderUnit)
	})
	v = waitHostFor(t, h, code, 90*time.Second, "换新之后主机重新上线，守护进程是新版本", func(v terminal.HostView) bool {
		return v.Online && v.Holder != nil && v.Holder.State == "ready" && v.Holder.Persistent && v.Holder.Version == newVer && v.AgentVersion == newVer
	})
	if !hasCap(v.Holder.Caps, "drain_ctl") {
		t.Fatalf("换上的守护进程应声明 drain_ctl: %v", v.Holder.Caps)
	}
	if now := rootUserUnitMainPID(t, rootUserAgentUnit); now == 0 || !rootUserUnitActive(rootUserAgentUnit) {
		t.Fatalf("换新守护进程之后 Agent 应在运行（进程号 %d）", now)
	}
	pollEvery(t, 60*time.Second, 2*time.Second, "记录写明已换新、尝试次数清零", func() bool {
		st, ok := agent.ReadHolderRenewState(dataDir)
		return ok && st.Code == "renewed" && st.RenewedTo == newVer && st.Attempts == 0 && st.DrainSince == 0
	})
	status := mustSudo(t, installed, "holder", "auto-renew", "status", "--data-dir", dataDir)
	for _, want := range []string{"守护进程自动换新: 已开启", "换到 " + newVer} {
		if !strings.Contains(status, want) {
			t.Fatalf("status 应有 %q:\n%s", want, status)
		}
	}
	for _, u := range []string{rootUserHolderUnit, rootUserAgentUnit} {
		if unitActive(u) {
			t.Fatalf("换新之后系统级不该出现 %s", u)
		}
	}

	// —— 5. 收回：立刻关闭，并清掉记录 ——
	mustSudo(t, installed, "holder", "auto-renew", "disable", "--data-dir", dataDir)
	if _, ok := agent.ReadHolderRenewState(dataDir); ok {
		t.Fatal("收回后记录应已清掉")
	}
}
