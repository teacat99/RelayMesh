// Command relaymesh-sdk-agent 是 RelayMesh「第三种启动器」的实验垫片（#381）：
// 用 Cursor 官方的 SDK Bridge 跑 Cursor 智能体，把 SDK 的事件翻成与 `agent -p --output-format stream-json` 同形的输出，
// 让 Hub 现有的解析器、状态机与错误分类原样可用。它按 Hub 拼的 headless 命令行调用（见 args.go）。
//
// 实验状态：P1 用假桥（internal/sdkbridge/fakebridge）验证全部逻辑；P2（2026-12-05）在真实账号上做过一轮最小试跑
// （桥 1.0.0，随 @cursor/sdk 1.5.4 与 1.5.5），数据与结论见 docs/terminal-operations.md §13；
// 不进发行物与 CI 产物，也不并进 relaymesh-agent。
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := realMain(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// envLookup 在给定的环境（KEY=VALUE 列表）里查变量，同名取第一个（与 Go 的 os.Getenv 一致）。
func envLookup(env []string) func(string) string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			if _, dup := m[k]; !dup {
				m[k] = v
			}
		}
	}
	return func(k string) string { return m[k] }
}

// realMain 是可测试的入口：参数、环境与输出都由调用方给。
func realMain(ctx context.Context, args []string, env []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "bridge" { // 桥的核对 / 安装 / 回退（bridge_cmd.go）：自己的一套参数，不走运行的解析
		return bridgeMain(ctx, args[1:], env, stdout, stderr)
	}
	getenv := envLookup(env)
	o, err := parseArgs(args, getenv)
	if err != nil {
		fmt.Fprintln(stderr, "[relaymesh-sdk-agent] 用 --help 查看用法")
		f := sdkbridge.Failure{Category: sdkbridge.CatNonRetriable, Code: "invalid_argument", Message: err.Error()}
		fmt.Fprintln(stderr, f.ErrorLine())
		return sdkbridge.ExitUsage
	}
	switch o.cmd {
	case cmdHelp:
		fmt.Fprint(stdout, usageText)
		return sdkbridge.ExitOK
	case cmdVersion:
		fmt.Fprint(stdout, versionText())
		return sdkbridge.ExitOK
	}

	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if o.cmd == cmdAgents { // 取 Key 的失败也要按 --json 的格式输出，所以 Key 的解析在子命令里做（agents_cmd.go）
		return agentsMain(ctx, o, getenv, env, home, stdout, stderr)
	}
	key, err := resolveRunKey(ctx, o, getenv, home)
	if err != nil {
		f := sdkbridge.Classify(err)
		if f.Cancelled {
			return sdkbridge.ExitCancelled
		}
		fmt.Fprintln(stderr, f.ErrorLine())
		return sdkbridge.ExitFailure
	}
	cfg, err := buildRunConfig(o, key, getenv, env, home, stdout, stderr)
	if err != nil {
		fmt.Fprintln(stderr, sdkbridge.Classify(err).ErrorLine())
		return sdkbridge.ExitUsage
	}
	if o.cmd == cmdModels {
		return sdkbridge.ListModelsText(ctx, cfg, stdout)
	}
	noteHazards(stderr)
	return sdkbridge.Run(ctx, cfg)
}

// hazardCheck 取当前环境里已知会让桥出问题的隐患（测试里可以换掉）。
var hazardCheck = func() []bridgeinst.Hazard { return bridgeinst.Hazards(nil) }

// noteHazards 在每次运行开头给每个隐患写一行 stderr 提醒（#384 二期，Q338 c）：桥的 Write 工具整个失效这类问题，
// 等到模型写文件被拒绝才发现代价太大。只提示：不改桥、不改行为、不影响退出码；`bridge status` 里有同样的内容。
func noteHazards(stderr io.Writer) {
	for _, h := range hazardCheck() {
		fmt.Fprintf(stderr, "[relaymesh-sdk-agent] 提示（%s）：%s\n", h.Code, h.Message)
	}
}

