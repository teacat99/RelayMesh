package runlog

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// testHub 是测试里的「Hub」：持有私钥，实现 recordcrypt.Unwrapper。主机端（被测代码）只拿得到公钥。
type testHub struct{ priv *ecdh.PrivateKey }

func (h testHub) UnwrapDEK(header []byte) ([]byte, error) {
	return recordcrypt.UnwrapDEK(h.priv, header)
}

func newTestHub(t testing.TB) (testHub, *recordcrypt.Recipient) {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r, err := recordcrypt.NewRecipient("", priv.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return testHub{priv: priv}, &r
}

// openSealedStore 打开一个要求加密的存储。
func openSealedStore(t *testing.T, o Options) (*Store, testHub) {
	t.Helper()
	hub, r := newTestHub(t)
	s := openStore(t, o)
	s.SetEnc(r, "")
	return s, hub
}

// pagePlain 用「Hub」的私钥还原一页的明文（加密页解开所有帧；明文页原样返回）。不做任何裁剪。
func (h testHub) pagePlain(t testing.TB, id string, stream byte, pg Page) []byte {
	t.Helper()
	if pg.Sealed == nil {
		return pg.Data
	}
	if len(pg.Sealed.Header) != recordcrypt.HeaderLen {
		t.Fatalf("密钥头长度 = %d", len(pg.Sealed.Header))
	}
	// 一页必须装得进一个应答帧。
	if n := len(termproto.EncodeSealedRunData(pg.Sealed.Kind, pg.Sealed.FirstIndex, pg.Sealed.Header, pg.Data)); n > termproto.MaxRunDataFrame {
		t.Fatalf("加密页编码后 %d 字节，超过应答帧上限 %d", n, termproto.MaxRunDataFrame)
	}
	if got, want := int(pg.Next-pg.Off), termproto.SealedRunPlainLen(pg.Data); got != want {
		t.Fatalf("Next-Off = %d，帧里的明文是 %d", got, want)
	}
	op, err := recordcrypt.NewOpener(pg.Sealed.Header, h, termproto.RunSealContext(id, stream, pg.Sealed.Kind))
	if err != nil {
		t.Fatalf("建立 Opener: %v", err)
	}
	op.SetMaxPlain(frameSize)
	frames, err := termproto.SplitSealedRunFrames(pg.Data)
	if err != nil {
		t.Fatalf("切帧: %v", err)
	}
	var out []byte
	for i, f := range frames {
		plain, err := op.OpenFrame(uint64(pg.Sealed.FirstIndex)+uint64(i), f)
		if err != nil {
			t.Fatalf("解开第 %d 帧: %v", uint64(pg.Sealed.FirstIndex)+uint64(i), err)
		}
		out = append(out, plain...)
	}
	return out
}

// readAllPlain 像 Hub 一样读完一路输出：逐页读、解开、按请求的偏移裁掉对齐多出的前缀。
// 返回拼起来的明文、遇到的缺口次数，以及每页的原始形态（用来检查页的结构）。
func (h testHub) readAllPlain(t *testing.T, s *Store, id string, stream byte) (data []byte, gaps int, pages []Page) {
	t.Helper()
	var off uint64
	for i := 0; i < 100000; i++ {
		pg, err := s.Read(id, stream, off, termproto.MaxRunDataFrame)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, pg)
		if pg.Gap {
			gaps++
		}
		plain := h.pagePlain(t, id, stream, pg)
		if pg.Off < off {
			trim := off - pg.Off
			if trim > uint64(len(plain)) {
				t.Fatalf("起点 %d 在页 [%d,%d) 之外", off, pg.Off, pg.Next)
			}
			plain = plain[trim:]
		}
		data = append(data, plain...)
		if pg.EOF || (pg.Running && pg.Next >= pg.Total) {
			return data, gaps, pages
		}
		if pg.Next <= off && len(plain) == 0 {
			t.Fatalf("读取没有进展: off=%d %+v", off, Page{Off: pg.Off, Next: pg.Next, Total: pg.Total, Gap: pg.Gap})
		}
		off = pg.Next
	}
	t.Fatal("读取不收敛")
	return nil, 0, nil
}

