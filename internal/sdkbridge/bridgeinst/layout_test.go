package bridgeinst

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// mkVersion 在布局里造一个版本目录：可执行文件 + manifest + 安装记录。
func mkVersion(t *testing.T, l Layout, version, exeContent string) {
	t.Helper()
	if err := l.ensureRoot(); err != nil {
		t.Fatal(err)
	}
	dir := l.VersionDir(version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ExeName), []byte(exeContent), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, manifestFileName), manifestJSON(HostPlatform(), version, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	err := writeRecord(dir, Record{Version: version, Platform: "linux-x64", ExeSHA256: sha256Hex([]byte(exeContent)), ExeSize: int64(len(exeContent)),
		Source: "github", HashSources: []string{"builtin"}, InstalledAt: "2026-12-08T00:00:00Z", ShimVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
}

func linkTarget(t *testing.T, l Layout, name string) string {
	t.Helper()
	target, err := os.Readlink(filepath.Join(l.Root, name))
	if err != nil {
		return ""
	}
	return target
}

func TestLayoutSwitchAndSwap(t *testing.T) {
	l := NewLayout(t.TempDir())
	mkVersion(t, l, "1.0.0", "old")
	mkVersion(t, l, "1.1.0", "new")

	prev, err := l.Switch("1.0.0")
	if err != nil || prev != "" {
		t.Fatalf("第一次切换：prev=%q err=%v", prev, err)
	}
	if linkTarget(t, l, linkCurrent) != "1.0.0" || linkTarget(t, l, linkPrevious) != "" {
		t.Fatalf("第一次切换后链接不对：current=%q previous=%q", linkTarget(t, l, linkCurrent), linkTarget(t, l, linkPrevious))
	}
	if prev, err = l.Switch("1.1.0"); err != nil || prev != "1.0.0" {
		t.Fatalf("第二次切换：prev=%q err=%v", prev, err)
	}
	if linkTarget(t, l, linkCurrent) != "1.1.0" || linkTarget(t, l, linkPrevious) != "1.0.0" {
		t.Fatalf("第二次切换后链接不对")
	}
	// 重装同一个版本：previous 不能被覆盖成自己。
	if prev, err = l.Switch("1.1.0"); err != nil || prev != "1.1.0" {
		t.Fatalf("同版本再切换：prev=%q err=%v", prev, err)
	}
	if linkTarget(t, l, linkPrevious) != "1.0.0" {
		t.Fatalf("同版本重装把 previous 弄丢了：%q", linkTarget(t, l, linkPrevious))
	}
	exe, v, ok := l.CurrentExe()
	if !ok || v != "1.1.0" || exe != l.ExePath("1.1.0") {
		t.Fatalf("CurrentExe = %q %q %v", exe, v, ok)
	}

	from, to, err := l.Swap()
	if err != nil || from != "1.1.0" || to != "1.0.0" {
		t.Fatalf("Swap = %q → %q, %v", from, to, err)
	}
	if linkTarget(t, l, linkCurrent) != "1.0.0" || linkTarget(t, l, linkPrevious) != "1.1.0" {
		t.Fatalf("Swap 后链接不对")
	}
	if from, to, err = l.Swap(); err != nil || from != "1.0.0" || to != "1.1.0" {
		t.Fatalf("再 Swap = %q → %q, %v", from, to, err)
	}
	// 链接是相对的（只写版本目录名）：状态目录整体搬家后仍然有效。
	if filepath.IsAbs(linkTarget(t, l, linkCurrent)) {
		t.Error("current 应当是相对符号链接")
	}
}

func TestLayoutSwapWithoutPrevious(t *testing.T) {
	l := NewLayout(t.TempDir())
	mkVersion(t, l, "1.0.0", "x")
	if _, err := l.Switch("1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Swap(); CodeOf(err) != CodeNoPrevious {
		t.Errorf("没有 previous 应当 no_previous，得到 %v", err)
	}
	// previous 指向的目录被人删了。
	mkVersion(t, l, "1.1.0", "y")
	if _, err := l.Switch("1.1.0"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(l.VersionDir("1.0.0")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Swap(); CodeOf(err) != CodeNoPrevious {
		t.Errorf("previous 的文件没了应当 no_previous，得到 %v", err)
	}
	if linkTarget(t, l, linkCurrent) != "1.1.0" {
		t.Error("失败的回退不该动 current")
	}
}

func TestLayoutRejectsTamperedLinks(t *testing.T) {
	l := NewLayout(t.TempDir())
	mkVersion(t, l, "1.0.0", "x")
	for _, target := range []string{"../../etc", "/usr/bin", "1.0.0/../1.0.0", "not-a-version", "1.0.0/", ""} {
		_ = os.Remove(filepath.Join(l.Root, linkCurrent))
		if target == "" {
			continue
		}
		if err := os.Symlink(target, filepath.Join(l.Root, linkCurrent)); err != nil {
			t.Fatal(err)
		}
		if v, ok := l.link(linkCurrent); ok {
			t.Errorf("链接目标 %q 不该被接受，得到 %q", target, v)
		}
		if _, _, ok := l.CurrentExe(); ok {
			t.Errorf("链接目标 %q 下 CurrentExe 不该可用", target)
		}
		if _, state := l.linkState(linkCurrent); state != "broken" {
			t.Errorf("链接目标 %q 的状态应当是 broken，得到 %q", target, state)
		}
	}
	if err := l.setLink(linkCurrent, "../evil"); err == nil {
		t.Error("setLink 不该接受带路径的版本名")
	}
}

func TestLayoutLinkStates(t *testing.T) {
	l := NewLayout(t.TempDir())
	mkVersion(t, l, "1.0.0", "x")
	if _, st := l.linkState(linkCurrent); st != "missing" {
		t.Errorf("没有链接应当 missing，得到 %q", st)
	}
	if _, err := l.Switch("1.0.0"); err != nil {
		t.Fatal(err)
	}
	if v, st := l.linkState(linkCurrent); st != "ok" || v != "1.0.0" {
		t.Errorf("正常链接应当 ok：%q %q", v, st)
	}
	_ = os.Remove(l.ExePath("1.0.0"))
	if _, st := l.linkState(linkCurrent); st != "broken" {
		t.Errorf("可执行文件没了应当 broken，得到 %q", st)
	}
}

func TestLayoutSetLinkLeavesNoTempFiles(t *testing.T) {
	l := NewLayout(t.TempDir())
	mkVersion(t, l, "1.0.0", "x")
	mkVersion(t, l, "1.1.0", "y")
	for i := 0; i < 5; i++ {
		v := []string{"1.0.0", "1.1.0"}[i%2]
		if err := l.setLink(linkCurrent, v); err != nil {
			t.Fatal(err)
		}
	}
	ents, _ := os.ReadDir(l.Root)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".link-") {
			t.Errorf("残留了临时链接 %s", e.Name())
		}
	}
}

func TestLayoutPruneOnlyTouchesVersionDirs(t *testing.T) {
	l := NewLayout(t.TempDir())
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0", "1.3.0"} {
		mkVersion(t, l, v, v)
	}
	for _, other := range []string{".dl", "notes", "1.2", "x1.2.3"} {
		if err := os.MkdirAll(filepath.Join(l.Root, other), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(l.Root, lastSourceName), []byte("github\n"), 0o644)
	gone := l.prune("1.3.0", "1.2.0")
	if !reflect.DeepEqual(gone, []string{"1.1.0", "1.0.0"}) {
		t.Errorf("该删的版本是 1.1.0 与 1.0.0（从新到旧），得到 %v", gone)
	}
	for _, keep := range []string{"1.3.0", "1.2.0", ".dl", "notes", "1.2", "x1.2.3", lastSourceName} {
		if _, err := os.Stat(filepath.Join(l.Root, keep)); err != nil {
			t.Errorf("%s 不该被清掉：%v", keep, err)
		}
	}
	if vs := l.versions(); !reflect.DeepEqual(vs, []string{"1.3.0", "1.2.0"}) {
		t.Errorf("versions = %v", vs)
	}
}

func TestLayoutCleanStale(t *testing.T) {
	l := NewLayout(t.TempDir())
	mkVersion(t, l, "1.0.0", "x")
	now := time.Now()
	oldTime := now.Add(-2 * time.Hour)
	mk := func(rel string, old bool) {
		p := filepath.Join(l.Root, rel)
		if strings.HasSuffix(rel, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if old {
			if err := os.Chtimes(p, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("1.2.3.tmp/", true)
	mk(".check-abc/", true)
	mk(".old-1.0.0-77/", true)
	mk(".link-current-5", true)
	mk(".dl/stale.part", true)
	mk("9.9.9.tmp/", false) // 新的：可能是另一个在跑的安装（虽然有锁，也别误删）
	mk(".dl/fresh.part", false)
	if err := os.Chtimes(l.VersionDir("1.0.0"), oldTime, oldTime); err != nil { // 老的正式版本目录不能被当成残留
		t.Fatal(err)
	}
	removed := l.cleanStale(now)
	if removed != 5 {
		t.Errorf("该清 5 项，实际 %d", removed)
	}
	for _, gone := range []string{"1.2.3.tmp", ".check-abc", ".old-1.0.0-77", ".link-current-5", ".dl/stale.part"} {
		if _, err := os.Lstat(filepath.Join(l.Root, gone)); err == nil {
			t.Errorf("%s 应当被清掉", gone)
		}
	}
	for _, keep := range []string{"9.9.9.tmp", ".dl/fresh.part", "1.0.0"} {
		if _, err := os.Lstat(filepath.Join(l.Root, keep)); err != nil {
			t.Errorf("%s 不该被清掉：%v", keep, err)
		}
	}
}

func TestLayoutReplaceDir(t *testing.T) {
	l := NewLayout(t.TempDir())
	if err := l.ensureRoot(); err != nil {
		t.Fatal(err)
	}
	mkdir := func(name, content string) string {
		p := filepath.Join(l.Root, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "f"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	read := func(dir string) string {
		b, err := os.ReadFile(filepath.Join(dir, "f"))
		if err != nil {
			return "ERR:" + err.Error()
		}
		return string(b)
	}
	src, dst := mkdir("1.1.0.tmp", "new"), filepath.Join(l.Root, "1.1.0")
	// 目标不存在：直接改名。
	if err := l.replaceDir(src, dst); err != nil || read(dst) != "new" {
		t.Fatalf("目标不存在：%v %q", err, read(dst))
	}
	// 目标已存在：换成新的，旧的不留残余。
	src2 := mkdir("1.1.0.tmp", "newer")
	if err := l.replaceDir(src2, dst); err != nil || read(dst) != "newer" {
		t.Fatalf("目标已存在：%v %q", err, read(dst))
	}
	ents, _ := os.ReadDir(l.Root)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".old-") {
			t.Errorf("残留了 %s", e.Name())
		}
	}
	// 源不存在：目标要原样放回去，不能丢。
	if err := l.replaceDir(filepath.Join(l.Root, "does-not-exist"), dst); err == nil {
		t.Fatal("源不存在应当失败")
	}
	if read(dst) != "newer" {
		t.Errorf("失败后旧目录应当放回去，实际内容 %q", read(dst))
	}
}

func TestLayoutLastSource(t *testing.T) {
	l := NewLayout(t.TempDir())
	if err := l.ensureRoot(); err != nil {
		t.Fatal(err)
	}
	if got := l.readLastSource(); got != "" {
		t.Errorf("没写过应当为空，得到 %q", got)
	}
	l.writeLastSource("fast-mirror")
	if got := l.readLastSource(); got != "fast-mirror" {
		t.Errorf("读回 %q", got)
	}
	for _, bad := range []string{"has space", "../x", strings.Repeat("a", 100), "a\x00b"} {
		_ = os.WriteFile(filepath.Join(l.Root, lastSourceName), []byte(bad), 0o644)
		if got := l.readLastSource(); got != "" {
			t.Errorf("坏内容 %q 不该被读成 %q", bad, got)
		}
	}
}

func TestRecordRoundTrip(t *testing.T) {
	l := NewLayout(t.TempDir())
	mkVersion(t, l, "1.0.0", "hello")
	r, err := l.readRecord("1.0.0")
	if err != nil || r.Version != "1.0.0" || r.ExeSHA256 != sha256Hex([]byte("hello")) || r.ExeSize != 5 || r.Source != "github" {
		t.Fatalf("记录读回不对：%+v %v", r, err)
	}
	if _, err := l.readRecord("9.9.9"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("没有的版本应当 not exist，得到 %v", err)
	}
}

func TestLayoutDiskSpaceProbe(t *testing.T) {
	free, err := freeBytes(t.TempDir())
	if err != nil || free == 0 {
		t.Skipf("取不到可用空间：%v %d", err, free)
	}
	if _, err := freeBytes(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("不存在的目录应当报错")
	}
}
