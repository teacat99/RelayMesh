// Package recordcrypt 实现终端记录的「信封加密」（#329 第 2 期）：
// 写入方（Agent）只持有 Hub 的**公钥**，因此只能加密、不能解密；解密只能由持有私钥的 Hub 完成。
//
// 做法（密封盒的变体，全部是 Go 标准库）：
//   - 每个文件（会话分段 / 运行输出文件）生成一把随机数据密钥 DEK；
//   - 用「临时 X25519 密钥 × Hub 公钥」做 ECDH，经 HKDF 得到封装密钥 KEK，再用 KEK 以 AES-256-GCM 封装 DEK，
//     封装结果（密钥头，HeaderLen 字节）写在文件开头；临时私钥与 KEK 用完即弃；
//   - 内容按「事件」或「定长帧」用 DEK 做 AES-256-GCM：nonce 由单调序号构成（同一把 DEK 下绝不重复），
//     AAD 绑定上下文（会话 / 运行编号、分段号等）与序号，防止搬动、重排与跨文件替换。
//
// 本包是纯密码学：不读写文件、不关心事件格式。调用方负责把密钥头与密文放进自己的文件格式里。
// 格式一旦发布就不能改动——golden 测试钉住了密钥头与事件的字节布局。
package recordcrypt

import (
	"bytes"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
)

// 格式常量。
const (
	// Version 是密钥头的版本号。
	Version byte = 1
	// KIDLen 是密钥指纹的字节数：SHA-256(Hub 公钥) 的前 8 字节。
	KIDLen = 8
	// PubLen 是 X25519 公钥的字节数。
	PubLen = 32
	// DEKLen 是数据密钥的字节数。
	DEKLen = 32
	// NonceLen 是 AES-GCM nonce 的字节数。
	NonceLen = 12
	// TagLen 是 AES-GCM 认证标签的字节数。
	TagLen = 16
	// HeaderLen 是密钥头的字节数：版本 1 + kid 8 + 临时公钥 32 + nonce 12 + 封装后的 DEK（32 + 16 标签）。
	HeaderLen = 1 + KIDLen + PubLen + NonceLen + DEKLen + TagLen
	// MaxSeqLen 是 uvarint 编码的序号最多占的字节数。
	MaxSeqLen = binary.MaxVarintLen64
	// MaxOverhead 是 Seal 的密文相对明文最多多出的字节数：序号 + 标志位 + 认证标签。
	MaxOverhead = MaxSeqLen + 1 + TagLen
	// DefaultMaxPlain 是 Open 允许解出（含解压）的明文上限，防压缩炸弹。比目前任何一种明文单元（记录事件含头部约 32 KiB、
	// 运行日志帧 16 KiB）都大；调用方可以用 SetMaxPlain 收紧到自己的精确上限。
	DefaultMaxPlain = 64 << 10

	flagRaw     byte = 0
	flagDeflate byte = 1

	// compressMin 是尝试压缩的最小明文长度：更短的事件压缩不划算。
	compressMin = 128

	hkdfInfo = "relaymesh/record-envelope/v1"
	aadEvent = "relaymesh/rec/v1"
	aadFrame = "relaymesh/frm/v1"
)

// 错误。解密失败一律返回 ErrOpen（故意不区分原因：篡改、错钥、搬动都一样）。
var (
	ErrBadHeader    = errors.New("recordcrypt: bad envelope header")
	ErrKeyMismatch  = errors.New("recordcrypt: envelope was sealed for a different key")
	ErrOpen         = errors.New("recordcrypt: cannot open (wrong key, corrupted or moved data)")
	ErrTooLarge     = errors.New("recordcrypt: plaintext exceeds the limit")
	ErrBadRecipient = errors.New("recordcrypt: bad recipient key")
)

// randReader 是随机数来源；newEphemeral 生成临时 X25519 密钥。两者做成变量只为让 golden 测试能固定输出
// （标准库的密钥生成会随机多读一个字节，所以临时密钥不能只靠固定 randReader 来固定）。
var (
	randReader   io.Reader = rand.Reader
	newEphemeral           = func() (*ecdh.PrivateKey, error) { return ecdh.X25519().GenerateKey(randReader) }
)

