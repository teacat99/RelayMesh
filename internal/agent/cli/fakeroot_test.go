//go:build !windows

// 「假 root」主机上的安装提示（#371 / Q321）：识别、互动确认、改成仅当前用户安装，以及「另一个范围里已经装过」的提醒。
// 沿用无 systemd 主机的假根目录；终端用脚本化的假终端代替，身份与数据目录是真实的临时目录。

package cli

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	// statusFakeRoot：程序自己看到的 uid 是 0（测试里 euid 取 0），内核认的却是应用的普通用户 uid（DroidDeck 实测的样子）。
	statusFakeRoot = "Name:\tagent\nState:\tS (sleeping)\nUid:\t10252\t10252\t10252\t10252\nGid:\t10252\t10252\t10252\t10252\n"
	statusRealRoot = "Name:\tagent\nState:\tS (sleeping)\nUid:\t0\t0\t0\t0\nGid:\t0\t0\t0\t0\n"
)

func init() {
	// 测试里默认走不到真实系统与真实终端：要用就显式换成假主机（installOnFakeHost）/ 假终端（withTTY 等）。
	// 否则一个忘了替换的用例，在开发者的终端里会真的去读键盘，在测试机上会去碰真实安装的服务。
	installRealSys = func() (sysOps, error) {
		return sysOps{}, errors.New("测试里不应走到真实系统（用 installOnFakeHost）")
	}
	openTTY = func() (io.ReadWriteCloser, error) {
		return nil, errors.New("测试里不得去开真实的 /dev/tty（用 withTTY / withoutTerminal）")
	}
}

// fakeTTY 是脚本化的控制终端：读到预先给好的回答，写进去的提示收集起来。
type fakeTTY struct {
	in     *strings.Reader
	out    strings.Builder
	closed bool
}

func (f *fakeTTY) Read(p []byte) (int, error)  { return f.in.Read(p) }
func (f *fakeTTY) Write(p []byte) (int, error) { return f.out.Write(p) }
func (f *fakeTTY) Close() error                { f.closed = true; return nil }

// withTTY 让标准输入不是终端（像 curl | sh 那样被管道占着），但 /dev/tty 能打开，使用者的回答是 answers。
func withTTY(t *testing.T, answers string) *fakeTTY {
	t.Helper()
	oldTTY, oldInter := openTTY, isInteractive
	tty := &fakeTTY{in: strings.NewReader(answers)}
	openTTY = func() (io.ReadWriteCloser, error) { return tty, nil }
	isInteractive = func(io.Reader) bool { return false }
	t.Cleanup(func() { openTTY, isInteractive = oldTTY, oldInter })
	return tty
}

// withoutTerminal 让这次运行完全没有终端：标准输入不是终端，/dev/tty 也打不开（脚本、cron、被管道占着又没有控制终端）。
func withoutTerminal(t *testing.T) {
	t.Helper()
	oldTTY, oldInter := openTTY, isInteractive
	openTTY = func() (io.ReadWriteCloser, error) { return nil, errors.New("没有控制终端") }
	isInteractive = func(io.Reader) bool { return false }
	t.Cleanup(func() { openTTY, isInteractive = oldTTY, oldInter })
}

// withStdinTerminal 让标准输入本身就是终端（直接在终端里运行命令），使用者的回答是 answers；/dev/tty 不应被用到。
func withStdinTerminal(t *testing.T, env *Env, answers string) {
	t.Helper()
	oldTTY, oldInter := openTTY, isInteractive
	in := strings.NewReader(answers)
	env.Stdin = in
	openTTY = func() (io.ReadWriteCloser, error) {
		return nil, errors.New("标准输入已经是终端，不该去开 /dev/tty")
	}
	isInteractive = func(r io.Reader) bool { return r == io.Reader(in) }
	t.Cleanup(func() { openTTY, isInteractive = oldTTY, oldInter })
}

