package cli

import (
	"path/filepath"
	"strings"
)

// 运行时更新会整体替换根文件系统的环境（#371）。
//
// DroidDeck 这类应用在 Android 上用 proot 跑一个 Linux 根文件系统。它更新「Linux 运行时」时，先在旁边解出一份新的根文件系统，
// 只把少数目录（/root 等）从旧的搬过去，再整体换掉。装在这些目录之外的东西——系统级安装的程序（/usr/local/bin）、看护清单（/etc）、
// 看护状态与系统级的数据目录（/var/lib）——会随旧根文件系统一起消失；而桌面自启文件留在 /root 里，登录时它去拉一个已经不存在的程序，
// 服务就悄悄地一直离线。各版本的保留规则都包含 /root，所以这里只认 /root（依据见 .cursor/planning/2026-12-02-354-droiddeck-install-log-analysis.md §6）。
//
// 这里只做识别与提示，不改任何行为。

// runtimeSwapEnv 是一个会整体替换根文件系统的环境。
type runtimeSwapEnv struct {
	Name string   // 环境的名字
	Keep []string // 运行时更新时保留的目录
}

// droidDeckMarkers 是 DroidDeck 的 Linux 运行时自带的几个启动脚本；有任何一个就认为是它。只看文件在不在，不读内容。
var droidDeckMarkers = []string{
	"/usr/local/bin/droiddeck-session",
	"/usr/local/bin/droiddeck-desktop",
	"/usr/local/bin/droiddeck-root",
}

// detectRuntimeSwapEnv 识别这类环境；不是则返回 nil。宁可漏判：它只决定要不要多打印一段提示。
func (s sysOps) detectRuntimeSwapEnv() *runtimeSwapEnv {
	if s.goos != "linux" {
		return nil
	}
	for _, m := range droidDeckMarkers {
		if s.exists(m) {
			return &runtimeSwapEnv{Name: "DroidDeck", Keep: []string{"/root"}}
		}
	}
	return nil
}

// keeps 报告 path 会不会在运行时更新之后留下来（在某个保留目录之内）。
func (e runtimeSwapEnv) keeps(path string) bool {
	path = filepath.Clean(path)
	for _, k := range e.Keep {
		if path == k || strings.HasPrefix(path, k+"/") {
			return true
		}
	}
	return false
}

// swapKind 说明装在某处的一样东西是什么：提示据此选建议。
type swapKind int

const (
	swapBin   swapKind = iota // 程序
	swapUnit                  // 服务配置（看护清单）：不在保留目录里就说明是系统级安装
	swapState                 // 看护状态目录
	swapData                  // 数据目录（身份）
)

// swapItem 是装在某处的一样东西。
type swapItem struct {
	What string
	Path string
	Kind swapKind
}

// firstOfKind 取第一个指定种类的项；没有则返回 nil。
func firstOfKind(items []swapItem, kind swapKind) *swapItem {
	for i := range items {
		if items[i].Kind == kind {
			return &items[i]
		}
	}
	return nil
}

// outside 挑出不在保留目录里的项（路径为空的忽略）。
func (e runtimeSwapEnv) outside(items []swapItem) []swapItem {
	var out []swapItem
	for _, it := range items {
		if it.Path != "" && !e.keeps(it.Path) {
			out = append(out, it)
		}
	}
	return out
}

// printRuntimeSwapRisk 说明哪些东西不在保留目录里、会在运行时更新之后消失，以及怎么装才能挺过去。
func printRuntimeSwapRisk(env Env, e runtimeSwapEnv, outside []swapItem) {
	keep := strings.Join(e.Keep, "、")
	env.printf("⚠ 这台主机是 %s 的 Linux 环境：它更新「Linux 运行时」时会整体换掉根文件系统，只保留 %s。下面这些不在保留目录里，更新之后会消失：\n", e.Name, keep)
	for _, it := range outside {
		env.printf("    · %s : %s\n", it.What, it.Path)
	}
	env.printf("  桌面自启文件在 %s 里会留下来，登录时它去拉一个已经不存在的程序，服务就一直离线，直到重新安装。\n", keep)
	if unit := firstOfKind(outside, swapUnit); unit != nil {
		printSystemToUserSteps(env, e, outside, unit.Path)
		return
	}
	env.printf("  想挺过运行时更新，请用普通身份（不要加 sudo）重新安装，让程序、清单与数据目录都在 %s 下面：%s\n", keep, cmdLine(env.Prog+" install --user …"))
	env.printf("  机器码取决于数据目录：想沿用现有身份，先把它的整个目录复制进 %s 下面，再用 --data-dir 指过去。\n", keep)
}

