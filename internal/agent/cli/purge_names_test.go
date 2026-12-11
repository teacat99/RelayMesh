//go:build !windows

package cli

// 盯名单：往数据目录里新增文件或子目录，必须同时让卸载知道怎么清它（#343 F6，用户 Q279：--purge 删到干净、按已知名字删）。
//
// 做法：用 go/parser 扫 Agent 的非测试源码，找出所有「在数据目录下拼路径」的写法——
//   - filepath.Join(<名字最后一段是 dataDir 的表达式>, 字面量或常量...)；
//   - 只有一行 return filepath.Join(dataDir 或 dir, ...) 的路径函数（如 IdentityPath、UpgradeDir）；
//
// 取路径的第一段当作「数据目录里的名字」，要求它出现在 dataDirFixture 里（也就是被 purge_test.go 里真跑卸载并逐个检查过会被
// 删掉）、或在下面的 windowsDataDirNames / purgeNameAllowlist 里写明由谁负责。新增名字没登记就红，红了该做的事：
// 在 agent.PurgeFiles / guiwake.PurgeFiles / knownDataDirs（或升级机制产物的名单）里加上，同时放进 dataDirFixture。
//
// 盯得住的是字面量与常量（含 pkg.Const 与常量相加）；拼出来的名字（name+".log"）解析不了，会直接报出位置，
// 写成 Join(dataDir, 常量) 的形式即可。路径拼在 dataDir 以外的变量名上、或用字符串相加拼出来的，扫不到，评审时要留意。

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// windowsDataDirNames 是数据目录里只有 Windows 才有的名字：由 Windows 的卸载流程（wintask.go）在 --purge 时清理，
// TestUninstallWindowsPurgeRemovesEveryKnownThingAndNothingElse 把它们逐个写进数据目录再检查。
var windowsDataDirNames = []string{"known_servers", "agent.log", "agent.log.1", "agent-holder.log", "agent-holder.log.1"}

// purgeNameAllowlist 是数据目录里「卸载流程另有专门处理、不进 --purge 名单」的名字；每一项写清楚由谁处理、哪个测试盯着。
var purgeNameAllowlist = map[string]string{
	"linger-by-installer": "linger 标记由卸载流程在最后取走（takeLingerMarker），不论 --purge；" +
		"TestUninstallDisablesLingerLast / TestUninstallLeavesForeignLingerAlone 盯着",
	// Android 版（#355）：internal/agent/mobile 把会话的 HOME / TMPDIR 缺省放在数据目录下。Android 没有「卸载服务」这条流程，
	// 清除应用数据或卸载 APK 时由系统把整个应用目录一并删掉；缺省位置必须留在数据目录里（这样 App 清的是同一棵树），
	// 由 internal/agent/mobile 的 TestConfigNormalize 盯着。
	"home": "Android App 会话的 HOME：缺省在数据目录下，由系统随应用数据整体删除（internal/agent/mobile TestConfigNormalize 盯着缺省位置）",
	"tmp":  "Android App 会话的 TMPDIR：缺省在数据目录下，由系统随应用数据整体删除（internal/agent/mobile TestConfigNormalize 盯着缺省位置）",
}

// dataDirUse 是源码里的一处「在数据目录下拼路径」。
type dataDirUse struct {
	pos      string // 文件:行
	name     string // 路径的第一段
	resolved bool   // 参数都解析出来了
}

// scanSrc 是一个已解析的源文件。
type scanSrc struct {
	pkgDir, pkgName string
	file            *ast.File
}

func lastIdentName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	}
	return ""
}

func isFilepathJoin(c *ast.CallExpr) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Join" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "filepath"
}

func parseSources(t *testing.T, fset *token.FileSet, roots ...string) []scanSrc {
	t.Helper()
	var srcs []scanSrc
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return err
			}
			srcs = append(srcs, scanSrc{pkgDir: filepath.Dir(p), pkgName: f.Name.Name, file: f})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return srcs
}

