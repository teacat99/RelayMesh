package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// gui-wake survey：Cursor「Agents」窗口的只读勘察（#324；#320 方案 §3.2）。
//
// 它回答：点了仓库分组里的「New Agent」之后，新会话输入框周围到底有什么（有没有应用内的目录 / 环境 / 分支选择器、弹层里有几项、
// 有没有搜索框与「添加 / 打开文件夹」入口、点那个入口会不会弹出新的窗口）——这些在设计稿里一直是「完全未知」，勘察之后才决定自动化做到哪一步。
// 做法见 guiwake/survey.go：只读预检 → 点一次 New Agent（只会多出一个空的新输入框）→ 记骨架 → 把每个可展开的控件只展开不选择、收起
// → 把窗口恢复成原样 → 写一份遮盖过的 JSON 报告。不输入文字、不发送、不按任何键、不选择任何选项。
//
// 它不读、不写 Agent 的数据目录与同意文件（所以不接受 --data-dir），也不经过 Hub：只连本机回环上的调试端口，
// 由这台主机上的人在场时运行。运行期间不要同时用 GUI 唤醒（Hub 的唤醒与勘察互不知情）。

// surveyArgs 是 gui-wake survey 接受的选项。
type surveyArgs struct {
	endpoint, repo, expand, also, redact, out, pageTitle string
	yes, probeAdd                                        bool
	timeout                                              time.Duration
}

