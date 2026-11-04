package guiwake

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SelectorsVersion 是内置选择器表的版本标识：Cursor 改版、我们调整默认值时递增，probe 会把它带回 Hub，便于对照。
const SelectorsVersion = "cursor-agents/3.27-2026-10-30"

// maxSelectorBytes 是单个选择器 / 文案覆盖值的字节上限。
const maxSelectorBytes = 300

// Selectors 是「Cursor Agents」窗口里各个元素的选择器与界面文案。
//
// 默认值来自 2026-10-30 对 Cursor 3.27.x（Chrome 148）窗口的只读观察与用户的 cursor-ui-cdp skill；这些属性不是公开稳定的接口，
// Cursor 升级后可能变，所以整张表可以被主机所有者在本机的同意文件里逐项覆盖（见 Consent.Selectors），而不是写死在代码里。
// 它整体以 JSON 字面量传进页面里的固定函数——页面里执行的脚本是源码里的常量，选择器只是数据。
type Selectors struct {
	Version string `json:"version"`

	Sidebar    string `json:"sidebar"`    // 侧栏容器：必须恰好 1 个
	Row        string `json:"row"`        // 侧栏里的一个会话行
	RowIDAttr  string `json:"rowIdAttr"`  // 会话行上的对话编号属性
	RepoGroup  string `json:"repoGroup"`  // 仓库分组容器
	RepoAttr   string `json:"repoAttr"`   // 仓库分组上的仓库标识属性
	RowTrigger string `json:"rowTrigger"` // 行里可点击的触发元素（选中状态也读它）

	SelectedAttr  string `json:"selectedAttr"`  // 选中时触发元素上的属性名
	SelectedValue string `json:"selectedValue"` // 选中时的属性值
	RowState      string `json:"rowState"`      // 行里的状态图标（读它的 aria-label）
	StateRunning  string `json:"stateRunning"`  // 运行中的状态文案
	StateDone     string `json:"stateDone"`     // 已完成的状态文案

	Shell       string `json:"shell"`       // 会话面板
	ShellIDAttr string `json:"shellIdAttr"` // 会话面板上的对话编号属性
	Editor      string `json:"editor"`      // 提示词输入框（contenteditable）
	// EditorIDAttr 是输入框上的对话编号属性；新建会话的输入框上它可能为空或不存在。
	EditorIDAttr string `json:"editorIdAttr"`
	Composer     string `json:"composer"`     // 输入区容器（找不到时向上找含提交按钮的祖先）
	Submit       string `json:"submit"`       // 提交按钮
	SubmitSend   string `json:"submitSend"`   // 提交按钮 aria-label：有文字、可发送
	SubmitStop   string `json:"submitStop"`   // 提交按钮 aria-label：运行中、停止
	SubmitActive string `json:"submitActive"` // 提交按钮 data-state：可用

	NewAgent string `json:"newAgent"` // 仓库分组里的 New Agent 按钮
	Bubble   string `json:"bubble"`   // 会话面板里的一条消息
	Blockers string `json:"blockers"` // 阻断元素（对话框 / 确认 / 错误提示）；只数「可见」的
}

// DefaultSelectors 返回内置默认。
func DefaultSelectors() Selectors {
	return Selectors{
		Version: SelectorsVersion,

		Sidebar:    "#glass-sidebar",
		Row:        "[data-sidebar-file-drop-agent-id]",
		RowIDAttr:  "data-sidebar-file-drop-agent-id",
		RepoGroup:  "[data-agent-drop-section-id]",
		RepoAttr:   "data-agent-drop-section-id",
		RowTrigger: "[data-sidebar-row-trigger]",

		SelectedAttr:  "aria-current",
		SelectedValue: "page",
		RowState:      `[data-sidebar-row-leading-icon] [role="img"][aria-label]`,
		StateRunning:  "In progress",
		StateDone:     "Completed",

		Shell:        "[data-agent-panel-conversation-shell][data-glass-agent-id]",
		ShellIDAttr:  "data-glass-agent-id",
		Editor:       `[role="textbox"][aria-label="Prompt"]`,
		EditorIDAttr: "data-sidebar-file-drop-editor-agent-id",
		Composer:     ".agent-panel-followup-input",
		Submit:       ".ui-prompt-input-submit-button",
		SubmitSend:   "Send message",
		SubmitStop:   "Stop generation",
		SubmitActive: "active",

		NewAgent: `button[aria-label="New Agent"]`,
		Bubble:   `[id^="bubble-"]`,
		Blockers: `[role="dialog"],[role="alertdialog"]`,
	}
}

// selectorKeys 是可覆盖的键（即 JSON 字段名）。
func selectorKeys() []string {
	raw, _ := json.Marshal(DefaultSelectors())
	var m map[string]string
	_ = json.Unmarshal(raw, &m)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// WithOverrides 返回应用覆盖之后的副本。覆盖只接受已知的键、非空的字符串、不超过 maxSelectorBytes、
// 合法 UTF-8 且没有控制字符；其余一律报错（宁可整体失败，也不静默忽略一个写错的键）。
// CSS 选择器本身的语法在页面里校验（selector_invalid）。
func (s Selectors) WithOverrides(o map[string]string) (Selectors, error) {
	if len(o) == 0 {
		return s, nil
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return s, err
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return s, err
	}
	for k, v := range o {
		if _, known := m[k]; !known {
			return s, fmt.Errorf("selectors: 未知的键 %q", k)
		}
		if v == "" {
			return s, fmt.Errorf("selectors.%s 不能为空", k)
		}
		if len(v) > maxSelectorBytes {
			return s, fmt.Errorf("selectors.%s 过长（上限 %d 字节）", k, maxSelectorBytes)
		}
		if !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
			return s, fmt.Errorf("selectors.%s 含有非法字符", k)
		}
		m[k] = v
	}
	merged, err := json.Marshal(m)
	if err != nil {
		return s, err
	}
	var out Selectors
	if err := json.Unmarshal(merged, &out); err != nil {
		return s, err
	}
	return out, nil
}

// cssKeys 是值为 CSS 选择器的字段（页面里要逐个试一下语法）。
var cssKeys = []string{"sidebar", "row", "repoGroup", "rowTrigger", "rowState", "shell", "editor", "composer", "submit", "newAgent", "bubble", "blockers"}
