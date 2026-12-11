package api

import (
	"context"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/cursorhook"
	"github.com/teacat99/RelayMesh/v2/internal/mcp"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/notify"
	"github.com/teacat99/RelayMesh/v2/internal/ntfy"
	"github.com/teacat99/RelayMesh/v2/internal/oauth"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimdist"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/terminal"
)

type Server struct {
	cfg             *config.Config
	store           *store.Store
	mcpServer       *mcp.Server
	broker          *SSEBroker
	auth            *AuthHandler
	handler         *APIHandler
	engine          *gin.Engine
	terminal        *terminal.Hub // 初始化失败时为 nil（终端功能整体不可用）
	terminalLimiter *RateLimiter
	ntfy            *ntfy.Notifier
	notifier        *gateNotifier     // 统一通知闸的接线层（见 notify_gate.go）
	exceptions      *exceptionWatcher // 「异常」推送的发现端（见 ntfy_exceptions.go）
	boardRemind     *boardReminder    // 「指派久无人接」一次性提醒的发现端（见 board_remind.go）
	capsuleRemind   *capsuleReminder  // 恢复胶囊提醒里「给用户看的」黄条与 ntfy 渠道的发现端（见 capsule_remind.go）
	branchEsc       *branchEscalator  // 分支请示超时升级的发现端（见 branch_escalate.go）

	// 任务清单的后台整理（见 work_items_maintenance.go）
	workMaintMu     sync.Mutex
	workMaintCancel context.CancelFunc

	// 草稿图片的后台清理（见 draft_images.go）
	draftMaintMu     sync.Mutex
	draftMaintCancel context.CancelFunc

	// 会话回收站到期条目的后台清理（见 workflow_trash.go）
	trashMaintMu     sync.Mutex
	trashMaintCancel context.CancelFunc
}

