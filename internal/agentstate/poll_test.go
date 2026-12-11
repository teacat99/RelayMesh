package agentstate

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

// #327：AwaitShell 等后台命令期间 Cursor 每 0.7 秒左右读一次命令输出，hook 看到一串规律的 Read 开始 / 结束，
// 状态芯片因此在「思考」与「工具 Read」之间不停横跳。这里钉住折叠成 wait_shell 的识别、维持与退出规则。

const (
	pollPeriodMs = 700 // 实测：每次轮询（一对 Read 开始 / 结束）的间隔
	pollPairMs   = 130 // 实测：同一对里开始与结束的间隔
)

// pollPairs 生成 n 对 Read 开始 / 结束事件，第一对从 startMs 开始，按实测节奏排列。
func pollPairs(startMs, n int) []step {
	var out []step
	for i := 0; i < n; i++ {
		ms := startMs + i*pollPeriodMs
		out = append(out, ev(ms, EvToolStart).withTool("Read"), ev(ms+pollPairMs, EvToolEnd).withTool("Read"))
	}
	return out
}

func join(parts ...[]step) []step {
	var out []step
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func pollCases() []applyCase {
	return []applyCase{
		{name: "real_cadence_folds_after_three_polls", steps: join(
			[]step{ev(0, EvPrompt).wantState("working/thinking")},
			[]step{
				// 前两对：识别还不够（事件数不足 / 持续不够久），照常走普通路径
				ev(1000, EvToolStart).withTool("Read").wantState("working/tool:Read"),
				ev(1130, EvToolEnd).withTool("Read").wantState("working/thinking"),
				ev(1700, EvToolStart).withTool("Read").wantState("working/tool:Read"),
				ev(1830, EvToolEnd).withTool("Read").wantState("working/thinking"),
				ev(2400, EvToolStart).withTool("Read").wantState("working/tool:Read"),
				// 第 6 个 Read 事件，持续 1530ms ≥ 1500ms：识别成等后台命令，这一条要记录一次、要推一次
				ev(2530, EvToolEnd).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitShell).
					wantRecord(true).wantStateChanged(true).wantDurable(true),
				// 之后的轮询折叠：不记录、不改状态、不写库
				ev(3100, EvToolStart).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll).
					wantRecord(false).wantStateChanged(false).wantDurable(false),
				ev(3230, EvToolEnd).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll).
					wantRecord(false).wantStateChanged(false).wantDurable(false),
			},
			pollPairs(3800, 20), // 又轮询了 14 秒
			[]step{
				// 命令结束，Agent 回去思考：下一个非 Read 事件接管
				ev(18000, EvThought).wantState("working/thinking").wantStateChanged(true).wantRecord(true),
			},
		), check: func(t *testing.T, s Snapshot) {
			if s.LastTool != "Read" && s.LastTool != ToolAwaitShell {
				t.Fatalf("LastTool = %q", s.LastTool)
			}
		}},
		{name: "promotion_marks_last_tool_and_since", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3),
		), check: func(t *testing.T, s Snapshot) {
			if s.Sub != SubWaitShell || s.LastTool != ToolAwaitShell || !s.ToolStartedAt.Equal(at(1000)) {
				t.Fatalf("sub=%q lastTool=%q toolStartedAt=%v", s.Sub, s.LastTool, s.ToolStartedAt)
			}
			if !s.Since.Equal(at(0)) {
				t.Fatalf("只换子状态不该重置 Since：%v", s.Since)
			}
		}},
		{name: "folded_polls_only_refresh_last_event_time", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3),
			pollPairs(3100, 10),
		), check: func(t *testing.T, s Snapshot) {
			if s.Sub != SubWaitShell {
				t.Fatalf("sub = %q", s.Sub)
			}
			// 最后一对：3100 + 9*700 = 9400，结束 9530
			if !s.LastEventAt.Equal(at(9530)) {
				t.Fatalf("LastEventAt = %v，折叠的轮询也要推进最近事件时间", s.LastEventAt)
			}
			if s.pollEvents == 0 {
				t.Fatal("折叠期间这一串的计数应该继续")
			}
		}},
		{name: "parallel_read_batch_is_not_waiting", steps: join(
			[]step{ev(0, EvPrompt)},
			// 一口气并行读 12 个文件：每个文件 hook 来回 60ms，总共不到 1500ms
			func() []step {
				var out []step
				for i := 0; i < 12; i++ {
					ms := 1000 + i*120
					out = append(out,
						ev(ms, EvToolStart).withTool("Read").wantState("working/tool:Read"),
						ev(ms+60, EvToolEnd).withTool("Read").wantState("working/thinking"))
				}
				return out
			}(),
			[]step{ev(3000, EvToolStart).withTool("Shell").wantState("working/tool:Shell")},
		)},
		{name: "slow_reads_are_not_waiting", steps: join(
			[]step{ev(0, EvPrompt)},
			// 每次读完想一会儿再读下一个（读完到下一个开始隔 3.3 秒，超过 PollGap 3 秒）：每次都从头数
			func() []step {
				var out []step
				for i := 0; i < 8; i++ {
					ms := 1000 + i*3500
					out = append(out,
						ev(ms, EvToolStart).withTool("Read").wantState("working/tool:Read"),
						ev(ms+200, EvToolEnd).withTool("Read").wantState("working/thinking"))
				}
				return out
			}(),
		)},
		{name: "thought_between_polls_restarts_the_count", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 2),          // 4 个事件
			[]step{ev(2600, EvThought)}, // 思考心跳插进来：清零
			pollPairs(3000, 2),          // 又 4 个事件，不够 6 个
			[]step{ev(4400, EvThought).wantState("working/thinking")},
		), check: func(t *testing.T, s Snapshot) {
			if s.Sub == SubWaitShell {
				t.Fatal("中间夹了别的事件，不该认成等待")
			}
		}},
		{name: "other_tool_between_polls_restarts_the_count", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 2),
			[]step{ev(2500, EvToolStart).withTool("Grep"), ev(2600, EvToolEnd).withTool("Grep")},
			pollPairs(2900, 2),
			[]step{ev(4500, EvToolStart).withTool("Shell").wantState("working/tool:Shell")},
		)},
		{name: "tool_fail_between_polls_restarts_the_count", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 2),
			[]step{ev(2500, EvToolFail).withTool("Read")},
			pollPairs(2900, 2),
		), check: func(t *testing.T, s Snapshot) {
			if s.Sub == SubWaitShell {
				t.Fatal("工具失败打断了这一串，不该认成等待")
			}
		}},
		{name: "next_non_read_event_takes_over_from_wait_shell", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3),
			[]step{ev(4000, EvToolStart).withTool("Shell").wantState("working/tool:Shell").wantStateChanged(true)},
			[]step{ev(5000, EvToolEnd).withTool("Shell").wantState("working/thinking")},
			[]step{ev(6000, EvResponse).wantState("working/responding")},
			[]step{ev(7000, EvStop).withStatus("completed").wantState("idle")},
		)},
		{name: "stop_while_waiting_goes_idle", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3),
			[]step{ev(4000, EvStop).withStatus("completed").wantState("idle")},
			// 之后的一个孤立 Read 从头数，不会被误折叠
			[]step{ev(9000, EvToolStart).withTool("Read").wantState("working/tool:Read")},
		)},
		{name: "abort_while_waiting", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3),
			[]step{ev(4000, EvStop).withStatus("aborted").wantState("aborted")},
		)},
		{name: "approval_wait_replaces_wait_shell", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3),
			[]step{ev(4000, EvApprovalWait).hub().wantState("waiting_approval")},
		), check: func(t *testing.T, s Snapshot) {
			if s.Sub != "" {
				t.Fatalf("sub = %q", s.Sub)
			}
		}},
		{name: "silence_longer_than_keep_makes_a_plain_read", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3),
			// 隔了 15 秒（超过 PollKeep 8 秒）才来的一个 Read：不再算同一次等待，是普通 Read
			[]step{ev(18000, EvToolStart).withTool("Read").wantState("working/tool:Read").wantStateChanged(true).wantRecord(true)},
			[]step{ev(18130, EvToolEnd).withTool("Read").wantState("working/thinking")},
		)},
		{name: "read_long_after_the_wait_ends_is_a_plain_read", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3), // 最后一个轮询事件在 2530ms
			// 等待结束后智能体读一下命令的输出：隔了 8.5 秒（刚过 PollKeep 8 秒），这是一次真实的 Read，照常显示、照常记录
			[]step{ev(11030, EvToolStart).withTool("Read").wantState("working/tool:Read").wantNote("").wantStateChanged(true).wantRecord(true)},
			[]step{ev(11200, EvToolEnd).withTool("Read").wantState("working/thinking")},
		)},
		{name: "read_shortly_after_the_wait_ends_is_taken_as_polling_known_tradeoff", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3), // 最后一个轮询事件在 2530ms
			// 已知的取舍（见 Config.PollKeep）：轮询的阵间静默实测最长 5.04 秒，PollKeep 必须盖住它，
			// 所以等待结束后 8 秒内的第一个 Read 分不出是轮询还是智能体去读输出，按轮询的延续处理——不显示成「工具 Read」，也不写事件记录。
			[]step{ev(6530, EvToolStart).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll).wantStateChanged(false).wantRecord(false)},
			[]step{ev(6660, EvToolEnd).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll)},
			// 之后别的事件照常取代它
			[]step{ev(9000, EvThought).wantState("working/thinking").wantStateChanged(true).wantRecord(true)},
		)},
		{name: "silence_inside_keep_stays_folded", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3), // 最后一个轮询事件在 2530ms
			// 轮询抖了一下，隔 2.5 秒才来下一个（不到 PollKeep）：仍是同一次等待
			[]step{ev(5030, EvToolStart).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll)},
			[]step{ev(5160, EvToolEnd).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll)},
			// 生产实测的最长阵间静默 5.04 秒：照样是同一次等待，不闪回
			[]step{ev(10200, EvToolStart).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll).wantStateChanged(false).wantRecord(false)},
			[]step{ev(10330, EvToolEnd).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll)},
			// 刚好等于 PollKeep（8 秒）：还算同一次；多 1ms 就是新的一次普通 Read
			[]step{ev(18330, EvToolStart).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitPoll)},
			[]step{ev(26331, EvToolStart).withTool("Read").wantState("working/tool:Read").wantNote("").wantStateChanged(true).wantRecord(true)},
		)},
		{name: "old_hook_without_tool_start_still_folds", steps: join(
			[]step{ev(0, EvPrompt)},
			// 旧版 hook 只报 postToolUse（tool_end）：事件间隔 0.7 秒，第 6 个事件时持续 3500ms
			func() []step {
				var out []step
				for i := 0; i < 8; i++ {
					st := ev(1000+i*pollPeriodMs, EvToolEnd).withTool("Read")
					switch {
					case i < 5:
						st = st.wantState("working/thinking")
					case i == 5:
						st = st.wantState("working/wait_shell").wantNote(NoteWaitShell)
					default:
						st = st.wantState("working/wait_shell").wantNote(NoteWaitPoll)
					}
					out = append(out, st)
				}
				return out
			}(),
		)},
		{name: "read_tool_name_variants", steps: join(
			[]step{ev(0, EvPrompt)},
			func() []step {
				var out []step
				names := []string{"read", "ReadFile", "read_file", "READ", " Read "}
				for i := 0; i < 12; i++ {
					ms := 1000 + i*pollPeriodMs
					out = append(out, ev(ms, EvToolEnd).withTool(names[i%len(names)]))
				}
				return out
			}(),
		), check: func(t *testing.T, s Snapshot) {
			if s.Sub != SubWaitShell {
				t.Fatalf("各种写法的 Read 都该算轮询，sub = %q", s.Sub)
			}
		}},
		{name: "other_tool_names_never_fold", steps: join(
			[]step{ev(0, EvPrompt)},
			func() []step {
				var out []step
				names := []string{"Grep", "Glob", "ReadLints", "mcp_read", "Shell", "Task"}
				for i := 0; i < 24; i++ {
					ms := 1000 + i*pollPeriodMs
					out = append(out, ev(ms, EvToolEnd).withTool(names[i%len(names)]))
				}
				return out
			}(),
		), check: func(t *testing.T, s Snapshot) {
			if s.Sub == SubWaitShell {
				t.Fatal("只有 Read 才算轮询")
			}
		}},
		{name: "duplicate_poll_event_is_not_counted_twice", steps: join(
			[]step{ev(0, EvPrompt)},
			[]step{
				ev(1000, EvToolEnd).withTool("Read"),
				ev(1020, EvToolEnd).withTool("Read").wantNote(NoteDuplicate), // 50ms 内重复
				ev(1700, EvToolEnd).withTool("Read"),
				ev(2400, EvToolEnd).withTool("Read"),
				ev(3100, EvToolEnd).withTool("Read"),
				ev(3800, EvToolEnd).withTool("Read").wantState("working/thinking"), // 第 5 个，还没到 6 个
				ev(4500, EvToolEnd).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitShell),
			},
		)},
		{name: "late_poll_event_does_not_count", steps: join(
			[]step{ev(0, EvPrompt)},
			[]step{
				ev(1000, EvToolEnd).withTool("Read"),
				ev(1700, EvToolEnd).withTool("Read"),
				ev(2400, EvToolEnd).withTool("Read"),
				ev(3100, EvToolEnd).withTool("Read"),
				ev(3800, EvToolEnd).withTool("Read").wantState("working/thinking"), // 第 5 个，持续已够久，只差个数
				// 一个比最近事件早 0.8 秒的迟到事件：只记录，不改状态、不进计数——否则这里就凑够 6 个被识别了
				ev(3000, EvToolEnd).withTool("Read").recv(3850).wantNote(NoteLate).wantState("working/thinking"),
				ev(4500, EvToolEnd).withTool("Read").wantState("working/wait_shell").wantNote(NoteWaitShell),
			},
		)},
		{name: "tool_fail_while_waiting_goes_back_to_thinking", steps: join(
			[]step{ev(0, EvPrompt)},
			pollPairs(1000, 3),
			[]step{ev(4000, EvToolFail).withTool("Shell").wantState("working/thinking").wantNote(NoteToolFailed).wantStateChanged(true)},
		)},
	}
}

