package holder

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/procstats"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 运行的资源采样（#407）。
//
// Hub 在「记录资源占用」开着的 CLI 预设运行里，让 run 帧带上 stats_sec：守护进程每隔几秒读一次运行进程组的内存 / 进程数 / CPU
// （internal/procstats，与 Cursor SDK 垫片共用同一套采样与「变化够大或满一分钟才写」的规则），把 system/rm_stats 行写进这次运行的 stdout——
// 与 SDK 垫片写的是同一种行，所以 Hub 现成的日志拉取、解析、按分钟聚合与 7 日曲线对 CLI 运行不分引擎。
// 另外在运行起点（stream-json 的 system/init 行一到）量一次这次对话的存储大小（~/.cursor/chats/*/<对话编号>/ 下的文件大小），
// 随每一行带出去（store_mb）：#397 要的正是「对话存储到多大时一次运行要多久」。
//
// 不变式：
//   - stats_sec 为 0（没开）时 stdout 一个字节都不包、不起协程，运行路径与过去逐字节相同。
//   - 只在行边界注入：写到一半的行（CLI 的一行比管道一次读到的更长）不会被插进去；正处在行中时这一行先挂起，到下一个行边界再写（只留最新一行）。
//   - 只对 stream-json 生效：输出的第一行必须是 {"type":"system","subtype":"init",…}；第一行不是它、或者之后出现了非 JSON 的行，就不再注入（别去动不认识的输出）。
//   - result 行之后不再周期性地注入；运行一收尾（cmd.Wait 返回）至多补写**一行收尾行**，然后关，之后一个字节都不再写。
//   - 收尾行是最近一次采样（还没写过才写；进程组已经空了的样本不算）：Hub 的运行记录只留输出结尾的 2 KiB 预览，周期性的资源行（至少一分钟一行）
//     很容易被 CLI 自己的长输出挤出去，结束后的「资源（最后一次）」就读不到了；多写这一行，结尾预览里就一定有最后的内存峰值与对话存储大小
//     （与 SDK 垫片把 peak_mb 放进 result 行是同一个用意）。它只在行边界上写（运行是被杀在半行里的就不写），而且只在输出确实是 stream-json 时写。
//   - 注入的行里只有数字与已校验过格式的对话编号，没有任何运行内容；存储大小只量文件大小、不读内容，路径只由账户家目录与校验过的编号拼成。
//   - 采样失败（/proc 读不了）只是退出采样循环，运行照常。

const (
	// statsFirstLineMax：第一行（system/init）最多缓存这么多字节来取对话编号；更长的第一行不当 init 对待（真正的 init 行只有几百字节）。
	statsFirstLineMax = 16 << 10
	// statsHeadMax：其余各行只看开头这么多字节（够认出 {"type":"result"）。
	statsHeadMax = 32
)

var statsResultPrefix = []byte(`{"type":"result"`)

// statsPhase 是注入器所处的阶段。
type statsPhase int

const (
	statsWaiting statsPhase = iota // 第一行还没收完整：还不知道这是不是 stream-json
	statsActive                    // 第一行是 system/init：可以注入
	statsOff                       // 不再注入（不是 stream-json / result 行已出现 / 输出里出现了非 JSON 的行）
	statsClosed                    // 运行已经收尾
)

// statsStdout 包住 stdout 的写入器：原样把运行的输出交给下游，同时按行盯着输出，并在行边界上替采样循环写入 rm_stats 行。
type statsStdout struct {
	down io.Writer

	mu        sync.Mutex
	phase     statsPhase
	atStart   bool        // 下游当前正处在行首（上一次写入以换行结尾，或者还什么都没写过）
	head      []byte      // 当前行的开头
	lineLen   int         // 当前行已收到的字节数
	lines     int         // 已经完整收到的行数
	pending   statsRender // 因为正处在行中（或第一行还没收完）而没能写出的最新一行（写出时才渲染）
	pendingAt time.Time
	wroteAt   time.Time // 最近一行真正写进输出的资源行的采样时刻（收尾行据此判断最近一次采样写过没有）
	sessionID string    // init 行里的对话编号（已校验格式；不知道 / 格式不对就是空串）
	storeMB   int64     // 运行起点的对话存储大小（MB，0 = 没量到）
	sawResult bool      // result 行已经出现（正常结束的 stream-json：收尾行可以接在它后面）
	ready     chan struct{}
}