func NewServer(cfg *config.Config, st *store.Store, staticFS fs.FS) *Server {
	if !cfg.DevMode {
		gin.SetMode(gin.ReleaseMode)
	}

	broker := NewSSEBroker()
	broker.sessionWorkflow = func(sessionID string) string {
		sess, err := st.GetFeedbackSession(context.Background(), sessionID)
		if err != nil || sess == nil {
			return ""
		}
		return sess.WorkflowID
	}
	var mcpServer *mcp.Server
	mcpServer = mcp.NewServer(cfg, st, func(eventType string, data any) {
		// MCP 侧直接广播的会话对象（例如 AI 消费反馈后的 session_updated）与 REST 广播走同一套载荷规整：
		// 补齐实时字段并剥离图片 Base64，避免把用户上传的截图原样推送给每个浏览器。
		if sess, ok := data.(*model.FeedbackSession); ok {
			var live sessionLiveSource
			if mcpServer != nil {
				live = mcpServer
			}
			data = sessionEventPayload(live, sess)
		}
		broker.Broadcast(eventType, data)
	})

	// ntfy 推送：新反馈请求发生时（见 mcp.RequestNotifier）、模型发起的命令运行结束时（见下面的
	// terminalHub.SetRunEndHook），异步推到手机 / 桌面上的 ntfy 应用。
	// 延迟推送在发出前复核「请求是否仍在等人」，所以这里把会话查询接进去；运行结束的推送里要写主机名，
	// 同样在真正要推送时才去查（见 ntfyHostName）。
	ntfyNotifier := ntfy.New(ntfy.Options{
		Load: st.GetNtfyConfig,
		StillPending: func(ctx context.Context, sessionID string) bool {
			sess, err := st.GetFeedbackSession(ctx, sessionID)
			return err == nil && sess != nil && sess.Status == "pending"
		},
		HostName: ntfyHostName(st),
		EnvToken: cfg.NtfyToken,
		Sender:   ntfy.NewSender("RelayMesh/" + cfg.Version),
	})
	// 统一通知闸（#115）：所有「要不要打扰你」的判断汇到这里，按偏好（免打扰 / 会话静音）决策后
	// 分发到浏览器（SSE notify）与 ntfy 两条互不影响的通道。老三类来源（阻塞待答 / 运行结束 / 守护告警）
	// 迁入闸，新来源（notice / async_ask）也走闸。
	gateNotify := newGateNotifier(notify.NewGate(notify.Options{Load: st.GetNotifyPrefs, Broadcast: broker.Broadcast}), ntfyNotifier, st)
	mcpServer.SetRequestNotifier(gateNotify)
	mcpServer.SetEventNotifier(gateNotify)
	mcpServer.SetGroupNotifier(gateNotify)

	auth := NewAuthHandler(cfg, st, nil)
	handler := NewAPIHandler(cfg, st, mcpServer, broker)
	handler.SetNtfy(ntfyNotifier)
	handler.SetAskNotifier(gateNotify)
	terminalHub, terminalLimiter := newTerminalHub(cfg, st, auth)

	// 「异常」推送（#235）：Agent 出错 / 卡住、主机掉线由后台巡检发现；安全告警由审计与登录锁定的挂钩送来。
	// 默认全部不推送——设置页「各类消息的优先级」里逐类打开之后才会有推送，没打开的类一次库都不查。
	exceptions := newExceptionWatcher(ntfyNotifier, st, terminalHub)
	auth.SetLoginLockedHook(exceptions.LoginLockedHook())

	var oauthSvc *oauth.Service
	if !cfg.OAuthOff {
		var revokeFn oauth.RevokeFn
		if terminalHub != nil {
			revokeFn = func(credID uint, reason string) {
				terminalHub.MCPCredentialChanged(credID, reason)
			}
		}
		// 授权的建立 / 被连接器自己撤销 / 刷新令牌重放而作废，都会让「MCP 凭据管理」里的 OAuth 行出现或消失（#286）：
		// 通知开着的凭据页重新取。管理端发起的撤销与被新授权取代的撤销已经由别处广播（oauth.RevokeBroadcastedElsewhere），这里不重复；
		// 令牌端点的拒绝（oauth_token_denied）不改变凭据列表，不广播。
		auditFn := func(event, result, detail string) {
			if terminalHub != nil {
				terminalHub.RecordOAuthAudit(event, result, detail)
			}
			switch event {
			case "oauth_token_issued", "oauth_refresh_replay", "oauth_grant_superseded":
				broker.Broadcast("credentials_updated", map[string]any{"action": "oauth", "event": event})
			case "oauth_revoke":
				if !oauth.RevokeBroadcastedElsewhere(detail) {
					broker.Broadcast("credentials_updated", map[string]any{"action": "oauth", "event": event})
				}
			}
		}
		oauthSvc = oauth.NewService(cfg, st, auditFn, revokeFn)
		handler.oauth = oauthSvc
	}
	if terminalHub != nil {
		mcpServer.SetTerminalExecutor(terminalHub.Executor())
		mcpServer.SetPresetRunner(presetRunner{hub: terminalHub})
		handler.SetTerminal(terminalHub)
		terminalHub.SetRunEndHook(gateNotify.RunEndHook())
		terminalHub.SetSecurityHook(exceptions.SecurityHook())
		terminalHub.SetAutoResumeHook(gateNotify.AutoResumeHook())
		gateNotify.broadcast = broker.Broadcast
		terminalHub.SetScreenHook(gateNotify.ScreenHook())
		// Hub 读非交互运行的输出推进了 Agent 会话的状态（#129）：和 hook 汇报一样，推一条 agent_state 让 Web 重新取。
		terminalHub.SetAgentStateHook(func(ev terminal.AgentStateEvent) {
			broker.Broadcast(agentStateEventName, map[string]any{
				"workflow_id": ev.WorkflowID, "identity_id": ev.IdentityID, "session_id": ev.SessionID,
				"state": ev.State, "sub": ev.Sub, "source": ev.Source, "since": ev.Since,
			})
		})
		terminalHub.SetWakeHook(func(workflowID string) {
			broker.Broadcast("conversation_changed", map[string]string{"workflow_id": workflowID})
		})
	}

	// 访问日志与 panic 恢复日志使用脱敏格式：token / ticket 等查询参数与 /mcp/<令牌>、/mcp/c/<令牌> 路径不得以明文进入日志（反代日志另行处理）。
	engine := gin.New()
	engine.Use(gin.LoggerWithConfig(gin.LoggerConfig{Formatter: RedactingLogFormatter}), RedactingRecovery())

	// 可信代理与客户端 IP：登录反爆破等以 c.ClientIP() 为键的逻辑依赖它，必须收窄 Gin「信任全部代理」的默认值。
	ConfigureTrustedProxies(engine, cfg.TrustedProxies)

	// 安全响应头与 CSP（S0.2）：前端 Markdown 已做 DOMPurify 净化，这里是浏览器侧的兜底防线。
	cspMode, cspWarning := ResolveCSPMode(cfg.CSPMode)
	if cspWarning != "" {
		log.Printf("[security] %s", cspWarning)
	}
	log.Printf("[security] 内容安全策略 (CSP): %s", cspMode)
	engine.Use(SecurityHeadersMiddleware(cspMode))

	// CORS Middleware
	engine.Use(func(c *gin.Context) {
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Authorization, Accept, X-Requested-With, X-Terminal-Unlock")
		c.Header("Access-Control-Expose-Headers", "X-Renewed-Token")
		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	})

	// 前端产物的 Brotli 预压缩（#186）：浏览器接受 br 时，带哈希的 /assets 产物直接发构建时压好的 .br（比动态 gzip 小约 19%、不占 CPU）。
	// 必须排在 Gzip 之前：命中的请求到这里结束，不会再被二次压缩；没命中的原样往下走。
	if staticFS != nil {
		engine.Use(PrecompressedAssets(staticFS))
	}

	// Gzip 动态传输压缩中间件（大幅缩减弱网/小带宽下的 JSON 传输体积，跳过 SSE 实时流）
	engine.Use(GzipMiddleware())

	// MCP Streamable HTTP Endpoint (支持 /mcp, /mcp/, /mcp/token/:token, /mcp/:token)
	// 经可信代理解析后的客户端 IP 交给 MCP 服务，用于令牌来源白名单与「最近使用」记录。
	mcpEntry := func(c *gin.Context) {
		ctx := mcp.WithClientIP(c.Request.Context(), c.ClientIP())
		mcpServer.ServeHTTP(c.Writer, c.Request.WithContext(ctx))
	}
	engine.Any("/mcp", mcpEntry)
	engine.Any("/mcp/*path", mcpEntry)
	// stdio 主进程的本机转发入口（#190：同机其它 stdio 窗口把消息转给这里）。只有 stdio 主进程设置了钥匙才会响应，
	// 常驻服务 / Docker / 生产 Hub 上一律 404；必须来自本机回环并带正确的钥匙（见 internal/mcp/local_proxy.go）。
	engine.Any(mcp.LocalProxyPath, func(c *gin.Context) {
		mcpServer.ServeLocalProxy(c.Writer, c.Request)
	})

	if oauthSvc != nil {
		oauthSvc.Mount(engine)
	}

	// SSE Events Stream（受鉴权保护）：EventSource 无法自定义请求头，因此除 Authorization 头外，
	// 还接受一次性票据 ?ticket=（推荐）与受环境变量控制的旧版 ?token= 兼容通道；其他接口一律只认请求头。
	engine.GET("/api/v1/events", auth.StreamMiddleware(), broker.HandleSSE)
	engine.GET("/sse/events", auth.StreamMiddleware(), broker.HandleSSE)
	// HTML Artifact 渲染页：在 iframe 里加载，带不了请求头，只认绑定文档的一次性票据；响应头自带沙箱 CSP。
	engine.GET("/api/v1/artifacts/:id/render", auth.ArtifactRenderMiddleware(), handler.RenderArtifact)

	// Web 终端（Hub 自带多层闸门：总闸 / 人类 JWT / 解锁令牌 / 通用 Agent 入口的预认证防护，不走 auth.Middleware）
	if terminalHub != nil {
		terminalHub.Mount(engine)
	}

	// Auth APIs
	authGroup := engine.Group("/api/v1/auth")
	{
		// 登录请求体上限 4 KiB：匿名入口不该让对端用超大请求体占住连接与内存（#366）。
		authGroup.POST("/login", limitRequestBody(loginBodyMax), auth.Login)
		authGroup.GET("/status", auth.Status)
	}

	// Cursor hook 的安装入口（追加指令收件箱的第一层发现机制）：公开只读，不含任何密钥，
	// 让项目里一条 curl 就能装上 Go 二进制（relaymesh-hook）。历史上还提供过 Python 脚本
	// （/hooks/cursor/relaymesh-inbox.py），已移除。
	engine.GET(cursorhook.InstallShPath, handler.ServeHookInstallSh)
	engine.GET(cursorhook.InstallPs1Path, handler.ServeHookInstallPs1)
	engine.GET(cursorhook.HookBinPrefix+":name", handler.ServeHookBinary)
	engine.HEAD(cursorhook.HookBinPrefix+":name", handler.ServeHookBinary)
	// Cursor SDK 垫片（relaymesh-sdk-agent）的安装入口：同样公开只读、不含密钥，限流与 hook 共用；
	// 垫片不进公开发行物，Hub 没带垫片时这些路由给 404（脚本据此说明），不会回退到别处。
	engine.GET(sdkshimdist.InstallShPath, handler.ServeSDKShimInstallSh)
	engine.GET(sdkshimdist.BinPrefix+":name", handler.ServeSDKShimBinary)
	engine.HEAD(sdkshimdist.BinPrefix+":name", handler.ServeSDKShimBinary)

	// Public / Unauthenticated APIs
	publicV1 := engine.Group("/api/v1")
	{
		// 图片静态只读资源：内容寻址哈希不可变强缓存，支持直接匿名访问与外链展示
		publicV1.GET("/sessions/:id/images/:index", handler.GetSessionImage)
		// 项目归档的一次性下载（#272）：调用方是脚本，不走登录；handler 自己校验 Bearer 令牌与票据（见 archive_mcp.go）。
		publicV1.GET("/archive/download", handler.DownloadProjectArchive)
		// 浏览器自报的崩溃通知（#290，Reporting API）：浏览器发送时不带登录令牌，所以是匿名只写入口，收得很克制（见 browser_diag.go）
		publicV1.POST("/diag/browser-reports", handler.PostBrowserCrashReports)
	}

	// Protected / Business APIs
	v1 := engine.Group("/api/v1")
	v1.Use(auth.Middleware())
	// 重接口分道（#350）：只对白名单里的重 GET 限并发 + 排队合并 + 过载减载，其它请求原样放行；必须在鉴权之后（未登录的请求不占槽位）。
	lane := NewLane(LaneConfigFromEnv(st.ReadPool().Conns))
	lane.SetPoolStatsReporter(func() string { return poolStatsLine(st.PoolStats()) })
	handler.lane = lane
	// 合并请求（open_bundle.go）：包里的每一项都走一遍整个引擎；这里拿到的是同一个引擎指针，之后注册的路由也都看得见
	handler.bundleEngine = engine
	v1.Use(lane.Middleware())
	log.Printf("[lane] 重接口分道：%s，上限 %d，排队上限 %.0f 秒（环境变量 %s=off 关闭）", laneState(lane.Config().Enabled), lane.Config().Slots, lane.Config().WaitMax.Seconds(), HeavyLaneEnv)
	{
		// Feedback Sessions
		v1.GET("/sessions/current", handler.GetCurrentSession)
		v1.GET("/sessions", handler.ListSessions)
		v1.GET("/sessions/:id", handler.GetSession)
		v1.DELETE("/sessions/:id", handler.DeleteSession)
		v1.POST("/sessions/restore", handler.RestoreSession)
		v1.POST("/sessions/:id/submit", handler.SubmitFeedback)
		v1.POST("/sessions/:id/revoke", handler.RevokeSession)
		v1.POST("/sessions/:id/cancel", handler.CancelSession)
		v1.POST("/sessions/:id/keepalive", handler.KeepaliveSession)
		v1.POST("/sessions/:id/archive", handler.ArchiveSession)
		v1.POST("/sessions/:id/ack", handler.AckKeyNotice) // 确认「重点」级进度通知已收到（#275）；MCP 令牌一律 403
		v1.POST("/sessions/:id/unarchive", handler.UnarchiveSession)
		v1.POST("/sessions/:id/rename", handler.RenameSession)
		v1.POST("/sessions/:id/prompt_wait", handler.UpdateSessionPromptWait)
		v1.POST("/sessions/:id/max_checks", handler.UpdateSessionMaxChecks)
		v1.POST("/sessions/:id/wait_countdown", handler.UpdateSessionWaitCountdown)
		v1.POST("/sessions/:id/presence", handler.SessionPresence)

		// 网页手动新建会话：占位会话 + 启动提示词（#174）
		v1.POST("/workflows", handler.CreateWorkflow)

		// 会话回收站（#292）：已归档会话的删除（整条移进回收站，保留期内可恢复）、预览、最近删除列表与恢复
		v1.GET("/workflows/:workflow_id/trash-preview", handler.PreviewWorkflowTrash)
		v1.POST("/workflows/:workflow_id/trash", handler.TrashWorkflow)
		v1.GET("/trash/workflows", handler.ListWorkflowTrash)
		v1.POST("/trash/workflows/:id/restore", handler.RestoreWorkflowTrash)
		// 群聊回收站（#321）：已归档的群才能删；群级授权随之撤销且恢复不自动还原；没有 MCP 删除工具
		v1.GET("/groups/:id/trash-preview", handler.PreviewGroupTrash)
		v1.POST("/groups/:id/trash", handler.TrashGroup)
		v1.GET("/trash/groups", handler.ListGroupTrash)
		v1.POST("/trash/groups/:id/restore", handler.RestoreGroupTrash)
		// 工作流级主机覆盖（#299）：会话页「编辑主机」——当前状态、预演、固定 / 清除；MCP 令牌一律 403（模型不能指定主机）
		v1.GET("/workflows/:workflow_id/host", handler.GetWorkflowHost)
		v1.POST("/workflows/:workflow_id/host/preview", handler.PreviewWorkflowHost)
		v1.PUT("/workflows/:workflow_id/host", handler.SetWorkflowHost)
		// 网页诊断模式的崩溃上报（#290，排障用的诊断设施，已决定保留，见 page_diag.go）
		v1.POST("/diag/page-reports", handler.AddPageDiagReport)
		v1.GET("/diag/page-reports", handler.ListPageDiagReports)
		// 诊断面板的服务端状态与「接收浏览器自报崩溃」开关（#290）；浏览器自己投递崩溃通知的入口是下面 publicV1 里的匿名只写入口
		v1.GET("/diag/config", handler.GetDiagConfig)
		// 运行时压力的只读快照：重接口分道统计与两个数据库连接池的等待情况（#350）
		v1.GET("/diag/runtime", handler.GetDiagRuntime)
		v1.PUT("/diag/config", handler.PutDiagConfig)

		// 分支会话（#236）：全部关系、会话页的分支消息流、开放范围与抄送设置、结束分支
		v1.GET("/branches", handler.ListBranches)
		v1.GET("/workflows/:workflow_id/branch-feed", handler.GetBranchFeed)
		v1.GET("/workflows/:workflow_id/branch-feed/messages/:message_id", handler.GetBranchFeedMessage)
		v1.PUT("/workflows/:workflow_id/branch", handler.UpdateBranch)
		v1.POST("/workflows/:workflow_id/branch/close", handler.CloseBranch)
		// 会话参数（#236 P3）：主会话改过的参数记录与用户撤销；放宽授权要终端解锁（见 branch_params.go）
		v1.GET("/workflows/:workflow_id/branch/params-events", handler.ListBranchParamEvents)
		v1.POST("/workflows/:workflow_id/branch/params-events/:event_id/revert", handler.RevertBranchParamEvent)
		// 分支任务板模式（#379）：继承主会话的板 / 独立板；预检只读，切换在一个事务里复查并执行（合并 / 删除只对网页开放，见 board_mode.go）
		v1.GET("/workflows/:workflow_id/board-mode", handler.GetBoardMode)
		v1.GET("/workflows/:workflow_id/board-mode/preview", handler.PreviewBoardMode)
		v1.PUT("/workflows/:workflow_id/board-mode", handler.SetBoardMode)
		// 决策路由（#236 P2）：升级时限与 L2 兜底开关
		v1.GET("/branch/prefs", handler.GetBranchPrefs)
		v1.PUT("/branch/prefs", handler.UpdateBranchPrefs)

		// Queued & Appended Feedback (支持无交互期间提前追加留言与秒回直取)
		v1.GET("/workflows/:workflow_id/sessions", handler.GetWorkflowSessions)
		v1.GET("/workflows/:workflow_id/sessions/bodies", handler.GetWorkflowSessionBodies)
		v1.POST("/workflows/:workflow_id/append", handler.AppendWorkflowFeedback)
		v1.GET("/workflows/:workflow_id/queued", handler.ListQueuedFeedbacks)
		v1.POST("/feedbacks/queued/:id/revoke", handler.RevokeQueuedFeedback)
		v1.POST("/feedbacks/queued/:id/requeue", handler.RequeueQueuedFeedback) // 已过期、没被读到的追加重新排队（Q257 c）

		// 追加指令收件箱：每条追加的状态、智能体最近一次交互，以及手动开关
		v1.GET("/workflows/:workflow_id/inbox", handler.GetWorkflowInbox)
		// 会话切换的合并请求（#365 三期 S9）：把这个工作流的几个小接口打成一个包；不是重 GET（见 open_bundle.go 与 lane.go）
		v1.GET("/workflows/:workflow_id/open-bundle", handler.GetOpenBundle)
		v1.GET("/inbox/config", handler.GetInboxConfig)
		v1.PUT("/inbox/config", handler.UpdateInboxConfig)

		// 统一消息流（#116）：1:1 会话的消息、已读游标、发送与列表摘要
		v1.GET("/conversations/:id/messages", handler.ListConversationMessages)
		v1.POST("/conversations/:id/messages", handler.SendConversationMessage)
		v1.POST("/conversations/:id/read", handler.MarkConversationRead)
		v1.GET("/conversation-summaries", handler.ConversationSummaries)

		// 群聊（#117）：建群 / 拉人 / 移人 / 设置 / 归档都只有这里的入口（只有你能做），Agent 在 MCP 里没有对应工具
		v1.GET("/groups", handler.ListGroups)
		v1.GET("/groups/candidates", handler.GroupCandidates)
		v1.POST("/groups", handler.CreateGroup)
		v1.GET("/groups/:id", handler.GetGroup)
		v1.PUT("/groups/:id", handler.UpdateGroup)
		v1.POST("/groups/:id/members", handler.AddGroupMembers)
		v1.DELETE("/groups/:id/members/:ref", handler.RemoveGroupMember)
		v1.PUT("/groups/:id/members/:ref/policy", handler.SetGroupMemberPolicy)

		// Agent 身份与状态（#113）：身份清单与改名、会话与当前状态
		v1.GET("/identities", handler.ListAgentIdentities)
		v1.PUT("/identities/:id", handler.UpdateAgentIdentity)
		v1.GET("/agent-sessions", handler.ListAgentSessions)

		// 异步对话模式（#42）：按工作流开关 + 全局的授权档位
		v1.GET("/workflows/:workflow_id/async-mode", handler.GetAsyncMode)
		v1.PUT("/workflows/:workflow_id/async-mode", handler.UpdateAsyncMode)
		v1.POST("/workflows/:workflow_id/async-mode/release-gate", handler.ReleaseGate)
		v1.GET("/workflows/:workflow_id/prompts", handler.GetWorkflowPrompts)
		v1.PUT("/workflows/:workflow_id/prompts", handler.UpdateWorkflowPrompts)
		v1.POST("/workflows/:workflow_id/prompts/preview", handler.PreviewWorkflowPrompts)
		v1.POST("/workflows/:workflow_id/prompts/restore", handler.RestoreWorkflowPrompts)
		v1.POST("/workflows/:workflow_id/prompts/auth/preview", handler.PreviewWorkflowAuth)
		v1.POST("/workflows/:workflow_id/prompts/auth/restore", handler.RestoreWorkflowAuth)
		v1.GET("/wake-prompts/defaults", handler.GetWakePromptDefaults)
		v1.POST("/wake-prompts/preview", handler.PreviewWakePrompt)
		v1.GET("/async-mode/preview", handler.AsyncModePreview)
		v1.GET("/auth-profiles", handler.ListAuthProfiles)
		v1.POST("/auth-profiles", handler.CreateAuthProfile)
		v1.PUT("/auth-profiles/:id", handler.UpdateAuthProfile)
		v1.POST("/auth-profiles/:id/default", handler.SetDefaultAuthProfile)
		v1.POST("/auth-profiles/:id/factory", handler.ResetAuthProfileRules)
		v1.DELETE("/auth-profiles/:id", handler.DeleteAuthProfile)

		// Workflow Drafts (数据库级草稿持久化与跨设备同步)
		v1.GET("/workflows/:workflow_id/drafts", handler.GetWorkflowDraft)
		v1.PUT("/workflows/:workflow_id/drafts", handler.SaveWorkflowDraft)
		v1.DELETE("/workflows/:workflow_id/drafts", handler.DeleteWorkflowDraft)

		// 草稿图片（云存储）：粘贴即上传，提交时被会话直接复用，草稿销毁时删除
		v1.GET("/workflows/:workflow_id/draft-images", handler.ListDraftImages)
		v1.PUT("/workflows/:workflow_id/draft-images/:key", handler.PutDraftImage)
		v1.GET("/workflows/:workflow_id/draft-images/:key", handler.GetDraftImage)
		v1.DELETE("/workflows/:workflow_id/draft-images/:key", handler.DeleteDraftImage)

		// Voice ASR Transcription
		v1.POST("/voice/transcribe", handler.TranscribeAudio)

		// System Settings
		v1.GET("/settings", handler.GetSettings)
		v1.PUT("/settings", handler.UpdateSettings)
		// 升级前置门（#341）：这个安装有没有部署前置门、「升级期间请求最多等待」现在生效的秒数
		v1.GET("/upgrade-front", handler.GetUpgradeFront)

		// 全文检索（#266）：六类内容一起搜；状态与开关
		v1.GET("/search", handler.Search)
		v1.GET("/search/status", handler.SearchStatus)
		v1.PUT("/search/settings", handler.UpdateSearchSettings)
		// 智能体检索开关（#274）：MCP 的 search 工具能不能用全文 / 语义检索；只有网页登录的用户能改。
		v1.GET("/search/agent-access", handler.GetAgentSearchAccess)
		v1.PUT("/search/agent-access", handler.UpdateAgentSearchAccess)
		// 智能体检索额度（#303 C）：search 工具每个令牌每分钟最多查几次；只有网页登录的用户能改。
		v1.GET("/search/agent-quota", handler.GetAgentSearchQuota)
		v1.PUT("/search/agent-quota", handler.UpdateAgentSearchQuota)
		// 相关线索（#303 D）：用户发消息时后台按含义找几条可能相关的旧内容，挂在消息上给智能体看；开关 / 条数 / 相似度下限 / 每小时上限；只有网页登录的用户能改。
		v1.GET("/search/hints", handler.GetSearchHints)
		v1.PUT("/search/hints", handler.UpdateSearchHints)

		// 可选语义检索（#266 第 2 步）：配置、API Key（只写不读）、测试连接、用量
		v1.GET("/search/semantic", handler.GetSemantic)
		v1.PUT("/search/semantic", handler.UpdateSemantic)
		v1.PUT("/search/semantic/key", handler.SetSemanticKey)
		v1.DELETE("/search/semantic/key", handler.ClearSemanticKey)
		v1.POST("/search/semantic/test", handler.TestSemantic)
		v1.GET("/search/semantic/usage", handler.SemanticUsage)
		// 语义检索的运行（2b）：总开关、范围、暂停 / 继续 / 立即检查、重建、清除向量、状态、查询。只给登录的人（V9）。
		v1.GET("/search/semantic/status", handler.SemanticStatus)
		v1.GET("/search/semantic/incomplete", handler.SemanticIncomplete)
		v1.PUT("/search/semantic/enabled", handler.SetSemanticEnabled)
		v1.PUT("/search/semantic/scope", handler.SetSemanticScope)
		v1.POST("/search/semantic/pause", handler.SemanticRun("pause"))
		v1.POST("/search/semantic/resume", handler.SemanticRun("resume"))
		v1.POST("/search/semantic/rescan", handler.SemanticRun("rescan"))
		v1.POST("/search/semantic/rebuild", handler.SemanticRebuild)
		v1.DELETE("/search/semantic/vectors", handler.ClearSemanticVectors)
		v1.GET("/search/semantic/query", handler.SemanticQuery)

		// ntfy 推送设置（凭据只写不读，所以不放进上面的全局设置）
		v1.GET("/notify/ntfy", handler.GetNtfy)
		v1.PUT("/notify/ntfy", handler.UpdateNtfy)
		v1.POST("/notify/ntfy/test", handler.TestNtfy)

		// 通知偏好（#115）：免打扰、ntfy 预览模式、会话级策略
		v1.GET("/notify/prefs", handler.GetNotifyPrefs)
		v1.PUT("/notify/prefs", handler.UpdateNotifyPrefs)
		v1.PUT("/notify/conversations", handler.SetNotifyConversation)
		v1.DELETE("/notify/conversations", handler.ResetNotifyConversation)

		// 恢复胶囊主动提醒（#348）：设置页的实时清单（重 GET）、会话页黄条的判定 / 稍后提醒 / 提醒智能体、按工作流的覆盖
		v1.GET("/capsule-reminders", handler.ListCapsuleReminders)
		v1.GET("/workflows/:workflow_id/capsule-reminder", handler.GetCapsuleReminder)
		v1.POST("/workflows/:workflow_id/capsule-reminder/snooze", handler.SnoozeCapsuleReminder)
		v1.POST("/workflows/:workflow_id/capsule-reminder/nudge", handler.NudgeCapsuleReminder)
		v1.PUT("/workflows/:workflow_id/capsule-reminder/override", handler.PutCapsuleOverride)
		v1.DELETE("/workflows/:workflow_id/capsule-reminder/override", handler.DeleteCapsuleOverride)

		// 侧栏会话的手动顺序（#318）：存在服务器上，多设备一致；整表替换 + 乐观并发（base_version），变更后广播 sidebar_order_updated
		v1.GET("/ui/sidebar-order", handler.GetSidebarOrder)
		v1.PUT("/ui/sidebar-order", handler.PutSidebarOrder)

		// User Norms (Skills)
		v1.GET("/norms", handler.ListNorms)
		v1.GET("/norms/:name", handler.GetNorm)
		v1.POST("/norms", handler.CreateNorm)
		v1.PUT("/norms/:name", handler.UpdateNorm)
		v1.DELETE("/norms/:name", handler.DeleteNorm)

		// MCP Credentials
		v1.GET("/credentials", handler.ListCredentials)
		v1.GET("/credentials/:id", handler.GetCredential)
		v1.POST("/credentials", handler.CreateCredential)
		v1.POST("/credentials/preview", handler.PreviewCredentialTools)
		v1.PUT("/credentials/:id", handler.UpdateCredential)
		v1.DELETE("/credentials/:id", handler.DeleteCredential)
		v1.POST("/credentials/:id/regenerate", handler.RegenerateCredentialToken)
		handler.registerOAuthRoutes(v1)
		// 查看旧令牌：必须再次提交 Web 密码（见 credentials_reveal.go），与登录共用反爆破额度。
		v1.POST("/credentials/:id/reveal", auth.RevealCredentialToken)

		// Workflow Phases
		v1.GET("/workflows/:workflow_id/phase", handler.GetWorkflowPhase)
		v1.PUT("/workflows/:workflow_id/phase", handler.SetWorkflowPhase)

		// Workflow Sheet (会话工作表 / 文档)
		v1.GET("/workflows/:workflow_id/checkpoints", handler.ListWorkflowCheckpoints)
		v1.GET("/workflows/:workflow_id/sheet", handler.GetWorkflowSheet)
		v1.PUT("/workflows/:workflow_id/sheet", handler.SaveWorkflowSheet)

		// 项目文档库
		v1.GET("/workflows/:workflow_id/docs", handler.ListProjectDocs)
		v1.POST("/workflows/:workflow_id/docs", handler.CreateProjectDoc)
		v1.GET("/workflows/:workflow_id/docs/search", handler.SearchProjectDocs)
		v1.GET("/workflows/:workflow_id/docs/blueprint", handler.GetProjectDocsBlueprint)
		v1.GET("/workflows/:workflow_id/docs/export.zip", handler.ExportProjectDocsZip)
		// 带斜杠的路径走 query（Gin 的 :doc 无法匹配嵌套路径；%2F 会被解码成 / 导致 404）
		v1.GET("/workflows/:workflow_id/docs/content", handler.GetProjectDoc)
		v1.PUT("/workflows/:workflow_id/docs/content", handler.UpdateProjectDoc)
		v1.DELETE("/workflows/:workflow_id/docs/content", handler.DeleteProjectDoc)
		v1.POST("/workflows/:workflow_id/docs/content/archive", handler.ArchiveProjectDoc)
		v1.GET("/workflows/:workflow_id/docs/content/revisions", handler.ListProjectDocRevisions)
		v1.GET("/workflows/:workflow_id/docs/content/links", handler.GetProjectDocLinks)
		v1.GET("/workflows/:workflow_id/docs/:doc/links", handler.GetProjectDocLinks)
		v1.POST("/workflows/:workflow_id/docs/content/revisions/:rev/restore", handler.RestoreProjectDocRevision)
		v1.POST("/workflows/:workflow_id/docs/content/comments", handler.PostProjectDocComment)
		v1.GET("/workflows/:workflow_id/docs/:doc", handler.GetProjectDoc)
		v1.PUT("/workflows/:workflow_id/docs/:doc", handler.UpdateProjectDoc)
		v1.DELETE("/workflows/:workflow_id/docs/:doc", handler.DeleteProjectDoc)
		v1.POST("/workflows/:workflow_id/docs/:doc/archive", handler.ArchiveProjectDoc)
		v1.GET("/workflows/:workflow_id/docs/:doc/revisions", handler.ListProjectDocRevisions)
		v1.POST("/workflows/:workflow_id/docs/:doc/revisions/:rev/restore", handler.RestoreProjectDocRevision)
		v1.POST("/workflows/:workflow_id/docs/:doc/comments", handler.PostProjectDocComment)

		// 项目知识库（#114）：只有登录的「人」能调用；Agent 经 MCP，没有这些入口。
		v1.GET("/projects", handler.ListProjects)
		v1.POST("/projects", handler.CreateProject)
		v1.GET("/projects/suggestions", handler.ProjectSuggestions)
		v1.GET("/projects/:id", handler.GetProject)
		v1.GET("/projects/:id/boards", handler.ProjectBoards) // 项目页「任务」页签：项目相关的任务板（#291，只读）
		v1.PUT("/projects/:id", handler.UpdateProject)
		v1.DELETE("/projects/:id", handler.ArchiveProject)
		v1.POST("/projects/:id/dirs", handler.AddProjectDir)
		v1.DELETE("/projects/:id/dirs/:dir_id", handler.RemoveProjectDir)
		v1.PUT("/projects/:id/modules", handler.UpsertProjectModule)
		v1.DELETE("/projects/:id/modules", handler.DeleteProjectModule)
		v1.GET("/projects/:id/migration", handler.ProjectMigration)
		v1.POST("/projects/:id/migration", handler.ApplyProjectMigration)
		v1.GET("/projects/:id/docs", handler.ListProjectKnowledge)
		v1.GET("/projects/:id/docs/search", handler.SearchProjectKnowledge)
		v1.GET("/projects/:id/docs/export.zip", handler.ExportProjectKnowledgeZip)
		v1.GET("/projects/:id/archive", handler.ExportProjectArchive)
		v1.GET("/projects/:id/grants", handler.ListProjectGrants)
		v1.POST("/projects/:id/grants", handler.CreateProjectGrant)
		v1.DELETE("/projects/:id/grants/:grant_id", handler.RevokeProjectGrant)
		v1.GET("/projects/:id/module-page", handler.ProjectModulePage)
		v1.GET("/projects/:id/blueprint", handler.ProjectBlueprint)
		v1.GET("/artifacts/:id", handler.GetArtifact)
		v1.POST("/artifacts/:id/ticket", auth.IssueArtifactTicket)
		v1.GET("/artifacts/:id/data", handler.ListArtifactData)
		v1.GET("/artifacts/:id/data/:key", handler.GetArtifactData)
		v1.PUT("/artifacts/:id/data/:key", handler.PutArtifactData)
		v1.DELETE("/artifacts/:id/data/:key", handler.DeleteArtifactData)
		v1.GET("/artifacts/:id/comments", handler.ListArtifactComments)
		v1.POST("/artifacts/:id/comments", handler.PostArtifactComment)
		v1.POST("/artifacts/:id/comments/:cid/resolve", handler.ResolveArtifactComment)
		v1.GET("/workflows/:workflow_id/project", handler.WorkflowProject)
		v1.GET("/audit", handler.ListAudit)
		v1.GET("/audit/export.csv", handler.ExportAuditCSV)

		// Security & Rate Limiting & Credentials
		v1.GET("/auth/blocked_ips", auth.GetBlockedIPs)
		v1.POST("/auth/unblock_ip", auth.UnblockIP)
		v1.POST("/auth/clear_blocked_ips", auth.ClearAllBlockedIPs)
		v1.POST("/auth/sse_ticket", auth.IssueSSETicket)
		v1.POST("/auth/change_credentials", auth.ChangeCredentials)
		v1.POST("/auth/reset_credentials", auth.ResetCredentials)

		// 任务清单（WorkItem）：独立于会话的工作清单，与下面托管自驾的编排任务是两回事
		v1.GET("/work-items", handler.ListWorkItems)
		v1.POST("/work-items", handler.CreateWorkItem)
		v1.GET("/work-items/assignees", handler.ListWorkItemAssignees)
		v1.GET("/work-items/by-seq", handler.GetWorkItemBySeq)
		v1.GET("/work-items/search", handler.SearchWorkItems)
		v1.GET("/work-items/:id", handler.GetWorkItem)
		v1.GET("/workflows/:workflow_id/work-updates", handler.GetWorkflowUpdates)

		v1.GET("/workflows/:workflow_id/confirms/board", handler.GetConfirmsBoard)
		v1.GET("/workflows/:workflow_id/confirms", handler.ListConfirms)
		v1.GET("/workflows/:workflow_id/confirms/:ref", handler.GetConfirm)
		v1.POST("/workflows/:workflow_id/confirms/answer-batch", handler.AnswerConfirmBatch)
		v1.POST("/workflows/:workflow_id/confirms/:ref/answer", handler.AnswerConfirm)
		v1.POST("/workflows/:workflow_id/confirms/:ref/dismiss", handler.DismissConfirm)
		v1.PUT("/work-items/:id", handler.UpdateWorkItem)
		v1.POST("/work-items/:id/improve", handler.ImproveWorkItem)
		v1.DELETE("/work-items/:id", handler.DeleteWorkItem)
		v1.POST("/work-items/:id/sessions", handler.LinkWorkItemSession)
		v1.DELETE("/work-items/:id/sessions/:session_id", handler.UnlinkWorkItemSession)
		// 任务的模块规划：每个工作流一棵最多两层的树（模块 → 功能）
		v1.GET("/work-modules", handler.ListWorkModules)
		v1.POST("/work-modules", handler.CreateWorkModule)
		v1.PUT("/work-modules/:id", handler.UpdateWorkModule)
		v1.POST("/work-modules/:id/move", handler.MoveWorkModule)
		v1.DELETE("/work-modules/:id", handler.DeleteWorkModule)

		// Tasks & Orchestration
		v1.GET("/tasks", handler.ListTasks)
		v1.POST("/tasks", handler.CreateTask)
		v1.GET("/tasks/:id", handler.GetTask)
		v1.PUT("/tasks/:id/stages", handler.UpdateTaskStages)
		v1.GET("/tasks/:id/reports", handler.ReadReports)
		v1.GET("/tasks/:id/feedbacks", handler.ReadTaskFeedbacks)
		v1.POST("/tasks/:id/feedbacks", handler.SendTaskFeedback)
		v1.POST("/tasks/:id/ack", handler.AckReports)
	}

	// Static Web Assets / Embedded SPA
	if staticFS != nil {
		fileServer := http.FileServer(http.FS(staticFS))
		engine.NoRoute(func(c *gin.Context) {
			path := c.Request.URL.Path
			if strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/mcp") {
				c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
				return
			}
			// /.well-known/、/hooks/ 与 /sdk/cursor/（垫片的安装入口）下没匹配到的路径（含 %2f 之类畸形写法）一律干净的 404，
			// 不要落到 SPA 兜底页上返回 200 text/html。
			if strings.HasPrefix(path, "/.well-known/") || strings.HasPrefix(path, "/hooks/") || strings.HasPrefix(path, "/sdk/cursor/") {
				c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
				return
			}
			// OAuth 协议端点在 oauth.Service 上注册；/oauth/consent 是前端 SPA 路由。
			if strings.HasPrefix(path, "/oauth/") && path != "/oauth/consent" {
				c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
				return
			}
			if path == "/oauth/consent" {
				c.Header("X-Frame-Options", "DENY")
				c.Header("Content-Security-Policy", "frame-ancestors 'none'")
			}

			// Check if file exists in staticFS
			name := strings.TrimPrefix(path, "/")
			f, err := staticFS.Open(name)
			if err == nil {
				f.Close()
				// 缓存头见 static_cache.go：带哈希的产物缓存一年，其余 no-cache + ETag（回访省掉整套前端的重复下载）。
				staticCacheHeaders(c.Writer.Header(), staticFS, name)
				if name == "index.html" {
					handler.setDocumentDiagHeaders(c)
				}
				fileServer.ServeHTTP(c.Writer, c.Request)
				return
			}

			// SPA fallback to index.html（页面本身永远 no-cache：发新版后第一次打开就生效）
			staticCacheHeaders(c.Writer.Header(), staticFS, "index.html")
			handler.setDocumentDiagHeaders(c) // 浏览器崩溃自报要用的响应头（#290，见 browser_diag.go）；只有「首页」类响应带
			c.Request.URL.Path = "/"
			fileServer.ServeHTTP(c.Writer, c.Request)
		})
	}

	return &Server{
		cfg:             cfg,
		store:           st,
		mcpServer:       mcpServer,
		broker:          broker,
		auth:            auth,
		handler:         handler,
		engine:          engine,
		terminal:        terminalHub,
		terminalLimiter: terminalLimiter,
		ntfy:            ntfyNotifier,
		notifier:        gateNotify,
		exceptions:      exceptions,
		boardRemind:     newBoardReminder(st, gateNotify, cfg.BoardStaleUnitMs),
		capsuleRemind:   newCapsuleReminder(st, gateNotify, broker, cfg.CapsuleScanMs),
		branchEsc:       newBranchEscalator(st, cfg.BranchEscalateUnitMs, handler.notifyEscalatedAsks),
	}
}