func TestApplyPollSequences(t *testing.T) {
	cfg := DefaultConfig()
	for _, tc := range pollCases() {
		t.Run(tc.name, func(t *testing.T) {
			var s Snapshot
			for i, st := range tc.steps {
				var ch Change
				s, ch = Apply(s, st.event(), cfg)
				if st.checkState {
					if got := stateStr(s); got != st.want {
						t.Fatalf("step %d (%s %s @%dms): state = %q, want %q (note=%q)", i, st.name, st.tool, st.atMs, got, st.want, ch.Note)
					}
				}
				if st.checkNote && ch.Note != st.note {
					t.Fatalf("step %d (%s %s @%dms): note = %q, want %q", i, st.name, st.tool, st.atMs, ch.Note, st.note)
				}
				if st.checkRec && ch.Record != st.rec {
					t.Fatalf("step %d (%s @%dms): record = %v, want %v", i, st.name, st.atMs, ch.Record, st.rec)
				}
				if st.checkDur && ch.Durable != st.dur {
					t.Fatalf("step %d (%s @%dms): durable = %v, want %v", i, st.name, st.atMs, ch.Durable, st.dur)
				}
				if st.checkChg && ch.StateChanged != st.chg {
					t.Fatalf("step %d (%s @%dms): stateChanged = %v, want %v", i, st.name, st.atMs, ch.StateChanged, st.chg)
				}
			}
			if tc.check != nil {
				tc.check(t, s)
			}
		})
	}
}

