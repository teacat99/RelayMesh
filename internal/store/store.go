package store

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type Store struct {
	db *gorm.DB
	mu sync.Mutex
	// paramsMu 把「主会话改分支参数 / 用户撤销」串行化（#236 P3）：这几条路径要先读旧值、再调各字段自己的事务写入、
	// 最后记事件，而 WithTx 的 mu 不可重入，没法把它们包进同一个事务，所以另设一把锁，保证旧值与「最新一条事件」判断不被并发写穿。
	paramsMu sync.Mutex

	// activity 记录各工作流的智能体最近一次调用 RelayMesh 的时间（只在内存里，见 inbox.go）。
	activity agentActivity
	// inboxCfg 缓存收件箱开关（见 inbox_config.go），免得每次工具调用都读库。
	inboxCfg inboxConfigCache
	// retentionNs 是还没被确认的追加的保留期（纳秒；0 = 还没装入，按默认 7 天；负数 = 永不过期），见 inbox_config.go 的 InboxRetention。
	retentionNs atomic.Int64
	// sweep 记录上次清理过期追加的时间（见 inbox.go）。
	sweep inboxSweep
	// agent 是 Agent 身份与状态核心的内存部分（见 agent_state.go）。
	agent   agentStateMem
	screens agentScreenMem // 托管终端屏幕信号（易失，见 agent_screen.go）

	// workRev 在每次任务写入（建 / 改 / 删）后加一，boardDigest 靠它判断缓存是否过期（见 work_board_digest.go）。
	workRev     atomic.Uint64
	boardDigest boardDigestCache

	// search 是全文检索引擎（见 search_index.go）：业务写入经 GORM 回调标脏，后台协程批量同步进 FTS5 索引。
	search *searchEngine

	// dataDir 是数据库所在目录的绝对路径（内存库为空）：主密钥文件等「要跟着数据库走」的小文件放这里（见 embedding.go）。
	dataDir string

	// runCrypto 是模型运行记录文本列的保护器（见 run_text_crypto.go），启动时装上；没装 = 不保护。
	runCrypto atomic.Value

	// walMode 表示写连接实际跑在 WAL 里（启动时读回来的事实，不是请求值）；readDB / readConns / readStats 是只读连接组（见 sqlite_mode.go）。
	walMode   bool
	readDB    *sql.DB
	readConns int
	readStats readStats
	// tempDir 是测试专用的临时库目录（见 memoryAsFile），Close 时删除；生产里恒为空。
	tempDir string

	// capsuleMem 是恢复胶囊提醒状态（冷却、稍后提醒）的内存部分：第一次用到时装载、改动后防抖落盘、Close 时落盘（见 capsule.go）。
	capsuleMem capsuleMem

	// launcherLimit 是终端启动预设数量安全阀的覆盖值（0 = 用 MaxTerminalLaunchers）：生产里恒为 0，只有测试会设，见 terminal_launchers.go。
	launcherLimit atomic.Int64
}

// memoryAsFile 为真时，New(":memory:") 改建一个临时文件库（并按只读连接组开启）。只有构建标签 rmfiledb 的测试文件会把它置真
// （见 filedb_testmode.go），生产二进制里它永远是 false：用来让整个测试套件在 WAL + 只读连接组下再跑一遍，覆盖面比单写几个新用例大得多。
var memoryAsFile = false

