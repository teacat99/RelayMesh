//go:build !windows

// userland 服务管理器（没有任何系统服务管理器的 Linux 主机，由程序自带的看护运行，#347）的测试。
//
// 沿用安装测试的假根目录与假命令执行器，再加一个很小的「看护模拟器」：supervise 子命令的 up / stop 与「谁在运行」之间
// 有真实的因果关系（被调用的程序必须已经装好、up 读的清单必须已经写好、--keep 不重启已在运行的），
// 这样断言的是「服务最终处于什么状态」，而不只是「发出了哪些命令」。看护本身（进程、锁、退避、进程组……）由 supervise 包用真实进程测试。

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

const (
	ulUserBin      = "/home/alice/.local/bin/relaymesh-agent"
	ulUserAgent    = "/home/alice/.config/relaymesh/supervise/relaymesh-agent.json"
	ulUserHolder   = "/home/alice/.config/relaymesh/supervise/relaymesh-holder.json"
	ulUserState    = "/home/alice/.local/state/relaymesh/supervise"
	ulUserDesktop  = "/home/alice/.config/autostart/relaymesh-agent.desktop"
	ulSystemBin    = "/usr/local/bin/relaymesh-agent"
	ulSystemAgent  = "/etc/relaymesh/supervise/relaymesh-agent.json"
	ulSystemHolder = "/etc/relaymesh/supervise/relaymesh-holder.json"
	ulSystemState  = "/var/lib/relaymesh/supervise"
	ulSystemDesk   = "/root/.config/autostart/relaymesh-agent.desktop"
)

// ulSim 模拟看护：记录哪些服务「被看护着在运行」。
type ulSim struct {
	t       *testing.T
	h       *fakeHost
	running map[string]int // 服务名（agent / holder）→ 看护 pid
	spawns  map[string]int // 服务名 → 被（重新）拉起的次数
	stopped []string       // 收到 stop 的服务名（按顺序）
	nextPID int
}

// newUserlandHost 造一台没有 systemd、不是 OpenWrt、不在容器里的 Linux 主机。
func newUserlandHost(t *testing.T, euid int) (*fakeHost, *ulSim) {
	t.Helper()
	h := newFakeHost(t, "linux", euid)
	h.sys.sleep = func(time.Duration) {}
	if euid == 0 {
		h.sys.home = "/root"
	}
	if err := os.RemoveAll(h.sys.p("/run/systemd")); err != nil {
		t.Fatal(err)
	}
	u := &ulSim{t: t, h: h, running: map[string]int{}, spawns: map[string]int{}, nextPID: 2000}
	record := h.sys.run
	h.sys.run = func(name string, args ...string) (string, error) {
		out, err := record(name, args...) // 记录命令，并按用例注入的失败 / 输出处理
		if err != nil {
			return out, err
		}
		return u.apply(name, args, out)
	}
	return h, u
}

func (u *ulSim) spawn(svc string) {
	u.nextPID++
	u.running[svc] = u.nextPID
	u.spawns[svc]++
}

// flagValues 取 args 里每个 flag 后面的那个值（可重复的选项，如 --manifest）。
func flagValues(args []string, flag string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			out = append(out, args[i+1])
		}
	}
	return out
}

func (u *ulSim) apply(name string, args []string, out string) (string, error) {
	i := slices.Index(args, "supervise")
	if i < 0 || i+1 >= len(args) {
		return out, nil
	}
	// 看护只会通过已经装好的程序调用。
	if _, err := os.Stat(u.h.sys.p(name)); err != nil {
		return "", fmt.Errorf("%s: 程序不存在", name)
	}
	verb, rest := args[i+1], args[i+2:]
	switch verb {
	case "up":
		keep := slices.Contains(rest, "--keep")
		for _, path := range flagValues(rest, "--manifest") {
			raw, err := os.ReadFile(u.h.sys.p(path))
			if err != nil {
				return "", fmt.Errorf("清单 %s 还没有写好: %w", path, err)
			}
			m, err := supervise.ParseManifest(raw)
			if err != nil {
				return "", err
			}
			if _, on := u.running[m.Name]; on && keep {
				continue
			}
			u.spawn(m.Name)
		}
	case "stop":
		for _, n := range flagValues(rest, "--name") {
			u.stopped = append(u.stopped, n)
			delete(u.running, n)
		}
	}
	return out, nil
}

func ulInstall(t *testing.T, h *fakeHost, c common) (installResult, Env, resolved) {
	t.Helper()
	cc, cfg := procdConfig(t, c)
	env := testEnv(t)
	res, err := doInstall(env, cc, cfg, h.sys)
	if err != nil {
		t.Fatalf("安装失败: %v\n输出:\n%s", err, env.Stdout.(*syncBuffer).String())
	}
	return res, env, cfg
}

func ulManifest(t *testing.T, h *fakeHost, path string) supervise.Manifest {
	t.Helper()
	m, err := supervise.ParseManifest([]byte(h.read(t, path)))
	if err != nil {
		t.Fatalf("清单 %s 不合法: %v", path, err)
	}
	return m
}

// ---------- 识别与位置 ----------

