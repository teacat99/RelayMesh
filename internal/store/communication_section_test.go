package store

import (
	"context"
	"os"
	"strings"
	"testing"
)

// #356：第 3 条「交互与沟通主载体契约」重写——汇报走 interactive_feedback、要用户拍板的决策走确认卡（async_ask）、
// 小需求当场答复、有未完成任务不提前收尾。
//
// 这一节在设置里是用户可编辑的，已经保存过设置的安装永远读存着的那份文本，所以光改默认值到不了它们：
// 迁移表要认出逐字相同的几代旧写法（#356 之前的默认；设置页最早落库的一版；#373 之前的版本）并整节换成新写法，用户改过的原样保留。
func TestCommunicationSectionMigration(t *testing.T) {
	// 默认指引带新写法、不带旧写法；新写法里也不能含着旧写法整段，否则迁移不幂等
	if !strings.Contains(DefaultServerInstructions, communicationSection) {
		t.Fatal("默认指引应包含新的第 3 条")
	}
	// editFrom 是各代旧写法里都有、用来模拟「用户改过这一节」的一句话。
	legacies := []struct{ name, text, editFrom string }{
		{"#356 之前的默认", communicationSectionLegacy, "严禁直接在普通 chat 正文提问或等待确认；"},
		{"最早落库的一版", communicationSectionLegacyV0, "严禁直接在普通 chat 正文提问或等待确认；"},
		{"#373 之前的默认", communicationSectionPre373, "严禁直接在普通 chat 正文提问、汇报、等待确认或终结会话；"},
	}
	for _, l := range legacies {
		if strings.Contains(DefaultServerInstructions, l.text) || strings.Contains(communicationSection, l.text) {
			t.Errorf("默认指引 / 新写法里不该再有旧写法（%s）", l.name)
		}
		if l.text == communicationSection {
			t.Fatalf("测试前提：旧写法（%s）应与新写法不同", l.name)
		}
	}
	if communicationSectionLegacy == communicationSectionLegacyV0 || communicationSectionLegacy == communicationSectionPre373 || communicationSectionLegacyV0 == communicationSectionPre373 {
		t.Fatal("测试前提：各代旧写法应互不相同")
	}

	// 新写法要把三个方向讲到，保留核心入参；同步专属的步骤只留一条按回执头分流的指针（#373）
	for _, must := range []string{
		"async_ask", "确认卡", "更不要自己替用户拍板", "每个选项写清做法与代价", "推荐项", "kind=plan", "不要发完卡就结束会话",
		"答复信息", "不要提前结束会话", "待办、进行中或验证中", "第 10、13 条",
		"核心入参铁律", "workflow_id",
		"对话分两种模式，以回执头为准", "有 mode: async 就按回执里的 async: 契约工作", "没有就是同步 1:1", "严格按回执里的等待指令办", "用户的权威输入", "细则见第 13 条",
	} {
		if !strings.Contains(communicationSection, must) {
			t.Errorf("新的第 3 条缺少 %q", must)
		}
	}
	if strings.Contains(communicationSection, "提问请示、歧义澄清") {
		t.Error("新的第 3 条不该再把提问请示、歧义澄清一律交给 interactive_feedback")
	}
	if i, j := strings.Index(DefaultServerInstructions, "3. RelayMesh 交互与沟通主载体契约"), strings.Index(DefaultServerInstructions, "4. 阶段与授权闸门"); i < 0 || j < i {
		t.Errorf("第 3、4 条应按顺序出现: %d %d", i, j)
	}
	if got, changed := migrateServerInstructions(DefaultServerInstructions); changed || got != DefaultServerInstructions {
		t.Error("新默认指引不应被迁移改动")
	}

	for _, l := range legacies {
		old := strings.Replace(DefaultServerInstructions, communicationSection, l.text, 1)
		if old == DefaultServerInstructions {
			t.Fatalf("测试前提：旧写法（%s）应与新写法不同", l.name)
		}
		got, changed := migrateServerInstructions(old)
		if !changed || got != DefaultServerInstructions {
			t.Errorf("把旧的第 3 条（%s）放回去再迁移，应得到当前的默认指引", l.name)
		}
		if again, changed := migrateServerInstructions(got); changed || again != got {
			t.Errorf("迁移应是幂等的（%s）", l.name)
		}
		// 用户改过第 3 条：原样保留（改的是第一条的收尾，各代旧写法里都有这一类句子）
		custom := strings.Replace(old, l.editFrom, "有事先私聊我。", 1)
		if custom == old {
			t.Fatalf("测试前提：旧写法（%s）里应有可改的句子", l.name)
		}
		if kept, changed := migrateServerInstructions(custom); changed || kept != custom {
			t.Errorf("用户改过的第 3 条不应被迁移改动（%s）", l.name)
		}
	}
}

