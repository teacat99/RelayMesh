package guiwake

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 幂等表：同一个幂等键最多动手一次。
//
// 写入「已开始」标记发生在碰任何界面之前；之后无论成功、失败还是 Agent 进程中途被杀，下一次带同一个
// 键的请求都只会拿到「已完成的结果」或「unknown/duplicate」——绝不会再点一次发送。
// 文件放在 Agent 数据目录，权限 0600，最多保留 200 条、30 分钟。

const (
	stateFileName = "gui-wake-state.json"
	stateTTL      = 30 * time.Minute
	stateMax      = 200
)

type stateEntry struct {
	Idem string            `json:"idem"`
	Op   string            `json:"op"`
	At   int64             `json:"at"` // 开始时间，Unix 秒
	Done bool              `json:"done"`
	Res  *termproto.GuiRes `json:"res,omitempty"` // 完成后的结果（不含 Probe，体积小）
}

type stateFile struct {
	V       int          `json:"v"`
	Entries []stateEntry `json:"entries"`
}

type stateStore struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
}

func newStateStore(dataDir string, now func() time.Time) *stateStore {
	if dataDir == "" {
		return &stateStore{now: now} // 没有数据目录：begin 一律失败（宁可不动手），绝不落到当前目录里
	}
	return &stateStore{path: filepath.Join(dataDir, stateFileName), now: now}
}

// load 读取并剔除过期条目。文件不存在或损坏都当作空表（损坏的文件会在下一次写入时被覆盖）。
func (s *stateStore) load() *stateFile {
	f := &stateFile{V: 1}
	b, err := os.ReadFile(s.path)
	if err != nil || len(b) > 4<<20 {
		return f
	}
	var got stateFile
	if json.Unmarshal(b, &got) != nil {
		return f
	}
	cut := s.now().Add(-stateTTL).Unix()
	for _, e := range got.Entries {
		if e.At >= cut && e.Idem != "" {
			f.Entries = append(f.Entries, e)
		}
	}
	return f
}

func (s *stateStore) save(f *stateFile) error {
	if len(f.Entries) > stateMax {
		f.Entries = append([]stateEntry(nil), f.Entries[len(f.Entries)-stateMax:]...)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, b, 0o600)
}

var errStateWrite = errors.New("无法写入幂等表")

// begin 登记一个新请求。键已经存在时返回已有条目（started=false）；写不进去时返回错误（调用方必须拒绝动手）。
func (s *stateStore) begin(idem, op string) (prev *stateEntry, started bool, err error) {
	if s.path == "" {
		return nil, false, errors.Join(errStateWrite, errors.New("数据目录为空"))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.load()
	for i := range f.Entries {
		if f.Entries[i].Idem == idem {
			e := f.Entries[i]
			return &e, false, nil
		}
	}
	f.Entries = append(f.Entries, stateEntry{Idem: idem, Op: op, At: s.now().Unix()})
	if err := s.save(f); err != nil {
		return nil, false, errors.Join(errStateWrite, err)
	}
	return nil, true, nil
}

// finish 把结果记到条目上。写失败不影响本次返回（条目仍是「已开始」，之后重复请求得到 unknown/duplicate，是安全方向）。
func (s *stateStore) finish(idem string, res termproto.GuiRes) {
	if s.path == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.load()
	for i := range f.Entries {
		if f.Entries[i].Idem != idem {
			continue
		}
		stored := res
		stored.Probe = nil
		f.Entries[i].Done = true
		f.Entries[i].Res = &stored
		_ = s.save(f)
		return
	}
}
