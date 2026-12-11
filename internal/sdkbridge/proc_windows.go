//go:build windows

package sdkbridge

import (
	"os"
	"syscall"
)

// Windows：没有进程组 / Pdeathsig / oom_score_adj。关闭桥只能杀进程本身（它自己的子进程可能残留，文档写明）；
// 并发槽与内存看门狗不可用，靠运行超时兜底。

func platformSysProcAttr() *syscall.SysProcAttr { return nil }

func setOOMScoreAdj(pid, adj int) error { return nil }

// signalGroup 在 Windows 上只能结束进程本身。
func signalGroup(pid int, sig os.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	if err := p.Kill(); err != nil && err != os.ErrProcessDone {
		return err
	}
	return nil
}

func terminateSignal() os.Signal { return os.Interrupt }

func killSignal() os.Signal { return os.Kill }

// sameOwnerAndPrivate 在 Windows 上不检查（权限模型不同）。
func sameOwnerAndPrivate(info os.FileInfo) bool { return true }
