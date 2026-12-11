package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// Windows 的 Web 一键升级（#338 / M5 切片 B）：本机一侧的「交接」。
//
// Agent 自己只负责下载与校验新版本；替换程序、等新版本上线、不行就还原由升级器（`updater run`，见 updater_cmd.go 与
// wintask_updater.go）完成。它不能是 Agent 的子进程——升级器要停掉 Agent 的计划任务，子进程会连带被结束。
// Windows 没有 systemd-run，做法与远程卸载一致：交接时**现建**一个一次性计划任务（身份与 Agent 任务一致：
// 系统级为 SYSTEM，用户级为该用户，最高权限的用户级任务同样以最高权限）并立即运行，任务运行的是旧程序的一份副本
// （<名>-updaterw.exe）——升级要替换的是已安装的映像，正在运行的映像换不掉，所以升级器必须是另一个文件。
//
// 这个任务只带开机（用户级为登录）触发器，没有看门狗的定时触发（#343 F4）：平时它不起作用——升级器走完就把任务删掉。
// 只有升级途中升级器被杀、主机又重启时，触发器才在开机后把升级器再拉起来；它发现认领文件还在（上一个升级器认领过作业
// 却没有走完），就不再重做升级，而是对事务日志里没收尾的事务跑一遍恢复（Rerun）：新版本没连上就还原旧程序。
// 没有这个触发器时，新程序若连进程都起不来，Agent 自己的恢复无从谈起，主机会一直停在坏版本上（W4b 实测）。
//
// 谁来执行：**已安装的（旧）程序**的副本，而不是刚下载的新程序（理由同 selfupgrade.go）。
// 已装的主机不需要重新 install：任务是交接时现建的，升级到带本能力的版本就自带能力。

// windowsSelfUpgradeStage 是 Windows Agent「Web 一键升级」能力的闸门，构建时可以用 -ldflags -X 改写。
//
// 默认 "on"（#343 / Q277 a）：事务式升级与升级器先用假的系统与真实文件逐步验证过（成功、回滚、各步失败、被打断），
// 又在一台 Windows 10 IoT LTSC 21H2 虚拟机上做过真机验证（系统级：成功、还原、升级器被杀、重启后由开机触发器自愈、
// 卸载 --purge 删到干净），所有者批准打开。只在这一个系统版本上验证过：家庭版 / 专业版 / 域环境 / 英文系统没有覆盖，
// 用户级安装（登录触发器）也没有重启实测，细节见 CHANGELOG 与 docs/terminal-operations.md 的「边界」。
// 出了问题可以用 -ldflags -X 构建一个 "off" 的版本把能力收回来：Agent 不再声明一键升级，行为回到手动升级。
var windowsSelfUpgradeStage = "on"

const winSelfUpgradeStageOn = "on"

const (
	// winUpdaterClaimWait 是交接后等升级器认领作业的上限：升级器是现起的进程，通常一两秒内就认领；
	// 等不到说明任务没能真的跑起来（被安全软件拦下、组策略禁止……）。
	winUpdaterClaimWait = 30 * time.Second
	winUpdaterClaimPoll = 500 * time.Millisecond
	// winUpdaterLogName 是升级器的日志文件名（在数据目录里）；没有控制台，输出都进这里。
	winUpdaterLogName = agent.UpdaterLogName // 卸载时按这个名字清理（agent.RemoveUpgradeArtifacts），所以名字只在 agent 包里定义一处
)

// windowsSelfUpgrader 返回 Windows 上的 agent.Options.SelfUpgrade：闸门没打开、或当前进程不是已安装的无窗口版 Agent
// （前台运行、从下载目录直接运行等）时返回 nil，此时 Agent 不声明升级能力。
// run 用来运行新程序做升级前预演与取版本（真实实现不弹窗口、继承 Agent 的环境）。
func windowsSelfUpgrader(w winOps, env Env, cfg resolved, stage string, run func(name string, args ...string) (string, error), probe *agent.HostProbe) *agent.SelfUpgrade {
	if stage != winSelfUpgradeStageOn {
		return nil
	}
	name := installedName(env)
	for _, user := range []bool{false, true} {
		scope, err := w.scopeOf(user)
		if err != nil {
			continue
		}
		if !sameWinPath(w.exe, filepath.Join(scope.binDir, name+"w.exe")) {
			continue
		}
		dataDir := cfg.dataDir
		su := selfUpgradeBase(dataDir, w.clock, probe)
		// 升级器被打断（关机、被杀）而 Agent 一直活着，或新版本起来后升级器已不在时，由 Agent 接手没有人负责的事务。
		// Windows 上运行中的映像不能被覆盖，还原要用「改名挪开 → 放入备份」。
		su.Recover = &agent.TxnRecovery{DataDir: dataDir, Restore: agent.RestoreRunningBinary}
		su.Handoff = func(_ context.Context, newBinary, version string) error {
			return w.startWinUpdater(env, scope, dataDir, newBinary, version)
		}
		su.Rehearse = func(ctx context.Context, newBinary, version string, logf func(string, ...any)) error {
			return rehearseNewBinary(ctx, selfOps{run: run}, cfg, newBinary, version, logf)
		}
		return su
	}
	return nil
}

