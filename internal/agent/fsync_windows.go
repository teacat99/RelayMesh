//go:build windows

package agent

// Windows 不允许对目录句柄做 FlushFileBuffers（打开目录需要 FILE_FLAG_BACKUP_SEMANTICS，且刷新目录项没有等价物）：
// 文件内容的 fsync 已经由调用方完成，NTFS 的元数据日志保证重命名本身的原子与持久。
func syncDir(string) error { return nil }
