package agentrev

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// 「升级级别」登记表（#301）。
//
// 代码指纹只回答「Agent 一侧的代码有没有变」，回答不了「这一变对这台主机有没有必要升」：别的系统的代码、注释与排版、
// 只改了测试辅助、指纹覆盖范围的调整，都会让所有主机的指纹对不上，主机卡片就亮「可升级」——可这台主机的行为一点没变。
//
// 登记表补上这一半：源码里维护一张表（history.json），每一行 = 一个代码指纹 + 这次改动要让哪些系统升级 + 一句话说明。
// 某个系统的「级别」= 表里到这一行为止、对它生效的行数。主机的指纹和服务端自带那批的指纹都在表里时，Hub 比的是级别：
// 只有后者的级别更高才算「可升级」，悬停里能写出「升级后得到：…」；级别相同就是「代码有差异，已确认对这个系统无需升级」。
// 表里查不到的指纹（太老的 Agent、没登记的开发构建）仍按指纹 / 版本号判断，行为与引入登记表之前一样。
//
// 防遗忘：history_test.go 要求「当前源码的指纹必须已登记」，所以每次改动 Agent 一侧的代码（会让指纹变化）都必须明确选一次——
// 所有系统要升 / 只某些系统要升 / 无需升级（注释、测试、别的系统）。命令：go run ./cmd/agentrev record --bump … --note …
//
// 登记表只追加、不改写已登记的行：级别是按行数累计的，改写历史会让已经在外面的主机算出另一个级别。
// 本文件与 history.json 都不在指纹目录里（Dirs 不含 internal/agentrev）：登记不会改变指纹，也就没有「登记了又变」的循环。

// 登记表里 bump 的取值：all（所有系统）、none（无需升级）或 windows / linux / darwin 的任意组合。
const (
	SystemAll     = "all"
	SystemNone    = "none"
	SystemWindows = "windows"
	SystemLinux   = "linux"
	SystemDarwin  = "darwin"
)

// HistoryFile 是登记表相对模块根的路径。
const HistoryFile = "internal/agentrev/history.json"

// MaxNoteRunes 是一行说明的字数上限：它会原样显示在主机卡片的悬停里。
const MaxNoteRunes = 160

//go:embed history.json
var embeddedHistory []byte

// Entry 是登记表的一行。
type Entry struct {
	// Rev 是这一行登记的代码指纹（Length 位小写十六进制）。
	Rev string `json:"rev"`
	// Bump 说明这次改动要让哪些系统升级：["all"]、["none"]，或 windows / linux / darwin 的组合。
	Bump []string `json:"bump"`
	// Note 是一句话说明：对要升级的系统，它是「升级后得到什么」；对无需升级的，它说明为什么无需升级。
	Note string `json:"note"`
	// At 是这次改动的日期（YYYY-MM-DD，可省略）。
	At string `json:"at,omitempty"`
}

// History 是解析并校验过的登记表。零值是一张空表。
type History struct {
	entries []Entry
	pos     map[string]int
}

var revFormat = regexp.MustCompile(`^[0-9a-f]{12}$`)

// IsKnownSystem 判断 s 是不是 bump 里能写的系统名（不含 all / none）。
func IsKnownSystem(s string) bool {
	switch s {
	case SystemWindows, SystemLinux, SystemDarwin:
		return true
	}
	return false
}

// NormalizeBump 校验并规范 bump：不能为空；all / none 必须单独出现；其余必须是已知系统且不重复；顺序固定为 windows、linux、darwin。
func NormalizeBump(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, errors.New("bump 不能为空：必须明确选一次（all / none / windows、linux、darwin 的组合）")
	}
	if len(in) == 1 && (in[0] == SystemAll || in[0] == SystemNone) {
		return []string{in[0]}, nil
	}
	seen := map[string]bool{}
	for _, s := range in {
		switch {
		case s == SystemAll || s == SystemNone:
			return nil, fmt.Errorf("bump 里的 %q 必须单独出现，不能和别的系统一起写", s)
		case !IsKnownSystem(s):
			return nil, fmt.Errorf("bump 里的 %q 不认识：只能是 all、none、windows、linux、darwin", s)
		case seen[s]:
			return nil, fmt.Errorf("bump 里的 %q 重复了", s)
		}
		seen[s] = true
	}
	var out []string
	for _, s := range []string{SystemWindows, SystemLinux, SystemDarwin} {
		if seen[s] {
			out = append(out, s)
		}
	}
	return out, nil
}

// ParseBump 把「windows,linux」这样的命令行写法拆成 bump（逗号分隔，忽略空白与大小写）。
func ParseBump(s string) ([]string, error) {
	var parts []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			parts = append(parts, p)
		}
	}
	return NormalizeBump(parts)
}

