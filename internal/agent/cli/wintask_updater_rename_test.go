//go:build !windows

package cli

// Windows 升级器换程序时的改名重试（#343 F2）。杀毒 / 索引占着刚写好的新程序或旧程序的那几十毫秒里，改名会偶发失败；
// 没有重试时升级会「安全放弃」（旧版本没动，但这次升级白做了）。这里把「会偶发失败的改名」接到换程序那一步，
// 钉住：偶发失败之后升级照常完成并确认上线；一直失败时放弃得干净（旧版本没动、旧 Agent 重新起来、不留垃圾）。

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// flakySwapRename 返回一个改名函数：目标是 target 的前 n 次改名返回「暂时占用」类的错误，之后（以及其它目标）才真的改名。
func flakySwapRename(target string, n int, calls *int) func(oldpath, newpath string) error {
	return func(oldpath, newpath string) error {
		if samePath(newpath, target) {
			*calls++
			if *calls <= n {
				return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EACCES}
			}
		}
		return os.Rename(oldpath, newpath)
	}
}

func useRename(t *testing.T, rn func(oldpath, newpath string) error) {
	t.Helper()
	restore := renameReplace
	t.Cleanup(func() { renameReplace = restore })
	renameReplace = rn
}

func TestWinUpgradeTxnSurvivesTransientRenameFailuresOnTheSwap(t *testing.T) {
	r := newWinRig(t)
	var calls int
	var sleeps []time.Duration
	useRename(t, agent.NewRenameReplace(flakySwapRename(r.agentImg, 3, &calls), func(error) bool { return true },
		func(d time.Duration) { sleeps = append(sleeps, d) }))

	res, err := r.update()
	if err != nil || !res.Confirmed {
		t.Fatalf("换程序时 3 次暂时占用之后应照常完成并确认上线: confirmed=%v err=%v", res.Confirmed, err)
	}
	if calls != 4 || len(sleeps) != 3 {
		t.Fatalf("换程序应尝试 4 次、等 3 次: calls=%d sleeps=%v", calls, sleeps)
	}
	if got := r.tagAt(r.agentImg); got != winNewTag {
		t.Fatalf("无窗口版应已是新版本: %q", got)
	}
	if tx := r.txn(); tx.State != agent.TxnConfirmed {
		t.Fatalf("事务应以 confirmed 收尾: %+v", tx)
	}
	r.wantNoLeftovers()
	// 旧 Agent 只停了一次、新版本只启动了一次：重试发生在停之后、启动之前，不增加任何停启次数。
	if r.ends != 1 || r.runs != 1 {
		t.Fatalf("应停一次、启动一次: ends=%d runs=%d", r.ends, r.runs)
	}
}

func TestWinUpgradeTxnAbortsCleanlyWhenTheSwapStaysBlocked(t *testing.T) {
	r := newWinRig(t)
	var calls int
	var sleeps []time.Duration
	useRename(t, agent.NewRenameReplace(flakySwapRename(r.agentImg, 1000, &calls), func(error) bool { return true },
		func(d time.Duration) { sleeps = append(sleeps, d) }))

	_, err := r.update()
	if err == nil || !strings.Contains(err.Error(), "替换") || !strings.Contains(err.Error(), "旧版本没有被改动") || !strings.Contains(err.Error(), "已重试") {
		t.Fatalf("一直被占用时应放弃，并说明已经重试过: %v", err)
	}
	if calls != 10 || len(sleeps) != 9 {
		t.Fatalf("应尝试 10 次、等 9 次: calls=%d sleeps=%d", calls, len(sleeps))
	}
	r.wantNothingChanged()
	r.wantNoLeftovers()
	if r.runs < 1 {
		t.Fatal("换不上要把旧 Agent 重新起来")
	}
	if tx := r.txn(); tx.State != agent.TxnInterrupted {
		t.Fatalf("应收在 interrupted: %+v", tx)
	}
}
