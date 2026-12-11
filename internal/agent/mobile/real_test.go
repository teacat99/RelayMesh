package mobile

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// 用真实的 cli.Run（不是替身）对一个不会完成握手的服务端反复启停：
// 验证 #355 S0 没能测到的两件事——进程内反复启停不泄漏、每次都能干净地回到 stopped，
// 以及真实 Agent 的连接状态事件确实经 OnAgentEvent 送到了门面。
func TestRealAgentRestartCycles(t *testing.T) {
	if testing.Short() {
		t.Skip("-short：跳过真实 Agent 的反复启停")
	}
	// Start 会改进程环境变量（HOME / TMPDIR / RELAYMESH_*）：先登记还原，不污染别的测试。
	for _, k := range []string{"HOME", "TMPDIR", agent.EnvAndroidName, agent.EnvAndroidInfo, agent.EnvProvider} {
		t.Setenv(k, os.Getenv(k))
	}

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r) // 不是 WebSocket 升级：Agent 的握手会失败并进入重试
	}))
	defer srv.Close()

	root := t.TempDir()
	cfg := Config{Server: srv.URL, Insecure: true, DataDir: filepath.Join(root, "agent"), MaxSessions: 4,
		DeviceName: "测试设备", DeviceInfo: "Android 14 (API 34)"}
	r := NewRunner("v-test", "")

	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	before := runtime.NumGoroutine()

	const cycles = 15
	var machine string
	for i := 0; i < cycles; i++ {
		if err := r.Start(cfg); err != nil {
			t.Fatalf("第 %d 次 Start: %v", i, err)
		}
		if i == 0 {
			// 第一次：等到真实 Agent 报告「重试中」（握手被拒），并带着失败原因。
			deadline := time.Now().Add(10 * time.Second)
			for {
				st := r.Status()
				if st.State == "retrying" {
					if st.Detail == "" || st.RetryMs <= 0 {
						t.Fatalf("重试状态应带原因与等待时长: %+v", st)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("没有等到 retrying，当前 %+v\n日志:\n%s", st, r.LogsText(0))
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		begin := time.Now()
		if err := r.Stop(8 * time.Second); err != nil {
			t.Fatalf("第 %d 次 Stop: %v\n日志:\n%s", i, err, r.LogsText(20))
		}
		if d := time.Since(begin); d > 3*time.Second {
			t.Fatalf("第 %d 次 Stop 用了 %v，应在秒级内完成", i, d)
		}
		st := r.Status()
		if st.State != StateStopped || st.Exit != "已停止" {
			t.Fatalf("第 %d 次停止后状态不符: %+v\n日志:\n%s", i, st, r.LogsText(20))
		}
		if i == 0 {
			machine = st.Machine
			if machine == "" {
				t.Fatalf("真实 Agent 启动后应已生成身份并带机器码: %+v", st)
			}
			logs := r.LogsText(0)
			for _, want := range []string{"RelayMesh Agent", srv.URL[len("http://"):], machine, "内嵌"} {
				if !strings.Contains(logs, want) {
					t.Fatalf("横幅里应有 %q:\n%s", want, logs)
				}
			}
		} else if st.Machine != machine {
			t.Fatalf("重启后机器码必须不变: %q → %q", machine, st.Machine)
		}
	}
	if hits.Load() == 0 {
		t.Fatal("Agent 从没连过测试服务端")
	}

	// 每次启动都真的运行了一个新的 Agent：身份只生成一次，目录里不应有多余的残留。
	entries, err := os.ReadDir(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") || strings.HasPrefix(e.Name(), ".") {
			t.Errorf("数据目录里有不该残留的临时文件: %s", e.Name())
		}
	}

	time.Sleep(200 * time.Millisecond) // 让关闭中的连接 / 定时器收尾
	runtime.GC()
	if after := runtime.NumGoroutine(); after > before+6 {
		buf := make([]byte, 1<<16)
		n := runtime.Stack(buf, true)
		t.Fatalf("反复启停后 goroutine 增长过多：%d → %d\n%s", before, after, buf[:n])
	}
}

// 配置写错时 Start 同步报错；cli 自己才能发现的错误（这里用不存在的数据目录父路径让它失败不现实，所以只验证前者）。
func TestRealAgentRejectsBadConfigSynchronously(t *testing.T) {
	r := NewRunner("v-test", "")
	err := r.Start(Config{Server: "http://127.0.0.1:1", DataDir: filepath.Join(t.TempDir(), "d")})
	if err == nil || !strings.Contains(err.Error(), "明文") {
		t.Fatalf("明文地址没有 insecure 应在 Start 里同步报错: %v", err)
	}
	if st := r.Status(); st.State != StateStopped {
		t.Fatalf("同步失败不应改变状态: %+v", st)
	}
}
