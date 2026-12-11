package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「智能体发起的运行」的频率限额（#385）：管理 Agent 经 MCP 的 preset_run 运行预设时的四道刹车（见 agent_run.go），
// 原先是代码常量，现在是 Hub 的全局设置——所有项目、所有管理 Agent 共用同一组数。
//   - 存储：store.TerminalPrefs 里四个可空整数（没有新表、没有新列）；nil = 没设置过，用 DefaultAgentRunLimits；
//   - 生效：agentRunLimits 每次检查现读，保存之后对下一次调用立刻生效，不用重启；账本口径与检查顺序不变；
//   - 取值：每项都有下限与上限，没有「不限」这一档（这四个数字是「两个管理 Agent 互相唤醒形成循环」的刹车，不能一不小心整个关掉）；
//   - 修改：放在需要刚刚解锁的路由组里，写审计（只在真的有变化时），整体校验——任一项越界整个请求都不生效。
//
// 它只管 preset_run 处的「准入检查」；SDK 垫片自己的并发槽（--max-runs，默认不限）管的是「这台主机上这个垫片同时跑几条」，
// 两者各管各的、互不推导。「人工点运行」的路径本来就不受这套限额管。
//
// 同一个小节、同一个接口里还有另外两条路径的次数限额（Q325 选 b 追加）：GUI 唤醒「同一个工作流 24 小时内最多几次」与
// 自动续跑「同一个预设 24 小时内最多几次」。它们不是「智能体发起的运行」，所以在视图里单列（wake_resume_*），
// 不混进回执里写给智能体看的那四个数字（AgentRunLimitsView）；存储、取值规矩、生效方式、校验与审计与前四项完全一致。

// AgentRunPrefsView 是 PrefsView.AgentRun：界面上设置过的覆盖值（null = 没设置过、用内置默认）、此刻生效的值与内置默认。
type AgentRunPrefsView struct {
	MaxConcurrent    *int `json:"max_concurrent"`
	MaxPerHour       *int `json:"max_per_hour"`
	MaxPerDay        *int `json:"max_per_day"`
	PresetGapSeconds *int `json:"preset_gap_seconds"`
	// GuiWakeDailyMax / AutoResumeMax：另外两项的覆盖值（null = 没设置过、用内置默认）。
	GuiWakeDailyMax *int               `json:"gui_wake_daily_max"`
	AutoResumeMax   *int               `json:"auto_resume_max"`
	Effective       AgentRunLimitsView `json:"effective"`
	Defaults        AgentRunLimitsView `json:"defaults"`
	// WakeResumeEffective / WakeResumeDefaults：GUI 唤醒每日次数与自动续跑次数此刻生效的值与内置默认。
	WakeResumeEffective WakeResumeLimitsView `json:"wake_resume_effective"`
	WakeResumeDefaults  WakeResumeLimitsView `json:"wake_resume_defaults"`
}

// WakeResumeLimitsView 是 GUI 唤醒每日次数与自动续跑次数的数字（生效值与内置默认共用这个形状）。
type WakeResumeLimitsView struct {
	GuiWakeDailyMax int `json:"gui_wake_daily_max"`
	AutoResumeMax   int `json:"auto_resume_max"`
}

// guiWakeDailyLimit 是此刻生效的「同一个工作流 24 小时内最多 GUI 唤醒几次」：界面上的设置优先，没设置过用内置默认。
// 每次检查现读（保存时已刷新偏好缓存），所以改完对下一次唤醒立刻生效。
func (h *Hub) guiWakeDailyLimit(ctx context.Context) int {
	if v := h.termPrefs(ctx).GuiWakeDailyMax; v != nil {
		return *v
	}
	return store.DefaultGuiWakeDaily
}

// autoResumeLimit 是此刻生效的「同一个预设 24 小时内最多自动续跑几次」：同上。
func (h *Hub) autoResumeLimit(ctx context.Context) int {
	if v := h.termPrefs(ctx).AutoResumeMax; v != nil {
		return *v
	}
	return store.DefaultAutoResumeMax
}

// agentRunPrefsView 汇总六项限额的覆盖值、生效值与内置默认。生效值走的就是各条路径实际读的那条路径
// （AgentRunLimitsView / guiWakeDailyLimit / autoResumeLimit）。
func (h *Hub) agentRunPrefsView(ctx context.Context, p store.TerminalPrefs) AgentRunPrefsView {
	return AgentRunPrefsView{
		MaxConcurrent:       p.AgentRunMaxConcurrent,
		MaxPerHour:          p.AgentRunMaxPerHour,
		MaxPerDay:           p.AgentRunMaxPerDay,
		PresetGapSeconds:    p.AgentRunPresetGapSeconds,
		GuiWakeDailyMax:     p.GuiWakeDailyMax,
		AutoResumeMax:       p.AutoResumeMax,
		Effective:           h.AgentRunLimitsView(ctx),
		Defaults:            DefaultAgentRunLimits.view(),
		WakeResumeEffective: WakeResumeLimitsView{GuiWakeDailyMax: h.guiWakeDailyLimit(ctx), AutoResumeMax: h.autoResumeLimit(ctx)},
		WakeResumeDefaults:  WakeResumeLimitsView{GuiWakeDailyMax: store.DefaultGuiWakeDaily, AutoResumeMax: store.DefaultAutoResumeMax},
	}
}

