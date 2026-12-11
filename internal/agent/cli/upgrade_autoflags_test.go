//go:build !windows

// upgrade --auto-upgrade / --auto-window（#349，Q256 a）：已安装的 Agent 升级时可以顺带开启自动升级。
// 规则与 install --auto-upgrade 完全一致（同一套校验、同一个收尾函数），区别只有两点：
// ① 同意在「升级成功之后」才写；② 只有使用者在本机亲手执行的升级才能带它（Web 一键升级的专用升级器不能）。

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/relsign/trust"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// blockRealSys 让 cmdUpgrade 拿不到真实系统：测试里凡是「应当在动手之前就被拒绝」的参数，万一漏过了校验，
// 得到的是一个失败的退出码（用例随之失败），而不是真的去升级这台机器上已安装的服务。
func blockRealSys(t *testing.T) {
	t.Helper()
	old := upgradeRealSys
	upgradeRealSys = func() (sysOps, error) { return sysOps{}, errors.New("测试里不应走到真实系统") }
	t.Cleanup(func() { upgradeRealSys = old })
}

// fakeDefaultDataDir 把升级收尾用到的「默认数据目录」换成一个临时目录并返回它：
// 要是解析顺序出了错、同意文件落到了默认位置，会落在这个临时目录里而不是这台机器真实的数据目录里（那可能是使用者正在用的 Agent 的）。
func fakeDefaultDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := upgradeDefaultDataDir
	upgradeDefaultDataDir = func() string { return dir }
	t.Cleanup(func() { upgradeDefaultDataDir = old })
	return dir
}

// blockDefaultDataDir 同上，并要求用例结束时默认目录里没有任何东西：这些用例都明确给了 --data-dir，不该有任何写入落到默认位置。
func blockDefaultDataDir(t *testing.T) {
	t.Helper()
	dir := fakeDefaultDataDir(t)
	t.Cleanup(func() {
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("不应有任何写入落到默认数据目录，里面有 %d 项", len(entries))
		}
	})
}

// 参数不合规时 upgrade 在动手之前就以用法错误（2）退出：不换程序、不碰服务、不写同意。
// 这里只放注定被拒绝的参数——合规的参数会真的去找本机的服务并升级，测试机上不能那样做。
func TestUpgradeCommandRejectsBadAutoUpgradeFlagsBeforeTouchingAnything(t *testing.T) {
	blockRealSys(t)
	staged := filepath.Join(t.TempDir(), "new-agent")
	for name, tc := range map[string]struct {
		args []string
		want string // stderr 里应有的说明
	}{
		"模式不认识":                  {[]string{"--auto-upgrade", "bogus"}, "--auto-upgrade 应为"},
		"只有时间段":                  {[]string{"--auto-window", "03:00-05:00"}, "--auto-window 需要同时指定"},
		"提示模式不接受时间段":             {[]string{"--auto-upgrade", "notify", "--auto-window", "03:00-05:00"}, "只用于 --auto-upgrade silent"},
		"时间段写法不对":                {[]string{"--auto-upgrade", "silent", "--auto-window", "whenever"}, "--auto-window 不对"},
		"静默模式但没有编进公钥":            {[]string{"--auto-upgrade", "silent"}, "升级后用 auto-upgrade enable"}, // TestMain 默认清空编进程序的公钥
		"不能与 --from 合用":          {[]string{"--auto-upgrade", "notify", "--from", staged}, "不能与 --from"},
		"不能与 --auto-rollback 合用": {[]string{"--auto-upgrade", "notify", "--auto-rollback", "--expect-version", "1.8.0"}, "不能与 --from / --auto-rollback"},
	} {
		dataDir := t.TempDir()
		args := append([]string{"--data-dir", dataDir}, tc.args...)
		env := testEnv(t)
		if code := cmdUpgrade(context.Background(), args, env); code != 2 {
			t.Errorf("%s: 应以用法错误（2）退出，得到 %d；stderr=%s", name, code, env.Stderr.(*syncBuffer).String())
			continue
		}
		got := env.Stderr.(*syncBuffer).String()
		// 「这个系统支不支持自动升级」排在其中几条规则之前判断：非 Linux 系统会先被它拒绝（同样是用法错误，退出 2），
		// 这时看到的是「暂不支持自动升级」而不是各条规则自己的说明。
		matched := strings.Contains(got, tc.want) || (runtime.GOOS != "linux" && strings.Contains(got, "暂不支持自动升级"))
		if !strings.Contains(got, "参数错误") || !matched {
			t.Errorf("%s: stderr 应含「参数错误」与 %q: %s", name, tc.want, got)
		}
		if entries, _ := os.ReadDir(dataDir); len(entries) != 0 {
			t.Errorf("%s: 被拒绝时不应写任何文件，%s 里有 %d 项", name, dataDir, len(entries))
		}
	}
}