func newStatsStdout(down io.Writer) *statsStdout {
	return &statsStdout{down: down, atStart: true, ready: make(chan struct{})}
}

// Write 先把输出原样交给下游（返回值也是下游的），再看这一段里有没有行边界与特殊行。
func (s *statsStdout) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.down.Write(p)
	if n <= 0 {
		return n, err
	}
	if s.phase == statsWaiting || s.phase == statsActive {
		s.scan(p[:n])
		s.flushLocked()
	}
	if s.phase == statsOff {
		// 不再逐行看了，但收尾行要知道「现在是不是正在行首」：result 之后的输出是不是又写了半行，只看这一段的最后一个字节。
		s.atStart = p[n-1] == '\n'
	}
	return n, err
}

// scan 按换行把 p 切成行，更新行状态。
func (s *statsStdout) scan(p []byte) {
	for len(p) > 0 && (s.phase == statsWaiting || s.phase == statsActive) {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			s.feed(p)
			s.atStart = false
			return
		}
		s.feed(p[:i])
		s.endLine()
		p = p[i+1:]
	}
}

// feed 记下当前行的一段（不含换行）：只留开头，第一行留得多一些（要从里面取对话编号）。
func (s *statsStdout) feed(seg []byte) {
	s.lineLen += len(seg)
	limit := statsHeadMax
	if s.lines == 0 {
		limit = statsFirstLineMax
	}
	if room := limit - len(s.head); room > 0 {
		if len(seg) > room {
			seg = seg[:room]
		}
		s.head = append(s.head, seg...)
	}
}

// endLine 在一行收完整时判断：第一行是不是 init、是不是 result 行、是不是还像 JSON。
func (s *statsStdout) endLine() {
	line, n := s.head, s.lineLen
	first := s.lines == 0
	s.lines++
	s.atStart = true
	switch {
	case first:
		id, ok := parseInitLine(line, n)
		if !ok {
			s.setOffLocked()
			break
		}
		s.sessionID = id
		s.phase = statsActive
		s.markReadyLocked()
	case bytes.HasPrefix(line, statsResultPrefix):
		s.sawResult = true
		s.setOffLocked() // result 行已经写出去了：之后不再周期性地注入（运行收尾时只补一行收尾行，见 finish）
	case n > 0 && line[0] != '{':
		s.setOffLocked() // 不再是「一行一个 JSON 对象」：别去动它
	}
	s.head, s.lineLen = s.head[:0], 0
}

// parseInitLine 判断第一行是不是 stream-json 的 system/init，并取出对话编号（格式不对按空串，不原样转写）。
func parseInitLine(line []byte, n int) (sessionID string, ok bool) {
	if n > statsFirstLineMax || len(line) == 0 || line[0] != '{' {
		return "", false
	}
	var v struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(line, &v) != nil || v.Type != "system" || v.Subtype != "init" {
		return "", false
	}
	if validSessionID(v.SessionID) {
		return v.SessionID, true
	}
	return "", true
}

// validSessionID 只接受字母、数字与连字符、长度 8~64 的对话编号：它会被拼进磁盘路径，所以不留任何路径分隔符与通配符的余地。
func validSessionID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-') {
			return false
		}
	}
	return true
}

func (s *statsStdout) setOffLocked() {
	s.phase = statsOff
	s.pending, s.pendingAt = nil, time.Time{}
	s.head = nil
	s.markReadyLocked()
}

func (s *statsStdout) markReadyLocked() {
	select {
	case <-s.ready:
	default:
		close(s.ready)
	}
}

// writeLineLocked 把一行 rm_stats 写进下游（持有 s.mu；调用方保证此刻在行边界上）。at 是这一行的采样时刻（零值 = 不记）。
func (s *statsStdout) writeLineLocked(line []byte, at time.Time) {
	buf := make([]byte, 0, len(line)+1)
	buf = append(append(buf, line...), '\n')
	_, _ = s.down.Write(buf)
	if at.After(s.wroteAt) {
		s.wroteAt = at
	}
}

