package store

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"gorm.io/gorm"
)

// 补齐线上 MCP 服务指引的第 8、9 条（#356 跟进，确认项 Q283）。
//
// 设置页保存时会把「当时的默认文本」整段冻结在设置里，之后默认值再增删，已保存过设置的安装永远读不到。
// 2026-09 最早落库的那一版只有第 1~7 条；当前默认还有第 8 条（上下文获取与跨项目边界隔离，D-165）与第 9 条（交付锚点）。
// 整节替换的迁移表（serverInstructionSectionMigrations）认的是「旧写法的整节」，不适合「整节不存在」的情形，所以单独成一条规则：
// 存着的文本恰好是「当前默认去掉第 8、9 条」（逐字相同＝从没改过，只容忍结尾空白的差异）时，换成当前默认；改过的原样保留。

// instructionsTailMarker 是默认服务指引里第 8 条的标题行开头；第 8、9 条是默认文本的最后两条。
const instructionsTailMarker = "8. 上下文获取与跨项目边界隔离（D-165）："

// instructionsTailMigrationKey 是这条迁移的一次性记号：系统设置表里单独的一行，不放进全局设置的 JSON——
// 设置页保存会整份覆盖那份 JSON，记号会丢。记下之后不再运行（不管当时有没有命中）：用户之后有意删掉这两条，不会在下次启动时被改回来。
const instructionsTailMigrationKey = "migration.instructions_tail_89"

// appendInstructionsTail 把「只有第 1~7 条、其余与当前默认逐字相同」的存量指引换成当前默认。其他文本原样返回。
func appendInstructionsTail(text string) (string, bool) {
	idx := strings.Index(DefaultServerInstructions, instructionsTailMarker)
	if idx <= 0 {
		return text, false // 默认文本的结构变了：宁可不动
	}
	const trim = " \t\r\n"
	if strings.TrimRight(text, trim) != strings.TrimRight(DefaultServerInstructions[:idx], trim) {
		return text, false
	}
	return DefaultServerInstructions, true
}

// migrateInstructionsTail 在启动时（只此一次）补齐存量服务指引的第 8、9 条，返回是否改动了设置。
// 失败只记日志、不阻止启动；保存设置失败时不写记号，下次启动再试。
//
// 只在启动时做、不放进「保存设置」的路径：用户在设置页有意把这两条删掉再保存，保存时不能被悄悄改回来。
// 回滚方式：设置页「恢复默认」或手改；deploy-direct 的数据库备份会连同这一行一起恢复。
func (s *Store) migrateInstructionsTail(ctx context.Context) bool {
	var mark model.SystemSetting
	switch err := s.db.WithContext(ctx).Where("key = ?", instructionsTailMigrationKey).First(&mark).Error; {
	case err == nil:
		return false // 做过了
	case !errors.Is(err, gorm.ErrRecordNotFound):
		log.Printf("[instructions-tail] 读取迁移记号失败: %v", err)
		return false
	}

	changed := false
	var record model.SystemSetting
	if err := s.db.WithContext(ctx).Where("key = ?", GlobalSettingsKey).First(&record).Error; err == nil {
		var current map[string]any
		if json.Unmarshal([]byte(record.Value), &current) == nil {
			if text, ok := current["serverInstructions"].(string); ok {
				// 先走整节迁移（旧写法的第 3 条等先换成新写法），再判断是不是「只缺第 8、9 条」：不依赖两条迁移的先后顺序。
				text, _ = migrateServerInstructions(text)
				if migrated, ch := appendInstructionsTail(text); ch {
					out := maps.Clone(current)
					out["serverInstructions"] = migrated
					if err := s.SaveSettings(ctx, out); err != nil {
						log.Printf("[instructions-tail] 保存设置失败（下次启动重试）: %v", err)
						return false
					}
					changed = true
				}
			}
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.Printf("[instructions-tail] 读取全局设置失败（下次启动重试）: %v", err)
		return false
	}

	done := model.SystemSetting{Key: instructionsTailMigrationKey, Value: "done", UpdatedAt: time.Now()}
	if err := s.WithTx(ctx, func(tx *gorm.DB) error { return tx.Save(&done).Error }); err != nil {
		log.Printf("[instructions-tail] 写迁移记号失败（下次启动再看一遍，已补齐的文本不会再变）: %v", err)
	}
	if changed {
		log.Printf("[instructions-tail] 已把存量服务指引补齐为当前默认（追加第 8、9 条：跨项目边界隔离、交付锚点）")
	}
	return changed
}
