package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/mcp"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 项目归档导出的 MCP 一侧（#272）：令牌调用 project_archive 工具 → plan / export / status；
// export 登记一次导出并返回一次性下载票据，包本身在下载端点（DownloadProjectArchive）才生成并流式写出。
//
// 安全模型：
//   - 令牌是边界：工具要求凭据带「项目归档导出」位且项目在凭据自己的名单里（MCP 一侧检查）；下载端点再检查一遍，
//     并且要求出示取得票据的同一把令牌（票据绑定令牌的 SHA-256）；
//   - 票据 256 位随机、只存内存、10 分钟有效、完整取完一次后作废、从不进日志或审计（访问日志的脱敏器遮掉 ?ticket=）；
//   - 同一时刻只有一个导出在读库（与登录的 REST 导出共用 archiveBusy）；
//   - 包的内容从不经过 MCP 对话；Hub 也不往主机目录写文件。

// archiveDownloadPath 是一次性票据下载端点的路径（挂在不走登录的公共组里，由 handler 自己鉴权）。
const archiveDownloadPath = "/api/v1/archive/download"

// archiveExporter 返回 MCP 一侧用的导出能力。
func (h *APIHandler) archiveExporter() mcp.ArchiveExporter { return archiveMCP{h: h} }

type archiveMCP struct{ h *APIHandler }

type archiveLimitsView struct {
	TicketTTLSeconds int `json:"ticket_ttl_seconds"`
	ExportsPerHour   int `json:"exports_per_hour"`
	OpenTickets      int `json:"open_tickets"`
}

func archiveLimits() archiveLimitsView {
	return archiveLimitsView{TicketTTLSeconds: int(archiveTicketTTL / time.Second), ExportsPerHour: archiveExportsPerHour, OpenTickets: archiveMaxOpenTickets}
}

// archivePlanResult 是 plan 的返回：预览本身（见 archive.Summary）加上限额与说明。
type archivePlanResult struct {
	*archive.Summary
	Limits archiveLimitsView `json:"limits"`
	Note   string            `json:"note"`
}

// archiveExpected 是 export 登记那一刻的快照：真正的水位以包里的 manifest.json 为准。
type archiveExpected struct {
	Counts    archive.Counts         `json:"counts"`
	Watermark archive.Watermark      `json:"watermark"`
	Groups    []archive.GroupSummary `json:"groups"`
}

// archiveBasedOnView 说明增量包基于哪个基线（也就是哪个包）。
type archiveBasedOnView struct {
	BaselineID     string `json:"baseline_id"`
	Kind           string `json:"kind"`
	ManifestSHA256 string `json:"manifest_sha256"`
	ExportedAt     string `json:"exported_at"`
	ExpiresAt      string `json:"expires_at"`
}

type archiveIssueResult struct {
	ExportID string                 `json:"export_id"`
	State    string                 `json:"state"`
	Mode     string                 `json:"mode"`
	Project  archive.SummaryProject `json:"project"`
	Include  []string               `json:"include"`
	Group    []string               `json:"group,omitempty"`
	AfterSeq int64                  `json:"after_seq,omitempty"`
	// Since 与 BasedOn 只在增量导出里出现；BaselineID 是这次导出登记的新基线（下载完整取走之后才能当下一次增量的起点），
	// 只续导某个群的消息时不登记基线，也就没有它。
	Since            string              `json:"since,omitempty"`
	BasedOn          *archiveBasedOnView `json:"based_on,omitempty"`
	BaselineID       string              `json:"baseline_id,omitempty"`
	IssuedAt         string              `json:"issued_at"`
	ExpiresAt        string              `json:"expires_at"`
	ExpiresInSeconds int                 `json:"expires_in_seconds"`
	DownloadURL      string              `json:"download_url"`
	FileName         string              `json:"file_name"`
	Curl             string              `json:"curl"`
	Expected         archiveExpected     `json:"expected"`
	Notes            []string            `json:"notes"`
}