// startWinUpdater 把升级交接给升级器：复制出升级器的映像 → 把执行参数补写进作业单 → 现建一次性任务并运行 → 等它认领作业。
// 返回 nil 表示升级器已经接手（Agent 随后会被它停掉再换新）；返回错误表示什么都没有发生：已安装的程序一个字节没动，
// 这次交接留下的东西（任务、升级器映像）都已撤掉。
func (w winOps) startWinUpdater(env Env, scope winScope, dataDir, newBinary, version string) error {
	name := installedName(env)
	ws := agent.WinUpdaterSpec{
		AgentImage:   filepath.Join(scope.binDir, name+"w.exe"),
		ConsoleImage: filepath.Join(scope.binDir, name+".exe"),
		AgentTask:    scope.taskName,
		UpdaterTask:  winUpdaterTaskName(scope),
		UpdaterImage: winUpdaterImagePath(scope, name),
	}
	stage := agent.UpgradeDir(dataDir)
	job, ok := agent.ReadUpgradeJob(stage, w.clock())
	if !ok {
		return errors.New("没有有效的升级作业单，无法交接给升级器")
	}
	if job.ToVersion != version {
		return fmt.Errorf("作业单里的目标版本（%s）与要升级的版本（%s）不一致，不交接", job.ToVersion, version)
	}

	// 升级器的映像：已安装的无窗口版（旧程序）的一份副本。先清掉上次遗留的 .old；上一次的升级器若还在运行，
	// 它的映像换不掉，这里会失败——这正是「同一时刻只能有一个升级器」的保障之一。
	cleanStaleBinaries(scope.binDir)
	if err := installBinary(ws.AgentImage, ws.UpdaterImage); err != nil {
		return fmt.Errorf("无法准备升级器的映像 %s: %w", ws.UpdaterImage, err)
	}
	undoImage := func() {
		remove := w.removeFile
		if remove == nil {
			remove = removeOrMoveAside
		}
		remove(ws.UpdaterImage)
	}

	spec := agent.UpdaterSpec{Staged: newBinary, RemoveSource: true, DataDir: dataDir, User: scope.user, Win: &ws}
	if err := agent.AttachUpdaterSpec(stage, spec, w.clock()); err != nil {
		undoImage()
		return fmt.Errorf("无法把升级器的执行参数写进作业单: %w", err)
	}

	argv := append(append([]string(nil), env.ServiceArgs...), "updater", "run", "--data-dir", dataDir, "--log-file", filepath.Join(dataDir, winUpdaterLogName))
	task := taskSpec{
		Description: "RelayMesh Agent 升级器（Web 一键升级时现建，升级结束时自行删除；开机触发器只用于升级中途主机重启后补跑恢复）",
		System:      !scope.user,
		User:        w.username,
		Highest:     scope.user && w.taskIsHighest(scope.taskName),
		StartOnly:   true, // 只带开机（用户级为登录）触发器：升级中途升级器被杀、主机又重启时，靠它补跑一遍恢复（#343 F4）
		Command:     ws.UpdaterImage,
		Arguments:   windowsJoinArgs(argv),
		Start:       w.clock(),
	}
	if err := w.createTask(nil, ws.UpdaterTask, task); err != nil {
		undoImage()
		return err
	}
	undoTask := func() {
		_, _ = w.schtasks(nil, "/Delete", "/TN", ws.UpdaterTask, "/F") // 别留下一个永远不会被运行的任务
		undoImage()
	}
	if out, err := w.schtasks(nil, "/Run", "/TN", ws.UpdaterTask); err != nil {
		undoTask()
		return errors.New("启动升级器任务失败: " + err.Error() + " " + strings.TrimSpace(out))
	}

	// 触发命令成功不等于升级器真的起来了：等它认领作业。等不到就撤销，旧程序一个字节没动。
	if !agent.WaitUpgradeClaim(stage, job.ID, winUpdaterClaimWait, winUpdaterClaimPoll, w.clock, w.wait) {
		if c, ok := agent.ReadUpgradeClaim(stage); ok && c.ID == job.ID {
			return nil // 恰好在超时的瞬间认领了：不能把一个已经在干活的升级器掐掉
		}
		_, _ = w.schtasks(nil, "/End", "/TN", ws.UpdaterTask)
		undoTask()
		return fmt.Errorf("升级器没有在 %d 秒内接手作业（任务已撤销，已安装的程序没有被改动）：它可能被安全软件拦下或被组策略禁止运行，"+
			"可查看数据目录里的 %s", int(winUpdaterClaimWait/time.Second), winUpdaterLogName)
	}
	return nil
}
