package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// gui-wake check --repo <仓库分组编号>：新建会话的就绪度检查（#320 阶段 1）。
//
// 它在本机跑一次只读探测（与 probe 同一个执行器、同一份同意文件，不点任何东西、不发送任何内容），再用与 Hub 网页相同的评估函数
// 回答「此刻在这个仓库下新建会话，会不会在点发送之前就被 Agent 拒绝」，逐项给出红绿灯，红灯写明你要做什么。
// 就绪只表示「点发送之前不会被拒绝」；它不能保证新会话落在你想要的目录、分支与环境上——点 New Agent 之后的界面
// 我们没有可核对的信息（要靠真实窗口的勘察才能知道，见 #320 阶段 2）。

// guiCheckReport 是 `gui-wake check --json` 的输出。
type guiCheckReport struct {
	Ready     bool                   `json:"ready"`
	Outcome   string                 `json:"outcome"`
	Code      string                 `json:"code,omitempty"`
	Msg       string                 `json:"msg,omitempty"`
	Ms        int64                  `json:"ms,omitempty"`
	Readiness termproto.NewReadiness `json:"readiness"`
	Proc      *termproto.GuiProc     `json:"proc,omitempty"`
}

func guiWakeCheck(ctx context.Context, env Env, dataDir, repo string, asJSON bool) int {
	if strings.TrimSpace(repo) == "" {
		env.errorf("参数错误: check 需要用 --repo 给出要检查的仓库分组编号（形如 repo:github.com/owner/name；先用 %s gui-wake probe 看侧栏里有哪些分组）\n", env.Prog)
		return 2
	}
	if bad := termproto.GuiRepoProblem(repo); bad != "" {
		env.errorf("参数错误: --repo：%s\n", bad)
		return 2
	}
	ex := guiwake.New(guiwake.Options{DataDir: dataDir})
	res := ex.Do(ctx, termproto.GuiReq{T: termproto.TGuiReq, Req: 1, Op: termproto.GuiOpProbe})
	rd := termproto.EvaluateNewReadiness(res.Probe, res.Code, repo)
	rep := guiCheckReport{Ready: rd.Ready, Outcome: res.Outcome, Code: res.Code, Msg: res.Msg, Ms: res.Ms, Readiness: rd}
	if res.Probe != nil {
		rep.Proc = res.Probe.Proc
	}
	code := 0
	if !rd.Ready {
		code = 1
	}
	if asJSON {
		if rc := printJSON(env, rep); rc != 0 {
			return rc
		}
		return code
	}
	printGuiCheck(env, rep)
	return code
}

func printGuiCheck(env Env, rep guiCheckReport) {
	rd := rep.Readiness
	switch {
	case rd.Code != "":
		env.printf("❌ 没能完成检查：%s", rd.Code)
		if rep.Msg != "" {
			env.printf(" —— %s", rep.Msg)
		}
		env.printf("\n")
		if rd.Advice != "" {
			env.printf("   → %s\n", rd.Advice)
		}
		return
	case rd.Ready:
		env.printf("✅ 新建会话就绪度：都就绪（仓库 %s）\n", rd.Repo)
	default:
		n := 0
		for _, it := range rd.Items {
			if it.State == termproto.ReadyFail {
				n++
			}
		}
		if n > 0 {
			env.printf("❌ 新建会话就绪度：%d 项没通过（仓库 %s）\n", n, rd.Repo)
		} else {
			env.printf("❔ 新建会话就绪度：没有红灯，但有几项这次读不出来（仓库 %s）\n", rd.Repo)
		}
	}
	for _, it := range rd.Items {
		mark := "✅"
		switch it.State {
		case termproto.ReadyFail:
			mark = "❌"
		case termproto.ReadyUnknown:
			mark = "❔"
		}
		label := it.Label
		if label == "" {
			label = it.ID
		}
		line := fmt.Sprintf("  %s %s", mark, label)
		if it.Detail != "" {
			line += "：" + it.Detail
		}
		env.printf("%s\n", line)
		if it.State == termproto.ReadyFail && it.Advice != "" {
			env.printf("     → %s\n", it.Advice)
		}
	}
	if rd.Level >= 1 {
		env.printf("  会话行：侧栏共 %d 行，其中 %d 行在运行\n", rd.Rows, rd.Run)
	} else if rd.Rows > 0 {
		env.printf("  会话行：侧栏共 %d 行（这个 Agent 较旧，不报其中有几行在运行）\n", rd.Rows)
	}
	if rep.Proc != nil {
		env.printf("  Cursor 进程：%s\n", guiProcLine(rep.Proc))
	}
	env.printf("提醒：就绪只表示点发送之前不会被拒绝，不保证新会话落在你想要的目录、分支与环境上。\n")
}

// guiProcLine 把进程指标写成一句给人看的话（不含标签；探测输出与检查输出共用）。
func guiProcLine(p *termproto.GuiProc) string {
	switch p.State {
	case termproto.GuiProcRunning, termproto.GuiProcWarming:
		parts := []string{fmt.Sprintf("进程 %d 个", p.Procs), fmt.Sprintf("内存 %d MB", p.RSSMB)}
		if p.UptimeSec > 0 {
			parts = append(parts, "已运行 "+humanSeconds(p.UptimeSec))
		}
		line := strings.Join(parts, "，")
		if p.State == termproto.GuiProcWarming {
			return line + "；CPU 还在采样（要等下一个采样间隔）"
		}
		return line + fmt.Sprintf("；CPU 当前 %s，最近 %s内平均 %s（100%% = 一个逻辑核）", cpuPercent(p.CPUNow), humanSeconds(int64(p.WindowSec)), cpuPercent(p.CPUAvg))
	default:
		note := p.Note
		if note == "" {
			note = p.State
		}
		return note
	}
}

func cpuPercent(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.1f%%", v)
	}
	return fmt.Sprintf("%.0f%%", v)
}

// humanSeconds 把秒数写成「3 小时 12 分」「5 分钟」「42 秒」。
func humanSeconds(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%d 秒", sec)
	case sec < 3600:
		return fmt.Sprintf("%d 分钟", sec/60)
	case sec < 86400:
		if m := sec % 3600 / 60; m > 0 {
			return fmt.Sprintf("%d 小时 %d 分", sec/3600, m)
		}
		return fmt.Sprintf("%d 小时", sec/3600)
	default:
		if h := sec % 86400 / 3600; h > 0 {
			return fmt.Sprintf("%d 天 %d 小时", sec/86400, h)
		}
		return fmt.Sprintf("%d 天", sec/86400)
	}
}
