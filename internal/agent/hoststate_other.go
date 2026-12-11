//go:build !windows

package agent

import "time"

// 非 Windows 平台没有 Windows 专有的关机 / 待重启探测。
func platformHostSignals() (shuttingDown func() bool, rebootPending func() (string, bool)) {
	return nil, nil
}

func windowsUptime() (time.Duration, bool) { return 0, false }
