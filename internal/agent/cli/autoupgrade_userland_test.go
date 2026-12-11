//go:build !windows

package cli

// 用户态看护（没有 systemd 的 Linux，比如 Android 上的 proot）的「自动升级」（#359 第二期 B1 + A4）：
//   - 闸门 userlandAutoUpgradeStage（默认 off；notify 只放开「只提示」；on 再放开静默），与 Web 一键升级的闸门各管各的；
//   - Agent 一侧再按闸门压制本机同意文件里的模式，同意文件被手工写成静默也不会越过闸门；
//   - 开启前确认看护在运行、亮着升级器能力（否则只是写了一份没人读的同意文件）；
//   - supervise status 说出「看护比当前程序旧」，并给出只动 Agent 看护的命令（不带选项的 stop 会连会话守护一起停）。

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// setUserlandAutoStage 设置用户态看护自动升级的闸门，用例结束时恢复。
func setUserlandAutoStage(t *testing.T, v string) {
	t.Helper()
	restore := userlandAutoUpgradeStage
	t.Cleanup(func() { userlandAutoUpgradeStage = restore })
	userlandAutoUpgradeStage = v
}

func TestUserlandAutoStageDefaultsToOffAndTreatsUnknownValuesAsOff(t *testing.T) {
	// 默认关闭：把默认值改成非 off 是单独的一次提交，要有真机验证与所有者批准；这条测试是那次提交必须同时改的提醒。
	if userlandAutoUpgradeStage != userlandAutoStageOff {
		t.Fatalf("自动升级闸门的默认值必须是 off，实际 %q", userlandAutoUpgradeStage)
	}
	for _, tc := range []struct{ in, want string }{
		{"off", "off"}, {"notify", "notify"}, {"on", "on"},
		// 写错一个字母不能放开静默升级：不认识的取值一律按关闭处理。
		{"", "off"}, {"ON", "off"}, {"Notify", "off"}, {" on", "off"}, {"true", "off"}, {"silent", "off"}, {"bogus", "off"},
	} {
		setUserlandAutoStage(t, tc.in)
		if got := userlandAutoStage(); got != tc.want {
			t.Errorf("闸门取值 %q 应归一成 %q，实际 %q", tc.in, tc.want, got)
		}
	}
}

func TestUserlandAutoPlatformErrorFollowsTheGate(t *testing.T) {
	for _, tc := range []struct {
		stage, mode string
		want        error // nil 表示允许
	}{
		{"off", "", errUserlandNoAuto}, {"off", termproto.AutoUpgradeNotify, errUserlandNoAuto}, {"off", termproto.AutoUpgradeSilent, errUserlandNoAuto},
		{"notify", "", nil}, {"notify", termproto.AutoUpgradeNotify, nil}, {"notify", termproto.AutoUpgradeSilent, errUserlandNoSilent},
		{"on", "", nil}, {"on", termproto.AutoUpgradeNotify, nil}, {"on", termproto.AutoUpgradeSilent, nil},
		{"bogus", termproto.AutoUpgradeSilent, errUserlandNoAuto},
	} {
		setUserlandAutoStage(t, tc.stage)
		got := userlandAutoPlatformError(tc.mode)
		if tc.want == nil {
			if got != nil {
				t.Errorf("闸门 %q + 模式 %q 应允许，得到 %v", tc.stage, tc.mode, got)
			}
			continue
		}
		if !errors.Is(got, tc.want) {
			t.Errorf("闸门 %q + 模式 %q 应是 %v，得到 %v", tc.stage, tc.mode, tc.want, got)
			continue
		}
		// 这些都是平台限制（不是临时故障）：install 据此只提示、不算安装失败。
		if !isPlatformNoSelf(got) {
			t.Errorf("闸门 %q + 模式 %q 的拒绝应属于平台限制: %v", tc.stage, tc.mode, got)
		}
	}
	// 只提示闸门对静默的说明要指出做法，别让人以为是暂时的开关问题。
	setUserlandAutoStage(t, "notify")
	for _, want := range []string{"只提示", "--mode notify", "web-upgrade on", "relaymesh-agent upgrade"} {
		if !strings.Contains(errUserlandNoSilent.Error(), want) {
			t.Errorf("静默被拒的说明里应有 %q: %v", want, errUserlandNoSilent)
		}
	}
}

