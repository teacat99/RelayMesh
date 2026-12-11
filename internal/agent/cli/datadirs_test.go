//go:build !windows

// 数据目录与身份核对（#370 F2）、运行时更新会替换根文件系统的环境提示（#371）的测试。
// 沿用安装测试的假根目录；身份与数据目录是真实的临时目录。

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// stubDefaultDataDirs 把「管理员 / 普通用户的默认数据目录」换成测试给的目录，免得读到开发机上真实的身份。
func stubDefaultDataDirs(t *testing.T, admin, user string) {
	t.Helper()
	old := defaultDataDirFor
	defaultDataDirFor = func(elevated bool) string {
		if elevated {
			return admin
		}
		return user
	}
	t.Cleanup(func() { defaultDataDirFor = old })
}

// putFile 在假根目录里写一个文件（目录按需创建）。
func (h *fakeHost) putFile(t *testing.T, path, body string) {
	t.Helper()
	full := h.sys.p(path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyIdentity 把一个目录里的身份文件原样复制到另一个目录（同一个身份的副本）。
func copyIdentity(t *testing.T, from, to string) {
	t.Helper()
	raw, err := os.ReadFile(agent.IdentityPath(from))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agent.IdentityPath(to), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// newIdentityIn 在目录里生成一个身份，返回机器码。
func newIdentityIn(t *testing.T, dir string) string {
	t.Helper()
	id, err := agent.LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	return id.MachineCode()
}

func outOf(env Env) string { return env.Stdout.(*syncBuffer).String() }
func errOf(env Env) string { return env.Stderr.(*syncBuffer).String() }

// ---------- 服务写明的数据目录 ----------

func TestDeclaredDataDirsFromUserlandManifests(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	_, _, cfg := ulInstall(t, h, common{user: true})
	got := h.sys.declaredDataDirs()
	if len(got) == 0 {
		t.Fatal("清单里写明了数据目录，应当读得到")
	}
	var froms []string
	for _, d := range got {
		if d.Dir != cfg.dataDir {
			t.Errorf("数据目录 = %q，想要 %q", d.Dir, cfg.dataDir)
		}
		froms = append(froms, d.From)
	}
	if !slices.Contains(froms, ulUserAgent) {
		t.Errorf("应指明来自 Agent 的清单 %s：%v", ulUserAgent, froms)
	}
}

func TestDeclaredDataDirsFromSystemdUnit(t *testing.T) {
	h := newFakeHost(t, "linux", 0)
	c, cfg := testConfig(t, common{})
	if _, err := doInstall(testEnv(t), c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	unit := "/etc/systemd/system/relaymesh-agent.service"
	got := h.sys.declaredDataDirs()
	if len(got) != 1 || got[0].Dir != cfg.dataDir || got[0].From != unit {
		t.Fatalf("declaredDataDirs = %+v，想要 {%s %s}", got, cfg.dataDir, unit)
	}
	// 单元里没有 --data-dir（服务按身份取默认目录）：没有写明的数据目录。
	h.putFile(t, unit, "[Service]\nExecStart=/usr/local/bin/relaymesh-agent run --server https://relay.example.com\n")
	if got := h.sys.declaredDataDirs(); len(got) != 0 {
		t.Errorf("没写 --data-dir 就不该有结果：%+v", got)
	}
}

func TestDeclaredDataDirsIgnoresWindowsAndUnreadable(t *testing.T) {
	if got := (sysOps{goos: "windows"}).declaredDataDirs(); got != nil {
		t.Errorf("Windows 不走这里：%+v", got)
	}
	h := newFakeHost(t, "linux", 0)
	if got := h.sys.declaredDataDirs(); len(got) != 0 {
		t.Errorf("什么都没装：%+v", got)
	}
}

// ---------- status 里的服务状态：普通用户也能看到系统级安装 ----------

func TestReportServiceNonRootSeesUserlandSystemInstall(t *testing.T) {
	h, _ := newUserlandHost(t, 0)
	ulInstall(t, h, common{})
	h.sys.euid = 1000 // 同一台主机，换成普通用户来看
	env := testEnv(t)
	reportService(env, h.sys)
	out := outOf(env)
	if strings.Contains(out, "未安装") {
		t.Errorf("系统级安装的服务不能被说成「未安装」:\n%s", out)
	}
	if want := "系统服务 : 已安装（" + ulSystemAgent + "），状态 "; !strings.Contains(out, want) {
		t.Errorf("status 输出缺少 %q:\n%s", want, out)
	}
}

func TestReportServiceNonRootSeesSystemdInstall(t *testing.T) {
	h := newFakeHost(t, "linux", 0)
	c, cfg := testConfig(t, common{})
	if _, err := doInstall(testEnv(t), c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	h.sys.euid = 1000
	h.runOut["systemctl is-active"] = "active"
	env := testEnv(t)
	reportService(env, h.sys)
	out := outOf(env)
	if strings.Contains(out, "未安装") || !strings.Contains(out, "系统服务 : 已安装") || !strings.Contains(out, "active") {
		t.Errorf("普通用户也该看到系统级服务及其状态:\n%s", out)
	}
}

func TestReportServiceNonRootNothingInstalled(t *testing.T) {
	h, _ := newUserlandHost(t, 1000)
	env := testEnv(t)
	reportService(env, h.sys)
	if out := outOf(env); !strings.Contains(out, "未安装") {
		t.Errorf("确实没装时仍应说未安装:\n%s", out)
	}
}

// ---------- 身份核对 ----------

// identityHost 造一台 root 装好系统级看护服务（数据目录 A，里面有身份）的主机；默认数据目录都指到没有身份的空目录。
func identityHost(t *testing.T) (h *fakeHost, dirA, codeA string) {
	t.Helper()
	h, _ = newUserlandHost(t, 0)
	_, _, cfg := ulInstall(t, h, common{})
	stubDefaultDataDirs(t, t.TempDir(), t.TempDir())
	return h, cfg.dataDir, newIdentityIn(t, cfg.dataDir)
}

func TestIdentityCheckWarnsOnTwoIdentities(t *testing.T) {
	h, dirA, codeA := identityHost(t)
	dirB := t.TempDir()
	codeB := newIdentityIn(t, dirB)
	if codeA == codeB {
		t.Fatal("两个目录应是两个身份")
	}
	env := testEnv(t)
	reportIdentityCheck(env, h.sys, dirB)
	out := outOf(env)
	for _, want := range []string{
		"这台主机上有 2 个不同的身份",
		codeA + " : " + dirA, "已安装服务写明的数据目录，见 " + ulSystemAgent,
		codeB + " : " + dirB, "本命令使用的目录",
		"没有 systemd 的 Linux",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("输出缺少 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "数据目录不一致") {
		t.Errorf("已经说了两个身份，不必再重复说目录不一致:\n%s", out)
	}
	// Agent 与会话守护进程的清单写着同一个目录：合成一条说明，不重复同一句话。
	if n := strings.Count(out, "已安装服务写明的数据目录"); n != 1 {
		t.Errorf("同一个目录的说明应合并成一条，实际出现 %d 次:\n%s", n, out)
	}
	if !strings.Contains(out, ulSystemAgent+"、"+ulSystemHolder) {
		t.Errorf("合并的说明应列出两份清单:\n%s", out)
	}
	if strings.ContainsRune(out, '`') {
		t.Errorf("提示里不该出现反引号:\n%s", out)
	}
	// 管理员 / 普通用户的默认位置里没有身份：那只是「没有」，不是「读不了」，不该列出来吓人。
	if strings.Contains(out, "读不了") {
		t.Errorf("没有身份文件不算读取失败:\n%s", out)
	}
}

func TestIdentityCheckQuietWhenConsistent(t *testing.T) {
	h, dirA, _ := identityHost(t)
	env := testEnv(t)
	reportIdentityCheck(env, h.sys, dirA)
	if out := outOf(env); out != "" {
		t.Errorf("本命令用的就是服务的目录、只有一个身份，不该打印任何东西:\n%s", out)
	}
}

func TestIdentityCheckQuietWhenNothingInstalled(t *testing.T) {
	h, _ := newUserlandHost(t, 0)
	dir := t.TempDir()
	stubDefaultDataDirs(t, t.TempDir(), t.TempDir())
	newIdentityIn(t, dir)
	env := testEnv(t)
	reportIdentityCheck(env, h.sys, dir)
	if out := outOf(env); out != "" {
		t.Errorf("没装服务、只有一个身份，不该打印任何东西:\n%s", out)
	}
}

func TestIdentityCheckSameIdentityTwiceIsNotASplit(t *testing.T) {
	h, dirA, codeA := identityHost(t)
	// 另一个目录里放着同一个身份的副本：机器码相同，不算两个身份。
	dirB := t.TempDir()
	copyIdentity(t, dirA, dirB)
	if got := newIdentityIn(t, dirB); got != codeA {
		t.Fatalf("副本的机器码应一致：%s vs %s", got, codeA)
	}
	env := testEnv(t)
	reportIdentityCheck(env, h.sys, dirB)
	if out := outOf(env); strings.Contains(out, "不同的身份") {
		t.Errorf("同一个身份的副本不算两个身份:\n%s", out)
	}
}

func TestIdentityCheckMismatchWithoutSplit(t *testing.T) {
	h, dirA, _ := identityHost(t)
	dirB := t.TempDir() // 本命令用的目录里还没有身份
	env := testEnv(t)
	reportIdentityCheck(env, h.sys, dirB)
	out := outOf(env)
	for _, want := range []string{"数据目录不一致", "本命令用的是 " + dirB, ulSystemAgent, "写明的是 " + dirA} {
		if !strings.Contains(out, want) {
			t.Errorf("输出缺少 %q:\n%s", want, out)
		}
	}
	assertCommandOwnLine(t, out, "--data-dir "+dirA)
	// Agent 与会话守护进程的清单写着同一个目录：只说一次。
	if n := strings.Count(out, "数据目录不一致"); n != 1 {
		t.Errorf("同一个目录只该说一次，实际 %d 次:\n%s", n, out)
	}
	if strings.Contains(out, "不同的身份") {
		t.Errorf("只有一个身份，不该说有多个:\n%s", out)
	}
}

func TestIdentityCheckSeesBothDefaultLocations(t *testing.T) {
	// 没装服务，但管理员与普通用户各自的默认位置里各有一个身份：同样要说出来。
	h, _ := newUserlandHost(t, 0)
	adminDir, userDir := t.TempDir(), t.TempDir()
	stubDefaultDataDirs(t, adminDir, userDir)
	codeAdmin, codeUser := newIdentityIn(t, adminDir), newIdentityIn(t, userDir)
	env := testEnv(t)
	reportIdentityCheck(env, h.sys, userDir)
	out := outOf(env)
	for _, want := range []string{"2 个不同的身份", codeAdmin + " : " + adminDir, "以管理员身份运行时的默认位置", codeUser + " : " + userDir, "以普通用户身份运行时的默认位置"} {
		if !strings.Contains(out, want) {
			t.Errorf("输出缺少 %q:\n%s", want, out)
		}
	}
}

func TestIdentityCheckReportsUnreadableIdentity(t *testing.T) {
	h, dirA, _ := identityHost(t)
	dirB := t.TempDir()
	newIdentityIn(t, dirB)
	// 服务的目录里的身份读不了（换成一个同名目录：不是「没有身份」，而是读取失败）：要列出来，不能当作没有。
	unreadable := t.TempDir()
	if err := os.MkdirAll(agent.IdentityPath(unreadable), 0o755); err != nil {
		t.Fatal(err)
	}
	stubDefaultDataDirs(t, unreadable, t.TempDir())
	env := testEnv(t)
	reportIdentityCheck(env, h.sys, dirB)
	out := outOf(env)
	if !strings.Contains(out, "读不了 : "+unreadable) {
		t.Errorf("读不了的身份应单独列出:\n%s", out)
	}
	if !strings.Contains(out, dirA) {
		t.Errorf("能读的身份仍要列出:\n%s", out)
	}
}

// ---------- supervise status ----------

func TestSuperviseStatusShowsManifestDataDirAndIdentity(t *testing.T) {
	h, dirA, codeA := identityHost(t)
	env := testEnv(t)
	superviseControlWith(env, h.sys, "status", superviseOpts{})
	out := outOf(env)
	for _, want := range []string{"数据目录: " + dirA, "机器码: " + codeA} {
		if !strings.Contains(out, want) {
			t.Errorf("supervise status 缺少 %q:\n%s", want, out)
		}
	}
	// 机器码只给 Agent 那份写：会话守护进程用的是同一个目录，不重复。
	if n := strings.Count(out, "机器码:"); n != 1 {
		t.Errorf("机器码应只出现一次，实际 %d:\n%s", n, out)
	}
	agentAt, holderAt := strings.Index(out, "agent："), strings.Index(out, "holder：")
	codeAt := strings.Index(out, "机器码:")
	if agentAt < 0 || holderAt < agentAt || codeAt < agentAt || codeAt > holderAt {
		t.Errorf("机器码应写在 agent 那一段里（agent=%d 机器码=%d holder=%d）:\n%s", agentAt, codeAt, holderAt, out)
	}
}

func TestSuperviseStatusNonRootCanReadSystemInstall(t *testing.T) {
	h, dirA, codeA := identityHost(t)
	h.sys.euid = 1000
	env := testEnv(t)
	superviseControlWith(env, h.sys, "status", superviseOpts{})
	out, errText := outOf(env), errOf(env)
	if strings.Contains(errText, "管理员权限") {
		t.Errorf("看状态是只读的，不该要求管理员权限:\n%s", errText)
	}
	for _, want := range []string{"agent：", "数据目录: " + dirA, "机器码: " + codeA} {
		if !strings.Contains(out, want) {
			t.Errorf("普通用户的 supervise status 缺少 %q:\n%s", want, out)
		}
	}
}

func TestSuperviseUpStillNeedsRootForSystemInstall(t *testing.T) {
	h, _, _ := identityHost(t)
	h.sys.euid = 1000
	env := testEnv(t)
	if code := superviseControlWith(env, h.sys, "up", superviseOpts{}); code != 1 {
		t.Errorf("up 要改系统，普通用户应被拒绝，退出码 = %d", code)
	}
	if !strings.Contains(errOf(env), "管理员权限") {
		t.Errorf("应说明需要管理员权限:\n%s", errOf(env))
	}
}

func TestSuperviseStatusNamedTargetPrintsNoIdentity(t *testing.T) {
	// 用 --name / --state-dir 指定、没有清单的目标：不知道数据目录，就什么也不写。
	h, _ := newUserlandHost(t, 0)
	env := testEnv(t)
	superviseControlWith(env, h.sys, "status", superviseOpts{name: "agent", stateDir: t.TempDir()})
	if out := outOf(env); strings.Contains(out, "数据目录") || strings.Contains(out, "机器码") {
		t.Errorf("没有清单时不该写数据目录与机器码:\n%s", out)
	}
}

// ---------- 运行时更新会替换根文件系统的环境（DroidDeck） ----------

func markDroidDeck(t *testing.T, h *fakeHost) {
	t.Helper()
	h.putFile(t, "/usr/local/bin/droiddeck-desktop", "#!/bin/sh\n")
}

// dirOutsideRetained 返回一个真实的、可写的、不在 DroidDeck 保留目录（/root，见 TestDetectRuntimeSwapEnv）里的目录。
//
// 「数据目录不在保留目录里」是这组用例要验证的场景，但 t.TempDir() 的位置取决于 TMPDIR：在 SDK 垫片里跑测试时 TMPDIR 就在 /root 下面
// （~/.local/state/…/tmp），t.TempDir() 随之落进保留目录，输出走「都在保留目录里」的分支，「列出数据目录」的断言就落空了（#391）。
// 所以要验证「在保留目录之外」的用例不能把 t.TempDir() 当成它：这里 t.TempDir() 位置合适就用它（不另开目录），不合适就退到固定的系统临时位置。
// 目录必须是真的、不能写成 /var/lib/… 这样的固定路径：安装会在数据目录里写身份文件，以 root 跑测试时会写进真实的系统目录。
func dirOutsideRetained(t *testing.T) string {
	t.Helper()
	keep := runtimeSwapEnv{Name: "DroidDeck", Keep: []string{"/root"}}
	if dir := t.TempDir(); !keep.keeps(dir) {
		return dir
	}
	for _, base := range []string{"/tmp", "/var/tmp"} {
		dir, err := os.MkdirTemp(base, "rm-cli-test-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	t.Skip("TMPDIR 在 /root 下面，/tmp 与 /var/tmp 又都不能写：造不出「数据目录不在保留目录里」的场景")
	return ""
}

func TestDetectRuntimeSwapEnv(t *testing.T) {
	h, _ := newUserlandHost(t, 0)
	if e := h.sys.detectRuntimeSwapEnv(); e != nil {
		t.Fatalf("普通主机不是: %+v", e)
	}
	for _, marker := range droidDeckMarkers {
		h, _ := newUserlandHost(t, 0)
		h.putFile(t, marker, "x")
		e := h.sys.detectRuntimeSwapEnv()
		if e == nil || e.Name != "DroidDeck" || !slices.Equal(e.Keep, []string{"/root"}) {
			t.Errorf("%s 存在时应认出 DroidDeck 并只保留 /root：%+v", marker, e)
		}
	}
	// 只在 Linux 上识别。
	markDroidDeck(t, h)
	h.sys.goos = "darwin"
	if e := h.sys.detectRuntimeSwapEnv(); e != nil {
		t.Errorf("非 Linux 不识别: %+v", e)
	}
}

func TestRuntimeSwapKeeps(t *testing.T) {
	e := runtimeSwapEnv{Name: "X", Keep: []string{"/root"}}
	for path, want := range map[string]bool{
		"/root":                                  true,
		"/root/":                                 true,
		"/root/.local/bin/relaymesh-agent":       true,
		"/root/../etc/passwd":                    false,
		"/rootx/foo":                             false,
		"/usr/local/bin/relaymesh-agent":         false,
		"/var/lib/relaymesh-agent":               false,
		"/etc/relaymesh/supervise/agent.json":    false,
		"/home/alice/.local/bin/relaymesh-agent": false,
	} {
		if got := e.keeps(path); got != want {
			t.Errorf("keeps(%q) = %v，想要 %v", path, got, want)
		}
	}
}

// assertSystemToUserSteps 核对「系统级换成用户级」的三步：命令各占一行，顺序是 复制程序 → 卸载系统级 → 装用户级，步骤编号各出现一次。
func assertSystemToUserSteps(t *testing.T, out, bin, prog, installCmd string) {
	t.Helper()
	cp := "cp " + bin + " /root/relaymesh-agent.copy"
	uninstall := "sudo " + prog + " uninstall"
	for _, c := range []string{cp, uninstall, installCmd} {
		assertCommandOwnLine(t, out, c)
	}
	i1, i2, i3 := strings.Index(out, cp), strings.Index(out, uninstall), strings.Index(out, installCmd)
	if i1 < 0 || i1 >= i2 || i2 >= i3 {
		t.Errorf("顺序应是 复制程序 → 卸载系统级 → 装用户级（位置 %d %d %d）:\n%s", i1, i2, i3, out)
	}
	for _, n := range []string{"  1. ", "  2. ", "  3. "} {
		if c := strings.Count(out, n); c != 1 {
			t.Errorf("步骤编号 %q 该出现 1 次，实际 %d 次:\n%s", n, c, out)
		}
	}
	// 系统级安装只给这三步：不再附上「直接重装成用户级」的一句话建议（那是只有数据目录在外面时才用的）。
	for _, old := range []string{"请用普通身份（不要加 sudo）重新安装", "机器码取决于数据目录"} {
		if strings.Contains(out, old) {
			t.Errorf("系统级安装不该再带一句话版本的建议 %q:\n%s", old, out)
		}
	}
}

func TestProgAt(t *testing.T) {
	for _, c := range []struct{ prog, path, want string }{
		{"relaymesh-agent", "/root/x", "/root/x"},
		{"relaymesh agent", "/root/x", "/root/x agent"},
		{"relaymesh-agent", "", "relaymesh-agent"},
		{"relaymesh agent", "", "relaymesh agent"},
	} {
		if got := progAt(Env{Prog: c.prog}, c.path); got != c.want {
			t.Errorf("progAt(%q, %q) = %q，想要 %q", c.prog, c.path, got, c.want)
		}
	}
}

func TestInstallFooterRuntimeSwap(t *testing.T) {
	systemRes := installResult{
		BinPath: "/usr/local/bin/relaymesh-agent", UnitPath: "/etc/relaymesh/supervise/relaymesh-agent.json",
		HolderUnitPath: "/etc/relaymesh/supervise/relaymesh-holder.json", DataDir: "/var/lib/relaymesh-agent",
	}
	systemScope := serviceScope{stateDir: "/var/lib/relaymesh/supervise"}

	t.Run("不是这类环境：什么也不说", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		env := testEnv(t)
		installFooterRuntimeSwap(env, h.sys, systemRes, systemScope)
		if out := outOf(env); out != "" {
			t.Errorf("普通主机不该多出提示:\n%s", out)
		}
	})
	t.Run("系统级安装：列出不在保留目录里的东西，并给出用户级重装的命令", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		markDroidDeck(t, h)
		env := testEnv(t)
		installFooterRuntimeSwap(env, h.sys, systemRes, systemScope)
		out := outOf(env)
		for _, want := range []string{
			"DroidDeck", "只保留 /root",
			"程序 : /usr/local/bin/relaymesh-agent",
			"服务配置 : /etc/relaymesh/supervise/relaymesh-agent.json",
			"服务配置（会话守护进程） : /etc/relaymesh/supervise/relaymesh-holder.json",
			"看护状态目录 : /var/lib/relaymesh/supervise",
			"数据目录（身份） : /var/lib/relaymesh-agent",
			"卸载会把 /usr/local/bin/relaymesh-agent 一起删掉", "写在 /etc/relaymesh/supervise/relaymesh-agent.json 里",
			"不要加 sudo", "顺序反了", "不用重新启用",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("输出缺少 %q:\n%s", want, out)
			}
		}
		assertSystemToUserSteps(t, out, "/usr/local/bin/relaymesh-agent", "relaymesh-agent", "/root/relaymesh-agent.copy install --user --server <原来的地址> --data-dir <身份目录>")
		if strings.Contains(out, "会被保留") {
			t.Errorf("有东西会丢时不能同时说「会被保留」:\n%s", out)
		}
	})
	t.Run("主程序的子命令形态：命令名里的 agent 要保留", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		markDroidDeck(t, h)
		env := testEnv(t)
		env.Prog = "relaymesh agent"
		installFooterRuntimeSwap(env, h.sys, systemRes, systemScope)
		assertSystemToUserSteps(t, outOf(env), "/usr/local/bin/relaymesh-agent", "relaymesh agent", "/root/relaymesh-agent.copy agent install --user --server <原来的地址> --data-dir <身份目录>")
	})
	t.Run("程序本来就在保留目录里：不用先复制程序，从卸载开始", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		markDroidDeck(t, h)
		env := testEnv(t)
		res := systemRes
		res.BinPath = "/root/.local/bin/relaymesh-agent"
		installFooterRuntimeSwap(env, h.sys, res, systemScope)
		out := outOf(env)
		if strings.Contains(out, "cp ") || !strings.Contains(out, "  1. 卸载系统级安装") || !strings.Contains(out, "  2. 用普通身份") {
			t.Errorf("程序不在要丢的位置时不该有复制这一步，步骤从卸载开始编号:\n%s", out)
		}
		assertCommandOwnLine(t, out, "sudo relaymesh-agent uninstall")
		assertCommandOwnLine(t, out, "relaymesh-agent install --user --server <原来的地址> --data-dir <身份目录>")
	})
	t.Run("都在保留目录里：说一句放心的话，不报警", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		markDroidDeck(t, h)
		env := testEnv(t)
		res := installResult{
			BinPath: "/root/.local/bin/relaymesh-agent", UnitPath: "/root/.config/relaymesh/supervise/relaymesh-agent.json",
			HolderUnitPath: "/root/.config/relaymesh/supervise/relaymesh-holder.json", DataDir: "/root/.local/state/relaymesh-agent",
		}
		installFooterRuntimeSwap(env, h.sys, res, serviceScope{stateDir: "/root/.local/state/relaymesh/supervise"})
		out := outOf(env)
		if strings.Contains(out, "⚠") || !strings.Contains(out, "都在 /root 下面") {
			t.Errorf("都在保留目录里应说明会被保留、不报警:\n%s", out)
		}
	})
	t.Run("用户级安装但数据目录在保留目录之外（例如加了 sudo）：只点出数据目录", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		markDroidDeck(t, h)
		env := testEnv(t)
		res := installResult{
			BinPath: "/root/.local/bin/relaymesh-agent", UnitPath: "/root/.config/relaymesh/supervise/relaymesh-agent.json",
			DataDir: "/var/lib/relaymesh-agent",
		}
		installFooterRuntimeSwap(env, h.sys, res, serviceScope{stateDir: "/root/.local/state/relaymesh/supervise"})
		out := outOf(env)
		if !strings.Contains(out, "数据目录（身份） : /var/lib/relaymesh-agent") || strings.Contains(out, "程序 :") {
			t.Errorf("只该点出不在保留目录里的数据目录:\n%s", out)
		}
		// 清单已经在保留目录里（用户级安装）：不用卸载什么，只需要换一个保留目录里的数据目录重装。
		assertCommandOwnLine(t, out, "relaymesh-agent install --user …")
		if !strings.Contains(out, "再用 --data-dir 指过去") {
			t.Errorf("应说明怎么沿用现有身份:\n%s", out)
		}
		if strings.Contains(out, "uninstall") || strings.Contains(out, "顺序反了") {
			t.Errorf("用户级安装不该被建议先卸载系统级:\n%s", out)
		}
		// 没有会话守护进程的清单（路径为空）：不能列出一行空路径。
		if n := strings.Count(out, "    · "); n != 1 {
			t.Errorf("只该列出 1 项，实际 %d 项:\n%s", n, out)
		}
	})
}

func TestReportServiceWarnsOnRuntimeSwapHost(t *testing.T) {
	t.Run("DroidDeck 上的系统级安装", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		// 数据目录要在保留目录（/root）之外才会被列出来，不能用 t.TempDir() 碰运气（它跟着 TMPDIR 走，#391）。
		_, _, cfg := ulInstall(t, h, common{dataDir: dirOutsideRetained(t)})
		markDroidDeck(t, h)
		env := testEnv(t)
		reportService(env, h.sys)
		out := outOf(env)
		dataLine := "数据目录（身份） : " + cfg.dataDir
		for _, want := range []string{"这台主机是 DroidDeck 的 Linux 环境", "程序 : " + ulSystemBin, "服务配置 : " + ulSystemAgent, "看护状态目录 : " + ulSystemState, dataLine} {
			if !strings.Contains(out, want) {
				t.Errorf("status 输出缺少 %q:\n%s", want, out)
			}
		}
		// Agent 与会话守护进程的清单写着同一个数据目录：只列一次。
		if n := strings.Count(out, dataLine); n != 1 {
			t.Errorf("同一个数据目录只该列一次，实际 %d 次:\n%s", n, out)
		}
		// 系统级安装：给出「复制程序 → 卸载 → 装用户级」三步，并指向要读原来参数的清单。
		assertSystemToUserSteps(t, out, ulSystemBin, "relaymesh-agent", "/root/relaymesh-agent.copy install --user --server <原来的地址> --data-dir <身份目录>")
		if want := "写在 " + ulSystemAgent + " 里"; !strings.Contains(out, want) {
			t.Errorf("status 输出缺少 %q:\n%s", want, out)
		}
	})
	t.Run("普通主机不提", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		ulInstall(t, h, common{})
		env := testEnv(t)
		reportService(env, h.sys)
		if out := outOf(env); strings.Contains(out, "DroidDeck") {
			t.Errorf("普通主机的 status 不该提 DroidDeck:\n%s", out)
		}
	})
	t.Run("DroidDeck 上还没装服务：不说", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0)
		markDroidDeck(t, h)
		env := testEnv(t)
		reportService(env, h.sys)
		if out := outOf(env); strings.Contains(out, "DroidDeck") {
			t.Errorf("没装服务就没有可丢的东西，不该提:\n%s", out)
		}
	})
}

