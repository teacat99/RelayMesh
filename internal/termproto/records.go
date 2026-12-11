package termproto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"strconv"
)

// 终端记录（客户端侧）读取协议：Hub 向 Agent 请求某个会话已记录的终端显示内容。
// 内容只在人类读取时按页经 Agent→Hub 流出，Hub 不落盘（INV-M4）。
const (
	TRecordRead = "record_read" // Hub→Agent：读取一段记录内容
	TRecordStat = "record_stat" // Hub→Agent：读取记录索引
	TRecordInfo = "record_info" // Agent→Hub：索引应答
	TRecordFail = "record_fail" // Agent→Hub：请求失败
)

// FrameRecord 是 Agent→Hub 的记录内容帧（一次 record_read 应答由一到多帧组成）：
// [0x04][req u32][flags u8][seg u32][off u32][next_seg u32][next_off u32][事件字节]
// 事件字节与主机上分段文件里的编码完全一致（kind | dt uvarint | len uvarint | 净荷）。
const FrameRecord byte = 0x04

// 记录帧标志位。
const (
	RecFlagEOF     byte = 1 << 0 // 已读到记录末尾（会话仍在运行时之后可能还有新内容）
	RecFlagSkipped byte = 1 << 1 // 请求的起点已被清理，数据从最早保留的分段开头开始
	RecFlagLast    byte = 1 << 2 // 本次请求的最后一帧
	// RecFlagSealed 表示本帧的事件字节是加密的（#329 第 2 期）：Data = hdrLen u16 BE | 密钥头 | 若干个「len uvarint | 密文」。
	// 每一帧自带密钥头，所以单帧能独立解开；只有持有私钥的 Hub 解得开。未置位时 Data 是明文事件字节（老格式）。
	RecFlagSealed byte = 1 << 3
)

// 记录读取的尺寸上限。
const (
	MaxRecordFrameData = 48 << 10 // 单帧事件字节上限（须小于 MaxControlFrame）
	MaxRecordRead      = 1 << 20  // 单次请求返回的字节上限
	DefaultRecordRead  = 256 << 10
	MaxRecordInfoJSON  = 56 << 10
)

// 录制状态（SessionInfo.Rec）。
const (
	RecOn        = "on"        // 正在录制
	RecPaused    = "paused"    // 暂停（磁盘不足或服务端策略临时关闭）
	RecError     = "error"     // 写盘失败，重试中
	RecOff       = "off"       // 服务端策略关闭了录制
	RecVeto      = "veto"      // 本机一票否决（--no-record）
	RecIncognito = "incognito" // 无痕会话
)

// 记录请求失败原因（RecordFail.Reason）。
const (
	RecReasonNotFound = "not_found" // 没有该会话的记录（无痕、已过期或已被清理）
	RecReasonBusy     = "busy"      // Agent 正忙于其他读取
	RecReasonBad      = "bad_request"
	RecReasonError    = "error"
)

// RecordRead 请求读取一段记录内容：从 (Seg, Off) 起至多 Max 字节；Seg 为 0 表示从最早保留的分段开始。
type RecordRead struct {
	T   string `json:"t"`
	Req uint32 `json:"req"`
	SID string `json:"sid"`
	Seg uint32 `json:"seg,omitempty"`
	Off uint32 `json:"off,omitempty"`
	Max int    `json:"max,omitempty"`
}

// RecordStat 请求读取会话记录的索引信息。
type RecordStat struct {
	T   string `json:"t"`
	Req uint32 `json:"req"`
	SID string `json:"sid"`
}

// RecordInfo 是索引应答；Info 是主机端 record.Info 的 JSON（不含任何终端内容）。
type RecordInfo struct {
	T    string          `json:"t"`
	Req  uint32          `json:"req"`
	SID  string          `json:"sid"`
	Info json.RawMessage `json:"info"`
}

// RecordFail 是记录请求的失败应答。
type RecordFail struct {
	T      string `json:"t"`
	Req    uint32 `json:"req"`
	Reason string `json:"reason"`
}

// RecordChunk 是 FrameRecord 解码后的内容。
type RecordChunk struct {
	Req     uint32
	Flags   byte
	Seg     uint32
	Off     uint32
	NextSeg uint32
	NextOff uint32
	Data    []byte
}

const recordHeaderLen = 1 + 4 + 1 + 4*4

// EncodeRecord 编码记录内容帧。
func EncodeRecord(c RecordChunk) []byte {
	buf := make([]byte, recordHeaderLen+len(c.Data))
	buf[0] = FrameRecord
	binary.BigEndian.PutUint32(buf[1:5], c.Req)
	buf[5] = c.Flags
	binary.BigEndian.PutUint32(buf[6:10], c.Seg)
	binary.BigEndian.PutUint32(buf[10:14], c.Off)
	binary.BigEndian.PutUint32(buf[14:18], c.NextSeg)
	binary.BigEndian.PutUint32(buf[18:22], c.NextOff)
	copy(buf[recordHeaderLen:], c.Data)
	return buf
}

