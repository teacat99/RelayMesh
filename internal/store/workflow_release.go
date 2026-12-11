package store

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 工作流编号的「懒释放」（#322）。
//
// 规则：一个工作流编号同一时刻只属于一条没有归档的会话；归档的会话不占编号。
//
// 做法：编号上的会话全部归档之后，库里仍然是原编号，什么都不动（归档是可逆、可随时取消的，没必要提前改名）；
// 直到有人要用这个编号开一条新会话（智能体第一次用它汇报、网页上用它新建），才在「创建新会话」的同一个事务里，
// 把旧会话整体改名为「<原编号>.arch-<年月日-时分秒>」，腾出编号，并在旧会话的每一行里记下原编号（FeedbackSession.OriginalWorkflowID）。
//
// 哪些数据跟着旧会话走、哪些留在编号上：
//   - 跟着走（「会话级」数据，与回收站快照一致）：会话轮次、追加指令、阶段状态、检查点、备忘、草稿与草稿图片，
//     以及按编号命名的两个系统设置键（用户改过的会话名、固定的主机）；
//   - 留在编号上（「工作区级」数据）：任务、文档、确认卡、群聊成员关系、常驻规则、异步模式、智能体状态、终端关联等，
//     新会话沿用它们——它们属于这个编号所代表的工作，而不是某一次对话。
//
// 不变量：
//   - 改名与创建新会话在同一个事务里：要么旧会话整体搬走且新会话建好，要么什么都没动；
//   - 只腾「全部轮次都已归档」的编号；还有没归档的轮次，编号就是被占着的，调用方按原有的行为处理（智能体继续那条会话，网页新建报冲突）；
//   - 别的东西还指着这个编号时（仍在群聊里、有进行中的分支、有待答复的确认卡）不腾，明确报错并写明怎么办，绝不静默改指向；
//   - 新编号全库唯一（碰撞时自动加序号）；整个改名只动 workflow_id 一列（与可空的 original_workflow_id），不改轮次内容与时间。
const (
	// archivedWorkflowMarker 夹在原编号与时间之间，一眼能认出这是被腾走的归档会话。
	archivedWorkflowMarker = ".arch-"
	// workflowIDMaxLen 是 workflow_id 列的宽度；腾走后的新编号不超过它。
	workflowIDMaxLen = 128
	// releaseMaxAttempts 是新编号碰撞时最多试几个序号（实际上一秒内同一个编号被腾两次才会碰到）。
	releaseMaxAttempts = 50
)

// workflowSessionTables 是「跟着会话走」的七张表（会话级数据）：回收站删原行、编号懒释放改名、取消归档改回，用的是同一份清单。
// 以后新增了按编号存的会话级表，要同时加在这里与回收站快照的读写里；测试用「回收站原样恢复」与「释放后旧编号上一行不剩」互相对账。
func workflowSessionTables() []any {
	return []any{
		&model.FeedbackSession{}, &model.QueuedFeedback{}, &model.WorkflowPhaseState{}, &model.WorkflowCheckpoint{},
		&model.WorkflowNote{}, &model.WorkflowDraft{}, &model.DraftImage{},
	}
}

// workflowSessionSettingKeys 是按编号命名、跟着会话走的系统设置键（键前缀）。
func workflowSessionSettingKeys() []string {
	return []string{trashCustomTitleKey, WorkflowHostOverridePrefix}
}

// archivedWorkflowID 生成腾走后的新编号：<原编号>.arch-<时间>[-<序号>]。原编号太长时截断它，保证后缀完整、整体不超过列宽。
func archivedWorkflowID(base string, at time.Time, attempt int) string {
	suffix := archivedWorkflowMarker + at.Format("20060102-150405")
	if attempt > 0 {
		suffix += "-" + strconv.Itoa(attempt+1)
	}
	for room := workflowIDMaxLen - len(suffix); len(base) > room && base != ""; {
		_, size := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-size]
	}
	return base + suffix
}

