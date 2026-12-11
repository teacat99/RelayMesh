package terminal

import (
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 取消宽限（#408）：Cursor SDK 垫片被取消后要几秒收尾（取消模型请求、写终局、关桥并清掉桥的子进程），
// 主机默认的 3 秒不够——垫片在关桥之前就被 SIGKILL，桥的子进程会变成孤儿。Hub 给 SDK 运行的 run 帧带更长的宽限，CLI 运行不变。

func TestSDKPresetRunCarriesTheLongerKillGrace(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF, "engine": "sdk", "conversation_id": "chat-9"})
	f.completeWith("")
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "假主机收到运行", func() bool { return f.sim.runCount() == 1 })
	run := f.sim.lastRun()
	if !isSDKCommand(run.Cmd) {
		t.Fatalf("夹具应当提交了 SDK 命令：%s", run.Cmd)
	}
	if want := sdkKillGraceSeconds * 1000; run.KillGraceMS != want {
		t.Errorf("SDK 运行的 kill_grace_ms = %d，想要 %d", run.KillGraceMS, want)
	}
	f.waitRunFinal(t, plan.RunID)
}

// CLI 运行的 run 帧一个字节都不变：不带这个字段（旧主机与新主机一样的 3 秒默认）。
func TestCLIPresetRunKeepsTheDefaultKillGrace(t *testing.T) {
	f, id := launcherFixture(t, map[string]any{"workflow_id": launcherWF})
	f.completeWith("")
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "假主机收到运行", func() bool { return f.sim.runCount() == 1 })
	run := f.sim.lastRun()
	if isSDKCommand(run.Cmd) {
		t.Fatalf("夹具应当提交了 CLI 命令：%s", run.Cmd)
	}
	if run.KillGraceMS != 0 {
		t.Errorf("CLI 运行不该带 kill_grace_ms：%d", run.KillGraceMS)
	}
	f.waitRunFinal(t, plan.RunID)
}

func TestKillGraceForIsKeyedOnTheCommandShape(t *testing.T) {
	const sdkCmd = "relaymesh-sdk-agent -p --output-format stream-json --mode agent 'hi'"
	const cliCmd = "agent -p --output-format stream-json 'hi'"
	if got := killGraceFor(sdkCmd); got != sdkKillGraceSeconds {
		t.Errorf("SDK 命令的宽限 = %d，想要 %d", got, sdkKillGraceSeconds)
	}
	if got := killGraceFor(cliCmd); got != 0 {
		t.Errorf("CLI 命令的宽限 = %d，想要 0", got)
	}
	// 提示词里写什么都骗不了它（与 isSDKCommand 同一条判据）。
	if got := killGraceFor("agent -p --output-format stream-json 'x --output-format stream-json --mode agent'"); got != 0 {
		t.Errorf("提示词里的片段不该让 CLI 命令拿到 SDK 的宽限：%d", got)
	}
}

// 垫片自己的收尾死线必须比 Hub 给的主机宽限短，并留出余量：死线到点才强杀桥组，之后垫片还要写终局、清理并退出。
// （sdkbridge 那边有镜像的断言：它不能反过来引用这里的常量。）
func TestSDKKillGraceCoversTheShimStopDeadline(t *testing.T) {
	grace := time.Duration(sdkKillGraceSeconds) * time.Second
	if grace < sdkbridge.DefaultStopDeadline+3*time.Second {
		t.Errorf("主机宽限 %s 没有给垫片的死线 %s 留出至少 3 秒余量", grace, sdkbridge.DefaultStopDeadline)
	}
	if sdkKillGraceSeconds*1000 > termproto.MaxRunKillGraceMS {
		t.Errorf("宽限 %d 秒超过协议上限 %d 毫秒，主机会把它收进上限", sdkKillGraceSeconds, termproto.MaxRunKillGraceMS)
	}
}
