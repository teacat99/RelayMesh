package store

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 任务板（board）：任务的归属单位（#175，设计稿 design/shared-task-board.md）。
//
// 板用字符串 board_key 标识，不新建「板」表：
//   - 项目板 "p<项目编号>"：目录归入同一个项目的所有工作流共用一张板；
//   - 独立板 "w:<工作流编号>"：工作流不属于任何项目时自己一张板。
//
// 请求面（REST / MCP / 前端）传的仍是 workflow_id，含义是「调用方所在的工作流」；store 先把它解析成板，
// 再按 board_key 取数。单工作流的板里一切与按工作流取数完全一致。
//
// 这个文件放「板」的规则：key 的拼写与解析、工作流 → 板的解析（动态 + 粘性）。
// 启动时给历史任务补板见 board_reconcile.go；并入预演见 board_merge.go。

const (
	boardProjectPrefix  = "p"
	boardWorkflowPrefix = "w:"
)

// ProjectBoardKey 返回项目板的 key。
func ProjectBoardKey(projectID uint) string {
	return boardProjectPrefix + strconv.FormatUint(uint64(projectID), 10)
}

// WorkflowBoardKey 返回工作流独立板的 key。
func WorkflowBoardKey(workflowID string) string {
	return boardWorkflowPrefix + workflowID
}

// ParseBoardKey 拆开 board_key：项目板返回 projectID，独立板返回 workflowID；不合法返回 ok=false。
func ParseBoardKey(key string) (projectID uint, workflowID string, ok bool) {
	switch {
	case strings.HasPrefix(key, boardWorkflowPrefix):
		wf := strings.TrimPrefix(key, boardWorkflowPrefix)
		return 0, wf, wf != ""
	case strings.HasPrefix(key, boardProjectPrefix):
		n, err := strconv.ParseUint(strings.TrimPrefix(key, boardProjectPrefix), 10, 64)
		return uint(n), "", err == nil && n > 0
	}
	return 0, "", false
}

// isProjectBoard 判断 key 是不是项目板。
func isProjectBoard(key string) bool {
	p, _, ok := ParseBoardKey(key)
	return ok && p != 0
}

// BoardInfo 是一个工作流按目录归属解析出的板。
type BoardInfo struct {
	// Key 是板的 key。
	Key string
	// Project 在项目板时非空。
	Project *model.Project
	// Host / Dir 是解析所依据的最近一条带目录的汇报会话；没有时为空。
	Host, Dir string
	// Reason 是一句话说明为什么落在这张板（迁移预演与排错用）。
	Reason string
	// Why 是 Reason 对应的机器可读代码（BoardWhyProjectDir / BoardWhyDirNotRegistered / BoardWhyNoSessionDir）。
	Why string
	// Archived 在目录属于一个「已归档」项目（所以没算项目板）时是那个项目的 slug，只用来把原因讲准。
	Archived string
}

// resolveBoard 按「最近一条带目录的会话所在（主机，目录）」解析工作流所属的板：
// 命中某个未归档项目的目录 = 项目板，否则 = 独立板。规则与 ProjectOfWorkflow 一致，是它的超集。
//
// 这是「按当前目录归属」的动态解析；已经有任务的工作流不会因为目录改了就换板，
// 那一层稳定性由 boardKeyOn 的粘性规则保证（换板只能经显式合并，见设计稿第 8 节第 5 点）。
func (s *Store) resolveBoard(ctx context.Context, workflowID string) (BoardInfo, error) {
	return resolveBoardOn(ctx, s.db, workflowID)
}

