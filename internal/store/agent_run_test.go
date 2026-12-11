package store

import (
	"context"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentstate"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// runIn 造一条「Hub 读到运行输出」的汇报：只知道工作流和对话 ID，不带凭据、主机、目录。
func runIn(ms int, conv, name, tool, status string) AgentIngestInput {
	t := agentBase.Add(time.Duration(ms) * time.Millisecond)
	return AgentIngestInput{
		WorkflowID: "wf-a", ConversationID: conv, Conversation: true,
		Event: agentstate.Event{Source: agentstate.SourceRun, Name: name, Tool: tool, Status: status, Received: t},
	}
}

func hookIn(ms int, conv, name string) AgentIngestInput {
	in := agentIn(agentEv(ms, name))
	in.ConversationID = conv
	return in
}

func at(ms int) time.Time { return agentBase.Add(time.Duration(ms) * time.Millisecond) }

// seedConversation 让这个对话有一个 hook 汇报过的会话（idle）。
func seedConversation(t *testing.T, st *Store, conv string) AgentIngestResult {
	t.Helper()
	mustIngest(t, st, hookIn(0, conv, agentstate.EvSessionStart))
	stop := hookIn(10, conv, agentstate.EvStop)
	stop.Event.Status = agentstate.StopCompleted
	return mustIngest(t, st, stop)
}

func TestConversationIngestTargetsTheNamedConversation(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	// 两个对话：conv-1 最近动过（Latest 会选它），conv-2 才是运行要续的。
	seedConversation(t, st, "conv-2")
	mustIngest(t, st, hookIn(5_000, "conv-1", agentstate.EvPrompt))

	res := mustIngest(t, st, runIn(10_000, "conv-2", agentstate.EvPrompt, "", ""))
	if res.IdentityID == 0 || res.SessionID == 0 || res.NewSession {
		t.Fatalf("run prompt must land on the existing session: %+v", res)
	}
	if res.Snapshot.State != agentstate.StateWorking || res.Snapshot.Source != agentstate.SourceRun {
		t.Fatalf("snapshot = %+v", res.Snapshot)
	}
	tool := runIn(11_000, "conv-2", agentstate.EvToolStart, "Shell", "")
	if r := mustIngest(t, st, tool); r.Snapshot.Sub != "tool:Shell" || !r.Change.StateChanged {
		t.Fatalf("tool_start = %+v", r)
	}

	list, err := st.ListAgentSessions(ctx, AgentSessionFilter{WorkflowID: "wf-a"}, at(20_000))
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	byConv := map[string]AgentSessionView{}
	for _, v := range list {
		byConv[v.ConversationID] = v
	}
	if v := byConv["conv-2"]; v.State != "working" || v.Sub != "tool:Shell" || v.StateSource != "run" {
		t.Fatalf("conv-2 view = %+v", v)
	}
	if v := byConv["conv-1"]; v.State != "working" || v.Sub != "thinking" || v.StateSource != "hook" {
		t.Fatalf("conv-1 must be untouched by the run: %+v", v)
	}
	if n := countRows(t, st, &model.AgentIdentity{}); n != 1 {
		t.Fatalf("a run must never create an identity: %d", n)
	}
}

func TestConversationIngestFindsEndedSessionAndRevivesIt(t *testing.T) {
	st := newMemStore(t)
	seedConversation(t, st, "conv-1")
	end := hookIn(100, "conv-1", agentstate.EvSessionEnd)
	end.Event.Status = agentstate.EndClosed
	if r := mustIngest(t, st, end); r.Snapshot.State != agentstate.StateEnded {
		t.Fatalf("setup: %+v", r.Snapshot)
	}

	// Latest 只找没结束的会话，找不到这个；Conversation 能找到并把它拉起来。
	latest := runIn(60_000, "conv-1", agentstate.EvPrompt, "", "")
	latest.Conversation, latest.Latest = false, true
	if r := mustIngest(t, st, latest); r.IdentityID != 0 {
		t.Fatalf("Latest must not see an ended session: %+v", r)
	}
	res := mustIngest(t, st, runIn(60_000, "conv-1", agentstate.EvPrompt, "", ""))
	if res.Snapshot.State != agentstate.StateWorking || res.Change.Note != agentstate.NoteRevived || !res.Snapshot.EndedAt.IsZero() {
		t.Fatalf("revive = %+v / %+v", res.Snapshot, res.Change)
	}
}

func TestConversationIngestIgnoresUnknownOrInvalidConversation(t *testing.T) {
	st := newMemStore(t)
	seedConversation(t, st, "conv-1")
	before := countRows(t, st, &model.AgentSession{})

	for name, in := range map[string]AgentIngestInput{
		"unknown conversation": runIn(100, "conv-404", agentstate.EvPrompt, "", ""),
		"empty conversation":   runIn(100, "", agentstate.EvPrompt, "", ""),
		"invalid conversation": runIn(100, "bad conv/..", agentstate.EvPrompt, "", ""),
		"other workflow": func() AgentIngestInput {
			in := runIn(100, "conv-1", agentstate.EvPrompt, "", "")
			in.WorkflowID = "wf-other"
			return in
		}(),
	} {
		if r := mustIngest(t, st, in); r.IdentityID != 0 || r.SessionID != 0 {
			t.Errorf("%s: must record nothing, got %+v", name, r)
		}
	}
	if after := countRows(t, st, &model.AgentSession{}); after != before {
		t.Fatalf("sessions %d -> %d", before, after)
	}
}

func TestStateSourceSurvivesRestart(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	seedConversation(t, st, "conv-1")
	mustIngest(t, st, runIn(1_000, "conv-1", agentstate.EvPrompt, "", ""))
	mustIngest(t, st, runIn(2_000, "conv-1", agentstate.EvToolStart, "Read", ""))

	st.agent = agentStateMem{} // 模拟 Hub 重启

	res := mustIngest(t, st, runIn(3_000, "conv-1", agentstate.EvToolEnd, "Read", ""))
	if res.NewSession || res.Snapshot.Source != agentstate.SourceRun {
		t.Fatalf("after restart: %+v", res)
	}
	list, err := st.ListAgentSessions(ctx, AgentSessionFilter{}, at(4_000))
	if err != nil || len(list) != 1 || list[0].StateSource != "run" {
		t.Fatalf("view after restart: %+v %v", list, err)
	}
}

func TestRunAuthorityMakesHookEventsRecordOnly(t *testing.T) {
	st := newMemStore(t)
	seedConversation(t, st, "conv-1")
	mustIngest(t, st, runIn(1_000, "conv-1", agentstate.EvPrompt, "", ""))
	st.SetAgentRunAuthority("wf-a", "conv-1", at(60_000))

	rowsBefore := countRows(t, st, &model.AgentEventRecord{})
	// 运行期间 hook 报了 sessionEnd 和思考心跳：不能把状态改掉。
	end := hookIn(5_000, "conv-1", agentstate.EvSessionEnd)
	end.Event.Status = agentstate.EndClosed
	res := mustIngest(t, st, end)
	if res.Change.Note != agentstate.NoteRunAuthority || res.Change.StateChanged || res.Snapshot.State != agentstate.StateWorking {
		t.Fatalf("hook sessionEnd under authority: %+v / %+v", res.Change, res.Snapshot)
	}
	if res.IdentityID == 0 || res.SessionID == 0 {
		t.Fatalf("result must still name the session: %+v", res)
	}
	thought := mustIngest(t, st, hookIn(5_100, "conv-1", agentstate.EvThought))
	if thought.Change.Note != agentstate.NoteRunAuthority || thought.Change.Record {
		t.Fatalf("thought heartbeats under authority are not recorded: %+v", thought.Change)
	}
	// 只多了 sessionEnd 这一行（带 run_authority 备注），思考心跳不留。
	if rows := countRows(t, st, &model.AgentEventRecord{}); rows != rowsBefore+1 {
		t.Fatalf("event rows %d -> %d, want +1", rowsBefore, rows)
	}
	var last model.AgentEventRecord
	if err := st.db.Order("id DESC").Take(&last).Error; err != nil {
		t.Fatal(err)
	}
	if last.Event != agentstate.EvSessionEnd || last.Source != "hook" || last.Extra == "" {
		t.Fatalf("recorded hook row = %+v", last)
	}

	// 运行输出自己的事件照常推进状态。
	if r := mustIngest(t, st, runIn(6_000, "conv-1", agentstate.EvToolStart, "Shell", "")); r.Snapshot.Sub != "tool:Shell" {
		t.Fatalf("run event under authority: %+v", r.Snapshot)
	}

	// 标记到期（运行结束后的尾巴过去了）：hook 恢复说话。
	late := hookIn(61_000, "conv-1", agentstate.EvPrompt)
	if r := mustIngest(t, st, late); r.Change.Note == agentstate.NoteRunAuthority || r.Snapshot.Source != agentstate.SourceHook {
		t.Fatalf("authority must expire: %+v / %+v", r.Change, r.Snapshot)
	}
}

func TestRunAuthorityOnlyCoversTheNamedConversationAndCanBeRevoked(t *testing.T) {
	st := newMemStore(t)
	seedConversation(t, st, "conv-1")
	seedConversation(t, st, "conv-2")
	st.SetAgentRunAuthority("wf-a", "conv-1", at(60_000))

	// 另一个对话不受影响。
	if r := mustIngest(t, st, hookIn(1_000, "conv-2", agentstate.EvPrompt)); r.Change.Note == agentstate.NoteRunAuthority || r.Snapshot.State != agentstate.StateWorking {
		t.Fatalf("conv-2 must follow hook events: %+v / %+v", r.Change, r.Snapshot)
	}
	// 别的工作流里同名对话也不受影响。
	other := hookIn(1_100, "conv-1", agentstate.EvPrompt)
	other.WorkflowID = "wf-other"
	if r := mustIngest(t, st, other); r.Change.Note == agentstate.NoteRunAuthority {
		t.Fatalf("authority is per workflow: %+v", r.Change)
	}
	// 撤销后立刻恢复。
	st.SetAgentRunAuthority("wf-a", "conv-1", time.Time{})
	if r := mustIngest(t, st, hookIn(2_000, "conv-1", agentstate.EvPrompt)); r.Change.Note == agentstate.NoteRunAuthority || r.Snapshot.State != agentstate.StateWorking {
		t.Fatalf("revoked authority: %+v / %+v", r.Change, r.Snapshot)
	}
}

func TestRunAuthorityDoesNotSwallowAFirstReport(t *testing.T) {
	st := newMemStore(t)
	// 这个对话还没有任何会话行：运行权威只管已经存在的会话，第一次 hook 汇报照常建会话。
	st.SetAgentRunAuthority("wf-a", "conv-new", at(60_000))
	res := mustIngest(t, st, hookIn(100, "conv-new", agentstate.EvSessionStart))
	if !res.NewSession || res.SessionID == 0 || res.Snapshot.State != agentstate.StateIdle {
		t.Fatalf("first report must create the session: %+v", res)
	}
}

func TestSetAgentRunAuthorityIgnoresBlankKeys(t *testing.T) {
	st := newMemStore(t)
	st.SetAgentRunAuthority("", "conv-1", at(1000))
	st.SetAgentRunAuthority("wf-a", "  ", at(1000))
	st.agent.mu.Lock()
	n := len(st.agent.runAuth)
	st.agent.mu.Unlock()
	if n != 0 {
		t.Fatalf("blank keys must not be stored, got %d", n)
	}
}

// ---------- 挂靠（#409）：对话没有会话时，运行输出挂到运行所在位置上已有的身份 ----------

// adoptRunIn 造一条带挂靠位置的运行输出事件。
func adoptRunIn(ms int, conv, name string) AgentIngestInput {
	in := runIn(ms, conv, name, "", "")
	in.Adopt = &AgentAdopt{Dir: "/home/user/RelayMesh/", Hosts: []string{"devhost"}}
	in.ClientKind = "cli"
	return in
}

func TestAdoptCreatesTheSessionOnTheExistingIdentityAtTheRunLocation(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	seeded := seedConversation(t, st, "conv-other") // 这个位置上已经有一个 hook 汇报过的身份
	ids := countRows(t, st, &model.AgentIdentity{})

	res := mustIngest(t, st, adoptRunIn(20_000, "conv-new", agentstate.EvPrompt))
	if res.IdentityID != seeded.IdentityID || res.SessionID == 0 || !res.NewSession {
		t.Fatalf("adopted event must create the session on the existing identity: %+v (identity %d)", res, seeded.IdentityID)
	}
	if res.Snapshot.State != agentstate.StateWorking || res.Snapshot.Source != agentstate.SourceRun {
		t.Fatalf("snapshot = %+v", res.Snapshot)
	}
	if n := countRows(t, st, &model.AgentIdentity{}); n != ids {
		t.Fatalf("adoption must never create an identity: %d -> %d", ids, n)
	}

	// 会话建好之后，运行输出的后续事件按普通路径找到它（不再需要挂靠位置）。
	next := mustIngest(t, st, runIn(21_000, "conv-new", agentstate.EvToolStart, "Shell", ""))
	if next.NewSession || next.SessionID != res.SessionID || next.Snapshot.Sub != "tool:Shell" {
		t.Fatalf("follow-up event must reuse the adopted session: %+v", next)
	}
	list, err := st.ListAgentSessions(ctx, AgentSessionFilter{WorkflowID: "wf-a"}, at(22_000))
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, v := range list {
		switch v.ConversationID {
		case "conv-new":
			if v.State != "working" || v.StateSource != "run" || v.ClientKind != "cli" || v.HostName != "devhost" {
				t.Fatalf("adopted view = %+v", v)
			}
		case "conv-other":
			if v.State != "idle" {
				t.Fatalf("the other conversation must be untouched: %+v", v)
			}
		}
	}
}

func TestAdoptNeverCreatesIdentitiesAndNeedsAnExactLocation(t *testing.T) {
	st := newMemStore(t)
	seedConversation(t, st, "conv-other")
	identities, sessions := countRows(t, st, &model.AgentIdentity{}), countRows(t, st, &model.AgentSession{})

	cases := map[string]*AgentAdopt{
		"unknown directory": {Dir: "/home/user/elsewhere", Hosts: []string{"devhost"}},
		"unknown host":      {Dir: "/home/user/RelayMesh", Hosts: []string{"otherhost"}},
		"host case differs": {Dir: "/home/user/RelayMesh", Hosts: []string{"DevHost"}}, // 候选名由调用方按主机清单解析，这里只做精确匹配
		"no hosts":          {Dir: "/home/user/RelayMesh"},
		"blank hosts":       {Dir: "/home/user/RelayMesh", Hosts: []string{"", "  "}},
		"no directory":      {Hosts: []string{"devhost"}},
	}
	for name, a := range cases {
		in := runIn(30_000, "conv-new", agentstate.EvPrompt, "", "")
		in.Adopt = a
		if r := mustIngest(t, st, in); r.IdentityID != 0 || r.SessionID != 0 || r.NewSession {
			t.Errorf("%s: must record nothing, got %+v", name, r)
		}
	}
	// 没有挂靠位置时和从前一样：什么都不记。
	if r := mustIngest(t, st, runIn(31_000, "conv-new", agentstate.EvPrompt, "", "")); r.IdentityID != 0 {
		t.Fatalf("no Adopt must record nothing: %+v", r)
	}
	if n := countRows(t, st, &model.AgentIdentity{}); n != identities {
		t.Fatalf("identities %d -> %d", identities, n)
	}
	if n := countRows(t, st, &model.AgentSession{}); n != sessions {
		t.Fatalf("sessions %d -> %d", sessions, n)
	}
}

func TestAdoptRefusesAWorkflowBoundToAnotherDirectory(t *testing.T) {
	st := newMemStore(t)
	seedConversation(t, st, "conv-a") // wf-a 绑定在 /home/user/RelayMesh
	// 同一台主机上另一个目录里有别的工作流的身份。
	elsewhere := hookIn(100, "conv-b", agentstate.EvSessionStart)
	elsewhere.WorkflowID, elsewhere.ProjectDirectory = "wf-b", "/home/user/other"
	mustIngest(t, st, elsewhere)
	identities, sessions := countRows(t, st, &model.AgentIdentity{}), countRows(t, st, &model.AgentSession{})

	// wf-a 的运行说自己在 /home/user/other：不能凭它把 wf-a 改挂到别的项目（身份决定工作流归属哪个项目）。
	in := runIn(40_000, "conv-new", agentstate.EvPrompt, "", "")
	in.Adopt = &AgentAdopt{Dir: "/home/user/other", Hosts: []string{"devhost"}}
	if r := mustIngest(t, st, in); r.IdentityID != 0 || r.NewSession {
		t.Fatalf("a workflow bound to another directory must not adopt: %+v", r)
	}
	if n := countRows(t, st, &model.AgentIdentity{}); n != identities {
		t.Fatalf("identities %d -> %d", identities, n)
	}
	if n := countRows(t, st, &model.AgentSession{}); n != sessions {
		t.Fatalf("sessions %d -> %d", sessions, n)
	}
}

func TestAdoptPicksTheMostRecentlySeenIdentityAtTheLocation(t *testing.T) {
	st := newMemStore(t)
	old := seedConversation(t, st, "conv-old") // 凭据 7，较早
	later := hookIn(5_000, "conv-later", agentstate.EvSessionStart)
	later.CredentialID = 8 // 同一主机、同一目录、另一个凭据 = 另一个身份，更近有动静
	laterRes := mustIngest(t, st, later)
	if laterRes.IdentityID == old.IdentityID {
		t.Fatalf("setup: expected two identities, got %d for both", old.IdentityID)
	}
	res := mustIngest(t, st, adoptRunIn(20_000, "conv-new", agentstate.EvPrompt))
	if res.IdentityID != laterRes.IdentityID {
		t.Fatalf("must adopt the most recently seen identity %d, got %d", laterRes.IdentityID, res.IdentityID)
	}
}

func TestLateHookReportFoldsIntoTheAdoptedSessionWhileTheRunLives(t *testing.T) {
	st := newMemStore(t)
	old := seedConversation(t, st, "conv-other")
	res := mustIngest(t, st, adoptRunIn(20_000, "conv-new", agentstate.EvPrompt))
	st.SetAgentRunAuthority("wf-a", "conv-new", at(80_000))
	sessions := countRows(t, st, &model.AgentSession{})

	// hook 补报了同一个对话，但落在另一个身份上（凭据不同）：不能再建第二行——第二行会停在 hook 第一次汇报的状态上。
	late := hookIn(21_000, "conv-new", agentstate.EvSessionStart)
	late.CredentialID = 9
	r := mustIngest(t, st, late)
	if r.IdentityID != old.IdentityID || r.SessionID != res.SessionID || r.NewSession {
		t.Fatalf("late hook must fold into the adopted session: %+v (adopted %+v)", r, res)
	}
	if r.Change.Note != agentstate.NoteRunAuthority || r.Change.StateChanged || r.Snapshot.State != agentstate.StateWorking {
		t.Fatalf("hook under the run authority only leaves a record: %+v / %+v", r.Change, r.Snapshot)
	}
	if n := countRows(t, st, &model.AgentSession{}); n != sessions {
		t.Fatalf("a late hook report must not add a session row: %d -> %d", sessions, n)
	}
}

func TestHookReportOfAnUnknownConversationStillCreatesItsOwnSession(t *testing.T) {
	// 折进挂靠会话只在「别处已经有这个对话的会话」时发生：对话没有任何会话时，运行权威期间的第一次 hook 汇报照常建会话。
	st := newMemStore(t)
	seedConversation(t, st, "conv-other")
	st.SetAgentRunAuthority("wf-a", "conv-new", at(80_000))
	late := hookIn(21_000, "conv-new", agentstate.EvSessionStart)
	late.CredentialID = 9
	r := mustIngest(t, st, late)
	if !r.NewSession || r.SessionID == 0 {
		t.Fatalf("first report of an unknown conversation must create its session: %+v", r)
	}
}

func TestListAgentSessionsKeepsALongRunToolNeutralWhileTheRunLives(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	seedConversation(t, st, "conv-1")
	mustIngest(t, st, runIn(1_000, "conv-1", agentstate.EvPrompt, "", ""))
	mustIngest(t, st, runIn(2_000, "conv-1", agentstate.EvToolStart, "Shell", ""))
	three := int((3*time.Hour + 2*time.Second) / time.Millisecond)
	st.SetAgentRunAuthority("wf-a", "conv-1", at(three+60_000))

	find := func(now time.Time) AgentSessionView {
		t.Helper()
		list, err := st.ListAgentSessions(ctx, AgentSessionFilter{WorkflowID: "wf-a"}, now)
		if err != nil || len(list) != 1 {
			t.Fatalf("list = %+v, %v", list, err)
		}
		return list[0]
	}
	// 运行还活着：工具跑了 3 小时也只是在跑，不报卡住、也不被当成离线。
	v := find(at(three))
	if v.State != "working" || v.Stalled || v.StalledSoft || v.ApprovalSuspected || v.Reason != agentstate.ReasonToolLong {
		t.Fatalf("long run tool while the run lives = %+v", v)
	}
	// 运行权威过期（监视协程没了、没有人再续期）：回到只看沉默时长的老规则。
	v = find(at(three + 2*60_000))
	if v.State != "offline" {
		t.Fatalf("without a live run the quiet session goes offline: %+v", v)
	}
}
