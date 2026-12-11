package store

import "gorm.io/gorm"

// schemaReplay 是测试专用的建库提速接缝：生产里恒为 nil，只有 store 包自己的测试在 init 里设置（见 schema_replay_test.go）。
//
// 背景：store 包的测试每个用例都 New(":memory:")，而「让 GORM 解析 70 多个模型、再逐表建库」占了整个包测试一半以上的 CPU，竞态下更多。
// 非 nil 时，:memory: 库的建结构交给它：第一次照常走完整迁移并记下建出来的语句，之后的库按记下的语句直接重放。
// 文件库路径（含升级、迁移类用例）与 rmfiledb 模式下的「内存库换文件库」不经过它，生产路径也一行没变。
var schemaReplay func(db *gorm.DB, migrate func() error) error

// applySchema 建好库结构。migrate 是完整的 AutoMigrate + 读索引；生产里恒直接执行它。
func applySchema(db *gorm.DB, dbPath string, migrate func() error) error {
	if schemaReplay != nil && dbPath == ":memory:" {
		return schemaReplay(db, migrate)
	}
	return migrate()
}
