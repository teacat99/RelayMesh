package terminal

import (
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// GUI 唤醒的 REST 入口（#295）。约定：
//   - 前置检查不通过（Hub 拒绝了，什么都没发生）→ 4xx / 5xx + {error, code}；
//   - 请求已经交给主机 → 一律 200 + {result}，Outcome 说明发生了什么（sent / not_sent / unknown / read），
//     调用方必须看 outcome，而不是只看 HTTP 状态。
//
// 读（目标配置、预览、探查）：登录即可；写（改目标配置）与运行：需要刚刚解锁。没有 MCP 工具（模型不能触发它）。

type guiProbeRequest struct {
	Host string `json:"host"`
	// Conv 可选：只探查这一个会话行（小写 UUID）。
	Conv string `json:"conv"`
	// Repo 可选：侧栏仓库分组编号（repo:github.com/owner/name）。给了就在结果里附上「在这个仓库下新建会话」的就绪度；
	// 只在 Hub 里评估，不发给 Agent。不能与 conv 同时给。
	Repo string `json:"repo"`
}

// guiWakeFail 把服务返回的错误写成 HTTP 响应：*wakeError 带着自己的状态码与错误码，其余按内部错误处理。
func (h *Hub) guiWakeFail(c *gin.Context, err error, what string) {
	var we *wakeError
	if errors.As(err, &we) {
		c.JSON(we.Status, gin.H{"error": we.Message, "code": we.Code})
		return
	}
	log.Printf("[terminal] %s失败: %v", what, err)
	h.fail(c, err)
}

func guiActorOf(c *gin.Context) guiActor { return guiActor{Name: subjectOf(c), IP: c.ClientIP()} }

// handleGuiWakeTargetsGet 返回整份目标配置（没配过是空列表）。
func (h *Hub) handleGuiWakeTargetsGet(c *gin.Context) {
	cfg, err := h.store.GetGuiWakeConfig(c.Request.Context())
	if err != nil {
		h.guiWakeFail(c, err, "读取 GUI 唤醒目标")
		return
	}
	c.JSON(http.StatusOK, gin.H{"config": cfg, "limits": gin.H{"max_targets": store.MaxGuiWakeTargets}})
}

// handleGuiWakeTargetsPut 整份覆盖目标配置。主机码按规范形式保存（大小写、连字符不敏感）；格式不对的原样交给校验去报错。
func (h *Hub) handleGuiWakeTargetsPut(c *gin.Context) {
	var cfg store.GuiWakeConfig
	if !bindJSON(c, &cfg) {
		return
	}
	for i := range cfg.Targets {
		if n, err := termproto.NormalizeMachineCode(cfg.Targets[i].Host); err == nil {
			cfg.Targets[i].Host = n
		}
	}
	if cfg.Default != nil {
		if n, err := termproto.NormalizeMachineCode(cfg.Default.Host); err == nil {
			cfg.Default.Host = n
		}
	}
	ctx := c.Request.Context()
	saved, err := h.store.PutGuiWakeConfig(ctx, cfg)
	if err != nil {
		if errors.Is(err, store.ErrInvalidGuiWake) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "bad_targets"})
			return
		}
		h.guiWakeFail(c, err, "保存 GUI 唤醒目标")
		return
	}
	def := "no"
	if saved.Default != nil {
		def = "yes"
	}
	h.audit.record(ctx, auditEvent{
		Event: EvGuiWakeTargets, Actor: subjectOf(c), IP: c.ClientIP(), ActorKind: ActorHuman,
		Detail: fmt.Sprintf("targets=%d default=%s", len(saved.Targets), def),
	})
	c.JSON(http.StatusOK, gin.H{"config": saved})
}

// handleGuiWakePreview 是只读预览：不碰主机、不产生记录。
func (h *Hub) handleGuiWakePreview(c *gin.Context) {
	var req GuiWakeRequest
	if !bindJSON(c, &req) {
		return
	}
	c.JSON(http.StatusOK, gin.H{"preview": h.guiWake.Preview(c.Request.Context(), req)})
}

// handleGuiWakeProbe 让主机读一遍 Cursor 窗口的快照。
func (h *Hub) handleGuiWakeProbe(c *gin.Context) {
	var req guiProbeRequest
	if !bindJSON(c, &req) {
		return
	}
	if n, err := termproto.NormalizeMachineCode(req.Host); err == nil {
		req.Host = n
	}
	res, err := h.guiWake.ProbeFor(c.Request.Context(), req.Host, req.Conv, req.Repo, guiActorOf(c))
	if err != nil {
		h.guiWakeFail(c, err, "GUI 探查")
		return
	}
	c.JSON(http.StatusOK, gin.H{"result": res})
}

// handleGuiWakeRun 提交一次 GUI 唤醒（需要刚刚解锁）。
func (h *Hub) handleGuiWakeRun(c *gin.Context) {
	var req GuiWakeRequest
	if !bindJSON(c, &req) {
		return
	}
	res, err := h.guiWake.Run(c.Request.Context(), req, guiActorOf(c))
	if err != nil {
		h.guiWakeFail(c, err, "GUI 唤醒")
		return
	}
	c.JSON(http.StatusOK, gin.H{"result": res})
}
