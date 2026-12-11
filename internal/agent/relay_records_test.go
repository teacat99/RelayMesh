package agent

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/agent/record"
	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

type recHub struct{ priv *ecdh.PrivateKey }

func (h recHub) UnwrapDEK(header []byte) ([]byte, error) {
	return recordcrypt.UnwrapDEK(h.priv, header)
}

// collectRecordFrames 读取一次 record_read 应答的全部帧（直到带 Last 标志的那一帧）。
func collectRecordFrames(t *testing.T, g *relayRig) []termproto.RecordChunk {
	t.Helper()
	var out []termproto.RecordChunk
	for i := 0; i < 1000; i++ {
		typ, data := g.next()
		if typ != websocket.MessageBinary {
			t.Fatalf("期望二进制记录帧，收到文本帧: %s", data)
		}
		c, err := termproto.DecodeRecord(data)
		if err != nil {
			t.Fatalf("DecodeRecord: %v（整帧 %d 字节）", err, len(data))
		}
		out = append(out, c)
		if c.Flags&termproto.RecFlagLast != 0 {
			return out
		}
	}
	t.Fatal("帧太多")
	return nil
}

// 加密分段经 record_read 发出：每一帧都带 Sealed 标志、自带密钥头，单帧就能被 Hub 独立解开；整帧不超过上限；
// 明文分段与加密分段混合时，帧按分段切开、各用各的标志。
func TestRecordReadSendsSealedFramesThatDecryptIndependently(t *testing.T) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rcpt, err := recordcrypt.NewRecipient("", priv.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	hub := recHub{priv: priv}

	st, err := record.Open(record.Options{
		Dir: t.TempDir(), MinFree: -1, NoCompress: true, FlushEvery: 10 * time.Millisecond, GCInterval: time.Hour,
		SegmentBytes: 64 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	sid := strings.Repeat("ab", 16)
	w, _ := st.Begin(record.Meta{SID: sid, Rows: 24, Cols: 80})
	var want bytes.Buffer
	emit := func(n int, tag string) {
		for i := 0; i < n; i++ {
			line := []byte(tag + strings.Repeat("0123456789", 20) + "\r\n")
			w.Output(line)
			want.Write(line)
			// Output 是非阻塞的：写协程的队列（1024 项）满了就丢——宁可丢输出，也不拖住终端。这条用例要的是「每一行都在」，
			// 所以每攒一批就等写协程刷盘；不然在 -race 这类慢环境里，生产者会跑在写协程前面，读回来的输出缺掉一截。
			if i%200 == 199 {
				w.Flush()
			}
		}
	}
	emit(400, "plain-") // 约 85 KiB 明文：跨过一个分段
	st.SetPolicy(record.Policy{Enc: &rcpt})
	w.Flush()
	emit(1500, "sealed-") // 约 320 KiB：多个加密分段、多帧
	w.End(nil, "", "exit")

	g := newRelayRig(t, nil)
	g.r.setRecords(st)
	g.r.handleRecordRead(termproto.RecordRead{T: termproto.TRecordRead, Req: 7, SID: sid, Max: termproto.MaxRecordRead})

	var got bytes.Buffer
	var sealedFrames, plainFrames int
	seg, off := uint32(0), uint32(0)
	for round := 0; round < 100; round++ {
		frames := collectRecordFrames(t, g)
		for _, c := range frames {
			if len(c.Data) > termproto.MaxRecordFrameData {
				t.Fatalf("帧数据 %d 字节超过上限", len(c.Data))
			}
			if c.Flags&termproto.RecFlagSealed != 0 {
				sealedFrames++
				hdr, events, err := termproto.DecodeSealedRecordData(c.Data)
				if err != nil {
					t.Fatal(err)
				}
				op, err := recordcrypt.NewOpener(hdr, hub, termproto.RecordSealContext(sid, c.Seg))
				if err != nil {
					t.Fatalf("单帧应能独立建立 Opener: %v", err)
				}
				op.SetMaxPlain(termproto.MaxRecordPlainEvent)
				for len(events) > 0 {
					body, used, err := termproto.NextSealedRecord(events)
					if err != nil {
						t.Fatal(err)
					}
					_, plain, err := op.Open(body)
					if err != nil {
						t.Fatalf("解开: %v", err)
					}
					ev, _, err := record.DecodeEvent(plain)
					if err != nil {
						t.Fatal(err)
					}
					if ev.Kind == record.KindOutput {
						got.Write(ev.Payload)
					}
					events = events[used:]
				}
			} else {
				plainFrames++
				es, _, err := record.DecodeEvents(c.Data)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range es {
					if e.Kind == record.KindOutput {
						got.Write(e.Payload)
					}
				}
			}
		}
		last := frames[len(frames)-1]
		if last.Flags&termproto.RecFlagEOF != 0 {
			break
		}
		seg, off = last.NextSeg, last.NextOff
		g.r.handleRecordRead(termproto.RecordRead{T: termproto.TRecordRead, Req: uint32(8 + round), SID: sid, Seg: seg, Off: off, Max: termproto.MaxRecordRead})
	}
	if !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatalf("读回的输出不一致: got %d 字节，want %d 字节", got.Len(), want.Len())
	}
	if sealedFrames < 3 || plainFrames < 1 {
		t.Fatalf("sealedFrames=%d plainFrames=%d：应同时有明文帧与多个加密帧", sealedFrames, plainFrames)
	}
}
