package recordcrypt

import (
	"bytes"
	"compress/flate"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
)

// testHub 是测试用的 Hub：持有私钥并实现 Unwrapper。
type testHub struct {
	priv *ecdh.PrivateKey
	rcpt Recipient
}

func (h *testHub) UnwrapDEK(header []byte) ([]byte, error) { return UnwrapDEK(h.priv, header) }

func newTestHub(t testing.TB) *testHub {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRecipient("", priv.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return &testHub{priv: priv, rcpt: r}
}

func mustSealer(t testing.TB, h *testHub, ctx string) *Sealer {
	t.Helper()
	s, err := NewSealer(h.rcpt, []byte(ctx))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustOpener(t testing.TB, h *testHub, hdr []byte, ctx string) *Opener {
	t.Helper()
	o, err := NewOpener(hdr, h, []byte(ctx))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func randBytes(t testing.TB, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func compressible(n int) []byte {
	return bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog\r\n"), n/44+1)[:n]
}

func TestRoundTripEvents(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "sid-1|3")
	o := mustOpener(t, hub, s.Header(), "sid-1|3")

	var plains [][]byte
	for _, n := range []int{0, 1, 5, 127, 128, 129, 1000, 4096, 20000, DefaultMaxPlain} {
		plains = append(plains, randBytes(t, n), compressible(n))
	}
	var bodies [][]byte
	for _, p := range plains {
		bodies = append(bodies, s.Seal(p))
	}
	for i, body := range bodies {
		seq, got, err := o.Open(body)
		if err != nil {
			t.Fatalf("事件 %d 解不开: %v", i, err)
		}
		if seq != uint64(i) {
			t.Fatalf("事件 %d 的序号 = %d", i, seq)
		}
		if !bytes.Equal(got, plains[i]) {
			t.Fatalf("事件 %d 的明文不一致（长度 %d vs %d）", i, len(got), len(plains[i]))
		}
		if len(body) > len(plains[i])+MaxOverhead {
			t.Fatalf("事件 %d 的开销 %d 超过上限 %d", i, len(body)-len(plains[i]), MaxOverhead)
		}
	}
	if s.Seq() != uint64(len(plains)) {
		t.Fatalf("Seq = %d，想要 %d", s.Seq(), len(plains))
	}
}

func TestCompressionOnlyWhenItPays(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "c")
	rep := compressible(8000)
	if body := s.Seal(rep); len(body) >= len(rep)/2 {
		t.Fatalf("可压缩的 8000 字节应该明显变小，实际密文 %d 字节", len(body))
	}
	inc := randBytes(t, 8000)
	if body := s.Seal(inc); len(body) > len(inc)+MaxOverhead {
		t.Fatalf("不可压缩的数据不该膨胀超过固定开销，实际 %d → %d", len(inc), len(body))
	}
	short := compressible(100)
	if body := s.Seal(short); len(body) != 1+1+len(short)+TagLen { // 序号 1 字节（uvarint）+ 标志 1 + 标签
		t.Fatalf("短事件不该被压缩，密文 %d 字节", len(body))
	}
}

func TestHeaderLayout(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "x")
	hdr := s.Header()
	if len(hdr) != HeaderLen || HeaderLen != 101 {
		t.Fatalf("密钥头长度 = %d（HeaderLen=%d），想要 101", len(hdr), HeaderLen)
	}
	h, err := ParseHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if h.Version != Version || h.KID != hub.rcpt.KID {
		t.Fatalf("头部字段不对: %+v", h)
	}
	// 两个文件的头不同（临时密钥、DEK 与 nonce 都是新的）。
	if bytes.Equal(hdr, mustSealer(t, hub, "x").Header()) {
		t.Fatal("两次建立的密钥头竟然相同")
	}
}

func TestHeaderTamperIsRejectedAtEveryByte(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "x")
	for i := 0; i < HeaderLen; i++ {
		bad := append([]byte(nil), s.Header()...)
		bad[i] ^= 0x01
		if _, err := NewOpener(bad, hub, []byte("x")); err == nil {
			t.Fatalf("改动密钥头第 %d 字节后竟然还能建立 Opener", i)
		}
	}
	for _, n := range []int{0, 1, HeaderLen - 1, HeaderLen + 1} {
		b := make([]byte, n)
		if n > 0 {
			b[0] = Version
		}
		if _, err := NewOpener(b, hub, nil); !errors.Is(err, ErrBadHeader) {
			t.Fatalf("长度 %d 的头应判为 ErrBadHeader，得到 %v", n, err)
		}
	}
}

