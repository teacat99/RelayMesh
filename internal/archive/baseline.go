package archive

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// 这个文件是「增量打包」（#272 阶段 2）的数据结构：基线摘要、记录的键、墓碑。
// 方案与不变量见 .cursor/planning/2026-10-26-272-stage2-incremental-plan.md。

// BaselineVersion 是基线摘要编码的版本。
const BaselineVersion = 1

// 基线里的「集合」：每个集合是一类按键合并的记录。会话按工作流分开，集合名是 sessions/<工作流编号>。
const (
	setWorkflows      = "workflows"
	setGroups         = "groups"
	setTasks          = "tasks"
	setTaskModules    = "task_modules"
	setConfirms       = "confirms"
	setInbox          = "inbox"
	setDocs           = "docs"
	setSessionsPrefix = "sessions/"
)

// 墓碑（tombstones.jsonl）里的 kind：被删除的是哪一类记录。
const (
	TombWorkflow   = "workflow"
	TombGroup      = "group"
	TombTask       = "task"
	TombTaskModule = "task_module"
	TombConfirm    = "confirm"
	TombInbox      = "inbox"
	TombSession    = "session"
	TombDoc        = "doc"
)

// TombstonesName 是增量包里删除清单的路径。
const TombstonesName = "tombstones.jsonl"

// Delta 里的类别名（清单 delta 的键）。
const (
	deltaWorkflows     = "workflows"
	deltaGroups        = "groups"
	deltaGroupMessages = "group_messages"
	deltaTasks         = "tasks"
	deltaTaskModules   = "task_modules"
	deltaConfirms      = "confirms"
	deltaInbox         = "inbox"
	deltaSessions      = "sessions"
	deltaDocs          = "docs"
)

// Key 是一条记录在它那一类里的身份。全是字符串（序号写成十进制），整体编成 JSON 数组，所以不会有分隔符歧义。
type Key []string

// String 是键的规范写法（基线里存的就是它）。
func (k Key) String() string {
	raw, _ := json.Marshal([]string(k)) // []string 不会编码失败
	return string(raw)
}

func parseKey(s string) (Key, error) {
	var k []string
	if err := json.Unmarshal([]byte(s), &k); err != nil || len(k) == 0 {
		return nil, fmt.Errorf("archive: 记录的键不合法：%q", s)
	}
	return Key(k), nil
}

// KeyDigest 是一条记录的（键，摘要）。摘要 = 完整包里那一行 JSON 的 SHA-256（见方案文档的 I1）。
type KeyDigest struct {
	Key string
	Sum [sha256.Size]byte
}

// MarshalJSON 编成 ["键","十六进制摘要"]，比对象紧凑。
func (d KeyDigest) MarshalJSON() ([]byte, error) {
	return json.Marshal([2]string{d.Key, hex.EncodeToString(d.Sum[:])})
}

func (d *KeyDigest) UnmarshalJSON(b []byte) error {
	var pair [2]string
	if err := json.Unmarshal(b, &pair); err != nil {
		return err
	}
	raw, err := hex.DecodeString(pair[1])
	if err != nil || len(raw) != sha256.Size {
		return errors.New("archive: 基线里的摘要不是 32 字节十六进制")
	}
	d.Key = pair[0]
	copy(d.Sum[:], raw)
	return nil
}

// GroupMark 是一个群的消息在基线那一刻的状态。群消息只追加、不改不删，所以只记水位与条数：
// 下次从 Upto 之后接着读；基线之前的消息条数对不上（将来出现删除）就整份重发。
type GroupMark struct {
	// Upto 是导出那一刻的水位（群里最大的 seq）；下次增量从它之后读。
	Upto  int64 `json:"upto"`
	Count int   `json:"count"`
	// 下面是已导出消息的首条 / 末条（清单 id_ranges 要用，增量时不重读旧消息就能给出整个群的区间）。
	FirstSeq int64  `json:"first_seq,omitempty"`
	FirstID  string `json:"first_id,omitempty"`
	FirstAt  string `json:"first_at,omitempty"`
	LastSeq  int64  `json:"last_seq,omitempty"`
	LastID   string `json:"last_id,omitempty"`
	LastAt   string `json:"last_at,omitempty"`
}

