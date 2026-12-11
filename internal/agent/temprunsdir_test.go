package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// deadProcessPID 拉起一个立刻结束的子进程（重新运行测试二进制、不跑任何用例），等它结束后返回它的 pid。
func deadProcessPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Skipf("无法拉起子进程: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatalf("子进程: %v", err)
	}
	if processAlive(pid) {
		t.Skipf("pid %d 已被复用，本次无法构造「属主已不在」的场景", pid)
	}
	return pid
}

// fakeTempRunsDir 在 base 下造一个遗留目录：name 是目录名，owner 非空时写入属主标记，再放一个文件。
func fakeTempRunsDir(t *testing.T, base, name, owner string) string {
	t.Helper()
	dir := filepath.Join(base, name)
	if err := os.MkdirAll(filepath.Join(dir, tempRunsSub), 0o700); err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		if err := os.WriteFile(filepath.Join(dir, tempRunsOwner), []byte(owner), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, tempRunsSub, "r1.log"), []byte("leftover"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestTempRunsDirLifecycle(t *testing.T) {
	base := t.TempDir()
	d, err := NewTempRunsDir(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(d.Path())
	if filepath.Dir(root) != base || !strings.HasPrefix(filepath.Base(root), tempRunsPrefix) {
		t.Fatalf("目录应直接建在 base 下并带前缀: %s", root)
	}
	if st, err := os.Stat(d.Path()); err != nil || !st.IsDir() {
		t.Fatalf("运行输出子目录应存在: %v", err)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{root, d.Path()} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s 权限过宽: %o", p, st.Mode().Perm())
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(root, tempRunsOwner))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(raw)); got != strconv.Itoa(os.Getpid()) {
		t.Fatalf("属主标记 = %q，想要本进程号 %d", got, os.Getpid())
	}
	if err := os.WriteFile(filepath.Join(d.Path(), "run.log"), []byte("output"), 0o600); err != nil {
		t.Fatal(err)
	}

	d.Remove()
	if exists(root) {
		t.Fatalf("Remove 之后目录应整个消失: %s", root)
	}
	d.Remove() // 可重复调用
	var nilDir *TempRunsDir
	nilDir.Remove() // nil 安全
	if ents, _ := os.ReadDir(base); len(ents) != 0 {
		t.Fatalf("base 里不应留下任何东西: %v", ents)
	}
}

func TestTempRunsDirTwoProcessesGetSeparateDirs(t *testing.T) {
	base := t.TempDir()
	a, err := NewTempRunsDir(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewTempRunsDir(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.Path() == b.Path() {
		t.Fatal("两次创建应得到不同目录")
	}
	// 第二次创建时的清理不能误删第一个（它的属主就是本进程，是活的）。
	if !exists(a.Path()) {
		t.Fatal("先创建的目录被清理误删")
	}
	a.Remove()
	if !exists(b.Path()) {
		t.Fatal("删除一个目录不应影响另一个")
	}
	b.Remove()
}

func TestTempRunsDirDefaultsToSystemTempDir(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Setenv("TMP", base)
	t.Setenv("TEMP", base)
	d, err := NewTempRunsDir("", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Remove()
	if want := filepath.Clean(os.TempDir()); filepath.Dir(filepath.Dir(d.Path())) != want {
		t.Fatalf("默认应建在系统临时目录 %s 下: %s", want, d.Path())
	}
}

func TestTempRunsDirSweepsOnlyWhatIsCertainlyOurs(t *testing.T) {
	base := t.TempDir()
	dead := deadProcessPID(t)

	staleDead := fakeTempRunsDir(t, base, tempRunsPrefix+"dead", strconv.Itoa(dead)+"\n")
	aliveOwner := fakeTempRunsDir(t, base, tempRunsPrefix+"alive", strconv.Itoa(os.Getpid())+"\n")
	// 另一个还活着的进程（测试进程的父进程）留下的目录：不是本进程的，但属主还在，不能清。
	aliveOther := fakeTempRunsDir(t, base, tempRunsPrefix+"alive-other", strconv.Itoa(os.Getppid())+"\n")
	otherPrefix := fakeTempRunsDir(t, base, "someone-elses-dir", strconv.Itoa(dead)+"\n")
	noMarkerBusy := fakeTempRunsDir(t, base, tempRunsPrefix+"nomarker-busy", "")
	garbageMarker := fakeTempRunsDir(t, base, tempRunsPrefix+"garbage", "not-a-pid")
	hugeMarker := fakeTempRunsDir(t, base, tempRunsPrefix+"huge", strings.Repeat("9", 4096))
	negativeMarker := fakeTempRunsDir(t, base, tempRunsPrefix+"negative", "-5")
	plainFile := filepath.Join(base, tempRunsPrefix+"plain-file")
	if err := os.WriteFile(plainFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 符号链接：指向一个带遗留内容的目录，清理既不能顺着链接删目标，也不该动链接本身。
	linkTarget := fakeTempRunsDir(t, t.TempDir(), "target", strconv.Itoa(dead)+"\n")
	link := filepath.Join(base, tempRunsPrefix+"link")
	linkOK := os.Symlink(linkTarget, link) == nil

	d, err := NewTempRunsDir(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Remove()

	if exists(staleDead) {
		t.Errorf("属主已不在的遗留目录应被清理: %s", staleDead)
	}
	for name, p := range map[string]string{
		"属主还活着的目录": aliveOwner, "另一个活着的进程留下的目录": aliveOther, "前缀不同的目录": otherPrefix, "没有标记但非空的目录": noMarkerBusy,
		"标记内容不是进程号的目录": garbageMarker, "标记过大的目录": hugeMarker, "标记是负数的目录": negativeMarker,
		"同前缀的普通文件": plainFile,
	} {
		if !exists(p) {
			t.Errorf("%s不应被清理: %s", name, p)
		}
	}
	if linkOK {
		if !exists(link) {
			t.Error("符号链接本身不应被清理")
		}
		if !exists(filepath.Join(linkTarget, tempRunsSub, "r1.log")) {
			t.Error("清理不能顺着符号链接删到目标")
		}
	}
}

func TestTempRunsDirSweepsEmptyOrphanOnlyWhenOld(t *testing.T) {
	base := t.TempDir()
	fresh := filepath.Join(base, tempRunsPrefix+"fresh")
	old := filepath.Join(base, tempRunsPrefix+"old")
	oldBusy := filepath.Join(base, tempRunsPrefix+"old-busy")
	for _, p := range []string{fresh, old, oldBusy} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(oldBusy, "keep.txt"), []byte("someone's data"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * tempRunsOrphanAge)
	for _, p := range []string{old, oldBusy} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Skipf("无法修改目录时间: %v", err)
		}
	}
	d, err := NewTempRunsDir(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Remove()
	if !exists(fresh) {
		t.Error("刚建好、还没写标记的空目录可能属于另一个正在启动的进程，不应清理")
	}
	if exists(old) {
		t.Error("放了很久、没有标记的空目录应被清理")
	}
	if !exists(oldBusy) {
		t.Error("没有标记、里面有东西的目录无法确认是我们的，放得再久也不应清理")
	}
}

func TestTempRunsDirReportsSweepInLog(t *testing.T) {
	base := t.TempDir()
	fakeTempRunsDir(t, base, tempRunsPrefix+"dead", strconv.Itoa(deadProcessPID(t))+"\n")
	var lines []string
	d, err := NewTempRunsDir(base, func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	if err != nil {
		t.Fatal(err)
	}
	defer d.Remove()
	if len(lines) != 1 || !strings.Contains(lines[0], "已清理 1 个") {
		t.Fatalf("清理了遗留目录应记一行日志: %q", lines)
	}
}

// 收紧权限失败（Windows 上设置 ACL 出错等）时不能用一个权限不明的目录：返回错误，并且不留下半成品。
func TestTempRunsDirRefusesToUseADirItCannotHarden(t *testing.T) {
	orig := hardenTempRunsDir
	t.Cleanup(func() { hardenTempRunsDir = orig })
	hardenTempRunsDir = func(string) error { return fmt.Errorf("simulated acl failure") }

	base := t.TempDir()
	d, err := NewTempRunsDir(base, nil)
	if err == nil {
		d.Remove()
		t.Fatal("收紧权限失败时应返回错误")
	}
	if !strings.Contains(err.Error(), "收紧") {
		t.Errorf("错误应说明是权限收紧失败: %v", err)
	}
	if ents, _ := os.ReadDir(base); len(ents) != 0 {
		t.Fatalf("失败时不应留下半成品目录: %v", ents)
	}
}

func TestTempRunsDirFailsCleanlyWhenBaseIsUnusable(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	if d, err := NewTempRunsDir(missing, nil); err == nil {
		d.Remove()
		t.Fatal("base 不存在时应返回错误")
	}
	if exists(missing) {
		t.Fatal("失败时不应顺手创建 base")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if d, err := NewTempRunsDir(file, nil); err == nil {
		d.Remove()
		t.Fatal("base 是文件时应返回错误")
	}
}
