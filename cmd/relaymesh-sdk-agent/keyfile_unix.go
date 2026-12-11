//go:build unix

package main

import (
	"os"
	"syscall"
)

// openNoFollow 打开文件；最后一级是符号链接就失败（O_NOFOLLOW）。
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// ownedByCurrentUser：文件属主是当前（有效）用户。
func ownedByCurrentUser(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}
