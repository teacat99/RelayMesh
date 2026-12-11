//go:build linux

package procstats

import "os"

var pageSizeKB = int64(os.Getpagesize()) / 1024

// Available 报告本平台能不能采样（Linux 读 /proc；其它平台没有这个功能）。
func Available() bool { return true }

// Group 汇总进程组 pgid 的内存、进程数与 CPU 时间。ok=false 表示本机读不了 /proc。
// CPU 时间把每个进程已回收的子进程时间（cutime / cstime）也算上：子进程退出被父进程回收后，它的时间从「自己」挪到父进程的「子进程」栏里，
// 只数自己会让合计在子进程退出时倒退，算出的占用就不对了。
func Group(pgid int) (GroupStats, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return GroupStats{}, false
	}
	var s GroupStats
	for _, e := range entries {
		name := e.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue
		}
		data, err := os.ReadFile("/proc/" + name + "/stat")
		if err != nil {
			continue // 进程刚好退出了
		}
		st, ok := ParseStat(data)
		if ok && st.PGRP == pgid {
			s.RSSKB += st.RSSPages * pageSizeKB
			s.Procs++
			s.CPUTicks += st.CPUTicks
		}
	}
	return s, true
}
