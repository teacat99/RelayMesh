package store

import (
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 读放大治理的索引清单（#346 阶段 2，2026-11-30）。
//
// 为什么要这一批：生产库里 queued_feedbacks / feedback_sessions 这些表「一行几 KB」（正文、回复、图片元数据都在行里），
// 最大的工作流有 4 千到 1 万多行。只要一条查询的筛选或排序用不上索引，SQLite 就把整个工作流的行逐行读出来再判断——
// 打开一次页面，侧栏、聊天流、收件箱、任务板、分支动态这十几个请求加起来，从库文件读了 240～325 MB（实测，/proc/<pid>/io 的 rchar）。
// 生产机只有 1.75 GB 内存、页缓存常被挤掉，这些读最终是读盘；库又只有一个连接，一条冷读的慢查询会把后面所有请求堵住，
// 这就是「访问很卡」的主因（阶段 1 只治了收件箱热点计数，见 model.QueuedFeedback 上的三个部分索引）。
//
// 做法：每一条重查询配一个刚好够它用的索引——优先「覆盖索引」（只读索引页、不翻行）与「部分索引」（只含少数命中的行），
// 让几十毫秒的整工作流扫描变成几十微秒的索引查找。清单里的每一项都对应一类真实语句（见各条注释），守卫测试
// （read_indexes_test.go、internal/api 的 page_open_plan_test.go）会钉住「这些语句必须走这些索引」。
//
// 兼容性：全部是纯新增的索引，不改表、不改列；旧版本二进制照常读写这些表（多出来的索引只是写入时多维护几行），
// 回滚不需要动库、不需要 --restore-db。启动时 CREATE INDEX IF NOT EXISTS：已存在则跳过，缺了才建（几十 MB 的表建一个索引是秒级）。
//
// 修改规则：索引的「定义」变了（表达式、列、WHERE）应该同时改名（加 _v2 之类）。ensureReadIndexes 会比对库里已有同名索引的定义，
// 不一致就重建，作为最后一道保险；但那会在启动时多花一次建索引的时间，所以别依赖它。

// readIndex 是一条索引的名字、所属表与建索引语句。
type readIndex struct {
	Name  string
	Table string
	DDL   string
}

// readIndexes 是清单，按表分组（同一张表的索引挨着建，表页在系统缓存里是热的）。
// 语句里的表达式一律引用查询那边用的同一个常量（notNoticeSQL / replyTimeSQL），
// 保证「索引上的表达式」与「查询里的表达式」逐字一致——SQLite 只有在两者一致时才会用表达式索引与部分索引。
var readIndexes = []readIndex{
	// ---- queued_feedbacks（追加指令 / 收件箱 / 分支消息）----
	{
		// 「你撤回了一条消息」的聊天系统行（StreamRetractions）：按撤回时刻倒序取一页，只读撤回过的那几行。
		Name: "idx_qf_revoked", Table: "queued_feedbacks",
		DDL: "CREATE INDEX IF NOT EXISTS idx_qf_revoked ON queued_feedbacks(workflow_id, updated_at, id) WHERE status = 'revoked'",
	},
	{
		// 排队中（status = 'pending'）的行：整张表只有十几行，部分索引只含它们。列是 (工作流, 状态, 创建时间, 主键)，比 idx_qf_wf_created 多一个等值列，
		// SQLite 在没有统计信息时按「用得上的条件数」估行数，所以它严格优先选这条（#351）：
		//   - 收件箱概况里的「已送达未确认」计数（delivered_at IS NOT NULL 对 idx_qf_pending 只是一个不缩小估计的范围条件，
		//     之前输给 idx_qf_wf_created，每条 hook 要翻几 MB 的行，占生产读盘量的 30%）；
		//   - 排队行的整体列表 / 待告知撤回的列表（ORDER BY created_at, id）：这个索引本身有序，不必再借 idx_qf_wf_created 的顺序，
		//     不会整个工作流逐行翻（单次最大 43 MB）；
		//   - 未读列表 / 回执提示 / 读走排队行等带 status = 'pending' 的语句。
		Name: "idx_qf_pending_ordered", Table: "queued_feedbacks",
		DDL: "CREATE INDEX IF NOT EXISTS idx_qf_pending_ordered ON queued_feedbacks(workflow_id, status, created_at, id) WHERE status = 'pending'",
	},
	{
		// 已撤回（status = 'revoked'）的行：整张表一百多行。读收件箱时要列出「读到或被提醒过之后撤回、还没告诉智能体」的撤回行，
		// 语句带 ORDER BY created_at, id——有序的 idx_qf_wf_created 让 SQLite 省掉那次排序，于是它把整个工作流的行逐行翻出来
		// 再筛（单次最大 43 MB，InboxRead 每次一条）。这个部分索引自己有序、又多一个等值列（同 idx_qf_pending_ordered 的道理），
		// 计划稳定落在它上面，只读撤回过的那几行。
		Name: "idx_qf_revoked_ordered", Table: "queued_feedbacks",
		DDL: "CREATE INDEX IF NOT EXISTS idx_qf_revoked_ordered ON queued_feedbacks(workflow_id, status, created_at, id) WHERE status = 'revoked'",
	},
	{
		// 「待告知撤回」的计数（InboxSummary，每条 hook 一次）：条件里的 delivered_at / retracted_at / retract_noticed_at 都放进索引，
		// 计数只读索引页、不翻行（idx_qf_retract_pending 只有 retract_noticed_at，其余两个条件得回表；有撤回历史的工作流每次要翻几百 KB）。
		// 末尾多放一列 status：Hub 内嵌的 SQLite 是 3.41，查询里的 status = 'revoked' 即使被部分索引的 WHERE 蕴含，3.41 仍算「用到了 status 列」，
		// 不放进索引就不是覆盖索引（系统自带的 3.46 则不需要，用 Python 重放量出来的读量会比 Hub 实际的好看，别被它骗了）。
		Name: "idx_qf_retract_cover", Table: "queued_feedbacks",
		DDL: "CREATE INDEX IF NOT EXISTS idx_qf_retract_cover ON queued_feedbacks(workflow_id, retract_noticed_at, delivered_at, retracted_at, status) WHERE status = 'revoked'",
	},
	{
		// 「人工追加」（kind 为空或不是系统投递的种类，筛选条件见 visibleKindSQL）：收件箱列表（ListInboxItems）、聊天流里的追加（StreamInbox）、
		// 会话摘要的最后一条消息都按创建时间倒序取最近若干条。生产库里这类行只占 3%，其余 97% 是分支消息 / 群聊 @ / 确认项答复，
		// 没有它时 SQLite 借 idx_qf_wf_created 的顺序把整个工作流的行逐行翻出来再筛（单次最大 34 MB，占生产读盘量的四分之一）。
		// 部分索引的 WHERE 必须与查询里的条件逐字一致，所以这里直接引用 visibleKindSQL（查询那边用的同一个常量）。
		Name: "idx_qf_visible", Table: "queued_feedbacks",
		DDL: "CREATE INDEX IF NOT EXISTS idx_qf_visible ON queued_feedbacks(workflow_id, created_at, id) WHERE " + visibleKindSQL,
	},
	{
		// 被「秒回」并进某几轮汇报的追加（StreamMergedInbox，origin_ref = s:<会话编号>）：按来源会话精确取，不再翻整个工作流。
		Name: "idx_qf_origin", Table: "queued_feedbacks",
		DDL: "CREATE INDEX IF NOT EXISTS idx_qf_origin ON queued_feedbacks(workflow_id, origin_ref)",
	},
	{
		// 分支动态（branch-feed）与会话间消息：kind='branch' 的行占比很小，部分索引只含它们。
		Name: "idx_qf_branch", Table: "queued_feedbacks",
		DDL: "CREATE INDEX IF NOT EXISTS idx_qf_branch ON queued_feedbacks(workflow_id, created_at, id) WHERE kind = 'branch'",
	},
	{
		Name: "idx_qf_branch_actor", Table: "queued_feedbacks",
		DDL: "CREATE INDEX IF NOT EXISTS idx_qf_branch_actor ON queued_feedbacks(actor, created_at, id) WHERE kind = 'branch'",
	},

	// ---- feedback_sessions（汇报 / 回复 / 进度气泡）----
	{
		// 聊天流里「你的回复」（StreamReplies）：按回复时刻（replyTimeSQL）倒序翻页；表达式索引，查询里的表达式必须与它逐字一致。
		Name: "idx_fs_wf_reply", Table: "feedback_sessions",
		DDL: "CREATE INDEX IF NOT EXISTS idx_fs_wf_reply ON feedback_sessions(workflow_id, " + replyTimeSQL + ", id) WHERE " + notNoticeSQL,
	},
	{
		// 聊天流里的汇报（StreamReports）、侧栏「最近一条常规会话」：常规会话（非 notice）按创建时间倒序翻页，不翻进度气泡。
		Name: "idx_fs_wf_nonnotice", Table: "feedback_sessions",
		DDL: "CREATE INDEX IF NOT EXISTS idx_fs_wf_nonnotice ON feedback_sessions(workflow_id, created_at, id) WHERE " + notNoticeSQL,
	},
	{
		// 聊天里的「等待超时 / 已取消」系统行（StreamEndings）：只含这两种终态的行。
		Name: "idx_fs_wf_term", Table: "feedback_sessions",
		DDL: "CREATE INDEX IF NOT EXISTS idx_fs_wf_term ON feedback_sessions(workflow_id, updated_at, id) WHERE status IN ('timeout', 'cancelled')",
	},
	{
		// 按工作流 + 状态查（待答会话、各状态计数）。
		Name: "idx_fs_wf_status", Table: "feedback_sessions",
		DDL: "CREATE INDEX IF NOT EXISTS idx_fs_wf_status ON feedback_sessions(workflow_id, status, updated_at, id)",
	},
	{
		// 「这个工作流现在有没有待答会话」：每次打开收件箱 / 每条 hook 都要问，几乎总是没有；只含 pending 的行，查一次读 0 行。
		Name: "idx_fs_wf_pending", Table: "feedback_sessions",
		DDL: "CREATE INDEX IF NOT EXISTS idx_fs_wf_pending ON feedback_sessions(workflow_id, created_at, id) WHERE status = 'pending'",
	},
	{
		// 侧栏徽标「未确认的重要进度」（按工作流分组计数）：只含 key 级别且没确认的 notice，计数只读索引页。
		Name: "idx_fs_notice_key", Table: "feedback_sessions",
		// 条件的字面量引用 unackedKeyNoticeSQL 用的同一批常量；查询里额外的 status <> 'archived' 直接从索引列里判断。
		DDL: "CREATE INDEX IF NOT EXISTS idx_fs_notice_key ON feedback_sessions(workflow_id, status) WHERE kind = '" + model.FeedbackKindNotice +
			"' AND notice_level = '" + model.FeedbackNoticeLevelKey + "' AND acked_at IS NULL",
	},
	{
		// 「已确认、智能体还没被告知」的重点通知确认（#377，ClaimKeyNoticeAcks / HasUntoldKeyNoticeAcks）：异步会话的每条回执都要探测一次，
		// 部分索引只含这类行，几乎总是空的，探测只读几个索引页。列是 (工作流, 确认时间)：新鲜期是 acked_at 上的范围条件，认领按它排序。
		// 条件的字面量引用 untoldKeyAckSQL 用的同一批常量。注意：条件里的 ack_told_at 是后加的列，建索引一定在 AutoMigrate 之后（store.New 里的顺序）。
		Name: "idx_fs_key_ack_untold", Table: "feedback_sessions",
		DDL: "CREATE INDEX IF NOT EXISTS idx_fs_key_ack_untold ON feedback_sessions(workflow_id, acked_at) WHERE " + untoldKeyAckSQL,
	},

	// ---- confirm_items（确认项）----
	{
		// 聊天流里已答 / 已忽略的确认卡：按答复时刻倒序翻页。
		Name: "idx_ci_wf_answered", Table: "confirm_items",
		DDL: "CREATE INDEX IF NOT EXISTS idx_ci_wf_answered ON confirm_items(workflow_id, COALESCE(answered_at, updated_at), id) WHERE status IN ('answered', 'dismissed')",
	},
	{
		// 按类别（ask / plan）取确认项。
		Name: "idx_ci_wf_kind", Table: "confirm_items",
		DDL: "CREATE INDEX IF NOT EXISTS idx_ci_wf_kind ON confirm_items(workflow_id, kind, created_at, id)",
	},

	// ---- work_items / work_item_updates（任务板）----
	{
		// 任务进展流（work-updates、聊天里的任务进展气泡）：连接任务后按「智能体写的进展」筛，不再逐个任务翻全部进展。
		Name: "idx_wiu_item_actor", Table: "work_item_updates",
		DDL: "CREATE INDEX IF NOT EXISTS idx_wiu_item_actor ON work_item_updates(work_item_id, actor_kind, created_at)",
	},
	{
		// 「最近更新的 N 个任务」（不分板）：顺着索引读 N 行，不整表排序。
		Name: "idx_wi_updated", Table: "work_items",
		DDL: "CREATE INDEX IF NOT EXISTS idx_wi_updated ON work_items(updated_at, id)",
	},
	{
		// 全表任务摘要（工作流 / 板 / 状态 / 更新时间四列）：覆盖索引，不翻带大段描述的任务行。
		Name: "idx_wi_digest", Table: "work_items",
		DDL: "CREATE INDEX IF NOT EXISTS idx_wi_digest ON work_items(workflow_id, board_key, state, updated_at)",
	},
	{
		// 「挡着某个会话收尾的任务」（收尾门，条件见 gateWhere）：回执头与每条 hook 都要数一次、列一次（gateTasks / openTaskCounts），
		// 待办 / 进行中 / 验证中的任务只有一百来个，但原来要把它们的整行（带大段描述）翻出来逐个判断归属（每次约 250 KB，每条语句）。
		// 这条覆盖索引把判断归属用到的列（承接者、创建会话、派发者、认领状态）和要取的列（序号、标题）都放进去，只读索引页。
		Name: "idx_wi_attention", Table: "work_items",
		DDL: "CREATE INDEX IF NOT EXISTS idx_wi_attention ON work_items(state, assignee_workflow_id, workflow_id, claim_state, assigned_by_workflow_id, seq, title)",
	},
	{
		// 「某张板上这几个序号的任务」（依赖 / 调度查询：board_key = ? AND seq IN (…)）。库里已有 (board_key, seq) 的唯一部分索引
		// ux_work_item_board_seq，但它带 WHERE board_key <> ''，而查询里 board_key 是绑定参数，SQLite 证明不了「参数 <> ''」，用不上它，
		// 只好退到 idx_work_items_board 把整张板的任务行（每行带大段描述）逐行读出来再比序号（实测一次 7 MB）。
		// 这条非部分的 (board_key, seq, state) 同时覆盖「只要 seq、state」的几处查询，只读索引页。
		Name: "idx_wi_board_seq", Table: "work_items",
		DDL: "CREATE INDEX IF NOT EXISTS idx_wi_board_seq ON work_items(board_key, seq, state)",
	},

	// ---- 其他 ----
	{
		// 终端启动器取「某个令牌 + 线程最近一次运行」。
		Name: "idx_tr_cred_thread", Table: "terminal_runs",
		DDL: "CREATE INDEX IF NOT EXISTS idx_tr_cred_thread ON terminal_runs(credential_name, thread, id)",
	},
	{
		// 「最新一版恢复胶囊」：ORDER BY revision DESC LIMIT 1，只读 1 行（每行带整份胶囊 JSON，几十 KB）。
		Name: "idx_wc_wf_rev", Table: "workflow_checkpoints",
		DDL: "CREATE INDEX IF NOT EXISTS idx_wc_wf_rev ON workflow_checkpoints(workflow_id, revision, id)",
	},
	{
		// 文档库首页的「每个工作流有几篇、最近更新时间」分组统计：覆盖索引，不翻带正文的文档行。
		Name: "idx_pd_digest", Table: "project_docs",
		DDL: "CREATE INDEX IF NOT EXISTS idx_pd_digest ON project_docs(deleted_at, workflow_id, status, updated_at)",
	},
}

// SQLiteCacheEnv 调整 SQLite 页缓存大小（单位 KiB）。不设 = 沿用 SQLite 默认（约 2 MiB）。
//
// 默认页缓存只有 2 MiB，而一次页面打开要翻的索引页与热点行页远不止这些：缓存装不下，同一批页在一个请求里被反复 pread
// （加了读索引之后一次页面打开仍有几十 MB 的读，其中不少是同一批页的重复读取）。调大后热点页留在进程内，
// 省掉系统调用与页缓存拷贝，也省得生产机内存紧时被系统页缓存挤掉后读盘。
const SQLiteCacheEnv = "RELAYMESH_SQLITE_CACHE_KB"

// sqliteCacheKB 读 SQLiteCacheEnv：非正数或解析失败按「不设」处理，上限 512 MiB 防止手滑。
func sqliteCacheKB() int {
	v := strings.TrimSpace(os.Getenv(SQLiteCacheEnv))
	if v == "" {
		return defaultSQLiteCacheKB
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	if n > 512*1024 {
		n = 512 * 1024
	}
	return n
}

// defaultSQLiteCacheKB 是不设环境变量时的页缓存大小（KiB）；0 = 沿用 SQLite 默认。
// 16 MiB：用 11-30 生产库副本实测，加了读索引之后一次页面打开的重复读取从约 81 MB 降到约 36 MB（64 MiB 则降到几乎为 0，
// 但进程常驻内存多出 100 MB 以上，生产机只有 1.75 GB，不值得）；这一档只多占约 30 MB。
var defaultSQLiteCacheKB = 16 * 1024

var (
	reDDLIfNotExists = regexp.MustCompile(`(?i)\bif\s+not\s+exists\s+`)
	reDDLSpaces      = regexp.MustCompile(`\s+`)
)

// normalizeIndexDDL 把建索引语句压成可比较的形式：SQLite 存进 sqlite_master 的文本不带 IF NOT EXISTS，空白也可能不同。
func normalizeIndexDDL(ddl string) string {
	ddl = reDDLIfNotExists.ReplaceAllString(ddl, "")
	ddl = reDDLSpaces.ReplaceAllString(strings.TrimSpace(ddl), " ")
	return strings.ToLower(ddl)
}

// ensureReadIndexes 建齐 readIndexes 清单里的索引：缺了就建；已有同名但定义不同的（代码改了定义却忘了改名）先删后建。
// 返回新建（含重建）的个数与失败的个数。
//
// 单个索引失败只记日志、不让启动失败：索引只影响速度，不影响正确性；磁盘写满之类的问题会在别处暴露得更明显。
// 失败后继续尝试后面的索引。
func ensureReadIndexes(db *gorm.DB) (created, failed int) {
	for _, ix := range readIndexes {
		var have string
		if err := db.Raw("SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'index' AND name = ?", ix.Name).Scan(&have).Error; err != nil {
			log.Printf("[read-index] 读取索引 %s 的现有定义失败: %v", ix.Name, err)
			failed++
			continue
		}
		switch {
		case have == "":
			// 缺：下面建。
		case normalizeIndexDDL(have) == normalizeIndexDDL(ix.DDL):
			continue // 已是最新定义
		default:
			log.Printf("[read-index] 索引 %s 的定义与代码不一致，重建（旧定义: %s）", ix.Name, have)
			if err := db.Exec("DROP INDEX IF EXISTS " + ix.Name).Error; err != nil {
				log.Printf("[read-index] 删除旧索引 %s 失败: %v", ix.Name, err)
				failed++
				continue
			}
		}
		start := time.Now()
		if err := db.Exec(ix.DDL).Error; err != nil {
			log.Printf("[read-index] 创建索引 %s 失败: %v", ix.Name, err)
			failed++
			continue
		}
		created++
		if d := time.Since(start); d >= time.Second {
			log.Printf("[read-index] 已创建索引 %s（%s），用时 %s", ix.Name, ix.Table, d.Round(time.Millisecond))
		}
	}
	return created, failed
}
