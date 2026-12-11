package asyncmode

import (
	"strings"
	"time"
)

// ---- 设置页的只读预览（#374）----
//
// 设置页「异步对话」一组要让人看见「异步智能体实际会收到什么」。这里不另写任何一份文字：契约、auth: 行、
// 降级说明、wrapup: 行与 stop hook 的追问，全部由回执本身用的那批函数（Evaluate / ReceiptLines / AuthLine / WrapupLine / PlanStopFollowup）现算。
// 回执的文案以后改了，预览自动跟着变，不会出现「页面一份、回执一份」。
//
// 纯逻辑：不碰数据库与网络。档位由调用方传进来，当前时间也由调用方给（测试里固定），所以同样的输入永远得到同样的输出。

// FallbackProfile 是没有任何档位可用时（不应出现）回执用的保守档位。
func FallbackProfile() Profile { return Profile{Name: "默认", Level: "L1"} }

// NoticeText 是模式状态变化后补给智能体的说明：回执头里的 mode 行加 auth 行，换行连接。
// 没有开启过异步（回执与升级之前逐字一致）时为空串。mcp 层补发说明与设置页预览用的是同一个函数。
func NoticeText(st State, p Profile) string {
	mode, auth := ReceiptLines(st, p)
	lines := append([]string{}, mode...)
	if auth != "" {
		lines = append(lines, auth)
	}
	return strings.Join(lines, "\n")
}

// PreviewProfile 是预览的入参：用户在「授权档位」里建的一档。
type PreviewProfile struct {
	ID      uint
	Default bool
	Profile Profile
}

// PreviewTier 是一档授权在回执里的样子。
type PreviewTier struct {
	ID      uint   `json:"id"`
	Name    string `json:"name"`
	Level   string `json:"level"`
	Default bool   `json:"default"`
	// Line 是这一档在回执里的 auth: 行原文。
	Line string `json:"line"`
	// Truncated 表示规则太长（超过 AuthLineMax），回执里被截断了，智能体读到的比档位里写的短。
	Truncated bool `json:"truncated"`
}

// PreviewDegraded 是异步开着（或开过）却没生效时回执头里的那一行。
type PreviewDegraded struct {
	// Reason 是降级原因：disabled | no_hook | hook_stale。
	Reason string `json:"reason"`
	// Text 是原因的人话（设置页与回执共用 ReasonText）。
	Text string `json:"text"`
	// Line 是回执头里 mode: sync 那一行原文。
	Line string `json:"line"`
}

// PreviewSample 是随工作流状态变化的回执行的一个示例：句子是真函数写的，只有状态（剩余多久、哪几个任务）是演示值。
type PreviewSample struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Line  string `json:"line"`
}

// Preview 是设置页「异步对话」一组里展示的全部内容。
type Preview struct {
	// Header 是异步生效时回执头里模式相关的原文：mode: async、async: 契约、默认档位的 auth: 行。
	Header string `json:"header"`
	// Tiers 是每一档授权在回执里的 auth: 行，顺序同档位列表；恰有一档是默认档。
	Tiers []PreviewTier `json:"tiers"`
	// AuthLineMax 是 auth: 行的字数上限，超过的规则在回执里被截断。
	AuthLineMax int `json:"auth_line_max"`
	// Degraded 是异步开着却没生效时的回执头，按原因各一条。
	Degraded []PreviewDegraded `json:"degraded"`
	// Samples 是随工作流状态变化的回执行与 stop hook 追问的示例（#376：wrapup: 收尾判定取代了回复窗口）。
	Samples []PreviewSample `json:"samples"`
}

// BuildPreview 用档位列表与当前时间生成预览。
// 默认档位取列表里标了默认的第一档；没有标默认的取最靠前的一档（与 store.DefaultAuthProfile 一致）；列表为空用 FallbackProfile。
func BuildPreview(profiles []PreviewProfile, now time.Time) Preview {
	def := FallbackProfile()
	tiers := make([]PreviewTier, 0, len(profiles))
	for _, pp := range profiles {
		n := pp.Profile.normalized()
		line, cut := authLineCut(pp.Profile)
		tiers = append(tiers, PreviewTier{ID: pp.ID, Name: n.Name, Level: n.Level, Default: pp.Default, Line: line, Truncated: cut})
	}
	if len(tiers) > 0 {
		pick := 0
		for i := range tiers {
			if tiers[i].Default {
				pick = i
				break
			}
		}
		for i := range tiers {
			tiers[i].Default = i == pick
		}
		def = profiles[pick].Profile
	}

	// 用真正的判定函数造出各种状态，再交给回执用的同一个函数写成文字。
	effective := Evaluate(Input{Enabled: true, Ever: true, HookSeen: now, Now: now})
	degradedStates := []State{
		Evaluate(Input{Enabled: true, Ever: true, Now: now}),                                                  // 开着，工作流还没见过 hook
		Evaluate(Input{Enabled: true, Ever: true, HookSeen: now.Add(-HookFreshness - time.Minute), Now: now}), // 开着，hook 太久没出现
		Evaluate(Input{Enabled: false, Ever: true, Now: now}),                                                 // 开过，现在关了
	}
	degraded := make([]PreviewDegraded, 0, len(degradedStates))
	for _, st := range degradedStates {
		degraded = append(degraded, PreviewDegraded{Reason: string(st.Reason), Text: ReasonText(st.Reason), Line: NoticeText(st, def)})
	}

	return Preview{
		Header:      NoticeText(effective, def),
		Tiers:       tiers,
		AuthLineMax: AuthLineMax,
		Degraded:    degraded,
		Samples:     previewSamples(),
	}
}

// previewSamples 用演示用的收尾状态调用真正的 WrapupLine / PlanStopFollowup：句子是真函数写的，只有状态（哪几个任务、几条未读）是演示值。
func previewSamples() []PreviewSample {
	gate := []GateTask{{Seq: 12, State: "doing", Title: "示例任务"}, {Seq: 15, State: "todo", Title: "示例任务"}}
	blocked := Wrapup{Strict: true, Tasks: gate, Total: len(gate)}
	return []PreviewSample{
		{
			ID:    "wrapup-blocked",
			Title: "还不能收尾：收尾门开着，还有未完成的任务",
			Line:  WrapupLine(blocked),
		},
		{
			ID:    "wrapup-unread",
			Title: "还不能收尾：收件箱有未读",
			Line:  WrapupLine(Wrapup{Strict: true, Unread: 2, UnreadAnswers: 1}),
		},
		{
			ID:    "wrapup-ready",
			Title: "可以收尾：没有挡着收尾的任务、收件箱已读完",
			Line:  WrapupLine(Wrapup{Strict: true}),
		},
		{
			ID:    "wrapup-released",
			Title: "可以收尾：用户点了「本次放行」，未完成的任务保持原样",
			Line:  WrapupLine(Wrapup{Strict: true, Released: true, Tasks: gate, Total: len(gate)}),
		},
		{
			ID:    "stop-followup-1",
			Title: "智能体想结束一轮、却还有未完成任务：stop hook 追加给它的第 1 条消息",
			Line:  PlanStopFollowup(blocked, 0, "").Message,
		},
		{
			ID:    "stop-followup-2",
			Title: "追问第 2 条（最后一次提醒）：之后不再追问，网页上留一条「带着没做完的事结束」的记录",
			Line:  PlanStopFollowup(blocked, 1, "").Message,
		},
	}
}
