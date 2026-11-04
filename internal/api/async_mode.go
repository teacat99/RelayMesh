package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/asyncmode"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 异步对话模式 REST：只给 Web 登录用户用（/api/v1 下全部要求登录 JWT，MCP 凭据进不来）。
// 智能体不能自己打开异步模式——开关是用户的决定；它只能在回执里读到当前状态。

// asyncModeView 是 Web 看到的某个工作流的异步状态。
type asyncModeView struct {
	WorkflowID string `json:"workflow_id"`
	// Enabled 是用户的开关；Effective 才是真正生效（开关开着 且 hook 在线）。
	Enabled   bool   `json:"enabled"`
	Ever      bool   `json:"ever_enabled"`
	Effective bool   `json:"effective"`
	Mode      string `json:"mode"` // async | sync
	// Reason 在开关开着 / 开过却没生效时给出原因：disabled | no_hook | hook_stale。
	Reason     string `json:"reason,omitempty"`
	ReasonText string `json:"reason_text,omitempty"`
	// CanEnable：开关能不能点。字段留着是为了兼容旧页面；#271 起开启不再要求先见过 hook（没见过 hook 时开着只是「暂未生效」，
	// hook 出现后自动生效），所以恒为 true。有没有见过 hook 看 HookLastSeenAt（没见过就没有这个字段）。
	CanEnable        bool       `json:"can_enable"`
	HookLastSeenAt   *time.Time `json:"hook_last_seen_at,omitempty"`
	HookFreshMinutes int        `json:"hook_fresh_minutes"`
	EnabledAt        *time.Time `json:"enabled_at,omitempty"`
	// ProfileID 是工作流选用的档位（0 表示跟随默认）；Profile 是解析之后实际生效的档位。
	ProfileID uint               `json:"profile_id"`
	Profile   *model.AuthProfile `json:"profile,omitempty"`
	// 回复窗口（#123）：智能体每发一条新消息累加 WindowAddMinutes，用户回复清零；到期无消息即可收尾。
	// ReplyWindowUntil 为空 = 当前没有在等回复。WaitSliceMinutes 是智能体单次计时器最长等待。
	ReplyWindowUntil *time.Time `json:"reply_window_until,omitempty"`
	// ReplyWindowPaused：智能体手头有进行中 / 验证中的任务，窗口暂停（只有任务清零后才走）；
	// 此时 ReplyWindowBankSec 是攒着的剩余秒数，ActiveTasks 是在做的任务数。
	ReplyWindowPaused  bool `json:"reply_window_paused,omitempty"`
	ReplyWindowBankSec int  `json:"reply_window_bank_sec,omitempty"`
	ActiveTasks        int  `json:"active_tasks,omitempty"`
	WindowAddMinutes   int  `json:"window_add_minutes"`
	WaitSliceMinutes   int  `json:"wait_slice_minutes"`
	// 严格收尾门（#232 D2）：StrictWrapup 是开关（默认开）。开着时回复窗口按「本会话名下未完成任务（待办 / 进行中 /
	// 验证中，不按时间截断）」暂停；GateTasks 是挡着收尾的任务（至多 20 个，按编号升序），GateTotal 是总数，
	// GateReleased 表示这一轮已被「本次放行」（窗口照常倒计时）。关着时后三项为空，窗口回到老口径。
	StrictWrapup bool                 `json:"strict_wrapup"`
	GateReleased bool                 `json:"gate_released,omitempty"`
	GateTotal    int                  `json:"gate_total,omitempty"`
	GateTasks    []asyncmode.GateTask `json:"gate_tasks,omitempty"`
}

