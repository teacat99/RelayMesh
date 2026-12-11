package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// holder auto-renew enable|disable|status：主机所有者决定「守护进程要不要在完全空闲时自己换上新版本」
// （#337 / M4，Agent 升级改造 #333；机制见 internal/agent/holderrenew.go）。
//
// 背景：Agent 升级只重启 Agent；会话由独立的守护进程持有，它为了「重启 Agent 不丢会话」而特意不跟着换，升级之后一直是旧版本的代码，
// 直到有人手动 holder restart。换它会结束它持有的会话与模型命令——所以只在它「完全空闲」（没有运行中的会话、没有模型命令）时才换。
//
// 与 auto-upgrade、web-upgrade 同样的信任立场：同意只存在于本机数据目录里的一个文件（holder-renew.json），Hub 改不了、也无法远程打开。
// 默认关闭——没有所有者的明确动作，Agent 不会去动守护进程。同意每个周期都现读，disable 之后几十秒内生效，不需要重启服务。
//
// 前提：Linux 上由 systemd 托管的守护进程（退出后会被拉起）。macOS、Windows、OpenWrt 上暂不支持，仍用 holder restart 手动换。

// holderRenewOpts 是 enable 的参数；0 表示用默认值。
type holderRenewOpts struct {
	IdleMinutes  int
	DrainMinutes int
}

type holderRenewResult struct {
	Action string
	// Enabled 为 true 表示同意文件存在且能读（设置不合规时仍为 true，Problem 说明）。
	Enabled  bool
	Settings agent.HolderRenewSettings
	Since    int64
	FilePath string
	DataDir  string
	// Capable 报告这台主机上是否具备换新的前提（Linux + systemd，装了会话守护进程的服务单元）。
	Capable bool
	// Unsupported 非空说明这台主机因为平台原因永远用不了（如 OpenWrt 的 procd、非 Linux），status 时如实告诉所有者。
	Unsupported string
	// Why 是 Capable 为 false 又不是平台原因时的说明（没装服务 / 没有守护进程单元）。
	Why string
	// State 是 Agent 最近一次检查留下的记录（status 时读取）。
	State *agent.HolderRenewState
}

// holderRenewPlatformError 判断这个平台本身能不能使用守护进程换新（不看有没有装服务）；能则返回 nil。
func holderRenewPlatformError(s sysOps) error {
	if s.goos != "linux" {
		return errors.New("这个系统暂不支持守护进程自动换新（目前只有 Linux 上由 systemd 托管的守护进程支持）；需要换上新版本时，在本机手动执行 holder restart")
	}
	if s.onProcdHost() {
		return errors.New("OpenWrt（procd）上暂不支持守护进程自动换新；需要换上新版本时，在本机手动执行 holder restart")
	}
	if s.onUserlandHost() {
		return errors.New("没有 systemd 的主机（服务由程序自带的看护管理）上暂不支持守护进程自动换新；需要换上新版本时，在本机手动执行 holder restart（看护会把它重新拉起）")
	}
	return nil
}

// holderRenewHostError 判断这台主机装的服务能不能支持换新：要有已安装的常驻服务，并且带会话守护进程的单元。
func holderRenewHostError(s sysOps, wantUser bool) error {
	if err := holderRenewPlatformError(s); err != nil {
		return err
	}
	scope, err := s.installedScope(wantUser)
	if err != nil {
		if errors.Is(err, errNothingToUpgrade) {
			return errors.New("没有检测到已安装的 RelayMesh Agent 常驻服务：只有装成常驻服务（install）的主机才能使用守护进程自动换新，前台运行的不行")
		}
		return err
	}
	if _, err := os.Stat(s.p(scope.holderUnitPath)); err != nil {
		return fmt.Errorf("没有找到会话守护进程的服务单元（%s）：这台主机的 Agent 是单进程模式，会话与 Agent 同生共死，没有独立的守护进程可换", scope.holderUnitPath)
	}
	return nil
}

func buildHolderRenewConfig(o holderRenewOpts) (agent.HolderRenewConfig, error) {
	cfg := agent.HolderRenewConfig{IdleMinutes: o.IdleMinutes, DrainMinutes: o.DrainMinutes}
	if o.IdleMinutes < 0 || o.DrainMinutes < 0 {
		return agent.HolderRenewConfig{}, errors.New("--idle-minutes 与 --drain-minutes 不能是负数")
	}
	if problem := cfg.Settings().Problem; problem != "" {
		return agent.HolderRenewConfig{}, errors.New(problem)
	}
	return cfg, nil
}