// printSystemToUserSteps 说明怎么把系统级安装换成放在保留目录里的用户级安装。这个顺序是在实验室里用真进程走过一遍的：
// ①卸载系统级安装会把 /usr/local/bin 里的程序一起删掉，所以先留一份程序；②用户级安装要在系统级的服务停掉之后做——
// 先装的话，旧的会话守护进程还占着同一个数据目录，新的起不来，安装会失败并撤销；③--data-dir 指向要沿用的身份目录，
// 服务端看到的还是同一台主机，不用重新启用。
func printSystemToUserSteps(env Env, e runtimeSwapEnv, outside []swapItem, manifest string) {
	keep := e.Keep[0]
	spare := filepath.Join(keep, "relaymesh-agent.copy")
	n := 0
	step := func(format string, a ...any) {
		n++
		env.printf("  %d. "+format+"\n", append([]any{n}, a...)...)
	}
	env.printf("  想挺过运行时更新，要把这个系统级安装换成用户级安装（程序、清单与数据目录都放进 %s 下面）。按下面的顺序做，顺序反了新装的会因为旧服务还占着数据目录而失败：\n", keep)
	prog := ""
	if bin := firstOfKind(outside, swapBin); bin != nil {
		step("卸载会把 %s 一起删掉，所以先把程序复制一份到 %s 下面：%s", bin.Path, keep, cmdLine("cp "+bin.Path+" "+spare))
		prog = spare
	}
	step("卸载系统级安装（会停掉服务，机器码文件不动）：%s", cmdLine("sudo "+env.Prog+" uninstall"))
	step("用普通身份（不要加 sudo）装成用户级：参数照原来的安装命令（服务地址等写在 %s 里），--data-dir 指向要沿用的身份目录：%s",
		manifest, cmdLine(progAt(env, prog)+" install --user --server <原来的地址> --data-dir <身份目录>"))
	env.printf("  身份目录已经在 %s 下面的（常见的是 %s）直接指过去；在别处的（比如 /var/lib/relaymesh-agent）先把整个目录复制进 %s 下面再指过去。沿用同一个身份，服务端看到的还是同一台主机，不用重新启用。\n",
		keep, filepath.Join(keep, ".local", "state", "relaymesh-agent"), keep)
}

// progAt 是把命令名里的程序换成 path 之后的写法（主程序的子命令形态 "relaymesh agent" 要保留后面的 agent）；path 为空就原样返回。
func progAt(env Env, path string) string {
	if path == "" {
		return env.Prog
	}
	if i := strings.IndexByte(env.Prog, ' '); i >= 0 {
		return path + env.Prog[i:]
	}
	return path
}

// installFooterRuntimeSwap 是安装结尾的提示：在会整体替换根文件系统的环境里，装好的东西有不在保留目录里的就说清楚；
// 都在保留目录里就说一句放心的话。其它环境什么也不说。
func installFooterRuntimeSwap(env Env, s sysOps, res installResult, scope serviceScope) {
	e := s.detectRuntimeSwapEnv()
	if e == nil {
		return
	}
	items := []swapItem{
		{What: "程序", Path: res.BinPath, Kind: swapBin},
		{What: "服务配置", Path: res.UnitPath, Kind: swapUnit},
		{What: "服务配置（会话守护进程）", Path: res.HolderUnitPath, Kind: swapUnit},
		{What: "看护状态目录", Path: scope.stateDir, Kind: swapState},
		{What: "数据目录（身份）", Path: res.DataDir, Kind: swapData},
	}
	env.printf("\n")
	if out := e.outside(items); len(out) > 0 {
		printRuntimeSwapRisk(env, *e, out)
		return
	}
	env.printf("这是 %s 的 Linux 环境：程序、服务配置与数据目录都在 %s 下面，更新「Linux 运行时」时会被保留，之后重新登录桌面时服务应当会自己恢复。\n",
		e.Name, strings.Join(e.Keep, "、"))
}

// reportRuntimeSwapRisk 是 status 里的提示：已安装的服务有东西不在保留目录里时才说话。
func reportRuntimeSwapRisk(env Env, s sysOps, items []swapItem) {
	e := s.detectRuntimeSwapEnv()
	if e == nil {
		return
	}
	for _, d := range s.declaredDataDirs() {
		items = append(items, swapItem{What: "数据目录（身份）", Path: d.Dir, Kind: swapData})
	}
	if out := e.outside(dedupeSwapItems(items)); len(out) > 0 {
		printRuntimeSwapRisk(env, *e, out)
	}
}

// dedupeSwapItems 去掉重复的项（同一路径只留第一次出现）。
func dedupeSwapItems(items []swapItem) []swapItem {
	var out []swapItem
	seen := map[string]bool{}
	for _, it := range items {
		if it.Path == "" || seen[it.Path] {
			continue
		}
		seen[it.Path] = true
		out = append(out, it)
	}
	return out
}
