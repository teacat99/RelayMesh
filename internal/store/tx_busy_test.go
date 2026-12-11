package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"gorm.io/gorm"
)

// 2026-11-10 生产事故（D-484）的回归：部署脚本的在线备份在 Hub 提交事务的那一刻持有读锁，
// COMMIT 等满忙等上限后失败，数据库层没有回滚，唯一的连接带着「事务进行中」回到连接池，
// 此后所有要开事务的写入都报 "cannot start a transaction within a transaction"，直到重启。
//
// 这里用第二个连接（模拟备份工具）持有读锁来复现；修复后必须做到：
//   - 提交失败时事务被回滚、连接是干净的，后续写入照常成功；
//   - 读锁很快放开时（备份只占几秒），COMMIT 会再试一次而不是直接丢掉这次写入。

// openBusyFixture 打开一个文件库的 Store，并把它的忙等上限调短（测试不必真等 5 秒）。
func openBusyFixture(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.db.Exec("PRAGMA busy_timeout = 250").Error; err != nil {
		t.Fatal(err)
	}
	return st, path
}

// holdReadLock 用另一个连接开一个读事务并读一次，持有共享锁直到调用返回的 release。
func holdReadLock(t *testing.T, path string) (release func()) {
	t.Helper()
	ext, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=busy_timeout(100)")
	if err != nil {
		t.Fatal(err)
	}
	ext.SetMaxOpenConns(1)
	rtx, err := ext.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := rtx.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return func() {
		_ = rtx.Rollback()
		_ = ext.Close()
	}
}

func putSetting(st *Store, key string) error {
	return st.WithTx(context.Background(), func(tx *gorm.DB) error {
		return tx.Create(&model.SystemSetting{Key: key, Value: "v", UpdatedAt: time.Now()}).Error
	})
}

func settingExists(t *testing.T, st *Store, key string) bool {
	t.Helper()
	var n int64
	if err := st.db.Model(&model.SystemSetting{}).Where("key = ?", key).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// 外部读锁一直不放：这次写入失败（被回滚），但 Hub 不能因此卡死——放开读锁后下一次写入必须成功。
func TestWithTxCommitBusyDoesNotWedgeConnection(t *testing.T) {
	skipUnderFileDBHarness(t, "靠读锁让 COMMIT 报忙是回滚日志模式的行为；WAL 下读者不挡提交（默认模式的运行覆盖它）")
	st, path := openBusyFixture(t)
	release := holdReadLock(t, path)

	err := putSetting(st, "busy-lost")
	if err == nil {
		t.Fatal("读锁一直占着，COMMIT 应该失败")
	}
	if !strings.Contains(err.Error(), "locked") && !strings.Contains(err.Error(), "BUSY") {
		t.Fatalf("期望是「库被锁」类的错误，实际是：%v", err)
	}

	release()

	if err := putSetting(st, "after-release"); err != nil {
		t.Fatalf("提交失败之后连接卡在事务里了（生产事故的现象）：%v", err)
	}
	if settingExists(t, st, "busy-lost") {
		t.Error("提交失败的那次写入不应该留在库里")
	}
	if !settingExists(t, st, "after-release") {
		t.Error("放开读锁之后的写入应该落库")
	}
}

// 读锁在第一次 COMMIT 失败之后很快放开：COMMIT 再试一次就成功，这次写入不丢。
func TestWithTxCommitRetriesWhileReaderFinishes(t *testing.T) {
	old := commitBusyRetries
	commitBusyRetries = 6 // 每次约 250ms，足够覆盖下面的 600ms
	t.Cleanup(func() { commitBusyRetries = old })

	st, path := openBusyFixture(t)
	release := holdReadLock(t, path)
	go func() {
		time.Sleep(600 * time.Millisecond)
		release()
	}()

	if err := putSetting(st, "kept"); err != nil {
		t.Fatalf("读锁很快放开，COMMIT 的重试应该把这次写入保住：%v", err)
	}
	if !settingExists(t, st, "kept") {
		t.Error("重试成功的写入应该落库")
	}
	if err := putSetting(st, "next"); err != nil {
		t.Fatalf("重试成功之后连接应该是干净的：%v", err)
	}
}

// 回调自己失败时走正常的回滚：不留残余，连接可继续使用。
func TestWithTxCallbackErrorRollsBackCleanly(t *testing.T) {
	st, _ := openBusyFixture(t)
	wantErr := context.DeadlineExceeded
	err := st.WithTx(context.Background(), func(tx *gorm.DB) error {
		if err := tx.Create(&model.SystemSetting{Key: "half", Value: "v", UpdatedAt: time.Now()}).Error; err != nil {
			return err
		}
		return wantErr
	})
	if err != wantErr {
		t.Fatalf("回调的错误应原样返回：%v", err)
	}
	if settingExists(t, st, "half") {
		t.Error("回调失败的事务应被回滚")
	}
	if err := putSetting(st, "fine"); err != nil {
		t.Fatalf("回滚之后连接应可继续使用：%v", err)
	}
}

// 其它直接开事务的入口（不经过 WithTx）同样受保护：这里用 Store 的 GORM 句柄直接 Transaction。
func TestDirectTransactionAlsoSurvivesCommitBusy(t *testing.T) {
	skipUnderFileDBHarness(t, "靠读锁让 COMMIT 报忙是回滚日志模式的行为；WAL 下读者不挡提交（默认模式的运行覆盖它）")
	st, path := openBusyFixture(t)
	release := holdReadLock(t, path)
	err := st.db.Transaction(func(tx *gorm.DB) error {
		return tx.Create(&model.SystemSetting{Key: "direct-lost", Value: "v", UpdatedAt: time.Now()}).Error
	})
	if err == nil {
		t.Fatal("读锁一直占着，COMMIT 应该失败")
	}
	release()
	if err := st.db.Transaction(func(tx *gorm.DB) error {
		return tx.Create(&model.SystemSetting{Key: "direct-ok", Value: "v", UpdatedAt: time.Now()}).Error
	}); err != nil {
		t.Fatalf("直接开事务的入口在提交失败后同样不能卡死：%v", err)
	}
	if settingExists(t, st, "direct-lost") || !settingExists(t, st, "direct-ok") {
		t.Error("落库结果与预期不符")
	}
}
