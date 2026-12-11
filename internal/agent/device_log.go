package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// DeviceLogOptions 让这个 Agent 具备「设备日志读取」能力（#427 第二增量）：Hub 可以经这条 Agent 通道取回设备端持久日志的最近几行
// （termproto.LogRead）。目前只有 Android App 里的 Agent 给了这项选项——桌面主机的日志有系统自己的办法看，也不需要经 Hub。
//
// 是否真的允许完全由设备所有者在本机的开关文件（<DataDir>/device-log-share，内容为 on；App 的设置页写它）决定，默认关闭：
// 开关没开时 Hub 发来的任何 log_read 都只会得到 off；Hub 没有任何接口能改这个文件。每交出一次日志，Agent 在 <DataDir>/device-log-last
// 记下时间与来源，App 的设置页据此显示「Hub 最近一次读取」。nil 表示这个 Agent 不提供（握手里也不声明）。
type DeviceLogOptions struct {
	// DataDir 放开关文件与「最近一次读取」记录。
	DataDir string
	// Device 与 Agent 是两个来源的日志文件路径（termproto.LogSrcDevice / LogSrcAgent）；空表示这台设备不提供那个来源。两个都空等于不提供。
	Device, Agent string
	// Now 供测试注入（零值取 time.Now）。
	Now func() time.Time
}

const (
	deviceLogShareName = "device-log-share" // 开关文件；内容（去掉首尾空白）是 on 才算打开
	deviceLogLastName  = "device-log-last"  // 最近一次读取的记录（JSON：at 毫秒、src 来源）
	deviceLogShareOn   = "on"

	// deviceLogTailBytes 是每个日志文件最多读回的字节数（只读文件末尾）。设备端的日志文件本来就有大小上限（几百 KiB 再轮转），
	// 这是兜底：即使文件异常地大，一次请求也只读这么多。
	deviceLogTailBytes = 256 << 10
)

// DeviceLogSharePath 是设备所有者的开关文件的路径（外壳写它，Agent 只读）；DeviceLogLastPath 是「Hub 最近一次读取」记录的路径（Agent 写，外壳读）。
// 卸载时 --purge 会清掉它们（见 PurgeFiles）。
func DeviceLogSharePath(dataDir string) string { return filepath.Join(dataDir, deviceLogShareName) }
func DeviceLogLastPath(dataDir string) string  { return filepath.Join(dataDir, deviceLogLastName) }

// deviceLogWatchInterval 是检查开关文件有没有变化的间隔；变化后 Agent 重新握手，Hub 随即看到新的状态。
// 与 guiWakeWatchInterval 一样，它是测试会改写的包级变量，所以由调用方在启动协程之前取定。
var deviceLogWatchInterval = 5 * time.Second

// deviceLog 是 Agent 上设备日志能力的运行时（跟着 Agent，不是每条连接）。
type deviceLog struct {
	opts DeviceLogOptions
}

func newDeviceLog(o DeviceLogOptions) *deviceLog {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &deviceLog{opts: o}
}

// allowed 报告设备所有者此刻是否允许 Hub 读取：开关文件存在、是普通文件、内容是 on。每次请求都重读，不缓存。
func (d *deviceLog) allowed() bool {
	p := DeviceLogSharePath(d.opts.DataDir)
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 32))
	return strings.TrimSpace(string(b)) == deviceLogShareOn
}

// state 是握手里声明的状态。
func (d *deviceLog) state() string {
	if d.allowed() {
		return termproto.LogReadOn
	}
	return termproto.LogReadOff
}

// logReadGate 返回此刻握手里要声明的设备日志状态（空串 = 这个 Agent 不提供该能力）。声明与稍后监视变化用的是同一个值（在 connectOnce 里一次取定）。
func (a *Agent) logReadGate() string {
	if a.devlog == nil {
		return ""
	}
	return a.devlog.state()
}

// path 返回来源对应的日志文件路径；空串表示这台设备不提供该来源。
func (d *deviceLog) path(src string) string {
	switch src {
	case termproto.LogSrcDevice:
		return d.opts.Device
	case termproto.LogSrcAgent:
		return d.opts.Agent
	}
	return ""
}

