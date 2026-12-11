//go:build linux

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/mobile"
)

// 测试二进制自己兼任被测进程：环境变量 RM_EXEC_TEST_MODE 决定它是跑真正的 realMain（main），
// 还是只演示 protectStdout（stray）。其余情况是普通的 go test。
func TestMain(m *testing.M) {
	switch os.Getenv("RM_EXEC_TEST_MODE") {
	case "main":
		os.Exit(realMain(os.Args[1:]))
	case "stray":
		out, err := protectStdout()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(3)
		}
		fmt.Println("stray stdout line") // 模拟某处误写 os.Stdout：应落到 stderr
		fmt.Fprintln(out, `{"ev":"pong"}`)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestParseArgs(t *testing.T) {
	var out, errb bytes.Buffer
	if _, code, done := parseArgs([]string{"--version"}, &out, &errb); !done || code != 0 ||
		!strings.Contains(out.String(), "version=") || !strings.Contains(out.String(), fmt.Sprintf("proto=%d", mobile.ExecProto)) {
		t.Fatalf("--version: done=%v code=%d out=%q", done, code, out.String())
	}
	for _, args := range [][]string{{"--bogus"}, {"extra"}, {"--provider", "native"}, {"--provider"}} {
		errb.Reset()
		if _, code, done := parseArgs(args, io.Discard, &errb); !done || code != 2 || errb.Len() == 0 {
			t.Fatalf("%v 应以 2 退出并说明原因: done=%v code=%d stderr=%q", args, done, code, errb.String())
		}
	}
	if o, code, done := parseArgs(nil, io.Discard, io.Discard); done || code != 0 || o.provider != "su" {
		t.Fatalf("默认参数: %+v code=%d done=%v", o, code, done)
	}
	if o, _, done := parseArgs([]string{"--provider", "shizuku"}, io.Discard, io.Discard); done || o.provider != "shizuku" {
		t.Fatalf("--provider shizuku: %+v done=%v", o, done)
	}
}

// ---------- 起真实子进程，用真实管道说协议 ----------

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type child struct {
	t       *testing.T
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	stderr  *syncBuf
	events  chan mobile.ExecEvent
	exit    chan int // Wait 返回之后：退出码；被信号杀死是 -1
	exitSig chan syscall.Signal
}

func startChild(t *testing.T, args ...string) *child {
	t.Helper()
	c := &child{t: t, stderr: &syncBuf{}, events: make(chan mobile.ExecEvent, 256), exit: make(chan int, 1), exitSig: make(chan syscall.Signal, 1)}
	c.cmd = exec.Command(os.Args[0], args...)
	c.cmd.Env = append(os.Environ(), "RM_EXEC_TEST_MODE=main")
	c.cmd.Stderr = c.stderr
	var err error
	if c.stdin, err = c.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if c.stdout, err = c.cmd.StdoutPipe(); err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.cmd.Process.Kill() }) // 只杀自己起的这个子进程（按句柄）
	go func() {
		sc := bufio.NewScanner(c.stdout)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			var ev mobile.ExecEvent
			dec := json.NewDecoder(strings.NewReader(sc.Text()))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&ev); err != nil {
				t.Errorf("标准输出里出现了不是协议行的内容 %q: %v", sc.Text(), err)
				continue
			}
			c.events <- ev
		}
		close(c.events)
		err := c.cmd.Wait()
		sig := syscall.Signal(0)
		if ws, ok := c.cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			sig = ws.Signal()
		}
		code := c.cmd.ProcessState.ExitCode()
		_ = err
		c.exitSig <- sig
		c.exit <- code
	}()
	return c
}

func (c *child) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.stdin, line+"\n"); err != nil {
		c.t.Fatalf("写子进程标准输入失败: %v", err)
	}
}

func (c *child) next(within time.Duration) mobile.ExecEvent {
	c.t.Helper()
	select {
	case ev, ok := <-c.events:
		if !ok {
			c.t.Fatalf("子进程的标准输出已关闭，stderr: %s", c.stderr.String())
		}
		return ev
	case <-time.After(within):
		c.t.Fatalf("等事件超时（%v），stderr: %s", within, c.stderr.String())
		return mobile.ExecEvent{}
	}
}