// 安装收尾的接线：printInstallFooter → userlandMgr.installFooter → installFooterRuntimeSwap。
// 页脚读的是本机真实的文件系统，所以这里把「识别用的标记文件」换成临时文件来模拟。
func TestInstallFooterWiresRuntimeSwapHint(t *testing.T) {
	setMarkers := func(t *testing.T, paths ...string) {
		t.Helper()
		old := droidDeckMarkers
		droidDeckMarkers = paths
		t.Cleanup(func() { droidDeckMarkers = old })
	}
	t.Run("DroidDeck：系统级安装装完就提示，并列出会丢的东西", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "droiddeck-desktop")
		if err := os.WriteFile(marker, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		setMarkers(t, marker)
		h, _ := newUserlandHost(t, 0)
		// 同上：数据目录得在保留目录（/root）之外（#391）。
		res, env, cfg := ulInstall(t, h, common{dataDir: dirOutsideRetained(t)})
		printInstallFooter(env, h.sys, common{}, res, autoUpgradeOpts{})
		out := outOf(env)
		for _, want := range []string{"这台主机是 DroidDeck 的 Linux 环境", "程序 : " + ulSystemBin, "服务配置 : " + ulSystemAgent, "数据目录（身份） : " + cfg.dataDir} {
			if !strings.Contains(out, want) {
				t.Errorf("安装输出缺少 %q:\n%s", want, out)
			}
		}
		assertSystemToUserSteps(t, out[strings.Index(out, "这台主机是 DroidDeck"):], ulSystemBin, "relaymesh-agent", "/root/relaymesh-agent.copy install --user --server <原来的地址> --data-dir <身份目录>")
	})
	t.Run("不是这类环境：安装输出里不提", func(t *testing.T) {
		setMarkers(t, filepath.Join(t.TempDir(), "absent"))
		h, _ := newUserlandHost(t, 0)
		res, env, _ := ulInstall(t, h, common{})
		printInstallFooter(env, h.sys, common{}, res, autoUpgradeOpts{})
		if out := outOf(env); strings.Contains(out, "DroidDeck") {
			t.Errorf("普通主机的安装输出不该提 DroidDeck:\n%s", out)
		}
	})
}

