//go:build linux

package supervise

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// procInfo 是从 /proc/<pid>/stat 读到的两样东西：进程状态与启动时刻。
type procInfo struct {
	// State 是状态字符（R 运行、S 睡眠、Z 僵尸……）。
	State byte
	// Start 是启动时刻（第 22 列，开机以来的时钟节拍）。它与进程号一起标识一个进程：
	// 进程号会被回收，「进程号 + 启动时刻」不会重复。
	Start uint64
}

func readProc(pid int) (procInfo, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procInfo{}, false
	}
	return parseProcStat(string(data))
}

// parseProcStat 解析 /proc/<pid>/stat：进程名（第 2 列）放在括号里、可能含空格和括号，所以从最后一个 ')' 之后开始数列。
func parseProcStat(stat string) (procInfo, bool) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return procInfo{}, false
	}
	fields := strings.Fields(stat[i+1:])
	// ')' 之后的第 1 列是原来的第 3 列（state），启动时刻是原来的第 22 列，所以下标是 22 - 3 = 19。
	if len(fields) < 20 || len(fields[0]) != 1 {
		return procInfo{}, false
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || start == 0 {
		return procInfo{}, false
	}
	return procInfo{State: fields[0][0], Start: start}, true
}

// procStart 返回进程的启动时刻；进程不存在或读不到（/proc 没挂载）返回 false。
func procStart(pid int) (uint64, bool) {
	p, ok := readProc(pid)
	return p.Start, ok
}

// pidAlive 报告进程是否还在运行：存在（没有权限给它发信号也算存在），并且不是已经结束、只等着被收尸的僵尸。
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	if p, ok := readProc(pid); ok && (p.State == 'Z' || p.State == 'X') {
		return false
	}
	return true
}

// sameProcess 核对「这个进程号现在还是当初记下的那个进程」：活着，并且启动时刻一致。
// start 为 0 表示当初没读到启动时刻（/proc 不可用），只能退而求其次认「活着」。
func sameProcess(pid int, start uint64) bool {
	if !pidAlive(pid) {
		return false
	}
	if start == 0 {
		return true
	}
	now, ok := procStart(pid)
	return ok && now == start
}