// 实测节奏的整段等待：事件表里只留识别那一条，状态只变一次，不写库的折叠事件占绝大多数。
func TestPollStormIsMostlyFolded(t *testing.T) {
	cfg := DefaultConfig()
	var s Snapshot
	s, _ = Apply(s, ev(0, EvPrompt).event(), cfg)
	recorded, stateChanges, durable, total := 0, 0, 0, 0
	for _, st := range pollPairs(1000, 300) { // 约 3.5 分钟的等待
		var ch Change
		s, ch = Apply(s, st.event(), cfg)
		total++
		if ch.Record {
			recorded++
		}
		if ch.StateChanged {
			stateChanges++
		}
		if ch.Durable {
			durable++
		}
	}
	if s.Sub != SubWaitShell {
		t.Fatalf("sub = %q", s.Sub)
	}
	// 识别之前的 5 个事件各记一条、各改一次状态（开始 → 工具 Read，结束 → 思考），识别那一条再记一条、再改一次。
	if recorded > 6 || stateChanges > 6 || durable > 6 {
		t.Fatalf("600 个轮询事件里 recorded=%d stateChanges=%d durable=%d，折叠没起作用", recorded, stateChanges, durable)
	}
	if total != 600 {
		t.Fatalf("total = %d", total)
	}
}

