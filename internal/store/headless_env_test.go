package store

import (
	"reflect"
	"strings"
	"testing"
)

// 可执行文件前面的环境变量前缀（#432，headless_env.go）：拆分、校验、规整。
// 它守住的是「没有前缀的写法一个字都不变」和「前缀只能是很窄的字符集」两件事；拼装在 internal/terminal（TestBuildHeadlessCommandEnvPrefix）。

func TestSplitHeadlessBin(t *testing.T) {
	ev := func(kv ...string) []HeadlessEnvVar {
		var out []HeadlessEnvVar
		for i := 0; i < len(kv); i += 2 {
			out = append(out, HeadlessEnvVar{Name: kv[i], Value: kv[i+1]})
		}
		return out
	}
	for _, tc := range []struct {
		name    string
		in      string
		wantEnv []HeadlessEnvVar
		wantExe string
	}{
		// 没有前缀：原样返回（包括 Windows 路径里的空格、首尾空白、本来就不合法的写法），不在这里判对错。
		{"空", "", nil, ""},
		{"命令名", "agent", nil, "agent"},
		{"路径", "~/.local/bin/agent", nil, "~/.local/bin/agent"},
		{"Windows 路径带空格", `C:\Program Files\Cursor Agent\agent.exe`, nil, `C:\Program Files\Cursor Agent\agent.exe`},
		{"带参数的不合法写法也原样返回", "agent --x", nil, "agent --x"},
		{"名字里有连字符不算变量", "FOO-BAR=1 agent", nil, "FOO-BAR=1 agent"},
		{"名字以数字开头不算变量", "1FOO=1 agent", nil, "1FOO=1 agent"},
		{"只有等号", "=x agent", nil, "=x agent"},
		// 有前缀。
		{"一个变量", "GROK_TITLE_REFRESH=0 agent", ev("GROK_TITLE_REFRESH", "0"), "agent"},
		{"多个变量加路径", "A=1 b_2=x/y:z /usr/bin/agent", ev("A", "1", "b_2", "x/y:z"), "/usr/bin/agent"},
		{"空值", "FOO= agent", ev("FOO", ""), "agent"},
		{"值里有等号", "FOO=a=b agent", ev("FOO", "a=b"), "agent"},
		{"值允许的全部符号", "FOO=a.b,c:d/e@f%g+h=i-j_k agent", ev("FOO", "a.b,c:d/e@f%g+h=i-j_k"), "agent"},
		{"制表符与多个空格", "  FOO=1 \t BAR=2   agent  ", ev("FOO", "1", "BAR", "2"), "agent"},
		{"值里有冒号与斜杠", "HTTPS_PROXY=http://127.0.0.1:7890 agent", ev("HTTPS_PROXY", "http://127.0.0.1:7890"), "agent"},
		{"前缀后面的写法不合法也照拆（由调用方按原规则判）", "FOO=1 agent --x", ev("FOO", "1"), "agent --x"},
	} {
		env, exe, err := SplitHeadlessBin(tc.in)
		if err != nil {
			t.Errorf("%s：%q 不该出错：%v", tc.name, tc.in, err)
			continue
		}
		if !reflect.DeepEqual(env, tc.wantEnv) || exe != tc.wantExe {
			t.Errorf("%s：SplitHeadlessBin(%q)\n got env=%#v exe=%q\nwant env=%#v exe=%q", tc.name, tc.in, env, exe, tc.wantEnv, tc.wantExe)
		}
	}

	// 出错的写法：错误是一句面向用户的话，点名出问题的变量。
	long := func(n int) string { return strings.Repeat("x", n) }
	for _, tc := range []struct {
		name string
		in   string
		want string // 错误里应包含的片段
	}{
		{"前缀后面没有命令", "FOO=1", "后面要写命令或路径"},
		{"前缀后面只有空白", "FOO=1  \t", "后面要写命令或路径"},
		{"值里有空格", "FOO=\"a b\" agent", "FOO"},
		{"值里有单引号", "FOO='a' agent", "FOO"},
		{"值里有 $", "FOO=$HOME agent", "FOO"},
		{"值里有反引号", "FOO=`id` agent", "FOO"},
		{"值里有分号", "FOO=a;b agent", "FOO"},
		{"值里有波浪号", "FOO=~/x agent", "FOO"},
		{"值里有反斜杠", `FOO=a\b agent`, "FOO"},
		{"值里有换行", "FOO=a\nb agent", "FOO"},
		{"值里有中文", "FOO=中文 agent", "FOO"},
		{"重复的变量", "FOO=1 FOO=2 agent", "写了不止一次"},
		{"RELAYMESH_ 开头", "RELAYMESH_TOKEN=x agent", "Hub 自己的通道"},
		{"RELAYMESH_ 小写", "relaymesh_x=1 agent", "Hub 自己的通道"},
		{"PATH", "PATH=/tmp agent", "PATH"},
		{"path 小写也拒绝", "path=/tmp agent", "path"},
		{"ENV", "ENV=/tmp/x agent", "ENV"},
		{"IFS", "IFS=x agent", "IFS"},
		{"SHELLOPTS", "SHELLOPTS=xtrace agent", "SHELLOPTS"},
		{"BASHOPTS", "BASHOPTS=x agent", "BASHOPTS"},
		{"PS4", "PS4=x agent", "PS4"},
		{"PROMPT_COMMAND", "PROMPT_COMMAND=x agent", "PROMPT_COMMAND"},
		{"NODE_OPTIONS", "NODE_OPTIONS=--require=/tmp/x agent", "NODE_OPTIONS"},
		{"LD_PRELOAD", "LD_PRELOAD=/tmp/x.so agent", "LD_PRELOAD"},
		{"LD_LIBRARY_PATH", "LD_LIBRARY_PATH=/tmp agent", "LD_LIBRARY_PATH"},
		{"DYLD_ 开头", "DYLD_INSERT_LIBRARIES=/tmp/x agent", "DYLD_INSERT_LIBRARIES"},
		{"BASH_ENV", "BASH_ENV=/tmp/x agent", "BASH_ENV"},
		{"变量名 65 个字", long(65) + "=1 agent", "最长 64"},
		{"变量值 129 个字", "FOO=" + long(129) + " agent", "最长 128"},
		{"第 9 个变量", "A=1 B=1 C=1 D=1 E=1 F=1 G=1 H=1 I=1 agent", "最多 8 个"},
	} {
		env, exe, err := SplitHeadlessBin(tc.in)
		if err == nil || !strings.Contains(err.Error(), tc.want) || env != nil || exe != "" {
			t.Errorf("%s：SplitHeadlessBin(%q) 应报错并包含 %q，得到 env=%#v exe=%q err=%v", tc.name, tc.in, tc.want, env, exe, err)
		}
	}

	// 边界上的合法写法：名字 64 个字、值 128 个字、正好 8 个变量。
	if _, _, err := SplitHeadlessBin(long(64) + "=1 agent"); err != nil {
		t.Errorf("64 个字的变量名应合法：%v", err)
	}
	if _, _, err := SplitHeadlessBin("FOO=" + long(128) + " agent"); err != nil {
		t.Errorf("128 个字的变量值应合法：%v", err)
	}
	if env, _, err := SplitHeadlessBin("A=1 B=1 C=1 D=1 E=1 F=1 G=1 H=1 agent"); err != nil || len(env) != MaxHeadlessEnvVars {
		t.Errorf("正好 %d 个变量应合法：n=%d err=%v", MaxHeadlessEnvVars, len(env), err)
	}
}

