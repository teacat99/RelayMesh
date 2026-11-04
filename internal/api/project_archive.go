package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	docpkg "github.com/teacat99/RelayMesh/v2/internal/docs"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 项目归档导出（#270）的 REST 入口。打包规则、文件格式与校验在 internal/archive，读库在 store.ArchiveSource；
// 这里只管：登录、参数、同一时刻只导一份、流式写给客户端、写一条不含正文的审计。
//
// 流式写出的核心（serveArchive）是两个入口共用的：登录后的 REST 导出（本文件），与 MCP 令牌凭一次性票据下载
// （archive_mcp.go，#272）。两条路径走同一份打包代码、同一把「同一时刻只导一份」的闸、同一种审计。

// archiveWriteStall 是客户端允许的最长「写停滞」：每写一块之前把写截止时间推后这么久。
// 服务器本身有 10 分钟的整体写超时，对一个可能很大的归档不合适；这里改成「只要还在流动就不超时，停滞超过这个时长才中止」。
const archiveWriteStall = 60 * time.Second

// archiveStream 是写给客户端的流：每次写之前推后写截止时间，并统计已写出的字节数。
type archiveStream struct {
	w     io.Writer
	rc    *http.ResponseController
	bytes int64
	sum   hash.Hash // 写出去的字节的 SHA-256：下载完成后与 status 的 zip_sha256 对照，能发现传输中的截断或损坏
}

func newArchiveStream(w http.ResponseWriter) *archiveStream {
	return &archiveStream{w: w, rc: http.NewResponseController(w), sum: sha256.New()}
}

func (s *archiveStream) Write(p []byte) (int, error) {
	_ = s.rc.SetWriteDeadline(time.Now().Add(archiveWriteStall)) // 不支持截止时间的 writer（测试用的）返回错误，忽略即可
	n, err := s.w.Write(p)
	s.bytes += int64(n)
	s.sum.Write(p[:n])
	return n, err
}

func (s *archiveStream) hexSum() string { return hex.EncodeToString(s.sum.Sum(nil)) }

// archiveUnmigratedDir 是归档 docs/ 下放「还挂在工作流名下、没有并入项目」的文档的目录：
// 项目页的「迁移」没做完的项目，这些文档不在项目知识库里，但同样是项目的信息，不能在归档里悄悄消失。
const archiveUnmigratedDir = "_unmigrated"

// archiveDocItems 返回归档里的文档清单：项目文档按项目内路径放在 docs/ 下；范围内工作流名下尚未并入项目的文档放在
// docs/_unmigrated/<工作流>/ 下（不同工作流可以有同路径的文档，所以多一层工作流目录；目录名用 archive.SafeStem，
// 不会撞也不会逃出 docs/）。导出（正文）与预览（只数篇数）共用它，保证两边的数字一致。
func (h *APIHandler) archiveDocItems(ctx context.Context, src *store.ArchiveSource) ([]model.ProjectDoc, error) {
	items, err := h.store.ListProjectDocs(ctx, store.ProjectDocFilter{ProjectID: src.Project().ID, IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	for _, wf := range src.WorkflowIDs() {
		legacy, err := h.store.ListProjectDocs(ctx, store.ProjectDocFilter{WorkflowID: wf, IncludeArchived: true})
		if err != nil {
			return nil, err
		}
		for _, d := range legacy {
			if d.ProjectID != 0 {
				continue // 已并入某个项目（本项目的已经在上面，别的项目的不属于这里）
			}
			d.Path = archiveUnmigratedDir + "/" + archive.SafeStem(wf) + "/" + strings.TrimPrefix(d.Path, "/")
			items = append(items, d)
		}
	}
	return items, nil
}

// archiveDocs 返回文档的取数函数：由归档在写 docs/ 时才调用，导出前期不占内存。
func (h *APIHandler) archiveDocs(src *store.ArchiveSource, name string) func(ctx context.Context) ([]archive.DocFile, error) {
	return func(ctx context.Context) ([]archive.DocFile, error) {
		items, err := h.archiveDocItems(ctx, src)
		if err != nil {
			return nil, err
		}
		files := h.buildDocsExport(ctx, "项目 "+name, items)
		out := make([]archive.DocFile, 0, len(files))
		for _, f := range files {
			out = append(out, archive.DocFile{Path: f.Path, Content: []byte(f.Content), Generated: f.Generated})
		}
		return out, nil
	}
}

// archiveDocsCount 数归档里会有几篇文档（不渲染正文）：规则与 buildDocsExport 一致——路径规整不过的会被跳过，生成的 INDEX 不算。
func (h *APIHandler) archiveDocsCount(src *store.ArchiveSource) func(ctx context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		items, err := h.archiveDocItems(ctx, src)
		if err != nil {
			return 0, err
		}
		n := 0
		for _, d := range items {
			if _, nerr := docpkg.NormalizePath(d.Path); nerr == nil {
				n++
			}
		}
		return n, nil
	}
}

// ExportProjectArchive GET /api/v1/projects/:id/archive?after_seq=N&group=<群编号>&group=…
//
// 把项目的过程信息（工作流、群聊、任务、确认项、用户追加、会话轮次、文档）打成一个 zip 流式返回。
//   - after_seq：只导 seq 大于它的群消息（续导）；其它类型每次导出整份。seq 是每个群各自的序号，
//     所以必须同时用 group 指明是哪个群，否则 400（同一个数字套在所有群上会悄悄漏掉序号较小的群的消息）；
//   - group：只导这些群（可重复）；不给就是项目范围内的全部群（只能从头导）；
//   - 同一时刻 Hub 只允许一个导出在读库，其余请求得到 429（库只有一个连接，两个大导出会互相拖慢全站）；
//   - 审计只记范围与数量，不含正文；导出中途失败会中止连接（让浏览器看到下载失败，而不是一个「完整」的坏包）。
func (h *APIHandler) ExportProjectArchive(c *gin.Context) {
	id, ok := projectID(c)
	if !ok {
		return
	}

	var afterSeq int64
	if v := strings.TrimSpace(c.Query("after_seq")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "after_seq 必须是不小于 0 的整数"})
			return
		}
		afterSeq = n
	}
	var groups []string
	for _, g := range c.QueryArray("group") {
		if g = strings.TrimSpace(g); g != "" {
			groups = append(groups, g)
		}
	}

	if afterSeq > 0 && len(groups) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "after_seq 是每个群各自的序号，续导时请用 group=<群编号> 指明是哪个群"})
		return
	}

	if !h.archiveBusy.CompareAndSwap(false, true) {
		c.Header("Retry-After", "10")
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "已有一个归档导出正在进行，请稍后再试"})
		return
	}
	defer h.archiveBusy.Store(false)

	h.serveArchive(c, archiveRun{
		ProjectID: id, AfterSeq: afterSeq, Groups: groups, Via: "web",
		Actor: archiveAuditActor{Kind: "human", Ref: "human", Label: "你"},
	}, nil)
}