// 没有配置（PollMinEvents 为 0）时不折叠：零值配置不会把每一个 Read 都认成等待。
func TestPollFoldingDisabledByZeroConfig(t *testing.T) {
	cfg := DefaultConfig()
	cfg.PollMinEvents = 0
	var s Snapshot
	s, _ = Apply(s, ev(0, EvPrompt).event(), cfg)
	for _, st := range pollPairs(1000, 20) {
		var ch Change
		s, ch = Apply(s, st.event(), cfg)
		if s.Sub == SubWaitShell || ch.Note == NoteWaitShell || ch.Note == NoteWaitPoll {
			t.Fatalf("关闭折叠后出现了 wait_shell：%q %q", s.Sub, ch.Note)
		}
	}
}

// 非交互运行的输出（SourceRun）是确定的事件流：再规律的 Read 也不靠节奏去推断，一律照常是「工具 Read」。
func TestPollFoldingIgnoresRunSource(t *testing.T) {
	cfg := DefaultConfig()
	var s Snapshot
	first := ev(0, EvPrompt).event()
	first.Source = SourceRun
	s, _ = Apply(s, first, cfg)
	for i, st := range pollPairs(1000, 20) {
		e := st.event()
		e.Source = SourceRun
		var ch Change
		s, ch = Apply(s, e, cfg)
		if s.Sub == SubWaitShell || ch.Note == NoteWaitShell || ch.Note == NoteWaitPoll {
			t.Fatalf("事件 %d：运行输出的 Read 不该折叠，sub=%q note=%q", i, s.Sub, ch.Note)
		}
		if !ch.Record {
			t.Fatalf("事件 %d：运行输出的每个事件都要记录", i)
		}
	}
	// hook 的轮询夹在运行输出之间不会和它们凑成一串：先来 3 个运行的 Read，再来 3 个 hook 的 Read，总数够了也不折叠
	var s2 Snapshot
	s2, _ = Apply(s2, ev(0, EvPrompt).event(), cfg)
	for i, st := range pollPairs(1000, 3) {
		e := st.event()
		if i < 3 {
			e.Source = SourceRun
		}
		s2, _ = Apply(s2, e, cfg)
	}
	if s2.Sub == SubWaitShell {
		t.Fatalf("运行输出与 hook 的事件不该凑成一串：sub=%q", s2.Sub)
	}
}