func TestWrongHubKeyIsReported(t *testing.T) {
	a, b := newTestHub(t), newTestHub(t)
	s := mustSealer(t, a, "x")
	if _, err := NewOpener(s.Header(), b, []byte("x")); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("用别的 Hub 的私钥应得到 ErrKeyMismatch，得到 %v", err)
	}
}

func TestEventTamperIsRejectedAtEveryByte(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "ctx")
	o := mustOpener(t, hub, s.Header(), "ctx")
	body := s.Seal([]byte("secret terminal output"))
	for i := range body {
		bad := append([]byte(nil), body...)
		bad[i] ^= 0x80
		if _, _, err := o.Open(bad); err == nil {
			t.Fatalf("改动密文体第 %d 字节后竟然还能解开", i)
		}
	}
	for _, n := range []int{0, 1, 2, len(body) - 1} {
		if _, _, err := o.Open(body[:n]); err == nil {
			t.Fatalf("截断到 %d 字节后竟然还能解开", n)
		}
	}
}

func TestSequenceAndContextBinding(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "sid|1")
	o := mustOpener(t, hub, s.Header(), "sid|1")
	b0, b1 := s.Seal([]byte("zero")), s.Seal([]byte("one"))

	// 把事件 1 的序号前缀换成 0（nonce / AAD 随之错位）。
	swapped := append([]byte{0}, b1[1:]...)
	if _, _, err := o.Open(swapped); err == nil {
		t.Fatal("改了序号的事件竟然还能解开")
	}
	// 同一个密钥头、不同的上下文（别的会话 / 别的分段）。
	other := mustOpener(t, hub, s.Header(), "sid|2")
	if _, _, err := other.Open(b0); err == nil {
		t.Fatal("上下文不同竟然还能解开")
	}
	if _, _, err := o.Open(b0); err != nil {
		t.Fatalf("原上下文应能解开: %v", err)
	}
}

func TestEventsCannotBeReplayedIntoAnotherFile(t *testing.T) {
	hub := newTestHub(t)
	a, b := mustSealer(t, hub, "same"), mustSealer(t, hub, "same")
	body := a.Seal([]byte("from file A"))
	ob := mustOpener(t, hub, b.Header(), "same")
	if _, _, err := ob.Open(body); err == nil {
		t.Fatal("别的文件（不同 DEK）的事件竟然能被解开")
	}
}

func TestNoPlaintextInCiphertextOrHeader(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "ctx")
	const marker = "TOP-SECRET-MARKER-9f3a"
	big := strings.Repeat(marker+"\n", 400)
	for _, p := range []string{marker, big} {
		body := s.Seal([]byte(p))
		if bytes.Contains(body, []byte(marker)) || bytes.Contains(s.Header(), []byte(marker)) {
			t.Fatal("密文或密钥头里出现了明文标记")
		}
	}
}

func TestIdenticalPlaintextsGiveDifferentCiphertexts(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "ctx")
	seen := map[string]bool{}
	for i := 0; i < 500; i++ {
		c := string(s.Seal([]byte("same")))
		if seen[c] {
			t.Fatal("相同明文产生了相同密文（nonce 重复）")
		}
		seen[c] = true
	}
}

