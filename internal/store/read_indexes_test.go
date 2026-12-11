package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 读放大治理索引（read_indexes.go，#346 阶段 2）的守卫。
//
// 这些索引是「几十毫秒的整工作流扫描 → 几十微秒的索引查找」的全部来源：谁删了它们、改了查询的写法让规划器不再选它们，
// 页面打开的读库量会悄悄涨回去（实测 410～552 MB → 约 36 MB），而功能测试一条都不会红。所以这里钉三件事：
//  1. 清单里每个索引新建的库里都有，且定义与代码一致；
//  2. 启动时的补建是幂等的，定义漂移会重建；
//  3. 真实的查询函数发出的语句，必须走清单里对应的索引、不整表扫描。

func indexDDLInDB(t *testing.T, st *Store, name string) string {
	t.Helper()
	var ddl string
	if err := st.db.Raw("SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'index' AND name = ?", name).Scan(&ddl).Error; err != nil {
		t.Fatalf("读取索引 %s 失败: %v", name, err)
	}
	return ddl
}

func TestReadIndexesExistAndMatchCode(t *testing.T) {
	st := setupTestStore(t)
	seen := map[string]bool{}
	for _, ix := range readIndexes {
		if seen[ix.Name] {
			t.Errorf("索引名重复: %s", ix.Name)
		}
		seen[ix.Name] = true
		have := indexDDLInDB(t, st, ix.Name)
		if have == "" {
			t.Errorf("缺少索引 %s（表 %s）", ix.Name, ix.Table)
			continue
		}
		if normalizeIndexDDL(have) != normalizeIndexDDL(ix.DDL) {
			t.Errorf("索引 %s 的定义与代码不一致\n库里: %s\n代码: %s", ix.Name, have, ix.DDL)
		}
		var tbl string
		if err := st.db.Raw("SELECT tbl_name FROM sqlite_master WHERE type = 'index' AND name = ?", ix.Name).Scan(&tbl).Error; err != nil || tbl != ix.Table {
			t.Errorf("索引 %s 应建在表 %s 上，实际 %q（%v）", ix.Name, ix.Table, tbl, err)
		}
	}
}

func TestEnsureReadIndexesIsIdempotent(t *testing.T) {
	st := setupTestStore(t)
	created, failed := ensureReadIndexes(st.db)
	if created != 0 || failed != 0 {
		t.Fatalf("已建齐的库再补建一遍应什么都不做：created=%d failed=%d", created, failed)
	}
}

// 缺了就补；代码改了定义但库里是旧定义时，重建成新定义（不改名时的最后一道保险）。
func TestEnsureReadIndexesRecreatesMissingAndDrifted(t *testing.T) {
	st := setupTestStore(t)
	const missing, drifted = "idx_qf_revoked", "idx_qf_origin"
	if err := st.db.Exec("DROP INDEX " + missing).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Exec("DROP INDEX " + drifted).Error; err != nil {
		t.Fatal(err)
	}
	// 同名但只有一列：模拟「代码改了定义、库里还是旧的」。
	if err := st.db.Exec("CREATE INDEX " + drifted + " ON queued_feedbacks(workflow_id)").Error; err != nil {
		t.Fatal(err)
	}
	created, failed := ensureReadIndexes(st.db)
	if created != 2 || failed != 0 {
		t.Fatalf("应补建 1 个、重建 1 个：created=%d failed=%d", created, failed)
	}
	for _, name := range []string{missing, drifted} {
		var want string
		for _, ix := range readIndexes {
			if ix.Name == name {
				want = ix.DDL
			}
		}
		if got := indexDDLInDB(t, st, name); normalizeIndexDDL(got) != normalizeIndexDDL(want) {
			t.Errorf("索引 %s 没有恢复成代码里的定义\n库里: %s\n代码: %s", name, got, want)
		}
	}
}

