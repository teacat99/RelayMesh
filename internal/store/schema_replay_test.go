package store

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"gorm.io/gorm"
)

// 测试专用的建库提速（#429 P1-4，接缝见 schema_apply.go）：
// 本包每个用例都 New(":memory:")。第一次照常走完整迁移（AutoMigrate + 读索引）并记下 sqlite_master 里的建库语句，
// 之后的内存库按记下的语句直接重放，省掉每个库都让 GORM 把 70 多个模型再解析、再逐表建一遍的开销。
// 重放出来的结构与完整迁移一致由 TestSchemaReplayMatchesFullMigration 守着；文件库与升级路径不走这里，仍是完整迁移。

var schemaReplayState struct {
	mu  sync.Mutex
	ddl []string // 第一次完整迁移后记下的建库语句（按创建顺序）；nil = 还没记
}

func init() { schemaReplay = replaySchemaOrMigrate }

func replaySchemaOrMigrate(db *gorm.DB, migrate func() error) error {
	schemaReplayState.mu.Lock()
	ddl := schemaReplayState.ddl
	schemaReplayState.mu.Unlock()
	if ddl == nil {
		if err := migrate(); err != nil {
			return err
		}
		captured, err := captureSchemaDDL(db)
		if err != nil {
			return err
		}
		schemaReplayState.mu.Lock()
		if schemaReplayState.ddl == nil {
			schemaReplayState.ddl = captured
		}
		schemaReplayState.mu.Unlock()
		return nil
	}
	for _, q := range ddl {
		if err := db.Exec(q).Error; err != nil {
			return fmt.Errorf("重放库结构失败: %w（语句：%s）", err, q)
		}
	}
	return nil
}

// captureSchemaDDL 按创建顺序读出完整迁移建出来的全部结构语句（表、索引、触发器与视图；SQLite 内部的 sqlite_* 不要）。
func captureSchemaDDL(db *gorm.DB) ([]string, error) {
	var stmts []string
	if err := db.Raw(`SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY rowid`).Scan(&stmts).Error; err != nil {
		return nil, fmt.Errorf("读取建库语句失败: %w", err)
	}
	if len(stmts) == 0 {
		return nil, errors.New("完整迁移之后没有读到任何建库语句")
	}
	return stmts, nil
}

type schemaRow struct {
	Type    string
	Name    string
	TblName string
	SQL     string
}

func dumpSchema(t *testing.T, st *Store) []schemaRow {
	t.Helper()
	var rows []schemaRow
	if err := st.DB().Raw(`SELECT type AS type, name AS name, tbl_name AS tbl_name, COALESCE(sql, '') AS sql FROM sqlite_master WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY type, name`).Scan(&rows).Error; err != nil {
		t.Fatalf("读取库结构失败: %v", err)
	}
	return rows
}

// 重放出来的库必须和完整迁移建出来的库结构逐条一致：这是「建库提速」唯一的风险点（两条路径悄悄分叉，测试就在测一个生产里不存在的库）。
func TestSchemaReplayMatchesFullMigration(t *testing.T) {
	first, err := New(":memory:") // 若这是本进程第一个库，它同时负责记下建库语句
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer first.Close()
	replayed, err := New(":memory:") // 此时一定走重放
	if err != nil {
		t.Fatalf("New（重放）: %v", err)
	}
	defer replayed.Close()

	saved := schemaReplay
	schemaReplay = nil // 关掉接缝：与生产完全同一条完整迁移
	full, err := New(":memory:")
	schemaReplay = saved
	if err != nil {
		t.Fatalf("New（完整迁移）: %v", err)
	}
	defer full.Close()

	a, b := dumpSchema(t, replayed), dumpSchema(t, full)
	if len(a) == 0 {
		t.Fatal("重放出来的库没有任何结构")
	}
	if len(a) != len(b) {
		t.Fatalf("结构条数不一致：重放 %d，完整迁移 %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("第 %d 条结构不一致：\n重放：    %+v\n完整迁移：%+v", i, a[i], b[i])
		}
	}
}
