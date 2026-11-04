package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"gorm.io/gorm"
)

// 工作流级主机覆盖（#299，用户在 Q184 选 B）。
//
// 会话的 host_name 平时由服务端每一轮重新算出来：凭据绑定 > 全局设置 > 环境变量 > 工作流继承 > 默认
// （设计初衷是防止模型自己报假主机，见 docs/project-migration.md）。覆盖是用户在网页上为「某一个工作流」
// 明确指定的主机，排在整条链的最前面：
//   - 只有登录用户能设置（REST）；没有任何 MCP 工具能写它，模型改不了，所以「主机名由服务端决定」的前提不变；
//   - 存储沿用「用户改过的会话名」的做法：system_settings 里的 wf_host_override:<工作流>，不加表、不加列；
//   - 设置时把这个工作流名下已有的会话与排队追加的 host_name 一并改成新值（和重命名一样直接改行），
//     让历史留在同一个主机、同一个项目分组里，不会「一半在旧主机、一半在新主机」；
//   - 清除覆盖只是回到自动：已有记录保持当前标签，从下一轮汇报起按原来的链重新算。

// WorkflowHostOverridePrefix 是主机覆盖在 system_settings 里的键前缀。
const WorkflowHostOverridePrefix = "wf_host_override:"

const (
	WorkflowHostOpSet   = "set"
	WorkflowHostOpClear = "clear"
)

// whereNotHostOverridden 给针对 feedback_sessions 的查询加上「所属工作流没有被用户固定主机」的条件。
// 凭据改主机名时会把用它的会话行的 host_name 一并改掉（credentials.go），被固定了主机的工作流必须排除在外，
// 否则覆盖设了、历史行却被凭据冲回去，同一个工作流的行就会出现两个主机。
// 这里用 substr 精确比较前缀，不用 LIKE：前缀里的下划线在 LIKE 里是通配符。
func whereNotHostOverridden(q *gorm.DB) *gorm.DB {
	n := len(WorkflowHostOverridePrefix)
	return q.Where("workflow_id NOT IN (SELECT substr(key, ?) FROM system_settings WHERE substr(key, 1, ?) = ?)",
		n+1, n, WorkflowHostOverridePrefix)
}

// workflowHostOverrideOn 读一个工作流的主机覆盖；没有设置（或工作流编号为空）返回空串。
// 它在事务里被汇报路径调用，所以接收 *gorm.DB：事务句柄与普通句柄都行。
func workflowHostOverrideOn(db *gorm.DB, workflowID string) (string, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return "", nil
	}
	var set model.SystemSetting
	if err := db.Where("key = ?", WorkflowHostOverridePrefix+wf).Take(&set).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(set.Value), nil
}

// WorkflowHostOverride 返回一个工作流的主机覆盖；没有设置返回空串。
func (s *Store) WorkflowHostOverride(ctx context.Context, workflowID string) (string, error) {
	return workflowHostOverrideOn(s.db.WithContext(ctx), workflowID)
}

// WorkflowProjectRef 是工作流所属项目的简要引用（预览里对比改前改后）。
type WorkflowProjectRef struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// WorkflowHostRequest 描述一次主机覆盖的改动：HostName 为空表示「清除覆盖，回到自动」。
type WorkflowHostRequest struct {
	WorkflowID string
	HostName   string
}