func guiWakeSurvey(ctx context.Context, env Env, a surveyArgs) int {
	opts := guiwake.SurveyOptions{
		Endpoint: a.endpoint, Repo: a.repo, Yes: a.yes, Expand: a.expand, AlsoExpand: a.also, ProbeAddEntry: a.probeAdd,
		Redact: a.redact, PageTitle: a.pageTitle, Timeout: a.timeout,
	}
	if err := opts.Validate(); err != nil {
		env.errorf("参数错误: %v\n", err)
		return 2
	}
	if strings.TrimSpace(a.repo) != "" {
		if bad := termproto.GuiRepoProblem(strings.TrimSpace(a.repo)); bad != "" {
			env.errorf("参数错误: --repo：%s\n", bad)
			return 2
		}
	}

	// 只有 stdin 是交互终端才能问人；否则（被脚本 / ExecMesh 之类运行）没有人可问：不加 --yes 就只做预检、什么都不点。
	var ask func(string) bool
	if surveyCanAsk(env.Stdin) {
		reader := bufio.NewReader(env.Stdin)
		ask = func(q string) bool {
			env.printf("%s", q)
			line, _ := reader.ReadString('\n')
			return surveyYes.MatchString(strings.TrimSpace(line))
		}
	}

	// Ctrl+C：停止后续动作；收尾（把窗口恢复原样）由 RunSurvey 用独立的 ctx 跑完。
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	rep, code := guiwake.RunSurvey(ctx, opts, guiwake.SurveyIO{
		Log: func(s string) { env.printf("%s\n", s) },
		Ask: ask,
	})

	out := a.out
	if out == "" {
		out = "gui-survey-report-" + time.Now().UTC().Format("20060102T150405Z") + ".json"
	}
	if abs, err := filepath.Abs(out); err == nil {
		out = abs
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err == nil {
		err = os.WriteFile(out, append(data, '\n'), 0o600)
	}
	if err != nil {
		env.errorf("写报告失败：%v\n", err)
	} else {
		note := "（已遮盖路径与较长的文字，短的标签与目录名可能还在；发回之前请自己看一眼）"
		switch rep.Mode["redact"] {
		case guiwake.SurveyRedactNone:
			note = "（未遮盖，含原文！）"
		case guiwake.SurveyRedactAll:
			note = "（全部文字已遮盖，只留结构）"
		}
		env.printf("报告已写入：%s%s\n", out, note)
	}
	printSurveySummary(env, rep)
	return code
}

var surveyYes = regexp.MustCompile(`(?i)^(y|yes|是|好)$`)

// surveyCanAsk 判断 r 后面有没有一个能回答问题的人：要是交互终端，而且不是 /dev/null。
// isInteractive 在非 Windows 上把 /dev/null 也算字符设备（Windows 版已排除 NUL）；被 systemd、cron、ExecMesh 这类运行时 stdin 就是它，
// 那里没有人——问了只会读到 EOF，被当成回答「否」，报告会写成「已取消」而不是更准确的「只做了预检」。
func surveyCanAsk(r io.Reader) bool {
	if !isInteractive(r) {
		return false
	}
	if f, ok := r.(*os.File); ok {
		if st, err := f.Stat(); err == nil {
			if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(st, null) {
				return false
			}
		}
	}
	return true
}

func printSurveySummary(env Env, rep *guiwake.SurveyReport) {
	env.printf("\n── 勘察摘要 ──\n")
	env.printf("结果：%s；耗时 %.1f 秒\n", rep.Result, float64(rep.DurationMs)/1000)
	if rep.NewComposer != nil {
		if found, _ := rep.NewComposer["found"].(bool); found {
			env.printf("新输入框：已出现\n")
		} else {
			env.printf("新输入框：没出现\n")
		}
	}
	opened := 0
	for _, e := range rep.Expansions {
		if e.Opened != nil && *e.Opened {
			opened++
		}
	}
	env.printf("可展开的控件：%d 个；已展开 %d 个\n", len(rep.Candidates), opened)
	for _, h := range rep.Hints {
		env.printf("线索：%s\n", h)
	}
	if len(rep.Restore) > 0 {
		if _, ok := rep.Restore["rowsBefore"]; ok {
			state := "（无需 / 未还原）"
			if v, _ := rep.Restore["selectionRestored"].(bool); v {
				state = "已还原"
			}
			left := "无"
			if v, _ := rep.Restore["leftoverComposer"].(bool); v {
				left = "有"
			}
			env.printf("恢复：行数 %v → %v；选中状态%s；残留的新输入框：%s\n", rep.Restore["rowsBefore"], rep.Restore["rowsAfter"], state, left)
		}
	}
	for _, a := range rep.Anomalies {
		if a.Detail != "" {
			env.printf("异常：%s（%s）\n", a.Code, a.Detail)
		} else {
			env.printf("异常：%s\n", a.Code)
		}
	}
	if rep.Error != "" {
		env.printf("错误：%s\n", rep.Error)
	}
	if rep.Result == guiwake.SurveyResultRefused {
		if reasons, ok := rep.Preflight["reasons"].([]string); ok && len(reasons) > 0 {
			env.printf("预检没通过（什么都没点）：%s\n", strings.Join(reasons, "、"))
			for _, r := range reasons {
				if hint := surveyReasonHint(r); hint != "" {
					env.printf("  · %s：%s\n", r, hint)
				}
			}
		}
	}
}

// surveyReasonHint 是预检不通过的原因对应的一句「怎么办」。
func surveyReasonHint(reason string) string {
	switch {
	case reason == "unreachable" || reason == "ws_failed":
		return "连不上调试端口：Cursor 没带 --remote-debugging-port 启动，或端口不是 9222（用 --endpoint）"
	case reason == "no_page" || reason == "ambiguous_page":
		return "没有或有多个标题含「Cursor Agents」的页面：只留一个窗口，或用 --page-title 收窄"
	case reason == "endpoint_not_loopback" || reason == "ws_not_loopback":
		return "只接受 http://127.0.0.1:<端口>"
	case strings.HasPrefix(reason, "sidebar_count_"):
		return "侧栏容器不是恰好 1 个：Cursor 改版了，需要校准选择器"
	case reason == "blocked_dialog":
		return "窗口里有没关的对话框：先关掉"
	case reason == "draft_present":
		return "某个输入框里有草稿（可能是你正在打字）：先发出去或清掉"
	case reason == "stale_new_composer":
		return "界面上已经有残留的新会话输入框：先关掉"
	case reason == "multiple_selected":
		return "侧栏里不止一个选中的会话行"
	case reason == "repo_not_found" || reason == "repo_ambiguous":
		return "目标分组不存在或不唯一：先在 Cursor 里把这个目录打开一次，分组名见 gui-wake probe 的输出"
	case strings.HasPrefix(reason, "new_agent_"):
		return "分组里没有、有多个、或不可用的 New Agent 按钮"
	case reason == "no_repo_given":
		return "没给 --repo：只做了预检（不点任何东西）"
	}
	return ""
}
