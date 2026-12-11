package terminal

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// SDK 桥的内存超限（#400，用户 #20749 / #20758）：桥的内存是暂时的峰值，接着原对话续跑一般续得上，所以 Hub 一律按「可重试」处理；
// 已经装在主机上的旧垫片把它报成「不可重试」，也要被 Hub 纠正过来。

// 旧版垫片（默认上限 1536 MB）在用户主机上真实打出过的最后一行（#20749）。
const oldShimMemoryLine = "NonRetriableError: [local_memory_limit] SDK Bridge 的内存超过上限：桥进程组常驻内存 1728 MB，超过上限 1536 MB，" +
	"已取消这次运行（同样的任务大概率再超；可以用 RELAYMESH_SDK_RSS_LIMIT_MB 调高）\n"

// newShimMemoryLine 是当前垫片（internal/sdkbridge）真实会打的那一行：直接用它的分类函数生成，垫片的措辞变了这里跟着变。
func newShimMemoryLine(residentMB, limitMB int) string {
	f := sdkbridge.Classify(fmt.Errorf("%w：桥进程组常驻内存 %d MB，超过上限 %d MB，已取消这次运行（……）", sdkbridge.ErrMemoryLimit, residentMB, limitMB))
	return f.ErrorLine() + "\n"
}

func sdkAndCLICommands(t *testing.T) (sdkCmd, cliCmd, spoofCmd string) {
	t.Helper()
	sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: "w"}.EffectiveSDK()
	var err error
	sdkCmd, err = headlessCmd{Bin: store.DefaultSDKBin, ChatID: "agent-1", Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "hi", SDK: &sdk}.build()
	if err != nil {
		t.Fatal(err)
	}
	cliCmd, err = headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/work/app", Posture: store.HeadlessPostureForce, Prompt: "hi"}.build()
	if err != nil {
		t.Fatal(err)
	}
	spoofCmd, err = headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/work/app", Posture: store.HeadlessPostureForce,
		Prompt: "x --output-format stream-json --mode plan y"}.build()
	if err != nil {
		t.Fatal(err)
	}
	return sdkCmd, cliCmd, spoofCmd
}

func TestSDKMemoryLimitIsRetriableWhicheverCategoryTheShimReports(t *testing.T) {
	sdkCmd, _, _ := sdkAndCLICommands(t)
	const prefix = "Cursor SDK 报了「可重试」的错误：桥的内存超过了上限（" + sdkbridge.CodeMemoryLimit + "）"
	for _, c := range []struct {
		name string
		tail string
		want []string // 失败原因里该有的片段
	}{
		{"旧垫片报「不可重试」", oldShimMemoryLine, []string{"桥进程组常驻内存 1728 MB，超过上限 1536 MB", "垫片已取消这次运行"}},
		{"新垫片报「可重试」", newShimMemoryLine(5000, 4096), []string{"桥进程组常驻内存 5000 MB，超过上限 4096 MB"}},
		{"前面还有别的输出", "{\"type\":\"result\",\"subtype\":\"error\"}\n某些诊断\n" + oldShimMemoryLine, []string{"常驻内存 1728 MB"}},
		{"说明里没有数字", "NonRetriableError: [local_memory_limit] boom\n", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := failedRun(c.tail, 1)
			rec.Command = sdkCmd
			e := classifyRunExit(rec)
			if e.Class != ExitRetriable || !e.Retry || e.Code != sdkbridge.CodeMemoryLimit || !e.IsFailure() {
				t.Fatalf("SDK 内存超限应归「可重试」：%+v", e)
			}
			if !strings.HasPrefix(e.Text, prefix) {
				t.Fatalf("失败原因应以 %q 开头：%q", prefix, e.Text)
			}
			for _, w := range c.want {
				if !strings.Contains(e.Text, w) {
					t.Errorf("失败原因应含 %q：%q", w, e.Text)
				}
			}
			// 常超就去改预设里的上限；环境变量对 Hub 发起的运行不起作用（命令里明写了 --rss-limit-mb），所以不能指到那儿去。
			if !strings.Contains(e.Text, "桥内存上限") || strings.Contains(e.Text, "RELAYMESH_SDK_RSS_LIMIT_MB") {
				t.Errorf("该指向预设的「桥内存上限」而不是环境变量：%q", e.Text)
			}
			if !strings.Contains(e.Text, "续跑") {
				t.Errorf("该说明为什么算可重试：%q", e.Text)
			}
			if strings.Contains(e.Text, "\n") {
				t.Errorf("失败原因必须单行：%q", e.Text)
			}
			if v := failureViewOf(e); v == nil || v.Class != "retriable" || !v.Retry || v.Code != "local_memory_limit" {
				t.Errorf("界面上的失败说明不对：%+v", v)
			}
		})
	}
}

