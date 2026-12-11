package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 分支任务板模式（#379）的预检与应用。
//
// 板怎么解析在 board.go（explicitBoardOn 是第 0 条规则）；这个文件放「切换」的流程：用户在分支的任务页选「继承主会话任务板 / 独立任务板」，
// 服务端先给出预检（只读），再在**一个事务里复查并执行**——切换那一刻独立板上的内容要么并入主会话的板、要么被永久删除、要么本来就是空的，
// 才改 board_mode 这一列，所以显式模式不会让任何任务静默换板。
//
// 范围刻意收窄：只处理「分支自己的独立板（w:<工作流编号>）」这一张板——项目板是共享的，绝不拿来合并或删除；
// 分支现在落在第三张板（别的项目板、别人的独立板）上时拒绝切到继承并说明原因。
// 合并只有「分支独立板 → 主会话现在的板」这一条路径，不是通用并板（#175 的显式并板另有设计稿，那一块仍然没有实现）。
// 这些操作只对网页开放（REST），不开放给 MCP：删除业务数据只能由人触发。

// 预检里 Choices 的取值，也是应用时 BoardModeInput.Content 的取值。
const (
	BoardContentMerge  = "merge"
	BoardContentDelete = "delete"
)

// BoardModeAutoName 是「自动」在接口里的写法（库里存空串，接口里空串容易和「没带」混淆，所以必须写 auto）。
const BoardModeAutoName = "auto"

// 分支现在实际用的板与主会话的关系（BoardModeView.Effective）。
const (
	BoardEffectiveInherit = "inherit" // 与主会话同一张板
	BoardEffectiveOwn     = "own"     // 自己的独立板
	BoardEffectiveOther   = "other"   // 别的板（名下任务钉在那里，或目录登记在别的项目）
)

// boardModeSamples 是预检里最多列出几条任务给人看。
const boardModeSamples = 5

// boardAuditSeqs 是审计里最多记几个新旧序号对（只记数字，不记标题与正文）。
const boardAuditSeqs = 40

// ParseBoardModeName 把接口里的 mode 写法（auto / inherit / own）换成库里的取值；不认识的返回 ok=false。
func ParseBoardModeName(s string) (mode string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case BoardModeAutoName:
		return model.BoardModeAuto, true
	case model.BoardModeInherit:
		return model.BoardModeInherit, true
	case model.BoardModeOwn:
		return model.BoardModeOwn, true
	}
	return "", false
}

// boardModeName 是库里的取值在接口里的写法。
func boardModeName(mode string) string {
	if mode == model.BoardModeAuto {
		return BoardModeAutoName
	}
	return mode
}

// BoardModeItemRef 是预检里列给人看的一条任务。
type BoardModeItemRef struct {
	Seq   int    `json:"seq"`
	Title string `json:"title"`
	State string `json:"state"`
}

// BoardModeView 是网页「任务板」开关的现状。不是分支时只有 workflow_id 与 is_branch=false，界面据此不显示开关。
type BoardModeView struct {
	WorkflowID string `json:"workflow_id"`
	IsBranch   bool   `json:"is_branch"`
	// Active 是关系还生效；已结束的关系不能再改模式。
	Active      bool   `json:"active"`
	Parent      string `json:"parent,omitempty"`
	ParentTitle string `json:"parent_title,omitempty"`
	// Mode 是关系上存的取值：auto / inherit / own。
	Mode string `json:"mode"`
	// Effective 是现在实际的形态（BoardEffective*）：与主会话同板 / 自己的独立板 / 别的板。
	Effective      string `json:"effective,omitempty"`
	BoardKey       string `json:"board_key,omitempty"`
	ParentBoardKey string `json:"parent_board_key,omitempty"`
	OwnBoardKey    string `json:"own_board_key,omitempty"`
	// WhyCode / Why 是归板原因（与 board_why 同源的一句话事实）。
	WhyCode string `json:"why_code,omitempty"`
	Why     string `json:"why,omitempty"`
	// Switchable 说明现在能不能切换；不能时 Reason 写明原因。
	Switchable bool   `json:"switchable"`
	Reason     string `json:"reason,omitempty"`
}

