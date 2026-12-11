package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Web 一键升级的本机一侧（方案见 .cursor/planning/2026-10-08-agent-web-upgrade-plan.md）。
//
// Agent 自己只负责下载与校验新版本（internal/agent/webupgrade.go）；真正「替换程序、重启服务、等新版本上线、
// 不行就还原」由一个独立的升级进程完成——就是 `relaymesh-agent upgrade --from <新程序> --auto-rollback …`。
// 难点与远程卸载一样：替换会停止 Agent 自己，所以升级进程不能是 Agent 的子进程（服务管理器停服务时会连进程树一起结束）。
// 因此借 systemd-run 起一个瞬态单元，把它放到 Agent 的 cgroup 之外。
//
// 谁来执行 upgrade：**已安装的（旧）程序**，而不是刚下载的新程序。新程序此刻还没有被证明能在这台机器上稳定运行，
// 而「新版本起不来就还原」这件事不能依赖它自己；旧程序是这台机器上已经跑通的那份代码。
//
// 与远程卸载共用同一套判断：必须是被 systemd 管理的常驻服务（INVOCATION_ID + 对应范围的单元文件 + systemd-run）。
// macOS 暂不支持（能力闸门 launchdSelfUpgradeStage 默认关闭，等真机验证），Agent 不声明能力，界面上只给手动路径。
// Windows 的事务式升级与专用升级器（selfupgrade_win.go / wintask_updater.go，#338 切片 B）经真机验证后，
// 能力闸门 windowsSelfUpgradeStage 默认打开（#343）；OpenWrt 的 procdSelfUpgradeStage 同样默认打开（Q277 b）。

// linuxSelfUpgrader 返回 Linux 上的 agent.Options.SelfUpgrade；不是被 systemd 管理的常驻服务时返回 nil。
func linuxSelfUpgrader(ops selfOps, env Env, cfg resolved) *agent.SelfUpgrade {
	if ops.getenv("INVOCATION_ID") == "" {
		return nil
	}
	// 单元装在哪一级由单元文件在哪里决定，不能只看是不是 root（root 也可能装在自己的用户级 systemd 里，#413）
	user, ok := agentUnitScope(ops)
	if !ok {
		return nil
	}
	if _, err := ops.lookPath("systemd-run"); err != nil {
		return nil
	}
	dataDir := cfg.dataDir
	su := selfUpgradeBase(dataDir, ops.now, agent.DefaultHostProbe())
	// 自动升级目前只有这条路径（Linux + systemd 管理的常驻服务）真正可用，所以只有这里提供「Hub 远程设置模式」的通道（#362）：
	// macOS / OpenWrt / Windows 的 Agent 不声明 Meta.AutoUpgradeRemote，Hub 一律不发 auto_upgrade_set。
	su.AutoRemote = func(mode string) (agent.RemoteAutoResult, error) {
		return agent.ApplyRemoteAutoUpgrade(dataDir, mode, ops.now())
	}
	// 升级进程被关机 / 重启 / OOM 打断时，由 Agent 接手事务日志里没有人负责的未完成事务（落回新版本已确认或旧版本）。
	// 已安装程序的路径取自事务日志（升级进程写进去的），所以这里不必再算一遍。
	su.Recover = &agent.TxnRecovery{DataDir: dataDir}
	su.Handoff = func(_ context.Context, newBinary, version string) error {
		exe, err := ops.executable()
		if err != nil {
			return fmt.Errorf("无法确定当前可执行文件: %w", err)
		}
		// 被替换过的二进制，/proc/self/exe 会带上 " (deleted)" 后缀
		exe = strings.TrimSuffix(exe, " (deleted)")
		args := systemdRunUpgradeArgs(ops.now(), user, exe, env.ServiceArgs, newBinary, version, cfg)
		if out, err := ops.run("systemd-run", args...); err != nil {
			return fmt.Errorf("systemd-run 启动升级进程失败: %v %s", err, strings.TrimSpace(out))
		}
		return nil
	}
	// 升级前预演（#336 / M3）：交接之前让新程序用 Agent 自己的环境对 Hub 做一次探测握手，连不上就不换（见 selfupgrade_rehearse.go）。
	su.Rehearse = func(ctx context.Context, newBinary, version string, logf func(string, ...any)) error {
		return rehearseNewBinary(ctx, ops, cfg, newBinary, version, logf)
	}
	return su
}

