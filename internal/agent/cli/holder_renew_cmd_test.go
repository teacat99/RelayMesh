//go:build !windows

package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// holder auto-renew enable|disable|status：主机所有者在本机决定「守护进程要不要在完全空闲时自己换上新版本」（#337 / M4）。
// 同意只是数据目录里的一个文件；Hub 改不了。默认关闭。

func TestHolderRenewEnableDisableRoundTrip(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	dataDir := t.TempDir()

	res, err := doHolderRenew(h.sys, "status", holderRenewOpts{}, dataDir, false)
	if err != nil || res.Enabled || !res.Capable {
		t.Fatalf("默认没有同意，但这台主机具备前提: %+v %v", res, err)
	}

	res, err = doHolderRenew(h.sys, "enable", holderRenewOpts{}, dataDir, false)
	if err != nil || !res.Enabled || res.FilePath != agent.HolderRenewPath(dataDir) || res.Since <= 0 {
		t.Fatalf("开启后应有同意: %+v %v", res, err)
	}
	if res.Settings.IdleFor != 10*time.Minute || res.Settings.DrainTimeout != 30*time.Minute || res.Settings.Problem != "" {
		t.Fatalf("默认应是空闲 10 分钟、排空最多等 30 分钟: %+v", res.Settings)
	}
	if _, ok := agent.ReadHolderRenew(dataDir); !ok {
		t.Fatal("Agent 读到的同意应与命令一致")
	}
	if res, err = doHolderRenew(h.sys, "status", holderRenewOpts{}, dataDir, false); err != nil || !res.Enabled {
		t.Fatalf("status 应反映同意: %+v %v", res, err)
	}

	res, err = doHolderRenew(h.sys, "disable", holderRenewOpts{}, dataDir, false)
	if err != nil || res.Enabled {
		t.Fatalf("收回后应没有同意: %+v %v", res, err)
	}
	if _, ok := agent.ReadHolderRenew(dataDir); ok {
		t.Fatal("收回后同意文件应已删除")
	}
	if _, err := doHolderRenew(h.sys, "disable", holderRenewOpts{}, dataDir, false); err != nil {
		t.Fatalf("重复收回不应报错: %v", err)
	}
}

