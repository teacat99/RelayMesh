//go:build windows

package guiwake

import (
	"context"
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// systemProcSource 返回本机的进程读取器（Windows：Toolhelp 进程快照 + GetProcessTimes + K32GetProcessMemoryInfo
// + NtQueryInformationProcess 读命令行）。
//
// 这条路径在开发机上只做了编译核对（GOOS=windows go vet），没有在真实 Windows 主机上跑过：
// 读不到的进程（权限不够、受保护进程）只会少一份数据（启动时间 / CPU / 内存 / 端口记 0），不会让整次读取失败；
// 能不能在用户的真实 Windows 主机上读到 Cursor 的命令行，要等有人在场的实机核对（#320 阶段 2）才知道。
func systemProcSource() ProcSource { return winProcs{} }

type winProcs struct{}

var (
	modKernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procK32GetProcessMemoryInfo = modKernel32.NewProc("K32GetProcessMemoryInfo")
)

// processMemoryCounters 对应 psapi.h 的 PROCESS_MEMORY_COUNTERS。
type processMemoryCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
}

// processCommandLineInformation 是 PROCESSINFOCLASS 里的 ProcessCommandLineInformation（Windows 8.1 起，
// 只需要 PROCESS_QUERY_LIMITED_INFORMATION；读的是进程自己的命令行，不需要读它的内存）。
const processCommandLineInformation = 60

// maxCommandLineBytes 是读命令行缓冲区的上限（1 MiB）：我们只找一个开关，超长的命令行不值得更多内存。
const maxCommandLineBytes = 1 << 20

func (winProcs) List(ctx context.Context) ([]RawProc, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)

	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	if err := windows.Process32First(snap, &e); err != nil {
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return nil, nil
		}
		return nil, err
	}
	var out []RawProc
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.ProcessID != 0 {
			p := RawProc{PID: int(e.ProcessID), PPID: int(e.ParentProcessID)}
			fillWinProc(&p, e.ProcessID)
			out = append(out, p)
		}
		if err := windows.Process32Next(snap, &e); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, err
		}
	}
	return out, nil
}

// fillWinProc 尽力补全一个进程的启动时间 / CPU / 内存 / 调试端口；任何一项读不到都保持零值。
func fillWinProc(p *RawProc, pid uint32) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)

	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err == nil {
		p.Start = filetimeTime(creation.HighDateTime, creation.LowDateTime)
		p.CPU = filetimeDuration(kernel.HighDateTime, kernel.LowDateTime) + filetimeDuration(user.HighDateTime, user.LowDateTime)
	}

	if procK32GetProcessMemoryInfo.Find() == nil { // 找不到入口时 Call 会 panic，先探一下
		var pmc processMemoryCounters
		pmc.cb = uint32(unsafe.Sizeof(pmc))
		if r, _, _ := procK32GetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.cb)); r != 0 {
			p.RSS = uint64(pmc.workingSetSize)
		}
	}

	p.DebugPort = readWinDebugPort(h)
}

// readWinDebugPort 读进程的命令行并只取出调试端口；命令行文本读完即丢。缓冲区不够时按系统给的长度重试一次。
func readWinDebugPort(h windows.Handle) int {
	buf := make([]byte, 8<<10)
	for attempt := 0; attempt < 2; attempt++ {
		var need uint32
		err := windows.NtQueryInformationProcess(h, processCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &need)
		if err == nil {
			us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
			return portFromCommandLine(us.String())
		}
		if need <= uint32(len(buf)) || need > maxCommandLineBytes {
			return 0
		}
		buf = make([]byte, need)
	}
	return 0
}