// Start 启动需要后台协程的组件（终端总闸监视与周期清理）。应在开始接受连接之前调用；重复调用无副作用。
func (s *Server) Start() {
	// 升级前置门（#341）：先把设置里的等待时长写进前置门读取的小文件（没部署前置门时什么都不做）。
	// 放在最前面、早于开始接受连接：前置门每 2 秒读一次这个文件，Hub 重启后它读到的永远是当前设置。
	s.handler.syncFrontConfigLogged(context.Background())
	if s.terminal != nil {
		s.terminal.Start()
	}
	s.startWorkItemMaintenance()
	s.startDraftImageMaintenance()
	s.startTrashMaintenance()
	// 全文索引的后台协程（#266）：启动后几秒回填 / 对账一次，之后处理业务写入标出来的脏行并周期性对账。
	// 开关关闭时协程空转（每个入口都先看开关）。
	s.store.StartSearchIndexer(context.Background())
	// 语义检索：按持久化的设置恢复上次的运行。默认关闭 / 没勾项目 / 没有可用密钥时什么都不会启动（零协程、零外呼）。
	s.handler.semctl.Notify()
	if s.exceptions != nil {
		s.exceptions.start()
	}
	s.boardRemind.start()
	s.capsuleRemind.start()
	s.branchEsc.start()
}