// buildRunConfig 把解析结果落成 RunConfig：路径一律转绝对路径，补上各项默认值。
func buildRunConfig(o *options, key string, getenv func(string) string, env []string, home string, stdout, stderr io.Writer) (sdkbridge.RunConfig, error) {
	ws := o.workspace
	if ws == "" { // models 子命令可以不给工作目录：用当前目录（桥启动需要一个工作目录）
		cwd, err := os.Getwd()
		if err != nil {
			return sdkbridge.RunConfig{}, usageErr("取不到当前目录：%v", err)
		}
		ws = cwd
	}
	stateDir := o.stateDir
	if stateDir == "" {
		stateDir = defaultStateDir(getenv, home)
	}
	if stateDir != "" {
		abs, err := filepath.Abs(stateDir)
		if err != nil {
			return sdkbridge.RunConfig{}, usageErr("状态目录 %q 不合法", stateDir)
		}
		stateDir = abs
	}
	// 桥的查找顺序：--bridge-bin / RELAYMESH_SDK_BRIDGE_BIN（o.bridgeBin 已合并，命令行优先）→ 垫片自己装的 <状态目录>/bridge/current → PATH。
	var layout bridgeinst.Layout
	if stateDir != "" {
		layout = bridgeinst.NewLayout(stateDir)
	}
	bridgeBin, _ := bridgeinst.ResolveBridge(o.bridgeBin, "", layout, lookPathEnv(getenv))
	if bridgeBin != "" {
		abs, err := filepath.Abs(bridgeBin)
		if err != nil {
			return sdkbridge.RunConfig{}, usageErr("桥的路径 %q 不合法", bridgeBin)
		}
		bridgeBin = abs
	}
	var settingSources []string // 设置层 off = 一个来源都不传
	if o.settingsOn {
		settingSources = o.settingSources
	}
	return sdkbridge.RunConfig{
		Prompt: o.prompt, Workspace: ws, Model: o.model, Params: o.params, Max: o.max,
		Resume: o.resume, Continue: o.cont,
		MCP: o.mcp, SettingSources: settingSources, SubAgents: o.subAgents, Mode: o.mode, Name: o.name,
		StatsEvery: defaultStatsEvery, MaxCheck: o.maxCheck, BackendURL: o.backendURL,
		APIKey: key, KeyInEnv: o.keyInEnv, PassEnv: o.passEnv, BaseEnv: env, Home: home, Getenv: getenv,
		BridgeBin: bridgeBin, BridgeSHA256: o.bridgeSHA, StateDir: stateDir,
		MaxRuns: o.maxRuns, RSSLimitKB: int64(o.rssMB) * 1024, OOMScoreAdj: defaultOOMAdj,
		Stdout: stdout, Stderr: stderr,
	}, nil
}

// usageErr 造一个用法错误：Classify 把它分成 NonRetriableError: [invalid_argument]，realMain 以退出码 2 收场。
func usageErr(format string, args ...any) error {
	return &sdkbridge.ModelError{Msg: fmt.Sprintf(format, args...)}
}

// defaultStateDir：XDG_STATE_HOME/relaymesh-sdk-agent，没有就 ~/.local/state/relaymesh-sdk-agent（Windows 用 LOCALAPPDATA）。
func defaultStateDir(getenv func(string) string, home string) string {
	if v := getenv("XDG_STATE_HOME"); v != "" && filepath.IsAbs(v) {
		return filepath.Join(v, "relaymesh-sdk-agent")
	}
	if runtime.GOOS == "windows" {
		if v := getenv("LOCALAPPDATA"); v != "" {
			return filepath.Join(v, "relaymesh-sdk-agent")
		}
	}
	if home != "" {
		return filepath.Join(home, ".local", "state", "relaymesh-sdk-agent")
	}
	return ""
}

func versionText() string {
	verified := sdkbridge.VerifiedBridgeVersion
	if verified == "" {
		verified = "无（还没有在真实桥上验证过）"
	}
	return fmt.Sprintf("relaymesh-sdk-agent %s（实验版）\n协议：sdk.v1\n已在真实桥上验证的版本：%s\n", sdkbridge.ShimVersion, verified)
}

