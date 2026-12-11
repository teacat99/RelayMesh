package recordkey

import (
	"encoding/base64"
	"errors"
	"os"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
)

// Agent 端用 Recipient() 给出的公钥封装，Hub 用 UnwrapDEK 解开：端到端走一遍。
func TestRecipientAndUnwrapDEKRoundTrip(t *testing.T) {
	k := New(Options{Enabled: true, EnvKey: base64.StdEncoding.EncodeToString(newSeed(t))})
	rcpt, ok := k.Recipient()
	if !ok {
		t.Fatal("开关开着且有密钥，应当有接收方")
	}
	if got := recordcrypt.KIDHex(rcpt.KID); got != k.KeyID() {
		t.Fatalf("接收方指纹 %s 与 Keeper 指纹 %s 不一致", got, k.KeyID())
	}
	s, err := recordcrypt.NewSealer(rcpt, []byte("sid|1"))
	if err != nil {
		t.Fatal(err)
	}
	body := s.Seal([]byte("secret output"))

	o, err := recordcrypt.NewOpener(s.Header(), k, []byte("sid|1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, got, err := o.Open(body); err != nil || string(got) != "secret output" {
		t.Fatalf("解开 = %q, %v", got, err)
	}
}

func TestUnwrapDEKWithWrongHubKey(t *testing.T) {
	a := New(Options{Enabled: true, EnvKey: base64.StdEncoding.EncodeToString(newSeed(t))})
	b := New(Options{Enabled: true, EnvKey: base64.StdEncoding.EncodeToString(newSeed(t))})
	rcpt, _ := a.Recipient()
	s, err := recordcrypt.NewSealer(rcpt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.UnwrapDEK(s.Header()); !errors.Is(err, recordcrypt.ErrKeyMismatch) {
		t.Fatalf("别的 Hub 的密钥应得到 ErrKeyMismatch: %v", err)
	}
}

// 开关关着时不再下发公钥，但已有密钥文件时照样能解开以前的记录；而且解密永远不会创建密钥文件。
func TestSwitchOffStopsRecipientButStillUnwraps(t *testing.T) {
	dir := t.TempDir()
	on := New(Options{Enabled: true, DataDir: dir})
	rcpt, ok := on.Recipient()
	if !ok {
		t.Fatal("开关开着应当有接收方并自动生成密钥")
	}
	s, err := recordcrypt.NewSealer(rcpt, nil)
	if err != nil {
		t.Fatal(err)
	}

	off := New(Options{Enabled: false, DataDir: dir})
	if _, ok := off.Recipient(); ok {
		t.Fatal("开关关着不该再下发接收方")
	}
	if _, err := off.UnwrapDEK(s.Header()); err != nil {
		t.Fatalf("开关关着、密钥还在时仍应能解开: %v", err)
	}
}

func TestUnwrapDEKWithoutKeyNeverCreatesFile(t *testing.T) {
	dir := t.TempDir()
	k := New(Options{Enabled: false, DataDir: dir})
	hdr := make([]byte, recordcrypt.HeaderLen)
	hdr[0] = recordcrypt.Version
	if _, err := k.UnwrapDEK(hdr); !errors.Is(err, ErrNoKey) {
		t.Fatalf("没有密钥应返回 ErrNoKey: %v", err)
	}
	if _, err := os.Stat(keyFile(dir)); !os.IsNotExist(err) {
		t.Fatalf("解密路径不该创建密钥文件: %v", err)
	}
}

func TestNilKeeperRecipientAndUnwrap(t *testing.T) {
	var k *Keeper
	if _, ok := k.Recipient(); ok {
		t.Fatal("nil Keeper 不该有接收方")
	}
	if _, err := k.UnwrapDEK(nil); !errors.Is(err, ErrNoKey) {
		t.Fatalf("nil Keeper 解开应返回 ErrNoKey: %v", err)
	}
}
