package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/mcp"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 增量备份（#272 阶段 2）在 API 一侧的部分：基线的解析 / 登记 / 转正、错误码、status 里的基线列表。
// 打包规则（摘要、增量包、合并）在 internal/archive；基线的存取与保留规则在 store。
//
// 一次令牌导出的基线是这样走的：登记导出时（Issue）给它起好编号并返回给调用方；下载时（serveArchive）在写清单之前
// 把摘要存成 pending，整个包完整写出后再转为 ready——「包里写着某个基线编号」一定意味着库里有它，
// 而「能当增量起点」一定意味着对应的包已经完整交出（写到一半失败的基线被丢弃）。

// 一次导出登记的基线最后怎样了（archiveOutcome.Baseline）。
const (
	archiveBaselineReady     = "ready"     // 包完整写出，基线可以当下一次增量的起点
	archiveBaselineDiscarded = "discarded" // 包没有写完，基线已丢弃
	archiveBaselineFailed    = "failed"    // 包写完了，但基线没能转正（见日志）；下一次增量会提示先做全量
)

// 导出的种类。
const (
	archiveModeFull        = "full"
	archiveModeIncremental = "incremental"
)

// baselineRetentionNote 把保留规则写给调用方看。
const baselineRetentionNote = "每个项目每把令牌保留最近 5 条基线、最长 30 天；收回授权（关掉归档位、从名单去掉项目、停用或删除令牌）会清掉它们。"

func errBaselineMissing(id string) error {
	return newArchiveError(http.StatusNotFound, "baseline_missing",
		"找不到可用的基线 "+quoteID(id)+"：编号不对、不是这把令牌在这个项目里登记的、已被更新的基线挤掉、或对应的包还没有完整取走。"+
			"请先做一次全量导出（不带 since），用它返回的 baseline_id 做之后的增量。"+baselineRetentionNote)
}

func errBaselineExpired(id string) error {
	return newArchiveError(http.StatusNotFound, "baseline_expired",
		"基线 "+quoteID(id)+" 已超过 30 天的保留期。请先做一次全量导出（不带 since），再用它返回的 baseline_id 做增量。")
}

func quoteID(id string) string {
	r := []rune(id)
	if len(r) > 40 {
		id = string(r[:40]) + "…"
	}
	return "「" + id + "」"
}

// baselineError 把 store 的基线错误翻译成带码的归档错误；其余错误当作内部错误。
func baselineError(err error, id string) error {
	switch {
	case errors.Is(err, store.ErrArchiveBaselineMissing):
		return errBaselineMissing(id)
	case errors.Is(err, store.ErrArchiveBaselineExpired):
		return errBaselineExpired(id)
	}
	log.Printf("[archive] 读取基线失败 id=%s: %v", id, err)
	return newArchiveError(http.StatusInternalServerError, "internal", "读取基线失败，请稍后重试")
}

// newBaselineID 生成一个基线编号。
func newBaselineID() (string, error) {
	id, err := randomHex(10)
	if err != nil {
		return "", err
	}
	return "bl-" + id, nil
}

// archiveBaselineView 是 status 里列出的一条可用基线（不含摘要）。
type archiveBaselineView struct {
	BaselineID     string   `json:"baseline_id"`
	ProjectID      uint     `json:"project_id"`
	Kind           string   `json:"kind"`
	Parent         string   `json:"parent,omitempty"`
	ExportID       string   `json:"export_id,omitempty"`
	ManifestSHA256 string   `json:"manifest_sha256"`
	Include        []string `json:"include"`
	Records        int      `json:"records"`
	ExportedAt     string   `json:"exported_at"`
	CreatedAt      string   `json:"created_at"`
	ExpiresAt      string   `json:"expires_at"`
}

func baselineViewOf(b *model.ArchiveBaseline) archiveBaselineView {
	return archiveBaselineView{
		BaselineID: b.ID, ProjectID: b.ProjectID, Kind: b.Kind, Parent: b.ParentID, ExportID: b.ExportID,
		ManifestSHA256: b.ManifestSHA256, Include: archive.EffectiveInclude(b.IncludeList()), Records: b.Records,
		ExportedAt: b.ExportedAt.UTC().Format(time.RFC3339), CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339),
		ExpiresAt: store.ArchiveBaselineExpiresAt(b).UTC().Format(time.RFC3339),
	}
}

