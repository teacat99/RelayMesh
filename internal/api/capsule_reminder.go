package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/capsule"
	"github.com/teacat99/RelayMesh/v2/internal/notify"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 恢复胶囊主动提醒（#348）的 Web 接口。全局配置在通知偏好里（GET / PUT /notify/prefs 的 capsule 字段），这里是「按工作流」的部分：
//
//   - GET    /capsule-reminders：设置页的实时清单——最近活跃的工作流各自此刻的判定（到点 / 还没到点 / 没有新进展 / 已关闭）、
//     下次到点的时间、冷却与静默；到点的排在前面。要逐个现算事实，所以列为重 GET（见 lane.go）；
//   - GET    /workflows/:workflow_id/capsule-reminder：单个工作流的判定，会话页的黄条读它（轻量，不进重道）；
//   - POST   /workflows/:workflow_id/capsule-reminder/snooze {minutes? | until_end_of_day?}：稍后提醒 / 今天不再提醒（minutes=0 取消）；
//   - POST   /workflows/:workflow_id/capsule-reminder/nudge：黄条上的「提醒智能体」——以用户的名义把提醒放进这个工作流的收件箱，
//     并记下冷却与一段静默（刚提醒过，黄条先收起来）；
//   - PUT    /workflows/:workflow_id/capsule-reminder/override {enabled?, interval_minutes?, turns?, agent_on?, user_on?, ntfy_on?}：
//     这个工作流单独的覆盖（整体替换；空对象等于清除），取值越界 400；
//   - DELETE /workflows/:workflow_id/capsule-reminder/override：清除覆盖，回到全局配置。
//
// 改动后 SSE 推 capsule_reminder_changed {workflow_id}（覆盖还会推 notify_prefs_updated），开着的页面据此重取。

const (
	// capsuleListWindow 是实时清单与后台扫描认定的「最近活跃」：这个窗口里有过会话的工作流才会出现 / 被提醒。
	capsuleListWindow = 7 * 24 * time.Hour
	// capsuleListLimit 是清单最多列多少个工作流。
	capsuleListLimit = 60
	// capsuleBodyMax 是这些小表单的请求体上限。
	capsuleBodyMax = 4 << 10
)

// capsuleReminderView 是一个工作流此刻的判定，接口与后台扫描共用。Decision 内嵌平铺（status / reasons / hold / agent / user / ntfy / …）。
type capsuleReminderView struct {
	WorkflowID string `json:"workflow_id"`
	capsule.Decision
	Facts capsule.Facts `json:"facts"`
	State capsule.State `json:"state"`
	// Effective 是这个工作流此刻的生效配置（全局默认 + 它自己的覆盖）；Override 是它自己的覆盖（没有时不出现）。
	Effective capsule.Settings  `json:"effective"`
	Override  *capsule.Override `json:"override,omitempty"`
	// UserText 是到点时给用户看的一句话（黄条与 ntfy 的正文）；没到点时不出现。
	UserText string `json:"user_text,omitempty"`
}

// evaluateCapsule 现算一个工作流的判定。事实走索引、不扫表；出错时返回错误，调用方决定是跳过还是报 500。
func evaluateCapsule(ctx context.Context, st *store.Store, prefs notify.Prefs, wf string, now time.Time) (capsuleReminderView, error) {
	cfg := prefs.CapsuleFor(wf)
	facts, err := st.CapsuleFacts(ctx, wf)
	if err != nil {
		return capsuleReminderView{}, err
	}
	state := st.CapsuleTracker().Get(wf)
	d := capsule.Decide(cfg, facts, state, now)
	v := capsuleReminderView{WorkflowID: wf, Decision: d, Facts: facts, State: state, Effective: cfg}
	if ov, ok := prefs.CapsuleOverrides[wf]; ok {
		o := ov
		v.Override = &o
	}
	if d.Status == capsule.StatusDue {
		v.UserText = capsule.UserText(facts, d, now)
	}
	return v, nil
}

// capsuleWorkflowParam 取并校验路径里的工作流编号。
func capsuleWorkflowParam(c *gin.Context) (string, bool) {
	wf := c.Param("workflow_id")
	if !notify.ValidCapsuleWorkflowID(wf) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workflow_id 无效"})
		return "", false
	}
	return wf, true
}

