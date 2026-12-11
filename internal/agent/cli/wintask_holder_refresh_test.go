package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #364：Windows 上 holder restart 只会让计划任务启动同一份旧的守护进程程序文件，守护进程永远换不了新。
// 这里验证「启动之前先把程序文件换成已安装的 Agent」的各种情形。

// holderRefreshFixture 装好一台带守护进程的 Windows（系统级），并让守护进程处于「已退出」状态——
// 这正是 holder restart 在守护进程退出之后、启动计划任务之前所处的状态。
func holderRefreshFixture(t *testing.T) (*fakeWin, winScope, winInstallResult) {
	t.Helper()
	f := newFakeWin(t, true)
	res, err := doInstallWindows(testEnv(t), winHolderCfg(t, common{}), f.w)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := f.w.scopeOf(false)
	if err != nil {
		t.Fatal(err)
	}
	f.running[res.HolderTaskBinPath] = false
	return f, sc, res
}

// installNewerAgent 模拟「升级把已安装的 Agent 程序换成了新版本」：控制台版换成新内容（守护进程的文件不动）。
func installNewerAgent(t *testing.T, res winInstallResult) []byte {
	t.Helper()
	newer := append(makePE(0x20b, peSubsystemCUI), []byte("-newer-agent")...)
	if err := os.WriteFile(res.BinPath, newer, 0o755); err != nil {
		t.Fatal(err)
	}
	return newer
}

