package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 启动时把设置页里保存过的「记录加密」开关套到密钥保管器上（#363）：保存的值优先于环境变量，没保存过沿用环境变量。

func testEnvSeed(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func savePrefEncrypt(t *testing.T, st *store.Store, v *bool) {
	t.Helper()
	if _, err := st.UpdateTerminalPrefs(context.Background(), func(p *store.TerminalPrefs) { p.RecordEncrypt = v }); err != nil {
		t.Fatalf("保存偏好: %v", err)
	}
}

func TestApplyRecordEncryptPrefKeepsTheEnvDefaultWhenNothingSaved(t *testing.T) {
	for _, envOn := range []bool{false, true} {
		st := newMemStore(t)
		k := recordkey.New(recordkey.Options{Enabled: envOn, EnvKey: testEnvSeed(t)})
		applyRecordEncryptPref(context.Background(), st, k)
		if k.Switch() != envOn {
			t.Fatalf("没保存过设置：应沿用环境变量（env=%v），实际开关 %v", envOn, k.Switch())
		}
		if k.Status().Overridden {
			t.Fatalf("没保存过设置：不应显示为被覆盖: %+v", k.Status())
		}
	}
}

func TestApplyRecordEncryptPrefSavedValueWinsOverTheEnvironment(t *testing.T) {
	cases := []struct {
		name   string
		envOn  bool
		saved  bool
		wantOn bool
	}{
		{"环境变量关、设置页开", false, true, true},
		{"环境变量开、设置页关", true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newMemStore(t)
			savePrefEncrypt(t, st, &tc.saved)
			k := recordkey.New(recordkey.Options{Enabled: tc.envOn, EnvKey: testEnvSeed(t)})
			applyRecordEncryptPref(context.Background(), st, k)
			if k.Switch() != tc.wantOn {
				t.Fatalf("保存的值应优先：env=%v saved=%v 期望开关 %v，实际 %v", tc.envOn, tc.saved, tc.wantOn, k.Switch())
			}
			if !k.Status().Overridden {
				t.Fatalf("应显示为来自设置页: %+v", k.Status())
			}
		})
	}
}

// 设置页开启后重启：Prepare 要在开关套上之后才跑，才会准备出密钥；否则重启后开关是开的、密钥却没准备。
func TestApplyRecordEncryptPrefBeforePrepareCreatesTheKeyAfterRestart(t *testing.T) {
	dir := t.TempDir()
	st := newMemStore(t)
	on := true
	savePrefEncrypt(t, st, &on)

	k := recordkey.New(recordkey.Options{Enabled: false, DataDir: dir})
	applyRecordEncryptPref(context.Background(), st, k)
	k.Prepare()

	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(recordkey.FileRel))); err != nil {
		t.Fatalf("设置页开启过：重启后应在数据目录里准备好密钥文件: %v", err)
	}
	if got := k.Status().State; got != recordkey.StateActive {
		t.Fatalf("重启后应是已加密可用，实际 %s", got)
	}
}

// 恢复默认（null）等于没保存过：开关回到环境变量。
func TestApplyRecordEncryptPrefAfterRestoreDefaultFollowsTheEnvironment(t *testing.T) {
	st := newMemStore(t)
	off := false
	savePrefEncrypt(t, st, &off)
	savePrefEncrypt(t, st, nil)
	k := recordkey.New(recordkey.Options{Enabled: true, EnvKey: testEnvSeed(t)})
	applyRecordEncryptPref(context.Background(), st, k)
	if !k.Switch() || k.Status().Overridden {
		t.Fatalf("恢复默认后应回到环境变量（开）且不显示为被覆盖: %+v", k.Status())
	}
}

// 读不到偏好（库已关闭）：不能让终端功能起不来，沿用环境变量。
func TestApplyRecordEncryptPrefFallsBackToTheEnvironmentWhenTheStoreIsUnreadable(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	k := recordkey.New(recordkey.Options{Enabled: true, EnvKey: testEnvSeed(t)})
	_ = st.Close()
	applyRecordEncryptPref(context.Background(), st, k)
	if !k.Switch() {
		t.Fatal("读不到偏好时应沿用环境变量（开）")
	}
}

// 接线：newTerminalHub 启动时必须先套用设置页里保存的开关、再 Prepare——否则「在设置页开启之后重启」不会准备密钥，
// 而「在设置页关闭之后重启」又会被环境变量重新打开。用「数据目录里有没有生成密钥文件」判断（Prepare 只在开关开着时才创建）。
func TestTerminalHubStartupAppliesTheSavedSwitchBeforePreparingTheKey(t *testing.T) {
	cases := []struct {
		name    string
		env     bool
		saved   *bool
		wantKey bool
	}{
		{"环境变量关、设置页保存了开启：创建密钥", false, store.BoolPtr(true), true},
		{"环境变量开、设置页保存了关闭：不创建密钥", true, store.BoolPtr(false), false},
		{"环境变量开、没保存过：创建密钥", true, nil, true},
		{"环境变量关、没保存过：不创建密钥", false, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			st := newMemStore(t)
			st.SetDataDir(dir)
			if c.saved != nil {
				savePrefEncrypt(t, st, c.saved)
			}
			cfg := &config.Config{
				ProjectID:     "wired-proj",
				WebUsername:   "admin",
				WebPassword:   wiredPassword,
				JWTSecret:     wiredJWTSecret,
				MCPToken:      wiredMCPToken,
				RecordEncrypt: c.env,
			}
			srv := NewServer(cfg, st, nil)
			srv.Start()
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				srv.Shutdown(ctx)
			})
			_, err := os.Stat(filepath.Join(dir, recordkey.FileRel))
			if got := err == nil; got != c.wantKey {
				t.Fatalf("密钥文件是否生成 = %v，期望 %v（err=%v）", got, c.wantKey, err)
			}
		})
	}
}