// BoardModePlan 是切换前的预检（只读）：现在在哪张板、切完在哪张板、独立板上有什么、要不要选合并 / 删除、还会连带发生什么。
type BoardModePlan struct {
	WorkflowID string `json:"workflow_id"`
	Parent     string `json:"parent"`
	// Target 是要切到的模式（auto / inherit / own），Mode 是现在存的。Same = 已经是这个模式，应用时什么都不做。
	Target string `json:"target"`
	Mode   string `json:"mode"`
	Same   bool   `json:"same"`
	// FromBoard 是现在用的板；ToBoard 是切完用的板（切到 auto 时按原有规则解析，这里为空）。
	FromBoard   string `json:"from_board"`
	ToBoard     string `json:"to_board,omitempty"`
	ParentBoard string `json:"parent_board"`
	OwnBoard    string `json:"own_board"`
	// Blocked 非空 = 不能切，值是原因。
	Blocked string `json:"blocked,omitempty"`

	// 切到 inherit 且现在用的是自己的独立板：独立板上的内容。Choices 非空 = 必须二选一（合并 / 删除）；空 = 不用选。
	Items     int                `json:"items"`
	OpenItems int                `json:"open_items"`
	Modules   int                `json:"modules"`
	Samples   []BoardModeItemRef `json:"samples,omitempty"`
	Choices   []string           `json:"choices,omitempty"`
	// MergeBlocked 非空 = 合并放不下（规划树超出上限）：原因；这时只能选删除或取消。
	MergeBlocked string `json:"merge_blocked,omitempty"`

	// 切到 own：主会话派给它、还没交付的任务会退回主会话；它在原来那张板上建的任务留在原处，不带走。
	ReturnTasks int `json:"return_tasks"`
	LeftBehind  int `json:"left_behind"`
}

// BoardModeExpect 是用户在预检里看到的数量；应用时与现状不符就拒绝（弹窗期间智能体可能又建了任务）。
type BoardModeExpect struct {
	Items   int `json:"items"`
	Modules int `json:"modules"`
}

// BoardModeInput 是应用一次切换的入参。
type BoardModeInput struct {
	WorkflowID string
	// Mode 是库里的取值（空串 = 自动），接口层用 ParseBoardModeName 换好再传。
	Mode string
	// Content 在切到 inherit 且独立板上有内容时必填：merge 或 delete。
	Content string
	// Confirm 在 Content = delete 时必须是 "delete"（第二道确认的凭证）。
	Confirm string
	// Expect 是预检时看到的数量，有内容要处理时必填。
	Expect *BoardModeExpect
	// By 是操作者（model.BranchCreatedByHuman 等），决定审计与时间线上的主体。
	By string
}

// BoardRenumber 是合并时一条任务的新旧序号。
type BoardRenumber struct {
	OldSeq int `json:"old_seq"`
	NewSeq int `json:"new_seq"`
}

// BoardModeResult 是应用的结果。
type BoardModeResult struct {
	Changed bool                 `json:"changed"`
	Branch  model.WorkflowBranch `json:"-"`
	Plan    *BoardModePlan       `json:"plan"`
	// Content 是这次处理独立板内容的方式（merge / delete），没有内容要处理时为空。
	Content string `json:"content,omitempty"`
	// 合并：并入的任务数、新建的规划节点数、复用目标板已有节点的数量、被丢弃的失效前置数、新旧序号。
	MergedItems    int             `json:"merged_items,omitempty"`
	MergedModules  int             `json:"merged_modules,omitempty"`
	DroppedBlocked int             `json:"dropped_blockers,omitempty"`
	Renumbered     []BoardRenumber `json:"renumbered,omitempty"`
	// 删除：删掉的任务与规划节点数。
	DeletedItems   int `json:"deleted_items,omitempty"`
	DeletedModules int `json:"deleted_modules,omitempty"`
	// Returned 是切到 own 时退回主会话的任务序号。
	Returned []int `json:"returned_tasks,omitempty"`
}

// BoardModeOf 返回工作流的任务板模式现状（网页开关用）。不是分支时 IsBranch=false，不是错误。
func (s *Store) BoardModeOf(ctx context.Context, workflowID string) (*BoardModeView, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil, NewInvalidInputError("workflow_id 不能为空")
	}
	v := &BoardModeView{WorkflowID: wf, Mode: BoardModeAutoName}
	rel, err := s.BranchOf(ctx, wf)
	if err != nil {
		return nil, err
	}
	if rel == nil {
		return v, nil
	}
	v.IsBranch, v.Active = true, rel.Active()
	v.Parent, v.ParentTitle = rel.ParentWorkflowID, s.WorkflowTitleOf(ctx, rel.ParentWorkflowID)
	v.Mode = boardModeName(rel.BoardMode)
	if v.BoardKey, err = boardKeyOn(ctx, s.db, wf); err != nil {
		return nil, err
	}
	if v.ParentBoardKey, err = boardKeyOn(ctx, s.db, rel.ParentWorkflowID); err != nil {
		return nil, err
	}
	v.OwnBoardKey = WorkflowBoardKey(wf)
	switch v.BoardKey {
	case v.ParentBoardKey:
		v.Effective = BoardEffectiveInherit
	case v.OwnBoardKey:
		v.Effective = BoardEffectiveOwn
	default:
		v.Effective = BoardEffectiveOther
	}
	if why, err := boardWhyOn(ctx, s.db, wf); err == nil {
		v.WhyCode, v.Why = why.Code, why.Text("这个分支")
	}
	v.Switchable = v.Active
	if !v.Active {
		v.Reason = boardModeClosedMessage
	}
	return v, nil
}

