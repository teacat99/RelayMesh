//go:build !windows

// OpenWrt 系固件（procd）服务管理器的测试。
//
// 沿用安装测试的假根目录与假命令执行器，再加一个很小的「procd 模拟器」：init 脚本的 enable / start / restart / stop
// 与 ubus 查询之间有真实的因果关系（开机自启链接、运行中的 pid、脚本必须存在且可执行才能被调用），
// 这样断言的是「服务最终处于什么状态」，而不只是「发出了哪些命令」。

package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

const (
	procdAgentScript  = "/etc/init.d/relaymesh-agent"
	procdHolderScript = "/etc/init.d/relaymesh-holder"
	procdAgentBin     = "/usr/local/bin/relaymesh-agent"
)

var (
	procdStartRe = regexp.MustCompile(`(?m)^START=(\d+)$`)
	procdStopRe  = regexp.MustCompile(`(?m)^STOP=(\d+)$`)
	procdNameRe  = regexp.MustCompile(`"name":"([^"]+)"`)

	// realProcdRAMDirs 是生产代码里内存盘目录的真实名单；newProcdHost 会把 procdRAMDirs 清空（测试的临时目录就在 /tmp 下），
	// 要验证内存盘判断本身的用例从这里取回真实名单，而不是在测试里再抄一份。
	realProcdRAMDirs = slices.Clone(procdRAMDirs)
)

// procdSim 模拟 procd 与 init 脚本的行为。
type procdSim struct {
	t       *testing.T
	h       *fakeHost
	running map[string]int // 服务名 → pid；在表里就是运行中
	// registered 是 procd 里登记着的服务条目。与真机一致：start 登记；init 脚本的 stop 与 `ubus call service delete`
	// 都会注销；服务的进程自己退出（一次性服务跑完）只是实例没了，条目还在（见 exited）。
	registered map[string]bool
	noStart    bool // 为真时 start / restart 不会让服务跑起来（模拟换上去就崩的新版本）
	nextPID    int
}

// exited 模拟服务的进程自己退出了（一次性服务跑完）：实例没了，procd 里的条目还在。
func (p *procdSim) exited(svc string) { delete(p.running, svc) }