func TestNormalizeIndexDDL(t *testing.T) {
	a := "CREATE INDEX IF NOT EXISTS idx_x ON t(a,\n  b)  WHERE c = 1"
	b := "create index idx_x on t(a, b) where c = 1"
	// 注意：只抹平大小写、空白与 IF NOT EXISTS；逗号后的空格差异（a,\n b → a, b）会被压成同一个空格。
	if normalizeIndexDDL(a) != normalizeIndexDDL(b) {
		t.Fatalf("应视为同一定义:\n%q\n%q", normalizeIndexDDL(a), normalizeIndexDDL(b))
	}
	if normalizeIndexDDL(a) == normalizeIndexDDL("CREATE INDEX idx_x ON t(a, b) WHERE c = 2") {
		t.Fatal("WHERE 不同必须判为不同定义")
	}
}

func TestSQLiteCacheKBEnv(t *testing.T) {
	cases := []struct {
		env  string
		want int
	}{
		{"", defaultSQLiteCacheKB},
		{"4096", 4096},
		{"0", 0},
		{"-5", 0},
		{"abc", 0},
		{"99999999", 512 * 1024},
	}
	for _, c := range cases {
		t.Setenv(SQLiteCacheEnv, c.env)
		if got := sqliteCacheKB(); got != c.want {
			t.Errorf("%s=%q → %d，期望 %d", SQLiteCacheEnv, c.env, got, c.want)
		}
	}
}