// resolveBoardOn 是 resolveBoard 的核心，可以在事务句柄上调用（单连接下事务里不能再用 s.db）。
func resolveBoardOn(ctx context.Context, db *gorm.DB, workflowID string) (BoardInfo, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return BoardInfo{}, errors.New("workflow_id 不能为空")
	}
	host, dir := workflowDirOn(ctx, db, wf)
	info := BoardInfo{Key: WorkflowBoardKey(wf), Host: host, Dir: dir}
	if dir == "" {
		info.Reason, info.Why = "没有带目录的汇报会话，落独立板", BoardWhyNoSessionDir
		return info, nil
	}
	p, err := projectOfDirOn(ctx, db, host, dir)
	if err != nil {
		return BoardInfo{}, err
	}
	if p != nil {
		info.Key, info.Project = ProjectBoardKey(p.ID), p
		info.Reason, info.Why = "目录属于项目 "+p.Slug, BoardWhyProjectDir
		return info, nil
	}
	info.Why = BoardWhyDirNotRegistered
	if ap, err := archivedProjectOfDirOn(ctx, db, host, dir); err == nil && ap != nil {
		info.Reason, info.Archived = "目录属于已归档的项目 "+ap.Slug+"，落独立板", ap.Slug
	} else {
		info.Reason = "目录不属于任何项目，落独立板"
	}
	return info, nil
}