// archiveBaseURLPattern 限定拿来拼下载网址与 curl 命令的「协议 + 主机」：来自请求的 Host 头，
// 只接受普通的主机名 / IP / 端口，其余（引号、空白、分号……）一律不拼进可以直接执行的命令里。
var archiveBaseURLPattern = regexp.MustCompile(`^https?://[A-Za-z0-9._\-:\[\]]+$`)

func errArchiveBusy() error {
	return &archiveError{Code: "busy", HTTP: http.StatusTooManyRequests, Retry: 10 * time.Second,
		Msg: "已有一个归档导出正在进行（同一时刻只允许一个在读库），请稍后再试"}
}

func archiveProjectError(err error, projectID uint) error {
	var ae *store.AppError
	if errors.As(err, &ae) && ae.Kind == store.ErrNotFound {
		return newArchiveError(http.StatusNotFound, "project_not_found", fmt.Sprintf("项目 %d 不存在（可能已被删除）；请用户在权限页更新这把令牌的项目名单", projectID))
	}
	log.Printf("[archive] 读取项目失败 project=%d: %v", projectID, err)
	return newArchiveError(http.StatusInternalServerError, "internal", "读取项目失败，请稍后重试")
}

// archiveSummary 做 plan 与 export 共用的准备：规整参数、占住「同一时刻只导一份」的闸、读项目、取各类条数与水位。
// 它读的比真正导出少得多（群消息与会话只数条数，文档只数篇数）。返回规整后的类别（nil = 全部）。
func (h *APIHandler) archiveSummary(ctx context.Context, req mcp.ArchiveRequest) (*archive.Summary, []string, error) {
	include, err := archive.NormalizeInclude(req.Include)
	if err != nil {
		return nil, nil, newArchiveError(http.StatusBadRequest, "bad_request", err.Error())
	}
	if !h.archiveBusy.CompareAndSwap(false, true) {
		return nil, nil, errArchiveBusy()
	}
	defer h.archiveBusy.Store(false)

	src, err := h.store.NewArchiveSource(ctx, req.ProjectID)
	if err != nil {
		return nil, nil, archiveProjectError(err, req.ProjectID)
	}
	plan, err := archive.Prepare(ctx, src, archive.Options{
		Now: time.Now(), HubVersion: h.cfg.Version, AfterSeq: req.AfterSeq, Groups: req.Groups, Include: include,
		Docs: h.archiveDocs(src, src.Project().Name), DocsCount: h.archiveDocsCount(src),
	})
	if err != nil {
		var unknown *archive.UnknownGroupError
		if errors.As(err, &unknown) {
			return nil, nil, newArchiveError(http.StatusBadRequest, "group_unknown", err.Error())
		}
		if errors.Is(err, archive.ErrInvalidOptions) {
			return nil, nil, newArchiveError(http.StatusBadRequest, "bad_request", err.Error())
		}
		log.Printf("[archive] 预览准备失败 project=%d: %v", req.ProjectID, err)
		return nil, nil, newArchiveError(http.StatusInternalServerError, "internal", "准备导出失败，请稍后重试")
	}
	sum, err := plan.Summary(ctx)
	if err != nil {
		log.Printf("[archive] 预览统计失败 project=%d: %v", req.ProjectID, err)
		return nil, nil, newArchiveError(http.StatusInternalServerError, "internal", "统计失败，请稍后重试")
	}
	return sum, include, nil
}

// Plan 只读地描述一次导出会包含什么；不登记任何东西。
func (a archiveMCP) Plan(ctx context.Context, actor mcp.ArchiveActor, req mcp.ArchiveRequest) (any, error) {
	if err := a.h.archives.allowPlan(actor.CredentialID); err != nil {
		return nil, err
	}
	sum, _, err := a.h.archiveSummary(ctx, req)
	if err != nil {
		return nil, err
	}
	return archivePlanResult{
		Summary: sum, Limits: archiveLimits(),
		Note: "只读预览，没有登记任何东西。数字是此刻的快照；要取包请用 action=export。续导群消息：记下每个群的 last_seq，下次用 group + after_seq 只导新增的。" +
			"定时备份整个项目：先做一次全量 export，之后每次 export since=<上一次的 baseline_id> 只取新增 / 改动 / 删除的部分（离线用 relaymesh archive merge 还原）。",
	}, nil
}