type agentRunLimitsRequest struct {
	// 六个字段都是三态：没写 = 不改；null = 恢复默认；整数 = 设置。用 json.RawMessage 区分「没写」与「写了 null」。
	MaxConcurrent    json.RawMessage `json:"max_concurrent"`
	MaxPerHour       json.RawMessage `json:"max_per_hour"`
	MaxPerDay        json.RawMessage `json:"max_per_day"`
	PresetGapSeconds json.RawMessage `json:"preset_gap_seconds"`
	GuiWakeDailyMax  json.RawMessage `json:"gui_wake_daily_max"`
	AutoResumeMax    json.RawMessage `json:"auto_resume_max"`
}

// intPrefLabel 是审计详情里的限额：具体的数字，或 default（恢复默认）。
func intPrefLabel(v *int) string {
	if v == nil {
		return "default"
	}
	return strconv.Itoa(*v)
}

// handlePrefsAgentRunLimits 修改「运行频率限额」小节的六项（需要刚刚解锁）：智能体发起的运行四项，加 GUI 唤醒每日次数与自动续跑次数。
//   - 每项三态：没写 = 不改，null = 恢复内置默认，整数 = 设置；至少要给一项；
//   - 任何一项越界（含 0、负数、非整数）整个请求都不生效，返回 400 bad_prefs 并写明合法范围；
//   - 有变化才写审计 agent_run_limits（详情是保存之后六项的覆盖值，没设置过的写 default），没变化不写；
//   - 保存之后立刻刷新偏好缓存，下一次 preset_run / GUI 唤醒 / 自动续跑的判断就按新数字检查。
func (h *Hub) handlePrefsAgentRunLimits(c *gin.Context) {
	var req agentRunLimitsRequest
	if !bindJSON(c, &req) {
		return
	}
	mc, err := parseOptInt(req.MaxConcurrent)
	if err != nil {
		h.badPrefs(c, "max_concurrent "+err.Error())
		return
	}
	ph, err := parseOptInt(req.MaxPerHour)
	if err != nil {
		h.badPrefs(c, "max_per_hour "+err.Error())
		return
	}
	pd, err := parseOptInt(req.MaxPerDay)
	if err != nil {
		h.badPrefs(c, "max_per_day "+err.Error())
		return
	}
	pg, err := parseOptInt(req.PresetGapSeconds)
	if err != nil {
		h.badPrefs(c, "preset_gap_seconds "+err.Error())
		return
	}
	gw, err := parseOptInt(req.GuiWakeDailyMax)
	if err != nil {
		h.badPrefs(c, "gui_wake_daily_max "+err.Error())
		return
	}
	ar, err := parseOptInt(req.AutoResumeMax)
	if err != nil {
		h.badPrefs(c, "auto_resume_max "+err.Error())
		return
	}
	if !mc.Present && !ph.Present && !pd.Present && !pg.Present && !gw.Present && !ar.Present {
		h.badPrefs(c, "没有要修改的项（max_concurrent / max_per_hour / max_per_day / preset_gap_seconds / gui_wake_daily_max / auto_resume_max 至少给一项；null 表示恢复默认）")
		return
	}
	apply := func(p *store.TerminalPrefs) {
		mc.apply(&p.AgentRunMaxConcurrent)
		ph.apply(&p.AgentRunMaxPerHour)
		pd.apply(&p.AgentRunMaxPerDay)
		pg.apply(&p.AgentRunPresetGapSeconds)
		gw.apply(&p.GuiWakeDailyMax)
		ar.apply(&p.AutoResumeMax)
	}

	ctx := c.Request.Context()
	before := h.termPrefs(ctx)
	// 校验与写入在存储层的同一个事务里：叠加之后任何一项过不了 Validate，整个事务回滚，四项都不动。
	p, err := h.store.UpdateTerminalPrefs(ctx, apply)
	if err != nil {
		h.failPrefs(c, err)
		return
	}
	h.cachePrefs(p)

	if !intPtrEqual(before.AgentRunMaxConcurrent, p.AgentRunMaxConcurrent) ||
		!intPtrEqual(before.AgentRunMaxPerHour, p.AgentRunMaxPerHour) ||
		!intPtrEqual(before.AgentRunMaxPerDay, p.AgentRunMaxPerDay) ||
		!intPtrEqual(before.AgentRunPresetGapSeconds, p.AgentRunPresetGapSeconds) ||
		!intPtrEqual(before.GuiWakeDailyMax, p.GuiWakeDailyMax) ||
		!intPtrEqual(before.AutoResumeMax, p.AutoResumeMax) {
		h.audit.record(ctx, auditEvent{
			Event: EvAgentRunLimits, Actor: subjectOf(c), IP: c.ClientIP(),
			Detail: fmt.Sprintf("max_concurrent=%s max_per_hour=%s max_per_day=%s preset_gap_seconds=%s gui_wake_daily_max=%s auto_resume_max=%s",
				intPrefLabel(p.AgentRunMaxConcurrent), intPrefLabel(p.AgentRunMaxPerHour),
				intPrefLabel(p.AgentRunMaxPerDay), intPrefLabel(p.AgentRunPresetGapSeconds),
				intPrefLabel(p.GuiWakeDailyMax), intPrefLabel(p.AutoResumeMax)),
		})
	}
	c.JSON(http.StatusOK, gin.H{"prefs": h.prefsView(ctx)})
}
