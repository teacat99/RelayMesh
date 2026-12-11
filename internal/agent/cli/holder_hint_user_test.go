package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
)

// #367：Windows「用户级 + 最高权限」安装的守护进程与身份在用户目录里（%LocalAppData%），
// 而这类安装只能在管理员窗口里升级 / 重启，管理员窗口不带选项的 holder 命令默认去连系统级（%ProgramData%）的套接字。
// 升级 / 安装结束时印出的 holder restart 提示曾经不带 --holder-socket，在管理员窗口里照抄就连错、报「没有运行」。
// 这里验证：提示在需要时带上用户级套接字、不需要时不多此一举；手敲命令连不上时能认出这种情形并给出确切的选项。

const (
	hintProgramDataDir = `C:\ProgramData\RelayMesh\Agent`
	hintUserDataDir    = `C:\Users\alice\AppData\Local\RelayMesh\Agent`
	hintSysExe         = `C:\Program Files\RelayMesh Agent\relaymesh-agent.exe`
	hintUserExe        = `C:\Users\alice\AppData\Local\Programs\RelayMesh Agent\relaymesh-agent.exe`
)

// winIvOf 造一个 Windows 的 invocation：默认套接字按真机上 DefaultDataDir 的规则——管理员指向系统级、普通用户指向用户级。
func winIvOf(elevated bool) invocation {
	iv := ivOf("windows", elevated, "", false)
	iv.userDataDir = hintUserDataDir
	if elevated {
		iv.defaultSocket = holder.SocketPath(hintProgramDataDir)
	} else {
		iv.defaultSocket = holder.SocketPath(hintUserDataDir)
	}
	return iv
}

// existsOf 造一个「只有这些路径存在」的判断。
func existsOf(paths ...string) func(string) bool {
	return func(p string) bool {
		for _, x := range paths {
			if x == p {
				return true
			}
		}
		return false
	}
}

func TestRestartHintCarriesUserSocketInElevatedWindow(t *testing.T) {
	userSocket := holder.SocketPath(hintUserDataDir)
	// 「用户 + 管理员」安装在管理员窗口里升级：默认套接字是系统级的，提示必须带上用户级的那个
	got := winIvOf(true).restartHint(envProg("relaymesh-agent"), hintUserExe, userSocket)
	want := "& '" + hintUserExe + "' holder restart --holder-socket " + psQuote(userSocket)
	assertCommandOwnLine(t, got, want)
	if !strings.HasSuffix(got, want) {
		t.Fatalf("命令之后不该再跟任何文字: %q", got)
	}
	if lead, at := strings.Index(got, "以管理员身份运行"), strings.Index(got, want); lead < 0 || at < 0 || lead > at {
		t.Fatalf("管理员说明要写在命令前面: %s", got)
	}
}

func TestRestartHintOmitsSocketWhenItIsTheDefault(t *testing.T) {
	// 系统级安装 + 管理员窗口：默认套接字就是系统级的，不多此一举
	sys := winIvOf(true).restartHint(envProg("relaymesh-agent"), hintSysExe, holder.SocketPath(hintProgramDataDir))
	assertCommandOwnLine(t, sys, "& '"+hintSysExe+"' holder restart")
	// 用户级（最低权限）安装 + 普通窗口：默认套接字就是用户级的
	user := winIvOf(false).restartHint(envProg("relaymesh-agent"), hintUserExe, holder.SocketPath(hintUserDataDir))
	assertCommandOwnLine(t, user, "& '"+hintUserExe+"' holder restart")
	for name, got := range map[string]string{"系统级": sys, "用户级": user} {
		if strings.Contains(got, "--holder-socket") {
			t.Errorf("%s：套接字就是默认位置，不该带 --holder-socket: %s", name, got)
		}
	}
}

func TestUserHolderHint(t *testing.T) {
	userSocket := holder.SocketPath(hintUserDataDir)
	elev := winIvOf(true)
	has := existsOf(hintUserDataDir)

	t.Run("管理员窗口 + 有用户级数据目录：给出确切的选项（独占一行）", func(t *testing.T) {
		got := userHolderHint(elev, elev.defaultSocket, has)
		for _, want := range []string{"用户级数据目录 " + hintUserDataDir, "它的套接字在 " + userSocket, "restart 换成 status"} {
			if !strings.Contains(got, want) {
				t.Fatalf("提示里缺少 %q:\n%s", want, got)
			}
		}
		assertCommandOwnLine(t, got, "--holder-socket "+psQuote(userSocket))
		if !strings.HasSuffix(got, "--holder-socket "+psQuote(userSocket)) {
			t.Fatalf("选项之后不该再跟任何文字: %q", got)
		}
	})
	t.Run("普通窗口：不提示（默认就是用户级套接字）", func(t *testing.T) {
		iv := winIvOf(false)
		if got := userHolderHint(iv, iv.defaultSocket, has); got != "" {
			t.Fatalf("普通窗口不该有提示: %s", got)
		}
	})
	t.Run("提示写的是「当前是管理员窗口」：不是管理员时即使默认套接字指向系统级也不出现", func(t *testing.T) {
		iv := winIvOf(false)
		iv.defaultSocket = elev.defaultSocket
		if got := userHolderHint(iv, iv.defaultSocket, has); got != "" {
			t.Fatalf("不是管理员窗口，不能说「当前是管理员窗口」: %s", got)
		}
	})
	t.Run("使用者明确指了别的套接字：不替他猜", func(t *testing.T) {
		if got := userHolderHint(elev, `C:\custom\holder.sock`, has); got != "" {
			t.Fatalf("明确指了套接字，不该提示: %s", got)
		}
	})
	t.Run("本来连的就是用户级套接字：不误导", func(t *testing.T) {
		if got := userHolderHint(elev, userSocket, has); got != "" {
			t.Fatalf("已经在连用户级套接字，不该再让人加选项: %s", got)
		}
	})
	t.Run("没有用户级数据目录：不提示", func(t *testing.T) {
		if got := userHolderHint(elev, elev.defaultSocket, existsOf()); got != "" {
			t.Fatalf("没装过用户级就不该提示: %s", got)
		}
	})
	t.Run("没取到用户级数据目录：不提示", func(t *testing.T) {
		iv := winIvOf(true)
		iv.userDataDir = ""
		if got := userHolderHint(iv, iv.defaultSocket, has); got != "" {
			t.Fatalf("没有数据目录可指，不该提示: %s", got)
		}
	})
	t.Run("不是 Windows：不提示", func(t *testing.T) {
		iv := ivOf("linux", true, "", true)
		iv.userDataDir = "/home/alice/.local/state/relaymesh-agent"
		if got := userHolderHint(iv, iv.defaultSocket, existsOf(iv.userDataDir)); got != "" {
			t.Fatalf("Linux 不该有这段提示: %s", got)
		}
	})
}

