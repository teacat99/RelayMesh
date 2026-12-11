//go:build !windows

package cli

import (
	"os"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// realPosixSelfUpgrader 用真实的系统调用构造 macOS（launchd）与 OpenWrt（procd）的升级能力；闸门没打开或条件不满足时返回 nil。
func realPosixSelfUpgrader(env Env, cfg resolved) *agent.SelfUpgrade {
	s, err := realSys()
	if err != nil {
		return nil
	}
	// 闸门按服务管理器取：macOS 与 OpenWrt 各有各的（posixStageOf）；没有服务管理器的系统取到空串，等于关闭。
	stage := ""
	if mgr := s.manager(); mgr != nil {
		stage = posixStageOf(mgr.kind())
	}
	return posixSelfUpgrader(s, posixFacts{getenv: os.Getenv, ppid: os.Getppid}, env, cfg, stage)
}