// 文件库的连接串带 _pragma=cache_size(...)：驱动只认 _pragma，写错了不会报错，只会悄悄不生效，所以直接问库。
func TestSQLiteCachePragmaIsApplied(t *testing.T) {
	t.Setenv(SQLiteCacheEnv, "8192")
	st, err := New(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var got int
	if err := st.db.Raw("PRAGMA cache_size").Scan(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got != -8192 {
		t.Fatalf("cache_size = %d，期望 -8192（负数 = KiB）", got)
	}
}

// ---------------------------------------------------------------------------------------------
// 真实查询函数的计划守卫

// planUses 报告计划里有没有用到指定索引（按词边界，idx_fs_wf_reply 不算 idx_fs_wf_reply2）。
func planUses(plan []string, idx string) bool {
	for _, d := range plan {
		for _, f := range strings.FieldsFunc(d, func(r rune) bool {
			return !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
		}) {
			if f == idx {
				return true
			}
		}
	}
	return false
}

// 聊天流各来源的取数函数发出的语句：必须各走各的索引，不整表扫描。
func TestChatStreamQueriesUseReadIndexes(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(SQLTraceEnv, trace)
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-stream-plan"
	r := StreamRange{Dir: StreamOlder, Limit: 20}

	type probe struct {
		name  string
		table string
		want  string
		run   func() error
	}
	probes := []probe{
		{"汇报 StreamReports", "feedback_sessions", "idx_fs_wf_nonnotice", func() error { _, err := st.StreamReports(ctx, wf, r); return err }},
		{"回复 StreamReplies", "feedback_sessions", "idx_fs_wf_reply", func() error { _, err := st.StreamReplies(ctx, wf, r); return err }},
		{"终态 StreamEndings", "feedback_sessions", "idx_fs_wf_term", func() error { _, err := st.StreamEndings(ctx, wf, r); return err }},
		{"撤回 StreamRetractions", "queued_feedbacks", "idx_qf_revoked", func() error { _, err := st.StreamRetractions(ctx, wf, r); return err }},
		{"秒回并入 StreamMergedInbox", "queued_feedbacks", "idx_qf_origin", func() error {
			_, err := st.StreamMergedInbox(ctx, wf, []string{"sess-a", "sess-b"})
			return err
		}},
	}
	for _, p := range probes {
		sels := tableSelectsDuring(t, trace, p.table, func() {
			if err := p.run(); err != nil {
				t.Fatalf("%s: %v", p.name, err)
			}
		})
		if len(sels) == 0 {
			t.Fatalf("%s：追踪里没抓到针对 %s 的 SELECT", p.name, p.table)
		}
		var used bool
		for _, s := range sels {
			plan := planOf(t, st, s)
			joined := strings.Join(plan, " | ")
			for _, d := range plan {
				if isFullScan(p.table, d) {
					t.Errorf("%s：整表扫描（%q）\nSQL: %s\n计划: %s", p.name, d, s, joined)
				}
			}
			if planUses(plan, p.want) {
				used = true
			}
		}
		if !used {
			t.Errorf("%s：没有用到索引 %s；语句：%v", p.name, p.want, sels)
		}
	}
}

// isFullScan 判断一行计划是不是对 table 的整表扫描：「SCAN 表」后面没有 USING（带 USING 的是顺着索引扫，与整表是两回事）。
func isFullScan(table, detail string) bool {
	d := strings.TrimSpace(detail)
	if !strings.HasPrefix(d, "SCAN "+table) {
		return false
	}
	return !strings.Contains(d, " USING ")
}

// tableSelectsDuring 返回 fn 执行期间发出的、涉及指定表的 SELECT（来自 SQL 追踪文件）。
func tableSelectsDuring(t *testing.T, tracePath, table string, fn func()) []string {
	t.Helper()
	before := len(readTraceLines(t, tracePath))
	fn()
	var out []string
	for _, l := range readTraceLines(t, tracePath)[before:] {
		s := strings.TrimSpace(l.SQL)
		if strings.HasPrefix(strings.ToUpper(s), "SELECT") && strings.Contains(s, table) {
			out = append(out, s)
		}
	}
	return out
}

// StreamMergedInbox 去掉 SQL 里的 ORDER BY 之后在内存里排序：结果必须仍按（创建时间，主键）升序，按来源会话分组。
func TestStreamMergedInboxKeepsOrderWithoutSQLOrderBy(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	const wf = "wf-merged-order"
	base := time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local)
	mk := func(origin string, at time.Duration, text string) uint {
		q := model.QueuedFeedback{
			WorkflowID: wf, Status: "consumed", DeliveredVia: "feedback", OriginRef: "s:" + origin,
			Kind: "append", ResponseText: text, CreatedAt: base.Add(at),
		}
		if err := st.db.Create(&q).Error; err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	// 故意乱序写入：主键顺序与时间顺序不一致，同一时刻再放两条看主键兜底。
	mk("sess-a", 3*time.Minute, "a3")
	mk("sess-a", 1*time.Minute, "a1")
	mk("sess-b", 2*time.Minute, "b2")
	mk("sess-a", 2*time.Minute, "a2-first")
	mk("sess-a", 2*time.Minute, "a2-second")
	// 干扰项：别的来源、别的投递方式、别的状态都不该出现。
	mk("sess-z", 1*time.Minute, "other-origin")
	if err := st.db.Create(&model.QueuedFeedback{WorkflowID: wf, Status: "consumed", DeliveredVia: "hook", OriginRef: "s:sess-a", Kind: "append", ResponseText: "via-hook", CreatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}

	got, err := st.StreamMergedInbox(ctx, wf, []string{"sess-a", "sess-b"})
	if err != nil {
		t.Fatal(err)
	}
	texts := func(rows []model.QueuedFeedback) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ResponseText
		}
		return out
	}
	if want := []string{"a1", "a2-first", "a2-second", "a3"}; strings.Join(texts(got["sess-a"]), ",") != strings.Join(want, ",") {
		t.Errorf("sess-a 的顺序不对: %v，期望 %v", texts(got["sess-a"]), want)
	}
	if want := []string{"b2"}; strings.Join(texts(got["sess-b"]), ",") != strings.Join(want, ",") {
		t.Errorf("sess-b 的内容不对: %v，期望 %v", texts(got["sess-b"]), want)
	}
	if _, ok := got["sess-z"]; ok {
		t.Error("没被请求的来源不该出现")
	}
}