func TestUserlandHostDetection(t *testing.T) {
	plain := func(t *testing.T) *fakeHost {
		h, _ := newUserlandHost(t, 0)
		return h
	}
	t.Run("没有 systemd、不是 OpenWrt、不在容器里：用看护", func(t *testing.T) {
		h := plain(t)
		if !h.sys.onUserlandHost() || h.sys.manager().kind() != svcUserland {
			t.Fatalf("应走 userland，得到 %v", h.sys.manager())
		}
	})
	t.Run("systemd 在运行：用 systemd", func(t *testing.T) {
		h := plain(t)
		if err := os.MkdirAll(h.sys.p("/run/systemd/system"), 0o755); err != nil {
			t.Fatal(err)
		}
		if h.sys.onUserlandHost() || h.sys.manager().kind() != svcSystemd {
			t.Fatalf("systemd 在运行时不能走看护，得到 %v", h.sys.manager().kind())
		}
	})
	t.Run("OpenWrt：用 procd", func(t *testing.T) {
		h, _ := newProcdHost(t, 0)
		if h.sys.onUserlandHost() || h.sys.manager().kind() != svcProcd {
			t.Fatalf("OpenWrt 应走 procd，得到 %v", h.sys.manager().kind())
		}
	})
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		t.Run("容器（"+marker+"）：保持原来的报错", func(t *testing.T) {
			h := plain(t)
			if err := os.MkdirAll(filepath.Dir(h.sys.p(marker)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(h.sys.p(marker), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if h.sys.onUserlandHost() || h.sys.manager().kind() != svcSystemd {
				t.Fatalf("容器里不能走看护，得到 %v", h.sys.manager().kind())
			}
		})
	}
	t.Run("macOS 不受影响", func(t *testing.T) {
		h := newFakeHost(t, "darwin", 0)
		if h.sys.onUserlandHost() || h.sys.manager().kind() != svcLaunchd {
			t.Fatalf("macOS 应走 launchd，得到 %v", h.sys.manager().kind())
		}
	})
}

func TestUserlandScopes(t *testing.T) {
	t.Run("root 的系统级位置", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		sc, err := h.sys.scopeFor(false)
		if err != nil || sc.user || sc.binDir != "/usr/local/bin" || sc.unitPath != ulSystemAgent ||
			sc.holderUnitPath != ulSystemHolder || sc.stateDir != ulSystemState || sc.autostartPath != ulSystemDesk {
			t.Fatalf("root 的系统级位置不对: %+v %v", sc, err)
		}
		if got, ok := h.sys.systemScope(); !ok || !sameScope(got, sc) {
			t.Fatalf("systemScope 应与 root 的 scopeFor 一致: %+v %v", got, ok)
		}
	})
	t.Run("--user 的位置遵循 XDG 默认值", func(t *testing.T) {
		h, _ := newUserlandHost(t, 1000)
		sc, err := h.sys.scopeFor(true)
		if err != nil || !sc.user || sc.binDir != "/home/alice/.local/bin" || sc.unitPath != ulUserAgent ||
			sc.holderUnitPath != ulUserHolder || sc.stateDir != ulUserState || sc.autostartPath != ulUserDesktop {
			t.Fatalf("用户级位置不对: %+v %v", sc, err)
		}
	})
	t.Run("普通用户不带 --user：要管理员权限，提示里不提 linger", func(t *testing.T) {
		h, _ := newUserlandHost(t, 1000)
		_, err := h.sys.scopeFor(false)
		if !errors.Is(err, errNeedRootUserland) {
			t.Fatalf("应提示需要管理员权限: %v", err)
		}
		if strings.Contains(err.Error(), "linger") {
			t.Errorf("这台主机没有 systemd，提示里不应出现 linger: %v", err)
		}
	})
	t.Run("没有主目录", func(t *testing.T) {
		h, _ := newUserlandHost(t, 1000)
		h.sys.home = ""
		if _, err := h.sys.scopeFor(true); err == nil {
			t.Fatal("没有主目录时不能装用户级服务")
		}
	})
	t.Run("root 的自启文件固定在 root 的主目录，不跟着 sudo 保留下来的 HOME 走", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		h.sys.root = "" // 生产形态：用真实的 root 主目录
		got := h.sys.userlandSystemScope().autostartPath
		if !strings.HasSuffix(got, "/.config/autostart/"+userlandDesktopFile) || strings.HasPrefix(got, "/home/alice") {
			t.Fatalf("系统级自启文件位置不对: %s", got)
		}
	})
}

// sameScope 逐项比较（serviceScope 含切片，不能直接 ==）。
func sameScope(a, b serviceScope) bool {
	return a.user == b.user && a.binDir == b.binDir && a.unitPath == b.unitPath && a.holderUnitPath == b.holderUnitPath &&
		a.stateDir == b.stateDir && a.autostartPath == b.autostartPath
}

// ---------- 安装 ----------

func TestInstallUserlandUserScope(t *testing.T) {
	h, sim := newUserlandHost(t, 1000)
	res, env, cfg := ulInstall(t, h, common{user: true})

	if res.BinPath != ulUserBin || res.UnitPath != ulUserAgent || !res.WithHolder || res.HolderUnitPath != ulUserHolder || !res.User {
		t.Fatalf("安装结果不对: %+v", res)
	}
	if !h.exists(ulUserBin) {
		t.Fatal("二进制应装到用户目录")
	}

	am := ulManifest(t, h, ulUserAgent)
	if am.Name != supervise.NameAgent || am.StateDir != ulUserState || am.DataDir != cfg.dataDir ||
		len(am.Argv) < 2 || am.Argv[0] != ulUserBin || am.Argv[1] != "run" {
		t.Fatalf("Agent 清单不对: %+v", am)
	}
	hm := ulManifest(t, h, ulUserHolder)
	if hm.Name != supervise.NameHolder || hm.StateDir != ulUserState || len(hm.Argv) < 2 || hm.Argv[0] != ulUserBin || hm.Argv[1] != "holder" {
		t.Fatalf("守护进程清单不对: %+v", hm)
	}
	if st, _ := os.Stat(h.sys.p(ulUserAgent)); st.Mode().Perm() != 0o644 {
		t.Errorf("清单权限 = %o", st.Mode().Perm())
	}

	// 先让会话守护进程就位（已在运行的原样保留），再启动 / 重启 Agent 的看护；不碰 systemctl / loginctl。
	want := []string{
		ulUserBin + " supervise up --keep --manifest " + ulUserHolder,
		ulUserBin + " supervise up --manifest " + ulUserAgent,
	}
	if !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对:\n got %v\nwant %v", h.cmds, want)
	}
	if res.Linger != lingerNA {
		t.Errorf("没有 systemd，不应处理 linger: %q", res.Linger)
	}
	if len(sim.running) != 2 {
		t.Errorf("两个服务都应被看护着运行: %v", sim.running)
	}

	// 桌面登录自启文件：同一份清单、--keep（不打断已经在跑的服务）、带我们的记号。
	desk := h.read(t, ulUserDesktop)
	for _, w := range []string{
		"Exec=" + ulUserBin + " supervise up --keep --manifest " + ulUserHolder + " --manifest " + ulUserAgent + "\n",
		"[Desktop Entry]\n", "Type=Application\n", "NoDisplay=true\n", userlandManagedKey + "\n",
	} {
		if !strings.Contains(desk, w) {
			t.Errorf("自启文件缺少 %q:\n%s", w, desk)
		}
	}
	if res.AutostartPath != ulUserDesktop || res.AutostartErr != "" {
		t.Errorf("自启文件结果不对: %q %q", res.AutostartPath, res.AutostartErr)
	}
	if !strings.Contains(env.Stdout.(*syncBuffer).String(), "没有在运行的 systemd") {
		t.Errorf("应明说为什么改用看护:\n%s", env.Stdout.(*syncBuffer).String())
	}
}

