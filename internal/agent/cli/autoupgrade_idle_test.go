//go:build !windows

package cli

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 空闲升级（#335 M2）在命令行这一侧：
//   - 静默模式默认就是「等主机空闲再升级」，不带任何选项的 enable 也是如此，而且不把默认值写进文件
//     （旧版本程序写的文件、以及将来默认值的调整，都与「所有者没有明说」保持一致）；
//   - --idle off 回到只看时间段的旧行为；--idle-minutes / --max-defer-days 调整时长与顺延期限；
//   - 这三个选项只用于 enable --mode silent，不合规的值整个命令被拒绝、什么都不写；
//   - status 把设置与最近一轮的等待原因讲清楚。

func TestAutoUpgradeSilentEnableIsIdleByDefaultWithoutWritingTheDefault(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	dataDir := t.TempDir()
	res, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{testReleaseKey(1)}}, dataDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Idle || res.IdleFor != 10*time.Minute || res.MaxDefer != 7*24*time.Hour {
		t.Fatalf("默认应是开启空闲升级、连续空闲 10 分钟、最长顺延 7 天: %+v", res)
	}
	cfg, ok := agent.ReadAutoUpgrade(dataDir)
	if !ok || cfg.Idle != nil || cfg.IdleMinutes != 0 || cfg.MaxDeferDays != 0 {
		t.Fatalf("没有明说的设置不该写进文件: ok=%v %+v", ok, cfg)
	}
	data, err := os.ReadFile(agent.AutoUpgradePath(dataDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"idle", "idle_minutes", "max_defer_days"} {
		if strings.Contains(string(data), `"`+field+`"`) {
			t.Errorf("同意文件里不该出现 %q: %s", field, data)
		}
	}
	if set, _ := agent.ReadAutoSettings(dataDir); !set.Idle || set.IdleFor != 10*time.Minute || set.Problem != "" {
		t.Fatalf("Agent 读到的设置应与命令一致: %+v", set)
	}

	// --idle on 就是默认：同样不写。
	if _, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{testReleaseKey(1)}, Idle: "on"}, dataDir, false); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := agent.ReadAutoUpgrade(dataDir); cfg.Idle != nil {
		t.Fatalf("--idle on 是默认，不该写进文件: %+v", cfg)
	}
}

func TestAutoUpgradeSilentEnableWritesTheIdleOptions(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	key := testReleaseKey(1)

	t.Run("自定义时长与期限", func(t *testing.T) {
		dataDir := t.TempDir()
		res, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{
			Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{key}, Window: "02:00-05:00", IdleMinutes: 30, MaxDeferDays: 3,
		}, dataDir, false)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Idle || res.IdleFor != 30*time.Minute || res.MaxDefer != 3*24*time.Hour || res.Window != "02:00-05:00" {
			t.Fatalf("结果应反映自定义值（时间段保持不变）: %+v", res)
		}
		set, _ := agent.ReadAutoSettings(dataDir)
		if !set.Idle || set.IdleFor != 30*time.Minute || set.MaxDefer != 3*24*time.Hour || set.WindowText != "02:00-05:00" {
			t.Fatalf("Agent 读到的设置: %+v", set)
		}
	})

	t.Run("关闭", func(t *testing.T) {
		dataDir := t.TempDir()
		res, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{key}, Idle: "off"}, dataDir, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Idle {
			t.Fatalf("应已关闭: %+v", res)
		}
		cfg, _ := agent.ReadAutoUpgrade(dataDir)
		if cfg.Idle == nil || *cfg.Idle {
			t.Fatalf("明确关闭要写进文件（false），否则等于没关: %+v", cfg)
		}
		if set, _ := agent.ReadAutoSettings(dataDir); set.Idle {
			t.Fatalf("Agent 应读到「不看主机忙不忙」: %+v", set)
		}
	})

	t.Run("大小写与空白不影响", func(t *testing.T) {
		dataDir := t.TempDir()
		if _, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{key}, Idle: " OFF "}, dataDir, false); err != nil {
			t.Fatal(err)
		}
		if set, _ := agent.ReadAutoSettings(dataDir); set.Idle {
			t.Fatal("OFF 应当等于 off")
		}
	})

	t.Run("重新 enable 就是重新表态", func(t *testing.T) {
		// enable 写的是完整的同意，不是在旧文件上改一项：不带 --idle off 重新 enable，就回到默认（开启）。
		dataDir := t.TempDir()
		off := autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{key}, Idle: "off"}
		if _, err := doAutoUpgradeWith(h.sys, "enable", off, dataDir, false); err != nil {
			t.Fatal(err)
		}
		off.Idle = ""
		res, err := doAutoUpgradeWith(h.sys, "enable", off, dataDir, false)
		if err != nil || !res.Idle {
			t.Fatalf("重新 enable 不带 --idle off 应回到默认开启: %+v %v", res, err)
		}
	})
}

