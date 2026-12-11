package agent

import (
	"io"
	"os"
	"path/filepath"
)

// 持久化原语：升级是「换掉正在被服务管理器拉起的程序」，一次断电、一次内核崩溃都不能让它停在半截状态。
//
// 光有「写临时文件再 rename」只能挡住进程崩溃：rename 是原子的，但内核可能把「改名」先落盘、而文件内容还在页缓存里，
// 断电后得到一个名字对、内容为空（或半截）的可执行文件。所以顺序必须是：写完内容 → fsync 文件 → rename → fsync 目录。
// 事务日志（upgradetxn.go）的每一次状态变化也走同样的顺序，恢复逻辑才能相信「读到的就是落盘的」。

// SyncDir 把目录项的改动（新建、重命名、删除）落到磁盘；rename 之后调用，保证改名本身不会因断电而回到改名之前。
// Windows 不支持对目录做 fsync，那里是空操作；个别文件系统不支持目录 fsync（EINVAL / ENOTSUP）时也当作已尽力。
func SyncDir(dir string) error { return syncDir(dir) }

// InstallBinary 原子且持久地把 src 复制到 dst（可执行权限 0755）：先写同目录的临时文件并 fsync，再重命名，最后 fsync 目录。
// 崩溃或断电之后，dst 要么是完整的旧文件，要么是完整的新文件，不会是半截或空文件；失败时清理临时文件。
// src 与 dst 已经是同一个文件时什么都不做。
func InstallBinary(src, dst string) error {
	if a, errA := os.Stat(src); errA == nil {
		if b, errB := os.Stat(dst); errB == nil && os.SameFile(a, b) {
			return nil // 已经在目标位置
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, TempPrefix(dst)+"*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := RenameReplace(name, dst); err != nil {
		cleanup()
		return err
	}
	return SyncDir(dir)
}

// TempPrefix 是 dst 的临时文件名前缀（与 os.CreateTemp 的模式配合）；崩溃遗留的临时文件靠它认出来清理（SweepTemp）。
func TempPrefix(dst string) string { return ".tmp-" + filepath.Base(dst) + "-" }

// WriteFileAtomic 先写同目录的临时文件并 fsync，再原子替换目标文件并 fsync 目录；权限在内容写入之前就收紧（见 restrictFile）。
// 用于需要「读到的一定是完整内容」的小文件：身份、开关、上线标记、升级结果与事务日志。
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	return writeFileAtomic(path, data, perm)
}