// read 读取 m 指定来源最近的若干行：返回 (数据, "") 或 (零值, 拒绝原因)。调用方已经确认过开关是开着的。
func (d *deviceLog) read(m termproto.LogRead) (termproto.LogData, string) {
	src := m.Source()
	p := d.path(src)
	if p == "" {
		return termproto.LogData{}, termproto.LogDeniedUnsupported
	}
	want := m.Lines()
	lines, more, err := tailLines(p, want, deviceLogTailBytes)
	if err != nil {
		return termproto.LogData{}, termproto.LogDeniedError
	}
	// 刚轮转过的时候主文件很短：不够就从上一份（.1）补最近的几行。
	if len(lines) < want {
		if older, olderMore, err := tailLines(p+".1", want-len(lines), deviceLogTailBytes); err == nil && len(older) > 0 {
			lines = append(older, lines...)
			more = more || olderMore
		}
	}
	out := termproto.LogData{T: termproto.TLogData, Src: src, At: d.opts.Now().UnixMilli(), Truncated: more}
	out.Lines, out.Truncated = fitLogLines(lines, out.Truncated)
	return out, ""
}

// noteRead 在交出一次日志之后记下时间与来源（尽力而为：写不了不影响这次读取）。
func (d *deviceLog) noteRead(src string, at int64) {
	b, err := json.Marshal(struct {
		At  int64  `json:"at"`
		Src string `json:"src"`
	}{at, src})
	if err != nil {
		return
	}
	dir := d.opts.DataDir
	tmp, err := os.CreateTemp(dir, deviceLogLastName+".tmp-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(b, '\n'))
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(name, DeviceLogLastPath(dir)) != nil {
		_ = os.Remove(name)
	}
}

// fitLogLines 净化每一行（去控制字符、抹令牌样式的内容、丢掉净化后为空的行），再从最新的一行往回装，
// 直到序列化后的整帧快要超过 MaxLogDataBytes：Hub 对超过 MaxControlFrame 的帧会直接断开连接，所以放不下就丢最早的行并标截断。
func fitLogLines(lines []string, truncated bool) ([]string, bool) {
	clean := make([]string, 0, len(lines))
	for _, l := range lines {
		if l = termproto.SanitizeLogLine(l); l != "" {
			clean = append(clean, l)
		}
	}
	const envelope = 256 // 帧里除了行以外的部分（类型、req、来源、时间等）留足余量
	size := envelope
	keep := 0
	for i := len(clean) - 1; i >= 0; i-- {
		b, err := json.Marshal(clean[i])
		if err != nil {
			continue
		}
		if size+len(b)+1 > termproto.MaxLogDataBytes {
			truncated = true
			break
		}
		size += len(b) + 1
		keep++
	}
	return clean[len(clean)-keep:], truncated
}

// tailLines 读取文件末尾最多 maxBytes 字节里的最后 n 行（按时间从旧到新）。more 表示文件里比这些行更早的内容还有。
// 文件不存在不算错误（返回空）：设备日志在什么都没记过时本来就没有文件。
func tailLines(path string, n int, maxBytes int64) (lines []string, more bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !st.Mode().IsRegular() {
		return nil, false, errors.New("not a regular file")
	}
	start := int64(0)
	if st.Size() > maxBytes {
		start = st.Size() - maxBytes
	}
	buf := make([]byte, st.Size()-start)
	got, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	buf = buf[:got] // 读的当口文件被轮转缩短了也只取真正读到的部分
	if start > 0 {
		// 从文件中间开始读：第一行多半是半截，丢掉；更早的内容还有。
		more = true
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		} else {
			return nil, true, nil
		}
	}
	buf = bytes.TrimRight(buf, "\r\n")
	if len(buf) == 0 {
		return nil, more, nil
	}
	all := strings.Split(string(buf), "\n")
	if len(all) > n {
		all, more = all[len(all)-n:], true
	}
	for i := range all {
		all[i] = strings.TrimRight(all[i], "\r")
	}
	return all, more, nil
}

// watchValue 在连接期间盯着某个本地开关：read() 的值与握手时声明的 announced 不同就调用 changed 并返回（让 Agent 重新握手，
// Hub 随即看到新的状态）。真正动手之前每次请求仍会重读开关，这里只负责「提示」。
func watchValue(ctx context.Context, interval time.Duration, announced string, read func() string, changed func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if read() != announced {
				changed()
				return
			}
		}
	}
}
