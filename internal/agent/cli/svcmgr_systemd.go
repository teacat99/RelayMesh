package cli

import (
	"errors"
	"os"
	"strings"
)

// systemdMgr 管理 Linux 上由 systemd 运行的服务（系统级与 --user 用户级）。
type systemdMgr struct{}

func (systemdMgr) kind() string { return svcSystemd }

func (systemdMgr) fileMode() os.FileMode { return 0o644 }

func (systemdMgr) defaultsToHolder() bool { return true }

// preflight：系统级安装要求 systemd 确实在运行；用户级走各自的用户总线，由后面的命令报告问题。
func (systemdMgr) preflight(env Env, s sysOps, scope serviceScope, _ resolved) error {
	if scope.user {
		return nil
	}
	if !s.exists("/run/systemd/system") {
		return errors.New("未检测到正在运行的 systemd。容器 / 未启用 systemd 的 WSL 里请改用前台运行（参数与安装时相同）：" +
			cmdLine(env.Prog+" run …") + "\n或自行用 supervisor / nohup 托管")
	}
	return nil
}

func (systemdMgr) render(agentArgv, holderArgv []string, scope serviceScope, withHolder bool) (agentContent, holderContent string, err error) {
	if !withHolder {
		agentContent, err = renderSystemdUnit(agentArgv, scope.user)
		return agentContent, "", err
	}
	agentContent, err = renderSystemdAgentUnit(agentArgv, scope.user)
	if err != nil {
		return "", "", err
	}
	holderContent, err = renderSystemdHolderUnit(holderArgv, scope.user)
	return agentContent, holderContent, err
}

func (systemdMgr) installCmds(_ sysOps, scope serviceScope, withHolder bool) []svcCmd {
	sc := func(tag string, args ...string) svcCmd {
		return svcCmd{argv: systemctlArgs(scope, args...), tag: tag}
	}
	cmds := []svcCmd{sc("reload", "daemon-reload")}
	if withHolder {
		cmds = append(cmds, sc("holder-enable", "enable", systemdHolderUnitName))
		// start 对已在运行的守护进程是空操作——升级不会动它，会话因此得以保留。
		cmds = append(cmds, sc("holder-start", "start", systemdHolderUnitName))
	}
	return append(cmds, sc("agent-enable", "enable", systemdUnitName), sc("agent-restart", "restart", systemdUnitName))
}

func (systemdMgr) rollback(s sysOps, scope serviceScope, rb rollbackInfo) {
	if len(rb.done) == 0 { // 第一条命令就失败说明服务管理器根本没联上，没有需要撤销的载入
		return
	}
	// 本次新装的守护进程（此前没有）已经被启动：它里面不可能有用户的会话，停用并清理。
	if rb.has("holder-start") && !rb.holderHad {
		argv := systemctlArgs(scope, "disable", "--now", systemdHolderUnitName)
		_, _ = s.run(argv[0], argv[1:]...)
	}
	argv := systemctlArgs(scope, "daemon-reload")
	_, _ = s.run(argv[0], argv[1:]...)
}

func (systemdMgr) uninstallCmds(_ sysOps, scope serviceScope, agentFound, holderFound bool) [][]string {
	var cmds [][]string
	if agentFound {
		cmds = append(cmds, systemctlArgs(scope, "disable", "--now", systemdUnitName))
	}
	if holderFound {
		cmds = append(cmds, systemctlArgs(scope, "disable", "--now", systemdHolderUnitName))
	}
	return cmds
}

func (systemdMgr) afterUninstallCmds(scope serviceScope) [][]string {
	return [][]string{systemctlArgs(scope, "daemon-reload")}
}

func (systemdMgr) upgradeRestartCmds(_ sysOps, scope serviceScope) []svcCmd {
	return []svcCmd{{argv: systemctlArgs(scope, "restart", systemdUnitName), tag: "agent-restart"}}
}

// rollbackRestartCmds：新版本若反复崩溃，可能已经触发 systemd 的启动频率限制，先清掉失败状态，否则重启会被拒绝。
func (systemdMgr) rollbackRestartCmds(_ sysOps, scope serviceScope) []svcCmd {
	return []svcCmd{
		{argv: systemctlArgs(scope, "reset-failed", systemdUnitName), tag: "agent-reset-failed", ignoreErr: true},
		{argv: systemctlArgs(scope, "restart", systemdUnitName), tag: "agent-restart"},
	}
}

func (systemdMgr) logHint(scope serviceScope) string {
	if scope.user {
		return "journalctl --user -u " + systemdUnitName + " -n 50"
	}
	return "journalctl -u " + systemdUnitName + " -n 50"
}

// afterUpgradeCheck 给新进程一点时间起来，再看一眼状态：能立刻发现「换上去就崩」的情况，而不是报喜不报忧。
func (systemdMgr) afterUpgradeCheck(s sysOps, scope serviceScope) (state, note string) {
	s.settleWait()
	argv := systemctlArgs(scope, "is-active", systemdUnitName)
	out, _ := s.run(argv[0], argv[1:]...)
	state = describeSystemdState(out)
	if strings.TrimSpace(out) != "active" {
		note = "重启后服务的状态是 " + state + "，不是运行中：请查看日志：" + cmdLine(systemdMgr{}.logHint(scope))
	}
	return state, note
}

func (systemdMgr) state(s sysOps, scope serviceScope, holder bool) string {
	unit := systemdUnitName
	if holder {
		unit = systemdHolderUnitName
	}
	argv := systemctlArgs(scope, "is-active", unit)
	out, _ := s.run(argv[0], argv[1:]...)
	return describeSystemdState(out)
}

func (systemdMgr) installFooter(env Env, res installResult, scope serviceScope) {
	if scope.user {
		env.printf("查看日志: journalctl --user -u %s -f", systemdUnitName)
	} else {
		env.printf("查看日志: journalctl -u %s -f", systemdUnitName)
	}
	if res.WithHolder {
		env.printf("（守护进程: -u %s）", systemdHolderUnitName)
	}
	env.printf("\n")
	if scope.user {
		reportLinger(env, res)
	}
}

func (systemdMgr) selfUpgradeBlocker() error { return nil }
