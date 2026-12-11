package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"gorm.io/gorm"
)

// 这一组测试钉住 #346 / Q255 的两件事：库跑在 WAL 里（并能用环境变量退回），以及事务之外的纯读分给只读连接组。
// 注意：驱动只认连接串里的 _pragma=…，写错了不会报错、只会悄悄不生效，所以这里一律直接问库「实际是什么」。

func fileStore(t *testing.T, env map[string]string) (*Store, string) {
	t.Helper()
	// 这一组测试自己控制环境；先清掉可能从外面带进来的值
	t.Setenv(SQLiteWALEnv, "on") // 这一组测试默认开 WAL；要测别的模式的用例在 env 里覆盖
	t.Setenv(SQLiteReadConnsEnv, "")
	t.Setenv(SQLiteReadCacheEnv, "")
	for k, v := range env {
		t.Setenv(k, v)
	}
	path := filepath.Join(t.TempDir(), "mode.db")
	st, err := New(path)
	if err != nil {
		t.Fatalf("打开库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, path
}

func putModeSetting(t *testing.T, db *gorm.DB, key, val string) {
	t.Helper()
	if err := db.Create(&model.SystemSetting{Key: key, Value: val}).Error; err != nil {
		t.Fatalf("写入 %s 失败: %v", key, err)
	}
}

func TestSQLiteModeEnvParsing(t *testing.T) {
	for _, c := range []struct {
		env  string
		want bool
	}{{"", false}, {"on", true}, {"ON", true}, {" 1 ", true}, {"true", true}, {"yes", true}, {"garbage", false}, {"off", false}, {" 0 ", false}, {"false", false}, {"no", false}} {
		t.Setenv(SQLiteWALEnv, c.env)
		if got := sqliteWALEnabled(); got != c.want {
			t.Errorf("%s=%q → %v，期望 %v", SQLiteWALEnv, c.env, got, c.want)
		}
	}
	for _, c := range []struct {
		env  string
		want int
	}{{"", 0}, {"0", 0}, {"-3", 0}, {"abc", 0}, {"1", 1}, {"4", 4}, {"8", 8}, {"99", 8}} {
		t.Setenv(SQLiteReadConnsEnv, c.env)
		if got := sqliteReadConns(); got != c.want {
			t.Errorf("%s=%q → %d，期望 %d", SQLiteReadConnsEnv, c.env, got, c.want)
		}
	}
	for _, c := range []struct {
		env  string
		want int
	}{{"", defaultSQLiteReadCacheK}, {"abc", defaultSQLiteReadCacheK}, {"100", 512}, {"8192", 8192}, {"999999", 65536}} {
		t.Setenv(SQLiteReadCacheEnv, c.env)
		if got := sqliteReadCacheKB(); got != c.want {
			t.Errorf("%s=%q → %d，期望 %d", SQLiteReadCacheEnv, c.env, got, c.want)
		}
	}
}

func TestPragmaDSN(t *testing.T) {
	if got := pragmaDSN("/data/x.db", []string{"a(1)", "b(2)"}); got != "/data/x.db?_pragma=a(1)&_pragma=b(2)" {
		t.Errorf("普通路径: %q", got)
	}
	if got := pragmaDSN("file:x.db?mode=rwc", []string{"a(1)"}); got != "file:x.db?mode=rwc&_pragma=a(1)" {
		t.Errorf("已带 ? 的路径要用 &: %q", got)
	}
}

// 默认不改库文件形态：不设环境变量时仍是回滚日志 + synchronous=FULL，只读连接组即使设了条数也不启用。
func TestFileDBDefaultsToRollbackJournal(t *testing.T) {
	st, path := fileStore(t, map[string]string{SQLiteWALEnv: "", SQLiteReadConnsEnv: "3"})
	m, err := st.Mode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.JournalMode != "delete" || m.Synchronous != 2 {
		t.Fatalf("默认应是 delete + FULL(2)，实际 %+v", m)
	}
	if st.walMode || st.ReadPool().Enabled {
		t.Errorf("默认不应是 WAL，也不应启用只读连接组: wal=%v pool=%+v", st.walMode, st.ReadPool())
	}
	putModeSetting(t, st.db, "k", "v")
	if fi, err := os.Stat(path + "-wal"); err == nil && fi.Size() > 0 {
		t.Errorf("回滚日志模式下不应有非空的 -wal 文件（%d 字节）", fi.Size())
	}
}

// 显式开启后跑在 WAL + synchronous=NORMAL；读回来的是实际值，不是请求值。
func TestFileDBRunsInWALWhenEnabled(t *testing.T) {
	st, _ := fileStore(t, nil)
	m, err := st.Mode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.JournalMode != "wal" || m.Synchronous != 1 {
		t.Fatalf("期望 wal + NORMAL(1)，实际 %+v", m)
	}
	if m.CacheKB != defaultSQLiteCacheKB {
		t.Errorf("写连接页缓存 = %d KiB，期望 %d（WAL 的 PRAGMA 不能把 cache_size 挤掉）", m.CacheKB, defaultSQLiteCacheKB)
	}
	if m.ReadConns != 0 {
		t.Errorf("默认不启用只读连接组，实际 %d", m.ReadConns)
	}
	if !st.walMode {
		t.Error("walMode 应为真")
	}
}

// 退回开关：去掉 RELAYMESH_SQLITE_WAL（或写成 off）要把「已经是 WAL 的库文件」改回回滚日志模式（模式记在库文件头里，不设置不会自己变回去），数据不丢。
func TestWALOffRevertsAnExistingWALDatabase(t *testing.T) {
	t.Setenv(SQLiteWALEnv, "on")
	t.Setenv(SQLiteReadConnsEnv, "")
	path := filepath.Join(t.TempDir(), "revert.db")

	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	putModeSetting(t, st.db, "k1", "v1")
	if m, _ := st.Mode(context.Background()); m.JournalMode != "wal" {
		t.Fatalf("前置：应是 wal，实际 %+v", m)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	t.Setenv(SQLiteWALEnv, "off")
	st2, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	m, err := st2.Mode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.JournalMode != "delete" || m.Synchronous != 2 {
		t.Fatalf("关掉开关后期望 delete + FULL(2)，实际 %+v", m)
	}
	var got model.SystemSetting
	if err := st2.db.First(&got, "key = ?", "k1").Error; err != nil || got.Value != "v1" {
		t.Fatalf("退回之后数据应还在: %+v err=%v", got, err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if fi, err := os.Stat(path + suffix); err == nil && fi.Size() > 0 {
			t.Errorf("退回回滚日志模式之后不应留下非空的 %s（%d 字节）", suffix, fi.Size())
		}
	}
}

// 内存库不能有 WAL，也不能启用只读连接组（每条连接是各自独立的内存库）。
func TestMemoryDBHasNoWALAndNoReadPool(t *testing.T) {
	t.Setenv(SQLiteWALEnv, "on")
	t.Setenv(SQLiteReadConnsEnv, "3")
	saved := memoryAsFile
	memoryAsFile = false
	defer func() { memoryAsFile = saved }()
	st, err := New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.walMode {
		t.Error("内存库不应是 WAL")
	}
	if rp := st.ReadPool(); rp.Enabled {
		t.Errorf("内存库不应启用只读连接组: %+v", rp)
	}
	if busy, err := st.Checkpoint(context.Background()); busy || err != nil {
		t.Errorf("内存库的检查点应是空操作: busy=%v err=%v", busy, err)
	}
}

// 回滚日志模式下读者会挡写者：只读连接组必须不启用，读写继续共用一条连接。
func TestReadPoolNeedsWAL(t *testing.T) {
	st, _ := fileStore(t, map[string]string{SQLiteWALEnv: "off", SQLiteReadConnsEnv: "3"})
	if rp := st.ReadPool(); rp.Enabled {
		t.Fatalf("回滚日志模式下不应启用只读连接组: %+v", rp)
	}
	putModeSetting(t, st.db, "a", "1")
	var got model.SystemSetting
	if err := st.db.First(&got, "key = ?", "a").Error; err != nil || got.Value != "1" {
		t.Fatalf("没启用时读写应照常: %+v err=%v", got, err)
	}
}

// 分流只发生在「事务之外的纯读」：模型链查询与 Raw SELECT 分过去；事务里、Raw 写语句、WITH / PRAGMA、标了 OnPrimary 的一律留在写连接。
func TestReadPoolRoutesOnlyPlainReads(t *testing.T) {
	st, _ := fileStore(t, map[string]string{SQLiteReadConnsEnv: "2"})
	rp := st.ReadPool()
	if !rp.Enabled || rp.Conns != 2 {
		t.Fatalf("应启用 2 条只读连接: %+v", rp)
	}
	routed := func() int64 { return st.ReadPool().Routed }
	ctx := context.Background()

	putModeSetting(t, st.db, "k", "v0")
	if routed() != 0 {
		t.Fatalf("写入不应被分流: %d", routed())
	}

	// 1. 模型链查询（First / Find / Count）→ 只读连接
	before := routed()
	var one model.SystemSetting
	if err := st.db.First(&one, "key = ?", "k").Error; err != nil || one.Value != "v0" {
		t.Fatalf("First: %+v err=%v", one, err)
	}
	var n int64
	if err := st.db.Model(&model.SystemSetting{}).Count(&n).Error; err != nil || n < 1 {
		t.Fatalf("Count: %d err=%v", n, err)
	}
	var all []model.SystemSetting
	if err := st.db.Find(&all).Error; err != nil || len(all) < 1 {
		t.Fatalf("Find: %d err=%v", len(all), err)
	}
	if routed()-before != 3 {
		t.Errorf("First / Count / Find 都应走只读连接，分流 %d 次", routed()-before)
	}

	// 2. Raw SELECT（Row 回调）→ 只读连接
	before = routed()
	var cnt int
	if err := st.db.Raw("SELECT count(*) FROM system_settings").Scan(&cnt).Error; err != nil || cnt < 1 {
		t.Fatalf("Raw SELECT: %d err=%v", cnt, err)
	}
	if err := st.db.Raw("  select value from system_settings where key = ?", "k").Scan(&one.Value).Error; err != nil || one.Value != "v0" {
		t.Fatalf("Raw select（小写、带前导空白）: %q err=%v", one.Value, err)
	}
	if routed()-before != 2 {
		t.Errorf("Raw SELECT 应走只读连接，分流 %d 次", routed()-before)
	}

	// 3. 不分流的：写、Raw 写、WITH、PRAGMA、OnPrimary、事务里的读
	before = routed()
	if err := st.db.Model(&model.SystemSetting{}).Where("key = ?", "k").Update("value", "v1").Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Exec("UPDATE system_settings SET value = ? WHERE key = ?", "v2", "k").Error; err != nil {
		t.Fatal(err)
	}
	var ret string
	if err := st.db.Raw("UPDATE system_settings SET value = ? WHERE key = ? RETURNING value", "v3", "k").Scan(&ret).Error; err != nil || ret != "v3" {
		t.Fatalf("UPDATE … RETURNING 必须在写连接上成功: %q err=%v", ret, err)
	}
	var cte int
	if err := st.db.Raw("WITH t AS (SELECT 1 AS x) SELECT x FROM t").Scan(&cte).Error; err != nil || cte != 1 {
		t.Fatalf("WITH: %d err=%v", cte, err)
	}
	if _, err := st.Mode(ctx); err != nil { // 三条 PRAGMA
		t.Fatal(err)
	}
	if err := OnPrimary(st.db).First(&one, "key = ?", "k").Error; err != nil || one.Value != "v3" {
		t.Fatalf("OnPrimary: %+v err=%v", one, err)
	}
	if routed() != before {
		t.Errorf("这些都应留在写连接上，却分流了 %d 次", routed()-before)
	}

	// 4. 事务里：读到自己没提交的写，且不分流
	before = routed()
	err := st.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Create(&model.SystemSetting{Key: "in-tx", Value: "x"}).Error; err != nil {
			return err
		}
		var got model.SystemSetting
		if err := tx.First(&got, "key = ?", "in-tx").Error; err != nil {
			return fmt.Errorf("事务里读不到自己的写: %w", err)
		}
		var c int
		return tx.Raw("SELECT count(*) FROM system_settings WHERE key = 'in-tx'").Scan(&c).Error
	})
	if err != nil {
		t.Fatal(err)
	}
	if routed() != before {
		t.Errorf("事务里的读不应分流，却分流了 %d 次", routed()-before)
	}
}

// 只读连接是 query_only：万一有写语句被误分到这里，报错而不是写库。
func TestReadPoolConnectionsAreReadOnly(t *testing.T) {
	st, _ := fileStore(t, map[string]string{SQLiteReadConnsEnv: "2"})
	_, err := st.readDB.Exec("INSERT INTO system_settings(key, value) VALUES('x', 'y')")
	if err == nil {
		t.Fatal("只读连接上的写入应该失败")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "readonly") && !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Errorf("错误应说明只读: %v", err)
	}
}

// 读到刚提交的写（WAL 下提交完成之后新开始的读就能看到）：写一条、立刻在只读连接上数，必须每次都看得到。
func TestReadPoolReadsYourCommittedWrites(t *testing.T) {
	st, _ := fileStore(t, map[string]string{SQLiteReadConnsEnv: "3"})
	for i := 1; i <= 300; i++ {
		putModeSetting(t, st.db, fmt.Sprintf("ryw-%d", i), "v")
		var n int64
		if err := st.db.Model(&model.SystemSetting{}).Where("key LIKE 'ryw-%'").Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != int64(i) {
			t.Fatalf("第 %d 次写入之后立刻读到 %d 条", i, n)
		}
	}
	if st.ReadPool().Routed < 300 {
		t.Errorf("这 300 次读应该都走只读连接，实际分流 %d", st.ReadPool().Routed)
	}
}

// 这一整套改动的目的：一个正在进行的写事务（或慢写）不再挡住事务之外的读。
// 对照：没启用只读连接组时，读要等那一条唯一的连接被还回来。
func TestReadsAreNotBlockedByAnOpenWriteTransaction(t *testing.T) {
	run := func(t *testing.T, readConns string) (readDuring time.Duration, sawUncommitted bool) {
		st, _ := fileStore(t, map[string]string{SQLiteReadConnsEnv: readConns})
		putModeSetting(t, st.db, "base", "1")
		ctx := context.Background()

		inTx := make(chan struct{})
		release := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- st.WithTx(ctx, func(tx *gorm.DB) error {
				if err := tx.Create(&model.SystemSetting{Key: "pending", Value: "x"}).Error; err != nil {
					return err
				}
				close(inTx)
				<-release
				return nil
			})
		}()
		<-inTx

		readDone := make(chan struct{})
		var n int64
		start := time.Now()
		go func() {
			defer close(readDone)
			_ = st.db.Model(&model.SystemSetting{}).Where("key = 'pending'").Count(&n).Error
		}()
		select {
		case <-readDone:
			readDuring = time.Since(start)
		case <-time.After(400 * time.Millisecond):
			readDuring = -1 // 被挡住了
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		<-readDone
		return readDuring, n > 0
	}

	t.Run("启用只读连接组", func(t *testing.T) {
		d, saw := run(t, "2")
		if d < 0 {
			t.Fatal("写事务进行中，读不应被挡住")
		}
		if saw {
			t.Error("读不应看到另一个事务还没提交的写")
		}
	})
	t.Run("未启用（对照）", func(t *testing.T) {
		d, _ := run(t, "")
		if d >= 0 {
			t.Skip("对照组没有被挡住（单连接被事务占着时读应排队）；这一条只是说明改动前的行为，不是产品断言")
		}
	})
}

// 并发读写压力（配合 -race）：四个读者一个写者，读者看到的条数只增不减，没有任何错误。
func TestReadPoolConcurrentReadersAndWriter(t *testing.T) {
	st, _ := fileStore(t, map[string]string{SQLiteReadConnsEnv: "4"})
	var stop atomic.Bool
	var wg sync.WaitGroup
	errc := make(chan error, 16)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 150 && !stop.Load(); i++ {
			if err := st.db.Create(&model.SystemSetting{Key: fmt.Sprintf("cc-%04d", i), Value: "v"}).Error; err != nil {
				errc <- fmt.Errorf("写入失败: %w", err)
				return
			}
		}
	}()
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var last int64
			for !stop.Load() {
				var n int64
				if err := st.db.Model(&model.SystemSetting{}).Where("key LIKE 'cc-%'").Count(&n).Error; err != nil {
					errc <- fmt.Errorf("读取失败: %w", err)
					return
				}
				if n < last {
					errc <- fmt.Errorf("读到的条数倒退了: %d → %d", last, n)
					return
				}
				last = n
				if n >= 150 {
					return
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		stop.Store(true)
		t.Fatal("并发读写超时")
	}
	stop.Store(true)
	close(errc)
	for err := range errc {
		t.Error(err)
	}
}

// 检查点把 WAL 写回库文件并清空；没有读者占着时不报 busy。
func TestCheckpointTruncatesWAL(t *testing.T) {
	st, path := fileStore(t, nil)
	for i := 0; i < 200; i++ {
		putModeSetting(t, st.db, fmt.Sprintf("cp-%d", i), strings.Repeat("x", 200))
	}
	if fi, err := os.Stat(path + "-wal"); err != nil || fi.Size() == 0 {
		t.Fatalf("前置：写入之后 WAL 应非空: %v %v", fi, err)
	}
	busy, err := st.Checkpoint(context.Background())
	if err != nil || busy {
		t.Fatalf("检查点: busy=%v err=%v", busy, err)
	}
	if fi, err := os.Stat(path + "-wal"); err == nil && fi.Size() != 0 {
		t.Errorf("TRUNCATE 之后 WAL 应为空，实际 %d 字节", fi.Size())
	}
}

// 优雅关闭之后库文件自己是完整的：只拷主库文件（不带 -wal / -shm），在别处打开也能读到全部数据——
// 这是部署脚本的冷拷贝备份与回滚点依赖的性质。
func TestCloseLeavesASelfContainedDatabaseFile(t *testing.T) {
	t.Setenv(SQLiteWALEnv, "on")
	t.Setenv(SQLiteReadConnsEnv, "2")
	dir := t.TempDir()
	path := filepath.Join(dir, "src.db")
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		putModeSetting(t, st.db, fmt.Sprintf("sc-%d", i), "v")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if fi, err := os.Stat(path + suffix); err == nil && fi.Size() > 0 {
			t.Errorf("正常关闭之后不应留下非空的 %s（%d 字节）", suffix, fi.Size())
		}
	}

	copyPath := filepath.Join(t.TempDir(), "copy.db")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copyPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	st2, err := New(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	var n int64
	if err := st2.db.Model(&model.SystemSetting{}).Where("key LIKE 'sc-%'").Count(&n).Error; err != nil || n != 50 {
		t.Fatalf("只拷主库文件打开后应有 50 条，实际 %d（err=%v）", n, err)
	}
}

// 进程被强行杀掉（没来得及关闭）时，已提交的写入留在 -wal 里，下次打开自动恢复：连同 -wal 一起拷走的副本能读到全部数据。
func TestUncleanExitRecoversFromWAL(t *testing.T) {
	st, path := fileStore(t, map[string]string{SQLiteReadConnsEnv: "2"})
	for i := 0; i < 80; i++ {
		putModeSetting(t, st.db, fmt.Sprintf("crash-%d", i), "v")
	}
	// 不关闭：库还开着、WAL 里有没写回主库的内容。把主库与 WAL 拷到别处，就是「被杀之后磁盘上留下的样子」。
	if fi, err := os.Stat(path + "-wal"); err != nil || fi.Size() == 0 {
		t.Fatalf("前置：WAL 应非空: %v %v", fi, err)
	}
	copyDir := t.TempDir()
	copyPath := filepath.Join(copyDir, "crashed.db")
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(copyPath+suffix, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st2, err := New(copyPath)
	if err != nil {
		t.Fatalf("从遗留的 WAL 恢复失败: %v", err)
	}
	defer st2.Close()
	var n int64
	if err := st2.db.Model(&model.SystemSetting{}).Where("key LIKE 'crash-%'").Count(&n).Error; err != nil || n != 80 {
		t.Fatalf("恢复后应有 80 条，实际 %d（err=%v）", n, err)
	}
}

// 分流判断：只认以 SELECT 开头的 SQL。
func TestIsPlainSelect(t *testing.T) {
	for q, want := range map[string]bool{
		"SELECT 1":                      true,
		"select 1":                      true,
		"  \n\tSelect x FROM t":         true,
		"(SELECT 1) UNION (SELECT 2)":   true,
		"WITH t AS (SELECT 1) SELECT 1": false,
		"UPDATE t SET a=1 RETURNING a":  false,
		"INSERT INTO t VALUES (1)":      false,
		"PRAGMA journal_mode":           false,
		"EXPLAIN QUERY PLAN SELECT 1":   false,
		"/* c */ SELECT 1":              false,
		"":                              false,
		"SEL":                           false,
	} {
		if got := isPlainSelect(q); got != want {
			t.Errorf("isPlainSelect(%q) = %v，期望 %v", q, got, want)
		}
	}
}

// skipUnderFileDBHarness 在 rmfiledb 模式下跳过前提不成立的用例（见 filedb_testmode.go）。
func skipUnderFileDBHarness(t *testing.T, why string) {
	t.Helper()
	if FileDBHarness {
		t.Skip("rmfiledb 模式：" + why)
	}
}