// 线上存着的指引是设置页最早落库的那一版（第 1~7 条，没有第 8、9 条），再叠加后来几次整节迁移的结果。
// 夹具 testdata/server_instructions_stored_v0.txt 是一台 Hub 存着的那份文本的逐字拷贝（只有通用的行为准则，不含主机 / 项目 / 凭据信息）：
// 迁移必须真的命中它，而且只动第 3、4、6 条（#373 把前两节改成与对话模式无关的写法，#386 把第 6 条改成按模式分流的一句）——
// 其余内容（含它缺少第 8、9 条这件事）原样不动。
// 夹具里的第 4 条是 #373 之前的写法，正好顺带证明 phaseSectionPre373 与线上真实存着的文本逐字一致。
func TestCommunicationSectionMigratesStoredInstructions(t *testing.T) {
	raw, err := os.ReadFile("testdata/server_instructions_stored_v0.txt")
	if err != nil {
		t.Fatal(err)
	}
	stored := string(raw)
	if !strings.Contains(stored, communicationSectionLegacyV0) {
		t.Fatal("夹具应带有最早落库的那一版第 3 条")
	}
	if !strings.Contains(stored, phaseSectionPre373) {
		t.Fatal("夹具应带有 #373 之前的第 4 条（它也是线上真实存着的文本，用来核对 phaseSectionPre373 没有抄错）")
	}
	if strings.Contains(stored, "8. 上下文获取与跨项目边界隔离") {
		t.Fatal("测试前提：夹具是只有第 1~7 条的存量文本")
	}

	got, changed := migrateServerInstructions(stored)
	if !changed {
		t.Fatal("存量指引应当被迁移")
	}
	if !strings.Contains(got, communicationSection) || strings.Contains(got, "（summary 字段）") {
		t.Error("存量指引的第 3 条应换成新写法")
	}
	if !strings.Contains(got, phaseSection) || strings.Contains(got, phaseSectionPre373) {
		t.Error("存量指引的第 4 条应换成新写法")
	}
	// #386 之后迁移表里还有第 6 条一行：夹具里的第 6 条也是旧写法，会一并换掉（换回去才应与夹具逐字相同）
	if back := strings.Replace(strings.Replace(strings.Replace(got, communicationSection, communicationSectionLegacyV0, 1), phaseSection, phaseSectionPre373, 1), scenarioSection, scenarioSectionPre386, 1); back != stored {
		t.Error("迁移只应替换第 3、4、6 条，其余内容必须与存量文本逐字相同")
	}
	if again, changed := migrateServerInstructions(got); changed || again != got {
		t.Error("迁移应是幂等的")
	}

	// 两条路径都生效：保存设置时、启动迁移时
	ctx := context.Background()
	st := setupTestStore(t)
	if err := st.SaveSettings(ctx, map[string]any{"serverInstructions": stored}); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.GetGlobalAppSettings(ctx); s.ServerInstructions != got {
		t.Error("保存设置时应换掉存量的第 3 条")
	}

	st2 := setupTestStore(t)
	putRawSettings(t, st2, map[string]any{"hostName": "keep-me", "serverInstructions": stored})
	if !st2.migratePhaseSettings(ctx) {
		t.Fatal("启动迁移应当命中存量指引")
	}
	s2, err := st2.GetGlobalAppSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s2.ServerInstructions != got || s2.HostName != "keep-me" {
		t.Error("启动迁移应只换第 3 条，无关的设置项保持不变")
	}
	if st2.migratePhaseSettings(ctx) {
		t.Error("启动迁移应当幂等")
	}
}
