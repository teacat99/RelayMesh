//go:build unix

package sdkbridge

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
)

// 私有临时目录（方案 §15，P2 实测的缺陷）：桥把令牌目录（cursor-sdk-bridge-*/auth-token）和模型命令的临时文件放在 TMPDIR 下，
// 正常关闭时桥会自己删令牌目录；垫片被 kill -9 / OOM 杀掉时来不及清，就会一直留在共用的 /tmp 里（真桥 kill -9 后实测留下了）。
// 所以每个运行给桥一个私有的 TMPDIR：状态目录下的 tmp/scratch-<n>，由 tmp/scratch-<n>.lock 的 flock 独占
// （进程一退出内核就释放，被 kill -9 也一样；描述符是 close-on-exec，桥拿不到）。
// 抢到某个 n 时先把它清空重建：上一个占着它的垫片若是被杀掉的，遗留的东西就在这一刻被扫掉——
// 不需要单独的清扫进程，也不会有「清掉别人正在用的目录」的竞态（没抢到锁就绝不碰目录）；运行结束时再清一次。

// scratchLimit 是名额编号的上限（同时在跑的运行远少于它）；测试里调小。
var scratchLimit = 4096

// scratchWipe 是清目录的函数；测试里替换它来模拟「清不掉」。
var scratchWipe = wipeDir

// AcquireScratch 抢一个私有临时目录（dir 是 <状态目录>/tmp）。返回目录路径与 release（可重复调用：先删目录再放锁）。
// 目录里原有的内容一律清掉；某个名额清不干净（权限怪异的遗留）就跳过它试下一个。
func AcquireScratch(dir string) (string, func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("sdkbridge: 建私有临时目录的父目录失败：%w", err)
	}
	var lastErr error
	for n := 0; n < scratchLimit; n++ {
		name := "scratch-" + strconv.Itoa(n)
		lock, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			lastErr = err
			continue
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = lock.Close() // 被别的运行占着
			continue
		}
		p := filepath.Join(dir, name)
		if err := scratchWipe(p); err != nil {
			lastErr = err
			_ = lock.Close()
			continue
		}
		if err := os.Mkdir(p, 0o700); err != nil {
			lastErr = err
			_ = lock.Close()
			continue
		}
		var once sync.Once
		return p, func() {
			once.Do(func() {
				_ = scratchWipe(p)
				_ = lock.Close() // 关闭描述符即释放 flock
			})
		}, nil
	}
	if lastErr != nil {
		return "", nil, fmt.Errorf("%w：%v", ErrNoScratch, lastErr)
	}
	return "", nil, ErrNoScratch
}
