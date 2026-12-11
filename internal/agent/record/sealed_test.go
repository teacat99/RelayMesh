package record

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// sealedHub 是测试里的「Hub」：持有私钥，实现 recordcrypt.Unwrapper。
type sealedHub struct{ priv *ecdh.PrivateKey }

func (h sealedHub) UnwrapDEK(header []byte) ([]byte, error) {
	return recordcrypt.UnwrapDEK(h.priv, header)
}

func newSealedHub(t testing.TB) (sealedHub, *recordcrypt.Recipient) {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r, err := recordcrypt.NewRecipient("", priv.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return sealedHub{priv: priv}, &r
}

type pageFmt struct {
	seg    uint32
	sealed bool
	events int
}

// decodePage 把一页解成事件：加密页用 hub 解开每一条记录，明文页直接解码。
func decodePage(t testing.TB, hub sealedHub, sid string, pg *Page) []Event {
	t.Helper()
	if pg.Header == nil {
		es, used, err := DecodeEvents(pg.Data)
		if err != nil || used != len(pg.Data) {
			t.Fatalf("解码明文页: used=%d len=%d err=%v", used, len(pg.Data), err)
		}
		return es
	}
	op, err := recordcrypt.NewOpener(pg.Header, hub, termproto.RecordSealContext(sid, pg.Seg))
	if err != nil {
		t.Fatalf("建立 Opener: %v", err)
	}
	op.SetMaxPlain(termproto.MaxRecordPlainEvent)
	var out []Event
	rest := pg.Data
	for len(rest) > 0 {
		body, used, err := termproto.NextSealedRecord(rest)
		if err != nil {
			t.Fatalf("拆加密记录: %v（剩 %d 字节）", err, len(rest))
		}
		_, plain, err := op.Open(body)
		if err != nil {
			t.Fatalf("解开加密记录: %v", err)
		}
		ev, n, err := DecodeEvent(plain)
		if err != nil || n != len(plain) {
			t.Fatalf("解码加密记录里的事件: n=%d len=%d err=%v", n, len(plain), err)
		}
		out = append(out, Event{Kind: ev.Kind, DT: ev.DT, Payload: append([]byte(nil), ev.Payload...)})
		rest = rest[used:]
	}
	return out
}

// readAllSealed 从头读完一个会话，返回事件、输出字节与每页的格式。
func readAllSealed(t testing.TB, s *Store, sid string, hub sealedHub) ([]Event, []byte, []pageFmt) {
	t.Helper()
	var evs []Event
	var out []byte
	var pages []pageFmt
	var seg, off uint32
	for i := 0; i < 100000; i++ {
		pg, err := s.Read(sid, seg, off, MaxPageBytes-termproto.SealedFrameReserve)
		if err != nil {
			t.Fatalf("Read(%d,%d): %v", seg, off, err)
		}
		es := decodePage(t, hub, sid, pg)
		pages = append(pages, pageFmt{seg: pg.Seg, sealed: pg.Header != nil, events: len(es)})
		for _, e := range es {
			if e.Kind == KindOutput {
				out = append(out, e.Payload...)
			}
		}
		evs = append(evs, es...)
		if pg.EOF {
			return evs, out, pages
		}
		if pg.NextSeg == seg && pg.NextOff == off && len(pg.Data) == 0 {
			t.Fatalf("在 (%d,%d) 没有进展", seg, off)
		}
		seg, off = pg.NextSeg, pg.NextOff
	}
	t.Fatal("页数过多")
	return nil, nil, nil
}

func segmentMagics(t testing.TB, dir string) map[string]string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "seg-") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(e.Name(), ".gz") {
			out[e.Name()] = "gzip"
			continue
		}
		if len(b) < 4 {
			out[e.Name()] = "short"
			continue
		}
		out[e.Name()] = string(b[:4])
	}
	return out
}