// workflowIDInUseTx 判断一个编号在会话级的七张表与两个系统设置键里有没有任何痕迹（有就不能当作「空闲」）。
func workflowIDInUseTx(tx *gorm.DB, id string) (bool, error) {
	for _, m := range workflowSessionTables() {
		var n int64
		if err := tx.Model(m).Where("workflow_id = ?", id).Limit(1).Count(&n).Error; err != nil {
			return false, err
		}
		if n > 0 {
			return true, nil
		}
	}
	var n int64
	for _, prefix := range workflowSessionSettingKeys() {
		if err := tx.Model(&model.SystemSetting{}).Where("key = ?", prefix+id).Limit(1).Count(&n).Error; err != nil {
			return false, err
		}
		if n > 0 {
			return true, nil
		}
	}
	return false, nil
}

// moveWorkflowSessionDataTx 把一个编号名下的全部会话级数据改到另一个编号（目标编号必须空闲，调用方先用 workflowIDInUseTx 确认）。
// original 是写进会话行 original_workflow_id 的值：
//   - 腾走时：传 gorm.Expr（原来已有记号就保留最早的那个，没有才记下 from）；
//   - 改回时：传空串，清掉记号。
//
// 只用 UpdateColumn(s)：不动 updated_at（轮次的「最后更新」不能因为改了个名就变），也不触发模型钩子；
// 全文检索的脏标记由 GORM 回调照常记（按行指纹对账，workflow_id 变了指纹就变）。
func moveWorkflowSessionDataTx(tx *gorm.DB, from, to string, original any) error {
	if from == "" || to == "" || from == to {
		return NewInvalidInputError("改编号需要两个不同的非空编号")
	}
	for _, m := range workflowSessionTables() {
		var tbl *gorm.DB
		switch m.(type) {
		case *model.FeedbackSession:
			tbl = tx.Model(m).Where("workflow_id = ?", from).UpdateColumns(map[string]any{
				"workflow_id": to, "original_workflow_id": original,
			})
		default:
			tbl = tx.Model(m).Where("workflow_id = ?", from).UpdateColumn("workflow_id", to)
		}
		if tbl.Error != nil {
			return tbl.Error
		}
	}
	for _, prefix := range workflowSessionSettingKeys() {
		if err := tx.Model(&model.SystemSetting{}).Where("key = ?", prefix+from).UpdateColumn("key", prefix+to).Error; err != nil {
			return err
		}
	}
	return nil
}

// releaseArchivedWorkflowTx 在调用方的事务里腾出编号 wf：它上面只有已归档的会话时，把它们整体搬到新编号。
//
// 返回值：
//   - (nil, nil)：没有需要腾的（编号上还没有任何会话，或者还有没归档的轮次占着它）；
//   - (release, nil)：已腾出，wf 现在在会话级的表里一行不剩，可以用来建新会话；
//   - (nil, 冲突错误)：有归档的会话，但现在腾不了（别的东西还指着这个编号），错误里写明原因与办法。
func releaseArchivedWorkflowTx(tx *gorm.DB, wf string, now time.Time) (*model.WorkflowRelease, error) {
	wf = strings.TrimSpace(wf)
	if wf == "" {
		return nil, nil
	}
	var total, notArchived int64
	if err := tx.Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).Count(&total).Error; err != nil {
		return nil, err
	}
	if total == 0 {
		return nil, nil
	}
	if err := tx.Model(&model.FeedbackSession{}).Where("workflow_id = ? AND status <> ?", wf, trashArchivedStatus).Count(&notArchived).Error; err != nil {
		return nil, err
	}
	if notArchived > 0 {
		return nil, nil
	}

	blockers, err := workflowBindingBlockers(tx, wf, "用这个编号开新会话")
	if err != nil {
		return nil, err
	}
	if len(blockers) > 0 {
		return nil, NewConflictError(fmt.Sprintf(
			"编号 %q 上有一条已归档的会话；用这个编号开新会话，要先把它移走，但现在还不行：%s。处理之后再试，或者换一个编号。",
			wf, strings.Join(blockers, "；")), 0)
	}

	target := ""
	for attempt := 0; attempt < releaseMaxAttempts; attempt++ {
		candidate := archivedWorkflowID(wf, now, attempt)
		used, err := workflowIDInUseTx(tx, candidate)
		if err != nil {
			return nil, err
		}
		if !used {
			target = candidate
			break
		}
	}
	if target == "" {
		return nil, NewConflictError(fmt.Sprintf("编号 %q 上的已归档会话一时找不到可用的新编号，请稍后再试", wf), 0)
	}

	original := gorm.Expr("CASE WHEN IFNULL(original_workflow_id, '') = '' THEN ? ELSE original_workflow_id END", wf)
	if err := moveWorkflowSessionDataTx(tx, wf, target, original); err != nil {
		return nil, err
	}
	return &model.WorkflowRelease{WorkflowID: wf, MovedTo: target, Rounds: int(total)}, nil
}

