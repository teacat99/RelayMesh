package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// TerminalPrefsKey 是终端偏好在 system_settings 表里的键，值是 JSON（见 TerminalPrefs）。
const TerminalPrefsKey = "terminal_prefs"

// 终端偏好的取值范围；0 一律表示「关闭 / 不限制」。
const (
	// 固定终端列数（宽度保持）：小于 40 列几乎没法用，大于 400 列即使缩到最小字号也放不进手机屏幕。
	MinFixedCols = 40
	MaxFixedCols = 400
	// 单会话记录保留的输出行数上限：小于 5000 行连一屏回看都不够；上限 1000 万行只是防止填错数字，实际受字节配额约束。
	MinRecordMaxLines = 5000
	MaxRecordMaxLines = 10_000_000
	// 终端记录在主机上的保留天数（服务端下发的上限）：0 表示不额外限制；1 天起，约十年封顶（防止填错数字，不是业务上限）。
	MinRecordDays = 1
	MaxRecordDays = 3650
	// 模型运行记录在 Hub 库里的保留天数：不允许 0——永不按天清理等于把「只靠条数上限兜底」交给了一个容易误填的数字。
	MinRunDays = 1
	MaxRunDays = 3650
	// DefaultRunDays 是模型运行记录保留天数没有设置过时的内置默认值。
	DefaultRunDays = 30
)

// 「智能体发起的运行」的频率限额（#385）。这四个数字是为「两个管理 Agent 互相唤醒形成循环」设的刹车，不是为了限制正常使用，
// 所以每一项都有下限（至少 1）与上限，**没有「不限」这一档**：避免一不小心把刹车整个关掉。
// 默认值就是没在界面里设置过时生效的值；它们必须落在各自的上下限之内（有测试守着）。
const (
	// 同一个管理 Agent 同时最多几条自己发起的运行在进行。
	MinAgentRunConcurrent     = 1
	MaxAgentRunConcurrent     = 10
	DefaultAgentRunConcurrent = 5
	// 同一个管理 Agent 每小时最多发起几次。
	MinAgentRunPerHour     = 1
	MaxAgentRunPerHour     = 60
	DefaultAgentRunPerHour = 20
	// 所有管理 Agent 合计 24 小时最多发起几次（熔断，与调用方无关）。
	MinAgentRunPerDay     = 1
	MaxAgentRunPerDay     = 300
	DefaultAgentRunPerDay = 100
	// 同一个预设两次由 Agent 发起的运行之间至少隔多少秒：30 秒到 60 分钟。
	MinAgentRunPresetGapSeconds     = 30
	MaxAgentRunPresetGapSeconds     = 3600
	DefaultAgentRunPresetGapSeconds = 120
)

// 「GUI 唤醒」与「自动续跑」的次数限额（#385 追加：用户在 Q325 选了 b）。它们与上面四项放在设置页的同一个小节里，
// 规矩也一样：每一项有下限（至少 1）与上限，**没有「不限」这一档**；默认值就是此前写死在代码里的数字（20 与 3），
// 没动过设置的安装行为不变。默认值必须落在上下限之内（有测试守着）。
const (
	// 同一个工作流 24 小时内最多 GUI 唤醒几次。这条路径是人在网页上点的，同一个工作流同一动作两次尝试至少隔 1 分钟、
	// 结果不确定还要冷却 5 分钟；上限定在 100，是为了让账本（回看 terminal.guiAuditScan 条审计）在上限内始终数得清。
	MinGuiWakeDaily     = 1
	MaxGuiWakeDaily     = 100
	DefaultGuiWakeDaily = 20
	// 同一个预设 24 小时内最多自动续跑几次（续跑出来的运行连续跑满判定时长就算成功、次数清零）。上限定在 10：
	// 退避是 5 / 20 / 60 分钟（第 4 次起都是 60 分钟），另有「连续 2 次续跑都没有进展就熔断」，再大的次数也拦得住死循环。
	MinAutoResumeMax     = 1
	MaxAutoResumeMax     = 10
	DefaultAutoResumeMax = 3
)

// ErrInvalidTerminalPrefs 表示偏好的取值超出范围；错误信息可以直接展示给用户。
var ErrInvalidTerminalPrefs = errors.New("终端偏好取值不合法")

