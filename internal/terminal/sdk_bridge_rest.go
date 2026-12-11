package terminal

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimver"
)

// ---------- 垫片与桥管理的 REST（#384 二期）----------
//
// 全部在 /api/v1/terminal/sdk 之下：
//   - 登录即可：看列表、看某台主机（会按需在主机上执行只读的核对命令）、核对最新版本（只读）、看设置；
//   - 解锁类（要有解锁令牌，并且是**刚刚**重新输入过密码换来的）：安装 / 回退桥、安装垫片、保存设置——
//     这些会在主机上写文件或改保存的设置，点击即同意，所以不能让「解锁了半天的令牌」代为确认；被拒绝的尝试也写审计。
//
// 命令本身经 ExecService 执行，执行总开关、暂停、主机的「模型访问」与执行模式一律照常生效。

func (h *Hub) mountSDK(login, unlocked *gin.RouterGroup) {
	login.GET("/sdk/hosts", h.handleSDKHosts)
	login.GET("/sdk/hosts/:code", h.handleSDKHost)
	login.GET("/sdk/hosts/:code/sessions", h.handleSDKSessions)
	login.POST("/sdk/hosts/:code/check", h.handleSDKCheck)
	login.GET("/sdk/settings", h.handleSDKSettingsGet)

	// 解锁类：路由组先挡住没有解锁令牌的请求，处理函数里再要求令牌「够新」（sdkFresh）。
	unlocked.POST("/sdk/hosts/:code/install", h.handleSDKInstall)
	unlocked.POST("/sdk/hosts/:code/rollback", h.handleSDKRollback)
	unlocked.POST("/sdk/hosts/:code/shim-install", h.handleSDKShimInstall)
	unlocked.PUT("/sdk/settings", h.handleSDKSettingsPut)
	// Hub 保管的 Key（sdk_key.go）：只能设置 / 清除，没有任何读取接口；状态在 GET /sdk/settings 的 key 字段里。
	unlocked.PUT("/sdk/key", h.handleSDKKeyPut)
	unlocked.DELETE("/sdk/key", h.handleSDKKeyDelete)
}

// sdkFail 把管理接口的业务错误写成响应。
func sdkFail(c *gin.Context, e *sdkError) {
	body := gin.H{"error": e.Message, "code": e.Code}
	if e.Reason != "" {
		body["reason"] = e.Reason
	}
	if e.Next != "" {
		body["next"] = e.Next
	}
	c.JSON(e.Status, body)
}

// sdkFresh 是「会在主机上写文件」的操作共用的刚解锁检查：令牌不够新就拒绝，并写一条（限流的）拒绝审计，
// 事件名按操作、带机器码，详情只写操作种类。
func (h *Hub) sdkFresh(c *gin.Context, kind, machine string) bool {
	return h.requireFresh(c, freshDenial{
		Message: "「" + sdkKindLabel(kind) + "」会在这台主机上写文件，需要重新输入一次密码确认",
		Audit: func(actor, ip string) {
			h.audit.recordLimited(c.Request.Context(), actor, auditEvent{
				Event: sdkAuditEvent(kind), Result: ResultDeny, Actor: actor, IP: ip, MachineCode: machine, ActorKind: ActorHuman,
				Detail: "denied " + kind + ": unlock token not fresh",
			})
		},
	})
}

// handleSDKHosts 返回所有已启用主机的卡片（只看缓存，不在任何主机上执行命令）。
func (h *Hub) handleSDKHosts(c *gin.Context) {
	hosts, err := h.sdk.List(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"hosts": hosts,
		"hub":   gin.H{"shim_version": sdkshimver.Version, "shim_dist": h.dist.SDKShimsAvailable()},
	})
}

// handleSDKHost 返回一台主机的卡片：缓存过期时在主机上执行一次只读核对；?refresh=1 无视缓存（同一台主机 10 秒内只认一次）。
func (h *Hub) handleSDKHost(c *gin.Context) {
	code, ok := machineCodeParam(c)
	if !ok {
		return
	}
	mode := probeIfStale
	if c.Query("refresh") == "1" {
		mode = probeForce
	}
	v, serr := h.sdk.Host(c.Request.Context(), code, mode)
	if serr != nil {
		sdkFail(c, serr)
		return
	}
	c.JSON(http.StatusOK, gin.H{"host": v})
}

// sdkSessionsParamMax 是「会话」栏查询参数（工作流编号、目录）的长度上限。
const sdkSessionsParamMax = 1024