func (h *APIHandler) broadcastCapsuleChanged(wf string) {
	if h.broker != nil {
		h.broker.Broadcast("capsule_reminder_changed", gin.H{"workflow_id": wf})
	}
}

// ListCapsuleReminders 返回设置页的实时清单。
func (h *APIHandler) ListCapsuleReminders(c *gin.Context) {
	ctx := c.Request.Context()
	prefs, err := h.store.GetNotifyPrefs(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取通知偏好失败"})
		return
	}
	now := time.Now()
	ids, err := h.store.ActiveWorkflowIDs(ctx, now.Add(-capsuleListWindow), capsuleListLimit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取最近活跃的会话失败"})
		return
	}
	items := make([]capsuleReminderView, 0, len(ids))
	for _, id := range ids {
		v, err := evaluateCapsule(ctx, h.store, prefs, id, now)
		if err != nil {
			if ctx.Err() != nil {
				return // 客户端走了
			}
			log.Printf("[capsule] 清单里算 %s 的判定失败，已跳过：%v", id, err)
			continue
		}
		items = append(items, v)
	}
	// 到点的排前面（保持原有的「最近活跃在前」次序）。
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Status == capsule.StatusDue && items[j].Status != capsule.StatusDue
	})
	c.JSON(http.StatusOK, gin.H{
		"now":         now,
		"enabled":     prefs.CapsuleSettings().Enabled,
		"window_days": int(capsuleListWindow / (24 * time.Hour)),
		"items":       items,
	})
}

// GetCapsuleReminder 返回单个工作流的判定。
func (h *APIHandler) GetCapsuleReminder(c *gin.Context) {
	wf, ok := capsuleWorkflowParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	prefs, err := h.store.GetNotifyPrefs(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取通知偏好失败"})
		return
	}
	v, err := evaluateCapsule(ctx, h.store, prefs, wf, time.Now())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "计算恢复胶囊状态失败"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"reminder": v, "now": time.Now()})
}

