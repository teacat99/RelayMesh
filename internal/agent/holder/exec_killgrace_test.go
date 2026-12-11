//go:build !windows

package holder

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 取消 / 超时的宽限按运行指定（#408）。
//
// 背景：Hub 给 Cursor SDK 垫片的运行要留几秒收尾（取消模型请求、写终局、关桥并清掉桥的子进程），主机默认的 3 秒不够，
// 垫片在关桥之前就被 SIGKILL，桥留在自己进程组里的子进程会变成孤儿。run 帧里的 kill_grace_ms 让 Hub 给这类运行更长的宽限。

// slowTermCmd 平时一直循环；收到 TERM 后要 1 秒才自己退出（像垫片：先收尾、再退出）。
// 装好 trap 之后才写 marker 文件：测试等到它出现再取消，免得 TERM 比 trap 先到。
func slowTermCmd(marker string) string {
	return fmt.Sprintf(`trap 'sleep 1; exit 0' TERM; touch %q; while :; do sleep 0.1; done`, marker)
}

// waitMarker 等命令把 marker 文件写出来（说明 trap 已经装好）。
func waitMarker(t *testing.T, marker string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("命令没有在 10 秒内写出 %s", marker)
}

func TestRunKillGraceChoice(t *testing.T) {
	m, _ := newTestExec(t, nil) // 默认宽限：测试里是 300ms
	cases := []struct {
		name string
		ms   int
		want time.Duration
	}{
		{"没指定 = 主机默认", 0, 300 * time.Millisecond},
		{"负数当没指定", -5, 300 * time.Millisecond},
		{"指定了就用指定的", 20_000, 20 * time.Second},
		{"比默认短也照给（Hub 说了算）", 100, 100 * time.Millisecond},
		{"上限 60 秒", termproto.MaxRunKillGraceMS, 60 * time.Second},
		{"超过上限收进上限", termproto.MaxRunKillGraceMS * 100, 60 * time.Second},
	}
	for _, c := range cases {
		if got := m.runKillGrace(termproto.Run{KillGraceMS: c.ms}); got != c.want {
			t.Errorf("%s：KillGraceMS=%d 得到 %v，想要 %v", c.name, c.ms, got, c.want)
		}
	}
}

// 同一条「TERM 后 1 秒才退出」的命令：不给宽限（默认 300ms）会被强杀；run 帧里给了足够的宽限就能自己收尾。
func TestExecCancelHonorsPerRunKillGrace(t *testing.T) {
	m, sink := newTestExec(t, nil)
	dir := t.TempDir()

	cancelAndWait := func(n int, grace int) (end termproto.RunEnd, took time.Duration) {
		t.Helper()
		marker := filepath.Join(dir, fmt.Sprintf("ready-%d", n))
		run := termproto.Run{ID: testRunID(n), Cmd: slowTermCmd(marker), KillGraceMS: grace}
		if f := m.StartRun(run); f != nil {
			t.Fatalf("启动失败: %+v", f)
		}
		waitMarker(t, marker)
		began := time.Now()
		m.Cancel(run.ID, "user")
		end = sink.waitEnd(t, run.ID)
		return end, time.Since(began)
	}

	// 对照：默认宽限，TERM 之后 300ms 就被 SIGKILL，慢收尾的命令来不及退出。
	end, took := cancelAndWait(70, 0)
	if end.State != termproto.RunCancelled || end.Reason != "user" {
		t.Fatalf("对照：应判为取消: %+v", end)
	}
	if end.Signal == "" {
		t.Errorf("对照：默认宽限（300ms）应当强杀慢收尾的命令，实际它自己退出了（%v）: %+v", took, end)
	}

	// 给了 5 秒宽限：命令 1 秒后自己退出，没有信号，也不必等满宽限。
	end, took = cancelAndWait(71, 5000)
	if end.State != termproto.RunCancelled || end.Reason != "user" {
		t.Fatalf("应判为取消: %+v", end)
	}
	if end.Signal != "" {
		t.Errorf("宽限够长，命令应当自己收尾退出而不是被信号终止：%+v", end)
	}
	if took >= 4*time.Second {
		t.Errorf("命令 1 秒就退出了，取消却等了 %v（宽限计时器应在进程退出时停掉，不该等满）", took)
	}
}

// 超时同样用这次运行的宽限（取消与超时都走 terminate）。
func TestExecTimeoutHonorsPerRunKillGrace(t *testing.T) {
	m, sink := newTestExec(t, nil)
	marker := filepath.Join(t.TempDir(), "ready")
	id := testRunID(72)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: slowTermCmd(marker), TimeoutSec: 1, KillGraceMS: 5000}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	end := sink.waitEnd(t, id)
	if end.State != termproto.RunTimeout || end.Reason != "timeout" {
		t.Fatalf("应判为超时: %+v", end)
	}
	if end.Signal != "" {
		t.Errorf("宽限够长，命令应当自己收尾退出：%+v", end)
	}
}

// 守护进程自己停（shutdown）不沿用 Hub 给的长宽限：它在等运行收尾落盘，等不起。
func TestExecShutdownIgnoresPerRunKillGrace(t *testing.T) {
	m, sink := newTestExec(t, nil)
	marker := filepath.Join(t.TempDir(), "ready")
	id := testRunID(73)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: slowTermCmd(marker), KillGraceMS: 30_000}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	waitMarker(t, marker)
	began := time.Now()
	m.Shutdown(10 * time.Second)
	end := sink.waitEnd(t, id)
	if end.State != termproto.RunCancelled || end.Reason != "holder_stopped" {
		t.Fatalf("关停应取消运行并说明原因: %+v", end)
	}
	if end.Signal == "" {
		t.Errorf("关停按主机默认宽限（300ms）强杀慢收尾的命令，实际它自己退出了: %+v", end)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("关停用了 %v：被 Hub 给的 30 秒宽限拖住了", d)
	}
}