// WorkflowHostResult 是一次改动（或预演）的结果。
type WorkflowHostResult struct {
	WorkflowID string `json:"workflow_id"`
	Op         string `json:"op"` // set | clear
	// FromHost 是改前最近一轮会话的主机；FromOverride 是改前已有的覆盖（空 = 没有）；ToHost 是改后的覆盖（clear 时为空）。
	FromHost     string `json:"from_host"`
	FromOverride string `json:"from_override"`
	ToHost       string `json:"to_host"`
	// SessionsToMove / QueuedToMove 是需要改写（预演）或已改写（执行）的行数；Pending 是仍在等用户回复的轮次（只提示，不影响改动）。
	SessionsToMove int64 `json:"sessions_to_move"`
	QueuedToMove   int64 `json:"queued_to_move"`
	Pending        int64 `json:"pending"`
	// ProjectDir 是工作流最近一次带目录的汇报所在的目录（空 = 没有目录，也就谈不上项目归属）。
	// 项目成员按（主机，目录）认：主机变了，工作流可能移出原来的项目、或加入另一个项目——预览里把改前改后摆出来。
	// ProjectAfterKnown 为 false（清除覆盖）时，改后归属取决于下一轮汇报按原来的链算出的主机，现在算不出来。
	ProjectDir        string              `json:"project_dir,omitempty"`
	ProjectBefore     *WorkflowProjectRef `json:"project_before"`
	ProjectAfter      *WorkflowProjectRef `json:"project_after"`
	ProjectAfterKnown bool                `json:"project_after_known"`
	// Noop 表示改不改都一样（已经是这个覆盖、行也都是这个主机，或清除一个本来就没有的覆盖）。
	Noop    bool `json:"noop"`
	Applied bool `json:"applied"`
}

