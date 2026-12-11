package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// fakeHost 搭一个可控的探测器：命令输出、文件内容、开机时长都由测试给定。
type fakeHost struct {
	state   string            // systemctl is-system-running 的输出
	jobs    string            // systemctl list-jobs 的输出
	files   map[string]string // 路径 -> 内容
	uptime  time.Duration
	now     time.Time
	cmdFail bool // systemctl 整个跑不起来
}

func (f *fakeHost) probe() *HostProbe {
	return &HostProbe{
		GOOS:    "linux",
		Systemd: true,
		ReadFile: func(path string) ([]byte, error) {
			if s, ok := f.files[path]; ok {
				return []byte(s), nil
			}
			return nil, os.ErrNotExist
		},
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			if f.cmdFail {
				return "", errors.New("exec: systemctl: not found")
			}
			if name != "systemctl" || len(args) == 0 {
				return "", fmt.Errorf("unexpected command %s %v", name, args)
			}
			switch args[0] {
			case "is-system-running":
				if f.state != "running" {
					return f.state + "\n", errors.New("exit status 1")
				}
				return f.state + "\n", nil
			case "list-jobs":
				return f.jobs, nil
			}
			return "", fmt.Errorf("unexpected systemctl %v", args)
		},
		Uptime: func() (time.Duration, bool) { return f.uptime, true },
		Now:    func() time.Time { return f.now },
	}
}

func healthyHost() *fakeHost {
	return &fakeHost{
		state:  "running",
		jobs:   "No jobs running.\n",
		files:  map[string]string{},
		uptime: 5 * 24 * time.Hour,
		now:    time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC),
	}
}

func kinds(sigs []HostSignal) string {
	var ks []string
	for _, s := range sigs {
		ks = append(ks, s.Kind)
	}
	return strings.Join(ks, ",")
}

func TestHostProbeHealthyHostHasNoSignals(t *testing.T) {
	f := healthyHost()
	if sigs := f.probe().Signals(context.Background()); len(sigs) != 0 {
		t.Fatalf("健康主机不应有顺延理由: %+v", sigs)
	}
	if _, busy := f.probe().Busy(context.Background()); busy {
		t.Fatal("Busy 应当为 false")
	}
}

func TestHostProbeStoppingMeansShuttingDown(t *testing.T) {
	f := healthyHost()
	f.state = "stopping"
	sigs := f.probe().Signals(context.Background())
	if kinds(sigs) != HostShuttingDown {
		t.Fatalf("signals = %s，想要 %s", kinds(sigs), HostShuttingDown)
	}
	if !strings.Contains(sigs[0].Detail, "stopping") {
		t.Fatalf("说明里应当带上 systemd 状态: %q", sigs[0].Detail)
	}
}

func TestHostProbeStartingMeansJustBooted(t *testing.T) {
	f := healthyHost()
	f.state = "starting"
	if got := kinds(f.probe().Signals(context.Background())); got != HostJustBooted {
		t.Fatalf("signals = %s", got)
	}
	f.state = "degraded" // 降级运行是常态（有个无关单元失败），不是顺延理由
	if got := kinds(f.probe().Signals(context.Background())); got != "" {
		t.Fatalf("degraded 不应顺延: %s", got)
	}
}

func TestHostProbeScheduledShutdownHorizon(t *testing.T) {
	cases := []struct {
		name string
		file string
		want string
	}{
		{"五分钟后关机", "USEC=%d\nWARN_WALL=1\nMODE=poweroff\n", HostShutdownScheduled},
		{"三小时后关机不算", "USEC=%d\nMODE=reboot\n", ""},
		{"已过期的排程仍视为即将执行", "USEC=%d\nMODE=reboot\n", HostShutdownScheduled},
		{"读不出时间按近在眼前", "MODE=reboot\n", HostShutdownScheduled},
		{"时间写坏了按近在眼前", "USEC=not-a-number\nMODE=reboot\n", HostShutdownScheduled},
	}
	offsets := []time.Duration{5 * time.Minute, 3 * time.Hour, -1 * time.Minute, 0, 0}
	for i, c := range cases {
		f := healthyHost()
		content := c.file
		if strings.Contains(content, "%d") {
			content = fmt.Sprintf(content, f.now.Add(offsets[i]).UnixMicro())
		}
		f.files["/run/systemd/shutdown/scheduled"] = content
		got := kinds(f.probe().Signals(context.Background()))
		if got != c.want {
			t.Errorf("%s: signals = %q，想要 %q", c.name, got, c.want)
		}
	}
}