// Issue 登记一次导出：先做和 plan 一样的准备（参数不合法、群不存在在这里就报），再签发一次性下载票据。
// 增量导出（Since 非空）还要先确认起点基线现在能用：不存在 / 过期都在这里明确报错，而不是悄悄退回全量。
func (a archiveMCP) Issue(ctx context.Context, actor mcp.ArchiveActor, req mcp.ArchiveRequest) (any, error) {
	mode := archiveModeFull
	var base *model.ArchiveBaseline
	if req.Since != "" {
		mode = archiveModeIncremental
		b, err := a.h.store.PeekArchiveBaseline(ctx, req.Since, req.ProjectID, actor.CredentialID, a.h.archives.now())
		if err != nil {
			return nil, baselineError(err, req.Since)
		}
		base = b
		req.Include = b.IncludeList() // 范围由基线决定
	}
	sum, include, err := a.h.archiveSummary(ctx, req)
	if err != nil {
		return nil, err
	}
	// 整个项目的导出（没有 group / after_seq 限定）登记一个新基线；只续导某些群的消息不登记。
	baselineID := ""
	if req.AfterSeq == 0 && len(req.Groups) == 0 {
		if baselineID, err = newBaselineID(); err != nil {
			return nil, newArchiveError(http.StatusInternalServerError, "internal", "生成基线编号失败，请稍后重试")
		}
	}
	now := time.Now()
	groups := append([]string(nil), sum.Scope.Groups...)
	fileName := archiveFileName(sum.Project.Slug, now, req.AfterSeq, len(include) > 0)
	if mode == archiveModeIncremental {
		fileName = strings.TrimSuffix(fileName, ".zip") + "-incremental.zip"
	}
	e, secret, err := a.h.archives.issue(archiveIssueInput{
		credID: actor.CredentialID, credName: actor.CredentialName, tokenSHA: actor.TokenSHA256, label: actor.Label,
		project: sum.Project, include: include, groups: groups, afterSeq: req.AfterSeq,
		fileName: fileName,
		counts:   sum.Counts, watermark: sum.Watermark,
		mode: mode, since: req.Since, baselineID: baselineID,
	})
	if err != nil {
		return nil, err
	}

	path := archiveDownloadPath + "?ticket=" + secret
	url, notes := path, []string{}
	if archiveBaseURLPattern.MatchString(actor.BaseURL) {
		url = actor.BaseURL + path
	} else {
		notes = append(notes, "download_url 是相对路径：请接上你访问这个 Hub 用的地址（协议 + 主机 + 端口）。")
	}
	notes = append(notes,
		"下载网址 10 分钟内有效、只能完整取一次；中途断了可在有效期内重试同一个网址。",
		"下载时必须带取得这个网址的同一把令牌（curl 里用环境变量 RELAYMESH_TOKEN）；不要把令牌贴进日志或对话。",
		"包在下载那一刻生成，内容以那一刻的数据为准；expected 只是登记时的快照，真实的水位写在包里的 manifest.json。",
		"取完后用 status 看 manifest_sha256 / zip_sha256，与下载好的文件核对。",
	)
	var basedOn *archiveBasedOnView
	if base != nil {
		v := baselineViewOf(base)
		basedOn = &archiveBasedOnView{BaselineID: v.BaselineID, Kind: v.Kind, ManifestSHA256: v.ManifestSHA256, ExportedAt: v.ExportedAt, ExpiresAt: v.ExpiresAt}
		notes = append(notes,
			"这是增量包（mode=incremental）：只含相对基线 "+base.ID+" 新增 / 改动的记录与删除清单 tombstones.jsonl，不能单独阅读；"+
				"请和它基于的完整包、以及中间的每个增量包按顺序一起保存。",
			"离线核对与还原：relaymesh archive verify <完整包> <增量包…>；relaymesh archive merge <完整包> <增量包…> -o <目录>。",
			"服务端仍要读整个项目来算变化，增量省的是传输与存储。",
		)
	}
	if baselineID != "" {
		notes = append(notes, "这次导出会登记基线 "+baselineID+"：包完整取走之后它才能当下一次增量的起点（export since="+baselineID+"）。"+baselineRetentionNote)
	}
	return archiveIssueResult{
		ExportID: e.id, State: archiveStateIssued, Mode: mode, Project: sum.Project, Include: sum.Include,
		Group: groups, AfterSeq: req.AfterSeq, Since: req.Since, BasedOn: basedOn, BaselineID: baselineID,
		IssuedAt: e.issuedAt.Format(time.RFC3339), ExpiresAt: e.expiresAt.Format(time.RFC3339), ExpiresInSeconds: int(archiveTicketTTL / time.Second),
		DownloadURL: url, FileName: e.fileName,
		Curl:     fmt.Sprintf("curl -fsS -H \"Authorization: Bearer $RELAYMESH_TOKEN\" -o '%s' '%s'", e.fileName, url),
		Expected: archiveExpected{Counts: sum.Counts, Watermark: sum.Watermark, Groups: sum.Groups},
		Notes:    notes,
	}, nil
}

