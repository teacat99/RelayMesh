package terminal

import (
	"encoding/json"
	"log"

	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 加密运行输出的解开（#329 第 2 期，增量 B）。
//
// 主机端只拿得到 Hub 的公钥：落盘的运行输出（开头文件、结尾文件）与元信息里的敏感字段都是密文，主机自己解不开。
// run_read 读取落盘部分时，主机把整帧密文连同密钥头原样交给 Hub（RunFlagSealed），由持有私钥的 Hub 在这里解开并裁剪成
// 请求的范围；浏览器与模型拿到的页面格式与以前毫无区别。运行中尚未成帧的部分（内存里的开头尾巴与结尾环）本来就以明文走实时流，
// 读取时仍以明文帧回答，所以同一次应答里明文帧与加密帧可以混着出现。明文只存在于这一次响应的内存里，Hub 不落盘（INV-M4）。

// sealedRunState 是一次 run_read 里解开加密帧的状态：按密钥头缓存解密器（同一文件的各帧共用一个）。
type sealedRunState struct {
	keeper  *recordkey.Keeper
	id      string
	stream  byte
	openers map[string]*recordcrypt.Opener
}

func newSealedRunState(keeper *recordkey.Keeper, id string, stream byte) *sealedRunState {
	return &sealedRunState{keeper: keeper, id: id, stream: stream}
}

// opener 返回 (密钥头, 文件种类) 对应的解密器。解密器与运行 ID、流和文件种类绑定：搬到别的运行、别的流、
// 或冒充开头 / 结尾文件的帧解不开。
func (s *sealedRunState) opener(header []byte, kind byte) (*recordcrypt.Opener, error) {
	key := string(header) + string([]byte{kind})
	if op, ok := s.openers[key]; ok {
		return op, nil
	}
	op, err := recordcrypt.NewOpener(header, s.keeper, termproto.RunSealContext(s.id, s.stream, kind))
	if err != nil {
		return nil, unreadableFromKey(err)
	}
	op.SetMaxPlain(termproto.RunFrameSize)
	if s.openers == nil {
		s.openers = make(map[string]*recordcrypt.Opener)
	}
	s.openers[key] = op
	return op, nil
}

// open 解开一个加密应答帧，返回它覆盖的 [c.Off, c.Next) 的明文。
// 结构不对（无法切帧、明文长度与 Off / Next 对不上）是协议错误；解不开则是 errRecordUnreadable 的具体原因。
func (s *sealedRunState) open(c *termproto.RunChunk) ([]byte, error) {
	kind, first, header, frames, err := termproto.DecodeSealedRunData(c.Data)
	if err != nil {
		return nil, errRunReadProtocol
	}
	parts, err := termproto.SplitSealedRunFrames(frames)
	if err != nil {
		return nil, errRunReadProtocol
	}
	plainLen := termproto.SealedRunPlainLen(frames)
	if c.Next < c.Off || c.Next-c.Off != uint64(plainLen) {
		return nil, errRunReadProtocol
	}
	op, err := s.opener(header, kind)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, plainLen)
	for i, p := range parts {
		plain, err := op.OpenFrame(uint64(first)+uint64(i), p)
		if err != nil {
			return nil, &recordUnreadable{Reason: unreadableCorrupt}
		}
		out = append(out, plain...)
	}
	return out, nil
}

// unreadableRunMessage 是运行输出读不了时给界面 / 模型看的中文说明（与终端记录的说明同一套原因，措辞对着「输出」）。
func unreadableRunMessage(reason string) string {
	switch reason {
	case unreadableNoKey:
		return "这次运行的输出已加密，当前 Hub 没有可用的记录密钥（环境变量 RELAYMESH_RECORD_KEY 或数据目录下的密钥文件缺失），解不开"
	case unreadableMismatch:
		return "这次运行的输出已加密，当前 Hub 的记录密钥与加密它时用的不是同一把（密钥被换过），解不开"
	default:
		return "这次运行的输出已加密，解密校验没有通过（内容被改动或已损坏），解不开"
	}
}

// unsealRunEnd 还原补报的结束事件：主机开启加密后，盘上的元信息里没有明文的内联输出与预览，补报时带着加密块（RunEnd.Sealed）；
// 解开后把内联输出与预览填回去，处理流程与首次上报完全一致。解不开（没有密钥、密钥被换过、被改动）时丢掉这一块、其余照常处理：
// 运行的终态与统计不依赖它，只是列表里看不到预览，需要全文时仍然走 run_read。
func (h *Hub) unsealRunEnd(m termproto.RunEnd) termproto.RunEnd {
	if len(m.Sealed) == 0 {
		return m
	}
	blob := m.Sealed
	m.Sealed = nil
	if len(blob) <= recordcrypt.HeaderLen {
		return m
	}
	op, err := recordcrypt.NewOpener(blob[:recordcrypt.HeaderLen], h.opts.RecordKeeper, termproto.RunSealContext(m.ID, 0, termproto.RunKindMeta))
	if err != nil {
		log.Printf("[terminal] 补报的运行结束事件 %s 带的加密块打不开（%s），预览留空", shortSID(m.ID), unreadableReason(unreadableFromKey(err)))
		return m
	}
	op.SetMaxPlain(termproto.MaxRunMetaPlain)
	seq, plain, err := op.Open(blob[recordcrypt.HeaderLen:])
	if err != nil || seq != 0 {
		log.Printf("[terminal] 补报的运行结束事件 %s 带的加密块校验没有通过，预览留空", shortSID(m.ID))
		return m
	}
	var sec termproto.RunSecrets
	if json.Unmarshal(plain, &sec) != nil {
		log.Printf("[terminal] 补报的运行结束事件 %s 带的加密块内容无效，预览留空", shortSID(m.ID))
		return m
	}
	// 只补空着的字段（正常情况下带加密块就没有明文）。最后统一过一遍净化，上限与首次上报一致。
	if m.Out == nil {
		m.Out = sec.InlineOut
	}
	if m.Err == nil {
		m.Err = sec.InlineErr
	}
	if m.PrevHead == nil {
		m.PrevHead = sec.PrevHead
	}
	if m.PrevTail == nil {
		m.PrevTail = sec.PrevTail
	}
	if clean, ok := m.Sanitized(); ok {
		return clean
	}
	return m
}