// newProcdHost 造一台 OpenWrt 主机：没有 systemd，有 openwrt_release / rc.common / procd。
func newProcdHost(t *testing.T, euid int) (*fakeHost, *procdSim) {
	t.Helper()
	// 内存盘判断不适用于测试：测试的临时目录就在 /tmp 下（专门的用例会把它还原）。
	oldDirs := procdRAMDirs
	procdRAMDirs = nil
	t.Cleanup(func() { procdRAMDirs = oldDirs })

	h := newFakeHost(t, "linux", euid)
	h.sys.sleep = func(time.Duration) {}
	h.sys.home = "/root"
	if err := os.RemoveAll(h.sys.p("/run/systemd")); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"/etc/openwrt_release", "/etc/rc.common", "/sbin/procd"} {
		path := h.sys.p(f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("stub\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := &procdSim{t: t, h: h, running: map[string]int{}, registered: map[string]bool{}, nextPID: 1000}
	record := h.sys.run
	h.sys.run = func(name string, args ...string) (string, error) {
		out, err := record(name, args...) // 记录命令，并按用例注入的失败 / 输出处理
		if err != nil {
			return out, err
		}
		return p.apply(name, args, out)
	}
	return h, p
}

// procdConfig 与 testConfig 相同，只是不替用例选定 --holder：空串就是「没有显式指定」。
// 用例要把数据目录放在特定位置时自己给 c.dataDir（例如 dirOutsideRetained 给的「在 /root 之外」的目录，#391）；
// 它得是真实可写的目录——安装会在里面写身份文件。没给就用 t.TempDir()。
func procdConfig(t *testing.T, c common) (common, resolved) {
	t.Helper()
	if c.server == "" {
		c.server = "https://relay.example.com"
	}
	if c.dataDir == "" {
		c.dataDir = t.TempDir()
	}
	c.configDir = t.TempDir()
	cfg, err := c.resolve(testEnv(t), false)
	if err != nil {
		t.Fatal(err)
	}
	return c, cfg
}

func (p *procdSim) spawn(svc string) {
	p.nextPID++
	p.running[svc] = p.nextPID
	p.registered[svc] = true
}

// apply 在命令「成功」之后模拟它对系统造成的效果；out 是用例注入的输出（非空时优先）。
func (p *procdSim) apply(name string, args []string, out string) (string, error) {
	if name == "ubus" && len(args) == 4 && args[0] == "call" && args[1] == "service" {
		svc := ""
		if m := procdNameRe.FindStringSubmatch(args[3]); m != nil {
			svc = m[1]
		}
		switch args[2] {
		case "list":
			if out != "" {
				return out, nil
			}
			pid, ok := p.running[svc]
			if !ok {
				return "{}", nil
			}
			return fmt.Sprintf(`{"%s":{"instances":{"instance1":{"running":true,"pid":%d}}}}`, svc, pid), nil
		case "delete":
			_, running := p.running[svc]
			if !running && !p.registered[svc] { // 真机：没有这个服务条目时 ubus 返回 Not found
				return "", fmt.Errorf("Command failed: Not found")
			}
			delete(p.running, svc)
			delete(p.registered, svc)
		}
		return out, nil
	}
	if !strings.HasPrefix(name, procdInitDir+"/") || len(args) != 1 {
		return out, nil
	}
	// rc.common 只会执行存在且可执行的脚本：写脚本必须先于命令，删脚本必须晚于 stop / disable。
	svc := filepath.Base(name)
	st, err := os.Stat(p.h.sys.p(name))
	if err != nil || st.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s: 脚本不存在或不可执行", name)
	}
	switch args[0] {
	case "enable":
		p.enable(svc)
	case "disable":
		for _, l := range p.rcLinks(svc) {
			_ = os.Remove(p.h.sys.p(procdRcDir + "/" + l))
		}
	case "start":
		if _, ok := p.running[svc]; !ok && !p.noStart {
			p.spawn(svc)
		}
	case "restart":
		delete(p.running, svc)
		if !p.noStart {
			p.spawn(svc)
		}
	case "stop": // rc.common 的 stop 会 procd_kill：实例与条目一起注销
		delete(p.running, svc)
		delete(p.registered, svc)
	}
	return out, nil
}

// enable 照 rc.common 的做法：按脚本里的 START / STOP 在 /etc/rc.d 里建 S<START>name 与 K<STOP>name 链接。
func (p *procdSim) enable(svc string) {
	body, err := os.ReadFile(p.h.sys.p(procdInitDir + "/" + svc))
	if err != nil {
		p.t.Fatal(err)
	}
	for _, l := range []struct {
		prefix string
		re     *regexp.Regexp
	}{{"S", procdStartRe}, {"K", procdStopRe}} {
		m := l.re.FindSubmatch(body)
		if m == nil {
			continue
		}
		link := p.h.sys.p(procdRcDir + "/" + l.prefix + string(m[1]) + svc)
		_ = os.MkdirAll(filepath.Dir(link), 0o755)
		_ = os.Remove(link)
		if err := os.Symlink("../init.d/"+svc, link); err != nil {
			p.t.Fatal(err)
		}
	}
}

// rcLinks 列出 /etc/rc.d 里属于这个服务的链接名（已排序）。
func (p *procdSim) rcLinks(svc string) []string {
	matches, err := filepath.Glob(p.h.sys.p(procdRcDir + "/[SK][0-9][0-9]" + svc))
	if err != nil {
		p.t.Fatal(err)
	}
	var names []string
	for _, m := range matches {
		names = append(names, filepath.Base(m))
	}
	slices.Sort(names)
	return names
}

func TestOnProcdHost(t *testing.T) {
	all := []string{"/etc/openwrt_release", "/etc/rc.common", "/sbin/procd"}
	cases := []struct {
		name  string
		goos  string
		files []string
		want  bool
	}{
		{"OpenWrt：三个标志齐全，没有 systemd", "linux", all, true},
		{"有 systemd 时让给 systemd（即使带着 openwrt_release）", "linux", append([]string{"/run/systemd/system"}, all...), false},
		{"没有 /etc/openwrt_release（别的精简发行版）", "linux", []string{"/etc/rc.common", "/sbin/procd"}, false},
		{"没有 /etc/rc.common", "linux", []string{"/etc/openwrt_release", "/sbin/procd"}, false},
		{"没有 /sbin/procd", "linux", []string{"/etc/openwrt_release", "/etc/rc.common"}, false},
		{"不是 Linux", "darwin", all, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for _, f := range c.files {
				path := filepath.Join(root, f)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s := sysOps{goos: c.goos, root: root}
			if got := s.onProcdHost(); got != c.want {
				t.Fatalf("onProcdHost = %v，期望 %v", got, c.want)
			}
		})
	}
}

func TestScopeForProcd(t *testing.T) {
	h, _ := newProcdHost(t, 0)
	if _, err := h.sys.scopeFor(true); !errors.Is(err, errProcdNoUser) {
		t.Fatalf("procd 没有用户级服务: %v", err)
	}
	sc, err := h.sys.scopeFor(false)
	if err != nil || sc.user || sc.binDir != "/usr/local/bin" || sc.unitPath != procdAgentScript || sc.holderUnitPath != procdHolderScript {
		t.Fatalf("root 的系统级位置不对: %+v %v", sc, err)
	}
	if got, ok := h.sys.systemScope(); !ok || !reflect.DeepEqual(got, sc) {
		t.Fatalf("systemScope 应与 root 的 scopeFor 一致: %+v %v", got, ok)
	}
	h.sys.euid = 1000
	if _, err := h.sys.scopeFor(false); !errors.Is(err, errNeedRoot) {
		t.Fatalf("普通用户装系统级服务需要 root: %v", err)
	}
}

func TestInstallProcdDefaultIsASingleEmbeddedService(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	// Web 生成的安装命令不带 --holder：路由器上默认不装独立的会话守护进程。
	c, cfg := procdConfig(t, common{})
	res, err := doInstall(testEnv(t), c, cfg, h.sys)
	if err != nil {
		t.Fatal(err)
	}
	if res.WithHolder || res.HolderUnitPath != "" || res.User || res.UnitPath != procdAgentScript || res.DataDir != cfg.dataDir || res.BinPath != procdAgentBin {
		t.Fatalf("结果不对: %+v", res)
	}

	script := h.read(t, procdAgentScript)
	for _, want := range []string{
		"#!/bin/sh /etc/rc.common",
		"USE_PROCD=1",
		"START=99",
		"STOP=10",
		"\tprocd_set_param command " + procdAgentBin + " run --server https://relay.example.com",
		"--holder embedded",
		"\tprocd_set_param respawn 3600 5 0\n",
		"\tprocd_set_param stdout 1\n",
		"\tprocd_set_param stderr 1\n",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("init 脚本缺少 %q:\n%s", want, script)
		}
	}
	// rc.common 只会载入可执行的脚本。
	if st, _ := os.Stat(h.sys.p(procdAgentScript)); st.Mode().Perm() != 0o755 {
		t.Errorf("init 脚本权限 = %o，必须可执行", st.Mode().Perm())
	}
	if h.exists(procdHolderScript) {
		t.Error("默认不应装会话守护进程")
	}
	if got := h.read(t, procdAgentBin); got != "#!/bin/sh\necho agent v1\n" {
		t.Errorf("程序没有复制到位: %q", got)
	}

	want := []string{procdAgentScript + " enable", procdAgentScript + " restart"}
	if !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对:\n%s", strings.Join(h.cmds, "\n"))
	}
	if got := sim.rcLinks(procdAgentName); !slices.Equal(got, []string{"K10relaymesh-agent", "S99relaymesh-agent"}) {
		t.Errorf("开机自启 / 关机停止链接不对: %v", got)
	}
	if sim.running[procdAgentName] == 0 {
		t.Error("装完应在运行")
	}
	// 机器码在服务启动之前就已固定。
	if id, err := agent.LoadIdentity(cfg.dataDir); err != nil || id.MachineCode() != res.MachineCode {
		t.Errorf("身份与安装结果不一致: %v", err)
	}
}

