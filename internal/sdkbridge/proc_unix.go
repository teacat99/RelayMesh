//go:build unix

package sdkbridge

import (
	"os"
	"syscall"
)

// safeGroupPID 判断 pid 能不能拿来当进程组号发信号。kill(-pid, sig) 里 pid 为 0 时会变成「调用者自己的进程组」
// （把垫片和它的父进程一起带走），为 1 时变成 kill(-1)「所有能发信号的进程」；桥还没启动成功时 pid 就是 0，
// 所以这里兜一层，宁可什么都不做。
func safeGroupPID(pid int) bool { return pid > 1 }

// signalGroup 给进程组（桥与它的所有子进程，它们都在桥自己的进程组里：启动时 Setpgid）发信号。
// 进程组已经不存在不算错误；pid 不是合法的进程组号（见 safeGroupPID）时什么都不做。
func signalGroup(pid int, sig os.Signal) error {
	if !safeGroupPID(pid) {
		return nil
	}
	s, ok := sig.(syscall.Signal)
	if !ok {
		s = syscall.SIGTERM
	}
	if err := syscall.Kill(-pid, s); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

// terminateSignal 是请求桥「优雅退出」的信号。
func terminateSignal() os.Signal { return syscall.SIGTERM }

// killSignal 是强杀的信号。
func killSignal() os.Signal { return syscall.SIGKILL }

// sameOwnerAndPrivate 判断一个文件属主是当前用户、且组与其他人没有任何权限（令牌文件必须是这样）。
func sameOwnerAndPrivate(info os.FileInfo) bool {
	if info.Mode().Perm()&0o077 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return int(st.Uid) == os.Getuid()
}