func (h *APIHandler) asyncModeViewFor(c *gin.Context, workflowID string) (asyncModeView, error) {
	ctx := c.Request.Context()
	info, err := h.store.WorkflowModeInfo(ctx, workflowID, time.Now())
	if err != nil {
		return asyncModeView{}, err
	}
	profile := info.Profile
	if profile == nil {
		if profile, err = h.store.ResolveAuthProfile(ctx, info.Row.ProfileID); err != nil {
			return asyncModeView{}, err
		}
	}
	v := asyncModeView{
		WorkflowID:       info.WorkflowID,
		Enabled:          info.State.Enabled,
		Ever:             info.State.Ever,
		Effective:        info.State.Effective,
		Mode:             info.State.Mode(),
		Reason:           string(info.State.Reason),
		ReasonText:       asyncmode.ReasonText(info.State.Reason),
		CanEnable:        true,
		HookFreshMinutes: int(asyncmode.HookFreshness / time.Minute),
		EnabledAt:        info.Row.EnabledAt,
		ProfileID:        info.Row.ProfileID,
		Profile:          profile,
		StrictWrapup:     !info.Row.StrictWrapupOff,
	}
	if info.State.Ever {
		if g, gerr := h.store.WorkflowGate(ctx, workflowID); gerr == nil {
			v.GateReleased, v.GateTotal, v.GateTasks = g.Released, g.Total, g.Tasks
		}
	}
	if info.State.Effective {
		if w, _, werr := h.store.ReconcileReplyWindow(ctx, workflowID, time.Now()); werr == nil {
			v.ReplyWindowUntil = w.Until
			v.ReplyWindowPaused = w.Paused()
			v.ReplyWindowBankSec = w.BankSec
			v.ActiveTasks = w.ActiveTasks
		}
	}
	add, slice := h.store.AsyncWindowTimes(ctx)
	v.WindowAddMinutes, v.WaitSliceMinutes = int(add/time.Minute), int(slice/time.Minute)
	if !info.HookSeen.IsZero() {
		at := info.HookSeen
		v.HookLastSeenAt = &at
	}
	return v, nil
}

func (h *APIHandler) broadcastWorkflowMode(workflowID string) {
	if h.broker == nil || workflowID == "" {
		return
	}
	h.broker.Broadcast("workflow_mode_updated", gin.H{"workflow_id": workflowID})
}

func (h *APIHandler) broadcastAuthProfiles() {
	if h.broker == nil {
		return
	}
	h.broker.Broadcast("auth_profiles_updated", gin.H{})
}

// GetAsyncMode GET /api/v1/workflows/:workflow_id/async-mode
func (h *APIHandler) GetAsyncMode(c *gin.Context) {
	v, err := h.asyncModeViewFor(c, c.Param("workflow_id"))
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"async_mode": v})
}

// UpdateAsyncMode PUT /api/v1/workflows/:workflow_id/async-mode  { "enabled"?: bool, "profile_id"?: number, "strict_wrapup"?: bool }
// 开启不要求先见过 hook（#271）：没见过 hook 时开着只是「已开启、暂未生效」，hook 出现后自动生效；关闭永远允许。
// strict_wrapup 开关「严格收尾门」（默认开；关掉后回复窗口回到老口径），见 asyncModeView 的说明。
func (h *APIHandler) UpdateAsyncMode(c *gin.Context) {
	wf := c.Param("workflow_id")
	var req struct {
		Enabled      *bool `json:"enabled"`
		ProfileID    *uint `json:"profile_id"`
		StrictWrapup *bool `json:"strict_wrapup"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式不对：" + err.Error()})
		return
	}
	if req.Enabled == nil && req.ProfileID == nil && req.StrictWrapup == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "没有要修改的内容：请带 enabled、profile_id 或 strict_wrapup"})
		return
	}
	patch := store.ModePatch{Enabled: req.Enabled, ProfileID: req.ProfileID, StrictWrapup: req.StrictWrapup}
	if _, err := h.store.UpdateWorkflowMode(c.Request.Context(), wf, patch, time.Now()); err != nil {
		respondDocError(c, err)
		return
	}
	h.broadcastWorkflowMode(wf)
	v, err := h.asyncModeViewFor(c, wf)
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"async_mode": v})
}

// ReleaseGate POST /api/v1/workflows/:workflow_id/async-mode/release-gate
// 「本次放行」：这一轮回复窗口不再被未完成任务挡住、立刻恢复倒计时；任务一概不动，下次用户回复或窗口重新起算时自动复位。
// 没有窗口在等 / 门已关时返回 409 并说明原因。
func (h *APIHandler) ReleaseGate(c *gin.Context) {
	wf := c.Param("workflow_id")
	if _, err := h.store.ReleaseGate(c.Request.Context(), wf, time.Now()); err != nil {
		respondDocError(c, err)
		return
	}
	h.broadcastWorkflowMode(wf)
	v, err := h.asyncModeViewFor(c, wf)
	if err != nil {
		respondDocError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"async_mode": v})
}

// ReplyWindow POST /api/v1/workflows/:workflow_id/reply-window  { "kind": "plus" | "typing" }
// 用户在 Web 上告诉服务端「我还在」：plus 给回复窗口加 1 分钟（可连点），typing 是输入心跳（窗口等于暂停倒计时）。
func (h *APIHandler) ReplyWindow(c *gin.Context) {
	wf := c.Param("workflow_id")
	var req struct {
		Kind string `json:"kind"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<10)
	if err := c.ShouldBindJSON(&req); err != nil || (req.Kind != "plus" && req.Kind != "typing") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "kind 必须是 plus 或 typing"})
		return
	}
	ctx := c.Request.Context()
	now := time.Now()
	info, err := h.store.WorkflowModeInfo(ctx, wf, now)
	if err != nil {
		respondDocError(c, err)
		return
	}
	if !info.State.Effective {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "active": false})
		return
	}
	var w store.ReplyWindow
	if req.Kind == "plus" {
		w, err = h.store.ExtendReplyWindow(ctx, wf, time.Minute, now)
	} else {
		w, err = h.store.BeatReplyWindow(ctx, wf, now)
	}
	if err != nil {
		respondDocError(c, err)
		return
	}
	if req.Kind == "plus" {
		h.broadcastWorkflowMode(wf)
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "active": !w.Empty(), "reply_window_until": w.Until, "reply_window_paused": w.Paused(), "reply_window_bank_sec": w.BankSec})
}

