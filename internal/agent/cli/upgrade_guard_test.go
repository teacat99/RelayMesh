//go:build !windows

// 升级前的身份核对（#371 / Q321）：清单指向的身份与本机上的另一个身份并存时，手动升级要先说清楚、等使用者确认。
// 现场沿用无 systemd 主机的假根目录；身份与数据目录是真实的临时目录。

package cli

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// guardScene 是 DroidDeck 升级前的样子：无 systemd 主机上做过系统级安装，清单里的数据目录（里面有身份）
// 与普通用户默认位置里的另一个身份不是同一个。
type guardScene struct {
	h            *fakeHost
	declared     string // 清单写明的数据目录
	declaredCode string // 它里面的机器码
	adminDir     string // 管理员默认位置（空）
	userDir      string // 普通用户默认位置（放着另一个身份）
	userCode     string
}

func newGuardScene(t *testing.T) guardScene {
	t.Helper()
	blockDefaultDataDir(t)
	h, _ := newUserlandHost(t, 0)
	sc := guardScene{h: h, adminDir: t.TempDir(), userDir: t.TempDir()}
	stubDefaultDataDirs(t, sc.adminDir, sc.userDir)
	_, _, cfg := ulInstall(t, h, common{}) // 系统级安装：清单写明 cfg.dataDir，身份就建在那里
	sc.declared = cfg.dataDir
	code, _, err := peekMachineCode(sc.declared)
	if err != nil {
		t.Fatalf("前提：清单指向的目录里应有身份: %v", err)
	}
	sc.declaredCode = code
	sc.userCode = newIdentityIn(t, sc.userDir)
	if sc.userCode == sc.declaredCode {
		t.Fatal("前提：两个身份的机器码应不同")
	}
	useNewAgent(t, h)
	h.cmds = nil
	return sc
}

func (sc guardScene) upgrade(t *testing.T, env Env, o upgradeOptions) int {
	t.Helper()
	return runUpgrade(context.Background(), env, sc.h.sys, o, autoUpgradeOpts{})
}

// notUpgraded 断言什么都没有被改动：程序还是旧版本，也没有执行过任何看护命令。
func (sc guardScene) notUpgraded(t *testing.T) {
	t.Helper()
	if got := sc.h.read(t, ulSystemBin); got != oldAgentBody {
		t.Errorf("没有确认时不该换程序: %q", got)
	}
	if len(sc.h.cmds) != 0 {
		t.Errorf("没有确认时不该执行任何命令: %v", sc.h.cmds)
	}
}

func (sc guardScene) upgraded(t *testing.T) {
	t.Helper()
	if got := sc.h.read(t, ulSystemBin); got != newAgentBody {
		t.Errorf("应已升级到新版本: %q", got)
	}
}

func TestUpgradeGuardRefusesWithoutAConfirmationAndNamesBothIdentities(t *testing.T) {
	sc := newGuardScene(t)
	env := testEnv(t) // 标准输入不是终端
	if code := sc.upgrade(t, env, upgradeOptions{}); code != 1 {
		t.Fatalf("没有终端又没给 --yes：应拒绝升级（退出码 1），得到 %d\nstdout:\n%s\nstderr:\n%s", code, outOf(env), errOf(env))
	}
	msg := errOf(env)
	for _, want := range []string{
		"升级前核对", ulSystemAgent, // 哪份清单
		sc.declared, sc.declaredCode, // 清单指向的身份
		sc.userDir, sc.userCode, "以普通用户身份运行时的默认位置", // 另一个身份，以及它为什么在那里
		"没有终端可以确认", "--yes",
		"install --user", "别加 sudo", // 怎么装对
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("提示缺少 %q:\n%s", want, msg)
		}
	}
	// 管理员默认位置是空的，没有身份，不该被当成「另外还有」的身份列出来。
	if strings.Contains(msg, sc.adminDir) {
		t.Errorf("没有身份的目录不该出现在「另外还有」里:\n%s", msg)
	}
	sc.notUpgraded(t)
}

func TestUpgradeGuardYesContinuesAndSaysSo(t *testing.T) {
	sc := newGuardScene(t)
	env := testEnv(t)
	if code := sc.upgrade(t, env, upgradeOptions{yes: true}); code != 0 {
		t.Fatalf("--yes 之后应继续升级，退出码 %d\nstdout:\n%s\nstderr:\n%s", code, outOf(env), errOf(env))
	}
	if msg := errOf(env); !strings.Contains(msg, sc.declaredCode) || !strings.Contains(msg, sc.userCode) || !strings.Contains(msg, "已按 --yes 继续升级") {
		t.Errorf("继续之前仍应把两个身份说清楚、并说明是按 --yes 继续的:\n%s", msg)
	}
	sc.upgraded(t)
}

