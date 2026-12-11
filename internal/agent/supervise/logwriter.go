package supervise

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// DefaultLogMaxBytes 是单个日志文件的上限；超过后轮转为 <path>.1（只保留一代）。
// Agent 的日志很稀疏（连接 / 断开 / 重试），这个上限足够覆盖数周的持续故障，又不会悄悄占满磁盘（与 Agent 自己的 --log-file 同一个量级）。
const DefaultLogMaxBytes = 4 << 20

// logWriter 是按大小轮转的日志文件，并发安全：子进程的 stdout / stderr 与看护自己的事件都经它写入。
type logWriter struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func openLog(path string, max int64) (*logWriter, error) {
	if max <= 0 {
		max = DefaultLogMaxBytes
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	w := &logWriter{path: path, max: max}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *logWriter) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.f, w.size = f, st.Size()
	return nil
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.size > 0 && w.size+int64(len(p)) > w.max {
		_ = w.f.Close()
		_ = os.Remove(w.path + ".1")
		_ = os.Rename(w.path, w.path+".1")
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *logWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.f.Close()
}

// TailLines 返回日志文件最后 n 行（文件不存在返回空）。只从文件末尾往回读一段，日志再大也不会整个读进内存。
func TailLines(path string, n int) ([]string, error) {
	if n <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// 每行按平均 200 字节估，多读一倍；读不够再说（尾部的几行总是完整的）。
	const maxBack = 1 << 20
	back := int64(n) * 400
	if back > maxBack {
		back = maxBack
	}
	if back > st.Size() {
		back = st.Size()
	}
	if _, err := f.Seek(st.Size()-back, io.SeekStart); err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if back < st.Size() && len(lines) > 0 {
		lines = lines[1:] // 从文件中间开始读的，第一行多半是半截
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}