// Recipient 是信封的接收方：Hub 的 X25519 公钥与它的指纹。
type Recipient struct {
	KID [KIDLen]byte
	Pub [PubLen]byte
}

// KIDOf 返回公钥的指纹：SHA-256(公钥) 的前 8 字节。
func KIDOf(pub []byte) [KIDLen]byte {
	sum := sha256.Sum256(pub)
	var k [KIDLen]byte
	copy(k[:], sum[:KIDLen])
	return k
}

// KIDHex 把指纹写成 16 位小写十六进制（与 recordkey 的 KeyID 一致）。
func KIDHex(k [KIDLen]byte) string { return hex.EncodeToString(k[:]) }

// NewRecipient 校验并构造接收方：公钥必须是 32 字节；kidHex 非空时必须与公钥的指纹一致。
func NewRecipient(kidHex string, pub []byte) (Recipient, error) {
	var r Recipient
	if len(pub) != PubLen {
		return r, fmt.Errorf("%w: public key must be %d bytes", ErrBadRecipient, PubLen)
	}
	copy(r.Pub[:], pub)
	r.KID = KIDOf(pub)
	if kidHex != "" && kidHex != KIDHex(r.KID) {
		return Recipient{}, fmt.Errorf("%w: fingerprint does not match the key", ErrBadRecipient)
	}
	return r, nil
}

// Header 是解析后的密钥头。
type Header struct {
	Version byte
	KID     [KIDLen]byte
	EPK     [PubLen]byte
	Nonce   [NonceLen]byte
	Wrapped [DEKLen + TagLen]byte
}

// ParseHeader 解析密钥头：长度必须恰好是 HeaderLen，版本必须认识。
func ParseHeader(b []byte) (Header, error) {
	var h Header
	if len(b) != HeaderLen || b[0] != Version {
		return h, ErrBadHeader
	}
	h.Version = b[0]
	p := 1
	p += copy(h.KID[:], b[p:])
	p += copy(h.EPK[:], b[p:])
	p += copy(h.Nonce[:], b[p:])
	copy(h.Wrapped[:], b[p:])
	return h, nil
}

// headerAAD 是封装 DEK 时的 AAD：版本‖kid‖临时公钥，使头部的这几项不能被替换。
func headerAAD(version byte, kid [KIDLen]byte, epk []byte) []byte {
	aad := make([]byte, 0, 1+KIDLen+PubLen)
	aad = append(aad, version)
	aad = append(aad, kid[:]...)
	return append(aad, epk...)
}

func deriveKEK(shared, epk, hubPub []byte) ([]byte, error) {
	salt := make([]byte, 0, len(epk)+len(hubPub))
	salt = append(append(salt, epk...), hubPub...)
	return hkdf.Key(sha256.New, shared, salt, hkdfInfo, 32)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// seqNonce 把序号放进 12 字节 nonce 的后 8 字节（前 4 字节恒为 0）。
func seqNonce(seq uint64) [NonceLen]byte {
	var n [NonceLen]byte
	binary.BigEndian.PutUint64(n[4:], seq)
	return n
}

func contextAAD(prefix string, ctx []byte, seq uint64) []byte {
	aad := make([]byte, 0, len(prefix)+len(ctx)+2+8)
	aad = append(aad, prefix...)
	aad = append(aad, 0)
	aad = append(aad, ctx...)
	aad = append(aad, 0)
	return binary.BigEndian.AppendUint64(aad, seq)
}

// ---------- 写入方（Agent）----------

// Sealer 为一个文件加密内容。它只持有该文件的 DEK，没有任何办法解开别的文件、也解不开自己写下的密钥头
// （封装它的临时私钥已经丢弃）。可并发使用，但同一个 Sealer 只能用一种模式：事件（Seal）或定长帧（SealFrame）。
type Sealer struct {
	aead   cipher.AEAD
	ctx    []byte
	header []byte

	mu  sync.Mutex
	seq uint64
}

// NewSealer 为一个新文件创建 Sealer。ctx 是上下文（例如会话号与分段号），会进入每个密文的 AAD，
// 解密时必须给出一模一样的 ctx。
func NewSealer(r Recipient, ctx []byte) (*Sealer, error) {
	curve := ecdh.X25519()
	hubPub, err := curve.NewPublicKey(r.Pub[:])
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRecipient, err)
	}
	esk, err := newEphemeral()
	if err != nil {
		return nil, err
	}
	shared, err := esk.ECDH(hubPub)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRecipient, err)
	}
	epk := esk.PublicKey().Bytes()
	kek, err := deriveKEK(shared, epk, r.Pub[:])
	zero(shared)
	if err != nil {
		return nil, err
	}
	defer zero(kek)

	dek := make([]byte, DEKLen)
	if _, err := io.ReadFull(randReader, dek); err != nil {
		return nil, err
	}
	nonce := make([]byte, NonceLen)
	if _, err := io.ReadFull(randReader, nonce); err != nil {
		zero(dek)
		return nil, err
	}
	wrap, err := newGCM(kek)
	if err != nil {
		zero(dek)
		return nil, err
	}
	header := make([]byte, 0, HeaderLen)
	header = append(header, Version)
	header = append(header, r.KID[:]...)
	header = append(header, epk...)
	header = append(header, nonce...)
	header = wrap.Seal(header, nonce, dek, headerAAD(Version, r.KID, epk))

	aead, err := newGCM(dek)
	zero(dek)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead, ctx: append([]byte(nil), ctx...), header: header}, nil
}

