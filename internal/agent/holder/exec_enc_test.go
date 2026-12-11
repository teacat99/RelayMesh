//go:build !windows

package holder

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/ptyhost"
	"github.com/teacat99/RelayMesh/v2/internal/agent/record"
	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 运行输出加密（#329 第 2 期，增量 B）在守护进程这一层的行为：策略翻译、落盘形态、run_read 应答、补报。

// readRunAll 像 Hub 的 readRun 那样读完一次 run_read 应答：按 Last 标志收齐帧、解开加密帧、裁掉对齐多出的前缀与超出上限的尾巴。
// 返回拼起来的明文、缺口次数，以及加密帧 / 明文帧各有多少个。
func (h encHub) readRunAll(t *testing.T, rd *fakeSink, req uint32, id string, stream byte, off uint64, max int) (out []byte, gaps, sealedN, plainN int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		rd.mu.Lock()
		frames := append([][]byte(nil), rd.bins...)
		rd.mu.Unlock()
		out, gaps, sealedN, plainN = nil, 0, 0, 0
		last, first := false, true
		openers := map[string]*recordcrypt.Opener{}
		for _, fr := range frames {
			c, err := termproto.DecodeRunData(fr)
			if err != nil {
				t.Fatal(err)
			}
			if c.Req != req {
				continue
			}
			if c.Flags&termproto.RunFlagGap != 0 {
				gaps++
			}
			var plain []byte
			if c.Flags&termproto.RunFlagSealed != 0 {
				sealedN++
				kind, firstIdx, header, frames, err := termproto.DecodeSealedRunData(c.Data)
				if err != nil {
					t.Fatalf("加密应答帧结构不对: %v", err)
				}
				key := string(header) + string([]byte{kind})
				op := openers[key]
				if op == nil {
					op, err = recordcrypt.NewOpener(header, h, termproto.RunSealContext(id, stream, kind))
					if err != nil {
						t.Fatalf("NewOpener: %v", err)
					}
					op.SetMaxPlain(termproto.RunFrameSize)
					openers[key] = op
				}
				parts, err := termproto.SplitSealedRunFrames(frames)
				if err != nil {
					t.Fatal(err)
				}
				for i, p := range parts {
					pt, err := op.OpenFrame(uint64(firstIdx)+uint64(i), p)
					if err != nil {
						t.Fatalf("解开第 %d 帧: %v", uint64(firstIdx)+uint64(i), err)
					}
					plain = append(plain, pt...)
				}
				if got := c.Next - c.Off; got != uint64(len(plain)) {
					t.Fatalf("Next-Off=%d，解开后 %d 字节", got, len(plain))
				}
			} else {
				plainN++
				plain = c.Data
			}
			if first && c.Off < off {
				plain = plain[min(uint64(len(plain)), off-c.Off):]
			}
			first = false
			out = append(out, plain...)
			last = last || c.Flags&termproto.RunFlagLast != 0
		}
		if last {
			if len(out) > max {
				out = out[:max]
			}
			return out, gaps, sealedN, plainN
		}
		if time.Now().After(deadline) {
			t.Fatalf("等 run_read 应答超时（已收到 %d 帧）", len(frames))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// openRunSecrets 解开补报结束事件里的加密块。
func (h encHub) openRunSecrets(t *testing.T, id string, blob []byte) termproto.RunSecrets {
	t.Helper()
	op, err := recordcrypt.NewOpener(blob[:recordcrypt.HeaderLen], h, termproto.RunSealContext(id, 0, termproto.RunKindMeta))
	if err != nil {
		t.Fatal(err)
	}
	op.SetMaxPlain(termproto.MaxRunMetaPlain)
	_, plain, err := op.Open(blob[recordcrypt.HeaderLen:])
	if err != nil {
		t.Fatalf("解开元信息块: %v", err)
	}
	var s termproto.RunSecrets
	if err := json.Unmarshal(plain, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// dirContainsAny 报告目录里的任一文件是否包含任一明文标记。
func dirContainsAny(t *testing.T, dir string, needles ...string) bool {
	t.Helper()
	for _, n := range needles {
		if dirContains(t, dir, n) {
			return true
		}
	}
	return false
}

const holderEncMarker = "HOLDER-ENC-MARKER"

// 6000 行、每行 27 字节的确定输出，远超头 + 尾的容量。
func holderEncCmd() (cmd string, full []byte) {
	var b bytes.Buffer
	for i := 0; i < 6000; i++ {
		fmt.Fprintf(&b, "%s-%08d\n", holderEncMarker, i)
	}
	return `i=0; while [ $i -lt 6000 ]; do printf '` + holderEncMarker + `-%08d\n' $i; i=$((i+1)); done; printf 'HOLDER-ENC-ERR' 1>&2`, b.Bytes()
}

func TestExecEncryptedRunKeepsCipherOnDiskAndHubCanReadIt(t *testing.T) {
	hub := newEncHub(t)
	const head, tail = 40 << 10, 20 << 10
	m, sink := newTestExec(t, func(o *ExecOptions) { o.HeadBytes, o.TailBytes = head, tail })
	m.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: hub.pol})
	cmd, full := holderEncCmd()
	id := testRunID(101)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: cmd, Cwd: t.TempDir()}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	end := sink.waitEnd(t, id)
	if end.State != termproto.RunExited || end.OutBytes != int64(len(full)) || end.Out != nil {
		t.Fatalf("结局不对: %+v", end)
	}
	// 首次上报来自内存里的明文（走 TLS 直达 Hub），不带加密块。
	if !strings.Contains(string(end.PrevHead), holderEncMarker) || end.Sealed != nil {
		t.Fatalf("首次上报应带明文预览且没有加密块: sealed=%d prev=%q", len(end.Sealed), end.PrevHead)
	}
	// 盘上没有任何明文：输出文件与元信息都是密文。
	if dirContainsAny(t, filepath.Join(m.o.Dir, id), holderEncMarker, "HOLDER-ENC-ERR", "printf") {
		t.Fatal("运行目录里出现了明文")
	}

	// 整体读取：开头 40 KiB + 缺口 + 结尾 20 KiB，与明文运行逐字节一致。
	rd := newFakeSink()
	m.ServeRead(rd, termproto.RunRead{Req: 7, ID: id, Stream: "stdout", Off: 0, Max: termproto.MaxRunRead})
	got, gaps, sealedN, plainN := hub.readRunAll(t, rd, 7, id, termproto.StreamStdout, 0, termproto.MaxRunRead)
	want := append(append([]byte(nil), full[:head]...), full[len(full)-tail:]...)
	if !bytes.Equal(got, want) || gaps != 1 {
		t.Fatalf("读出 %d 字节（想要 %d）、缺口 %d 次", len(got), len(want), gaps)
	}
	if sealedN == 0 || plainN != 0 {
		t.Fatalf("结束后的运行应全部以加密帧回答: sealed=%d plain=%d", sealedN, plainN)
	}

	// 从帧中间开始读一小段：Agent 只能整帧交出（起点早于请求），Hub 裁剪后得到恰好的字节。
	rd2 := newFakeSink()
	m.ServeRead(rd2, termproto.RunRead{Req: 8, ID: id, Stream: "stdout", Off: 17000, Max: 5000})
	got, _, _, _ = hub.readRunAll(t, rd2, 8, id, termproto.StreamStdout, 17000, 5000)
	if !bytes.Equal(got, full[17000:22000]) {
		t.Fatalf("从帧中间读：得到 %d 字节，内容不对", len(got))
	}

	// stderr 很小，全部落在开头文件的一个短帧里。
	rd3 := newFakeSink()
	m.ServeRead(rd3, termproto.RunRead{Req: 9, ID: id, Stream: "stderr", Off: 0, Max: 1024})
	got, _, sealedN, _ = hub.readRunAll(t, rd3, 9, id, termproto.StreamStderr, 0, 1024)
	if string(got) != "HOLDER-ENC-ERR" || sealedN != 1 {
		t.Fatalf("stderr = %q，加密帧 %d 个", got, sealedN)
	}
}

func TestExecEncryptedRunReplaysEndWithSealedBlockOnly(t *testing.T) {
	hub := newEncHub(t)
	m, _ := newTestExec(t, nil)
	m.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: hub.pol})
	m.SetSink(nil) // 控制端不在：结束事件无处可投，只能靠补报
	id := testRunID(102)
	cwd := t.TempDir()
	cmd := "printf 'SECRET-OUT-9'; printf 'SECRET-ERR-9' 1>&2"
	if f := m.StartRun(termproto.Run{ID: id, Cmd: cmd, Cwd: cwd}); f != nil {
		t.Fatal(f)
	}
	eventually(t, "运行结束", func() bool { return m.ActiveCount() == 0 })
	if dirContainsAny(t, filepath.Join(m.o.Dir, id), "SECRET-OUT-9", "SECRET-ERR-9") {
		t.Fatal("运行目录里出现了明文")
	}

	late := newFakeSink()
	m.SetSink(late)
	m.Sync()
	end := late.waitEnd(t, id)
	if end.State != termproto.RunExited || end.Sealed == nil {
		t.Fatalf("补报应带加密块: %+v", end)
	}
	if end.Out != nil || end.Err != nil || end.PrevHead != nil || end.PrevTail != nil {
		t.Fatalf("补报的结束事件不该带任何明文: out=%q err=%q prev=%q", end.Out, end.Err, end.PrevHead)
	}
	sec := hub.openRunSecrets(t, id, end.Sealed)
	if string(sec.InlineOut) != "SECRET-OUT-9" || string(sec.InlineErr) != "SECRET-ERR-9" || sec.Cmd != cmd || sec.Cwd != cwd {
		t.Fatalf("解开后的敏感字段不对: %+v", sec)
	}
	if !strings.Contains(string(sec.PrevHead), "SECRET-OUT-9") {
		t.Fatalf("预览丢失: %q", sec.PrevHead)
	}
}

