package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// ModeInfo 是某个工作流此刻的异步对话状态：用户的开关、有效模式的判定、选用的档位。
type ModeInfo struct {
	WorkflowID string
	Row        model.WorkflowMode // 没有行时只有 WorkflowID 有值
	State      asyncmode.State
	HookSeen   time.Time // 最近一次见到该工作流的 hook；零值表示没见过（落库节流，重启后恢复，见 RestoreHookSeen）
	// Profile 只在开启过异步的工作流上解析（回执里的 auth: 行要用）；
	// 没开启过的工作流不付这次查询的代价，也不需要它——界面要展示默认档位时自己取。
	// 本会话有自定义授权（#388）时它是覆盖后的结果（见 AuthResolution.Effective），签名与 auth: 行都以它为准。
	Profile *model.AuthProfile
	// AuthBase 是工作流选用的档位本身（自定义覆盖之前）；AuthCustom 表示 Profile 是自定义覆盖后的结果。与 Profile 一样只在开启过异步时才有。
	AuthBase   *model.AuthProfile
	AuthCustom bool
}

// Signature 是「智能体该知道的模式状态」的签名（模式、降级原因、实际生效的档位及其内容）；从未开启过为空串。
func (m ModeInfo) Signature() string {
	if !m.State.Ever || m.Profile == nil {
		return ""
	}
	return asyncmode.Signature(m.State, m.Profile.ID, asyncmode.Profile{Name: m.Profile.Name, Level: m.Profile.Level, Rules: m.Profile.Rules})
}

// WorkflowModeInfo 读取并判定某个工作流的异步状态。热路径（每条回执都会问一次）：
// 没开启过异步的工作流只多一次主键查询。
func (s *Store) WorkflowModeInfo(ctx context.Context, workflowID string, now time.Time) (ModeInfo, error) {
	wf := strings.TrimSpace(workflowID)
	info := ModeInfo{WorkflowID: wf, Row: model.WorkflowMode{WorkflowID: wf}}
	if wf == "" {
		return info, nil
	}
	var row model.WorkflowMode
	err := s.db.WithContext(ctx).Where("workflow_id = ?", wf).Take(&row).Error
	switch {
	case err == nil:
		info.Row = row
	case errors.Is(err, gorm.ErrRecordNotFound):
	default:
		return info, err
	}
	if at, ok := s.HookLastSeen(wf); ok {
		info.HookSeen = at
	}
	info.State = asyncmode.Evaluate(asyncmode.Input{
		Enabled: info.Row.AsyncEnabled, Ever: info.Row.EverEnabled, HookSeen: info.HookSeen, Now: now,
	})
	if info.State.Ever {
		res, err := s.ResolveWorkflowAuth(ctx, wf, info.Row.ProfileID)
		if err != nil {
			return info, err
		}
		info.Profile, info.AuthBase, info.AuthCustom = res.Effective, res.Base, res.Custom
	}
	return info, nil
}

// WorkflowProfileSelection 返回工作流自己选的授权档位编号（0 = 跟随默认档位）；没有行也是 0。
// 会话授权对话框要据此解析「默认版本」（见 ResolveWorkflowAuth），不必走完整的 WorkflowModeInfo。
func (s *Store) WorkflowProfileSelection(ctx context.Context, workflowID string) (uint, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return 0, nil
	}
	var ids []uint
	if err := s.db.WithContext(ctx).Model(&model.WorkflowMode{}).Where("workflow_id = ?", wf).Limit(1).Pluck("profile_id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	return ids[0], nil
}

// IsAsyncEffective 回答「这个工作流此刻是不是有效的异步模式」。出错一律按同步处理（同步是安全的默认）。
func (s *Store) IsAsyncEffective(ctx context.Context, workflowID string, now time.Time) bool {
	info, err := s.WorkflowModeInfo(ctx, workflowID, now)
	return err == nil && info.State.Effective
}