// archivedProjectOfDirOn 找目录所属的「已归档」项目，只用于给解析结果补一句说明；没有返回 nil, nil。
func archivedProjectOfDirOn(ctx context.Context, db *gorm.DB, host, dir string) (*model.Project, error) {
	q := db.WithContext(ctx).Where("project_directory = ?", dir)
	if h := strings.TrimSpace(host); h != "" {
		q = q.Where("LOWER(host_name) = LOWER(?)", h)
	}
	var pd model.ProjectDir
	if err := q.Order("id ASC").Take(&pd).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var p model.Project
	if err := db.WithContext(ctx).Where("archived_at IS NOT NULL").First(&p, pd.ProjectID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

// BoardKeyOf 返回工作流现在使用的板（见 boardKeyOn）。
func (s *Store) BoardKeyOf(ctx context.Context, workflowID string) (string, error) {
	return boardKeyOn(ctx, s.db, workflowID)
}

// boardKeyOn 返回工作流现在使用的板。第 0 条是用户的显式选择（#379，见 explicitBoardOn），其余粘性优先：
//  0. 它是一条活动关系里的分支，并且用户在关系上选了任务板模式（继承 / 独立）→ 按模式；
//  1. 工作流已有归板的任务 → 最近一条任务所在的板；
//  2. 否则已有归板的规划节点 → 最近一个节点所在的板（先规划后建任务时，任务要和规划树在同一张板）；
//  3. 否则它是一条活动关系里的分支、自己的会话目录又没有登记进任何未归档项目 → 沿用主会话现在所在的板（#284，见 inheritedBoardOn）；
//  4. 否则按目录动态解析（resolveBoardOn）。
//
// 粘性保证目录归属的变化不会让已有任务「搬家」：换板只能经显式合并，不会静默改号（设计稿 §8、§11.1）。
// 沿用没有写库：主会话换了板，名下还没有任务的分支跟着换；分支一旦建出任务，粘性就把它留在当时那张板上。
// db 可以是事务句柄：单连接下事务回调里必须用 tx，不能回头用 s.db（会等自己持有的那条连接）。
func boardKeyOn(ctx context.Context, db *gorm.DB, workflowID string) (string, error) {
	return boardKeyHops(ctx, db, workflowID, 0)
}

// boardKeyHops 是 boardKeyOn 的核心：hops 是沿着「分支 → 主会话」已经走过的跳数，只用来给沿用链设上限（见 maxInheritHops）。
func boardKeyHops(ctx context.Context, db *gorm.DB, workflowID string, hops int) (string, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return "", NewInvalidInputError("workflow_id 不能为空")
	}
	// 第 0 条：用户在活动关系上显式选了任务板模式（#379），先于粘性。
	if k, rel, err := explicitBoardOn(ctx, db, wf, hops); err != nil {
		return "", err
	} else if rel != nil {
		return k, nil
	}
	key, _, err := stickyBoardOn(ctx, db, wf)
	if err != nil {
		return "", err
	}
	if key != "" {
		return key, nil
	}
	info, err := resolveBoardOn(ctx, db, wf)
	if err != nil {
		return "", err
	}
	inh, err := inheritedBoardOn(ctx, db, wf, info, hops)
	if err != nil {
		return "", err
	}
	if inh != nil {
		return inh.Key, nil
	}
	return info.Key, nil
}

// explicitBoardOn 是板解析的第 0 条规则（#379）：工作流是一条「活动」关系里的分支，并且用户在关系上显式选了任务板模式时，
// 板由模式决定，先于「已有任务钉住」那一层：
//   - own     → 自己的独立板 w:<工作流编号>；
//   - inherit → 主会话现在的板（按它自己的规则现算，沿用 maxInheritHops 防环；超限时这条规则不生效，落回原有规则）。
//
// 没有关系、关系已结束、模式是自动（空串）都返回 rel == nil，由调用方继续走原有的规则。
// 它不会让任务静默换板：切换模式的流程（board_mode.go）在改列之前先处理完独立板上的内容（合并 / 删除 / 本来就是空的），
// 切到 own 时留在原板上的任务按用户已批准的约定不带走。boardKeyOn 与 boardWhyOn 共用这一处，保证口径只有一个。
func explicitBoardOn(ctx context.Context, db *gorm.DB, wf string, hops int) (key string, rel *model.WorkflowBranch, err error) {
	var rows []model.WorkflowBranch
	if err := db.WithContext(ctx).Where("branch_workflow_id = ? AND status = ? AND board_mode <> ''", wf, model.BranchStatusActive).
		Limit(1).Find(&rows).Error; err != nil {
		return "", nil, err
	}
	if len(rows) == 0 {
		return "", nil, nil
	}
	r := rows[0]
	switch r.BoardMode {
	case model.BoardModeOwn:
		return WorkflowBoardKey(wf), &r, nil
	case model.BoardModeInherit:
		parent := strings.TrimSpace(r.ParentWorkflowID)
		if parent == "" || parent == wf || hops >= maxInheritHops {
			return "", nil, nil
		}
		k, err := boardKeyHops(ctx, db, parent, hops+1)
		if err != nil {
			return "", nil, err
		}
		return k, &r, nil
	}
	return "", nil, nil
}

// maxInheritHops 是「分支沿用主会话的板」最多沿几跳。正常数据里分支下面没有分支（深度只有一层），一跳就够；
// 留到 2 只是让手工改库造出来的链也有确定的结果，并保证环（A 是 B 的分支、B 又是 A 的分支）一定会停。
const maxInheritHops = 2

// inheritedBoard 是分支沿用的主会话的板。
type inheritedBoard struct {
	// Parent 是主会话的工作流编号。
	Parent string
	// Key 是主会话现在使用的板，也就是分支沿用的板。
	Key string
}

// inheritedBoardOn 判断工作流是不是在沿用主会话的板（#284）：
//   - 它是一条「活动」关系里的分支——关系结束后不再沿用，名下已建的任务靠粘性留在原板；
//   - 它自己的会话目录没有登记进任何未归档的项目（info 是它按目录解析的结果）：登记了就按目录走，两个项目的任务不混——
//     这与 Agent 建分支时「目录只能没登记、或在主会话自己的项目里」是同一条边界；
//   - 调用方已经确认它名下没有钉在别处的任务 / 规划节点（boardKeyOn 先看粘性；boardWhyOn 单独处理钉在同一张板上的情形）。
//
// 不满足返回 nil, nil。主会话的板按它自己的规则现算（粘性 → 沿用 → 目录），不单独存。
func inheritedBoardOn(ctx context.Context, db *gorm.DB, wf string, info BoardInfo, hops int) (*inheritedBoard, error) {
	if info.Project != nil || hops >= maxInheritHops {
		return nil, nil
	}
	var parents []string
	if err := db.WithContext(ctx).Model(&model.WorkflowBranch{}).
		Where("branch_workflow_id = ? AND status = ?", wf, model.BranchStatusActive).
		Limit(1).Pluck("parent_workflow_id", &parents).Error; err != nil {
		return nil, err
	}
	if len(parents) == 0 {
		return nil, nil
	}
	parent := strings.TrimSpace(parents[0])
	if parent == "" || parent == wf {
		return nil, nil
	}
	key, err := boardKeyHops(ctx, db, parent, hops+1)
	if err != nil {
		return nil, err
	}
	return &inheritedBoard{Parent: parent, Key: key}, nil
}

// 钉住工作流的东西：boardKeyOn 的粘性规则里「先看任务、再看规划节点」的那两类。
const (
	boardPinTasks   = "tasks"
	boardPinModules = "modules"
)

// stickyBoardOn 返回已有任务 / 规划节点把工作流钉住的板：先看任务（最近一条），再看规划节点（最近一个）；都没有返回 "" 与空 by。
// boardKeyOn 与 boardWhyOn 共用这一处，保证「钉在哪」只有一个口径。wf 必须是已 TrimSpace 的非空编号。
func stickyBoardOn(ctx context.Context, db *gorm.DB, wf string) (key, by string, err error) {
	for _, c := range []struct{ table, by string }{{"work_items", boardPinTasks}, {"work_modules", boardPinModules}} {
		var keys []string
		if err := db.WithContext(ctx).Table(c.table).Where("workflow_id = ? AND board_key <> ''", wf).
			Order("id DESC").Limit(1).Pluck("board_key", &keys).Error; err != nil {
			return "", "", err
		}
		if len(keys) > 0 {
			return keys[0], c.by, nil
		}
	}
	return "", "", nil
}

// 归板原因（BoardWhy.Code）：工作流现在落在这张板的原因。branch list、任务页横幅、指派被拒的说明共用这一份，各处说法一致。
const (
	// BoardWhyProjectDir：会话目录属于某个未归档的项目 → 项目板。
	BoardWhyProjectDir = "project_dir"
	// BoardWhyDirNotRegistered：有带目录的汇报会话，但目录没登记进任何未归档的项目（含所属项目已归档）→ 独立板。
	BoardWhyDirNotRegistered = "dir_not_registered"
	// BoardWhyNoSessionDir：还没有带目录的汇报会话（例如分支里的 Agent 还没连上 RelayMesh）→ 独立板。
	BoardWhyNoSessionDir = "no_session_dir"
	// BoardWhyPinnedByTasks：名下已有归板的任务，粘性规则让它一直用任务所在的板——这张板不是「目录现在也认的项目板」，
	// 所以之后登记 / 改目录都换不了板（要么按目录该落的板是另一张，要么它在没有项目的独立板上，目录一登记就会变成前一种）。
	BoardWhyPinnedByTasks = "pinned_by_tasks"
	// BoardWhyPinnedByModules：同上，钉住它的是规划节点（名下还没有任务）。
	BoardWhyPinnedByModules = "pinned_by_modules"
	// BoardWhyInherited：分支沿用主会话的任务板（#284）——它是一条活动关系里的分支，自己的会话目录没有登记进任何项目；
	// 名下的任务 / 规划节点若就在这张板上（沿用期间自己建出来的），原因仍然是「沿用」，不算被钉住。
	BoardWhyInherited = "inherited"
	// BoardWhyOwnBoard：用户在分支关系上把任务板设成了「独立」（#379）——它用自己的独立板，和主会话不共用，也派不了单。
	BoardWhyOwnBoard = "own_board"
)

// IsBoardPinned 判断归板原因代码是不是「被已有任务 / 规划节点钉住」。
func IsBoardPinned(code string) bool {
	return code == BoardWhyPinnedByTasks || code == BoardWhyPinnedByModules
}

// BoardWhy 说明一个工作流现在落在哪张板、为什么。只在读取时现算，不落库。
//
// 不变量：Key 永远等于 BoardKeyOf 的结果。名下有任务 / 规划节点时，只有「它们钉住的板正好是目录现在也认的那张项目板」才报目录那一层的原因
// （那时钉不钉都是同一张项目板）；其余一律报 pinned_*——钉在独立板上的工作流，目录登记之后也不会换板（换板只能经显式合并），
// 报成「目录没登记」会把人引到一个修不好问题的动作上。
type BoardWhy struct {
	// Key 是现在使用的板。
	Key string
	// Code 是 BoardWhy* 之一。
	Code string
	// Pinned 在 Code 为 pinned_* 时是钉住它的任务 / 规划节点个数（只数落在 Key 这张板上的）。
	Pinned int
	// KeyProject 在 Key 是项目板时是项目的 slug（查不到为空）。
	KeyProject string
	// DirReason / DirKey / DirProject 是「按目录重新解析」得到的结果：代码、板、项目 slug（落独立板时为空）。
	// 没被钉住时它们就是现状本身（DirReason == Code，DirKey == Key）。
	DirReason  string
	DirKey     string
	DirProject string
	// Archived 在目录属于一个已归档的项目时是它的 slug，只用来把「没算项目板」讲准。
	Archived string
	// From 在 Code 为 inherited 时是主会话的工作流编号（分支沿用的是它所在的板）；用户显式选了模式时（Mode 非空）也带着主会话的编号。
	From string
	// Mode 是用户在分支关系上显式选的任务板模式（model.BoardModeInherit / BoardModeOwn，#379）；空串 = 没选，按原有规则解析。
	Mode string
	// self 是被说明的工作流自己，只在读取时用来把「别的工作流的独立板」说准（见 boardPhrase）；不对外。
	self string
}

// Diverges 说明被钉住的板与「按目录现在该落的板」是不是两张：是 = 目录归属已经变了而任务没跟着走（任务页要提示的情形）。
// 没被钉住时恒为 false（沿用主会话的板不算被钉住）。
func (w BoardWhy) Diverges() bool { return IsBoardPinned(w.Code) && w.Key != w.DirKey }

// BoardWhyOf 返回工作流现在落在哪张板、为什么（见 BoardWhy）。
func (s *Store) BoardWhyOf(ctx context.Context, workflowID string) (BoardWhy, error) {
	return boardWhyOn(ctx, s.db, workflowID)
}

// boardWhyOn 是 BoardWhyOf 的核心，可以在事务句柄上调用。
func boardWhyOn(ctx context.Context, db *gorm.DB, workflowID string) (BoardWhy, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return BoardWhy{}, NewInvalidInputError("workflow_id 不能为空")
	}
	// 第 0 条：用户显式选了任务板模式（#379）；与 boardKeyHops 共用 explicitBoardOn，Key 恒等于 BoardKeyOf。
	if k, rel, err := explicitBoardOn(ctx, db, wf, 0); err != nil {
		return BoardWhy{}, err
	} else if rel != nil {
		return explicitBoardWhyOn(ctx, db, wf, k, rel)
	}
	sticky, by, err := stickyBoardOn(ctx, db, wf)
	if err != nil {
		return BoardWhy{}, err
	}
	info, err := resolveBoardOn(ctx, db, wf)
	if err != nil {
		return BoardWhy{}, err
	}
	w := BoardWhy{Key: info.Key, Code: info.Why, DirReason: info.Why, DirKey: info.Key, Archived: info.Archived, self: wf}
	if info.Project != nil {
		w.DirProject = info.Project.Slug
		w.KeyProject = info.Project.Slug
	}
	// 沿用主会话的板（#284）：没有任何钉住，或者钉住的板正好就是沿用的这张（沿用期间自己建出来的任务 / 规划节点）。
	// 钉在别的板上的老分支不走这里，仍按下面的 pinned_* 说明。
	inh, err := inheritedBoardOn(ctx, db, wf, info, 0)
	if err != nil {
		return BoardWhy{}, err
	}
	if inh != nil && (sticky == "" || sticky == inh.Key) {
		w.Key, w.Code, w.From, w.KeyProject = inh.Key, BoardWhyInherited, inh.Parent, ""
		if pid, _, ok := ParseBoardKey(inh.Key); ok && pid != 0 {
			if slug, err := projectSlugOn(ctx, db, pid); err == nil {
				w.KeyProject = slug
			}
		}
		return w, nil
	}
	if sticky == "" || (sticky == info.Key && isProjectBoard(sticky)) {
		return w, nil
	}
	// 钉住：沿用任务 / 规划节点所在的板；按目录该落的板记在 Dir*。
	w.Key, w.Code, w.KeyProject = sticky, BoardWhyPinnedByTasks, ""
	table := "work_items"
	if by == boardPinModules {
		w.Code, table = BoardWhyPinnedByModules, "work_modules"
	}
	var n int64
	if err := db.WithContext(ctx).Table(table).Where("workflow_id = ? AND board_key = ?", wf, sticky).Count(&n).Error; err != nil {
		return BoardWhy{}, err
	}
	w.Pinned = int(n)
	if pid, _, ok := ParseBoardKey(sticky); ok && pid != 0 {
		if slug, err := projectSlugOn(ctx, db, pid); err == nil {
			w.KeyProject = slug
		}
	}
	return w, nil
}