func TestExecWithoutEncPolicyKeepsPlaintextOnDisk(t *testing.T) {
	m, sink := newTestExec(t, nil)
	m.ApplyPolicy(termproto.Policy{Terminal: true}) // 没有 RecEnc：与以前完全一样
	id := testRunID(103)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: "printf 'PLAIN-BASELINE'"}); f != nil {
		t.Fatal(f)
	}
	end := sink.waitEnd(t, id)
	if end.Sealed != nil || string(end.Out) != "PLAIN-BASELINE" {
		t.Fatalf("未启用加密时的结束事件: %+v", end)
	}
	if !dirContains(t, filepath.Join(m.o.Dir, id), "PLAIN-BASELINE") {
		t.Fatal("未启用加密时输出应以明文落盘（行为不变）")
	}
	rd := newFakeSink()
	m.ServeRead(rd, termproto.RunRead{Req: 3, ID: id, Stream: "stdout", Max: 1024})
	hub := newEncHub(t)
	got, _, sealedN, plainN := hub.readRunAll(t, rd, 3, id, termproto.StreamStdout, 0, 1024)
	if string(got) != "PLAIN-BASELINE" || sealedN != 0 || plainN != 1 {
		t.Fatalf("got=%q sealed=%d plain=%d", got, sealedN, plainN)
	}
}

