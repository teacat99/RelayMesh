//go:build linux

package guiwake

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// systemProcSource 返回本机的进程读取器（Linux：读 /proc）。
func systemProcSource() ProcSource {
	return &linuxProcs{root: "/proc", hz: 100, page: uint64(os.Getpagesize())}
}

// linuxProcs 从 /proc 读进程表。hz 是内核的 USER_HZ（Linux 上固定为 100），root 与 hz 可替换以便用夹具测试。
type linuxProcs struct {
	root string
	hz   int64
	page uint64
}

// maxCmdlineBytes 是读一个进程命令行的上限：我们只找一个开关，超长的命令行读到这里为止。
const maxCmdlineBytes = 64 << 10

func (l *linuxProcs) List(ctx context.Context) ([]RawProc, error) {
	boot, err := readBootTime(filepath.Join(l.root, "stat"))
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(l.root)
	if err != nil {
		return nil, err
	}
	out := make([]RawProc, 0, len(entries))
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(l.root, e.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue // 读的时候进程刚好退出，或者没有权限：跳过
		}
		st, ok := parseLinuxStat(string(raw))
		if !ok {
			continue
		}
		p := RawProc{
			PID: pid, PPID: st.ppid,
			Start: boot.Add(time.Duration(st.start) * time.Second / time.Duration(l.hz)),
			CPU:   time.Duration(st.utime+st.stime) * time.Second / time.Duration(l.hz),
			RSS:   uint64(max(st.rssPages, 0)) * l.page,
		}
		p.DebugPort = readDebugPort(filepath.Join(dir, "cmdline"))
		out = append(out, p)
	}
	return out, nil
}

// readDebugPort 读 cmdline 并只取出调试端口；其余内容读完即丢。cmdline 通常以 NUL 分隔各个参数；
// Chromium 系的进程会把它改写成一个以空格连接的参数，两种写法都认。
func readDebugPort(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxCmdlineBytes))
	if err != nil || len(data) == 0 {
		return 0
	}
	if !bytes.Contains(data, []byte(debugPortFlag)) {
		return 0
	}
	if n := parseDebugPort(strings.Split(string(data), "\x00")); n > 0 {
		return n
	}
	// Chromium 系（Chrome、Electron 的主进程与它的子进程）会改写自己的 argv：整条命令行变成一个以空格连接的参数
	// （只在末尾留一个 NUL），按 NUL 切开读不到开关。把 NUL 也当作空白，按「整条命令行文本」再找一遍。
	return portFromCommandLine(strings.ReplaceAll(string(data), "\x00", " "))
}

// readBootTime 从 /proc/stat 的 btime 行读开机时刻（Unix 秒）。
func readBootTime(path string) (time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "btime "); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}, err
			}
			return time.Unix(n, 0), nil
		}
	}
	if err := sc.Err(); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, errors.New("/proc/stat 里没有 btime")
}

// linuxStat 是 /proc/<pid>/stat 里用得到的几个字段。
type linuxStat struct {
	ppid     int
	utime    int64 // 时钟节拍
	stime    int64
	start    int64 // 开机后多少个时钟节拍时启动
	rssPages int64
}

// parseLinuxStat 解析 /proc/<pid>/stat 的一行。第二个字段是括号里的进程名，里面可以有空格与括号，
// 所以从最后一个右括号之后开始切字段：之后依次是 state(3) ppid(4) … utime(14) stime(15) … starttime(22) vsize(23) rss(24)。
func parseLinuxStat(line string) (linuxStat, bool) {
	i := strings.LastIndexByte(line, ')')
	if i < 0 {
		return linuxStat{}, false
	}
	// f[0] 是第 3 个字段，第 n 个字段在 f[n-3]；最后一个要用的是第 24 个（f[21]）
	f := strings.Fields(line[i+1:])
	if len(f) < 22 {
		return linuxStat{}, false
	}
	var v [5]int64
	for k, n := range [5]int{4, 14, 15, 22, 24} {
		x, err := strconv.ParseInt(f[n-3], 10, 64)
		if err != nil {
			return linuxStat{}, false
		}
		v[k] = x
	}
	return linuxStat{ppid: int(v[0]), utime: v[1], stime: v[2], start: v[3], rssPages: v[4]}, true
}
