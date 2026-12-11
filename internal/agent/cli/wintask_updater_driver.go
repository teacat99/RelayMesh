package cli

import (
	"context"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// Windows 升级器的驱动（updaterDriver 的 Windows 实现）：把引擎（wintask_updater.go）接到 `updater run` 上，
// 并负责收尾——删掉自己的一次性计划任务、把自己的映像挪开。流程与平台无关，真实的 winOps 由调用方注入。

type winUpdaterDriver struct {
	env    Env
	w      winOps
	host   *agent.HostProbe
	txnEnv agent.TxnEnv
	// timeout 是等新版本上线的上限；零值取 defaultOnlineTimeout。
	timeout time.Duration
}

func (d winUpdaterDriver) TxnEnv() agent.TxnEnv { return d.txnEnv }

func (d winUpdaterDriver) Run(ctx context.Context, job agent.UpgradeJob, rep *agent.UpgradeReporter) error {
	res, err := doUpgradeWindowsTxn(ctx, winUpdate{
		env: d.env, w: d.w, host: d.host, txnEnv: d.txnEnv, job: job, rep: rep, timeout: d.timeout,
	})
	for _, n := range res.Notes {
		d.env.printf("提示：%s\n", n)
	}
	if len(res.Commands) > 0 {
		d.env.printf("执行过的命令：\n  %s\n", strings.Join(res.Commands, "\n  "))
	}
	return err
}

func (d winUpdaterDriver) Finish(job agent.UpgradeJob) {
	if job.Updater == nil || job.Updater.Win == nil {
		return
	}
	for _, n := range finishWinUpdater(d.w, *job.Updater.Win) {
		d.env.printf("提示：%s\n", n)
	}
}

// finishWinUpdater 删掉升级器自己的一次性计划任务（运行中的实例不受影响），再处理自己的映像：
// 正在运行的 exe 删不掉但可以改名，改名后安排「本进程退出后」清理；安排不上就留给下次升级 / 卸载时的 cleanStaleBinaries。
// 返回值是需要告诉人的提示（都不致命）。
func finishWinUpdater(w winOps, ws agent.WinUpdaterSpec) (notes []string) {
	if out, err := w.run("schtasks", "/Delete", "/TN", ws.UpdaterTask, "/F"); err != nil {
		// 任务带着开机（用户级为登录）触发器：留着的话，下次开机它会再跑一次，发现没有未收尾的事务，再试着删掉自己（Rerun）；
		// 下次升级会用 /F 覆盖它，卸载也会顺手删掉它。
		notes = append(notes, "删除升级器的一次性计划任务失败（"+err.Error()+" "+strings.TrimSpace(out)+"）；它带着开机触发器，下次开机运行时会发现没有要收拾的事务并再试着删掉自己，下次升级或卸载时也会清掉。")
	}
	remove := w.removeFile
	if remove == nil {
		remove = removeOrMoveAside
	}
	if _, moved := remove(ws.UpdaterImage); moved {
		if w.deferCleanup == nil || w.deferCleanup([]string{ws.UpdaterImage + ".old"}, nil) != nil {
			notes = append(notes, "升级器的映像正被占用，已改名为 .old，下次升级或卸载时清理。")
		}
	}
	return notes
}