func TestDecompressionBombIsRefused(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "bomb")
	o := mustOpener(t, hub, s.Header(), "bomb")

	var zbuf bytes.Buffer
	w, _ := flate.NewWriter(&zbuf, flate.BestCompression)
	_, _ = w.Write(make([]byte, 8<<20))
	_ = w.Close()
	if zbuf.Len() > 64<<10 {
		t.Fatalf("测试前提不成立：8 MiB 的零只该压成很小一块，实际 %d", zbuf.Len())
	}
	// 手工封一个「标志位 = 压缩」的事件，里面是会膨胀成 8 MiB 的数据。
	seq := uint64(0)
	body := binary.AppendUvarint(nil, seq)
	nonce := seqNonce(seq)
	plain := append([]byte{flagDeflate}, zbuf.Bytes()...)
	body = s.aead.Seal(body, nonce[:], plain, contextAAD(aadEvent, s.ctx, seq))
	if _, _, err := o.Open(body); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("压缩炸弹应判为 ErrTooLarge，得到 %v", err)
	}
	// 一个声明为「原样」却超过上限的事件也要拒绝。
	seq = 1
	body = binary.AppendUvarint(nil, seq)
	nonce = seqNonce(seq)
	body = s.aead.Seal(body, nonce[:], append([]byte{flagRaw}, make([]byte, DefaultMaxPlain+1)...), contextAAD(aadEvent, s.ctx, seq))
	if _, _, err := o.Open(body); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("超长的原样事件应判为 ErrTooLarge，得到 %v", err)
	}
	// 上限可调。
	o.SetMaxPlain(DefaultMaxPlain * 4)
	if _, got, err := o.Open(body); err != nil || len(got) != DefaultMaxPlain+1 {
		t.Fatalf("调大上限后应能解开: n=%d err=%v", len(got), err)
	}
}

func TestFrames(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "run|stdout")
	o := mustOpener(t, hub, s.Header(), "run|stdout")
	frames := [][]byte{randBytes(t, 16<<10), randBytes(t, 16<<10), randBytes(t, 123)}
	var sealed [][]byte
	for i, f := range frames {
		c := s.SealFrame(uint64(i), f)
		if len(c) != len(f)+TagLen {
			t.Fatalf("帧 %d 密文长度 = %d，想要明文 + %d", i, len(c), TagLen)
		}
		sealed = append(sealed, c)
	}
	for i := range frames {
		got, err := o.OpenFrame(uint64(i), sealed[i])
		if err != nil || !bytes.Equal(got, frames[i]) {
			t.Fatalf("帧 %d 解不开或不一致: %v", i, err)
		}
	}
	if _, err := o.OpenFrame(1, sealed[0]); err == nil {
		t.Fatal("帧号不对竟然还能解开（重排应该被发现）")
	}
	if _, err := mustOpener(t, hub, s.Header(), "run|stderr").OpenFrame(0, sealed[0]); err == nil {
		t.Fatal("上下文（流）不对竟然还能解开")
	}
}

func TestRecipientValidation(t *testing.T) {
	hub := newTestHub(t)
	pub := hub.priv.PublicKey().Bytes()
	kid := KIDHex(KIDOf(pub))
	if _, err := NewRecipient(kid, pub); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRecipient("", pub); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRecipient("0000000000000000", pub); !errors.Is(err, ErrBadRecipient) {
		t.Fatalf("指纹不符应报错，得到 %v", err)
	}
	if _, err := NewRecipient("", pub[:31]); !errors.Is(err, ErrBadRecipient) {
		t.Fatalf("长度不对应报错，得到 %v", err)
	}
	// 低阶点（全零）：ECDH 结果全零，必须拒绝，不能悄悄生成一把任何人都能推出的密钥。
	zero := Recipient{}
	if _, err := NewSealer(zero, nil); !errors.Is(err, ErrBadRecipient) {
		t.Fatalf("全零公钥应判为 ErrBadRecipient，得到 %v", err)
	}
}

func TestKIDOfIsSHA256Prefix(t *testing.T) {
	pub := randBytes(t, PubLen)
	sum := sha256.Sum256(pub)
	if got := KIDOf(pub); !bytes.Equal(got[:], sum[:KIDLen]) {
		t.Fatalf("KIDOf 不是 SHA-256 的前 %d 字节", KIDLen)
	}
}

