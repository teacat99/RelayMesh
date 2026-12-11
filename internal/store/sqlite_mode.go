package store

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
)

// SQLite 的运行方式：日志模式（WAL / 回滚日志）与只读连接组（#346 生产卡顿，Q255 a / b，2026-11-30 用户批准）。
//
// 为什么要改：此前库是「回滚日志模式 + synchronous=FULL + 全局只有一条连接」。
//   - 回滚日志模式下每次提交都要把改动的页先写进回滚日志、fsync、再写回库文件、再 fsync，一次提交至少两次 fsync；
//     生产机的虚拟磁盘常年被占满，一次小提交就能拖到几百毫秒到几秒，而那条唯一的连接在这段时间里谁也用不了；
//   - 只有一条连接，所以任何一条慢查询（读几十 MB 的整表扫描、冷盘读）都会让后面所有请求排队——「点哪里都慢」的队头阻塞。
//
// 做法：
//   - WAL + synchronous=NORMAL：提交只顺序追加进 WAL 文件，不再每次 fsync（只在检查点时 fsync）；读不挡写、写不挡读。
//     代价（如实）：操作系统崩溃或断电时，最后几次已提交的事务可能丢失，但数据库不会损坏；只是应用进程崩溃或被杀不会丢任何已提交的写入；
//   - 只读连接组：在 WAL 下，读者看到的是「读开始那一刻已提交的快照」，不会被写者挡住，所以可以另开几条只读连接专门跑
//     事务之外的纯读（GORM 的 Query / Row 回调里按 SQL 类型分流，调用方一行都不用改）；慢查询只占一条只读连接，其余读与所有写照常走。
//
// 两者都是**显式开启**的（环境变量，默认都不开）：库文件的形态要先在实验室用生产备份副本验证、演练备份与回滚，确认没问题再在生产打开。
// 打开之后随时能用环境变量退回：WAL 关掉时会把库文件改回回滚日志模式（模式记在库文件头里，不是进程的临时设置）。
const (
	// SQLiteWALEnv 控制日志模式：on / 1 / true / yes = WAL + synchronous=NORMAL；不设或其它值 = 回滚日志 + synchronous=FULL（现行为）。
	SQLiteWALEnv = "RELAYMESH_SQLITE_WAL"
	// SQLiteReadConnsEnv 是只读连接的条数：0（默认）= 不启用，读写共用那一条连接；1~8 = 启用。只有 WAL 模式下才生效。
	SQLiteReadConnsEnv = "RELAYMESH_SQLITE_READ_CONNS"
	// SQLiteReadCacheEnv 是每条只读连接的页缓存（KiB，默认 4096 = 4 MiB，范围 512~65536）：只读连接不必像写连接那样大，
	// 热页在操作系统的页缓存里是共享的。
	SQLiteReadCacheEnv = "RELAYMESH_SQLITE_READ_CACHE_KB"
)

const (
	maxSQLiteReadConns      = 8
	defaultSQLiteReadCacheK = 4096
	// walJournalSizeLimit 是检查点之后 WAL 文件最多保留的大小：不设的话 WAL 文件长到多大就留多大（直到重启）。
	walJournalSizeLimit = 64 << 20
	// sqliteBusyMillis 是只读连接遇到锁时的忙等上限（WAL 下读者几乎不会被挡，只有检查点恰好 TRUNCATE 的瞬间）。
	sqliteBusyMillis = 5000
)

// sqliteWALEnabled 读 SQLiteWALEnv：默认关；明确写成开的几种说法才开。
func sqliteWALEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(SQLiteWALEnv))) {
	case "on", "1", "true", "yes", "enable", "enabled":
		return true
	}
	return false
}

// sqliteReadConns 读 SQLiteReadConnsEnv：不设、非数字、非正数都按 0（不启用）；上限 8。
func sqliteReadConns() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(SQLiteReadConnsEnv)))
	if err != nil || n <= 0 {
		return 0
	}
	if n > maxSQLiteReadConns {
		n = maxSQLiteReadConns
	}
	return n
}

// sqliteReadCacheKB 读 SQLiteReadCacheEnv：非数字按默认，范围 512~65536 KiB。
func sqliteReadCacheKB() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(SQLiteReadCacheEnv)))
	if err != nil || n <= 0 {
		return defaultSQLiteReadCacheK
	}
	if n < 512 {
		n = 512
	}
	if n > 65536 {
		n = 65536
	}
	return n
}