const boardModeClosedMessage = "分支关系已经结束，不能再改任务板模式；结束后它的任务板按名下已有的任务沿用原来的"

// PlanBoardMode 只读地预检「把分支的任务板模式切到 mode」：不写任何表。
// 不是分支返回 NotFound，关系已结束返回 InvalidInput；「切不了」的情形（Blocked）不是错误，由调用方展示原因。
func (s *Store) PlanBoardMode(ctx context.Context, workflowID, mode string) (*BoardModePlan, error) {
	plan, _, err := planBoardModeOn(ctx, s.db, workflowID, mode)
	return plan, err
}

// planBoardModeOn 是预检的核心，可以在事务句柄上调用（ApplyBoardMode 在事务里复查用同一份）。
func planBoardModeOn(ctx context.Context, db *gorm.DB, workflowID, mode string) (*BoardModePlan, *model.WorkflowBranch, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil, nil, NewInvalidInputError("workflow_id 不能为空")
	}
	if !model.ValidBoardMode(mode) {
		return nil, nil, NewInvalidInputError("任务板模式只能是 auto、inherit 或 own")
	}
	var rels []model.WorkflowBranch
	if err := db.WithContext(ctx).Where("branch_workflow_id = ?", wf).Limit(1).Find(&rels).Error; err != nil {
		return nil, nil, err
	}
	if len(rels) == 0 {
		return nil, nil, NewNotFoundError(fmt.Sprintf("工作流 %q 不是任何会话的分支，没有任务板模式可选", wf))
	}
	rel := rels[0]
	if !rel.Active() {
		return nil, nil, NewInvalidInputError(boardModeClosedMessage)
	}
	cur, err := boardKeyOn(ctx, db, wf)
	if err != nil {
		return nil, nil, err
	}
	parentBoard, err := boardKeyOn(ctx, db, rel.ParentWorkflowID)
	if err != nil {
		return nil, nil, err
	}
	own := WorkflowBoardKey(wf)
	plan := &BoardModePlan{
		WorkflowID: wf, Parent: rel.ParentWorkflowID, Target: boardModeName(mode), Mode: boardModeName(rel.BoardMode),
		Same: rel.BoardMode == mode, FromBoard: cur, ParentBoard: parentBoard, OwnBoard: own,
	}
	switch mode {
	case model.BoardModeOwn:
		plan.ToBoard = own
		if cur != own {
			if err := fillOwnSwitchFacts(db.WithContext(ctx), plan, wf, rel.ParentWorkflowID, cur); err != nil {
				return nil, nil, err
			}
		}
	case model.BoardModeInherit:
		plan.ToBoard = parentBoard
		switch {
		case cur == parentBoard:
			// 已经与主会话同板：只改列，没有内容要处理。
		case cur == own:
			if err := fillOwnBoardContent(db.WithContext(ctx), plan, own, parentBoard); err != nil {
				return nil, nil, err
			}
		default:
			plan.Blocked = fmt.Sprintf("分支现在用的是%s，既不是它自己的独立任务板，也不是主会话的板（%s）：只有自己的独立板上的内容才能合并或删除，"+
				"项目任务板是共享的，不能拿来一键处理。需要先让它回到自己的独立板，或由用户在项目页处理目录登记", boardLabelOn(db.WithContext(ctx), cur), boardLabelOn(db.WithContext(ctx), parentBoard))
		}
	}
	return plan, &rel, nil
}

// boardLabelOn 把板说成人话：项目板写项目名，独立板写所属的工作流。
func boardLabelOn(db *gorm.DB, key string) string {
	if pid, wf, ok := ParseBoardKey(key); ok {
		if pid != 0 {
			var slugs []string
			if err := db.Model(&model.Project{}).Where("id = ?", pid).Limit(1).Pluck("slug", &slugs).Error; err == nil && len(slugs) > 0 {
				return "项目 " + slugs[0] + " 的任务板"
			}
			return "项目任务板（" + key + "）"
		}
		return "工作流 " + wf + " 的独立任务板"
	}
	return "任务板 " + key
}