// Status 查看这把令牌名下的导出：带 exportID = 那一次；不带 = 最近的几次。
func (a archiveMCP) Status(ctx context.Context, actor mcp.ArchiveActor, exportID string) (any, error) {
	if exportID == "" {
		baselines, err := a.h.archiveBaselines(ctx, actor)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"exports":   a.h.archives.list(actor.CredentialID),
			"baselines": baselines,
			"note":      "exports 是最近的导出（新的在前，最多 10 条），用 export_id 查看某一次的完整结果；baselines 是这把令牌现在可以用来做增量（export since=<baseline_id>）的基线。" + baselineRetentionNote,
		}, nil
	}
	v, ok := a.h.archives.get(actor.CredentialID, exportID)
	if !ok {
		return nil, newArchiveError(http.StatusNotFound, "export_not_found", "没有这个导出：编号不对、不是这把令牌登记的，或记录已过保留期（结束后保留 1 小时）")
	}
	return v, nil
}

// ---- 下载端点 ----

// auditArchiveDenied 记一条被拒绝的尝试：同一令牌、同一项目、同一原因 30 分钟内只记一条。
func (h *APIHandler) auditArchiveDenied(ctx context.Context, cred *model.MCPCredential, e *archiveExport, code string) {
	_, _ = h.store.AddAuditEvent(context.WithoutCancel(ctx), store.AuditInput{
		ProjectID: e.projectID, ActorKind: "token", ActorRef: "token:" + strconv.FormatUint(uint64(cred.ID), 10),
		ActorLabel: "令牌「" + cred.Name + "」", Action: model.AuditProjectExport, ScopeKind: "project", ScopeRef: strconv.FormatUint(uint64(e.projectID), 10),
		Result: model.AuditDeny, Dedupe: store.AuditCrossReadDedupe, DedupeExact: true,
		Detail: map[string]any{"via": "mcp", "stage": "download", "code": code},
	})
}

