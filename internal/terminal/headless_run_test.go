package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 非交互运行的公共部分（headless_run.go）的纯函数测试：引号转义、拼命令、结束时写在聊天里的那句话。
// 它们原先和会话守护的非交互唤醒测试放在一个文件里（#245 第二期拆开）。

func TestHeadlessShellQuote(t *testing.T) {
	cases := map[string]string{
		"plain":       "'plain'",
		"a b":         "'a b'",
		"it's":        `'it'\''s'`,
		"$(rm -rf)":   "'$(rm -rf)'",
		"`x`;&|<>":    "'`x`;&|<>'",
		"":            "''",
		"中文【唤醒】":      "'中文【唤醒】'",
		"a'; touch b": `'a'\''; touch b'`,
	}
	for in, want := range cases {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestBuildHeadlessCommand(t *testing.T) {
	// 非交互运行命令的基本形态（续聊一个已知对话、不带 --model）：headlessCmd.build 是预设运行 / 会话页运行 / 自动续跑共用的拼法。
	buildHeadlessCommand := func(bin, chatID, dir, posture, prompt string) (string, error) {
		return headlessCmd{Bin: bin, ChatID: chatID, Dir: dir, Posture: posture, Prompt: prompt}.build()
	}
	prompt := "【续聊】请继续"
	got, err := buildHeadlessCommand("agent", "chat-9_x", "/work/app", store.HeadlessPostureAllowlist, prompt)
	if err != nil {
		t.Fatal(err)
	}
	want := "agent -p --resume chat-9_x --approve-mcps --trust --workspace '/work/app' --output-format stream-json '【续聊】请继续'"
	if got != want {
		t.Fatalf("命令不对：\n got %s\nwant %s", got, want)
	}
	if strings.Contains(got, "--force") {
		t.Fatal("allowlist 姿态不能带 --force")
	}
	forced, _ := buildHeadlessCommand("agent", "c1", "/w", store.HeadlessPostureForce, prompt)
	if !strings.Contains(forced, " --trust --force --workspace ") {
		t.Fatalf("force 姿态应带 --force: %s", forced)
	}
	for name, args := range map[string][5]string{
		"二进制含空格": {"a b", "c1", "/w", "allowlist", "p"},
		"对话编号注入": {"agent", "c1; rm -rf /", "/w", "allowlist", "p"},
		"目录不是绝对": {"agent", "c1", "w", "allowlist", "p"},
		"目录含换行":  {"agent", "c1", "/w\nx", "allowlist", "p"},
		"提示词为空":  {"agent", "c1", "/w", "allowlist", " "},
		"提示词换行":  {"agent", "c1", "/w", "allowlist", "a\nb"},
	} {
		if _, err := buildHeadlessCommand(args[0], args[1], args[2], args[3], args[4]); err == nil {
			t.Errorf("%s：应该拒绝", name)
		}
	}
	// 提示词里的单引号（正常不会有，守住最后一道）不能逃出引号。
	q, _ := buildHeadlessCommand("agent", "c1", "/w", "allowlist", "x'; touch /tmp/pwn; echo '")
	if !strings.Contains(q, `'x'\''; touch /tmp/pwn; echo '\'''`) {
		t.Fatalf("单引号没有被转义: %s", q)
	}
}

// 可执行文件前面带环境变量前缀（#432）：值一律进单引号、接在命令前面；没有前缀时命令与以前逐字节相同
// （上面与 TestHeadlessCmdCLIBytesUnchanged、headless_powershell_test.go 的 legacyPosixBuild 对照把关）。
func TestBuildHeadlessCommandEnvPrefix(t *testing.T) {
	const tail = " -p --resume chat-1 --approve-mcps --trust --workspace '/w' --output-format stream-json 'hi'"
	for _, tc := range []struct {
		name string
		bin  string
		want string
	}{
		{"一个变量", "GROK_TITLE_REFRESH=0 agent", "GROK_TITLE_REFRESH='0' agent" + tail},
		{"多个变量加路径", "HTTPS_PROXY=http://127.0.0.1:7890 GROK_TITLE_REFRESH=0 ~/.local/bin/agent",
			"HTTPS_PROXY='http://127.0.0.1:7890' GROK_TITLE_REFRESH='0' ~/.local/bin/agent" + tail},
		{"小写变量名与空值", "http_proxy= agent", "http_proxy='' agent" + tail},
		{"值里有等号和百分号", "A_1=a=b%20 agent", "A_1='a=b%20' agent" + tail},
		{"词之间是制表符与多个空格", "FOO=1 \t BAR=2   agent", "FOO='1' BAR='2' agent" + tail},
		{"没有前缀仍是原样", "agent", "agent" + tail},
	} {
		got, err := headlessCmd{Bin: tc.bin, ChatID: "chat-1", Dir: "/w", Prompt: "hi"}.build()
		if err != nil || got != tc.want {
			t.Errorf("%s：\n got %q (%v)\nwant %q", tc.name, got, err, tc.want)
		}
	}

	// 新会话、最近会话、带模型与 force：前缀只出现在最前面，其余部分与没有前缀时一样。
	plain, _ := headlessCmd{Bin: "agent", Continue: true, Dir: "/w", Prompt: "hi", Model: "m-1", Posture: store.HeadlessPostureForce}.build()
	pref, err := headlessCmd{Bin: "FOO=1 agent", Continue: true, Dir: "/w", Prompt: "hi", Model: "m-1", Posture: store.HeadlessPostureForce}.build()
	if err != nil || pref != "FOO='1' "+plain {
		t.Errorf("前缀只应该加在命令最前面：\n got %q (%v)\nwant %q", pref, err, "FOO='1' "+plain)
	}

	// 写错的一律拒绝，且不会留下半截命令。
	for name, bin := range map[string]string{
		"变量只写了名字后面没有命令":    "FOO=1",
		"值里有空格被拆成命令":       "FOO=a b agent",
		"值里有命令替换":          "FOO=$(touch_x) agent",
		"值里有反引号":           "FOO=`x` agent",
		"值里有分号":            "FOO=a;b agent",
		"值里有单引号":           "FOO='a' agent",
		"值里有波浪号":           "FOO=~ agent",
		"变量名带连字符":          "FOO-BAR=1 agent",
		"变量名以数字开头":         "1FOO=1 agent",
		"改动加载器":            "LD_PRELOAD=/tmp/x.so agent",
		"改动加载器（小写）":        "ld_library_path=/tmp agent",
		"macOS 加载器":        "DYLD_INSERT_LIBRARIES=/tmp/x agent",
		"改动命令查找":           "PATH=/tmp agent",
		"shell 启动文件":       "BASH_ENV=/tmp/x agent",
		"Hub 自己的通道":        "RELAYMESH_TOKEN=x agent",
		"Hub 自己的通道（小写）":    "relaymesh_server=x agent",
		"重复的变量":            "FOO=1 FOO=2 agent",
		"变量太多":             "A=1 B=1 C=1 D=1 E=1 F=1 G=1 H=1 I=1 agent",
		"前缀后面是前缀命令 env":    "FOO=1 env",
		"前缀后面是 sudo":       "FOO=1 sudo",
		"前缀后面是 bash":       "FOO=1 bash",
		"命令后面还有参数":         "FOO=1 agent --x",
		"命令后面还有第二条命令":      "FOO=1 agent; rm -rf /",
		"前缀后面是 Windows 路径": `FOO=1 C:\tools\agent.cmd`,
	} {
		if got, err := (headlessCmd{Bin: bin, ChatID: "chat-1", Dir: "/w", Prompt: "hi"}).build(); err == nil || got != "" {
			t.Errorf("%s：%q 应该拒绝，得到 %q (%v)", name, bin, got, err)
		}
	}

	// Cursor SDK 引擎的可执行文件是垫片路径，不带前缀；Windows 主机是 PowerShell 写法，明确拒绝而不是默默丢掉前缀。
	if _, err := (headlessCmd{Bin: "FOO=1 agent", ChatID: "chat-1", Dir: "/w", Prompt: "hi", SDK: &store.HeadlessSDK{}}).build(); err == nil || !strings.Contains(err.Error(), "SDK") {
		t.Errorf("SDK 引擎带前缀应拒绝并说明原因：%v", err)
	}
	if _, err := (headlessCmd{Bin: "FOO=1 agent", ChatID: "chat-1", Dir: `C:\work`, Prompt: "hi", Windows: true}).build(); err == nil || !strings.Contains(err.Error(), "Windows 主机不支持") {
		t.Errorf("Windows 主机带前缀应拒绝并说明原因：%v", err)
	}
}

// 额外参数（#435）：位置在 --force 之后、--workspace 之前；朴素的参数原样写出、其余一律单引号；没写额外参数时命令与以前逐字节相同
// （TestHeadlessCmdCLIBytesUnchanged 与 headless_powershell_test.go 的 legacyPosixBuild 对照把关，这里再补「只有空白也算没写」）。
func TestBuildHeadlessCommandExtraArgs(t *testing.T) {
	const (
		head = "agent -p --resume chat-1 --approve-mcps --trust"
		tail = " --workspace '/w' --output-format stream-json 'hi'"
	)
	base := headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/w", Prompt: "hi"}
	for _, tc := range []struct {
		name  string
		extra string
		want  string
	}{
		{"一个开关", "--no-wait-for-background", head + " --no-wait-for-background" + tail},
		{"开关加带值的选项（朴素的值不加引号）", "--no-wait-for-background --max-turns 5 --add-dir /tmp/x",
			head + " --no-wait-for-background --max-turns 5 --add-dir /tmp/x" + tail},
		{"等号写法", "--max-turns=5", head + " --max-turns=5" + tail},
		{"含空格的值进单引号", `--add-dir "/tmp/a b" --rules 'be brief'`, head + " --add-dir '/tmp/a b' --rules 'be brief'" + tail},
		{"单引号被转义", `--rules "it's fine"`, head + ` --rules 'it'\''s fine'` + tail},
		// 这些字符在 shell 里各有含义：一律进单引号，当字面量交给 CLI。
		{"命令替换、变量、反引号", "--x '$(touch /tmp/pwn)' --y '$HOME' --z '`id`'", head + " --x '$(touch /tmp/pwn)' --y '$HOME' --z '`id`'" + tail},
		{"分号、与号、管道、重定向", "--a ';' --b '&&' --c '|' --d '>'", head + " --a ';' --b '&&' --c '|' --d '>'" + tail},
		{"通配符、波浪号、花括号、井号、感叹号", "--a '*' --b '~' --c '{x,y}' --d '#x' --e '!x'", head + " --a '*' --b '~' --c '{x,y}' --d '#x' --e '!x'" + tail},
		{"以等号开头的值（zsh 会展开）", "--a '=ls'", head + " --a '=ls'" + tail},
		{"百分号与脱字符", "--a '%1' --b '^x'", head + " --a '%1' --b '^x'" + tail},
		{"中文", `--rules "请简短回答"`, head + " --rules '请简短回答'" + tail},
		{"首尾空白与多余空格", "   --a    --b  ", head + " --a --b" + tail},
	} {
		c := base
		c.ExtraArgs = tc.extra
		got, err := c.build()
		if err != nil || got != tc.want {
			t.Errorf("%s：\n got %q (%v)\nwant %q", tc.name, got, err, tc.want)
		}
	}

	// 位置：接在 --model / --force 之后，新会话、最近会话、环境变量前缀都一样。
	for _, tc := range []struct {
		name string
		c    headlessCmd
		want string
	}{
		{"带模型与 force", headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/w", Prompt: "hi", Model: "m-1", Posture: store.HeadlessPostureForce, ExtraArgs: "--x"},
			head + " --model 'm-1' --force --x" + tail},
		{"新会话", headlessCmd{Bin: "agent", New: true, Dir: "/w", Prompt: "hi", ExtraArgs: "--x"},
			"agent -p --approve-mcps --trust --x" + tail},
		{"最近会话", headlessCmd{Bin: "agent", Continue: true, Dir: "/w", Prompt: "hi", ExtraArgs: "--x"},
			"agent -p --continue --approve-mcps --trust --x" + tail},
		{"环境变量前缀", headlessCmd{Bin: "GROK_TITLE_REFRESH=0 grok", Continue: true, Dir: "/w", Prompt: "hi", ExtraArgs: "--no-wait-for-background"},
			"GROK_TITLE_REFRESH='0' grok -p --continue --approve-mcps --trust --no-wait-for-background" + tail},
	} {
		got, err := tc.c.build()
		if err != nil || got != tc.want {
			t.Errorf("%s：\n got %q (%v)\nwant %q", tc.name, got, err, tc.want)
		}
	}

	// 没写 = 与没有这个字段时逐字节相同；只有空白也算没写。
	plain, err := base.build()
	if err != nil {
		t.Fatal(err)
	}
	for _, blank := range []string{"", " ", " \t  "} {
		c := base
		c.ExtraArgs = blank
		if got, err := c.build(); err != nil || got != plain {
			t.Errorf("额外参数 %q 应等于没写：\n got %q (%v)\nwant %q", blank, got, err, plain)
		}
	}
	if legacy, _ := legacyPosixBuild(base); legacy != plain {
		t.Errorf("没写额外参数时命令应与旧拼法逐字节相同：\n got %q\nwant %q", plain, legacy)
	}

	// 运行前的第二道关：预设里的额外参数写错了（旧版本、手改数据库、别的入口）一律拒绝，不留半截命令。
	for name, extra := range map[string]string{
		"Hub 自己管的模型":     "--model x",
		"Hub 自己管的 force": "--force",
		"Hub 自己管的 -p":    "-p",
		"Hub 自己管的输出格式":   "--output-format json",
		"Hub 自己管的目录":     "--workspace /x",
		"Hub 自己管的对话":     "--resume abc",
		"Hub 自己管的最近会话":   "--continue",
		"第一个参数不是选项":      "no-wait",
		"引号没关":           "--x 'abc",
		"空的参数":           `--x ""`,
		"带换行":            "--x\n--y",
		"全角空格":           "--x\u3000--y",
		"引号值里带空格又骗识别":    `--rules "a --resume abc"`,
		"引号值里带空格又骗引擎判断":  `--rules "a --output-format stream-json --mode agent"`,
		"超过 16 个参数":      strings.TrimSpace(strings.Repeat("--a ", 17)),
		"单个参数超过 200 个字":  "--x=" + strings.Repeat("x", 197),
		"整行超过 1000 个字":   strings.Repeat(strings.Repeat("x", 199)+" ", 5) + "-x",
		"NUL":            "--x\x00",
	} {
		c := base
		c.ExtraArgs = extra
		if got, err := c.build(); err == nil || got != "" || !strings.HasPrefix(err.Error(), "额外参数：") {
			t.Errorf("%s：%q 应拒绝并点名额外参数，得到 %q (%v)", name, extra, got, err)
		}
	}

	// Cursor SDK 引擎的命令由 Hub 固定拼出；Windows 主机是 PowerShell 写法：明确拒绝而不是默默丢掉参数。
	sdk := base
	sdk.Bin, sdk.SDK, sdk.ExtraArgs = "~/.local/bin/relaymesh-sdk-agent", &store.HeadlessSDK{}, "--x"
	if got, err := sdk.build(); err == nil || got != "" || !strings.Contains(err.Error(), "额外参数") || !strings.Contains(err.Error(), "SDK") {
		t.Errorf("SDK 引擎带额外参数应拒绝并说明原因：%q (%v)", got, err)
	}
	win := headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: `C:\work`, Prompt: "hi", Windows: true, ExtraArgs: "--x"}
	if got, err := win.build(); err == nil || got != "" || !strings.Contains(err.Error(), "Windows 主机暂不支持额外参数") {
		t.Errorf("Windows 主机带额外参数应拒绝并说明原因：%q (%v)", got, err)
	}
	win.ExtraArgs = "  "
	if got, err := win.build(); err != nil || strings.Contains(got, "额外") {
		t.Errorf("Windows 主机上只有空白的额外参数算没写，应照常拼出：%q (%v)", got, err)
	}
}

// 额外参数不能影响「读命令文本」的三个识别（运行是不是 SDK、接哪个对话、是不是最近会话）：它们从已提交的命令文本里认运行的类别，
// 重启后恢复运行监视、预设的运行现状都靠它们。这里用「写法上合法、字样上贴近」的参数逼它们一遍。
func TestExtraArgsDoNotFoolCommandClassifiers(t *testing.T) {
	const tricky = "--resume-friendly --continue-on-error --x=--resume --y=--continue --z=--output-format --mode agent --rules=--resume"
	for _, tc := range []struct {
		name     string
		c        headlessCmd
		wantMode string
		wantConv string
	}{
		{"指定会话", headlessCmd{Bin: "agent", ChatID: "chat-1", Dir: "/w", Prompt: "hi", ExtraArgs: tricky}, store.HeadlessSourceResume, "chat-1"},
		{"新会话", headlessCmd{Bin: "agent", New: true, Dir: "/w", Prompt: "hi", ExtraArgs: tricky}, store.HeadlessSourceNew, ""},
		{"最近会话", headlessCmd{Bin: "agent", Continue: true, Dir: "/w", Prompt: "hi", ExtraArgs: tricky}, store.HeadlessSourceContinue, ""},
	} {
		cmd, err := tc.c.build()
		if err != nil {
			t.Errorf("%s：%v", tc.name, err)
			continue
		}
		if isSDKCommand(cmd) {
			t.Errorf("%s：CLI 命令被认成了 SDK 命令：%s", tc.name, cmd)
		}
		if got := runModeOf(cmd); got != tc.wantMode {
			t.Errorf("%s：runModeOf = %q，想要 %q：%s", tc.name, got, tc.wantMode, cmd)
		}
		if got := convFromRunCommand(cmd); got != tc.wantConv {
			t.Errorf("%s：convFromRunCommand = %q，想要 %q：%s", tc.name, got, tc.wantConv, cmd)
		}
		if got := isContinueCommand(cmd); got != (tc.wantMode == store.HeadlessSourceContinue) {
			t.Errorf("%s：isContinueCommand = %v：%s", tc.name, got, cmd)
		}
	}
}

// 真的把拼出的命令交给 sh：每个额外参数到达程序时都恰好是一个字面量（argv 的一项），没有展开、没有分词、没有执行。
// 字符串比对看不出「引号一致地错了」，这是额外参数这条注入边界上唯一用真 shell 守住的一道。
func TestExtraArgsReachTheProgramAsLiteralArguments(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "fake-agent")
	writeExec(t, fake, "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done\n")
	pwn := filepath.Join(dir, "PWNED") // 任何一个参数被 shell 当命令 / 重定向执行，都会留下这个文件

	for _, tc := range []struct {
		name  string
		extra string
		want  []string // 到达程序的额外参数（Hub 自己的参数由下面统一补上）
	}{
		{"开关与朴素的值", "--no-wait-for-background --max-turns 5 --add-dir /tmp/x --k=v",
			[]string{"--no-wait-for-background", "--max-turns", "5", "--add-dir", "/tmp/x", "--k=v"}},
		{"命令替换、反引号、重定向", `--cmdsub '$(touch ` + pwn + `)' --tick '` + "`touch " + pwn + "`" + `' --redir '>` + pwn + `'`,
			[]string{"--cmdsub", "$(touch " + pwn + ")", "--tick", "`touch " + pwn + "`", "--redir", ">" + pwn}},
		{"分号、与号、管道", `--semi ';' --amp '&&' --pipe '|' --or '||' --bg '&'`,
			[]string{"--semi", ";", "--amp", "&&", "--pipe", "|", "--or", "||", "--bg", "&"}},
		{"变量、花括号、通配符、波浪号", `--dollar '$HOME' --brace '{a,b}' --star '*' --tilde '~' --q '?' --br '[a]'`,
			[]string{"--dollar", "$HOME", "--brace", "{a,b}", "--star", "*", "--tilde", "~", "--q", "?", "--br", "[a]"}},
		{"井号、感叹号、等号开头、百分号、脱字符", `--hash '#x' --bang '!x' --eq '=ls' --pct '%1' --caret '^x'`,
			[]string{"--hash", "#x", "--bang", "!x", "--eq", "=ls", "--pct", "%1", "--caret", "^x"}},
		{"空格、引号、反斜杠、中文", `--space "a  b" --quote "it's" --dq 'say "hi"' --cn "中文 值" --back 'a\b'`,
			[]string{"--space", "a  b", "--quote", "it's", "--dq", `say "hi"`, "--cn", "中文 值", "--back", `a\b`}},
	} {
		cmd, err := headlessCmd{Bin: fake, ChatID: "chat-1", Dir: "/w", Prompt: "hi", ExtraArgs: tc.extra}.build()
		if err != nil {
			t.Errorf("%s：拼命令失败：%v", tc.name, err)
			continue
		}
		out, errOut, code := sdkSh(t, dir, "", cmd)
		if code != 0 {
			t.Errorf("%s：sh 退出码 %d：%s\n命令：%s", tc.name, code, errOut, cmd)
			continue
		}
		want := append(append([]string{"-p", "--resume", "chat-1", "--approve-mcps", "--trust"}, tc.want...),
			"--workspace", "/w", "--output-format", "stream-json", "hi")
		got := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("%s：到达程序的参数不对：\n got %q\nwant %q\n命令：%s", tc.name, got, want, cmd)
		}
		if _, err := os.Stat(pwn); err == nil {
			t.Errorf("%s：额外参数里的命令被 shell 执行了（%s 被创建）：%s", tc.name, pwn, cmd)
			_ = os.Remove(pwn)
		}
	}
}