// Header 返回要写在文件开头的密钥头（HeaderLen 字节；调用方不要修改）。
func (s *Sealer) Header() []byte { return s.header }

// Seq 返回下一个事件的序号（也就是已经封过的事件数）。
func (s *Sealer) Seq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

var flatePool = sync.Pool{New: func() any {
	w, _ := flate.NewWriter(io.Discard, flate.BestSpeed)
	return w
}}

// deflateIfWorth 在值得时压缩 plain：返回 (标志位, 数据)。不值得（太短、压不动）就原样返回。
func deflateIfWorth(plain []byte) (byte, []byte) {
	if len(plain) < compressMin {
		return flagRaw, plain
	}
	var buf bytes.Buffer
	w := flatePool.Get().(*flate.Writer)
	defer flatePool.Put(w)
	w.Reset(&buf)
	if _, err := w.Write(plain); err != nil {
		return flagRaw, plain
	}
	if err := w.Close(); err != nil {
		return flagRaw, plain
	}
	if buf.Len() > len(plain)-len(plain)/8 {
		return flagRaw, plain
	}
	return flagDeflate, buf.Bytes()
}

// AppendSeal 加密一个事件的净荷并把密文体追加到 dst：uvarint(序号) ‖ AES-GCM(标志位 ‖ 数据)。
// 序号自动递增，同一个 Sealer 不会重复使用。
func (s *Sealer) AppendSeal(dst, plain []byte) []byte {
	flag, data := deflateIfWorth(plain)
	s.mu.Lock()
	seq := s.seq
	s.seq++
	s.mu.Unlock()

	dst = binary.AppendUvarint(dst, seq)
	body := make([]byte, 0, 1+len(data))
	body = append(append(body, flag), data...)
	nonce := seqNonce(seq)
	return s.aead.Seal(dst, nonce[:], body, contextAAD(aadEvent, s.ctx, seq))
}

// Seal 是 AppendSeal(nil, plain)。
func (s *Sealer) Seal(plain []byte) []byte { return s.AppendSeal(nil, plain) }

// SealFrame 加密定长帧（运行输出用）：index 由调用方保证在同一个文件内不重复（通常就是帧号）。
// 帧不压缩、不带序号前缀：密文长度 = 明文长度 + TagLen，所以逻辑偏移到帧位置是算术。
func (s *Sealer) SealFrame(index uint64, plain []byte) []byte {
	nonce := seqNonce(index)
	return s.aead.Seal(nil, nonce[:], plain, contextAAD(aadFrame, s.ctx, index))
}

// ---------- 读取方（Hub）----------

// Unwrapper 解开密钥头里封装的 DEK；由持有私钥的一方（Hub 的 recordkey.Keeper）实现。
type Unwrapper interface {
	UnwrapDEK(header []byte) ([]byte, error)
}