func TestDescribeIdentityErr(t *testing.T) {
	if got := describeIdentityErr(fmt.Errorf("open x: %w", os.ErrPermission)); !strings.Contains(got, "没有权限") || !strings.Contains(got, "sudo") {
		t.Errorf("没有权限时应提示用 sudo 再看：%s", got)
	}
	// 身份文件属于别的用户（普通用户看 root 装的服务）：同样是「没有权限」，不是身份有问题。
	notOwned := fmt.Errorf("读取身份: %w", agent.ErrIdentityNotOwned)
	if got := describeIdentityErr(notOwned); !strings.Contains(got, "属于别的用户") || !strings.Contains(got, "sudo") {
		t.Errorf("身份文件属于别的用户应说明并提示 root 的用 sudo 再看：%s", got)
	}
	if got := describeIdentityErr(errors.New("boom")); got != "读取失败：boom" {
		t.Errorf("别的错误原样说明：%s", got)
	}
}

func TestSuperviseStatusIdentityStates(t *testing.T) {
	t.Run("目录里还没有身份", func(t *testing.T) {
		h, dirA, _ := identityHost(t)
		if err := os.Remove(agent.IdentityPath(dirA)); err != nil {
			t.Fatal(err)
		}
		env := testEnv(t)
		superviseControlWith(env, h.sys, "status", superviseOpts{})
		if out := outOf(env); !strings.Contains(out, "机器码: 这个目录里还没有身份") {
			t.Errorf("没有身份文件应如实说:\n%s", out)
		}
	})
	t.Run("身份读不了", func(t *testing.T) {
		h, dirA, _ := identityHost(t)
		if err := os.Remove(agent.IdentityPath(dirA)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(agent.IdentityPath(dirA), 0o755); err != nil {
			t.Fatal(err)
		}
		env := testEnv(t)
		superviseControlWith(env, h.sys, "status", superviseOpts{})
		if out := outOf(env); !strings.Contains(out, "机器码: 读取失败：") {
			t.Errorf("读取失败应带原因，不能说成没有身份:\n%s", out)
		}
	})
}
