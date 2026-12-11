package hookcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Grok 主机的 hook 文件安装（#411）。
//
// Grok 的 hook 文件是 Claude 兼容的 matcher group 格式（顶层 {"hooks": {"<事件>": [{"matcher"?, "hooks": [{"type":"command","command":…,"timeout":…}]}]}}），
// 全局放在 $GROK_HOME/hooks/*.json（默认 ~/.grok/hooks/），项目里放在 <项目>/.grok/hooks/*.json（要先信任这个文件夹）。
// 这里只管我们自己的那一份 relaymesh.json：别人写进这个文件的条目原样保留（以处理器为粒度识别「是不是我们的」），
// 安装 = 登记 / 更新我们的处理器（幂等），卸载 = 摘掉我们的处理器、空了就删文件。
//
// 用户级是默认：一份文件对所有项目生效、不用逐项目信任；只有目录里能往上找到 .cursor/relaymesh.json（relaymesh-hook install 生成的项目配置）
// 才会上报与提醒，其余目录里 hook 立刻静默退出。无头运行（agent -p）把文件夹当作已信任；交互式会话在没信任的文件夹里要先 /hooks-trust。

// grokHooksFile 是 RelayMesh 在 Grok 里的 hook 文件名。
const grokHooksFile = "relaymesh.json"

// grokHandlerTimeout 是登记的超时（秒）。Grok 对 Stop / PostToolUse 的默认超时是 600 秒，hook 不能拖住回合，显式给 5 秒（与 Cursor 路径一致）。
const grokHandlerTimeout = float64(5)