func TestUpgradeGuardAsksInATerminal(t *testing.T) {
	for _, tc := range []struct {
		answers string
		proceed bool
	}{
		{"y\n", true},
		{"是\n", true},
		{"n\n", false},
		{"\n", false}, // 默认是不继续：核对不是走过场
		{"", false},   // 输入读到头
	} {
		t.Run(tc.answers, func(t *testing.T) {
			sc := newGuardScene(t)
			env := testEnv(t)
			withStdinTerminal(t, &env, tc.answers)
			code := sc.upgrade(t, env, upgradeOptions{})
			if tc.proceed {
				if code != 0 {
					t.Fatalf("回答 %q 应继续升级，退出码 %d\nstdout:\n%s\nstderr:\n%s", tc.answers, code, outOf(env), errOf(env))
				}
				sc.upgraded(t)
			} else {
				if code != 1 {
					t.Fatalf("回答 %q 应取消升级，退出码 %d", tc.answers, code)
				}
				if !strings.Contains(outOf(env), "已取消升级") {
					t.Errorf("应说明已取消:\n%s", outOf(env))
				}
				sc.notUpgraded(t)
			}
			if shown := outOf(env); !strings.Contains(shown, "核对过了，继续升级吗？ [y/N]: ") || !strings.Contains(shown, sc.declaredCode) || !strings.Contains(shown, sc.userCode) {
				t.Errorf("应在终端里先说明两个身份、再提问（默认否）:\n%s", shown)
			}
			if strings.Contains(errOf(env), "升级前核对") {
				t.Errorf("问话与说明走同一条通道，标准错误里不该再有一份:\n%s", errOf(env))
			}
		})
	}
}

// Web 的「升级窗口」给的命令是 curl … | sudo sh -s -- agent upgrade …：标准输入被管道占着，但使用者就坐在终端前——从 /dev/tty 问。
func TestUpgradeGuardAsksViaDevTTYWhileStdinIsAPipe(t *testing.T) {
	for _, tc := range []struct {
		answers string
		proceed bool
	}{
		{"y\n", true},
		{"\n", false},
		{"n\n", false},
		{"", false},
	} {
		t.Run(strconv.Quote(tc.answers), func(t *testing.T) {
			sc := newGuardScene(t)
			tty := withTTY(t, tc.answers)
			env := testEnv(t)
			code := sc.upgrade(t, env, upgradeOptions{})
			shown := tty.out.String()
			for _, want := range []string{sc.declaredCode, sc.userCode, "核对过了，继续升级吗？ [y/N]: "} {
				if !strings.Contains(shown, want) {
					t.Errorf("终端里应有 %q:\n%s", want, shown)
				}
			}
			if !tty.closed {
				t.Error("用完应关闭 /dev/tty")
			}
			if tc.proceed {
				if code != 0 {
					t.Fatalf("回答 %q 应继续升级，退出码 %d\nstderr:\n%s", tc.answers, code, errOf(env))
				}
				sc.upgraded(t)
				return
			}
			if code != 1 || !strings.Contains(shown, "已取消升级") {
				t.Fatalf("回答 %q 应取消升级: 退出码 %d\n终端:\n%s", tc.answers, code, shown)
			}
			sc.notUpgraded(t)
		})
	}
}

func TestUpgradeGuardIsQuietWithASingleIdentity(t *testing.T) {
	sc := newGuardScene(t)
	if err := os.Remove(agent.IdentityPath(sc.userDir)); err != nil { // 另一处没有身份了：本机只剩清单指向的那一个
		t.Fatal(err)
	}
	env := testEnv(t)
	if code := sc.upgrade(t, env, upgradeOptions{}); code != 0 {
		t.Fatalf("只有一个身份时不该拦，退出码 %d\nstdout:\n%s\nstderr:\n%s", code, outOf(env), errOf(env))
	}
	if strings.Contains(errOf(env), "升级前核对") {
		t.Errorf("没有风险时不该说话:\n%s", errOf(env))
	}
	sc.upgraded(t)
}

func TestUpgradeGuardIgnoresACopyOfTheSameIdentity(t *testing.T) {
	sc := newGuardScene(t)
	copyIdentity(t, sc.declared, sc.userDir) // 同一个身份的副本：机器码一样，升级不会让在线的主机换掉
	env := testEnv(t)
	if code := sc.upgrade(t, env, upgradeOptions{}); code != 0 || strings.Contains(errOf(env), "升级前核对") {
		t.Fatalf("同一个身份的副本不算另一个身份: 退出码 %d\nstderr:\n%s", code, errOf(env))
	}
	sc.upgraded(t)
}

func TestUpgradeGuardWhenTheManifestDirectoryHasNoIdentityYet(t *testing.T) {
	sc := newGuardScene(t)
	if err := os.Remove(agent.IdentityPath(sc.declared)); err != nil {
		t.Fatal(err)
	}
	env := testEnv(t)
	if code := sc.upgrade(t, env, upgradeOptions{}); code != 1 {
		t.Fatalf("清单指向的目录里还没有身份、而本机另有一个身份：升级会新建一个，应当拦下，退出码 %d\nstderr:\n%s", code, errOf(env))
	}
	for _, want := range []string{sc.declared, "那里还没有身份", sc.userCode, "你就是想让它换成新建的身份"} {
		if !strings.Contains(errOf(env), want) {
			t.Errorf("提示缺少 %q:\n%s", want, errOf(env))
		}
	}
	sc.notUpgraded(t)
}