// explicitBoardWhyOn 说明「用户显式选了任务板模式」时的归板原因（#379）：
//   - own：BoardWhyOwnBoard，自己的独立板；
//   - inherit：分支自己的目录就在主会话所在的项目板里时仍报 BoardWhyProjectDir——它本来就是这个项目的成员，
//     不能因为用户点了「继承」就降成「客人」（对别人建的任务只读）；其余报 BoardWhyInherited。
//
// key 是 explicitBoardOn 算出的板；按目录该落的板记在 Dir*，没被钉住所以 Pinned 恒为 0。
func explicitBoardWhyOn(ctx context.Context, db *gorm.DB, wf, key string, rel *model.WorkflowBranch) (BoardWhy, error) {
	info, err := resolveBoardOn(ctx, db, wf)
	if err != nil {
		return BoardWhy{}, err
	}
	w := BoardWhy{
		Key: key, DirReason: info.Why, DirKey: info.Key, Archived: info.Archived, self: wf,
		Mode: rel.BoardMode, From: strings.TrimSpace(rel.ParentWorkflowID),
	}
	if info.Project != nil {
		w.DirProject = info.Project.Slug
	}
	if rel.BoardMode == model.BoardModeOwn {
		w.Code = BoardWhyOwnBoard
		return w, nil
	}
	if info.Project != nil && info.Key == key {
		w.Code, w.KeyProject = BoardWhyProjectDir, info.Project.Slug
		return w, nil
	}
	w.Code = BoardWhyInherited
	if pid, _, ok := ParseBoardKey(key); ok && pid != 0 {
		if slug, err := projectSlugOn(ctx, db, pid); err == nil {
			w.KeyProject = slug
		}
	}
	return w, nil
}