func TestInstallUserlandSystemScope(t *testing.T) {
	h, _ := newUserlandHost(t, 0)
	res, _, _ := ulInstall(t, h, common{})
	if res.BinPath != ulSystemBin || res.UnitPath != ulSystemAgent || res.HolderUnitPath != ulSystemHolder || res.User {
		t.Fatalf("安装结果不对: %+v", res)
	}
	if m := ulManifest(t, h, ulSystemAgent); m.StateDir != ulSystemState {
		t.Fatalf("系统级状态目录不对: %+v", m)
	}
	want := []string{
		ulSystemBin + " supervise up --keep --manifest " + ulSystemHolder,
		ulSystemBin + " supervise up --manifest " + ulSystemAgent,
	}
	if !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对:\n got %v\nwant %v", h.cmds, want)
	}
	if desk := h.read(t, ulSystemDesk); !strings.Contains(desk, "Exec="+ulSystemBin+" supervise up --keep --manifest "+ulSystemHolder+" --manifest "+ulSystemAgent+"\n") {
		t.Errorf("系统级自启文件不对:\n%s", desk)
	}
}

func TestInstallUserlandNeedsRootWithoutUserFlag(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	cc, cfg := procdConfig(t, common{})
	if _, err := doInstall(testEnv(t), cc, cfg, h.sys); !errors.Is(err, errNeedRootUserland) {
		t.Fatalf("应提示需要管理员权限: %v", err)
	}
	if len(h.cmds) != 0 || h.exists(ulUserBin) {
		t.Fatal("被拒绝时不应有任何副作用")
	}
}

func TestInstallUserlandEmbeddedHolder(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	res, _, _ := ulInstall(t, h, common{user: true, holderMode: "embedded"})
	if res.WithHolder || h.exists(ulUserHolder) {
		t.Fatalf("内嵌模式不应有守护进程清单: %+v", res)
	}
	if want := []string{ulUserBin + " supervise up --manifest " + ulUserAgent}; !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对: %v", h.cmds)
	}
	if desk := h.read(t, ulUserDesktop); strings.Contains(desk, "holder") {
		t.Errorf("内嵌模式的自启文件里不应有守护进程:\n%s", desk)
	}
}

// 主程序子命令形态（relaymesh agent …）：调用 supervise 要带上前缀参数，清单里的命令行也带着它。
func TestInstallUserlandMainProgramForm(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	cc, cfg := procdConfig(t, common{user: true})
	env := testEnv(t)
	env.ServiceArgs = []string{"agent"}
	if _, err := doInstall(env, cc, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	bin := "/home/alice/.local/bin/relaymesh"
	if m := ulManifest(t, h, ulUserAgent); m.Argv[0] != bin || m.Argv[1] != "agent" || m.Argv[2] != "run" {
		t.Fatalf("清单里的命令行应带前缀参数: %v", m.Argv)
	}
	want := []string{
		bin + " agent supervise up --keep --manifest " + ulUserHolder,
		bin + " agent supervise up --manifest " + ulUserAgent,
	}
	if !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对:\n got %v\nwant %v", h.cmds, want)
	}
	if desk := h.read(t, ulUserDesktop); !strings.Contains(desk, "Exec="+bin+" agent supervise up --keep ") {
		t.Errorf("自启文件里也要带前缀参数:\n%s", desk)
	}
}

func TestInstallUserlandReinstallRestartsAgentButKeepsHolder(t *testing.T) {
	h, sim := newUserlandHost(t, 1000)
	ulInstall(t, h, common{user: true})
	holderPID, agentPID := sim.running[supervise.NameHolder], sim.running[supervise.NameAgent]
	h.cmds = nil

	// 换一个服务端地址重装：Agent 的清单变了、要重启；守护进程的清单也变了，但不能被重启（那会结束里面的会话）。
	res, _, _ := ulInstall(t, h, common{user: true, server: "https://other.example.com"})
	if sim.running[supervise.NameHolder] != holderPID {
		t.Errorf("会话守护进程不应被重启: pid %d → %d", holderPID, sim.running[supervise.NameHolder])
	}
	if sim.running[supervise.NameAgent] == agentPID {
		t.Errorf("Agent 应被重新拉起以使用新配置: pid 仍是 %d", agentPID)
	}
	if !strings.Contains(h.read(t, ulUserAgent), "other.example.com") {
		t.Error("Agent 清单应更新为新的服务端地址")
	}
	if sim.spawns[supervise.NameHolder] != 1 {
		t.Errorf("守护进程只应被拉起一次: %d", sim.spawns[supervise.NameHolder])
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "没有自动重启") {
		t.Errorf("守护进程的配置变了但没有重启，应当提示: %v", res.Notes)
	}
}

func TestInstallUserlandRollsBackFreshInstall(t *testing.T) {
	h, sim := newUserlandHost(t, 1000)
	h.runErr[ulUserBin+" supervise up --manifest "+ulUserAgent] = errors.New("看护起不来")
	h.runOut[ulUserBin+" supervise up --manifest "+ulUserAgent] = "log: /x"
	cc, cfg := procdConfig(t, common{user: true})
	_, err := doInstall(testEnv(t), cc, cfg, h.sys)
	if err == nil || !strings.Contains(err.Error(), "看护起不来") || !strings.Contains(err.Error(), "supervise up") {
		t.Fatalf("应把失败的命令与原因带回来: %v", err)
	}
	if h.exists(ulUserAgent) || h.exists(ulUserHolder) {
		t.Error("全新安装失败时清单应被撤销")
	}
	if h.exists(ulUserDesktop) {
		t.Error("失败时不应留下自启文件（自启文件在服务起来之后才写）")
	}
	// 这次新拉起的守护进程要被停掉：按名字与状态目录停（清单此时已经没有了）。
	if want := []string{supervise.NameAgent, supervise.NameHolder}; !slices.Equal(sim.stopped, want) {
		t.Errorf("应停掉本次新装的看护: %v", sim.stopped)
	}
	if !containsCmd(h.cmds, ulUserBin+" supervise stop --name holder --state-dir "+ulUserState) {
		t.Errorf("停止命令要带状态目录: %v", h.cmds)
	}
	if len(sim.running) != 0 {
		t.Errorf("回滚之后不应有服务在运行: %v", sim.running)
	}
}