// fakeRootHost 造一台「假 root」的无 systemd 主机（DroidDeck 的形态）：euid 为 0，/proc/self/status 里内核认的却是普通用户；
// 返回管理员 / 普通用户两种身份各自的默认数据目录（已换成临时目录，免得读到开发机上真实的身份）。
func fakeRootHost(t *testing.T) (h *fakeHost, adminDir, userDir string) {
	t.Helper()
	h, _ = newUserlandHost(t, 0)
	h.putFile(t, "/proc/self/status", statusFakeRoot)
	adminDir, userDir = t.TempDir(), t.TempDir()
	stubDefaultDataDirs(t, adminDir, userDir)
	return h, adminDir, userDir
}

// ---------- 识别 ----------

func TestParseStatusUIDs(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in       string
		real, ef int
		ok       bool
	}{
		{"全是普通用户", statusFakeRoot, 10252, 10252, true},
		{"真 root", statusRealRoot, 0, 0, true},
		{"实际与有效不同（setuid 程序）", "Uid:\t1000\t0\t0\t0\n", 1000, 0, true},
		{"只认第一条 Uid 行", "Uid:\t5\t6\t7\t8\nUid:\t1\t2\t3\t4\n", 5, 6, true},
		{"空格分隔也行", "Uid:   7   8  9  10\n", 7, 8, true},
		{"没有 Uid 行", "Name:\tagent\nGid:\t0\t0\t0\t0\n", 0, 0, false},
		{"字段太少", "Uid:\t5\n", 0, 0, false},
		{"不是数字", "Uid:\tfoo\tbar\t1\t2\n", 0, 0, false},
		{"空文件", "", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, e, ok := parseStatusUIDs(tc.in)
			if r != tc.real || e != tc.ef || ok != tc.ok {
				t.Fatalf("得到 (%d, %d, %v)，想要 (%d, %d, %v)", r, e, ok, tc.real, tc.ef, tc.ok)
			}
		})
	}
}

func TestFakeRootDetection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		goos   string
		euid   int
		status string // 空表示没有 /proc/self/status
		want   bool
		kuid   int
	}{
		{"假 root：euid 为 0、内核认普通用户", "linux", 0, statusFakeRoot, true, 10252},
		{"真 root", "linux", 0, statusRealRoot, false, 0},
		{"普通用户（即使 status 里是非 0）", "linux", 1000, statusFakeRoot, false, 0},
		{"有效 uid 为 0 的 setuid 帮手不算假 root", "linux", 0, "Uid:\t1000\t0\t0\t0\n", false, 0},
		{"读不到 /proc/self/status：保守地认为不是", "linux", 0, "", false, 0},
		{"status 格式不对：保守地认为不是", "linux", 0, "Uid:\tx\ty\n", false, 0},
		{"非 Linux 不判断", "darwin", 0, statusFakeRoot, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sysOps{goos: tc.goos, euid: tc.euid, root: t.TempDir()}
			if tc.status != "" {
				p := filepath.Join(s.root, "proc", "self", "status")
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(tc.status), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			kuid, ok := s.fakeRoot()
			if ok != tc.want || kuid != tc.kuid {
				t.Fatalf("fakeRoot() = (%d, %v)，想要 (%d, %v)", kuid, ok, tc.kuid, tc.want)
			}
		})
	}
}

// ---------- 问一句是 / 否 ----------

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("终端断了") }

