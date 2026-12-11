package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/runlog"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 加密运行输出的 Hub 侧测试（#329 第 2 期，增量 B）：落盘文件由真实的运行日志引擎（与 Agent 里同一份代码）按 Hub 公钥写成密文，
// 应答帧由与守护进程 ServeRead 逐行一致的循环发出，Hub 经 readRun / REST / MCP 解开并裁剪。

// runStoreFor 打开一个运行日志存储：keeper 非空且 active 时按它的公钥加密落盘，否则写明文。
func runStoreFor(t *testing.T, keeper *recordkey.Keeper, head, tail int) *runlog.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "runs")
	s, err := runlog.Open(runlog.Options{Dir: dir, HeadBytes: head, TailBytes: tail})
	if err != nil {
		t.Fatal(err)
	}
	runStoreRoots.Store(s, dir)
	if keeper != nil {
		r, ok := keeper.Recipient()
		if !ok {
			t.Fatal("keeper 应处于 active")
		}
		s.SetEnc(&r, "")
	}
	return s
}

// runStoreRoots 记着各个测试存储的根目录（runlog.Store 不对外暴露它），测试里扫盘用。
var runStoreRoots sync.Map

func storeRoot(t *testing.T, s *runlog.Store) string {
	t.Helper()
	dir, ok := runStoreRoots.Load(s)
	if !ok {
		t.Fatal("不是 runStoreFor 创建的存储")
	}
	return dir.(string)
}

// runFrameStats 统计假主机发出的 run_read 应答帧（假主机在它自己的 goroutine 里写，测试在另一个 goroutine 里读，所以用原子量）。
type runFrameStats struct{ plain, sealed atomic.Int64 }

func (s *runFrameStats) reset() { s.plain.Store(0); s.sealed.Store(0) }

// serveRunFrames 与守护进程 ExecManager.ServeRead 的循环逐行一致（那一个与控制连接绑在一起，没法在这里直接调用；
// 守护进程自己的测试已经用同样的解码逻辑核对过它的真实输出）：每次读至多 MaxRunDataFrame，额度按「请求方真正要的那部分」扣，
// 加密页置 RunFlagSealed 并带上密钥头。mutate 非空时可在发出前改写帧（模拟篡改 / 搬动）。
func serveRunFrames(s *runlog.Store, a *fakeAgent, m termproto.RunRead, st *runFrameStats, mutate func(*termproto.RunChunk)) {
	stream, ok := termproto.ParseStream(m.Stream)
	if !ok {
		a.send(termproto.RunReadFail{T: termproto.TRunReadFail, Req: m.Req, Reason: termproto.RunReadBad})
		return
	}
	max := m.Max
	if max <= 0 {
		max = termproto.DefaultRunRead
	}
	if max > termproto.MaxRunRead {
		max = termproto.MaxRunRead
	}
	off := m.Off
	for remaining := max; ; {
		pg, err := s.Read(m.ID, stream, off, min(remaining, termproto.MaxRunDataFrame))
		if err != nil {
			a.send(termproto.RunReadFail{T: termproto.TRunReadFail, Req: m.Req, Reason: termproto.RunReadNotFound})
			return
		}
		consumed := len(pg.Data)
		if pg.Sealed != nil {
			from := off
			if pg.Off > from {
				from = pg.Off
			}
			consumed = 1
			if pg.Next > from {
				consumed = int(pg.Next - from)
			}
		}
		remaining -= consumed
		var flags byte
		if pg.EOF {
			flags |= termproto.RunFlagEOF
		}
		if pg.Gap {
			flags |= termproto.RunFlagGap
		}
		if pg.Running {
			flags |= termproto.RunFlagRunning
		}
		last := len(pg.Data) == 0 || remaining <= 0 || pg.EOF || pg.Next >= pg.Total
		if last {
			flags |= termproto.RunFlagLast
		}
		payload := pg.Data
		if pg.Sealed != nil {
			flags |= termproto.RunFlagSealed
			payload = termproto.EncodeSealedRunData(pg.Sealed.Kind, pg.Sealed.FirstIndex, pg.Sealed.Header, pg.Data)
			if st != nil {
				st.sealed.Add(1)
			}
		} else if st != nil {
			st.plain.Add(1)
		}
		c := termproto.RunChunk{Req: m.Req, Flags: flags, Stream: stream, Off: pg.Off, Next: pg.Next, Total: pg.Total, Data: payload}
		if mutate != nil {
			mutate(&c)
		}
		a.sendBinary(termproto.EncodeRunData(c))
		if last {
			return
		}
		off = pg.Next
	}
}

