package bridgeinst

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func lookNone(string) (string, error) { return "", exec.ErrNotFound }

func lookAt(p string) func(string) (string, error) {
	return func(name string) (string, error) {
		if name != ExeName {
			return "", exec.ErrNotFound
		}
		return p, nil
	}
}

func TestResolveBridgeOrder(t *testing.T) {
	l := NewLayout(t.TempDir())
	// 什么都没有。
	if p, src := ResolveBridge("", "", l, lookNone); p != "" || src != SourceNone {
		t.Errorf("什么都没有：%q %q", p, src)
	}
	// PATH。
	if p, src := ResolveBridge("", "", l, lookAt("/usr/bin/cursor-sdk-bridge")); p != "/usr/bin/cursor-sdk-bridge" || src != SourcePath {
		t.Errorf("PATH：%q %q", p, src)
	}
	// 垫片装的 current 排在 PATH 前面。
	mkVersion(t, l, "1.5.5", "x")
	if _, err := l.Switch("1.5.5"); err != nil {
		t.Fatal(err)
	}
	if p, src := ResolveBridge("", "", l, lookAt("/usr/bin/cursor-sdk-bridge")); p != l.ExePath("1.5.5") || src != SourceInstalled {
		t.Errorf("installed：%q %q", p, src)
	}
	// 环境变量排在 installed 前面，命令行排在环境变量前面。
	if p, src := ResolveBridge("", "/opt/env-bridge", l, lookNone); p != "/opt/env-bridge" || src != SourceEnv {
		t.Errorf("env：%q %q", p, src)
	}
	if p, src := ResolveBridge(" /opt/flag-bridge ", "/opt/env-bridge", l, lookNone); p != "/opt/flag-bridge" || src != SourceFlag {
		t.Errorf("flag：%q %q", p, src)
	}
	// current 链接坏了（可执行文件没了）：退回 PATH，而不是指向一个不存在的文件。
	_ = os.Remove(l.ExePath("1.5.5"))
	if p, src := ResolveBridge("", "", l, lookAt("/usr/bin/cursor-sdk-bridge")); src != SourcePath || p != "/usr/bin/cursor-sdk-bridge" {
		t.Errorf("坏链接应当退回 PATH：%q %q", p, src)
	}
	// lookPath 为 nil 也不崩。
	if _, src := ResolveBridge("", "", NewLayout(t.TempDir()), nil); src != SourceNone {
		t.Errorf("nil lookPath：%q", src)
	}
}

func installedFixture(t *testing.T) (Layout, string) {
	t.Helper()
	l := NewLayout(t.TempDir())
	mkVersion(t, l, "1.5.5", "genuine-bridge-bytes")
	if _, err := l.Switch("1.5.5"); err != nil {
		t.Fatal(err)
	}
	return l, l.ExePath("1.5.5")
}

func TestInspectInstalledOK(t *testing.T) {
	l, exe := installedFixture(t)
	st := Inspect(l, HostPlatform(), "", "", lookNone, true)
	if !st.Found || st.Source != SourceInstalled || st.Path != exe || st.Version != "1.5.5" || !st.Executable {
		t.Fatalf("基本信息不对：%+v", st)
	}
	if st.Integrity != "ok" || st.ExeSHA256 != sha256Hex([]byte("genuine-bridge-bytes")) || !st.ManifestOK {
		t.Errorf("完整性应当 ok：%+v", st)
	}
	if st.CurrentState != "ok" || st.Current != "1.5.5" || st.PreviousState != "missing" {
		t.Errorf("链接状态不对：%+v", st)
	}
	if len(st.Installed) != 1 || !st.Installed[0].Current || st.Installed[0].Source != "github" || st.Record == nil {
		t.Errorf("已装列表不对：%+v", st.Installed)
	}
}