func TestYesNoAnswers(t *testing.T) {
	for _, tc := range []struct {
		name       string
		in         string
		defaultYes bool
		yes, ok    bool
		reasked    bool // 应当提示过「请回答 y 或 n」
	}{
		{"回车取默认：是", "\n", true, true, true, false},
		{"回车取默认：否", "\n", false, false, true, false},
		{"y", "y\n", false, true, true, false},
		{"大写 YES 与空白", "  YES \n", false, true, true, false},
		{"中文：是", "是\n", false, true, true, false},
		{"n", "n\n", true, false, true, false},
		{"No", "No\n", true, false, true, false},
		{"中文：否", "否\n", true, false, true, false},
		{"答非所问之后重新问", "maybe\ny\n", false, true, true, true},
		{"连着三次答不上来：没有有效回答", "a\nb\nc\ny\n", true, false, false, true},
		{"输入读到头（没有人在回答）：没有有效回答，不替人选默认", "", true, false, false, false},
		{"没有换行就读到头，但内容有效", "y", false, true, true, false},
		{"没有换行就读到头，内容无效", "zzz", true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			a := &asker{r: bufio.NewReader(strings.NewReader(tc.in)), w: &out, close: func() {}}
			yes, ok := a.yesNo("要继续吗？", tc.defaultYes)
			if yes != tc.yes || ok != tc.ok {
				t.Fatalf("yesNo = (%v, %v)，想要 (%v, %v)\n输出:\n%s", yes, ok, tc.yes, tc.ok, out.String())
			}
			if got := strings.Contains(out.String(), "请回答 y 或 n"); got != tc.reasked {
				t.Fatalf("重新提示 = %v，想要 %v\n输出:\n%s", got, tc.reasked, out.String())
			}
			hint := "[y/N]"
			if tc.defaultYes {
				hint = "[Y/n]"
			}
			if !strings.Contains(out.String(), "要继续吗？ "+hint+": ") {
				t.Fatalf("提示里应当写明默认答案 %s:\n%s", hint, out.String())
			}
		})
	}
	t.Run("读取出错：没有有效回答", func(t *testing.T) {
		var out strings.Builder
		a := &asker{r: bufio.NewReader(errReader{}), w: &out, close: func() {}}
		if yes, ok := a.yesNo("要继续吗？", true); yes || ok {
			t.Fatalf("读取出错不该得到回答: (%v, %v)", yes, ok)
		}
	})
}

func TestOpenAskerPrefersStdinTerminalThenDevTTY(t *testing.T) {
	env := testEnv(t)
	t.Run("标准输入是终端：用标准输入与标准输出，不去开 /dev/tty", func(t *testing.T) {
		withStdinTerminal(t, &env, "y\n")
		a, ok := openAsker(env)
		if !ok {
			t.Fatal("标准输入是终端，应当能问")
		}
		defer a.Close()
		a.say("你好 %d", 1)
		if !strings.Contains(outOf(env), "你好 1") {
			t.Fatalf("提示应写到标准输出: %q", outOf(env))
		}
	})
	t.Run("标准输入被管道占着：退到 /dev/tty，用完关闭", func(t *testing.T) {
		tty := withTTY(t, "y\n")
		a, ok := openAsker(testEnv(t))
		if !ok {
			t.Fatal("/dev/tty 能打开，应当能问")
		}
		a.say("在终端里问")
		a.Close()
		if !tty.closed || !strings.Contains(tty.out.String(), "在终端里问") {
			t.Fatalf("应当写到 /dev/tty 并在用完后关闭: closed=%v out=%q", tty.closed, tty.out.String())
		}
	})
	t.Run("什么终端都没有", func(t *testing.T) {
		withoutTerminal(t)
		if a, ok := openAsker(testEnv(t)); ok || a != nil {
			t.Fatal("没有终端时不该有问话通道")
		}
	})
}

// ---------- 假 root 上的系统级安装 ----------