func (s *hostSim) setReadHook(h func(m termproto.RunRead) bool) {
	s.mu.Lock()
	s.readHook = h
	s.mu.Unlock()
}

// genRunOutput 生成 n 字节左右的确定输出（全是 ASCII 行，页边界不会切断字符）。
func genRunOutput(n int) []byte {
	var b bytes.Buffer
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "line %07d: 0123456789abcdefghijklmnopqrstuvwxyz\n", i)
	}
	return b.Bytes()
}

// sealedRunFixture 是接着真实运行日志存储的执行测试环境：每次运行把 out / errOut 写进存储并结束。
type sealedRunFixture struct {
	*execFixture
	store *runlog.Store
	stats *runFrameStats
	out   []byte
	errs  []byte

	mu     sync.Mutex
	mutate func(*termproto.RunChunk) // 发出前改写应答帧（假主机的 goroutine 里调用）
}

func (sf *sealedRunFixture) setMutate(m func(*termproto.RunChunk)) {
	sf.mu.Lock()
	sf.mutate = m
	sf.mu.Unlock()
}

func (sf *sealedRunFixture) mutator() func(*termproto.RunChunk) {
	sf.mu.Lock()
	defer sf.mu.Unlock()
	return sf.mutate
}

func newSealedRunFixture(t *testing.T, hubKeeper, storeKeeper *recordkey.Keeper, head, tail, outBytes int) *sealedRunFixture {
	t.Helper()
	var opts []envOption
	if hubKeeper != nil {
		opts = append(opts, withRecordKeeper(hubKeeper))
	}
	sf := &sealedRunFixture{
		execFixture: newExecFixture(t, opts...),
		store:       runStoreFor(t, storeKeeper, head, tail),
		stats:       &runFrameStats{},
		out:         genRunOutput(outBytes),
		errs:        []byte("warn: something\n"),
	}
	sf.sim.setReadHook(func(m termproto.RunRead) bool {
		serveRunFrames(sf.store, sf.a, m, sf.stats, sf.mutator())
		return true
	})
	sf.sim.onRun = func(s *hostSim, m termproto.Run) {
		s.started(m.ID)
		w, err := sf.store.Begin(runlog.Meta{ID: m.ID, Cmd: m.Cmd, Started: time.Now().UnixMilli()})
		if err != nil {
			t.Errorf("Begin: %v", err)
			return
		}
		w.Write(termproto.StreamStdout, sf.out)
		w.Write(termproto.StreamStderr, sf.errs)
		res := w.Finish(runlog.Finish{State: termproto.RunExited, Code: intp(0), Ended: time.Now()})
		s.endFull(termproto.RunEnd{
			ID: m.ID, State: termproto.RunExited, Code: intp(0),
			OutBytes: res.Meta.Out.Total, ErrBytes: res.Meta.Err.Total,
			OutDropped: res.Meta.Out.Dropped(), ErrDropped: res.Meta.Err.Dropped(),
			Err: res.Err, PrevHead: res.PrevHead, PrevTail: res.PrevTail,
		})
	}
	return sf
}

