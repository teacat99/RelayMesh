//go:build unix && !linux

package sdkbridge

import "syscall"

// platformSysProcAttr：非 Linux 的类 Unix 系统没有 Pdeathsig，只放进自己的进程组（垫片正常退出与被信号终止时由垫片收拾桥；
// 被 kill -9 时桥会成为孤儿——文档写明）。
func platformSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// setOOMScoreAdj 在本平台没有对应机制。
func setOOMScoreAdj(pid, adj int) error { return nil }