// Hub 重启：内存里的这一串没了，但库里的 wait_shell 与最近事件时间还在，接着折叠，不闪回「工具 Read」。
func TestPollFoldSurvivesHubRestart(t *testing.T) {
	cfg := DefaultConfig()
	var s Snapshot
	s, _ = Apply(s, ev(0, EvPrompt).event(), cfg)
	for _, st := range pollPairs(1000, 5) {
		s, _ = Apply(s, st.event(), cfg)
	}
	if s.Sub != SubWaitShell {
		t.Fatalf("前提不成立：sub = %q", s.Sub)
	}
	// 重启后从库里恢复的快照：只有可持久化的字段
	restored := Snapshot{
		State: s.State, Sub: s.Sub, Since: s.Since, Source: s.Source, StartedAt: s.StartedAt,
		LastEventAt: s.LastEventAt, LastTool: s.LastTool, ToolStartedAt: s.ToolStartedAt,
		TurnStartedAt: s.TurnStartedAt, TurnEndedAt: s.TurnEndedAt,
	}
	next := ev(1000+5*pollPeriodMs, EvToolStart).withTool("Read")
	got, ch := Apply(restored, next.event(), cfg)
	if got.Sub != SubWaitShell || ch.Note != NoteWaitPoll || ch.Record || ch.StateChanged {
		t.Fatalf("重启后第一个轮询应当继续折叠：sub=%q note=%q record=%v changed=%v", got.Sub, ch.Note, ch.Record, ch.StateChanged)
	}
}