// flushLocked 在行边界上把挂起的一行写出去（写出这一刻才渲染：对话编号取此刻已知的）。
func (s *statsStdout) flushLocked() {
	if s.phase == statsActive && s.atStart && s.pending != nil {
		render, at := s.pending, s.pendingAt
		s.pending, s.pendingAt = nil, time.Time{}
		if line := render(s.sessionID, s.storeMB); len(line) > 0 {
			s.writeLineLocked(line, at)
		}
	}
}

// statsRender 在一行 rm_stats 真正写出的那一刻渲染它：行里的对话编号与对话存储大小取那一刻已知的值。
// 采样可能早于 init 行（慢机器 / CLI 启动慢）：那一拍要先挂起、等 init 之后才写出——若采样时就渲染好，
// 它写出来时 session_id 是空串；写出时再渲染，才带得上 init 里的编号。
type statsRender func(sessionID string, storeMB int64) []byte

// inject 由采样循环调用：把一行 rm_stats 写进输出。返回 false 表示不会再有注入了（result 已出现 / 不是 stream-json / 运行已收尾），循环可以退出。
// 正处在行中（或第一行还没收完）时先挂起，只留最新的一行，等 Write 走到行边界再写。
func (s *statsStdout) inject(line []byte) bool { return s.injectAt(line, time.Time{}) }

// injectAt 同 inject；at 是这一行的采样时刻，行真正写进输出时记为「最近写出的一行」（挂起而最终没写出去的不记）。
// line 是渲染好的整行（编号已经定了）；采样循环用 injectSampleAt，让编号在写出时再定。
func (s *statsStdout) injectAt(line []byte, at time.Time) bool {
	fixed := append([]byte(nil), line...) // 挂起期间调用方可能复用它的缓冲
	return s.injectRenderAt(func(string, int64) []byte { return fixed }, at)
}

// injectSampleAt 把一次采样交给注入器：行在真正写出的那一刻才用当时已知的对话编号与存储大小渲染（见 statsRender）。
func (s *statsStdout) injectSampleAt(smp procstats.Sample) bool {
	return s.injectRenderAt(func(sessionID string, storeMB int64) []byte {
		smp.StoreMB = storeMB
		return procstats.Line(smp, sessionID)
	}, smp.At)
}

func (s *statsStdout) injectRenderAt(render statsRender, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.phase {
	case statsOff, statsClosed:
		return false
	case statsActive:
		if s.atStart {
			s.pending, s.pendingAt = nil, time.Time{}
			s.writeLineLocked(render(s.sessionID, s.storeMB), at)
			return true
		}
	}
	s.pending = render
	s.pendingAt = at
	return true
}

// lastWrote 返回最近一行真正写进输出的资源行的采样时刻（没有就是零值）。
func (s *statsStdout) lastWrote() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wroteAt
}

// close 在运行收尾时关闭：之后不再注入（输出仍原样交给下游）。
func (s *statsStdout) close() { s.finish(nil) }

// finish 在运行收尾时写最后一行（收尾行，可以是 nil = 不写），然后关闭：之后不再注入。
// 收尾行只在这几个条件同时满足时才写：输出确实是 stream-json（第一行是 init，之后没有出现非 JSON 的行）、
// 现在正处在行边界上（运行被杀在半行里就不写，不去补那半行）、输出要么还在注入阶段要么已经以 result 正常结束。
func (s *statsStdout) finish(line []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase == statsClosed {
		return
	}
	if len(line) > 0 && s.atStart && (s.phase == statsActive || (s.phase == statsOff && s.sawResult)) {
		s.writeLineLocked(line, time.Time{})
	}
	s.phase = statsClosed
	s.pending, s.pendingAt = nil, time.Time{}
	s.head = nil
	s.markReadyLocked()
}

// info 返回已知的对话编号与起点存储大小。
func (s *statsStdout) info() (sessionID string, storeMB int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID, s.storeMB
}

func (s *statsStdout) setStoreMB(mb int64) {
	s.mu.Lock()
	s.storeMB = mb
	s.mu.Unlock()
}

// runStats 是一次运行的资源采样：包住 stdout 的注入器，加上结束采样协程的信号。
type runStats struct {
	out  *statsStdout
	done chan struct{}
	once sync.Once

	mu      sync.Mutex
	latest  procstats.Sample // 最近一次采样（进程组里还有进程的）
	hasLast bool
}

