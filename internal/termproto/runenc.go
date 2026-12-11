package termproto

import (
	"encoding/binary"
	"errors"
)

// 运行输出的加密（#329 第 2 期，增量 B）。
//
// 主机端（守护进程）只拿得到 Hub 的公钥，所以磁盘上的运行输出——开头文件、结尾文件与元信息里的敏感字段——都是密文，
// 守护进程自己也解不开。run_read 读取落盘的输出时，守护进程把密文帧连同密钥头原样交给 Hub，由持有私钥的 Hub 解开。
// 来自内存的部分（运行中尚未成帧的开头尾巴、结尾环）本来就以明文走实时流，读取时仍以明文帧回答，不需要先加密再解开。
//
// 文件格式（Agent 与 Hub 必须一致，发布后不能改）：
//
//	开头文件  <流>.log  = "RLG2" | hdrLen u16 BE | 密钥头 | 帧…
//	结尾文件  <流>.tail = "RLT2" | hdrLen u16 BE | 密钥头 | 帧…（每次整体重写，换一把新的数据密钥）
//
// 明文按 RunFrameSize 切成定长帧，每帧独立用 AES-256-GCM 加密：第 i 帧的 nonce 由 i 构成，AAD 绑定 RunSealContext 与 i。
// 除最后一帧外每帧的密文都是 RunFrameSize+RunFrameTag 字节，所以「逻辑偏移 → 文件位置」是算术，不需要索引。

// RunFrameSize 是加密运行输出里一帧的明文字节数（最后一帧可以更短，但不会为空）。
const RunFrameSize = 16 << 10

// RunFrameTag 是每帧密文比明文多出的字节数（AES-GCM 的认证标签；recordcrypt.TagLen，由对照测试保证一致）。
const RunFrameTag = 16

// RunSealedFrameLen 是一整帧密文的字节数。
const RunSealedFrameLen = RunFrameSize + RunFrameTag

// SealedRunReserve 是加密 run_read 应答帧里除密文帧之外的固定开销：kind 1 + 首帧序号 4 + hdrLen 2 + 密钥头 101，取整。
// Agent 据此算一帧里最多放几个密文帧（单帧净荷不得超过 MaxRunDataFrame）。
const SealedRunReserve = 128

// RunFlagSealed 表示本帧的净荷是加密的（#329 第 2 期）：kind u8 | 首帧序号 u32 BE | hdrLen u16 BE | 密钥头 | 密文帧…。
// 起点 Off 是第一个密文帧的第一个明文字节在该路输出中的位置，Next 是最后一帧之后的位置——两者之差就是明文总字节数；
// 因为只能整帧发送，Off 可能比请求的偏移更靠前、Next 可能超出请求的上限，由 Hub 解开后裁剪。
// 未置位时净荷是明文（老格式，运行中来自内存的部分也用它）。
const RunFlagSealed byte = 1 << 4

// 加密对象的种类：写进 AAD 上下文，所以开头文件的帧不能冒充结尾文件的帧、元信息块也不能冒充输出。
const (
	RunKindHead byte = 1 // <流>.log
	RunKindTail byte = 2 // <流>.tail
	RunKindMeta byte = 3 // meta.json 里的敏感字段块
)

// RunSealedMax 是 RunEnd.Sealed 的字节上限：超出的整块丢弃（截断的密文没有意义）。
// 敏感字段块最多包含 8 KiB × 2 的内联输出、6 KiB 的预览与 4 KiB 的命令，JSON 转义后仍远小于它。
const RunSealedMax = 64 << 10

// MaxRunMetaPlain 是敏感字段块解开后的明文上限（防压缩炸弹；Hub 用它收紧解密器）。
const MaxRunMetaPlain = 128 << 10