// writerPragmas 是写连接（也是没开只读连接组时的唯一连接）每次建立都要执行的 PRAGMA。
// 驱动只认连接串里的 _pragma=…（连接被回收重建也会重新执行）；journal_mode 的结果会写进库文件头。
func writerPragmas(wal bool) []string {
	var p []string
	if wal {
		p = append(p,
			"journal_mode(WAL)",
			"synchronous(NORMAL)",
			fmt.Sprintf("journal_size_limit(%d)", walJournalSizeLimit),
		)
	} else {
		// 显式写出回滚日志模式：库文件之前被改成过 WAL 时，关掉开关要把它改回去，不能靠「不设置」。
		p = append(p, "journal_mode(DELETE)", "synchronous(FULL)")
	}
	if kb := sqliteCacheKB(); kb > 0 {
		p = append(p, fmt.Sprintf("cache_size(-%d)", kb))
	}
	return p
}

// readerPragmas 是只读连接的 PRAGMA：query_only 兜底（万一有写语句被误分到这里，报错而不是写库）。
// 不设 journal_mode：模式在库文件头里，只读连接跟着用。
func readerPragmas() []string {
	return []string{
		"query_only(1)",
		fmt.Sprintf("busy_timeout(%d)", sqliteBusyMillis),
		fmt.Sprintf("cache_size(-%d)", sqliteReadCacheKB()),
	}
}

// pragmaDSN 把 PRAGMA 清单拼进连接串（dbPath 本身带 ? 时用 &）。
func pragmaDSN(dbPath string, pragmas []string) string {
	sep := "?"
	if strings.Contains(dbPath, "?") {
		sep = "&"
	}
	parts := make([]string, 0, len(pragmas))
	for _, p := range pragmas {
		parts = append(parts, "_pragma="+p)
	}
	return dbPath + sep + strings.Join(parts, "&")
}

// SQLiteMode 是库当前实际的运行方式（启动时读回来写进日志，也给测试与排查用）。
type SQLiteMode struct {
	JournalMode string // wal / delete …（读回的实际值，不是请求值）
	Synchronous int    // 0 OFF / 1 NORMAL / 2 FULL / 3 EXTRA
	CacheKB     int    // 写连接的页缓存（KiB，正数）
	ReadConns   int    // 只读连接组的条数；0 = 没启用
}

// Mode 读回写连接的实际 PRAGMA 值（事实优先：请求了 WAL 不等于一定是 WAL，例如文件系统不支持共享内存时 SQLite 会退回原模式）。
func (s *Store) Mode(ctx context.Context) (SQLiteMode, error) {
	var m SQLiteMode
	if err := s.db.WithContext(ctx).Raw("PRAGMA journal_mode").Scan(&m.JournalMode).Error; err != nil {
		return m, err
	}
	m.JournalMode = strings.ToLower(m.JournalMode)
	if err := s.db.WithContext(ctx).Raw("PRAGMA synchronous").Scan(&m.Synchronous).Error; err != nil {
		return m, err
	}
	var pages int
	if err := s.db.WithContext(ctx).Raw("PRAGMA cache_size").Scan(&pages).Error; err != nil {
		return m, err
	}
	if pages < 0 {
		m.CacheKB = -pages
	}
	if s.readDB != nil {
		m.ReadConns = s.readConns
	}
	return m, nil
}

// Checkpoint 把 WAL 里的内容全部写回库文件并清空 WAL（wal_checkpoint(TRUNCATE)）。
// 优雅关停与备份前调用；没有 WAL（回滚日志模式、内存库）时什么都不做。返回 busy=true 表示有读者占着、没能清空（不是错误）。
func (s *Store) Checkpoint(ctx context.Context) (busy bool, err error) {
	if s.db == nil || !s.walMode {
		return false, nil
	}
	var row struct {
		Busy         int
		Log          int
		Checkpointed int
	}
	if err := s.db.WithContext(ctx).Raw("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&row).Error; err != nil {
		return false, err
	}
	return row.Busy != 0, nil
}

// ---- 只读连接组 ----

// readStats 统计分流情况（测试与排查用）。
type readStats struct {
	routed atomic.Int64 // 被分到只读连接的语句数
}

// ReadPoolInfo 是只读连接组的运行情况。
type ReadPoolInfo struct {
	Enabled bool
	Conns   int
	Routed  int64
}

// ReadPool 返回只读连接组的情况；没启用时 Enabled=false。
func (s *Store) ReadPool() ReadPoolInfo {
	if s.readDB == nil {
		return ReadPoolInfo{}
	}
	return ReadPoolInfo{Enabled: true, Conns: s.readConns, Routed: s.readStats.routed.Load()}
}

// PoolStats 是两个连接池的等待情况（database/sql 的 DBStats，WaitCount / WaitDuration 是进程启动以来的累计值）。
// 重接口分道（#350）与排查「到底是在排队等连接，还是连接上的查询本身慢」时读它；读不到的池留零值。
type PoolStats struct {
	Write       sql.DBStats
	Read        sql.DBStats
	ReadEnabled bool
}

