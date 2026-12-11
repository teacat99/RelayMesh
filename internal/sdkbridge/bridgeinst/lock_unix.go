//go:build unix

package bridgeinst

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// lockLayout 抢 <状态目录>/bridge/.lock 的独占 flock（非阻塞）：同一台主机同时只有一个安装 / 回退。
// flock 随进程退出由内核释放，崩溃与 kill -9 都不会留下死锁；描述符是 close-on-exec，桥拿不到它。
func lockLayout(l Layout) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(l.Root, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, wrapf(CodeLocalIO, err, "打不开安装锁文件：%v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errf(CodeBusy, "这台主机上已经有一个桥的安装 / 回退在进行，等它结束再试")
		}
		return nil, wrapf(CodeLocalIO, err, "抢安装锁失败：%v", err)
	}
	return func() { _ = f.Close() }, nil
}

// freeBytes 返回 dir 所在分区对普通用户可用的字节数。
func freeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