// 库里的最近事件时间落后很久（比如 Hub 停了一阵）：恢复后的第一个 Read 当普通 Read 处理，再从头数。
func TestPollRestartWithStaleLastEventStartsOver(t *testing.T) {
	cfg := DefaultConfig()
	restored := Snapshot{State: StateWorking, Sub: SubWaitShell, Since: at(0), LastEventAt: at(1000), StartedAt: at(0)}
	got, ch := Apply(restored, ev(60_000, EvToolStart).withTool("Read").event(), cfg)
	if got.Sub != "tool:Read" || ch.Note != "" || !ch.StateChanged {
		t.Fatalf("sub=%q note=%q changed=%v", got.Sub, ch.Note, ch.StateChanged)
	}
}

// 随机的 Read 密集事件流：不 panic，wait_shell 只出现在 working，折叠只发生在 wait_shell 之内，
// 折叠的事件不记录、不改状态、不写库；任何非 Read 事件之后都不再是折叠。
func TestApplyPollStreamsKeepInvariants(t *testing.T) {
	cfg := DefaultConfig()
	names := []string{EvToolStart, EvToolEnd, EvToolStart, EvToolEnd, EvToolStart, EvToolEnd, EvThought, EvResponse,
		EvPrompt, EvStop, EvToolFail, EvApprovalWait, EvApprovalDone}
	tools := []string{"Read", "Read", "Read", "Read", "Shell", "Grep"}
	rng := rand.New(rand.NewSource(20261106))
	foldedSeen, promotedSeen := 0, 0
	for n := 0; n < 3000; n++ {
		var s Snapshot
		clock := 0
		for i := 0; i < 60; i++ {
			clock += rng.Intn(1600)
			if rng.Intn(25) == 0 {
				clock += 12_000 // 偶尔安静很久
			}
			e := Event{Source: SourceHook, Name: names[rng.Intn(len(names))], Tool: tools[rng.Intn(len(tools))], Received: at(clock)}
			if e.Name == EvStop {
				e.Status = "completed"
			}
			if rng.Intn(6) != 0 {
				e.At = at(clock + rng.Intn(1400) - 700)
			}
			prev := s
			var ch Change
			s, ch = Apply(s, e, cfg)
			if s.Sub == SubWaitShell && s.State != StateWorking {
				t.Fatalf("state %q carries wait_shell", s.State)
			}
			switch ch.Note {
			case NoteWaitPoll:
				foldedSeen++
				if ch.Record || ch.StateChanged || ch.Durable {
					t.Fatalf("折叠的轮询不该记录 / 改状态 / 写库：%+v", ch)
				}
				if prev.Sub != SubWaitShell || s.Sub != SubWaitShell || !isPollEvent(e) {
					t.Fatalf("折叠只发生在 wait_shell 之内：prev=%q now=%q event=%+v", prev.Sub, s.Sub, e)
				}
			case NoteWaitShell:
				promotedSeen++
				if !ch.Record || !ch.StateChanged || !ch.Durable || s.Sub != SubWaitShell || !isPollEvent(e) {
					t.Fatalf("识别那一条要记录、要推送、要写库：%+v sub=%q", ch, s.Sub)
				}
			default:
				switch e.Name {
				case EvThought, EvResponse, EvToolStart, EvToolEnd, EvToolFail, EvPrompt, EvStop:
					if !isPollEvent(e) && s.Sub == SubWaitShell && ch.Note != NoteLate && ch.Note != NoteDuplicate {
						t.Fatalf("非 Read 事件之后不该还是 wait_shell：%+v note=%q", e, ch.Note)
					}
				}
			}
		}
	}
	if foldedSeen == 0 || promotedSeen == 0 {
		t.Fatalf("随机流没有覆盖到折叠（folded=%d promoted=%d），调参数", foldedSeen, promotedSeen)
	}
}