// 报错里的措辞跟着命令走：升级时说「继续升级」「升级后」，不能照搬安装时的说法。
func TestUpgradeAutoUpgradeOptsSpeakAboutUpgrading(t *testing.T) {
	_, err := upgradeAutoUpgradeOpts("notify", "", "darwin")
	if err == nil || !strings.Contains(err.Error(), "继续升级") || strings.Contains(err.Error(), "继续安装") {
		t.Errorf("升级命令的报错应说「继续升级」: %v", err)
	}
	_, err = installAutoUpgradeOpts("notify", "", "darwin")
	if err == nil || !strings.Contains(err.Error(), "继续安装") || strings.Contains(err.Error(), "继续升级") {
		t.Errorf("安装命令的报错仍应说「继续安装」: %v", err)
	}

	none := trust.SetTextsForTest(nil)
	defer none()
	_, err = upgradeAutoUpgradeOpts("silent", "", "linux")
	if err == nil || !strings.Contains(err.Error(), "升级后用 auto-upgrade enable") || strings.Contains(err.Error(), "装好后") {
		t.Errorf("升级命令里没有公钥的报错应说「升级后」: %v", err)
	}
	_, err = installAutoUpgradeOpts("silent", "", "linux")
	if err == nil || !strings.Contains(err.Error(), "装好后用 auto-upgrade enable") {
		t.Errorf("安装命令里没有公钥的报错仍应说「装好后」: %v", err)
	}

	// 两个命令接受的参数完全一样：规则不能各改各的。
	restore := trust.SetTextsForTest([]string{testReleaseKey(5)})
	defer restore()
	for _, c := range []struct{ mode, window string }{{"", ""}, {"notify", ""}, {"silent", ""}, {"silent", "03:00-05:00"}, {" SILENT ", " 23:00-02:00 "}} {
		a, errA := installAutoUpgradeOpts(c.mode, c.window, "linux")
		b, errB := upgradeAutoUpgradeOpts(c.mode, c.window, "linux")
		if (errA == nil) != (errB == nil) || a.Mode != b.Mode || a.Window != b.Window {
			t.Errorf("install 与 upgrade 对 (%q, %q) 的校验结果应一致: %+v %v / %+v %v", c.mode, c.window, a, errA, b, errB)
		}
	}
}

