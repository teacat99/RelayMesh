//go:build linux

// 真实终端的端到端检查（#371 / Q321）：`curl … | sudo sh -s -- agent install …` 这种写法里，标准输入被管道占着，
// 但使用者还在终端前——安装器要从 /dev/tty 问话。单元测试里的 /dev/tty 是脚本化的替身；这里用真实的伪终端
// 把本测试程序再执行一遍（它是新会话的首进程，伪终端就是它的控制终端），标准输入换成一根管道，走真实的 openTTY。

package cli

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/ptyhost"
)

// realOpenTTY 是 openTTY 的真实实现：包级变量的初始化早于任何 init()，所以这里拿到的是生产代码里的那个
// （fakeroot_test.go 的 init 会把 openTTY 换成「一律报错」）。
var realOpenTTY = openTTY

func init() { ttyProbeMain = runTTYProbe }

// runTTYProbe 是子进程要做的事：在假根目录（环境变量给出）上跑一遍安装前核对，把结果打印成一行 RESULT。
func runTTYProbe() int {
	openTTY = realOpenTTY
	root, admin, user := os.Getenv("RM_PROBE_ROOT"), os.Getenv("RM_PROBE_ADMIN"), os.Getenv("RM_PROBE_USER")
	defaultDataDirFor = func(elevated bool) string {
		if elevated {
			return admin
		}
		return user
	}
	// 标准输入换成一根管道（读端）：它不是终端，像被 curl 的输出占着一样；不能用 /dev/null——Linux 上它也算字符设备。
	r, w, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "pipe:", err)
		return 3
	}
	_ = w.Close()
	env := Env{Version: "probe", Prog: "relaymesh-agent", Stdin: r, Stdout: os.Stdout, Stderr: os.Stderr}
	env.normalize()
	s := sysOps{goos: "linux", euid: 0, home: "/root", root: root}
	c := common{}
	adv := preflightInstallHost(env, s, &c)
	fmt.Fprintf(os.Stdout, "\nRESULT adv=%d user=%v dataDir=%s\n", int(adv), c.user, c.dataDir)
	return 0
}

// ptyTranscript 在后台收集伪终端主端的输出。
type ptyTranscript struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (p *ptyTranscript) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.buf.String()
}

func (p *ptyTranscript) pump(t ptyhost.Terminal) {
	chunk := make([]byte, 4096)
	for {
		n, err := t.Read(chunk)
		if n > 0 {
			p.mu.Lock()
			p.buf.Write(chunk[:n])
			p.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等了 15 秒还没有 %s", what)
}

func TestRealTerminalPromptViaDevTTYWhileStdinIsAPipe(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		want         installAdvice
		wantUser     bool
	}{
		{"回车取默认：改为仅当前用户", "\n", adviceSwitched, true},
		{"回答 n：继续系统级", "n\n", adviceWarned, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, admin, user := fakeRootHost(t)
			term, err := ptyhost.NewSpawner().Spawn(ptyhost.Spec{
				Path: os.Args[0],
				Args: []string{"-test.run=^$"},
				Env: append(os.Environ(), ttyProbeEnv+"=1",
					"RM_PROBE_ROOT="+h.sys.root, "RM_PROBE_ADMIN="+admin, "RM_PROBE_USER="+user),
			})
			if err != nil {
				t.Skipf("这台机器上起不了伪终端: %v", err)
			}
			defer term.Close()
			var out ptyTranscript
			go out.pump(term)

			waitFor(t, "出现提问", func() bool { return strings.Contains(out.String(), "改为仅当前用户安装吗？ [Y/n]: ") })
			asked := out.String()
			for _, want := range []string{"模拟出来的", "proot", admin, user} {
				if !strings.Contains(asked, want) {
					t.Errorf("提问之前的说明缺少 %q:\n%s", want, asked)
				}
			}
			if _, err := term.Write([]byte(tc.answer)); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "RESULT 行", func() bool { return strings.Contains(out.String(), "RESULT ") })

			done := make(chan ptyhost.ExitStatus, 1)
			go func() { done <- term.Wait() }()
			select {
			case st := <-done:
				if st.Code != 0 {
					t.Errorf("子进程应正常退出: %+v\n输出:\n%s", st, out.String())
				}
			case <-time.After(10 * time.Second):
				term.Kill()
				t.Fatalf("子进程没有退出\n输出:\n%s", out.String())
			}
			wantDir := ""
			if tc.wantUser {
				wantDir = user
			}
			want := fmt.Sprintf("RESULT adv=%d user=%v dataDir=%s", int(tc.want), tc.wantUser, wantDir)
			if !strings.Contains(out.String(), want) {
				t.Errorf("结果不对，想要 %q:\n%s", want, out.String())
			}
		})
	}
}