func TestIsPollEvent(t *testing.T) {
	cases := []struct {
		name, tool string
		want       bool
	}{
		{EvToolStart, "Read", true},
		{EvToolEnd, "Read", true},
		{EvToolEnd, "read", true},
		{EvToolEnd, "ReadFile", true},
		{EvToolEnd, "read_file", true},
		{EvToolEnd, " read-file ", true},
		{EvToolFail, "Read", false},
		{EvThought, "Read", false},
		{EvToolEnd, "ReadLints", false},
		{EvToolEnd, "mcp_read", false},
		{EvToolEnd, "", false},
		{EvToolStart, "Shell", false},
	}
	for _, c := range cases {
		if got := isPollEvent(Event{Name: c.name, Tool: c.tool}); got != c.want {
			t.Errorf("isPollEvent(%s, %q) = %v, want %v", c.name, c.tool, got, c.want)
		}
	}
}

// ---- Evaluate：轮询停了，展示上退回思考 ----

func waitShellSnap(lastEventMs int) Snapshot {
	return Snapshot{
		State: StateWorking, Sub: SubWaitShell, Since: at(0), StartedAt: at(0), Source: SourceHook,
		LastEventAt: at(lastEventMs), LastTool: ToolAwaitShell, ToolStartedAt: at(1000),
		TurnStartedAt: at(0),
	}
}

func TestEvaluateWaitShellStaysWhilePolling(t *testing.T) {
	th := DefaultThresholds()
	v := Evaluate(EvalInput{Snap: waitShellSnap(60_000), Now: at(62_000)}, th)
	if v.State != StateWorking || v.Sub != SubWaitShell || v.Stalled || v.StalledSoft || v.ApprovalSuspected {
		t.Fatalf("轮询还在继续：%+v", v)
	}
	// 等得再久，只要轮询在继续，就不是工具超时、也不是「可能在等批准」。
	v = Evaluate(EvalInput{Snap: waitShellSnap(3_600_000), Now: at(3_601_000)}, th)
	if v.Sub != SubWaitShell || v.Stalled || v.StalledSoft || v.ApprovalSuspected || v.Reason != "" {
		t.Fatalf("轮询一小时：%+v", v)
	}
}

func TestEvaluateWaitShellDemotesToThinkingWhenPollsStop(t *testing.T) {
	th := DefaultThresholds()
	for _, tc := range []struct {
		name  string
		nowMs int
		want  string
	}{
		{"inside_the_longest_measured_gap", 60_000 + 5_040, SubWaitShell}, // 生产实测的最长阵间静默：不能退回「思考」再闪回
		{"just_inside", 60_000 + 8_000, SubWaitShell},                     // 刚好等于 PollQuiet（8 秒）：还不退
		{"just_outside", 60_000 + 8_001, SubThinking},
		{"long_after", 60_000 + 60_000, SubThinking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := Evaluate(EvalInput{Snap: waitShellSnap(60_000), Now: at(tc.nowMs)}, th)
			if v.Sub != tc.want || v.State != StateWorking {
				t.Fatalf("sub = %q state = %q, want %q", v.Sub, v.State, tc.want)
			}
			if v.ApprovalSuspected {
				t.Fatalf("等后台命令不该被怀疑在等批准：%+v", v)
			}
		})
	}
}

func TestEvaluateDemotedWaitShellFollowsThinkingStallRules(t *testing.T) {
	th := DefaultThresholds()
	// 轮询停了 11 分钟：按思考的规则是软标记「可能卡住」
	v := Evaluate(EvalInput{Snap: waitShellSnap(60_000), Now: at(60_000 + 11*60_000)}, th)
	if v.Sub != SubThinking || !v.StalledSoft || v.Reason != ReasonQuietSoft {
		t.Fatalf("%+v", v)
	}
	// 31 分钟：硬卡住
	v = Evaluate(EvalInput{Snap: waitShellSnap(60_000), Now: at(60_000 + 31*60_000)}, th)
	if v.Sub != SubThinking || !v.Stalled || v.Reason != ReasonQuiet {
		t.Fatalf("%+v", v)
	}
}