// authProfileLimits 把校验口径一并告诉界面，免得前端再抄一份常量。
func authProfileLimits() gin.H {
	return gin.H{"max": model.AuthProfileMax, "name_max": model.AuthProfileNameMax, "rules_max": model.AuthProfileRulesMax}
}

// ListAuthProfiles GET /api/v1/auth-profiles
func (h *APIHandler) ListAuthProfiles(c *gin.Context) {
	list, err := h.store.ListAuthProfiles(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	if list == nil {
		list = []model.AuthProfile{}
	}
	var defaultID uint
	for _, p := range list {
		if p.IsDefault {
			defaultID = p.ID
		}
	}
	c.JSON(http.StatusOK, gin.H{"items": list, "default_id": defaultID, "limits": authProfileLimits()})
}

type authProfileRequest struct {
	Name  *string `json:"name"`
	Level *string `json:"level"`
	Rules *string `json:"rules"`
	Sort  *int    `json:"sort"`
}

func (r authProfileRequest) input() store.AuthProfileInput {
	return store.AuthProfileInput{Name: r.Name, Level: r.Level, Rules: r.Rules, Sort: r.Sort}
}

// CreateAuthProfile POST /api/v1/auth-profiles
func (h *APIHandler) CreateAuthProfile(c *gin.Context) {
	var req authProfileRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式不对：" + err.Error()})
		return
	}
	p, err := h.store.CreateAuthProfile(c.Request.Context(), req.input())
	if err != nil {
		respondDocError(c, err)
		return
	}
	h.broadcastAuthProfiles()
	c.JSON(http.StatusCreated, gin.H{"item": p})
}

func profileIDParam(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "档位编号不对"})
		return 0, false
	}
	return uint(id), true
}

// UpdateAuthProfile PUT /api/v1/auth-profiles/:id
func (h *APIHandler) UpdateAuthProfile(c *gin.Context) {
	id, ok := profileIDParam(c)
	if !ok {
		return
	}
	var req authProfileRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式不对：" + err.Error()})
		return
	}
	p, err := h.store.UpdateAuthProfile(c.Request.Context(), id, req.input())
	if err != nil {
		respondDocError(c, err)
		return
	}
	h.broadcastAuthProfiles()
	c.JSON(http.StatusOK, gin.H{"item": p})
}

// SetDefaultAuthProfile POST /api/v1/auth-profiles/:id/default
func (h *APIHandler) SetDefaultAuthProfile(c *gin.Context) {
	id, ok := profileIDParam(c)
	if !ok {
		return
	}
	p, err := h.store.SetDefaultAuthProfile(c.Request.Context(), id)
	if err != nil {
		respondDocError(c, err)
		return
	}
	h.broadcastAuthProfiles()
	c.JSON(http.StatusOK, gin.H{"item": p})
}

// DeleteAuthProfile DELETE /api/v1/auth-profiles/:id
// 默认档位不能删；选用了被删档位的工作流自动回落到默认档位（见 ResolveAuthProfile）。
func (h *APIHandler) DeleteAuthProfile(c *gin.Context) {
	id, ok := profileIDParam(c)
	if !ok {
		return
	}
	if err := h.store.DeleteAuthProfile(c.Request.Context(), id); err != nil {
		respondDocError(c, err)
		return
	}
	h.broadcastAuthProfiles()
	c.JSON(http.StatusOK, gin.H{"deleted": id})
}