// 磁盘上任何文件都不能出现明文标记（meta.json 与 index.jsonl 本期不加密，但里面本来也没有终端内容）。
func assertNoPlaintextOnDisk(t testing.TB, dir, marker string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if bytes.Contains(b, []byte(marker)) {
			t.Errorf("文件 %s 里出现了明文标记 %q", p, marker)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSealedConstantsAreConsistent(t *testing.T) {
	if MaxEventPayload != termproto.MaxRecordEventPayload {
		t.Fatalf("record.MaxEventPayload=%d 与 termproto.MaxRecordEventPayload=%d 不一致", MaxEventPayload, termproto.MaxRecordEventPayload)
	}
	if maxPlainEvent != termproto.MaxRecordPlainEvent {
		t.Fatalf("record.maxPlainEvent=%d 与 termproto.MaxRecordPlainEvent=%d 不一致", maxPlainEvent, termproto.MaxRecordPlainEvent)
	}
	if maxSealedBody != termproto.MaxSealedRecordBody {
		t.Fatalf("record.maxSealedBody=%d 与 termproto.MaxSealedRecordBody=%d 不一致（recordcrypt.MaxOverhead 变了？）", maxSealedBody, termproto.MaxSealedRecordBody)
	}
	if need := binary.MaxVarintLen32 + maxSealedBody; minPageBytes < need {
		t.Fatalf("minPageBytes=%d 容不下最大的一条加密记录 %d", minPageBytes, need)
	}
	if sealedPreambleLen != 4+2+recordcrypt.HeaderLen {
		t.Fatalf("sealedPreambleLen = %d", sealedPreambleLen)
	}
	if termproto.SealedFrameReserve < 2+recordcrypt.HeaderLen {
		t.Fatalf("SealedFrameReserve=%d 容不下 hdrLen + 密钥头", termproto.SealedFrameReserve)
	}
}

func TestSealedSessionRoundTripAndLayout(t *testing.T) {
	hub, rcpt := newSealedHub(t)
	s := newTestStore(t, func(o *Options) { o.SegmentBytes = 8 << 10; o.NoCompress = false })
	s.SetPolicy(Policy{Enc: rcpt})
	sid := testSID(101)
	w, state := s.Begin(Meta{SID: sid, Rows: 24, Cols: 80})
	if w == nil || state != StateOn {
		t.Fatalf("Begin = %v %q", w, state)
	}
	const marker = "TOP-SECRET-MARKER-7c1e"
	var want []byte
	for i := 0; i < 60; i++ {
		line := []byte(strings.Repeat(marker+" ", 12) + "\r\n")
		w.Output(line)
		want = append(want, line...)
	}
	w.Resize(40, 120)
	big := make([]byte, 3*MaxEventPayload+17) // 会被切成多个事件
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	w.Output(big)
	want = append(want, big...)
	w.End(nil, "", "exit")

	evs, out, pages := readAllSealed(t, s, sid, hub)
	if !bytes.Equal(out, want) {
		t.Fatalf("输出不一致: got %d 字节，want %d 字节", len(out), len(want))
	}
	if len(pages) < 3 {
		t.Fatalf("应该分成多页（多个分段）: %+v", pages)
	}
	for _, p := range pages {
		if !p.sealed {
			t.Fatalf("加密策略下的会话不该出现明文页: %+v", pages)
		}
	}
	var sawResize, sawEnd bool
	for _, e := range evs {
		sawResize = sawResize || e.Kind == KindResize
		if m, ok := DecodeMark(e.Payload); e.Kind == KindMark && ok && m.T == MarkEnd {
			sawEnd = true
		}
	}
	if !sawResize || !sawEnd {
		t.Fatalf("缺少尺寸或结束事件: resize=%v end=%v", sawResize, sawEnd)
	}

	// 磁盘上的字节：全是 RMR2，没有压缩，没有明文。
	dir := s.SessionDir(sid)
	magics := segmentMagics(t, dir)
	if len(magics) < 3 {
		t.Fatalf("分段数不对: %v", magics)
	}
	for name, m := range magics {
		if m != segMagicSealed {
			t.Fatalf("分段 %s 的格式 = %q，加密会话只该有 %q（不压缩）", name, m, segMagicSealed)
		}
	}
	assertNoPlaintextOnDisk(t, dir, marker)

	// 文件头布局：RMR2 | hdrLen u16 BE | 密钥头，随后是 len|密文体 的记录，且恰好吃完整个文件。
	b, err := os.ReadFile(filepath.Join(dir, segName(1)))
	if err != nil {
		t.Fatal(err)
	}
	if binary.BigEndian.Uint16(b[4:6]) != recordcrypt.HeaderLen {
		t.Fatalf("hdrLen = %d", binary.BigEndian.Uint16(b[4:6]))
	}
	h, err := recordcrypt.ParseHeader(b[6 : 6+recordcrypt.HeaderLen])
	if err != nil || h.KID != rcpt.KID {
		t.Fatalf("密钥头: %+v err=%v", h, err)
	}
	rest := b[sealedPreambleLen:]
	n := 0
	for len(rest) > 0 {
		_, used, err := termproto.NextSealedRecord(rest)
		if err != nil {
			t.Fatalf("第 %d 条记录: %v", n, err)
		}
		rest = rest[used:]
		n++
	}
	if n == 0 {
		t.Fatal("第 1 个分段里没有记录")
	}
}

func TestSealedPolicyFlipNeverMixesFormatsInASegment(t *testing.T) {
	hub, rcpt := newSealedHub(t)
	s := newTestStore(t, nil)
	sid := testSID(102)
	w, _ := s.Begin(Meta{SID: sid})
	w.Output([]byte("plain-one\r\n"))
	w.Flush()

	s.SetPolicy(Policy{Enc: rcpt})
	w.Flush() // 控制请求按顺序处理：返回时加密策略已经生效
	w.Output([]byte("sealed-two\r\n"))
	w.Flush()

	s.SetPolicy(Policy{}) // Hub 关掉加密
	w.Flush()
	w.Output([]byte("plain-three\r\n"))
	w.End(nil, "", "exit")

	_, out, pages := readAllSealed(t, s, sid, hub)
	if string(out) != "plain-one\r\nsealed-two\r\nplain-three\r\n" {
		t.Fatalf("输出 = %q", out)
	}
	magics := segmentMagics(t, s.SessionDir(sid))
	got := []string{magics[segName(1)], magics[segName(2)], magics[segName(3)]}
	if got[0] != segMagic || got[1] != segMagicSealed || got[2] != segMagic || len(magics) != 3 {
		t.Fatalf("分段格式 = %v，想要 [RMR1 RMR2 RMR1]", magics)
	}
	var formats []bool
	for _, p := range pages {
		formats = append(formats, p.sealed)
	}
	if len(pages) != 3 || formats[0] || !formats[1] || formats[2] {
		t.Fatalf("页格式 = %+v，想要 [明文 加密 明文] 且每页只有一种格式", pages)
	}
	// 加密分段里没有明文。
	b, _ := os.ReadFile(filepath.Join(s.SessionDir(sid), segName(2)))
	if bytes.Contains(b, []byte("sealed-two")) {
		t.Fatal("加密分段里出现了明文")
	}
}

func TestSealedKeyChangeRollsToNewSegmentAndBothDecrypt(t *testing.T) {
	hubA, rcptA := newSealedHub(t)
	hubB, rcptB := newSealedHub(t)
	s := newTestStore(t, nil)
	s.SetPolicy(Policy{Enc: rcptA})
	sid := testSID(103)
	w, _ := s.Begin(Meta{SID: sid})
	w.Output([]byte("under-key-A\r\n"))
	w.Flush()
	s.SetPolicy(Policy{Enc: rcptB}) // Hub 换了密钥
	w.Flush()
	w.Output([]byte("under-key-B\r\n"))
	w.End(nil, "", "exit")

	magics := segmentMagics(t, s.SessionDir(sid))
	if len(magics) != 2 {
		t.Fatalf("换密钥应该换新分段: %v", magics)
	}
	// 第 1 个分段只有 A 解得开，第 2 个只有 B 解得开。
	rd := NewReader(filepath.Dir(filepath.Dir(s.SessionDir(sid))))
	pg1, err := rd.Read(sid, 1, 0, MaxPageBytes)
	if err != nil || pg1.Header == nil {
		t.Fatalf("读第 1 段: %v %+v", err, pg1)
	}
	if _, err := recordcrypt.NewOpener(pg1.Header, hubB, termproto.RecordSealContext(sid, 1)); !errors.Is(err, recordcrypt.ErrKeyMismatch) {
		t.Fatalf("B 不该能解开 A 的分段: %v", err)
	}
	_ = decodePage(t, hubA, sid, pg1)
	pg2, err := rd.Read(sid, 2, 0, MaxPageBytes)
	if err != nil || pg2.Header == nil {
		t.Fatalf("读第 2 段: %v %+v", err, pg2)
	}
	_ = decodePage(t, hubB, sid, pg2)
	// 搬到别的分段号（别的上下文）就解不开。
	op, err := recordcrypt.NewOpener(pg2.Header, hubB, termproto.RecordSealContext(sid, 7))
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := termproto.NextSealedRecord(pg2.Data)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := op.Open(body); err == nil {
		t.Fatal("分段号不对竟然还能解开")
	}
}

func TestSealedInvalidRecipientPausesAndNeverWritesPlaintext(t *testing.T) {
	s := newTestStore(t, nil)
	sid := testSID(104)
	const marker = "MUST-NOT-APPEAR-IN-PLAINTEXT"

	// ① 全零公钥：封装器建不出来 → 当作写盘失败暂停，不退回明文。
	s.SetPolicy(Policy{Enc: &recordcrypt.Recipient{}})
	w, _ := s.Begin(Meta{SID: sid})
	w.Output([]byte(marker + "\r\n"))
	w.Flush()
	if st := w.Stats(); st.State != StateError || st.Reason != GapWriteError {
		t.Fatalf("状态 = %+v，想要 error/write_error", st)
	}
	assertNoPlaintextOnDisk(t, s.SessionDir(sid), marker)

	// ② 服务端要求加密但接收方不可用：暂停，原因 enc_policy。
	s.SetPolicy(Policy{EncErr: "bad key"})
	waitFor(t, func() bool { st := w.Stats(); return st.State == StateError && st.Reason == GapEncPolicy }, "enc_policy 暂停")
	w.Output([]byte(marker + "\r\n"))
	w.Flush()
	assertNoPlaintextOnDisk(t, s.SessionDir(sid), marker)

	// ③ 撤销要求：恢复写入（明文），并留下 enc_policy 缺口。
	s.SetPolicy(Policy{})
	waitFor(t, func() bool { return w.Stats().State == StateOn || w.Stats().Reason == GapWriteError }, "撤销后状态")
	// 写盘失败的重试靠退避计时，这里不等；只验证 enc_policy 这条暂停原因已经解除。
	if st := w.Stats(); st.Reason == GapEncPolicy {
		t.Fatalf("撤销后仍是 enc_policy: %+v", st)
	}
}

func TestSealedEncPolicyPauseResumesWithGapMark(t *testing.T) {
	hub, rcpt := newSealedHub(t)
	s := newTestStore(t, nil)
	sid := testSID(105)
	w, _ := s.Begin(Meta{SID: sid})
	w.Output([]byte("before\r\n"))
	w.Flush()

	s.SetPolicy(Policy{EncErr: "bad key"})
	waitFor(t, func() bool { st := w.Stats(); return st.State == StateError && st.Reason == GapEncPolicy }, "暂停")
	w.Output([]byte("dropped-while-paused\r\n"))
	w.Flush()

	s.SetPolicy(Policy{Enc: rcpt}) // 拿到有效接收方：恢复，并改用加密
	waitFor(t, func() bool { return w.Stats().State == StateOn }, "恢复")
	w.Output([]byte("after\r\n"))
	w.End(nil, "", "exit")

	evs, out, pages := readAllSealed(t, s, sid, hub)
	if string(out) != "before\r\nafter\r\n" {
		t.Fatalf("输出 = %q", out)
	}
	var gap bool
	for _, m := range marksOf(evs) {
		gap = gap || (m.T == MarkGap && m.Reason == GapEncPolicy && m.Bytes == int64(len("dropped-while-paused\r\n")))
	}
	if !gap {
		t.Fatalf("缺少 enc_policy 缺口标记: %+v", marksOf(evs))
	}
	last := pages[len(pages)-1]
	if !last.sealed {
		t.Fatalf("恢复后应当写加密分段: %+v", pages)
	}
}

func TestSealedTruncatedTailIsIgnored(t *testing.T) {
	hub, rcpt := newSealedHub(t)
	s := newTestStore(t, nil)
	s.SetPolicy(Policy{Enc: rcpt})
	sid := testSID(106)
	w, _ := s.Begin(Meta{SID: sid})
	for i := 0; i < 30; i++ {
		w.Output([]byte(strings.Repeat("x", 100) + "\r\n"))
	}
	w.End(nil, "", "exit")

	path := filepath.Join(s.SessionDir(sid), segName(1))
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	full, _, _ := readAllSealed(t, s, sid, hub)
	// 模拟断电：最后一条记录只写了一半（以及只剩 len 前缀的几种截法）。
	for _, cut := range []int64{1, 5, 40} {
		if err := os.Truncate(path, fi.Size()-cut); err != nil {
			t.Fatal(err)
		}
		evs, _, _ := readAllSealed(t, s, sid, hub)
		if len(evs) != len(full)-1 {
			t.Fatalf("截掉 %d 字节后应少一条完整事件: got %d want %d", cut, len(evs), len(full)-1)
		}
	}
	// 文件头都不完整：当作还没有内容。
	if err := os.Truncate(path, 6); err != nil {
		t.Fatal(err)
	}
	if evs, _, _ := readAllSealed(t, s, sid, hub); len(evs) != 0 {
		t.Fatalf("文件头不完整应读到 0 条事件: %d", len(evs))
	}
}

func TestSealedQuotaRollDropsOldSegmentsAndStillReads(t *testing.T) {
	hub, rcpt := newSealedHub(t)
	s := newTestStore(t, func(o *Options) { o.SegmentBytes = 8 << 10; o.SessionBytes = 40 << 10; o.NoCompress = false })
	s.SetPolicy(Policy{Enc: rcpt})
	sid := testSID(107)
	w, _ := s.Begin(Meta{SID: sid})
	chunk := make([]byte, 4<<10)
	for i := 0; i < 100; i++ {
		if _, err := rand.Read(chunk); err != nil {
			t.Fatal(err)
		}
		w.Output(chunk)
		w.Flush()
	}
	w.End(nil, "", "exit")

	info, err := s.Info(sid)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Head || !info.Gap {
		t.Fatalf("最旧的分段应已被配额丢弃: head=%v gap=%v segs=%d", info.Head, info.Gap, len(info.Segments))
	}
	evs, _, pages := readAllSealed(t, s, sid, hub) // 从最早保留的分段读起，每一页都能解开
	if len(evs) == 0 || len(pages) < 2 {
		t.Fatalf("读到 %d 个事件、%d 页", len(evs), len(pages))
	}
	for name, m := range segmentMagics(t, s.SessionDir(sid)) {
		if m != segMagicSealed {
			t.Fatalf("分段 %s 格式 = %q", name, m)
		}
	}
}

func TestSealedMaxSizedEventFitsOnePage(t *testing.T) {
	hub, rcpt := newSealedHub(t)
	s := newTestStore(t, nil)
	s.SetPolicy(Policy{Enc: rcpt})
	sid := testSID(108)
	w, _ := s.Begin(Meta{SID: sid})
	p := make([]byte, MaxEventPayload) // 随机数据：不可压缩，加密记录取最大尺寸
	if _, err := rand.Read(p); err != nil {
		t.Fatal(err)
	}
	w.Output(p)
	w.End(nil, "", "exit")

	// 用最小预算读：一页必须至少放得下一条最大的记录，否则游标会卡死。
	pg, err := s.Read(sid, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	evs := decodePage(t, hub, sid, pg)
	var got int
	for _, e := range evs {
		if e.Kind == KindOutput {
			got += len(e.Payload)
		}
	}
	if got != 0 && got != MaxEventPayload {
		t.Fatalf("一页读到 %d 字节输出", got)
	}
	_, out, _ := readAllSealed(t, s, sid, hub)
	if !bytes.Equal(out, p) {
		t.Fatal("最大尺寸事件读回不一致")
	}
}

func TestSealedReadWhileWritingIsAlwaysDecryptable(t *testing.T) {
	hub, rcpt := newSealedHub(t)
	s := newTestStore(t, func(o *Options) { o.SegmentBytes = 8 << 10 })
	s.SetPolicy(Policy{Enc: rcpt})
	sid := testSID(109)
	w, _ := s.Begin(Meta{SID: sid})

	var wg sync.WaitGroup
	wg.Add(1)
	done := make(chan struct{})
	go func() {
		defer wg.Done()
		defer close(done)
		for i := 0; i < 400; i++ {
			w.Output([]byte(strings.Repeat("y", 50+i%200) + "\r\n"))
			if i%40 == 0 {
				time.Sleep(time.Millisecond)
			}
		}
		w.End(nil, "", "exit")
	}()

	var seg, off uint32
	total := 0
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		// 写入方结束与否必须在读之前判定：只有「写完之后才开始的那次读」报告的 EOF 才算数。
		// 若先读、再看 done，读到 EOF 之后写入方才写完的数据会被漏掉（并行跑测试、CPU 紧张时会撞上这个窗口）。
		writerDone := false
		select {
		case <-done:
			writerDone = true
		default:
		}
		pg, err := s.Read(sid, seg, off, MaxPageBytes-termproto.SealedFrameReserve)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				time.Sleep(2 * time.Millisecond)
				continue
			}
			t.Fatal(err)
		}
		for _, e := range decodePage(t, hub, sid, pg) {
			if e.Kind == KindOutput {
				total += len(e.Payload)
			}
		}
		seg, off = pg.NextSeg, pg.NextOff
		if pg.EOF {
			if writerDone {
				goto finished
			}
			time.Sleep(time.Millisecond)
		}
	}
	t.Fatal("读取超时")
finished:
	wg.Wait()
	want := 0
	for i := 0; i < 400; i++ {
		want += 50 + i%200 + 2
	}
	if total != want {
		t.Fatalf("边写边读共读到 %d 字节输出，想要 %d", total, want)
	}
}