func TestEvaluateWaitShellWithoutLastEventIsThinking(t *testing.T) {
	th := DefaultThresholds()
	s := waitShellSnap(0)
	s.LastEventAt = time.Time{}
	v := Evaluate(EvalInput{Snap: s, Now: at(1000)}, th)
	if v.Sub != SubThinking {
		t.Fatalf("没有最近事件时间的 wait_shell 无法证明轮询还在继续：%+v", v)
	}
}

func TestEvaluateWaitShellOnlyAppliesToWorking(t *testing.T) {
	th := DefaultThresholds()
	s := waitShellSnap(60_000)
	s.State = StateWaitingApproval
	v := Evaluate(EvalInput{Snap: s, Now: at(70_000)}, th)
	if strings.Contains(v.Sub, "thinking") {
		t.Fatalf("不是 working 就别动子状态：%+v", v)
	}
}

func TestEvaluateZeroThresholdKeepsWaitShell(t *testing.T) {
	th := DefaultThresholds()
	th.PollQuiet = 0
	v := Evaluate(EvalInput{Snap: waitShellSnap(60_000), Now: at(600_000)}, th)
	if v.Sub != SubWaitShell {
		t.Fatalf("PollQuiet 为 0 表示不退回：%+v", v)
	}
}

// 生产实测（2026-11-06，三段共约 150 秒的 AwaitShell 等待，见 poll_trace_test.go）：轮询一阵一阵的，
// 命令安静时阵内相邻事件最久 0.7 秒；命令在输出内容时是每 2.1～2.6 秒一对；阵与阵之间的静默最长 5.04 秒。
const (
	pollMaxMeasuredGapMs  = 5040
	pollSparsePairGapMs   = 2600 // 命令在输出内容时，相邻两对之间最长的间隔
	pollGapMarginPercent  = 110  // PollGap 至少是上面这个间隔的 1.1 倍：卡在边上的话识别会被反复清零
	pollKeepMarginPercent = 150  // PollKeep 至少是最长阵间静默的 1.5 倍
)

// 默认参数之间的关系：识别从严（PollGap，容得下实测的稀疏节奏）、维持从宽（PollKeep，盖住阵间静默）、
// 展示最后才退回（PollQuiet，不小于 PollKeep）：轮询的阵间静默不会让徽标闪回，识别又不会把真实的连续读文件认成等待。
func TestPollDefaultsAreOrdered(t *testing.T) {
	c, th := DefaultConfig(), DefaultThresholds()
	if !(c.PollGap <= c.PollMinSpan*2 && c.PollGap < c.PollKeep && c.PollKeep <= th.PollQuiet && c.PollMinEvents >= 4) {
		t.Fatalf("默认参数的关系不对：%+v %v", c, th.PollQuiet)
	}
	// 阵内的节奏必须落在识别窗口里：相邻事件最久 700ms，远小于 PollGap。
	if pollPeriodMs*time.Millisecond >= c.PollGap {
		t.Fatalf("实测的轮询间隔 %dms 不在 PollGap %v 之内", pollPeriodMs, c.PollGap)
	}
	// 命令在输出内容时轮询稀疏（每 2.1～2.6 秒一对）：PollGap 不能卡在这个间隔上，要留余量。
	if c.PollGap*100 < time.Duration(pollSparsePairGapMs)*time.Millisecond*pollGapMarginPercent {
		t.Fatalf("PollGap %v 没有给稀疏轮询的 %dms 间隔留出余量", c.PollGap, pollSparsePairGapMs)
	}
	// 阵间静默必须落在维持窗口里，并且留有余量（别的机器、别的负载下可能更长）。
	if c.PollKeep*100 < time.Duration(pollMaxMeasuredGapMs)*time.Millisecond*pollKeepMarginPercent {
		t.Fatalf("PollKeep %v 没有给实测最长的阵间静默 %dms 留出 1.5 倍的余量", c.PollKeep, pollMaxMeasuredGapMs)
	}
}
