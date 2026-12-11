//go:build linux

package sdkbridge

import (
	"os"
	"strconv"
	"syscall"
)

// platformSysProcAttr：桥放进自己的进程组（便于整组发信号与统计内存），并设 Pdeathsig——垫片被 kill -9 时内核带走桥。
// 注意 Pdeathsig 绑的是「创建子进程的那个线程」：Launch 在一个锁定了系统线程的协程里启动并 Wait 桥，线程活到桥退出。
func platformSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// setOOMScoreAdj 调高（调低需要特权）桥的 oom_score_adj：内存吃紧时内核先杀桥，而不是别的进程。
func setOOMScoreAdj(pid, adj int) error {
	return os.WriteFile("/proc/"+strconv.Itoa(pid)+"/oom_score_adj", []byte(strconv.Itoa(adj)), 0o644)
}

// 进程组的内存 / 进程数 / CPU 采样（/proc 解析）在共用包 internal/procstats 里（#407），见 stats.go 的 groupStats。