func TestInstallUserlandFailedReinstallKeepsThePreviousInstall(t *testing.T) {
	h, sim := newUserlandHost(t, 1000)
	ulInstall(t, h, common{user: true})
	agentBefore, holderBefore := h.read(t, ulUserAgent), h.read(t, ulUserHolder)
	deskBefore := h.read(t, ulUserDesktop)
	h.cmds, sim.stopped = nil, nil

	h.runErr[ulUserBin+" supervise up --manifest "+ulUserAgent] = errors.New("重启失败")
	cc, cfg := procdConfig(t, common{user: true, server: "https://other.example.com"})
	if _, err := doInstall(testEnv(t), cc, cfg, h.sys); err == nil {
		t.Fatal("应当失败")
	}
	if got := h.read(t, ulUserAgent); got != agentBefore {
		t.Errorf("Agent 清单应还原为安装前的内容:\n%s", got)
	}
	if got := h.read(t, ulUserHolder); got != holderBefore {
		t.Errorf("守护进程清单应还原为安装前的内容:\n%s", got)
	}
	if got := h.read(t, ulUserDesktop); got != deskBefore {
		t.Error("自启文件应保持原样")
	}
	if len(sim.stopped) != 0 {
		t.Errorf("原本就装着的服务不能被停掉: %v", sim.stopped)
	}
}

// ---------- 卸载 ----------