func TestInstallProcdExternalHolderInstallsTwoScripts(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{holderMode: "external", maxSessions: 6})
	env := testEnv(t)
	res, err := doInstall(env, c, cfg, h.sys)
	if err != nil {
		t.Fatal(err)
	}
	if !res.WithHolder || res.HolderUnitPath != procdHolderScript {
		t.Fatalf("应装了守护进程服务: %+v", res)
	}
	agentScript, holderScript := h.read(t, procdAgentScript), h.read(t, procdHolderScript)
	if !strings.Contains(agentScript, "--holder external") {
		t.Errorf("Agent 脚本应指向外置守护进程:\n%s", agentScript)
	}
	for _, want := range []string{
		"START=98", "STOP=11",
		"\tprocd_set_param command " + procdAgentBin + " holder run",
		"--data-dir", "--max-sessions 6",
		"\tprocd_set_param respawn 3600 2 0\n",
	} {
		if !strings.Contains(holderScript, want) {
			t.Errorf("守护进程脚本缺少 %q:\n%s", want, holderScript)
		}
	}
	for _, bad := range []string{"--server", "--pin"} {
		if strings.Contains(holderScript, bad) {
			t.Errorf("守护进程脚本不应包含 %q:\n%s", bad, holderScript)
		}
	}
	for _, p := range []string{procdAgentScript, procdHolderScript} {
		if st, _ := os.Stat(h.sys.p(p)); st.Mode().Perm() != 0o755 {
			t.Errorf("%s 权限 = %o", p, st.Mode().Perm())
		}
	}
	// 先问 procd「守护进程在不在运行」（还没动任何东西时的真实状态），再决定要不要 start。
	want := []string{
		`ubus call service list {"name":"relaymesh-holder"}`,
		procdHolderScript + " enable",
		procdHolderScript + " start",
		procdAgentScript + " enable",
		procdAgentScript + " restart",
	}
	if !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对:\n%s", strings.Join(h.cmds, "\n"))
	}
	holderPID := sim.running[procdHolderName]
	if holderPID == 0 || sim.running[procdAgentName] == 0 {
		t.Fatalf("两个服务都应在运行: %v", sim.running)
	}

	// 换服务端地址与守护进程配置后重装：Agent 重启，守护进程只确认「在运行」，绝不碰它（会话在里面）。
	c2 := c
	c2.server = "https://other.example.com:8443"
	c2.maxSessions = 3
	cfg2, err := c2.resolve(env, false)
	if err != nil {
		t.Fatal(err)
	}
	h.cmds = nil
	res2, err := doInstall(env, c2, cfg2, h.sys)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{procdHolderScript + " start", procdHolderScript + " restart", procdHolderScript + " stop", procdHolderScript + " disable"} {
		if containsCmd(h.cmds, bad) {
			t.Fatalf("重装不得对运行中的守护进程执行 %q（会结束会话）: %v", bad, h.cmds)
		}
	}
	if sim.running[procdHolderName] != holderPID {
		t.Errorf("守护进程的 pid 变了（被重启过）: %d → %d", holderPID, sim.running[procdHolderName])
	}
	if !strings.Contains(h.read(t, procdAgentScript), "other.example.com:8443") || !strings.Contains(h.read(t, procdHolderScript), "--max-sessions 3") {
		t.Error("两份脚本都应更新为新配置（守护进程的在下次启动时才用）")
	}
	if len(res2.Notes) != 1 || !strings.Contains(res2.Notes[0], "holder restart") {
		t.Errorf("守护进程配置变了，应只提示用 holder restart 让它生效: %v", res2.Notes)
	}
}

// Web 生成的安装命令不带 --holder：之前用 --holder external 装过的主机重新执行它，必须沿用已有的守护进程，
// 而不是撞上「已有守护进程，改成内嵌模式」的拒绝。
func TestInstallProcdWithoutHolderFlagKeepsAnExistingHolder(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{holderMode: "external"})
	env := testEnv(t)
	if _, err := doInstall(env, c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	holderPID := sim.running[procdHolderName]

	c2 := c
	c2.holderMode = ""
	cfg2, err := c2.resolve(env, false)
	if err != nil {
		t.Fatal(err)
	}
	res, err := doInstall(env, c2, cfg2, h.sys)
	if err != nil {
		t.Fatalf("没有指定 --holder 的重装应沿用已有的守护进程: %v", err)
	}
	if !res.WithHolder || !h.exists(procdHolderScript) || !strings.Contains(h.read(t, procdAgentScript), "--holder external") {
		t.Fatalf("应保持守护进程形态: %+v", res)
	}
	if sim.running[procdHolderName] != holderPID {
		t.Error("守护进程不应被重启")
	}

	// 显式要求内嵌才拒绝（保持原有的保护）。
	c3 := c
	c3.holderMode = "embedded"
	cfg3, err := c3.resolve(env, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := doInstall(env, c3, cfg3, h.sys); err == nil || !strings.Contains(err.Error(), "uninstall") {
		t.Fatalf("显式改成内嵌应被拒绝并指引先卸载: %v", err)
	}
}

func TestInstallProcdFailureLeavesNothingBehind(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	h.runErr[procdAgentScript+" restart"] = errors.New("exit status 1")
	h.runOut[procdAgentScript+" restart"] = "Command failed: Not found"
	c, cfg := procdConfig(t, common{holderMode: "external"})
	_, err := doInstall(testEnv(t), c, cfg, h.sys)
	if err == nil {
		t.Fatal("Agent 启动失败应报错")
	}
	for _, want := range []string{procdAgentScript + " restart", "Command failed", "已撤销"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息应包含 %q:\n%v", want, err)
		}
	}
	if h.exists(procdAgentScript) || h.exists(procdHolderScript) {
		t.Fatal("全新安装失败后两份脚本都应撤销")
	}
	// 已经启用、启动的守护进程要一并摘掉：里面不可能有用户的会话，留着只会是个没人管的进程。
	for _, svc := range []string{procdAgentName, procdHolderName} {
		if links := sim.rcLinks(svc); len(links) != 0 {
			t.Errorf("%s 的开机自启链接应清掉: %v", svc, links)
		}
		if !containsCmd(h.cmds, `ubus call service delete {"name":"`+svc+`"}`) {
			t.Errorf("应让 procd 删除服务 %s: %v", svc, h.cmds)
		}
	}
	if len(sim.running) != 0 {
		t.Errorf("不应留下运行中的进程: %v", sim.running)
	}
	if !h.exists(procdAgentBin) {
		t.Error("可执行文件应保留，方便修复后直接重试")
	}
}