// doHolderRenew 执行 enable / disable / status。
func doHolderRenew(s sysOps, action string, opts holderRenewOpts, dataDir string, wantUser bool) (holderRenewResult, error) {
	res := holderRenewResult{Action: action, FilePath: agent.HolderRenewPath(dataDir), DataDir: dataDir}
	switch action {
	case "enable":
		cfg, err := buildHolderRenewConfig(opts)
		if err != nil {
			return res, err
		}
		// 前提不满足就不写文件：否则会造成「以为开了、其实没有任何效果」的错觉。平台不行是永久的，所以排在最前面报告。
		if err := holderRenewHostError(s, wantUser); err != nil {
			return res, err
		}
		if err := agent.WriteHolderRenew(dataDir, cfg); err != nil {
			return res, fmt.Errorf("无法写入同意文件 %s: %w", res.FilePath, err)
		}
		// 重新 enable 是所有者明确的动作：之前因为试满次数而暂停的，这时重新给它机会。
		_ = agent.ClearHolderRenewState(dataDir)
	case "disable":
		if err := agent.RemoveHolderRenew(dataDir); err != nil {
			return res, fmt.Errorf("无法删除同意文件 %s: %w", res.FilePath, err)
		}
		// 记录跟着同意走：收回之后不留一份会让人误会的旧结论（删不掉也无妨，status 只在已开启时才展示它）。
		_ = agent.ClearHolderRenewState(dataDir)
	case "status":
		err := holderRenewHostError(s, wantUser)
		// 普通用户查看系统级安装会得到「需要管理员权限」：服务确实装着，只是这个用户改不了，不能因此说「不会生效」。
		res.Capable = err == nil || errors.Is(err, errUpgradeNeedRoot)
		if !res.Capable {
			if perr := holderRenewPlatformError(s); perr != nil {
				res.Unsupported = perr.Error()
			} else {
				res.Why = err.Error()
			}
		}
	default:
		return res, fmt.Errorf("不认识的动作 %q，应为 enable / disable / status", action)
	}
	if cfg, ok := agent.ReadHolderRenew(dataDir); ok {
		res.Enabled, res.Since, res.Settings = true, cfg.At, cfg.Settings()
		if action == "status" {
			if st, ok := agent.ReadHolderRenewState(dataDir); ok {
				res.State = &st
			}
		}
	}
	return res, nil
}

func cmdHolderAutoRenew(_ context.Context, args []string, env Env) int {
	// 动作可以在选项之前（auto-renew enable --idle-minutes 5），也可以在之后。
	action, rest := "", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, rest = args[0], args[1:]
	}
	var dataDir string
	var idleMinutes, drainMinutes int
	var user bool
	fs := newFlagSet("holder auto-renew", env)
	fs.IntVar(&idleMinutes, "idle-minutes", 0, "守护进程要连续完全空闲多少分钟才换新（默认 10）；只用于 enable")
	fs.IntVar(&drainMinutes, "drain-minutes", 0, "请求排空之后最多等多少分钟，超时就撤销排空（默认 30）；只用于 enable")
	fs.StringVar(&dataDir, "data-dir", env.Getenv(envDataDir), "Agent 的数据目录（默认按用户 / 系统区分，与服务使用的一致）")
	fs.BoolVar(&user, "user", false, "针对当前用户级安装的服务")
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			holderUsage(env)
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
	if action != "enable" && action != "disable" && action != "status" {
		env.errorf("参数错误: 不认识的动作 %q，应为 enable / disable / status\n", action)
		return 2
	}
	if (idleMinutes != 0 || drainMinutes != 0) && action != "enable" {
		env.errorf("参数错误: --idle-minutes / --drain-minutes 只用于 enable\n")
		return 2
	}
	if dataDir == "" {
		dataDir = agent.DefaultDataDir()
	}
	s, err := realSys()
	if err != nil {
		env.errorf("%v\n", err)
		return 1
	}
	res, err := doHolderRenew(s, action, holderRenewOpts{IdleMinutes: idleMinutes, DrainMinutes: drainMinutes}, dataDir, user)
	if err != nil {
		env.errorf("%v\n", err)
		return 1
	}

	switch action {
	case "enable":
		printHolderRenewEnabled(env, res)
	case "disable":
		env.printf("✅ 已关闭守护进程自动换新：Agent 不会再去换守护进程。\n")
		env.printf("（已经请求、正在排空中的换新不会被撤销，守护进程会在会话结束后退出并被拉起；同意文件 %s 已删除）\n", res.FilePath)
	default:
		printHolderRenewStatus(env, res)
	}
	return 0
}