func TestConcurrentSealGivesUniqueSequences(t *testing.T) {
	hub := newTestHub(t)
	s := mustSealer(t, hub, "race")
	o := mustOpener(t, hub, s.Header(), "race")
	const workers, per = 8, 200
	var mu sync.Mutex
	seen := map[uint64]bool{}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				body := s.Seal([]byte("event"))
				seq, got, err := o.Open(body)
				mu.Lock()
				if err != nil || string(got) != "event" || seen[seq] {
					t.Errorf("并发封装出问题：seq=%d err=%v 重复=%v", seq, err, seen[seq])
				}
				seen[seq] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seen) != workers*per {
		t.Fatalf("序号个数 = %d，想要 %d", len(seen), workers*per)
	}
}

// TestGoldenFormat 钉住密钥头与事件的字节布局：格式一旦发布，这个测试就不能改（改了就是不兼容）。
func TestGoldenFormat(t *testing.T) {
	hubSeed := bytes.Repeat([]byte{0x11}, 32)
	ephSeed := bytes.Repeat([]byte{0x22}, 32)
	hubPriv, err := ecdh.X25519().NewPrivateKey(hubSeed)
	if err != nil {
		t.Fatal(err)
	}
	ephPriv, err := ecdh.X25519().NewPrivateKey(ephSeed)
	if err != nil {
		t.Fatal(err)
	}
	// DEK 与 nonce 来自 randReader：前 32 字节是 DEK，接着 12 字节是封装用的 nonce。
	stream := make([]byte, 0, 44)
	for i := 0; i < 44; i++ {
		stream = append(stream, byte(0x40+i))
	}
	oldRand, oldEph := randReader, newEphemeral
	randReader = bytes.NewReader(stream)
	newEphemeral = func() (*ecdh.PrivateKey, error) { return ephPriv, nil }
	t.Cleanup(func() { randReader, newEphemeral = oldRand, oldEph })

	r, err := NewRecipient("", hubPriv.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSealer(r, []byte("sid|1"))
	if err != nil {
		t.Fatal(err)
	}
	hdr := hex.EncodeToString(s.Header())
	ev0 := hex.EncodeToString(s.Seal([]byte("hello")))
	ev1 := hex.EncodeToString(s.Seal(bytes.Repeat([]byte("a"), 1000)))
	fr0 := hex.EncodeToString(s.SealFrame(7, []byte("frame")))

	const (
		wantHdr = "01d19bf3f082782c870faa684ed28867b97f4a6a2dee5df8ce974e76b7018e3f22a1c4cf2678570f20606162636465666768696a6be30bae171b1f710afd9ac8cf72183b3c61133360bb483eaa09ad285368086666eb8ae62e3a4e16ff92d9fd64572f9f56"
		wantEv0 = "005a5c5514f807e7f96f2274947903ec2c921fbb2e801d"
		wantEv1 = "01b242b3b082a6e44112bb5f35a91195b6d5bc179904ed9b88f88d9bc9d6b7fb5775f6aba0a5b32f"
		wantFr0 = "3bf6edbaa3093c070066c8a24d2658ab26d9ccdf50"
	)
	for name, p := range map[string][2]string{"密钥头": {hdr, wantHdr}, "事件 0": {ev0, wantEv0}, "事件 1": {ev1, wantEv1}, "帧": {fr0, wantFr0}} {
		if p[0] != p[1] {
			t.Errorf("%s 的字节布局变了：\n got  %s\n want %s", name, p[0], p[1])
		}
	}
	// 用同一把 Hub 私钥解开，证明 golden 本身是自洽的。
	hub := &testHub{priv: hubPriv, rcpt: r}
	o := mustOpener(t, hub, s.Header(), "sid|1")
	if _, got, err := o.Open(mustHex(t, ev0)); err != nil || string(got) != "hello" {
		t.Fatalf("golden 事件 0 解不开: %v", err)
	}
	if _, got, err := o.Open(mustHex(t, ev1)); err != nil || len(got) != 1000 {
		t.Fatalf("golden 事件 1 解不开: %v", err)
	}
	if got, err := o.OpenFrame(7, mustHex(t, fr0)); err != nil || string(got) != "frame" {
		t.Fatalf("golden 帧解不开: %v", err)
	}
}

func mustHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func BenchmarkSeal4K(b *testing.B) {
	hub := newTestHub(b)
	s := mustSealer(b, hub, "bench")
	p := compressible(4096)
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = s.Seal(p)
	}
}