// archiveAuditActor 是审计里的操作者：REST 导出是登录的用户本人，MCP 导出是持令牌的脚本 / 智能体。
type archiveAuditActor struct {
	Kind, Ref, Label string
}

// archiveRun 是一次要流式写出的导出。
type archiveRun struct {
	ProjectID uint
	AfterSeq  int64
	Groups    []string
	Include   []string // 规整后的类别（nil = 全部）
	FileName  string   // 空 = 按项目与时间生成
	Via       string   // web | mcp：写进审计
	ExportID  string   // MCP 的导出编号（REST 没有）
	Actor     archiveAuditActor
	// 增量备份（只有 MCP 令牌导出会用到；REST 导出三项都为空）：
	// CredentialID 是令牌凭据（基线按它归属）；Since 是增量的起点基线；BaselineID 是这次导出要登记的新基线（空 = 不登记）。
	CredentialID uint
	Since        string
	BaselineID   string
}

func archiveFileName(slug string, now time.Time, afterSeq int64, partial bool) string {
	name := fmt.Sprintf("relaymesh-archive-%s-%s", safeDownloadName(slug), now.UTC().Format("20060102-150405"))
	if afterSeq > 0 {
		name += fmt.Sprintf("-after%d", afterSeq)
	}
	if partial {
		name += "-partial"
	}
	return name + ".zip"
}

