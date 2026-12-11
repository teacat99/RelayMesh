//go:build windows

package agent

import (
	"errors"

	"golang.org/x/sys/windows"
)

// stillActive 是 GetExitCodeProcess 对「进程还没退出」返回的占位退出码（STATUS_PENDING = 259）。
const stillActive = 259

// processAlive 判断 pid 对应的进程是否还在：能打开且退出码是 STILL_ACTIVE 才算活着；
// 拒绝访问说明进程在、只是我们没权限查（也算活着）；找不到进程（ERROR_INVALID_PARAMETER）就是已退出。
// 只有 PID 对应的进程已经退出但句柄仍被别处持有时，GetExitCodeProcess 才会给出真实退出码，此时按已退出处理。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}