func TestDescribeDialErrorWithUserLevelHint(t *testing.T) {
	userSocket := holder.SocketPath(hintUserDataDir)
	env := envProg("relaymesh-agent")

	t.Run("管理员窗口连不上默认套接字：认出用户级安装并给出选项", func(t *testing.T) {
		iv := winIvOf(true)
		got := describeDialErrorWith(env, iv, holder.ErrNotRunning, iv.defaultSocket, existsOf(hintUserDataDir))
		if !strings.Contains(got, "会话守护进程没有运行（套接字 "+iv.defaultSocket+"）") {
			t.Fatalf("原来的报错要保留: %s", got)
		}
		assertCommandOwnLine(t, got, "--holder-socket "+psQuote(userSocket))
	})
	t.Run("普通窗口 + 系统级安装：仍是原来的系统级提示，不出现用户级选项", func(t *testing.T) {
		iv := winIvOf(false)
		_, sysDir := systemHolderPaths("windows")
		got := describeDialErrorWith(env, iv, holder.ErrNotRunning, iv.defaultSocket, existsOf(sysDir, hintUserDataDir))
		if !strings.Contains(got, "系统级服务") || strings.Contains(got, "--holder-socket") {
			t.Fatalf("应只给系统级提示: %s", got)
		}
	})
	t.Run("什么都没装：只有原来的一句报错", func(t *testing.T) {
		iv := winIvOf(true)
		got := describeDialErrorWith(env, iv, holder.ErrNotRunning, iv.defaultSocket, existsOf())
		if want := "会话守护进程没有运行（套接字 " + iv.defaultSocket + "）"; got != want {
			t.Fatalf("得到 %q，期望 %q", got, want)
		}
	})
}

// 下面两个用真的 doInstallWindows / doUpgradeWindows 走一遍：提示里的套接字来自安装实际用的数据目录，不是写死的。

func TestInstallWindowsRunningHolderHintCarriesUserSocketWhenElevated(t *testing.T) {
	f := newFakeWin(t, true)
	c := winHolderCfg(t, common{user: true, highest: true})
	env := testEnv(t)
	if _, err := doInstallWindows(env, c, f.w); err != nil {
		t.Fatal(err)
	}
	newerExe(t, f)
	res, err := doInstallWindows(env, c, f.w) // 守护进程还在跑：重装保留它，并提示怎么换上新版本
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "holder restart") {
		t.Fatalf("应提示用 holder restart 换上新版本: %v", res.Notes)
	}
	sock := holder.SocketPath(filepath.Join(f.w.localApp, "RelayMesh", "Agent"))
	assertCommandLineEndsWith(t, res.Notes[0], "holder restart --holder-socket "+psQuote(sock))
	if !strings.Contains(res.Notes[0], "以管理员身份运行") {
		t.Fatalf("最高权限的守护进程要在管理员窗口里重启，提示里要说: %s", res.Notes[0])
	}
}

func TestUpgradeWindowsHolderHintCarriesUserSocketWhenElevated(t *testing.T) {
	f := newFakeWin(t, true)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winHolderCfg(t, common{user: true, highest: true}), f.w); err != nil {
		t.Fatal(err)
	}
	newerExe(t, f)
	res, err := doUpgradeWindows(env, f.w, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.HolderState != "kept" || len(res.Notes) != 1 {
		t.Fatalf("运行中的守护进程应保持不动并给出提示: %+v", res)
	}
	sock := holder.SocketPath(filepath.Join(f.w.localApp, "RelayMesh", "Agent"))
	assertCommandLineEndsWith(t, res.Notes[0], "holder restart --holder-socket "+psQuote(sock))
	if !strings.Contains(res.Notes[0], "以管理员身份运行") {
		t.Fatalf("最高权限的守护进程要在管理员窗口里重启，提示里要说: %s", res.Notes[0])
	}
}

func TestUpgradeWindowsHolderHintOmitsSocketForSystemInstall(t *testing.T) {
	// 对照：系统级安装在管理员窗口里升级——默认套接字就是它的，提示保持原样（不带 --holder-socket）
	f := newFakeWin(t, true)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winHolderCfg(t, common{}), f.w); err != nil {
		t.Fatal(err)
	}
	newerExe(t, f)
	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.HolderState != "kept" || len(res.Notes) != 1 {
		t.Fatalf("运行中的守护进程应保持不动并给出提示: %+v", res)
	}
	assertCommandLineEndsWith(t, res.Notes[0], "holder restart")
	if strings.Contains(res.Notes[0], "--holder-socket") {
		t.Fatalf("系统级安装的套接字就是管理员窗口的默认位置，不该带 --holder-socket: %s", res.Notes[0])
	}
}