// 升级成功之后才写同意：同意文件写在数据目录里，输出里先说升级、再说自动升级；升级本身的行为不变。
func TestRunUpgradeEnablesAutoUpgradeAfterASuccessfulUpgrade(t *testing.T) {
	blockDefaultDataDir(t)
	restore := trust.SetTextsForTest([]string{testReleaseKey(5)})
	defer restore()

	h, env := installedHost(t, "linux", 0, common{})
	useNewAgent(t, h)
	h.runOut["systemctl is-active"] = "active"
	dataDir := t.TempDir()

	code := runUpgrade(context.Background(), env, h.sys, upgradeOptions{dataDir: dataDir}, autoUpgradeOpts{Mode: "silent", Window: "03:00-05:00"})
	out := env.Stdout.(*syncBuffer).String()
	if code != 0 {
		t.Fatalf("升级并开启自动升级应成功，退出码 %d:\n%s%s", code, out, env.Stderr.(*syncBuffer).String())
	}
	if got := h.read(t, sysAgentBin); got != newAgentBody {
		t.Fatalf("可执行文件应换成新版本: %q", got)
	}
	set, ok := agent.ReadAutoSettings(dataDir)
	if !ok || set.Mode != termproto.AutoUpgradeSilent || set.WindowText != "03:00-05:00" || set.Problem != "" {
		t.Fatalf("同意文件应写进数据目录: %+v ok=%v", set, ok)
	}
	iUp, iAuto := strings.Index(out, "已升级 RelayMesh Agent"), strings.Index(out, "已开启自动升级（静默")
	if iUp < 0 || iAuto < 0 || iAuto < iUp {
		t.Errorf("输出应先说升级、再说自动升级:\n%s", out)
	}
	for _, want := range []string{"升级时间段: 03:00-05:00", "auto-upgrade disable"} {
		if !strings.Contains(out, want) {
			t.Errorf("输出里应有 %q:\n%s", want, out)
		}
	}
	// 升级仍然只重启 Agent：开启自动升级不重启服务、不碰守护进程。
	want := "systemctl restart relaymesh-agent.service\nsystemctl is-active relaymesh-agent.service"
	if strings.Join(h.cmds, "\n") != want {
		t.Fatalf("命令序列不对:\n%s", strings.Join(h.cmds, "\n"))
	}
}

// 不带 --auto-upgrade 就是「保持现状」：已经存在的同意文件一个字节都不动；已经开启时再给就是明确的更新。
func TestRunUpgradeKeepsOrUpdatesAnExistingConsent(t *testing.T) {
	blockDefaultDataDir(t)
	restore := trust.SetTextsForTest([]string{testReleaseKey(5)})
	defer restore()

	h, env := installedHost(t, "linux", 0, common{})
	dataDir := t.TempDir()
	if _, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: "silent", Window: "01:00-02:00"}, dataDir, false); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(agent.AutoUpgradePath(dataDir))
	if err != nil {
		t.Fatal(err)
	}

	useNewAgent(t, h)
	h.runOut["systemctl is-active"] = "active"
	if code := runUpgrade(context.Background(), env, h.sys, upgradeOptions{dataDir: dataDir}, autoUpgradeOpts{}); code != 0 {
		t.Fatalf("普通升级应成功: %d %s", code, env.Stderr.(*syncBuffer).String())
	}
	after, err := os.ReadFile(agent.AutoUpgradePath(dataDir))
	if err != nil || string(after) != string(before) {
		t.Fatalf("没带 --auto-upgrade 时不应改动已有的同意文件:\nbefore=%s\nafter=%s err=%v", before, after, err)
	}
	if strings.Contains(env.Stdout.(*syncBuffer).String(), "已开启自动升级") {
		t.Error("没带 --auto-upgrade 时不应出现开启自动升级的输出")
	}

	// 再升级一次并明确给了新的模式：按这一次的为准。
	env2 := testEnv(t)
	useNewAgent(t, h)
	if code := runUpgrade(context.Background(), env2, h.sys, upgradeOptions{dataDir: dataDir}, autoUpgradeOpts{Mode: "notify"}); code != 0 {
		t.Fatalf("带 --auto-upgrade notify 的升级应成功: %d %s", code, env2.Stderr.(*syncBuffer).String())
	}
	set, ok := agent.ReadAutoSettings(dataDir)
	if !ok || set.Mode != termproto.AutoUpgradeNotify || set.WindowText != "" {
		t.Fatalf("应更新为提示模式（不再带时间段）: %+v ok=%v", set, ok)
	}
}

