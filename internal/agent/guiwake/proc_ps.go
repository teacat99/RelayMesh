package guiwake

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// psSource 通过 BSD 风格的 ps（macOS）读进程表。它不带构建标签：解析是纯函数，夹具测试在所有平台上都能跑；
// 只有「怎么调用 ps」（proc_darwin.go）才区分平台。
type psSource struct {
	run func(ctx context.Context) ([]byte, error) // 返回 ps -axww -o pid=,ppid=,etime=,time=,rss=,command= 的输出
	now func() time.Time
}

func (s psSource) List(ctx context.Context) ([]RawProc, error) {
	out, err := s.run(ctx)
	if err != nil {
		return nil, err
	}
	return parsePsOutput(string(out), s.now()), nil
}

// parsePsOutput 解析 ps 的输出，每行：进程号 父进程号 已运行时长(etime) 累计 CPU 时间(time) 常驻内存(KiB) 命令行……
// 命令行只用来取调试端口，之后丢弃；无法解析的行（表头、截断）跳过。
func parsePsOutput(out string, now time.Time) []RawProc {
	var procs []RawProc
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		etime, ok1 := parsePsDuration(f[2])
		cpu, ok2 := parsePsDuration(f[3])
		rss, err3 := strconv.ParseUint(f[4], 10, 64)
		if !ok1 || !ok2 || err3 != nil {
			continue
		}
		p := RawProc{PID: pid, PPID: ppid, CPU: cpu, RSS: rss << 10, Start: now.Add(-etime)}
		if len(f) > 5 {
			p.DebugPort = portFromCommandLine(strings.Join(f[5:], " "))
		}
		procs = append(procs, p)
	}
	return procs
}

// parsePsDuration 解析 ps 的时长写法：[[天-]时:]分:秒[.百分秒]，也接受只有「秒」或「分:秒」。
func parsePsDuration(s string) (time.Duration, bool) {
	if s == "" {
		return 0, false
	}
	var days int64
	if d, rest, ok := strings.Cut(s, "-"); ok {
		n, err := strconv.ParseInt(d, 10, 64)
		if err != nil || n < 0 {
			return 0, false
		}
		days, s = n, rest
	}
	parts := strings.Split(s, ":")
	if len(parts) < 1 || len(parts) > 3 {
		return 0, false
	}
	var total time.Duration
	for i, p := range parts {
		last := i == len(parts)-1
		if last {
			sec, err := strconv.ParseFloat(p, 64)
			if err != nil || sec < 0 {
				return 0, false
			}
			total += time.Duration(sec * float64(time.Second))
			continue
		}
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return 0, false
		}
		// 倒数第二个是分，再前一个是时
		if i == len(parts)-2 {
			total += time.Duration(n) * time.Minute
		} else {
			total += time.Duration(n) * time.Hour
		}
	}
	return total + time.Duration(days)*24*time.Hour, true
}
