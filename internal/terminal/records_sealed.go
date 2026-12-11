package terminal

import (
	"errors"
	"strconv"

	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 加密终端记录的解开（#329 第 2 期）。
//
// 主机端（Agent / 会话守护进程）只拿得到 Hub 的公钥，只会「封存」：磁盘上的分段是密文，Agent 读取记录时也只能把密文连同
// 密钥头原样转给 Hub。解开只发生在这里——持有私钥的 Hub 把每个事件的密文还原成与明文分段完全一致的事件编码，
// 浏览器拿到的页面格式与以前毫无区别（RMR1 事件流）。明文只存在于这一次响应的内存里，Hub 不落盘（INV-M4）。

// errRecordUnreadable 表示这段记录是加密的、而本 Hub 解不开（或解密校验没通过）。具体原因见 recordUnreadable.Reason。
var errRecordUnreadable = errors.New("record encrypted: unreadable")

// 加密记录读不了的原因（recordUnreadable.Reason）。
const (
	unreadableNoKey    = "no_key"       // 本 Hub 没有可用的记录密钥（环境变量 / 密钥文件缺失）
	unreadableMismatch = "key_mismatch" // 记录是用另一把密钥封存的（Hub 的密钥被换过）
	unreadableCorrupt  = "corrupt"      // 解密校验没通过：内容被改动、重排、搬动到别的会话 / 分段，或已损坏
)

// recordUnreadable 说明一段加密记录为什么读不了；errors.Is(err, errRecordUnreadable) 恒成立。
type recordUnreadable struct{ Reason string }

func (e *recordUnreadable) Error() string { return "record encrypted: unreadable (" + e.Reason + ")" }

func (e *recordUnreadable) Is(target error) bool { return target == errRecordUnreadable }

// unreadableReason 取出 errRecordUnreadable 的具体原因；不是这类错误返回空串。
func unreadableReason(err error) string {
	var u *recordUnreadable
	if errors.As(err, &u) {
		return u.Reason
	}
	return ""
}

// unreadableFromKey 把「建立解密器」阶段的错误归类。
func unreadableFromKey(err error) error {
	switch {
	case errors.Is(err, recordkey.ErrNoKey):
		return &recordUnreadable{Reason: unreadableNoKey}
	case errors.Is(err, recordcrypt.ErrKeyMismatch):
		return &recordUnreadable{Reason: unreadableMismatch}
	default:
		return &recordUnreadable{Reason: unreadableCorrupt}
	}
}

// unreadableMessage 是给界面看的中文说明：原因要具体到用户知道该做什么，但不暴露任何密钥信息。
func unreadableMessage(reason string) string {
	switch reason {
	case unreadableNoKey:
		return "这段记录已加密，当前 Hub 没有可用的记录密钥（环境变量 RELAYMESH_RECORD_KEY 或数据目录下的密钥文件缺失），解不开"
	case unreadableMismatch:
		return "这段记录已加密，当前 Hub 的记录密钥与加密它时用的不是同一把（密钥被换过），解不开"
	default:
		return "这段记录已加密，解密校验没有通过（内容被改动或已损坏），解不开"
	}
}

// shortSID 只取会话 ID 的前 8 位，写日志用。
func shortSID(sid string) string {
	if len(sid) > 8 {
		return sid[:8]
	}
	return sid
}

// sealedMagicLen 是加密分段文件头里魔数（"RMR2"）的字节数：分段文件头 = 魔数 | hdrLen u16 | 密钥头，记录从它之后开始。
const sealedMagicLen = 4

// sealedState 是一次记录读取里解开加密帧的状态：按密钥头缓存解密器（同一页的各帧通常是同一个分段、同一个密钥头），
// 并记着每个分段已解到的最大序号，挡住重放与重排。
type sealedState struct {
	keeper  *recordkey.Keeper
	sid     string
	openers map[string]*recordcrypt.Opener

	seg     uint32 // 最近解到的分段
	seq     uint64 // 该分段内最近一条记录的序号
	haveSeq bool
}

func newSealedState(keeper *recordkey.Keeper, sid string) *sealedState {
	return &sealedState{keeper: keeper, sid: sid}
}

// opener 返回 (header, seg) 对应的解密器。解密器与会话 ID、分段序号绑定：被搬到别的会话或分段的事件解不开。
func (s *sealedState) opener(header []byte, seg uint32) (*recordcrypt.Opener, error) {
	key := strconv.FormatUint(uint64(seg), 10) + "|" + string(header)
	if op, ok := s.openers[key]; ok {
		return op, nil
	}
	op, err := recordcrypt.NewOpener(header, s.keeper, termproto.RecordSealContext(s.sid, seg))
	if err != nil {
		return nil, unreadableFromKey(err)
	}
	op.SetMaxPlain(termproto.MaxRecordPlainEvent)
	if s.openers == nil {
		s.openers = make(map[string]*recordcrypt.Opener)
	}
	s.openers[key] = op
	return op, nil
}

// admit 登记刚解开的记录序号：同一分段内必须严格递增。重复或倒退说明帧被重放、重排或拼接过。
func (s *sealedState) admit(seg uint32, seq uint64) bool {
	if s.haveSeq && s.seg == seg && seq <= s.seq {
		return false
	}
	s.seg, s.seq, s.haveSeq = seg, seq, true
	return true
}

// openSealedChunk 解开一个加密帧（RecFlagSealed）里的全部记录，把明文事件追加到 page.Data，并更新页的续读游标。
//
// 明文可能比密文大得多（压缩过的事件），所以按明文计预算：page.Data 达到 max 字节后在记录边界停下，返回 done=true，
// 游标指向第一条没返回的记录，浏览器接着读就行。这也是游标算术的唯一来源：记录占用的字节数就是分段文件里的字节数
// （len 前缀 + 密文体），帧的起点偏移若落在文件头里（会话刚开始时是 0）要先跳过文件头。
//
// 返回的 wire 是这一帧里记录（密文）占用的字节数，不含每帧自带的密钥头：Agent 按它计「已发送」的预算，
// 调用方也按它核对 Agent 有没有发来超出请求的数据。
func (s *sealedState) openSealedChunk(c *termproto.RecordChunk, page *RecordPage, max int) (done bool, wire int, err error) {
	header, events, err := termproto.DecodeSealedRecordData(c.Data)
	if err != nil {
		return false, 0, errRecordProtocol
	}
	wire = len(events)
	op, err := s.opener(header, c.Seg)
	if err != nil {
		return false, wire, err
	}
	pos := c.Off
	if pre := uint32(sealedMagicLen + 2 + len(header)); pos < pre {
		pos = pre
	}
	for len(events) > 0 {
		body, used, err := termproto.NextSealedRecord(events)
		if err != nil {
			return false, wire, errRecordProtocol
		}
		seq, ev, err := op.Open(body)
		if err != nil || !termproto.ValidRecordEvent(ev) || !s.admit(c.Seg, seq) {
			return false, wire, &recordUnreadable{Reason: unreadableCorrupt}
		}
		page.Data = append(page.Data, ev...)
		events = events[used:]
		pos += uint32(used)
		if len(page.Data) >= max {
			if len(events) > 0 {
				page.NextSeg, page.NextOff, page.EOF = c.Seg, pos, false
				return true, wire, nil
			}
			page.NextSeg, page.NextOff = c.NextSeg, c.NextOff
			page.EOF = c.Flags&termproto.RecFlagEOF != 0
			return true, wire, nil
		}
	}
	page.NextSeg, page.NextOff = c.NextSeg, c.NextOff
	page.EOF = c.Flags&termproto.RecFlagEOF != 0
	return false, wire, nil
}