func TestHeadlessBinHasEnvPrefixAndJoin(t *testing.T) {
	for in, want := range map[string]bool{
		"A=1 agent": true, "  A=1 agent": true, "FOO= agent": true, "a_b=x": true, "LD_PRELOAD=x agent": true, // 只看写法，不判对错
		"agent": false, "": false, "=x": false, "A-B=1 agent": false, "1A=1": false, `C:\Program Files\x\agent.cmd`: false, "agent A=1": false,
	} {
		if got := HeadlessBinHasEnvPrefix(in); got != want {
			t.Errorf("HeadlessBinHasEnvPrefix(%q) = %v，期望 %v", in, got, want)
		}
	}
	env, exe, err := SplitHeadlessBin("  A=1 \t B=2   ~/bin/agent ")
	if err != nil {
		t.Fatal(err)
	}
	if got := JoinHeadlessBin(env, exe); got != "A=1 B=2 ~/bin/agent" {
		t.Errorf("JoinHeadlessBin = %q", got)
	}
	if got := JoinHeadlessBin(nil, "agent"); got != "agent" {
		t.Errorf("没有前缀时 JoinHeadlessBin = %q", got)
	}
}

func TestValidHeadlessBinWithEnvPrefix(t *testing.T) {
	for _, b := range []string{
		"GROK_TITLE_REFRESH=0 agent", "FOO=1 ~/.local/bin/agent", "A=1 B=2 /opt/agent", "http_proxy=http://127.0.0.1:7890 agent", "FOO= agent",
		"FOO=1 /bin/bash", // 与没有前缀时一样：POSIX 路径形式的 shell 名一直是放行的
	} {
		if !ValidHeadlessBin(b) {
			t.Errorf("ValidHeadlessBin(%q) 应合法", b)
		}
	}
	for _, b := range []string{
		"FOO=1", "FOO=1 ", "FOO=1 agent --x", "FOO=1 agent;rm", "FOO=1 a b",
		// 前缀后面仍不能是前缀命令与 shell
		"FOO=1 env", "FOO=1 sudo", "FOO=1 bash", "FOO=1 sh", "FOO=1 cd", "FOO=1 cmd", "FOO=1 powershell", "FOO=1 pwsh", "FOO=1 wsl",
		// 前缀只有 Linux / macOS 的写法：后面是 Windows 的命令名与路径一律不合法
		`FOO=1 C:\tools\agent.cmd`, `FOO=1 D:\agent`,
		// 变量本身不合法
		"FOO=a$b agent", "LD_PRELOAD=/x agent", "PATH=/x agent", "RELAYMESH_X=1 agent", "A=1 A=2 agent",
		// 名字不合法的不算前缀，整段当成可执行文件，仍然不合法
		"FOO-BAR=1 agent", "1FOO=1 agent",
	} {
		if ValidHeadlessBin(b) {
			t.Errorf("ValidHeadlessBin(%q) 应不合法", b)
		}
	}
}

