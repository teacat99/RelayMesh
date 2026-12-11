package holder

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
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

// 记录加密（#329 第 2 期）在守护进程这一层的行为：策略翻译、持久化、能力位。

type encHub struct {
	priv *ecdh.PrivateKey
	pol  *termproto.RecEnc
}

func (h encHub) UnwrapDEK(header []byte) ([]byte, error) {
	return recordcrypt.UnwrapDEK(h.priv, header)
}

func newEncHub(t testing.TB) encHub {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.PublicKey().Bytes()
	return encHub{priv: priv, pol: &termproto.RecEnc{
		KID: recordcrypt.KIDHex(recordcrypt.KIDOf(pub)),
		Pub: base64.StdEncoding.EncodeToString(pub),
	}}
}

// sealedOutput 读完会话记录并用 hub 解开加密页；sealedPages 是加密页的个数。
func sealedOutput(t *testing.T, st *record.Store, sid string, hub encHub) (out string, sealedPages, plainPages int) {
	t.Helper()
	var buf bytes.Buffer
	var seg, off uint32
	for i := 0; i < 1000; i++ {
		pg, err := st.Read(sid, seg, off, record.MaxPageBytes-termproto.SealedFrameReserve)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		var events []record.Event
		if pg.Header != nil {
			sealedPages++
			op, err := recordcrypt.NewOpener(pg.Header, hub, termproto.RecordSealContext(sid, pg.Seg))
			if err != nil {
				t.Fatalf("NewOpener: %v", err)
			}
			op.SetMaxPlain(termproto.MaxRecordPlainEvent)
			rest := pg.Data
			for len(rest) > 0 {
				body, used, err := termproto.NextSealedRecord(rest)
				if err != nil {
					t.Fatal(err)
				}
				_, plain, err := op.Open(body)
				if err != nil {
					t.Fatalf("解开记录: %v", err)
				}
				ev, _, err := record.DecodeEvent(plain)
				if err != nil {
					t.Fatal(err)
				}
				events = append(events, ev)
				rest = rest[used:]
			}
		} else {
			if len(pg.Data) > 0 {
				plainPages++
			}
			es, _, err := record.DecodeEvents(pg.Data)
			if err != nil {
				t.Fatal(err)
			}
			events = es
		}
		for _, e := range events {
			if e.Kind == record.KindOutput {
				buf.Write(e.Payload)
			}
		}
		if pg.EOF {
			break
		}
		seg, off = pg.NextSeg, pg.NextOff
	}
	return buf.String(), sealedPages, plainPages
}

func dirContains(t *testing.T, dir, needle string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, rerr := os.ReadFile(p); rerr == nil && bytes.Contains(b, []byte(needle)) {
			found = true
		}
		return nil
	})
	return found
}

func TestDefaultCapsDeclareRecordEncryption(t *testing.T) {
	if !HasCap(DefaultCaps(), CapRecEnc) {
		t.Fatalf("守护进程应声明 %q 能力: %v", CapRecEnc, DefaultCaps())
	}
	if CapRecEnc != termproto.HolderCapRecEnc {
		t.Fatalf("能力位名不一致: %q vs %q", CapRecEnc, termproto.HolderCapRecEnc)
	}
}

func TestApplyPolicyRecEncSealsNewSessionRecords(t *testing.T) {
	hub := newEncHub(t)
	dir := t.TempDir()
	e := newRecEnv(t, record.Options{Dir: dir}, Limits{})
	e.mgr.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: hub.pol})

	s, term := e.open(t)
	const marker = "SECRET-TOKEN-hunter2-42"
	term.Emit([]byte("$ echo " + marker + "\r\n" + marker + "\r\n"))
	eventually(t, "记录字节数出现", func() bool { return s.info().RecBytes > 0 })
	term.Exit(ptyhost.ExitStatus{Code: 0})
	eventually(t, "记录已收尾", func() bool {
		info, err := e.store.Info(s.id)
		return err == nil && info.EndedMS > 0
	})

	out, sealed, plain := sealedOutput(t, e.store, s.id, hub)
	if !strings.Contains(out, marker) || sealed == 0 || plain != 0 {
		t.Fatalf("out=%q sealedPages=%d plainPages=%d", out, sealed, plain)
	}
	if dirContains(t, dir, marker) {
		t.Fatal("记录目录里出现了明文")
	}
}

func TestApplyPolicyWithoutRecEncKeepsPlaintext(t *testing.T) {
	e := newRecEnv(t, record.Options{}, Limits{})
	e.mgr.ApplyPolicy(termproto.Policy{Terminal: true})
	s, term := e.open(t)
	term.Emit([]byte("plain\r\n"))
	term.Exit(ptyhost.ExitStatus{Code: 0})
	eventually(t, "记录已收尾", func() bool {
		info, err := e.store.Info(s.id)
		return err == nil && info.EndedMS > 0
	})
	if out, _ := recordedOutput(t, e.store, s.id); out != "plain\r\n" {
		t.Fatalf("没有加密策略时应照旧写明文: %q", out)
	}
}

