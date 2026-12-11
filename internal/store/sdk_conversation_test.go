package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// SDK 引擎的对话记忆（#396）：只记 SDK 运行学到的对话，与 hook 汇报的对话链路（AgentLink）互不相干。

func TestSDKConversationRoundTripAndOverwrite(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	now := time.Now()

	if got := st.SDKConversationOf(ctx, "wf-a"); got != "" {
		t.Fatalf("没记过时应为空，得到 %q", got)
	}
	if !st.RecordSDKConversation(ctx, "wf-a", "agent-1111", now) {
		t.Fatal("合法的工作流与对话编号应记得下来")
	}
	if got := st.SDKConversationOf(ctx, "wf-a"); got != "agent-1111" {
		t.Fatalf("记下的编号读不回来：%q", got)
	}
	// 一个工作流只记一个对话：后一次覆盖前一次。
	if !st.RecordSDKConversation(ctx, "wf-a", "agent-2222", now.Add(time.Minute)) {
		t.Fatal("覆盖应成功")
	}
	if got := st.SDKConversationOf(ctx, "wf-a"); got != "agent-2222" {
		t.Fatalf("应被覆盖成新的：%q", got)
	}
	// 前后空白不影响。
	if !st.RecordSDKConversation(ctx, "  wf-a ", " agent-3333 ", now.Add(2*time.Minute)) || st.SDKConversationOf(ctx, " wf-a ") != "agent-3333" {
		t.Fatalf("前后空白应被修剪：%q", st.SDKConversationOf(ctx, "wf-a"))
	}
}

func TestSDKConversationIsPerWorkflowAndIndependentOfAgentLink(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	now := time.Now()

	// hook 汇报的对话链路（编辑器 / CLI）：SDK 记忆既不读它、也不写它。
	st.RecordAgentEvent(ctx, "wf-a", AgentEvent{Kind: AgentEventTool, ConversationID: "chat-ide-9"}, now)
	if got := st.SDKConversationOf(ctx, "wf-a"); got != "" {
		t.Fatalf("hook 汇报的对话不能当成 SDK 的对话：%q", got)
	}
	st.RecordSDKConversation(ctx, "wf-a", "agent-1111", now)
	st.RecordSDKConversation(ctx, "wf-b", "agent-bbbb", now)
	if got := st.AgentLinkOf(ctx, "wf-a").ConversationID; got != "chat-ide-9" {
		t.Fatalf("记 SDK 对话不能改动 hook 的对话链路：%q", got)
	}
	if st.SDKConversationOf(ctx, "wf-a") != "agent-1111" || st.SDKConversationOf(ctx, "wf-b") != "agent-bbbb" {
		t.Fatalf("工作流之间应各记各的：a=%q b=%q", st.SDKConversationOf(ctx, "wf-a"), st.SDKConversationOf(ctx, "wf-b"))
	}
	// 反过来：hook 汇报新对话也不改 SDK 记忆。
	st.RecordAgentEvent(ctx, "wf-a", AgentEvent{Kind: AgentEventTool, ConversationID: "chat-ide-10"}, now.Add(time.Minute))
	if got := st.SDKConversationOf(ctx, "wf-a"); got != "agent-1111" {
		t.Fatalf("hook 汇报新对话不该动 SDK 记忆：%q", got)
	}
}

func TestSDKConversationRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	now := time.Now()
	long := strings.Repeat("a", 65) // 对话编号最长 64 位
	for name, c := range map[string]struct{ wf, conv string }{
		"工作流为空":    {"", "agent-1111"},
		"工作流只有空白":  {"   ", "agent-1111"},
		"对话编号为空":   {"wf-a", ""},
		"对话编号含空格":  {"wf-a", "agent 1111"},
		"对话编号含引号":  {"wf-a", "agent'1111"},
		"对话编号含分号":  {"wf-a", "agent;rm"},
		"对话编号太长":   {"wf-a", long},
		"对话编号含换行":  {"wf-a", "agent\n1"},
		"对话编号含中文":  {"wf-a", "对话一"},
		"对话编号含斜杠":  {"wf-a", "../agent"},
		"对话编号含反引号": {"wf-a", "a`b"},
	} {
		if st.RecordSDKConversation(ctx, c.wf, c.conv, now) {
			t.Errorf("%s：不该记下来", name)
		}
	}
	if got := st.SDKConversationOf(ctx, "wf-a"); got != "" {
		t.Fatalf("非法输入不该留下任何记忆：%q", got)
	}
	// 64 位刚好合法（格式与 hook 汇报的对话编号同一个）。
	if !st.RecordSDKConversation(ctx, "wf-a", strings.Repeat("b", 64), now) {
		t.Fatal("64 位的编号应合法")
	}
}

func TestSDKConversationKeyIsBoundedForLongWorkflowIDs(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	now := time.Now()
	longWF := strings.Repeat("工作流", 60) // 远超键长上限的工作流编号
	if k := sdkConvKey(longWF); len(k) > 64 {
		t.Fatalf("键最长 64：%d %q", len(k), k)
	}
	if !st.RecordSDKConversation(ctx, longWF, "agent-long", now) || st.SDKConversationOf(ctx, longWF) != "agent-long" {
		t.Fatal("很长的工作流编号也应能记、能读")
	}
	// 不同的工作流不能撞同一个键。
	if sdkConvKey("wf-a") == sdkConvKey("wf-b") {
		t.Fatal("不同工作流的键不该相同")
	}
}

