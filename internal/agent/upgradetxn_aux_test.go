package agent

import (
	"context"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestForgetAutoAttemptGivesBackOneTry(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	const v = "v2.3.0"

	// 没有记录：什么也不做，不得凭空造出记录。
	if err := ForgetAutoAttempt(dir, v, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(AutoAttemptsPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("没有记录时不应创建文件: %v", err)
	}

	// 两次 → 一次：还剩一次预算。
	for i := 0; i < 2; i++ {
		if err := RecordAutoAttempt(dir, v, now); err != nil {
			t.Fatal(err)
		}
	}
	if !ReadAutoAttempts(dir).Paused(v) {
		t.Fatal("试满两次应当暂停")
	}
	if err := ForgetAutoAttempt(dir, v, now); err != nil {
		t.Fatal(err)
	}
	a := ReadAutoAttempts(dir)
	if a.Count != 1 || a.Paused(v) || a.Version != v {
		t.Fatalf("退还一次后应是 1 次、未暂停: %+v", a)
	}
	// Windows 的文件没有 POSIX 权限位（统一报 0666），私有性靠目录 ACL；权限位只在其它系统上核对。
	if st, err := os.Stat(AutoAttemptsPath(dir)); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatalf("记录权限不对: %v %v", st, err)
	}

	// 一次 → 零次：记录整个删掉。
	if err := ForgetAutoAttempt(dir, v, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(AutoAttemptsPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("退还到零次应当删掉记录: %v", err)
	}
}

func TestForgetAutoAttemptIgnoresOtherVersionsAndUnreadableRecords(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if err := RecordAutoAttempt(dir, "v2.3.0", now); err != nil {
		t.Fatal(err)
	}
	// 记的是另一个版本：不动。
	if err := ForgetAutoAttempt(dir, "v2.4.0", now); err != nil {
		t.Fatal(err)
	}
	if a := ReadAutoAttempts(dir); a.Version != "v2.3.0" || a.Count != 1 {
		t.Fatalf("不应改动别的版本的记录: %+v", a)
	}
	// 读不清的记录按「已试满」处理：不替它放行。
	if err := os.WriteFile(AutoAttemptsPath(dir), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ForgetAutoAttempt(dir, "v2.3.0", now); err != nil {
		t.Fatal(err)
	}
	if !ReadAutoAttempts(dir).Unreadable {
		t.Fatal("读不清的记录必须保持原样（仍然暂停）")
	}
	if err := ForgetAutoAttempt("", "v2.3.0", now); err == nil {
		t.Fatal("空数据目录必须报错")
	}
}

func TestHostProbeImminentIgnoresJustBootedAndRebootPending(t *testing.T) {
	ctx := context.Background()

	f := healthyHost()
	f.uptime = 30 * time.Second // 刚开机：整体算忙，但不是「关机迫在眉睫」
	p := f.probe()
	if _, busy := p.Busy(ctx); !busy {
		t.Fatal("刚开机应当算忙")
	}
	if s, imminent := p.Imminent(ctx); imminent {
		t.Fatalf("刚开机不算关机迫在眉睫: %+v", s)
	}

	p.RebootPending = func() (string, bool) { return "更新等着重启", true }
	if s, imminent := p.Imminent(ctx); imminent {
		t.Fatalf("等待重启不算关机迫在眉睫: %+v", s)
	}

	for name, mut := range map[string]func(*fakeHost){
		"正在关机":   func(f *fakeHost) { f.state = "stopping" },
		"有关机作业":  func(f *fakeHost) { f.jobs = "123 reboot.target start waiting\n" },
		"排了近期关机": func(f *fakeHost) { f.files["/run/systemd/shutdown/scheduled"] = "MODE=reboot\n" },
	} {
		f := healthyHost()
		mut(f)
		s, imminent := f.probe().Imminent(ctx)
		if !imminent || s.Detail == "" {
			t.Fatalf("%s：应当是关机迫在眉睫: %+v %v", name, s, imminent)
		}
	}

	var nilProbe *HostProbe
	if _, imminent := nilProbe.Imminent(ctx); imminent {
		t.Fatal("nil 探测器不应报告任何事")
	}
}
