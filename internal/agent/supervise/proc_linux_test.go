//go:build linux

package supervise

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestParseProcStat(t *testing.T) {
	// 第 22 列（启动时刻）是 98765；进程名里可以有空格和右括号，不能被它们带偏。
	const tail = " 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 98765 4096 100 18446744073709551615"
	cases := []struct {
		name  string
		stat  string
		ok    bool
		state byte
		start uint64
	}{
		{"普通", "42 (bash) S" + tail, true, 'S', 98765},
		{"进程名含空格和右括号", "42 (we ird) name) R" + tail, true, 'R', 98765},
		{"僵尸", "42 (sleep) Z" + tail, true, 'Z', 98765},
		{"列数不够", "42 (bash) S 1 42 42 0", false, 0, 0},
		{"没有右括号", "42 bash S" + tail, false, 0, 0},
		{"启动时刻不是数字", "42 (bash) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 abc 4096 100", false, 0, 0},
		{"启动时刻为 0 视为读不到", "42 (bash) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 0 4096 100", false, 0, 0},
		{"状态列不是单个字符", "42 (bash) SS" + tail, false, 0, 0},
		{"空", "", false, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseProcStat(c.stat)
			if ok != c.ok {
				t.Fatalf("ok = %v，应为 %v（%+v）", ok, c.ok, got)
			}
			if ok && (got.State != c.state || got.Start != c.start) {
				t.Fatalf("解析得到 %+v，应为 state=%c start=%d", got, c.state, c.start)
			}
		})
	}
}

func TestProcStartOfSelfIsStable(t *testing.T) {
	a, ok := procStart(os.Getpid())
	if !ok || a == 0 {
		t.Skip("这个环境读不到 /proc/<pid>/stat")
	}
	if b, _ := procStart(os.Getpid()); b != a {
		t.Fatalf("同一个进程的启动时刻应当不变：%d vs %d", a, b)
	}
	if _, ok := procStart(1 << 30); ok {
		t.Fatal("不存在的进程不该读到启动时刻")
	}
}

func TestPidAliveAndSameProcess(t *testing.T) {
	self := os.Getpid()
	if !pidAlive(self) {
		t.Fatal("自己应当是活的")
	}
	for _, pid := range []int{0, -1, 1 << 30} {
		if pidAlive(pid) {
			t.Errorf("pid %d 不该被认为活着", pid)
		}
		if sameProcess(pid, 1) {
			t.Errorf("pid %d 不该被认为是同一个进程", pid)
		}
	}
	ticks, ok := procStart(self)
	if !ok {
		t.Skip("这个环境读不到 /proc/<pid>/stat")
	}
	if !sameProcess(self, ticks) {
		t.Error("启动时刻一致应认为是同一个进程")
	}
	if sameProcess(self, ticks+1) {
		t.Error("启动时刻对不上（进程号被回收给了别的进程）不该认为是同一个进程")
	}
	if !sameProcess(self, 0) {
		t.Error("当初没读到启动时刻（0）时只核对存活")
	}
}

func TestPidAliveTreatsZombieAsDead(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Skipf("无法启动 true：%v", err)
	}
	pid := cmd.Process.Pid
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Wait()
		}
	}()
	// 子进程很快结束，在我们 Wait 之前是僵尸：进程还在进程表里，但已经不算「运行中」。
	var zombie bool
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if p, ok := readProc(pid); ok && p.State == 'Z' {
			zombie = true
			break
		}
	}
	if !zombie {
		t.Skip("没有观察到僵尸状态（环境里有别的进程在替我们收尸？）")
	}
	if pidAlive(pid) {
		t.Fatal("僵尸进程不该被认为活着")
	}
	_ = cmd.Wait()
	reaped = true
	if pidAlive(pid) {
		t.Fatal("收尸之后更不该被认为活着")
	}
}
