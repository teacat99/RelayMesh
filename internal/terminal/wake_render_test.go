package terminal

import (
	"context"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/sessionprompt"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 唤醒词渲染的终端侧封装（#232 D3，D-376）：升级前各出口的特殊行为要保留，新增的分层要生效。

func newWakeStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("建库失败: %v", err)
	}
	return st
}

func TestRenderLauncherWake_PresetBodyKeepsLegacyBehaviour(t *testing.T) {
	st := newWakeStore(t)
	ctx := context.Background()
	res := renderLauncherWake(ctx, st, launcherWake{Kind: sessionprompt.KindResume, Custom: "  看看 %workflow 的收件箱  ", WorkflowID: "wf-2", MaxRunSec: 1800})
	if res.Text != "看看 wf-2 的收件箱" || res.Layer != store.WakeLayerPreset {
		t.Fatalf("预设自己的正文原样渲染、不补时限提醒：%q (%s)", res.Text, res.Layer)
	}
	// 新开对话同理
	res = renderLauncherWake(ctx, st, launcherWake{Kind: sessionprompt.KindNew, Custom: "接入 %workflow", WorkflowID: " wf-3 ", MaxRunSec: 1800})
	if res.Text != "接入 wf-3" || res.Layer != store.WakeLayerPreset {
		t.Fatalf("新开对话预设正文：%q (%s)", res.Text, res.Layer)
	}
}

func TestRenderLauncherWake_BuiltinGetsLimitNote(t *testing.T) {
	st := newWakeStore(t)
	ctx := context.Background()
	for _, kind := range []sessionprompt.Kind{sessionprompt.KindResume, sessionprompt.KindNew} {
		base := renderLauncherWake(ctx, st, launcherWake{Kind: kind, WorkflowID: "wf-1"})
		if base.Layer != store.WakeLayerBuiltin || strings.Contains(base.Text, "本次运行最长") || strings.Contains(base.Text, "%") {
			t.Fatalf("%s 没有时限时不补提醒：%q (%s)", kind, base.Text, base.Layer)
		}
		got := renderLauncherWake(ctx, st, launcherWake{Kind: kind, WorkflowID: "wf-1", MaxRunSec: 1800, LimitSet: true})
		if got.Text != base.Text+" "+launcherRunLimitNote(1800) {
			t.Fatalf("%s 内置默认后面补一句最长运行时间：\n%s", kind, got.Text)
		}
		if no := renderLauncherWake(ctx, st, launcherWake{Kind: kind, WorkflowID: "wf-1", MaxRunSec: 1800, LimitSet: true, NoLimitNote: true}); no.Text != base.Text {
			t.Fatalf("%s 会话页运行不补时限提醒：\n%s", kind, no.Text)
		}
		// 续聊的默认就是「继续」；新开对话的默认才点名工作流（智能体靠编号接入，#390）
		if kind == sessionprompt.KindResume && base.Text != "继续" {
			t.Fatalf("续聊的默认应就是「继续」：%q", base.Text)
		}
		if kind == sessionprompt.KindNew && !strings.Contains(base.Text, "wf-1") {
			t.Fatalf("新开对话的默认应点名工作流：%q", base.Text)
		}
	}
}

