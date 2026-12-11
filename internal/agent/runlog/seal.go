package runlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 运行输出的加密（#329 第 2 期，增量 B）。格式见 termproto/runenc.go 的包说明。
//
// 主机端只持有 Hub 的公钥：这里只会「封存」，永远解不开自己写下的文件。是否加密由 meta.json 里有没有 enc 块决定
// （begin 的第一次写入就带着它），**不**靠嗅探文件开头的魔数——明文输出的第一个字节任由进程决定，完全可能恰好是 "RLG2"。
//
// 读取落盘的输出时，只把整帧密文连同密钥头原样交出去（Page.Sealed），由 Hub 解开；
// 运行中尚未成帧的那一小段开头与内存里的结尾环本来就以明文走实时流，所以仍以明文页回答。

const (
	magicHead = "RLG2" // 开头文件
	magicTail = "RLT2" // 结尾文件
	magicLen  = 4
	// sealedPre 是加密文件开头的固定部分：魔数 | hdrLen u16 BE | 密钥头；帧从它之后开始。
	sealedPre = magicLen + 2 + recordcrypt.HeaderLen

	frameSize = termproto.RunFrameSize
	frameCT   = termproto.RunSealedFrameLen
)

// SealedPage 说明 Page.Data 里装的是加密帧：Data 是若干连续的密文帧，Header 是文件的密钥头，
// FirstIndex 是第一帧在文件里的序号，Kind 是 termproto.RunKindHead / RunKindTail。
// 此时 Page.Off 是第一帧的第一个明文字节的位置，Page.Next 是最后一帧之后的位置（两者之差是明文字节数）。
type SealedPage struct {
	Kind       byte
	FirstIndex uint32
	Header     []byte
}

func magicOf(kind byte) string {
	if kind == termproto.RunKindTail {
		return magicTail
	}
	return magicHead
}

// preamble 组出加密文件的开头：魔数 | hdrLen u16 BE | 密钥头。
func preamble(magic string, header []byte) []byte {
	out := make([]byte, 0, magicLen+2+len(header))
	out = append(out, magic...)
	out = append(out, byte(len(header)>>8), byte(len(header)))
	return append(out, header...)
}

// headSeal 是一路输出的开头文件的加密状态。进程的输出一小段一小段地到，攒满 frameSize 才成帧写盘；
// 没攒满的尾巴只在内存里（守护进程崩溃时丢失至多一帧的开头，换来盘上没有任何明文）。
type headSeal struct {
	sealer    *recordcrypt.Sealer
	next      uint64 // 下一帧的序号
	pend      []byte // 已收到、还不够一帧的明文
	diskPlain int64  // 已成帧写入文件的明文字节数
}

// createSealedHead 创建加密的开头文件并写下文件头。
func createSealedHead(path string, r recordcrypt.Recipient, runID string, stream byte) (*os.File, *headSeal, error) {
	sl, err := recordcrypt.NewSealer(r, termproto.RunSealContext(runID, stream, termproto.RunKindHead))
	if err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	if _, err := f.Write(preamble(magicHead, sl.Header())); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, &headSeal{sealer: sl}, nil
}

func (h *headSeal) writeFrame(f *os.File, plain []byte) error {
	if _, err := f.Write(h.sealer.SealFrame(h.next, plain)); err != nil {
		return err
	}
	h.next++
	h.diskPlain += int64(len(plain))
	return nil
}

// add 收下一段明文，凑够整帧就写盘。
func (h *headSeal) add(f *os.File, p []byte) error {
	h.pend = append(h.pend, p...)
	done := 0
	for len(h.pend)-done >= frameSize {
		if err := h.writeFrame(f, h.pend[done:done+frameSize]); err != nil {
			h.compact(done)
			return err
		}
		done += frameSize
	}
	h.compact(done)
	return nil
}

// flush 把没攒满的尾巴作为最后一个（较短的）帧写盘：开头区域写满、或运行结束时调用。
func (h *headSeal) flush(f *os.File) error {
	if len(h.pend) == 0 {
		return nil
	}
	err := h.writeFrame(f, h.pend)
	h.pend = nil
	return err
}

func (h *headSeal) compact(done int) {
	n := copy(h.pend, h.pend[done:])
	h.pend = h.pend[:n]
}

// sealTailFile 把结尾环的内容整体封成 .tail 文件的全部字节（魔数 | hdrLen | 密钥头 | 帧…）。
// 每次调用都换一把新的数据密钥，所以整体重写不会让同一把密钥下出现重复的 nonce。plain 不能为空。
func sealTailFile(r recordcrypt.Recipient, runID string, stream byte, plain []byte) ([]byte, error) {
	sl, err := recordcrypt.NewSealer(r, termproto.RunSealContext(runID, stream, termproto.RunKindTail))
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, sealedPre+len(plain)+(len(plain)/frameSize+1)*recordcrypt.TagLen)
	out = append(out, preamble(magicTail, sl.Header())...)
	for i, off := uint64(0), 0; off < len(plain); i, off = i+1, off+frameSize {
		out = append(out, sl.SealFrame(i, plain[off:min(off+frameSize, len(plain))])...)
	}
	return out, nil
}