// ModePatch 是修改工作流异步状态的入参：只改非 nil 的字段。
type ModePatch struct {
	Enabled   *bool
	ProfileID *uint // 0 表示跟随默认档位
	// StrictWrapup 开关「严格收尾门」（#232 D2）：true = 开（默认），false = 关、未完成任务不再挡收尾。
	StrictWrapup *bool
}

// UpdateWorkflowMode 开关异步对话 / 选档位。
//
// 开启不再要求先见过 hook（#271）：用户可以提前开着。没见过 hook、或 hook 已过期时，有效模式（asyncmode.Evaluate）
// 一律是同步，原因记作 no_hook / hook_stale，回执里写「已开启但暂未生效」；hook 一出现就自动转成异步，
// 不需要再操作一次。关闭永远允许，关掉之后与从没开过时的行为一致。
func (s *Store) UpdateWorkflowMode(ctx context.Context, workflowID string, patch ModePatch, now time.Time) (ModeInfo, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return ModeInfo{}, NewInvalidInputError("workflow_id 不能为空")
	}
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var row model.WorkflowMode
		err := tx.Where("workflow_id = ?", wf).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			row = model.WorkflowMode{WorkflowID: wf}
		} else if err != nil {
			return err
		}
		if patch.ProfileID != nil {
			if *patch.ProfileID != 0 {
				var n int64
				if err := tx.Model(&model.AuthProfile{}).Where("id = ?", *patch.ProfileID).Count(&n).Error; err != nil {
					return err
				}
				if n == 0 {
					return NewNotFoundError("授权档位不存在")
				}
			}
			row.ProfileID = *patch.ProfileID
		}
		if patch.StrictWrapup != nil {
			if off := !*patch.StrictWrapup; row.StrictWrapupOff != off {
				row.StrictWrapupOff = off
				row.GateReleased = false // 口径一变，上一轮的「本次放行」与「收尾追问已用完」的记录作废
				row.StopNoteAt, row.StopNoteN = nil, 0
			}
		}
		if patch.Enabled != nil {
			switch {
			case *patch.Enabled && !row.AsyncEnabled:
				row.AsyncEnabled = true
				row.EverEnabled = true
				t := now
				row.EnabledAt = &t
			case !*patch.Enabled:
				row.AsyncEnabled = false
			}
		}
		row.UpdatedAt = now
		return tx.Save(&row).Error
	})
	if err != nil {
		return ModeInfo{}, err
	}
	return s.WorkflowModeInfo(ctx, wf, now)
}

// MarkModeTold 记下「已经把当前模式状态告诉了智能体」（签名见 asyncmode.Signature）。
func (s *Store) MarkModeTold(ctx context.Context, workflowID, sig string) error {
	return s.db.WithContext(ctx).Model(&model.WorkflowMode{}).
		Where("workflow_id = ?", strings.TrimSpace(workflowID)).
		Update("told_sig", sig).Error
}

// AsyncDefaultNonBlocking 返回全局设置里「异步下默认不阻塞」（#369 / E1）：没存过、读不到设置时都按开（新默认）。
// 只在 interactive_feedback 没写 wait 且工作流的异步对话已生效时才会被问到。
func (s *Store) AsyncDefaultNonBlocking(ctx context.Context) bool {
	gs, err := s.GetGlobalAppSettings(ctx)
	if err != nil || gs == nil {
		return true
	}
	return gs.AsyncDefaultNonBlocking
}

// ResetWrapupOnReply 用户回复了：上一轮的「本次放行」与「收尾追问已用完」记录一并复位，下一轮的收尾判定重新开始（#376）。
// 没有需要复位的内容时什么都不做。
func (s *Store) ResetWrapupOnReply(ctx context.Context, workflowID string) error {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return nil
	}
	return s.db.WithContext(ctx).Model(&model.WorkflowMode{}).
		Where("workflow_id = ? AND (gate_released = ? OR stop_note_at IS NOT NULL)", wf, true).
		Updates(map[string]any{"gate_released": false, "stop_note_at": nil, "stop_note_n": 0}).Error
}
