//go:build !windows

package agent

// isTransientRenameError 在非 Windows 系统上恒为否：POSIX 的 rename 不会因为别的进程打开了文件而失败，
// 失败就是真的失败（权限、路径、跨文件系统……），重试没有意义。
func isTransientRenameError(error) bool { return false }
