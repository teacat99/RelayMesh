package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

// 看护接力（#359 第二期 A2）在 CLI 一侧的部分：闸门、新看护的命令行、接力前自检（selfcheck 的新字段与调用方的判断）、
// 以及 supervise status 对「会接力的看护」的说明。接力本身（锁、管道、信号、失败回退）由 supervise 包用真实进程测试，
// 整条链路由 scripts/e2e-terminal/userland-updater-sandbox.sh 用真实二进制与真实 Hub 验收。

func setRefreshGate(t *testing.T, v string) {
	t.Helper()
	restore := userlandRefreshStage
	t.Cleanup(func() { userlandRefreshStage = restore })
	userlandRefreshStage = v
}

func TestRefreshGateIsOffByDefault(t *testing.T) {
	// 默认值改成 on 必须是另一次有意识的提交（要有真机验证与所有者批准）：这个测试钉住「出厂是关的」。
	if userlandRefreshStage != userlandRefreshStageOff {
		t.Fatalf("看护接力的闸门默认必须是 off，实际 %q", userlandRefreshStage)
	}
	if h := superviseRefreshHooks(); h != nil {
		t.Fatalf("闸门关着不该给看护任何接力钩子：%+v", h)
	}
}

func TestSuperviseRefreshHooksFollowTheGate(t *testing.T) {
	for _, tc := range []struct {
		stage string
		on    bool
	}{
		{userlandRefreshStageOff, false},
		{userlandRefreshStageOn, true},
		{"off", false}, // 构建参数（-ldflags -X）里写的就是这两个字面值：常量的取值一改，构建参数就不灵了
		{"on", true},
		{"", false},
		{"ON", false},     // 不认识的取值一律按关闭处理：宁可不开
		{"notify", false}, // 这个闸门只有 off / on
		{"true", false},
	} {
		setRefreshGate(t, tc.stage)
		h := superviseRefreshHooks()
		if (h != nil) != tc.on {
			t.Errorf("闸门 %q：钩子 %v，期望开=%v", tc.stage, h != nil, tc.on)
		}
		if h != nil && (h.Argv == nil || h.Check == nil) {
			t.Errorf("闸门 %q：钩子必须两个函数都给：%+v", tc.stage, h)
		}
	}
}

func TestUserlandRefreshArgvIsDerivedFromTheManifestOnly(t *testing.T) {
	skipOnWindows(t, "清单里写的是 POSIX 绝对路径；看护接力只在 Linux 上用")
	mf := func(name string, argv ...string) supervise.Manifest {
		return supervise.Manifest{Version: supervise.ManifestVersion, Name: name, Argv: argv, StateDir: "/var/lib/rm/supervise", DataDir: "/data/agent"}
	}
	const path = "/etc/rm/agent.supervise.json"
	for _, tc := range []struct {
		name string
		m    supervise.Manifest
		want []string
	}{
		{"Agent 单独的程序", mf(supervise.NameAgent, "/usr/local/bin/relaymesh-agent", "run", "--server", "https://hub.example.com"),
			[]string{"/usr/local/bin/relaymesh-agent", "supervise", "run", "--manifest", path}},
		{"主程序的 agent 形态", mf(supervise.NameAgent, "/usr/bin/relaymesh", "agent", "run"),
			[]string{"/usr/bin/relaymesh", "agent", "supervise", "run", "--manifest", path}},
		{"会话守护的看护也接力", mf(supervise.NameHolder, "/usr/local/bin/relaymesh-agent", "holder", "run"),
			[]string{"/usr/local/bin/relaymesh-agent", "supervise", "run", "--manifest", path}},
		{"会话守护的主程序形态", mf(supervise.NameHolder, "/usr/bin/relaymesh", "agent", "holder", "run"),
			[]string{"/usr/bin/relaymesh", "agent", "supervise", "run", "--manifest", path}},
	} {
		got, ok := userlandRefreshArgv(tc.m, path)
		if !ok || strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Errorf("%s：应是 %q，实际 %q（ok=%v）", tc.name, tc.want, got, ok)
		}
	}
	for name, tc := range map[string]struct {
		m    supervise.Manifest
		path string
	}{
		"程序是相对路径":          {mf(supervise.NameAgent, "relaymesh-agent", "run"), path},
		"没有命令行":            {mf(supervise.NameAgent), path},
		"清单路径是相对的":         {mf(supervise.NameAgent, "/usr/local/bin/relaymesh-agent", "run"), "agent.supervise.json"},
		"不是 Agent 也不是会话守护": {mf("other", "/usr/local/bin/relaymesh-agent", "run"), path},
	} {
		if got, ok := userlandRefreshArgv(tc.m, tc.path); ok {
			t.Errorf("%s：不该接力，却给出了 %q", name, got)
		}
	}
}

