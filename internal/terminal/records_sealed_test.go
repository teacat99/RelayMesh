package terminal

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/record"
	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 加密终端记录的 Hub 侧测试（#329 第 2 期）：帧来自真实的记录引擎（与 Agent 里同一份代码），Hub 经 REST 分页解开。

func withRecordKeeper(k *recordkey.Keeper) envOption {
	return func(o *Options, _ *testEnv) { o.RecordKeeper = k }
}

func newActiveKeeper(t *testing.T) *recordkey.Keeper {
	t.Helper()
	k := recordkey.New(recordkey.Options{Enabled: true, EnvKey: randomSeedB64(t)})
	if !k.Active() {
		t.Fatal("测试用的记录密钥应处于 active")
	}
	return k
}

// sealedStore 是用真实记录引擎按 keeper 公钥封存记录的会话仓库；keeper 为 nil 时写明文。
func sealedStore(t *testing.T, keeper *recordkey.Keeper) *record.Store {
	t.Helper()
	s, err := record.Open(record.Options{
		Dir: t.TempDir(), MinFree: -1, FlushEvery: 20 * time.Millisecond, NoCompress: true, GCInterval: time.Hour, SegmentBytes: 64 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	setStoreKey(t, s, keeper)
	return s
}

func setStoreKey(t *testing.T, s *record.Store, keeper *recordkey.Keeper) {
	t.Helper()
	if keeper == nil {
		s.SetPolicy(record.Policy{})
		return
	}
	r, ok := keeper.Recipient()
	if !ok {
		t.Fatal("keeper 应处于 active")
	}
	s.SetPolicy(record.Policy{Enc: &r})
}

// recordFrameStats 统计假 Agent 发出的记录帧。
type recordFrameStats struct{ plain, sealed int }

// serveRecordFrames 与 Agent 里的 relay.serveRecordRead 逐帧一致（Agent 的版本与连接绑在一起，没法在这里直接调用；
// 真实 Agent 的整条链路由实验室端到端覆盖）：每页至多 MaxRecordFrameData-SealedFrameReserve 字节，累计发送的事件字节
// 达到请求上限或读到末尾就收尾，加密页带上密钥头并置 RecFlagSealed。mutate 非空时可在发出前改写帧（模拟篡改）。
func serveRecordFrames(s *record.Store, a *fakeAgent, m termproto.RecordRead, st *recordFrameStats, mutate func(*termproto.RecordChunk)) {
	limit := m.Max
	if limit <= 0 {
		limit = termproto.DefaultRecordRead
	}
	if limit > termproto.MaxRecordRead {
		limit = termproto.MaxRecordRead
	}
	seg, off := m.Seg, m.Off
	sent, first := 0, true
	for {
		pg, err := s.Read(m.SID, seg, off, termproto.MaxRecordFrameData-termproto.SealedFrameReserve)
		if err != nil {
			a.send(termproto.RecordFail{T: termproto.TRecordFail, Req: m.Req, Reason: termproto.RecReasonNotFound})
			return
		}
		var flags byte
		if pg.EOF {
			flags |= termproto.RecFlagEOF
		}
		if pg.Skipped && first {
			flags |= termproto.RecFlagSkipped
		}
		sent += len(pg.Data)
		last := pg.EOF || sent >= limit || len(pg.Data) == 0
		if last {
			flags |= termproto.RecFlagLast
		}
		data := pg.Data
		if pg.Header != nil {
			flags |= termproto.RecFlagSealed
			data = termproto.EncodeSealedRecordData(pg.Header, pg.Data)
			if st != nil {
				st.sealed++
			}
		} else if st != nil {
			st.plain++
		}
		c := termproto.RecordChunk{Req: m.Req, Flags: flags, Seg: pg.Seg, Off: pg.Off, NextSeg: pg.NextSeg, NextOff: pg.NextOff, Data: data}
		if mutate != nil {
			mutate(&c)
		}
		a.sendBinary(termproto.EncodeRecord(c))
		if last {
			return
		}
		seg, off, first = pg.NextSeg, pg.NextOff, false
	}
}

func (a *fakeAgent) setRecordHook(h func(a *fakeAgent, m termproto.RecordRead)) {
	a.mu.Lock()
	a.recHook = h
	a.mu.Unlock()
}

// readAllViaHub 像浏览器一样经 REST 分页读完一个会话：返回拼起来的事件字节与每页的字节数。
func readAllViaHub(t *testing.T, e *testEnv, hdr []string, code, sid string, max int) ([]byte, []int) {
	t.Helper()
	var all []byte
	var lens []int
	seg, off := "0", "0"
	for i := 0; i < 4000; i++ {
		status, h, body := e.callRaw("GET", recordPath(code, sid, "/data?seg="+seg+"&off="+off+"&max="+strconv.Itoa(max)), hdr...)
		if status != http.StatusOK {
			t.Fatalf("读取记录失败（第 %d 页）: %d %s", i+1, status, body)
		}
		all = append(all, body...)
		lens = append(lens, len(body))
		if h.Get("X-Rec-Eof") == "true" {
			return all, lens
		}
		nseg, noff := h.Get("X-Rec-Next-Seg"), h.Get("X-Rec-Next-Off")
		if nseg == seg && noff == off && len(body) == 0 {
			t.Fatalf("在 (%s,%s) 没有进展", seg, off)
		}
		seg, off = nseg, noff
	}
	t.Fatal("页数过多，分页没有收敛")
	return nil, nil
}

// outputOf 解码事件流（必须恰好解完），返回输出事件净荷的拼接。
func outputOf(t *testing.T, stream []byte) []byte {
	t.Helper()
	evs, used, err := record.DecodeEvents(stream)
	if err != nil || used != len(stream) {
		t.Fatalf("解码事件流: used=%d len=%d err=%v", used, len(stream), err)
	}
	var out []byte
	for _, ev := range evs {
		if ev.Kind == record.KindOutput {
			out = append(out, ev.Payload...)
		}
	}
	return out
}

// writeSession 往仓库里写一个会话：大量可压缩的行（让密文远小于明文）+ 一段不可压缩的随机数据；返回写入的全部输出。
func writeSession(t *testing.T, s *record.Store, sid string, lines int, marker string) []byte {
	t.Helper()
	w, state := s.Begin(record.Meta{SID: sid, Rows: 24, Cols: 80})
	if w == nil || state != record.StateOn {
		t.Fatalf("Begin = %v %q", w, state)
	}
	var want []byte
	writeLines(w, &want, 0, lines, marker)
	w.End(nil, "", "exit")
	return want
}

func writeLines(w *record.Writer, want *[]byte, from, to int, marker string) {
	for i := from; i < to; i++ {
		line := []byte(fmt.Sprintf("%s %05d %s\r\n", marker, i, strings.Repeat("abcdefgh", 8)))
		w.Output(line)
		*want = append(*want, line...)
		// Writer.Output 是非阻塞、会丢的（队列满就丢，保证绝不拖住终端）：紧凑循环里生产得比写协程快，
		// 机器忙的时候会把整行丢掉——全量回归里出现过一次丢 157 行（15072 字节），单独重跑 6 次都过。
		// 每 256 行等一次落盘，把在途事件压在队列容量（1024 个事件）以内，测试就不再依赖机器忙闲。
		if (i-from+1)%256 == 0 {
			w.Flush()
		}
	}
	w.Flush()
}

func TestRecordReadDecryptsSealedSegmentsFromTheRealEngine(t *testing.T) {
	keeper := newActiveKeeper(t)
	e := newTestEnv(t, withRecordKeeper(keeper))
	a := e.enrollAgent(testMeta("sealed-host"), "")
	hdr := e.admin()
	sid := e.openSession(a, hdr, "sealed")

	s := sealedStore(t, keeper)
	const marker = "SECRET-LINE-MARKER-1f2e"
	w, _ := s.Begin(record.Meta{SID: sid, Rows: 24, Cols: 80})
	var want []byte
	writeLines(w, &want, 0, 5000, marker) // 约 480 KiB 的小事件输出
	// 整块可压缩的大事件：密文只有几百字节、明文却是 32 KiB。Agent 按密文大小凑页，一页里能装上百个这样的事件（几 MiB 明文），
	// Hub 必须按明文大小在记录边界收页——这是本测试要钉住的预算。
	chunk := bytes.Repeat([]byte(marker+" 0123456789 "), 2048)[:record.MaxEventPayload]
	for i := 0; i < 80; i++ {
		w.Output(chunk)
		want = append(want, chunk...)
	}
	w.Resize(40, 120)
	big := make([]byte, 3*record.MaxEventPayload+17) // 不可压缩，会被切成多个事件
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	w.Output(big)
	want = append(want, big...)
	w.End(nil, "", "exit")

	var st recordFrameStats
	a.setRecordHook(func(a *fakeAgent, m termproto.RecordRead) { serveRecordFrames(s, a, m, &st, nil) })

	const max = 64 << 10
	all, lens := readAllViaHub(t, e, hdr, a.code, sid, max)
	if got := outputOf(t, all); !bytes.Equal(got, want) {
		t.Fatalf("解开后的输出与写入的不一致: got %d 字节，want %d 字节", len(got), len(want))
	}
	if !bytes.Contains(all, []byte(marker)) {
		t.Fatal("浏览器拿到的应是明文事件流")
	}
	if st.sealed == 0 || st.plain != 0 {
		t.Fatalf("加密策略下的会话应只发加密帧: %+v", st)
	}
	// 明文预算：可压缩的数据密文很小，Agent 一页会塞下很多事件；Hub 必须按明文大小在记录边界收页，
	// 不能因为密文只有 48 KiB 就把几百 KiB 的明文一次吐出去。
	for i, n := range lens {
		if n > max+termproto.MaxRecordPlainEvent {
			t.Fatalf("第 %d 页 %d 字节，超出了请求的 %d 字节加一个事件的余量", i+1, n, max)
		}
	}
	if min := len(all) / (max + termproto.MaxRecordPlainEvent); len(lens) < min {
		t.Fatalf("页数 %d 少于按预算应有的 %d", len(lens), min)
	}
}

func TestRecordReadMixedPlainAndSealedSegmentsReadInOrder(t *testing.T) {
	keeper := newActiveKeeper(t)
	e := newTestEnv(t, withRecordKeeper(keeper))
	a := e.enrollAgent(testMeta("mixed-host"), "")
	hdr := e.admin()
	sid := e.openSession(a, hdr, "mixed")

	s := sealedStore(t, nil) // 先明文
	w, _ := s.Begin(record.Meta{SID: sid, Rows: 24, Cols: 80})
	var want []byte
	writeLines(w, &want, 0, 1500, "BEFORE-ENCRYPTION")
	setStoreKey(t, s, keeper) // 管理员打开了加密：此后新事件封存（引擎会换到新分段，一个分段里不混格式）
	writeLines(w, &want, 1500, 3000, "AFTER-ENCRYPTION")
	setStoreKey(t, s, nil) // 又关掉：再换回明文分段，旧密文照读
	writeLines(w, &want, 3000, 3600, "BACK-TO-PLAIN")
	w.End(nil, "", "exit")

	var st recordFrameStats
	a.setRecordHook(func(a *fakeAgent, m termproto.RecordRead) { serveRecordFrames(s, a, m, &st, nil) })

	all, _ := readAllViaHub(t, e, hdr, a.code, sid, 64<<10)
	if got := outputOf(t, all); !bytes.Equal(got, want) {
		t.Fatalf("明文与密文分段混排时输出不一致: got %d 字节，want %d 字节", len(got), len(want))
	}
	if st.plain == 0 || st.sealed == 0 {
		t.Fatalf("应当既有明文帧也有加密帧: %+v", st)
	}
}

func TestRecordReadRefusesSealedRecordsItCannotOpen(t *testing.T) {
	type tc struct {
		name     string
		keeper   func(t *testing.T, sealing *recordkey.Keeper) *recordkey.Keeper // Hub 用的密钥
		mutate   func(t *testing.T) func(*termproto.RecordChunk)
		reason   string
		redirect bool // 让假 Agent 用另一个会话的帧回答
	}
	same := func(_ *testing.T, sealing *recordkey.Keeper) *recordkey.Keeper { return sealing }
	flipLastByte := func(t *testing.T) func(*termproto.RecordChunk) {
		return func(c *termproto.RecordChunk) {
			c.Data = append([]byte(nil), c.Data...)
			c.Data[len(c.Data)-1] ^= 0x01
		}
	}
	// splitFrame 把加密帧拆成密钥头与前两条记录的原始字节，供重排 / 重放用。
	splitFrame := func(t *testing.T, c *termproto.RecordChunk) (header, r1, r2, rest []byte) {
		t.Helper()
		header, events, err := termproto.DecodeSealedRecordData(c.Data)
		if err != nil {
			t.Fatal(err)
		}
		_, u1, err := termproto.NextSealedRecord(events)
		if err != nil {
			t.Fatal(err)
		}
		_, u2, err := termproto.NextSealedRecord(events[u1:])
		if err != nil {
			t.Fatalf("测试需要第一帧至少有两条记录: %v", err)
		}
		return header, events[:u1], events[u1 : u1+u2], events[u1+u2:]
	}
	cases := []tc{
		{name: "没有密钥", keeper: func(*testing.T, *recordkey.Keeper) *recordkey.Keeper { return nil }, reason: unreadableNoKey,
			mutate: func(*testing.T) func(*termproto.RecordChunk) { return nil }},
		{name: "换过密钥", keeper: func(t *testing.T, _ *recordkey.Keeper) *recordkey.Keeper { return newActiveKeeper(t) }, reason: unreadableMismatch,
			mutate: func(*testing.T) func(*termproto.RecordChunk) { return nil }},
		{name: "密文被改动", keeper: same, reason: unreadableCorrupt, mutate: flipLastByte},
		{name: "被搬到别的分段", keeper: same, reason: unreadableCorrupt, mutate: func(*testing.T) func(*termproto.RecordChunk) {
			return func(c *termproto.RecordChunk) { c.Seg++ }
		}},
		{name: "被搬到别的会话", keeper: same, reason: unreadableCorrupt, redirect: true,
			mutate: func(*testing.T) func(*termproto.RecordChunk) { return nil }},
		{name: "记录被重排", keeper: same, reason: unreadableCorrupt, mutate: func(t *testing.T) func(*termproto.RecordChunk) {
			return func(c *termproto.RecordChunk) {
				header, r1, r2, rest := splitFrame(t, c)
				ev := append(append(append([]byte(nil), r2...), r1...), rest...)
				c.Data = termproto.EncodeSealedRecordData(header, ev)
			}
		}},
		{name: "记录被重放", keeper: same, reason: unreadableCorrupt, mutate: func(t *testing.T) func(*termproto.RecordChunk) {
			return func(c *termproto.RecordChunk) {
				header, r1, r2, rest := splitFrame(t, c)
				ev := append(append(append(append([]byte(nil), r1...), r1...), r2...), rest...)
				c.Data = termproto.EncodeSealedRecordData(header, ev)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sealing := newActiveKeeper(t)
			e := newTestEnv(t, withRecordKeeper(c.keeper(t, sealing)))
			a := e.enrollAgent(testMeta("refuse-host"), "")
			hdr := e.admin()
			sid := e.openSession(a, hdr, "victim")
			other := e.openSession(a, hdr, "other")

			s := sealedStore(t, sealing)
			writeSession(t, s, sid, 400, "REFUSE-MARKER")
			writeSession(t, s, other, 400, "OTHER-MARKER")

			mutate := c.mutate(t)
			a.setRecordHook(func(a *fakeAgent, m termproto.RecordRead) {
				if c.redirect {
					m.SID = other
				}
				serveRecordFrames(s, a, m, nil, mutate)
			})

			status, _, body := e.callRaw("GET", recordPath(a.code, sid, "/data?seg=0&off=0&max=65536"), hdr...)
			if status != http.StatusConflict {
				t.Fatalf("解不开的加密记录应返回 409，得到 %d %s", status, body)
			}
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("响应不是 JSON: %v %s", err, body)
			}
			if got["code"] != "record_unreadable" || got["reason"] != c.reason {
				t.Fatalf("应给出 record_unreadable / %s: %s", c.reason, body)
			}
			if msg, _ := got["error"].(string); !strings.Contains(msg, "已加密") || !strings.Contains(msg, "解不开") {
				t.Fatalf("应给出清楚的中文说明: %q", msg)
			}
			// 失败时一个字节的明文都不能漏出去，响应里也不能带记录内容。
			if bytes.Contains(body, []byte("MARKER")) {
				t.Fatalf("错误响应里不该有记录内容: %s", body)
			}
		})
	}
}

func TestRecordReadMalformedSealedFramesAreProtocolErrors(t *testing.T) {
	keeper := newActiveKeeper(t)
	valid := func() []byte { // 一个格式正确的加密帧，用来改坏
		s := sealedStore(t, keeper)
		sid := strings.Repeat("a", 32)
		writeSession(t, s, sid, 50, "X")
		pg, err := s.Read(sid, 0, 0, termproto.MaxRecordFrameData-termproto.SealedFrameReserve)
		if err != nil || pg.Header == nil {
			t.Fatalf("读加密页: %v", err)
		}
		return termproto.EncodeSealedRecordData(pg.Header, pg.Data)
	}()
	hdrLen := int(valid[0])<<8 | int(valid[1])
	cases := map[string][]byte{
		"帧太短":          {0x00},
		"密钥头长度为 0":     {0x00, 0x00, 0x01, 0x02},
		"密钥头长度超出数据":    {0x01, 0xff, 0x01},
		"没有任何记录却声称加密":  valid[:2+hdrLen],
		"记录长度前缀不合法":    append(append([]byte(nil), valid[:2+hdrLen]...), 0x00),
		"记录长度超过剩余数据":   append(append([]byte(nil), valid[:2+hdrLen]...), 0x7f, 0x01),
		"记录长度前缀是超大的整数": append(append([]byte(nil), valid[:2+hdrLen]...), 0xff, 0xff, 0xff, 0xff, 0x0f),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			e := newTestEnv(t, withRecordKeeper(keeper))
			a := e.enrollAgent(testMeta("malformed-host"), "")
			hdr := e.admin()
			sid := e.openSession(a, hdr, "bad")
			a.setRecordHook(func(a *fakeAgent, m termproto.RecordRead) {
				a.sendBinary(termproto.EncodeRecord(termproto.RecordChunk{
					Req: m.Req, Flags: termproto.RecFlagSealed | termproto.RecFlagLast | termproto.RecFlagEOF, Seg: 1, NextSeg: 1, Data: data,
				}))
			})
			status, _, body := e.callRaw("GET", recordPath(a.code, sid, "/data?seg=0&off=0&max=65536"), hdr...)
			// 「没有任何记录」是合法的空页（EOF），其余都是格式错误：502 agent_refused。
			if name == "没有任何记录却声称加密" {
				if status != http.StatusOK || len(body) != 0 {
					t.Fatalf("没有记录的加密帧应是空页: %d %q", status, body)
				}
				return
			}
			if status != http.StatusBadGateway {
				t.Fatalf("格式错误的加密帧应返回 502，得到 %d %s", status, body)
			}
			if !strings.Contains(string(body), "agent_refused") {
				t.Fatalf("应是 agent_refused: %s", body)
			}
		})
	}
}

