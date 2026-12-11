//go:build linux

package supervise

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 状态目录读不了（这里用「上一级是个普通文件」造出非「不存在」的错误）：Check 要如实记下 Err，
// 不能把「看不到」当成「没在运行」；真的没有锁文件时仍是干净的「未运行」。
func TestCheckSeparatesUnreadableFromNotRunning(t *testing.T) {
	clean := Check(Ref{Name: "agent", StateDir: t.TempDir()})
	if clean.Err != nil || clean.Running || clean.Starting {
		t.Fatalf("没有锁文件应是干净的未运行：%+v", clean)
	}
	if got := clean.Describe(time.Now()); !strings.Contains(got, "未运行") {
		t.Errorf("没有锁文件应说未运行：%s", got)
	}

	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := Check(Ref{Name: "agent", StateDir: file})
	if st.Err == nil {
		t.Fatalf("状态目录读不了应记下错误：%+v", st)
	}
	if st.Running || st.ChildAlive {
		t.Errorf("看不到时不能声称在运行：%+v", st)
	}
	if got := st.Describe(time.Now()); !strings.Contains(got, "读不到状态") || strings.Contains(got, "未运行") {
		t.Errorf("应说「读不到状态」而不是「未运行」：%s", got)
	}
}
