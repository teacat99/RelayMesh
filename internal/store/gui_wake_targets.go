package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// GUI 客户端唤醒（#295）的目标配置：一个工作流的唤醒要交给哪台装着 Cursor 的主机、
// 新建会话时在 Cursor 侧栏的哪个仓库分组里点 New Agent、输入什么文字。
//
// 保存在 system_settings 的一个键里（JSON，沿用 terminal_launchers 的做法，不新增表）：整份读、整份写，
// 条目很少、改得很少，不需要单条增删。读：登录；写：刚刚解锁（见 internal/terminal/gui_wake_api.go）。
// 这里的配置只是「路由」——真正能不能动手由主机所有者在本机的同意文件决定，Hub 改不了它。

// GuiWakeTargetsKey 是目标配置在 system_settings 表里的键，值是 JSON（见 GuiWakeConfig）。
const GuiWakeTargetsKey = "gui_wake_targets"

// 目标配置的取值范围。
const (
	MaxGuiWakeTargets = 50
	// MaxGuiWakeWorkflowRunes 与会话守护 / 预设里的工作流编号同一个上限。目标编号沿用预设编号的写法（launcherIDRe：字母数字下划线连字符，最长 40）。
	MaxGuiWakeWorkflowRunes = MaxGuardWorkflowRunes
)

// 唤醒词的来源（GuiWakeTarget.TextMode）。
const (
	// GuiTextTemplate 渲染现有的唤醒词模板（与 CLI 唤醒同一套文字与变量，默认）。
	GuiTextTemplate = "template"
	// GuiTextPlain 只发一句简短的「继续」；只对续聊开放——新会话的初始提示词必须带 %workflow 才接得进 RelayMesh。
	GuiTextPlain = "plain"
)

// ErrInvalidGuiWake 表示 GUI 唤醒的目标配置不合法；错误信息可以直接展示给用户。
var ErrInvalidGuiWake = errors.New("GUI 唤醒目标配置不合法")

// GuiWakeTarget 是一个工作流的 GUI 唤醒目标。
type GuiWakeTarget struct {
	ID         string `json:"id"`
	WorkflowID string `json:"workflow_id"`
	// Host 是装着 Cursor 的那台主机的机器码（常见情形是一台 Windows 桌面，不是项目所在的 Linux 主机）。
	Host string `json:"host"`
	// Repo 是 Cursor 侧栏里的仓库分组标识（repo:github.com/owner/name）。新建会话必填；续聊可空（给了就核对行所在的分组）。
	Repo string `json:"repo,omitempty"`
	// TextMode 是 GuiTextTemplate（默认）或 GuiTextPlain。
	TextMode string `json:"text_mode,omitempty"`
}

// GuiWakeDefault 是没有专属目标的工作流使用的默认目标。
type GuiWakeDefault struct {
	Host     string `json:"host"`
	Repo     string `json:"repo,omitempty"`
	TextMode string `json:"text_mode,omitempty"`
}

// GuiWakeConfig 是整份 GUI 唤醒目标配置。
type GuiWakeConfig struct {
	Targets []GuiWakeTarget `json:"targets"`
	Default *GuiWakeDefault `json:"default,omitempty"`
}

// ResolvedGuiTarget 是为某个工作流解析出来的目标。
type ResolvedGuiTarget struct {
	Host     string
	Repo     string
	TextMode string
	// Source 是它从哪来：目标编号，或 "default"。
	Source string
}

// Resolve 为工作流找目标：先找专属目标（工作流编号完全相同），没有再用默认目标；都没有返回 false。
func (c GuiWakeConfig) Resolve(workflowID string) (ResolvedGuiTarget, bool) {
	wf := strings.TrimSpace(workflowID)
	if wf != "" {
		for _, t := range c.Targets {
			if t.WorkflowID == wf {
				return ResolvedGuiTarget{Host: t.Host, Repo: t.Repo, TextMode: normGuiTextMode(t.TextMode), Source: t.ID}, true
			}
		}
	}
	if d := c.Default; d != nil && d.Host != "" {
		return ResolvedGuiTarget{Host: d.Host, Repo: d.Repo, TextMode: normGuiTextMode(d.TextMode), Source: "default"}, true
	}
	return ResolvedGuiTarget{}, false
}

// normGuiTextMode 把空值（存量 / 省略）规整成默认的 template；不认识的值原样返回，交给 Validate 拒绝。
func normGuiTextMode(m string) string {
	m = strings.ToLower(strings.TrimSpace(m))
	if m == "" {
		return GuiTextTemplate
	}
	return m
}

// Normalize 规整各字段：全部去首尾空白，文字来源按小写、空值归为 template；不改调用方的数据。
func (c GuiWakeConfig) Normalize() GuiWakeConfig {
	out := GuiWakeConfig{Targets: make([]GuiWakeTarget, 0, len(c.Targets))}
	for _, t := range c.Targets {
		out.Targets = append(out.Targets, GuiWakeTarget{
			ID:         strings.TrimSpace(t.ID),
			WorkflowID: strings.TrimSpace(t.WorkflowID),
			Host:       strings.TrimSpace(t.Host),
			Repo:       strings.TrimSpace(t.Repo),
			TextMode:   normGuiTextMode(t.TextMode),
		})
	}
	if d := c.Default; d != nil {
		out.Default = &GuiWakeDefault{
			Host:     strings.TrimSpace(d.Host),
			Repo:     strings.TrimSpace(d.Repo),
			TextMode: normGuiTextMode(d.TextMode),
		}
	}
	return out
}