// 清单没写数据目录（手写的、很早的版本装的）：无从比较，照旧升级。
func TestUpgradeGuardSkipsAManifestWithoutADataDir(t *testing.T) {
	sc := newGuardScene(t)
	var m map[string]any
	if err := json.Unmarshal([]byte(sc.h.read(t, ulSystemAgent)), &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "data_dir")
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sc.h.putFile(t, ulSystemAgent, string(raw))
	env := testEnv(t)
	if code := sc.upgrade(t, env, upgradeOptions{}); code != 0 || strings.Contains(errOf(env), "升级前核对") {
		t.Fatalf("清单没写数据目录时不该拦: 退出码 %d\nstderr:\n%s", code, errOf(env))
	}
}

// Web 一键升级与自动回滚升级不是使用者在场的手动升级：核对不拦它们。
func TestUpgradeGuardDoesNotApplyToWebAndAutoUpgrades(t *testing.T) {
	sc := newGuardScene(t)
	for name, o := range map[string]upgradeOptions{
		"--from":          {from: "/tmp/staged-agent"},
		"--auto-rollback": {autoRollback: true},
		"--remove-source": {removeSource: true},
	} {
		env := testEnv(t)
		if code, stop := guardUpgradeIdentity(env, sc.h.sys, o); code != 0 || stop || errOf(env) != "" {
			t.Errorf("%s：核对不该拦: code=%d stop=%v stderr=%q", name, code, stop, errOf(env))
		}
	}
}

// 用户级安装、身份放在普通用户默认位置：装对了的样子。旧管理员身份留下的孤儿目录不该让每次升级都来问一遍。
func TestUpgradeGuardIsQuietForACorrectUserScopeInstall(t *testing.T) {
	blockDefaultDataDir(t)
	h, _ := newUserlandHost(t, 1000)
	adminDir := t.TempDir()
	stubDefaultDataDirs(t, adminDir, t.TempDir())
	_, _, cfg := ulInstall(t, h, common{user: true})
	stubDefaultDataDirs(t, adminDir, cfg.dataDir) // 清单里的数据目录正是普通用户的默认位置
	newIdentityIn(t, adminDir)                    // 管理员默认位置里留着旧身份（孤儿）
	useNewAgent(t, h)
	h.cmds = nil

	env := testEnv(t)
	if code := runUpgrade(context.Background(), env, h.sys, upgradeOptions{wantUser: true}, autoUpgradeOpts{}); code != 0 {
		t.Fatalf("退出码 %d\nstdout:\n%s\nstderr:\n%s", code, outOf(env), errOf(env))
	}
	if strings.Contains(errOf(env), "升级前核对") {
		t.Errorf("装对了的用户级安装不该被拦:\n%s", errOf(env))
	}
	if got := h.read(t, ulUserBin); got != newAgentBody {
		t.Errorf("应已升级: %q", got)
	}
}

// 但用户级安装的清单指向别处、而普通用户默认位置里另有身份：照样要核对。
func TestUpgradeGuardStillAppliesToAUserScopeInstallPointingElsewhere(t *testing.T) {
	blockDefaultDataDir(t)
	h, _ := newUserlandHost(t, 1000)
	userDir := t.TempDir()
	stubDefaultDataDirs(t, t.TempDir(), userDir)
	_, _, cfg := ulInstall(t, h, common{user: true})
	otherCode := newIdentityIn(t, userDir)
	useNewAgent(t, h)
	h.cmds = nil

	env := testEnv(t)
	if code := runUpgrade(context.Background(), env, h.sys, upgradeOptions{wantUser: true}, autoUpgradeOpts{}); code != 1 {
		t.Fatalf("退出码 %d\nstderr:\n%s", code, errOf(env))
	}
	for _, want := range []string{ulUserAgent, cfg.dataDir, otherCode} {
		if !strings.Contains(errOf(env), want) {
			t.Errorf("提示缺少 %q:\n%s", want, errOf(env))
		}
	}
	if got := h.read(t, ulUserBin); got != oldAgentBody {
		t.Errorf("没有确认时不该换程序: %q", got)
	}
}

// 有 systemd 的主机：单元由固定身份运行，不存在「谁拉起它谁说了算」的歧义，核对不适用。
func TestUpgradeIdentityRiskDoesNotApplyOnSystemd(t *testing.T) {
	h, env := installedHost(t, "linux", 0, common{})
	stubDefaultDataDirs(t, t.TempDir(), t.TempDir())
	newIdentityIn(t, defaultDataDirFor(true))
	newIdentityIn(t, defaultDataDirFor(false))
	if risk, found := h.sys.upgradeIdentityRisk(upgradeOptions{}); found {
		t.Fatalf("systemd 主机不该判出风险: %+v", risk)
	}
	if code, stop := guardUpgradeIdentity(env, h.sys, upgradeOptions{}); code != 0 || stop {
		t.Fatalf("code=%d stop=%v", code, stop)
	}
}