// BoardGuestOf 说明工作流是不是它所在那张板的「客人」（#284）：它是（或曾是）某个主会话的分支，用着主会话的板，而它自己的会话目录并不属于这张板——
// 活动期间沿用主会话的板（BoardWhyInherited），或者关系结束之后名下的任务仍把它钉在主会话的板上。
// 客人在这张板上对别人建的任务和规划节点只读（MCP 层据此强制，见 newWorkPolicy），只能新建自己的、接手指派给自己的；
// 关系结束不收回这条限制，否则「结束分支」会让它在主会话的板上反而比活动时权限更大。
//
// parent 是主会话的工作流编号，ended 表示关系已结束；不是客人返回空串。
// 按任务数归板的老分支（钉在自己的独立板上、或钉在与主会话不同的板上）不算：那不是主会话的板，碰不到主会话的任务。
func (s *Store) BoardGuestOf(ctx context.Context, workflowID string) (parent string, ended bool, err error) {
	wf := strings.TrimSpace(workflowID)
	w, err := boardWhyOn(ctx, s.db, wf)
	if err != nil {
		return "", false, err
	}
	if w.Code == BoardWhyInherited {
		return w.From, false, nil
	}
	if !IsBoardPinned(w.Code) || w.DirKey == w.Key {
		return "", false, nil
	}
	rel, err := s.BranchOf(ctx, wf)
	if err != nil || rel == nil || rel.Active() || strings.TrimSpace(rel.ParentWorkflowID) == "" {
		return "", false, err
	}
	pk, err := boardKeyOn(ctx, s.db, rel.ParentWorkflowID)
	if err != nil {
		return "", false, err
	}
	if pk != w.Key {
		return "", false, nil
	}
	return rel.ParentWorkflowID, true, nil
}

