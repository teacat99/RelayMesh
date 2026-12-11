package mobile

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"
)

// 日志环的容量与单行上限：界面只需要「最近发生了什么」，不能因为 Agent 一直在重试就无限长大。
const (
	ringLines   = 200
	maxLineSize = 2048
)

// ring 是固定容量的日志环：实现 io.Writer，按行切分，只保留最近 ringLines 行，每行最多 maxLineSize 字节。
// 同时可选地把原始输出同步写进一个文件（见 openLogFile）；文件写失败不影响运行。
type ring struct {
	mu      sync.Mutex
	lines   []string
	partial []byte
	file    io.Writer
	// total 是到目前为止完整推入过的行数（只增不减，不含尚未换行的残片）：lines 里最后一行的序号是 total-1。
	// 给 Since 用——特权 exec 入口要把「上次之后新增的行」流式发给 App，而日志环只留最近 ringLines 行。
	total uint64
}

func newRing(file io.Writer) *ring { return &ring{file: file} }

// Write 把 p 追加进日志环；永远不返回错误（日志不应让 Agent 的运行失败）。
func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		if _, err := r.file.Write(p); err != nil {
			r.file = nil // 写失败（磁盘满等）就不再写文件，日志环照常工作
		}
	}
	data := make([]byte, 0, len(r.partial)+len(p))
	data = append(data, r.partial...)
	data = append(data, p...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		r.push(string(data[:i]))
		data = data[i+1:]
	}
	// 没有换行的残片最多留 maxLineSize 字节：Agent 一直不换行也不会无限增长。
	if len(data) > maxLineSize {
		data = data[:maxLineSize]
	}
	r.partial = append(r.partial[:0], data...)
	return len(p), nil
}

func (r *ring) push(line string) {
	line = strings.TrimRight(line, "\r")
	if len(line) > maxLineSize {
		line = strings.ToValidUTF8(line[:maxLineSize], "") + "…"
	}
	if len(r.lines) >= ringLines {
		copy(r.lines, r.lines[1:])
		r.lines = r.lines[:ringLines-1]
	}
	r.lines = append(r.lines, line)
	r.total++
}

// Since 返回序号 >= seq 的完整行（旧的在前）与下一次该传的序号 next；seq 之前的行已经被日志环挤掉时，
// dropped 是被挤掉、从未返回过的行数。seq 超过 total（调用方传了未来的序号）按 total 处理：什么也不返回。
// 尚未换行的残片不在其中（它还不是一行，换行之后才会出现，序号不会错位）。
func (r *ring) Since(seq uint64) (lines []string, next uint64, dropped uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	first := r.total - uint64(len(r.lines)) // lines[0] 的序号
	if seq > r.total {
		seq = r.total
	}
	if seq < first {
		dropped = first - seq
		seq = first
	}
	lines = append([]string(nil), r.lines[seq-first:]...)
	return lines, r.total, dropped
}

// Tail 返回最近 n 行（n <= 0 或超过已有行数时返回全部），旧的在前；尚未换行的残片作为最后一行。
func (r *ring) Tail(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.lines...)
	if len(r.partial) > 0 {
		out = append(out, strings.ToValidUTF8(string(r.partial), ""))
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// Last 返回最近一条非空日志（没有则空串）。
func (r *ring) Last() string {
	lines := r.Tail(0)
	for i := len(lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(lines[i]); s != "" {
			return s
		}
	}
	return ""
}

// logFileMax 是 agent.log 的大小上限：启动时超过它就把旧文件改名为 .1（覆盖更旧的），再开一个新文件。
const logFileMax = 256 << 10

// openLogFile 打开（必要时轮转）日志文件，追加写。path 为空返回 nil。出错也返回 nil：没有文件日志不影响运行。
func openLogFile(path string) *os.File {
	if path == "" {
		return nil
	}
	if st, err := os.Stat(path); err == nil && st.Size() > logFileMax {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil
	}
	return f
}