// UnarchiveResult 是取消归档的结果。
type UnarchiveResult struct {
	// Session 是取消归档后该工作流最新的一轮（或被点名的那一轮）。
	Session *model.FeedbackSession
	// Notice 非空时是要告诉用户的说明：这条会话原来的编号被改回来了，或者原编号已被占用、改用现在的编号恢复。
	Notice string
	// WorkflowID 是恢复后这条会话用的编号。
	WorkflowID string
	// RenamedFrom 非空表示编号被改回了原编号：它是改之前（带 .arch- 后缀）的编号。
	RenamedFrom string
}

// originalWorkflowIDOf 读一个编号名下的会话行里记着的原编号（没有记号返回空串）。
func originalWorkflowIDOf(tx *gorm.DB, wf string) (string, error) {
	var origins []string
	if err := tx.Model(&model.FeedbackSession{}).
		Where("workflow_id = ? AND IFNULL(original_workflow_id, '') <> ''", wf).
		Order("created_at, id").Limit(1).
		Pluck("original_workflow_id", &origins).Error; err != nil {
		return "", err
	}
	if len(origins) == 0 {
		return "", nil
	}
	return strings.TrimSpace(origins[0]), nil
}

// unarchiveWorkflowTx 在事务里取消一个工作流的归档，并处理编号：
//  1. 这条会话从没被腾过（没有原编号记号）：只把已归档的轮次改回已完成；
//  2. 被腾过，原编号现在空闲：先整体改回原编号，再取消归档；
//  3. 被腾过，原编号已被另一条会话占用：不合并，就用现在的编号恢复，记号保留（等原编号空闲再取消归档一次时还能改回去）。
//
// 返回恢复后用的编号、RenamedFrom 与要告诉用户的说明。
func unarchiveWorkflowTx(tx *gorm.DB, wf string, now time.Time) (restored, renamedFrom, notice string, err error) {
	restored = wf
	orig, err := originalWorkflowIDOf(tx, wf)
	if err != nil {
		return "", "", "", err
	}
	if orig != "" && orig != wf {
		used, err := workflowIDInUseTx(tx, orig)
		if err != nil {
			return "", "", "", err
		}
		if !used {
			if err := moveWorkflowSessionDataTx(tx, wf, orig, ""); err != nil {
				return "", "", "", err
			}
			renamedFrom, restored = wf, orig
			notice = fmt.Sprintf("这条会话原来的编号是 %q，已按原编号恢复。", orig)
		} else {
			notice = fmt.Sprintf("这条会话原来的编号 %q 现在被另一条会话占用，所以用 %q 恢复（没有与那条合并）。", orig, wf)
		}
	}
	if err := tx.Model(&model.FeedbackSession{}).
		Where("workflow_id = ? AND status = ?", restored, trashArchivedStatus).
		Updates(map[string]any{"status": "completed", "updated_at": now}).Error; err != nil {
		return "", "", "", err
	}
	return restored, renamedFrom, notice, nil
}
