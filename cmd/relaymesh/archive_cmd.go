package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
)

// relaymesh archive：离线核对与合并项目归档包（#272 阶段 2）。
//
// 它只读你给出的包（zip 文件，或者解开 / 合并出来的目录），不连接 Hub、不读数据库——所以可以放在备份机上、
// 在没有 Hub 的地方跑。包由 MCP 工具 project_archive 的 export 取得；用 since 做的增量包要和它基于的完整包、
// 以及中间的每个增量包按顺序一起保存，这个命令负责检查「这一串包是不是完整、能不能接上」，并把它们还原成一个目录。
//
// 读包与合并的代码在 internal/archive（以后的 import-archive 也走同一份读包代码）。

const archiveUsage = `用法：
  relaymesh archive verify [--json] <包> [<包>…]
  relaymesh archive merge  [--json] -o <输出目录> <完整包> [<增量包>…]

说明：
  离线命令：只读你给出的包（zip 文件，或解开 / 合并出来的目录），不连接 Hub、不读数据库。
  包由 project_archive 的 export 取得；带 since 取得的是增量包，要和它基于的完整包、以及中间的每个增量包
  按顺序一起保存。

  verify  核对每个包自身是否完整（文件清单、SHA-256、记录条数；增量包还有删除清单与变化条数）。
          给出多个包时，还要核对它们能不能接成一条链：第一个是完整包，其后每个增量包基于它前面那一个，
          项目与范围不变，导出时刻不倒退。每个包会打印 manifest.json 的 SHA-256，
          可以与 project_archive status 返回的 manifest_sha256 对照。
  merge   先做同样的核对，再把完整包 + 增量包按顺序合并到 -o 指定的目录。
          数据文件与「同一时刻新做一次完整导出」逐字节相同；manifest.json 多一项 merged_from，记着它是由哪些包合成的。
          输出目录必须不存在或为空；合并失败会把这次写进去的东西清掉。

选项：
  -o <目录>   merge 的输出目录
  --json      以 JSON 输出结果（给脚本用）；退出码不变

退出码：
  0  通过 / 合并成功
  1  有问题：包不完整或被改过、链接不上、合并失败
  2  用法错误
`

// runArchive 是命令入口，返回进程退出码。
func runArchive(args []string) int {
	return runArchiveTo(args, os.Stdout, os.Stderr)
}

func runArchiveTo(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errw, archiveUsage)
		return 2
	}
	switch args[0] {
	case "verify":
		return runArchiveVerify(args[1:], out, errw)
	case "merge":
		return runArchiveMerge(args[1:], out, errw)
	case "help", "-h", "--help":
		fmt.Fprint(out, archiveUsage)
		return 0
	default:
		fmt.Fprintf(errw, "错误：不认识的子命令 %q\n\n%s", args[0], archiveUsage)
		return 2
	}
}

// parseArchiveArgs 解析参数：选项可以出现在任何位置（包路径之前或之后），"--" 之后全是包路径。
// 返回的 code >= 0 表示应当直接以该退出码结束（含 -h）。
func parseArchiveArgs(name string, args []string, errw io.Writer, withOut bool) (paths []string, outDir string, asJSON bool, code int) {
	fs := flag.NewFlagSet("archive "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&asJSON, "json", false, "")
	if withOut {
		fs.StringVar(&outDir, "o", "", "")
	}

	var tail []string
	for i, a := range args {
		if a == "--" {
			args, tail = args[:i], args[i+1:]
			break
		}
	}
	rest := args
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Fprint(errw, archiveUsage)
				return nil, "", false, 0
			}
			fmt.Fprintf(errw, "错误：%v\n\n%s", err, archiveUsage)
			return nil, "", false, 2
		}
		rest = fs.Args()
		if len(rest) > 0 {
			paths = append(paths, rest[0])
			rest = rest[1:]
		}
	}
	paths = append(paths, tail...)
	return paths, outDir, asJSON, -1
}

// ---------------------------------------------------------------- 报告

type archiveChainReport struct {
	OK       bool              `json:"ok"`
	Problems []archive.Problem `json:"problems,omitempty"`
}