// handleSDKSessions 返回「会话」栏（#406）：这台主机上某个 SDK 预设工作目录里的 SDK 会话，并上 Hub 记得的会话与各预设「下次接哪个」。
// 缓存过期时在主机上执行一次只读查询（同步最多等 sdkSessionsWait；没完成回 state=loading / pending，界面再来取）；
// ?refresh=1 无视缓存（同一目录 10 秒内只认一次；「需批准」的主机只有它才会发起查询）。「现在查不了」的各种情形都回 200 加对应的 state。
func (h *Hub) handleSDKSessions(c *gin.Context) {
	code, ok := machineCodeParam(c)
	if !ok {
		return
	}
	wf, dir := strings.TrimSpace(c.Query("workflow")), strings.TrimSpace(c.Query("dir"))
	if len(wf) > sdkSessionsParamMax || len(dir) > sdkSessionsParamMax {
		sdkFail(c, &sdkError{Status: http.StatusBadRequest, Code: "bad_request", Message: "参数太长"})
		return
	}
	v, serr := h.sdk.Sessions(c.Request.Context(), code, sdkSessionsReq{Workflow: wf, Dir: dir, Refresh: c.Query("refresh") == "1"}, subjectOf(c))
	if serr != nil {
		sdkFail(c, serr)
		return
	}
	c.JSON(http.StatusOK, gin.H{"sessions": v})
}

// sdkRunOp 启动一次操作并按种类同步等一小会儿：完成了回 200；还在进行（含等批准）回 202 与进行中的任务，界面轮询主机卡片即可。
func (h *Hub) sdkRunOp(c *gin.Context, code, kind string, p sdkOpParams) {
	j, serr := h.sdk.StartOp(c.Request.Context(), code, kind, p, subjectOf(c), c.ClientIP())
	if serr != nil {
		sdkFail(c, serr)
		return
	}
	view := h.sdk.WaitOp(c.Request.Context(), j)
	status := http.StatusOK
	if view.State == sdkJobPending || view.State == sdkJobRunning {
		status = http.StatusAccepted
	}
	c.JSON(status, gin.H{"job": view})
}

type sdkCheckRequest struct {
	// Probe 为真时顺便探测各下载源（每个源下载一小段，看通不通、多快）。
	Probe bool `json:"probe"`
}

// handleSDKCheck 核对桥的最新版本（只读）。同步最多等 sdkOpWait；没完成返回 202 与进行中的任务。
func (h *Hub) handleSDKCheck(c *gin.Context) {
	code, ok := machineCodeParam(c)
	if !ok {
		return
	}
	var req sdkCheckRequest
	if c.Request.ContentLength != 0 && !bindJSON(c, &req) {
		return
	}
	h.sdkRunOp(c, code, sdkOpCheck, sdkOpParams{Probe: req.Probe})
}

type sdkInstallRequest struct {
	// Version 指定要装的桥版本（空 = 最新）；Source 指定下载源（空 = 自动；github / 镜像名）。格式由命令生成器把关。
	Version string `json:"version"`
	Source  string `json:"source"`
}

// handleSDKInstall 在主机上安装 / 更新官方桥（刚解锁 + 审计）。安装要几十秒到几分钟：只等 sdkInstallWait，
// 之后返回 202 与进行中的任务，界面轮询主机卡片看进度。同一台主机同时只有一个操作（409 sdk_busy）。
func (h *Hub) handleSDKInstall(c *gin.Context) {
	code, ok := machineCodeParam(c)
	if !ok {
		return
	}
	if !h.sdkFresh(c, sdkOpInstall, code) {
		return
	}
	var req sdkInstallRequest
	if c.Request.ContentLength != 0 && !bindJSON(c, &req) {
		return
	}
	h.sdkRunOp(c, code, sdkOpInstall, sdkOpParams{Version: strings.TrimSpace(req.Version), Source: strings.TrimSpace(req.Source)})
}

// handleSDKRollback 把桥回退到上一个版本（刚解锁 + 审计）。
func (h *Hub) handleSDKRollback(c *gin.Context) {
	code, ok := machineCodeParam(c)
	if !ok {
		return
	}
	if !h.sdkFresh(c, sdkOpRollback, code) {
		return
	}
	h.sdkRunOp(c, code, sdkOpRollback, sdkOpParams{})
}

// handleSDKShimInstall 从 Hub 给主机安装 / 更新垫片本身（刚解锁 + 审计）。主机用来取垫片的地址由 Hub 自己决定
// （SDK 设置里填的，或环境变量 / 设置页的「对外地址」），绝不取自请求头；一个都没有就说明怎么配置。
func (h *Hub) handleSDKShimInstall(c *gin.Context) {
	code, ok := machineCodeParam(c)
	if !ok {
		return
	}
	if !h.sdkFresh(c, sdkOpShimInstall, code) {
		return
	}
	ctx := c.Request.Context()
	// 先确认主机存在：主机不存在就是 404，不该被「还没配 Hub 地址」抢在前面说。
	if _, herr := h.sdk.enabledHost(ctx, code); herr != nil {
		sdkFail(c, herr)
		return
	}
	settings, err := h.store.GetTerminalSDKSettings(ctx)
	if err != nil {
		h.fail(c, err)
		return
	}
	addr := h.sdkHubAddr(ctx, settings)
	if !addr.InstallOK {
		sdkFail(c, &sdkError{
			Status: http.StatusConflict, Code: "hub_url_missing",
			Message: "还不知道主机该用什么地址访问这个 Hub，没法替它安装垫片", Next: addr.Note,
		})
		return
	}
	h.sdkRunOp(c, code, sdkOpShimInstall, sdkOpParams{Hub: addr.URL})
}