// grokHome 返回 Grok 的配置目录：$GROK_HOME，没设置就是 ~/.grok。
func grokHome() string {
	if h := strings.TrimSpace(os.Getenv("GROK_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	return filepath.Join(home, ".grok")
}

// grokHooksPath 返回 hook 文件路径：用户级 = $GROK_HOME/hooks/relaymesh.json，项目级 = <项目>/.grok/hooks/relaymesh.json。
func grokHooksPath(project string, userScope bool) string {
	if userScope {
		return filepath.Join(grokHome(), "hooks", grokHooksFile)
	}
	return filepath.Join(project, ".grok", "hooks", grokHooksFile)
}

// grokCommand 生成登记的命令行：<二进制> --grok <事件>。Grok 用 shell 执行命令，路径里有空格时用双引号包住（sh / PowerShell / cmd 都认）。
func grokCommand(binary, sub string) string {
	b := strings.TrimSpace(binary)
	if strings.ContainsAny(b, " \t") {
		b = `"` + b + `"`
	}
	return b + " " + grokFlag + " " + sub
}

// checkGrokCommandPath 拒绝写进 shell 命令会出问题的路径（引号、美元符、反引号、换行；非 Windows 还有反斜杠）。
func checkGrokCommandPath(p string) error {
	bad := "\"$`\n\r"
	if runtime.GOOS != "windows" {
		bad += `\`
	}
	if strings.ContainsAny(p, bad) {
		return fmt.Errorf("二进制路径里有 shell 会误读的字符（引号、$、反引号、反斜杠或换行）：%s\n请把 relaymesh-hook 放到一个干净的路径再用 --command 指定。", p)
	}
	return nil
}

// grokHandler 生成登记的一个处理器。
func grokHandler(command string) map[string]any {
	return map[string]any{"type": "command", "command": command, "timeout": grokHandlerTimeout}
}

// grokGroupHandlers 取一个 matcher group 里的处理器列表（格式不对返回 nil）。
func grokGroupHandlers(group any) (map[string]any, []any) {
	gm, ok := group.(map[string]any)
	if !ok {
		return nil, nil
	}
	hs, _ := gm["hooks"].([]any)
	return gm, hs
}

// isOurGrokHandler 判断一个处理器是不是我们登记的：命令里有 relaymesh-hook / relaymesh-inbox.py，
// 或者形如「<任意路径> --grok <我们的事件>」（--command 指到了改过名字的二进制时也认得出来，重装不会留下重复项）。
func isOurGrokHandler(h any) bool {
	hm, ok := h.(map[string]any)
	if !ok {
		return false
	}
	cmd := str(hm["command"])
	if isOurHookCommand(cmd) {
		return true
	}
	fields := strings.Fields(cmd)
	if len(fields) >= 3 && fields[len(fields)-2] == grokFlag {
		sub := fields[len(fields)-1]
		for _, ev := range grokEvents {
			if ev.Sub == sub {
				return true
			}
		}
	}
	return false
}

// mergeGrokHooks 把我们的事件登记并入 Grok hook 文档；返回文档有没有变化。
// status 为 false 时只登记收件箱需要的 PostToolUse / Stop，并把先前登记过的状态事件摘掉（别人的条目原样保留）。
func mergeGrokHooks(doc map[string]any, binary string, status bool) bool {
	before, _ := json.Marshal(doc)
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
		doc["hooks"] = hooks
	}
	for _, ev := range grokEvents {
		if !ev.Core() && !status {
			stripGrokOurs(hooks, ev.Grok)
			continue
		}
		handler := grokHandler(grokCommand(binary, ev.Sub))
		groups, _ := hooks[ev.Grok].([]any)
		replaced := false
		for _, g := range groups {
			gm, hs := grokGroupHandlers(g)
			if gm == nil {
				continue
			}
			for i, h := range hs {
				if isOurGrokHandler(h) {
					if !replaced {
						hs[i] = handler
						replaced = true
					}
				}
			}
			if replaced {
				gm["hooks"] = hs
				break
			}
		}
		if !replaced {
			groups = append(groups, map[string]any{"hooks": []any{handler}})
		}
		hooks[ev.Grok] = groups
	}
	after, _ := json.Marshal(doc)
	return string(before) != string(after)
}

// stripGrokOurs 摘掉 hooks[event] 里我们登记的处理器（别人的原样保留）；处理器清空的 group 与列表清空的事件键一并删掉。返回摘掉了几个。
func stripGrokOurs(hooks map[string]any, event string) int {
	groups, ok := hooks[event].([]any)
	if !ok {
		return 0
	}
	removed := 0
	var keptGroups []any
	for _, g := range groups {
		gm, hs := grokGroupHandlers(g)
		if gm == nil {
			keptGroups = append(keptGroups, g)
			continue
		}
		var keptHandlers []any
		for _, h := range hs {
			if isOurGrokHandler(h) {
				removed++
				continue
			}
			keptHandlers = append(keptHandlers, h)
		}
		if len(keptHandlers) == len(hs) {
			keptGroups = append(keptGroups, g)
			continue
		}
		if len(keptHandlers) == 0 {
			continue // 这个 group 只有我们的处理器：整组摘掉
		}
		gm["hooks"] = keptHandlers
		keptGroups = append(keptGroups, gm)
	}
	if removed == 0 {
		return 0
	}
	if len(keptGroups) == 0 {
		delete(hooks, event)
	} else {
		hooks[event] = keptGroups
	}
	return removed
}

func stripGrokHooks(doc map[string]any) int {
	hooks, ok := doc["hooks"].(map[string]any)
	if !ok {
		return 0
	}
	keys := make([]string, 0, len(hooks))
	for key := range hooks {
		keys = append(keys, key)
	}
	removed := 0
	for _, key := range keys {
		removed += stripGrokOurs(hooks, key)
	}
	if len(hooks) == 0 {
		delete(doc, "hooks")
	}
	return removed
}

// readGrokDoc 读 Grok hook 文件：不存在返回 nil；空文件（Grok 认为它是合法的、没有 hook）也当作不存在；其余解析失败不覆盖。
func readGrokDoc(path string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("无法读取 %s：%w", path, err)
	}
	if len(bytes.TrimSpace(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))) == 0 {
		return nil, nil
	}
	return readJSONStrict(path)
}

// grokRegistered 列出文档里我们登记了哪些 Grok 事件（按 grokEvents 的顺序）：核心事件与状态事件分开。
func grokRegistered(doc map[string]any) (core, extra []string) {
	hooks, _ := doc["hooks"].(map[string]any)
	for _, ev := range grokEvents {
		groups, _ := hooks[ev.Grok].([]any)
		found := false
		for _, g := range groups {
			if _, hs := grokGroupHandlers(g); hs != nil {
				for _, h := range hs {
					if isOurGrokHandler(h) {
						found = true
					}
				}
			}
		}
		if !found {
			continue
		}
		if ev.Core() {
			core = append(core, ev.Grok)
		} else {
			extra = append(extra, ev.Grok)
		}
	}
	return core, extra
}

// describeGrokRegistered 描述 Grok hook 文件里登记了哪些事件（风格同 describeRegistered）。
func describeGrokRegistered(doc map[string]any) string {
	core, extra := grokRegistered(doc)
	if len(core) == 0 && len(extra) == 0 {
		return "未登记"
	}
	total := 0
	for _, ev := range grokEvents {
		if !ev.Core() {
			total++
		}
	}
	text := "已登记 " + strings.Join(core, "、")
	if len(core) == 0 {
		text = "只登记了状态事件"
	}
	switch {
	case len(extra) == total:
		text += fmt.Sprintf("；状态事件 %d/%d", len(extra), total)
	case len(extra) == 0:
		text += fmt.Sprintf("；状态事件 0/%d（运行 install --grok 可补上）", total)
	default:
		text += fmt.Sprintf("；状态事件 %d/%d（%s；运行 install --grok 可补齐）", len(extra), total, strings.Join(extra, "、"))
	}
	return text
}

// GrokInstallOptions 控制 install --grok。
type GrokInstallOptions struct {
	Project   string // 项目级安装的项目目录（默认当前目录）
	UserScope bool   // true = $GROK_HOME/hooks/relaymesh.json（默认），false = <项目>/.grok/hooks/relaymesh.json
	DryRun    bool
	Preview   bool // 预览：含 DryRun 的全部语义（不写任何文件），并打印文件的逐行改动
	NoStatus  bool // 只登记 PostToolUse / Stop，不登记状态事件（并摘掉先前登记过的状态事件）
	Command   string
}

func grokRegisteredText(status bool) string {
	if !status {
		return "只登记 PostToolUse 与 Stop，不含状态事件"
	}
	n := 0
	for _, ev := range grokEvents {
		if !ev.Core() {
			n++
		}
	}
	return fmt.Sprintf("登记 PostToolUse、Stop 与 %d 个状态事件", n)
}

// grokProjectDir 解析项目级安装 / 卸载用的项目目录。
func grokProjectDir(project string) string {
	if project == "" {
		project, _ = os.Getwd()
	}
	project, _ = filepath.Abs(project)
	return project
}

// RunInstallGrok 登记 Grok 的 hook 文件（install --grok）。
func RunInstallGrok(opts GrokInstallOptions) int {
	cmdPath := strings.TrimSpace(opts.Command)
	if cmdPath == "" {
		ex, err := selfBinary()
		if err != nil {
			fmt.Fprintln(os.Stderr, "找不到本二进制：请把 relaymesh-hook 放到 PATH 或指定 --command。")
			return 1
		}
		cmdPath = ex
	} else if st, err := os.Stat(cmdPath); err != nil || st.IsDir() {
		fmt.Fprintf(os.Stderr, "指定的 --command 路径不存在：%s\n", cmdPath)
		return 1
	}
	if err := checkGrokCommandPath(cmdPath); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}

	hooksPath := grokHooksPath(grokProjectDir(opts.Project), opts.UserScope)
	existing, err := readGrokDoc(hooksPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	next := cloneDoc(existing)
	status := !opts.NoStatus
	changed := mergeGrokHooks(next, cmdPath, status)
	dry := opts.DryRun || opts.Preview

	if !changed {
		fmt.Println("已经是最新状态，没有需要改动的。")
		return 0
	}
	verb := "更新"
	if existing == nil {
		verb = "创建"
	}
	line := fmt.Sprintf("%s %s（Grok hook：%s）", verb, hooksPath, grokRegisteredText(status))
	if dry {
		fmt.Println("[预演] " + line)
	} else {
		fmt.Println(line)
	}
	if opts.Preview {
		fmt.Print(renderDiff(hooksPath, existing, next))
		fmt.Printf("预览结束：没有写入任何文件。确认无误后去掉 --preview 再运行一次；写入前会把已有的文件备份成「原文件名.bak-时间」（各保留最近 %d 份）。\n", keepBackups)
	}
	if dry {
		return 0
	}

	var backup string
	if existing != nil {
		backup, err = backupFile(hooksPath, time.Now())
		if err != nil {
			fmt.Fprintf(os.Stderr, "备份 %s 失败：%v\n没有改动任何文件。\n", hooksPath, err)
			return 1
		}
	}
	if err := writeJSONAtomic(hooksPath, next); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	if backup != "" {
		fmt.Printf("已备份原文件：%s\n", backup)
	}
	fmt.Println("Grok 安装完成。令牌不会写进任何文件：运行时读取环境变量 " + defaultTokenEnv + "，或 ~/.cursor/mcp.json 里 RelayMesh 那一项。")
	if status {
		fmt.Println("状态事件只上报「发生了什么」（事件类型、工具名、耗时、时间、项目目录）；不会上报提示词、思考、回复、工具参数与结果，也不读取邮箱。")
	}
	fmt.Println("只有往上能找到 .cursor/relaymesh.json（relaymesh-hook install 生成的项目配置）的目录才会上报与提醒，其它目录里这个 hook 立刻静默退出。")
	fmt.Println("Grok 在会话启动时加载 hook 文件：已经在运行的会话不会生效，新开 / 续跑的会话才会带上（无头 agent -p 把文件夹当作已信任；交互式会话在没信任的文件夹里要先 /hooks-trust）。")
	fmt.Printf("检查连通性：%s status\n", cmdPath)
	return 0
}

// RunUninstallGrok 摘掉 Grok hook 文件里我们登记的处理器（uninstall --grok）：别人的条目保留，文件空了就删掉。
func RunUninstallGrok(project string, userScope bool) int {
	hooksPath := grokHooksPath(grokProjectDir(project), userScope)
	doc, err := readGrokDoc(hooksPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	removed := 0
	if doc != nil {
		removed = stripGrokHooks(doc)
		if removed > 0 {
			bak, err := backupFile(hooksPath, time.Now())
			if err != nil {
				fmt.Fprintf(os.Stderr, "备份 %s 失败：%v\n没有改动任何文件。\n", hooksPath, err)
				return 1
			}
			if len(doc) == 0 {
				if err := os.Remove(hooksPath); err != nil {
					fmt.Fprintln(os.Stderr, err.Error())
					return 1
				}
			} else if err := writeJSONAtomic(hooksPath, doc); err != nil {
				fmt.Fprintln(os.Stderr, err.Error())
				return 1
			}
			fmt.Printf("已备份原文件：%s\n", bak)
		}
	}
	fmt.Printf("已移除 %d 条 Grok hook 登记（%s）。\n", removed, hooksPath)
	return 0
}
