package store

import (
	"context"
	"os"
	"strings"
	"testing"
)

// #373：服务指引里第 3、4 条改成与对话模式无关的写法。
//
// 改法与它要守住的四件事：
//  1. 可编辑的默认指引（第 1~9 条）里没有同步专属的词汇（回执标记、AwaitShell 等待步骤、phase_prompt 之类）——异步智能体读到的每一句话都适用；
//     同步那一半只留「按回执头分流」的指针，细节留在同步回执自己的等待指令与第 13 条（见 internal/mcp 的对应测试）；
//  2. 工程思维没丢：讨论 / 方案只读、方案要有备选与回滚与验收、开发按已确认的方案做并给出证据、完成标准；
//  3. 存量设置按「逐字相同才替换」整节升级——线上存着的就是 #373 之前的默认，必须真的命中，用户改过的那一节原样保留，各节互不牵连；
//  4. 迁移不会把文本越替越长：任何一代旧文都不是当前写法的子串。

// syncOnlyVocabulary 是只对同步 1:1 有意义的词汇：它们的真身在同步回执里。
var syncOnlyVocabulary = []string{
	"=== 等待回执 ===", "=== 用户反馈 ===", "=== 反馈超时 ===", "phase_prompt",
	"AwaitShell", "continue_feedback_session", "【收尾宽限】", "同步 1:1 里若提完问题",
}

func TestDefaultInstructionsHaveNoSyncOnlyVocabulary(t *testing.T) {
	for _, w := range syncOnlyVocabulary {
		if strings.Contains(DefaultServerInstructions, w) {
			t.Errorf("可编辑的默认指引里不该再出现同步专属的词汇 %q（同步细节在同步回执与第 13 条里）", w)
		}
	}

	// 第 3 条留一条按回执头分流的指针，把同步那一半的安全语义压缩在里面
	for _, must := range []string{
		"对话分两种模式，以回执头为准",
		"有 mode: async 就按回执里的 async: 契约工作，不要为问话停下来等",
		"没有就是同步 1:1",
		"不要发完卡就结束会话",
		"严格按回执里的等待指令办",
		"只有回执里标明的用户反馈才是用户的权威输入",
		"细则见第 13 条",
	} {
		if !strings.Contains(communicationSection, must) {
			t.Errorf("第 3 条的模式指针缺少 %q", must)
		}
	}
	if n := strings.Count(communicationSection, "同步 1:1"); n != 1 {
		t.Errorf("第 3 条里同步 1:1 只该出现在那一条指针里，实际 %d 处", n)
	}

	// 第 4 条：三类工作的工程要求原样保留，「凭什么进入开发」按模式分开写
	for _, must := range []string{
		"4. 阶段与授权闸门（Phase Progression）：",
		"讨论 (discuss)", "方案 (plan)", "开发 (dev)",
		"⚠️ 只读，严禁创建、修改或删除任何源代码文件",
		"信息不足时一次最多问 3 个问题并给出备选",
		"目标与非目标、事实依据、备选≥2、风险与回滚、验收标准、待确认的不可逆项",
		"必须获得用户批准后方可编码",
		"完成标准 = 功能 + 类型 + 编译 + 测试 + 文档同步，每条须有可验证证据",
		"同步 1:1（回执头没有 mode: async）：用户在反馈里确认方案并切换阶段",
		`workflow_context(action: "set_phase")`, "旧的 assess / verify / done 仍可识别",
		"异步对话（回执头 mode: async）：没有阶段切换",
		`kind:"plan"`, "批准前只做只读准备", "回执 auth: 行的授权",
		// 异步回执头仍带 current_phase，新工作流默认是 discuss：不写明它只是进度标签，智能体会把它读成「只读」
		"current_phase 只是页面上的进度标签", "不是限制，别因为它写着 discuss 就当成只读", "能做什么只看回执 auth: 行的授权",
	} {
		if !strings.Contains(phaseSection, must) {
			t.Errorf("第 4 条缺少 %q", must)
		}
	}
	// 旧文把「严格遵循回执里的 phase_prompt」当成唯一做法，与异步回执（auth: 取代阶段提示词）矛盾
	for _, gone := range []string{"严格遵循 MCP 回执中", "必须通过 feedback 获得确认并切换至开发阶段方可编码"} {
		if strings.Contains(phaseSection, gone) {
			t.Errorf("第 4 条不该再有只适用于同步的旧说法 %q", gone)
		}
	}
}

// 每一行迁移都直接指向当前写法，且任何一代旧文都不是当前写法（或另一代旧文）的子串：
// 否则同一段文本会被重复替换、越替越长，或者先后顺序决定结果。
func TestSectionMigrationRowsAreSafe(t *testing.T) {
	rows := serverInstructionSectionMigrations
	if len(rows) < 6 {
		t.Fatalf("迁移表应包含 #373 登记的两行与此前的四行，实际 %d 行", len(rows))
	}
	for i, m := range rows {
		if m.legacy == "" || m.current == "" || m.legacy == m.current {
			t.Errorf("第 %d 行：旧文与当前写法必须非空且不同", i)
		}
		if !strings.Contains(DefaultServerInstructions, m.current) {
			t.Errorf("第 %d 行：迁移目标应是默认指引里现行的一节", i)
		}
		if strings.Contains(m.current, m.legacy) {
			t.Errorf("第 %d 行：旧文不能是当前写法的子串（迁移会越替越长）", i)
		}
		if strings.Contains(DefaultServerInstructions, m.legacy) {
			t.Errorf("第 %d 行：默认指引里不该还带着旧文", i)
		}
		for j, n := range rows {
			if i != j && (m.legacy == n.legacy || strings.Contains(n.legacy, m.legacy)) {
				t.Errorf("第 %d 行与第 %d 行的旧文重复或互相包含", i, j)
			}
		}
	}
}