// scanDataDirUses 扫出全部「在数据目录下拼路径」的写法。
func scanDataDirUses(t *testing.T, roots ...string) []dataDirUse {
	t.Helper()
	fset := token.NewFileSet()
	srcs := parseSources(t, fset, roots...)

	// 包级字符串常量：键是 包目录#常量名（不同包里可以有同名常量，比如两个 stateFileName）。
	consts := map[string]ast.Expr{}
	pkgByName := map[string]string{} // 包名 → 包目录，用来解析 agent.UpdaterLogName 这样的跨包常量
	for _, s := range srcs {
		pkgByName[s.pkgName] = s.pkgDir
		for _, d := range s.file.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, sp := range gd.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok || len(vs.Names) != len(vs.Values) {
					continue
				}
				for i, n := range vs.Names {
					consts[s.pkgDir+"#"+n.Name] = vs.Values[i]
				}
			}
		}
	}

	var eval func(pkgDir string, e ast.Expr, depth int) (string, bool)
	eval = func(pkgDir string, e ast.Expr, depth int) (string, bool) {
		if depth > 8 {
			return "", false
		}
		switch v := e.(type) {
		case *ast.BasicLit:
			if v.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(v.Value)
			return s, err == nil
		case *ast.Ident:
			if x, ok := consts[pkgDir+"#"+v.Name]; ok {
				return eval(pkgDir, x, depth+1)
			}
		case *ast.SelectorExpr:
			if id, ok := v.X.(*ast.Ident); ok {
				if dir, ok := pkgByName[id.Name]; ok {
					if x, ok := consts[dir+"#"+v.Sel.Name]; ok {
						return eval(dir, x, depth+1)
					}
				}
			}
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				l, lok := eval(pkgDir, v.X, depth+1)
				r, rok := eval(pkgDir, v.Y, depth+1)
				return l + r, lok && rok
			}
		case *ast.ParenExpr:
			return eval(pkgDir, v.X, depth+1)
		}
		return "", false
	}

	var uses []dataDirUse
	record := func(s scanSrc, c *ast.CallExpr) {
		parts := make([]string, 0, len(c.Args)-1)
		resolved := true
		for _, a := range c.Args[1:] {
			v, ok := eval(s.pkgDir, a, 0)
			if !ok {
				resolved = false
				break
			}
			parts = append(parts, v)
		}
		u := dataDirUse{pos: fset.Position(c.Pos()).String(), resolved: resolved}
		if resolved {
			joined := filepath.ToSlash(filepath.Join(parts...))
			u.name = strings.SplitN(strings.TrimPrefix(joined, "/"), "/", 2)[0]
		}
		uses = append(uses, u)
	}
	for _, s := range srcs {
		// 一行 return filepath.Join(dir, ...) 的路径函数：参数叫 dir 的也算（如 IdentityPath），叫 dataDir 的下面的通用规则已经认。
		helperCalls := map[*ast.CallExpr]bool{}
		for _, d := range s.file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Body == nil || len(fd.Body.List) != 1 {
				continue
			}
			ps := fd.Type.Params.List
			if len(ps) != 1 || len(ps[0].Names) != 1 || ps[0].Names[0].Name != "dir" {
				continue
			}
			rs, ok := fd.Body.List[0].(*ast.ReturnStmt)
			if !ok || len(rs.Results) != 1 {
				continue
			}
			if c, ok := rs.Results[0].(*ast.CallExpr); ok && isFilepathJoin(c) && len(c.Args) >= 2 {
				if id, ok := c.Args[0].(*ast.Ident); ok && id.Name == "dir" {
					helperCalls[c] = true
				}
			}
		}
		ast.Inspect(s.file, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || !isFilepathJoin(c) || len(c.Args) < 2 {
				return true
			}
			if strings.EqualFold(lastIdentName(c.Args[0]), "dataDir") || helperCalls[c] {
				record(s, c)
			}
			return true
		})
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].pos < uses[j].pos })
	return uses
}

func TestPurgeListsCoverEveryDataDirName(t *testing.T) {
	// 已知的名字：fixture 里每一项的第一段（这些东西都被 purge_test.go 里真跑的卸载逐个检查过），加 Windows 专有与另有处理的。
	f := newDataDirFixture(t, t.TempDir())
	known := map[string]string{}
	for _, group := range [][]string{f.artifacts, f.purge} {
		for _, p := range group {
			rel, err := filepath.Rel(f.dir, p)
			if err != nil {
				t.Fatal(err)
			}
			known[strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]] = "dataDirFixture"
		}
	}
	for _, n := range windowsDataDirNames {
		known[n] = "windowsDataDirNames"
	}
	for n := range purgeNameAllowlist {
		known[n] = "purgeNameAllowlist"
	}

	uses := scanDataDirUses(t, "..", filepath.Join("..", "..", "..", "cmd", "relaymesh-agent"))
	seen := map[string]bool{}
	for _, u := range uses {
		if !u.resolved {
			t.Errorf("%s: 在数据目录下拼出了一个解析不了的路径；写成 filepath.Join(dataDir, 常量或字面量) 的形式，让名单测试认得出这个名字", u.pos)
			continue
		}
		seen[u.name] = true
		if _, ok := known[u.name]; !ok {
			t.Errorf("%s: 数据目录里的新名字 %q 没有登记：卸载不知道怎么清它。"+
				"加进 agent.PurgeFiles / guiwake.PurgeFiles / knownDataDirs（或升级机制产物的名单），同时放进 dataDirFixture；"+
				"如果另有处理就写进 purgeNameAllowlist 并说明", u.pos, u.name)
		}
	}

	// 扫描器自己得认得出这些名字，否则等于什么都没盯：覆盖字面量、常量、路径函数、跨包常量与分包同名常量。
	for _, must := range []string{
		"identity.key", "web-upgrade", "auto-upgrade.json", "holder-renew.json", "holder-renew-state.json",
		"upgrade", "updater.log", "runs", "records", "ssh-gateway", "holder",
		"gui-wake.json", "gui-wake-state.json", "gui-wake.log", "known_servers", "agent.log", "linger-by-installer",
	} {
		if !seen[must] {
			t.Errorf("扫描器没有认出数据目录里已知的名字 %q：扫描规则与源码的写法对不上了", must)
		}
	}
}
