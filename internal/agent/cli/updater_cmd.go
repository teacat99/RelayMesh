package cli

import (
	"context"
	"errors"
	"flag"
	"path/filepath"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// updater：专用升级器（#338 / M5 切片 B）。
//
// Linux 靠 systemd-run 把 `upgrade --auto-rollback …` 放到 Agent 的进程树之外，参数都在命令行里。没有 systemd-run 的系统
// （Windows 的任务计划程序、macOS 的 launchd、OpenWrt 的 procd）只能启动一个没有参数可传的单元，所以执行升级所需的一切
// 由 Agent 在交接前补写进作业单（agent.UpdaterSpec），升级器只带一个 --data-dir 去读它：
//
//	relaymesh-agent updater run --data-dir D [--log-file F]
//
// 它不面向用户：Agent 在 Web 升级时现建一个一次性单元来运行它，结束时自行删除。认领协议见 internal/agent/upgradeupdater.go：
// 升级器启动后第一件事是认领作业，交接方（Agent）看到认领才算交接成功，看不到就撤销并报告失败，旧程序一个字节没动。

// updaterDriver 是升级器按平台实现的部分。
type updaterDriver interface {
	// TxnEnv 给认领用（进程是否存活、开机标识、时钟）。
	TxnEnv() agent.TxnEnv
	// Run 执行作业单里的升级；返回 nil 表示新版本已确认连上服务端。
	Run(ctx context.Context, job agent.UpgradeJob, rep *agent.UpgradeReporter) error
	// Finish 在升级器退出前收尾（删掉自己的单元、挪开自己的映像）；无论成败都会调用。
	Finish(job agent.UpgradeJob)
}

// updaterRerunner 是驱动可选的「补跑」能力：升级器不是为一次全新的交接而启动的（认领文件还在，或作业单已经没了 / 作废了）。
// 比如 Windows 升级器任务的开机触发，在升级途中主机重启之后又拉起了一个升级器。这时不能照作业单把升级重做一遍：
// 作业可能早已执行过（重做会把「已经还原的旧版本」再升级一次），事务里的程序更可能处在半截状态——只能收拾上一个升级器留下的摊子。
// 没有实现它的驱动（launchd / procd）保持原行为：接手认领者已经不在的认领，照作业单执行（它们的一次性单元没有开机触发，不会走到这里）。
type updaterRerunner interface {
	// Rerun 处理这次补跑并返回进程退出码；dataDir 是已经取成绝对路径的数据目录。
	Rerun(ctx context.Context, env Env, dataDir string) int
}

// updaterIsRerun 判断这次启动是不是补跑。新的交接由 Agent 写作业单时清掉旧认领（WriteUpgradeJob），所以认领文件还在，
// 说明上一个升级器认领过作业（不论它后来是死是活）；作业单没了或作废了、或没带升级器参数，也没有什么新的交接可做。
func updaterIsRerun(stage string, now time.Time) bool {
	if _, ok := agent.ReadUpgradeClaim(stage); ok {
		return true
	}
	job, ok := agent.ReadUpgradeJob(stage, now)
	return !ok || job.Updater == nil
}

// updaterDisposer 是驱动可选的「最后一步」：认领、上报与结果文件都收拾完、进程马上要退出时调用（无论成败）。
// 给那些「注销单元会结束自己」的平台用（procd 的 service delete）：命令之后进程可能随时被结束，所以它之前什么都要做完。
type updaterDisposer interface{ Dispose() }

func cmdUpdater(ctx context.Context, args []string, env Env) int {
	if len(args) == 0 || args[0] != "run" {
		env.errorf("用法: %s updater run --data-dir <目录> [--log-file <文件>]\n"+
			"（updater 是专用升级器，由 Agent 在 Web 升级时交接给任务计划程序等服务管理器启动，不需要手动运行）\n", env.Prog)
		return 2
	}
	var dataDir, logFile string
	fs := newFlagSet("updater run", env)
	fs.StringVar(&dataDir, "data-dir", env.Getenv(envDataDir), "Agent 的数据目录（作业单、事务日志都在这里）")
	fs.StringVar(&logFile, "log-file", env.Getenv(envLogFile), "把日志写入该文件（自动轮转）；没有控制台时必须给")
	if err := parse(fs, args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(env)
			return 0
		}
		env.errorf("参数错误: %v\n", err)
		return 2
	}
	if dataDir == "" {
		env.errorf("参数错误: updater run 需要 --data-dir\n")
		return 2
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		env.errorf("参数错误: --data-dir 的路径无效: %v\n", err)
		return 2
	}
	// 没有控制台可看（计划任务启动的无窗口版）时，日志与横幅都写进文件；此后 Stdout / Stderr 都指向它。
	if logFile != "" {
		lf, err := openRotatingFile(logFile, logFileMaxBytes)
		if err != nil {
			env.errorf("无法打开日志文件 %s: %v\n", logFile, err)
			return 1
		}
		defer lf.Close()
		env.Stdout, env.Stderr = lf, lf
	}
	drv, err := realUpdaterDriver(env)
	if err != nil {
		env.errorf("%v\n", err)
		return 1
	}
	return runUpdater(ctx, env, abs, drv)
}