// DecodeRecord 解码记录内容帧；返回的 Data 与 frame 共享底层数组。
func DecodeRecord(frame []byte) (RecordChunk, error) {
	if len(frame) < recordHeaderLen {
		return RecordChunk{}, ErrShortFrame
	}
	if frame[0] != FrameRecord {
		return RecordChunk{}, ErrWrongFrame
	}
	data := frame[recordHeaderLen:]
	if len(data) > MaxRecordFrameData {
		return RecordChunk{}, ErrPayloadTooBig
	}
	return RecordChunk{
		Req:     binary.BigEndian.Uint32(frame[1:5]),
		Flags:   frame[5],
		Seg:     binary.BigEndian.Uint32(frame[6:10]),
		Off:     binary.BigEndian.Uint32(frame[10:14]),
		NextSeg: binary.BigEndian.Uint32(frame[14:18]),
		NextOff: binary.BigEndian.Uint32(frame[18:22]),
		Data:    data,
	}, nil
}

// ---------- 加密记录（#329 第 2 期）----------

// MaxRecordEventPayload 是单个记录事件净荷的字节上限（与 record.MaxEventPayload 相同，由 record 包的测试对照）。
const MaxRecordEventPayload = 32 << 10

// MaxRecordPlainEvent 是单个记录事件编码（kind | dt uvarint | len uvarint | 净荷，加密之前）的字节上限：净荷最多 32 KiB。
// Hub 解开加密事件时据此设明文上限（recordcrypt.Opener.SetMaxPlain），挡住压缩炸弹。
const MaxRecordPlainEvent = MaxRecordEventPayload + 1 + binary.MaxVarintLen64 + binary.MaxVarintLen32

// ValidRecordEvent 报告 b 是否恰好是一个完整的记录事件编码：kind（1 字节）| dt uvarint | len uvarint | 净荷。
// Hub 把解开的事件原样交给浏览器，先确认结构完整，避免一个写坏的事件让整页都解析不了。
func ValidRecordEvent(b []byte) bool {
	if len(b) < 3 {
		return false
	}
	p := 1
	_, n := binary.Uvarint(b[p:])
	if n <= 0 {
		return false
	}
	p += n
	ln, n := binary.Uvarint(b[p:])
	if n <= 0 || ln > MaxRecordEventPayload {
		return false
	}
	p += n
	return uint64(len(b)-p) == ln
}

// MaxSealedRecordBody 是加密分段里单个密文体（序号 + 标志位 + 明文 + 认证标签）的字节上限；
// 27 = recordcrypt.MaxOverhead（那个包不依赖本包，这里只能写成常量，由 recordcrypt 的测试对照）。
const MaxSealedRecordBody = MaxRecordPlainEvent + 27

// SealedFrameReserve 是加密帧里密钥头占用的预留：hdrLen（2 字节）+ 密钥头（101 字节）取整。
// Agent 读取一页时要从帧上限里扣掉它，才能保证整帧不超过 MaxRecordFrameData。
const SealedFrameReserve = 256

// RecordSealContext 是加密记录分段的绑定上下文：会话 ID 与分段序号。事件被搬到别的会话或别的分段就解不开。
// Agent 封存与 Hub 解开必须用同一个值；分段序号取记录帧里的 Seg。
func RecordSealContext(sid string, seg uint32) []byte {
	b := make([]byte, 0, len(sid)+1+10)
	b = append(b, sid...)
	b = append(b, 0)
	return strconv.AppendUint(b, uint64(seg), 10)
}

// 加密记录帧的错误。
var (
	ErrBadSealedFrame = errors.New("termproto: bad sealed record frame")
)

// EncodeSealedRecordData 组出 RecFlagSealed 帧的 Data：hdrLen u16 BE | 密钥头 | 若干条「len uvarint | 密文体」。
func EncodeSealedRecordData(header, events []byte) []byte {
	out := make([]byte, 0, 2+len(header)+len(events))
	out = binary.BigEndian.AppendUint16(out, uint16(len(header)))
	out = append(out, header...)
	return append(out, events...)
}

// DecodeSealedRecordData 拆开 RecFlagSealed 帧的 Data；返回的切片与 data 共享底层数组。
func DecodeSealedRecordData(data []byte) (header, events []byte, err error) {
	if len(data) < 2 {
		return nil, nil, ErrBadSealedFrame
	}
	n := int(binary.BigEndian.Uint16(data))
	if n == 0 || len(data) < 2+n {
		return nil, nil, ErrBadSealedFrame
	}
	return data[2 : 2+n], data[2+n:], nil
}

// NextSealedRecord 从 events 开头取出一条记录的密文体，返回密文体与这条记录占用的总字节数（含 len 前缀）。
// 数据不足或长度不合法时返回错误（Agent 只会发送完整的记录，所以这代表帧被损坏）。
func NextSealedRecord(events []byte) (body []byte, used int, err error) {
	ln, n := binary.Uvarint(events)
	if n <= 0 || ln == 0 || ln > MaxSealedRecordBody || uint64(len(events)-n) < ln {
		return nil, 0, ErrBadSealedFrame
	}
	return events[n : n+int(ln)], n + int(ln), nil
}
