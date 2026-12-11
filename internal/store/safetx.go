package store

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

// 事务收尾的保护（D-484，2026-11-10 生产事故）。
//
// 事故经过：库只有一个连接（SetMaxOpenConns(1)），又跑在默认的回滚日志模式里（连接串里的 _journal_mode / _busy_timeout
// 在纯 Go 驱动里不生效，忙等 5 秒是驱动自己的默认值）。部署脚本做在线备份时，备份进程持有读锁好几秒；
// Hub 恰好在这时提交一个写事务，COMMIT 需要独占锁，等满 5 秒后返回 SQLITE_BUSY。
// 按 SQLite 的约定，COMMIT 因为忙而失败时事务仍然开着、可以重试或回滚；但 database/sql 把 Commit 报错的 Tx 当作已结束，
// GORM 随后补的 Rollback 打在已结束的 sql.Tx 上（ErrTxDone），真正的 ROLLBACK 一条都没有发出去——
// 唯一的连接就这样带着「事务进行中」回到了连接池：之后所有要开事务的写入都报
// "cannot start a transaction within a transaction"，其它进程也读不了库，直到重启容器（重启会回滚这个事务，丢掉期间的写入）。
//
// 做法：把 GORM 的连接池包一层。开事务时先钉住一条连接（*sql.Conn），在它上面开事务；
//   - COMMIT 因「库被锁」失败时，在同一条连接上直接再发 COMMIT（最多 commitBusyRetries 次，备份占锁通常只有几秒，这样写入能保住）；
//   - 仍然失败就在同一条连接上发 ROLLBACK，保证连接是干净的才放回连接池；
//   - Rollback 自己出错时同样补发一次 ROLLBACK。
//
// 所有 s.db.Transaction(...) 与 WithTx 都经过这里，不需要逐个调用点改。

var (
	// commitBusyRetries 是 COMMIT 因库被锁失败后额外再试的次数（每次最多再等一个忙等上限，约 5 秒）。
	// 最坏情况下一次提交占着连接 5 秒 × (1 + commitBusyRetries)，其它请求排队等；换来的是备份期间的写入不丢。
	commitBusyRetries = 1
	// settleTimeout 是重试 COMMIT / 补发 ROLLBACK 的单次上限；不用调用方的 ctx（它可能已经取消）。
	settleTimeout = 15 * time.Second
)

// isBusyErr 判断错误是不是「库被别的连接锁住」（SQLITE_BUSY / database is locked）。
func isBusyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked")
}

// safePool 包住 *sql.DB 作为 GORM 的连接池：普通查询原样转给 *sql.DB，只改变「开事务」的方式。
type safePool struct{ *sql.DB }

// GetDBConn 让 gorm.DB.DB() 还能取到底层的 *sql.DB（Close、统计等用）。
func (p safePool) GetDBConn() (*sql.DB, error) { return p.DB, nil }

// BeginTx 先钉住一条连接，再在它上面开事务（gorm.ConnPoolBeginner）。
func (p safePool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	conn, err := p.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &safeTx{Tx: tx, conn: conn}, nil
}

// safeTx 是 safePool 开出的事务：语句走内嵌的 *sql.Tx，收尾（Commit / Rollback）在钉住的连接上兜底。
type safeTx struct {
	*sql.Tx
	conn *sql.Conn
	once sync.Once
}

// release 把连接放回连接池（只放一次：提交失败后 GORM 还会补一次 Rollback）。
func (t *safeTx) release() { t.once.Do(func() { _ = t.conn.Close() }) }

// Commit 提交；因库被锁而失败时在同一条连接上重试，最终失败则回滚，连接干净了才放回连接池。
func (t *safeTx) Commit() error {
	err := t.Tx.Commit()
	if err == nil {
		t.release()
		return nil
	}
	first := err
	for i := 0; i < commitBusyRetries && isBusyErr(err); i++ {
		ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
		_, err = t.conn.ExecContext(ctx, "COMMIT")
		cancel()
		if err == nil {
			log.Printf("[store] COMMIT 因库被锁失败（%v），重试后成功", first)
			t.release()
			return nil
		}
	}
	t.rollbackLeftover(err)
	t.release()
	return err
}

// Rollback 回滚；只有 sql.Tx 自己的回滚失败（不是「已结束」）时才在连接上补发 ROLLBACK。
// 提交失败后 GORM 补的那一次 Rollback 会得到 ErrTxDone：Commit 已经在连接上收拾过了，这里不再重复。
func (t *safeTx) Rollback() error {
	err := t.Tx.Rollback()
	if err != nil && !errors.Is(err, sql.ErrTxDone) {
		t.rollbackLeftover(err)
	}
	t.release()
	return err
}

// rollbackLeftover 在钉住的连接上补发 ROLLBACK：成功说明连接确实还停在事务里（已经救回来了，记一条日志）；
// 报错说明连接上本来就没有事务（或连接已被连接池丢弃），什么都不用做。
func (t *safeTx) rollbackLeftover(cause error) {
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	if _, err := t.conn.ExecContext(ctx, "ROLLBACK"); err == nil {
		log.Printf("[store] 事务收尾失败（%v），连接仍停在事务里，已补发 ROLLBACK 放回连接池", cause)
	}
}

// installSafePool 把 GORM 的连接池换成 safePool。必须在第一次用库之前调用。
func installSafePool(db *gorm.DB, sqlDB *sql.DB) {
	pool := safePool{DB: sqlDB}
	db.ConnPool = pool
	if db.Statement != nil {
		db.Statement.ConnPool = pool
	}
}