// openMeta 解开 meta.json 里的敏感字段块。
func (h testHub) openMeta(t testing.TB, id string, blob []byte) termproto.RunSecrets {
	t.Helper()
	if len(blob) <= recordcrypt.HeaderLen {
		t.Fatalf("加密块太短: %d", len(blob))
	}
	op, err := recordcrypt.NewOpener(blob[:recordcrypt.HeaderLen], h, termproto.RunSealContext(id, 0, termproto.RunKindMeta))
	if err != nil {
		t.Fatalf("建立 Opener: %v", err)
	}
	op.SetMaxPlain(termproto.MaxRunMetaPlain)
	seq, plain, err := op.Open(blob[recordcrypt.HeaderLen:])
	if err != nil || seq != 0 {
		t.Fatalf("解开元信息块: seq=%d err=%v", seq, err)
	}
	var sec termproto.RunSecrets
	if err := json.Unmarshal(plain, &sec); err != nil {
		t.Fatal(err)
	}
	return sec
}

// plainFilesContaining 返回目录里包含任一标记明文的文件名。
func plainFilesContaining(t testing.TB, dir string, markers ...string) []string {
	t.Helper()
	var hit []string
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range des {
		data, err := os.ReadFile(filepath.Join(dir, de.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range markers {
			if bytes.Contains(data, []byte(m)) {
				hit = append(hit, de.Name()+"∋"+m)
			}
		}
	}
	return hit
}

// pattern 生成与偏移相关的确定内容，便于核对「读到的字节就是写进去的字节」。
func pattern(off, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		o := off + i
		b[i] = byte('a' + (o*7+o/251)%26)
	}
	return b
}

const (
	markStdout = "PLAINTEXT-MARKER-STDOUT"
	markStderr = "PLAINTEXT-MARKER-STDERR"
	markCmd    = "SECRET-CMD-MARKER"
	markCwd    = "SECRET-CWD-MARKER"
)

// writeWorkload 按固定的节奏往一次运行里写：两路输出，都含明文标记，总量远超头 + 尾的容量。
func writeWorkload(w *Writer) (out, errOut []byte) {
	var o, e bytes.Buffer
	for i := 0; o.Len() < 150<<10; i++ {
		chunk := []byte(markStdout + "-line-" + strings.Repeat("x", 100+i%700) + "\n")
		w.Write(termproto.StreamStdout, chunk)
		o.Write(chunk)
		if i%5 == 0 {
			ec := []byte(markStderr + "-" + strings.Repeat("y", 50+i%300) + "\n")
			w.Write(termproto.StreamStderr, ec)
			e.Write(ec)
		}
	}
	return o.Bytes(), e.Bytes()
}

func TestSealedConstantsAreConsistent(t *testing.T) {
	if termproto.RunFrameTag != recordcrypt.TagLen {
		t.Fatalf("termproto.RunFrameTag=%d 与 recordcrypt.TagLen=%d 不一致", termproto.RunFrameTag, recordcrypt.TagLen)
	}
	if sealedPre != 4+2+recordcrypt.HeaderLen {
		t.Fatalf("sealedPre = %d", sealedPre)
	}
	if need := 1 + 4 + 2 + recordcrypt.HeaderLen; termproto.SealedRunReserve < need {
		t.Fatalf("SealedRunReserve=%d 装不下固定开销 %d", termproto.SealedRunReserve, need)
	}
	if frameCT != frameSize+recordcrypt.TagLen {
		t.Fatalf("frameCT = %d", frameCT)
	}
	// 至少一整帧要装得进一个应答帧，否则加密的输出永远读不出来。
	if termproto.MaxRunDataFrame-termproto.SealedRunReserve < frameCT {
		t.Fatalf("应答帧装不下一整个密文帧")
	}
}

func TestSealedRunNeverWritesPlaintextOnDisk(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sealed bool
	}{
		{"对照：明文写盘能被扫描到", false},
		{"加密写盘", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := Options{HeadBytes: 40 << 10, TailBytes: 30 << 10}
			var s *Store
			if tc.sealed {
				s, _ = openSealedStore(t, o)
			} else {
				s = openStore(t, o)
			}
			w, err := s.Begin(Meta{ID: newID(1), Cmd: markCmd + " --token=abc", Cwd: "/work/" + markCwd, Started: time.Now().UnixMilli()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(w.abort)
			dir := s.dir(newID(1))
			w.SetStarted(4242, "bash", "/work/"+markCwd, time.Now())
			writeWorkload(w)

			markers := []string{markStdout, markStderr, markCmd, markCwd}
			// 运行中（含已经 FlushTails 的结尾文件）。
			w.FlushTails()
			mid := plainFilesContaining(t, dir, markers...)
			if tc.sealed && len(mid) > 0 {
				t.Fatalf("运行中盘上出现了明文: %v", mid)
			}
			code := 0
			w.Finish(Finish{State: termproto.RunExited, Code: &code, Ended: time.Now()})
			end := plainFilesContaining(t, dir, markers...)
			switch {
			case tc.sealed && len(end) > 0:
				t.Fatalf("运行结束后盘上出现了明文: %v", end)
			case !tc.sealed && len(end) < 4:
				t.Fatalf("对照组应该能在盘上扫到明文标记，只扫到 %v（扫描方法失效）", end)
			}
			if tc.sealed {
				for _, name := range []string{"stdout.log", "stderr.log"} {
					b, err := os.ReadFile(filepath.Join(dir, name))
					if err != nil || !bytes.HasPrefix(b, []byte(magicHead)) {
						t.Fatalf("%s 不是加密文件: %v", name, err)
					}
				}
				// stdout 的输出远超头部容量，一定有结尾文件；stderr 全部落在头部，没有结尾文件。
				b, err := os.ReadFile(filepath.Join(dir, "stdout.tail"))
				if err != nil || !bytes.HasPrefix(b, []byte(magicTail)) {
					t.Fatalf("stdout.tail 不是加密文件: %v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "stderr.tail")); err == nil {
					t.Fatal("stderr 没有溢出头部，不该有结尾文件")
				}
			}
		})
	}
}

func TestSealedRoundTripMatchesPlaintextRun(t *testing.T) {
	hub, r := newTestHub(t)
	o := Options{HeadBytes: 40 << 10, TailBytes: 30 << 10}
	sealedStore, plainStore := openStore(t, o), openStore(t, o)
	sealedStore.SetEnc(r, "")

	mk := func(s *Store) *Writer {
		w, err := s.Begin(Meta{ID: newID(7), Cmd: "run", Started: time.Now().UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(w.abort)
		return w
	}
	ws, wp := mk(sealedStore), mk(plainStore)
	if ws.enc == nil || wp.enc != nil {
		t.Fatalf("加密状态不对: sealed=%v plain=%v", ws.enc != nil, wp.enc != nil)
	}

	compare := func(stage string) {
		t.Helper()
		for _, stream := range []byte{termproto.StreamStdout, termproto.StreamStderr} {
			want, wantGaps, _ := hub.readAllPlain(t, plainStore, newID(7), stream)
			got, gotGaps, pages := hub.readAllPlain(t, sealedStore, newID(7), stream)
			if !bytes.Equal(got, want) || gotGaps != wantGaps {
				t.Fatalf("%s %s：解开后与明文运行不一致（%d vs %d 字节，缺口 %d vs %d）", stage, termproto.StreamName(stream), len(got), len(want), gotGaps, wantGaps)
			}
			sealedPages := 0
			for _, pg := range pages {
				if pg.Sealed != nil {
					sealedPages++
				}
			}
			if stage != "运行中（未 flush）" && len(want) > 2*frameSize && sealedPages == 0 {
				t.Fatalf("%s %s：落盘部分应当以加密页返回", stage, termproto.StreamName(stream))
			}
		}
	}

	// 两个写入器喂同样的数据，并在中途多次比较。
	var fed int
	step := func(n int) {
		for i := 0; i < n; i++ {
			chunk := pattern(fed, 700+(i%9)*113)
			ws.Write(termproto.StreamStdout, chunk)
			wp.Write(termproto.StreamStdout, chunk)
			if i%4 == 0 {
				ws.Write(termproto.StreamStderr, chunk[:100])
				wp.Write(termproto.StreamStderr, chunk[:100])
			}
			fed += len(chunk)
		}
	}
	step(10)
	compare("运行中（未 flush）")
	step(60)
	ws.FlushTails()
	wp.FlushTails()
	compare("运行中（已 flush）")
	step(120)
	compare("运行中（再写之后）")
	code := 3
	f := Finish{State: termproto.RunExited, Code: &code, Ended: time.Now()}
	ws.Finish(f)
	wp.Finish(f)
	compare("已结束")

	// 元信息里的统计两边一致（密文不改变逻辑偏移）。
	ms, _ := sealedStore.Meta(newID(7))
	mp, _ := plainStore.Meta(newID(7))
	if ms.Out != mp.Out || ms.Err != mp.Err {
		t.Fatalf("统计不一致: %+v vs %+v", ms.Out, mp.Out)
	}
}

func TestSealedPagesAreWholeFramesAlignedToTheFile(t *testing.T) {
	s, hub := openSealedStore(t, Options{HeadBytes: 3*frameSize + 100, TailBytes: 2*frameSize + 50})
	w := begin(t, s, 3)
	data := pattern(0, 10*frameSize)
	w.Write(termproto.StreamStdout, data)
	w.Finish(Finish{State: termproto.RunExited, Ended: time.Now()})

	// 从头部区域中间读：页起点按帧对齐、可能早于请求的偏移。
	pg, err := s.Read(newID(3), termproto.StreamStdout, uint64(frameSize+500), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if pg.Sealed == nil || pg.Sealed.Kind != termproto.RunKindHead || pg.Sealed.FirstIndex != 1 {
		t.Fatalf("应返回开头文件第 1 帧: %+v", pg.Sealed)
	}
	if pg.Off != uint64(frameSize) || pg.Next != uint64(2*frameSize) {
		t.Fatalf("页边界 = [%d,%d)", pg.Off, pg.Next)
	}
	if got := hub.pagePlain(t, newID(3), termproto.StreamStdout, pg); !bytes.Equal(got, data[frameSize:2*frameSize]) {
		t.Fatalf("第 1 帧解开后不对")
	}

	// 头部最后一帧是短帧（100 字节）；下一次读取落入被丢弃的中间部分，应跳到结尾区域并带缺口标记。
	pg, _ = s.Read(newID(3), termproto.StreamStdout, uint64(3*frameSize), 1000)
	if pg.Sealed == nil || pg.Sealed.FirstIndex != 3 || pg.Next-pg.Off != 100 {
		t.Fatalf("头部短帧: sealed=%+v [%d,%d)", pg.Sealed, pg.Off, pg.Next)
	}
	if got := hub.pagePlain(t, newID(3), termproto.StreamStdout, pg); !bytes.Equal(got, data[3*frameSize:3*frameSize+100]) {
		t.Fatalf("头部短帧解开后不对")
	}
	pg, _ = s.Read(newID(3), termproto.StreamStdout, uint64(3*frameSize+100), 1000)
	tailStart := uint64(len(data) - (2*frameSize + 50))
	if !pg.Gap || pg.Sealed == nil || pg.Sealed.Kind != termproto.RunKindTail || pg.Off != tailStart {
		t.Fatalf("应跳到结尾区域: gap=%v sealed=%+v off=%d want=%d", pg.Gap, pg.Sealed, pg.Off, tailStart)
	}
	if got := hub.pagePlain(t, newID(3), termproto.StreamStdout, pg); !bytes.Equal(got, data[tailStart:tailStart+uint64(frameSize)]) {
		t.Fatalf("结尾第 0 帧解开后不对")
	}
}

func TestSealedFramesCannotBeMovedOrForged(t *testing.T) {
	s, hub := openSealedStore(t, Options{HeadBytes: 4 * frameSize, TailBytes: 2 * frameSize})
	a := begin(t, s, 11)
	b := begin(t, s, 12)
	for _, w := range []*Writer{a, b} {
		w.Write(termproto.StreamStdout, pattern(0, 6*frameSize))
		w.Write(termproto.StreamStderr, pattern(1000, 3*frameSize))
		w.Finish(Finish{State: termproto.RunExited, Ended: time.Now()})
	}
	idA, idB := newID(11), newID(12)

	readFrames := func(id, file string) (header []byte, frames [][]byte) {
		raw, err := os.ReadFile(filepath.Join(s.dir(id), file))
		if err != nil {
			t.Fatal(err)
		}
		header = raw[magicLen+2 : sealedPre]
		fs, err := termproto.SplitSealedRunFrames(raw[sealedPre:])
		if err != nil {
			t.Fatal(err)
		}
		return header, fs
	}
	opener := func(header []byte, id string, stream, kind byte) *recordcrypt.Opener {
		op, err := recordcrypt.NewOpener(header, hub, termproto.RunSealContext(id, stream, kind))
		if err != nil {
			t.Fatal(err)
		}
		return op
	}

	header, frames := readFrames(idA, "stdout.log")
	if len(frames) != 4 {
		t.Fatalf("帧数 = %d", len(frames))
	}
	good := opener(header, idA, termproto.StreamStdout, termproto.RunKindHead)
	for i, f := range frames {
		if _, err := good.OpenFrame(uint64(i), f); err != nil {
			t.Fatalf("正常帧 %d 解不开: %v", i, err)
		}
	}
	// 改动一个字节。
	tampered := append([]byte(nil), frames[1]...)
	tampered[100] ^= 1
	if _, err := good.OpenFrame(1, tampered); err == nil {
		t.Fatal("被改动的帧应当解不开")
	}
	// 重排：把第 1 帧当第 0 帧交出去。
	if _, err := good.OpenFrame(0, frames[1]); err == nil {
		t.Fatal("帧序号不对应当解不开")
	}
	// 搬到别的流 / 别的运行 / 别的种类。
	if _, err := opener(header, idA, termproto.StreamStderr, termproto.RunKindHead).OpenFrame(0, frames[0]); err == nil {
		t.Fatal("搬到另一路输出应当解不开")
	}
	if _, err := opener(header, idB, termproto.StreamStdout, termproto.RunKindHead).OpenFrame(0, frames[0]); err == nil {
		t.Fatal("搬到另一次运行应当解不开")
	}
	if _, err := opener(header, idA, termproto.StreamStdout, termproto.RunKindTail).OpenFrame(0, frames[0]); err == nil {
		t.Fatal("冒充结尾文件应当解不开")
	}
	// 别的运行的文件在自己的上下文里没问题，但帧放不进这一个运行里（密钥头不同，DEK 不同）。
	hdrB, framesB := readFrames(idB, "stdout.log")
	if _, err := opener(hdrB, idB, termproto.StreamStdout, termproto.RunKindHead).OpenFrame(0, framesB[0]); err != nil {
		t.Fatalf("另一次运行自己的帧应当解得开: %v", err)
	}
	if _, err := good.OpenFrame(0, framesB[0]); err == nil {
		t.Fatal("别的运行的帧不该在这把密钥下解开")
	}
	// 每个文件 / 每次重写都有自己的数据密钥：两个文件的密钥头必然不同。
	if bytes.Equal(header, hdrB) {
		t.Fatal("两次运行的密钥头不该相同")
	}
}

func TestSealedMetaKeepsSecretsOnlyInEncBlock(t *testing.T) {
	s, hub := openSealedStore(t, Options{})
	id := newID(21)
	w, err := s.Begin(Meta{ID: id, Cmd: markCmd + " arg", Shell: "bash", Cwd: "/w/" + markCwd, Started: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.abort)
	w.Write(termproto.StreamStdout, []byte(markStdout+" small out\n"))
	w.Write(termproto.StreamStderr, []byte(markStderr+" small err\n"))
	code := 0
	res := w.Finish(Finish{State: termproto.RunExited, Code: &code, Ended: time.Now()})
	// 首次上报用的是内存里的明文结果（走 TLS 直接给 Hub）。
	if !bytes.Contains(res.Out, []byte(markStdout)) || !bytes.Contains(res.Meta.PrevHead, []byte(markStdout)) {
		t.Fatalf("首次上报应带明文内联输出与预览: %q", res.Out)
	}

	raw, err := os.ReadFile(filepath.Join(s.dir(id), metaFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{markCmd, markCwd, markStdout, markStderr} {
		if bytes.Contains(raw, []byte(m)) {
			t.Fatalf("meta.json 里出现了明文 %q: %s", m, raw)
		}
	}
	// 磁盘上的元信息：非敏感字段照常，敏感字段只在加密块里。
	m, err := readMeta(s.dir(id))
	if err != nil {
		t.Fatal(err)
	}
	if m.Cmd != "" || m.Cwd != "" || m.InlineOut != nil || m.PrevHead != nil || m.Enc == nil {
		t.Fatalf("盘上的元信息: %+v", m)
	}
	if m.State != termproto.RunExited || m.Code == nil || *m.Code != 0 || m.Shell != "bash" || m.Out.Total == 0 {
		t.Fatalf("非敏感字段丢失: %+v", m)
	}
	sec := hub.openMeta(t, id, m.Enc)
	if sec.Cmd != markCmd+" arg" || sec.Cwd != "/w/"+markCwd ||
		!bytes.Contains(sec.InlineOut, []byte(markStdout)) || !bytes.Contains(sec.InlineErr, []byte(markStderr)) ||
		!bytes.Contains(sec.PrevHead, []byte(markStdout)) {
		t.Fatalf("解开后的敏感字段不对: %+v", sec)
	}

	// 补报的结束事件取自盘上的元信息：带着密文块，没有明文。
	un := s.Unreported(10)
	if len(un) != 1 || un[0].Enc == nil || un[0].InlineOut != nil || un[0].PrevHead != nil {
		t.Fatalf("Unreported = %+v", un)
	}
	// Hub 确认后写回元信息：加密块原样保留，仍然没有明文。
	if err := s.MarkReported(id); err != nil {
		t.Fatal(err)
	}
	raw2, _ := os.ReadFile(filepath.Join(s.dir(id), metaFile))
	m2, _ := readMeta(s.dir(id))
	if !m2.Reported || !bytes.Equal(m2.Enc, m.Enc) || bytes.Contains(raw2, []byte(markCmd)) {
		t.Fatalf("MarkReported 后: reported=%v 加密块保留=%v", m2.Reported, bytes.Equal(m2.Enc, m.Enc))
	}
	// 加密块不能被搬到别的运行下解开。
	if _, err := recordcrypt.NewOpener(m.Enc[:recordcrypt.HeaderLen], hub, termproto.RunSealContext(newID(22), 0, termproto.RunKindMeta)); err != nil {
		t.Fatalf("建立 Opener 本身不该失败: %v", err)
	}
	op, _ := recordcrypt.NewOpener(m.Enc[:recordcrypt.HeaderLen], hub, termproto.RunSealContext(newID(22), 0, termproto.RunKindMeta))
	if _, _, err := op.Open(m.Enc[recordcrypt.HeaderLen:]); err == nil {
		t.Fatal("元信息块搬到别的运行下应当解不开")
	}
}

func TestSealedCrashRecoveryKeepsEncryptedPrefixAndDropsHalfFrame(t *testing.T) {
	hub, r := newTestHub(t)
	dir := filepath.Join(t.TempDir(), "runs")
	o := Options{Dir: dir, HeadBytes: 8 * frameSize, TailBytes: 2 * frameSize}
	s1 := openStore(t, o)
	s1.SetEnc(r, "")
	id := newID(31)
	w, err := s1.Begin(Meta{ID: id, Cmd: markCmd, Started: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.abort)
	// 头部写 3.5 帧（第 4 帧只攒了一半、仍在内存里）。
	written := pattern(0, 3*frameSize+frameSize/2)
	w.Write(termproto.StreamStdout, written)
	w.Write(termproto.StreamStderr, []byte(markStderr+" tiny"))
	w.FlushTails()
	// 「崩溃」：不 Finish，直接用一个新的 Store 接管同一个目录。
	s2 := openStore(t, o)
	s2.SetEnc(r, "")
	lost := s2.RecoverOrphans("daemon_crash")
	if len(lost) != 1 || lost[0].State != termproto.RunLost || lost[0].Reason != "daemon_crash" {
		t.Fatalf("RecoverOrphans = %+v", lost)
	}
	m := lost[0]
	if m.Out.Head != int64(3*frameSize) {
		t.Fatalf("头部明文字节数应只算整帧: %d want %d", m.Out.Head, 3*frameSize)
	}
	if m.InlineOut != nil || m.InlineErr != nil {
		t.Fatalf("加密写盘的运行主机读不了自己的文件，不该补内联: %q", m.InlineOut)
	}
	if hit := plainFilesContaining(t, s2.dir(id), markCmd, markStderr); len(hit) > 0 {
		t.Fatalf("崩溃遗留的运行盘上出现了明文: %v", hit)
	}
	// 能读：头部整帧部分解开后是写入内容的前缀；元信息里的加密块还在，命令能被 Hub 解开。
	got, _, _ := hub.readAllPlain(t, s2, id, termproto.StreamStdout)
	if !bytes.HasPrefix(written, got) || len(got) < 3*frameSize {
		t.Fatalf("崩溃后读到 %d 字节，应是写入内容的前缀且不少于 3 帧", len(got))
	}
	disk, _ := readMeta(s2.dir(id))
	if sec := hub.openMeta(t, id, disk.Enc); sec.Cmd != markCmd {
		t.Fatalf("崩溃后命令 = %q", sec.Cmd)
	}
	if un := s2.Unreported(10); len(un) != 1 || un[0].Enc == nil {
		t.Fatalf("Unreported = %+v", un)
	}

	// 开头文件末尾若是写了一半的帧：截断它，同样只认整帧，读取不报错。
	logPath := filepath.Join(s2.dir(id), "stdout.log")
	fi, _ := os.Stat(logPath)
	if err := os.Truncate(logPath, fi.Size()-7); err != nil {
		t.Fatal(err)
	}
	if got := fileLogicalSize(logPath, true, true); got != int64(2*frameSize) {
		t.Fatalf("截断后折算的明文字节数 = %d, want %d", got, 2*frameSize)
	}
}

func TestSealedHeadWritesShortFinalFrameWhenCapReached(t *testing.T) {
	s, hub := openSealedStore(t, Options{HeadBytes: frameSize + 300, TailBytes: frameSize})
	id := newID(41)
	w := begin(t, s, 41)
	data := pattern(0, frameSize+300)
	w.Write(termproto.StreamStdout, data[:frameSize/2])
	w.Write(termproto.StreamStdout, data[frameSize/2:])
	// 头部写满的那一刻没攒满的尾巴就作为最后一帧落盘：文件 = 文件头 + 一整帧 + 一个短帧。
	fi, err := os.Stat(filepath.Join(s.dir(id), "stdout.log"))
	if err != nil || fi.Size() != int64(sealedPre+frameCT+300+recordcrypt.TagLen) {
		t.Fatalf("开头文件大小 = %v (%v)", fi, err)
	}
	got, _, _ := hub.readAllPlain(t, s, id, termproto.StreamStdout)
	if !bytes.Equal(got, data) {
		t.Fatalf("读到 %d 字节，写入 %d", len(got), len(data))
	}
}

func TestSealedLiveReadServesUnframedTailAsPlain(t *testing.T) {
	s, hub := openSealedStore(t, Options{HeadBytes: 8 * frameSize, TailBytes: frameSize})
	id := newID(51)
	w := begin(t, s, 51)
	data := pattern(0, frameSize+1234) // 一整帧已落盘 + 1234 字节还在内存里
	w.Write(termproto.StreamStdout, data)

	pg, err := s.Read(id, termproto.StreamStdout, 0, termproto.MaxRunDataFrame)
	if err != nil || pg.Sealed == nil || pg.Next != uint64(frameSize) {
		t.Fatalf("第一页应是已落盘的整帧: %+v err=%v", pg.Sealed, err)
	}
	pg, err = s.Read(id, termproto.StreamStdout, uint64(frameSize), termproto.MaxRunDataFrame)
	if err != nil || pg.Sealed != nil || !bytes.Equal(pg.Data, data[frameSize:]) || !pg.Running {
		t.Fatalf("未成帧的尾巴应以明文页回答: sealed=%v len=%d running=%v err=%v", pg.Sealed, len(pg.Data), pg.Running, err)
	}
	got, _, _ := hub.readAllPlain(t, s, id, termproto.StreamStdout)
	if !bytes.Equal(got, data) {
		t.Fatalf("整体读取不一致: %d vs %d", len(got), len(data))
	}
}

func TestSealedPolicyChangesOnlyAffectNewRuns(t *testing.T) {
	hub, r := newTestHub(t)
	s := openStore(t, Options{HeadBytes: 4 * frameSize, TailBytes: frameSize})
	begin1 := func(n int) *Writer { return begin(t, s, n) }

	a := begin1(61) // 明文开始
	s.SetEnc(r, "")
	a.Write(termproto.StreamStdout, pattern(0, 2*frameSize))
	b := begin1(62) // 加密开始
	s.SetEnc(nil, "")
	b.Write(termproto.StreamStdout, pattern(0, 2*frameSize))
	c := begin1(63) // 关闭之后开始
	c.Write(termproto.StreamStdout, pattern(0, 2*frameSize))
	for _, w := range []*Writer{a, b, c} {
		w.Finish(Finish{State: termproto.RunExited, Ended: time.Now()})
	}
	isSealed := func(n int) bool {
		raw, err := os.ReadFile(filepath.Join(s.dir(newID(n)), "stdout.log"))
		if err != nil {
			t.Fatal(err)
		}
		return bytes.HasPrefix(raw, []byte(magicHead))
	}
	if isSealed(61) || !isSealed(62) || isSealed(63) {
		t.Fatalf("各运行的形态不对: a=%v b=%v c=%v", isSealed(61), isSealed(62), isSealed(63))
	}
	for _, n := range []int{61, 62, 63} {
		got, _, _ := hub.readAllPlain(t, s, newID(n), termproto.StreamStdout)
		if !bytes.Equal(got, pattern(0, 2*frameSize)) {
			t.Fatalf("运行 %d 读到 %d 字节，内容不对", n, len(got))
		}
	}
	// 关着加密开始的运行（明文）与开着加密开始的运行（密文）的元信息各自正确。
	if m, _ := readMeta(s.dir(newID(61))); m.Enc != nil || m.Cmd == "" {
		t.Fatalf("明文运行的元信息不该有加密块: %+v", m)
	}
	if m, _ := readMeta(s.dir(newID(62))); m.Enc == nil || m.Cmd != "" {
		t.Fatalf("加密运行的元信息: %+v", m)
	}
}

func TestSealedUnusableRecipientNeverFallsBackToPlaintextFiles(t *testing.T) {
	s := openStore(t, Options{})
	s.SetEnc(nil, "invalid public key")
	id := newID(71)
	w, err := s.Begin(Meta{ID: id, Cmd: markCmd, Started: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.abort)
	if !w.mem {
		t.Fatal("接收方不可用时应只在内存里保留")
	}
	w.Write(termproto.StreamStdout, []byte(markStdout+" in memory\n"))
	w.FlushTails()
	if _, err := os.Stat(s.dir(id)); !os.IsNotExist(err) {
		t.Fatalf("不该在磁盘上留下任何东西: %v", err)
	}
	pg, err := s.Read(id, termproto.StreamStdout, 0, 1024)
	if err != nil || pg.Sealed != nil || !strings.Contains(string(pg.Data), markStdout) {
		t.Fatalf("内存里的输出应能以明文读到: %v %q", err, pg.Data)
	}
	w.Finish(Finish{State: termproto.RunExited, Ended: time.Now()})
	if _, err := os.Stat(s.dir(id)); !os.IsNotExist(err) {
		t.Fatalf("结束后也不该落盘: %v", err)
	}
}

// 边写边读：读到的每一页（含缺口之后）都必须解得开，且内容就是写进去的字节。
func TestSealedReadWhileWritingIsAlwaysConsistent(t *testing.T) {
	s, hub := openSealedStore(t, Options{HeadBytes: 3*frameSize + 77, TailBytes: 2*frameSize + 33})
	id := newID(81)
	w := begin(t, s, 81)
	const total = 20 * frameSize

	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(done)
		for off := 0; off < total; {
			n := min(total-off, 500+(off/97)%4000)
			w.Write(termproto.StreamStdout, pattern(off, n))
			off += n
			if off%(7*frameSize) < n {
				w.FlushTails()
			}
		}
	}()

	var off uint64
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		// 先看写入是否已结束，再读：只有「读开始之前就写完了」的那一页才允许当作终点。
		finished := false
		select {
		case <-done:
			finished = true
		default:
		}
		pg, err := s.Read(id, termproto.StreamStdout, off, termproto.MaxRunDataFrame)
		if err != nil {
			t.Fatal(err)
		}
		plain := hub.pagePlain(t, id, termproto.StreamStdout, pg)
		if len(plain) > 0 {
			want := pattern(int(pg.Off), len(plain))
			if !bytes.Equal(plain, want) {
				t.Fatalf("页 [%d,%d) 的内容与写入的不一致（sealed=%v gap=%v）", pg.Off, pg.Next, pg.Sealed != nil, pg.Gap)
			}
		}
		if pg.Next < pg.Off {
			t.Fatalf("Next(%d) < Off(%d)", pg.Next, pg.Off)
		}
		if pg.Next > off {
			off = pg.Next
		}
		if finished && off >= uint64(total) {
			break
		}
		if len(plain) == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	wg.Wait()
	if off < uint64(total) {
		t.Fatalf("只读到 %d / %d", off, total)
	}
}