// 公钥无效时绝不退回明文：新会话的记录进入出错状态，磁盘上看不到任何输出。
func TestApplyPolicyInvalidRecEncPausesInsteadOfPlaintext(t *testing.T) {
	hub := newEncHub(t)
	good := *hub.pol
	cases := map[string]*termproto.RecEnc{
		"公钥不是 base64": {KID: good.KID, Pub: "!!!not-base64!!!"},
		"公钥长度不对":      {KID: good.KID, Pub: base64.StdEncoding.EncodeToString([]byte("short"))},
		"缺少指纹":        {Pub: good.Pub},
		"指纹与公钥不符":     {KID: "0000000000000000", Pub: good.Pub},
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			e := newRecEnv(t, record.Options{Dir: dir}, Limits{})
			e.mgr.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: bad})
			s, term := e.open(t)
			const marker = "MUST-NOT-BE-WRITTEN-IN-CLEAR"
			term.Emit([]byte(marker + "\r\n"))
			eventually(t, "记录进入出错状态", func() bool { return s.info().Rec == termproto.RecError })
			time.Sleep(60 * time.Millisecond)
			if dirContains(t, dir, marker) {
				t.Fatal("公钥无效时记录目录里出现了明文")
			}
		})
	}
}

// Hub 之后下发了有效公钥：暂停解除，此后的输出加密写入；Hub 又撤销要求：回到明文。
func TestRecEncPolicyCanBeEnabledAndDisabledMidSession(t *testing.T) {
	hub := newEncHub(t)
	e := newRecEnv(t, record.Options{}, Limits{})
	e.mgr.ApplyPolicy(termproto.Policy{Terminal: true})
	s, term := e.open(t)
	term.Emit([]byte("one\r\n"))
	eventually(t, "第一段写入", func() bool { return s.info().RecBytes > 0 })

	e.mgr.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: hub.pol})
	eventually(t, "加密策略生效", func() bool {
		term.Emit([]byte("two\r\n"))
		_, sealed, _ := sealedOutput(t, e.store, s.id, hub)
		return sealed > 0
	})
	e.mgr.ApplyPolicy(termproto.Policy{Terminal: true})
	term.Exit(ptyhost.ExitStatus{Code: 0})
	eventually(t, "记录已收尾", func() bool {
		info, err := e.store.Info(s.id)
		return err == nil && info.EndedMS > 0
	})
	out, sealed, plain := sealedOutput(t, e.store, s.id, hub)
	if !strings.HasPrefix(out, "one\r\n") || sealed == 0 || plain == 0 {
		t.Fatalf("out=%q sealed=%d plain=%d：应同时有明文页（前后）和加密页（中间）", out, sealed, plain)
	}
}

func newHostEnvWithRecords(t *testing.T, stateDir, recDir string) *hostEnv {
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
		Record: &record.Options{
			Dir: recDir, MinFree: -1, NoCompress: true, FlushEvery: 10 * time.Millisecond, GCInterval: time.Hour,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.Start()
	t.Cleanup(func() { h.Close(false) })
	return &hostEnv{host: h, spawn: spawn}
}

// 守护进程重启后，Hub 还没连上，上一份加密策略就已经生效：第一个新会话的记录从第一个字节起就是密文。
func TestRecEncPolicyIsPersistedAndReappliedOnRestart(t *testing.T) {
	hub := newEncHub(t)
	stateDir, recDir := t.TempDir(), t.TempDir()
	first := newHostEnvWithRecords(t, stateDir, recDir)
	first.host.ApplyPolicy(termproto.Policy{Terminal: true, RecEnc: hub.pol})
	first.host.Close(true)

	second := newHostEnvWithRecords(t, stateDir, recDir)
	info, err := second.host.Manager().Open("after-restart", 24, 80)
	if err != nil {
		t.Fatal(err)
	}
	terms := second.spawn.Terminals()
	const marker = "SECRET-AFTER-RESTART-31337"
	terms[len(terms)-1].Emit([]byte(marker + "\r\n"))
	s := second.host.Manager().Get(info.SID)
	eventually(t, "记录字节数出现", func() bool { return s.info().RecBytes > 0 })
	terms[len(terms)-1].Exit(ptyhost.ExitStatus{Code: 0})
	eventually(t, "记录已收尾", func() bool {
		i, err := second.host.Records().Info(info.SID)
		return err == nil && i.EndedMS > 0
	})
	out, sealed, plain := sealedOutput(t, second.host.Records(), info.SID, hub)
	if !strings.Contains(out, marker) || sealed == 0 || plain != 0 {
		t.Fatalf("out=%q sealed=%d plain=%d", out, sealed, plain)
	}
	if dirContains(t, recDir, marker) {
		t.Fatal("重启后记录目录里出现了明文")
	}
}
