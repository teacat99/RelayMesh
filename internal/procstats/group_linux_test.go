//go:build linux

package procstats

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestGroupCountsProcsMemoryAndCPU(t *testing.T) {
	// 一个新进程组里空转的 sh：只有它自己（1 个进程），内存大于 0，CPU 时间随时间增长。
	cmd := exec.Command("sh", "-c", "while :; do :; done")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	pg := cmd.Process.Pid
	var st GroupStats
	deadline := time.Now().Add(5 * time.Second)
	for {
		var ok bool
		if st, ok = Group(pg); !ok {
			t.Fatal("本机读不了 /proc")
		}
		if st.CPUTicks >= 5 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st.Procs != 1 || st.RSSKB <= 0 || st.CPUTicks < 5 {
		t.Errorf("空转的 sh 应该是 1 个进程、内存 > 0、CPU 至少 5 个 tick（0.05 秒）：%+v", st)
	}
	// 不存在的进程组：读得了 /proc，但什么都没有。
	if none, ok := Group(0x3ffffff0); !ok || none != (GroupStats{}) {
		t.Errorf("不存在的进程组应是全 0：%+v %v", none, ok)
	}
}

// 进程组里有子进程：父子都算，进程数跟着数。
func TestGroupCountsChildren(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30 & while :; do :; done")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pg := cmd.Process.Pid
	defer func() { _ = syscall.Kill(-pg, syscall.SIGKILL); _, _ = cmd.Process.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	var st GroupStats
	for time.Now().Before(deadline) {
		st, _ = Group(pg)
		if st.Procs >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.Procs != 2 {
		t.Fatalf("sh 加它的后台 sleep 应是 2 个进程：%+v", st)
	}
}
