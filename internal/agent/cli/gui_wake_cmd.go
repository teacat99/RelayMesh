package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// gui-wake enable|disable|status|probe：主机所有者决定「是否允许 Hub 经这个 Agent 唤醒这台主机上的 Cursor 客户端」（#295）。
//
// 唤醒是这样工作的：所有者用 --remote-debugging-port 启动 Cursor 客户端，再在本机执行 `gui-wake enable`，把「端点」与
// 「允许的动作」写进数据目录里的同意文件 gui-wake.json。之后 Hub 发来的唤醒请求（新建会话 / 在旧会话里发一句唤醒词）由 Agent
// 经本机回环地址上的调试端口完成。同意文件只有在这台主机上才能写，Hub、网页、模型都改不了；每次请求 Agent 都重新读它，
// 改了立刻生效、删了立刻失效；Agent 也会在几秒内发现它变了并重新握手，让 Web 马上看到新状态，所以改它不需要重启服务。

// defaultGuiWakeEndpoint 是 Cursor 调试端点的默认值（Chrome 系应用惯用的 9222）。
const defaultGuiWakeEndpoint = "http://127.0.0.1:9222"

// guiWakeFlags 列出每个动作接受的选项：给了不属于这个动作的选项一律报错，免得「以为生效了」。
var guiWakeFlags = map[string][]string{
	"enable":  {"data-dir", "endpoint", "allow", "restore-after-resume", "restore-after-new"},
	"disable": {"data-dir"},
	"status":  {"data-dir", "json"},
	"probe":   {"data-dir", "conv", "json"},
}

