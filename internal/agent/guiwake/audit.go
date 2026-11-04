package guiwake

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 本机审计日志：每次动作一行，只记长度与指纹，不记文字内容、不记会话标题。
// 超过 1 MiB 时把旧文件改名为 gui-wake.log.1（覆盖上一份）再重新开始。

const (
	auditFileName = "gui-wake.log"
	auditMaxBytes = 1 << 20
)

type auditLog struct {
	mu   sync.Mutex
	path string
}

func newAuditLog(dataDir string) *auditLog {
	if dataDir == "" {
		return &auditLog{} // 没有数据目录就不写任何文件（绝不落到当前目录里）
	}
	return &auditLog{path: filepath.Join(dataDir, auditFileName)}
}

type auditEntry struct {
	At      time.Time
	Idem    string
	Op      string
	Conv    string
	Text    string // 只取长度与指纹
	Outcome string
	Code    string
	Ms      int64
}

// shortConv 只留会话编号的前 8 位；非 UUID 形态的内容一律写成 -。
func shortConv(conv string) string {
	if len(conv) >= 8 && validToken(conv[:8]) {
		return conv[:8]
	}
	return "-"
}

func validToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c == '-') {
			return false
		}
	}
	return s != ""
}

func tokenOr(s, def string) string {
	if s == "" {
		return def
	}
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < 40; i++ {
		c := s[i]
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return def
	}
	return b.String()
}

// AuditPath 是审计日志的路径（供命令行告诉所有者去哪里看）。
func AuditPath(dataDir string) string { return filepath.Join(dataDir, auditFileName) }

const (
	// recentAuditTail 是 RecentAudit 最多从文件末尾读多少字节；maxAuditLineRunes 是展示时每行的字符数上限。
	recentAuditTail   = 64 << 10
	maxAuditLineRunes = 300
)

// RecentAudit 返回审计日志（gui-wake.log）的最后 n 行，供 `gui-wake status` 展示给主机所有者。
// 文件不存在、不是普通文件或读不了都返回空：这只是一个看日志的便利，不影响任何动作。
// 只读文件末尾至多 recentAuditTail 字节；每一行去掉控制字符并截断（日志是我们自己写的，但展示前不信任它）。
func RecentAudit(dataDir string, n int) []string {
	if dataDir == "" || n <= 0 {
		return nil
	}
	path := filepath.Join(dataDir, auditFileName)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	off := int64(0)
	if st.Size() > recentAuditTail {
		off = st.Size() - recentAuditTail
	}
	data, err := io.ReadAll(io.NewSectionReader(f, off, recentAuditTail))
	if err != nil {
		return nil
	}
	text := string(data)
	if off > 0 { // 从文件中间开始读：第一行是半截，丢掉
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		} else {
			return nil
		}
	}
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if l = displayLine(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// displayLine 去掉控制字符与非法 UTF-8，并截断到 maxAuditLineRunes 个字符。
func displayLine(s string) string {
	var b strings.Builder
	runes := 0
	for _, r := range s {
		if runes >= maxAuditLineRunes {
			break
		}
		if r == utf8.RuneError || r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			continue
		}
		b.WriteRune(r)
		runes++
	}
	return strings.TrimSpace(b.String())
}

func (a *auditLog) write(e auditEntry) error {
	if a.path == "" {
		return errors.New("数据目录为空：不写审计日志")
	}
	sum := sha256.Sum256([]byte(e.Text))
	line := fmt.Sprintf("%s idem=%s op=%s conv=%s text_len=%d text_sha=%s outcome=%s code=%s ms=%d\n",
		e.At.UTC().Format(time.RFC3339), tokenOr(e.Idem, "-"), tokenOr(e.Op, "-"), shortConv(e.Conv),
		utf8.RuneCountInString(e.Text), hex.EncodeToString(sum[:])[:8],
		tokenOr(e.Outcome, "-"), tokenOr(e.Code, "-"), e.Ms)

	a.mu.Lock()
	defer a.mu.Unlock()
	if st, err := os.Stat(a.path); err == nil && st.Size() >= auditMaxBytes {
		_ = os.Remove(a.path + ".1")
		_ = os.Rename(a.path, a.path+".1")
	}
	f, err := os.OpenFile(a.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(line)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}
