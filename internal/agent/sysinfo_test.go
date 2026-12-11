package agent

import (
	"runtime"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Agent 在握手里自报平台标识（GOOS-GOARCH）：服务端据此在分发目录里找对应的二进制并取它的校验值，
// 它必须与 Agent 自己推导下载文件名时用的是同一个值，并且能通过协议层的净化。
func TestHostMetaDeclaresItsPlatform(t *testing.T) {
	m := HostMeta("v1.2.3", termproto.KindPersistent)
	want := runtime.GOOS + "-" + runtime.GOARCH
	if m.Plat != want {
		t.Fatalf("Plat = %q，期望 %q", m.Plat, want)
	}
	if got := m.Sanitized().Plat; got != want {
		t.Fatalf("净化后的 Plat = %q，期望 %q（真实平台的写法必须被协议层接受）", got, want)
	}
}

// 普通主机（非 Android）的握手不带运行环境与提供者：旧 Hub 看到的帧与加这两项之前逐字相同。
func TestHostMetaOutsideAndroidDeclaresNoEnv(t *testing.T) {
	if runtime.GOOS == "android" {
		t.Skip("只在非 Android 平台上有意义")
	}
	t.Setenv(EnvProvider, termproto.ProvSU)
	t.Setenv(EnvAndroidName, "不应出现")
	m := HostMeta("v1", termproto.KindPersistent)
	if m.Env != "" || m.Prov != "" {
		t.Fatalf("非 Android 平台不应声明运行环境：env=%q prov=%q（环境变量只在 GOOS=android 时被读取）", m.Env, m.Prov)
	}
	if m.Host == "不应出现" {
		t.Fatalf("非 Android 平台的主机名不应被 %s 覆盖", EnvAndroidName)
	}
}

// Android App 里的 Agent：设备名、系统描述与提供者来自外壳传入的环境变量；缺哪项就回落，且净化后仍被协议层接受。
func TestAndroidMeta(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }

	e, p, name, desc := androidMeta(env(map[string]string{
		EnvAndroidName: "  Pixel 7 \n",
		EnvAndroidInfo: "Android 14 (API 34)",
		EnvProvider:    termproto.ProvShizuku,
	}), "localhost")
	if e != termproto.EnvAndroid || p != termproto.ProvShizuku || name != "Pixel 7" || desc != "Android 14 (API 34)" {
		t.Fatalf("外壳给了全部信息时应原样采用（空白去掉）: %q %q %q %q", e, p, name, desc)
	}

	e, p, name, desc = androidMeta(env(nil), "localhost")
	if e != termproto.EnvAndroid || p != termproto.ProvNative || name != "localhost" || desc != "Android" {
		t.Fatalf("外壳什么都没给时的回落不符（提供者缺省 native、主机名用内核主机名）: %q %q %q %q", e, p, name, desc)
	}

	// 外壳传了不认识的提供者：Agent 不替它改写，由协议层净化丢弃（界面不显示提供者，而不是显示一个假的）。
	_, p, _, _ = androidMeta(env(map[string]string{EnvProvider: "root-me"}), "h")
	m := termproto.Meta{Env: termproto.EnvAndroid, Prov: p}.Sanitized()
	if m.Env != termproto.EnvAndroid || m.Prov != "" {
		t.Fatalf("不认识的提供者应在净化时被丢弃、环境保留: %+v", m)
	}
}