func TestUninstallUserlandCleansEverythingWeWrote(t *testing.T) {
	h, sim := newUserlandHost(t, 1000)
	res, env, cfg := ulInstall(t, h, common{user: true})
	// 看护运行过会在状态目录里留下这些文件。
	if err := os.MkdirAll(h.sys.p(ulUserState), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"agent.lock", "agent.state.json", "agent.log", "agent.log.1", "holder.lock", "holder.child.json", "agent.start.err"} {
		if err := os.WriteFile(h.sys.p(filepath.Join(ulUserState, f)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.cmds, sim.stopped = nil, nil

	cc := common{user: true}
	out, err := doUninstall(env, cc, false, cfg, h.sys)
	if err != nil {
		t.Fatal(err)
	}
	// 先停 Agent 再停守护进程（守护进程停止时会话随之结束，那是卸载的预期结果）。
	want := []string{
		ulUserBin + " supervise stop --name agent --state-dir " + ulUserState,
		ulUserBin + " supervise stop --name holder --state-dir " + ulUserState,
	}
	if !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对:\n got %v\nwant %v", h.cmds, want)
	}
	for _, p := range []string{ulUserAgent, ulUserHolder, ulUserDesktop, res.BinPath,
		filepath.Join(ulUserState, "agent.log"), filepath.Join(ulUserState, "agent.start.err"), filepath.Join(ulUserState, "holder.lock")} {
		if h.exists(p) {
			t.Errorf("%s 应被清理", p)
		}
	}
	for _, d := range []string{ulUserState, filepath.Dir(ulUserState), filepath.Dir(ulUserAgent), "/home/alice/.config/relaymesh"} {
		if h.exists(d) {
			t.Errorf("清空之后目录 %s 应一并移除", d)
		}
	}
	if !out.Found || !slices.Contains(out.Removed, ulUserDesktop) || !slices.Contains(out.Removed, ulUserAgent) {
		t.Errorf("卸载结果应列出被清理的文件: %+v", out)
	}
}

// 状态目录的上一级（~/.local/state/relaymesh）若还放着别的东西，只清我们自己那一层，上一级原样保留。
func TestUninstallUserlandKeepsTheStateParentWhenItIsNotEmpty(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	_, cfg := procdConfig(t, common{user: true})
	other := filepath.Join(filepath.Dir(ulUserState), "other.txt")
	if err := os.MkdirAll(h.sys.p(ulUserState), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.sys.p(other), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.sys.p(filepath.Join(ulUserState, "agent.log")), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := doUninstall(testEnv(t), common{user: true}, false, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	if h.exists(ulUserState) {
		t.Error("我们自己的状态目录清空之后应移除")
	}
	if !h.exists(other) || !h.exists(filepath.Dir(ulUserState)) {
		t.Error("上一级目录里别人的文件与目录不能删")
	}
}

func TestUninstallUserlandKeepsFilesThatAreNotOurs(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	cfgc, cfg := procdConfig(t, common{user: true})
	_ = cfgc
	// 使用者自己写的同名自启文件（没有我们的记号）、以及状态目录里别人放的文件：都不能删。
	mine := "[Desktop Entry]\nType=Application\nName=mine\nExec=/bin/true\n"
	if err := os.MkdirAll(filepath.Dir(h.sys.p(ulUserDesktop)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.sys.p(ulUserDesktop), []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.sys.p(ulUserState), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.sys.p(filepath.Join(ulUserState, "notes.txt")), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := doUninstall(testEnv(t), common{user: true}, false, cfg, h.sys)
	if err != nil {
		t.Fatal(err)
	}
	if h.read(t, ulUserDesktop) != mine {
		t.Error("没有我们记号的自启文件不能删")
	}
	if !h.exists(filepath.Join(ulUserState, "notes.txt")) || !h.exists(ulUserState) {
		t.Error("状态目录里别人的文件与目录不能删")
	}
	if out.Found {
		t.Errorf("什么都没装过，不应报告找到了服务: %+v", out)
	}
}

// 上一次卸载中途失败留下的自启文件，再卸载一次要能清掉（它指向不存在的程序，每次登录都会报错）。
func TestUninstallUserlandCleansLeftoverAutostartWithoutManifests(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	_, env, cfg := ulInstall(t, h, common{user: true})
	for _, p := range []string{ulUserAgent, ulUserHolder} {
		if err := os.Remove(h.sys.p(p)); err != nil {
			t.Fatal(err)
		}
	}
	out, err := doUninstall(env, common{user: true}, false, cfg, h.sys)
	if err != nil {
		t.Fatal(err)
	}
	if h.exists(ulUserDesktop) || !slices.Contains(out.Removed, ulUserDesktop) || !out.Found {
		t.Errorf("残留的自启文件应被清掉: %+v", out)
	}
}

// 清单坏了也要能把看护停掉：状态目录退回这个范围的默认位置。
func TestUninstallUserlandStopsEvenWhenManifestIsCorrupt(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	_, env, cfg := ulInstall(t, h, common{user: true})
	if err := os.WriteFile(h.sys.p(ulUserAgent), []byte("{坏了"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.cmds = nil
	if _, err := doUninstall(env, common{user: true}, false, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	if !containsCmd(h.cmds, ulUserBin+" supervise stop --name agent --state-dir "+ulUserState) {
		t.Errorf("清单坏了也要按默认状态目录停掉看护: %v", h.cmds)
	}
}

// ---------- 升级 ----------

func TestUpgradeUserlandReplacesBinaryAndRestartsOnlyTheAgent(t *testing.T) {
	h, sim := newUserlandHost(t, 1000)
	_, env, cfg := ulInstall(t, h, common{user: true})
	agentManifest, holderManifest := h.read(t, ulUserAgent), h.read(t, ulUserHolder)
	holderPID, agentPID := sim.running[supervise.NameHolder], sim.running[supervise.NameAgent]
	h.cmds = nil
	useNewAgent(t, h)

	res, err := doUpgrade(env, h.sys, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.read(t, ulUserBin); got != newAgentBody {
		t.Fatalf("可执行文件应换成新版本: %q", got)
	}
	// 不改清单、不碰守护进程，只让 Agent 的看护重启它看护的程序。
	if h.read(t, ulUserAgent) != agentManifest || h.read(t, ulUserHolder) != holderManifest {
		t.Error("升级不应改动清单")
	}
	if want := []string{ulUserBin + " supervise up --manifest " + ulUserAgent}; !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对: %v", h.cmds)
	}
	if sim.running[supervise.NameHolder] != holderPID || sim.running[supervise.NameAgent] == agentPID {
		t.Errorf("只应重启 Agent: 守护进程 %d → %d，Agent %d → %d", holderPID, sim.running[supervise.NameHolder], agentPID, sim.running[supervise.NameAgent])
	}
	if res.ServiceDataDir != cfg.dataDir {
		t.Errorf("数据目录应取自清单: %q（想要 %q）", res.ServiceDataDir, cfg.dataDir)
	}
	if !res.HolderUnit || res.UnitPath != ulUserAgent {
		t.Errorf("升级结果不对: %+v", res)
	}
	// 模拟器没有写看护的状态文件，所以看到的是「未运行」：升级之后的自检要如实说出来并指向日志。
	if len(res.Notes) == 0 || !strings.Contains(strings.Join(res.Notes, "\n"), ulUserState+"/agent.log") {
		t.Errorf("没在运行时应提示查看日志: %v", res.Notes)
	}
}

func TestUpgradeUserlandStartsAStoppedSupervisor(t *testing.T) {
	h, sim := newUserlandHost(t, 1000)
	_, env, _ := ulInstall(t, h, common{user: true})
	delete(sim.running, supervise.NameAgent) // 重启之后还没有登录桌面：看护没有起来
	useNewAgent(t, h)
	if _, err := doUpgrade(env, h.sys, true); err != nil {
		t.Fatal(err)
	}
	if _, on := sim.running[supervise.NameAgent]; !on {
		t.Error("升级时看护没在运行，up 应当把它启动起来")
	}
}

func TestUpgradeUserlandRefusesWhenManifestPointsElsewhere(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	_, env, _ := ulInstall(t, h, common{user: true})
	m := ulManifest(t, h, ulUserAgent)
	m.Argv[0] = "/opt/elsewhere/relaymesh-agent"
	raw, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.sys.p(ulUserAgent), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	useNewAgent(t, h)
	if _, err := doUpgrade(env, h.sys, true); err == nil || !strings.Contains(err.Error(), "引用的程序路径不是") {
		t.Fatalf("清单没有指向要替换的程序时应拒绝升级: %v", err)
	}
	if got := h.read(t, ulUserBin); got != oldAgentBody {
		t.Error("拒绝时不应改动已安装的程序")
	}
}

// ---------- 自动升级与 Web 一键升级：平台限制，如实告知 ----------

func TestUserlandSelfUpgradeIsBlockedWithAnHonestReason(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	if err := (userlandMgr{}).selfUpgradeBlocker(); !errors.Is(err, errUserlandNoSelf) || !isPlatformNoSelf(err) {
		t.Fatalf("selfUpgradeBlocker: %v", err)
	}
	if err := autoUpgradePlatformError(h.sys, ""); !errors.Is(err, errUserlandNoSelf) {
		t.Fatalf("自动升级应被拦下: %v", err)
	}
	if _, err := doWebUpgrade(h.sys, "on", t.TempDir(), true); !errors.Is(err, errUserlandNoSelf) {
		t.Fatalf("Web 一键升级应被拦下: %v", err)
	}
	if !strings.Contains(errUserlandNoSelf.Error(), "没有 systemd") || !strings.Contains(errUserlandNoSelf.Error(), "upgrade") {
		t.Errorf("原因要说清楚、并指出手动升级的出路: %v", errUserlandNoSelf)
	}
	if isPlatformNoSelf(errors.New("别的错误")) {
		t.Error("别的错误不是平台限制")
	}
}

func TestAutoUpgradeStatusMarksUserlandAsUnsupported(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	ulInstall(t, h, common{user: true})
	res, err := doAutoUpgrade(h.sys, "status", "", t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Capable || !strings.Contains(res.Unsupported, "没有 systemd") {
		t.Errorf("status 应说明这是平台限制: %+v", res)
	}
}

// 安装时请求了 --auto-upgrade：平台限制不算安装失败（退出码保持 0），只提示。
func TestInstallUserlandWithAutoUpgradeIsNotAFailure(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	_, env, cfg := ulInstall(t, h, common{user: true})
	if ok := enableAutoUpgradeAfterInstall(env, h.sys, autoUpgradeOpts{Mode: "notify"}, cfg.dataDir, true); !ok {
		t.Error("平台限制不应让安装以非零退出码收场")
	}
	if out := env.Stdout.(*syncBuffer).String(); !strings.Contains(out, "没有开启自动升级") || !strings.Contains(out, "没有 systemd") {
		t.Errorf("应如实说明没有开启自动升级的原因:\n%s", out)
	}
}

func TestUserlandHolderRenewAndUpdaterAreNotOffered(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	if err := holderRenewPlatformError(h.sys); err == nil || !strings.Contains(err.Error(), "没有 systemd") {
		t.Fatalf("守护进程自动换新应说明平台不支持: %v", err)
	}
	if got, ok := h.sys.manager().(extraManager); !ok || got == nil {
		t.Error("userland 应实现 extraManager")
	}
}

// ---------- 状态与说明 ----------

func TestReportServiceUserland(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	ulInstall(t, h, common{user: true})
	env := testEnv(t)
	reportService(env, h.sys)
	out := env.Stdout.(*syncBuffer).String()
	for _, w := range []string{
		"用户服务 : 已安装（" + ulUserAgent + "），状态 未运行 · 已设桌面登录自启",
		"会话守护进程 : 已安装（" + ulUserHolder + "），状态 未运行",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("status 输出缺少 %q:\n%s", w, out)
		}
	}
	// 自启文件被删掉之后如实说没有设。
	if err := os.Remove(h.sys.p(ulUserDesktop)); err != nil {
		t.Fatal(err)
	}
	env = testEnv(t)
	reportService(env, h.sys)
	if out := env.Stdout.(*syncBuffer).String(); !strings.Contains(out, "没有设桌面登录自启") {
		t.Errorf("没有自启文件时应如实说明:\n%s", out)
	}
}

func TestUserlandFooterTellsHowToOperateAndHowToAutostart(t *testing.T) {
	t.Run("用户级", func(t *testing.T) {
		h, _ := newUserlandHost(t, 1000)
		res, env, _ := ulInstall(t, h, common{user: true})
		sc, _ := h.sys.scopeFor(true)
		out := &syncBuffer{}
		env.Stdout = out
		userlandMgr{}.installFooter(env, res, sc)
		got := out.String()
		for _, w := range []string{
			"tail -n 100 -f " + ulUserState + "/agent.log",
			"relaymesh-agent supervise {status|restart|stop}",
			"桌面登录自启: " + ulUserDesktop,
			"@reboot " + ulUserBin + " supervise up --keep --manifest " + ulUserHolder + " --manifest " + ulUserAgent,
			"暂不支持自动升级和 Web 一键升级",
			ulUserState + "/holder.log",
		} {
			if !strings.Contains(got, w) {
				t.Errorf("安装说明缺少 %q:\n%s", w, got)
			}
		}
		if strings.Contains(got, "rc.local") {
			t.Errorf("用户级安装不该建议改 /etc/rc.local:\n%s", got)
		}
		if strings.Contains(got, "Android") {
			t.Errorf("没有 Android 迹象时不该提 Android:\n%s", got)
		}
	})
	t.Run("系统级多一条 rc.local 的提示", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		res, env, _ := ulInstall(t, h, common{})
		sc, _ := h.sys.scopeFor(false)
		out := &syncBuffer{}
		env.Stdout = out
		userlandMgr{}.installFooter(env, res, sc)
		if got := out.String(); !strings.Contains(got, "/etc/rc.local") || !strings.Contains(got, "@reboot "+ulSystemBin+" supervise up --keep") {
			t.Errorf("系统级安装应给出 rc.local 与 crontab 两种提示:\n%s", got)
		}
	})
	t.Run("自启文件没写成：如实说，并给出手动命令", func(t *testing.T) {
		h, _ := newUserlandHost(t, 1000)
		// 自启目录的位置被一个普通文件占着：写不进去，但服务照常装好。
		if err := os.MkdirAll(h.sys.p("/home/alice/.config"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.sys.p("/home/alice/.config/autostart"), []byte("占位"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, env, _ := ulInstall(t, h, common{user: true})
		if res.AutostartPath != "" || res.AutostartErr == "" {
			t.Fatalf("应记下自启文件写失败的原因: %+v", res)
		}
		if !h.exists(ulUserAgent) || len(h.cmds) != 2 {
			t.Fatalf("自启文件写不成不能让安装失败: %v", h.cmds)
		}
		sc, _ := h.sys.scopeFor(true)
		out := &syncBuffer{}
		env.Stdout = out
		userlandMgr{}.installFooter(env, res, sc)
		if got := out.String(); !strings.Contains(got, "没能写入桌面登录自启文件") || !strings.Contains(got, "supervise up") {
			t.Errorf("应提示手动命令:\n%s", got)
		}
	})
	t.Run("看起来是 Android 上的 Linux 环境时多提示一条", func(t *testing.T) {
		h, _ := newUserlandHost(t, 1000)
		if err := os.MkdirAll(h.sys.p("/proc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.sys.p("/proc/version"), []byte("Linux version 5.10.43-android12-9-g1 (build@host)\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !userlandOnAndroid(h.sys) {
			t.Fatal("内核版本里带 android 应识别为 Android")
		}
		if userlandOnAndroid(sysOps{root: t.TempDir()}) {
			t.Fatal("没有迹象时不应识别为 Android")
		}
	})
}

// ---------- 安装输出的措辞（#358，据 DroidDeck 真机日志） ----------

// 请求了 --auto-upgrade：⚠ 那一行已经说过「暂不支持自动升级和 Web 一键升级」，页脚不再重复同一句，只讲怎么手动升级；
// 没请求时页脚照旧说一遍（那是使用者唯一能看到这条限制的地方）。
func TestInstallFooterDoesNotRepeatUnsupportedAutoUpgrade(t *testing.T) {
	const unsupported = "暂不支持自动升级和 Web 一键升级"
	run := func(t *testing.T, autoMode string) string {
		t.Helper()
		h, _ := newUserlandHost(t, 1000)
		res, env, cfg := ulInstall(t, h, common{user: true})
		out := &syncBuffer{}
		env.Stdout = out
		opts := autoUpgradeOpts{Mode: autoMode}
		if autoMode != "" {
			if ok := enableAutoUpgradeAfterInstall(env, h.sys, opts, cfg.dataDir, true); !ok {
				t.Fatal("平台限制不应让安装以非零退出码收场")
			}
		}
		printInstallFooter(env, h.sys, common{user: true}, res, opts)
		return out.String()
	}
	for _, mode := range []string{"notify", "silent"} {
		t.Run("请求了自动升级（"+mode+"）：整个输出只说一遍，页脚只讲手动升级", func(t *testing.T) {
			got := run(t, mode)
			if n := strings.Count(got, unsupported); n != 1 {
				t.Errorf("「%s」应只出现一次（⚠ 那一行），实际 %d 次:\n%s", unsupported, n, got)
			}
			for _, w := range []string{"⚠ 服务已经装好并在运行，但没有开启自动升级", "升级时在主机上重新执行 Web「升级窗口」给出的命令"} {
				if !strings.Contains(got, w) {
					t.Errorf("应保留 %q:\n%s", w, got)
				}
			}
		})
	}
	t.Run("没请求自动升级：页脚照旧说明这条限制", func(t *testing.T) {
		got := run(t, "")
		if n := strings.Count(got, unsupported); n != 1 || strings.Contains(got, "⚠") {
			t.Errorf("没有 ⚠ 时页脚应把限制说明一次（实际 %d 次）:\n%s", n, got)
		}
	})
}

// 预检行在安装之前就打印，只能说「一定成立」的事：崩溃自动拉起。桌面登录自启要看有没有桌面、自启文件有没有写成，
// 那是安装结尾的页脚才知道的，预检行不得提前承诺。
func TestUserlandPreflightDoesNotPromiseDesktopAutostart(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	_, env, _ := ulInstall(t, h, common{user: true})
	got := env.Stdout.(*syncBuffer).String()
	if !strings.Contains(got, "崩溃自动拉起") || !strings.Contains(got, "看安装结尾的说明") {
		t.Errorf("预检行应说明崩溃自动拉起，并把自启情况指向安装结尾的说明:\n%s", got)
	}
	if strings.Contains(got, "桌面登录时自启") {
		t.Errorf("预检行不该在安装之前就承诺「桌面登录时自启」:\n%s", got)
	}
}

// Android 上的 Linux 环境通常没有 init、没有 cron 守护进程：页脚不能把 crontab @reboot / rc.local 当成肯定有效的开机方式，
// 要先给「放进启动这个环境的脚本里」的那条命令，再把 cron / rc.local 附上并说明「可能不会运行」。其他环境保持原来的说法。
func TestUserlandFooterOnAndroidDoesNotPromiseCronOrRcLocal(t *testing.T) {
	// footer 返回页脚全文，以及其中 @reboot 那一行里的命令（页脚用的就是这一条，测试不自己重算）。
	footer := func(t *testing.T, euid int, user bool) (string, string) {
		t.Helper()
		h, _ := newUserlandHost(t, euid)
		res, env, _ := ulInstall(t, h, common{user: user})
		sc, _ := h.sys.scopeFor(user)
		out := &syncBuffer{}
		env.Stdout = out
		userlandMgr{}.installFooter(env, res, sc)
		got := out.String()
		for _, line := range strings.Split(got, "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "@reboot "); ok {
				return got, rest
			}
		}
		t.Fatalf("页脚里没有 @reboot 那一行:\n%s", got)
		return got, ""
	}
	t.Run("Android：先给放进启动脚本的命令，cron / rc.local 标明可能不会运行", func(t *testing.T) {
		t.Setenv("ANDROID_ROOT", "/system")
		for _, c := range []struct {
			name  string
			euid  int
			user  bool
			wantR bool // 是否应出现 rc.local
		}{{"系统级（root，DroidDeck 的常见情形）", 0, false, true}, {"用户级", 1000, true, false}} {
			got, up := footer(t, c.euid, c.user)
			scriptAt := strings.Index(got, "放进启动这个环境的脚本里")
			tryAt := strings.Index(got, "仍想试试 cron / rc.local 的话")
			cmdAt := strings.Index(got, "    "+up+"\n")
			if scriptAt < 0 || tryAt < 0 || cmdAt < scriptAt || cmdAt > tryAt {
				t.Errorf("%s：应先给「放进启动这个环境的脚本里」的命令（%q），再附 cron / rc.local:\n%s", c.name, up, got)
			}
			if !strings.Contains(got, "可能不会运行") || !strings.Contains(got, "@reboot "+up) {
				t.Errorf("%s：应说明 cron / rc.local 可能不会运行，并仍然给出 @reboot 一行:\n%s", c.name, got)
			}
			if has := strings.Contains(got, "/etc/rc.local"); has != c.wantR {
				t.Errorf("%s：rc.local 提示出现与否应为 %v:\n%s", c.name, c.wantR, got)
			}
			if strings.Contains(got, "没有桌面环境、或想在开机时就运行") {
				t.Errorf("%s：Android 上不该用通用的「加进开机启动」说法:\n%s", c.name, got)
			}
		}
	})
	t.Run("没有 Android 迹象：保持原来的说法", func(t *testing.T) {
		t.Setenv("ANDROID_ROOT", "")
		t.Setenv("ANDROID_DATA", "")
		got, up := footer(t, 1000, true)
		if !strings.Contains(got, "没有桌面环境、或想在开机时就运行") || !strings.Contains(got, "@reboot "+up) {
			t.Errorf("非 Android 应保持原来的开机启动说法:\n%s", got)
		}
		if strings.Contains(got, "可能不会运行") || strings.Contains(got, "启动这个环境的脚本") {
			t.Errorf("非 Android 不该出现 Android 的措辞:\n%s", got)
		}
	})
}

// ---------- 自启文件的写法 ----------

func TestDesktopExecQuote(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"/usr/local/bin/relaymesh-agent", "/usr/local/bin/relaymesh-agent"},
		{"--keep", "--keep"},
		{"/home/a b/bin/x", `"/home/a b/bin/x"`},
		{"100%", "100%%"},
		{`a"b`, `"a\\"b"`},
		{"a$b", `"a\\$b"`},
		{"a`b", "\"a\\\\`b\""},
		{`a\b`, `"a\\\\b"`},
		{"", `""`},
	} {
		if got := desktopExecQuote(c.in); got != c.want {
			t.Errorf("desktopExecQuote(%q) = %s，想要 %s", c.in, got, c.want)
		}
	}
}

func TestRenderUserlandDesktopRejectsNewlines(t *testing.T) {
	sc := serviceScope{binPath: "/bin/x\ny", unitPath: "/a.json", holderUnitPath: "/h.json"}
	if _, err := renderUserlandDesktop(sc, true); err == nil {
		t.Fatal("含换行的参数写进 .desktop 会注入新的键，必须拒绝")
	}
}

func TestUserlandRenderRejectsUnsafeManifests(t *testing.T) {
	m := userlandMgr{}
	sc := serviceScope{stateDir: "/var/lib/x", dataDir: "/data"}
	if _, _, err := m.render([]string{"relative/bin", "run"}, nil, sc, false); err == nil {
		t.Error("命令行第一项必须是绝对路径")
	}
	if _, _, err := m.render([]string{"/bin/x", "run"}, nil, serviceScope{stateDir: "rel"}, false); err == nil {
		t.Error("状态目录必须是绝对路径")
	}
	agent, holder, err := m.render([]string{"/bin/x", "run"}, []string{"/bin/x", "holder", "run"}, sc, true)
	if err != nil || agent == "" || holder == "" {
		t.Fatalf("合法的输入应生成两份清单: %v", err)
	}
	if pm, err := supervise.ParseManifest([]byte(holder)); err != nil || pm.Name != supervise.NameHolder || pm.DataDir != "/data" {
		t.Errorf("守护进程清单不对: %+v %v", pm, err)
	}
}

// ---------- supervise 子命令的目标选择 ----------

func TestSuperviseTargetsFollowTheInstalledServices(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	ulInstall(t, h, common{user: true})

	names := func(ts []superviseTarget) string {
		var out []string
		for _, t := range ts {
			out = append(out, fmt.Sprintf("%s:keep=%v", t.label(), t.keep))
		}
		return strings.Join(out, " ")
	}
	up, err := superviseTargets(h.sys, "up", superviseOpts{})
	if err != nil {
		t.Fatal(err)
	}
	// up：守护进程先就位、并且恒保留（重启它会结束里面的全部会话）；Agent 随 --keep 决定。
	if got := names(up); got != "holder:keep=true agent:keep=false" {
		t.Errorf("up 的目标与顺序不对: %s", got)
	}
	if kept, _ := superviseTargets(h.sys, "up", superviseOpts{keep: true}); names(kept) != "holder:keep=true agent:keep=true" {
		t.Errorf("--keep 应作用于 Agent: %s", names(kept))
	}
	stop, err := superviseTargets(h.sys, "stop", superviseOpts{})
	if err != nil || names(stop) != "agent:keep=false holder:keep=true" {
		t.Errorf("stop 先 Agent 后守护进程: %s %v", names(stop), err)
	}
	if up[0].manifest != h.sys.p(ulUserHolder) || up[0].ref.StateDir != ulUserState {
		t.Errorf("目标应指向已安装的清单: %+v", up[0])
	}

	if _, err := superviseTargets(h.sys, "stop", superviseOpts{manifests: stringList{"/a.json"}, name: "agent"}); err == nil {
		t.Error("--manifest 与 --name 不能同时给")
	}
	if _, err := superviseTargets(h.sys, "up", superviseOpts{name: "agent", stateDir: "/x"}); err == nil {
		t.Error("up 需要清单，不能只给名字")
	}
	if ts, err := superviseTargets(h.sys, "status", superviseOpts{name: "agent", stateDir: "/x"}); err != nil || len(ts) != 1 || ts[0].ref.StateDir != "/x" {
		t.Errorf("status 可以只给名字与状态目录: %+v %v", ts, err)
	}
	if _, err := superviseTargets(h.sys, "status", superviseOpts{name: "../x", stateDir: "/x"}); err == nil {
		t.Error("不合法的名字要拒绝")
	}
}

func TestSuperviseTargetsRefuseHostsNotManagedByTheSupervisor(t *testing.T) {
	h := newFakeHost(t, "linux", 0) // 有 systemd
	if _, err := superviseTargets(h.sys, "status", superviseOpts{}); err == nil || !strings.Contains(err.Error(), "不是由看护管理的") {
		t.Fatalf("systemd 主机上 supervise 子命令不适用: %v", err)
	}
	u, _ := newUserlandHost(t, 1000)
	if _, err := superviseTargets(u.sys, "status", superviseOpts{user: true}); !errors.Is(err, errNothingToUpgrade) {
		t.Fatalf("还没装服务时应提示没有安装: %v", err)
	}
}

// supervise status / stop 对没在运行的看护：状态要如实说「未运行」，退出码非零；stop 则视为已经停了。
func TestSuperviseControlOnIdleServices(t *testing.T) {
	skipUnlessLinux(t, "看护的停止 / 检查只在 Linux 上实现；其它系统一律返回「不支持」")
	h, _ := newUserlandHost(t, 1000)
	ulInstall(t, h, common{user: true})
	// 把清单里的状态目录换成测试自己的临时目录，免得看护的真实检查去碰 /home/alice。
	state := t.TempDir()
	for _, path := range []string{ulUserAgent, ulUserHolder} {
		m := ulManifest(t, h, path)
		m.StateDir = state
		raw, err := m.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.sys.p(path), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := testEnv(t)
	if code := superviseControlWith(env, h.sys, "status", superviseOpts{user: true}); code != 1 {
		t.Errorf("没在运行时 status 的退出码应为 1，得到 %d", code)
	}
	if out := env.Stdout.(*syncBuffer).String(); !strings.Contains(out, "agent：未运行") || !strings.Contains(out, "holder：未运行") {
		t.Errorf("status 输出不对:\n%s", out)
	}
	env = testEnv(t)
	if code := superviseControlWith(env, h.sys, "stop", superviseOpts{user: true}); code != 0 {
		t.Errorf("本来就没在运行时 stop 应成功，得到 %d", code)
	}
	if out := env.Stdout.(*syncBuffer).String(); !strings.Contains(out, "本来就没在运行") {
		t.Errorf("stop 输出不对:\n%s", out)
	}
}