// selfUpgradeBase 是各平台共用的那部分升级能力：本地开关与自动升级设置都读本机的数据目录，主机状态用探测器判断。
// 各平台再补上自己的 Handoff（怎么把升级交给与 Agent 进程树无关的执行者）、Rehearse 与 Recover。
func selfUpgradeBase(dataDir string, now func() time.Time, probe *agent.HostProbe) *agent.SelfUpgrade {
	// 主机正在关机 / 重启时不要开始替换程序：自动升级连「刚开机不久」也顺延，Web 上亲手点的升级只在关机迫在眉睫时拒绝。
	// 上一次升级的事务还没收尾时，新的升级只会被升级进程拒绝，而那时请求已经交接出去、网页上只看到一个没有结果的升级：
	// 所以受理之前就以「主机现在不适合升级」拒绝（静默升级则顺延，不占尝试次数）。
	withTxn := func(host func(context.Context) (agent.HostSignal, bool)) func(context.Context) (agent.HostSignal, bool) {
		return func(ctx context.Context) (agent.HostSignal, bool) {
			if sig, busy := agent.PendingUpgradeTxn(dataDir, agent.TxnEnv{}); busy {
				return sig, true
			}
			return host(ctx)
		}
	}
	return &agent.SelfUpgrade{
		HostBusy:     withTxn(probe.Busy),
		HostImminent: withTxn(probe.Imminent),
		Allowed:      func() bool { return agent.WebUpgradeAllowed(dataDir) },
		AutoMode:     func() string { return agent.AutoUpgradeMode(dataDir) },
		// 每次自动升级检查的结论留一份在数据目录里，`auto-upgrade status` 据此在本机展示「上一次检查」。
		AutoChecked: func(n agent.AutoCheckNote) { _ = agent.WriteAutoCheckNote(dataDir, n) },
		// 静默模式要读的设置（时间段、钉住的公钥）与「同一个版本已经试过几次」的记录，都在本机的数据目录里。
		AutoSettings:  func() (agent.AutoSettings, bool) { return agent.ReadAutoSettings(dataDir) },
		AutoAttempts:  func() agent.AutoAttempts { return agent.ReadAutoAttempts(dataDir) },
		AutoAttempted: func(version string) error { return agent.RecordAutoAttempt(dataDir, version, now()) },
		StageDir:      agent.UpgradeDir(dataDir),
		Note:          func() *termproto.UpgradeNote { return agent.ReadUpgradeNote(dataDir) },
		// 每次握手成功就留下「上线标记」：升级进程靠它确认新版本真的连上了 Hub；连不上就还原旧版本。
		Connected: func(version string) { _ = agent.WriteOnlineMarker(dataDir, version, now()) },
	}
}

// systemdRunUpgradeArgs 拼出 systemd-run 的参数：瞬态单元里执行 `<exe> [前缀] upgrade --from … --auto-rollback …`。
func systemdRunUpgradeArgs(now time.Time, user bool, exe string, prefix []string, newBinary, version string, cfg resolved) []string {
	args := make([]string, 0, 20)
	if user {
		args = append(args, "--user")
	}
	args = append(args,
		"--collect", // 升级进程结束后，瞬态单元不留痕迹（结果写在数据目录里，由 Agent 带给 Hub）
		"--quiet",
		"--unit=relaymesh-agent-upgrade-"+strconv.FormatInt(now.Unix(), 10),
		"--description=RelayMesh Agent Web 升级",
		"--",
		exe,
	)
	args = append(args, prefix...)
	args = append(args, upgradeProcessArgs(user, newBinary, version, cfg)...)
	return args
}

// upgradeProcessArgs 是升级进程的命令行（不含可执行文件与前缀参数）。数据目录显式传入：
// 升级进程的环境（HOME、环境变量）可能与 Agent 服务不同，不能靠它重新推导。
func upgradeProcessArgs(user bool, newBinary, version string, cfg resolved) []string {
	args := []string{"upgrade", "--from", newBinary, "--auto-rollback", "--remove-source", "--expect-version", version}
	if user {
		args = append(args, "--user")
	}
	if cfg.dataDir != "" {
		args = append(args, "--data-dir", cfg.dataDir)
	}
	return args
}
