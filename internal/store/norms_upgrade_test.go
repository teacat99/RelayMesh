package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #386：内置 agent-modes 规范的「出厂旧文」升级。
//
// 内置规范只在库里没有它时播种一次，改了出厂文案存量库不会跟着变——所以启动时把「逐字还是出厂旧文」的字段刷新成当前写法。
// 要守住的事：线上真的存着的那一版必须命中（夹具是从线上读出来的原文）；摘要与正文各自判断、用户改过的字段原样保留
// （差一个换行也算改过）；只认内置那一条（按名称），用户自己建的同文规范、被用户停用的状态都不动；幂等；启动时真的会跑。

const builtinNormName = "agent-modes"

// receiptHeaderMarkers 是回执头里各行的标记词（带冒号）。回执里有没有这些行，好几处测试与消费方靠子串判断
// （resident_prompt_test、wrapup_receipt_test、next_line_test、wait_flows_instructions_test 等），
// 所以内置规范的摘要——它原样出现在每条回执的 active_skills: 行里，同步的也有——不能带上其中任何一个。
var receiptHeaderMarkers = []string{
	"mode:", "async:", "auth:", "resident:", "wrapup:", "window:", "next:", "inbox:", "track:", "tasks:", "hook:",
	"anchor:", "current_phase:", "phase_prompt:", "recent_workflows:", "session_id:", "workflow_id:",
}