type archivePkgReport struct {
	Path           string            `json:"path"`
	OK             bool              `json:"ok"`
	Kind           string            `json:"kind,omitempty"` // full | incremental
	Project        string            `json:"project,omitempty"`
	ExportedAt     string            `json:"exported_at,omitempty"`
	ManifestSHA256 string            `json:"manifest_sha256,omitempty"`
	BaselineID     string            `json:"baseline_id,omitempty"`
	BasedOn        *archive.BasedOn  `json:"based_on,omitempty"`
	Counts         *archive.Counts   `json:"counts,omitempty"`
	Delta          archive.DeltaSet  `json:"delta,omitempty"`
	MergedFrom     int               `json:"merged_from,omitempty"`
	Problems       []archive.Problem `json:"problems,omitempty"`
}

type archiveVerifyReport struct {
	OK       bool                `json:"ok"`
	Packages []archivePkgReport  `json:"packages"`
	Chain    *archiveChainReport `json:"chain,omitempty"`
	Notes    []string            `json:"notes,omitempty"`
}

type openedPkg struct {
	path string
	pkg  *archive.Package
	rep  archivePkgReport
}

// openPackages 打开并逐个核对每个包。打不开的包也会出现在结果里（带问题），不会让后面的包被跳过。
func openPackages(paths []string) []*openedPkg {
	out := make([]*openedPkg, 0, len(paths))
	for _, p := range paths {
		op := &openedPkg{path: p, rep: archivePkgReport{Path: p}}
		pkg, probs, err := archive.OpenPackage(p)
		switch {
		case err != nil:
			op.rep.Problems = []archive.Problem{{Reason: "打不开：" + cleanErr(err)}}
		default:
			op.pkg = pkg
			op.rep.Problems = probs
			if pkg != nil && pkg.Manifest != nil {
				fillPkgReport(&op.rep, pkg)
			}
		}
		op.rep.OK = len(op.rep.Problems) == 0
		out = append(out, op)
	}
	return out
}

func closePackages(pkgs []*openedPkg) {
	for _, p := range pkgs {
		if p.pkg != nil {
			_ = p.pkg.Close()
		}
	}
}

func cleanErr(err error) string {
	msg := err.Error()
	// os 的错误带着路径前缀（open /x: no such file…），路径已经在报告里了。
	var pe *os.PathError
	if errors.As(err, &pe) {
		msg = pe.Err.Error()
	}
	return msg
}

func fillPkgReport(r *archivePkgReport, pkg *archive.Package) {
	m := pkg.Manifest
	r.Kind = "full"
	if m.Mode == archive.ModeIncremental {
		r.Kind = "incremental"
	}
	r.Project = m.Project.Slug
	r.ExportedAt = m.ExportedAt
	r.ManifestSHA256 = pkg.ManifestSHA256
	if m.Baseline != nil {
		r.BaselineID = m.Baseline.ID
	}
	r.BasedOn = m.BasedOn
	c := m.Counts
	r.Counts = &c
	if m.Delta != nil {
		r.Delta = *m.Delta
	}
	r.MergedFrom = len(m.MergedFrom)
}

// ---------------------------------------------------------------- verify

func runArchiveVerify(args []string, out, errw io.Writer) int {
	paths, _, asJSON, code := parseArchiveArgs("verify", args, errw, false)
	if code >= 0 {
		return code
	}
	if len(paths) == 0 {
		fmt.Fprintf(errw, "错误：请给出至少一个包\n\n%s", archiveUsage)
		return 2
	}

	pkgs := openPackages(paths)
	defer closePackages(pkgs)
	rep := archiveVerifyReport{OK: true}
	for _, p := range pkgs {
		rep.Packages = append(rep.Packages, p.rep)
		if !p.rep.OK {
			rep.OK = false
		}
	}

	if len(pkgs) > 1 {
		chain := archiveChainReport{OK: true}
		var items []archive.ChainItem
		usable := true
		for _, p := range pkgs {
			if p.pkg == nil || p.pkg.Manifest == nil {
				usable = false
				break
			}
			items = append(items, archive.ChainItem{Name: p.path, Manifest: p.pkg.Manifest, ManifestSHA256: p.pkg.ManifestSHA256})
		}
		switch {
		case !usable:
			chain.OK = false
			chain.Problems = []archive.Problem{{Reason: "有包读不出清单，没法核对能不能接成一条链"}}
		default:
			chain.Problems = archive.VerifyChain(items)
			chain.OK = len(chain.Problems) == 0
		}
		if !chain.OK {
			rep.OK = false
		}
		rep.Chain = &chain
	} else if len(pkgs) == 1 && pkgs[0].rep.Kind == "incremental" {
		rep.Notes = append(rep.Notes, "这是增量包：单独核对只能确认它自身完整。要确认能还原，请连同它基于的完整包、以及中间的每个增量包按顺序一起给出。")
	}

	if asJSON {
		writeJSON(out, rep)
	} else {
		printVerifyReport(out, rep)
	}
	if rep.OK {
		return 0
	}
	return 1
}

