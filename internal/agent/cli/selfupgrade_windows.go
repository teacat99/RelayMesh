//go:build windows

package cli

import "github.com/teacat99/RelayMesh/v2/internal/agent"

// selfUpgrader 返回 Windows 上交给 agent.Options.SelfUpgrade 的能力：当前进程是已安装的无窗口版 Agent，
// 并且 windowsSelfUpgradeStage 闸门是打开的才不是 nil（默认打开；构建时可以用 -ldflags -X 关掉，见 selfupgrade_win.go）。
func selfUpgrader(env Env, _ common, cfg resolved) *agent.SelfUpgrade {
	if windowsSelfUpgradeStage != winSelfUpgradeStageOn {
		return nil
	}
	w, err := realWinOps()
	if err != nil {
		return nil
	}
	return windowsSelfUpgrader(w, env, cfg, windowsSelfUpgradeStage, runHidden, agent.DefaultHostProbe())
}
