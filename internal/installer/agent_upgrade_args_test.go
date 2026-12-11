package installer

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// #349（Q256 a）：`agent upgrade` 除了 --user，现在还把 --auto-upgrade / --auto-window 转给下载下来的 Agent。
// 这里把脚本里的 agent_upgrade 原样取出来，配上假的下载（fetch_asset 写出一个把收到的参数逐行记下来的小程序），
// 验证到底转发了什么：只转这三项、值原样不动（含空格）、缺值在下载之前就报错、退出码原样带回。

// runAgentUpgradeHarness 用指定的 shell 跑 agent_upgrade，返回 Agent 实际收到的参数（一行一个）、脚本的 stderr 与退出码；
// ran 表示假 Agent 是否被执行过。
func runAgentUpgradeHarness(t *testing.T, shell, script string, agentExit int, args ...string) (got []string, stderr string, code int, ran bool) {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "args.txt")
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fn := extractShellFunc(t, script, "agent_upgrade")
	// die / agent_asset / agent_bin_dir / fetch_asset 都是脚本里的别的函数，这里换成最小的替身；
	// fetch_asset 的第二个参数是落地路径，假 Agent 被执行时把自己的参数写进 record。
	harness := `die() { printf '%s\n' "$*" >&2; exit 1; }
agent_asset() { ASSET="relaymesh-agent-test"; }
agent_bin_dir() { printf '%s\n' "$BIN_DIR"; }
fetch_asset() {
    printf '#!/bin/sh\nprintf "%%s\\n" "$@" > "$RECORD"\nexit %d\n' "$AGENT_EXIT" > "$2"
    chmod +x "$2"
}
` + fn + `
agent_upgrade "$@"
`
	cmd := exec.Command(shell, "-c", harness, "harness")
	cmd.Args = append(cmd.Args, args...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"BIN_DIR=" + binDir,
		"RECORD=" + record,
		"AGENT_EXIT=" + strconv.Itoa(agentExit),
		"TMPDIR=" + dir,
	}
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("没能运行 %s: %v", shell, err)
		}
		code = ee.ExitCode()
	}
	b, rerr := os.ReadFile(record)
	if rerr == nil {
		ran = true
		got = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
	return got, errBuf.String(), code, ran
}

func TestAgentUpgradeForwardsOnlyTheFlagsUpgradeUnderstands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("需要 POSIX sh")
	}
	raw, err := RawScript(ScriptSh)
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	cases := []struct {
		name string
		args []string
		want []string // 假 Agent 收到的参数，第一项永远是 upgrade
	}{
		{"没有参数", nil, []string{"upgrade"}},
		{"只有 --user", []string{"--user"}, []string{"upgrade", "--user"}},
		{"静默 + 时间段", []string{"--auto-upgrade", "silent", "--auto-window", "03:00-05:00"},
			[]string{"upgrade", "--auto-upgrade", "silent", "--auto-window", "03:00-05:00"}},
		{"等号写法", []string{"--auto-upgrade=notify", "--auto-window=22:00-06:00"},
			[]string{"upgrade", "--auto-upgrade", "notify", "--auto-window", "22:00-06:00"}},
		{"和 --user 一起，顺序按脚本重建", []string{"--auto-upgrade", "silent", "--user", "--auto-window", "01:00-03:00"},
			[]string{"upgrade", "--user", "--auto-upgrade", "silent", "--auto-window", "01:00-03:00"}},
		{"不认识的参数一律不转发（--server 等是装服务用的）", []string{"--server", "https://hub.example.com", "--user", "--auto-upgrade", "notify", "--token", "x"},
			[]string{"upgrade", "--user", "--auto-upgrade", "notify"}},
		{"值里有空格也原样带给 Agent（是否合法由 Agent 判断）", []string{"--auto-window", "03:00 - 05:00 ; rm -rf /"},
			[]string{"upgrade", "--auto-window", "03:00 - 05:00 ; rm -rf /"}},
		{"模式写错也不在脚本里拦，交给 Agent 报错", []string{"--auto-upgrade", "bogus"},
			[]string{"upgrade", "--auto-upgrade", "bogus"}},
	}
	for _, shellName := range []string{"sh", "bash"} {
		shell, err := exec.LookPath(shellName)
		if err != nil {
			continue
		}
		for _, tc := range cases {
			t.Run(shellName+"/"+tc.name, func(t *testing.T) {
				got, stderr, code, ran := runAgentUpgradeHarness(t, shell, script, 0, tc.args...)
				if code != 0 || !ran {
					t.Fatalf("应当把参数交给 Agent 并成功退出：code=%d ran=%v stderr=%s", code, ran, stderr)
				}
				if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
					t.Fatalf("Agent 收到的参数不对：\n得到 %q\n期望 %q", got, tc.want)
				}
			})
		}
	}
}

// 参数缺值：在下载之前就说明白，不能先下载一遍新版本再失败。
func TestAgentUpgradeRejectsAFlagWithoutAValueBeforeDownloading(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("需要 POSIX sh")
	}
	raw, err := RawScript(ScriptSh)
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--auto-upgrade"}, "--auto-upgrade 后面需要一个值"},
		{[]string{"--user", "--auto-window"}, "--auto-window 后面需要一个值"},
	} {
		for _, shellName := range []string{"sh", "bash"} {
			shell, err := exec.LookPath(shellName)
			if err != nil {
				continue
			}
			t.Run(shellName+"/"+strings.Join(tc.args, " "), func(t *testing.T) {
				_, stderr, code, ran := runAgentUpgradeHarness(t, shell, script, 0, tc.args...)
				if code == 0 {
					t.Fatal("缺值应当以非零退出")
				}
				if ran {
					t.Fatal("缺值时不应下载并运行 Agent")
				}
				if !strings.Contains(stderr, tc.want) {
					t.Fatalf("错误信息里应含 %q，实际: %s", tc.want, stderr)
				}
			})
		}
	}
}

// Agent 的退出码要原样带回（升级成功但没能开启自动升级时它是 1，脚本与使用者都要能看到）。
func TestAgentUpgradePassesTheAgentExitCodeThrough(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("需要 POSIX sh")
	}
	raw, err := RawScript(ScriptSh)
	if err != nil {
		t.Fatal(err)
	}
	for _, shellName := range []string{"sh", "bash"} {
		shell, err := exec.LookPath(shellName)
		if err != nil {
			continue
		}
		for _, want := range []int{1, 2, 7} {
			t.Run(shellName+"/"+strconv.Itoa(want), func(t *testing.T) {
				_, _, code, ran := runAgentUpgradeHarness(t, shell, string(raw), want, "--auto-upgrade", "notify")
				if !ran || code != want {
					t.Fatalf("退出码应为 %d，得到 %d（ran=%v）", want, code, ran)
				}
			})
		}
	}
}