func (sf *sealedRunFixture) run(t *testing.T) *termexec.RunResult {
	t.Helper()
	req := waitSet(5)
	req.Target, req.Command, req.MaxOutputBytes = sf.a.code, "gen", 64<<10
	res, err := sf.exec(t, sf.caller(nil), req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (sf *sealedRunFixture) page(t *testing.T, id string, off int64, limit int) (*termexec.OutputPage, error) {
	t.Helper()
	p, err := sf.svc.Run(context.Background(), sf.caller(nil), termexec.RunRequest{Action: "output", RunID: id, Offset: off, Limit: limit})
	if err != nil {
		return nil, err
	}
	return p.(*termexec.OutputPage), nil
}

func TestExecSealedRunOutputReadsBackThroughHub(t *testing.T) {
	keeper := newActiveKeeper(t)
	// 头 64 KiB + 尾 256 KiB 装得下全部 200 KiB 输出：没有缺口，可以逐字节核对。
	sf := newSealedRunFixture(t, keeper, keeper, 64<<10, 256<<10, 200<<10)
	res := sf.run(t)
	if res.State != model.RunSucceeded {
		t.Fatalf("结局: %+v", res)
	}
	out := res.Stdout
	if out == nil || !out.Truncated || len(out.Text) != 64<<10 || out.NextOffset != 64<<10 || out.Bytes != int64(len(sf.out)) {
		t.Fatalf("stdout = truncated=%v len=%d next=%d bytes=%d", out.Truncated, len(out.Text), out.NextOffset, out.Bytes)
	}
	if out.Text != string(sf.out[:64<<10]) || out.Tail != string(sf.out[len(sf.out)-execTailBytes:]) {
		t.Fatal("首页或尾巴的内容与写入的不一致")
	}
	if sf.stats.sealed.Load() == 0 || sf.stats.plain.Load() != 0 {
		t.Fatalf("结束后的运行应全部以加密帧回答: 加密 %d 明文 %d", sf.stats.sealed.Load(), sf.stats.plain.Load())
	}
	// 盘上没有明文。
	if dirHas(t, sf.store, res.RunID, "line 0000001", "warn: something") {
		t.Fatal("运行目录里出现了明文")
	}

	// 用 output 分页读完整个输出（页大小不是帧大小的整数倍，每页起点几乎都落在帧中间）。
	for _, limit := range []int{1025, 20000, 100 << 10} {
		var got []byte
		next := int64(0)
		for i := 0; i < 400; i++ {
			p, err := sf.page(t, res.RunID, next, limit)
			if err != nil {
				t.Fatal(err)
			}
			if p.Offset != next {
				t.Fatalf("limit=%d 第 %d 页起点 %d，想要 %d", limit, i, p.Offset, next)
			}
			got = append(got, p.Text...)
			if p.NextOffset <= next && !p.EOF {
				t.Fatalf("分页没有前进: %+v", p)
			}
			next = p.NextOffset
			if p.EOF {
				break
			}
		}
		if !bytes.Equal(got, sf.out) {
			t.Fatalf("limit=%d：分页读到 %d 字节，与写入的 %d 字节不一致", limit, len(got), len(sf.out))
		}
	}

	// 人类读取（REST）：从帧中间开始的一小段恰好是那段字节。
	url := "/api/v1/terminal/exec/runs/" + res.RunID + "/output?stream=stdout&offset=17000&limit=5000"
	r := sf.env.call("GET", url, nil, sf.adm...)
	if r.Status != 200 || r.str("text") != string(sf.out[17000:22000]) {
		t.Fatalf("REST 读取 = %d（内容 %s）", r.Status, shorten(r.Raw))
	}
	// stderr 全部落在开头文件的一个短帧里。
	p, err := sf.svc.Run(context.Background(), sf.caller(nil), termexec.RunRequest{Action: "output", RunID: res.RunID, Stream: "stderr"})
	if err != nil || p.(*termexec.OutputPage).Text != string(sf.errs) {
		t.Fatalf("stderr = %+v %v", p, err)
	}
}

func shorten(s string) string {
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}

func dirHas(t *testing.T, s *runlog.Store, id string, needles ...string) bool {
	t.Helper()
	// runlog.Store 不暴露目录，借元信息拿不到；这里直接扫它的根目录（每个运行一个子目录）。
	root := storeRoot(t, s)
	hit := false
	_ = filepath.WalkDir(filepath.Join(root, id), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, n := range needles {
			if bytes.Contains(b, []byte(n)) {
				hit = true
			}
		}
		return nil
	})
	return hit
}

func TestExecSealedRunGapAndLiveReadsThroughReadRun(t *testing.T) {
	keeper := newActiveKeeper(t)
	sf := newSealedRunFixture(t, keeper, keeper, 40<<10, 30<<10, 200<<10)
	res := sf.run(t)
	ag := sf.env.hub.onlineAgent(sf.a.code)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 一次请求跨过 开头 → 缺口 → 结尾：数据是 开头 40 KiB + 结尾 30 KiB，带缺口标记。
	page, err := ag.readRun(ctx, res.RunID, "stdout", 0, termproto.MaxRunRead)
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]byte(nil), sf.out[:40<<10]...), sf.out[len(sf.out)-30<<10:]...)
	if !bytes.Equal(page.Data, want) || !page.Gap || !page.EOF || page.Next != page.Total {
		t.Fatalf("data=%d(想要 %d) gap=%v eof=%v next=%d total=%d", len(page.Data), len(want), page.Gap, page.EOF, page.Next, page.Total)
	}
	// 起点落在被丢弃的中间部分：跳到结尾区域的开头（那里的帧与文件起点对齐）。
	page, err = ag.readRun(ctx, res.RunID, "stdout", 100<<10, 1000)
	tailStart := uint64(len(sf.out) - 30<<10)
	if err != nil || !page.Gap || page.Off != tailStart || !bytes.Equal(page.Data, sf.out[tailStart:tailStart+1000]) || page.Next != tailStart+1000 {
		t.Fatalf("跳到结尾: err=%v gap=%v off=%d(想要 %d) len=%d next=%d", err, page.Gap, page.Off, tailStart, len(page.Data), page.Next)
	}
	// 结尾区域中间、起点不在帧边界：整帧交出，Hub 裁剪。
	from := tailStart + 20000
	page, err = ag.readRun(ctx, res.RunID, "stdout", from, 3000)
	if err != nil || page.Gap || page.EOF || page.Off != from || !bytes.Equal(page.Data, sf.out[from:from+3000]) || page.Next != from+3000 {
		t.Fatalf("结尾中段: err=%v off=%d len=%d next=%d eof=%v（被裁剪的页不能标 EOF）", err, page.Off, len(page.Data), page.Next, page.EOF)
	}
	// 读到最后一个字节：EOF。
	page, err = ag.readRun(ctx, res.RunID, "stdout", uint64(len(sf.out))-100, 4096)
	if err != nil || !page.EOF || !bytes.Equal(page.Data, sf.out[len(sf.out)-100:]) {
		t.Fatalf("末尾: err=%v eof=%v len=%d", err, page.EOF, len(page.Data))
	}

	// 运行中：落盘的整帧是密文，还没攒满一帧的尾巴与结尾环是明文——同一次读取里两种帧混着出现。
	live := genRunOutput(3*termproto.RunFrameSize + 777)
	id := fmt.Sprintf("%032x", 0xA11CE)
	w, err := sf.store.Begin(runlog.Meta{ID: id, Cmd: "live", Started: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Discard() })
	w.Write(termproto.StreamStdout, live)
	sf.stats.reset()
	page, err = ag.readRun(ctx, id, "stdout", 0, termproto.MaxRunRead)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(page.Data, live) || !page.Running || page.Next != uint64(len(live)) {
		t.Fatalf("运行中读取: len=%d(想要 %d) running=%v next=%d", len(page.Data), len(live), page.Running, page.Next)
	}
	if sf.stats.sealed.Load() != 3 || sf.stats.plain.Load() != 1 {
		t.Fatalf("应是 3 个加密帧 + 1 个明文帧（未成帧的尾巴）: 加密 %d 明文 %d", sf.stats.sealed.Load(), sf.stats.plain.Load())
	}
}

