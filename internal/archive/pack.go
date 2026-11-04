package archive

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"strings"
	"time"
)

// zipEntryTime 是压缩包里每个文件的修改时间：固定值，保证同样的内容得到同样的字节（导出时刻只写在 manifest.json 里）。
var zipEntryTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// FileEntry 是 manifest.json 里的一个文件：路径、内容的 SHA-256、字节数、记录数（jsonl 才有）。
type FileEntry struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
	Records int    `json:"records,omitempty"`
	Kind    string `json:"kind"`
	// Subject 与 Op 只在增量包里出现。Subject 是这个文件属于哪个群 / 工作流（文件名只是个主干，不能反推编号）；
	// Op 为 "replace" 表示这个文件要整份替换基线里的同一主体的文件，而不是在它后面追加 / 按键合并。
	Subject string `json:"subject,omitempty"`
	Op      string `json:"op,omitempty"`
}

// OpReplace 是 FileEntry.Op 的取值：整份替换。
const OpReplace = "replace"

// 文件的种类，写进 manifest 方便按类过滤。
const (
	KindData     = "data"     // jsonl 数据文件：机器读的权威内容
	KindMarkdown = "markdown" // 给人读的渲染
	KindDoc      = "doc"      // docs/ 下的项目文档
	KindReadme   = "readme"
)

// zipHeader 是所有文件共用的文件头：压缩方式与修改时间都固定，同样的内容得到同样的字节。
func zipHeader(name string) *zip.FileHeader {
	return &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: zipEntryTime}
}

// entry 是正在写入的一个压缩包文件：边写边算 SHA-256 与字节数。
type entry struct {
	w       io.Writer
	h       hash.Hash
	n       int64
	records int
	buf     bytes.Buffer
	enc     *json.Encoder
}

func newEntry(w io.Writer) *entry {
	e := &entry{w: w, h: sha256.New()}
	e.enc = json.NewEncoder(&e.buf)
	e.enc.SetEscapeHTML(false)
	return e
}

func (e *entry) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	e.h.Write(p[:n])
	e.n += int64(n)
	return n, err
}

func (e *entry) writeString(s string) error {
	_, err := io.WriteString(e, s)
	return err
}

func (e *entry) printf(format string, a ...any) error {
	_, err := fmt.Fprintf(e, format, a...)
	return err
}

// jsonLine 写一行 jsonl（json.Encoder 自带结尾换行），记录数加一。
func (e *entry) jsonLine(v any) error {
	e.buf.Reset()
	if err := e.enc.Encode(v); err != nil {
		return err
	}
	e.records++
	_, err := e.Write(e.buf.Bytes())
	return err
}

// writeLine 写一行已经编码好的 jsonl（必须带结尾换行），记录数加一。字节与 jsonLine 写同一条记录时完全相同。
func (e *entry) writeLine(line []byte) error {
	e.records++
	_, err := e.Write(line)
	return err
}

// encodeLine 把一条记录编成一行 jsonl（带结尾换行），编码设置与 entry.jsonLine 相同：同一条记录两条路径得到同样的字节。
func encodeLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// packer 把一个个文件顺序写进 zip，并记下它们的校验信息。
type packer struct {
	zw    *zip.Writer
	files []FileEntry
	seen  map[string]bool
}

func newPacker(w io.Writer) *packer {
	return &packer{zw: zip.NewWriter(w), seen: map[string]bool{}}
}

var errBadName = errors.New("archive: 非法的压缩包内路径")

// cleanZipName 校验压缩包内的路径：相对、不含 ..、不含反斜杠与 NUL，不是目录。
func cleanZipName(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\\\x00") || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("%w: %q", errBadName, name)
	}
	c := path.Clean(name)
	if c != name || c == "." || c == ".." || strings.HasPrefix(c, "../") || strings.HasSuffix(name, "/") {
		return "", fmt.Errorf("%w: %q", errBadName, name)
	}
	return c, nil
}

// fileMeta 是只有增量包才有的文件登记信息（见 FileEntry.Subject / Op）。
type fileMeta struct {
	Subject string
	Op      string
}

// add 写一个文件：fn 往 entry 里写内容；写完登记它的 SHA-256 与大小。
func (p *packer) add(name, kind string, fn func(e *entry) error) error {
	return p.addMeta(name, kind, fileMeta{}, fn)
}

func (p *packer) addMeta(name, kind string, meta fileMeta, fn func(e *entry) error) error {
	name, err := cleanZipName(name)
	if err != nil {
		return err
	}
	if p.seen[strings.ToLower(name)] {
		return fmt.Errorf("archive: 压缩包内路径重复：%q", name)
	}
	p.seen[strings.ToLower(name)] = true
	fw, err := p.zw.CreateHeader(zipHeader(name))
	if err != nil {
		return err
	}
	e := newEntry(fw)
	if err := fn(e); err != nil {
		return err
	}
	p.files = append(p.files, FileEntry{
		Path: name, SHA256: hex.EncodeToString(e.h.Sum(nil)), Bytes: e.n, Records: e.records, Kind: kind,
		Subject: meta.Subject, Op: meta.Op,
	})
	return nil
}

// addRaw 写一个已经在内存里的文件。
func (p *packer) addRaw(name, kind string, content []byte) error {
	return p.add(name, kind, func(e *entry) error {
		_, err := e.Write(content)
		return err
	})
}

func (p *packer) close() error { return p.zw.Close() }

// namer 把群 / 工作流编号变成压缩包里的文件名主干：只留 [A-Za-z0-9._-]，其余字符换成 -（grp:3d18931d → grp-3d18931d）。
// 两个不同编号落到同一个名字时（不区分大小写），后来的在结尾补上自己编号 SHA-256 的前 8 位；
// 调用方按编号升序依次取名，所以同样的输入总得到同样的文件名。
// SafeStem 把任意标识（工作流编号等）变成可以当目录名 / 文件名主干的一段，不依赖任何已分配的状态：
// 不安全的字符换成 -，只要发生过替换或被截断，就附上原值哈希的前 8 位——所以不同的输入不会得到同一个结果，
// 同一个输入永远得到同一个结果。
func SafeStem(id string) string {
	var b strings.Builder
	changed := false
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
			changed = true
		}
	}
	s := b.String()
	if t := strings.Trim(s, "."); t != s {
		s, changed = t, true
	}
	if s == "" {
		s, changed = "item", true
	}
	if len(s) > 80 {
		s, changed = s[:80], true
	}
	if changed {
		sum := sha256.Sum256([]byte(id))
		s += "-" + hex.EncodeToString(sum[:])[:8]
	}
	return s
}

type namer struct {
	used map[string]string // 小写主干 → 占用它的编号
}

func newNamer() *namer { return &namer{used: map[string]string{}} }

func (n *namer) stem(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), ".")
	if s == "" {
		s = "item"
	}
	if len(s) > 80 {
		s = s[:80]
	}
	if owner, taken := n.used[strings.ToLower(s)]; taken && owner != id {
		sum := sha256.Sum256([]byte(id))
		s += "-" + hex.EncodeToString(sum[:])[:8]
	}
	n.used[strings.ToLower(s)] = id
	return s
}
