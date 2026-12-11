package guiwake

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 真实读取器的冒烟测试（#320 阶段 1）。夹具测试（proc_test.go、proc_ps_test.go、proc_linux_test.go）验证解析与进程树的逻辑；
// 这里验证「真实的系统调用读得到真实的进程」：不带构建标签，Linux 开发机上跑 /proc 读取器，
// Windows / macOS 的原生 CI 任务上各跑各自的读取器——Windows 读取器在开发机上只做过编译核对，
// 这条测试是它第一次接触真实进程表的地方（也是它们没有读不到命令行的第一份证据）。
// 只看自己和自己启动的子进程，不依赖本机有没有开着 Cursor，也不碰任何别的进程。

const realProcHelperEnv = "RELAYMESH_GUIWAKE_PROC_HELPER"

// TestRealProcHelperSleep 不是测试：下面的用例把测试二进制自己当作「命令行里带着调试端口开关的子进程」启动，它睡一会儿就退出。
func TestRealProcHelperSleep(t *testing.T) {
	if os.Getenv(realProcHelperEnv) != "1" {
		t.Skip("只作为子进程使用")
	}
	time.Sleep(30 * time.Second)
}

func listRealProcs(t *testing.T) []RawProc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), procListTimeout)
	defer cancel()
	procs, err := systemProcSource().List(ctx)
	if errors.Is(err, ErrProcUnsupported) {
		t.Skipf("这个平台没有进程读取器：%v", err)
	}
	if err != nil {
		t.Fatalf("读进程表失败：%v", err)
	}
	return procs
}

func findRawProc(procs []RawProc, pid int) *RawProc {
	for i := range procs {
		if procs[i].PID == pid {
			return &procs[i]
		}
	}
	return nil
}

func TestRealReaderSeesTheTestProcessItself(t *testing.T) {
	first := findRawProc(listRealProcs(t), os.Getpid())
	if first == nil {
		t.Fatalf("进程表里找不到自己（pid %d）", os.Getpid())
	}
	if first.PPID <= 0 {
		t.Errorf("父进程号应当大于 0：%+v", *first)
	}
	if first.Start.IsZero() {
		t.Errorf("启动时间读不到：%+v", *first)
	} else if age := time.Since(first.Start); age < -3*time.Second || age > 6*time.Hour {
		t.Errorf("启动时间不合理：%v（距今 %v）", first.Start, age)
	}
	if first.RSS < 1<<20 {
		t.Errorf("常驻内存应至少 1 MiB，读到 %d 字节", first.RSS)
	}
	if first.DebugPort != 0 {
		t.Errorf("测试进程的命令行里没有调试端口开关，却读到 %d", first.DebugPort)
	}

	// 累计 CPU 时间只增不减；烧一会儿 CPU 之后应当看得到增长（macOS 的 ps 只有百分之一秒的精度且按整秒进位，不做增长断言）
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
	}
	second := findRawProc(listRealProcs(t), os.Getpid())
	if second == nil {
		t.Fatalf("第二次读不到自己（pid %d）", os.Getpid())
	}
	if second.CPU < first.CPU {
		t.Errorf("累计 CPU 时间不该变小：%v → %v", first.CPU, second.CPU)
	}
	if runtime.GOOS != "darwin" && second.CPU-first.CPU < 50*time.Millisecond {
		t.Errorf("烧了 300 毫秒 CPU，累计 CPU 时间只增加了 %v（%v → %v）", second.CPU-first.CPU, first.CPU, second.CPU)
	}
}

func TestRealReaderFindsTheDebugPortOfAChildProcess(t *testing.T) {
	if os.Getenv(realProcHelperEnv) == "1" {
		t.Skip("子进程里不跑")
	}
	const port = 49321 // 只是写在命令行里的数字，没有谁真的监听它
	cmd := exec.Command(os.Args[0], "-test.run=^TestRealProcHelperSleep$", "--", fmt.Sprintf("--remote-debugging-port=%d", port))
	cmd.Env = append(os.Environ(), realProcHelperEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动子进程失败：%v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	var child *RawProc
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if c := findRawProc(listRealProcs(t), cmd.Process.Pid); c != nil && c.DebugPort == port {
			child = c
			break
		}
	}
	if child == nil {
		t.Fatalf("15 秒内没有在进程表里读到子进程 %d 的调试端口 %d（读取器读不到命令行？）", cmd.Process.Pid, port)
	}
	if child.PPID != os.Getpid() {
		t.Errorf("子进程的父进程号应当是 %d，读到 %d", os.Getpid(), child.PPID)
	}
	if child.Start.IsZero() || child.RSS < 1<<20 {
		t.Errorf("子进程的启动时间 / 内存读不到：%+v", *child)
	}

	// 端到端：真实读取器 + 采样器。测试进程自己的命令行里没有开关，所以主进程就是这个子进程，进程树里只有它一个
	s := newProcSampler(systemProcSource(), time.Now, time.Second, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 2*procListTimeout)
	defer cancel()
	s.sample(ctx, port)
	time.Sleep(300 * time.Millisecond)
	s.sample(ctx, port)
	p := s.summary(ctx, port)
	if p == nil || p.State != termproto.GuiProcRunning {
		t.Fatalf("两次采样之后应当是 running：%+v", p)
	}
	if p.Procs != 1 || p.RSSMB < 1 || p.Samples < 2 {
		t.Errorf("进程树应当只有这个子进程、内存至少 1 MiB、至少两份样本：%+v", p)
	}
	if other := s.summary(ctx, port+1); other == nil || other.State != termproto.GuiProcNotFound {
		t.Errorf("换一个没人用的端口应当是 not_found：%+v", other)
	}
}
