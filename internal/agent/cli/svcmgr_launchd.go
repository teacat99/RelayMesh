package cli

import (
	"errors"
	"fmt"
	"os"
)

// launchdMgr 管理 macOS 上由 launchd 运行的服务（系统级 LaunchDaemons 与 --user 用户级 LaunchAgents）。
type launchdMgr struct{}

func (launchdMgr) kind() string { return svcLaunchd }

func (launchdMgr) fileMode() os.FileMode { return 0o644 }

func (launchdMgr) defaultsToHolder() bool { return true }

func (launchdMgr) preflight(Env, sysOps, serviceScope, resolved) error { return nil }

func (launchdMgr) render(agentArgv, holderArgv []string, scope serviceScope, withHolder bool) (agentContent, holderContent string, err error) {
	agentContent, err = renderLaunchdPlist(agentArgv, scope.logPath)
	if err != nil || !withHolder {
		return agentContent, "", err
	}
	holderContent, err = renderLaunchdHolderPlist(holderArgv, scope.holderLogPath)
	return agentContent, holderContent, err
}

// launchdDomainTarget 返回 launchctl 的域与服务目标（系统级 system，用户级 gui/<uid>）。
func launchdDomainTarget(s sysOps, scope serviceScope, label string) (domain, target string) {
	domain = "system"
	if scope.user {
		domain = fmt.Sprintf("gui/%d", s.euid)
	}
	return domain, domain + "/" + label
}

func (launchdMgr) installCmds(s sysOps, scope serviceScope, withHolder bool) []svcCmd {
	var cmds []svcCmd
	domain, target := launchdDomainTarget(s, scope, launchdLabel)
	if withHolder {
		_, holderTarget := launchdDomainTarget(s, scope, launchdHolderLabel)
		// 已经载入的守护进程保持不动：bootout / kickstart -k 都会结束它的会话。
		if _, err := s.run("launchctl", "print", holderTarget); err != nil {
			cmds = append(cmds,
				svcCmd{argv: []string{"launchctl", "bootstrap", domain, scope.holderUnitPath}, tag: "holder-bootstrap"},
				svcCmd{argv: []string{"launchctl", "enable", holderTarget}, tag: "holder-enable"},
				svcCmd{argv: []string{"launchctl", "kickstart", holderTarget}, tag: "holder-start"},
			)
		}
	}
	return append(cmds,
		svcCmd{argv: []string{"launchctl", "bootout", target}, tag: "agent-bootout", ignoreErr: true}, // 未加载时会报错，属正常
		svcCmd{argv: []string{"launchctl", "bootstrap", domain, scope.unitPath}, tag: "agent-bootstrap"},
		svcCmd{argv: []string{"launchctl", "enable", target}, tag: "agent-enable"},
		svcCmd{argv: []string{"launchctl", "kickstart", "-k", target}, tag: "agent-restart"},
	)
}

func (launchdMgr) rollback(s sysOps, scope serviceScope, rb rollbackInfo) {
	domain, target := launchdDomainTarget(s, scope, launchdLabel)
	_, holderTarget := launchdDomainTarget(s, scope, launchdHolderLabel)
	if rb.has("holder-bootstrap") && !rb.holderHad {
		_, _ = s.run("launchctl", "bootout", holderTarget)
	}
	if rb.has("agent-bootstrap") { // bootstrap 已成功：先卸掉刚载入的新任务
		_, _ = s.run("launchctl", "bootout", target)
	}
	if rb.agentHad { // 旧任务在 bootout 时已被卸载，重新载入以恢复原有服务
		_, _ = s.run("launchctl", "bootstrap", domain, scope.unitPath)
	}
}

func (launchdMgr) uninstallCmds(s sysOps, scope serviceScope, agentFound, holderFound bool) [][]string {
	var cmds [][]string
	_, target := launchdDomainTarget(s, scope, launchdLabel)
	_, holderTarget := launchdDomainTarget(s, scope, launchdHolderLabel)
	if agentFound {
		cmds = append(cmds, []string{"launchctl", "bootout", target})
	}
	if holderFound {
		cmds = append(cmds, []string{"launchctl", "bootout", holderTarget})
	}
	return cmds
}

func (launchdMgr) afterUninstallCmds(serviceScope) [][]string { return nil }

func (launchdMgr) upgradeRestartCmds(s sysOps, scope serviceScope) []svcCmd {
	domain, target := launchdDomainTarget(s, scope, launchdLabel)
	return []svcCmd{
		{argv: []string{"launchctl", "bootout", target}, tag: "agent-bootout", ignoreErr: true}, // 未加载时会报错，属正常
		{argv: []string{"launchctl", "bootstrap", domain, scope.unitPath}, tag: "agent-bootstrap"},
		{argv: []string{"launchctl", "enable", target}, tag: "agent-enable"},
		{argv: []string{"launchctl", "kickstart", "-k", target}, tag: "agent-restart"},
	}
}

// rollbackRestartCmds：launchd 没有启动频率限制要清，还原之后的重启与升级时的重启是同一串命令。
func (m launchdMgr) rollbackRestartCmds(s sysOps, scope serviceScope) []svcCmd {
	return m.upgradeRestartCmds(s, scope)
}

func (launchdMgr) logHint(scope serviceScope) string { return "tail -n 50 " + scope.logPath }

// afterUpgradeCheck：macOS 升级后没有额外的状态检查。
func (launchdMgr) afterUpgradeCheck(sysOps, serviceScope) (state, note string) { return "", "" }

func (launchdMgr) state(s sysOps, scope serviceScope, holder bool) string {
	label := launchdLabel
	if holder {
		label = launchdHolderLabel
	}
	_, target := launchdDomainTarget(s, scope, label)
	if _, err := s.run("launchctl", "print", target); err == nil {
		return "已加载"
	}
	return "未加载"
}

func (launchdMgr) installFooter(env Env, res installResult, scope serviceScope) {
	env.printf("查看日志: tail -f %s", scope.logPath)
	if res.WithHolder {
		env.printf("（守护进程: %s）", scope.holderLogPath)
	}
	env.printf("\n")
}

// selfUpgradeBlocker：macOS 的升级器已经实现，但能力闸门（launchdSelfUpgradeStage）默认关闭——真机验证之前不对外开放。
func (launchdMgr) selfUpgradeBlocker() error {
	if launchdSelfUpgradeStage == posixSelfUpgradeStageOn {
		return nil
	}
	return errors.New("macOS 上暂不支持自动升级和 Web 一键升级（升级器还没有在真机上验证过）；请继续用手动升级，或在 Web 上用「升级窗口」拿到命令")
}
