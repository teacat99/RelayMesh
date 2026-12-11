package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Windows 上会话守护进程的程序文件（#364）。
//
// Windows 上 Agent 与会话守护进程各是一个计划任务、各用自己的程序文件（<名>-holderw.exe，安装时从已安装的 Agent 复制并改成无窗口版）。
// 升级只在「守护进程没在运行」时才刷新这份文件（运行中的守护进程持有着映像、里面还有会话，不能动）；Web 一键升级的升级器完全不碰它。
// 而 holder restart 在 Windows 上只是让守护进程退出、再启动同一个计划任务——这份文件不换，重启与开机都只会把旧代码复活：
// 真机上守护进程的进程是 11 月启动的，跑的却是 10 月初装进去的程序，卡片永远显示「守护进程较旧」。
//
// 所以 holder restart 在守护进程退出之后、启动计划任务之前，把这份文件换成已安装的 Agent 程序（同一份代码的无窗口版）：
// 旧文件先备份成 .prev，新守护进程没起来时可以还原（见 restoreWindowsHolderImage）。
// 只有这一个时机会换：不带 --drain 的 holder restart（带 --drain 时进程是自己排空后退出的，之后由计划任务的看门狗用磁盘上的文件拉起，这里没有机会）。

// holderImageWait 是等刚退出的守护进程放开映像文件的上限。
const holderImageWait = 6 * time.Second

// holderImageRefresh 是一次「守护进程程序文件换新」的结果。
type holderImageRefresh struct {
	// Image 是守护进程的程序文件。
	Image string
	// Prev 是换新前的备份；非空表示这次确实换过，新守护进程没起来时用它还原。
	Prev string
	// UpToDate 表示这份文件本来就和已安装的 Agent 一致，不需要换。
	UpToDate bool
	// Skipped 是没换的原因（一句话，给人看）；换了或已是最新时为空。
	Skipped string
}

// holderKick 是「让计划任务启动守护进程」的结果。
type holderKick struct {
	// Task 是被启动的计划任务名。
	Task string
	// Refresh 是启动之前对程序文件做的事（refresh=false 或没走到这一步时为零值）。
	Refresh holderImageRefresh
}

// guiImageMatches 判断 dst 是不是 src 的无窗口版（也就是 copyAsGUI(src, dst) 之后的样子）。
func guiImageMatches(src, dst string) (bool, error) {
	want, err := os.ReadFile(src)
	if err != nil {
		return false, err
	}
	if _, err := patchPESubsystem(want, peSubsystemGUI); err != nil {
		return false, fmt.Errorf("%s: %w", src, err)
	}
	have, err := os.ReadFile(dst)
	if err != nil {
		return false, err
	}
	return bytes.Equal(want, have), nil
}

// refreshWindowsHolderImage 把守护进程的程序文件换成已安装的 Agent 程序（无窗口版）。调用时守护进程应已退出。
// 任何一步做不成都保持原样并在 Skipped 里说明，不返回错误：换不了新只是这次守护进程仍是旧版本，不该挡住重启本身。
func refreshWindowsHolderImage(env Env, w winOps, sc winScope) holderImageRefresh {
	name := installedName(env)
	src := filepath.Join(sc.binDir, name+".exe")
	dst := filepath.Join(sc.binDir, name+"-holderw.exe")
	rf := holderImageRefresh{Image: dst}

	if _, err := os.Stat(dst); err != nil {
		rf.Skipped = "没找到守护进程的程序文件 " + dst + "，保持原样"
		return rf
	}
	if _, err := os.Stat(src); err != nil {
		rf.Skipped = "没找到已安装的 Agent 程序 " + src + "，无法换新"
		return rf
	}
	// 刚报告「已退出」的进程可能还在收尾，映像文件要再过一会儿才会被放开。
	if !w.waitGone(dst, holderImageWait) {
		rf.Skipped = "守护进程的程序文件仍被运行中的进程占用，没有换（它没有真正退出？）"
		return rf
	}
	same, err := guiImageMatches(src, dst)
	if err != nil {
		rf.Skipped = "无法比较新旧程序文件（" + err.Error() + "），保持原样"
		return rf
	}
	if same {
		rf.UpToDate = true
		return rf
	}
	prev := dst + prevSuffix
	if err := installBinary(dst, prev); err != nil {
		rf.Skipped = "备份旧的守护进程程序文件失败（" + err.Error() + "），没有换"
		return rf
	}
	if err := copyAsGUI(src, dst); err != nil {
		rf.Skipped = "换上新的守护进程程序文件失败（" + err.Error() + "），保持原样"
		return rf
	}
	rf.Prev = prev
	return rf
}

// restoreWindowsHolderImage 把备份的旧程序文件放回去（换新之后新守护进程没起来时用）。没有备份时什么也不做。
func restoreWindowsHolderImage(rf holderImageRefresh) error {
	if rf.Prev == "" {
		return nil
	}
	return installBinary(rf.Prev, rf.Image)
}

// printHolderRefresh 向用户说明这次对守护进程程序文件做了什么（换了 / 本来就是最新 / 没换及原因）。
func printHolderRefresh(env Env, rf holderImageRefresh) {
	switch {
	case rf.Prev != "":
		env.printf("已把守护进程的程序文件换成已安装的新版本（旧文件备份在 %s）。\n", rf.Prev)
	case rf.Skipped != "":
		env.printf("提示：%s；这次启动的守护进程可能仍是旧版本。\n", rf.Skipped)
	}
}
