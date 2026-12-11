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
	// ReasonHint 是与 hook 有关的原因（no_hook / hook_stale）下的排查提示：项目里没装，或这台主机的 agent 已换成 Grok（需要 install --grok，#411）。
	ReasonHint string `json:"reason_hint,omitempty"`
	// CanEnable：开关能不能点。字段留着是为了兼容旧页面；#271 起开启不再要求先见过 hook（没见过 hook 时开着只是「暂未生效」，
	// hook 出现后自动生效），所以恒为 true。有没有见过 hook 看 HookLastSeenAt（没见过就没有这个字段）。
	CanEnable        bool       `json:"can_enable"`
	HookLastSeenAt   *time.Time `json:"hook_last_seen_at,omitempty"`
	HookFreshMinutes int        `json:"hook_fresh_minutes"`
	EnabledAt        *time.Time `json:"enabled_at,omitempty"`
	// ProfileID 是工作流选用的档位（0 表示跟随默认）；Profile 是解析之后实际生效的档位。
	ProfileID uint               `json:"profile_id"`
	Profile   *model.AuthProfile `json:"profile,omitempty"`
	// AuthCustom（#388）：本会话有自定义授权，Profile 是覆盖后的结果（名称带「·自定义」，ID 仍是所选档位）；
	// BaseProfile 是覆盖之前所选的档位（没选则默认档位）。
	AuthCustom  bool               `json:"auth_custom"`
	BaseProfile *model.AuthProfile `json:"base_profile,omitempty"`
	// StrictWrapup 是「严格收尾门」开关（默认开）。开着时，本会话名下未完成的任务（待办 / 进行中 / 验证中，不按时间截断）与
	// 没接上的答复会让回执说「还不能收尾」、让 stop hook 追问；关着时只有没读的收件箱挡收尾。
	StrictWrapup bool `json:"strict_wrapup"`
	// Wrapup 是收尾判定此刻的样子（#376 取代了回复窗口）；开启过异步对话的会话才有。
	Wrapup *wrapupView `json:"wrapup,omitempty"`
}

// wrapupView 是收尾判定给 Web 看的样子：与回执里的 wrapup: 行、stop hook 的追问是同一份判定（见 store.WrapupStatus）。
type wrapupView struct {
	// State：ready 可以收尾；blocked 还不能；released 用户已「本次放行」（或没能查到任务按放行处理），仍可有未完成项。
	State string `json:"state"`
	// Line 是智能体此刻在回执里看到的 wrapup: 行原文（含 "wrapup: " 前缀），给界面作「它被告知了什么」的说明。
	Line string `json:"line"`
	// Unread 是没读的追加消息数（任何情况下都挡收尾，「本次放行」也不放）。
	Unread int `json:"unread,omitempty"`
	// Pending 是此刻挡着收尾的项数（未完成任务 + 没接上的答复）；Waived 是被「本次放行」放过的项数。
	Pending int `json:"pending,omitempty"`
	Waived  int `json:"waived,omitempty"`
	// Tasks / TaskTotal：本会话名下未完成的任务（至多 20 个，按编号升序）与总数；Answered / AnsweredTotal：答复没接上的评审 / 暂缓任务。
	Tasks         []asyncmode.GateTask     `json:"tasks,omitempty"`
	TaskTotal     int                      `json:"task_total,omitempty"`
	Answered      []asyncmode.AnsweredTask `json:"answered,omitempty"`
	AnsweredTotal int                      `json:"answered_total,omitempty"`
	// QueryFailed：没能查到任务，按放行处理（不能因为系统查询出错把智能体一直挡在门外）。
	QueryFailed bool `json:"query_failed,omitempty"`
	// StopNoteAt 不为空：stop hook 的追问已经用完，智能体仍带着 StopNoteLeft 项没做完的事结束了这一轮（用户回复或清零后消失）。
	StopNoteAt   *time.Time `json:"stop_note_at,omitempty"`
	StopNoteLeft int        `json:"stop_note_left,omitempty"`
}

