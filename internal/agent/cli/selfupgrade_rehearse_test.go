package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// 升级前预演（#336 / M3）：Agent 在交接之前对新程序运行 selfcheck 并解读结果。要钉住的几件事：
//   - 四类没通过的原因（跑不起来 / 版本不符 / 连不上服务端 / 服务端拒绝握手）各自说得明白；
//   - 宁可漏报也不误报：新程序不认识 selfcheck、旧版 Hub 只验证到可达，都放行；
//   - 只认结果行，不单凭退出码；
//   - 命令行取自正在运行的 Agent 的配置（服务端地址、指纹、明文开关、数据目录）。

func selfcheckLine(t *testing.T, rep selfcheckReport) string {
	t.Helper()
	rep.V = 1
	return fmt.Sprintf("selfcheck: 给人看的一句话\n%s%s\n", selfcheckMarker, mustJSON(t, rep))
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestJudgeSelfcheck(t *testing.T) {
	const want = "2.1.0"
	okRep := selfcheckReport{Version: want, Protocol: 3, OS: "linux", Arch: "amd64"}
	with := func(f func(*selfcheckReport)) selfcheckReport {
		r := okRep
		f(&r)
		return r
	}
	execErr := errors.New("fork/exec /x/staged: exec format error")
	exit1 := errors.New("exit status 1")
	exit2 := errors.New("exit status 2")

	cases := []struct {
		name    string
		out     string
		runErr  error
		wantErr string // 空表示应当通过
		wantMsg string // 通过时结论里应含有的文字
	}{
		{"探测握手通过", selfcheckLine(t, with(func(r *selfcheckReport) { r.Probe, r.Status = selfcheckProbeOK, "enabled" })), nil, "", "探测握手，通过"},
		{"发现窗口里 pending 也通过", selfcheckLine(t, with(func(r *selfcheckReport) { r.Probe, r.Status = selfcheckProbeOK, "pending" })), nil, "", "pending"},
		{"旧版 Hub 只验证到可达", selfcheckLine(t, with(func(r *selfcheckReport) { r.Probe = selfcheckProbeReachable })), nil, "", "旧版本"},
		{"没做探测只验了版本", selfcheckLine(t, with(func(r *selfcheckReport) { r.Probe = selfcheckProbeSkipped })), nil, "", "没有做探测握手"},
		{"退出码非零但结果行是通过的，以结果行为准", selfcheckLine(t, with(func(r *selfcheckReport) { r.Probe, r.Status = selfcheckProbeOK, "enabled" })), exit1, "", "通过"},

		{"新程序不认识 selfcheck：放行", "未知命令 \"selfcheck\"\n\n用法:\n  relaymesh-agent <命令> [选项]\n", exit2, "", "没法预演"},

		{"跑不起来（格式不对）", "", execErr, "没能完成自检", ""},
		{"跑到一半崩了，输出里没有结果行", "panic: runtime error\n\ngoroutine 1 [running]:\n", exit2, "panic: runtime error", ""},
		{"退出码 0 却没有结果行", "hello\n", nil, "没有给出可识别的结果", ""},

		{"版本不符", selfcheckLine(t, with(func(r *selfcheckReport) { r.Version, r.Probe = "2.0.9", selfcheckProbeSkipped })), nil, `"2.0.9"`, ""},
		{"版本不符（结果行里自己报的）", selfcheckLine(t, with(func(r *selfcheckReport) {
			r.Class, r.Detail, r.Probe = selfcheckClassVersion, "新程序自报的版本是 2.1.0，不是期望的 9", selfcheckProbeSkipped
		})), exit1, "新程序自报的版本是", ""},
		{"连不上服务端", selfcheckLine(t, with(func(r *selfcheckReport) {
			r.Probe, r.Class, r.Detail = selfcheckProbeFailed, "connect", "拨号失败: x509: certificate signed by unknown authority"
		})), exit1, "新程序连不上服务端：拨号失败: x509", ""},
		{"服务端拒绝握手", selfcheckLine(t, with(func(r *selfcheckReport) {
			r.Probe, r.Class, r.Detail, r.Code = selfcheckProbeFailed, "rejected", "服务端关闭了连接（4409）：这台主机已被停用", 4409
		})), exit1, "服务端拒绝了新程序的探测握手：服务端关闭了连接（4409）", ""},
		{"读不到身份", selfcheckLine(t, with(func(r *selfcheckReport) {
			r.Probe, r.Class, r.Detail = selfcheckProbeFailed, "identity", "数据目录里没有身份文件"
		})), exit1, "新程序读不到这台主机的身份", ""},
		{"没见过的失败类别", selfcheckLine(t, with(func(r *selfcheckReport) {
			r.Probe, r.Class, r.Detail = selfcheckProbeFailed, "something-new", "新类别的原因"
		})), exit1, "新程序的自检没有通过：新类别的原因", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg, err := judgeSelfcheck(c.out, c.runErr, want)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("应当通过，得到错误: %v", err)
				}
				if c.wantMsg != "" && !strings.Contains(msg, c.wantMsg) {
					t.Fatalf("结论应含 %q，得到 %q", c.wantMsg, msg)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("应当失败并含 %q，得到 msg=%q err=%v", c.wantErr, msg, err)
			}
		})
	}
}

