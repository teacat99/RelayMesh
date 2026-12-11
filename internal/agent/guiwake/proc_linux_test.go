//go:build linux

package guiwake

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

func TestParseLinuxStat(t *testing.T) {
	// 进程名里带空格与括号：从最后一个右括号之后切字段
	line := "1234 (Cursor Helper (GPU)) S 1200 1234 1234 0 -1 4194560 12345 0 0 0 150 50 0 0 20 0 15 0 98765 123456789 4321 18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0"
	st, ok := parseLinuxStat(line)
	if !ok || st.ppid != 1200 || st.utime != 150 || st.stime != 50 || st.start != 98765 || st.rssPages != 4321 {
		t.Fatalf("parseLinuxStat = %+v, %v", st, ok)
	}
	for name, bad := range map[string]string{
		"没有右括号":  "1234 Cursor S 1200",
		"字段太少":   "1234 (x) S 1200 1234",
		"字段不是数字": "1234 (x) S abc 1234 1234 0 -1 4194560 12345 0 0 0 150 50 0 0 20 0 15 0 98765 123456789 4321",
		"空":      "",
	} {
		if _, ok := parseLinuxStat(bad); ok {
			t.Errorf("%s：不该解析成功：%q", name, bad)
		}
	}
}

func TestReadBootTime(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "stat")
	if err := os.WriteFile(good, []byte("cpu  1 2 3\nbtime 1793800000\nprocesses 5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readBootTime(good); err != nil || got.Unix() != 1793800000 {
		t.Errorf("readBootTime = %v, %v", got, err)
	}
	bad := filepath.Join(dir, "nobtime")
	if err := os.WriteFile(bad, []byte("cpu  1 2 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readBootTime(bad); err == nil {
		t.Error("没有 btime 行应当报错")
	}
	if _, err := readBootTime(filepath.Join(dir, "missing")); err == nil {
		t.Error("文件不存在应当报错")
	}
}

// writeProc 在假的 /proc 里放一个进程。
func writeProc(t *testing.T, root string, pid string, statLine, cmdline string) {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(statLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxProcsFromFixtureRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("btime 1793800000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeProc(t, root, "100", "100 (cursor) S 1 100 100 0 -1 0 0 0 0 0 150 50 0 0 20 0 9 0 98765 1000000 4321 0", "/opt/cursor/cursor\x00--remote-debugging-port=9222\x00--no-sandbox\x00")
	writeProc(t, root, "101", "101 (cursor (zygote)) S 100 100 100 0 -1 0 0 0 0 0 10 5 0 0 20 0 1 0 98800 1000 10 0", "/opt/cursor/cursor\x00--type=zygote\x00")
	writeProc(t, root, "102", "garbage", "x")                                                // 解析不了：跳过
	writeProc(t, root, "103", "103 (a) S 1 1 1 0 -1 0 0 0 0 0 1 1 0 0 20 0 1 0 5 1 1 0", "") // 命令行为空（内核线程）
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil {                  // 非数字目录：跳过
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "104"), 0o755); err != nil { // 没有 stat（进程刚退出）：跳过
		t.Fatal(err)
	}

	src := &linuxProcs{root: root, hz: 100, page: 4096}
	procs, err := src.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byPID := map[int]RawProc{}
	for _, p := range procs {
		byPID[p.PID] = p
	}
	if len(procs) != 3 {
		t.Fatalf("读到 %d 个进程，期望 3（100、101、103）：%+v", len(procs), procs)
	}
	cur := byPID[100]
	wantStart := time.Unix(1793800000, 0).Add(987*time.Second + 650*time.Millisecond)
	if cur.PPID != 1 || cur.DebugPort != 9222 || cur.CPU != 2*time.Second || cur.RSS != 4321*4096 || !cur.Start.Equal(wantStart) {
		t.Errorf("主进程 = %+v，期望启动 %v", cur, wantStart)
	}
	if z := byPID[101]; z.PPID != 100 || z.DebugPort != 0 || z.CPU != 150*time.Millisecond {
		t.Errorf("zygote = %+v", z)
	}
	if k := byPID[103]; k.DebugPort != 0 {
		t.Errorf("命令行为空的进程 = %+v", k)
	}

	// 接上采样器：主进程 100 带它的子进程 101
	s := newProcSampler(src, nil, time.Minute, time.Hour)
	if got := s.summary(context.Background(), 9222); got.Procs != 2 {
		t.Errorf("采样结果 = %+v，期望 2 个进程", got)
	}
}

// Chromium 系（Chrome、Electron）的进程会改写自己的 argv：整条命令行成了一个以空格连接的参数，只在末尾留一个 NUL；
// 渲染子进程也带着浏览器的开关，而它们的父进程 zygote 自己不带。这是真实的无头 Chrome 上量到的形状——
// #320 阶段 1 的 gui-wake e2e 第一次用真实 Chrome 跑时，读取器一个进程也没找到（夹具里 NUL 分隔的写法与现实不符）。
func TestLinuxProcsChromiumRewrittenArgv(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("btime 1793800000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stat := func(pid, ppid string, start int) string {
		return fmt.Sprintf("%s (chrome) S %s %s %s 0 -1 0 0 0 0 0 10 5 0 0 20 0 1 0 %d 1000 10 0", pid, ppid, pid, pid, start)
	}
	writeProc(t, root, "100", stat("100", "1", 98765), "/opt/google/chrome/chrome --headless=new --remote-debugging-port=9222 --user-data-dir=/tmp/x --no-sandbox about:blank\x00")
	writeProc(t, root, "101", stat("101", "100", 98800), "/opt/google/chrome/chrome --type=zygote --no-zygote-sandbox\x00")
	writeProc(t, root, "102", stat("102", "101", 98900), "/opt/google/chrome/chrome --type=renderer --headless=new --remote-debugging-port=9222 --lang=en-US\x00")
	writeProc(t, root, "103", stat("103", "1", 98000), "/usr/bin/other-browser --remote-debugging-port=9333\x00")           // 别的浏览器、别的端口
	writeProc(t, root, "104", stat("104", "1", 98001), "/usr/bin/app --foo--remote-debugging-port=9222\x00")                // 词中间不认
	writeProc(t, root, "105", stat("105", "1", 98002), "/usr/bin/app --user-data-dir=/tmp/a --remote-debugging-port=x\x00") // 值不合法

	src := &linuxProcs{root: root, hz: 100, page: 4096}
	procs, err := src.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ports := map[int]int{}
	for _, p := range procs {
		ports[p.PID] = p.DebugPort
	}
	want := map[int]int{100: 9222, 101: 0, 102: 9222, 103: 9333, 104: 0, 105: 0}
	for pid, w := range want {
		if ports[pid] != w {
			t.Errorf("进程 %d 的调试端口 = %d，期望 %d", pid, ports[pid], w)
		}
	}

	// 渲染进程 102 带着开关、父进程 zygote 101 不带：它是主进程 100 的后代，不是第二个主进程
	tree, st := pickTree(procs, 9222)
	if st != termproto.GuiProcRunning {
		t.Fatalf("状态 = %s，期望 running", st)
	}
	got := map[int]bool{}
	for _, p := range tree {
		got[p.PID] = true
	}
	if tree[0].PID != 100 || len(got) != 3 || !got[101] || !got[102] {
		t.Errorf("进程树 = %v，期望以 100 开头、含 zygote 101 与渲染进程 102", got)
	}
	s := newProcSampler(src, nil, time.Minute, time.Hour)
	if sum := s.summary(context.Background(), 9222); sum.Procs != 3 {
		t.Errorf("采样结果 = %+v，期望 3 个进程", sum)
	}
}

func TestLinuxProcsCmdlineIsCapped(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("btime 1793800000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 开关出现在读取上限之后：读不到（命令行上限 64 KiB 是有意的取舍，真正的 Cursor 启动命令行远短于此）
	long := "cursor\x00" + strings.Repeat("a", maxCmdlineBytes) + "\x00--remote-debugging-port=9222\x00"
	writeProc(t, root, "100", "100 (cursor) S 1 100 100 0 -1 0 0 0 0 0 1 1 0 0 20 0 1 0 5 1 1 0", long)
	procs, err := (&linuxProcs{root: root, hz: 100, page: 4096}).List(context.Background())
	if err != nil || len(procs) != 1 {
		t.Fatalf("%v %v", procs, err)
	}
	if procs[0].DebugPort != 0 {
		t.Errorf("上限之外的开关不该被读到：%+v", procs[0])
	}
}

func TestLinuxProcsMissingBootTime(t *testing.T) {
	_, err := (&linuxProcs{root: t.TempDir(), hz: 100, page: 4096}).List(context.Background())
	if err == nil {
		t.Error("没有 /proc/stat 时应当报错")
	}
}

func TestLinuxProcsHonorsCancel(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("btime 1793800000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeProc(t, root, "100", "100 (a) S 1 1 1 0 -1 0 0 0 0 0 1 1 0 0 20 0 1 0 5 1 1 0", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&linuxProcs{root: root, hz: 100, page: 4096}).List(ctx); err == nil {
		t.Error("已取消的 context 应当让读取中止")
	}
}

// 真实 /proc：能看到自己，数字合理。
func TestSystemProcSourceSeesSelf(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("没有 /proc")
	}
	procs, err := systemProcSource().List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var me *RawProc
	for i := range procs {
		if procs[i].PID == os.Getpid() {
			me = &procs[i]
		}
	}
	if me == nil {
		t.Fatalf("在 %d 个进程里没找到自己（pid %d）", len(procs), os.Getpid())
	}
	now := time.Now()
	if me.PPID != os.Getppid() || me.RSS == 0 || me.Start.IsZero() || me.Start.After(now.Add(3*time.Second)) || me.Start.Before(now.Add(-24*time.Hour)) {
		t.Errorf("自己 = %+v（现在 %v，父进程 %d）", *me, now, os.Getppid())
	}
}

// 起一个真的子进程（本测试二进制自己，带着调试端口开关），整条链路：真实 /proc → 选主进程 → 采样 → 摘要。
func TestSampleRealChildProcess(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("没有 /proc")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessHoldsOpen$", "--", "--remote-debugging-port=47123")
	cmd.Env = append(os.Environ(), "GUIWAKE_HELPER_PROCESS=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		_ = cmd.Wait()
	}()

	s := newProcSampler(systemProcSource(), nil, time.Minute, time.Hour)
	var got *termproto.GuiProc
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.reset()
		got = s.summary(context.Background(), 47123)
		if got.State == termproto.GuiProcWarming || got.State == termproto.GuiProcRunning {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got == nil || (got.State != termproto.GuiProcWarming && got.State != termproto.GuiProcRunning) {
		t.Fatalf("没有找到带着端口的子进程：%+v", got)
	}
	if got.Procs != 1 || got.RSSMB < 1 {
		t.Errorf("= %+v，期望 1 个进程、内存至少 1 MB", got)
	}
	// 主进程是那个子进程，而不是测试进程自己（测试进程的命令行没有这个开关）
	if got.UptimeSec < 0 || got.UptimeSec > 60 {
		t.Errorf("运行时长 = %d 秒，不合理", got.UptimeSec)
	}
}

// TestHelperProcessHoldsOpen 只在被上面的测试当作子进程拉起时才做事：读到标准输入关闭就退出。
func TestHelperProcessHoldsOpen(t *testing.T) {
	if os.Getenv("GUIWAKE_HELPER_PROCESS") != "1" {
		return
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}