func New(dbPath string) (*Store, error) {
	tempDir := ""
	if dbPath == ":memory:" && memoryAsFile {
		dir, err := os.MkdirTemp("", "rm-filedb-")
		if err != nil {
			return nil, fmt.Errorf("创建临时库目录失败: %w", err)
		}
		tempDir = dir
		dbPath = filepath.Join(dir, "test.db")
	}
	if dbPath != ":memory:" {
		dir := filepath.Dir(dbPath)
		if dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, fmt.Errorf("failed to create database directory %s: %w", dir, err)
			}
		}
	}

	dsn := dbPath
	wantWAL := false
	if dbPath != ":memory:" {
		// 日志模式、同步级别与页缓存（见 sqlite_mode.go）。驱动只认连接串里的 _pragma=…（不认 _journal_mode / _busy_timeout 这类写法），
		// 新连接建立时自动执行，连接被回收重建也不会丢；忙等 5 秒是驱动自己的默认值。
		wantWAL = sqliteWALEnabled() || tempDir != "" // 测试专用的「内存库换文件库」一律走 WAL（见 memoryAsFile）
		dsn = pragmaDSN(dbPath, writerPragmas(wantWAL))
	}

	// 默认静默；只有设置了 RELAYMESH_SQL_TRACE（实验与排查用，见 sqltrace.go）才把每条 SQL 追加写入追踪文件。
	gormLogger := logger.Default.LogMode(logger.Silent)
	if p := os.Getenv(SQLTraceEnv); p != "" {
		tl, err := newSQLTraceLogger(p)
		if err != nil {
			return nil, fmt.Errorf("打开 SQL 追踪文件 %s 失败: %w", p, err)
		}
		gormLogger = tl
	}
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: gormLogger,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to open sqlite database: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("failed to get underlying sql.DB: %w", err)
	}
	// SQLite single-writer optimization
	sqlDB.SetMaxOpenConns(1)
	// 事务收尾保护（safetx.go，D-484）：COMMIT 因库被锁失败后不能把连接留在「事务进行中」。
	// 历史：2026-11-30 之前连接串里写的是 _journal_mode=WAL / _busy_timeout=5000，在 glebarez/go-sqlite 里并不生效（它只认 _pragma=...），
	// 实际一直是回滚日志模式；改成真正的 WAL 是 #346 / Q255 经用户批准的改动，开关与退回方式见 sqlite_mode.go。
	installSafePool(db, sqlDB)

	// 读回实际的日志模式（事实优先：请求了 WAL 不等于一定是 WAL，文件系统不支持共享内存时 SQLite 会退回原模式）。
	walActive := false
	if dbPath != ":memory:" {
		var journal string
		if err := db.Raw("PRAGMA journal_mode").Scan(&journal).Error; err != nil {
			log.Printf("[sqlite] 读取日志模式失败: %v", err)
		}
		walActive = strings.EqualFold(journal, "wal")
		if wantWAL && !walActive {
			log.Printf("[sqlite] 请求了 WAL 但实际日志模式是 %q：继续按该模式运行（只读连接组不会启用）", journal)
		} else {
			log.Printf("[sqlite] 日志模式 %s（%s=%q，同步级别 %s）", strings.ToLower(journal), SQLiteWALEnv, os.Getenv(SQLiteWALEnv), map[bool]string{true: "NORMAL", false: "FULL"}[walActive])
		}
	}

	if err := applySchema(db, dbPath, func() error {
		if err := db.AutoMigrate(
			&model.Task{},
			&model.Segment{},
			&model.Report{},
			&model.Feedback{},
			&model.FeedbackSession{},
			&model.SystemSetting{},
			&model.QueuedFeedback{},
			&model.WorkflowDraft{},
			&model.DraftImage{},
			&model.UserNorm{},
			&model.MCPCredential{},
			&model.OAuthClient{},
			&model.OAuthGrant{},
			&model.OAuthAccessToken{},
			&model.WorkflowPhaseState{},
			&model.WorkflowCheckpoint{},
			&model.WorkflowNote{},
			&model.WorkflowTrash{},
			&model.GroupTrash{},
			&model.PageDiagReport{},
			&model.TerminalHost{},
			&model.TerminalAuditLog{},
			&model.TerminalSession{},
			&model.TerminalRun{},
			&model.TerminalArchive{},
			&model.TerminalLostDismissal{},
			&model.SDKCurveBucket{},
			&model.WorkItem{},
			&model.WorkItemUpdate{},
			&model.WorkItemSession{},
			&model.WorkItemCounter{},
			&model.WorkBoardCounter{},
			&model.WorkItemAlias{},
			&model.WorkModule{},
			&model.ProjectDoc{},
			&model.ProjectDocRevision{},
			&model.ProjectDocCounter{},
			&model.Project{},
			&model.ProjectDir{},
			&model.ProjectModule{},
			&model.AuditEvent{},
			&model.ArtifactData{},
			&model.ArtifactComment{},
			&model.ACLGrant{},
			&model.ConfirmItem{},
			&model.ConfirmItemCounter{},
			&model.WorkflowMode{},
			&model.WorkflowPrompt{},
			&model.WorkflowPromptRevision{},
			&model.WorkflowHookSeen{},
			&model.AuthProfile{},
			&model.AgentIdentity{},
			&model.AgentSession{},
			&model.AgentEventRecord{},
			&model.ConversationRead{},
			&model.ConversationEvent{},
			&model.Conversation{},
			&model.ConversationMember{},
			&model.ChatMessage{},
			&model.WorkflowBranch{},
			&model.BranchParamEvent{},
			&model.ArchiveBaseline{},
			&model.SearchEntry{},
			&model.SearchStale{},
			&model.SearchState{},
			&model.EmbedCredential{},
			&model.EmbedUsage{},
			&model.EmbedProject{},
			&model.EmbedEntry{},
			&model.EmbedChunk{},
		); err != nil {
			return fmt.Errorf("failed to automigrate database tables: %w", err)
		}

		// 读放大治理的索引（read_indexes.go，#346 阶段 2）：纯新增，缺了才建；个别失败只影响速度，不挡启动。
		indexStart := time.Now()
		if created, failed := ensureReadIndexes(db); (created > 0 && dbPath != ":memory:") || failed > 0 {
			log.Printf("[read-index] 本次启动新建 %d 个读索引（失败 %d 个），用时 %s", created, failed, time.Since(indexStart).Round(time.Millisecond))
		}
		return nil
	}); err != nil {
		return nil, err
	}

	// 存量老数据自愈：自动为历史遗留的空 workflow_id 会话补齐规范的 wf-{id} 标识（如 sess-e61b8709 自动自愈为 wf-e61b8709）
	_ = db.Model(&model.FeedbackSession{}).
		Where("workflow_id IS NULL OR workflow_id = ''").
		Updates(map[string]interface{}{
			"workflow_id": gorm.Expr("'wf-' || replace(id, 'sess-', '')"),
		}).Error

	s := &Store{db: db, walMode: walActive, tempDir: tempDir}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if abs, err := filepath.Abs(filepath.Dir(dbPath)); err == nil {
			s.dataDir = abs
		}
	}
	s.initSearch(context.Background())
	_ = s.SeedBuiltinNorms(context.Background())
	// 内置规范只播种一次，改了出厂文案存量库不会跟着变：逐字还是出厂旧文的字段在这里刷新（#386，用户改过的不动）。
	if n, err := s.upgradeBuiltinNorms(context.Background()); err != nil {
		log.Printf("[norms] 刷新内置规范失败: %v", err)
	} else if n > 0 {
		log.Printf("[norms] 已把 %d 处仍是旧出厂文案的内置规范刷新为当前写法（用户改过的不动）", n)
	}
	_ = s.SeedDefaultAuthProfile(context.Background())
	if n, err := s.refreshLegacyAuthProfileRules(context.Background()); err != nil {
		log.Printf("[auth-profile] 刷新旧出厂规则失败: %v", err)
	} else if n > 0 {
		log.Printf("[auth-profile] 已把 %d 档仍是旧出厂文案的授权规则刷新为当前写法（不可逆操作发 L2 确认卡）", n)
	}
	s.migratePhasesV3(context.Background())
	s.migrateInstructionsTail(context.Background()) // 补齐存量服务指引的第 8、9 条（Q283）：只在启动时、只做一次
	_ = s.BackfillHiddenOAuthCredentialTokens(context.Background())
	s.BackfillDecisionConfirmItems(context.Background())
	// 给没有 board_key 的历史任务 / 规划节点补板（#175）：幂等，没有待补的行时只做两次计数查询。
	s.reconcileBoardsAtStartup(context.Background())
	// hook 最近出现的时间装回内存：重启（含热更新）后异步对话不必等 hook 再来一次才恢复（#103）。
	// 装不回来就退回「从头记」的旧行为（保守、不出错），所以不当成启动失败。
	_ = s.RestoreHookSeen(context.Background())
	// 追加的保留期装进内存（Q257 c）：之后每次查询只读这个原子值，不再为它读库。
	s.loadInboxRetention(context.Background())

	// 启动收尾：迁移、索引与种子数据都已经在写连接上做完，这之后才把事务之外的纯读分给只读连接组（默认不启用，见 sqlite_mode.go）。
	readConns := sqliteReadConns()
	if tempDir != "" && readConns == 0 { // 测试专用的「内存库换文件库」（memoryAsFile）：顺带开只读连接组
		readConns = 3
	}
	s.enableReadPool(dbPath, readConns)

	return s, nil
}

func (s *Store) DB() *gorm.DB {
	return s.db
}

// Close closes the underlying sql.DB connection.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	s.flushCapsuleOnClose() // 必须在库关闭之前：把还没落盘的提醒状态写出去
	s.StopSearchIndexer()
	if s.readDB != nil {
		_ = s.readDB.Close()
	}
	// WAL 模式下关库前把 WAL 写回库文件并清空：这样库文件自己是完整的（冷拷贝备份、回滚点不依赖旁边的 -wal 文件）。
	// 尽力而为：失败不挡关闭（下次打开时 SQLite 会自己恢复 WAL）。
	if s.walMode {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if busy, err := s.Checkpoint(ctx); err != nil {
			log.Printf("[sqlite] 关闭前的检查点失败: %v", err)
		} else if busy {
			log.Printf("[sqlite] 关闭前的检查点没能清空 WAL（有读者占着）；下次打开时恢复")
		}
		cancel()
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	err = sqlDB.Close()
	if s.tempDir != "" {
		_ = os.RemoveAll(s.tempDir)
	}
	return err
}

func (s *Store) WithTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.db.WithContext(ctx).Transaction(fn)
}
