//go:build unix

package sdkbridge

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// kill(-pid, sig) 里 pid 为 0 是「自己的进程组」、为 1 是「所有进程」：这类 pid 必须被挡住。
func TestSafeGroupPID(t *testing.T) {
	for pid, want := range map[int]bool{-5: false, -1: false, 0: false, 1: false, 2: true, 4242: true} {
		if got := safeGroupPID(pid); got != want {
			t.Errorf("safeGroupPID(%d) = %v，想要 %v", pid, got, want)
		}
	}
}

// 不安全的 pid 什么都不做也不报错。这里用无害的 SIGCONT，万一防护失守也不会伤到别的进程。
func TestSignalGroupIgnoresUnsafePIDs(t *testing.T) {
	for _, pid := range []int{0, -5} {
		if err := signalGroup(pid, syscall.SIGCONT); err != nil {
			t.Errorf("signalGroup(%d) = %v，应当什么都不做", pid, err)
		}
	}
}

// 进程组已经不存在（桥早已退出）不算错误：收尾时给一个已经没了的桥发信号是常态。
// 用信号 0（只检查、不投递），万一 pid 恰好被别人复用也不会伤到谁。
func TestSignalGroupIgnoresAlreadyGoneGroups(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Wait()
	if err := signalGroup(pid, syscall.Signal(0)); err != nil {
		t.Errorf("进程组已不存在时不该报错：%v", err)
	}
}

// 令牌文件必须属主是当前用户、组与其他人都没有任何权限。
func TestSameOwnerAndPrivate(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, mode os.FileMode) os.FileInfo {
		t.Helper()
		p := filepath.Join(dir, name)
		// 同一个文件名会被各轮反复重建：上一轮可能把它改成了只读（0o400），非 root 用户对只读文件写不进去
		// （root 不受权限位约束，所以只在非 root 的运行环境里才暴露）。先删掉再建。
		_ = os.Remove(p)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	for _, tc := range []struct {
		mode os.FileMode
		want bool
	}{
		{0o600, true}, {0o400, true}, {0o700, true},
		{0o640, false}, {0o604, false}, {0o660, false}, {0o644, false}, {0o602, false},
	} {
		if got := sameOwnerAndPrivate(mk("f", tc.mode)); got != tc.want {
			t.Errorf("权限 %#o：sameOwnerAndPrivate = %v，想要 %v", tc.mode, got, tc.want)
		}
	}
	if os.Getuid() != 0 {
		t.Log("非 root：跳过「属主不是自己」的检查（需要 chown）")
		return
	}
	other := filepath.Join(dir, "other-owner")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(other, 4242, 4242); err != nil {
		t.Skipf("chown 不可用：%v", err)
	}
	info, err := os.Stat(other)
	if err != nil {
		t.Fatal(err)
	}
	if sameOwnerAndPrivate(info) {
		t.Errorf("属主是别人的文件即使权限是 0600 也不安全")
	}
}
