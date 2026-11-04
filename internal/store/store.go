package store

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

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
}

func New(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		dir := filepath.Dir(dbPath)
		if dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, fmt.Errorf("failed to create database directory %s: %w", dir, err)
			}
		}
	}

	dsn := dbPath
	if dbPath != ":memory:" {
		dsn = fmt.Sprintf("%s?_journal_mode=WAL&_busy_timeout=5000", dbPath)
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
		return nil, fmt.Errorf("failed to automigrate database tables: %w", err)
	}

	// 存量老数据自愈：自动为历史遗留的空 workflow_id 会话补齐规范的 wf-{id} 标识（如 sess-e61b8709 自动自愈为 wf-e61b8709）
	_ = db.Model(&model.FeedbackSession{}).
		Where("workflow_id IS NULL OR workflow_id = ''").
		Updates(map[string]interface{}{
			"workflow_id": gorm.Expr("'wf-' || replace(id, 'sess-', '')"),
		}).Error

	s := &Store{db: db}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if abs, err := filepath.Abs(filepath.Dir(dbPath)); err == nil {
			s.dataDir = abs
		}
	}
	s.initSearch(context.Background())
	_ = s.SeedBuiltinNorms(context.Background())
	_ = s.SeedDefaultAuthProfile(context.Background())
	if n, err := s.refreshLegacyAuthProfileRules(context.Background()); err != nil {
		log.Printf("[auth-profile] 刷新旧出厂规则失败: %v", err)
	} else if n > 0 {
		log.Printf("[auth-profile] 已把 %d 档仍是旧出厂文案的授权规则刷新为当前写法（不可逆操作发 L2 确认卡）", n)
	}
	s.migratePhasesV3(context.Background())
	_ = s.BackfillHiddenOAuthCredentialTokens(context.Background())
	s.BackfillDecisionConfirmItems(context.Background())
	// 给没有 board_key 的历史任务 / 规划节点补板（#175）：幂等，没有待补的行时只做两次计数查询。
	s.reconcileBoardsAtStartup(context.Background())
	// hook 最近出现的时间装回内存：重启（含热更新）后异步对话不必等 hook 再来一次才恢复（#103）。
	// 装不回来就退回「从头记」的旧行为（保守、不出错），所以不当成启动失败。
	_ = s.RestoreHookSeen(context.Background())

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
	s.StopSearchIndexer()
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func (s *Store) WithTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.db.WithContext(ctx).Transaction(fn)
}