// validate 校验一行（不检查重复）并返回规范后的副本。
func (e Entry) validate() (Entry, error) {
	if !revFormat.MatchString(e.Rev) {
		return Entry{}, fmt.Errorf("指纹 %q 不合规：应是 %d 位小写十六进制", e.Rev, Length)
	}
	bump, err := NormalizeBump(e.Bump)
	if err != nil {
		return Entry{}, fmt.Errorf("指纹 %s：%w", e.Rev, err)
	}
	note := strings.TrimSpace(e.Note)
	switch {
	case note == "":
		return Entry{}, fmt.Errorf("指纹 %s：说明不能为空（要让人看得懂这次改动为什么要 / 不要升级）", e.Rev)
	case !utf8.ValidString(note):
		return Entry{}, fmt.Errorf("指纹 %s：说明不是合法的 UTF-8", e.Rev)
	case utf8.RuneCountInString(note) > MaxNoteRunes:
		return Entry{}, fmt.Errorf("指纹 %s：说明超过 %d 个字（它会原样显示在主机卡片的悬停里，请写短一点）", e.Rev, MaxNoteRunes)
	}
	for _, r := range note {
		if unicode.IsControl(r) {
			return Entry{}, fmt.Errorf("指纹 %s：说明里不能有换行或控制字符", e.Rev)
		}
	}
	if e.At != "" {
		if _, err := time.Parse("2006-01-02", e.At); err != nil {
			return Entry{}, fmt.Errorf("指纹 %s：日期 %q 不是 YYYY-MM-DD", e.Rev, e.At)
		}
	}
	return Entry{Rev: e.Rev, Bump: bump, Note: note, At: e.At}, nil
}

// Applies 说明这一行对 goos 这个系统是否要升级。goos 不认识（空或 freebsd 之类）时按最保守的算：只要这一行不是 none 就算要升级，
// 宁可多提醒一次，也不要让一台说不清系统的主机漏掉升级。
func (e Entry) Applies(goos string) bool {
	if len(e.Bump) == 0 || e.Bump[0] == SystemNone {
		return false
	}
	if e.Bump[0] == SystemAll || !IsKnownSystem(goos) {
		return true
	}
	for _, s := range e.Bump {
		if s == goos {
			return true
		}
	}
	return false
}

type historyFile struct {
	Entries []Entry `json:"entries"`
}

// ParseHistory 解析并校验登记表：每一行合规、指纹不重复。空表合法（Hub 会回退到只比指纹 / 版本号）。
func ParseHistory(data []byte) (*History, error) {
	var f historyFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("agentrev: 登记表不是合法的 JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("agentrev: 登记表在 JSON 对象之后还有多余内容")
	}
	h := &History{pos: map[string]int{}}
	for i, e := range f.Entries {
		if err := h.add(e); err != nil {
			return nil, fmt.Errorf("agentrev: 登记表第 %d 行：%w", i+1, err)
		}
	}
	return h, nil
}

// LoadEmbedded 解析编进二进制的登记表（Hub 用它判断主机要不要升级）。
func LoadEmbedded() (*History, error) { return ParseHistory(embeddedHistory) }

// LoadHistoryFile 读取并解析磁盘上的登记表。
func LoadHistoryFile(path string) (*History, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("agentrev: 读取登记表失败: %w", err)
	}
	return ParseHistory(data)
}

func (h *History) add(e Entry) error {
	v, err := e.validate()
	if err != nil {
		return err
	}
	if h.pos == nil {
		h.pos = map[string]int{}
	}
	if i, dup := h.pos[v.Rev]; dup {
		return fmt.Errorf("指纹 %s 已经登记过（第 %d 行）：登记表只追加、不改写已登记的行", v.Rev, i+1)
	}
	h.pos[v.Rev] = len(h.entries)
	h.entries = append(h.entries, v)
	return nil
}

// Append 把一行登记到表的末尾（校验与解析时相同）；指纹已登记会报错。
func (h *History) Append(e Entry) error { return h.add(e) }

// Len 是已登记的行数。
func (h *History) Len() int {
	if h == nil {
		return 0
	}
	return len(h.entries)
}

// Entries 返回全部行的副本（按登记顺序，旧的在前）。
func (h *History) Entries() []Entry {
	if h == nil {
		return nil
	}
	out := make([]Entry, len(h.entries))
	for i, e := range h.entries {
		out[i] = Entry{Rev: e.Rev, Bump: append([]string(nil), e.Bump...), Note: e.Note, At: e.At}
	}
	return out
}

// Index 返回指纹在表里的位置（从 0 起）；没登记返回 false。
func (h *History) Index(rev string) (int, bool) {
	if h == nil {
		return 0, false
	}
	i, ok := h.pos[rev]
	return i, ok
}

// Has 说明指纹是否已登记。
func (h *History) Has(rev string) bool {
	_, ok := h.Index(rev)
	return ok
}

// Last 返回最后一行（空表返回 false）。
func (h *History) Last() (Entry, bool) {
	if h.Len() == 0 {
		return Entry{}, false
	}
	return h.entries[len(h.entries)-1], true
}

// Level 是 goos 这个系统在 rev 这一行的级别：表里到这一行为止、对它生效的行数。指纹没登记返回 false。
func (h *History) Level(goos, rev string) (int, bool) {
	i, ok := h.Index(rev)
	if !ok {
		return 0, false
	}
	n := 0
	for _, e := range h.entries[:i+1] {
		if e.Applies(goos) {
			n++
		}
	}
	return n, true
}