// policiesOf 返回主机被批准时随 approved 下发的策略，以及它断线重连时随 welcome 下发的策略。
func policiesOf(t *testing.T, e *testEnv, name string) (approved, welcome termproto.Policy, reconnected *fakeAgent) {
	t.Helper()
	meta := testMeta(name)
	a := e.enrollAgent(meta, "")
	approved = approvedPolicy(a)
	a.close()
	eventually(t, 2*time.Second, "离线", func() bool { return e.hub.onlineAgent(a.code) == nil })
	b := e.connectEnabled(a.priv, meta)
	return approved, b.welcome.Policy, b
}

func TestPolicyCarriesRecEncRecipientOnlyWhileTheKeeperIsActive(t *testing.T) {
	t.Run("密钥可用", func(t *testing.T) {
		seed := randomSeedB64(t)
		keeper := recordkey.New(recordkey.Options{Enabled: true, EnvKey: seed})
		e := newTestEnv(t, withRecordKeeper(keeper))
		approved, welcome, b := policiesOf(t, e, "enc-host")
		r, ok := keeper.Recipient()
		if !ok {
			t.Fatal("keeper 应有接收方")
		}
		for name, p := range map[string]termproto.Policy{"approved": approved, "welcome": welcome} {
			enc := p.RecEnc
			if enc == nil {
				t.Fatalf("开关开着且密钥可用时 %s 应带加密接收方: %+v", name, p)
			}
			pub, err := base64.StdEncoding.DecodeString(enc.Pub)
			if err != nil || !bytes.Equal(pub, keeper.PublicKey()) || enc.KID != recordcrypt.KIDHex(r.KID) {
				t.Fatalf("%s 的接收方应是 keeper 的公钥与指纹: %+v err=%v", name, enc, err)
			}
			// 公钥可以下发，种子及私钥绝不能出现在策略里。
			raw, _ := json.Marshal(p)
			if strings.Contains(string(raw), seed) || strings.Contains(string(raw), strings.TrimRight(seed, "=")) {
				t.Fatalf("%s 里不该有密钥种子", name)
			}
		}
		// 握手后「补推一次」只在策略真的变了时才发：RecEnc 是指针，不能因为地址不同就每次都补推。
		for i := 0; i < 30; i++ {
			b.mu.Lock()
			n := len(b.policies)
			b.mu.Unlock()
			if n != 0 {
				t.Fatalf("策略没变，握手后不该再补推（收到 %d 条）", n)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	for name, keeper := range map[string]func(t *testing.T) *recordkey.Keeper{
		"没有 keeper": func(*testing.T) *recordkey.Keeper { return nil },
		"开关开着但没有密钥": func(*testing.T) *recordkey.Keeper { return recordkey.New(recordkey.Options{Enabled: true}) },
		"开关关着": func(t *testing.T) *recordkey.Keeper {
			return recordkey.New(recordkey.Options{Enabled: false, EnvKey: randomSeedB64(t)})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTestEnv(t, withRecordKeeper(keeper(t)))
			approved, welcome, _ := policiesOf(t, e, "plain-host")
			// 没有可用密钥时绝不能下发加密要求，否则主机会因为「要加密却没有公钥」暂停记录。
			if approved.RecEnc != nil || welcome.RecEnc != nil {
				t.Fatalf("此时不该要求加密: approved=%+v welcome=%+v", approved, welcome)
			}
		})
	}
}

func TestStatusReportsRecEncHostCoverage(t *testing.T) {
	keeper := newActiveKeeper(t)
	e := newTestEnv(t, withRecordKeeper(keeper))
	oldHost := e.enrollAgent(testMeta("old-agent"), "")
	newHost := e.enrollAgent(testMeta("new-agent"), "")
	oldHost.send(termproto.Holder{T: termproto.THolder, State: termproto.HolderReady, Persistent: true, Caps: []string{"policy", "drain", "lost", termproto.HolderCapRecLines}})
	newHost.send(termproto.Holder{T: termproto.THolder, State: termproto.HolderReady, Persistent: true, Caps: []string{"policy", "drain", "lost", termproto.HolderCapRecLines, termproto.HolderCapRecEnc}})
	eventually(t, 2*time.Second, "两台主机的守护进程状态都已登记", func() bool {
		o, n := e.hub.onlineAgent(oldHost.code), e.hub.onlineAgent(newHost.code)
		return o != nil && n != nil && o.hasHolderCap(termproto.HolderCapRecLines) && n.hasHolderCap(termproto.HolderCapRecEnc)
	})
	rs := runStorageOf(t, e)
	hosts, _ := rs["hosts"].(map[string]any)
	if hosts["online"] != float64(2) || hosts["enabled"] != float64(1) || hosts["unsupported"] != float64(1) {
		t.Fatalf("应报告 2 台在线、1 台已启用、1 台未升级: %v", rs)
	}
}

func TestStatusOmitsRecEncHostCoverageWhenNotRequired(t *testing.T) {
	e := newTestEnv(t)
	e.enrollAgent(testMeta("host"), "")
	if rs := runStorageOf(t, e); rs["hosts"] != nil {
		t.Fatalf("Hub 不要求加密时不该返回主机覆盖情况: %v", rs)
	}
}