// TerminalPrefs 是终端的服务端偏好：保存在 Hub 里，所有浏览器共享，换设备查看时保持一致。
type TerminalPrefs struct {
	// FixedCols 大于 0 时开启「宽度保持」：每个会话的终端都固定为这个列数，浏览器窗口再窄也不改变，
	// 窗口放不下就缩小字号去适配；0 表示关闭，终端宽度跟随浏览器窗口（默认）。
	FixedCols int `json:"fixed_cols"`
	// RecordMaxLines 大于 0 时开启「终端限高」：每个会话在主机上的记录至少保留最近这么多行输出，
	// 更早的内容按分段滚动丢弃；0 表示不按行数限制（默认，仍受字节配额约束）。
	RecordMaxLines int `json:"record_max_lines"`
	// AgentAutoUpgrade 是 Hub 的「Agent 自动升级」总闸（默认关）：关着时，Hub 对主机 Agent 的版本检查一律回答「不提供」，
	// 即使某台主机的所有者已经在本机开启了自动升级。打开它并不会让任何主机自动升级——每台主机仍需要它的所有者在本机同意。
	AgentAutoUpgrade bool `json:"agent_auto_upgrade"`

	// 以下三项是「记录与保留」里可以在界面上改的服务端策略（#363）。它们都是可空的：nil 表示「没在界面里设置过」，
	// 沿用环境变量 / 内置默认；非 nil 表示界面上显式设置的值，覆盖环境变量并在重启后仍然生效（存在库里）。
	// 指针指向的值创建后不再修改（读写各方都按值传递这个结构体，改动一律换一个新指针），所以浅拷贝是安全的。

	// RecordDays 是终端记录在主机上的保留天数上限（下发给各主机，只会让主机本机的配置更严）。
	// nil：沿用 RELAYMESH_TERMINAL_RECORD_DAYS；0：不额外限制（按主机本机配置）；N：N 天。
	RecordDays *int `json:"record_days,omitempty"`
	// RunDays 是模型运行记录在 Hub 库里的保留天数（只清理已结束的）。nil：内置默认 DefaultRunDays 天。
	RunDays *int `json:"run_days,omitempty"`
	// RecordEncrypt 是记录加密开关。nil：沿用 RELAYMESH_RECORD_ENCRYPT；非 nil：以它为准。
	RecordEncrypt *bool `json:"record_encrypt,omitempty"`

	// 以下四项是「智能体发起的运行」的频率限额（#385）：nil 表示没在界面里设置过，用内置默认（DefaultAgentRun*）；
	// 非 nil 是界面上设置的值，对下一次调用立刻生效、重启后仍然生效。取值范围见 MinAgentRun* / MaxAgentRun*，没有「不限」这一档。
	// 同样遵守上面的约定：指针指向的值创建后不再修改。

	// AgentRunMaxConcurrent：同一个管理 Agent 同时最多几条自己发起的运行在进行。
	AgentRunMaxConcurrent *int `json:"agent_run_max_concurrent,omitempty"`
	// AgentRunMaxPerHour：同一个管理 Agent 每小时最多发起几次。
	AgentRunMaxPerHour *int `json:"agent_run_max_per_hour,omitempty"`
	// AgentRunMaxPerDay：所有管理 Agent 合计 24 小时最多发起几次。
	AgentRunMaxPerDay *int `json:"agent_run_max_per_day,omitempty"`
	// AgentRunPresetGapSeconds：同一个预设两次由 Agent 发起的运行之间至少隔多少秒。
	AgentRunPresetGapSeconds *int `json:"agent_run_preset_gap_seconds,omitempty"`

	// 以下两项是同一小节里另外两条运行路径的次数限额（#385 追加，Q325 选 b）：nil = 没在界面里设置过，用内置默认
	// （DefaultGuiWakeDaily / DefaultAutoResumeMax）；取值范围见 MinGuiWakeDaily… / MinAutoResumeMax…，没有「不限」这一档。
	// 同样遵守上面的约定：指针指向的值创建后不再修改。

	// GuiWakeDailyMax：同一个工作流 24 小时内最多 GUI 唤醒几次。
	GuiWakeDailyMax *int `json:"gui_wake_daily_max,omitempty"`
	// AutoResumeMax：同一个预设 24 小时内最多自动续跑几次。
	AutoResumeMax *int `json:"auto_resume_max,omitempty"`
}

// IntPtr / BoolPtr 返回指向副本的指针，方便给可空偏好赋值。
func IntPtr(v int) *int { return &v }