func TestRehearseArgsFollowTheRunningAgentsConfig(t *testing.T) {
	target, err := agent.ParseServer("https://hub.example.com")
	if err != nil {
		t.Fatal(err)
	}
	cfg := resolved{
		target:  target,
		trust:   agent.TrustOptions{Pins: []string{"sha256:aa", "sha256:bb"}, Insecure: true},
		dataDir: "/var/lib/relaymesh-agent",
	}
	got := strings.Join(rehearseArgs(cfg, "2.1.0"), " ")
	want := "selfcheck --expect-version 2.1.0 --server " + target.URL + " --pin sha256:aa --pin sha256:bb --insecure --data-dir /var/lib/relaymesh-agent"
	if got != want {
		t.Fatalf("命令行不对:\n got %s\nwant %s", got, want)
	}
	// 没有服务端地址：只验版本。
	if got := strings.Join(rehearseArgs(resolved{}, "2.1.0"), " "); got != "selfcheck --expect-version 2.1.0 --no-probe" {
		t.Fatalf("没有服务端地址应只验版本: %s", got)
	}
}

func TestRehearseNewBinaryRunsSelfcheckAndReportsTheVerdict(t *testing.T) {
	target, _ := agent.ParseServer("https://hub.example.com")
	cfg := resolved{target: target, dataDir: "/d"}
	var ranName string
	var ranArgs []string
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	ops := selfOps{run: func(name string, args ...string) (string, error) {
		ranName, ranArgs = name, args
		return selfcheckLine(t, selfcheckReport{Version: "2.1.0", Probe: selfcheckProbeOK, Status: "enabled"}), nil
	}}

	if err := rehearseNewBinary(context.Background(), ops, cfg, "/stage/new-agent", "2.1.0", logf); err != nil {
		t.Fatalf("应通过: %v", err)
	}
	if ranName != "/stage/new-agent" || len(ranArgs) == 0 || ranArgs[0] != "selfcheck" {
		t.Fatalf("应对新程序运行 selfcheck: %s %v", ranName, ranArgs)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "升级前预演") || !strings.Contains(logs[0], "探测握手") {
		t.Fatalf("应留一行日志: %v", logs)
	}

	// 没通过：错误原样带出，且没有日志说「通过」。
	logs = nil
	ops.run = func(string, ...string) (string, error) {
		return selfcheckLine(t, selfcheckReport{Version: "2.1.0", Probe: selfcheckProbeFailed, Class: "connect", Detail: "拨号失败"}), errors.New("exit status 1")
	}
	err := rehearseNewBinary(context.Background(), ops, cfg, "/stage/new-agent", "2.1.0", logf)
	if err == nil || !strings.Contains(err.Error(), "连不上服务端") {
		t.Fatalf("应报连不上: %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("没通过不该记「通过」: %v", logs)
	}
}

func TestRehearseNewBinaryDoesNotRunWhenAlreadyCancelled(t *testing.T) {
	ran := false
	ops := selfOps{run: func(string, ...string) (string, error) { ran = true; return "", nil }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rehearseNewBinary(ctx, ops, resolved{}, "/x", "1.0.0", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消应直接返回取消: %v", err)
	}
	if ran {
		t.Fatal("已取消不该再运行新程序")
	}
}

func TestTailText(t *testing.T) {
	if got := tailText("  short \n", 10); got != "short" {
		t.Fatalf("%q", got)
	}
	long := strings.Repeat("甲", 400)
	got := tailText(long, 300)
	if !strings.HasPrefix(got, "…") || len([]rune(got)) != 301 {
		t.Fatalf("应保留末尾 300 个字符并加省略号: %d", len([]rune(got)))
	}
}