func TestHostProbeScheduledShutdownDetailMentionsModeAndWait(t *testing.T) {
	f := healthyHost()
	f.files["/run/systemd/shutdown/scheduled"] = fmt.Sprintf("USEC=%d\nMODE=reboot\n", f.now.Add(7*time.Minute).UnixMicro())
	sigs := f.probe().Signals(context.Background())
	if len(sigs) != 1 || !strings.Contains(sigs[0].Detail, "reboot") || !strings.Contains(sigs[0].Detail, "7m") {
		t.Fatalf("说明应当带上模式与剩余时间: %+v", sigs)
	}
}

func TestHostProbeShutdownJobs(t *testing.T) {
	for _, unit := range shutdownJobUnits {
		f := healthyHost()
		f.jobs = "  64 " + unit + " start waiting\n"
		if got := kinds(f.probe().Signals(context.Background())); got != HostShutdownJob {
			t.Errorf("%s: signals = %q", unit, got)
		}
	}
	f := healthyHost()
	f.jobs = "  12 sshd.service restart running\n"
	if got := kinds(f.probe().Signals(context.Background())); got != "" {
		t.Fatalf("普通重启作业不是关机: %q", got)
	}
}

func TestHostProbeUptimeBoundary(t *testing.T) {
	f := healthyHost()
	f.uptime = 9*time.Minute + 59*time.Second
	if got := kinds(f.probe().Signals(context.Background())); got != HostJustBooted {
		t.Fatalf("不满 10 分钟应顺延: %q", got)
	}
	f.uptime = 10 * time.Minute
	if got := kinds(f.probe().Signals(context.Background())); got != "" {
		t.Fatalf("满 10 分钟不再顺延: %q", got)
	}
	p := f.probe()
	p.MinUptime = time.Hour
	f.uptime = 30 * time.Minute
	if got := kinds(p.Signals(context.Background())); got != HostJustBooted {
		t.Fatalf("自定义最小开机时长应生效: %q", got)
	}
}

func TestHostProbeNonSystemdOnlyChecksUptime(t *testing.T) {
	f := healthyHost()
	f.state, f.cmdFail = "stopping", true
	f.files["/run/systemd/shutdown/scheduled"] = "MODE=reboot\n"
	p := f.probe()
	p.Systemd = false // OpenWrt 等没有 systemd 的系统：不去碰 systemctl 与排程文件
	if got := kinds(p.Signals(context.Background())); got != "" {
		t.Fatalf("没有 systemd 时不应有 systemd 信号: %q", got)
	}
	f.uptime = time.Minute
	if got := kinds(p.Signals(context.Background())); got != HostJustBooted {
		t.Fatalf("没有 systemd 时仍应看开机时长: %q", got)
	}
}

func TestHostProbeSystemctlMissingIsNotASignal(t *testing.T) {
	f := healthyHost()
	f.cmdFail = true
	if got := kinds(f.probe().Signals(context.Background())); got != "" {
		t.Fatalf("systemctl 跑不起来时不应凭空顺延: %q", got)
	}
}

func TestHostProbeSignalOrderMostUrgentFirst(t *testing.T) {
	f := healthyHost()
	f.state = "stopping"
	f.jobs = "1 reboot.target start waiting\n"
	f.files["/run/systemd/shutdown/scheduled"] = "MODE=reboot\n"
	f.uptime = time.Minute
	p := f.probe()
	p.RebootPending = func() (string, bool) { return "更新", true }
	got := kinds(p.Signals(context.Background()))
	want := strings.Join([]string{HostShuttingDown, HostShutdownScheduled, HostShutdownJob, HostRebootPending, HostJustBooted}, ",")
	if got != want {
		t.Fatalf("顺序 = %s\n想要    %s", got, want)
	}
	if s, ok := p.Busy(context.Background()); !ok || s.Kind != HostShuttingDown {
		t.Fatalf("Busy 应返回最紧迫的一条: %+v %v", s, ok)
	}
}