func newRunStats(stdout io.Writer) *runStats {
	return &runStats{out: newStatsStdout(stdout), done: make(chan struct{})}
}

// noteSample 记下最近一次采样（不管写不写）。
func (rs *runStats) noteSample(s procstats.Sample) {
	rs.mu.Lock()
	rs.latest, rs.hasLast = s, true
	rs.mu.Unlock()
}

// closingLine 是运行收尾时要补写的收尾行：最近一次采样，而且它还没写进输出过；没有（运行太短没采到过、最新一次已经写过）就是 nil。
func (rs *runStats) closingLine() []byte {
	rs.mu.Lock()
	s, ok := rs.latest, rs.hasLast
	rs.mu.Unlock()
	if !ok || !s.At.After(rs.out.lastWrote()) {
		return nil
	}
	id, mb := rs.out.info()
	s.StoreMB = mb
	return procstats.Line(s, id)
}

// stop 结束采样、补写收尾行并关掉注入（可重复调用；nil 安全）。
// 调用时运行的输出已经收完（cmd.Wait 返回），所以收尾行一定排在 CLI 自己的最后一行之后、不会插进谁的中间。
func (rs *runStats) stop() {
	if rs == nil {
		return
	}
	rs.once.Do(func() {
		close(rs.done)
		rs.out.finish(rs.closingLine())
	})
}

// statsInterval 决定这次运行的采样间隔：0 = 不采样（run 帧没要求，或本机采不了）。
func (m *ExecManager) statsInterval(req termproto.Run) time.Duration {
	if req.StatsSec <= 0 {
		return 0
	}
	if m.o.StatsSampler == nil && !procstats.Available() {
		return 0 // 没有 /proc 的平台：别白白包住输出
	}
	if m.o.StatsEvery > 0 {
		return m.o.StatsEvery
	}
	return time.Duration(min(req.StatsSec, termproto.MaxRunStatsSec)) * time.Second
}

// startRunStats 起采样协程：循环按 procstats 的规则写 rm_stats 行；另有一个协程等 init 行到了就量一次对话存储的大小
// （不放在 stdout 的写路径上，磁盘再慢也卡不住输出）。pgid 就是运行进程的 pid（每次运行 Setpgid）。
func (m *ExecManager) startRunStats(rs *runStats, pgid int, every time.Duration, home string) {
	go func() {
		select {
		case <-rs.out.ready:
		case <-rs.done:
			return
		}
		id, _ := rs.out.info()
		if id == "" {
			return
		}
		if mb, ok := lookupStoreMB(home, id); ok {
			rs.out.setStoreMB(mb)
		}
	}()
	loop := procstats.Loop{
		PGID: pgid, Every: every, Heartbeat: procstats.HeartbeatOf(m.o.StatsHeartbeat),
		Sampler: m.o.StatsSampler, Done: rs.done,
		OnSample: rs.noteSample,
		// 行在真正写出的那一刻才渲染（编号与存储大小取那时已知的值）：采样早于 init 行时，行先挂起，写出时才带得上编号。
		Emit: rs.out.injectSampleAt,
	}
	go loop.Run()
}

// lookupStoreMB 量 Cursor CLI 一次对话的存储大小：~/.cursor/chats/<目录哈希>/<对话编号>/ 下的文件（store.db 与它的 -wal / -shm 等）之和，
// 按 MB 向上取整。找不到（别的 CLI、存储在别处、编号不对）就是 ok=false。只看文件大小，不读内容。
func lookupStoreMB(home, id string) (int64, bool) {
	if home == "" || !validSessionID(id) {
		return 0, false
	}
	root := filepath.Join(home, ".cursor", "chats")
	dirs, err := os.ReadDir(root)
	if err != nil {
		return 0, false
	}
	var best int64
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, d.Name(), id))
		if err != nil {
			continue
		}
		var total int64
		for _, f := range files {
			if !f.Type().IsRegular() {
				continue
			}
			if fi, err := f.Info(); err == nil {
				total += fi.Size()
			}
		}
		best = max(best, total)
	}
	if best <= 0 {
		return 0, false
	}
	return (best + 1<<20 - 1) >> 20, true
}
