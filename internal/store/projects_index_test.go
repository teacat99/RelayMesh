package store

import (
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 项目成员解析（ProjectWorkflowIDs）要读每个工作流最近一条带目录会话的 updated_at。updated_at 排在 summary 等大文本列之后，
// 没有覆盖索引时每次都要逐行翻溢出页（2 万会话约 230 ms）；idx_fs_wf_proj 把它降到个位数毫秒，全文检索的项目范围也依赖它。
// 这个测试守住两件事：索引确实存在，而且这条查询的计划真的用它（而不是悄悄退回全表扫描）。
func TestProjectWorkflowIDsQueryUsesCoveringIndex(t *testing.T) {
	st := setupTestStore(t)

	var n int
	if err := st.db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_fs_wf_proj'").Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("应有覆盖索引 idx_fs_wf_proj: n=%d err=%v", n, err)
	}

	var plan []struct{ Detail string }
	err := st.db.Raw("EXPLAIN QUERY PLAN " + latestSessionDirSQL).Scan(&plan).Error
	if err != nil {
		t.Fatal(err)
	}
	var covering int
	for _, p := range plan {
		if strings.Contains(p.Detail, "COVERING INDEX idx_fs_wf_proj") {
			covering++
		}
	}
	if covering < 2 {
		t.Fatalf("分组与回查两处都应走覆盖索引 idx_fs_wf_proj，计划: %+v", plan)
	}
}

// 已在线上跑着的老库没有这个索引：升级后第一次启动的自动迁移要把它补上，而且重复迁移不报错。
func TestFeedbackSessionCoveringIndexIsBackfilledOnUpgrade(t *testing.T) {
	st := setupTestStore(t)
	if err := st.db.Exec("DROP INDEX idx_fs_wf_proj").Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := st.db.AutoMigrate(&model.FeedbackSession{}); err != nil {
			t.Fatalf("第 %d 次迁移: %v", i+1, err)
		}
	}
	var n int
	if err := st.db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_fs_wf_proj'").Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("升级迁移后应补建 idx_fs_wf_proj: n=%d err=%v", n, err)
	}
}
