//go:build darwin

package cli

import "github.com/teacat99/RelayMesh/v2/internal/agent"

// selfUpgrader 返回 macOS 上的 agent.Options.SelfUpgrade：能力闸门 launchdSelfUpgradeStage 默认关闭，
// 在真机验证并得到负责人批准之前总是返回 nil（Agent 不声明升级能力，界面上只提供「升级窗口 + 在主机上执行命令」这条手动路径）；
// 闸门打开后，只有「已安装、由 launchd 拉起」的 Agent 才声明（见 posixSelfUpgrader）。
func selfUpgrader(env Env, _ common, cfg resolved) *agent.SelfUpgrade {
	return realPosixSelfUpgrader(env, cfg)
}
