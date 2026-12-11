package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallBinaryReplacesAtomicallyAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new")
	dst := filepath.Join(dir, "bin", "agent")
	if err := os.WriteFile(src, []byte("new-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old-content"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := InstallBinary(src, dst); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "new-content" {
		t.Fatalf("dst = %q, %v; 想要 new-content", got, err)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(dst); st.Mode().Perm() != 0o755 {
			t.Fatalf("权限 = %v，想要 0755", st.Mode().Perm())
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(dst))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("留下了临时文件 %s", e.Name())
		}
	}
}

func TestInstallBinaryCreatesMissingDirAndSameFileIsNoop(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.WriteFile(src, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "a", "b", "agent")
	if err := InstallBinary(src, dst); err != nil {
		t.Fatalf("目标目录不存在时应当创建: %v", err)
	}
	// 源与目标是同一个文件：什么都不做，内容不变。
	if err := InstallBinary(dst, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "x" {
		t.Fatalf("内容被改动: %q", got)
	}
}

func TestInstallBinaryFailureKeepsOldFileAndCleansTemp(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "agent")
	if err := os.WriteFile(dst, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 源文件不存在：必须在动目标之前失败。
	if err := InstallBinary(filepath.Join(dir, "missing"), dst); err == nil {
		t.Fatal("源文件不存在应当失败")
	}
	if got, _ := os.ReadFile(dst); string(got) != "old" {
		t.Fatalf("失败后旧文件被改动: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("失败后留下了临时文件 %s", e.Name())
		}
	}
}

func TestTempPrefixMatchesCreateTempPattern(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "relaymesh-agent")
	f, err := os.CreateTemp(dir, TempPrefix(dst)+"*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !strings.HasPrefix(filepath.Base(f.Name()), TempPrefix(dst)) {
		t.Fatalf("临时文件 %s 不以 %s 开头", f.Name(), TempPrefix(dst))
	}
}

func TestSyncDirMissingDirFailsAndExistingSucceeds(t *testing.T) {
	if err := SyncDir(t.TempDir()); err != nil {
		t.Fatalf("已存在的目录 fsync 应当成功: %v", err)
	}
	if runtime.GOOS == "windows" {
		return // Windows 上是空操作
	}
	if err := SyncDir(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("不存在的目录应当报错")
	}
}

func TestWriteFileAtomicDurableReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := WriteFileAtomic(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "two" {
		t.Fatalf("内容 = %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("目录里应当只有目标文件，实际 %d 项", len(entries))
	}
}