func (h *APIHandler) asyncModeViewFor(c *gin.Context, workflowID string) (asyncModeView, error) {
	ctx := c.Request.Context()
	info, err := h.store.WorkflowModeInfo(ctx, workflowID, time.Now())
	if err != nil {
		return asyncModeView{}, err
	}
	profile, base, custom := info.Profile, info.AuthBase, info.AuthCustom
	if profile == nil {
		res, rerr := h.store.ResolveWorkflowAuth(ctx, info.WorkflowID, info.Row.ProfileID)
		if rerr != nil {
			return asyncModeView{}, rerr
		}
		profile, base, custom = res.Effective, res.Base, res.Custom
	}
	v := asyncModeView{
		WorkflowID:       info.WorkflowID,
		Enabled:          info.State.Enabled,
		Ever:             info.State.Ever,
		Effective:        info.State.Effective,
		Mode:             info.State.Mode(),
		Reason:           string(info.State.Reason),
		ReasonText:       asyncmode.ReasonText(info.State.Reason),
		ReasonHint:       asyncmode.ReasonHint(info.State.Reason),
		CanEnable:        true,
		HookFreshMinutes: int(asyncmode.HookFreshness / time.Minute),
		EnabledAt:        info.Row.EnabledAt,
		ProfileID:        info.Row.ProfileID,
		Profile:          profile,
		AuthCustom:       custom,
		BaseProfile:      base,
		StrictWrapup:     !info.Row.StrictWrapupOff,
	}
	if info.State.Ever {
		if st, werr := h.store.WrapupStatusOf(ctx, info.Row, time.Now()); werr == nil {
			v.Wrapup = &wrapupView{
				State:         string(st.State()),
				Line:          asyncmode.WrapupLine(st.Wrapup),
				Unread:        st.Unread,
				Pending:       st.Pending(),
				Waived:        st.Waived(),
				Tasks:         st.Tasks,
				TaskTotal:     max(st.Total, 0),
				Answered:      st.Answered,
				AnsweredTotal: max(st.AnsweredTotal, 0),
				QueryFailed:   st.QueryFailed,
				StopNoteAt:    st.StopNoteAt,
				StopNoteLeft:  st.StopNoteLeft,
			}
		}
	}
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
// strict_wrapup 开关「严格收尾门」（默认开；关掉后只有没读的收件箱挡收尾），见 asyncModeView 的说明。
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
// 「本次放行」：允许智能体带着未完成的任务（与没接上的答复）收尾——回执的 wrapup: 行变成「可以收尾」、stop hook 不再追问；
// 任务一概不动，下次用户回复、改收尾门开关、或这些项清零时自动复位。没有东西挡着 / 门已关时返回 409 并说明原因。
func (h *APIHandler) ReleaseGate(c *gin.Context) {
	wf := c.Param("workflow_id")
	if err := h.store.ReleaseGate(c.Request.Context(), wf, time.Now()); err != nil {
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

// authProfileLimits 把校验口径一并告诉界面，免得前端再抄一份常量。
func authProfileLimits() gin.H {
	return gin.H{
		"max": model.AuthProfileMax, "name_max": model.AuthProfileNameMax, "rules_max": model.AuthProfileRulesMax,
		// 出厂规则文案：界面据此判断「已经是出厂文案」，并提供「恢复出厂文案」（#388）。
		"factory_rules": store.FactoryAuthProfileRules(), "factory_level": model.AuthLevelL1,
	}
}

// AsyncModePreview GET /api/v1/async-mode/preview
// 只读：设置页「异步对话」一组里展示「异步智能体实际会收到什么」——回执头（mode: async、async: 契约、默认档位的 auth: 行）、
// 每一档授权在回执里的 auth: 行、异步没生效时的回执头、随工作流状态变化的 wrapup: 行示例（#374 / #376）。
// 全部文字由回执本身用的函数现算（见 asyncmode.BuildPreview），这里只负责把用户建的档位交进去，不另写任何一份文案。
func (h *APIHandler) AsyncModePreview(c *gin.Context) {
	list, err := h.store.ListAuthProfiles(c.Request.Context())
	if err != nil {
		respondDocError(c, err)
		return
	}
	profiles := make([]asyncmode.PreviewProfile, 0, len(list))
	for _, p := range list {
		profiles = append(profiles, asyncmode.PreviewProfile{
			ID:      p.ID,
			Default: p.IsDefault,
			Profile: asyncmode.Profile{Name: p.Name, Level: p.Level, Rules: p.Rules},
		})
	}
	c.JSON(http.StatusOK, gin.H{"preview": asyncmode.BuildPreview(profiles, time.Now())})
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

// ResetAuthProfileRules POST /api/v1/auth-profiles/:id/factory
// 把这一档的规则恢复成出厂文案、等级恢复成 L1；名称、排序与是否默认不动（#388）。
func (h *APIHandler) ResetAuthProfileRules(c *gin.Context) {
	id, ok := profileIDParam(c)
	if !ok {
		return
	}
	p, err := h.store.ResetAuthProfileRules(c.Request.Context(), id)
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