// BoolPtr 见 IntPtr。
func BoolPtr(v bool) *bool { return &v }

// validRecordDays 报告终端记录保留天数的取值是否合法（0 表示不额外限制）。
func validRecordDays(v int) bool { return v == 0 || (v >= MinRecordDays && v <= MaxRecordDays) }

// validRunDays 报告模型运行记录保留天数的取值是否合法。
func validRunDays(v int) bool { return v >= MinRunDays && v <= MaxRunDays }

// 智能体发起的运行的四项限额：各自的取值是否合法（都不允许 0 与负数——没有「不限」这一档）。
func validAgentRunConcurrent(v int) bool {
	return v >= MinAgentRunConcurrent && v <= MaxAgentRunConcurrent
}

func validAgentRunPerHour(v int) bool {
	return v >= MinAgentRunPerHour && v <= MaxAgentRunPerHour
}

func validAgentRunPerDay(v int) bool {
	return v >= MinAgentRunPerDay && v <= MaxAgentRunPerDay
}

func validAgentRunPresetGap(v int) bool {
	return v >= MinAgentRunPresetGapSeconds && v <= MaxAgentRunPresetGapSeconds
}

// GUI 唤醒每日次数与自动续跑次数：同样不允许 0 与负数。
func validGuiWakeDaily(v int) bool {
	return v >= MinGuiWakeDaily && v <= MaxGuiWakeDaily
}

func validAutoResumeMax(v int) bool {
	return v >= MinAutoResumeMax && v <= MaxAutoResumeMax
}

// Validate 检查取值范围；错误信息面向用户。
func (p TerminalPrefs) Validate() error {
	if p.FixedCols != 0 && (p.FixedCols < MinFixedCols || p.FixedCols > MaxFixedCols) {
		return fmt.Errorf("%w：固定列数应为 0（关闭）或 %d~%d", ErrInvalidTerminalPrefs, MinFixedCols, MaxFixedCols)
	}
	if p.RecordMaxLines != 0 && (p.RecordMaxLines < MinRecordMaxLines || p.RecordMaxLines > MaxRecordMaxLines) {
		return fmt.Errorf("%w：保留行数应为 0（不限制）或 %d~%d", ErrInvalidTerminalPrefs, MinRecordMaxLines, MaxRecordMaxLines)
	}
	if p.RecordDays != nil && !validRecordDays(*p.RecordDays) {
		return fmt.Errorf("%w：终端记录保留天数应为 0（不额外限制）或 %d~%d 天", ErrInvalidTerminalPrefs, MinRecordDays, MaxRecordDays)
	}
	if p.RunDays != nil && !validRunDays(*p.RunDays) {
		return fmt.Errorf("%w：模型运行记录保留天数应为 %d~%d 天", ErrInvalidTerminalPrefs, MinRunDays, MaxRunDays)
	}
	if p.AgentRunMaxConcurrent != nil && !validAgentRunConcurrent(*p.AgentRunMaxConcurrent) {
		return fmt.Errorf("%w：同一个管理 Agent 同时进行的运行应为 %d~%d 条", ErrInvalidTerminalPrefs, MinAgentRunConcurrent, MaxAgentRunConcurrent)
	}
	if p.AgentRunMaxPerHour != nil && !validAgentRunPerHour(*p.AgentRunMaxPerHour) {
		return fmt.Errorf("%w：同一个管理 Agent 每小时发起的运行应为 %d~%d 次", ErrInvalidTerminalPrefs, MinAgentRunPerHour, MaxAgentRunPerHour)
	}
	if p.AgentRunMaxPerDay != nil && !validAgentRunPerDay(*p.AgentRunMaxPerDay) {
		return fmt.Errorf("%w：全部管理 Agent 每天合计发起的运行应为 %d~%d 次", ErrInvalidTerminalPrefs, MinAgentRunPerDay, MaxAgentRunPerDay)
	}
	if p.AgentRunPresetGapSeconds != nil && !validAgentRunPresetGap(*p.AgentRunPresetGapSeconds) {
		return fmt.Errorf("%w：同一个预设两次运行之间的间隔应为 %d~%d 秒", ErrInvalidTerminalPrefs, MinAgentRunPresetGapSeconds, MaxAgentRunPresetGapSeconds)
	}
	if p.GuiWakeDailyMax != nil && !validGuiWakeDaily(*p.GuiWakeDailyMax) {
		return fmt.Errorf("%w：同一个工作流 24 小时内 GUI 唤醒的次数应为 %d~%d 次", ErrInvalidTerminalPrefs, MinGuiWakeDaily, MaxGuiWakeDaily)
	}
	if p.AutoResumeMax != nil && !validAutoResumeMax(*p.AutoResumeMax) {
		return fmt.Errorf("%w：同一个预设 24 小时内自动续跑的次数应为 %d~%d 次", ErrInvalidTerminalPrefs, MinAutoResumeMax, MaxAutoResumeMax)
	}
	return nil
}