func printVerifyReport(w io.Writer, rep archiveVerifyReport) {
	for _, p := range rep.Packages {
		mark := "✓"
		if !p.OK {
			mark = "✗"
		}
		fmt.Fprintf(w, "%s %s\n", mark, p.Path)
		if p.Kind != "" {
			fmt.Fprintf(w, "    %s · 项目 %s · 导出于 %s\n", kindLabel(p), p.Project, p.ExportedAt)
		}
		if p.ManifestSHA256 != "" {
			fmt.Fprintf(w, "    manifest.json SHA-256：%s\n", p.ManifestSHA256)
		}
		if p.BaselineID != "" {
			fmt.Fprintf(w, "    登记的基线：%s\n", p.BaselineID)
		}
		if p.BasedOn != nil {
			fmt.Fprintf(w, "    基于基线：%s（那个包的 manifest.json SHA-256 %s）\n", p.BasedOn.BaselineID, p.BasedOn.ManifestSHA256)
		}
		if len(p.Delta) > 0 {
			fmt.Fprintf(w, "    相对基线的变化：%s\n", describeDelta(p.Delta))
		} else if p.Counts != nil && p.Kind != "incremental" {
			fmt.Fprintf(w, "    记录：%s\n", describeCounts(*p.Counts))
		}
		for _, pr := range p.Problems {
			fmt.Fprintf(w, "    问题：%s\n", pr)
		}
	}
	if rep.Chain != nil {
		if rep.Chain.OK {
			fmt.Fprintf(w, "链：✓ %d 个包可以接成一条链（完整包 → %d 个增量包）\n", len(rep.Packages), len(rep.Packages)-1)
		} else {
			fmt.Fprintln(w, "链：✗ 这些包接不成一条链")
			for _, pr := range rep.Chain.Problems {
				fmt.Fprintf(w, "    问题：%s\n", pr)
			}
		}
	}
	for _, n := range rep.Notes {
		fmt.Fprintf(w, "提示：%s\n", n)
	}
	if rep.OK {
		fmt.Fprintln(w, "结论：通过")
	} else {
		fmt.Fprintln(w, "结论：有问题（见上面标 ✗ 的包与「问题」行）")
	}
}

func kindLabel(p archivePkgReport) string {
	switch {
	case p.MergedFrom > 0:
		return fmt.Sprintf("合并结果（由 %d 个包合成）", p.MergedFrom)
	case p.Kind == "incremental":
		return "增量包"
	default:
		return "完整包"
	}
}

// ---------------------------------------------------------------- merge

type archiveMergeReport struct {
	OK             bool               `json:"ok"`
	Output         string             `json:"output,omitempty"`
	Packages       int                `json:"packages,omitempty"`
	Files          int                `json:"files,omitempty"`
	Bytes          int64              `json:"bytes,omitempty"`
	Project        string             `json:"project,omitempty"`
	ExportedAt     string             `json:"exported_at,omitempty"`
	ManifestSHA256 string             `json:"manifest_sha256,omitempty"`
	Counts         *archive.Counts    `json:"counts,omitempty"`
	Error          string             `json:"error,omitempty"`
	Verify         []archivePkgReport `json:"verify,omitempty"` // 失败时各个包的核对结果
}

