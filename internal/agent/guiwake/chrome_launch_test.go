//go:build linux

package guiwake

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 测试台自己的测试：用假的「Chrome」脚本验证启动失败时的行为——提前退出要快速失败、超时要把日志末尾与版本带进错误、
// 失败后进程组被清掉、第一次失败第二次成功会重试。这些路径在真 Chrome 上很难稳定制造，
// 而它们恰恰是 CI 上出问题时唯一的线索（2.2.0 发布后公开库的 CI 在 Ubuntu 26.04 runner 上就因此什么都没留下）。

// writeFakeChrome 写一个 /bin/sh 脚本当 Chrome。脚本先处理 --version，其余部分由 body 决定；
// 环境变量 FAKE_CHROME_PID_FILE 指向的文件会收到脚本自己的 pid（用于核对进程被清掉）。
func writeFakeChrome(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-chrome")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then echo \"Fake Chrome 9.9.9\"; exit 0; fi\n" +
		"[ -n \"$FAKE_CHROME_PID_FILE\" ] && echo $$ > \"$FAKE_CHROME_PID_FILE\"\n" +
		"for a in \"$@\"; do case \"$a\" in --user-data-dir=*) dir=\"${a#--user-data-dir=}\";; esac; done\n" +
		body
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// portScript 是「立刻写出调试端口然后一直活着」的脚本主体。
const portScript = `mkdir -p "$dir"
printf '12345\n/devtools/browser/fake\n' > "$dir/DevToolsActivePort"
exec sleep 60
`

func readPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if b, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("脚本没有写出它的 pid：%s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitGone 等进程消失（只看这个 pid，不按名字找任何进程）。
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(-pid, syscall.SIGKILL) // 兜底：只杀这个测试自己启动的进程组
			t.Fatalf("进程 %d 在失败 / 停止之后还活着", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLaunchChrome_ExitingEarlyFailsFastAndKeepsTheLog(t *testing.T) {
	bin := writeFakeChrome(t, "echo 'fatal: cannot open display :99' >&2\nexit 3\n")
	start := time.Now()
	env, err := launchChrome(bin, 30*time.Second)
	if err == nil {
		env.stop()
		t.Fatal("Chrome 提前退出，却没有报错")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("提前退出应当快速失败，却用了 %v", d)
	}
	for _, want := range []string{"退出了", "exit status 3", "cannot open display :99", "Fake Chrome 9.9.9", bin} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误里缺少 %q：\n%v", want, err)
		}
	}
}

func TestLaunchChrome_TimeoutKeepsTheLogTailVersionAndKillsTheGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("FAKE_CHROME_PID_FILE", pidFile)
	bin := writeFakeChrome(t, "echo 'starting slowly' >&2\nexec sleep 60\n")
	env, err := launchChrome(bin, 400*time.Millisecond)
	if err == nil {
		env.stop()
		t.Fatal("Chrome 一直没给端口，却没有报错")
	}
	for _, want := range []string{"没有在 400ms 内给出调试端口", "进程还在运行", "starting slowly", "Fake Chrome 9.9.9"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误里缺少 %q：\n%v", want, err)
		}
	}
	waitGone(t, readPID(t, pidFile))
}

func TestLaunchChrome_EmptyLogIsSaidSoInsteadOfLeavingABlank(t *testing.T) {
	bin := writeFakeChrome(t, "exit 4\n")
	_, err := launchChrome(bin, 30*time.Second)
	if err == nil || !strings.Contains(err.Error(), "日志是空的") {
		t.Fatalf("日志为空时应当明说：%v", err)
	}
}