// 一次 256 KiB 的读取在加密下是十几个「一帧一块」的应答帧连着到达；收帧通道装不下就会静默丢帧、读取卡到超时。
func TestExecSealedRunLargeReadKeepsEveryFrame(t *testing.T) {
	keeper := newActiveKeeper(t)
	sf := newSealedRunFixture(t, keeper, keeper, 64<<10, 256<<10, 200<<10)
	res := sf.run(t)
	ag := sf.env.hub.onlineAgent(sf.a.code)
	sf.stats.reset()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	page, err := ag.readRun(ctx, res.RunID, "stdout", 0, termproto.MaxRunRead)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(page.Data, sf.out) || !page.EOF || page.Gap {
		t.Fatalf("读到 %d 字节（想要 %d） eof=%v gap=%v", len(page.Data), len(sf.out), page.EOF, page.Gap)
	}
	if n := sf.stats.sealed.Load(); n < 13 {
		t.Fatalf("这一读应当跨 13 个加密帧，实际 %d", n)
	}
}

// 应答帧队列的容量必须装得下「最大一次读取在加密下可能产生的全部帧」：队列满时 deliver 静默丢帧，读取会卡到超时。
// 这里不经过真实读取（那里消费方与到达方并发，溢出与否取决于时序），直接把帧一口气投进去再数。
func TestRunReadWaiterHoldsEveryFrameOfAMaxSealedRead(t *testing.T) {
	ag := &agentConn{}
	req, w, err := ag.registerRunRead(runReadWaiterFrames(termproto.MaxRunRead))
	if err != nil {
		t.Fatal(err)
	}
	// 最坏情形：16 个满帧 + 起点不在帧边界多出的 1 帧 + 开头 / 结尾区域各 1 个短帧 = 19 个。
	const frames = termproto.MaxRunRead/termproto.RunFrameSize + 3
	for i := 0; i < frames; i++ {
		ag.onRunDataFrame(termproto.EncodeRunData(termproto.RunChunk{
			Req: req, Flags: termproto.RunFlagSealed, Stream: termproto.StreamStdout,
			Off: uint64(i) * termproto.RunFrameSize, Next: uint64(i+1) * termproto.RunFrameSize, Total: 1 << 30,
			Data: []byte("x"),
		}))
	}
	if got := len(w.ch); got != frames {
		t.Fatalf("队列只收下了 %d / %d 个应答帧，其余被静默丢弃", got, frames)
	}
}