func (c *child) expect(kind string) mobile.ExecEvent {
	c.t.Helper()
	ev := c.next(10 * time.Second)
	if ev.Ev != kind {
		c.t.Fatalf("期望事件 %q，实际 %+v（stderr: %s）", kind, ev, c.stderr.String())
	}
	return ev
}

// untilBye 取事件直到 bye，返回此前的全部事件与 bye。
func (c *child) untilBye(within time.Duration) (before []mobile.ExecEvent, bye mobile.ExecEvent) {
	c.t.Helper()
	deadline := time.Now().Add(within)
	for {
		ev := c.next(time.Until(deadline))
		if ev.Ev == "bye" {
			return before, ev
		}
		before = append(before, ev)
	}
}

// waitExit 等进程退出，返回退出码与（若被信号杀死的）信号。
func (c *child) waitExit(within time.Duration) (int, syscall.Signal) {
	c.t.Helper()
	select {
	case sig := <-c.exitSig:
		return <-c.exit, sig
	case <-time.After(within):
		c.t.Fatalf("等子进程退出超时（%v），stderr: %s", within, c.stderr.String())
		return -1, 0
	}
}

func startLine(t *testing.T) string {
	t.Helper()
	// 连一个不会有人监听的端口：Agent 很快失败并进入重试，足以产生日志与状态变化，又不需要真 Hub
	b, err := json.Marshal(mobile.Config{Server: "http://127.0.0.1:1", Insecure: true, DataDir: filepath.Join(t.TempDir(), "agent"), DenyModelExec: true})
	if err != nil {
		t.Fatal(err)
	}
	return `{"cmd":"start","config":` + string(b) + `}`
}

func TestProtocolOverRealPipesWithRealAgent(t *testing.T) {
	c := startChild(t)
	hello := c.expect("hello")
	if hello.Proto != mobile.ExecProto || hello.Provider != "su" || hello.Uid == nil || *hello.Uid != os.Geteuid() || hello.Pid != c.cmd.Process.Pid {
		t.Fatalf("hello 不符: %+v（子进程 pid %d）", hello, c.cmd.Process.Pid)
	}
	// 标准输出已被保护：fd 1 与 fd 2 指向同一处（标准错误），协议只走另一个私有描述符
	fd1, err1 := os.Readlink(fmt.Sprintf("/proc/%d/fd/1", c.cmd.Process.Pid))
	fd2, err2 := os.Readlink(fmt.Sprintf("/proc/%d/fd/2", c.cmd.Process.Pid))
	if err1 != nil || err2 != nil || fd1 != fd2 {
		t.Fatalf("realMain 应让 fd 1 指向标准错误: fd1=%q(%v) fd2=%q(%v)", fd1, err1, fd2, err2)
	}
	c.send(startLine(t))
	c.expect("started")

	// 真 Agent 连不上 → 一定会有日志与状态在流动
	var sawLog, sawStatus bool
	deadline := time.Now().Add(15 * time.Second)
	for !(sawLog && sawStatus) {
		ev := c.next(time.Until(deadline))
		switch ev.Ev {
		case "log":
			sawLog = sawLog || len(ev.Lines) > 0
		case "status":
			sawStatus = sawStatus || (ev.Status != nil && ev.Status.State != mobile.StateStopped)
		default:
			t.Fatalf("意外的事件: %+v", ev)
		}
	}

	c.send(`{"cmd":"ping"}`)
	for ev := c.next(10 * time.Second); ev.Ev != "pong"; ev = c.next(10 * time.Second) {
		if ev.Ev != "log" && ev.Ev != "status" {
			t.Fatalf("等 pong 时出现意外事件: %+v", ev)
		}
	}

	c.send(`{"cmd":"stop"}`)
	_, bye := c.untilBye(15 * time.Second)
	if bye.Reason != "stop" || bye.Code == nil || *bye.Code != 0 || bye.Status == nil || bye.Status.State != mobile.StateStopped {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if code, sig := c.waitExit(10 * time.Second); code != 0 || sig != 0 {
		t.Fatalf("退出码 %d 信号 %v", code, sig)
	}
}

// hello 里的 uid 是进程真实的有效 uid，不是写死的 0：App 靠它识别「su 其实没给 root」（替身 su、被拒绝后的降级）并拒绝启动。
// 这里让子进程在一个只映射了 uid 1234 的用户命名空间里跑，使它的有效 uid 不是 0（测试机本身常常就是 root，否则测不出差别）。
func TestHelloReportsTheRealEffectiveUID(t *testing.T) {
	c := &child{t: t, stderr: &syncBuf{}, events: make(chan mobile.ExecEvent, 8), exit: make(chan int, 1), exitSig: make(chan syscall.Signal, 1)}
	c.cmd = exec.Command(os.Args[0])
	c.cmd.Env = append(os.Environ(), "RM_EXEC_TEST_MODE=main")
	c.cmd.Stderr = c.stderr
	c.cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 1234, HostID: os.Geteuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 1234, HostID: os.Getegid(), Size: 1}},
	}
	stdin, err := c.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Skipf("这台机器不允许创建用户命名空间，跳过: %v", err)
	}
	t.Cleanup(func() { _ = c.cmd.Process.Kill() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("读 hello 失败: %v（stderr: %s）", err, c.stderr.String())
	}
	var hello mobile.ExecEvent
	if err := json.Unmarshal([]byte(line), &hello); err != nil {
		t.Fatalf("hello 不是 JSON: %q", line)
	}
	if hello.Ev != "hello" || hello.Uid == nil || *hello.Uid != 1234 {
		t.Fatalf("hello 里的 uid 应是子进程真实的有效 uid 1234: %+v", hello)
	}
	_ = stdin.Close()
	_ = c.cmd.Wait()
}

