//go:build !windows

package agent

import (
	"os"
	"syscall"
)

// ownedByCurrentUser 判断目录是否属于当前用户：清理遗留目录时不碰别的用户的东西（共享的 /tmp 里会有）。
// 取不到属主信息时按「不是自己的」处理的话会让清理永远失效，所以这里只在能确认属主不同时才拒绝。
func ownedByCurrentUser(fi os.FileInfo) bool {
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Geteuid() {
		return false
	}
	return true
}
