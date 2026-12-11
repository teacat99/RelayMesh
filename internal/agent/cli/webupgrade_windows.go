//go:build windows

package cli

// attachWebUpgradeWin 把 Windows 的真实系统操作（计划任务查询）挂到 sysOps 上：web-upgrade on 要确认 Agent 装成了常驻任务（#343 F1）。
// 取不到就留空，webUpgradeHostError 会如实说「无法确认」，不会误报成功。
func attachWebUpgradeWin(s *sysOps) {
	if w, err := realWinOps(); err == nil {
		s.win = &w
	}
}
