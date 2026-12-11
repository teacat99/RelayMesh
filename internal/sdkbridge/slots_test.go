//go:build unix

package sdkbridge

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	envAsSlotHolder = "SDKBRIDGE_TEST_AS_SLOTHOLDER"
	envSlotDir      = "SDKBRIDGE_SLOT_DIR"
)

// slotHolderMain 是「另一个垫片进程」的替身：抢一个名额（总共 1 个）、报告、然后挂着等被 kill -9。
func slotHolderMain() int {
	rel, err := AcquireSlot(context.Background(), os.Getenv(envSlotDir), 1, 5*time.Second, nil)
	if err != nil {
		os.Stdout.WriteString("failed: " + err.Error() + "\n")
		return 3
	}
	_ = rel
	os.Stdout.WriteString("held\n")
	select {}
}

func TestAcquireSlotLimitsConcurrency(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	r1, err := AcquireSlot(ctx, dir, 2, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := AcquireSlot(ctx, dir, 2, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var announced atomic.Int64
	start := time.Now()
	_, err = AcquireSlot(ctx, dir, 2, 700*time.Millisecond, func(max int) { announced.Add(int64(max)) })
	if !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("名额满了应该排队超时：%v", err)
	}
	if f := Classify(err); f.Category != CatRetriable || f.Code != CodeQueueTimeout {
		t.Errorf("排队超时应归为可重试的 %s：%+v", CodeQueueTimeout, f)
	}
	if time.Since(start) < 600*time.Millisecond {
		t.Errorf("应该真的等满时限：%v", time.Since(start))
	}
	if announced.Load() != 2 {
		t.Errorf("onWait 应该调用恰好一次并带上限 2：%d", announced.Load())
	}

	r1()
	r3, err := AcquireSlot(ctx, dir, 2, time.Second, nil)
	if err != nil {
		t.Fatalf("释放一个之后应该能抢到：%v", err)
	}
	r1() // 重复释放不能影响别人的名额
	if _, err := AcquireSlot(ctx, dir, 2, 500*time.Millisecond, nil); !errors.Is(err, ErrQueueTimeout) {
		t.Errorf("r1 重复释放不该多出名额：%v", err)
	}
	r2()
	r3()
}

func TestAcquireSlotQueueWakesUp(t *testing.T) {
	dir := t.TempDir()
	r1, err := AcquireSlot(context.Background(), dir, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, r1)
	var waited atomic.Int64
	start := time.Now()
	r2, err := AcquireSlot(context.Background(), dir, 1, 5*time.Second, func(int) { waited.Add(1) })
	if err != nil {
		t.Fatalf("前一个释放后排队的应该拿到名额：%v", err)
	}
	defer r2()
	if el := time.Since(start); el < 250*time.Millisecond || el > 3*time.Second {
		t.Errorf("等待时间不合理：%v", el)
	}
	if waited.Load() != 1 {
		t.Errorf("排队通知应该恰好一次：%d", waited.Load())
	}
}

func TestAcquireSlotContextCancel(t *testing.T) {
	dir := t.TempDir()
	r1, err := AcquireSlot(context.Background(), dir, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r1()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, err := AcquireSlot(ctx, dir, 1, 0, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消上下文应该让排队立刻结束：%v", err)
	}
}

func TestAcquireSlotUnlimitedDoesNotTouchDisk(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "slots")
	for i := 0; i < 20; i++ {
		rel, err := AcquireSlot(context.Background(), dir, 0, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer rel()
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("不限制时不该创建槽目录：%v", err)
	}
}

func TestAcquireSlotFilesArePrivateAndNameTheHolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "slots")
	rel, err := AcquireSlot(context.Background(), dir, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("槽目录应该是 0700：%v %v", info, err)
	}
	p := filepath.Join(dir, "slot-0.lock")
	info, err := os.Stat(p)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("槽文件应该是 0600：%v %v", info, err)
	}
	b, _ := os.ReadFile(p)
	if strings.TrimSpace(string(b)) != strconv.Itoa(os.Getpid()) {
		t.Errorf("槽文件里应该写着占用者的 pid：%q", b)
	}
}

// flock 随进程退出由内核释放：占着名额的垫片被 kill -9，名额不会丢。
func TestAcquireSlotIsReleasedWhenHolderIsKilled(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), envAsSlotHolder+"=1", envSlotDir+"="+dir, "GORACE=atexit_sleep_ms=0")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	t.Cleanup(func() {
		if !killed {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "held" {
		t.Fatalf("占位进程没有拿到名额：%q %v", line, err)
	}
	if _, err := AcquireSlot(context.Background(), dir, 1, 500*time.Millisecond, nil); !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("别的进程占着名额时应该排队超时：%v", err)
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	killed = true
	rel, err := AcquireSlot(context.Background(), dir, 1, 3*time.Second, nil)
	if err != nil {
		t.Fatalf("占位进程被杀后名额应该自动释放：%v", err)
	}
	rel()
}