func TestAutoUpgradeEnableRejectsBadIdleOptions(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	key := testReleaseKey(1)
	cases := map[string]struct {
		opts autoUpgradeOpts
		want string // 错误里应出现的片段
	}{
		"--idle 不是 on 或 off":       {autoUpgradeOpts{Mode: "silent", TrustKeys: []string{key}, Idle: "maybe"}, "--idle 应为 on 或 off"},
		"关闭时又给了时长":                 {autoUpgradeOpts{Mode: "silent", TrustKeys: []string{key}, Idle: "off", IdleMinutes: 5}, "--idle off"},
		"关闭时又给了顺延期限":               {autoUpgradeOpts{Mode: "silent", TrustKeys: []string{key}, Idle: "off", MaxDeferDays: 2}, "--idle off"},
		"空闲时长为负":                   {autoUpgradeOpts{Mode: "silent", TrustKeys: []string{key}, IdleMinutes: -3}, "空闲时长"},
		"空闲时长超过一天":                 {autoUpgradeOpts{Mode: "silent", TrustKeys: []string{key}, IdleMinutes: 1441}, "空闲时长"},
		"顺延天数为负":                   {autoUpgradeOpts{Mode: "silent", TrustKeys: []string{key}, MaxDeferDays: -1}, "最长顺延天数"},
		"顺延天数超过上限":                 {autoUpgradeOpts{Mode: "silent", TrustKeys: []string{key}, MaxDeferDays: 91}, "最长顺延天数"},
		"提示模式不接受 --idle":           {autoUpgradeOpts{Mode: "notify", Idle: "off"}, "只用于 --mode silent"},
		"提示模式不接受 --idle-minutes":   {autoUpgradeOpts{Mode: "notify", IdleMinutes: 5}, "只用于 --mode silent"},
		"提示模式不接受 --max-defer-days": {autoUpgradeOpts{Mode: "notify", MaxDeferDays: 5}, "只用于 --mode silent"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			_, err := doAutoUpgradeWith(h.sys, "enable", c.opts, dataDir, false)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("应被拒绝并说明原因（含 %q），得到 %v", c.want, err)
			}
			if _, statErr := os.Stat(agent.AutoUpgradePath(dataDir)); statErr == nil {
				t.Fatal("被拒绝的参数不应写同意文件")
			}
		})
	}
}

func TestAutoUpgradeIdleFlagsAreOnlyForEnable(t *testing.T) {
	dataDir := t.TempDir()
	for _, args := range [][]string{
		{"status", "--idle", "off", "--data-dir", dataDir},
		{"status", "--idle-minutes", "5", "--data-dir", dataDir},
		{"status", "--max-defer-days", "3", "--data-dir", dataDir},
		{"disable", "--idle", "on", "--data-dir", dataDir},
		{"disable", "--idle-minutes", "5", "--data-dir", dataDir},
		{"keys", "--max-defer-days", "3"},
		{"--idle-minutes", "x", "--data-dir", dataDir}, // 不是整数：flag 解析就失败
	} {
		env := testEnv(t)
		if code := cmdAutoUpgrade(context.Background(), args, env); code != 2 {
			t.Errorf("%v 应以用法错误（2）退出，得到 %d", args, code)
		}
	}
	if _, err := os.Stat(agent.AutoUpgradePath(dataDir)); err == nil {
		t.Fatal("这些命令都不应写同意文件")
	}
}