func TestLaunchChrome_PortFileMeansReadyAndStopCleansUp(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("FAKE_CHROME_PID_FILE", pidFile)
	bin := writeFakeChrome(t, portScript)
	env, err := launchChrome(bin, 10*time.Second)
	if err != nil {
		t.Fatalf("端口文件已经写出，应当启动成功：%v", err)
	}
	if env.port != 12345 {
		t.Errorf("端口 = %d，期望 12345", env.port)
	}
	if env.srv == nil || env.srvU == nil {
		t.Error("成功路径应当同时起好测试页服务")
	}
	pid := readPID(t, pidFile)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("成功之后 Chrome 应当还活着：%v", err)
	}
	env.stop()
	waitGone(t, pid)
	if _, err := os.Stat(env.dir); !os.IsNotExist(err) {
		t.Errorf("stop 之后临时目录应当被删掉：%v", err)
	}
}

func TestReadDevToolsPort_OnlyAcceptsAPositiveFirstLine(t *testing.T) {
	dir := t.TempDir()
	for i, c := range []struct {
		name, content string
		want          int
	}{
		{"正常", "9222\n/devtools/browser/x\n", 9222},
		{"只有端口没有换行", "9222", 9222},
		{"空文件（刚创建还没写）", "", 0},
		{"不是数字", "abc\n", 0},
		{"零", "0\n/x\n", 0},
		{"负数", "-5\n", 0},
	} {
		p := filepath.Join(dir, "p-"+strconv.Itoa(i))
		if err := os.WriteFile(p, []byte(c.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := readDevToolsPort(p); got != c.want {
			t.Errorf("%s：%q → %d，期望 %d", c.name, c.content, got, c.want)
		}
	}
	if got := readDevToolsPort(filepath.Join(dir, "不存在")); got != 0 {
		t.Errorf("文件不存在应当是 0，得到 %d", got)
	}
}

func TestStartChromeWithRetry_SecondAttemptCanSucceed(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "count")
	t.Setenv("FAKE_CHROME_COUNT_FILE", counter)
	// 第一次：写一行日志后退出；第二次起：正常。计数文件记录被真正启动了几次。
	bin := writeFakeChrome(t, `n=0; [ -f "$FAKE_CHROME_COUNT_FILE" ] && n=$(cat "$FAKE_CHROME_COUNT_FILE")
n=$((n+1)); echo $n > "$FAKE_CHROME_COUNT_FILE"
if [ "$n" -lt 2 ]; then echo "first start is bad" >&2; exit 1; fi
`+portScript)
	env, err := startChromeWithRetry(bin, 10*time.Second, 2)
	if err != nil {
		t.Fatalf("第二次应当成功：%v", err)
	}
	defer env.stop()
	b, _ := os.ReadFile(counter)
	if got := strings.TrimSpace(string(b)); got != "2" {
		t.Errorf("应当启动 2 次，实际 %s 次", got)
	}
}

func TestStartChromeWithRetry_EveryAttemptsReasonIsReported(t *testing.T) {
	bin := writeFakeChrome(t, "echo \"attempt failed\" >&2\nexit 5\n")
	_, err := startChromeWithRetry(bin, 10*time.Second, 2)
	if err == nil {
		t.Fatal("两次都失败，应当报错")
	}
	for _, want := range []string{"[第 1/2 次]", "[第 2/2 次]", "exit status 5", "attempt failed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误里缺少 %q：\n%v", want, err)
		}
	}
	if n := strings.Count(err.Error(), "attempt failed"); n != 2 {
		t.Errorf("每次尝试的日志都应带上，期望出现 2 次，实际 %d 次", n)
	}
}

func TestLogTail_KeepsTheLastLinesAndTheLastBytes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	var b strings.Builder
	for i := 1; i <= 100; i++ {
		b.WriteString("line-" + strconv.Itoa(i) + "\n")
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got := logTail(p, 3, 1<<20)
	if got != "line-98\nline-99\nline-100" {
		t.Errorf("按行截取不对：%q", got)
	}
	got = logTail(p, 1000, 20)
	if !strings.HasSuffix(got, "line-100") || len(got) > 20 {
		t.Errorf("按字节截取不对：%q", got)
	}
	if got := logTail(filepath.Join(t.TempDir(), "没有"), 5, 100); !strings.Contains(got, "读不到日志") {
		t.Errorf("读不到日志时应当明说：%q", got)
	}
}
