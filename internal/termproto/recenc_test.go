package termproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
)

// 没有加密策略时，下发给 Agent 的 JSON 里不能出现 rec_enc 键：老版 Agent、以及 #329 之前的 Hub 行为都保持不变。
func TestPolicyOmitsRecEncWhenUnset(t *testing.T) {
	data, err := json.Marshal(Policy{Terminal: true, RecMaxLines: 100})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "rec_enc") {
		t.Fatalf("没有加密策略时不该出现 rec_enc: %s", data)
	}
	var back Policy
	if err := json.Unmarshal(data, &back); err != nil || back.RecEnc != nil {
		t.Fatalf("回读 = %+v, %v", back, err)
	}
}

func TestPolicyRecEncRoundTrip(t *testing.T) {
	in := Policy{Terminal: true, RecEnc: &RecEnc{KID: "1888-3a70-610c-53a1", Pub: "AAAA"}}
	data, err := Marshal(PolicyMsg{T: TPolicy, Policy: in})
	if err != nil {
		t.Fatal(err)
	}
	var out PolicyMsg
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Policy.RecEnc == nil || *out.Policy.RecEnc != *in.RecEnc {
		t.Fatalf("回读 = %+v", out.Policy.RecEnc)
	}
}

// 老版 Agent 的 Policy 结构里没有 rec_enc：解码新 Hub 的策略不能失败，也不能把别的字段弄丢。
func TestOldAgentDecodesPolicyWithRecEnc(t *testing.T) {
	type oldPolicy struct {
		Terminal    bool `json:"terminal"`
		MaxSessions int  `json:"max_sessions,omitempty"`
		RecOff      bool `json:"rec_off,omitempty"`
		RecMaxLines int  `json:"rec_max_lines,omitempty"`
	}
	data, err := json.Marshal(Policy{Terminal: true, MaxSessions: 7, RecMaxLines: 123, RecEnc: &RecEnc{KID: "k", Pub: "p"}})
	if err != nil {
		t.Fatal(err)
	}
	var old oldPolicy
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatalf("老版 Agent 解码失败: %v", err)
	}
	if !old.Terminal || old.MaxSessions != 7 || old.RecMaxLines != 123 {
		t.Fatalf("老版 Agent 读到的字段不对: %+v", old)
	}
}

func TestSealedRecordFrameFlagRoundTripsAndIsDistinct(t *testing.T) {
	for _, other := range []byte{RecFlagEOF, RecFlagSkipped, RecFlagLast} {
		if other&RecFlagSealed != 0 {
			t.Fatalf("RecFlagSealed 与别的标志位重叠: %#x", other)
		}
	}
	in := RecordChunk{Req: 9, Flags: RecFlagSealed | RecFlagEOF, Seg: 2, Off: 5, NextSeg: 2, NextOff: 80, Data: []byte("sealed")}
	out, err := DecodeRecord(EncodeRecord(in))
	if err != nil {
		t.Fatal(err)
	}
	if out.Flags != in.Flags || string(out.Data) != "sealed" || out.NextOff != 80 {
		t.Fatalf("回读 = %+v", out)
	}
}

func TestHolderCapRecEncIsAdvertisable(t *testing.T) {
	h := Holder{T: THolder, State: HolderReady, Caps: []string{"policy", HolderCapRecLines, HolderCapRecEnc}}.Sanitized()
	found := false
	for _, c := range h.Caps {
		found = found || c == HolderCapRecEnc
	}
	if !found {
		t.Fatalf("holder 帧净化后丢了 %q: %v", HolderCapRecEnc, h.Caps)
	}
	if len(HolderCapRecEnc) > 24 {
		t.Fatalf("能力位名超过净化上限 24 字符: %q", HolderCapRecEnc)
	}
}

// RecEnc 是指针：策略比较必须看内容。每次生成的策略都是新对象，若直接用 ==，握手后「策略没变就不补推」会永远判成「变了」。
func TestPolicyEqualComparesRecEncByValue(t *testing.T) {
	a := Policy{Terminal: true, IdleSec: 60, RecMaxLines: 10, RecEnc: &RecEnc{KID: "k1", Pub: "AAAA"}}
	b := a
	b.RecEnc = &RecEnc{KID: "k1", Pub: "AAAA"} // 另一个对象，内容相同
	if a == b {
		t.Fatal("前提：指针不同，直接比较应判不相等（这正是需要 Equal 的原因）")
	}
	if !a.Equal(b) {
		t.Fatal("内容相同的策略应相等")
	}
	for name, mut := range map[string]func(p *Policy){
		"公钥不同":   func(p *Policy) { p.RecEnc = &RecEnc{KID: "k1", Pub: "BBBB"} },
		"指纹不同":   func(p *Policy) { p.RecEnc = &RecEnc{KID: "k2", Pub: "AAAA"} },
		"去掉加密":   func(p *Policy) { p.RecEnc = nil },
		"别的字段不同": func(p *Policy) { p.IdleSec = 61 },
	} {
		c := b
		mut(&c)
		if a.Equal(c) || c.Equal(a) {
			t.Fatalf("%s：不应相等", name)
		}
	}
	if !(Policy{}).Equal(Policy{}) || (Policy{}).Equal(a) || a.Equal(Policy{}) {
		t.Fatal("空策略只与空策略相等")
	}
}

func TestValidRecordEventAcceptsOnlyWholeEvents(t *testing.T) {
	ev := func(kind byte, dt uint64, payload []byte) []byte {
		b := []byte{kind}
		b = binary.AppendUvarint(b, dt)
		b = binary.AppendUvarint(b, uint64(len(payload)))
		return append(b, payload...)
	}
	good := [][]byte{
		ev(1, 0, []byte("x")),
		ev(1, 123456, bytes.Repeat([]byte{'a'}, 300)), // 多字节的 dt 与 len
		ev(2, 7, nil),                                 // 空净荷
		ev(1, 1, bytes.Repeat([]byte{'a'}, MaxRecordEventPayload)),
	}
	for i, b := range good {
		if !ValidRecordEvent(b) {
			t.Fatalf("good[%d] 应有效", i)
		}
	}
	long := ev(1, 1, bytes.Repeat([]byte{'a'}, MaxRecordEventPayload))
	bad := map[string][]byte{
		"空":        nil,
		"只有 kind":  {1},
		"缺 len":    {1, 5},
		"dt 不完整":   {1, 0x80},
		"净荷少一字节":   good[0][:len(good[0])-1],
		"净荷多一字节":   append(append([]byte(nil), good[0]...), 'z'),
		"净荷超过上限":   ev(1, 1, bytes.Repeat([]byte{'a'}, MaxRecordEventPayload+1)),
		"两个事件连在一起": append(append([]byte(nil), good[0]...), good[0]...),
		"长度前缀超大":   append([]byte{1, 0}, binary.AppendUvarint(nil, 1<<40)...),
		"上限事件少一字节": long[:len(long)-1],
	}
	for name, b := range bad {
		if ValidRecordEvent(b) {
			t.Fatalf("%s：不应有效", name)
		}
	}
}