func TestExecSealedRunRejectsMovedOrTamperedFrames(t *testing.T) {
	keeper := newActiveKeeper(t)
	sf := newSealedRunFixture(t, keeper, keeper, 64<<10, 64<<10, 100<<10)
	res := sf.run(t)
	// 第二个运行：用来冒充 / 搬动。
	other := sf.run(t)
	if other.RunID == res.RunID {
		t.Fatal("两次运行的 ID 应不同")
	}
	ag := sf.env.hub.onlineAgent(sf.a.code)
	readN := func(id string, max int, mutate func(*termproto.RunChunk)) (*RunPage, error) {
		sf.setMutate(mutate)
		defer sf.setMutate(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return ag.readRun(ctx, id, "stdout", 0, max)
	}
	read := func(id string, mutate func(*termproto.RunChunk)) (*RunPage, error) { return readN(id, 4096, mutate) }
	if _, err := read(res.RunID, nil); err != nil {
		t.Fatalf("不改动时应读得出: %v", err)
	}
	if p, err := readN(res.RunID, 40000, nil); err != nil || len(p.Data) != 40000 {
		t.Fatalf("跨多个帧读取不改动时应读得出: %v", err)
	}
	rewrite := func(c *termproto.RunChunk, edit func(kind byte, first uint32, header, frames []byte) (byte, uint32, []byte, []byte)) {
		kind, first, header, frames, err := termproto.DecodeSealedRunData(c.Data)
		if err != nil {
			t.Errorf("DecodeSealedRunData: %v", err) // 在假主机的 goroutine 里调用，不能 Fatal
			return
		}
		kind, first, header, frames = edit(kind, first, append([]byte(nil), header...), append([]byte(nil), frames...))
		c.Data = termproto.EncodeSealedRunData(kind, first, header, frames)
	}
	cases := []struct {
		name   string
		mutate func(*termproto.RunChunk)
		reason string // 空串表示协议错误
	}{
		{"改动密文一个字节", func(c *termproto.RunChunk) {
			rewrite(c, func(k byte, f uint32, h, fr []byte) (byte, uint32, []byte, []byte) { fr[10] ^= 1; return k, f, h, fr })
		}, unreadableCorrupt},
		{"帧序号被改", func(c *termproto.RunChunk) {
			rewrite(c, func(k byte, f uint32, h, fr []byte) (byte, uint32, []byte, []byte) { return k, f + 1, h, fr })
		}, unreadableCorrupt},
		{"冒充结尾文件", func(c *termproto.RunChunk) {
			rewrite(c, func(k byte, f uint32, h, fr []byte) (byte, uint32, []byte, []byte) {
				return termproto.RunKindTail, f, h, fr
			})
		}, unreadableCorrupt},
		{"密钥头被改（DEK 解不开）", func(c *termproto.RunChunk) {
			rewrite(c, func(k byte, f uint32, h, fr []byte) (byte, uint32, []byte, []byte) {
				h[len(h)-1] ^= 1
				return k, f, h, fr
			})
		}, unreadableCorrupt},
		{"Off / Next 与帧里的明文长度对不上", func(c *termproto.RunChunk) { c.Next++ }, ""},
		{"密文帧结构不对", func(c *termproto.RunChunk) { c.Data = c.Data[:10] }, ""},
	}
	for _, tc := range cases {
		_, err := read(res.RunID, tc.mutate)
		switch {
		case err == nil:
			t.Errorf("%s：应当被拒绝", tc.name)
		case tc.reason == "" && !errors.Is(err, errRunReadProtocol):
			t.Errorf("%s：应是协议错误，得到 %v", tc.name, err)
		case tc.reason != "" && unreadableReason(err) != tc.reason:
			t.Errorf("%s：应是 %s，得到 %v", tc.name, tc.reason, err)
		}
	}

	// 同一次读取里，前几帧老实、中途把后面的帧（同一把密钥头）改标成结尾文件：解密器按「密钥头 + 文件种类」缓存，
	// 不能让已缓存的开头文件解密器顺带放行冒充的帧。
	var calls atomic.Int32
	_, err := readN(res.RunID, 40000, func(c *termproto.RunChunk) {
		if calls.Add(1) >= 2 {
			rewrite(c, func(k byte, f uint32, h, fr []byte) (byte, uint32, []byte, []byte) {
				return termproto.RunKindTail, f, h, fr
			})
		}
	})
	if calls.Load() < 2 || unreadableReason(err) != unreadableCorrupt {
		t.Fatalf("中途改标文件种类应当解不开（改写了 %d 个帧）: %v", calls.Load(), err)
	}

	// 搬动：把运行 A 的整帧当成运行 B 的输出交给 Hub（Agent 读 A 的存储、却应答 B 的请求）。
	sf.sim.setReadHook(func(m termproto.RunRead) bool {
		m.ID = res.RunID // 实际读的是 A
		serveRunFrames(sf.store, sf.a, m, nil, nil)
		return true
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := ag.readRun(ctx, other.RunID, "stdout", 0, 4096); unreadableReason(err) != unreadableCorrupt {
		t.Fatalf("搬到别的运行应当解不开: %v", err)
	}
	// 搬到别的流：stdout 的帧当作 stderr 交出。
	sf.sim.setReadHook(func(m termproto.RunRead) bool {
		m.Stream = "stdout"
		serveRunFrames(sf.store, sf.a, m, nil, nil)
		return true
	})
	if _, err := ag.readRun(ctx, res.RunID, "stderr", 0, 4096); unreadableReason(err) != unreadableCorrupt {
		t.Fatalf("搬到别的流应当解不开: %v", err)
	}
}

func TestExecSealedRunWithoutOrWithWrongKeyIsReportedNotGarbled(t *testing.T) {
	storeKey := newActiveKeeper(t)
	cases := []struct {
		name string
		hub  *recordkey.Keeper
		want string
	}{
		{"Hub 没有密钥", nil, "没有可用的记录密钥"},
		{"Hub 的密钥被换过", newActiveKeeper(t), "不是同一把"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sf := newSealedRunFixture(t, tc.hub, storeKey, 64<<10, 64<<10, 100<<10)
			res := sf.run(t) // 运行本身照常结束（终态与统计不依赖输出）
			if res.State != model.RunSucceeded {
				t.Fatalf("结局: %+v", res)
			}
			// 模型读取：明确的中文原因，不是乱码、也不是笼统的「读取失败」。
			_, err := sf.page(t, res.RunID, 0, 4096)
			var te *termexec.Error
			if !errors.As(err, &te) || !strings.Contains(te.Message, tc.want) || !strings.Contains(te.Message, "已加密") {
				t.Fatalf("模型读取的错误 = %v", err)
			}
			// 人类读取（REST）：同样的原因，且响应里没有任何输出内容。
			url := "/api/v1/terminal/exec/runs/" + res.RunID + "/output?stream=stdout"
			r := sf.env.call("GET", url, nil, sf.adm...)
			if r.Status == 200 || !strings.Contains(r.Raw, tc.want) || strings.Contains(r.Raw, "line 0000") {
				t.Fatalf("REST = %d %s", r.Status, shorten(r.Raw))
			}
		})
	}

	t.Run("盘上的文件被改动", func(t *testing.T) {
		sf := newSealedRunFixture(t, storeKey, storeKey, 64<<10, 64<<10, 100<<10)
		res := sf.run(t)
		path := filepath.Join(storeRoot(t, sf.store), res.RunID, "stdout.log")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		raw[120] ^= 0xFF // 前导（魔数 + 头长度 + 密钥头共 107 字节）之后就是第一个密文帧
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = sf.page(t, res.RunID, 0, 4096)
		var te *termexec.Error
		if !errors.As(err, &te) || !strings.Contains(te.Message, "校验没有通过") {
			t.Fatalf("改动后的读取应报校验失败，得到 %v", err)
		}
	})
}

// 补报的结束事件带加密块：Hub 解开后还原内联输出与预览，处理流程与首次上报一致；解不开时终态照常、预览留空。
func TestExecSealedRunEndReplayRestoresPreview(t *testing.T) {
	keeper := newActiveKeeper(t)
	for _, tc := range []struct {
		name    string
		hub     *recordkey.Keeper
		preview bool
	}{
		{"密钥正确", keeper, true},
		{"Hub 没有密钥", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sf := newSealedRunFixture(t, tc.hub, keeper, 64<<10, 64<<10, 100<<10)
			// 取代默认的 onRun：运行在主机上结束，但结束事件是「重连后补报」的——只带加密块、没有任何明文。
			sf.sim.onRun = func(s *hostSim, m termproto.Run) {
				s.started(m.ID)
				w, err := sf.store.Begin(runlog.Meta{ID: m.ID, Cmd: m.Cmd, Started: time.Now().UnixMilli()})
				if err != nil {
					t.Errorf("Begin: %v", err)
					return
				}
				w.Write(termproto.StreamStdout, []byte("REPLAY-SECRET-OUT\n"))
				w.Finish(runlog.Finish{State: termproto.RunExited, Code: intp(0), Ended: time.Now()})
				un := sf.store.Unreported(10)
				if len(un) != 1 || un[0].Enc == nil {
					t.Errorf("Unreported = %+v", un)
					return
				}
				m0 := un[0]
				s.endFull(termproto.RunEnd{
					ID: m.ID, State: m0.State, Code: m0.Code, OutBytes: m0.Out.Total, ErrBytes: m0.Err.Total, Sealed: m0.Enc,
				})
			}
			res := sf.run(t)
			if res.State != model.RunSucceeded {
				t.Fatalf("结局: %+v", res)
			}
			rec, err := sf.env.store.GetTerminalRun(context.Background(), res.RunID)
			if err != nil || rec == nil {
				t.Fatal(err)
			}
			if tc.preview {
				if res.Stdout == nil || !strings.Contains(res.Stdout.Text, "REPLAY-SECRET-OUT") || !strings.Contains(rec.PreviewHead, "REPLAY-SECRET-OUT") {
					t.Fatalf("应还原内联输出与预览: stdout=%+v preview=%q", res.Stdout, rec.PreviewHead)
				}
			} else if strings.Contains(rec.PreviewHead, "REPLAY-SECRET-OUT") {
				t.Fatalf("解不开时不该有预览: %q", rec.PreviewHead)
			}
		})
	}
}

// 补报事件里的加密块只认「本次运行、元信息种类、序号 0」的那一种：别的运行的块、序号不为 0 的块、被截断或乱写的块一律丢弃，
// 事件的其余部分（终态、统计）照常处理，不会因此崩溃，也不会把块里的内容混进去。
func TestUnsealRunEndRejectsForeignMetaBlocks(t *testing.T) {
	keeper := newActiveKeeper(t)
	env := newTestEnv(t, withRecordKeeper(keeper))
	r, ok := keeper.Recipient()
	if !ok {
		t.Fatal("keeper 应处于 active")
	}
	id := fmt.Sprintf("%032x", 7)
	sec := termproto.RunSecrets{InlineOut: []byte("SECRET-OUT"), PrevHead: []byte("SECRET-HEAD")}
	seal := func(ctxID string, skip int) []byte {
		plain, err := json.Marshal(sec)
		if err != nil {
			t.Fatal(err)
		}
		sl, err := recordcrypt.NewSealer(r, termproto.RunSealContext(ctxID, 0, termproto.RunKindMeta))
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < skip; i++ {
			sl.Seal([]byte("x"))
		}
		return append(append([]byte(nil), sl.Header()...), sl.Seal(plain)...)
	}
	end := func(blob []byte) termproto.RunEnd {
		return termproto.RunEnd{ID: id, State: termproto.RunExited, OutBytes: 10, Sealed: blob}
	}

	good := env.hub.unsealRunEnd(end(seal(id, 0)))
	if string(good.Out) != "SECRET-OUT" || string(good.PrevHead) != "SECRET-HEAD" || good.Sealed != nil {
		t.Fatalf("合法的块应还原: %+v", good)
	}
	valid := seal(id, 0)
	for name, blob := range map[string][]byte{
		"序号不是 0":  seal(id, 1),
		"别的运行的块":  seal(fmt.Sprintf("%032x", 8), 0),
		"被截断":     valid[:len(valid)-3],
		"只有密钥头":   valid[:recordcrypt.HeaderLen],
		"比密钥头还短":  []byte("garbage"),
		"密文被改一个字": append(append([]byte(nil), valid[:len(valid)-1]...), valid[len(valid)-1]^1),
	} {
		got := env.hub.unsealRunEnd(end(blob))
		if got.Out != nil || got.PrevHead != nil || got.Sealed != nil {
			t.Errorf("%s：不该还原出任何内容: %+v", name, got)
		}
		if got.State != termproto.RunExited || got.OutBytes != 10 {
			t.Errorf("%s：事件的其余部分应照常保留: %+v", name, got)
		}
	}
}