func TestUserlandClampAutoModeKeepsTheOwnersFileInsideTheGate(t *testing.T) {
	const off, notify, silent = termproto.AutoUpgradeOff, termproto.AutoUpgradeNotify, termproto.AutoUpgradeSilent
	for _, tc := range []struct{ stage, file, want string }{
		{"off", off, off}, {"off", notify, off}, {"off", silent, off},
		{"notify", off, off}, {"notify", notify, notify}, {"notify", silent, notify},
		{"on", off, off}, {"on", notify, notify}, {"on", silent, silent},
		{"bogus", silent, off}, // 取值写错：按关闭
	} {
		setUserlandAutoStage(t, tc.stage)
		if got := userlandClampAutoMode(tc.file); got != tc.want {
			t.Errorf("闸门 %q + 同意文件 %q：应压成 %q，实际 %q", tc.stage, tc.file, tc.want, got)
		}
	}
}

func TestUserlandSelfUpgraderDeclaresAutoUpgradeOnlyAsFarAsTheAutoGateAllows(t *testing.T) {
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		dataDir := r.cfg.dataDir
		// 命令行不会写出「闸门之外」的组合，但同意文件是一个普通文件，所有者（或别的程序）可以手工写成静默。
		if err := agent.WriteAutoUpgrade(dataDir, agent.AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent}); err != nil {
			t.Fatal(err)
		}

		setUserlandAutoStage(t, "off")
		su := r.mustUpgrader()
		if su.AutoMode != nil || su.AutoSettings != nil || su.AutoAttempts != nil || su.AutoAttempted != nil || su.AutoChecked != nil {
			t.Fatal("自动升级闸门关着时不该声明自动升级能力：Web 上应显示「没有声明能力」，而不是一个按下去只会被拒绝的「支持」")
		}
		// Web 一键升级不受影响：它有自己的闸门。
		if su.Handoff == nil || su.Allowed == nil {
			t.Fatal("自动升级的闸门不能影响 Web 一键升级的能力")
		}

		setUserlandAutoStage(t, "notify")
		su = r.mustUpgrader()
		if su.AutoMode == nil {
			t.Fatal("只提示闸门打开后应声明自动升级能力")
		}
		if got := su.AutoMode(); got != termproto.AutoUpgradeNotify {
			t.Fatalf("同意文件是静默、闸门只放开只提示：Agent 声明与执行的都该是 notify，实际 %q", got)
		}
		// 同意文件里的模式是现读的：所有者改回 notify / 收回之后立刻跟着变。
		if err := agent.WriteAutoUpgrade(dataDir, agent.AutoUpgradeConfig{Mode: termproto.AutoUpgradeNotify}); err != nil {
			t.Fatal(err)
		}
		if got := su.AutoMode(); got != termproto.AutoUpgradeNotify {
			t.Fatalf("同意文件改成 notify 之后应是 notify，实际 %q", got)
		}
		if err := agent.RemoveAutoUpgrade(dataDir); err != nil {
			t.Fatal(err)
		}
		if got := su.AutoMode(); got != termproto.AutoUpgradeOff {
			t.Fatalf("收回同意之后应是 off，实际 %q", got)
		}

		if err := agent.WriteAutoUpgrade(dataDir, agent.AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent}); err != nil {
			t.Fatal(err)
		}
		setUserlandAutoStage(t, "on")
		su = r.mustUpgrader()
		if got := su.AutoMode(); got != termproto.AutoUpgradeSilent {
			t.Fatalf("闸门完全打开时静默照常生效，实际 %q", got)
		}
		// 这一期不给用户态看护 Hub 远程设置模式的通道（模式只能在主机上、由所有者设置）。
		if su.AutoRemote != nil {
			t.Fatal("用户态看护不提供远程设置模式的通道")
		}
	})
}