// Shutdown 优雅关闭被 HTTP 服务器「劫持」的长连接（终端 WebSocket）：http.Server.Shutdown 不会处理它们，
// 因此必须在 http.Server.Shutdown 之前调用，让终端连接带着关闭码结束。
func (s *Server) Shutdown(ctx context.Context) {
	// 第一步：排空 MCP 挂起的反馈等待（#307）。它们一次最长挂 120 秒，等不到自然收尾；以前的做法是 http.Server.Shutdown 等 5 秒后
	// 强行断开，智能体看到的是传输错误。现在让它们立刻带着重启回执返回（回执写完才继续往下关闭）。必须排在 broker / 终端 Hub
	// 之前关闭：叫醒的等待还要广播会话状态、读库。
	if s.mcpServer != nil {
		if rep := s.mcpServer.Drain(ctx, mcp.DefaultDrainWait); rep.Held > 0 || rep.Left > 0 {
			log.Printf("MCP drain: %d held feedback wait(s) answered with a restart receipt in %v (%d still open)", rep.Held-rep.Left, rep.Waited.Round(time.Millisecond), rep.Left)
		}
	}
	s.stopWorkItemMaintenance()
	s.stopDraftImageMaintenance()
	s.stopTrashMaintenance()
	s.store.StopSearchIndexer()
	s.handler.semctl.Close()
	if s.exceptions != nil {
		s.exceptions.stop()
	}
	s.boardRemind.stop()
	s.capsuleRemind.stop()
	s.branchEsc.stop()
	s.ntfy.Stop()
	if s.broker != nil {
		s.broker.Close()
	}
	if s.terminal != nil {
		s.terminal.Shutdown(ctx)
	}
	if s.terminalLimiter != nil {
		s.terminalLimiter.Close()
	}
}

// Terminal 返回终端 Hub（可能为 nil）。
func (s *Server) Terminal() *terminal.Hub {
	return s.terminal
}

func (s *Server) Engine() *gin.Engine {
	return s.engine
}

func (s *Server) MCPServer() *mcp.Server {
	return s.mcpServer
}

func (s *Server) Store() *store.Store {
	return s.store
}

func (s *Server) Broker() *SSEBroker {
	return s.broker
}

func (s *Server) Run(addr string) error {
	return s.engine.Run(addr)
}