func TestStdinEOFBeforeStartExitsCleanly(t *testing.T) {
	c := startChild(t)
	c.expect("hello")
	_ = c.stdin.Close()
	if bye := c.expect("bye"); bye.Reason != "eof" || bye.Code == nil || *bye.Code != 0 {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if code, sig := c.waitExit(10 * time.Second); code != 0 || sig != 0 {
		t.Fatalf("退出码 %d 信号 %v", code, sig)
	}
}

func TestSIGTERMStopsTheAgentGracefully(t *testing.T) {
	c := startChild(t)
	c.expect("hello")
	c.send(startLine(t))
	c.expect("started")
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_, bye := c.untilBye(15 * time.Second)
	if bye.Reason != "signal" || bye.Code == nil || *bye.Code != 0 || bye.Status == nil || bye.Status.State != mobile.StateStopped {
		t.Fatalf("bye 不符: %+v", bye)
	}
	if code, sig := c.waitExit(10 * time.Second); code != 0 || sig != 0 {
		t.Fatalf("退出码 %d 信号 %v", code, sig)
	}
}

// App 突然没了（标准输出的读端关闭）：写会 EPIPE。进程必须自己优雅退出（退出码 0），而不是被 SIGPIPE 杀死。
func TestBrokenStdoutPipeExitsGracefullyNotBySIGPIPE(t *testing.T) {
	c := startChild(t)
	c.expect("hello")
	c.send(startLine(t))
	c.expect("started")
	_ = c.stdout.Close() // 子进程接下来的第一次写（日志或状态）就会 EPIPE
	code, sig := c.waitExit(20 * time.Second)
	if sig != 0 || code != 0 {
		t.Fatalf("应以退出码 0 自行退出，实际 退出码 %d 信号 %v（stderr: %s）", code, sig, c.stderr.String())
	}
}

func TestProtectStdoutKeepsStrayWritesOffTheProtocol(t *testing.T) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "RM_EXEC_TEST_MODE=stray")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("子进程失败: %v（stderr: %s）", err, stderr.String())
	}
	if stdout.String() != "{\"ev\":\"pong\"}\n" {
		t.Fatalf("协议通道里只应有协议行，实际 %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "stray stdout line") {
		t.Fatalf("误写 os.Stdout 的内容应落到 stderr，实际 stderr=%q", stderr.String())
	}
}
