//go:build linux

package supervise

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// instanceLock 是单实例锁：看护活着就一直持有锁文件上的 flock，进程结束（包括被 kill -9）时内核自动释放。
// flock 锁在打开的文件描述上，Go 打开的文件带 O_CLOEXEC，不会被子进程继承——否则看护死了、孤儿子进程还攥着锁，
// 新的看护就永远起不来。
type instanceLock struct{ f *os.File }

func acquireLock(ref Ref) (*instanceLock, error) {
	if err := os.MkdirAll(ref.StateDir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(ref.LockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// 拿不到锁先重试几次再认定「已经有看护在运行」：状态 / 启动流程自己的探测（lockHeld）会短暂地持锁，
	// 别让它们与刚起来的看护撞上而误报。真有另一个看护时，多等的这几十毫秒无关紧要。
	var lockErr error
	for attempt := 0; attempt < lockAttempts; attempt++ {
		if lockErr = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); lockErr == nil {
			return &instanceLock{f: f}, nil
		}
		if !errors.Is(lockErr, syscall.EWOULDBLOCK) {
			break
		}
		time.Sleep(lockRetryGap)
	}
	_ = f.Close()
	if errors.Is(lockErr, syscall.EWOULDBLOCK) {
		return nil, ErrAlreadyRunning
	}
	return nil, lockErr
}

const (
	lockAttempts = 4
	lockRetryGap = 25 * time.Millisecond
)

func (l *instanceLock) release() { _ = l.f.Close() }

// lockHeld 用一次短暂的非阻塞加锁探测有没有看护在运行：拿不到锁就是有。锁文件不存在 = 从没运行过。
func lockHeld(ref Ref) (bool, error) {
	f, err := os.OpenFile(ref.LockPath(), os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}