// PoolStats 返回写连接池与只读连接组的统计快照；只是读几个计数器，没有 I/O，可以随意调用。
func (s *Store) PoolStats() PoolStats {
	var ps PoolStats
	if s == nil {
		return ps
	}
	if s.db != nil {
		if sdb, err := s.db.DB(); err == nil && sdb != nil {
			ps.Write = sdb.Stats()
		}
	}
	if s.readDB != nil {
		ps.ReadEnabled = true
		ps.Read = s.readDB.Stats()
	}
	return ps
}

// primaryOnlyKey 是 Statement.Settings 里的标记：设了的语句一律走写连接（见 OnPrimary）。
const primaryOnlyKey = "relaymesh:primary_only"

// OnPrimary 让这条语句走写连接，不分到只读连接：需要「读到刚刚在这个进程里提交的写」且不在同一个事务里的场合
// （WAL 下提交完成之后新开始的读就能看到，所以绝大多数场合不需要；留给确有顾虑的调用点）。
func OnPrimary(db *gorm.DB) *gorm.DB { return db.Set(primaryOnlyKey, true) }

// enableReadPool 在启动收尾时调用：开 n 条只读连接，并在 GORM 的 Query / Row 回调里把「事务之外的纯读」分过去。
// 前提是写连接已经跑在 WAL 里（回滚日志模式下读者会挡写者）；内存库没法共享，也不启用。
// 失败只记日志、不挡启动：读写继续共用那一条连接，行为与没开时完全一致。
func (s *Store) enableReadPool(dbPath string, n int) {
	if n <= 0 || s.readDB != nil {
		return
	}
	if dbPath == ":memory:" || !s.walMode {
		log.Printf("[sqlite] 只读连接组没有启用：需要文件库且写连接在 WAL 模式（RELAYMESH_SQLITE_READ_CONNS=%d）", n)
		return
	}
	rdb, err := sql.Open("sqlite", pragmaDSN(dbPath, readerPragmas()))
	if err != nil {
		log.Printf("[sqlite] 只读连接组没有启用：打开失败: %v", err)
		return
	}
	rdb.SetMaxOpenConns(n)
	rdb.SetMaxIdleConns(n)
	rdb.SetConnMaxLifetime(0)
	// 连一次：建立失败（权限、共享内存不可用）就放弃，不留一个会在运行中才报错的连接组。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var one int
	if err := rdb.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		_ = rdb.Close()
		log.Printf("[sqlite] 只读连接组没有启用：试连失败: %v", err)
		return
	}
	s.readDB = rdb
	s.readConns = n

	route := func(db *gorm.DB) { s.routeRead(db) }
	if err := s.db.Callback().Query().Before("gorm:query").Register("relaymesh:read_route", route); err != nil {
		log.Printf("[sqlite] 注册查询分流失败: %v", err)
	}
	if err := s.db.Callback().Row().Before("gorm:row").Register("relaymesh:read_route_row", route); err != nil {
		log.Printf("[sqlite] 注册行查询分流失败: %v", err)
	}
}

// routeRead 是 GORM 回调：这条语句是不是「事务之外的纯读」，是就把它的连接换成只读连接组。
//   - 事务里（连接池是 *safeTx）一律不动：事务要读到自己没提交的写；
//   - 标了 OnPrimary 的不动；
//   - Raw 语句只认以 SELECT 开头的（WITH / PRAGMA / UPDATE … RETURNING 等一律留在写连接上，宁可少分不可错分）；
//     由模型链构造的查询（SQL 此刻还是空的）一定是 SELECT。
func (s *Store) routeRead(db *gorm.DB) {
	if db.Error != nil || s.readDB == nil {
		return
	}
	st := db.Statement
	if st == nil {
		return
	}
	if _, ok := st.ConnPool.(safePool); !ok {
		return
	}
	if v, ok := db.Get(primaryOnlyKey); ok {
		if b, _ := v.(bool); b {
			return
		}
	}
	if q := strings.TrimSpace(st.SQL.String()); q != "" && !isPlainSelect(q) {
		return
	}
	if _, locking := st.Clauses["FOR"]; locking {
		return
	}
	st.ConnPool = s.readDB
	s.readStats.routed.Add(1)
}

// isPlainSelect 判断一条 SQL 是不是以 SELECT 开头（忽略前导空白与括号）。
func isPlainSelect(q string) bool {
	q = strings.TrimLeft(q, " \t\r\n(")
	return len(q) >= 6 && strings.EqualFold(q[:6], "select")
}