// 只纠正 SDK 引擎的运行：CLI 命令（含提示词里整段照抄 SDK 开关的）里出现同样的错误行，分类不变。
func TestSDKMemoryLimitReclassificationOnlyForSDKCommands(t *testing.T) {
	_, cliCmd, spoofCmd := sdkAndCLICommands(t)
	for name, cmd := range map[string]string{"CLI 命令": cliCmd, "提示词里写了 SDK 的开关": spoofCmd, "旧记录没有命令": ""} {
		rec := failedRun(oldShimMemoryLine, 1)
		rec.Command = cmd
		e := classifyRunExit(rec)
		if e.Class != ExitNonRetriable || e.Retry || strings.Contains(e.Text, "桥内存上限") {
			t.Errorf("%s：不该套用 SDK 的纠正：%+v", name, e)
		}
		if !strings.HasPrefix(e.Text, "Cursor CLI 报了「不可重试」的错误") {
			t.Errorf("%s：原分类与文字应保持：%q", name, e.Text)
		}
	}
	// 别的本地码不受影响：排队超时本来就可重试，桥版本不兼容仍是不可重试。
	sdkCmd, _, _ := sdkAndCLICommands(t)
	for tail, want := range map[string]RunExitClass{
		"RetriableError: [" + sdkbridge.CodeQueueTimeout + "] 排队超时\n":        ExitRetriable,
		"NonRetriableError: [" + sdkbridge.CodeBridgeIncompat + "] 桥版本不兼容\n": ExitNonRetriable,
	} {
		rec := failedRun(tail, 1)
		rec.Command = sdkCmd
		if e := classifyRunExit(rec); e.Class != want || strings.Contains(e.Text, "桥内存上限") {
			t.Errorf("%q：分类应保持 %s：%+v", tail, want, e)
		}
	}
}

// 信号终止是更硬的事实：桥被 OOM 杀掉（signal）时不看错误行，行为不变。
func TestSDKMemoryLimitDoesNotOverrideSignalKill(t *testing.T) {
	sdkCmd, _, _ := sdkAndCLICommands(t)
	rec := failedRun(oldShimMemoryLine, 1)
	rec.Command, rec.Signal = sdkCmd, "KILL"
	if e := classifyRunExit(rec); e.Class != ExitCrashed {
		t.Fatalf("被信号终止应先按崩溃处理：%+v", e)
	}
}

// 集成：旧垫片报「不可重试」的内存超限，在开了自动续跑的 SDK 预设上被排期续跑——用户 #20758 的场景（「我应该是续接的会话，但是内存已经回到正常值」）。
func TestAutoResumeSchedulesSDKMemoryLimitFailureDespiteOldShimCategory(t *testing.T) {
	f, id := autoFixture(t, map[string]any{"engine": "sdk", "posture": "force"})
	ctx, g, clock := context.Background(), f.env.hub.guardian, f.env.clock
	f.rememberSDKConv(t, launcherWF, "agent-sdk-7")
	t0 := clock.Now()
	f.failWith(oldShimMemoryLine)

	first, err := f.runAt(id)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, autoWait, "假主机收到运行", func() bool { return f.sim.runCount() == 1 })
	firstCmd := f.sim.lastRun().Cmd
	if !strings.Contains(firstCmd, " --rss-limit-mb 4096 ") || !strings.Contains(firstCmd, "--resume agent-sdk-7 ") {
		t.Fatalf("命令里应明写默认上限并接着 SDK 记着的对话：%s", firstCmd)
	}
	r := f.waitAutoRecords(t, id, 1)[0]
	if r.FromRun != first.RunID || r.State != store.AutoResumePending || r.Class != "retriable" || r.Code != "local_memory_limit" ||
		!r.Due.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("排期不对：%+v", r)
	}
	texts := f.waitChat(t, "聊天里有结束行与排期行", func(x []string) bool { return chatHas(x, "系统计划 5 分钟后自动续跑") })
	if !chatHas(texts, "已结束：失败", "原因：Cursor SDK 报了「可重试」的错误：桥的内存超过了上限", "常驻内存 1728 MB") || chatHas(texts, "不可重试") {
		t.Fatalf("结束行应写 SDK 内存超限的可重试原因：%q", texts)
	}

	// 到点：用同一条命令续跑一次（同一个对话、同一个上限）。
	f.completeWith(launcherResultOut)
	clock.Advance(5 * time.Minute)
	g.autoResumeTick(ctx, clock.Now())
	eventually(t, autoWait, "假主机收到第二次运行", func() bool { return f.sim.runCount() == 2 })
	if cmd := f.sim.lastRun().Cmd; cmd != firstCmd {
		t.Fatalf("自动续跑的命令应与首次运行完全一样：\n got %s\nwant %s", cmd, firstCmd)
	}
	rr := f.autoPreset(t, id).AutoResumes[0]
	if rr.State != store.AutoResumeStarted || rr.RunID == "" {
		t.Fatalf("开跑后的登记不对：%+v", rr)
	}
	f.waitRunFinal(t, rr.RunID)
}

// 同样的错误行在 CLI 预设上不被纠正：不自动续跑（原有行为）。
func TestAutoResumeDoesNotRetrySDKMemoryLineOnCLIPreset(t *testing.T) {
	f, id := autoFixture(t, nil)
	f.failWith(oldShimMemoryLine)
	if _, err := f.runAt(id); err != nil {
		t.Fatal(err)
	}
	eventually(t, autoWait, "假主机收到运行", func() bool { return f.sim.runCount() == 1 })
	f.waitChat(t, "聊天里有结束行", func(x []string) bool { return chatHas(x, "已结束：失败") })
	if recs := f.autoPreset(t, id).AutoResumes; len(recs) != 0 {
		t.Fatalf("CLI 预设上的这行不该排期续跑：%+v", recs)
	}
}
