package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 原子改名的重试（#343 F2）。Windows 上杀毒 / 索引短暂占着刚写完的文件，改名会偶发失败；
// 这里用「会偶发失败的改名」把重试的次数、退避、放弃的方式，以及持久化原语在重试之后照常完成都钉住。
// 判断「哪些错误算暂时占用」的那张表是 Windows 专用的，但不分平台地测（isTransientWindowsErrno），所以在任何系统上都能跑。

var errBusy = &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EACCES} // 在这里只是个会被判为「暂时」的错误

// flaky 返回一个改名函数：前 n 次调用返回 err（并记下调用次数），之后真的改名。
func flaky(n int, err error, calls *int) func(oldpath, newpath string) error {
	return func(oldpath, newpath string) error {
		*calls++
		if *calls <= n {
			return err
		}
		return os.Rename(oldpath, newpath)
	}
}

// flakyTo 与 flaky 一样，但只让目标文件名是 base 的改名偶发失败（其它改名照常），calls 只数这些目标的调用。
func flakyTo(base string, n int, err error, calls *int) func(oldpath, newpath string) error {
	return func(oldpath, newpath string) error {
		if filepath.Base(newpath) == base {
			*calls++
			if *calls <= n {
				return err
			}
		}
		return os.Rename(oldpath, newpath)
	}
}

func TestRenameReplaceRetriesTransientFailuresWithBoundedBackoff(t *testing.T) {
	var calls int
	var sleeps []time.Duration
	rn := NewRenameReplace(flaky(3, errBusy, &calls), func(error) bool { return true }, func(d time.Duration) { sleeps = append(sleeps, d) })

	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("新内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("旧内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rn(src, dst); err != nil {
		t.Fatalf("前 3 次暂时占用、第 4 次放行，应成功: %v", err)
	}
	if calls != 4 {
		t.Fatalf("应共尝试 4 次，实际 %d", calls)
	}
	// 退避：50ms、100ms、200ms（每次翻倍，封顶 200ms）。
	want := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond}
	if len(sleeps) != len(want) {
		t.Fatalf("等待次数不对: %v", sleeps)
	}
	for i := range want {
		if sleeps[i] != want[i] {
			t.Fatalf("第 %d 次等待应是 %v，实际 %v（%v）", i+1, want[i], sleeps[i], sleeps)
		}
	}
	if got, _ := os.ReadFile(dst); string(got) != "新内容" {
		t.Fatalf("目标应已被替换: %q", got)
	}
	if _, err := os.Stat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("源文件应已被改走")
	}
}

func TestRenameReplaceDoesNotRetryOtherErrors(t *testing.T) {
	var calls int
	var sleeps []time.Duration
	perm := &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.ENOENT}
	rn := NewRenameReplace(flaky(100, perm, &calls), func(error) bool { return false }, func(d time.Duration) { sleeps = append(sleeps, d) })
	err := rn("a", "b")
	if !errors.Is(err, syscall.ENOENT) || err != error(perm) {
		t.Fatalf("不属于暂时占用的错误应原样、立即返回: %v", err)
	}
	if calls != 1 || len(sleeps) != 0 {
		t.Fatalf("不该重试也不该等待: calls=%d sleeps=%v", calls, sleeps)
	}
}

func TestRenameReplaceGivesUpAfterTenAttemptsAndSaysSo(t *testing.T) {
	var calls int
	var sleeps []time.Duration
	rn := NewRenameReplace(flaky(1000, errBusy, &calls), func(error) bool { return true }, func(d time.Duration) { sleeps = append(sleeps, d) })
	err := rn("a", "b")
	if err == nil {
		t.Fatal("一直被占用时应放弃")
	}
	if renameAttempts != 10 {
		t.Fatalf("约定的是最多尝试 10 次，常量被改成了 %d", renameAttempts)
	}
	if calls != 10 {
		t.Fatalf("应恰好尝试 10 次，实际 %d", calls)
	}
	if len(sleeps) != 9 {
		t.Fatalf("10 次尝试之间应等 9 次: %v", sleeps)
	}
	var total time.Duration
	for i, d := range sleeps {
		if d < 50*time.Millisecond || d > 200*time.Millisecond {
			t.Fatalf("第 %d 次等待 %v 超出 50～200 毫秒的范围", i+1, d)
		}
		total += d
	}
	if total >= 2*time.Second {
		t.Fatalf("总等待应在 2 秒以内，实际 %v", total)
	}
	if !strings.Contains(err.Error(), "已重试 10 次") || !errors.Is(err, syscall.EACCES) {
		t.Fatalf("错误里应注明已重试，并仍能认出原始错误: %v", err)
	}
	var le *os.LinkError
	if !errors.As(err, &le) {
		t.Fatalf("errors.As 应仍能取到 *os.LinkError: %v", err)
	}
}

func TestIsTransientWindowsErrnoTable(t *testing.T) {
	for code, want := range map[uintptr]bool{
		5:    true,  // ERROR_ACCESS_DENIED：被扫描 / 占用时常见的表现
		32:   true,  // ERROR_SHARING_VIOLATION
		33:   true,  // ERROR_LOCK_VIOLATION
		1224: true,  // ERROR_USER_MAPPED_FILE
		0:    false, // 成功
		2:    false, // ERROR_FILE_NOT_FOUND：源文件不在了，重试没有用
		3:    false, // ERROR_PATH_NOT_FOUND
		17:   false, // ERROR_NOT_SAME_DEVICE：跨盘改名，永远不会成功
		80:   false, // ERROR_FILE_EXISTS
		183:  false, // ERROR_ALREADY_EXISTS
		267:  false, // ERROR_DIRECTORY
		145:  false, // ERROR_DIR_NOT_EMPTY
		1314: false, // ERROR_PRIVILEGE_NOT_HELD
	} {
		if got := isTransientWindowsErrno(code); got != want {
			t.Errorf("isTransientWindowsErrno(%d) = %v，应是 %v", code, got, want)
		}
	}
}

