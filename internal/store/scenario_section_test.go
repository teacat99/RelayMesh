package store

import (
	"os"
	"strings"
	"testing"
)

// #386：服务指引里第 6 条（场景模式与内置规范）按对话模式分流。
//
// 要守住的三件事：
//  1. 默认指引里第 6 条先说适用范围——场景模式只用于同步 1:1 与外部编排，异步（回执头 mode: async）以回执里的
//     async: / auth: / resident: 为准；三种场景模式的名字不会脱离这句话单独出现，旧写法（异步里也宣传三种模式）不再出现；
//     仍然指向内置规范拿完整准则；
//  2. 存量设置按「逐字相同才替换」整节升级——线上存着的就是 #386 之前的默认（夹具 server_instructions_default_pre386.txt
//     由 #381 完成时的 DefaultServerInstructions 原样导出），必须真的命中；只换第 6 条，其余各条逐字不变；
//  3. 用户改过的那一节原样保留，各节互不牵连；迁移幂等。

func fixtureText386(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestScenarioSectionDispatchesByConversationMode(t *testing.T) {
	if n := strings.Count(DefaultServerInstructions, scenarioSection); n != 1 {
		t.Fatalf("默认指引里应恰有一处第 6 条，实际 %d 处", n)
	}
	i5 := strings.Index(DefaultServerInstructions, irreversibleSection)
	i6 := strings.Index(DefaultServerInstructions, scenarioSection)
	i7 := strings.Index(DefaultServerInstructions, "7. 会话状态与文档自适应策略")
	if i5 < 0 || i6 < 0 || i7 < 0 || !(i5 < i6 && i6 < i7) {
		t.Fatalf("第 6 条应夹在第 5 条与第 7 条之间（位置 %d / %d / %d）", i5, i6, i7)
	}

	for _, must := range []string{
		"6. 场景模式与内置规范（agent-modes）：",
		"只用于同步 1:1 与外部编排",
		"异步对话（回执头 mode: async）没有对应的模式",
		"async: 契约", "auth: 授权", "resident: 常驻规则",
		`manage_skills(action: "get", name: "agent-modes")`, "Phase 0-7 开发工作流",
	} {
		if !strings.Contains(scenarioSection, must) {
			t.Errorf("第 6 条缺少 %q", must)
		}
	}

	// 三种场景模式的名字只出现在那句限定了适用范围的话里，不会脱离它单独宣传
	for _, line := range strings.Split(scenarioSection, "\n") {
		for _, mode := range []string{"online", "away", "autopilot"} {
			if strings.Contains(line, mode) && !strings.Contains(line, "只用于同步 1:1 与外部编排") {
				t.Errorf("场景模式 %q 不该脱离适用范围单独出现：%q", mode, line)
			}
		}
	}

	// 旧写法（不分模式、异步里也宣传三种模式）不再出现
	for _, gone := range []string{"系统内置 agent-modes 场景模式规范", "获取完整行为准则"} {
		if strings.Contains(scenarioSection, gone) || strings.Contains(DefaultServerInstructions, gone) {
			t.Errorf("默认指引里不该再有旧写法 %q", gone)
		}
	}
}

// 线上存着的就是 #386 之前的默认指引：升级必须真的命中，只换第 6 条，其余各条逐字不变；设置保存与启动迁移两条路径都生效。
func TestPre386DefaultInstructionsMigrateToCurrentDefault(t *testing.T) {
	stored := fixtureText386(t, "server_instructions_default_pre386.txt")
	if !strings.Contains(stored, scenarioSectionPre386) || strings.Contains(stored, scenarioSection) {
		t.Fatal("夹具应带 #386 之前的第 6 条（与登记的 scenarioSectionPre386 逐字一致），且不带新写法")
	}
	// 夹具 = 当前默认把第 6 条换回旧文：证明这一版只有第 6 条变了，没有连带改别的条
	if want := strings.Replace(DefaultServerInstructions, scenarioSection, scenarioSectionPre386, 1); want != stored {
		t.Fatal("夹具与当前默认指引除第 6 条之外应逐字相同")
	}

	got, changed := migrateServerInstructions(stored)
	if !changed || got != DefaultServerInstructions {
		t.Fatal("#386 之前的默认指引应一步升级成当前默认")
	}
	if again, changed := migrateServerInstructions(got); changed || again != got {
		t.Error("迁移应是幂等的")
	}

	ctx := t.Context()
	st := newConfirmStore(t)
	if err := st.SaveSettings(ctx, map[string]any{"serverInstructions": stored}); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.GetGlobalAppSettings(ctx); s.ServerInstructions != DefaultServerInstructions {
		t.Error("保存设置时应把 #386 之前的默认升级成当前默认")
	}

	st2 := newConfirmStore(t)
	putRawSettings(t, st2, map[string]any{"hostName": "keep-me", "serverInstructions": stored})
	if !st2.migratePhaseSettings(ctx) {
		t.Fatal("启动迁移应命中 #386 之前的默认指引")
	}
	s2, err := st2.GetGlobalAppSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s2.ServerInstructions != DefaultServerInstructions || s2.HostName != "keep-me" {
		t.Error("启动迁移应只换第 6 条，无关的设置项保持不变")
	}
	if st2.migratePhaseSettings(ctx) {
		t.Error("启动迁移应当幂等")
	}
}

// 第 6 条的旧写法从设置页最早落库起就没变过：更早的存量文本（#373 之前的完整默认、最早落库的那一版）里的第 6 条同样要被换掉。
func TestScenarioSectionMigratesEveryOlderStoredGeneration(t *testing.T) {
	for _, name := range []string{"server_instructions_default_pre373.txt", "server_instructions_stored_v0.txt"} {
		stored := fixtureText386(t, name)
		if !strings.Contains(stored, scenarioSectionPre386) {
			t.Fatalf("%s 里应带 #386 之前的第 6 条（线上真实存着的文本）", name)
		}
		got, changed := migrateServerInstructions(stored)
		if !changed || !strings.Contains(got, scenarioSection) || strings.Contains(got, scenarioSectionPre386) {
			t.Errorf("%s：第 6 条应换成新写法", name)
		}
	}
}

// 各节互不牵连：用户只改过第 6 条时，别的节照样升级，第 6 条原样保留；反过来，只改过别的节时第 6 条照样升级。
func TestScenarioSectionMigratesIndependentlyOfTheOtherSections(t *testing.T) {
	stored := fixtureText386(t, "server_instructions_default_pre373.txt")

	editedScenario := strings.Replace(scenarioSectionPre386, "获取完整行为准则。", "获取完整行为准则，我改过。", 1)
	if editedScenario == scenarioSectionPre386 {
		t.Fatal("测试前提：第 6 条里应有可改的句子")
	}
	withEditedScenario := strings.Replace(stored, scenarioSectionPre386, editedScenario, 1)
	got, changed := migrateServerInstructions(withEditedScenario)
	if !changed {
		t.Fatal("第 3、4 条没改过，应当升级")
	}
	if !strings.Contains(got, communicationSection) || !strings.Contains(got, phaseSection) {
		t.Error("没改过的第 3、4 条应升级成新写法")
	}
	if !strings.Contains(got, editedScenario) || strings.Contains(got, scenarioSection) {
		t.Error("用户改过的第 6 条应原样保留")
	}

	editedPhase := strings.Replace(phaseSectionPre373, "⚠️ 只读，严禁创建、修改或删除任何源代码文件", "⚠️ 讨论阶段我允许改文档", 1)
	if editedPhase == phaseSectionPre373 {
		t.Fatal("测试前提：第 4 条里应有可改的句子")
	}
	withEditedPhase := strings.Replace(stored, phaseSectionPre373, editedPhase, 1)
	got, changed = migrateServerInstructions(withEditedPhase)
	if !changed {
		t.Fatal("第 6 条没改过，应当升级")
	}
	if !strings.Contains(got, scenarioSection) || strings.Contains(got, scenarioSectionPre386) {
		t.Error("没改过的第 6 条应升级成新写法")
	}
	if !strings.Contains(got, editedPhase) || strings.Contains(got, phaseSection) {
		t.Error("用户改过的第 4 条应原样保留")
	}
}
