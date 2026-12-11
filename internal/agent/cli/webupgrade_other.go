//go:build !windows

package cli

// attachWebUpgradeWin 在非 Windows 平台什么都不做：服务管理器由 sysOps.manager() 给出，不需要 Windows 的计划任务操作。
func attachWebUpgradeWin(*sysOps) {}