// 生产里的判断只在 Windows 上起作用：POSIX 的 rename 失败就是真的失败（权限、路径、跨文件系统），重试不会改变结果。
// Errno(5) 在 Windows 上是 ERROR_ACCESS_DENIED（暂时占用），在 Linux 上是 EIO（不是）。
func TestProductionClassifierOnlyActsOnWindows(t *testing.T) {
	wrapped := &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.Errno(5)}
	if got, want := isTransientRenameError(wrapped), runtime.GOOS == "windows"; got != want {
		t.Fatalf("isTransientRenameError(Errno 5) = %v，在 %s 上应是 %v", got, runtime.GOOS, want)
	}
	if isTransientRenameError(&os.LinkError{Op: "rename", Err: syscall.Errno(2)}) {
		t.Fatal("文件不存在不是暂时占用")
	}
	if isTransientRenameError(errors.New("没有错误码的普通错误")) {
		t.Fatal("没有系统错误码的错误不是暂时占用")
	}
}

// setRename 把包内的改名换成带注入故障的版本，用例结束时恢复。
func setRename(t *testing.T, rn func(oldpath, newpath string) error) {
	t.Helper()
	restore := renameReplace
	t.Cleanup(func() { renameReplace = restore })
	renameReplace = rn
}

func noTmpLeft(t *testing.T, dir string) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(dir, ".tmp-*"))
	if len(left) != 0 {
		t.Fatalf("不应残留写到一半的临时文件: %v", left)
	}
}

// 持久化原语在偶发的暂时占用之后照常完成；失败（真正的失败）时不留临时文件。
func TestInstallBinaryAndWriteFileAtomicSurviveTransientRenameFailures(t *testing.T) {
	var calls int
	setRename(t, NewRenameReplace(flaky(2, errBusy, &calls), func(error) bool { return true }, func(time.Duration) {}))

	dir := t.TempDir()
	src := filepath.Join(dir, "new-agent")
	if err := os.WriteFile(src, []byte("NEW"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "bin", "agent")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallBinary(src, dst); err != nil {
		t.Fatalf("InstallBinary 在 2 次暂时占用之后应成功: %v", err)
	}
	if calls != 3 {
		t.Fatalf("应尝试 3 次: %d", calls)
	}
	if got, _ := os.ReadFile(dst); string(got) != "NEW" {
		t.Fatalf("应换成新内容: %q", got)
	}
	noTmpLeft(t, filepath.Dir(dst))

	calls = 0
	setRename(t, NewRenameReplace(flaky(2, errBusy, &calls), func(error) bool { return true }, func(time.Duration) {}))
	state := filepath.Join(dir, "state", "txn.json")
	if err := os.MkdirAll(filepath.Dir(state), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(state, []byte(`{"state":"backed_up"}`), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic 在 2 次暂时占用之后应成功: %v", err)
	}
	if got, _ := os.ReadFile(state); string(got) != `{"state":"backed_up"}` {
		t.Fatalf("内容不对: %q", got)
	}
	noTmpLeft(t, filepath.Dir(state))

	// 一直被占用：放弃，旧内容原封不动，不留临时文件。
	calls = 0
	setRename(t, NewRenameReplace(flaky(1000, errBusy, &calls), func(error) bool { return true }, func(time.Duration) {}))
	if err := InstallBinary(src, dst); err == nil || !strings.Contains(err.Error(), "已重试") {
		t.Fatalf("一直被占用时应放弃: %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "NEW" {
		t.Fatalf("放弃时目标应保持原样: %q", got)
	}
	noTmpLeft(t, filepath.Dir(dst))
	if err := WriteFileAtomic(state, []byte("别的"), 0o600); err == nil {
		t.Fatal("一直被占用时应放弃")
	}
	if got, _ := os.ReadFile(state); string(got) != `{"state":"backed_up"}` {
		t.Fatalf("放弃时目标应保持原样: %q", got)
	}
	noTmpLeft(t, filepath.Dir(state))
}

// 还原正在运行的程序：把它改名挪开、放进备份。两次改名都可能被暂时占用；放不进去时要把原来的换回去。
func TestRestoreRunningBinarySurvivesTransientRenameFailures(t *testing.T) {
	var calls int
	setRename(t, NewRenameReplace(flaky(2, errBusy, &calls), func(error) bool { return true }, func(time.Duration) {}))
	dir := t.TempDir()
	dst, src := filepath.Join(dir, "agent.exe"), filepath.Join(dir, "agent.exe.prev")
	if err := os.WriteFile(dst, []byte("BAD-NEW"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("GOOD-OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RestoreRunningBinary(src, dst); err != nil {
		t.Fatalf("应成功: %v", err)
	}
	// 第一次改名（挪开坏版本）失败两次后成功（共 3 次调用），装入备份的改名再来 1 次：两处都走了带重试的改名。
	if calls != 4 {
		t.Fatalf("还原路径上的两次改名都应经过带重试的改名函数，应共 4 次调用，实际 %d", calls)
	}
	if got, _ := os.ReadFile(dst); string(got) != "GOOD-OLD" {
		t.Fatalf("应还原成备份: %q", got)
	}
	if got, _ := os.ReadFile(dst + ".old"); string(got) != "BAD-NEW" {
		t.Fatalf("坏版本应被挪到 .old（等下一次清理）: %q", got)
	}
}