// RunSecrets 是加密元信息块（RunKindMeta）解开后的内容：meta.json 里会泄露终端内容的字段。
// 主机端开启加密后，这些字段只以密文形式留在磁盘上；Hub 解开后用其中的内联输出与预览还原补报的结束事件。
type RunSecrets struct {
	Cmd       string `json:"cmd,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	InlineOut []byte `json:"inline_out,omitempty"`
	InlineErr []byte `json:"inline_err,omitempty"`
	PrevHead  []byte `json:"prev_head,omitempty"`
	PrevTail  []byte `json:"prev_tail,omitempty"`
}

// RunSealContext 是加密运行输出的绑定上下文：运行 ID、流与对象种类。
// 搬动到别的运行、别的流或别的文件（开头 / 结尾 / 元信息）的密文都解不开。元信息块与流无关，stream 传 0。
// Agent 封存与 Hub 解开必须用同一个值。
func RunSealContext(id string, stream, kind byte) []byte {
	b := make([]byte, 0, len(id)+4)
	b = append(b, id...)
	b = append(b, 0, stream, 0, kind)
	return b
}

// ErrBadSealedRun 表示加密的 run_read 应答帧结构不对（Agent 只会发结构正确的帧，所以这代表帧被损坏或来路不明）。
var ErrBadSealedRun = errors.New("termproto: bad sealed run frame")

const sealedRunFixed = 1 + 4 + 2

// EncodeSealedRunData 组出 RunFlagSealed 帧的净荷：kind | 首帧序号 | hdrLen | 密钥头 | 密文帧。
func EncodeSealedRunData(kind byte, firstIndex uint32, header, frames []byte) []byte {
	out := make([]byte, 0, sealedRunFixed+len(header)+len(frames))
	out = append(out, kind)
	out = binary.BigEndian.AppendUint32(out, firstIndex)
	out = binary.BigEndian.AppendUint16(out, uint16(len(header)))
	out = append(out, header...)
	return append(out, frames...)
}

// DecodeSealedRunData 拆开 RunFlagSealed 帧的净荷；返回的切片与 data 共享底层数组。
// 只接受开头 / 结尾两种种类（元信息块不走 run_read），且至少有一个密文帧。
func DecodeSealedRunData(data []byte) (kind byte, firstIndex uint32, header, frames []byte, err error) {
	if len(data) < sealedRunFixed {
		return 0, 0, nil, nil, ErrBadSealedRun
	}
	kind = data[0]
	if kind != RunKindHead && kind != RunKindTail {
		return 0, 0, nil, nil, ErrBadSealedRun
	}
	firstIndex = binary.BigEndian.Uint32(data[1:5])
	n := int(binary.BigEndian.Uint16(data[5:7]))
	if n == 0 || len(data) < sealedRunFixed+n {
		return 0, 0, nil, nil, ErrBadSealedRun
	}
	header = data[sealedRunFixed : sealedRunFixed+n]
	frames = data[sealedRunFixed+n:]
	if len(frames) <= RunFrameTag {
		return 0, 0, nil, nil, ErrBadSealedRun
	}
	return kind, firstIndex, header, frames, nil
}

// SplitSealedRunFrames 把一串密文帧切成单帧：每帧 RunSealedFrameLen 字节，只有最后一帧可以更短（但必须带着至少 1 字节明文）。
func SplitSealedRunFrames(frames []byte) ([][]byte, error) {
	out := make([][]byte, 0, len(frames)/RunSealedFrameLen+1)
	for len(frames) > 0 {
		n := min(RunSealedFrameLen, len(frames))
		if n <= RunFrameTag {
			return nil, ErrBadSealedRun
		}
		out = append(out, frames[:n])
		frames = frames[n:]
	}
	if len(out) == 0 {
		return nil, ErrBadSealedRun
	}
	return out, nil
}

// SealedRunPlainLen 返回一串密文帧解开后的明文字节数（每帧恰好多 RunFrameTag 字节）。
func SealedRunPlainLen(frames []byte) int {
	n := (len(frames) + RunSealedFrameLen - 1) / RunSealedFrameLen
	return len(frames) - n*RunFrameTag
}
