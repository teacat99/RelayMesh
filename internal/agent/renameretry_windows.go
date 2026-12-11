//go:build windows

package agent

import (
	"errors"
	"syscall"
)

// isTransientRenameError：改名失败的原因是不是 Windows 上常见的「文件暂时被别的程序占着」（见 renameretry.go）。
func isTransientRenameError(err error) bool {
	var errno syscall.Errno
	return errors.As(err, &errno) && isTransientWindowsErrno(uintptr(errno))
}
