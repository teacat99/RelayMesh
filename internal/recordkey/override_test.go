package recordkey

import (
	"encoding/base64"
	"errors"
	"os"
	"sync"
	"testing"
)

// 运行期覆盖开关（#363）：设置页里可以直接开 / 关记录加密，不用改环境变量、不用重启。

func ptrBool(v bool) *bool { return &v }

func TestOverrideTurnsTheSwitchOnAtRuntimeAndPrepareCreatesTheKey(t *testing.T) {
	dir := t.TempDir()
	k := New(Options{Enabled: false, DataDir: dir})
	if k.Switch() || k.Active() {
		t.Fatal("环境变量没开：一开始应是关着的")
	}
	if st := k.Status(); st.Switch || st.Overridden || st.EnvDefault || st.State != StateOff {
		t.Fatalf("初始状态: %+v", st)
	}

	k.Override(ptrBool(true))
	if !k.Switch() {
		t.Fatal("覆盖为开启后开关应是开着的")
	}
	// 开关刚打开、密钥还没准备好：状态如实说「没有密钥」，不假装已经保护。
	if st := k.Status(); !st.Switch || !st.Overridden || st.EnvDefault || st.State != StateNoKey {
		t.Fatalf("刚开启、尚未准备密钥: %+v", st)
	}
	if _, err := os.Stat(keyFile(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Status 不应创建密钥文件: %v", err)
	}

	k.Prepare()
	if _, err := os.Stat(keyFile(dir)); err != nil {
		t.Fatalf("Prepare 应在数据目录里创建密钥文件: %v", err)
	}
	st := k.Status()
	if st.State != StateActive || st.Source != SourceFile || st.KeyID == "" || !st.Overridden {
		t.Fatalf("准备好之后: %+v", st)
	}
	sealed, err := k.Seal("whoami", "terminal_runs|r1|command")
	if err != nil || sealed == "whoami" {
		t.Fatalf("应能加密: %q %v", sealed, err)
	}
	if got, err := k.Open(sealed, "terminal_runs|r1|command"); err != nil || got != "whoami" {
		t.Fatalf("应能解开: %q %v", got, err)
	}
}

func TestOverrideOffKeepsTheKeyAndOldCiphertextStaysReadable(t *testing.T) {
	seed := base64.StdEncoding.EncodeToString(newSeed(t))
	k := New(Options{Enabled: true, EnvKey: seed})
	sealed, err := k.Seal("secret command", "terminal_runs|r1|command")
	if err != nil {
		t.Fatal(err)
	}
	kid := k.Status().KeyID

	k.Override(ptrBool(false))
	if k.Switch() || k.Active() {
		t.Fatal("覆盖为关闭后不应再要求加密")
	}
	st := k.Status()
	if st.State != StateOff || !st.Overridden || !st.EnvDefault || st.KeyID != kid {
		t.Fatalf("关闭后：状态为关闭、密钥指纹仍在、环境变量默认仍是开: %+v", st)
	}
	if got, err := k.Open(sealed, "terminal_runs|r1|command"); err != nil || got != "secret command" {
		t.Fatalf("关闭开关不能让旧密文读不出来: %q %v", got, err)
	}
	if _, ok := k.Recipient(); ok {
		t.Fatal("关闭后不应再向主机下发加密接收方")
	}
}

func TestOverrideNilRestoresTheEnvironmentDefault(t *testing.T) {
	seed := base64.StdEncoding.EncodeToString(newSeed(t))
	on := New(Options{Enabled: true, EnvKey: seed})
	on.Override(ptrBool(false))
	if on.Switch() {
		t.Fatal("应已被覆盖为关闭")
	}
	// 环境变量给的值不随覆盖变：「恢复默认」会回到它，界面也把它写在旁边。
	if !on.EnvDefault() || !on.Status().EnvDefault {
		t.Fatalf("覆盖为关闭后环境默认值仍应是开: %+v", on.Status())
	}
	on.Override(nil)
	if !on.Switch() || !on.Active() || on.Status().Overridden {
		t.Fatalf("恢复默认应回到环境变量的「开」: %+v", on.Status())
	}

	off := New(Options{Enabled: false, EnvKey: seed})
	off.Override(ptrBool(true))
	if !off.Active() {
		t.Fatal("应已被覆盖为开启")
	}
	if off.EnvDefault() || off.Status().EnvDefault {
		t.Fatalf("覆盖为开启后环境默认值仍应是关: %+v", off.Status())
	}
	off.Override(nil)
	if off.Switch() || off.Active() || off.Status().Overridden {
		t.Fatalf("恢复默认应回到环境变量的「关」: %+v", off.Status())
	}
}

func TestOverrideOffBeforeAnyKeyNeverCreatesAFileAndSealRaceIsNotAFailure(t *testing.T) {
	dir := t.TempDir()
	k := New(Options{Enabled: true, DataDir: dir})
	k.Override(ptrBool(false))
	// 调用方在 Active() 为真时来加密，开关恰好在这之间被关掉、又从来没有过密钥：
	// 这不是密钥故障，不计入失败次数（否则设置页会冒出「加密失败 N 次」的假警报），也不会创建密钥文件。
	if _, err := k.Seal("x", "aad"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("应返回 ErrNoKey: %v", err)
	}
	if n := k.Status().SealFailures; n != 0 {
		t.Fatalf("开关关着时的这种失败不应计数: %d", n)
	}
	if _, err := os.Stat(keyFile(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("开关关着时不应创建密钥文件: %v", err)
	}
}

func TestOverrideOnWithoutAnyKeySourceStaysPlaintextAndCountsFailures(t *testing.T) {
	// 没有数据目录也没有环境变量：开关再开也拿不到密钥。状态如实说 no_key，Seal 失败要计数（调用方退回明文并告警）。
	k := New(Options{Enabled: false})
	k.Override(ptrBool(true))
	if k.Active() {
		t.Fatal("没有密钥来源时不应 Active")
	}
	if st := k.Status(); st.State != StateNoKey || !st.Switch {
		t.Fatalf("应是 no_key: %+v", st)
	}
	if _, err := k.Seal("x", "aad"); err == nil {
		t.Fatal("没有密钥时 Seal 应失败")
	}
	if n := k.Status().SealFailures; n != 1 {
		t.Fatalf("开关开着却加密失败应计数: %d", n)
	}
}

func TestOverrideIsRaceFreeWithConcurrentReaders(t *testing.T) {
	seed := base64.StdEncoding.EncodeToString(newSeed(t))
	k := New(Options{Enabled: true, EnvKey: seed})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = k.Active()
				_ = k.Status()
				_, _ = k.Recipient()
				if k.Active() {
					_, _ = k.Seal("x", "aad")
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		switch i % 3 {
		case 0:
			k.Override(ptrBool(false))
		case 1:
			k.Override(ptrBool(true))
		default:
			k.Override(nil)
		}
	}
	close(stop)
	wg.Wait()
	if n := k.Status().SealFailures; n != 0 {
		t.Fatalf("有密钥可用时反复切换开关不应产生加密失败: %d", n)
	}
}

func TestNilKeeperOverrideAndEnvDefaultAreSafe(t *testing.T) {
	var k *Keeper
	k.Override(ptrBool(true))
	k.Override(nil)
	if k.EnvDefault() || k.Switch() {
		t.Fatal("nil Keeper 永远是关着的")
	}
}
