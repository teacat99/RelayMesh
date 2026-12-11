package supervise

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestLogWriterRotatesToOneGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "agent.log")
	w, err := openLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	first, second, third := strings.Repeat("a", 60), strings.Repeat("b", 60), strings.Repeat("c", 60)
	for _, s := range []string{first, second} {
		if _, err := w.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	// 第二次写入会让文件超过上限：先轮转，第一段进 .1，第二段在新文件里。
	if got, _ := os.ReadFile(path + ".1"); string(got) != first {
		t.Fatalf(".1 应是第一段，实际 %q", got)
	}
	if got, _ := os.ReadFile(path); string(got) != second {
		t.Fatalf("当前文件应是第二段，实际 %q", got)
	}
	// 再轮转一次：.1 被覆盖，只保留一代。
	if _, err := w.Write([]byte(third)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path + ".1"); string(got) != second {
		t.Fatalf("只应保留一代旧日志（第二段），实际 %q", got)
	}
	if got, _ := os.ReadFile(path); string(got) != third {
		t.Fatalf("当前文件应是第三段，实际 %q", got)
	}
	// Windows 没有 POSIX 权限位（统一报 0666），权限位只在其它系统上核对。
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Errorf("日志权限应为 0600，实际 %v", st.Mode().Perm())
	}
}

func TestLogWriterSingleOversizedWriteIsNotLost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	w, err := openLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	big := strings.Repeat("x", 300)
	if n, err := w.Write([]byte(big)); err != nil || n != 300 {
		t.Fatalf("一次写入超过上限也要完整写进去：n=%d err=%v", n, err)
	}
	if got, _ := os.ReadFile(path); string(got) != big {
		t.Fatalf("内容丢了：%d 字节", len(got))
	}
	if _, err := os.Stat(path + ".1"); err == nil {
		t.Error("空文件上的超大写入不该触发轮转")
	}
}

func TestLogWriterAppendsAfterReopenAndCountsExistingSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	w, err := openLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(strings.Repeat("a", 70)))
	_ = w.Close()
	w, err = openLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, _ = w.Write([]byte(strings.Repeat("b", 70))) // 已有 70 字节算进大小，所以这次要轮转
	if got, _ := os.ReadFile(path + ".1"); string(got) != strings.Repeat("a", 70) {
		t.Fatalf("重新打开后应接着已有的大小算并轮转，.1 = %q", got)
	}
	if got, _ := os.ReadFile(path); string(got) != strings.Repeat("b", 70) {
		t.Fatalf("当前文件 = %q", got)
	}
}

func TestLogWriterConcurrentWritesStayWholeLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	w, err := openLog(path, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	const workers, each = 8, 200
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				_, _ = fmt.Fprintf(w, "worker-%d line-%03d %s\n", g, i, strings.Repeat("z", 40))
			}
		}(g)
	}
	wg.Wait()
	_ = w.Close()
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != workers*each {
		t.Fatalf("应有 %d 行，实际 %d 行", workers*each, len(lines))
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "worker-") || !strings.HasSuffix(l, strings.Repeat("z", 40)) {
			t.Fatalf("有行被其它写入打断了：%q", l)
		}
	}
}

func TestOpenLogDefaultsAndErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	w, err := openLog(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if w.max != DefaultLogMaxBytes {
		t.Errorf("上限未指定应取默认值 %d，实际 %d", DefaultLogMaxBytes, w.max)
	}
	_ = w.Close()
	// 父路径是个文件：建不了目录，要返回错误而不是 panic。
	if _, err := openLog(filepath.Join(path, "x.log"), 0); err == nil {
		t.Error("父路径是文件时应报错")
	}
}

func TestTailLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	if got, err := TailLines(path, 5); err != nil || got != nil {
		t.Fatalf("文件不存在应返回空且无错误：%v %v", got, err)
	}
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := TailLines(path, 2); strings.Join(got, "|") != "two|three" {
		t.Fatalf("最后两行不对：%v", got)
	}
	if got, _ := TailLines(path, 50); strings.Join(got, "|") != "one|two|three" {
		t.Fatalf("行数不足时应全部返回：%v", got)
	}
	if got, _ := TailLines(path, 0); got != nil {
		t.Fatalf("n <= 0 应返回空：%v", got)
	}
	if got, _ := TailLines(path, -3); got != nil {
		t.Fatalf("n <= 0 应返回空：%v", got)
	}

	// 大文件：只读末尾一段，并且丢掉从中间切开的那半行。
	var b strings.Builder
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&b, "line-%05d %s\n", i, strings.Repeat("x", 40))
	}
	big := filepath.Join(dir, "big.log")
	if err := os.WriteFile(big, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := TailLines(big, 3)
	if err != nil || len(got) != 3 {
		t.Fatalf("大文件末尾 3 行：%v %v", got, err)
	}
	for i, l := range got {
		want := fmt.Sprintf("line-%05d ", 4997+i)
		if !strings.HasPrefix(l, want) || !strings.HasSuffix(l, strings.Repeat("x", 40)) {
			t.Fatalf("第 %d 行不对：%q（应以 %q 开头且完整）", i, l, want)
		}
	}
}