func TestInstallProcdFailureRestoresThePreviousInstall(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{})
	env := testEnv(t)
	if _, err := doInstall(env, c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	good := h.read(t, procdAgentScript)
	linksBefore := sim.rcLinks(procdAgentName)

	c2 := c
	c2.server = "https://other.example.com:8443"
	cfg2, err := c2.resolve(env, false)
	if err != nil {
		t.Fatal(err)
	}
	h.cmds = nil
	h.runErr[procdAgentScript+" restart"] = errors.New("exit status 1")
	_, err = doInstall(env, c2, cfg2, h.sys)
	if err == nil || !strings.Contains(err.Error(), "已恢复安装前的服务配置") {
		t.Fatalf("应说明已恢复旧配置: %v", err)
	}
	if got := h.read(t, procdAgentScript); got != good {
		t.Fatalf("失败后应恢复原有脚本:\n%s", got)
	}
	if st, _ := os.Stat(h.sys.p(procdAgentScript)); st.Mode().Perm() != 0o755 {
		t.Errorf("恢复后的脚本权限 = %o，必须仍可执行", st.Mode().Perm())
	}
	// 原本就装着的服务不能被摘掉：失败的是这次改动，不是原来那份。
	if containsCmd(h.cmds, `ubus call service delete {"name":"relaymesh-agent"}`) {
		t.Errorf("不应删除原本就在 procd 里的服务: %v", h.cmds)
	}
	if got := sim.rcLinks(procdAgentName); !slices.Equal(got, linksBefore) {
		t.Errorf("开机自启链接应保持原样: %v → %v", linksBefore, got)
	}
}