func TestPreflightFakeRootSystemInstallAsksAndDefaultsToUserScope(t *testing.T) {
	for _, answers := range []string{"\n", "y\n", "是\n", "YES\n"} {
		t.Run(strconv.Quote(answers), func(t *testing.T) {
			h, admin, user := fakeRootHost(t)
			tty := withTTY(t, answers)
			env := testEnv(t)
			c := common{}
			if got := preflightInstallHost(env, h.sys, &c); got != adviceSwitched {
				t.Fatalf("结果 = %v，想要 adviceSwitched\n终端输出:\n%s", got, tty.out.String())
			}
			if !c.user || c.dataDir != user {
				t.Fatalf("应改成仅当前用户并把数据目录定在 %s: user=%v dataDir=%q", user, c.user, c.dataDir)
			}
			shown := tty.out.String()
			for _, want := range []string{
				"模拟出来的", "proot", "DroidDeck", "uid 10252", // 说明这是什么环境、内核认的是谁
				admin, user, // 两个默认身份位置都讲明白
				"改为仅当前用户安装吗？ [Y/n]: ",
				"已改为仅当前用户安装",
			} {
				if !strings.Contains(shown, want) {
					t.Errorf("终端输出缺少 %q:\n%s", want, shown)
				}
			}
			if !tty.closed {
				t.Error("用完应关闭 /dev/tty")
			}
			if outOf(env) != "" || errOf(env) != "" {
				t.Errorf("有终端时说明与提问都走终端，标准输出 / 错误应保持安静:\nstdout=%q\nstderr=%q", outOf(env), errOf(env))
			}
		})
	}
}

func TestPreflightFakeRootSystemInstallDeclinedKeepsSystemInstall(t *testing.T) {
	for _, answers := range []string{"n\n", "no\n", "否\n"} {
		t.Run(strconv.Quote(answers), func(t *testing.T) {
			h, _, _ := fakeRootHost(t)
			tty := withTTY(t, answers)
			c := common{}
			if got := preflightInstallHost(testEnv(t), h.sys, &c); got != adviceWarned {
				t.Fatalf("结果 = %v，想要 adviceWarned", got)
			}
			if c.user || c.dataDir != "" {
				t.Fatalf("拒绝之后不该改动选项: user=%v dataDir=%q", c.user, c.dataDir)
			}
			if !strings.Contains(tty.out.String(), "继续按系统级安装") {
				t.Errorf("应说明继续做系统级安装:\n%s", tty.out.String())
			}
		})
	}
}

func TestPreflightFakeRootSystemInstallWithoutAnAnswerCancels(t *testing.T) {
	for name, answers := range map[string]string{
		"输入读到头":  "",
		"三次答非所问": "x\ny1\nz\n",
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := fakeRootHost(t)
			tty := withTTY(t, answers)
			c := common{}
			if got := preflightInstallHost(testEnv(t), h.sys, &c); got != adviceCancelled {
				t.Fatalf("结果 = %v，想要 adviceCancelled（没有有效回答不替人选）", got)
			}
			if c.user || c.dataDir != "" {
				t.Fatalf("取消时不该改动选项: user=%v dataDir=%q", c.user, c.dataDir)
			}
			if !strings.Contains(tty.out.String(), "已取消安装") {
				t.Errorf("应说明已取消:\n%s", tty.out.String())
			}
		})
	}
}

func TestPreflightFakeRootSystemInstallWithoutTerminalOnlyWarns(t *testing.T) {
	h, admin, user := fakeRootHost(t)
	withoutTerminal(t)
	env := testEnv(t)
	c := common{}
	if got := preflightInstallHost(env, h.sys, &c); got != adviceWarned {
		t.Fatalf("结果 = %v，想要 adviceWarned", got)
	}
	if c.user || c.dataDir != "" {
		t.Fatalf("没有终端时只提示、不改变行为（自动化脚本的结果不能因此变化）: user=%v dataDir=%q", c.user, c.dataDir)
	}
	msg := errOf(env)
	for _, want := range []string{"模拟出来的", admin, user, "没有终端可以确认", "已按你给的命令继续做系统级安装", "install --user"} {
		if !strings.Contains(msg, want) {
			t.Errorf("提示缺少 %q:\n%s", want, msg)
		}
	}
	if outOf(env) != "" {
		t.Errorf("提示走标准错误，标准输出应为空: %q", outOf(env))
	}
}