// Baseline 是一次导出登记的摘要：那一刻项目里每类可变记录的（键 → 摘要），以及群消息的水位。
// 不含任何正文；它只回答「这条记录自那以后变没变」。
type Baseline struct {
	Version int `json:"version"`
	// Include 是这个基线的范围（规整后；nil = 全部类别）。增量导出沿用它。
	Include   []string  `json:"include,omitempty"`
	Watermark Watermark `json:"watermark"`
	// Sets 按集合名存（键，摘要），顺序就是导出时的写出顺序（会话集合靠它判断顺序有没有被打乱）。
	Sets   map[string][]KeyDigest `json:"sets"`
	Groups map[string]GroupMark   `json:"groups,omitempty"`
}

// Records 是基线里登记的记录总数（给状态展示用）。
func (b *Baseline) Records() int {
	n := 0
	for _, s := range b.Sets {
		n += len(s)
	}
	return n
}

// Since 是增量导出的起点：一个已经登记的基线。
type Since struct {
	// BaselineID 与 ManifestSHA256 写进增量包的 based_on：它们标识「上一个包」。
	BaselineID     string
	ManifestSHA256 string
	Baseline       *Baseline
}

// 解码基线时展开后的大小上限，防止损坏的数据把内存撑爆。
const maxBaselineBytes = 512 << 20

// ErrBaselineVersion 表示基线是别的版本的编码，读不了。
var ErrBaselineVersion = errors.New("archive: 基线摘要的编码版本不认识")

// Encode 把基线编成可以存进数据库的字节：JSON 再 gzip。
func (b *Baseline) Encode() ([]byte, error) {
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(b); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(raw.Bytes()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// DecodeBaseline 是 Encode 的逆。
func DecodeBaseline(data []byte) (*Baseline, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("archive: 基线摘要不是有效的 gzip：%w", err)
	}
	defer zr.Close()
	raw, err := io.ReadAll(io.LimitReader(zr, maxBaselineBytes+1))
	if err != nil {
		return nil, fmt.Errorf("archive: 读基线摘要失败：%w", err)
	}
	if len(raw) > maxBaselineBytes {
		return nil, errors.New("archive: 基线摘要展开后过大")
	}
	var b Baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("archive: 基线摘要不是有效的 JSON：%w", err)
	}
	if b.Version != BaselineVersion {
		return nil, fmt.Errorf("%w：%d", ErrBaselineVersion, b.Version)
	}
	return &b, nil
}

// Tombstone 是 tombstones.jsonl 的一行：基线里有、现在没有的一条记录。
//
// 键的含义：workflow / group [编号]；task [板, 序号]；task_module [板, 路径]；confirm [工作流, 序号]；
// inbox [编号]；session [工作流, 会话编号]；doc [docs/ 之后的路径]。
// 群与工作流整个离开范围时只写它们自己的墓碑，合并时级联丢掉它们的消息 / 会话文件，不会再为里面的每条记录各写一行。
type Tombstone struct {
	Kind string   `json:"kind"`
	Key  []string `json:"key"`
}

// tombKind 是集合名对应的墓碑 kind。
func tombKind(set string) string {
	switch {
	case set == setWorkflows:
		return TombWorkflow
	case set == setGroups:
		return TombGroup
	case set == setTasks:
		return TombTask
	case set == setTaskModules:
		return TombTaskModule
	case set == setConfirms:
		return TombConfirm
	case set == setInbox:
		return TombInbox
	case set == setDocs:
		return TombDoc
	case len(set) > len(setSessionsPrefix) && set[:len(setSessionsPrefix)] == setSessionsPrefix:
		return TombSession
	}
	return ""
}

// deltaKind 是墓碑 kind 在清单 delta 里记在哪一类下。
func deltaKind(tomb string) string {
	switch tomb {
	case TombWorkflow:
		return deltaWorkflows
	case TombGroup:
		return deltaGroups
	case TombTask:
		return deltaTasks
	case TombTaskModule:
		return deltaTaskModules
	case TombConfirm:
		return deltaConfirms
	case TombInbox:
		return deltaInbox
	case TombSession:
		return deltaSessions
	case TombDoc:
		return deltaDocs
	}
	return ""
}
