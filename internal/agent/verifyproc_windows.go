//go:build windows

package agent

import (
	"os/exec"
	"syscall"
)

// createNoWindow 是 CREATE_NO_WINDOW：Agent 是无窗口版（图形界面子系统，没有控制台），它启动控制台程序时
// 系统默认会给子进程新建一个控制台窗口，用户会看到一个黑框一闪而过。
const createNoWindow = 0x08000000

// prepareVersionCmd 设置「运行新程序取版本号」的子进程：不弹控制台窗口。环境沿用 Agent 的：
// Windows 程序离不开 SystemRoot 等系统变量，不能像类 Unix 那样只留一个 PATH。
func prepareVersionCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