func TestPreflightFakeRootSystemInstallUsesStdinTerminalWhenAvailable(t *testing.T) {
	h, _, user := fakeRootHost(t)
	env := testEnv(t)
	withStdinTerminal(t, &env, "\n")
	c := common{}
	if got := preflightInstallHost(env, h.sys, &c); got != adviceSwitched || !c.user || c.dataDir != user {
		t.Fatalf("结果 = %v user=%v dataDir=%q", got, c.user, c.dataDir)
	}
	if !strings.Contains(outOf(env), "改为仅当前用户安装吗？") {
		t.Errorf("标准输入就是终端时，提问写到标准输出:\n%s", outOf(env))
	}
}

func TestPreflightSwitchKeepsAnExplicitDataDir(t *testing.T) {
	h, _, _ := fakeRootHost(t)
	withTTY(t, "\n")
	c := common{dataDir: "/srv/relaymesh-id"}
	if got := preflightInstallHost(testEnv(t), h.sys, &c); got != adviceSwitched {
		t.Fatalf("结果 = %v", got)
	}
	if c.dataDir != "/srv/relaymesh-id" {
		t.Fatalf("使用者给了 --data-dir，不能被改写: %q", c.dataDir)
	}
}

// 已有用户级清单写明了数据目录：改成仅当前用户安装时沿用它，不让机器码换掉。
func TestPreflightSwitchReusesTheExistingUserScopeDataDir(t *testing.T) {
	h, _, user := fakeRootHost(t)
	_, _, cfg := ulInstall(t, h, common{user: true}) // 先在这台主机上做过一次仅当前用户安装（数据目录是 cfg.dataDir）
	if cfg.dataDir == user {
		t.Fatal("测试前提：已有清单的数据目录应与默认位置不同")
	}
	// 为了只考察第一问，把「系统级已装」的干扰排除：这里要的是「先问是否改成用户级，答是」。
	withTTY(t, "\n")
	c := common{}
	if got := preflightInstallHost(testEnv(t), h.sys, &c); got != adviceSwitched {
		t.Fatalf("结果 = %v", got)
	}
	if c.dataDir != cfg.dataDir {
		t.Fatalf("应沿用已有用户级清单里的数据目录 %s（不让机器码换掉），得到 %q", cfg.dataDir, c.dataDir)
	}
}

func TestPreflightIsQuietWhereItDoesNotApply(t *testing.T) {
	t.Run("真 root（内核认 uid 0）", func(t *testing.T) {
		h, _, _ := fakeRootHost(t)
		h.putFile(t, "/proc/self/status", statusRealRoot)
		tty := withTTY(t, "y\n")
		env := testEnv(t)
		c := common{}
		if got := preflightInstallHost(env, h.sys, &c); got != adviceNone {
			t.Fatalf("结果 = %v，想要 adviceNone", got)
		}
		if tty.out.Len() != 0 || errOf(env) != "" || c.user {
			t.Fatalf("真 root 上什么也不该说不该改: tty=%q stderr=%q user=%v", tty.out.String(), errOf(env), c.user)
		}
	})
	t.Run("普通用户（euid 不是 0）", func(t *testing.T) {
		h, _, _ := fakeRootHost(t)
		h.sys.euid = 1000
		tty := withTTY(t, "y\n")
		env := testEnv(t)
		c := common{user: true}
		if got := preflightInstallHost(env, h.sys, &c); got != adviceNone || tty.out.Len() != 0 || errOf(env) != "" {
			t.Fatalf("结果 = %v tty=%q stderr=%q", got, tty.out.String(), errOf(env))
		}
	})
	t.Run("有 systemd 的主机（不是自带看护的那一类）", func(t *testing.T) {
		h, _, _ := fakeRootHost(t)
		if err := os.MkdirAll(h.sys.p("/run/systemd/system"), 0o755); err != nil {
			t.Fatal(err)
		}
		tty := withTTY(t, "y\n")
		env := testEnv(t)
		c := common{}
		if got := preflightInstallHost(env, h.sys, &c); got != adviceNone || tty.out.Len() != 0 || errOf(env) != "" || c.user {
			t.Fatalf("结果 = %v tty=%q stderr=%q user=%v", got, tty.out.String(), errOf(env), c.user)
		}
	})
	t.Run("容器里（保持原来的报错，不在这里说话）", func(t *testing.T) {
		h, _, _ := fakeRootHost(t)
		h.putFile(t, "/.dockerenv", "")
		tty := withTTY(t, "y\n")
		env := testEnv(t)
		c := common{}
		if got := preflightInstallHost(env, h.sys, &c); got != adviceNone || tty.out.Len() != 0 || errOf(env) != "" {
			t.Fatalf("结果 = %v tty=%q stderr=%q", got, tty.out.String(), errOf(env))
		}
	})
}

