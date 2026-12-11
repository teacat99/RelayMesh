//go:build !windows

package agent

import (
	"errors"
	"syscall"
)

// processAlive 判断 pid 对应的进程是否还在：kill(pid, 0) 不发信号，只检查进程是否存在。
// EPERM 表示进程在、只是不属于我们（也算活着）；ESRCH 表示已经没有这个进程。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}
