package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 会话自定义授权规则（#388，模型见 model.WorkflowPrompt 的 AuthRules / AuthLevel / AuthRev）。
//
// 授权档位（auth_profiles）是全局的「默认版本」，工作流各自选一档；这里是「自定义覆盖」：某个会话的 AuthRules 不为空时，
// 回执里的 auth: 行用它取代所选档位的规则与等级；清空（「恢复默认」）后照旧用档位。历史版本复用常驻提示词的版本表
// （workflow_prompt_revisions，字段名 auth，每个会话保留最近 model.PromptRevisionKeep 个）。
// 写入口只有 Web 登录态（internal/api/workflow_prompts.go）：智能体既不能自己放宽授权，session_params 也没有这个字段。

// AuthCustomNameSuffix 接在所选档位名称后面，作为自定义覆盖在 auth: 行里的名字：「标准授权·自定义」。
// 智能体与用户一眼能看出这一行不是档位原文；档位名称本身不会被改写。
const AuthCustomNameSuffix = "·自定义"

// NormalizeAuthCustom 把用户写的自定义授权整理成存库的形态：去掉控制字符，把所有空白（含换行、制表符）折成单个空格
// （auth: 行是单行文字，换行会让回执头多出莫名其妙的行），检查字数上限（与档位的规则摘要同一个上限）与等级。
//
// rules 整理后为空表示「恢复默认」：返回 ("", "", nil)，等级忽略。否则等级缺省按 L1，只接受 L0 / L1（大小写不敏感）。
func NormalizeAuthCustom(rules, level string) (string, string, error) {
	text, err := NormalizePromptText(rules, 1<<30)
	if err != nil {
		return "", "", err
	}
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return "", "", nil
	}
	if n := utf8.RuneCountInString(text); n > model.AuthProfileRulesMax {
		return "", "", NewInvalidInputError(fmt.Sprintf("最多 %d 个字，现在是 %d 个字，请删减后再保存（回执里的 auth: 行整行有 300 字上限）", model.AuthProfileRulesMax, n))
	}
	level = strings.ToUpper(strings.TrimSpace(level))
	if level == "" {
		level = model.AuthLevelL1
	}
	if level != model.AuthLevelL0 && level != model.AuthLevelL1 {
		return "", "", NewInvalidInputError("授权等级只能是 L0（只读，写入先问）或 L1（可回滚的改动直接做）；不可逆操作在任何等级下都要用户明确批准后才能执行")
	}
	return text, level, nil
}

// promptActor 把操作者名整理成能存进 64 字符列的样子（按字符截断，不切坏汉字）。
func promptActor(actor string) string {
	actor = strings.TrimSpace(actor)
	if utf8.RuneCountInString(actor) > 64 {
		actor = string([]rune(actor)[:64])
	}
	return actor
}

// SaveAuthCustom 保存会话自定义授权。规则与等级都和现有的一致时什么也不做（changed=false，不涨版本）；
// 否则 AuthRev 加一并写一条历史版本。规则为空表示「恢复默认」：同样涨版本、记一条空规则的历史（回滚到它就是恢复默认）；
// 从没自定义过的会话再「恢复默认」是什么也不做，也不建行。
func (s *Store) SaveAuthCustom(ctx context.Context, workflowID, rules, level, actor string, now time.Time) (model.WorkflowPrompt, bool, error) {
	wf := strings.TrimSpace(workflowID)
	if wf == "" {
		return model.WorkflowPrompt{}, false, NewInvalidInputError("workflow_id 不能为空")
	}
	rules, level, err := NormalizeAuthCustom(rules, level)
	if err != nil {
		return model.WorkflowPrompt{}, false, err
	}
	actor = promptActor(actor)
	var out model.WorkflowPrompt
	changed := false
	err = s.WithTx(ctx, func(tx *gorm.DB) error {
		var row model.WorkflowPrompt
		err := tx.Where("workflow_id = ?", wf).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			row = model.WorkflowPrompt{WorkflowID: wf}
		} else if err != nil {
			return err
		}
		out = row
		if row.AuthRules == rules && row.AuthLevel == level {
			return nil
		}
		row.AuthRules, row.AuthLevel = rules, level
		row.AuthRev++
		row.UpdatedAt = now
		row.UpdatedBy = actor
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		rev := model.WorkflowPromptRevision{
			WorkflowID: wf, Field: model.PromptFieldAuth, Rev: row.AuthRev,
			Text: rules, Level: level, Actor: actor, CreatedAt: now,
		}
		if err := tx.Create(&rev).Error; err != nil {
			return err
		}
		if err := prunePromptRevisions(tx, wf, model.PromptFieldAuth); err != nil {
			return err
		}
		out = row
		changed = true
		return nil
	})
	if err != nil {
		return model.WorkflowPrompt{}, false, err
	}
	return out, changed, nil
}

// RestoreAuthRevision 把某个历史版本的规则与等级存成新的当前版本（版本号继续往前走，不改写历史）。
// 历史里空规则的版本就是「恢复默认」，回滚到它同样清掉自定义。
func (s *Store) RestoreAuthRevision(ctx context.Context, workflowID string, revisionID uint, actor string, now time.Time) (model.WorkflowPrompt, bool, error) {
	wf := strings.TrimSpace(workflowID)
	var rev model.WorkflowPromptRevision
	err := s.db.WithContext(ctx).
		Where("id = ? AND workflow_id = ? AND field = ?", revisionID, wf, model.PromptFieldAuth).Take(&rev).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.WorkflowPrompt{}, false, NewNotFoundError("没有这个历史版本")
	}
	if err != nil {
		return model.WorkflowPrompt{}, false, err
	}
	return s.SaveAuthCustom(ctx, wf, rev.Text, rev.Level, actor, now)
}

// AuthResolution 是某个工作流此刻的授权解析结果。
type AuthResolution struct {
	// Base 是工作流选用的档位（没选或选的档位已被删则是默认档位）：自定义覆盖之前的「默认版本」。
	Base *model.AuthProfile
	// Effective 是回执里 auth: 行实际用的档位：没有自定义时就是 Base；有自定义时是覆盖后的副本——
	// 名称接上 AuthCustomNameSuffix，等级与规则取自定义的，ID 仍是 Base.ID（签名里的档位编号照旧）。
	Effective *model.AuthProfile
	// Custom 为真表示本会话有自定义覆盖；Rev 是它的版本号。
	Custom bool
	Rev    int
}

// ResolveWorkflowAuth 解析工作流的授权：先按所选档位解析出 Base，再看会话有没有自定义覆盖。
// 没有自定义的工作流只多一次主键查询（取提示词行），结果与升级之前逐字一致（Effective 就是 Base）。
func (s *Store) ResolveWorkflowAuth(ctx context.Context, workflowID string, profileID uint) (AuthResolution, error) {
	base, err := s.ResolveAuthProfile(ctx, profileID)
	if err != nil {
		return AuthResolution{}, err
	}
	res := AuthResolution{Base: base, Effective: base}
	prompt, err := s.GetWorkflowPrompt(ctx, workflowID)
	if err != nil {
		return AuthResolution{}, err
	}
	if prompt.AuthRules == "" {
		return res, nil
	}
	eff := *base
	eff.Name = base.Name + AuthCustomNameSuffix
	eff.Level = prompt.AuthLevel
	if eff.Level == "" {
		eff.Level = model.AuthLevelL1
	}
	eff.Rules = prompt.AuthRules
	res.Effective, res.Custom, res.Rev = &eff, true, prompt.AuthRev
	return res, nil
}