// fillOwnSwitchFacts 补全「切到独立板」会连带发生的两件事：主会话派给它还没交付的任务退回主会话；它在原来那张板上建的任务留在原处。
func fillOwnSwitchFacts(db *gorm.DB, plan *BoardModePlan, wf, parent, cur string) error {
	var n int64
	if err := db.Model(&model.WorkItem{}).Where(returnableAssignWhere, wf, parent, returnableAssignStates).Count(&n).Error; err != nil {
		return err
	}
	plan.ReturnTasks = int(n)
	if err := db.Model(&model.WorkItem{}).Where("workflow_id = ? AND board_key = ?", wf, cur).Count(&n).Error; err != nil {
		return err
	}
	plan.LeftBehind = int(n)
	return nil
}

// returnableAssignWhere / returnableAssignStates 是「主会话派给分支、还没交付」的口径，returnBranchTasksTx 与预检共用。
const returnableAssignWhere = "assignee_workflow_id = ? AND assigned_by_workflow_id = ? AND state IN ?"

var returnableAssignStates = []string{model.WorkStateTodo, model.WorkStateDoing}

// fillOwnBoardContent 数独立板上的任务与规划节点，列几条给人看，并判断能不能合并进目标板。有内容才要求二选一。
func fillOwnBoardContent(db *gorm.DB, plan *BoardModePlan, own, target string) error {
	var n int64
	if err := db.Model(&model.WorkItem{}).Where("board_key = ?", own).Count(&n).Error; err != nil {
		return err
	}
	plan.Items = int(n)
	if err := db.Model(&model.WorkItem{}).Where("board_key = ? AND state NOT IN ?", own, []string{model.WorkStateDone, model.WorkStateShelved, model.WorkStateAbandoned}).Count(&n).Error; err != nil {
		return err
	}
	plan.OpenItems = int(n)
	if err := db.Model(&model.WorkModule{}).Where("board_key = ?", own).Count(&n).Error; err != nil {
		return err
	}
	plan.Modules = int(n)
	if plan.Items+plan.Modules == 0 {
		return nil
	}
	var rows []model.WorkItem
	if err := db.Select("seq", "title", "state").Where("board_key = ?", own).Order("seq ASC").Limit(boardModeSamples).Find(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		plan.Samples = append(plan.Samples, BoardModeItemRef{Seq: r.Seq, Title: r.Title, State: r.State})
	}
	plan.Choices = []string{BoardContentMerge, BoardContentDelete}
	reason, err := mergeBlockedReason(db, own, target)
	if err != nil {
		return err
	}
	plan.MergeBlocked = reason
	return nil
}

// mergeBlockedReason 判断独立板的规划节点能不能并进目标板的规划树：服从深度 2、顶层 ≤ WorkModulesMax、每个模块下功能 ≤ WorkFeaturesMax。
// 放得下返回空串；放不下返回原因（预检展示，应用时再校验一次）。
func mergeBlockedReason(db *gorm.DB, src, dst string) (string, error) {
	sf, err := loadModuleForest(db, src)
	if err != nil {
		return "", err
	}
	if len(sf.tops) == 0 {
		return "", nil
	}
	df, err := loadModuleForest(db, dst)
	if err != nil {
		return "", err
	}
	newTops := 0
	for _, top := range sf.tops {
		dtop := findSibling(df.tops, top.m.Name)
		have, extra := 0, 0
		if dtop == nil {
			newTops++
			extra = len(top.children)
		} else {
			have = len(dtop.children)
			for _, ch := range top.children {
				if findSibling(dtop.children, ch.m.Name) == nil {
					extra++
				}
			}
		}
		if have+extra > model.WorkFeaturesMax {
			return fmt.Sprintf("合并会让主会话任务板的模块「%s」下的功能超过上限 %d 个", top.m.Name, model.WorkFeaturesMax), nil
		}
	}
	if len(df.tops)+newTops > model.WorkModulesMax {
		return fmt.Sprintf("合并会让主会话任务板的顶层模块超过上限 %d 个（现有 %d 个，还要新增 %d 个）", model.WorkModulesMax, len(df.tops), newTops), nil
	}
	return "", nil
}