// GetTerminalPrefs 读取终端偏好；从未设置过时返回全部关闭的默认值。
func (s *Store) GetTerminalPrefs(ctx context.Context) (TerminalPrefs, error) {
	var rec model.SystemSetting
	err := s.db.WithContext(ctx).Where("key = ?", TerminalPrefsKey).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return TerminalPrefs{}, nil
		}
		return TerminalPrefs{}, err
	}
	return decodeTerminalPrefs(rec.Value), nil
}

// UpdateTerminalPrefs 在一个事务里「读—改—写」终端偏好，避免两个设置项同时保存时互相覆盖。
// mutate 只改自己关心的字段；改完的结果必须通过 Validate，否则不写入并返回 ErrInvalidTerminalPrefs。
func (s *Store) UpdateTerminalPrefs(ctx context.Context, mutate func(*TerminalPrefs)) (TerminalPrefs, error) {
	var out TerminalPrefs
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var rec model.SystemSetting
		cur := TerminalPrefs{}
		if err := tx.Where("key = ?", TerminalPrefsKey).First(&rec).Error; err == nil {
			cur = decodeTerminalPrefs(rec.Value)
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		mutate(&cur)
		if err := cur.Validate(); err != nil {
			return err
		}
		raw, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		if err := tx.Save(&model.SystemSetting{Key: TerminalPrefsKey, Value: string(raw), UpdatedAt: time.Now()}).Error; err != nil {
			return err
		}
		out = cur
		return nil
	})
	return out, err
}

// decodeTerminalPrefs 容忍损坏或越界的值：解析失败按默认处理，越界的字段单独归零（宁可关掉也不要用一个坏值）。
func decodeTerminalPrefs(raw string) TerminalPrefs {
	var p TerminalPrefs
	if json.Unmarshal([]byte(raw), &p) != nil {
		return TerminalPrefs{}
	}
	if p.FixedCols != 0 && (p.FixedCols < MinFixedCols || p.FixedCols > MaxFixedCols) {
		p.FixedCols = 0
	}
	if p.RecordMaxLines != 0 && (p.RecordMaxLines < MinRecordMaxLines || p.RecordMaxLines > MaxRecordMaxLines) {
		p.RecordMaxLines = 0
	}
	// 可空的三项：越界的回到「没设置过」（沿用环境变量 / 默认），而不是被当成一个具体的值。
	if p.RecordDays != nil && !validRecordDays(*p.RecordDays) {
		p.RecordDays = nil
	}
	if p.RunDays != nil && !validRunDays(*p.RunDays) {
		p.RunDays = nil
	}
	// 智能体运行的四项限额同理：越界的回到「没设置过」（用内置默认），而不是被当成一个具体的值——
	// 尤其是 0 与负数不能被读成「不限」。
	if p.AgentRunMaxConcurrent != nil && !validAgentRunConcurrent(*p.AgentRunMaxConcurrent) {
		p.AgentRunMaxConcurrent = nil
	}
	if p.AgentRunMaxPerHour != nil && !validAgentRunPerHour(*p.AgentRunMaxPerHour) {
		p.AgentRunMaxPerHour = nil
	}
	if p.AgentRunMaxPerDay != nil && !validAgentRunPerDay(*p.AgentRunMaxPerDay) {
		p.AgentRunMaxPerDay = nil
	}
	if p.AgentRunPresetGapSeconds != nil && !validAgentRunPresetGap(*p.AgentRunPresetGapSeconds) {
		p.AgentRunPresetGapSeconds = nil
	}
	if p.GuiWakeDailyMax != nil && !validGuiWakeDaily(*p.GuiWakeDailyMax) {
		p.GuiWakeDailyMax = nil
	}
	if p.AutoResumeMax != nil && !validAutoResumeMax(*p.AutoResumeMax) {
		p.AutoResumeMax = nil
	}
	return p
}
