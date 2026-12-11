package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #356 跟进（Q283）：线上存着的 MCP 服务指引是 2026-09 最早落库的一版，缺默认文本里的第 8、9 条。
// 规则：存着的文本恰好是「当前默认去掉第 8、9 条」时补齐（只在启动时、只做一次）；改过的原样保留。

// instructionsWithoutTail 返回「当前默认去掉第 8、9 条」，并顺带确认迁移的锚点还在、第 8、9 条确实是默认文本的最后两条。
func instructionsWithoutTail(t *testing.T) string {
	t.Helper()
	idx := strings.Index(DefaultServerInstructions, instructionsTailMarker)
	if idx <= 0 {
		t.Fatal("默认指引里找不到第 8 条的标题行：补齐迁移的锚点失效了（改了标题要同步 instructionsTailMarker）")
	}
	if !strings.Contains(DefaultServerInstructions[idx:], "9. 交付锚点") || strings.Contains(DefaultServerInstructions[:idx], "9. 交付锚点") {
		t.Fatal("第 8、9 条应当是默认指引的最后两条；结构变了要重新审视这条迁移")
	}
	return strings.TrimRight(DefaultServerInstructions[:idx], " \t\r\n")
}

func TestAppendInstructionsTailOnlyForUntouchedTextWithoutSections89(t *testing.T) {
	base := instructionsWithoutTail(t)
	idx := strings.Index(DefaultServerInstructions, instructionsTailMarker)
	only8 := base + "\n\n" + strings.TrimRight(DefaultServerInstructions[idx:strings.Index(DefaultServerInstructions, "9. 交付锚点")], " \t\r\n")

	for name, stored := range map[string]string{
		"线上存着的样子（结尾没有换行）": base,
		"结尾多一个换行":         base + "\n",
		"结尾多空行与空格":        base + " \n\n",
	} {
		got, changed := appendInstructionsTail(stored)
		if !changed || got != DefaultServerInstructions {
			t.Errorf("%s：应换成当前默认", name)
		}
		if again, ch := appendInstructionsTail(got); ch || again != got {
			t.Errorf("%s：补齐之后应幂等", name)
		}
	}

	for name, stored := range map[string]string{
		"改过第 1 条":     strings.Replace(base, "简体中文自然表达规范", "简体中文自然表达规范（我改过）", 1),
		"末尾加了自己的规则":   base + "\n\n10. 我自己加的一条：……",
		"中间删了一句":      strings.Replace(base, "杜绝电报式省略与生硬符号串堆砌。", "", 1),
		"只补了第 8 条":    only8,
		"已经是当前默认":     DefaultServerInstructions,
		"空（读取时用内置默认）": "",
	} {
		if stored == base {
			t.Fatalf("%s：测试夹具没有生效", name)
		}
		if got, changed := appendInstructionsTail(stored); changed || got != stored {
			t.Errorf("%s：不该改动", name)
		}
	}
}

// 线上最早那版：旧写法的第 3 条 + 没有第 8、9 条。启动迁移要一次到位（先整节迁移，再补第 8、9 条），不依赖两条迁移的先后顺序。
func TestMigrateInstructionsTailComposesWithSectionMigrations(t *testing.T) {
	ctx := context.Background()
	base := instructionsWithoutTail(t)
	stored := strings.Replace(base, communicationSection, communicationSectionLegacyV0, 1)
	if stored == base {
		t.Fatal("测试夹具没有生效：默认指引里找不到新的第 3 条")
	}
	st := setupTestStore(t)
	// 新建库的启动迁移已经写过记号；模拟「升级前就存在的老库」，先把记号删掉。
	if err := st.db.Where("key = ?", instructionsTailMigrationKey).Delete(&model.SystemSetting{}).Error; err != nil {
		t.Fatal(err)
	}
	putRawSettings(t, st, map[string]any{"hostName": "keep-me", "serverInstructions": stored})
	if !st.migrateInstructionsTail(ctx) {
		t.Fatal("应命中")
	}
	s, err := st.GetGlobalAppSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.ServerInstructions != DefaultServerInstructions || s.HostName != "keep-me" {
		t.Error("应一次到位成当前默认，无关的设置项保持不变")
	}
}