// ApplyBoardMode 在一个事务里复查并执行一次切换；幂等（已经是这个模式什么都不改，Changed=false）。
// 切到 inherit 且独立板上有内容时，必须带 Content（merge / delete）与预检时看到的 Expect；delete 还要 Confirm="delete"。
// 数量与现状不符返回冲突（409）：弹窗期间内容变了，要让人重新看一眼再确认。
func (s *Store) ApplyBoardMode(ctx context.Context, in BoardModeInput) (*BoardModeResult, error) {
	defer s.bumpWorkRev() // 任务换了板 / 换了承接者，让回执头的 board: 缓存作废
	var res BoardModeResult
	now := time.Now()
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		plan, rel, err := planBoardModeOn(ctx, tx, in.WorkflowID, in.Mode)
		if err != nil {
			return err
		}
		res.Plan, res.Branch = plan, *rel
		if plan.Blocked != "" {
			return NewInvalidInputError(plan.Blocked)
		}
		if plan.Same {
			return nil
		}
		wf, parent := plan.WorkflowID, plan.Parent
		if in.Mode == model.BoardModeInherit && len(plan.Choices) > 0 {
			if err := s.applyOwnBoardContentTx(tx, in, plan, &res, now); err != nil {
				return err
			}
		}
		if in.Mode == model.BoardModeOwn && plan.ReturnTasks > 0 {
			seqs, err := returnBranchTasksWhyTx(tx, parent, wf, in.By, now, "分支改用独立任务板，不再和主会话共用，任务退回主会话")
			if err != nil {
				return err
			}
			res.Returned = seqs
		}
		if err := tx.Model(&model.WorkflowBranch{}).Where("id = ?", rel.ID).Update("board_mode", in.Mode).Error; err != nil {
			return err
		}
		res.Branch.BoardMode = in.Mode
		res.Changed = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if res.Changed {
		s.afterBoardModeChange(ctx, in, &res, now)
	}
	return &res, nil
}

// applyOwnBoardContentTx 处理切到 inherit 时独立板上的内容（合并或删除）：先校验选择与数量，再执行。
func (s *Store) applyOwnBoardContentTx(tx *gorm.DB, in BoardModeInput, plan *BoardModePlan, res *BoardModeResult, now time.Time) error {
	switch in.Content {
	case BoardContentMerge:
		if plan.MergeBlocked != "" {
			return NewInvalidInputError("不能合并：" + plan.MergeBlocked + "。可以选择删除，或取消")
		}
	case BoardContentDelete:
		if strings.TrimSpace(in.Confirm) != BoardContentDelete {
			return NewInvalidInputError("删除是永久的：请求必须带 confirm=delete 表示用户已经二次确认")
		}
	default:
		return NewInvalidInputError(fmt.Sprintf("独立任务板上还有 %d 个任务、%d 个规划节点：content 必须是 merge（并入主会话的任务板）或 delete（永久删除）", plan.Items, plan.Modules))
	}
	if in.Expect == nil {
		return NewInvalidInputError("必须带 expect（预检时看到的任务数与规划节点数），用来防止确认之后内容又变了")
	}
	if in.Expect.Items != plan.Items || in.Expect.Modules != plan.Modules {
		return NewConflictError(fmt.Sprintf("独立任务板上的内容在你确认之后变了：现在是 %d 个任务、%d 个规划节点（你确认的是 %d 个、%d 个）；请重新预检再确认",
			plan.Items, plan.Modules, in.Expect.Items, in.Expect.Modules), 0)
	}
	res.Content = in.Content
	if in.Content == BoardContentDelete {
		items, modules, err := deleteBoardContentTx(tx, plan.OwnBoard)
		if err != nil {
			return err
		}
		res.DeletedItems, res.DeletedModules = items, modules
		return nil
	}
	out, err := mergeBoardTx(tx, plan.OwnBoard, plan.ToBoard, now)
	if err != nil {
		return err
	}
	res.MergedItems, res.MergedModules, res.DroppedBlocked, res.Renumbered = len(out.renumbered), out.newModules, out.droppedBlockers, out.renumbered
	return nil
}

// deleteBoardContentTx 永久删除一张板上的全部任务与规划节点：时间线、会话关联、别名随任务一起删；板的序号计数器保留，号不复用。
// 返回删掉的任务数与规划节点数。调用方保证这张板是分支自己的独立板。
func deleteBoardContentTx(tx *gorm.DB, board string) (items, modules int, err error) {
	ids := tx.Model(&model.WorkItem{}).Select("id").Where("board_key = ?", board)
	if err := tx.Where("work_item_id IN (?)", ids).Delete(&model.WorkItemUpdate{}).Error; err != nil {
		return 0, 0, err
	}
	if err := tx.Where("work_item_id IN (?)", ids).Delete(&model.WorkItemSession{}).Error; err != nil {
		return 0, 0, err
	}
	if err := tx.Where("work_item_id IN (?)", ids).Delete(&model.WorkItemAlias{}).Error; err != nil {
		return 0, 0, err
	}
	// 别的板上的任务不会以这张板的任务为父（父子必须同板），但手工改库造出来的也不让它悬空。
	if err := tx.Model(&model.WorkItem{}).Where("board_key <> ? AND parent_id IN (?)", board, ids).Update("parent_id", nil).Error; err != nil {
		return 0, 0, err
	}
	r := tx.Where("board_key = ?", board).Delete(&model.WorkItem{})
	if r.Error != nil {
		return 0, 0, r.Error
	}
	items = int(r.RowsAffected)
	r = tx.Where("board_key = ?", board).Delete(&model.WorkModule{})
	if r.Error != nil {
		return 0, 0, r.Error
	}
	return items, int(r.RowsAffected), nil
}

