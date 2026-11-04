// agentrev 打印当前源码树的「Agent 侧代码指纹」，并维护「升级级别」登记表（见 internal/agentrev）。
//
// 构建脚本、Dockerfile 与发布流水线用它给 Agent 注入 -X main.rev，并写入分发目录的 REV 文件：
//
//	REV=$(go run ./cmd/agentrev)
//	go build -ldflags "-X main.version=… -X main.rev=${REV}" ./cmd/relaymesh-agent
//
// 不带子命令时只输出指纹本身（一行），出错时以非零状态退出——这是构建脚本依赖的用法，不要改。
//
// 登记表（internal/agentrev/history.json，#301）记录每个指纹的改动要让哪些系统升级，Hub 据此判断主机卡片上亮不亮「可升级」：
//
//	agentrev record --bump all|none|windows,linux,darwin --note "一句话说明"   登记当前指纹（追加一行）
//	agentrev check                                                            当前指纹已登记返回 0，没登记返回 1
//	agentrev list                                                             列出登记表与各系统的级别
//
// 所有命令默认以当前目录为模块根；-C 指定其他目录。
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/agentrev"
)

// 测试里替换：算指纹要读整个 Agent 依赖目录，登记命令的用例不需要真的算。
var (
	computeRev = agentrev.Compute
	now        = time.Now
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "record":
			return runRecord(args[1:], stdout, stderr)
		case "check":
			return runCheck(args[1:], stdout, stderr)
		case "list":
			return runList(args[1:], stdout, stderr)
		default:
			fmt.Fprintf(stderr, "未知子命令 %q（可用：record、check、list；不带子命令时打印指纹）\n", args[0])
			return 2
		}
	}
	return runPrint(args, stdout, stderr)
}

func newFlags(name string, stderr io.Writer) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("C", ".", "模块根目录（包含 go.mod）")
	return fs, root
}

func historyPath(root string) string {
	return filepath.Join(root, filepath.FromSlash(agentrev.HistoryFile))
}

func runPrint(args []string, stdout, stderr io.Writer) int {
	fs, root := newFlags("agentrev", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "多余的参数 %q\n", fs.Arg(0))
		return 2
	}
	rev, err := computeRev(*root)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, rev)
	return 0
}

func runRecord(args []string, stdout, stderr io.Writer) int {
	fs, root := newFlags("agentrev record", stderr)
	bump := fs.String("bump", "", "这次改动要让哪些系统升级：all、none，或 windows、linux、darwin 的组合（逗号分隔）——必须明确选一次")
	note := fs.String("note", "", "一句话说明：要升级的写「升级后得到什么」，无需升级的写「为什么无需升级」")
	rev := fs.String("rev", "", "要登记的指纹（默认是当前源码树的指纹；补登记历史版本时用）")
	at := fs.String("at", "", "这次改动的日期 YYYY-MM-DD（默认今天）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "多余的参数 %q\n", fs.Arg(0))
		return 2
	}
	b, err := agentrev.ParseBump(*bump)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if strings.TrimSpace(*note) == "" {
		fmt.Fprintln(stderr, "必须用 --note 写一句话说明（要升级的写「升级后得到什么」，无需升级的写「为什么无需升级」）")
		return 2
	}
	r := *rev
	if r == "" {
		if r, err = computeRev(*root); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	date := *at
	if date == "" {
		date = now().Format("2006-01-02")
	}
	path := historyPath(*root)
	h, err := agentrev.LoadHistoryFile(path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := h.Append(agentrev.Entry{Rev: r, Bump: b, Note: *note, At: date}); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := h.WriteFile(path); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "已登记第 %d 行：%s  bump=%s  %s\n", h.Len(), r, strings.Join(b, ","), strings.TrimSpace(*note))
	return 0
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs, root := newFlags("agentrev check", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "多余的参数 %q\n", fs.Arg(0))
		return 2
	}
	rev, err := computeRev(*root)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	h, err := agentrev.LoadHistoryFile(historyPath(*root))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if i, ok := h.Index(rev); ok {
		e := h.Entries()[i]
		fmt.Fprintf(stdout, "Agent 侧代码指纹 %s 已登记（第 %d 行，bump=%s）：%s\n", rev, i+1, strings.Join(e.Bump, ","), e.Note)
		return 0
	}
	fmt.Fprintf(stderr, "Agent 侧代码指纹 %s 还没有登记到「升级级别」表（%s）。\n"+
		"Agent 一侧的代码变了，必须明确选一次这次改动要不要让主机升级，再继续：\n"+
		"  go run ./cmd/agentrev record --bump all --note \"一句话：升级后得到什么\"\n"+
		"  go run ./cmd/agentrev record --bump windows,linux --note \"…\"      （只有某些系统要升：windows / linux / darwin 的组合）\n"+
		"  go run ./cmd/agentrev record --bump none --note \"一句话：为什么无需升级\"\n", rev, agentrev.HistoryFile)
	return 1
}

func runList(args []string, stdout, stderr io.Writer) int {
	fs, root := newFlags("agentrev list", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "多余的参数 %q\n", fs.Arg(0))
		return 2
	}
	h, err := agentrev.LoadHistoryFile(historyPath(*root))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	cur, _ := computeRev(*root) // 算不出来（目录不全）就不标「当前」，不影响列表
	fmt.Fprintf(stdout, "%3s  %-12s  %-10s  %7s %5s %6s  %-16s  %s\n", "#", "指纹", "日期", "windows", "linux", "darwin", "bump", "说明")
	for i, e := range h.Entries() {
		lw, _ := h.Level(agentrev.SystemWindows, e.Rev)
		ll, _ := h.Level(agentrev.SystemLinux, e.Rev)
		ld, _ := h.Level(agentrev.SystemDarwin, e.Rev)
		mark := ""
		if e.Rev == cur {
			mark = "  ← 当前源码"
		}
		fmt.Fprintf(stdout, "%3d  %-12s  %-10s  %7d %5d %6d  %-16s  %s%s\n",
			i+1, e.Rev, e.At, lw, ll, ld, strings.Join(e.Bump, ","), clip(e.Note, 60), mark)
	}
	return 0
}

// clip 把说明截到 n 个字以内（列表只是给人扫一眼；全文在 history.json 里）。
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