func TestSealedLineLimitCountsPlaintextLines(t *testing.T) {
	hub, rcpt := newSealedHub(t)
	s := newTestStore(t, func(o *Options) { o.SegmentBytes = 64 << 10; o.SessionLines = 1000 })
	s.SetPolicy(Policy{Enc: rcpt})
	sid := testSID(110)
	w, _ := s.Begin(Meta{SID: sid})
	for i := 0; i < 6000; i++ {
		w.Output([]byte("line\r\n"))
		// 写入端不阻塞：队列（1024 项）满了就丢并记缺口。机器慢（Windows 运行器上出现过）时后台协程来不及消费，
		// 实际录下的行数可能少到触发不了丢段；每 200 次写入 Flush 一次让队列排空（与 lines_test.go 的 writeLines 同一做法）。
		if i%200 == 199 {
			w.Flush()
		}
	}
	w.End(nil, "", "exit")
	info, err := s.Info(sid)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Head {
		t.Fatalf("按行数限高应已丢掉最旧的分段（说明行数是按明文数的）: segments=%d", len(info.Segments))
	}
	_, out, _ := readAllSealed(t, s, sid, hub)
	if n := bytes.Count(out, []byte("\n")); n < 1000 || n >= 6000 {
		t.Fatalf("保留行数 = %d，想要不少于 1000 且小于 6000", n)
	}
}