const usageText = `relaymesh-sdk-agent —— RelayMesh 的第三种启动器（Cursor SDK），#381 的实验垫片

用法：
  relaymesh-sdk-agent -p [--continue | --resume <id>] [--model <m>] [--workspace <dir>] --output-format stream-json '<提示词>'
  relaymesh-sdk-agent models      列出账号可用的模型与参数，并标出每个模型的 Max 情况（要 Key）
  relaymesh-sdk-agent agents [--json] [--workspace <dir>] [--limit N]
                                  列出工作目录里的本地 SDK 会话（agent id、名称、最近使用时间；只读、不含对话内容；要 Key）。
                                  --json 时输出与 bridge 子命令同一套事件行：最后一行是 done（带会话列表）或 error（带稳定的错误码）；--limit 默认 100、最大 200
  relaymesh-sdk-agent version     打印垫片与已验证的桥版本
  relaymesh-sdk-agent bridge status|check|install|rollback   核对、安装、更新、回退官方桥（bridge --help 看细则）

它按 Hub 拼的 headless 命令行被调用：Hub 的命令里不能带别的参数，所以垫片自己的设置走环境变量（命令行也行）。

参数（Hub 会传的）：
  -p                          headless 标志（接受）
  --approve-mcps, --trust     接受并忽略（SDK 里没有对应概念；MCP 由设置层或垫片读 .cursor/mcp.json 决定，见 --settings / --mcp）
  --force                     接受；与不带时行为完全相同（SDK 本地运行没有逐条审批）
  --continue                  续接该工作目录里最近的 SDK 会话；没有就报 No previous chats found.
  --resume <id>               续接指定的 SDK 会话；找不到就失败，不会悄悄新开
  --model <m>                 模型 id（必填；也可用 RELAYMESH_SDK_MODEL）
  --workspace <dir>           工作目录（绝对路径，必填）
  --output-format stream-json 唯一支持的格式

垫片自己的设置（命令行或环境变量）：
  --max on|off                RELAYMESH_SDK_MAX            Max 开关；默认 off，只有明确写 on 才打开（Max 是模型变体的属性：off 只选非 Max 变体）
  --model-param id=value      RELAYMESH_SDK_MODEL_PARAMS   直接写进模型参数（可重复；env 用逗号分隔）
  --bridge-bin <path>         RELAYMESH_SDK_BRIDGE_BIN     桥的可执行文件（默认：先用 bridge install 装在状态目录里的 current，再在 PATH 里找 cursor-sdk-bridge）
                              RELAYMESH_SDK_BRIDGE_SHA256  可选：钉死桥的 SHA256
  --key-file <path>           RELAYMESH_SDK_KEY_FILE       Key 文件（必须是 0600 的普通文件）
                              CURSOR_API_KEY               Key 来自环境变量（次选）
                              默认文件 ~/.config/relaymesh-sdk-agent/api-key（最后）
  --key-ticket <票据>         RELAYMESH_SDK_KEY_TICKET     Key 由 Hub 保管时：Hub 签发的一次性票据；垫片启动时向 --key-url 兑换 Key（只放内存，不写盘）。
  --key-url <Hub 地址>        RELAYMESH_SDK_KEY_URL        给了票据就只用票据（取不到直接报错，不退回本机的 Key 文件）；只认 https（环回地址允许 http），不跟随跳转
  --state-dir <dir>           RELAYMESH_SDK_STATE_DIR      垫片的状态目录（默认 ~/.local/state/relaymesh-sdk-agent）
  --max-runs <n>              RELAYMESH_SDK_MAX_RUNS       同时最多几个 SDK 运行（默认 0 = 不限；设 N 则超出的排队）
  --rss-limit-mb <n>          RELAYMESH_SDK_RSS_LIMIT_MB   桥进程组的内存上限（默认 4096，0 不限；只在 Linux 上生效）
  --mcp all|workflow|off      RELAYMESH_SDK_MCP            垫片转给 SDK 的 MCP：all（默认，mcp.json 里读到的全部）｜workflow（只转名字含 relaymesh 的那一项）｜off（不转；Hub 里新建的预设默认选它）；
                                                           只在 --settings off 时生效：设置层开着时 SDK 自己读项目层与用户层的 mcp.json，垫片不再转发，--mcp all / workflow 被忽略（写一行 stderr；off 本来就不转，不算被忽略）
  --settings on|off           RELAYMESH_SDK_SETTINGS       设置层：on（默认）让 SDK 读项目层与用户层的规则 / skills / hook / mcp.json / 子 Agent 文件；off 不读
                              RELAYMESH_SDK_SETTING_SOURCES 设置层读哪些来源（默认 project,user；可写 project、user、team、mdm、plugins、all，逗号分隔）
  --sub-agents on|off         RELAYMESH_SDK_SUB_AGENTS     子 Agent：off（默认）禁用 task 工具；on 不禁用
  --mode agent|plan           RELAYMESH_SDK_MODE           模式：agent（默认）｜plan（只出计划）；每次发送（含续接）都显式传
  --name <名称>               RELAYMESH_SDK_NAME           给智能体起个名字（可选，最长 80 个字符）
                              RELAYMESH_SDK_PASS_ENV       额外透传给桥的环境变量名（逗号分隔）
                              RELAYMESH_SDK_KEY_IN_ENV     是否同时把 Key 放进桥的环境（默认 off：Key 只经请求参数交给桥，模型跑的命令读不到）
                              RELAYMESH_SDK_MAX_CHECK      strict（默认）| off：发请求前用公开目录核对「这个变体是不是 Max」，
                                                           认不出就拒绝；off 跳过核对，Max 状态交给 SDK 自己判断
                              RELAYMESH_SDK_BACKEND_URL    公开目录的地址（默认 https://api.cursor.com；Key 会发给它，只认 https）

运行中（Linux）垫片每隔几秒采一次桥进程组的内存 / 进程数 / CPU，变化够大才输出一行 system/rm_stats；result 行带内存峰值 peak_mb。

退出码：0 成功；1 失败（stderr 末行是 "<类别>: [<码>] <说明>"）；2 参数错误；130 被取消。
不认识的参数一律退出码 2。Key 永远不会出现在命令行、日志或输出里。
`