// 比较后再删：运行失败到记录结果之间，别的运行可能已经学到新的对话，不能把新的也删了。
func TestForgetSDKConversationOnlyWhenItIsExactlyTheOneGiven(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	now := time.Now()
	st.RecordSDKConversation(ctx, "wf-a", "agent-old", now)

	if st.ForgetSDKConversation(ctx, "wf-a", "agent-other") {
		t.Fatal("记着的不是它，不能删")
	}
	if got := st.SDKConversationOf(ctx, "wf-a"); got != "agent-old" {
		t.Fatalf("没删成的不该有变化：%q", got)
	}
	if st.ForgetSDKConversation(ctx, "wf-b", "agent-old") {
		t.Fatal("别的工作流记着同一个编号也不该被删（这里本来就没记）")
	}
	st.RecordSDKConversation(ctx, "wf-b", "agent-old", now)
	if !st.ForgetSDKConversation(ctx, "wf-a", "agent-old") {
		t.Fatal("正好是它，应删掉")
	}
	if st.SDKConversationOf(ctx, "wf-a") != "" {
		t.Fatal("应已忘掉")
	}
	if st.SDKConversationOf(ctx, "wf-b") != "agent-old" {
		t.Fatal("别的工作流记着的不受影响")
	}
	if st.ForgetSDKConversation(ctx, "wf-a", "agent-old") {
		t.Fatal("已经没有了，再删返回 false")
	}
	for _, c := range []struct{ wf, conv string }{{"", "agent-old"}, {"wf-b", ""}, {"  ", " "}} {
		if st.ForgetSDKConversation(ctx, c.wf, c.conv) {
			t.Errorf("空参数不该删任何东西：%+v", c)
		}
	}
	// 竞态：失败的运行 --resume 的是 old，但此刻记着的已经是新学到的 new。
	st.RecordSDKConversation(ctx, "wf-a", "agent-old", now)
	st.RecordSDKConversation(ctx, "wf-a", "agent-new", now.Add(time.Second))
	if st.ForgetSDKConversation(ctx, "wf-a", "agent-old") {
		t.Fatal("记着的已经是新的，不能按旧的删")
	}
	if got := st.SDKConversationOf(ctx, "wf-a"); got != "agent-new" {
		t.Fatalf("新学到的对话要保住：%q", got)
	}
}

// 记录里的内容被改坏 / 对不上工作流时，当没有记着（不 panic、不返回脏数据）。
func TestSDKConversationIgnoresCorruptOrMismatchedRecord(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	now := time.Now()
	key := sdkConvKey("wf-a")
	for name, value := range map[string]string{
		"不是 JSON":     "not json",
		"工作流对不上":      `{"workflow_id":"wf-other","conversation_id":"agent-1111"}`,
		"编号格式不对":      `{"workflow_id":"wf-a","conversation_id":"bad id"}`,
		"编号为空":        `{"workflow_id":"wf-a","conversation_id":""}`,
		"缺少 workflow": `{"conversation_id":"agent-1111"}`,
	} {
		if err := st.db.Save(&model.SystemSetting{Key: key, Value: value, UpdatedAt: now}).Error; err != nil {
			t.Fatal(err)
		}
		if got := st.SDKConversationOf(ctx, "wf-a"); got != "" {
			t.Errorf("%s：应当没有记着，得到 %q", name, got)
		}
	}
}

// 运行记录可以按工作流筛（#396：从运行记录里找 SDK 运行接过的对话）。
func TestListTerminalRunsFiltersByWorkflow(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	for _, c := range []struct{ id, wf string }{{"r1", "wf-a"}, {"r2", "wf-b"}, {"r3", "wf-a"}, {"r4", ""}} {
		r := sampleRun(c.id, "t1", "hostA", model.RunSucceeded)
		r.WorkflowID = c.wf
		if err := st.CreateTerminalRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(f RunFilter) string {
		rows, err := st.ListTerminalRuns(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.RunID)
		}
		return strings.Join(out, ",")
	}
	if got := ids(RunFilter{WorkflowID: "wf-a"}); got != "r3,r1" {
		t.Fatalf("只要 wf-a 的（新的在前）：%q", got)
	}
	if got := ids(RunFilter{WorkflowID: "wf-b"}); got != "r2" {
		t.Fatalf("只要 wf-b 的：%q", got)
	}
	if got := ids(RunFilter{WorkflowID: "wf-none"}); got != "" {
		t.Fatalf("没有这个工作流的运行：%q", got)
	}
	if got := ids(RunFilter{}); got != "r4,r3,r2,r1" {
		t.Fatalf("不带工作流条件时不筛：%q", got)
	}
	if got := ids(RunFilter{WorkflowID: "wf-a", Limit: 1}); got != "r3" {
		t.Fatalf("可与条数一起用：%q", got)
	}
}