func TestHolderRenewEnableWritesTheChosenTimes(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	dataDir := t.TempDir()
	res, err := doHolderRenew(h.sys, "enable", holderRenewOpts{IdleMinutes: 3, DrainMinutes: 45}, dataDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Settings.IdleFor != 3*time.Minute || res.Settings.DrainTimeout != 45*time.Minute {
		t.Fatalf("应按给定的时长: %+v", res.Settings)
	}
	cfg, ok := agent.ReadHolderRenew(dataDir)
	if !ok || cfg.IdleMinutes != 3 || cfg.DrainMinutes != 45 {
		t.Fatalf("文件里应是给定的时长: %+v %v", cfg, ok)
	}
}

func TestHolderRenewEnableRejectsBadTimesWithoutWritingAnything(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	for _, o := range []holderRenewOpts{
		{IdleMinutes: -1},
		{DrainMinutes: -5},
		{IdleMinutes: 24*60 + 1},
		{DrainMinutes: 100000},
	} {
		dataDir := t.TempDir()
		if _, err := doHolderRenew(h.sys, "enable", o, dataDir, false); err == nil {
			t.Errorf("%+v 应被拒绝", o)
		}
		if _, ok := agent.ReadHolderRenew(dataDir); ok {
			t.Errorf("%+v: 被拒绝时不应写同意文件", o)
		}
	}
}

func TestHolderRenewEnableRefusesWhereTheAgentCouldNotRenew(t *testing.T) {
	assertNotWritten := func(t *testing.T, dataDir string) {
		t.Helper()
		if _, ok := agent.ReadHolderRenew(dataDir); ok {
			t.Fatal("拒绝时不应写同意文件（否则会造成「以为开了」的错觉）")
		}
	}
	t.Run("没有装常驻服务", func(t *testing.T) {
		h := newFakeHost(t, "linux", 0)
		dataDir := t.TempDir()
		_, err := doHolderRenew(h.sys, "enable", holderRenewOpts{}, dataDir, false)
		if err == nil || !strings.Contains(err.Error(), "没有检测到已安装的 RelayMesh Agent 常驻服务") {
			t.Fatalf("应说明只有常驻服务才能使用: %v", err)
		}
		assertNotWritten(t, dataDir)
	})
	t.Run("普通用户面对系统级安装", func(t *testing.T) {
		h, _ := installedHost(t, "linux", 0, common{})
		h.sys.euid = 1000
		dataDir := t.TempDir()
		if _, err := doHolderRenew(h.sys, "enable", holderRenewOpts{}, dataDir, false); !errors.Is(err, errUpgradeNeedRoot) {
			t.Fatalf("应提示需要管理员权限: %v", err)
		}
		assertNotWritten(t, dataDir)
	})
	t.Run("装了 Agent 但没有会话守护进程的单元", func(t *testing.T) {
		h, _ := installedHost(t, "linux", 0, common{})
		if err := os.Remove(h.sys.p(sysHolderUnit)); err != nil {
			t.Fatal(err)
		}
		dataDir := t.TempDir()
		_, err := doHolderRenew(h.sys, "enable", holderRenewOpts{}, dataDir, false)
		if err == nil || !strings.Contains(err.Error(), "没有找到会话守护进程的服务单元") {
			t.Fatalf("单进程模式没有独立的守护进程可换，应如实说明: %v", err)
		}
		assertNotWritten(t, dataDir)
	})
	for _, goos := range []string{"darwin", "freebsd", "windows"} {
		t.Run("暂不支持的系统 "+goos, func(t *testing.T) {
			h := newFakeHost(t, goos, 0)
			dataDir := t.TempDir()
			_, err := doHolderRenew(h.sys, "enable", holderRenewOpts{}, dataDir, false)
			if err == nil || !strings.Contains(err.Error(), "暂不支持") || !strings.Contains(err.Error(), "holder restart") {
				t.Fatalf("应明确说明暂不支持，并指向手动路径: %v", err)
			}
			assertNotWritten(t, dataDir)
		})
	}
	t.Run("OpenWrt（procd）", func(t *testing.T) {
		h, _ := newProcdHost(t, 0)
		dataDir := t.TempDir()
		_, err := doHolderRenew(h.sys, "enable", holderRenewOpts{}, dataDir, false)
		if err == nil || !strings.Contains(err.Error(), "OpenWrt") || !strings.Contains(err.Error(), "holder restart") {
			t.Fatalf("OpenWrt 上应明确说明暂不支持，并指向手动路径: %v", err)
		}
		assertNotWritten(t, dataDir)
	})
}

func TestHolderRenewDisableAndStatusWorkEverywhere(t *testing.T) {
	// 收回同意永远是安全的，不需要任何前提；status 也只读文件。
	h := newFakeHost(t, "freebsd", 0)
	dataDir := t.TempDir()
	if err := agent.WriteHolderRenew(dataDir, agent.HolderRenewConfig{}); err != nil {
		t.Fatal(err)
	}
	res, err := doHolderRenew(h.sys, "status", holderRenewOpts{}, dataDir, false)
	if err != nil || !res.Enabled {
		t.Fatalf("status: %+v %v", res, err)
	}
	if res.Capable || res.Unsupported == "" {
		t.Fatalf("暂不支持的系统上，status 应指出这个同意不会生效: %+v", res)
	}
	if res, err := doHolderRenew(h.sys, "disable", holderRenewOpts{}, dataDir, false); err != nil || res.Enabled {
		t.Fatalf("disable: %+v %v", res, err)
	}
	if _, err := doHolderRenew(h.sys, "enable-everything", holderRenewOpts{}, dataDir, false); err == nil {
		t.Fatal("不认识的动作应报错")
	}
}

func TestHolderRenewStatusKnowsTheServiceEvenWhenTheUserCannotChangeIt(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	h.sys.euid = 1000 // 普通用户查看系统级安装
	dataDir := t.TempDir()
	if err := agent.WriteHolderRenew(dataDir, agent.HolderRenewConfig{}); err != nil {
		t.Fatal(err)
	}
	res, err := doHolderRenew(h.sys, "status", holderRenewOpts{}, dataDir, false)
	if err != nil || !res.Enabled || !res.Capable {
		t.Fatalf("服务确实装着，只是这个用户改不了；不能报「不会生效」: %+v %v", res, err)
	}
}

func TestHolderRenewStatusOnAHostWithoutTheHolderUnitSaysWhy(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	if err := os.Remove(h.sys.p(sysHolderUnit)); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := agent.WriteHolderRenew(dataDir, agent.HolderRenewConfig{}); err != nil {
		t.Fatal(err)
	}
	res, err := doHolderRenew(h.sys, "status", holderRenewOpts{}, dataDir, false)
	if err != nil || res.Capable || !strings.Contains(res.Why, "没有找到会话守护进程的服务单元") {
		t.Fatalf("应说明为什么不会生效: %+v %v", res, err)
	}
}

func TestHolderRenewEnableAndDisableClearTheOldRecord(t *testing.T) {
	// 重新开启是所有者明确的动作：之前因为试满次数而暂停的，要重新给它机会；收回之后也不留一份会让人误会的旧结论。
	h, _ := installedHost(t, "linux", 0, common{})
	dataDir := t.TempDir()
	old := agent.HolderRenewState{At: time.Now().Unix(), Code: "paused", Detail: "x", Target: "v1.7.0|bbbbbbbbbbbb", Attempts: 2}
	if err := agent.WriteHolderRenewState(dataDir, old); err != nil {
		t.Fatal(err)
	}
	if _, err := doHolderRenew(h.sys, "enable", holderRenewOpts{}, dataDir, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := agent.ReadHolderRenewState(dataDir); ok {
		t.Fatal("重新开启应清掉旧的尝试记录")
	}
	if err := agent.WriteHolderRenewState(dataDir, old); err != nil {
		t.Fatal(err)
	}
	if _, err := doHolderRenew(h.sys, "disable", holderRenewOpts{}, dataDir, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := agent.ReadHolderRenewState(dataDir); ok {
		t.Fatal("收回应清掉记录")
	}
}

func TestHolderRenewStatusOnlyShowsTheRecordWhileEnabled(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	dataDir := t.TempDir()
	if err := agent.WriteHolderRenewState(dataDir, agent.HolderRenewState{At: time.Now().Unix(), Code: "renewed"}); err != nil {
		t.Fatal(err)
	}
	res, err := doHolderRenew(h.sys, "status", holderRenewOpts{}, dataDir, false)
	if err != nil || res.Enabled || res.State != nil {
		t.Fatalf("没有同意时不展示旧记录: %+v %v", res, err)
	}
}

func TestHolderRenewCommandPrintsTheLastCheckAndTheBudget(t *testing.T) {
	dataDir := t.TempDir()
	if err := agent.WriteHolderRenew(dataDir, agent.HolderRenewConfig{IdleMinutes: 7}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 11, 3, 4, 5, 0, time.Local)
	if err := agent.WriteHolderRenewState(dataDir, agent.HolderRenewState{
		At: at.Unix(), Code: "paused", Detail: "对 v1.7.0 已经请求过 2 次换新，不再自动尝试",
		Target: "v1.7.0|bbbbbbbbbbbb", Attempts: 2, RenewedAt: at.Add(-48 * time.Hour).Unix(), RenewedTo: "v1.6.0",
	}); err != nil {
		t.Fatal(err)
	}
	env := testEnv(t)
	if code := cmdHolderAutoRenew(context.Background(), []string{"status", "--data-dir", dataDir}, env); code != 0 {
		t.Fatalf("status: %d", code)
	}
	out := env.Stdout.(*syncBuffer).String()
	for _, want := range []string{
		"守护进程自动换新: 已开启",
		"连续完全空闲满 7 分钟", "最多等 30 分钟",
		"2026-11-11 03:04:05 · 对 v1.7.0 已经请求过 2 次换新，不再自动尝试",
		"换到 v1.6.0",
		"对 v1.7.0（代码指纹 bbbbbbbbbbbb） 已请求 2 次",
		"holder auto-renew disable",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("应有 %q:\n%s", want, out)
		}
	}
}

func TestHolderRenewStatusWarnsAboutAHandEditedConsent(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(agent.HolderRenewPath(dataDir), []byte(`{"idle_minutes":99999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := testEnv(t)
	if code := cmdHolderAutoRenew(context.Background(), []string{"status", "--data-dir", dataDir}, env); code != 0 {
		t.Fatalf("status: %d", code)
	}
	out := env.Stdout.(*syncBuffer).String()
	if !strings.Contains(out, "设置有问题，不会换新") || !strings.Contains(out, "空闲时长应在 1 分钟到 24 小时之间") {
		t.Fatalf("手工改坏的设置要明确说不会换新:\n%s", out)
	}
}

func TestHolderRenewCommandParsing(t *testing.T) {
	dataDir := t.TempDir()
	run := func(args ...string) (int, string, string) {
		env := testEnv(t)
		code := cmdHolderAutoRenew(context.Background(), args, env)
		return code, env.Stdout.(*syncBuffer).String(), env.Stderr.(*syncBuffer).String()
	}

	// status 只读：不依赖本机装了什么，安全地用真实环境跑。动作在选项之前、之后、缺省都可以。
	for _, args := range [][]string{
		{"status", "--data-dir", dataDir},
		{"--data-dir", dataDir, "status"},
		{"--data-dir", dataDir},
	} {
		code, out, errOut := run(args...)
		if code != 0 || !strings.Contains(out, "守护进程自动换新: 未开启（默认）") {
			t.Errorf("%v: code=%d out=%q err=%q", args, code, out, errOut)
		}
	}

	// disable 对一个没有同意文件的数据目录也成功。
	if code, out, _ := run("disable", "--data-dir", dataDir); code != 0 || !strings.Contains(out, "已关闭") {
		t.Errorf("disable: code=%d out=%q", code, out)
	}

	// 用法错误（2）：不认识的动作、多余的参数、不存在的选项、时长选项用在 enable 以外。
	for _, args := range [][]string{
		{"maybe", "--data-dir", dataDir},
		{"status", "extra", "--data-dir", dataDir},
		{"--no-such-flag"},
		{"status", "--idle-minutes", "5", "--data-dir", dataDir},
		{"disable", "--drain-minutes", "5", "--data-dir", dataDir},
	} {
		if code, _, _ := run(args...); code != 2 {
			t.Errorf("%v 应以用法错误（2）退出，得到 %d", args, code)
		}
	}

	// 值不合规是运行错误（1），并且什么都不写。
	for _, args := range [][]string{
		{"enable", "--idle-minutes", "-3", "--data-dir", dataDir},
		{"enable", "--drain-minutes", "99999", "--data-dir", dataDir},
	} {
		code, _, errOut := run(args...)
		if code != 1 || errOut == "" {
			t.Errorf("%v 应被拒绝（1）并给出原因: code=%d err=%q", args, code, errOut)
		}
	}
	if _, ok := agent.ReadHolderRenew(dataDir); ok {
		t.Fatal("这些命令都不应写同意文件")
	}
}

func TestHolderRenewIsReachableFromTheHolderCommand(t *testing.T) {
	// holder 子命令分派到 auto-renew，并且 usage 里写明了它与新增的选项。
	dataDir := t.TempDir()
	env := testEnv(t)
	if code := cmdHolder(context.Background(), []string{"auto-renew", "status", "--data-dir", dataDir}, env); code != 0 {
		t.Fatalf("holder auto-renew status: %d", code)
	}
	if out := env.Stdout.(*syncBuffer).String(); !strings.Contains(out, "未开启（默认）") {
		t.Fatalf("应分派到 auto-renew: %q", out)
	}
	env = testEnv(t)
	holderUsage(env)
	usage := env.Stdout.(*syncBuffer).String()
	for _, want := range []string{"auto-renew", "--idle-minutes", "--drain-minutes"} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage 应提到 %q", want)
		}
	}
}