// sealMeta 把元信息里会泄露终端内容的字段封成一块：密钥头 | 密文体（事件模式，序号 0，值得时压缩）。
// 块太大（超过 RunSealedMax，补报时放不进一个结束事件）就舍弃内联输出与预览，只保留命令与目录。
func sealMeta(r recordcrypt.Recipient, id string, s termproto.RunSecrets) ([]byte, error) {
	seal := func(s termproto.RunSecrets) ([]byte, error) {
		plain, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		sl, err := recordcrypt.NewSealer(r, termproto.RunSealContext(id, 0, termproto.RunKindMeta))
		if err != nil {
			return nil, err
		}
		body := sl.Seal(plain)
		blob := make([]byte, 0, len(sl.Header())+len(body))
		blob = append(blob, sl.Header()...)
		return append(blob, body...), nil
	}
	blob, err := seal(s)
	if err == nil && len(blob) > termproto.RunSealedMax {
		s.InlineOut, s.InlineErr, s.PrevHead, s.PrevTail = nil, nil, nil, nil
		blob, err = seal(s)
	}
	return blob, err
}

// sealedPlainSize 由加密文件的字节数算出里面的明文字节数。dropShort 为真时不计末尾那个不满一帧的帧：
// 开头文件是边写边追加的，崩溃时末尾可能是写了一半的帧，宁可少算它也不能把一个解不开的帧报成数据。
// 结尾文件是整体原子替换的，不会有半帧，末尾的短帧是真数据。
func sealedPlainSize(size int64, dropShort bool) int64 {
	n := size - sealedPre
	if n <= 0 {
		return 0
	}
	full, rem := n/frameCT, n%frameCT
	plain := full * frameSize
	if !dropShort && rem > recordcrypt.TagLen {
		plain += rem - recordcrypt.TagLen
	}
	return plain
}

// fileLogicalSize 返回输出文件里保留的明文字节数（文件不存在为 0）。
func fileLogicalSize(path string, sealed, dropShort bool) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if sealed {
		return sealedPlainSize(fi.Size(), dropShort)
	}
	return fi.Size()
}

// regionRead 是一次区域读取的结果。
type regionRead struct {
	data []byte
	// start 是 data 的第一个字节在该区域内的位置：明文读取就是请求的偏移；加密读取按帧对齐，可能小于请求的偏移。
	start  int64
	sealed *SealedPage // 非空表示 data 是密文帧
}

// readRegionFile 读取区域文件。sealed 为假时按明文读 [off, off+n)；为真时读覆盖 off 的那一帧（至多 maxFrames 帧）的密文。
// limit 是该区域在文件里应有的明文字节数（元信息里的统计，或活跃写入器已成帧的字节数）：它决定末尾短帧的长度，
// 也挡住读到文件里写了一半的帧。文件缺失、没有可读的整帧都返回空结果，不是错误。
func readRegionFile(path string, kind byte, sealed bool, limit int64, off int64, n int) (regionRead, error) {
	if !sealed {
		data, err := readFileAt(path, off, n)
		return regionRead{data: data, start: off}, err
	}
	empty := regionRead{start: off}
	if off < 0 || off >= limit {
		return empty, nil
	}
	fh, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return empty, nil
		}
		return empty, err
	}
	defer fh.Close()
	pre := make([]byte, sealedPre)
	if got, rerr := fh.ReadAt(pre, 0); got < len(pre) {
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return empty, rerr
		}
		return empty, nil // 文件头还没写全
	}
	if string(pre[:magicLen]) != magicOf(kind) || int(pre[magicLen])<<8|int(pre[magicLen+1]) != recordcrypt.HeaderLen {
		return empty, fmt.Errorf("runlog: %s 不是有效的加密输出文件", filepath.Base(path))
	}
	maxFrames := max(1, (termproto.MaxRunDataFrame-termproto.SealedRunReserve)/frameCT)
	first := off / frameSize
	var buf []byte
	for i := int64(0); i < int64(maxFrames); i++ {
		idx := first + i
		plainStart := idx * frameSize
		if plainStart >= limit {
			break
		}
		pl := min(int64(frameSize), limit-plainStart)
		ct := make([]byte, pl+recordcrypt.TagLen)
		got, rerr := fh.ReadAt(ct, sealedPre+idx*frameCT)
		if got < len(ct) {
			// 文件比统计短（写盘失败遗留，或帧只写了一半）：读不到就是读不到；真正的 I/O 错误才上报。
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return empty, rerr
			}
			break
		}
		buf = append(buf, ct...)
		if pl < frameSize {
			break
		}
	}
	if len(buf) == 0 {
		return empty, nil
	}
	return regionRead{
		data:   buf,
		start:  first * frameSize,
		sealed: &SealedPage{Kind: kind, FirstIndex: uint32(first), Header: pre[magicLen+2:]},
	}, nil
}