// SetWorkflowHost 设置或清除一个工作流的主机覆盖。
//
// apply=false 只做预演：返回改前画像、将要改写的行数与项目归属的前后对比，不写任何数据。
// apply=true 在单个事务里写覆盖并改写行，提交前校验结果（主机唯一为目标值、行数不变），任何一项不符就整体回滚。
// 改写用 UpdateColumns：保持 updated_at 不变，工作流不会「看起来刚刚活跃过」，最近活跃排序与「最近一次带目录的会话」都不受影响。
func (s *Store) SetWorkflowHost(ctx context.Context, req WorkflowHostRequest, apply bool) (*WorkflowHostResult, error) {
	wf := strings.TrimSpace(req.WorkflowID)
	if wf == "" {
		return nil, NewInvalidInputError("workflow_id 不能为空")
	}
	host, err := NormalizeWebHostName(req.HostName)
	if err != nil {
		return nil, err
	}

	res := &WorkflowHostResult{WorkflowID: wf, ToHost: host, Op: WorkflowHostOpSet}
	if host == "" {
		res.Op = WorkflowHostOpClear
	}

	run := func(db *gorm.DB) error {
		before, err := workflowBindingOf(db, wf)
		if err != nil {
			return err
		}
		res.Pending = before.Pending

		var last model.FeedbackSession
		switch err := db.Select("host_name").Where("workflow_id = ?", wf).Order("created_at DESC").Limit(1).Take(&last).Error; {
		case err == nil:
			res.FromHost = last.HostName
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return err
		}
		if res.FromOverride, err = workflowHostOverrideOn(db, wf); err != nil {
			return err
		}

		dirHost, dir := workflowDirOn(ctx, db, wf)
		res.ProjectDir = dir
		if dir != "" {
			if res.ProjectBefore, err = projectRefOn(ctx, db, dirHost, dir); err != nil {
				return err
			}
		}

		switch res.Op {
		case WorkflowHostOpSet:
			if err := db.Model(&model.FeedbackSession{}).Where("workflow_id = ? AND host_name != ?", wf, host).Count(&res.SessionsToMove).Error; err != nil {
				return err
			}
			if err := db.Model(&model.QueuedFeedback{}).Where("workflow_id = ? AND host_name != ?", wf, host).Count(&res.QueuedToMove).Error; err != nil {
				return err
			}
			res.Noop = res.FromOverride == host && res.SessionsToMove == 0 && res.QueuedToMove == 0
			if dir != "" {
				if res.ProjectAfter, err = projectRefOn(ctx, db, host, dir); err != nil {
					return err
				}
				res.ProjectAfterKnown = true
			}
		default:
			res.Noop = res.FromOverride == ""
		}
		if !apply || res.Noop {
			return nil
		}

		key := WorkflowHostOverridePrefix + wf
		if res.Op == WorkflowHostOpClear {
			if err := db.Where("key = ?", key).Delete(&model.SystemSetting{}).Error; err != nil {
				return err
			}
			res.Applied = true
			return nil
		}

		if err := db.Save(&model.SystemSetting{Key: key, Value: host, UpdatedAt: time.Now()}).Error; err != nil {
			return err
		}
		set := map[string]any{"host_name": host}
		if err := db.Model(&model.FeedbackSession{}).Where("workflow_id = ?", wf).UpdateColumns(set).Error; err != nil {
			return err
		}
		if err := db.Model(&model.QueuedFeedback{}).Where("workflow_id = ?", wf).UpdateColumns(set).Error; err != nil {
			return err
		}
		after, err := workflowBindingOf(db, wf)
		if err != nil {
			return err
		}
		if len(after.Hosts) != 1 || after.Hosts[0] != host {
			return fmt.Errorf("改主机后校验失败：主机应唯一为 %q，实际为 %q", host, after.Hosts)
		}
		if after.Sessions != before.Sessions || after.Queued != before.Queued || after.Pending != before.Pending {
			return fmt.Errorf("改主机后校验失败：行数发生变化（会话 %d→%d，排队 %d→%d，等待 %d→%d）",
				before.Sessions, after.Sessions, before.Queued, after.Queued, before.Pending, after.Pending)
		}
		res.Applied = true
		return nil
	}

	if apply {
		err = s.WithTx(ctx, run)
	} else {
		err = run(s.db.WithContext(ctx))
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

// projectRefOn 返回（主机，目录）所属项目的简要引用；没有归属返回 nil。
func projectRefOn(ctx context.Context, db *gorm.DB, host, dir string) (*WorkflowProjectRef, error) {
	p, err := projectOfDirOn(ctx, db, host, dir)
	if err != nil || p == nil {
		return nil, err
	}
	return &WorkflowProjectRef{ID: p.ID, Name: p.Name}, nil
}

// WorkflowHostInfo 是主机编辑对话框要看的当前状态：只给事实，不做「来源」推断。
type WorkflowHostInfo struct {
	WorkflowID string `json:"workflow_id"`
	// Host 是最近一轮会话的主机（侧栏与会话头部显示的就是它）；Override 是用户设的覆盖（空 = 没有）。
	Host     string `json:"host"`
	Override string `json:"override"`
	// CredentialName / CredentialHost 是最近一轮会话所用凭据及其绑定的主机（没用凭据或没绑主机则为空）；GlobalHost 是设置里的全局主机名。
	// 它们是覆盖被清除之后，下一轮汇报会重新参与计算的来源。
	CredentialName string              `json:"credential_name,omitempty"`
	CredentialHost string              `json:"credential_host,omitempty"`
	GlobalHost     string              `json:"global_host,omitempty"`
	ProjectDir     string              `json:"project_dir,omitempty"`
	Project        *WorkflowProjectRef `json:"project"`
}

// WorkflowHostInfoOf 读一个工作流当前的主机画像；工作流不存在返回 NotFound。
func (s *Store) WorkflowHostInfoOf(ctx context.Context, workflowID string) (*WorkflowHostInfo, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil, NewInvalidInputError("workflow_id 不能为空")
	}
	db := s.db.WithContext(ctx)
	if _, err := workflowBindingOf(db, wf); err != nil {
		return nil, err
	}
	info := &WorkflowHostInfo{WorkflowID: wf}

	var last model.FeedbackSession
	switch err := db.Select("host_name", "credential_id").Where("workflow_id = ?", wf).Order("created_at DESC").Limit(1).Take(&last).Error; {
	case err == nil:
		info.Host = last.HostName
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return nil, err
	}
	var err error
	if info.Override, err = workflowHostOverrideOn(db, wf); err != nil {
		return nil, err
	}
	if last.CredentialID != nil {
		var cred model.MCPCredential
		switch err := db.Select("name", "host_name").Where("id = ?", *last.CredentialID).Take(&cred).Error; {
		case err == nil:
			info.CredentialName, info.CredentialHost = cred.Name, strings.TrimSpace(cred.HostName)
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return nil, err
		}
	}
	if g, _ := s.GetGlobalAppSettingsWithDB(ctx, db); g != nil {
		info.GlobalHost = strings.TrimSpace(g.HostName)
	}
	dirHost, dir := workflowDirOn(ctx, db, wf)
	info.ProjectDir = dir
	if dir != "" {
		if info.Project, err = projectRefOn(ctx, db, dirHost, dir); err != nil {
			return nil, err
		}
	}
	return info, nil
}