func TestInstallProcdRefusesWhatProcdCannotDo(t *testing.T) {
	t.Run("用户级服务", func(t *testing.T) {
		h, _ := newProcdHost(t, 1000)
		c, cfg := procdConfig(t, common{user: true})
		if _, err := doInstall(testEnv(t), c, cfg, h.sys); !errors.Is(err, errProcdNoUser) {
			t.Fatalf("OpenWrt 没有用户级服务: %v", err)
		}
		if len(h.cmds) != 0 || h.exists(procdAgentScript) {
			t.Fatal("被拒绝时不应有任何副作用")
		}
	})
	t.Run("普通用户", func(t *testing.T) {
		h, _ := newProcdHost(t, 1000)
		c, cfg := procdConfig(t, common{})
		if _, err := doInstall(testEnv(t), c, cfg, h.sys); !errors.Is(err, errNeedRoot) {
			t.Fatalf("应提示需要管理员权限: %v", err)
		}
	})
	t.Run("既不是 systemd 也不是 procd（容器里）", func(t *testing.T) {
		h, _ := newProcdHost(t, 0)
		if err := os.Remove(h.sys.p("/etc/openwrt_release")); err != nil {
			t.Fatal(err)
		}
		// 容器里没有 systemd 也没有 procd：保持原来的报错（非容器的这类主机见 svcmgr_userland_test.go）。
		if err := os.WriteFile(h.sys.p("/.dockerenv"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		c, cfg := procdConfig(t, common{})
		if _, err := doInstall(testEnv(t), c, cfg, h.sys); err == nil || !strings.Contains(err.Error(), "未检测到正在运行的 systemd") {
			t.Fatalf("别的没有 systemd 的系统保持原来的提示: %v", err)
		}
		if h.exists(procdAgentScript) {
			t.Fatal("不应写 init 脚本")
		}
	})
}

// systemd 在运行就用 systemd：有的发行版镜像里留着 openwrt_release 之类的文件，不能因此改用 procd。
func TestInstallPrefersSystemdWhenItIsRunning(t *testing.T) {
	h := newFakeHost(t, "linux", 0) // 带 /run/systemd/system
	for _, f := range []string{"/etc/openwrt_release", "/etc/rc.common", "/sbin/procd"} {
		path := h.sys.p(f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c, cfg := testConfig(t, common{})
	res, err := doInstall(testEnv(t), c, cfg, h.sys)
	if err != nil {
		t.Fatal(err)
	}
	if res.UnitPath != "/etc/systemd/system/relaymesh-agent.service" || h.exists(procdAgentScript) {
		t.Fatalf("应该装成 systemd 单元: %+v", res)
	}
}

func TestProcdVolatileDir(t *testing.T) {
	// OpenWrt 的 /var 是指向 /tmp 的符号链接：四个目录一个都不能少。
	for _, want := range []string{"/tmp", "/var", "/run", "/dev/shm"} {
		if !slices.Contains(realProcdRAMDirs, want) {
			t.Fatalf("内存盘名单里缺 %s: %v", want, realProcdRAMDirs)
		}
	}
	old := procdRAMDirs
	procdRAMDirs = realProcdRAMDirs
	t.Cleanup(func() { procdRAMDirs = old })

	cases := []struct {
		dir  string
		want bool
	}{
		{"/tmp", true},
		{"/tmp/relaymesh", true},
		{"/var/lib/relaymesh-agent", true},
		{"/var", true},
		{"/run/relaymesh", true},
		{"/dev/shm/x", true},
		{"//var//lib/x/", true},
		{"/etc/relaymesh-agent", false},
		{"/overlay/relaymesh", false},
		{"/root/.local/state/relaymesh-agent", false},
		{"/tmpfoo", false},
		{"/variable/x", false},
		{"/tmp/../etc/relaymesh-agent", false},
		{"/var/../etc/relaymesh-agent", false},
	}
	for _, c := range cases {
		if _, got := procdVolatileDir(c.dir); got != c.want {
			t.Errorf("procdVolatileDir(%q) = %v，期望 %v", c.dir, got, c.want)
		}
	}
}

func TestInstallProcdRefusesADataDirOnTheRAMDisk(t *testing.T) {
	h, _ := newProcdHost(t, 0)
	procdRAMDirs = realProcdRAMDirs // 还原真实的判断（newProcdHost 清空了它）
	c, cfg := procdConfig(t, common{})
	cfg.dataDir = "/var/lib/relaymesh-agent"
	_, err := doInstall(testEnv(t), c, cfg, h.sys)
	if err == nil {
		t.Fatal("身份放在内存盘上，每次开机都是一台新主机，应拒绝")
	}
	for _, want := range []string{"/var/lib/relaymesh-agent", "内存盘", agent.OpenWrtDataDir} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息应包含 %q:\n%v", want, err)
		}
	}
	// 拒绝发生在碰任何东西之前。
	if len(h.cmds) != 0 || h.exists(procdAgentScript) || h.exists(procdAgentBin) {
		t.Fatalf("被拒绝时不应有任何副作用: %v", h.cmds)
	}
}

func TestUninstallProcd(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{holderMode: "external"})
	env := testEnv(t)
	if _, err := doInstall(env, c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	id, _ := agent.LoadIdentity(cfg.dataDir)

	h.cmds = nil
	res, err := doUninstall(env, c, false, cfg, h.sys)
	if err != nil || !res.Found {
		t.Fatalf("应找到并卸载: %v %+v", err, res)
	}
	// 先停先停用、再删脚本：stop / disable 都要靠脚本本身。
	// 最后一条是清升级器遗留的 procd 服务条目（#343 F7）：条目不在时命令失败，被忽略。
	want := []string{
		procdAgentScript + " stop", procdAgentScript + " disable",
		procdHolderScript + " stop", procdHolderScript + " disable",
		procdUpdaterDropLine,
	}
	if !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对:\n%s", strings.Join(h.cmds, "\n"))
	}
	for _, p := range []string{procdAgentScript, procdHolderScript, procdAgentBin} {
		if h.exists(p) {
			t.Errorf("%s 应被删除", p)
		}
	}
	for _, svc := range []string{procdAgentName, procdHolderName} {
		if links := sim.rcLinks(svc); len(links) != 0 {
			t.Errorf("%s 的开机自启链接应随 disable 清掉: %v", svc, links)
		}
	}
	if len(sim.running) != 0 {
		t.Errorf("卸载后不应有服务在运行: %v", sim.running)
	}
	// 默认保留身份：重装后机器码不变。
	if again, err := agent.LoadIdentity(cfg.dataDir); err != nil || again.MachineCode() != id.MachineCode() {
		t.Fatal("卸载默认应保留身份")
	}
}

func TestUninstallProcdToleratesStopFailure(t *testing.T) {
	h, _ := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{})
	env := testEnv(t)
	if _, err := doInstall(env, c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	h.runErr[procdAgentScript+" stop"] = errors.New("exit status 1")
	if _, err := doUninstall(env, c, false, cfg, h.sys); err != nil {
		t.Fatalf("停止失败不应阻止清理: %v", err)
	}
	if h.exists(procdAgentScript) {
		t.Fatal("脚本应仍被删除")
	}
}

func TestReportServiceOnProcd(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	env := testEnv(t)
	reportService(env, h.sys)
	if out := env.Stdout.(*syncBuffer).String(); !strings.Contains(out, "未安装") {
		t.Fatalf("没有服务时应提示未安装: %q", out)
	}

	c, cfg := procdConfig(t, common{holderMode: "external"})
	if _, err := doInstall(env, c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	env2 := testEnv(t)
	reportService(env2, h.sys)
	out := env2.Stdout.(*syncBuffer).String()
	for _, want := range []string{
		"系统服务 : 已安装（" + procdAgentScript + "），状态 " + fmt.Sprintf("运行中（pid %d）", sim.running[procdAgentName]) + " · 已设为开机自启",
		"会话守护进程 : 已安装（" + procdHolderScript + "），状态 " + fmt.Sprintf("运行中（pid %d）", sim.running[procdHolderName]) + " · 已设为开机自启",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("输出里应有 %q:\n%s", want, out)
		}
	}

	// 服务停了、开机自启也取消了：照实说。
	delete(sim.running, procdAgentName)
	if _, err := h.sys.run(procdAgentScript, "disable"); err != nil {
		t.Fatal(err)
	}
	env3 := testEnv(t)
	reportService(env3, h.sys)
	if out := env3.Stdout.(*syncBuffer).String(); !strings.Contains(out, "状态 未运行（procd 里没有这个服务） · 没有设开机自启") {
		t.Errorf("停止后应报告未运行且没有开机自启:\n%s", out)
	}

	// 查不到（没有 ubus / 没权限）如实写「未知」，不能当成「没在运行」。
	h.runErr["ubus "] = errors.New("executable file not found in $PATH")
	env4 := testEnv(t)
	reportService(env4, h.sys)
	if out := env4.Stdout.(*syncBuffer).String(); !strings.Contains(out, "状态 未知（无法向 procd 查询") {
		t.Errorf("查询失败应报告未知:\n%s", out)
	}
}

func TestUpgradeProcdRestartsOnlyTheAgent(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{holderMode: "external"})
	env := testEnv(t)
	if _, err := doInstall(env, c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	agentScript, holderScript := h.read(t, procdAgentScript), h.read(t, procdHolderScript)
	holderPID, agentPID := sim.running[procdHolderName], sim.running[procdAgentName]
	useNewAgent(t, h)
	h.cmds = nil

	res, err := doUpgrade(env, h.sys, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.read(t, procdAgentBin); got != newAgentBody {
		t.Fatalf("可执行文件应换成新版本: %q", got)
	}
	if st, _ := os.Stat(h.sys.p(procdAgentBin)); st.Mode().Perm() != 0o755 {
		t.Errorf("权限应为 755: %o", st.Mode().Perm())
	}
	// 服务配置一个字节都不能变；只重启 Agent，守护进程里有正在运行的会话。
	if h.read(t, procdAgentScript) != agentScript || h.read(t, procdHolderScript) != holderScript {
		t.Fatal("升级不应改动任何服务配置")
	}
	want := []string{procdAgentScript + " restart", `ubus call service list {"name":"relaymesh-agent"}`}
	if !slices.Equal(h.cmds, want) {
		t.Fatalf("命令序列不对:\n%s", strings.Join(h.cmds, "\n"))
	}
	if sim.running[procdHolderName] != holderPID || sim.running[procdAgentName] == agentPID || sim.running[procdAgentName] == 0 {
		t.Errorf("守护进程不动、Agent 换了进程: %v", sim.running)
	}
	if !res.HolderUnit || res.User || res.BinPath != procdAgentBin || res.UnitPath != procdAgentScript || !strings.Contains(res.State, "运行中") || len(res.Notes) != 0 {
		t.Fatalf("结果不对: %+v", res)
	}
	entries, _ := os.ReadDir(h.sys.p("/usr/local/bin"))
	for _, e := range entries {
		if e.Name() != "relaymesh-agent" {
			t.Errorf("不应留下临时文件: %s", e.Name())
		}
	}
}

func TestUpgradeProcdFlagsAServiceThatIsNotRunningAfterwards(t *testing.T) {
	h, sim := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{})
	env := testEnv(t)
	if _, err := doInstall(env, c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	useNewAgent(t, h)
	sim.noStart = true // 新版本换上去就崩

	res, err := doUpgrade(env, h.sys, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.State, "未运行") || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "logread -e relaymesh-agent") {
		t.Fatalf("应说明服务没在运行并指向日志: %+v", res)
	}

	// 查不到状态（没有 ubus / 没权限）时不乱报：未知不等于没在运行。
	sim.noStart = false
	h.runErr["ubus "] = errors.New("executable file not found in $PATH")
	res, err = doUpgrade(env, h.sys, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.State, "未知") || len(res.Notes) != 0 {
		t.Fatalf("查不到状态时应说未知、且不应报没在运行: %+v", res)
	}
}

func TestUpgradeProcdRefusesWhatItCannotDo(t *testing.T) {
	h, _ := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{})
	env := testEnv(t)
	if _, err := doInstall(env, c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	useNewAgent(t, h)
	h.cmds = nil

	// 自动回滚现在也支持 procd（#338 切片 C；见 upgrade_posix_test.go），所以这里不再拒绝它；只剩「没有用户级服务」。
	if _, err := doUpgrade(env, h.sys, true); !errors.Is(err, errProcdNoUser) {
		t.Fatalf("procd 没有用户级服务: %v", err)
	}
	if got := h.read(t, procdAgentBin); got != oldAgentBody || len(h.cmds) != 0 {
		t.Fatalf("被拒绝时不应有任何副作用: %q %v", got, h.cmds)
	}
}

func TestAutoUpgradeAndWebUpgradeAreUnsupportedOnProcdWhileTheGateIsClosed(t *testing.T) {
	setPosixGates(t, "off", "off") // 默认构建里 OpenWrt 的闸门是开的（#343 / Q277 b）；这里钉的是闸门关着（-ldflags -X 收回）时的行为
	h, _ := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{})
	if _, err := doInstall(testEnv(t), c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()

	_, err := doAutoUpgrade(h.sys, "enable", termproto.AutoUpgradeNotify, dataDir, false)
	if !errors.Is(err, errProcdNoSelf) || !strings.Contains(err.Error(), "OpenWrt") || !strings.Contains(err.Error(), "relaymesh-agent upgrade") {
		t.Fatalf("应说明 OpenWrt 暂不支持自动升级，并指向手动升级: %v", err)
	}
	if _, statErr := os.Stat(agent.AutoUpgradePath(dataDir)); statErr == nil {
		t.Fatal("拒绝时不应写同意文件（否则会造成「以为开了」的错觉）")
	}

	res, err := doAutoUpgrade(h.sys, "status", "", dataDir, false)
	if err != nil || res.Capable || !strings.Contains(res.Unsupported, "OpenWrt") {
		t.Fatalf("status 应如实说明这台主机用不了自动升级: %+v %v", res, err)
	}
	if _, err := doAutoUpgrade(h.sys, "disable", "", dataDir, false); err != nil {
		t.Fatalf("收回在任何主机上都应可用: %v", err)
	}

	if _, err := doWebUpgrade(h.sys, "on", dataDir, false); !errors.Is(err, errProcdNoSelf) {
		t.Fatalf("Web 一键升级也一样: %v", err)
	}
	if agent.WebUpgradeAllowed(dataDir) {
		t.Fatal("拒绝时不应写开关文件")
	}
	if _, err := doWebUpgrade(h.sys, "off", dataDir, false); err != nil {
		t.Fatalf("关闭在任何主机上都应可用: %v", err)
	}
}

// 闸门打开（默认，Q277 b）：Web 一键升级可以在本机允许，自动升级仍不支持，而且不留任何半成品（同意文件）。
func TestWebUpgradeIsAllowedButAutoUpgradeStaysUnsupportedOnProcdWhenTheGateIsOpen(t *testing.T) {
	setPosixGates(t, "off", posixSelfUpgradeStageOn)
	h, _ := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{})
	if _, err := doInstall(testEnv(t), c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()

	_, err := doAutoUpgrade(h.sys, "enable", termproto.AutoUpgradeNotify, dataDir, false)
	if err == nil || !strings.Contains(err.Error(), "OpenWrt") || !strings.Contains(err.Error(), "web-upgrade on") || !strings.Contains(err.Error(), "relaymesh-agent upgrade") {
		t.Fatalf("应说明 OpenWrt 暂不支持自动升级，并指向 Web 一键升级与手动升级: %v", err)
	}
	if _, statErr := os.Stat(agent.AutoUpgradePath(dataDir)); statErr == nil {
		t.Fatal("拒绝时不应写同意文件（否则会造成「以为开了」的错觉）")
	}
	res, err := doAutoUpgrade(h.sys, "status", "", dataDir, false)
	if err != nil || res.Capable || !strings.Contains(res.Unsupported, "OpenWrt") {
		t.Fatalf("status 应如实说明这台主机用不了自动升级: %+v %v", res, err)
	}

	if _, err := doWebUpgrade(h.sys, "on", dataDir, false); err != nil {
		t.Fatalf("闸门打开时 Web 一键升级应能在本机允许: %v", err)
	}
	if !agent.WebUpgradeAllowed(dataDir) {
		t.Fatal("允许之后应写下开关文件")
	}
	if _, err := doWebUpgrade(h.sys, "off", dataDir, false); err != nil {
		t.Fatalf("收回: %v", err)
	}
	if agent.WebUpgradeAllowed(dataDir) {
		t.Fatal("收回之后开关文件应不在")
	}
}

// Web 生成的安装命令默认带 --auto-upgrade：OpenWrt 上装好服务之后只提示「没开成」，不算安装失败，也没有重试可言。
func TestEnableAutoUpgradeAfterInstallOnProcdOnlyWarns(t *testing.T) {
	h, _ := newProcdHost(t, 0)
	dataDir := t.TempDir()
	env := testEnv(t)
	if !enableAutoUpgradeAfterInstall(env, h.sys, autoUpgradeOpts{Mode: "silent", Window: "03:00-05:00"}, dataDir, false) {
		t.Fatal("平台本来就不支持，不应让安装以非零退出码收场")
	}
	out := env.Stdout.(*syncBuffer).String()
	for _, want := range []string{"服务已经装好并在运行，但没有开启自动升级", "OpenWrt", "relaymesh-agent upgrade"} {
		if !strings.Contains(out, want) {
			t.Errorf("输出里应有 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "auto-upgrade enable") {
		t.Errorf("不能给出一条注定失败的重试命令:\n%s", out)
	}
	if _, ok := agent.ReadAutoSettings(dataDir); ok {
		t.Fatal("不应写同意文件")
	}
}

// 闸门打开（默认）：结尾提示 Web 一键升级怎么用，并且如实说明自动升级暂不支持。
func TestProcdInstallFooterWhenTheGateIsOpen(t *testing.T) {
	setPosixGates(t, "off", posixSelfUpgradeStageOn)
	for _, shown := range []bool{false, true} {
		env := testEnv(t)
		procdMgr{}.installFooter(env, installResult{DataDir: "/etc/relaymesh-agent", BinPath: procdAgentBin, UpgradeUnsupportedShown: shown}, serviceScope{})
		out := env.Stdout.(*syncBuffer).String()
		for _, want := range []string{"支持 Web 一键升级", procdAgentBin + " web-upgrade on", procdAgentBin + " upgrade"} {
			if !strings.Contains(out, want) {
				t.Errorf("shown=%v：安装结尾的提示里应有 %q:\n%s", shown, want, out)
			}
		}
		if strings.Contains(out, "暂不支持自动升级和 Web 一键升级") {
			t.Errorf("shown=%v：闸门打开时不该说 Web 一键升级也不支持:\n%s", shown, out)
		}
		if got := strings.Contains(out, "暂不支持自动升级"); got == shown {
			t.Errorf("shown=%v：⚠ 那一行已经说过暂不支持自动升级时不再重复，没说过时要说一次（实际有=%v）:\n%s", shown, got, out)
		}
	}
}

func TestProcdInstallFooter(t *testing.T) {
	setPosixGates(t, "off", "off") // 闸门关着（-ldflags -X 收回）时的提示
	env := testEnv(t)
	procdMgr{}.installFooter(env, installResult{DataDir: "/etc/relaymesh-agent", BinPath: procdAgentBin, WithHolder: true}, serviceScope{})
	out := env.Stdout.(*syncBuffer).String()
	for _, want := range []string{
		"logread -e relaymesh-agent -f",
		"会话守护进程的日志都在里面",
		procdAgentScript + " {start|stop|restart}",
		"数据目录: /etc/relaymesh-agent",
		"/etc/sysupgrade.conf",
		"暂不支持自动升级和 Web 一键升级",
		procdAgentBin + " upgrade",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("安装结尾的提示里应有 %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, '`') {
		t.Errorf("提示里不该出现反引号:\n%s", out)
	}
}

// ---------- init 脚本本身 ----------

func TestRenderProcdScriptRejectsWhatItCannotWriteSafely(t *testing.T) {
	for _, bad := range []string{"a\nb", "a\x00b", "a\tb", "a\x7fb", "a\rb"} {
		if _, err := renderProcdScript(procdSpec{argv: []string{procdAgentBin, "run", bad}, start: 99, stop: 10, respawnSec: 5}); err == nil {
			t.Errorf("参数 %q 含控制字符，应拒绝写进脚本", bad)
		}
	}
	for _, argv := range [][]string{nil, {}, {"relaymesh-agent", "run"}} {
		if _, err := renderProcdScript(procdSpec{argv: argv, start: 99, stop: 10, respawnSec: 5}); err == nil {
			t.Errorf("argv %q 的第一项不是绝对路径，应拒绝", argv)
		}
	}
}

// 生成的是一份 shell 脚本：参数里的空格、引号、美元符、反引号、分号、星号、中文都必须原样交到 procd 手里。
// 这里用真正的 shell 载入脚本，把 procd 的几个函数换成桩，读回 start_service 交出去的 command 参数。
// 用的是 dash 与 BusyBox ash（OpenWrt 上的 /bin/sh 就是后者；本机装了 busybox 时一并跑）。
func TestProcdScriptDeliversEveryArgumentVerbatim(t *testing.T) {
	argv := []string{
		procdAgentBin, "run",
		"--server", "https://relay.example.com:8443",
		"--spaces", "has  two spaces",
		"--quotes", "it's \"quoted\"",
		"--dollar", "$HOME ${PATH} $(id)",
		"--tick", "\x60id\x60",
		"--sep", "a;b && c | d > e & f",
		"--glob", "*",
		"--cn", "中文 参数",
		"--empty", "",
		"--backslash", `a\b\`,
		"--hash", "#not-a-comment",
	}
	script, err := renderProcdScript(procdSpec{description: "t", argv: argv, start: 99, stop: 10, respawnSec: 5})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "relaymesh-agent")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	shells := [][]string{{"sh"}}
	if bb, err := exec.LookPath("busybox"); err == nil {
		shells = append(shells, []string{bb, "sh"})
	}
	const harness = `
OUT="$1"; SCRIPT="$2"
procd_open_instance() { :; }
procd_close_instance() { :; }
procd_set_param() {
	if [ "$1" = command ]; then
		shift
		: > "$OUT"
		for a in "$@"; do printf '%s\000' "$a" >> "$OUT"; done
	fi
}
. "$SCRIPT"
start_service
`
	for _, sh := range shells {
		t.Run(strings.Join(sh, " "), func(t *testing.T) {
			out := filepath.Join(dir, "argv-"+filepath.Base(sh[0]))
			args := append(slices.Clone(sh[1:]), "-c", harness, "harness", out, scriptPath)
			if b, err := exec.Command(sh[0], args...).CombinedOutput(); err != nil {
				t.Fatalf("载入并执行脚本失败: %v\n%s\n%s", err, b, script)
			}
			raw, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(string(raw), "\x00")
			got = got[:len(got)-1] // 每个参数以 NUL 结尾，最后多出一个空段
			if !slices.Equal(got, argv) {
				t.Fatalf("交给 procd 的参数与原来的不一致:\n got: %q\nwant: %q\n%s", got, argv, script)
			}
		})
	}
}

func TestDescribeProcdState(t *testing.T) {
	const name = "relaymesh-agent"
	cases := []struct {
		label       string
		out         string
		err         error
		wantText    string
		wantRunning bool
	}{
		{"在运行", `{"relaymesh-agent":{"instances":{"instance1":{"running":true,"pid":812,"command":["/usr/local/bin/relaymesh-agent","run"]}}}}`, nil, "运行中（pid 812）", true},
		{"真实 ubus 的缩进输出", "{\n\t\"relaymesh-agent\": {\n\t\t\"instances\": {\n\t\t\t\"instance1\": {\n\t\t\t\t\"running\": true,\n\t\t\t\t\"pid\": 4321\n\t\t\t}\n\t\t}\n\t}\n}\n", nil, "运行中（pid 4321）", true},
		{"实例已退出", `{"relaymesh-agent":{"instances":{"instance1":{"running":false,"exit_code":1}}}}`, nil, "未运行", false},
		{"procd 里没有这个服务", "{\n}\n", nil, "procd 里没有这个服务", false},
		{"只有别的服务", `{"other":{"instances":{"instance1":{"running":true,"pid":9}}}}`, nil, "procd 里没有这个服务", false},
		{"没有实例", `{"relaymesh-agent":{}}`, nil, "未运行", false},
		{"ubus 不可用", "", errors.New("exit status 4"), "未知", false},
		{"读不懂", "Command failed: Permission denied", nil, "未知", false},
		{"空输出", "", nil, "未知", false},
	}
	for _, c := range cases {
		text, running := describeProcdState(c.out, c.err, name)
		if running != c.wantRunning || !strings.Contains(text, c.wantText) {
			t.Errorf("%s: 得到 (%q, %v)，期望包含 %q / %v", c.label, text, running, c.wantText, c.wantRunning)
		}
	}
}

func TestProcdRcLinksOnlyTouchTheServiceItself(t *testing.T) {
	h, _ := newProcdHost(t, 0)
	dir := h.sys.p(procdRcDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{
		"S99relaymesh-agent", "K10relaymesh-agent", // 自己的
		"S99relaymesh-agent-extra", "S9relaymesh-agent", "S99xrelaymesh-agent", "X99relaymesh-agent", "S99other", // 名字相近的别人的
		"S98relaymesh-holder",
	} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := procdRcLinks(h.sys, procdAgentName)
	slices.Sort(got)
	if want := []string{"/etc/rc.d/K10relaymesh-agent", "/etc/rc.d/S99relaymesh-agent"}; !slices.Equal(got, want) {
		t.Fatalf("procdRcLinks = %v，期望 %v", got, want)
	}
	if !procdEnabled(h.sys, procdAgentName) || !procdEnabled(h.sys, procdHolderName) {
		t.Fatal("有 S 开头的链接就是已设为开机自启")
	}
	removeProcdRcLinks(h.sys, procdAgentName)
	if procdEnabled(h.sys, procdAgentName) || len(procdRcLinks(h.sys, procdAgentName)) != 0 {
		t.Fatal("自己的链接应被清掉")
	}
	for _, n := range []string{"S99relaymesh-agent-extra", "S9relaymesh-agent", "S99xrelaymesh-agent", "X99relaymesh-agent", "S99other", "S98relaymesh-holder"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("不属于这个服务的 %s 不能被清掉", n)
		}
	}
	// 只有 K 链接不算开机自启。
	if err := os.WriteFile(filepath.Join(dir, "K10relaymesh-agent"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if procdEnabled(h.sys, procdAgentName) {
		t.Fatal("只有关机停止链接不算开机自启")
	}
}

// 升级器的一次性服务脚本（#338 / M5 切片 C）：procd 只能运行 init 脚本，升级器是现建的一个、运行一次就删。
// 它不能带 respawn（否则升级器退出后 procd 会一遍遍地重新拉起它）；其余与常驻服务的脚本同样严格：参数原样交给 procd。
// 这里用真正的 shell 载入脚本，把 procd 的函数换成桩，读回 start_service 设置过的全部参数名。
func TestProcdUpdaterScriptRunsOnceAndNeverRespawns(t *testing.T) {
	argv := []string{procdAgentBin, "updater", "run", "--data-dir", "/tmp/a b/data", "--log-file", "/tmp/a b/data/updater.log"}
	oneShot, err := renderProcdScript(procdSpec{description: "升级器", argv: argv, start: 99, stop: 1, oneShot: true})
	if err != nil {
		t.Fatal(err)
	}
	service, err := renderProcdScript(procdSpec{description: "Agent", argv: argv, start: 99, stop: 10, respawnSec: 5})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(oneShot, "respawn") {
		t.Fatalf("一次性脚本不能带 respawn:\n%s", oneShot)
	}
	if !strings.Contains(service, "procd_set_param respawn 3600 5 0") {
		t.Fatalf("常驻服务的脚本必须保留 respawn:\n%s", service)
	}
	for _, want := range []string{"现建", "没有 enable"} {
		if !strings.Contains(oneShot, want) {
			t.Errorf("一次性脚本的注释应说明它是现建的、没有 enable（%q）:\n%s", want, oneShot)
		}
		if strings.Contains(service, want) {
			t.Errorf("常驻服务的脚本不该带一次性脚本的注释（%q）", want)
		}
	}
	if !strings.Contains(service, "relaymesh-agent install 生成") || strings.Contains(oneShot, "relaymesh-agent install 生成") {
		t.Errorf("注释应各归各的：常驻服务说明由 install 生成，一次性脚本不能这样说")
	}

	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "relaymesh-agent-updater")
	if err := os.WriteFile(scriptPath, []byte(oneShot), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "params")
	const harness = `
OUT="$1"; SCRIPT="$2"
: > "$OUT"
procd_open_instance() { :; }
procd_close_instance() { :; }
procd_set_param() { printf '%s\n' "$1" >> "$OUT"; if [ "$1" = command ]; then shift; for a in "$@"; do printf '  arg=%s\n' "$a" >> "$OUT"; done; fi; }
. "$SCRIPT"
start_service
`
	if b, err := exec.Command("sh", "-c", harness, "harness", out, scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("载入并执行脚本失败: %v\n%s\n%s", err, b, oneShot)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := "command\n"
	for _, a := range argv {
		want += "  arg=" + a + "\n"
	}
	want += "stdout\nstderr\n"
	if string(raw) != want {
		t.Fatalf("start_service 设置的参数不对（只应有 command、stdout、stderr）:\n got: %q\nwant: %q", raw, want)
	}
}