func TestAutoUpgradeEnableOnUserlandNeedsBothGatesAndAReadySupervisor(t *testing.T) {
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		dataDir := r.cfg.dataDir
		enable := func(opts autoUpgradeOpts) (autoUpgradeResult, error) {
			return doAutoUpgradeWith(r.h.sys, "enable", opts, dataDir, r.user)
		}
		wantNoFile := func(what string) {
			t.Helper()
			if _, err := os.Stat(agent.AutoUpgradePath(dataDir)); err == nil {
				t.Fatalf("%s：被拒绝时不应写同意文件（否则会造成「以为开了」的错觉）", what)
			}
		}
		notify := autoUpgradeOpts{Mode: termproto.AutoUpgradeNotify}
		silent := autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent, TrustKeys: []string{testReleaseKey(1)}}

		setUserlandAutoStage(t, "off")
		if _, err := enable(notify); !errors.Is(err, errUserlandNoAuto) {
			t.Fatalf("自动升级闸门关着（默认）：与第一期一致，应是「暂不支持自动升级」: %v", err)
		}
		wantNoFile("闸门关着")
		if len(r.seam.readyCalls) != 0 {
			t.Fatal("平台限制排在一切之前：闸门关着时不该去问看护")
		}

		setUserlandAutoStage(t, "notify")
		if _, err := enable(silent); !errors.Is(err, errUserlandNoSilent) || !isPlatformNoSelf(err) {
			t.Fatalf("只提示闸门：静默应被拒绝并说明: %v", err)
		}
		// 平台限制排在配置检查之前：没带公钥的静默请求也先说「平台只支持只提示」，别让人先去补公钥、补完才发现永远用不了。
		if _, err := enable(autoUpgradeOpts{Mode: termproto.AutoUpgradeSilent}); !errors.Is(err, errUserlandNoSilent) {
			t.Fatalf("平台限制应排在配置检查之前: %v", err)
		}
		wantNoFile("只提示闸门下的静默")
		if len(r.seam.readyCalls) != 0 {
			t.Fatal("静默被平台拒绝时不该去问看护")
		}

		// 看护的状态决定能不能开：没在运行 / 旧版本 / 无法确认，都不写同意文件，并如实说出缺什么。
		for _, tc := range []struct {
			name  string
			ready error
			want  func(error) bool
		}{
			{"看护没在运行", supervise.ErrNotRunning, func(err error) bool { return errors.Is(err, errUserlandSupDown) }},
			{"看护是旧版本", supervise.ErrNoUpdaterCap, func(err error) bool { return errors.Is(err, errUserlandSupOld) }},
			{"无法确认", errors.New("boom"), func(err error) bool { return strings.Contains(err.Error(), "无法确认看护") }},
		} {
			r.seam.readyErr = tc.ready
			_, err := enable(notify)
			if err == nil || !tc.want(err) {
				t.Fatalf("%s：应说明原因，实际 %v", tc.name, err)
			}
			if isPlatformNoSelf(err) {
				t.Fatalf("%s：这是眼下的状态而不是平台限制，不该被当成「永远不支持」: %v", tc.name, err)
			}
			wantNoFile(tc.name)
		}

		r.seam.readyErr = nil
		res, err := enable(notify)
		if err != nil || res.Mode != termproto.AutoUpgradeNotify {
			t.Fatalf("两道闸门打开、看护就绪：应能开启提示模式: %+v %v", res, err)
		}
		last := r.seam.readyCalls[len(r.seam.readyCalls)-1]
		if last.ref != r.ref || last.ppid != 0 {
			t.Fatalf("自查对象 = %+v，应是这个安装位置的 Agent 看护且不限定父进程", last)
		}
		if got := agent.AutoUpgradeMode(dataDir); got != termproto.AutoUpgradeNotify {
			t.Fatalf("同意文件应是 notify，实际 %q", got)
		}

		// 闸门只开到只提示：把同意文件手工写成静默也一样被 Agent 压住（见上一个测试）；命令行本身也不会写出静默。
		if _, err := enable(silent); !errors.Is(err, errUserlandNoSilent) {
			t.Fatalf("已经开着提示模式时再开静默仍应被拒绝: %v", err)
		}
		if got := agent.AutoUpgradeMode(dataDir); got != termproto.AutoUpgradeNotify {
			t.Fatalf("被拒绝的静默不该改动已有的同意，实际 %q", got)
		}

		setUserlandAutoStage(t, "on")
		if res, err := enable(silent); err != nil || res.Mode != termproto.AutoUpgradeSilent {
			t.Fatalf("闸门完全打开：静默可以开启: %+v %v", res, err)
		}

		// 自动升级再开，也不能越过 Web 一键升级的闸门（两道都开才生效）。
		setUserlandGate(t, "off")
		if _, err := enable(notify); !errors.Is(err, errUserlandNoSelf) {
			t.Fatalf("Web 一键升级的闸门关着时，自动升级不该能开: %v", err)
		}
	})
}