// ---------- 假 root 上的仅当前用户安装 ----------

func TestPreflightFakeRootUserInstallWarnsAboutTheIdentityLocation(t *testing.T) {
	h, admin, user := fakeRootHost(t)
	tty := withTTY(t, "y\n")
	env := testEnv(t)
	c := common{user: true}
	if got := preflightInstallHost(env, h.sys, &c); got != adviceWarned {
		t.Fatalf("结果 = %v，想要 adviceWarned", got)
	}
	if c.user != true || c.dataDir != "" {
		t.Fatalf("只提醒，不改动: user=%v dataDir=%q", c.user, c.dataDir)
	}
	msg := errOf(env)
	for _, want := range []string{"模拟出来的", admin, user, "没有给 --data-dir", "--data-dir " + user} {
		if !strings.Contains(msg, want) {
			t.Errorf("提醒缺少 %q:\n%s", want, msg)
		}
	}
	if tty.out.Len() != 0 {
		t.Errorf("这条只是提醒，不该提问: %q", tty.out.String())
	}
}

func TestPreflightFakeRootUserInstallIsQuietWithAnExplicitDataDir(t *testing.T) {
	h, _, _ := fakeRootHost(t)
	withTTY(t, "y\n")
	env := testEnv(t)
	c := common{user: true, dataDir: "/srv/id"}
	if got := preflightInstallHost(env, h.sys, &c); got != adviceNone || errOf(env) != "" {
		t.Fatalf("给了 --data-dir 就没什么好提醒的: 结果 = %v stderr=%q", got, errOf(env))
	}
}

// ---------- 另一个范围里已经装过 ----------

