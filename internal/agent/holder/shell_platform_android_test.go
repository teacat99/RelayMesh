//go:build android

package holder

import (
	"strings"
	"testing"
)

// Android 上的 shell 解析（#355 S0：旧候选只靠 /bin → /system/bin 的链接侥幸可用）。
// 这些测试只在 GOOS=android 的二进制里编译，在设备 / 模拟器上跑（见 scripts/android/test-on-device.sh）。
func TestAndroidShellResolution(t *testing.T) {
	if got := platformShellFirst(); len(got) != 1 || got[0] != "/system/bin/sh" {
		t.Fatalf("Android 的首选 shell 应是 /system/bin/sh: %v", got)
	}
	if got := pickShell(); got == "" {
		t.Fatal("pickShell 在没有任何偏好时应找到系统 shell")
	}
	// 即使账户 shell 与 $SHELL 都不可用（真机上没有 /etc/passwd 与 /bin），也能选到系统 shell。
	if got := pickShell("", "/does/not/exist"); got != "/system/bin/sh" && !strings.HasSuffix(got, "/sh") {
		t.Fatalf("应回落到系统 shell，实际 %q", got)
	}
	if got := findShell("sh"); got == "" {
		t.Fatal("findShell(sh) 应在 /system/bin 找到 shell")
	}
	spec, err := DefaultShell(24, 80)
	if err != nil {
		t.Fatalf("DefaultShell: %v", err)
	}
	if !usableShell(spec.Path) {
		t.Fatalf("选出的 shell 不可执行: %q", spec.Path)
	}
	if !strings.Contains(strings.Join(spec.Env, "\n"), "PATH=") {
		t.Fatalf("会话环境没有 PATH: %v", spec.Env)
	}
	exec, err := resolveExecShell("")
	if err != nil {
		t.Fatalf("resolveExecShell: %v", err)
	}
	if !usableShell(exec.Path) {
		t.Fatalf("模型执行选出的 shell 不可执行: %q", exec.Path)
	}
}
