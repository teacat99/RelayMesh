package store

import (
	"context"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentstate"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #327：AwaitShell 等后台命令期间 hook 每 0.7 秒报一对 Read（开始 / 结束）。折叠之后：
// 事件表只留识别前后的几条、不再每个轮询写一行会话；库里的 last_event_at 因此落后，展示要用内存里最新的，
// 轮询停了（超过 PollQuiet）再退回「思考」。

func readEv(ms int, name string) agentstate.Event {
	e := agentEv(ms, name)
	e.Tool = "Read"
	return e
}

// pollStorm 灌进 pairs 对轮询（从 startMs 开始，每 700ms 一对），返回最后一个事件的时间（毫秒）与折叠掉的事件数。
func pollStorm(t *testing.T, st *Store, startMs, pairs int) (lastMs, folded int) {
	t.Helper()
	for i := 0; i < pairs; i++ {
		ms := startMs + i*700
		for _, e := range []agentstate.Event{readEv(ms, agentstate.EvToolStart), readEv(ms+130, agentstate.EvToolEnd)} {
			res := mustIngest(t, st, agentIn(e))
			if res.Change.Note == agentstate.NoteWaitPoll {
				folded++
				if res.Change.StateChanged || res.Change.Record || res.Change.Durable {
					t.Fatalf("折叠的轮询不该改状态 / 记录 / 写库：%+v", res.Change)
				}
			}
		}
		lastMs = ms + 130
	}
	return lastMs, folded
}

func TestIngestFoldsWaitShellPollsAndEvaluatesFreshly(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	mustIngest(t, st, agentIn(agentEv(0, agentstate.EvSessionStart)))
	mustIngest(t, st, agentIn(agentEv(100, agentstate.EvPrompt)))
	eventsBefore := countRows(t, st, &model.AgentEventRecord{})

	lastMs, folded := pollStorm(t, st, 1000, 40) // 28 秒的等待，80 个事件
	if folded < 70 {
		t.Fatalf("折叠了 %d 个事件，80 个里至少该折叠 70 个", folded)
	}
	// 事件表：识别之前 5 个 + 识别那 1 个，其余折叠的不写
	if rows := countRows(t, st, &model.AgentEventRecord{}) - eventsBefore; rows != 6 {
		t.Fatalf("80 个轮询事件写进事件表 %d 行，想要 6 行", rows)
	}

	var row model.AgentSession
	if err := st.db.Order("id").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Sub != agentstate.SubWaitShell || row.LastTool != agentstate.ToolAwaitShell {
		t.Fatalf("库里的会话行 sub=%q last_tool=%q", row.Sub, row.LastTool)
	}
	lastAt := agentBase.Add(time.Duration(lastMs) * time.Millisecond)
	if !row.LastEventAt.Before(lastAt.Add(-5 * time.Second)) {
		t.Fatalf("库里的 last_event_at=%v 应该明显落后于最后一个轮询 %v（折叠的轮询不写库）——否则这条测试没有意义", row.LastEventAt, lastAt)
	}

	// 轮询刚刚还在继续：展示 wait_shell，最近事件时间是内存里最新的（不是库里落后的）
	list, err := st.ListAgentSessions(ctx, AgentSessionFilter{WorkflowID: "wf-a"}, lastAt.Add(2*time.Second))
	if err != nil || len(list) != 1 {
		t.Fatalf("ListAgentSessions = %v, %v", list, err)
	}
	v := list[0]
	if v.State != "working" || v.Sub != agentstate.SubWaitShell || v.Stalled || v.StalledSoft || v.ApprovalSuspected {
		t.Fatalf("轮询还在继续时的展示：%+v", v)
	}
	if !v.LastEventAt.Equal(lastAt) || v.QuietSeconds != 2 {
		t.Fatalf("LastEventAt=%v QuietSeconds=%d，应取内存里最新的 %v", v.LastEventAt, v.QuietSeconds, lastAt)
	}

	// 轮询的阵间静默（生产实测最长 5.04 秒）还在 PollQuiet 之内：仍然是 wait_shell，不能先退回「思考」再闪回
	list, err = st.ListAgentSessions(ctx, AgentSessionFilter{WorkflowID: "wf-a"}, lastAt.Add(5*time.Second+40*time.Millisecond))
	if err != nil || len(list) != 1 {
		t.Fatalf("ListAgentSessions = %v, %v", list, err)
	}
	if list[0].State != "working" || list[0].Sub != agentstate.SubWaitShell {
		t.Fatalf("阵间静默期间的展示：%+v", list[0])
	}

	// 轮询停了超过 PollQuiet（8 秒）：退回思考
	list, err = st.ListAgentSessions(ctx, AgentSessionFilter{WorkflowID: "wf-a"}, lastAt.Add(9*time.Second))
	if err != nil || len(list) != 1 {
		t.Fatalf("ListAgentSessions = %v, %v", list, err)
	}
	if list[0].State != "working" || list[0].Sub != agentstate.SubThinking {
		t.Fatalf("轮询停了之后的展示：%+v", list[0])
	}

	// 下一个非 Read 事件接管：写一行事件、状态变化要推送
	thought := agentEv(lastMs+8000, agentstate.EvThought)
	res := mustIngest(t, st, agentIn(thought))
	if !res.Change.StateChanged || !res.Change.Record || res.Snapshot.Sub != agentstate.SubThinking {
		t.Fatalf("轮询之后的思考：%+v sub=%q", res.Change, res.Snapshot.Sub)
	}
}

// Hub 重启后（内存清空）：库里的 wait_shell 与最近事件时间接着认，第一个轮询继续折叠，不闪回「工具 Read」。
func TestWaitShellSurvivesStoreRestart(t *testing.T) {
	st := newMemStore(t)
	mustIngest(t, st, agentIn(agentEv(0, agentstate.EvPrompt)))
	lastMs, _ := pollStorm(t, st, 1000, 6)

	// 模拟重启：丢掉内存里的会话条目（身份条目留着，下一次事件会从库里把会话恢复回来）。
	st.agent.mu.Lock()
	st.agent.sessions = make(map[agentSessionKey]*agentSessionEntry)
	st.agent.mu.Unlock()
	// 恢复回来的最近事件时间是库里写过的那一次（比真实的落后）；只要没落后到超过 PollKeep（8 秒）就接着折叠。
	var row model.AgentSession
	if err := st.db.Order("id").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	next := lastMs + 700
	if gap := time.Duration(next)*time.Millisecond - row.LastEventAt.Sub(agentBase); gap > agentstate.DefaultConfig().PollKeep {
		t.Skipf("库里的 last_event_at 落后 %v，超过 PollKeep，这个场景的第一个 Read 本来就算新的一串", gap)
	}
	res := mustIngest(t, st, agentIn(readEv(next, agentstate.EvToolStart)))
	if res.Snapshot.Sub != agentstate.SubWaitShell || res.Change.Note != agentstate.NoteWaitPoll || res.Change.StateChanged {
		t.Fatalf("重启后的第一个轮询：sub=%q change=%+v", res.Snapshot.Sub, res.Change)
	}
}

// 内存里没有这个会话（刚重启、还没有新事件）：展示用库里的值，不出错。
func TestListAgentSessionsWithoutLiveEntryUsesRow(t *testing.T) {
	st := newMemStore(t)
	mustIngest(t, st, agentIn(agentEv(0, agentstate.EvPrompt)))
	mustIngest(t, st, agentIn(agentEv(500, agentstate.EvThought)))
	st.agent.mu.Lock()
	st.agent.sessions = make(map[agentSessionKey]*agentSessionEntry)
	st.agent.mu.Unlock()
	list, err := st.ListAgentSessions(context.Background(), AgentSessionFilter{WorkflowID: "wf-a"}, agentBase.Add(10*time.Second))
	if err != nil || len(list) != 1 || list[0].State != "working" {
		t.Fatalf("list = %+v, %v", list, err)
	}
}