func TestAutoUpgradeStatusExplainsTheIdleUpgrade(t *testing.T) {
	h, _ := installedHost(t, "linux", 0, common{})
	key := testReleaseKey(1)
	status := func(dataDir string) string {
		env := testEnv(t)
		if code := cmdAutoUpgrade(context.Background(), []string{"status", "--data-dir", dataDir}, env); code != 0 {
			t.Fatalf("status 应成功: %d %s", code, env.Stderr.(*syncBuffer).String())
		}
		return env.Stdout.(*syncBuffer).String()
	}
	mustContain := func(out string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("status 里应有 %q:\n%s", want, out)
			}
		}
	}

	t.Run("默认", func(t *testing.T) {
		dataDir := t.TempDir()
		if _, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{key}}, dataDir, false); err != nil {
			t.Fatal(err)
		}
		mustContain(status(dataDir),
			"空闲升级: 开启（默认）：主机连续空闲满 10 分钟才开始升级",
			"有模型命令在运行", "有人在看终端或刚操作过", "最长顺延 7 天，之后只提示、绝不强行升级")
	})

	t.Run("自定义", func(t *testing.T) {
		dataDir := t.TempDir()
		if _, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{key}, IdleMinutes: 45, MaxDeferDays: 2}, dataDir, false); err != nil {
			t.Fatal(err)
		}
		mustContain(status(dataDir), "连续空闲满 45 分钟", "最长顺延 2 天")
	})

	t.Run("关闭", func(t *testing.T) {
		dataDir := t.TempDir()
		if _, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{key}, Idle: "off"}, dataDir, false); err != nil {
			t.Fatal(err)
		}
		out := status(dataDir)
		mustContain(out, "空闲升级: 关闭（只看时间段，不管主机忙不忙")
		if strings.Contains(out, "空闲升级: 开启") {
			t.Errorf("关闭时不该说开启:\n%s", out)
		}
	})

	t.Run("提示模式没有空闲升级这一行", func(t *testing.T) {
		dataDir := t.TempDir()
		if _, err := doAutoUpgrade(h.sys, "enable", termproto.AutoUpgradeNotify, dataDir, false); err != nil {
			t.Fatal(err)
		}
		if out := status(dataDir); strings.Contains(out, "空闲升级") {
			t.Errorf("提示模式不下载、不升级，不该谈空闲升级:\n%s", out)
		}
	})

	t.Run("等空闲的原因会展示出来", func(t *testing.T) {
		dataDir := t.TempDir()
		if _, err := doAutoUpgradeWith(h.sys, "enable", autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{key}}, dataDir, false); err != nil {
			t.Fatal(err)
		}
		const detail = "新版本 v2.3.0 暂缓升级：有 1 个会话此刻有人在看；等主机连续空闲满 10 分钟才开始，每 5 分钟复查一次（最长顺延 7 天，之后只提示、不强行升级）"
		if err := agent.WriteAutoCheckNote(dataDir, agent.AutoCheckNote{
			At: 1_800_000_000, Status: termproto.AutoOfferAvailable, Latest: "v2.3.0", Current: "v2.2.0",
			Install: "waiting_idle", Detail: detail,
		}); err != nil {
			t.Fatal(err)
		}
		mustContain(status(dataDir), "静默升级: "+detail)

		// 顺延到期后的记录同样能读出来（旧版本程序不认识这个取值时会丢掉它，新程序必须认识）。
		if err := agent.WriteAutoCheckNote(dataDir, agent.AutoCheckNote{
			At: 1_800_000_000, Status: termproto.AutoOfferAvailable, Latest: "v2.3.0", Current: "v2.2.0",
			Install: "idle_expired", Detail: "新版本 v2.3.0 为等主机空闲已经顺延了 7 天以上，静默升级不再为它等下去，也不会强行升级",
		}); err != nil {
			t.Fatal(err)
		}
		mustContain(status(dataDir), "静默升级: 新版本 v2.3.0 为等主机空闲已经顺延了 7 天以上")
	})
}

func TestAutoUpgradeEnableSummaryMentionsTheIdleUpgrade(t *testing.T) {
	res := autoUpgradeResult{
		Mode: termproto.AutoUpgradeSilent, FilePath: "/x/auto-upgrade.json", Window: "",
		Idle: true, IdleFor: 10 * time.Minute, MaxDefer: 7 * 24 * time.Hour,
	}
	env := testEnv(t)
	printAutoUpgradeEnabled(env, res)
	out := env.Stdout.(*syncBuffer).String()
	for _, want := range []string{"空闲升级: 开启（默认）", "并且主机空闲时向 Hub 请求下载"} {
		if !strings.Contains(out, want) {
			t.Errorf("enable 的说明里应有 %q:\n%s", want, out)
		}
	}
	res.Idle = false
	env = testEnv(t)
	printAutoUpgradeEnabled(env, res)
	if out := env.Stdout.(*syncBuffer).String(); !strings.Contains(out, "空闲升级: 关闭") {
		t.Errorf("关闭时应如实说明:\n%s", out)
	}
}
