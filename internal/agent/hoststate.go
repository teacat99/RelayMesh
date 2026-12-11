package agent

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// 「这个时刻适不适合替换程序」：主机正在关机 / 重启、已经排了关机、刚开机不久，都不是好时机。
//
// 替换程序到确认新版本上线之间有一段无法原子化的窗口（秒级到一分半钟），撞上关机会留下「换了、没人验证」的半截状态。
// 升级事务（upgradetxn.go）靠日志与启动恢复保证撞上了也能落到确定的状态，但最好的办法仍是不要撞上：
// 这里只回答「现在有没有理由顺延」，不做任何改动；顺延出来的等待不计入「同一版本最多试 2 次」的预算。

// HostSignal 的 Kind。
const (
	HostShuttingDown      = "shutting_down"      // 系统正在关机 / 重启（systemd 状态 stopping；Windows 会话正在关机）
	HostShutdownScheduled = "shutdown_scheduled" // 已经排了关机 / 重启，而且就在不久之后
	HostShutdownJob       = "shutdown_job"       // 有 reboot / poweroff / halt / kexec 作业在排队
	HostJustBooted        = "just_booted"        // 刚开机不久（服务还在陆续启动，此时升级最容易被网络、时钟等尚未就绪的因素拖垮）
	HostRebootPending     = "reboot_pending"     // 系统等着重启才能完成别的更新（Windows）
	HostUpgradeTxn        = "upgrade_txn"        // 上一次升级的事务还没有收尾（升级进程还在，或程序已替换而恢复逻辑还没处理完）
	// HostSupervisorNotReady：没有 systemd 的主机上，看护此刻接不了升级器的活（没在运行、旧版本没亮能力，或不是这个 Agent 的看护）。
	HostSupervisorNotReady = "supervisor_not_ready"
)

const (
	// defaultMinUptime：开机不满这么久不升级。
	defaultMinUptime = 10 * time.Minute
	// defaultShutdownHorizon：已排程的关机离现在不超过这么久才算「撞车风险」。
	// 一次升级事务最多约 3 分钟（等上线 90 秒 + 还原后再等 60 秒），一刻钟之外的排程不会与它重叠。
	defaultShutdownHorizon = 15 * time.Minute
	hostProbeTimeout       = 3 * time.Second
)

// HostSignal 是一条「现在不适合替换程序」的理由。
type HostSignal struct {
	Kind   string
	Detail string // 给人看的一句话
}

// HostProbe 读取主机状态。字段都是可替换的探测函数：生产用 DefaultHostProbe，测试注入假值。
type HostProbe struct {
	GOOS string
	// Systemd 为 true 表示 PID 1 是 systemd（只有 Linux 才可能为真）；OpenWrt 等没有 systemd 的系统只看开机时间。
	Systemd bool
	// ReadFile 读文件（默认 os.ReadFile）。
	ReadFile func(path string) ([]byte, error)
	// Run 执行一条只读命令并返回合并后的输出；命令以非零状态退出时输出照样返回（例如 systemctl is-system-running）。
	Run func(ctx context.Context, name string, args ...string) (string, error)
	// Uptime 返回开机以来的时长；读不到时第二个返回值为 false（此时不做「刚开机」判断）。
	Uptime func() (time.Duration, bool)
	Now    func() time.Time
	// ShuttingDown / RebootPending 是 Windows 专有的探测；其他平台为 nil。
	ShuttingDown  func() bool
	RebootPending func() (string, bool)

	MinUptime time.Duration // 零值取 defaultMinUptime
	Horizon   time.Duration // 零值取 defaultShutdownHorizon
}

// DefaultHostProbe 返回读取真实主机的探测器。
func DefaultHostProbe() *HostProbe {
	p := &HostProbe{
		GOOS:     runtime.GOOS,
		ReadFile: os.ReadFile,
		Run:      runReadOnly,
		Now:      time.Now,
	}
	if runtime.GOOS == "linux" {
		_, err := os.Stat("/run/systemd/system")
		p.Systemd = err == nil
	}
	p.ShuttingDown, p.RebootPending = platformHostSignals()
	p.Uptime = p.defaultUptime
	return p
}