// serveArchive 把一次导出流式写给客户端：准备（取水位、校验范围）→ 响应头 → 分页写出 → 审计。调用方必须已经持有 archiveBusy。
//
// onFinish 在写出结束（成功、失败、或准备阶段就失败）时调用一次，用来让调用方（票据登记簿）收尾；
// 它先于「中途失败就中止连接」的 panic 执行，所以不会漏掉。准备阶段的失败（项目没了、范围不合法）没有任何数据离开过 Hub，
// 不写审计；写出开始之后的结果（含中途失败）都写。
func (h *APIHandler) serveArchive(c *gin.Context, run archiveRun, onFinish func(archiveOutcome)) {
	ctx := c.Request.Context()
	finish := func(out archiveOutcome) {
		if onFinish != nil {
			onFinish(out)
		}
	}

	// 增量导出：先把起点基线取出来（再核对一遍归属与保留期），拿不到就在写出任何字节之前报错。
	var since *archive.Since
	include := run.Include
	if run.Since != "" {
		var err error
		if since, err = h.loadSince(ctx, run); err != nil {
			finish(archiveOutcome{Err: err})
			abortArchive(c, err)
			return
		}
		include = nil // 范围由基线决定
	}

	src, err := h.store.NewArchiveSource(ctx, run.ProjectID)
	if err != nil {
		finish(archiveOutcome{Err: err})
		respondDocError(c, err)
		return
	}
	now := time.Now()
	info := src.Project()
	opts := archive.Options{
		Now: now, HubVersion: h.cfg.Version, AfterSeq: run.AfterSeq, Groups: run.Groups, Include: include,
		Docs: h.archiveDocs(src, info.Name), Since: since,
	}
	if run.BaselineID != "" {
		opts.NewBaselineID = run.BaselineID
		opts.OnBaseline = h.saveBaseline(ctx, run, now)
	}
	plan, err := archive.Prepare(ctx, src, opts)
	if err != nil {
		finish(archiveOutcome{Err: err})
		var unknown *archive.UnknownGroupError
		switch {
		case errors.As(err, &unknown), errors.Is(err, archive.ErrInvalidOptions):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		default:
			log.Printf("[archive] 准备导出失败 project=%d: %v", run.ProjectID, err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "导出失败，请稍后重试"})
		}
		return
	}

	name := run.FileName
	if name == "" {
		name = archiveFileName(info.Slug, now, run.AfterSeq, false)
	}
	hdr := c.Writer.Header()
	hdr.Set("Content-Type", "application/zip")
	hdr.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", name))
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Accel-Buffering", "no") // 反代（nginx / openresty）不要把整个归档攒在内存或磁盘里再发

	stream := newArchiveStream(c.Writer)
	m, werr := plan.Write(ctx, stream)
	_ = stream.rc.SetWriteDeadline(time.Time{})

	out := archiveOutcome{Manifest: m, Bytes: stream.bytes, Err: werr, Wrote: true}
	if werr == nil && m != nil {
		if sum, serr := m.SHA256(); serr == nil {
			out.ManifestSHA = sum
		}
		out.ZipSHA = stream.hexSum()
	}
	out.Baseline = h.settleBaseline(ctx, run, werr == nil && m != nil)
	h.auditArchiveExport(ctx, run, info, out)
	finish(out)

	if werr == nil {
		return
	}
	log.Printf("[archive] 导出失败 project=%d 已写 %d 字节: %v", run.ProjectID, stream.bytes, werr)
	if !c.Writer.Written() {
		// 还没有任何字节到达客户端：换回一个正常的 JSON 错误。
		hdr.Del("Content-Disposition")
		hdr.Del("X-Accel-Buffering")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "导出失败，请稍后重试"})
		return
	}
	// 响应头与一部分数据已经发出，没法再换成错误页：中止连接，浏览器会显示「下载失败」，不会把截断的 zip 当成功。
	panic(http.ErrAbortHandler)
}

// auditArchiveExport 记一条审计：范围、数量、字节数、是否完整；不含任何正文。客户端中途断开时 ctx 已取消，
// 审计仍要写下来，所以脱开请求的取消。MCP 令牌导出的署名是「令牌名称 + 自报身份」，detail.via = "mcp"。
func (h *APIHandler) auditArchiveExport(ctx context.Context, run archiveRun, info archive.ProjectInfo, out archiveOutcome) {
	detail := map[string]any{
		"complete":  out.Err == nil,
		"bytes":     out.Bytes,
		"after_seq": run.AfterSeq,
		"via":       run.Via,
	}
	if run.ExportID != "" {
		detail["export_id"] = run.ExportID
	}
	if len(run.Groups) > 0 {
		detail["groups"] = run.Groups
	}
	if len(run.Include) > 0 {
		detail["include"] = run.Include
	}
	if out.Manifest != nil {
		detail["counts"] = out.Manifest.Counts
		detail["format_version"] = out.Manifest.FormatVersion
		if run.Via == "mcp" {
			detail["watermark"] = out.Manifest.Watermark
		}
	}
	if out.ManifestSHA != "" {
		detail["manifest_sha256"] = out.ManifestSHA
	}
	if run.Since != "" {
		detail["mode"] = archiveModeIncremental
		detail["since"] = run.Since
	}
	if run.BaselineID != "" {
		detail["baseline_id"] = run.BaselineID
		if out.Baseline != "" {
			detail["baseline_state"] = out.Baseline
		}
	}
	if out.Manifest != nil && out.Manifest.Delta != nil {
		detail["delta"] = *out.Manifest.Delta
	}
	if out.Err != nil {
		msg := out.Err.Error()
		if len(msg) > 200 {
			msg = msg[:200]
		}
		detail["error"] = msg
	}
	_, _ = h.store.AddAuditEvent(context.WithoutCancel(ctx), store.AuditInput{
		ProjectID: run.ProjectID, ActorKind: run.Actor.Kind, ActorRef: run.Actor.Ref, ActorLabel: run.Actor.Label,
		Action: model.AuditProjectExport, ScopeKind: "project", ScopeRef: strconv.FormatUint(uint64(run.ProjectID), 10), Target: info.Name, Detail: detail,
	})
}