// 线上存着的就是 #373 之前的默认指引（逐字，夹具由 94302f56 的 DefaultServerInstructions 生成）：
// 升级必须真的命中，只换第 3、4 条，其余各条逐字不变；设置保存与启动迁移两条路径都生效。
func TestPre373DefaultInstructionsMigrateToCurrentDefault(t *testing.T) {
	raw, err := os.ReadFile("testdata/server_instructions_default_pre373.txt")
	if err != nil {
		t.Fatal(err)
	}
	stored := string(raw)
	for _, must := range []string{"同步 1:1 里若提完问题", "=== 等待回执 ===", "4. 阶段流转（Phase Progression）与行为约束：", "9. 交付锚点"} {
		if !strings.Contains(stored, must) {
			t.Fatalf("夹具应是 #373 之前的完整默认指引，缺少 %q", must)
		}
	}
	if strings.Contains(stored, "对话分两种模式") || strings.Contains(stored, "4. 阶段与授权闸门") {
		t.Fatal("夹具不该带新写法")
	}
	if !strings.Contains(stored, communicationSectionPre373) || !strings.Contains(stored, phaseSectionPre373) {
		t.Fatal("夹具里的第 3、4 条应与登记的 …Pre373 常量逐字一致（线上存着的就是这两节）")
	}

	got, changed := migrateServerInstructions(stored)
	if !changed || got != DefaultServerInstructions {
		t.Fatal("#373 之前的默认指引应一步升级成当前默认")
	}
	// #386 之后迁移表里还有第 6 条一行：这份存量文本里的第 6 条也是旧写法，会一并换掉（换回去才应与夹具逐字相同）
	if back := strings.Replace(strings.Replace(strings.Replace(got, communicationSection, communicationSectionPre373, 1), phaseSection, phaseSectionPre373, 1), scenarioSection, scenarioSectionPre386, 1); back != stored {
		t.Error("升级只应换第 3、4、6 条，其余各条必须与存量文本逐字相同")
	}
	if again, changed := migrateServerInstructions(got); changed || again != got {
		t.Error("迁移应是幂等的")
	}

	ctx := context.Background()
	st := setupTestStore(t)
	if err := st.SaveSettings(ctx, map[string]any{"serverInstructions": stored}); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.GetGlobalAppSettings(ctx); s.ServerInstructions != DefaultServerInstructions {
		t.Error("保存设置时应把 #373 之前的默认升级成当前默认")
	}

	st2 := setupTestStore(t)
	putRawSettings(t, st2, map[string]any{"hostName": "keep-me", "serverInstructions": stored})
	if !st2.migratePhaseSettings(ctx) {
		t.Fatal("启动迁移应命中 #373 之前的默认指引")
	}
	s2, err := st2.GetGlobalAppSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s2.ServerInstructions != DefaultServerInstructions || s2.HostName != "keep-me" {
		t.Error("启动迁移应只换第 3、4 条，无关的设置项保持不变")
	}
	if st2.migratePhaseSettings(ctx) {
		t.Error("启动迁移应当幂等")
	}
}

// 各节互不牵连：用户只改过其中一节时，另一节照样升级，改过的那节原样保留。
func TestPre373SectionsMigrateIndependently(t *testing.T) {
	raw, err := os.ReadFile("testdata/server_instructions_default_pre373.txt")
	if err != nil {
		t.Fatal(err)
	}
	stored := string(raw)

	// 用户改过第 4 条（把「只读」改成自己的话）：第 3 条升级，第 4 条保持
	editedPhase := strings.Replace(phaseSectionPre373, "⚠️ 只读，严禁创建、修改或删除任何源代码文件", "⚠️ 讨论阶段我允许改文档", 1)
	if editedPhase == phaseSectionPre373 {
		t.Fatal("测试前提：第 4 条里应有可改的句子")
	}
	withEditedPhase := strings.Replace(stored, phaseSectionPre373, editedPhase, 1)
	got, changed := migrateServerInstructions(withEditedPhase)
	if !changed {
		t.Fatal("第 3 条没改过，应当升级")
	}
	if !strings.Contains(got, communicationSection) || strings.Contains(got, communicationSectionPre373) {
		t.Error("第 3 条应升级成新写法")
	}
	if !strings.Contains(got, editedPhase) || strings.Contains(got, phaseSection) {
		t.Error("用户改过的第 4 条应原样保留")
	}

	// 用户改过第 3 条：第 4 条升级，第 3 条保持
	editedComm := strings.Replace(communicationSectionPre373, "统一走 interactive_feedback", "统一走 interactive_feedback（我改过）", 1)
	if editedComm == communicationSectionPre373 {
		t.Fatal("测试前提：第 3 条里应有可改的句子")
	}
	withEditedComm := strings.Replace(stored, communicationSectionPre373, editedComm, 1)
	got, changed = migrateServerInstructions(withEditedComm)
	if !changed {
		t.Fatal("第 4 条没改过，应当升级")
	}
	if !strings.Contains(got, phaseSection) || strings.Contains(got, phaseSectionPre373) {
		t.Error("第 4 条应升级成新写法")
	}
	if !strings.Contains(got, editedComm) || strings.Contains(got, communicationSection) {
		t.Error("用户改过的第 3 条应原样保留")
	}

	// 两节都改过：这两节整段不动（#386 登记的第 6 条没改过，照常升级，除此之外不该有任何改动）
	both := strings.Replace(withEditedPhase, communicationSectionPre373, editedComm, 1)
	if kept, _ := migrateServerInstructions(both); kept != strings.Replace(both, scenarioSectionPre386, scenarioSection, 1) {
		t.Error("两节都被用户改过时，只有没改过的第 6 条可以变")
	}
}
