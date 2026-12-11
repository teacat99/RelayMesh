//go:build unix

package sdkbridge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 收尾死线（#408）：被要求停下之后 StopDeadline 内收尾还没做完，就直接强杀桥的进程组。
//
// 起因：Hub 发起的运行里，主机在 SIGTERM 之后只给固定的宽限就 SIGKILL 整个垫片；垫片的收尾（等终局、Shutdown RPC、
// SIGTERM 升级……）在桥卡住时最坏要三十来秒，来不及关桥，桥留在自己进程组里的子进程（模型要求跑的命令）就成了孤儿。

// 桥对取消、Shutdown、SIGTERM 全都不理，还留着一个子进程：没有死线时，收尾要先等 CancelDrain、再等 Shutdown 宽限、再升级信号。
// 有死线时，到点直接清掉桥的整个进程组——Run 很快就能返回，子进程也不会留下。
func TestRunStopDeadlineKillsBridgeGroup(t *testing.T) {
	sc := scripted(initStep(), assistantStep("working"), fakebridge.Step{Spawn: []string{"sleep", "600"}}, fakebridge.Step{Hang: true})
	sc.IgnoreShutdown, sc.IgnoreSigterm = true, true
	lab := newRunLab(t, sc)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := lab.cfg("hi")
	cfg.CancelDrain = 25 * time.Second // 故意设得很长：没有死线时收尾就卡在这里
	cfg.StopDeadline = time.Second
	done := startRun(ctx, cfg)

	var child int
	waitFor(t, 15*time.Second, "假桥起了子进程并产出 working", func() bool {
		r := lab.first("spawn")
		if r == nil || !strings.Contains(lab.out.String(), "working") {
			return false
		}
		f, _ := r["childPid"].(float64)
		child = int(f)
		return child > 0
	})
	if processGone(child) {
		t.Fatalf("子进程 %d 应该还活着", child)
	}

	began := time.Now()
	cancel()
	if code := awaitRun(t, done, 20*time.Second); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	took := time.Since(began)
	// 死线 1 秒 + 收尾的零头；远小于 CancelDrain（25 秒）与 Shutdown 升级（3 + 3 + 2 秒以上）。
	if took > 8*time.Second {
		t.Errorf("取消到返回用了 %s：死线（1 秒）没有起作用", took)
	}
	if took < 900*time.Millisecond {
		t.Errorf("取消到返回只用了 %s：不该早于死线（桥是卡住的，只能靠强杀）", took)
	}
	if !strings.Contains(lab.errb.String(), "强杀桥的进程组") {
		t.Errorf("stderr 应说明是死线强杀的：\n%s", lab.errb.String())
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "cancelled" {
		t.Errorf("result 行应是 cancelled：%v", res)
	}
	if !waitProcGone(child, 5*time.Second) {
		t.Errorf("桥的子进程 %d 在 Run 返回之后还活着（会成为孤儿）", child)
	}
	lab.assertBridgesGone()
}

// 对照：同一个卡住的桥，死线关掉（负数）时收尾走原来的序列——先礼后兵，一层层等，慢得多。
// 这条证明上面那条的「很快」确实来自死线，不是桥本来就退得快。
func TestRunWithoutStopDeadlineStaysOnTheSlowPath(t *testing.T) {
	// 把关桥序列各阶段的等待缩短（同 TestCloseEscalation），免得对照用例拖慢整套测试。
	oldSlack, oldTerm, oldKill := shutdownSlack, termWait, killWait
	shutdownSlack, termWait, killWait = 300*time.Millisecond, 300*time.Millisecond, 3*time.Second
	t.Cleanup(func() { shutdownSlack, termWait, killWait = oldSlack, oldTerm, oldKill })

	sc := scripted(initStep(), assistantStep("working"), fakebridge.Step{Hang: true})
	sc.IgnoreShutdown, sc.IgnoreSigterm = true, true
	lab := newRunLab(t, sc)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := lab.cfg("hi")
	cfg.CancelDrain = 1500 * time.Millisecond
	cfg.ShutdownGrace = 100 * time.Millisecond
	cfg.StopDeadline = -1
	done := startRun(ctx, cfg)
	waitFor(t, 15*time.Second, "产出 working", func() bool { return strings.Contains(lab.out.String(), "working") })

	began := time.Now()
	cancel()
	if code := awaitRun(t, done, 40*time.Second); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	// 至少要把 CancelDrain（1.5 秒）等满，之后还有 Shutdown 宽限与信号升级。
	if took := time.Since(began); took < 1500*time.Millisecond {
		t.Errorf("没有死线时取消到返回只用了 %s，对照不成立（桥并没有卡住收尾）", took)
	}
	if strings.Contains(lab.errb.String(), "强杀桥的进程组") {
		t.Errorf("死线关掉时不该有强杀的说明：\n%s", lab.errb.String())
	}
	lab.assertBridgesGone()
}

// 死线只在「被要求停下」之后才计时：正常的长运行不被它打断。
func TestRunStopDeadlineDoesNotFireWithoutStopRequest(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), assistantStep("slow"), fakebridge.Step{SleepMs: 900},
		resultStep(fakebridge.ResultSpec{Text: "done"})))
	cfg := lab.cfg("hi")
	cfg.StopDeadline = 200 * time.Millisecond // 比运行本身短得多
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitOK, lab.errb.String())
	}
	if strings.Contains(lab.errb.String(), "强杀桥的进程组") {
		t.Errorf("没有被要求停下，死线不该触发：\n%s", lab.errb.String())
	}
	if res := resultLine(t, lab.out.String()); res["subtype"] != "success" {
		t.Errorf("result 行应是 success：%v", res)
	}
	lab.assertBridgesGone()
}

// 取消很快就收尾完的正常情形：死线（默认 15 秒）不会拖慢也不会触发。
func TestRunNormalCancelDoesNotTouchTheDeadline(t *testing.T) {
	lab := newRunLab(t, scripted(initStep(), assistantStep("working"), fakebridge.Step{WaitCancel: true},
		resultStep(fakebridge.ResultSpec{Status: "CANCELLED"})))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startRun(ctx, lab.cfg("hi")) // StopDeadline 零值 = 默认 15 秒
	waitFor(t, 15*time.Second, "产出 working", func() bool { return strings.Contains(lab.out.String(), "working") })

	began := time.Now()
	cancel()
	if code := awaitRun(t, done, 30*time.Second); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitCancelled, lab.errb.String())
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("正常取消用了 %s", took)
	}
	if strings.Contains(lab.errb.String(), "强杀桥的进程组") {
		t.Errorf("正常取消不该动用死线：\n%s", lab.errb.String())
	}
	lab.assertBridgesGone()
}

// 默认死线必须比 Hub 给的主机宽限短，并留出余量（Hub 一侧的常量在 internal/terminal，那边有镜像的断言）。
func TestDefaultStopDeadlineIsBelowHostGrace(t *testing.T) {
	const hostGrace = 20 * time.Second // terminal.sdkKillGraceSeconds
	if DefaultStopDeadline+3*time.Second > hostGrace {
		t.Errorf("DefaultStopDeadline=%s 太接近主机宽限 %s：死线到点后还要留几秒让垫片写终局、清理并退出", DefaultStopDeadline, hostGrace)
	}
}