func TestHostProbeWindowsHooks(t *testing.T) {
	p := &HostProbe{
		GOOS:          "windows",
		ShuttingDown:  func() bool { return true },
		RebootPending: func() (string, bool) { return "Windows 更新需要重启", true },
		Uptime:        func() (time.Duration, bool) { return time.Hour, true },
	}
	sigs := p.Signals(context.Background())
	if kinds(sigs) != HostShuttingDown+","+HostRebootPending {
		t.Fatalf("signals = %s", kinds(sigs))
	}
	if !strings.Contains(sigs[1].Detail, "Windows 更新需要重启") {
		t.Fatalf("说明里应当带上原因: %q", sigs[1].Detail)
	}
}

func TestHostProbeNilIsSafe(t *testing.T) {
	var p *HostProbe
	if sigs := p.Signals(context.Background()); sigs != nil {
		t.Fatalf("nil 探测器应返回 nil: %+v", sigs)
	}
	if _, busy := p.Busy(context.Background()); busy {
		t.Fatal("nil 探测器不应顺延")
	}
	if p.BootID() != "" {
		t.Fatal("nil 探测器的开机标识应为空")
	}
}

func TestHostProbeDefaultUptimeLinux(t *testing.T) {
	p := &HostProbe{GOOS: "linux", ReadFile: func(path string) ([]byte, error) {
		if path == "/proc/uptime" {
			return []byte("12345.67 54321.00\n"), nil
		}
		return nil, os.ErrNotExist
	}}
	up, ok := p.defaultUptime()
	if !ok || up < 12345*time.Second || up > 12346*time.Second {
		t.Fatalf("uptime = %v %v", up, ok)
	}
	p.ReadFile = func(string) ([]byte, error) { return []byte("garbage"), nil }
	if _, ok := p.defaultUptime(); ok {
		t.Fatal("读不懂的内容不应被当成开机时长")
	}
}

func TestHostProbeDarwinBoottime(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	boot := now.Add(-3 * time.Minute).Unix()
	out := fmt.Sprintf("{ sec = %d, usec = 123456 } Tue Nov 10 11:57:00 2026\n", boot)
	p := &HostProbe{GOOS: "darwin", Now: func() time.Time { return now },
		Run: func(context.Context, string, ...string) (string, error) { return out, nil }}
	up, ok := p.defaultUptime()
	if !ok || up != 3*time.Minute {
		t.Fatalf("uptime = %v %v", up, ok)
	}
	for _, bad := range []string{"", "no sec here", "{ sec = abc, usec = 0 }", "{ sec = -5, usec = 0 }"} {
		if _, ok := parseDarwinBoottime(bad, now); ok {
			t.Errorf("%q 不应被解析成功", bad)
		}
	}
	// 开机时刻在「未来」（时钟被校正过）：不可信，不做判断。
	if _, ok := parseDarwinBoottime(fmt.Sprintf("{ sec = %d, usec = 0 }", now.Add(time.Hour).Unix()), now); ok {
		t.Error("开机时刻晚于现在不应被采信")
	}
}

func TestHostProbeBootID(t *testing.T) {
	p := &HostProbe{GOOS: "linux", ReadFile: func(path string) ([]byte, error) {
		if path == "/proc/sys/kernel/random/boot_id" {
			return []byte("abc-123\n"), nil
		}
		return nil, os.ErrNotExist
	}}
	if got := p.BootID(); got != "abc-123" {
		t.Fatalf("BootID = %q", got)
	}
	p.ReadFile = func(string) ([]byte, error) { return nil, os.ErrNotExist }
	if got := p.BootID(); got != "" {
		t.Fatalf("读不到时应为空: %q", got)
	}
	if got := (&HostProbe{GOOS: "windows"}).BootID(); got != "" {
		t.Fatalf("非 Linux 应为空: %q", got)
	}
}

func TestDefaultHostProbeRunsOnThisMachine(t *testing.T) {
	// 烟测：默认探测器能在本机跑完，不 panic、不卡住；结果取决于本机状态，所以不断言具体内容。
	p := DefaultHostProbe()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = p.Signals(ctx)
	_ = p.BootID()
}