func cmdGuiWake(ctx context.Context, args []string, env Env) int {
	// 动作可以在选项之前（gui-wake enable --allow probe），也可以在之后。
	action, rest := "", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, rest = args[0], args[1:]
	}
	var (
		dataDir, endpoint, allow, conv string
		restoreResume, restoreNew      bool
		asJSON                         bool
	)
	fs := newFlagSet("gui-wake", env)
	fs.StringVar(&dataDir, "data-dir", env.Getenv(envDataDir), "Agent 的数据目录（默认按用户 / 系统区分，与服务使用的一致）")
	fs.StringVar(&endpoint, "endpoint", "", "enable：Cursor 的调试端点，必须是 "+defaultGuiWakeEndpoint+" 这种回环地址（默认值即此；已有同意文件时沿用其中的值）")
	fs.StringVar(&allow, "allow", "", "enable：允许 Hub 请求的动作，逗号分隔：probe（只读）、resume（在旧会话里发唤醒词）、new（新建会话并发送）")
	fs.BoolVar(&restoreResume, "restore-after-resume", true, "enable：在旧会话里发完唤醒词后，把你原来选中的会话选回来")
	fs.BoolVar(&restoreNew, "restore-after-new", false, "enable：新建会话发送后，把你原来选中的会话选回来（默认不选回：新会话留在眼前）")
	fs.StringVar(&conv, "conv", "", "probe：只看这个会话（编号）的状态")
	fs.BoolVar(&asJSON, "json", false, "status / probe：以 JSON 输出")
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(env)
			return 0
		}
		env.errorf("参数错误: %v\n", err)
		return 2
	}
	if action == "" && fs.NArg() > 0 {
		action = fs.Arg(0)
	} else if fs.NArg() > 0 {
		env.errorf("参数错误: 多余的参数: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if action == "" {
		action = "status"
	}
	accepted, known := guiWakeFlags[action]
	if !known {
		env.errorf("参数错误: 不认识的动作 %q，应为 enable / disable / status / probe\n", action)
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for name := range set {
		if !containsString(accepted, name) {
			env.errorf("参数错误: --%s 不用于 gui-wake %s\n", name, action)
			return 2
		}
	}
	if dataDir == "" {
		dataDir = agent.DefaultDataDir()
	}

	switch action {
	case "enable":
		o := guiEnable{allow: allow, endpoint: endpoint, restoreResume: restoreResume, restoreNew: restoreNew}
		o.setEndpoint, o.setRestoreResume, o.setRestoreNew = set["endpoint"], set["restore-after-resume"], set["restore-after-new"]
		return guiWakeEnable(env, dataDir, o)
	case "disable":
		return guiWakeDisable(env, dataDir)
	case "probe":
		return guiWakeProbe(ctx, env, dataDir, conv, asJSON)
	default:
		return guiWakeStatus(env, dataDir, asJSON)
	}
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// parseGuiOps 校验并规整 --allow：逗号分隔，只接受已知动作（写错就报错，而不是悄悄忽略），按规范顺序去重。
func parseGuiOps(s string) ([]string, error) {
	have := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !termproto.ValidGuiOp(p) {
			return nil, fmt.Errorf("不认识的动作 %q，应为 %s", p, strings.Join(termproto.GuiOps, " / "))
		}
		have[p] = true
	}
	var out []string
	for _, op := range termproto.GuiOps {
		if have[op] {
			out = append(out, op)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("没有指定任何动作")
	}
	return out, nil
}

type guiEnable struct {
	allow, endpoint                              string
	restoreResume, restoreNew                    bool
	setEndpoint, setRestoreResume, setRestoreNew bool
}

// guiWakeEnable 写同意文件。--allow 每次都必须明确给出：开启与授权是同一个动作，不留「默认放开」的余地。
// 已有同意文件时保留其中的选择器覆盖、页面规则，以及这次没有重新指定的端点与还原选项。
func guiWakeEnable(env Env, dataDir string, o guiEnable) int {
	if strings.TrimSpace(o.allow) == "" {
		env.errorf("参数错误: enable 需要用 --allow 明确列出允许的动作（probe / resume / new，逗号分隔）\n")
		env.errorf("  只读验证：--allow probe；让 Hub 能在旧会话里发唤醒词：--allow probe,resume；再加 new 才允许新建会话\n")
		return 2
	}
	ops, err := parseGuiOps(o.allow)
	if err != nil {
		env.errorf("参数错误: --allow：%v\n", err)
		return 2
	}

	cfg := guiwake.Consent{Enabled: true, Endpoint: defaultGuiWakeEndpoint, Allow: ops}
	kept := false
	prev, perr := guiwake.ReadConsent(dataDir)
	switch {
	case perr == nil:
		if prev.Endpoint != "" {
			cfg.Endpoint = prev.Endpoint
		}
		cfg.Selectors, cfg.Page = prev.Selectors, prev.Page
		cfg.RestoreAfterResume, cfg.RestoreAfterNew = prev.RestoreAfterResume, prev.RestoreAfterNew
		kept = len(prev.Selectors) > 0 || prev.Page != nil
	case errors.Is(perr, guiwake.ErrConsentMissing):
	default:
		env.printf("⚠ 已有的 %s 读不了（%v），将用这次的内容覆盖它；里面原来的选择器覆盖不会保留。\n", guiwake.ConsentPath(dataDir), perr)
	}
	if o.setEndpoint {
		cfg.Endpoint = o.endpoint
	}
	if o.setRestoreResume {
		v := o.restoreResume
		cfg.RestoreAfterResume = &v
	}
	if o.setRestoreNew {
		v := o.restoreNew
		cfg.RestoreAfterNew = &v
	}

	port, epErr := guiwake.ParseEndpoint(cfg.Endpoint)
	if epErr != nil {
		env.errorf("参数错误: --endpoint：%v\n", epErr)
		return 2
	}
	if err := guiwake.WriteConsent(dataDir, cfg); err != nil {
		env.errorf("无法写入同意文件 %s: %v\n", guiwake.ConsentPath(dataDir), err)
		return 1
	}

	env.printf("✅ 已开启 GUI 唤醒\n")
	env.printf("  同意文件   : %s\n", guiwake.ConsentPath(dataDir))
	env.printf("  端点       : %s\n", cfg.Endpoint)
	env.printf("  允许的动作 : %s\n", strings.Join(ops, ", "))
	if kept {
		env.printf("  （已保留同意文件里原有的选择器覆盖 / 页面规则）\n")
	}
	env.printf("\n")
	env.printf("Cursor 客户端需要用调试端口启动才能被唤醒（只监听本机回环地址），例如：\n")
	env.printf("  Windows (PowerShell): & \"$env:LOCALAPPDATA\\Programs\\cursor\\Cursor.exe\" --remote-debugging-port=%d --remote-debugging-address=127.0.0.1\n", port)
	env.printf("  其他系统            : cursor --remote-debugging-port=%d --remote-debugging-address=127.0.0.1\n", port)
	env.printf("\n")
	env.printf("下一步：先运行 %s gui-wake probe 看看能不能读到 Cursor 的会话列表（只读，不会发送任何内容）。\n", env.Prog)
	env.printf("\n")
	env.printf("安全说明：\n")
	env.printf("  · 同意文件只有在这台主机上才能改，Hub / 网页 / 模型都改不了；每次请求 Agent 都重新读它。\n")
	env.printf("  · Agent 只连 127.0.0.1 上的这个端口，只做你允许的动作；Hub 只能传「动作类型、目标会话 / 仓库、唤醒词」，不能执行任意脚本。\n")
	env.printf("  · 每次动作都在 %s 记一行（只记长度与指纹，不记内容）。\n", guiwake.AuditPath(dataDir))
	env.printf("  · 本机的 --deny-model-exec 一票否决对它同样有效。\n")
	env.printf("  · 提醒：Cursor 的调试端口没有认证，本机上的任何进程都能连它——这是 --remote-debugging-port 本身的性质，与本功能无关。\n")
	env.printf("随时可以收回：%s gui-wake disable（立刻生效，不需要重启服务）。\n", env.Prog)
	return 0
}

func guiWakeDisable(env Env, dataDir string) int {
	_, perr := guiwake.ReadConsent(dataDir)
	existed := !errors.Is(perr, guiwake.ErrConsentMissing)
	if err := guiwake.RemoveConsent(dataDir); err != nil {
		env.errorf("无法删除同意文件 %s: %v\n", guiwake.ConsentPath(dataDir), err)
		return 1
	}
	if existed {
		env.printf("✅ 已关闭 GUI 唤醒：Hub 不能再经这个 Agent 操作 Cursor（同意文件 %s 已删除）。\n", guiwake.ConsentPath(dataDir))
		env.printf("（正在进行中的那一次动作不受影响；之前的审计日志 %s 保留。）\n", guiwake.AuditPath(dataDir))
	} else {
		env.printf("GUI 唤醒本来就没有开启（没有 %s）。\n", guiwake.ConsentPath(dataDir))
	}
	return 0
}

// guiWakeReport 是 `gui-wake status --json` 的输出。
type guiWakeReport struct {
	State              string   `json:"state"`            // on | off | invalid
	Reason             string   `json:"reason,omitempty"` // off 的原因：missing（没有同意文件）| disabled（enabled=false）
	Path               string   `json:"path"`
	Detail             string   `json:"detail,omitempty"`
	Code               string   `json:"code,omitempty"`
	Endpoint           string   `json:"endpoint,omitempty"`
	Allow              []string `json:"allow,omitempty"`
	SelectorOverrides  int      `json:"selector_overrides,omitempty"`
	CustomPage         bool     `json:"custom_page,omitempty"`
	RestoreAfterResume bool     `json:"restore_after_resume"`
	RestoreAfterNew    bool     `json:"restore_after_new"`
	Audit              string   `json:"audit"`
	Recent             []string `json:"recent,omitempty"`
}

func buildGuiWakeReport(dataDir string) guiWakeReport {
	rep := guiWakeReport{Path: guiwake.ConsentPath(dataDir), Audit: guiwake.AuditPath(dataDir), Recent: guiwake.RecentAudit(dataDir, 5)}
	cfg, err := guiwake.LoadConsent(dataDir)
	var ce *guiwake.ConsentError
	switch {
	case err == nil:
		rep.State = "on"
		rep.Endpoint, rep.Allow = cfg.Endpoint, strings.Split(cfg.AllowList(), ",")
		rep.RestoreAfterResume, rep.RestoreAfterNew = cfg.RestoreAfterResume, cfg.RestoreAfterNew
		if raw, rerr := guiwake.ReadConsent(dataDir); rerr == nil {
			rep.SelectorOverrides, rep.CustomPage = len(raw.Selectors), raw.Page != nil
		}
	case errors.Is(err, guiwake.ErrConsentMissing):
		rep.State, rep.Reason, rep.Detail = "off", "missing", err.Error()
	case errors.Is(err, guiwake.ErrConsentDisabled):
		rep.State, rep.Reason, rep.Detail = "off", "disabled", err.Error()
	case errors.As(err, &ce):
		rep.State, rep.Detail, rep.Code = "invalid", ce.Msg, ce.Code
	default:
		rep.State, rep.Detail = "invalid", err.Error()
	}
	return rep
}

func guiWakeStatus(env Env, dataDir string, asJSON bool) int {
	rep := buildGuiWakeReport(dataDir)
	if asJSON {
		return printJSON(env, rep)
	}
	switch rep.State {
	case "on":
		env.printf("GUI 唤醒: 已开启\n")
		env.printf("  同意文件   : %s\n", rep.Path)
		env.printf("  端点       : %s\n", rep.Endpoint)
		env.printf("  允许的动作 : %s\n", strings.Join(rep.Allow, ", "))
		if rep.SelectorOverrides > 0 || rep.CustomPage {
			page := ""
			if rep.CustomPage {
				page = "，窗口识别规则已自定义"
			}
			env.printf("  自定义识别 : 选择器覆盖 %d 项%s（见同意文件）\n", rep.SelectorOverrides, page)
		}
		env.printf("  发完后还原 : 旧会话 %s，新会话 %s\n", yesNo(rep.RestoreAfterResume), yesNo(rep.RestoreAfterNew))
		env.printf("  审计日志   : %s\n", rep.Audit)
		env.printf("收回: %s gui-wake disable；验证: %s gui-wake probe\n", env.Prog, env.Prog)
	case "invalid":
		env.printf("GUI 唤醒: 同意文件无效，按「未开启」处理\n")
		env.printf("  同意文件   : %s\n", rep.Path)
		env.printf("  原因       : %s\n", rep.Detail)
		env.printf("修复：改正这个文件，或重新运行 %s gui-wake enable --allow …（会覆盖它）。\n", env.Prog)
	default:
		if rep.Reason == "disabled" {
			env.printf("GUI 唤醒: 已关闭（同意文件里 enabled=false）\n")
		} else {
			env.printf("GUI 唤醒: 未开启（默认，没有同意文件）\n")
		}
		env.printf("  同意文件   : %s\n", rep.Path)
		env.printf("开启: %s gui-wake enable --allow probe,resume（只有这台主机的所有者能开，服务端改不了）\n", env.Prog)
	}
	if len(rep.Recent) > 0 {
		env.printf("\n最近的动作（%s 的末 %d 行）:\n", rep.Audit, len(rep.Recent))
		for _, l := range rep.Recent {
			env.printf("  %s\n", l)
		}
	}
	return 0
}

func yesNo(b bool) string {
	if b {
		return "是"
	}
	return "否"
}

func printJSON(env Env, v any) int {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		env.errorf("%v\n", err)
		return 1
	}
	env.printf("%s\n", data)
	return 0
}

// guiWakeProbe 在本机直接跑一次只读探测（与 Hub 发来的 probe 走同一个执行器与同一份同意文件）：
// 用来在真正让 Hub 动手之前确认端点连得上、能认出「Cursor Agents」窗口、选择器自检通过。不发送任何内容。
func guiWakeProbe(ctx context.Context, env Env, dataDir, conv string, asJSON bool) int {
	if conv != "" && !termproto.ValidGuiConv(conv) {
		env.errorf("参数错误: --conv 不是合法的会话编号\n")
		return 2
	}
	ex := guiwake.New(guiwake.Options{DataDir: dataDir})
	res := ex.Do(ctx, termproto.GuiReq{T: termproto.TGuiReq, Req: 1, Op: termproto.GuiOpProbe, Conv: conv})
	code := 0
	if res.Outcome != termproto.GuiOutcomeRead {
		code = 1
	}
	if asJSON {
		if rc := printJSON(env, res); rc != 0 {
			return rc
		}
		return code
	}
	printGuiProbe(env, res)
	return code
}

func printGuiProbe(env Env, res termproto.GuiRes) {
	if res.Outcome == termproto.GuiOutcomeRead {
		env.printf("✅ 探测成功（%d ms）\n", res.Ms)
	} else {
		env.printf("❌ 探测失败：%s —— %s\n", res.Code, res.Msg)
		if res.Code == termproto.GuiErrDisabled {
			env.printf("  先开启：%s gui-wake enable --allow probe,resume\n", env.Prog)
		}
	}
	p := res.Probe
	if p == nil {
		return
	}
	if p.Reachable {
		browser := ""
		if p.Browser != "" {
			browser = "（" + p.Browser + "）"
		}
		env.printf("  端点       : 可达%s\n", browser)
	} else {
		env.printf("  端点       : 连不上（Cursor 是否用 --remote-debugging-port 启动了？端口与同意文件里的一致吗？）\n")
	}
	env.printf("  窗口       : 「Cursor Agents」页面 %d 个（应为 1）\n", p.Pages)
	if p.Selectors != "" {
		env.printf("  选择器版本 : %s\n", p.Selectors)
	}
	if len(p.Checks) > 0 {
		bad := 0
		for _, c := range p.Checks {
			if !c.OK {
				bad++
			}
		}
		if bad == 0 {
			env.printf("  选择器自检 : 全部通过（%d 项）\n", len(p.Checks))
		} else {
			env.printf("  选择器自检 : %d 项偏离（Cursor 改版了？可在同意文件的 selectors 里校准）\n", bad)
			for _, c := range p.Checks {
				if !c.OK {
					env.printf("    ✗ %s：期望 %s，实际 %d\n", c.Name, c.Want, c.Got)
				}
			}
		}
	}
	if p.RowsTotal > 0 || len(p.Rows) > 0 {
		env.printf("  会话       : 侧栏共 %d 行；当前选中 %s；对话框 %d 个\n", p.RowsTotal, dashIfEmpty(p.Selected), p.Blockers)
		shown := p.Rows
		if len(shown) > 10 {
			shown = shown[:10]
		}
		for _, r := range shown {
			extra := ""
			if r.Mounted {
				extra += "，面板已加载"
			}
			if r.Selected {
				extra += " ◀ 选中"
			}
			env.printf("    %s  %s%s\n", r.ID, dashIfEmpty(r.State), extra)
		}
		if len(p.Rows) > len(shown) {
			env.printf("    …（另外 %d 行未列出）\n", len(p.Rows)-len(shown))
		}
	} else if p.Reachable && p.Pages == 1 {
		env.printf("  会话       : 侧栏里没有读到会话行；对话框 %d 个\n", p.Blockers)
	}
	for _, r := range p.Repos {
		env.printf("  仓库分组   : %s（%d 个会话，New Agent 按钮 %d 个）\n", r.Repo, r.Rows, r.NewAgents)
	}
	if len(p.Composers) > 0 {
		drafts := 0
		for _, c := range p.Composers {
			if c.Draft {
				drafts++
			}
		}
		env.printf("  输入框     : %d 个，其中有草稿的 %d 个\n", len(p.Composers), drafts)
	}
	if len(res.Evidence) > 0 {
		env.printf("  记录       : %s\n", strings.Join(res.Evidence, " "))
	}
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