// runReadOnly 执行一条命令（带超时），不论退出状态都返回输出。
func runReadOnly(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, hostProbeTimeout)
	defer cancel()
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	return buf.String(), err
}

func (p *HostProbe) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *HostProbe) minUptime() time.Duration {
	if p.MinUptime > 0 {
		return p.MinUptime
	}
	return defaultMinUptime
}

func (p *HostProbe) horizon() time.Duration {
	if p.Horizon > 0 {
		return p.Horizon
	}
	return defaultShutdownHorizon
}

// Busy 返回第一条顺延的理由；没有则第二个返回值为 false。
func (p *HostProbe) Busy(ctx context.Context) (HostSignal, bool) {
	if p == nil {
		return HostSignal{}, false
	}
	if sigs := p.Signals(ctx); len(sigs) > 0 {
		return sigs[0], true
	}
	return HostSignal{}, false
}

// Imminent 只看「关机 / 重启就要发生」这一类理由（正在关机、已排程、有关机作业在排队），不含「刚开机」「等待重启」。
// 管理员在 Web 上亲手点的升级用它：刚开机不久不算拦路的理由（是他自己的决定），但撞上关机仍然应该拒绝。
func (p *HostProbe) Imminent(ctx context.Context) (HostSignal, bool) {
	for _, s := range p.Signals(ctx) {
		switch s.Kind {
		case HostShuttingDown, HostShutdownScheduled, HostShutdownJob:
			return s, true
		}
	}
	return HostSignal{}, false
}

// Signals 返回当前所有顺延的理由，最紧迫的在前（正在关机 > 已排程 / 有作业 > 待重启 > 刚开机）。
func (p *HostProbe) Signals(ctx context.Context) []HostSignal {
	if p == nil {
		return nil
	}
	var out []HostSignal
	state := ""
	if p.Systemd && p.Run != nil {
		state = p.systemState(ctx)
		if state == "stopping" {
			out = append(out, HostSignal{HostShuttingDown, "系统正在关机或重启（systemd 状态：stopping）"})
		}
	}
	if p.ShuttingDown != nil && p.ShuttingDown() {
		out = append(out, HostSignal{HostShuttingDown, "系统正在关机或重启"})
	}
	if p.Systemd {
		if s, ok := p.scheduledShutdown(); ok {
			out = append(out, s)
		}
		if s, ok := p.shutdownJob(ctx); ok {
			out = append(out, s)
		}
	}
	if p.RebootPending != nil {
		if why, ok := p.RebootPending(); ok {
			out = append(out, HostSignal{HostRebootPending, "系统在等重启：" + why})
		}
	}
	if state == "starting" || state == "initializing" {
		out = append(out, HostSignal{HostJustBooted, "系统还在启动（systemd 状态：" + state + "）"})
	} else if up, ok := p.uptime(); ok && up < p.minUptime() {
		out = append(out, HostSignal{HostJustBooted, fmt.Sprintf("系统刚开机 %s（不满 %s 不升级，等服务稳定下来）", roundHost(up), roundHost(p.minUptime()))})
	}
	return out
}

func (p *HostProbe) uptime() (time.Duration, bool) {
	if p.Uptime == nil {
		return 0, false
	}
	return p.Uptime()
}

// systemState 是 `systemctl is-system-running` 的输出（running / degraded / starting / stopping……）；查不到返回空。
func (p *HostProbe) systemState(ctx context.Context) string {
	out, err := p.Run(ctx, "systemctl", "is-system-running")
	state := strings.TrimSpace(out)
	if err != nil && state == "" {
		return ""
	}
	if i := strings.IndexAny(state, "\r\n"); i >= 0 {
		state = state[:i]
	}
	return state
}