// UnwrapDEK 用 Hub 的 X25519 私钥解开密钥头里的 DEK。头里的 kid 与私钥对应的公钥指纹不一致时返回 ErrKeyMismatch。
func UnwrapDEK(priv *ecdh.PrivateKey, header []byte) ([]byte, error) {
	h, err := ParseHeader(header)
	if err != nil {
		return nil, err
	}
	pub := priv.PublicKey().Bytes()
	if h.KID != KIDOf(pub) {
		return nil, ErrKeyMismatch
	}
	epk, err := ecdh.X25519().NewPublicKey(h.EPK[:])
	if err != nil {
		return nil, ErrBadHeader
	}
	shared, err := priv.ECDH(epk)
	if err != nil {
		return nil, ErrBadHeader
	}
	kek, err := deriveKEK(shared, h.EPK[:], pub)
	zero(shared)
	if err != nil {
		return nil, err
	}
	defer zero(kek)
	wrap, err := newGCM(kek)
	if err != nil {
		return nil, err
	}
	dek, err := wrap.Open(nil, h.Nonce[:], h.Wrapped[:], headerAAD(h.Version, h.KID, h.EPK[:]))
	if err != nil {
		return nil, ErrOpen
	}
	return dek, nil
}

// Opener 解密一个文件里的内容。由 NewOpener 从密钥头建立，可并发使用。
type Opener struct {
	aead     cipher.AEAD
	ctx      []byte
	maxPlain int
	kid      [KIDLen]byte
}

// NewOpener 用 u 解开密钥头并建立 Opener。ctx 必须与写入时的 ctx 一致，否则所有内容都会解密失败。
func NewOpener(header []byte, u Unwrapper, ctx []byte) (*Opener, error) {
	h, err := ParseHeader(header)
	if err != nil {
		return nil, err
	}
	dek, err := u.UnwrapDEK(header)
	if err != nil {
		return nil, err
	}
	defer zero(dek)
	aead, err := newGCM(dek)
	if err != nil {
		return nil, err
	}
	return &Opener{aead: aead, ctx: append([]byte(nil), ctx...), maxPlain: DefaultMaxPlain, kid: h.KID}, nil
}

// KID 返回密钥头里的指纹。
func (o *Opener) KID() [KIDLen]byte { return o.kid }

// SetMaxPlain 调整解出（含解压）的明文上限；默认 DefaultMaxPlain。
func (o *Opener) SetMaxPlain(n int) {
	if n > 0 {
		o.maxPlain = n
	}
}

// Open 解开一个事件的密文体（AppendSeal 的输出），返回序号与明文。
func (o *Opener) Open(body []byte) (uint64, []byte, error) {
	seq, n := binary.Uvarint(body)
	if n <= 0 || len(body)-n < 1+TagLen {
		return 0, nil, ErrOpen
	}
	nonce := seqNonce(seq)
	plain, err := o.aead.Open(nil, nonce[:], body[n:], contextAAD(aadEvent, o.ctx, seq))
	if err != nil || len(plain) < 1 {
		return 0, nil, ErrOpen
	}
	switch plain[0] {
	case flagRaw:
		if len(plain)-1 > o.maxPlain {
			return 0, nil, ErrTooLarge
		}
		return seq, plain[1:], nil
	case flagDeflate:
		r := flate.NewReader(bytes.NewReader(plain[1:]))
		defer r.Close()
		out, err := io.ReadAll(io.LimitReader(r, int64(o.maxPlain)+1))
		if err != nil {
			return 0, nil, ErrOpen
		}
		if len(out) > o.maxPlain {
			return 0, nil, ErrTooLarge
		}
		return seq, out, nil
	default:
		return 0, nil, ErrOpen
	}
}

// OpenFrame 解开 SealFrame 的输出。
func (o *Opener) OpenFrame(index uint64, sealed []byte) ([]byte, error) {
	nonce := seqNonce(index)
	plain, err := o.aead.Open(nil, nonce[:], sealed, contextAAD(aadFrame, o.ctx, index))
	if err != nil {
		return nil, ErrOpen
	}
	return plain, nil
}