// SnoozeCapsuleReminder 稍后提醒 / 今天不再提醒。
func (h *APIHandler) SnoozeCapsuleReminder(c *gin.Context) {
	wf, ok := capsuleWorkflowParam(c)
	if !ok {
		return
	}
	var req struct {
		Minutes       *int  `json:"minutes"`
		UntilEndOfDay *bool `json:"until_end_of_day"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, capsuleBodyMax)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求内容不是有效的 JSON"})
		return
	}
	endOfDay := req.UntilEndOfDay != nil && *req.UntilEndOfDay
	if (req.Minutes == nil) == !endOfDay { // 必须二选一：都没给或都给了
		c.JSON(http.StatusBadRequest, gin.H{"error": "minutes 与 until_end_of_day 必须且只能给一个"})
		return
	}
	ctx, cancel := detachedWriteCtx(c)
	defer cancel()
	prefs, err := h.store.GetNotifyPrefs(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取通知偏好失败"})
		return
	}
	now := time.Now()
	var until time.Time
	switch {
	case endOfDay:
		loc := prefs.CapsuleFor(wf).Location()
		local := now.In(loc)
		until = time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
	case *req.Minutes == 0:
		// 取消：until 取「现在」，Snooze 会把它当成清除。
		until = now
	case *req.Minutes < 0 || *req.Minutes > capsule.SnoozeMaxMinutes:
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("minutes 应在 0~%d 之间（0 表示取消）", capsule.SnoozeMaxMinutes)})
		return
	default:
		until = now.Add(time.Duration(*req.Minutes) * time.Minute)
	}
	if until.Sub(now) > time.Duration(capsule.SnoozeMaxMinutes)*time.Minute {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("最多只能推迟 %d 分钟", capsule.SnoozeMaxMinutes)})
		return
	}
	// 用户明确选的时间优先：无论之前的静默更长还是更短都以这次为准；until 不晚于现在（minutes=0）就是取消。
	h.store.CapsuleTracker().SetSnooze(wf, until, now)
	h.broadcastCapsuleChanged(wf)
	v, err := evaluateCapsule(ctx, h.store, prefs, wf, now)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "reminder": v, "now": now})
}

// NudgeCapsuleReminder 是黄条上的「提醒智能体」：把提醒作为用户的追加指令交给这个工作流的智能体。
func (h *APIHandler) NudgeCapsuleReminder(c *gin.Context) {
	wf, ok := capsuleWorkflowParam(c)
	if !ok {
		return
	}
	ctx, cancel := detachedWriteCtx(c)
	defer cancel()
	prefs, err := h.store.GetNotifyPrefs(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取通知偏好失败"})
		return
	}
	now := time.Now()
	facts, err := h.store.CapsuleFacts(ctx, wf)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "计算恢复胶囊状态失败"})
		return
	}
	if !facts.HasCapsule && facts.FirstActivityAt.IsZero() {
		c.JSON(http.StatusNotFound, gin.H{"error": "这个会话还没有任何活动，没有可提醒的对象"})
		return
	}
	d, err := h.deliverWorkflowFeedback(ctx, wf, workflowFeedbackInput{ResponseText: capsule.NudgeText(facts, now)})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// 记下「已提醒智能体」并静默一个冷却周期：刚提醒过，黄条先收起来；智能体一直不存，周期过后黄条会再出现。
	cfg := prefs.CapsuleFor(wf)
	tr := h.store.CapsuleTracker()
	tr.MarkAgent(wf, now)
	tr.Snooze(wf, now.Add(time.Duration(cfg.CooldownMinutes)*time.Minute), now)
	h.broadcastCapsuleChanged(wf)
	log.Printf("[capsule] 用户在 %s 上点了「提醒智能体」", wf)

	out := gin.H{"status": "ok", "now": now}
	if d.Session != nil {
		out["delivered"] = "session"
	} else {
		out["delivered"] = "queued"
	}
	if v, err := evaluateCapsule(ctx, h.store, prefs, wf, now); err == nil {
		out["reminder"] = v
	}
	c.JSON(http.StatusOK, out)
}

// PutCapsuleOverride 整体替换这个工作流的覆盖；空对象等于清除。
func (h *APIHandler) PutCapsuleOverride(c *gin.Context) {
	wf, ok := capsuleWorkflowParam(c)
	if !ok {
		return
	}
	var ov capsule.Override
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, capsuleBodyMax)
	if err := c.ShouldBindJSON(&ov); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求内容不是有效的 JSON"})
		return
	}
	if err := ov.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	h.updateCapsuleOverride(c, wf, &ov)
}

// DeleteCapsuleOverride 清除这个工作流的覆盖（没有覆盖也算成功）。
func (h *APIHandler) DeleteCapsuleOverride(c *gin.Context) {
	wf, ok := capsuleWorkflowParam(c)
	if !ok {
		return
	}
	h.updateCapsuleOverride(c, wf, nil)
}

// updateCapsuleOverride 在偏好的事务里设置 / 清除一个工作流的覆盖，并返回它此刻的判定。
func (h *APIHandler) updateCapsuleOverride(c *gin.Context, wf string, ov *capsule.Override) {
	ctx, cancel := detachedWriteCtx(c)
	defer cancel()
	prefs, err := h.store.UpdateNotifyPrefs(ctx, func(cur notify.Prefs) (notify.Prefs, error) {
		next := cur
		next.CapsuleOverrides = make(map[string]capsule.Override, len(cur.CapsuleOverrides)+1)
		for k, v := range cur.CapsuleOverrides {
			if k != wf {
				next.CapsuleOverrides[k] = v
			}
		}
		if ov != nil && !ov.IsZero() {
			next.CapsuleOverrides[wf] = *ov
		}
		return next, nil
	})
	if err != nil {
		if errors.Is(err, notify.ErrInvalidPrefs) {
			c.JSON(http.StatusBadRequest, gin.H{"error": strings.TrimSpace(err.Error())})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "保存覆盖失败"})
		return
	}
	if h.broker != nil {
		h.broker.Broadcast("notify_prefs_updated", gin.H{"at": time.Now()})
	}
	h.broadcastCapsuleChanged(wf)
	now := time.Now()
	out := gin.H{"status": "ok", "now": now}
	if v, err := evaluateCapsule(ctx, h.store, prefs, wf, now); err == nil {
		out["reminder"] = v
	}
	c.JSON(http.StatusOK, out)
}