// 写盘失败的重试计时到点时，如果此刻正卡在「要求加密但接收方不可用」，绝不能开出一个明文分段。
func TestSealedWriteRetryNeverOpensPlaintextSegmentWhileEncRequired(t *testing.T) {
	clk := newFakeClock()
	s := newTestStore(t, func(o *Options) { o.Now = clk.Now })
	sid := testSID(111)

	s.SetPolicy(Policy{Enc: &recordcrypt.Recipient{}}) // 封装器建不出来 → 写盘失败暂停，排上重试
	w, _ := s.Begin(Meta{SID: sid})
	w.Output([]byte("first\r\n"))
	w.Flush()
	if st := w.Stats(); st.State != StateError || st.Reason != GapWriteError {
		t.Fatalf("状态 = %+v", st)
	}

	s.SetPolicy(Policy{EncErr: "bad key"})
	waitFor(t, func() bool { st := w.Stats(); return st.State == StateError && st.Reason == GapEncPolicy }, "enc_policy 暂停")
	clk.Advance(10 * time.Minute) // 越过重试时刻
	time.Sleep(200 * time.Millisecond)
	w.Output([]byte("second\r\n"))
	w.Flush()

	if magics := segmentMagics(t, s.SessionDir(sid)); len(magics) != 0 {
		t.Fatalf("要求加密而接收方不可用时不该有任何分段文件: %v", magics)
	}
	if st := w.Stats(); st.Reason != GapEncPolicy {
		t.Fatalf("状态 = %+v，想要 enc_policy", st)
	}
}