func TestSelfcheckReportsTheHandoffProtocolAndItsVersionTag(t *testing.T) {
	env := testEnv(t)
	env.Version, env.Rev = "v9.9.9-test", "abc123def456"
	if code := cmdSelfcheck(context.Background(), []string{"--no-probe"}, env); code != 0 {
		t.Fatalf("selfcheck 应通过：%d %s", code, errOut(env))
	}
	rep, ok := parseSelfcheck(out(env))
	if !ok {
		t.Fatalf("没有结果行：%s", out(env))
	}
	if rep.Handoff != supervise.HandoffProto {
		t.Errorf("应报出认识的接力协议版本 %d：%d", supervise.HandoffProto, rep.Handoff)
	}
	if rep.Tag != "v9.9.9-test (rev abc123def456)" {
		t.Errorf("应报出版本标识（版本号加指纹）：%q", rep.Tag)
	}
	if rep.Tag != programVersionTag(env) {
		t.Errorf("selfcheck 报的标识必须与看护写进状态文件的是同一个：%q vs %q", rep.Tag, programVersionTag(env))
	}
}

func TestParseSelfcheckStillReadsReportsWithoutTheHandoffFields(t *testing.T) {
	// 旧程序的结果行没有 handoff 与 tag：照常读出，值为零（接力自检据此判断「不认识」）。
	rep, ok := parseSelfcheck(selfcheckMarker + `{"v":1,"version":"2.0.0","protocol":3,"os":"linux","arch":"amd64","probe":"skipped"}` + "\n")
	if !ok || rep.Handoff != 0 || rep.Tag != "" || rep.Version != "2.0.0" {
		t.Fatalf("%v %+v", ok, rep)
	}
}

// fakeProgram 写一个假的「新程序」脚本：按第一个参数决定怎么回应；返回它的路径。
func fakeProgram(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "relaymesh-agent")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func agentManifestFor(prog string, extra ...string) supervise.Manifest {
	return supervise.Manifest{Version: supervise.ManifestVersion, Name: supervise.NameAgent, Argv: append([]string{prog}, extra...), StateDir: "/var/lib/rm/supervise", DataDir: "/data/agent"}
}

