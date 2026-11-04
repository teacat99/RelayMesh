package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// OpenWrt 的 /var 是指向 /tmp 的符号链接（内存盘）：root 的默认数据目录若还放在 /var/lib 下，身份文件重启就没了，
// 每次开机都会变成一台新主机。所以 OpenWrt 上改用 overlay（闪存）里的 /etc/relaymesh-agent；其他系统与普通用户一律不变。
func TestDefaultDataDirOnOpenWrt(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)

	cases := []struct {
		name     string
		goos     string
		elevated bool
		openWrt  bool
		want     string
	}{
		{"OpenWrt 的 root", "linux", true, true, "/etc/relaymesh-agent"},
		{"别的 Linux 的 root", "linux", true, false, "/var/lib/relaymesh-agent"},
		{"OpenWrt 的普通用户沿用用户目录", "linux", false, true, filepath.Join(state, "relaymesh-agent")},
		{"别的 Linux 的普通用户", "linux", false, false, filepath.Join(state, "relaymesh-agent")},
		{"macOS 的 root 不受影响", "darwin", true, true, "/Library/Application Support/RelayMesh Agent"},
	}
	for _, c := range cases {
		if got := defaultDataDir(c.goos, c.elevated, c.openWrt); got != c.want {
			t.Errorf("%s: defaultDataDir(%q, %v, %v) = %q，期望 %q", c.name, c.goos, c.elevated, c.openWrt, got, c.want)
		}
	}
	if OpenWrtDataDir != "/etc/relaymesh-agent" {
		t.Errorf("OpenWrtDataDir = %q", OpenWrtDataDir)
	}
}

func TestOnOpenWrtFollowsTheReleaseFile(t *testing.T) {
	old := openWrtRelease
	t.Cleanup(func() { openWrtRelease = old })

	openWrtRelease = filepath.Join(t.TempDir(), "openwrt_release")
	if onOpenWrt() {
		t.Fatal("没有版本文件就不是 OpenWrt")
	}
	if err := os.WriteFile(openWrtRelease, []byte("DISTRIB_ID='OpenWrt'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !onOpenWrt() {
		t.Fatal("有版本文件就是 OpenWrt 系固件")
	}
	if OpenWrtReleaseFile != "/etc/openwrt_release" {
		t.Errorf("OpenWrtReleaseFile = %q", OpenWrtReleaseFile)
	}
}
