package termproto

import (
	"bytes"
	"encoding/json"
	"testing"
)

func fakeFrames(n int, lastPlain int) []byte {
	var b []byte
	for i := 0; i < n; i++ {
		l := RunSealedFrameLen
		if i == n-1 && lastPlain > 0 {
			l = lastPlain + RunFrameTag
		}
		b = append(b, bytes.Repeat([]byte{byte(i + 1)}, l)...)
	}
	return b
}

func TestSealedRunDataRoundTrip(t *testing.T) {
	header := bytes.Repeat([]byte{0xAB}, 101)
	frames := fakeFrames(1, 0)
	data := EncodeSealedRunData(RunKindTail, 7, header, frames)
	kind, first, h, f, err := DecodeSealedRunData(data)
	if err != nil {
		t.Fatal(err)
	}
	if kind != RunKindTail || first != 7 || !bytes.Equal(h, header) || !bytes.Equal(f, frames) {
		t.Fatalf("回读不一致: kind=%d first=%d hdr=%d frames=%d", kind, first, len(h), len(f))
	}
	if len(data) != sealedRunFixed+len(header)+len(frames) {
		t.Fatalf("长度 = %d", len(data))
	}
	// 一帧密文 + 固定开销必须装得进单个应答帧，且预留要够装下 7 字节固定头与 101 字节的密钥头。
	if len(data) > MaxRunDataFrame {
		t.Fatalf("一整帧密文装不进一个应答帧: %d > %d", len(data), MaxRunDataFrame)
	}
	if SealedRunReserve < sealedRunFixed+101 {
		t.Fatalf("SealedRunReserve=%d 装不下固定头与密钥头", SealedRunReserve)
	}
}

func TestDecodeSealedRunDataRejectsMalformed(t *testing.T) {
	header := bytes.Repeat([]byte{1}, 101)
	good := EncodeSealedRunData(RunKindHead, 0, header, fakeFrames(1, 40))
	if _, _, _, _, err := DecodeSealedRunData(good); err != nil {
		t.Fatalf("好帧被拒: %v", err)
	}
	cases := map[string][]byte{
		"空":        nil,
		"短于固定头":    good[:sealedRunFixed-1],
		"种类 0":     EncodeSealedRunData(0, 0, header, fakeFrames(1, 40)),
		"种类 meta":  EncodeSealedRunData(RunKindMeta, 0, header, fakeFrames(1, 40)),
		"种类 99":    EncodeSealedRunData(99, 0, header, fakeFrames(1, 40)),
		"密钥头长度为 0": EncodeSealedRunData(RunKindHead, 0, nil, fakeFrames(1, 40)),
		"密钥头超出数据":  append(append([]byte{RunKindHead, 0, 0, 0, 0, 0xFF, 0xFF}, header...), fakeFrames(1, 40)...),
		"没有密文帧":    EncodeSealedRunData(RunKindHead, 0, header, nil),
		"帧只有标签":    EncodeSealedRunData(RunKindHead, 0, header, make([]byte, RunFrameTag)),
	}
	for name, data := range cases {
		if _, _, _, _, err := DecodeSealedRunData(data); err == nil {
			t.Errorf("%s: 应被拒绝", name)
		}
	}
}

func TestSplitSealedRunFrames(t *testing.T) {
	// 两个整帧 + 一个短帧。
	parts, err := SplitSealedRunFrames(fakeFrames(3, 5))
	if err != nil || len(parts) != 3 {
		t.Fatalf("切分 = %d, %v", len(parts), err)
	}
	if len(parts[0]) != RunSealedFrameLen || len(parts[1]) != RunSealedFrameLen || len(parts[2]) != 5+RunFrameTag {
		t.Fatalf("各帧长度 = %d %d %d", len(parts[0]), len(parts[1]), len(parts[2]))
	}
	// 单个整帧。
	if parts, err := SplitSealedRunFrames(fakeFrames(1, 0)); err != nil || len(parts) != 1 {
		t.Fatalf("单帧 = %d, %v", len(parts), err)
	}
	// 末尾只剩标签长度（没有明文）与空输入都不合法。
	bad := append(fakeFrames(1, 0), make([]byte, RunFrameTag)...)
	if _, err := SplitSealedRunFrames(bad); err == nil {
		t.Fatal("没有明文的尾帧应被拒绝")
	}
	if _, err := SplitSealedRunFrames(nil); err == nil {
		t.Fatal("空输入应被拒绝")
	}
}

func TestSealedRunPlainLen(t *testing.T) {
	cases := []struct{ frames, lastPlain, want int }{
		{1, 0, RunFrameSize},
		{2, 0, 2 * RunFrameSize},
		{1, 10, 10},
		{3, 77, 2*RunFrameSize + 77},
	}
	for _, c := range cases {
		if got := SealedRunPlainLen(fakeFrames(c.frames, c.lastPlain)); got != c.want {
			t.Errorf("frames=%d last=%d: got %d want %d", c.frames, c.lastPlain, got, c.want)
		}
	}
}

func TestRunSealContextBindsRunStreamAndKind(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef"
	other := "fedcba9876543210fedcba9876543210"
	seen := map[string]string{}
	for _, c := range []struct {
		name string
		ctx  []byte
	}{
		{"基准", RunSealContext(id, StreamStdout, RunKindHead)},
		{"换运行", RunSealContext(other, StreamStdout, RunKindHead)},
		{"换流", RunSealContext(id, StreamStderr, RunKindHead)},
		{"换种类", RunSealContext(id, StreamStdout, RunKindTail)},
		{"元信息", RunSealContext(id, 0, RunKindMeta)},
	} {
		if prev, dup := seen[string(c.ctx)]; dup {
			t.Fatalf("%s 与 %s 的上下文相同", c.name, prev)
		}
		seen[string(c.ctx)] = c.name
	}
}

func TestRunEndSealedRoundTripAndLimit(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef"
	end := RunEnd{T: TRunEnd, ID: id, State: RunExited, Sealed: []byte("blob")}
	data, err := json.Marshal(end)
	if err != nil {
		t.Fatal(err)
	}
	var back RunEnd
	if err := json.Unmarshal(data, &back); err != nil || !bytes.Equal(back.Sealed, []byte("blob")) {
		t.Fatalf("回读 = %q, %v", back.Sealed, err)
	}
	// 没有加密块时 JSON 里不出现该键（老 Hub / 老 Agent 的行为不变）。
	plain, _ := json.Marshal(RunEnd{T: TRunEnd, ID: id, State: RunExited})
	if bytes.Contains(plain, []byte("sealed")) {
		t.Fatalf("未加密时不该出现 sealed: %s", plain)
	}
	// 正常大小原样保留；超限整块丢弃而不是截断。
	if s, ok := (RunEnd{ID: id, State: RunExited, Sealed: make([]byte, RunSealedMax)}).Sanitized(); !ok || len(s.Sealed) != RunSealedMax {
		t.Fatalf("上限内的加密块被改动: ok=%v len=%d", ok, len(s.Sealed))
	}
	if s, ok := (RunEnd{ID: id, State: RunExited, Sealed: make([]byte, RunSealedMax+1)}).Sanitized(); !ok || s.Sealed != nil {
		t.Fatalf("超限的加密块应整块丢弃: ok=%v len=%d", ok, len(s.Sealed))
	}
}