// 只在启动时、只做一次：保存设置的路径不补（用户有意删掉这两条再保存，不能被悄悄改回来）；记号写下之后不再运行。
func TestMigrateInstructionsTailRunsOnceAtStartupOnly(t *testing.T) {
	ctx := context.Background()
	base := instructionsWithoutTail(t)
	st := setupTestStore(t)
	// 新建库的启动迁移已经写过记号；这里模拟「升级前就存在的老库」，先把记号删掉。
	if err := st.db.Where("key = ?", instructionsTailMigrationKey).Delete(&model.SystemSetting{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(ctx, map[string]any{"hostName": "keep-me", "serverInstructions": base}); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.GetGlobalAppSettings(ctx); s.ServerInstructions != base {
		t.Fatal("保存设置的路径不该补第 8、9 条")
	}

	if !st.migrateInstructionsTail(ctx) {
		t.Fatal("启动迁移应命中")
	}
	if s, _ := st.GetGlobalAppSettings(ctx); s.ServerInstructions != DefaultServerInstructions || s.HostName != "keep-me" {
		t.Fatal("启动迁移应只补第 8、9 条，无关的设置项保持不变")
	}
	var mark model.SystemSetting
	if err := st.db.Where("key = ?", instructionsTailMigrationKey).First(&mark).Error; err != nil {
		t.Fatalf("迁移之后应留下一次性记号: %v", err)
	}

	// 之后用户有意删掉这两条再保存，重启（再跑一次启动迁移）也不改回去。
	if err := st.SaveSettings(ctx, map[string]any{"hostName": "keep-me", "serverInstructions": base}); err != nil {
		t.Fatal(err)
	}
	if st.migrateInstructionsTail(ctx) {
		t.Fatal("一次性迁移不该再运行")
	}
	if s, _ := st.GetGlobalAppSettings(ctx); s.ServerInstructions != base {
		t.Error("有意删掉第 8、9 条之后，不该被改回来")
	}
}

// 改过的文本与从没保存过设置的库：都不改，但同样记下「做过了」（一次性：之后用户把文本改成什么都不再被动）。
func TestMigrateInstructionsTailLeavesCustomizedTextAndStillMarksDone(t *testing.T) {
	ctx := context.Background()
	base := instructionsWithoutTail(t)
	custom := base + "\n\n10. 我自己加的一条：……"

	st := setupTestStore(t)
	if err := st.db.Where("key = ?", instructionsTailMigrationKey).Delete(&model.SystemSetting{}).Error; err != nil {
		t.Fatal(err)
	}
	putRawSettings(t, st, map[string]any{"serverInstructions": custom})
	if st.migrateInstructionsTail(ctx) {
		t.Fatal("改过的文本不该被动")
	}
	if s, _ := st.GetGlobalAppSettings(ctx); s.ServerInstructions != custom {
		t.Error("改过的文本应原样保留")
	}
	var mark model.SystemSetting
	if err := st.db.Where("key = ?", instructionsTailMigrationKey).First(&mark).Error; err != nil {
		t.Fatalf("没命中也应记下「做过了」: %v", err)
	}

	empty := setupTestStore(t) // 从没保存过设置：读取时用的就是内置默认
	if err := empty.db.Where("key = ?", instructionsTailMigrationKey).Delete(&model.SystemSetting{}).Error; err != nil {
		t.Fatal(err)
	}
	if empty.migrateInstructionsTail(ctx) {
		t.Fatal("没有保存过设置，没有可补的")
	}
	if err := empty.db.Where("key = ?", instructionsTailMigrationKey).First(&mark).Error; err != nil {
		t.Fatalf("没有保存过设置也应记下「做过了」: %v", err)
	}
}

// 接线：库启动时（New）就会跑这条迁移——老库重新打开之后，存着的指引已经补齐。
func TestStoreStartupAppendsInstructionsTail(t *testing.T) {
	ctx := context.Background()
	base := instructionsWithoutTail(t)
	path := filepath.Join(t.TempDir(), "relaymesh.db")

	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	// 新库第一次启动已经写过记号；模拟「升级前就存在的老库」：删记号、放进旧版形态的设置。
	if err := st.db.Where("key = ?", instructionsTailMigrationKey).Delete(&model.SystemSetting{}).Error; err != nil {
		t.Fatal(err)
	}
	putRawSettings(t, st, map[string]any{"hostName": "keep-me", "serverInstructions": base})
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	s, err := st2.GetGlobalAppSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.ServerInstructions != DefaultServerInstructions || s.HostName != "keep-me" {
		t.Error("库启动时应已补齐第 8、9 条，其余设置项不变")
	}
}