func TestRunEndTextCoversEveryTerminalState(t *testing.T) {
	zero := 0
	two := 2
	for state, want := range map[string]string{
		model.RunSucceeded: "成功",
		model.RunFailed:    "失败",
		model.RunTimedOut:  "达到运行时长上限",
		model.RunCancelled: "取消",
		model.RunRejected:  "拒绝",
		model.RunDenied:    "闸门",
		model.RunLost:      "丢失",
	} {
		got := runEndText("非交互续聊", model.TerminalRun{State: state, DurationMS: 12_000, ExitCode: &zero})
		if !strings.Contains(got, want) {
			t.Errorf("%s 的文字 %q 应含 %q", state, got, want)
		}
	}
	if got := runEndText("非交互续聊", model.TerminalRun{State: model.RunFailed, ExitCode: &two}); !strings.Contains(got, "退出码 2") {
		t.Errorf("失败应带退出码: %q", got)
	}
	if got := runEndText("非交互续聊", model.TerminalRun{State: model.RunSucceeded, DurationMS: 12_345}); !strings.Contains(got, "12 秒") {
		t.Errorf("应带用时: %q", got)
	}
	// 到点被强制结束：写「达到运行时长上限」并带上这次运行自己的上限（#141）；旧记录没有超时值就不写括号。
	for timeoutSec, want := range map[int]string{
		1800:                       "达到运行时长上限（30 分钟），已被终止",
		2 * 3600:                   "达到运行时长上限（2 小时），已被终止",
		termproto.MaxRunTimeoutSec: "达到运行时长上限（7 天），已被终止",
		0:                          "达到运行时长上限，已被终止",
	} {
		got := runEndText("预设「续聊」的非交互续聊", model.TerminalRun{State: model.RunTimedOut, TimeoutSec: timeoutSec})
		if !strings.Contains(got, want) || strings.Contains(got, "超时被终止") {
			t.Errorf("TimeoutSec=%d 的结束行 %q 应含 %q", timeoutSec, got, want)
		}
	}
}