func TestBuiltinNormLegacyTextsAreSafe(t *testing.T) {
	if len(DefaultAgentModesSummary) > NormSummaryMaxLen || len(DefaultAgentModesContent) > NormContentMaxLen {
		t.Fatal("当前出厂摘要 / 正文不能超过规范的长度上限")
	}
	var found bool
	for _, u := range builtinNormUpgrades {
		if u.name == builtinNormName {
			found = true
			if len(u.legacySummaries) < 1 || len(u.legacyContents) < 2 {
				t.Errorf("agent-modes 应登记旧摘要与最早、上一版两份旧正文，实际 %d / %d", len(u.legacySummaries), len(u.legacyContents))
			}
		}
		// 旧文与当前出厂文案不同、各代旧文互不相同：否则「刷新」会在每次启动时重复发生，或先后顺序决定结果
		for _, group := range []struct {
			what    string
			current string
			legacy  []string
		}{{"摘要", u.summary, u.legacySummaries}, {"正文", u.content, u.legacyContents}} {
			for i, a := range group.legacy {
				if a == "" || a == group.current {
					t.Errorf("%s %s 的第 %d 份旧文不能为空，也不能等于当前出厂文案", u.name, group.what, i)
				}
				for j, b := range group.legacy {
					if i != j && a == b {
						t.Errorf("%s %s 的第 %d、%d 份旧文重复", u.name, group.what, i, j)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("升级表里应登记内置的 agent-modes")
	}
}

// 线上存着的就是最早的一版（夹具用 manage_skills 的 get 从那台库里读出来）：登记的旧文必须与它逐字相同，否则升级永远不会命中。
func TestStoredFirstGenerationFixtureIsTheRegisteredLegacyContent(t *testing.T) {
	stored := fixtureText386(t, "agent_modes_stored_v1.md")
	if stored != agentModesContentV1 {
		t.Fatal("夹具（线上读出来的正文）应与登记的 agentModesContentV1 逐字相同")
	}
	if stored == agentModesContentPre386 || stored == DefaultAgentModesContent {
		t.Fatal("夹具应是最早的一版，不是上一版也不是当前版")
	}
}

func TestUpgradeBuiltinNormsReplacesVerbatimOldDefaults(t *testing.T) {
	for _, tc := range []struct{ name, summary, content string }{
		{"最早一版（线上存着的）", agentModesSummaryPre386, agentModesContentV1},
		{"上一版", agentModesSummaryPre386, agentModesContentPre386},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newConfirmStore(t)
			ctx := t.Context()
			old := time.Date(2026, 9, 7, 8, 0, 0, 0, time.UTC)
			if err := st.DB().Model(&model.UserNorm{}).Where("name = ?", builtinNormName).
				Updates(map[string]any{"summary": tc.summary, "content": tc.content, "updated_at": old, "sort_order": 7}).Error; err != nil {
				t.Fatal(err)
			}

			n, err := st.upgradeBuiltinNorms(ctx)
			if err != nil || n != 2 {
				t.Fatalf("摘要与正文各刷新一处，应改 2 个字段: n=%d err=%v", n, err)
			}
			got, err := st.GetUserNorm(ctx, builtinNormName)
			if err != nil {
				t.Fatal(err)
			}
			if got.Summary != DefaultAgentModesSummary || got.Content != DefaultAgentModesContent {
				t.Error("摘要与正文都应换成当前出厂文案")
			}
			if got.SortOrder != 7 || !got.IsActive {
				t.Errorf("排序与启用状态不该被动：sort=%d active=%v", got.SortOrder, got.IsActive)
			}
			if !got.UpdatedAt.After(old) {
				t.Error("更新时间应随之刷新，页面上能看出它变过")
			}

			if n, err := st.upgradeBuiltinNorms(ctx); err != nil || n != 0 {
				t.Fatalf("升级应是幂等的: n=%d err=%v", n, err)
			}
		})
	}
}

// 摘要与正文各自判断：用户改过哪个字段，就只保留哪个；差一个换行也算改过（逐字相同才升级）。
func TestUpgradeBuiltinNormsKeepsWhateverTheUserEdited(t *testing.T) {
	const mineSummary, mineContent = "我的摘要", "我的正文"
	for _, tc := range []struct {
		name                     string
		summary, content         string
		wantSummary, wantContent string
		wantChanged              int64
	}{
		{"只改过摘要", mineSummary, agentModesContentV1, mineSummary, DefaultAgentModesContent, 1},
		{"只改过正文（末尾加了一段）", agentModesSummaryPre386, agentModesContentV1 + "\n\n我加的一段", DefaultAgentModesSummary, agentModesContentV1 + "\n\n我加的一段", 1},
		{"两个都改过", mineSummary, mineContent, mineSummary, mineContent, 0},
		{"差一个换行也算改过", agentModesSummaryPre386 + "\n", agentModesContentV1 + "\n", agentModesSummaryPre386 + "\n", agentModesContentV1 + "\n", 0},
		{"已经是当前写法", DefaultAgentModesSummary, DefaultAgentModesContent, DefaultAgentModesSummary, DefaultAgentModesContent, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newConfirmStore(t)
			ctx := t.Context()
			if err := st.DB().Model(&model.UserNorm{}).Where("name = ?", builtinNormName).
				Updates(map[string]any{"summary": tc.summary, "content": tc.content}).Error; err != nil {
				t.Fatal(err)
			}
			n, err := st.upgradeBuiltinNorms(ctx)
			if err != nil || n != tc.wantChanged {
				t.Fatalf("应改 %d 个字段: n=%d err=%v", tc.wantChanged, n, err)
			}
			got, _ := st.GetUserNorm(ctx, builtinNormName)
			if got.Summary != tc.wantSummary || got.Content != tc.wantContent {
				t.Errorf("字段不对：summary=%q content 前 40 字=%q", got.Summary, truncateRunes(got.Content, 40))
			}
		})
	}
}

// 只认内置那一条（按名称）：用户自己建的规范文字恰好与旧出厂文案相同，也不是它；被用户停用的内置规范只升级文字，不改停用状态。
func TestUpgradeBuiltinNormsOnlyTouchesTheBuiltinByName(t *testing.T) {
	st := newConfirmStore(t)
	ctx := t.Context()
	if err := st.CreateUserNorm(ctx, &model.UserNorm{Name: "my-modes", Summary: agentModesSummaryPre386, Content: agentModesContentV1, IsActive: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&model.UserNorm{}).Where("name = ?", builtinNormName).
		Updates(map[string]any{"summary": agentModesSummaryPre386, "content": agentModesContentV1, "is_active": false}).Error; err != nil {
		t.Fatal(err)
	}

	n, err := st.upgradeBuiltinNorms(ctx)
	if err != nil || n != 2 {
		t.Fatalf("只应刷新内置那一条的两个字段: n=%d err=%v", n, err)
	}
	mine, err := st.GetUserNorm(ctx, "my-modes")
	if err != nil {
		t.Fatal(err)
	}
	if mine.Summary != agentModesSummaryPre386 || mine.Content != agentModesContentV1 {
		t.Error("用户自己建的规范不该被动，哪怕文字与旧出厂文案相同")
	}
	builtin, _ := st.GetUserNorm(ctx, builtinNormName)
	if builtin.IsActive {
		t.Error("用户停用的内置规范应保持停用")
	}
	if builtin.Summary != DefaultAgentModesSummary || builtin.Content != DefaultAgentModesContent {
		t.Error("停用的内置规范文字也应升级成当前出厂文案")
	}
}

// 升级发生在启动时：旧库重新打开之后，内置规范就是当前出厂文案；用户改过的不动。
func TestOpeningAnOldDatabaseUpgradesTheBuiltinNorm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relaymesh.db")
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&model.UserNorm{}).Where("name = ?", builtinNormName).
		Updates(map[string]any{"summary": agentModesSummaryPre386, "content": agentModesContentV1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	got, err := st2.GetUserNorm(t.Context(), builtinNormName)
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary != DefaultAgentModesSummary || got.Content != DefaultAgentModesContent {
		t.Error("重新打开旧库时应把内置规范刷新成当前出厂文案")
	}
	if !strings.Contains(got.Content, "异步下的状态") {
		t.Error("当前出厂正文应带「异步下的状态」一节")
	}
}

// 当前出厂文案本身：摘要先说适用范围、不再宣传三种模式；正文带「异步下的状态」，引用的回执行都是异步回执里真有的，原有各节不丢。
func TestAgentModesDefaultsScopeTheModes(t *testing.T) {
	for _, gone := range []string{"online", "away", "autopilot", "值守", "兜底"} {
		if strings.Contains(DefaultAgentModesSummary, gone) {
			t.Errorf("出厂摘要会出现在每条回执里（异步也一样），不该宣传对异步没有意义的场景模式 %q", gone)
		}
	}
	for _, must := range []string{"只用于同步 1:1 与外部编排", "异步对话以回执头里的异步契约、授权与常驻规则为准", "Phase 0-7 开发工作流"} {
		if !strings.Contains(DefaultAgentModesSummary, must) {
			t.Errorf("出厂摘要缺少 %q", must)
		}
	}
	// 摘要进每一条回执（同步的也进）。回执里有没有 resident: / wrapup: / next: 这类头部标记，好几处测试是靠子串判断的，
	// 摘要里写了「带冒号的标记词」就等于每条回执都冒出一个假标记——第一版就是这样被 TestResidentSilentWhenNotConfigured 抓到的。
	for _, marker := range receiptHeaderMarkers {
		if strings.Contains(DefaultAgentModesSummary, marker) {
			t.Errorf("出厂摘要里不能出现回执头标记词 %q：它会出现在每条回执里，让「回执里有没有这一行」的判断失灵", marker)
		}
	}

	for _, must := range []string{
		"异步对话见第 5 节", // 前言里的说明
		"## 5. 异步下的状态（回执头有 mode: async 时）",
		"异步对话里没有对应物",
		"auth: 行", `async_ask（risk:"L2"）`, "default_option", `kind:"plan"`, "inbox: 行", "wrapup: 行", "resident: 行",
		"current_phase 只是页面上的进度标签", "第 2、3 节",
	} {
		if !strings.Contains(DefaultAgentModesContent, must) {
			t.Errorf("出厂正文缺少 %q", must)
		}
	}
	// 原有各节不丢，「模式判定」旁多了一句「异步不适用」
	for _, keep := range []string{
		"## 1. 模式总览与行为约束", "## 2. Phase 0-7 开发工作流", "## 3. 推理与工程纪律 (C-PLAN / C-RT)", "## 4. 会话工作表 (Workflow Sheet) 自适应规范",
		"| **在线值守** | online |", "| **安全兜底** | away |", "| **外部编排** | autopilot |",
		"> **异步对话**：回执头有 mode: async 时，上面三种模式不适用",
	} {
		if !strings.Contains(DefaultAgentModesContent, keep) {
			t.Errorf("出厂正文不该丢掉 %q", keep)
		}
	}
}

func TestUpgradeBuiltinNormsReportsDatabaseErrors(t *testing.T) {
	st := newConfirmStore(t)
	sqlDB, err := st.DB().DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := st.upgradeBuiltinNorms(t.Context()); err == nil || n != 0 {
		t.Fatalf("库不可用时应返回错误而不是假装成功: n=%d err=%v", n, err)
	}
}