// DownloadProjectArchive GET /api/v1/archive/download?ticket=<票据>
//
// MCP 令牌凭 export 返回的一次性票据取包。不走登录（它的调用方是脚本）：自己做完整的鉴权——
// Authorization: Bearer <令牌>（只认请求头）、令牌有归档位且项目在它的名单里、票据存在并且绑定的就是这把令牌、
// 没过期没用过——然后与登录的 REST 导出共用同一份流式打包代码与同一把「同一时刻只导一份」的闸。
func (h *APIHandler) DownloadProjectArchive(c *gin.Context) {
	deny := func(status int, code, msg string) {
		c.Header("Cache-Control", "no-store")
		c.AbortWithStatusJSON(status, gin.H{"error": msg, "code": code})
	}
	denyErr := func(err error) {
		var ae *archiveError
		if errors.As(err, &ae) {
			if ae.Retry > 0 {
				c.Header("Retry-After", strconv.Itoa(int(ae.Retry/time.Second)+1))
			}
			deny(ae.HTTP, ae.Code, ae.Msg)
			return
		}
		deny(http.StatusInternalServerError, "internal", "下载失败，请稍后重试")
	}

	secret := strings.TrimSpace(c.Query("ticket"))
	if secret == "" {
		deny(http.StatusBadRequest, "ticket_required", "缺少 ticket 参数：下载网址由 project_archive 的 export 返回")
		return
	}
	token := ""
	if auth := strings.TrimSpace(c.GetHeader("Authorization")); strings.HasPrefix(auth, "Bearer ") {
		token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	if token == "" {
		c.Header("WWW-Authenticate", `Bearer realm="relaymesh-archive"`)
		deny(http.StatusUnauthorized, "unauthorized", "下载需要在 Authorization 头里带取得这个网址的同一把令牌（Authorization: Bearer <令牌>）")
		return
	}
	if h.mcpServer == nil || h.archives == nil {
		deny(http.StatusServiceUnavailable, "archive_unavailable", "归档导出在这个服务上不可用")
		return
	}

	ctx := c.Request.Context()
	credCtx, err := h.mcpServer.ArchiveCredential(ctx, token, c.ClientIP())
	if err != nil {
		c.Header("WWW-Authenticate", `Bearer realm="relaymesh-archive"`)
		deny(http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	cred := credCtx.Credential
	if cred == nil || !cred.Permissions.Archive {
		deny(http.StatusForbidden, "not_allowed", "这把令牌没有「项目归档导出」权限")
		return
	}
	// 令牌强度：与 MCP 一侧同一道运行时兜底（令牌后来被判定为弱，或库被手工改动）。
	if w := config.MCPTokenWeakness(credCtx.TokenString); w != "" {
		deny(http.StatusForbidden, "weak_token", "令牌强度不足以做归档导出（"+w+"），请在 Web 的权限页重新生成令牌")
		return
	}

	e := h.archives.lookup(secret)
	if e == nil {
		deny(http.StatusNotFound, "ticket_unknown", "下载网址无效：不存在、已被清理，或 Hub 重启过（网址只保存在内存里）；请重新 export")
		return
	}
	sum := sha256.Sum256([]byte(credCtx.TokenString))
	if e.credID != cred.ID || subtle.ConstantTimeCompare([]byte(e.tokenSHA), []byte(hex.EncodeToString(sum[:]))) != 1 {
		h.auditArchiveDenied(ctx, cred, e, "ticket_not_yours")
		deny(http.StatusForbidden, "ticket_not_yours", "这个下载网址不属于这把令牌：必须用取得它的同一把令牌下载（令牌重新生成后旧网址作废）")
		return
	}
	if !cred.ArchiveProjects.Contains(e.projectID) {
		h.auditArchiveDenied(ctx, cred, e, "project_not_allowed")
		deny(http.StatusForbidden, "project_not_allowed", fmt.Sprintf("这把令牌现在不能导出项目 %d：它已不在令牌的允许名单里（名单被用户改过）", e.projectID))
		return
	}

	// 先抢「同一时刻只导一份」的闸，再占住票据：抢不到闸时票据原样保留，稍后重试同一个网址即可。
	if !h.archiveBusy.CompareAndSwap(false, true) {
		denyErr(errArchiveBusy())
		return
	}
	defer h.archiveBusy.Store(false)
	if err := h.archives.claim(e); err != nil {
		denyErr(err)
		return
	}

	h.serveArchive(c, archiveRun{
		ProjectID: e.projectID, AfterSeq: e.afterSeq, Groups: e.groups, Include: e.include, FileName: e.fileName,
		Via: "mcp", ExportID: e.id,
		Actor:        archiveAuditActor{Kind: "token", Ref: "token:" + strconv.FormatUint(uint64(e.credID), 10), Label: e.label},
		CredentialID: e.credID, Since: e.since, BaselineID: e.baselineID,
	}, func(out archiveOutcome) { h.archives.finish(e, out) })
}