func runArchiveMerge(args []string, out, errw io.Writer) int {
	paths, outDir, asJSON, code := parseArchiveArgs("merge", args, errw, true)
	if code >= 0 {
		return code
	}
	if strings.TrimSpace(outDir) == "" {
		fmt.Fprintf(errw, "错误：必须用 -o 指定输出目录\n\n%s", archiveUsage)
		return 2
	}
	if len(paths) == 0 {
		fmt.Fprintf(errw, "错误：请给出完整包（以及按顺序排好的增量包）\n\n%s", archiveUsage)
		return 2
	}

	fail := func(rep archiveMergeReport) int {
		rep.OK = false
		if asJSON {
			writeJSON(out, rep)
		} else {
			fmt.Fprintf(errw, "合并失败：%s\n", rep.Error)
		}
		return 1
	}

	pkgs := openPackages(paths)
	defer closePackages(pkgs)
	var bad []archivePkgReport
	var reports []archivePkgReport
	for _, p := range pkgs {
		reports = append(reports, p.rep)
		if !p.rep.OK {
			bad = append(bad, p.rep)
		}
	}
	if len(bad) > 0 {
		rep := archiveMergeReport{Error: "有包没有通过核对，没有开始合并", Verify: reports}
		if !asJSON {
			for _, b := range bad {
				fmt.Fprintf(errw, "✗ %s\n", b.Path)
				for _, pr := range b.Problems {
					fmt.Fprintf(errw, "    问题：%s\n", pr)
				}
			}
		}
		return fail(rep)
	}

	var opened []*archive.Package
	for _, p := range pkgs {
		opened = append(opened, p.pkg)
	}
	res, err := archive.Merge(opened, outDir)
	if err != nil {
		return fail(archiveMergeReport{Error: strings.TrimPrefix(err.Error(), archive.ErrMerge.Error()+"："), Verify: reports})
	}

	rep := archiveMergeReport{OK: true, Output: outDir, Packages: res.Packages, Files: res.Files, Bytes: res.Bytes}
	if res.Manifest != nil {
		rep.Project, rep.ExportedAt = res.Manifest.Project.Slug, res.Manifest.ExportedAt
		c := res.Manifest.Counts
		rep.Counts = &c
	}
	if raw, rerr := os.ReadFile(filepath.Join(outDir, archive.ManifestName)); rerr == nil {
		sum := sha256.Sum256(raw)
		rep.ManifestSHA256 = hex.EncodeToString(sum[:])
	}
	if asJSON {
		writeJSON(out, rep)
		return 0
	}
	fmt.Fprintf(out, "合并完成：%d 个包 → %s\n", rep.Packages, rep.Output)
	fmt.Fprintf(out, "  项目 %s，状态到 %s\n", rep.Project, rep.ExportedAt)
	if rep.Counts != nil {
		fmt.Fprintf(out, "  记录：%s\n", describeCounts(*rep.Counts))
	}
	fmt.Fprintf(out, "  文件 %d 个，共 %d 字节\n", rep.Files, rep.Bytes)
	fmt.Fprintf(out, "  manifest.json SHA-256：%s\n", rep.ManifestSHA256)
	fmt.Fprintln(out, "说明：数据文件与「同一时刻新做一次完整导出」逐字节相同；manifest.json 多了 merged_from，记着来源，所以它的哈希与最后一个包的不同。")
	return 0
}

// ---------------------------------------------------------------- 输出辅助

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// 类别的中文名，顺序固定（先群后任务……与包里的写入顺序一致）。
var archiveCategoryLabels = []struct{ key, label string }{
	{"workflows", "工作流"}, {"groups", "群"}, {"group_messages", "群消息"}, {"tasks", "任务"}, {"task_modules", "任务模块"},
	{"confirms", "确认项"}, {"inbox", "用户追加"}, {"sessions", "会话轮次"}, {"docs", "文档"},
}

func describeCounts(c archive.Counts) string {
	vals := map[string]int{
		"workflows": c.Workflows, "groups": c.Groups, "group_messages": c.GroupMessages, "tasks": c.Tasks, "task_modules": c.TaskModules,
		"confirms": c.Confirms, "inbox": c.Inbox, "sessions": c.Sessions, "docs": c.Docs,
	}
	var parts []string
	for _, cat := range archiveCategoryLabels {
		parts = append(parts, fmt.Sprintf("%s %d", cat.label, vals[cat.key]))
	}
	return strings.Join(parts, "、")
}

func describeDelta(d archive.DeltaSet) string {
	var parts []string
	seen := map[string]bool{}
	add := func(key, label string) {
		c, ok := d[key]
		if !ok || (c.Added == 0 && c.Changed == 0 && c.Deleted == 0) {
			return
		}
		var bits []string
		if c.Added > 0 {
			bits = append(bits, fmt.Sprintf("新增 %d", c.Added))
		}
		if c.Changed > 0 {
			bits = append(bits, fmt.Sprintf("改动 %d", c.Changed))
		}
		if c.Deleted > 0 {
			bits = append(bits, fmt.Sprintf("删除 %d", c.Deleted))
		}
		parts = append(parts, label+" "+strings.Join(bits, " / "))
	}
	for _, cat := range archiveCategoryLabels {
		seen[cat.key] = true
		add(cat.key, cat.label)
	}
	var extra []string
	for k := range d {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		add(k, k)
	}
	if len(parts) == 0 {
		return "没有变化"
	}
	return strings.Join(parts, "；")
}
