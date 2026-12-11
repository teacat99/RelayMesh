//go:build windows

package agent

import (
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// smShuttingDown 是 GetSystemMetrics 的 SM_SHUTTINGDOWN：当前会话正在关机时非零。
const smShuttingDown = 0x2000

// platformHostSignals 是 Windows 的关机与待重启探测。注意：这里的逻辑只做过编译与单元层面的核对，
// 没有在真机上验证（见升级方案 Q243 的限制说明）；任何一项读不出来都按「没有这个信号」处理，不会因此阻止升级。
func platformHostSignals() (shuttingDown func() bool, rebootPending func() (string, bool)) {
	user32 := windows.NewLazySystemDLL("user32.dll")
	getSystemMetrics := user32.NewProc("GetSystemMetrics")
	shuttingDown = func() bool {
		if getSystemMetrics.Find() != nil {
			return false
		}
		r, _, _ := getSystemMetrics.Call(uintptr(smShuttingDown))
		return r != 0
	}
	rebootPending = func() (string, bool) {
		// 只认两个公认的「需要重启」标记（子键存在即为真）。PendingFileRenameOperations 常被第三方安装包长期残留，
		// 误报率太高，不在这里使用。
		for _, k := range []struct{ path, why string }{
			{`SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`, "系统组件更新需要重启"},
			{`SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired`, "Windows 更新需要重启"},
		} {
			key, err := registry.OpenKey(registry.LOCAL_MACHINE, k.path, registry.QUERY_VALUE)
			if err == nil {
				_ = key.Close()
				return k.why, true
			}
		}
		return "", false
	}
	return shuttingDown, rebootPending
}

// windowsUptime 用 GetTickCount64（开机以来的毫秒数）。
func windowsUptime() (time.Duration, bool) {
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount64")
	if proc.Find() != nil {
		return 0, false
	}
	r, _, _ := proc.Call()
	if r == 0 {
		return 0, false
	}
	return time.Duration(r) * time.Millisecond, true
}