func TestPreflightWarnsWhenTheOtherScopeIsAlreadyInstalled(t *testing.T) {
	setup := func(t *testing.T) (*fakeHost, common) {
		t.Helper()
		h, _ := newUserlandHost(t, 1000)
		stubDefaultDataDirs(t, t.TempDir(), t.TempDir())
		h.putFile(t, ulSystemAgent, "{}") // 之前装过系统级
		return h, common{user: true}
	}
	t.Run("有终端：默认不继续", func(t *testing.T) {
		for _, answers := range []string{"\n", "n\n", "", "x\nx\nx\n"} {
			h, c := setup(t)
			tty := withTTY(t, answers)
			if got := preflightInstallHost(testEnv(t), h.sys, &c); got != adviceCancelled {
				t.Fatalf("回答 %q：结果 = %v，想要 adviceCancelled", answers, got)
			}
			shown := tty.out.String()
			for _, want := range []string{"已经装过「系统级」", ulSystemAgent, "再装「仅当前用户」", "sudo relaymesh-agent uninstall", "两套并存也要继续安装吗？ [y/N]: ", "已取消安装"} {
				if !strings.Contains(shown, want) {
					t.Errorf("回答 %q：终端输出缺少 %q:\n%s", answers, want, shown)
				}
			}
		}
	})
	t.Run("有终端：明确要两套并存就照做", func(t *testing.T) {
		h, c := setup(t)
		withTTY(t, "y\n")
		if got := preflightInstallHost(testEnv(t), h.sys, &c); got != adviceWarned {
			t.Fatalf("结果 = %v，想要 adviceWarned", got)
		}
	})
	t.Run("没有终端：只提示，照常安装", func(t *testing.T) {
		h, c := setup(t)
		withoutTerminal(t)
		env := testEnv(t)
		if got := preflightInstallHost(env, h.sys, &c); got != adviceWarned {
			t.Fatalf("结果 = %v，想要 adviceWarned", got)
		}
		for _, want := range []string{"已经装过「系统级」", "没有终端可以确认", "两套并存由你自己负责"} {
			if !strings.Contains(errOf(env), want) {
				t.Errorf("提示缺少 %q:\n%s", want, errOf(env))
			}
		}
	})
	t.Run("装系统级时，已有的是用户级", func(t *testing.T) {
		h, _ := newUserlandHost(t, 0) // 真 root（没有 /proc/self/status → 不当作假 root）
		stubDefaultDataDirs(t, t.TempDir(), t.TempDir())
		h.putFile(t, "/root/.config/relaymesh/supervise/relaymesh-holder.json", "{}") // 只剩会话守护进程的清单也算装过
		tty := withTTY(t, "\n")
		c := common{}
		if got := preflightInstallHost(testEnv(t), h.sys, &c); got != adviceCancelled {
			t.Fatalf("结果 = %v", got)
		}
		for _, want := range []string{"已经装过「仅当前用户」", "relaymesh-holder.json", "再装「系统级」", "relaymesh-agent uninstall --user"} {
			if !strings.Contains(tty.out.String(), want) {
				t.Errorf("终端输出缺少 %q:\n%s", want, tty.out.String())
			}
		}
	})
	t.Run("另一个范围没装过：什么也不说", func(t *testing.T) {
		h, _ := newUserlandHost(t, 1000)
		stubDefaultDataDirs(t, t.TempDir(), t.TempDir())
		tty := withTTY(t, "y\n")
		env := testEnv(t)
		c := common{user: true}
		if got := preflightInstallHost(env, h.sys, &c); got != adviceNone || tty.out.Len() != 0 || errOf(env) != "" {
			t.Fatalf("结果 = %v tty=%q stderr=%q", got, tty.out.String(), errOf(env))
		}
	})
}

// 先问「要不要改成仅当前用户」，选择继续系统级之后，还要核对用户级是不是已经装过。
func TestPreflightChecksTheOtherScopeAfterDecliningTheSwitch(t *testing.T) {
	h, _, _ := fakeRootHost(t)
	ulInstall(t, h, common{user: true}) // 这台主机上已经有用户级安装
	tty := withTTY(t, "n\nn\n")         // 第一问：不改（继续系统级）；第二问：两套并存也要继续？不
	c := common{}
	if got := preflightInstallHost(testEnv(t), h.sys, &c); got != adviceCancelled {
		t.Fatalf("结果 = %v，想要 adviceCancelled\n%s", got, tty.out.String())
	}
	if !strings.Contains(tty.out.String(), "已经装过「仅当前用户」") {
		t.Errorf("应提醒用户级已经装过:\n%s", tty.out.String())
	}
}

// ---------- 接进 cmdInstall ----------

func installOnFakeHost(t *testing.T, h *fakeHost, env Env, args ...string) int {
	t.Helper()
	old := installRealSys
	installRealSys = func() (sysOps, error) { return h.sys, nil }
	t.Cleanup(func() { installRealSys = old })
	return cmdInstall(context.Background(), args, env)
}