func TestAutoUpgradeStatusOnUserlandSaysWhatIsMissing(t *testing.T) {
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		dataDir := r.cfg.dataDir
		status := func() (autoUpgradeResult, string) {
			t.Helper()
			res, err := doAutoUpgradeWith(r.h.sys, "status", autoUpgradeOpts{}, dataDir, r.user)
			if err != nil {
				t.Fatal(err)
			}
			env := testEnv(t)
			printAutoUpgradeStatus(env, r.h.sys, res, dataDir)
			return res, out(env)
		}

		// 闸门关着（默认）：平台不支持，说明沿用第一期（并且与有没有同意文件无关）。
		setUserlandAutoStage(t, "off")
		res, text := status()
		if !strings.Contains(res.Unsupported, "暂不支持自动升级") || !strings.Contains(text, "暂不支持自动升级") || res.NotReady != "" {
			t.Fatalf("闸门关着：应说暂不支持，实际 %+v\n%s", res, text)
		}

		setUserlandAutoStage(t, "notify")
		// 没有同意、看护没在运行：说清眼下还不能开，以及怎么补。
		r.seam.readyErr = supervise.ErrNotRunning
		res, text = status()
		if res.Capable || res.Unsupported != "" || !strings.Contains(res.NotReady, "supervise up") || !strings.Contains(text, "现在还不能开启自动升级") {
			t.Fatalf("看护没在运行：应说眼下不能开并指出 supervise up，实际 %+v\n%s", res, text)
		}
		if strings.Contains(text, "auto-upgrade enable --mode notify") {
			t.Fatalf("还不能开的时候不该同时教人执行 enable:\n%s", text)
		}
		// 看护就绪：回到平时的说明，教人开启提示模式。
		r.seam.readyErr = nil
		res, text = status()
		if !res.Capable || res.NotReady != "" || !strings.Contains(text, "auto-upgrade enable --mode notify") {
			t.Fatalf("看护就绪：应教人开启提示模式，实际 %+v\n%s", res, text)
		}

		// 同意文件被手工写成静默、闸门只放开只提示：status 必须说「不会生效」，别让所有者以为在静默升级。
		if err := agent.WriteAutoUpgrade(dataDir, agent.AutoUpgradeConfig{Mode: termproto.AutoUpgradeSilent}); err != nil {
			t.Fatal(err)
		}
		res, text = status()
		if !strings.Contains(res.Unsupported, "只支持「只提示」") || !strings.Contains(text, "这个设置不会生效") {
			t.Fatalf("静默超出闸门：应说明不会生效，实际 %+v\n%s", res, text)
		}
		// 提示模式在闸门之内：正常展示，不报「不会生效」。
		if err := agent.WriteAutoUpgrade(dataDir, agent.AutoUpgradeConfig{Mode: termproto.AutoUpgradeNotify}); err != nil {
			t.Fatal(err)
		}
		res, text = status()
		if res.Unsupported != "" || strings.Contains(text, "不会生效") || !strings.Contains(text, "自动升级: 已开启 · 提示模式") {
			t.Fatalf("提示模式在闸门之内：不该说不会生效，实际 %+v\n%s", res, text)
		}
		// 有同意但看护没在运行（比如被停了）：暂时不会生效，说清缺什么。
		r.seam.readyErr = supervise.ErrNoUpdaterCap
		res, text = status()
		if !strings.Contains(res.NotReady, "旧版本") || !strings.Contains(text, "暂时不会生效") {
			t.Fatalf("有同意但看护是旧版本：应说暂时不会生效，实际 %+v\n%s", res, text)
		}
	})
}