// scheduledShutdown 读 logind 写下的排程文件（shutdown +N / systemctl poweroff --when 都会写它）。
// 排在地平线之外的不算；时间读不出来时按「近在眼前」处理——宁可顺延也不要赌。
func (p *HostProbe) scheduledShutdown() (HostSignal, bool) {
	readFile := p.ReadFile
	if readFile == nil {
		readFile = os.ReadFile
	}
	data, err := readFile("/run/systemd/shutdown/scheduled")
	if err != nil {
		return HostSignal{}, false
	}
	mode, usec := "", int64(0)
	for _, line := range strings.Split(string(data), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "MODE":
			mode = v
		case "USEC":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				usec = n
			}
		}
	}
	if mode == "" {
		mode = "关机 / 重启"
	}
	if usec > 0 {
		at := time.UnixMicro(usec)
		if until := at.Sub(p.now()); until > p.horizon() {
			return HostSignal{}, false
		} else if until > 0 {
			return HostSignal{HostShutdownScheduled, fmt.Sprintf("已排程 %s 后 %s", roundHost(until), mode)}, true
		}
	}
	return HostSignal{HostShutdownScheduled, "已排程" + mode + "，即将执行"}, true
}

// shutdownJobUnits 是关机 / 重启事务里会出现的单元；list-jobs 里出现任何一个，说明事务已经开始排队。
var shutdownJobUnits = []string{
	"reboot.target", "poweroff.target", "halt.target", "kexec.target", "shutdown.target",
	"systemd-reboot.service", "systemd-poweroff.service", "systemd-halt.service", "systemd-kexec.service",
}

func (p *HostProbe) shutdownJob(ctx context.Context) (HostSignal, bool) {
	if p.Run == nil {
		return HostSignal{}, false
	}
	out, _ := p.Run(ctx, "systemctl", "list-jobs", "--no-legend", "--no-pager")
	for _, line := range strings.Split(out, "\n") {
		for _, u := range shutdownJobUnits {
			if strings.Contains(line, u) {
				return HostSignal{HostShutdownJob, "systemd 里有关机 / 重启作业在排队（" + u + "）"}, true
			}
		}
	}
	return HostSignal{}, false
}

// defaultUptime 是各平台读开机时长的默认实现。
func (p *HostProbe) defaultUptime() (time.Duration, bool) {
	switch p.GOOS {
	case "linux":
		readFile := p.ReadFile
		if readFile == nil {
			readFile = os.ReadFile
		}
		data, err := readFile("/proc/uptime")
		if err != nil {
			return 0, false
		}
		f := strings.Fields(string(data))
		if len(f) < 1 {
			return 0, false
		}
		secs, err := strconv.ParseFloat(f[0], 64)
		if err != nil || secs < 0 {
			return 0, false
		}
		return time.Duration(secs * float64(time.Second)), true
	case "darwin":
		if p.Run == nil {
			return 0, false
		}
		out, err := p.Run(context.Background(), "sysctl", "-n", "kern.boottime")
		if err != nil {
			return 0, false
		}
		return parseDarwinBoottime(out, p.now())
	case "windows":
		return windowsUptime()
	}
	return 0, false
}

// parseDarwinBoottime 解析 `{ sec = 1699999999, usec = 0 } Mon Nov  6 …` 里的开机时刻。
func parseDarwinBoottime(out string, now time.Time) (time.Duration, bool) {
	i := strings.Index(out, "sec =")
	if i < 0 {
		return 0, false
	}
	rest := strings.TrimSpace(out[i+len("sec ="):])
	end := strings.IndexAny(rest, ", }")
	if end < 0 {
		return 0, false
	}
	sec, err := strconv.ParseInt(rest[:end], 10, 64)
	if err != nil || sec <= 0 {
		return 0, false
	}
	up := now.Sub(time.Unix(sec, 0))
	if up < 0 {
		return 0, false
	}
	return up, true
}

func roundHost(d time.Duration) time.Duration {
	if d < time.Minute {
		return d.Round(time.Second)
	}
	return d.Round(time.Minute)
}

// BootID 返回标识「这一次开机」的字符串：升级事务据此判断自己被写下之后主机有没有重启过。
// 只有 Linux 的 /proc/sys/kernel/random/boot_id 足够可靠；别的平台、或读不到时返回空串（调用方视为「不知道」，
// 不得据此断定「没有重启」，也不得断定「重启过」）。
func (p *HostProbe) BootID() string {
	if p == nil || p.GOOS != "linux" {
		return ""
	}
	readFile := p.ReadFile
	if readFile == nil {
		readFile = os.ReadFile
	}
	data, err := readFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