// guiOf 返回 image 改成无窗口子系统之后的样子（也就是 copyAsGUI 应当写出的内容）。
func guiOf(t *testing.T, image []byte) []byte {
	t.Helper()
	out := append([]byte(nil), image...)
	if _, err := patchPESubsystem(out, peSubsystemGUI); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRefreshWindowsHolderImage(t *testing.T) {
	t.Run("换新：旧文件备份成 .prev，守护进程文件变成已安装 Agent 的无窗口版", func(t *testing.T) {
		f, sc, res := holderRefreshFixture(t)
		oldHolder := readFile(t, res.HolderTaskBinPath)
		newer := installNewerAgent(t, res)

		rf := refreshWindowsHolderImage(testEnv(t), f.w, sc)
		if rf.Skipped != "" || rf.UpToDate || rf.Prev != res.HolderTaskBinPath+prevSuffix || rf.Image != res.HolderTaskBinPath {
			t.Fatalf("应换新并给出备份路径: %+v", rf)
		}
		if got := readFile(t, res.HolderTaskBinPath); !bytes.Equal(got, guiOf(t, newer)) {
			t.Fatal("守护进程的程序文件应变成已安装 Agent 的无窗口版")
		}
		if got := readFile(t, rf.Prev); !bytes.Equal(got, oldHolder) {
			t.Fatal("备份应是换新前的内容")
		}
		// 已安装的 Agent 本身不被改动。
		if got := readFile(t, res.BinPath); !bytes.Equal(got, newer) {
			t.Fatal("已安装的 Agent 程序不该被动")
		}
	})

	t.Run("已是最新：什么也不动，也不留备份", func(t *testing.T) {
		f, sc, res := holderRefreshFixture(t)
		before := readFile(t, res.HolderTaskBinPath)

		rf := refreshWindowsHolderImage(testEnv(t), f.w, sc)
		if !rf.UpToDate || rf.Prev != "" || rf.Skipped != "" {
			t.Fatalf("本来就一致时应标为已是最新: %+v", rf)
		}
		if !bytes.Equal(readFile(t, res.HolderTaskBinPath), before) {
			t.Fatal("文件不该被改动")
		}
		if _, err := os.Stat(res.HolderTaskBinPath + prevSuffix); err == nil {
			t.Fatal("已是最新时不该留下备份")
		}
	})

	t.Run("守护进程的文件仍被占用：不动并说明原因", func(t *testing.T) {
		f, sc, res := holderRefreshFixture(t)
		before := readFile(t, res.HolderTaskBinPath)
		installNewerAgent(t, res)
		f.running[res.HolderTaskBinPath] = true // 进程没有真正退出

		rf := refreshWindowsHolderImage(testEnv(t), f.w, sc)
		if rf.Prev != "" || rf.UpToDate || !strings.Contains(rf.Skipped, "占用") {
			t.Fatalf("应因文件被占用而跳过: %+v", rf)
		}
		if !bytes.Equal(readFile(t, res.HolderTaskBinPath), before) {
			t.Fatal("被占用时不该改动文件")
		}
	})

	t.Run("找不到守护进程的程序文件或已安装的 Agent：不动并说明原因", func(t *testing.T) {
		f, sc, res := holderRefreshFixture(t)
		installNewerAgent(t, res)
		holder := res.HolderTaskBinPath
		if err := os.Rename(holder, holder+".gone"); err != nil {
			t.Fatal(err)
		}
		rf := refreshWindowsHolderImage(testEnv(t), f.w, sc)
		if rf.Prev != "" || !strings.Contains(rf.Skipped, "守护进程的程序文件") {
			t.Fatalf("守护进程文件缺失时应跳过: %+v", rf)
		}
		if _, err := os.Stat(holder); err == nil {
			t.Fatal("缺失的守护进程文件不该被凭空创建")
		}
		if err := os.Rename(holder+".gone", holder); err != nil {
			t.Fatal(err)
		}

		if err := os.Remove(res.BinPath); err != nil {
			t.Fatal(err)
		}
		rf = refreshWindowsHolderImage(testEnv(t), f.w, sc)
		if rf.Prev != "" || !strings.Contains(rf.Skipped, "已安装的 Agent 程序") {
			t.Fatalf("已安装的 Agent 缺失时应跳过: %+v", rf)
		}
	})

	t.Run("新程序不是合法的 Windows 可执行文件：保持原样", func(t *testing.T) {
		f, sc, res := holderRefreshFixture(t)
		before := readFile(t, res.HolderTaskBinPath)
		if err := os.WriteFile(res.BinPath, []byte("not a PE"), 0o755); err != nil {
			t.Fatal(err)
		}
		rf := refreshWindowsHolderImage(testEnv(t), f.w, sc)
		if rf.Prev != "" || !strings.Contains(rf.Skipped, "无法比较") {
			t.Fatalf("应因无法识别程序文件而跳过: %+v", rf)
		}
		if !bytes.Equal(readFile(t, res.HolderTaskBinPath), before) {
			t.Fatal("文件不该被改动")
		}
	})
}

func TestRestoreWindowsHolderImage(t *testing.T) {
	f, sc, res := holderRefreshFixture(t)
	oldHolder := readFile(t, res.HolderTaskBinPath)
	installNewerAgent(t, res)
	rf := refreshWindowsHolderImage(testEnv(t), f.w, sc)
	if rf.Prev == "" {
		t.Fatalf("前提：应已换新: %+v", rf)
	}
	if err := restoreWindowsHolderImage(rf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readFile(t, res.HolderTaskBinPath), oldHolder) {
		t.Fatal("还原后守护进程文件应回到换新前的内容")
	}
	// 没换过（没有备份）：什么也不做。
	if err := restoreWindowsHolderImage(holderImageRefresh{Image: res.HolderTaskBinPath}); err != nil {
		t.Fatalf("没有备份时应是空操作: %v", err)
	}
	// 备份丢了：如实报错。
	if err := restoreWindowsHolderImage(holderImageRefresh{Image: res.HolderTaskBinPath, Prev: filepath.Join(t.TempDir(), "nope.prev")}); err == nil {
		t.Fatal("备份不存在时应报错")
	}
}

func TestKickWindowsHolderTaskRefreshesImageFirst(t *testing.T) {
	t.Run("refresh：启动计划任务的那一刻，程序文件已经是新的", func(t *testing.T) {
		f, _, res := holderRefreshFixture(t)
		newer := installNewerAgent(t, res)
		var atRun []byte
		inner := f.w.run
		f.w.run = func(name string, args ...string) (string, error) {
			if name == "schtasks" && len(args) > 0 && args[0] == "/Run" && strings.HasPrefix(args[2], winHolderTaskName) {
				atRun = readFile(t, res.HolderTaskBinPath)
			}
			return inner(name, args...)
		}
		f.cmds = nil
		k, err := kickWindowsHolderTask(testEnv(t), f.w, true)
		if err != nil {
			t.Fatal(err)
		}
		if k.Task != winHolderTaskName || k.Refresh.Prev == "" {
			t.Fatalf("应启动守护进程任务并报告换过文件: %+v", k)
		}
		if !bytes.Equal(atRun, guiOf(t, newer)) {
			t.Fatal("启动任务那一刻守护进程的程序文件应已是新的，否则重启只会把旧代码复活")
		}
	})

	t.Run("不 refresh：程序文件不动", func(t *testing.T) {
		f, _, res := holderRefreshFixture(t)
		before := readFile(t, res.HolderTaskBinPath)
		installNewerAgent(t, res)
		k, err := kickWindowsHolderTask(testEnv(t), f.w, false)
		if err != nil {
			t.Fatal(err)
		}
		if k.Refresh != (holderImageRefresh{}) || !bytes.Equal(readFile(t, res.HolderTaskBinPath), before) {
			t.Fatalf("refresh=false 不该碰程序文件: %+v", k)
		}
	})

	t.Run("启动失败：仍带着换新的结果返回，调用方才能还原", func(t *testing.T) {
		f, _, res := holderRefreshFixture(t)
		installNewerAgent(t, res)
		f.failOn["schtasks /Run"] = errors.New("exit status 1")
		f.outOn["schtasks /Run"] = "拒绝访问"
		k, err := kickWindowsHolderTask(testEnv(t), f.w, true)
		if err == nil || !strings.Contains(err.Error(), "拒绝访问") {
			t.Fatalf("应带原因失败: %v", err)
		}
		if k.Task != winHolderTaskName || k.Refresh.Prev == "" {
			t.Fatalf("失败时也要返回任务名与换新结果: %+v", k)
		}
	})
}