func TestInspectDetectsTamper(t *testing.T) {
	l, exe := installedFixture(t)
	// 同样大小（20 字节）、内容被改：--quick（只比大小）发现不了，完整核对能发现。
	if err := os.WriteFile(exe, []byte("tampered-bridge-byte"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Inspect(l, HostPlatform(), "", "", lookNone, false).Integrity; got != "not_checked" {
		t.Errorf("--quick 且大小一致应当 not_checked，得到 %q", got)
	}
	if got := Inspect(l, HostPlatform(), "", "", lookNone, true).Integrity; got != "mismatch" {
		t.Errorf("内容被改应当 mismatch，得到 %q", got)
	}
	// 大小变了：连 --quick 都能发现。
	if err := os.WriteFile(exe, []byte("short"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Inspect(l, HostPlatform(), "", "", lookNone, false).Integrity; got != "mismatch" {
		t.Errorf("大小变了应当 mismatch，得到 %q", got)
	}
	// 没有安装记录。
	_ = os.Remove(filepath.Join(l.VersionDir("1.5.5"), recordName))
	if got := Inspect(l, HostPlatform(), "", "", lookNone, true).Integrity; got != "no_record" {
		t.Errorf("没有记录应当 no_record，得到 %q", got)
	}
}

func TestInspectNonInstalledSources(t *testing.T) {
	l := NewLayout(t.TempDir())
	manual := filepath.Join(t.TempDir(), "my-bridge")
	if err := os.WriteFile(manual, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := Inspect(l, HostPlatform(), manual, "", lookNone, true)
	if !st.Found || st.Source != SourceFlag || st.Integrity != "not_installed" || st.Version != "" || st.Executable != true {
		t.Errorf("手工指定的桥：%+v", st)
	}
	// 没有执行权限要看得出来。
	if err := os.Chmod(manual, 0o644); err != nil {
		t.Fatal(err)
	}
	if st := Inspect(l, HostPlatform(), manual, "", lookNone, true); !st.Found || st.Executable {
		t.Errorf("没有执行权限应当标出来：%+v", st)
	}
	// 指向不存在的文件：found=false，但来源仍然是它（不悄悄换别的）。
	if st := Inspect(l, HostPlatform(), filepath.Join(t.TempDir(), "gone"), "", lookNone, true); st.Found || st.Source != SourceFlag {
		t.Errorf("不存在的文件：%+v", st)
	}
	// 目录不算桥。
	if st := Inspect(l, HostPlatform(), t.TempDir(), "", lookNone, true); st.Found {
		t.Errorf("目录不该算桥：%+v", st)
	}
	if st := Inspect(l, HostPlatform(), "", "", lookNone, true); st.Found || st.Source != SourceNone || st.Installed == nil {
		t.Errorf("什么都没有：%+v", st)
	}
}

func TestInspectListsPreviousAndBrokenLinks(t *testing.T) {
	l, _ := installedFixture(t)
	mkVersion(t, l, "1.6.0", "newer")
	if _, err := l.Switch("1.6.0"); err != nil {
		t.Fatal(err)
	}
	st := Inspect(l, HostPlatform(), "", "", lookNone, true)
	if st.Current != "1.6.0" || st.Previous != "1.5.5" || st.PreviousState != "ok" || len(st.Installed) != 2 {
		t.Fatalf("两个版本的状态不对：%+v", st)
	}
	if !st.Installed[0].Current || !st.Installed[1].Previous {
		t.Errorf("列表应当从新到旧并标出 current / previous：%+v", st.Installed)
	}
	_ = os.RemoveAll(l.VersionDir("1.5.5"))
	if got := Inspect(l, HostPlatform(), "", "", lookNone, true); got.PreviousState != "broken" {
		t.Errorf("previous 的文件没了应当 broken：%+v", got)
	}
}

func TestHazards(t *testing.T) {
	denied := func(string) (os.FileInfo, error) {
		return nil, &os.PathError{Op: "stat", Path: guardProbePath, Err: os.ErrPermission}
	}
	missing := func(string) (os.FileInfo, error) {
		return nil, &os.PathError{Op: "stat", Path: guardProbePath, Err: os.ErrNotExist}
	}
	fine := func(p string) (os.FileInfo, error) { return os.Stat(os.TempDir()) }
	other := func(string) (os.FileInfo, error) { return nil, errors.New("io error") }
	if hs := Hazards(denied); len(hs) != 1 || hs[0].Code != "write_guard_unresolved_parent" {
		t.Errorf("EACCES 应当报写保护陷阱：%+v", hs)
	}
	for name, f := range map[string]func(string) (os.FileInfo, error){"不存在": missing, "正常": fine, "别的错误": other} {
		if hs := Hazards(f); len(hs) != 0 {
			t.Errorf("%s 不该报隐患：%+v", name, hs)
		}
	}
	_ = Hazards(nil) // 默认走 os.Stat，不崩
}