// Span 是从一个指纹走到另一个指纹之间、登记表里的那几行。
type Span struct {
	// Forward 为 true 表示 to 在表里排在 from 之后（from → to 是升级的方向）；
	// false 表示两者是同一行，或 to 排在 from 之前（主机比服务端自带的更新，例如服务端回退过）。
	Forward bool
	// Gains 是 (from, to] 里对这个系统要升级的行（旧的在前）：升级之后得到的东西。
	Gains []Entry
	// Skipped 是 (from, to] 里对这个系统无需升级的行（旧的在前）。
	Skipped []Entry
}

// NeedsUpgrade 说明按级别算这个系统是否需要升级：升级方向上，至少有一行对它生效。
func (s Span) NeedsUpgrade() bool { return s.Forward && len(s.Gains) > 0 }

// Between 算 goos 这个系统从 from 走到 to 要经过的行。任何一边没登记返回 false（调用方必须回退到只比指纹 / 版本号）。
func (h *History) Between(goos, from, to string) (Span, bool) {
	i, okFrom := h.Index(from)
	j, okTo := h.Index(to)
	if !okFrom || !okTo {
		return Span{}, false
	}
	if j <= i {
		return Span{}, true
	}
	span := Span{Forward: true}
	for _, e := range h.entries[i+1 : j+1] {
		if e.Applies(goos) {
			span.Gains = append(span.Gains, e)
		} else {
			span.Skipped = append(span.Skipped, e)
		}
	}
	return span, true
}

// Marshal 输出规范的 JSON：一行一条，追加一行只会在 diff 里多一行。
func (h *History) Marshal() []byte {
	var b bytes.Buffer
	b.WriteString("{\n  \"entries\": [")
	if h.Len() > 0 {
		b.WriteString("\n")
	}
	for i, e := range h.entries {
		var line bytes.Buffer
		enc := json.NewEncoder(&line)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(e); err != nil {
			// Entry 只含字符串与字符串数组，编码不会失败；真失败了宁可 panic 也不要写出半截登记表。
			panic("agentrev: 编码登记表失败: " + err.Error())
		}
		b.WriteString("    ")
		b.Write(bytes.TrimRight(line.Bytes(), "\n"))
		if i < len(h.entries)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	if h.Len() > 0 {
		b.WriteString("  ")
	}
	b.WriteString("]\n}\n")
	return b.Bytes()
}

// WriteFile 把登记表原子地写到 path（先写临时文件再改名，写到一半不会留下损坏的表）。
func (h *History) WriteFile(path string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".history-*.json")
	if err != nil {
		return fmt.Errorf("agentrev: 写登记表失败: %w", err)
	}
	name := tmp.Name()
	_, werr := tmp.Write(h.Marshal())
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		return fmt.Errorf("agentrev: 写登记表失败: %w", errors.Join(werr, cerr))
	}
	if err := os.Chmod(name, 0o644); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("agentrev: 写登记表失败: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("agentrev: 写登记表失败: %w", err)
	}
	return nil
}

var (
	macOSWord  = regexp.MustCompile(`\b(macos|mac os x?|os x|darwin)\b`)
	winWord    = regexp.MustCompile(`\bwindows\b`)
	otherUnixy = regexp.MustCompile(`bsd|solaris|illumos|\baix\b`)
)

// GOOSFromPlatform 从 Agent 握手里的平台名（「linux-amd64」这样的 GOOS-GOARCH）取出系统；不认识返回空串。
func GOOSFromPlatform(plat string) string {
	goos, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(plat)), "-")
	if IsKnownSystem(goos) {
		return goos
	}
	return ""
}

// GOOSFromDescription 从主机上报的系统描述推出系统；不认识返回空串。
//
// Agent 握手里的 os 是给人看的描述，不是 GOOS：Linux 上是 /etc/os-release 的 PRETTY_NAME（「Ubuntu 24.04.2 LTS」、
// 「Debian GNU/Linux 12 (bookworm)」），macOS 是「macOS 14.5」，Windows 是「windows」。已经装好的旧 Agent 不会再多报一个 GOOS，
// 所以只能从描述归一。规则与前端 hostGOOS（frontend/src/lib/terminal/upgrade.ts）一致：认出 Windows / macOS 的写法，
// 单个词又不是这三种的（freebsd 之类）视为不认识，其余描述（多个词的发行版名）按 Linux。
func GOOSFromDescription(desc string) string {
	s := strings.ToLower(strings.TrimSpace(desc))
	switch {
	case s == "":
		return ""
	case IsKnownSystem(s):
		return s
	case winWord.MatchString(s):
		return SystemWindows
	case macOSWord.MatchString(s):
		return SystemDarwin
	case !strings.ContainsFunc(s, unicode.IsSpace):
		return ""
	case otherUnixy.MatchString(s):
		return ""
	}
	return SystemLinux
}