func TestNormalizeHeadlessRunEnvPrefix(t *testing.T) {
	base := func(bin string) HeadlessRun { return HeadlessRun{Bin: bin, WorkflowID: "wf-1"} }

	// 规整：词之间只隔一个空格，首尾空白去掉。
	r, err := NormalizeHeadlessRun(base("  GROK_TITLE_REFRESH=0 \t HTTPS_PROXY=http://h:1   agent  "))
	if err != nil || r.Bin != "GROK_TITLE_REFRESH=0 HTTPS_PROXY=http://h:1 agent" {
		t.Fatalf("规整后 Bin = %q (%v)", r.Bin, err)
	}
	// 再规整一次不变（幂等）；EffectiveBin 原样给出整栏，拼装器自己拆。
	if r2, err := NormalizeHeadlessRun(r); err != nil || r2.Bin != r.Bin || r.EffectiveBin() != r.Bin {
		t.Fatalf("规整不是幂等的：%q → %q (%v)", r.Bin, r2.Bin, err)
	}
	// 没有前缀的写法一个字都不变（含 Windows 路径里的空格）。
	for _, b := range []string{"agent", "~/.local/bin/agent", `C:\Program Files\Cursor Agent\agent.exe`} {
		if r, err := NormalizeHeadlessRun(base(b)); err != nil || r.Bin != b {
			t.Errorf("没有前缀的 %q 被改了：%q (%v)", b, r.Bin, err)
		}
	}

	// 写错的：错误点名变量与原因，面向用户。
	for _, tc := range []struct{ bin, want string }{
		{"LD_PRELOAD=/x agent", "LD_PRELOAD"},
		{"FOO=$HOME agent", "FOO"},
		{"FOO=1", "后面要写命令或路径"},
		{"FOO=1 env", "前缀命令"},
		{"FOO=1 C:\\tools\\agent.cmd", "命令名或路径"},
	} {
		if _, err := NormalizeHeadlessRun(base(tc.bin)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q 应报错并包含 %q：%v", tc.bin, tc.want, err)
		}
	}
	// 错误里给出怎么写：没写前缀时的通用提示带上示例，写错前缀时说明是环境变量的问题。
	if _, err := NormalizeHeadlessRun(base("agent --x")); err == nil || !strings.Contains(err.Error(), "GROK_TITLE_REFRESH=0 agent") {
		t.Errorf("通用提示应带环境变量前缀的写法示例：%v", err)
	}
	if _, err := NormalizeHeadlessRun(base("FOO=a;b agent")); err == nil || !strings.Contains(err.Error(), "环境变量") {
		t.Errorf("变量写错应说明是环境变量的问题：%v", err)
	}

	// 整栏（前缀 + 命令）一起算长度：上限 256。
	ok := "FOO=" + strings.Repeat("x", 100) + " BAR=" + strings.Repeat("y", 100) + " /opt/agent" // 约 218 个字
	if _, err := NormalizeHeadlessRun(base(ok)); err != nil {
		t.Errorf("218 个字左右的整栏应合法：%v", err)
	}
	tooLong := ok + "/" + strings.Repeat("z", 60)
	if _, err := NormalizeHeadlessRun(base(tooLong)); err == nil || !strings.Contains(err.Error(), "最长 256") {
		t.Errorf("超过 256 个字应拒绝并写明上限：%v", err)
	}

	// Cursor SDK 引擎的可执行文件是垫片路径，不带前缀；CLI 引擎可以。
	sdk := base("FOO=1 ~/.local/bin/relaymesh-sdk-agent")
	sdk.Engine = HeadlessEngineSDK
	if _, err := NormalizeHeadlessRun(sdk); err == nil || !strings.Contains(err.Error(), "SDK 引擎") || !strings.Contains(err.Error(), "~/.profile") {
		t.Errorf("SDK 引擎带前缀应拒绝并说明怎么办：%v", err)
	}
	sdk.Bin = "~/.local/bin/relaymesh-sdk-agent"
	if _, err := NormalizeHeadlessRun(sdk); err != nil {
		t.Errorf("SDK 引擎不带前缀应照常通过：%v", err)
	}
	cli := base("FOO=1 agent")
	cli.Engine = HeadlessEngineCLI
	if _, err := NormalizeHeadlessRun(cli); err != nil {
		t.Errorf("CLI 引擎带前缀应通过：%v", err)
	}
}