// archiveBaselines 列出这把令牌名下可用的基线（给 status 用）。
func (h *APIHandler) archiveBaselines(ctx context.Context, actor mcp.ArchiveActor) ([]archiveBaselineView, error) {
	rows, err := h.store.ListArchiveBaselines(ctx, actor.CredentialID, nil, h.archives.now())
	if err != nil {
		log.Printf("[archive] 列出基线失败 credential=%d: %v", actor.CredentialID, err)
		return nil, newArchiveError(http.StatusInternalServerError, "internal", "读取基线失败，请稍后重试")
	}
	out := make([]archiveBaselineView, 0, len(rows))
	for i := range rows {
		out = append(out, baselineViewOf(&rows[i]))
	}
	return out, nil
}

// saveBaseline 是 archive.Options.OnBaseline：在清单写出之前把摘要存成 pending。
func (h *APIHandler) saveBaseline(ctx context.Context, run archiveRun, now time.Time) func(*archive.Baseline, string) error {
	return func(b *archive.Baseline, manifestSHA string) error {
		enc, err := b.Encode()
		if err != nil {
			return err
		}
		kind := model.ArchiveBaselineFull
		if run.Since != "" {
			kind = model.ArchiveBaselineIncremental
		}
		row := &model.ArchiveBaseline{
			ID: run.BaselineID, ProjectID: run.ProjectID, CredentialID: run.CredentialID, Kind: kind, ParentID: run.Since,
			ExportID: run.ExportID, ManifestSHA256: manifestSHA, Records: b.Records(), Digests: enc,
			ExportedAt: now.UTC(), CreatedAt: h.archives.now(),
		}
		row.SetIncludeList(b.Include)
		return h.store.SaveArchiveBaseline(ctx, row)
	}
}

// settleBaseline 在包写完（或失败）之后收尾这次导出登记的基线：完整写出 → 转正；否则丢弃。
// 脱开请求的取消：客户端中途断开时 ctx 已取消，丢弃与转正仍要做完。
func (h *APIHandler) settleBaseline(ctx context.Context, run archiveRun, ok bool) string {
	if run.BaselineID == "" {
		return ""
	}
	bg := context.WithoutCancel(ctx)
	if !ok {
		if err := h.store.DiscardArchiveBaseline(bg, run.BaselineID); err != nil {
			log.Printf("[archive] 丢弃基线失败 id=%s: %v", run.BaselineID, err)
		}
		return archiveBaselineDiscarded
	}
	if err := h.store.CommitArchiveBaseline(bg, run.BaselineID, h.archives.now()); err != nil {
		log.Printf("[archive] 基线转正失败 id=%s: %v", run.BaselineID, err)
		return archiveBaselineFailed
	}
	return archiveBaselineReady
}

// loadSince 在下载时取出增量的起点：再核对一遍归属与保留期（登记之后到下载之前它可能被收回或挤掉），解出摘要。
// 失败时返回带码的 *archiveError，此时没有任何数据离开过 Hub。「找不到」在这里翻译成 410：
// 登记时它还在，现在没了，对下载来说是「资源已不存在」。
func (h *APIHandler) loadSince(ctx context.Context, run archiveRun) (*archive.Since, error) {
	bl, err := h.store.GetArchiveBaseline(ctx, run.Since, run.ProjectID, run.CredentialID, h.archives.now())
	if err != nil {
		var ae *archiveError
		if errors.As(baselineError(err, run.Since), &ae) && ae.HTTP == http.StatusNotFound {
			return nil, newArchiveError(http.StatusGone, ae.Code, ae.Msg)
		}
		return nil, baselineError(err, run.Since)
	}
	dec, err := archive.DecodeBaseline(bl.Digests)
	if err != nil {
		log.Printf("[archive] 基线摘要读不出来 id=%s: %v", bl.ID, err)
		return nil, newArchiveError(http.StatusInternalServerError, "baseline_unreadable",
			"这条基线的摘要读不出来（可能来自不兼容的版本）。请先做一次全量导出（不带 since）。")
	}
	return &archive.Since{BaselineID: bl.ID, ManifestSHA256: bl.ManifestSHA256, Baseline: dec}, nil
}

// abortArchive 把带码的归档错误写成 JSON 响应（下载在写出任何字节之前失败时用）。
func abortArchive(c *gin.Context, err error) {
	var ae *archiveError
	status, code, msg := http.StatusInternalServerError, "internal", "下载失败，请稍后重试"
	if errors.As(err, &ae) {
		status, code, msg = ae.HTTP, ae.Code, ae.Msg
	}
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(status, gin.H{"error": msg, "code": code})
}
