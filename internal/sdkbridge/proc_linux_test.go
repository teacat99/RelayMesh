//go:build linux

package sdkbridge

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 进程组采样与 /proc 解析的单测在共用包里（internal/procstats，#407）；这里只测垫片自己的薄封装与 oom_score_adj。

func TestGroupStatsWrapperAndRSSAgree(t *testing.T) {
	// 一个新进程组里的 sleep：1 个进程、内存 > 0；groupRSSKB 与 groupStats 的内存是同一份数据。
	cmd := exec.Command("sleep", "5")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	time.Sleep(50 * time.Millisecond)
	pg := cmd.Process.Pid
	st, ok := groupStats(pg)
	if !ok || st.Procs != 1 || st.RSSKB <= 0 {
		t.Fatalf("sleep 的进程组应是 1 个进程、内存 > 0：%+v %v", st, ok)
	}
	if kb, _ := groupRSSKB(pg); kb <= 0 || kb > st.RSSKB*2 {
		t.Errorf("groupRSSKB 应与 groupStats 的内存一致：%d vs %d", kb, st.RSSKB)
	}
	// 不存在的进程组：读得了 /proc，但什么都没有。
	if none, ok := groupStats(0x3ffffff0); !ok || none != (GroupStats{}) {
		t.Errorf("不存在的进程组应是全 0：%+v %v", none, ok)
	}
}

func TestGroupRSSKBCountsOnlyThatGroup(t *testing.T) {
	self := syscall.Getpgrp()
	kb, ok := groupRSSKB(self)
	if !ok || kb <= 0 {
		t.Fatalf("自己的进程组应该有内存占用：%d %v", kb, ok)
	}
	// 一个新进程组里的 sleep：只统计它自己，而且比测试进程小得多。
	cmd := exec.Command("sleep", "5")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	time.Sleep(50 * time.Millisecond)
	other, ok := groupRSSKB(cmd.Process.Pid)
	if !ok || other <= 0 || other >= kb {
		t.Errorf("sleep 的进程组内存应该大于 0 且小于测试进程组：%d（测试进程组 %d）", other, kb)
	}
	if none, ok := groupRSSKB(0x3ffffff0); !ok || none != 0 {
		t.Errorf("不存在的进程组应该是 0：%d %v", none, ok)
	}
}

func TestSetOOMScoreAdjRaisesChild(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	if err := setOOMScoreAdj(cmd.Process.Pid, 600); err != nil {
		t.Fatalf("调高子进程的 oom_score_adj 应该可行：%v", err)
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", cmd.Process.Pid))
	if err != nil || strings.TrimSpace(string(b)) != "600" {
		t.Errorf("oom_score_adj 没有生效：%q %v", b, err)
	}
}