func validateGuiHost(host string) error {
	if !termproto.ValidMachineCode(host) {
		return fmt.Errorf("%w：请填写装着 Cursor 的那台主机的机器码", ErrInvalidGuiWake)
	}
	return nil
}

func validateGuiRepo(repo string) error {
	if repo == "" {
		return nil
	}
	if p := termproto.GuiRepoProblem(repo); p != "" {
		return fmt.Errorf("%w：仓库标识要写成 repo:github.com/owner/name 这样（%s）", ErrInvalidGuiWake, p)
	}
	return nil
}

func validateGuiTextMode(mode string) error {
	switch mode {
	case GuiTextTemplate, GuiTextPlain:
		return nil
	}
	return fmt.Errorf("%w：文字来源只能是 %s 或 %s", ErrInvalidGuiWake, GuiTextTemplate, GuiTextPlain)
}

// Validate 检查一份（已规整的）配置；错误信息面向用户，并带上出问题的条目。
func (c GuiWakeConfig) Validate() error {
	if len(c.Targets) > MaxGuiWakeTargets {
		return fmt.Errorf("%w：最多 %d 条目标，现在是 %d 条", ErrInvalidGuiWake, MaxGuiWakeTargets, len(c.Targets))
	}
	ids := make(map[string]bool, len(c.Targets))
	flows := make(map[string]bool, len(c.Targets))
	for i, t := range c.Targets {
		at := func(msg string) error { return fmt.Errorf("%w：第 %d 条目标 %s", ErrInvalidGuiWake, i+1, msg) }
		switch {
		case !launcherIDRe.MatchString(t.ID):
			return at("的编号格式不正确（只能用字母、数字、下划线、连字符，最长 40 个）")
		case ids[t.ID]:
			return at("的编号与前面的重复")
		case t.WorkflowID == "":
			return at("没有填工作流编号")
		case utf8.RuneCountInString(t.WorkflowID) > MaxGuiWakeWorkflowRunes:
			return at(fmt.Sprintf("的工作流编号最长 %d 个字", MaxGuiWakeWorkflowRunes))
		case hasControlRune(t.WorkflowID):
			return at("的工作流编号里不能有控制字符")
		case flows[t.WorkflowID]:
			return at("的工作流已经有别的目标了：一个工作流只能有一个目标")
		}
		ids[t.ID], flows[t.WorkflowID] = true, true
		if err := validateGuiHost(t.Host); err != nil {
			return at("的主机机器码不正确")
		}
		if err := validateGuiRepo(t.Repo); err != nil {
			return err
		}
		if err := validateGuiTextMode(t.TextMode); err != nil {
			return err
		}
	}
	if d := c.Default; d != nil {
		if err := validateGuiHost(d.Host); err != nil {
			return fmt.Errorf("%w：默认目标的主机机器码不正确", ErrInvalidGuiWake)
		}
		if err := validateGuiRepo(d.Repo); err != nil {
			return err
		}
		if err := validateGuiTextMode(d.TextMode); err != nil {
			return err
		}
	}
	return nil
}

// decodeGuiWakeConfig 容忍损坏的存档：解析失败按空配置处理；不合法、重复的条目逐条丢掉，超出数量上限的截断。
// 宁可少几条目标，也不要把一条坏数据交给唤醒流程去执行。
func decodeGuiWakeConfig(raw string) GuiWakeConfig {
	var doc GuiWakeConfig
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return GuiWakeConfig{Targets: []GuiWakeTarget{}}
	}
	doc = doc.Normalize()
	out := GuiWakeConfig{Targets: make([]GuiWakeTarget, 0, len(doc.Targets))}
	for _, t := range doc.Targets {
		if len(out.Targets) >= MaxGuiWakeTargets {
			break
		}
		next := GuiWakeConfig{Targets: append(append([]GuiWakeTarget(nil), out.Targets...), t)}
		if next.Validate() == nil {
			out.Targets = next.Targets
		}
	}
	if d := doc.Default; d != nil {
		if (GuiWakeConfig{Default: d}).Validate() == nil {
			out.Default = d
		}
	}
	return out
}

// GetGuiWakeConfig 读出整份目标配置；从没保存过返回空配置（Targets 不是 nil）。
func (s *Store) GetGuiWakeConfig(ctx context.Context) (GuiWakeConfig, error) {
	var rec model.SystemSetting
	err := s.db.WithContext(ctx).Where("key = ?", GuiWakeTargetsKey).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return GuiWakeConfig{Targets: []GuiWakeTarget{}}, nil
		}
		return GuiWakeConfig{}, err
	}
	return decodeGuiWakeConfig(rec.Value), nil
}

// PutGuiWakeConfig 校验并整份保存目标配置；返回规整后实际保存的内容。校验不通过时不写库，错误可直接展示给用户。
func (s *Store) PutGuiWakeConfig(ctx context.Context, cfg GuiWakeConfig) (GuiWakeConfig, error) {
	cfg = cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return GuiWakeConfig{}, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return GuiWakeConfig{}, err
	}
	err = s.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Save(&model.SystemSetting{Key: GuiWakeTargetsKey, Value: string(raw), UpdatedAt: time.Now()}).Error
	})
	if err != nil {
		return GuiWakeConfig{}, err
	}
	return cfg, nil
}