func TestExecInvalidEncKeyNeverFallsBackToPlaintextOnDisk(t *testing.T) {
	m, sink := newTestExec(t, nil)
	bad := &termproto.RecEnc{KID: "0000000000000000", Pub: "bm90IGEga2V5"}
	m.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: bad})
	id := testRunID(104)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: "printf 'MEM-ONLY-OUT'"}); f != nil {
		t.Fatalf("命令照样要跑: %+v", f)
	}
	end := sink.waitEnd(t, id)
	if end.State != termproto.RunExited || string(end.Out) != "MEM-ONLY-OUT" {
		t.Fatalf("结局不对: %+v", end)
	}
	if _, err := os.Stat(filepath.Join(m.o.Dir, id)); !os.IsNotExist(err) {
		t.Fatalf("接收方不可用时不该在磁盘上留任何东西: %v", err)
	}
	// 输出仍能读（内存里的，以明文回答）。
	rd := newFakeSink()
	m.ServeRead(rd, termproto.RunRead{Req: 4, ID: id, Stream: "stdout", Max: 1024})
	got, _, sealedN, plainN := newEncHub(t).readRunAll(t, rd, 4, id, termproto.StreamStdout, 0, 1024)
	if string(got) != "MEM-ONLY-OUT" || sealedN != 0 || plainN != 1 {
		t.Fatalf("got=%q sealed=%d plain=%d", got, sealedN, plainN)
	}
	// 之后换成有效的公钥，新运行就恢复加密落盘。
	hub := newEncHub(t)
	m.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: hub.pol})
	id2 := testRunID(105)
	if f := m.StartRun(termproto.Run{ID: id2, Cmd: "printf 'NOW-SEALED'"}); f != nil {
		t.Fatal(f)
	}
	sink.waitEnd(t, id2)
	if dirContains(t, filepath.Join(m.o.Dir, id2), "NOW-SEALED") {
		t.Fatal("换成有效公钥之后新运行不该写明文")
	}
}