// 升级已经成功、只是同意没写成（例如数据目录不可写）：不回退升级，打印原因与补开的命令，并以退出码 1 结束。
func TestRunUpgradeKeepsTheUpgradeWhenEnablingAutoUpgradeFails(t *testing.T) {
	blockDefaultDataDir(t)
	restore := trust.SetTextsForTest([]string{testReleaseKey(5)})
	defer restore()

	h, env := installedHost(t, "linux", 0, common{})
	useNewAgent(t, h)
	h.runOut["systemctl is-active"] = "active"

	// 数据目录落在一个普通文件下面：建不出目录，同意写不进去。
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(blocker, "data")

	code := runUpgrade(context.Background(), env, h.sys, upgradeOptions{dataDir: dataDir}, autoUpgradeOpts{Mode: "silent", Window: "03:00-05:00"})
	out := env.Stdout.(*syncBuffer).String()
	if code != 1 {
		t.Fatalf("同意没写成应以退出码 1 结束，得到 %d:\n%s", code, out)
	}
	if got := h.read(t, sysAgentBin); got != newAgentBody {
		t.Fatalf("升级已经完成，不应被回退: %q", got)
	}
	for _, want := range []string{"已升级 RelayMesh Agent", "服务已经升级好，但没能开启自动升级", "升级之后可以随时重试", "auto-upgrade enable --mode silent --window 03:00-05:00 --data-dir " + dataDir} {
		if !strings.Contains(out, want) {
			t.Errorf("输出里应有 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "装好") {
		t.Errorf("升级命令的输出里不应出现安装时的说法「装好」:\n%s", out)
	}
}

// 升级本身失败（这台主机没有装服务）：不写同意——没有成功的升级，就没有这一次同意。
func TestRunUpgradeDoesNotWriteConsentWhenTheUpgradeFails(t *testing.T) {
	blockDefaultDataDir(t)
	restore := trust.SetTextsForTest([]string{testReleaseKey(5)})
	defer restore()

	// 服务已经装好、同意本来也写得进去，只是重启失败：升级失败时同意不能先写（否则一次失败的升级就替使用者开了静默升级）。
	h, env := installedHost(t, "linux", 0, common{})
	useNewAgent(t, h)
	h.runErr["systemctl restart"] = errors.New("exit status 1")
	h.runOut["systemctl restart"] = "Failed to restart relaymesh-agent.service: Unit not found."
	dataDir := t.TempDir()
	code := runUpgrade(context.Background(), env, h.sys, upgradeOptions{dataDir: dataDir}, autoUpgradeOpts{Mode: "silent", Window: "03:00-05:00"})
	if code != 1 {
		t.Fatalf("重启失败时升级应失败（1），得到 %d", code)
	}
	if _, ok := agent.ReadAutoSettings(dataDir); ok {
		t.Fatal("升级失败时不应写同意文件")
	}
	if out := env.Stdout.(*syncBuffer).String(); strings.Contains(out, "已开启自动升级") {
		t.Errorf("升级失败时不应出现开启自动升级的输出:\n%s", out)
	}
	if errOut := env.Stderr.(*syncBuffer).String(); !strings.Contains(errOut, "升级失败") {
		t.Errorf("应说明升级失败:\n%s", errOut)
	}

	// 没有装服务：同样失败、同样不写。
	bare := newFakeHost(t, "linux", 0)
	env2 := testEnv(t)
	dataDir2 := t.TempDir()
	if code := runUpgrade(context.Background(), env2, bare.sys, upgradeOptions{dataDir: dataDir2}, autoUpgradeOpts{Mode: "notify"}); code != 1 {
		t.Fatalf("没有装服务时升级应失败（1），得到 %d", code)
	}
	if _, ok := agent.ReadAutoSettings(dataDir2); ok {
		t.Fatal("没有装服务时不应写同意文件")
	}
}

// OpenWrt（procd）没有自升级能力：升级时带 --auto-upgrade 与安装时一样，只提示「没开成」，不让升级以非零退出码收场。
func TestEnableAutoUpgradeAfterUpgradeOnProcdOnlyWarns(t *testing.T) {
	h, _ := newProcdHost(t, 0)
	dataDir := t.TempDir()
	env := testEnv(t)
	if !enableAutoUpgradeAfter(env, h.sys, autoUpgradeOpts{Mode: "silent", Window: "03:00-05:00"}, dataDir, false, autoStageUpgrade) {
		t.Fatal("平台本来就不支持，不应让升级以非零退出码收场")
	}
	out := env.Stdout.(*syncBuffer).String()
	for _, want := range []string{"服务已经升级好并在运行，但没有开启自动升级", "OpenWrt"} {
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

// 数据目录的解析顺序：--data-dir（或环境变量）> 服务单元里写明的 > 默认位置。
// 装服务时指定过 --data-dir 的主机，Web 给出的升级命令不会带它——同意文件必须写到服务实际读的那个目录，否则「已开启」只是一句空话。
func TestRunUpgradeWritesConsentToTheDirectoryTheServiceReads(t *testing.T) {
	defaultDir := fakeDefaultDataDir(t)
	h, env := installedHost(t, "linux", 0, common{})
	unitDir := systemdUnitDataDir(h.read(t, sysAgentUnit))
	if unitDir == "" {
		t.Fatal("前提：测试里安装时显式给了数据目录，单元里应写着它")
	}
	useNewAgent(t, h)
	h.runOut["systemctl is-active"] = "active"

	// 没给 --data-dir：以服务单元里写明的目录为准。
	if code := runUpgrade(context.Background(), env, h.sys, upgradeOptions{}, autoUpgradeOpts{Mode: "notify"}); code != 0 {
		t.Fatalf("升级应成功: %d\n%s%s", code, env.Stdout.(*syncBuffer).String(), env.Stderr.(*syncBuffer).String())
	}
	set, ok := agent.ReadAutoSettings(unitDir)
	if !ok || set.Mode != termproto.AutoUpgradeNotify {
		t.Fatalf("同意应写进服务读取的目录 %s: %+v ok=%v", unitDir, set, ok)
	}
	if entries, _ := os.ReadDir(defaultDir); len(entries) != 0 {
		t.Fatalf("默认目录里不该有任何东西，却有 %d 项", len(entries))
	}
	if out := env.Stdout.(*syncBuffer).String(); !strings.Contains(out, unitDir) {
		t.Errorf("输出里应写明同意放在哪个目录（%s）:\n%s", unitDir, out)
	}

	// 使用者明确给了 --data-dir：以使用者给的为准（单元里的目录不被写入）。
	other := t.TempDir()
	env2 := testEnv(t)
	useNewAgent(t, h)
	if code := runUpgrade(context.Background(), env2, h.sys, upgradeOptions{dataDir: other}, autoUpgradeOpts{Mode: "notify"}); code != 0 {
		t.Fatalf("升级应成功: %d %s", code, env2.Stderr.(*syncBuffer).String())
	}
	if _, ok := agent.ReadAutoSettings(other); !ok {
		t.Fatal("明确给的 --data-dir 应被采用")
	}
}

// 单元里没有写数据目录（默认安装）：同意写在默认位置——与 install --auto-upgrade 在默认安装下的做法一致。
func TestRunUpgradeFallsBackToTheDefaultDirectoryForDefaultInstalls(t *testing.T) {
	defaultDir := fakeDefaultDataDir(t)
	h, env := installedHost(t, "linux", 0, common{})
	unitPath := h.sys.p(sysAgentUnit)
	unit, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	dir := systemdUnitDataDir(string(unit))
	stripped := strings.ReplaceAll(string(unit), " --data-dir "+dir, "")
	if stripped == string(unit) || systemdUnitDataDir(stripped) != "" {
		t.Fatalf("前提：应能从单元里去掉 --data-dir:\n%s", unit)
	}
	if err := os.WriteFile(unitPath, []byte(stripped), 0o644); err != nil {
		t.Fatal(err)
	}
	useNewAgent(t, h)
	h.runOut["systemctl is-active"] = "active"

	if code := runUpgrade(context.Background(), env, h.sys, upgradeOptions{}, autoUpgradeOpts{Mode: "notify"}); code != 0 {
		t.Fatalf("升级应成功: %d\n%s%s", code, env.Stdout.(*syncBuffer).String(), env.Stderr.(*syncBuffer).String())
	}
	if set, ok := agent.ReadAutoSettings(defaultDir); !ok || set.Mode != termproto.AutoUpgradeNotify {
		t.Fatalf("默认安装应把同意写在默认目录: %+v ok=%v", set, ok)
	}
	if _, ok := agent.ReadAutoSettings(dir); ok {
		t.Fatal("单元里没有写目录时，不应写到别处")
	}
}