// runUpdater 是升级器的主流程：读作业单 → 认领 → 执行 → 收尾。
func runUpdater(ctx context.Context, env Env, dataDir string, drv updaterDriver) int {
	stage := agent.UpgradeDir(dataDir)
	// 补跑（Windows 升级器任务的开机触发）：不是为一次全新的交接而来，不照作业单重做升级，只收拾上一个升级器留下的摊子。
	if rr, ok := drv.(updaterRerunner); ok && updaterIsRerun(stage, time.Now()) {
		return rr.Rerun(ctx, env, dataDir)
	}
	job, ok := agent.ReadUpgradeJob(stage, time.Now())
	if !ok || job.Updater == nil {
		env.errorf("没有可执行的升级作业：升级目录里没有作业单、作业单已过期，或其中没有升级器参数（%s）\n", agent.UpgradeJobPath(stage))
		return 1
	}
	if !samePath(job.Updater.DataDir, dataDir) {
		env.errorf("命令行的数据目录（%s）与作业单里的（%s）不一致，拒绝执行\n", dataDir, job.Updater.DataDir)
		return 1
	}
	if _, err := agent.ClaimUpgradeJob(stage, job.ID, drv.TxnEnv()); err != nil {
		if errors.Is(err, agent.ErrUpgradeClaimed) {
			env.printf("另一个升级器已经在处理这份作业，本进程退出\n")
			return 0
		}
		env.errorf("无法认领升级作业: %v\n", err)
		return 1
	}
	code := runClaimedUpdate(ctx, env, stage, job, drv)
	// 认领撤掉、上报送完之后才轮到最后一步：它可能让服务管理器结束本进程，所以放在这里，之前的一切都已落盘。
	// 只有认领过作业的升级器走到这里；没抢到认领的上面已经返回，不会去注销别人正在用的单元。
	if d, ok := drv.(updaterDisposer); ok {
		d.Dispose()
	}
	return code
}

// runClaimedUpdate 在作业已经认领之后执行升级并收尾；返回时认领已撤掉、上报已送完（或超时）。
func runClaimedUpdate(ctx context.Context, env Env, stage string, job agent.UpgradeJob, drv updaterDriver) int {
	defer agent.RemoveUpgradeClaim(stage)

	// 升级进度上报（切片 A）：与 Linux 的升级进程同一个上报器——先落盘、再尽力送出，Hub 不可达不影响升级。
	var rep *agent.UpgradeReporter
	logf := func(format string, args ...any) { env.errorf("升级进度汇报: "+format+"\n", args...) }
	if r := agent.NewUpgradeReporter(stage, agent.ReporterOptions{Logf: logf}); r != nil {
		rep = r
		defer rep.Close(reportCloseWait)
	}

	env.printf("升级器开始工作：%s → %s（作业 %s）\n", orUnknown(job.FromVersion), job.ToVersion, job.ID)
	err := drv.Run(ctx, job, rep)
	drv.Finish(job)
	if err != nil {
		env.errorf("升级没有成功: %v\n", err)
		return 1
	}
	env.printf("升级完成：新版本 %s 已连上服务端\n", job.ToVersion)
	return 0
}