func newHostEnvWithExec(t *testing.T, stateDir, runDir string) *hostEnv {
	t.Helper()
	spawn := &ptyhost.FakeSpawner{}
	h, err := NewHost(HostOptions{
		Manager: ManagerOptions{
			Spawner: spawn,
			Shell: func(rows, cols uint16) (ptyhost.Spec, error) {
				return ptyhost.Spec{Path: "/bin/fakeshell", Rows: rows, Cols: cols}, nil
			},
		},
		Version:    "1.0-test",
		Persistent: true,
		StateDir:   stateDir,
		Exec:       &ExecOptions{Dir: runDir, KillGrace: 300 * time.Millisecond},
		Record: &record.Options{
			Dir: filepath.Join(stateDir, "rec"), MinFree: -1, NoCompress: true, FlushEvery: 10 * time.Millisecond, GCInterval: time.Hour,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.Start()
	t.Cleanup(func() { h.Close(false) })
	return &hostEnv{host: h, spawn: spawn}
}

// 守护进程重启后，Hub 还没连上，上一份加密策略就已经生效：第一个新运行的输出从第一个字节起就是密文。
func TestExecEncPolicyIsPersistedAndReappliedOnRestart(t *testing.T) {
	hub := newEncHub(t)
	stateDir, runDir := t.TempDir(), filepath.Join(t.TempDir(), "runs")
	first := newHostEnvWithExec(t, stateDir, runDir)
	first.host.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: hub.pol})
	first.host.Close(true)

	second := newHostEnvWithExec(t, stateDir, runDir)
	sink := newFakeSink()
	second.host.Exec().SetSink(sink)
	id := testRunID(106)
	if f := second.host.Exec().StartRun(termproto.Run{ID: id, Cmd: "printf 'AFTER-RESTART-SECRET'"}); f != nil {
		t.Fatal(f)
	}
	sink.waitEnd(t, id)
	if dirContains(t, filepath.Join(runDir, id), "AFTER-RESTART-SECRET") {
		t.Fatal("重启后新运行的目录里出现了明文")
	}
	rd := newFakeSink()
	second.host.Exec().ServeRead(rd, termproto.RunRead{Req: 5, ID: id, Stream: "stdout", Max: 1024})
	got, _, sealedN, _ := hub.readRunAll(t, rd, 5, id, termproto.StreamStdout, 0, 1024)
	if string(got) != "AFTER-RESTART-SECRET" || sealedN != 1 {
		t.Fatalf("got=%q sealed=%d", got, sealedN)
	}
}