func printHolderRenewEnabled(env Env, res holderRenewResult) {
	env.printf("✅ 已开启守护进程自动换新\n")
	env.printf("  同意文件: %s\n", res.FilePath)
	env.printf("  %s\n\n", describeHolderRenewSettings(res.Settings))
	env.printf("Agent 升级之后，会话守护进程仍是旧版本的代码。开启之后，Agent 发现守护进程比自己旧，并且守护进程完全空闲时，\n")
	env.printf("会请求它换新：守护进程自己再核对一次「没有会话、没有命令」，满足才退出，由服务管理器（systemd）拉起新版本。\n")
	env.printf("只要还有一个运行中的会话（不管有没有人在看）或模型命令，就不换，也不会强行结束它们；\n")
	env.printf("请求之后等不到结果就撤销排空（守护进程较新时），同一个 Agent 版本最多请求两次。\n")
	env.printf("需要守护进程由 systemd 托管（退出后会被拉起）、磁盘上的程序通过核对，否则不动。\n")
	env.printf("随时可以收回（几十秒内生效，不需要重启服务）：%s\n", cmdLine(env.Prog+" holder auto-renew disable"))
}

func describeHolderRenewSettings(s agent.HolderRenewSettings) string {
	return fmt.Sprintf("换新条件: 守护进程连续完全空闲满 %s；请求排空后最多等 %s，超时撤销排空", describeSpanCLI(s.IdleFor), describeSpanCLI(s.DrainTimeout))
}

// describeSpanCLI 把时长整理成「10 分钟」「1 小时 30 分钟」这样的短语（命令行输出用，不依赖 agent 包里未导出的同名函数）。
func describeSpanCLI(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 60:
		return fmt.Sprintf("%d 分钟", m)
	case m%60 == 0:
		return fmt.Sprintf("%d 小时", m/60)
	}
	return fmt.Sprintf("%d 小时 %d 分钟", m/60, m%60)
}

func printHolderRenewStatus(env Env, res holderRenewResult) {
	if !res.Enabled {
		env.printf("守护进程自动换新: 未开启（默认）\n")
		env.printf("同意文件: %s\n", res.FilePath)
		if res.Unsupported != "" {
			env.printf("⚠ %s。\n", res.Unsupported)
		} else {
			env.printf("开启（需要先把 Agent 装成带会话守护进程的常驻服务）：%s\n", cmdLine(env.Prog+" holder auto-renew enable"))
		}
		return
	}
	env.printf("守护进程自动换新: 已开启\n")
	if res.Since > 0 {
		env.printf("同意文件: %s（写入于 %s）\n", res.FilePath, time.Unix(res.Since, 0).Format("2006-01-02 15:04:05"))
	} else {
		env.printf("同意文件: %s\n", res.FilePath)
	}
	switch {
	case res.Unsupported != "":
		env.printf("⚠ %s；这个设置不会生效。\n", res.Unsupported)
	case !res.Capable:
		env.printf("⚠ %s；这个设置不会生效。\n", res.Why)
	}
	if res.Settings.Problem != "" {
		env.printf("⚠ 设置有问题，不会换新：%s\n", res.Settings.Problem)
	} else {
		env.printf("%s\n", describeHolderRenewSettings(res.Settings))
	}
	if st := res.State; st != nil {
		env.printf("最近一次检查: %s\n", describeHolderRenewState(*st))
		if st.RenewedAt > 0 {
			to := st.RenewedTo
			if to == "" {
				to = "新版本"
			}
			env.printf("最近一次换新: %s · 换到 %s\n", time.Unix(st.RenewedAt, 0).Format("2006-01-02 15:04:05"), to)
		}
		if st.Attempts > 0 && st.Target != "" {
			env.printf("换新尝试: 对 %s 已请求 %d 次（最多 2 次；重新执行 enable 会清零重来）\n", describeRenewTarget(st.Target), st.Attempts)
		}
	} else {
		env.printf("最近一次检查: 还没有（Agent 启动后一两分钟内会检查一次，之后每隔几分钟一次）\n")
	}
	env.printf("随时可以收回（几十秒内生效，不需要重启服务）：%s\n", cmdLine(env.Prog+" holder auto-renew disable"))
}

// describeRenewTarget 把「版本|指纹」整理成人话。
func describeRenewTarget(target string) string {
	v, rev, _ := strings.Cut(target, "|")
	if rev == "" {
		return v
	}
	return fmt.Sprintf("%s（代码指纹 %s）", v, rev)
}

// describeHolderRenewState 把一次检查的结论整理成一行人话：时间 · 结论说明。
func describeHolderRenewState(st agent.HolderRenewState) string {
	at := time.Unix(st.At, 0).Format("2006-01-02 15:04:05")
	switch {
	case st.Detail != "":
		return at + " · " + st.Detail
	case st.Code != "":
		return at + " · " + st.Code
	}
	return at
}