// 时限提醒只在预设自己设了「最长运行时间」时才补（#393 C，Q337）：没设时生效的是平台上限 7 天，那不是用户的选择、对模型没有信息量，
// 还会让二次续聊的「继续」后面多出一句话。自己设了才补（让它在到点之前先汇报进度）；%limit 变量不受影响，写了就照常渲染生效的那个值。
func TestRenderLauncherWake_LimitNoteOnlyWhenThePresetSetsItsOwn(t *testing.T) {
	st := newWakeStore(t)
	ctx := context.Background()
	for _, kind := range []sessionprompt.Kind{sessionprompt.KindResume, sessionprompt.KindNew} {
		base := renderLauncherWake(ctx, st, launcherWake{Kind: kind, WorkflowID: "wf-1"})
		// 没设：生效值是平台上限，内置默认原样发出，一个字不加。
		unset := renderLauncherWake(ctx, st, launcherWake{Kind: kind, WorkflowID: "wf-1", MaxRunSec: headlessTimeoutSec})
		if unset.Layer != store.WakeLayerBuiltin || unset.Text != base.Text || strings.Contains(unset.Text, "本次运行最长") {
			t.Fatalf("%s 没设最长运行时间时不该补时限提醒：%q", kind, unset.Text)
		}
		// 设了：补在内置默认之后。
		set := renderLauncherWake(ctx, st, launcherWake{Kind: kind, WorkflowID: "wf-1", MaxRunSec: 1800, LimitSet: true})
		if set.Text != base.Text+" "+launcherRunLimitNote(1800) || !strings.HasSuffix(set.Text, "本次运行最长 30 分钟，到点会被强制结束：请在那之前先向 RelayMesh 汇报进度，没做完的写清下一步。") {
			t.Fatalf("%s 设了最长运行时间就该补：%q", kind, set.Text)
		}
		// 设成平台上限本身（用户明确写了 7 天）也是自己的选择：照补。
		atCap := renderLauncherWake(ctx, st, launcherWake{Kind: kind, WorkflowID: "wf-1", MaxRunSec: headlessTimeoutSec, LimitSet: true})
		if !strings.HasSuffix(atCap.Text, "本次运行最长 7 天，到点会被强制结束：请在那之前先向 RelayMesh 汇报进度，没做完的写清下一步。") {
			t.Fatalf("%s 自己设成 7 天也算设了：%q", kind, atCap.Text)
		}
		// 没设、但没有任何时限值（MaxRunSec = 0，例如会话页之外的调用）：同样不补，也不留残句。
		if zero := renderLauncherWake(ctx, st, launcherWake{Kind: kind, WorkflowID: "wf-1", LimitSet: true}); zero.Text != base.Text {
			t.Fatalf("%s 没有时限值就没有可补的：%q", kind, zero.Text)
		}
	}
	// 用户自己在模板里写的 %limit 不受影响：没设时渲染成生效的平台上限（这是用户明确放的位置）。
	if err := st.SaveSettings(ctx, map[string]any{"wakeTemplates": map[string]any{"resume": "继续 %workflow。%limit"}}); err != nil {
		t.Fatal(err)
	}
	res := renderLauncherWake(ctx, st, launcherWake{Kind: sessionprompt.KindResume, WorkflowID: "wf-g", MaxRunSec: headlessTimeoutSec})
	if res.Layer != store.WakeLayerGlobal || res.Text != "继续 wf-g。"+launcherRunLimitNote(headlessTimeoutSec) {
		t.Fatalf("%%limit 变量不受「是否自己设了」影响：%q (%s)", res.Text, res.Layer)
	}
}

// 没有工作流：续聊的默认就是「继续」，有没有工作流都一样（#390 起内置默认不随它变），不留变量与残句。
func TestRenderLauncherWake_NoWorkflow(t *testing.T) {
	st := newWakeStore(t)
	res := renderLauncherWake(context.Background(), st, launcherWake{Kind: sessionprompt.KindResume, Project: "/srv/app"})
	if res.Text != "继续" || res.Layer != store.WakeLayerBuiltin {
		t.Fatalf("没有工作流时的默认：%q (%s)", res.Text, res.Layer)
	}
}

// 会话模板与全局覆盖里可以用 %limit 放时限提醒；它们是用户自己写的话，Hub 不再另外追加。
func TestRenderLauncherWake_LimitVarInUserTemplates(t *testing.T) {
	st := newWakeStore(t)
	ctx := context.Background()
	if err := st.SaveSettings(ctx, map[string]any{"wakeTemplates": map[string]any{"resume": "全局：继续 %workflow。%limit"}}); err != nil {
		t.Fatal(err)
	}
	res := renderLauncherWake(ctx, st, launcherWake{Kind: sessionprompt.KindResume, WorkflowID: "wf-g", MaxRunSec: 600})
	if res.Layer != store.WakeLayerGlobal || res.Text != "全局：继续 wf-g。"+launcherRunLimitNote(600) {
		t.Fatalf("全局覆盖里的 %%limit：%q (%s)", res.Text, res.Layer)
	}
	if res = renderLauncherWake(ctx, st, launcherWake{Kind: sessionprompt.KindResume, WorkflowID: "wf-g"}); res.Text != "全局：继续 wf-g。" {
		t.Fatalf("没有时限时 %%limit 渲染为空：%q", res.Text)
	}
}