// projectSlugOn 取项目的 slug（含已归档的）；找不到返回空串与 nil。
func projectSlugOn(ctx context.Context, db *gorm.DB, id uint) (string, error) {
	var slugs []string
	if err := db.WithContext(ctx).Model(&model.Project{}).Where("id = ?", id).Limit(1).Pluck("slug", &slugs).Error; err != nil {
		return "", err
	}
	if len(slugs) == 0 {
		return "", nil
	}
	return slugs[0], nil
}

// BoardWorkflowIDs 列出一张板上能被指派的工作流（#175 B2b，详情里「指派」下拉用）：
// 项目板 = 项目里的全部工作流（最近一次汇报会话的目录落在项目目录里的）加上已经在这张板上建过任务的工作流
// （它们的会话目录后来即使被移出项目，任务仍在板上，按「粘性归板」仍然属于这张板，checkAssignee 也认），
// 再加上沿用这张板的活动分支（#284，见 inheritedBoardOn）；独立板没有可指派的对象，返回空列表。
func (s *Store) BoardWorkflowIDs(ctx context.Context, boardKey string) ([]string, error) {
	pid, _, ok := ParseBoardKey(boardKey)
	if !ok || pid == 0 {
		return []string{}, nil
	}
	ids, err := s.ProjectWorkflowIDs(ctx, pid)
	if err != nil {
		return nil, err
	}
	var withTasks []string
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).Where("board_key = ?", boardKey).Distinct().Pluck("workflow_id", &withTasks).Error; err != nil {
		return nil, err
	}
	// 沿用这张板的分支（#284）：它们的会话目录不在项目里，ProjectWorkflowIDs 找不到，但 boardKeyOn 把它们归到这张板、checkAssignee 也认，
	// 派单的下拉里必须有它们（否则主会话看得到分支、却选不到它）。
	inheriting, err := s.inheritingBranchIDs(ctx, boardKey)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(ids)+len(withTasks)+len(inheriting))
	for _, id := range ids {
		set[id] = true
	}
	for _, id := range withTasks {
		if id != "" {
			set[id] = true
		}
	}
	for _, id := range inheriting {
		set[id] = true
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// inheritingBranchIDs 列出现在落在这张板上的活动分支：关系还在，并且 boardKeyOn 算出来的就是这张板
// （目录没登记进别的项目、名下没有钉在别处的任务）。活动关系本来就有上限，逐个现算不贵；
// 先按主会话分组，主会话不在这张板上的分支一概不用再算。
func (s *Store) inheritingBranchIDs(ctx context.Context, boardKey string) ([]string, error) {
	var rels []model.WorkflowBranch
	if err := s.db.WithContext(ctx).Select("branch_workflow_id", "parent_workflow_id").
		Where("status = ?", model.BranchStatusActive).Limit(BranchListMax).Find(&rels).Error; err != nil {
		return nil, err
	}
	parentOn := map[string]bool{}
	var out []string
	for _, r := range rels {
		on, seen := parentOn[r.ParentWorkflowID]
		if !seen {
			k, err := boardKeyOn(ctx, s.db, r.ParentWorkflowID)
			if err != nil {
				return nil, err
			}
			on = k == boardKey
			parentOn[r.ParentWorkflowID] = on
		}
		if !on {
			continue
		}
		k, err := boardKeyOn(ctx, s.db, r.BranchWorkflowID)
		if err != nil {
			return nil, err
		}
		if k == boardKey {
			out = append(out, r.BranchWorkflowID)
		}
	}
	return out, nil
}
