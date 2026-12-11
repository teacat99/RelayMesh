package sdkbridge

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/sdkshimver"
)

// ShimVersion 是垫片自己的版本（真身在叶子包 sdkshimver 里：Hub 要读它来提示「垫片有更新」，不该为此引入这个大包）；
// VerifiedBridgeVersion 是在真实账号上跑过的桥版本（桥自己报的 bridgeVersion）。
// P2（2026-12-05）：桥 1.0.0，随 @cursor/sdk 1.5.4（全套探针）与 1.5.5（最终核对一次）发布的包。
const (
	ShimVersion           = sdkshimver.Version
	VerifiedBridgeVersion = "1.0.0（随 @cursor/sdk 1.5.4 与 1.5.5 发布的桥）"
)

// ListModelsText 启动桥、列出账号可用的模型与参数，并标出像 Max 开关的参数（--max 与 --model-param 靠这个对照）。
// 返回退出码。输出是给人看的文本，不是 stream-json。
func ListModelsText(ctx context.Context, cfg RunConfig, w io.Writer) int {
	r := &runner{cfg: cfg, redact: NewRedactor(), out: w, errw: cfg.Stderr,
		stopCh: make(chan struct{}), streamDone: make(chan struct{}), runIDCh: make(chan struct{})}
	if r.errw == nil {
		r.errw = io.Discard
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return r.failEarly(ErrNoKey)
	}
	r.redact.Add(cfg.APIKey)
	if strings.TrimSpace(cfg.StateDir) == "" || cfg.Workspace == "" {
		return r.failEarly(modelErrorf("内部错误：models 需要状态目录与工作目录"))
	}
	var restCh <-chan restResult
	if cfg.MaxCheck == MaxCheckStrict {
		restCh = r.startRESTCatalog(ctx)
	}
	b, cleanup, err := r.launchBridge(ctx, false)
	if err != nil {
		return r.failEarly(err)
	}
	defer cleanup()
	catalog, err := r.listModels(ctx, b)
	if err != nil {
		return r.failEarly(err)
	}
	if restCh != nil {
		// 列表命令不因为公开目录失败而失败：照样列出桥给的目录，只是 Max 状态没法标。
		if rr := <-restCh; rr.err != nil {
			r.diag("没有取到公开目录，Max 状态没有标出：%s", Classify(rr.err).Message)
		} else {
			catalog = MergeMaxFlags(catalog, rr.catalog)
		}
	}
	fmt.Fprint(w, FormatCatalog(catalog))
	return ExitOK
}

// maxSummary 是一个模型的 Max 情况（只在目录带可靠变体信息时有意义）。
func maxSummary(m CatalogModel) string {
	if !m.hasVariantMax() {
		return "未核对（公开目录里没有这个模型的完整变体信息）"
	}
	maxVs, plainVs := splitByMax(m)
	switch {
	case len(maxVs) == 0:
		return "没有 Max 变体（--max off 下可用）"
	case len(plainVs) == 0:
		return "全是 Max 变体（--max off 下不能用；确认账号能用 Max 再加 --max on）"
	}
	return fmt.Sprintf("非 Max 档位 %s；Max 档位 %s（--max off 只选非 Max 档位）", tierSummary(plainVs), tierSummary(maxVs))
}

// FormatCatalog 把模型目录排成文本：每个模型一段，参数缩进列在下面，Max 参数标 [Max]；
// 目录里带公开目录补上的变体信息时，每个模型再多一行 Max 情况。
func FormatCatalog(catalog []CatalogModel) string {
	sorted := append([]CatalogModel(nil), catalog...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	checked := false
	for _, m := range sorted {
		if m.hasVariantMax() {
			checked = true
			break
		}
	}
	var sb strings.Builder
	if checked {
		fmt.Fprintf(&sb, "账号可用的模型（共 %d 个；Max 状态取自公开目录：Max 是变体的属性，不是参数）\n", len(sorted))
	} else {
		fmt.Fprintf(&sb, "账号可用的模型（共 %d 个；像 Max 开关的参数标 [Max]）\n", len(sorted))
	}
	for _, m := range sorted {
		sb.WriteString("\n")
		if m.DisplayName != "" && m.DisplayName != m.ID {
			fmt.Fprintf(&sb, "%s  （%s）\n", m.ID, m.DisplayName)
		} else {
			fmt.Fprintf(&sb, "%s\n", m.ID)
		}
		if checked {
			fmt.Fprintf(&sb, "    Max：%s\n", maxSummary(m))
		}
		for _, p := range m.Params {
			tag := ""
			if isMaxParam(p) {
				tag = " [Max]"
			}
			name := ""
			if p.DisplayName != "" && p.DisplayName != p.ID {
				name = "（" + p.DisplayName + "）"
			}
			fmt.Fprintf(&sb, "    参数 %s%s%s：%s\n", p.ID, name, tag, describeValues(p.Values))
		}
	}
	return sb.String()
}