// boardMergeOutcome 是 mergeBoardTx 的结果。
type boardMergeOutcome struct {
	renumbered      []BoardRenumber
	newModules      int
	droppedBlockers int
}

// mergeBoardTx 把独立板 src 上的内容并入目标板 dst（#379）：
//   - 规划节点按路径并入：同路径复用目标的节点（说明以目标为准），没有的新建（放不下就整体失败回滚）；任务改挂到对应节点，对不上的变「未归类」；
//   - 任务按旧序号顺序一律接在目标板计数器之后重编——板内序号只增不复用，目标板上被删掉的小号不能拿回来用；
//     旧（创建者, 序号）写进别名表（读取侧只在旧号在目标板上没被占用时才回落到别名），并同步写目标板与各创建者的旧计数；
//   - 搬进来的任务 blocked_by 里的 #N 按映射改写；指向 src 上不存在的任务的 #N 丢弃（留着会悄悄绑到目标板上不相干的任务），Q<N> 不动；
//   - 每条任务在时间线上记一条「并入」，不改 updated_at（搬家不是进展）；src 上的规划节点在任务改挂之后删除。
//
// 任务正文里手写的 #N 引用不改写（无法可靠识别），结果里带完整的新旧编号映射。调用方保证 src 是分支自己的独立板、dst 是主会话现在的板，且在事务里。
func mergeBoardTx(tx *gorm.DB, src, dst string, now time.Time) (*boardMergeOutcome, error) {
	var items []model.WorkItem
	if err := tx.Where("board_key = ?", src).Order("seq ASC, id ASC").Find(&items).Error; err != nil {
		return nil, err
	}
	out := &boardMergeOutcome{}
	modMap, newModules, err := mergeModulesTx(tx, src, dst)
	if err != nil {
		return nil, err
	}
	out.newModules = newModules

	base, err := boardSeqBaseTx(tx, dst)
	if err != nil {
		return nil, err
	}
	// 先把要搬的任务的序号暂时挪成各不相同的负数：同一创建者的序号全局唯一（旧索引），新序号只需要避开「搬走集合之外」的任务，
	// 不会撞上这批任务自己还没重编的旧序号（否则主会话的板上编号会无谓地跳号）。同一个事务里，别人看不到这个中间状态。
	for i := range items {
		if err := tx.Model(&model.WorkItem{}).Where("id = ?", items[i].ID).UpdateColumn("seq", -int(items[i].ID)).Error; err != nil {
			return nil, err
		}
	}
	seqMap := make(map[int]int, len(items))
	creatorMax := map[string]int{}
	next := base
	for i := range items {
		it := &items[i]
		for {
			next++
			var used int64
			if err := tx.Model(&model.WorkItem{}).Where("workflow_id = ? AND seq = ?", it.WorkflowID, next).Count(&used).Error; err != nil {
				return nil, err
			}
			if used == 0 {
				break
			}
		}
		seqMap[it.Seq] = next
		if next > creatorMax[it.WorkflowID] {
			creatorMax[it.WorkflowID] = next
		}
		cols := map[string]any{"board_key": dst, "seq": next, "module_id": nil}
		if it.ModuleID != nil {
			if nm, ok := modMap[*it.ModuleID]; ok {
				cols["module_id"] = nm
			}
		}
		if err := tx.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumns(cols).Error; err != nil {
			return nil, err
		}
		if err := tx.Exec(`INSERT INTO work_item_aliases(old_workflow_id, old_seq, work_item_id, created_at) VALUES(?, ?, ?, ?)
			ON CONFLICT(old_workflow_id, old_seq) DO UPDATE SET work_item_id = excluded.work_item_id, created_at = excluded.created_at`,
			it.WorkflowID, it.Seq, it.ID, now).Error; err != nil {
			return nil, err
		}
		out.renumbered = append(out.renumbered, BoardRenumber{OldSeq: it.Seq, NewSeq: next})
	}

	// blocked_by 的改写要等映射完整之后（前置可能排在后面）。
	for i := range items {
		it := &items[i]
		note := fmt.Sprintf("从分支的独立任务板并入主会话的任务板：#%d → #%d", it.Seq, seqMap[it.Seq])
		if len(it.BlockedBy) > 0 {
			rewritten, dropped := rewriteMergedBlockers(it.BlockedBy, seqMap)
			if dropped > 0 {
				out.droppedBlockers += dropped
				note += fmt.Sprintf("；%d 条指向已不存在的任务的前置已丢弃", dropped)
			}
			if !sameStrings(rewritten, it.BlockedBy) {
				if err := tx.Model(&model.WorkItem{}).Where("id = ?", it.ID).UpdateColumn("blocked_by", model.StringArray(rewritten)).Error; err != nil {
					return nil, err
				}
			}
		}
		u := &model.WorkItemUpdate{WorkItemID: it.ID, ActorKind: model.WorkActorHuman, Text: note, CreatedAt: now}
		if err := appendWorkUpdate(tx, u); err != nil {
			return nil, err
		}
	}

	if len(items) > 0 {
		if err := tx.Exec(`INSERT INTO work_board_counters(board_key, last_seq) VALUES(?, ?)
			ON CONFLICT(board_key) DO UPDATE SET last_seq = MAX(last_seq, excluded.last_seq)`, dst, next).Error; err != nil {
			return nil, err
		}
		for wf, seq := range creatorMax {
			if err := tx.Exec(`INSERT INTO work_item_counters(workflow_id, last_seq) VALUES(?, ?)
				ON CONFLICT(workflow_id) DO UPDATE SET last_seq = MAX(last_seq, excluded.last_seq)`, wf, seq).Error; err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Where("board_key = ?", src).Delete(&model.WorkModule{}).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// boardSeqBaseTx 是目标板上「已经发出过的最大序号」：计数器与现有任务序号取大者（计数器缺失的老板子只看现有任务）。
func boardSeqBaseTx(tx *gorm.DB, board string) (int, error) {
	var last int
	if err := tx.Model(&model.WorkBoardCounter{}).Where("board_key = ?", board).Select("COALESCE(MAX(last_seq), 0)").Scan(&last).Error; err != nil {
		return 0, err
	}
	var max int
	if err := tx.Model(&model.WorkItem{}).Where("board_key = ?", board).Select("COALESCE(MAX(seq), 0)").Scan(&max).Error; err != nil {
		return 0, err
	}
	if last > max {
		return last, nil
	}
	return max, nil
}

// mergeModulesTx 把 src 板的规划树并进 dst 板的规划树，返回「src 节点编号 → dst 节点编号」的映射与新建的节点数。
func mergeModulesTx(tx *gorm.DB, src, dst string) (map[uint]uint, int, error) {
	sf, err := loadModuleForest(tx, src)
	if err != nil {
		return nil, 0, err
	}
	modMap := map[uint]uint{}
	if len(sf.tops) == 0 {
		return modMap, 0, nil
	}
	df, err := loadModuleForest(tx, dst)
	if err != nil {
		return nil, 0, err
	}
	created := 0
	for _, top := range sf.tops {
		dtop := findSibling(df.tops, top.m.Name)
		if dtop == nil {
			if dtop, err = df.add(tx, top.m.WorkflowID, nil, top.m.Name, top.m.Description); err != nil {
				return nil, 0, err
			}
			created++
		}
		modMap[top.m.ID] = dtop.m.ID
		for _, ch := range top.children {
			dch := findSibling(dtop.children, ch.m.Name)
			if dch == nil {
				if dch, err = df.add(tx, ch.m.WorkflowID, dtop, ch.m.Name, ch.m.Description); err != nil {
					return nil, 0, err
				}
				created++
			}
			modMap[ch.m.ID] = dch.m.ID
		}
	}
	return modMap, created, nil
}

// rewriteMergedBlockers 按旧序号 → 新序号的映射改写一个任务的 blocked_by：任务前置「#N」改成新编号；确认项「Q<N>」原样保留；
// 指向映射里没有的任务（已被删、手写错）的任务前置丢弃并计数；认不出的写法原样保留。
func rewriteMergedBlockers(in []string, seqMap map[int]int) (out []string, dropped int) {
	out = make([]string, 0, len(in))
	for _, raw := range in {
		ref, ok := model.ParseWorkBlockerRef(raw)
		if !ok || ref.Ask {
			out = append(out, raw)
			continue
		}
		ns, found := seqMap[ref.N]
		if !found {
			dropped++
			continue
		}
		out = append(out, model.WorkBlockerRef{N: ns}.String())
	}
	return out, dropped
}

// afterBoardModeChange 写审计，并给两边的 Agent 一条系统消息（编号变了、板换了，它们要知道）。失败只影响通知，不影响已经提交的切换。
func (s *Store) afterBoardModeChange(ctx context.Context, in BoardModeInput, res *BoardModeResult, now time.Time) {
	plan := res.Plan
	by := in.By
	if strings.TrimSpace(by) == "" {
		by = model.BranchCreatedByHuman
	}
	detail := map[string]any{
		"from_mode": plan.Mode, "to_mode": plan.Target, "from_board": plan.FromBoard, "to_board": plan.ToBoard,
	}
	if len(res.Returned) > 0 {
		detail["returned_tasks"] = len(res.Returned)
	}
	s.auditBranch(ctx, AuditBranchBoardMode, by, plan.Parent, plan.WorkflowID, detail)
	switch res.Content {
	case BoardContentMerge:
		d := map[string]any{"items": res.MergedItems, "new_modules": res.MergedModules, "dropped_blockers": res.DroppedBlocked,
			"from_board": plan.OwnBoard, "to_board": plan.ToBoard, "seqs": boardAuditPairs(res.Renumbered)}
		s.auditBranch(ctx, AuditBranchBoardMerge, by, plan.Parent, plan.WorkflowID, d)
	case BoardContentDelete:
		d := map[string]any{"items": res.DeletedItems, "modules": res.DeletedModules, "board": plan.OwnBoard}
		s.auditBranch(ctx, AuditBranchBoardDelete, by, plan.Parent, plan.WorkflowID, d)
	}

	branchText, parentText := boardModeNotices(res)
	sys := model.MsgActor{Kind: model.ActorKindSystem, Workflow: plan.WorkflowID}
	if branchText != "" {
		_, _ = s.queueBranchRow(ctx, plan.WorkflowID, branchText, plan.WorkflowID, sys, now)
	}
	if parentText != "" {
		_, _ = s.queueBranchRow(ctx, plan.Parent, parentText, plan.WorkflowID, sys, now)
	}
}

// boardAuditPairs 把新旧序号对写成审计里的一段短文字（只有数字），超过上限的省略。
func boardAuditPairs(rs []BoardRenumber) string {
	shown := rs
	if len(shown) > boardAuditSeqs {
		shown = shown[:boardAuditSeqs]
	}
	parts := make([]string, 0, len(shown)+1)
	for _, r := range shown {
		parts = append(parts, fmt.Sprintf("#%d→#%d", r.OldSeq, r.NewSeq))
	}
	if len(rs) > len(shown) {
		parts = append(parts, fmt.Sprintf("…共 %d 条", len(rs)))
	}
	return strings.Join(parts, " ")
}

// boardModeNotices 生成发给分支与主会话的系统消息；某一边不需要通知时返回空串。
func boardModeNotices(res *BoardModeResult) (branch, parent string) {
	plan := res.Plan
	switch plan.Target {
	case model.BoardModeInherit:
		switch res.Content {
		case BoardContentMerge:
			branch = fmt.Sprintf("用户把你的任务板改成了「继承主会话」：你独立任务板上的 %d 个任务、%d 个规划节点已并入主会话的任务板，任务编号变了（%s）。"+
				"旧编号在主会话的板上可能指向别的任务，请以新编号为准；之后新建的任务也在主会话的板上。",
				res.MergedItems, plan.Modules, boardAuditPairs(res.Renumbered))
			parent = fmt.Sprintf("用户把分支 %s 的任务板改成了「继承主会话」：它独立任务板上的 %d 个任务、%d 个规划节点已并入你的任务板（接在原有编号之后）。",
				plan.WorkflowID, res.MergedItems, plan.Modules)
		case BoardContentDelete:
			branch = fmt.Sprintf("用户把你的任务板改成了「继承主会话」，并永久删除了你独立任务板上的 %d 个任务、%d 个规划节点（不可恢复）；之后用主会话所在的任务板。",
				res.DeletedItems, res.DeletedModules)
		default:
			branch = "用户把你的任务板改成了「继承主会话」：之后用主会话所在的任务板。"
		}
	case model.BoardModeOwn:
		branch = "用户把你的任务板改成了「独立」：之后用你自己的独立任务板，看不到也改不了主会话板上的任务。"
		if plan.LeftBehind > 0 {
			branch += fmt.Sprintf("你之前在原来那张板上建的 %d 个任务留在那里，不会带过来。", plan.LeftBehind)
		}
		if n := len(res.Returned); n > 0 {
			seqs := formatBoardSeqs(res.Returned)
			branch += fmt.Sprintf("主会话派给你、还没交付的 %d 个任务（%s）已退回主会话名下，请在汇报里写清做到哪一步。", n, seqs)
			parent = fmt.Sprintf("用户把分支 %s 的任务板改成了「独立」：你派给它、还没交付的 %d 个任务（%s）已退回你名下。", plan.WorkflowID, n, seqs)
		}
	default:
		branch = "用户把你的任务板模式恢复成了「自动」：按任务和目录归属解析任务板。"
	}
	return branch, parent
}