func TestUserlandRefreshCheck(t *testing.T) {
	skipOnWindows(t, "用 /bin/sh 脚本冒充新程序；看护接力只在 Linux 上用")
	const good = `{"v":1,"version":"2.9.0","protocol":3,"os":"linux","arch":"amd64","probe":"skipped","handoff":1,"tag":"v2.9.0 (rev abc)"}`
	cases := []struct {
		name    string
		body    string
		extra   []string
		timeout time.Duration
		wantTag string
		wantErr string
		notErr  string // 错误说明里不该出现的话：同一类失败有几种说明时，用它区分
	}{
		{name: "认识接力协议：返回它自报的版本标识",
			body:    `[ "$1" = selfcheck ] && [ "$2" = --no-probe ] || exit 9; echo "selfcheck: ok"; echo 'RM-SELFCHECK ` + good + `'`,
			wantTag: "v2.9.0 (rev abc)"},
		{name: "主程序的 agent 形态：命令行带上 agent",
			body:    `[ "$1" = agent ] && [ "$2" = selfcheck ] && [ "$3" = --no-probe ] || exit 9; echo 'RM-SELFCHECK ` + good + `'`,
			extra:   []string{"agent", "run"},
			wantTag: "v2.9.0 (rev abc)"},
		{name: "旧程序没有 selfcheck 命令：只打印用法就退出",
			body:    `echo "未知命令" >&2; exit 2`,
			wantErr: "没有给出结果行（"}, // 括号里带着命令的报错：「命令出错又没有结果行」这一支的说明，并点明多半是旧程序
		{name: "没有结果行，命令却成功退出：只说没有结果行，不猜是旧程序",
			body:    `echo "selfcheck: ok"`,
			wantErr: "selfcheck 没有给出结果行",
			notErr:  "多半是不带这个命令的旧程序"},
		{name: "结果行齐全，但进程退出码非零：不算通过",
			body:    `echo 'RM-SELFCHECK ` + good + `'; exit 3`,
			wantErr: "没有通过"},
		{name: "版本标识只有空白：等于没有",
			body:    `echo 'RM-SELFCHECK {"v":1,"version":"2.9.0","protocol":3,"os":"linux","arch":"amd64","probe":"skipped","handoff":1,"tag":"   "}'`,
			wantErr: "没有报出版本标识"},
		{name: "标准错误里的内容不参与判断（排在结果行之后）",
			body:    `echo 'RM-SELFCHECK ` + good + `'; echo 'RM-SELFCHECK {"v":1,"version":"2.1.0","probe":"failed","class":"identity","handoff":1,"tag":"bad"}' >&2`,
			wantTag: "v2.9.0 (rev abc)"},
		{name: "标准错误里的内容不参与判断（排在结果行之前）",
			body:    `echo 'RM-SELFCHECK {"v":1,"version":"2.1.0","probe":"failed","class":"identity","handoff":1,"tag":"bad"}' >&2; echo 'RM-SELFCHECK ` + good + `'`,
			wantTag: "v2.9.0 (rev abc)"},
		{name: "旧程序有 selfcheck，但结果行里没有 handoff",
			body:    `echo 'RM-SELFCHECK {"v":1,"version":"2.1.0","protocol":3,"os":"linux","arch":"amd64","probe":"skipped","tag":"v2.1.0"}'`,
			wantErr: "不认识看护接力协议"},
		{name: "没有报出版本标识",
			body:    `echo 'RM-SELFCHECK {"v":1,"version":"2.9.0","protocol":3,"os":"linux","arch":"amd64","probe":"skipped","handoff":1}'`,
			wantErr: "没有报出版本标识"},
		{name: "selfcheck 没通过：退出码非零",
			body:    `echo 'RM-SELFCHECK {"v":1,"version":"2.9.0","probe":"failed","class":"identity","detail":"读不到身份","handoff":1,"tag":"x"}'; exit 1`,
			wantErr: "没有通过"},
		{name: "结果行说失败，即使退出码是零",
			body:    `echo 'RM-SELFCHECK {"v":1,"version":"2.9.0","probe":"failed","class":"version","handoff":1,"tag":"x"}'`,
			wantErr: "没有通过"},
		{name: "卡住：超时被杀掉",
			body:    `sleep 30`,
			timeout: 300 * time.Millisecond,
			wantErr: "超时"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			began := time.Now()
			tag, err := userlandRefreshCheck(ctx, agentManifestFor(fakeProgram(t, tc.body), tc.extra...))
			if tc.wantErr == "" {
				if err != nil || tag != tc.wantTag {
					t.Fatalf("应通过并返回 %q：%q %v", tc.wantTag, tag, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || tag != "" {
				t.Fatalf("应报错且含 %q：%q %v", tc.wantErr, tag, err)
			}
			if tc.notErr != "" && strings.Contains(err.Error(), tc.notErr) {
				t.Fatalf("错误说明不该含 %q：%v", tc.notErr, err)
			}
			if tc.timeout > 0 && time.Since(began) > 10*time.Second {
				t.Errorf("超时之后应当很快返回：%v", time.Since(began))
			}
		})
	}
	t.Run("程序文件不存在", func(t *testing.T) {
		if _, err := userlandRefreshCheck(context.Background(), agentManifestFor("/nonexistent/relaymesh-agent", "run")); err == nil {
			t.Fatal("程序不存在应报错")
		}
	})
	t.Run("程序是相对路径：不自检", func(t *testing.T) {
		if _, err := userlandRefreshCheck(context.Background(), agentManifestFor("relaymesh-agent", "run")); err == nil || !strings.Contains(err.Error(), "绝对路径") {
			t.Fatalf("相对路径应拒绝：%v", err)
		}
	})
}

func TestSuperviseStatusSaysAnAutoRefreshingSupervisorWillSwapItself(t *testing.T) {
	agentRef := supervise.Ref{Name: supervise.NameAgent, StateDir: "/var/lib/rm/supervise"}
	holderRef := supervise.Ref{Name: supervise.NameHolder, StateDir: "/var/lib/rm/supervise"}
	describe := func(tg superviseTarget, caps ...string) string {
		env := testEnv(t)
		env.Version, env.Rev = "v2.2.0", "bbb"
		reportSuperviseStale(env, tg, supervise.Status{Running: true, ChildAlive: true, State: supervise.State{Version: "v2.1.0 (rev aaa)", Caps: caps}})
		return out(env)
	}

	t.Run("Agent 的看护会接力：说明下次重启会自动换，只给一条重启 Agent 的命令", func(t *testing.T) {
		text := describe(superviseTarget{ref: agentRef, manifest: "/etc/rm/agent.supervise.json"}, supervise.CapRefresh)
		for _, want := range []string{
			"看护程序: v2.1.0 (rev aaa)；当前程序是 v2.2.0 (rev bbb)",
			"这个看护会自己接力",
			"不需要手工停掉再拉起",
			"relaymesh-agent supervise restart --manifest /etc/rm/agent.supervise.json",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("应有 %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "supervise stop") || strings.Contains(text, "supervise up") {
			t.Errorf("会接力的看护不该再教手工停掉重来:\n%s", text)
		}
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		if n := len(lines); n < 3 || !strings.HasPrefix(lines[n-1], "    relaymesh-agent supervise restart ") {
			t.Errorf("命令应缩进、单独占一行并在最后:\n%s", text)
		}
	})
	t.Run("没有清单的目标：不编造命令", func(t *testing.T) {
		text := describe(superviseTarget{ref: agentRef}, supervise.CapRefresh)
		if !strings.Contains(text, "这个看护会自己接力") || strings.Contains(text, "supervise restart") {
			t.Errorf("没有清单应只说明、不给命令:\n%s", text)
		}
	})
	t.Run("会话守护的看护会接力：不会打断终端会话，也不教重启", func(t *testing.T) {
		text := describe(superviseTarget{ref: holderRef, manifest: "/etc/rm/holder.supervise.json"}, supervise.CapRefresh)
		for _, want := range []string{"这个看护会自己接力", "不会打断正在运行的终端会话"} {
			if !strings.Contains(text, want) {
				t.Errorf("应有 %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "supervise restart") || strings.Contains(text, "supervise stop") {
			t.Errorf("会话守护的提示不该教重启或停止:\n%s", text)
		}
	})
	t.Run("不会接力的旧看护：提示不变（仍给手工换的两条命令）", func(t *testing.T) {
		text := describe(superviseTarget{ref: agentRef, manifest: "/etc/rm/agent.supervise.json"}, supervise.CapUpdater)
		if strings.Contains(text, "这个看护会自己接力") || !strings.Contains(text, "supervise stop --name agent") {
			t.Errorf("没亮 refresh-v1 的看护应维持原来的提示:\n%s", text)
		}
	})
}

func TestSuperviseStatusReportsTheLastHandoff(t *testing.T) {
	env := testEnv(t)
	reportSuperviseHandoff(env, supervise.Status{Running: true})
	if text := out(env); text != "" {
		t.Fatalf("没有接力记录不该说话：%q", text)
	}
	env = testEnv(t)
	reportSuperviseHandoff(env, supervise.Status{Running: true, State: supervise.State{
		LastHandoff: "接力失败（新看护没有就绪），继续由旧看护运行", LastHandoffAt: time.Now().Add(-3 * time.Minute),
	}})
	text := out(env)
	if !strings.Contains(text, "接力: 接力失败（新看护没有就绪），继续由旧看护运行（3 分钟前）") {
		t.Fatalf("应说出结局与多久之前：%q", text)
	}
}

// 真起一个看护：闸门打开时它亮出 refresh-v1，关着时一个能力都不亮（与以前完全一致）。
func TestSuperviseRunAdvertisesTheRefreshCapabilityOnlyWhenTheGateIsOn(t *testing.T) {
	skipUnlessLinux(t, "真起看护只在 Linux 上实现；其它系统的 superviseRun 一律返回「不支持」")
	for _, tc := range []struct {
		stage string
		want  bool
	}{{userlandRefreshStageOff, false}, {userlandRefreshStageOn, true}} {
		t.Run("闸门 "+tc.stage, func(t *testing.T) {
			setRefreshGate(t, tc.stage)
			dir := t.TempDir()
			m := supervise.Manifest{
				Version:  supervise.ManifestVersion,
				Name:     supervise.NameAgent,
				Argv:     []string{"/bin/sh", "-c", "exec sleep 300"},
				StateDir: filepath.Join(dir, "state"),
			}
			data, err := m.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			manifest := filepath.Join(dir, "agent.supervise.json")
			if err := os.WriteFile(manifest, data, 0o600); err != nil {
				t.Fatal(err)
			}
			env := testEnv(t)
			env.Version, env.Rev = "v9.9.9-test", "abc123def456"
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan int, 1)
			go func() { done <- superviseRun(ctx, []string{"--manifest", manifest}, env) }()
			t.Cleanup(func() {
				cancel()
				select {
				case <-done:
				case <-time.After(20 * time.Second):
					t.Error("superviseRun 没有在 20 秒内返回")
				}
			})
			ref := m.Ref()
			deadline := time.Now().Add(10 * time.Second)
			for {
				if st := supervise.Check(ref); st.Running && st.ChildAlive {
					if got := st.HasCap(supervise.CapRefresh); got != tc.want {
						t.Fatalf("闸门 %s：refresh-v1 亮=%v，期望 %v（caps %v）", tc.stage, got, tc.want, st.Caps)
					}
					if !tc.want && len(st.Caps) != 0 {
						t.Fatalf("闸门关着不该亮任何能力：%v", st.Caps)
					}
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("10 秒内看护没有就绪：%+v", supervise.Check(ref))
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}
