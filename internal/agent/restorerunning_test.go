package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// RestoreRunningBinary：Windows 上运行中的 exe 只能改名不能覆盖，恢复靠「挪开 → 放入备份」。
// 这里的文件操作在任何平台上语义一致，所以能在 Linux 上验证顺序与失败时的回退。

func TestRestoreRunningBinaryMovesTheCurrentFileAsideAndInstallsTheBackup(t *testing.T) {
	dir := t.TempDir()
	dst, src := filepath.Join(dir, "agentw.exe"), filepath.Join(dir, "agentw.exe.prev")
	mustWrite(t, dst, "NEW")
	mustWrite(t, src, "OLD")
	mustWrite(t, dst+".old", "STALE") // 上一次遗留的

	if err := RestoreRunningBinary(src, dst); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, dst); got != "OLD" {
		t.Fatalf("目标应是备份的内容: %q", got)
	}
	if got := mustRead(t, dst+".old"); got != "NEW" {
		t.Fatalf("原来的文件应被挪到 .old（正在运行的映像在这里继续运行），且盖掉了过期的遗留: %q", got)
	}
	if got := mustRead(t, src); got != "OLD" {
		t.Fatalf("备份本身不该被动: %q", got)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(dst); err != nil || st.Mode().Perm() != 0o755 {
			t.Fatalf("放回去的程序应可执行: %v %v", st, err)
		}
	}
}

func TestRestoreRunningBinaryPutsTheOriginalBackWhenTheBackupCannotBeInstalled(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "agentw.exe")
	mustWrite(t, dst, "NEW")
	if err := RestoreRunningBinary(filepath.Join(dir, "no-such-backup"), dst); err == nil {
		t.Fatal("备份不存在应报错")
	}
	if got := mustRead(t, dst); got != "NEW" {
		t.Fatalf("放不进去时必须把原来的文件换回，dst 不能留空或半截: %q", got)
	}
	if _, err := os.Lstat(dst + ".old"); err == nil {
		t.Fatal("换回之后不该残留 .old")
	}
}

func TestRestoreRunningBinaryInstallsDirectlyWhenThereIsNothingToMoveAside(t *testing.T) {
	dir := t.TempDir()
	dst, src := filepath.Join(dir, "agentw.exe"), filepath.Join(dir, "prev")
	mustWrite(t, src, "OLD")
	if err := RestoreRunningBinary(src, dst); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, dst); got != "OLD" {
		t.Fatalf("目标不存在时直接放入备份: %q", got)
	}
	if _, err := os.Lstat(dst + ".old"); err == nil {
		t.Fatal("没有东西可挪时不该造出 .old")
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