func TestUserlandInstallFooterMentionsTheAutoUpgradeGate(t *testing.T) {
	h, _ := newUserlandHost(t, 0)
	res := installResult{BinPath: ulSystemBin, DataDir: "/data/agent"}
	footer := func() string {
		env := testEnv(t)
		(userlandMgr{}).installFooter(env, res, h.sys.userlandSystemScope())
		return out(env)
	}
	setUserlandGate(t, posixSelfUpgradeStageOn)

	setUserlandAutoStage(t, "off")
	if text := footer(); !strings.Contains(text, "），暂不支持自动升级；也可以手动运行") {
		t.Fatalf("自动升级闸门关着时页脚应与第一期逐字一致:\n%s", text)
	}
	setUserlandAutoStage(t, "notify")
	text := footer()
	for _, want := range []string{"自动升级目前只支持「只提示」模式", ulSystemBin + " auto-upgrade enable --mode notify", "静默升级暂不支持"} {
		if !strings.Contains(text, want) {
			t.Errorf("只提示闸门：页脚应有 %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "暂不支持自动升级") {
		t.Fatalf("只提示闸门：不该再说暂不支持自动升级:\n%s", text)
	}
	setUserlandAutoStage(t, "on")
	if text := footer(); !strings.Contains(text, "自动升级可用") || !strings.Contains(text, "--mode silent") || strings.Contains(text, "暂不支持自动升级") {
		t.Fatalf("闸门完全打开：页脚应说自动升级可用:\n%s", text)
	}
}

// ---------- A4：supervise status 说出「看护比当前程序旧」 ----------

func TestProgramVersionTagIsEmptyWhenTheProgramDoesNotKnowItsVersion(t *testing.T) {
	for _, tc := range []struct {
		version, rev, want string
	}{
		{"v2.2.0", "d1f2c1357e84", "v2.2.0 (rev d1f2c1357e84)"},
		{"v2.2.0", "", "v2.2.0"},
		{"  v2.2.0 ", " ab12 ", "v2.2.0 (rev ab12)"},
		{"", "d1f2c1357e84", ""}, // 不知道版本：写不出可比较的记录，也不会乱提示
		{"", "", ""},
	} {
		env := testEnv(t)
		env.Version, env.Rev = tc.version, tc.rev
		if got := programVersionTag(env); got != tc.want {
			t.Errorf("版本 %q + 指纹 %q：应是 %q，实际 %q", tc.version, tc.rev, tc.want, got)
		}
	}
}

func TestSuperviseStatusSaysWhenTheSupervisorIsOlderThanTheProgram(t *testing.T) {
	agentRef := supervise.Ref{Name: supervise.NameAgent, StateDir: "/var/lib/rm/supervise"}
	holderRef := supervise.Ref{Name: supervise.NameHolder, StateDir: "/var/lib/rm/supervise"}
	envAt := func(version, rev string) Env {
		env := testEnv(t)
		env.Version, env.Rev = version, rev
		return env
	}
	describe := func(env Env, tg superviseTarget, ver string) string {
		reportSuperviseStale(env, tg, supervise.Status{Running: true, ChildAlive: true, State: supervise.State{Version: ver}})
		return out(env)
	}
	agentWithManifest := superviseTarget{ref: agentRef, manifest: "/etc/rm/agent.supervise.json"}
	holderWithManifest := superviseTarget{ref: holderRef, manifest: "/etc/rm/holder.supervise.json"}

	t.Run("看护与程序同一版本：什么都不说", func(t *testing.T) {
		if text := describe(envAt("v2.2.0", "aaa"), agentWithManifest, "v2.2.0 (rev aaa)"); text != "" {
			t.Fatalf("同版本不该提示: %q", text)
		}
	})
	t.Run("当前程序不知道自己的版本：不提示", func(t *testing.T) {
		if text := describe(envAt("", ""), agentWithManifest, "v2.1.0"); text != "" {
			t.Fatalf("没有可比的版本不该提示: %q", text)
		}
	})
	t.Run("Agent 的看护比程序旧：说出两个版本，并给出只动 Agent 看护的两条命令", func(t *testing.T) {
		text := describe(envAt("v2.2.0", "bbb"), agentWithManifest, "v2.1.0 (rev aaa)")
		for _, want := range []string{
			"看护程序: v2.1.0 (rev aaa)；当前程序是 v2.2.0 (rev bbb)",
			"不换也不影响 Agent 的运行",
			"relaymesh-agent supervise stop --name agent --state-dir /var/lib/rm/supervise",
			"relaymesh-agent supervise up --manifest /etc/rm/agent.supervise.json",
			"会话守护与里面的终端会话不受影响",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("应有 %q:\n%s", want, text)
			}
		}
		// 命令要各占一行、放在整句话的最后（照抄就能执行）。
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		if n := len(lines); n < 3 || !strings.HasPrefix(lines[n-2], "    relaymesh-agent supervise stop ") || !strings.HasPrefix(lines[n-1], "    relaymesh-agent supervise up ") {
			t.Errorf("两条命令应缩进、各占一行并在最后:\n%s", text)
		}
		// 不能教不带选项的 stop：它会连会话守护一起停。文字里出现的每一处 supervise stop 都必须带着 --name。
		for _, rest := range strings.Split(text, "supervise stop")[1:] {
			if !strings.HasPrefix(rest, " --name ") {
				t.Errorf("不该教不带选项的 supervise stop:\n%s", text)
			}
		}
	})
	t.Run("状态文件里没有版本（比这个功能还早的看护）也算旧", func(t *testing.T) {
		text := describe(envAt("v2.2.0", "bbb"), agentWithManifest, "")
		if !strings.Contains(text, "看护程序: 没有记录版本（比这个功能还早）；当前程序是 v2.2.0 (rev bbb)") {
			t.Fatalf("没有记录版本应如实说: %q", text)
		}
	})
	t.Run("会话守护的看护：先讲清换它会结束终端会话，再给命令", func(t *testing.T) {
		text := describe(envAt("v2.2.0", "bbb"), holderWithManifest, "v2.1.0 (rev aaa)")
		for _, want := range []string{"终端会话会随之结束", "挑没有会话的时候", "supervise stop --name holder --state-dir /var/lib/rm/supervise", "supervise up --manifest /etc/rm/holder.supervise.json"} {
			if !strings.Contains(text, want) {
				t.Errorf("应有 %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "不影响 Agent 的运行") {
			t.Errorf("会话守护的提示不该套用 Agent 的说法:\n%s", text)
		}
	})
	t.Run("没有清单的目标（用 --name 指定）：不编造 up 的命令", func(t *testing.T) {
		text := describe(envAt("v2.2.0", "bbb"), superviseTarget{ref: agentRef}, "v2.1.0")
		if strings.Contains(text, "supervise up --manifest /") || strings.Contains(text, "supervise stop --name") {
			t.Fatalf("没有清单就不该给出具体命令:\n%s", text)
		}
		if !strings.Contains(text, "不带选项的") || !strings.Contains(text, "会话守护一起停") {
			t.Fatalf("仍要提醒不带选项的 stop 会连会话守护一起停:\n%s", text)
		}
	})
}

func TestSuperviseStatusUpdaterHintOnlyMovesTheAgentSupervisor(t *testing.T) {
	setUserlandGate(t, posixSelfUpgradeStageOn)
	target := superviseTarget{
		ref:      supervise.Ref{Name: supervise.NameAgent, StateDir: "/var/lib/rm/supervise"},
		manifest: "/etc/rm/agent.supervise.json",
	}
	env := testEnv(t)
	reportSuperviseUpdater(env, target, supervise.Status{Running: true, ChildAlive: true})
	text := out(env)
	for _, want := range []string{
		"旧版本", "supervise stop --name agent --state-dir /var/lib/rm/supervise", "supervise up --manifest /etc/rm/agent.supervise.json", "会话守护与里面的终端会话不受影响",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("升级器通道的说明里应有 %q:\n%s", want, text)
		}
	}
}