func TestCmdInstallOnFakeRootSwitchesToUserScopeAndPinsTheIdentity(t *testing.T) {
	h, admin, user := fakeRootHost(t)
	tty := withTTY(t, "\n")
	env := testEnv(t)
	if code := installOnFakeHost(t, h, env, "--server", "https://relay.example.com", "--holder", "embedded"); code != 0 {
		t.Fatalf("退出码 = %d\nstdout:\n%s\nstderr:\n%s\n终端:\n%s", code, outOf(env), errOf(env), tty.out.String())
	}
	const userManifest = "/root/.config/relaymesh/supervise/relaymesh-agent.json"
	if !h.exists(userManifest) || h.exists(ulSystemAgent) {
		t.Fatalf("应装成用户级（%s），不该有系统级清单（%s）: user=%v system=%v", userManifest, ulSystemAgent, h.exists(userManifest), h.exists(ulSystemAgent))
	}
	if m := ulManifest(t, h, userManifest); m.DataDir != user {
		t.Errorf("清单里的数据目录应是普通用户的默认位置 %s，得到 %q", user, m.DataDir)
	}
	userCode, _, err := peekMachineCode(user)
	if err != nil {
		t.Fatalf("身份应创建在 %s: %v", user, err)
	}
	if _, _, err := peekMachineCode(admin); err == nil {
		t.Errorf("管理员默认位置 %s 不该冒出第二个身份", admin)
	}
	if !strings.Contains(outOf(env), userCode) {
		t.Errorf("安装结果里应打印这个机器码 %s:\n%s", userCode, outOf(env))
	}
}

func TestCmdInstallOnFakeRootKeepsSystemInstallWhenTheUserSaysNo(t *testing.T) {
	h, _, _ := fakeRootHost(t)
	withTTY(t, "n\n")
	env := testEnv(t)
	dataDir := t.TempDir()
	if code := installOnFakeHost(t, h, env, "--server", "https://relay.example.com", "--holder", "embedded", "--data-dir", dataDir); code != 0 {
		t.Fatalf("退出码 = %d\nstdout:\n%s\nstderr:\n%s", code, outOf(env), errOf(env))
	}
	if !h.exists(ulSystemAgent) || h.exists("/root/.config/relaymesh/supervise/relaymesh-agent.json") {
		t.Fatal("使用者选择继续系统级时，应照旧装系统级")
	}
}

func TestCmdInstallOnFakeRootCancelsWithoutInstallingAnything(t *testing.T) {
	h, _, _ := fakeRootHost(t)
	withTTY(t, "") // 终端那头没有人回答
	env := testEnv(t)
	if code := installOnFakeHost(t, h, env, "--server", "https://relay.example.com", "--holder", "embedded", "--data-dir", t.TempDir()); code != 1 {
		t.Fatalf("没有有效回答应以退出码 1 取消，得到 %d\nstdout:\n%s\nstderr:\n%s", code, outOf(env), errOf(env))
	}
	for _, p := range []string{ulSystemAgent, ulSystemHolder, "/root/.config/relaymesh/supervise/relaymesh-agent.json", ulSystemBin} {
		if h.exists(p) {
			t.Errorf("取消时不该留下 %s", p)
		}
	}
	if len(h.cmds) != 0 {
		t.Errorf("取消时不该执行任何系统命令: %v", h.cmds)
	}
}

func TestCmdInstallWithoutTerminalOnFakeRootInstallsAsRequested(t *testing.T) {
	h, _, _ := fakeRootHost(t)
	withoutTerminal(t)
	env := testEnv(t)
	if code := installOnFakeHost(t, h, env, "--server", "https://relay.example.com", "--holder", "embedded", "--data-dir", t.TempDir()); code != 0 {
		t.Fatalf("退出码 = %d\nstdout:\n%s\nstderr:\n%s", code, outOf(env), errOf(env))
	}
	if !h.exists(ulSystemAgent) {
		t.Fatal("没有终端时按命令原样安装系统级（自动化脚本的行为不变）")
	}
	if !strings.Contains(errOf(env), "没有终端可以确认") {
		t.Errorf("应提示过:\n%s", errOf(env))
	}
}
