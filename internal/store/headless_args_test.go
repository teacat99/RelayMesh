package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// 非交互续聊预设的「额外参数」（#435，headless_args.go）：拆分、校验、规整、存档形态。
// 它守住三件事：①写进去的每个参数拆出来都是一个字面量（引号只是分组语法，没有展开）；②Hub 自己管的参数与会骗过命令识别的写法被拒绝；
// ③没写额外参数的预设存档与以前一个字节不差。拼进命令、Windows / SDK 的拒绝、预览在 internal/terminal。

func TestParseHeadlessExtraArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want []string
	}{
		{"空", "", nil},
		{"只有空白", " \t  ", nil},
		{"一个开关", "--no-wait-for-background", []string{"--no-wait-for-background"}},
		{"首尾空白与多个空格、制表符", "  --a \t  --b   --c  ", []string{"--a", "--b", "--c"}},
		{"选项加值", "--max-turns 5 --no-memory", []string{"--max-turns", "5", "--no-memory"}},
		{"等号写法是一个参数", "--max-turns=5", []string{"--max-turns=5"}},
		{"双引号里的空格", `--add-dir "/tmp/a b" --x`, []string{"--add-dir", "/tmp/a b", "--x"}},
		{"单引号里的空格", `--rules 'be brief'`, []string{"--rules", "be brief"}},
		{"双引号里的单引号", `--rules "it's fine"`, []string{"--rules", "it's fine"}},
		{"单引号里的双引号", `--rules 'say "hi"'`, []string{"--rules", `say "hi"`}},
		{"引号在参数中间（与 shell 一样拼成一个）", `--rules=a" b "c`, []string{"--rules=a b c"}},
		{"带等号的值里有空格", `--rules="a b"`, []string{"--rules=a b"}},
		// 引号只是分组：$、反引号、分号、管道、重定向、反斜杠、通配符都是字面量，不展开；拼命令时每个参数各自放进单引号。
		{"美元符与命令替换是字面量", `--x '$(rm -rf /)' --y "$HOME" --z '` + "`id`" + `'`, []string{"--x", "$(rm -rf /)", "--y", "$HOME", "--z", "`id`"}},
		{"分号 与号 管道 重定向是普通字符", `--x a;b --y a&&b --z a|b --w a>b`, []string{"--x", "a;b", "--y", "a&&b", "--z", "a|b", "--w", "a>b"}},
		{"单独的分号也只是一个参数", `--x ;`, []string{"--x", ";"}},
		{"反斜杠没有转义作用", `--x a\b --y 'c\'`, []string{"--x", `a\b`, "--y", `c\`}},
		{"通配符与波浪号不展开", `--x *.go --y ~/a`, []string{"--x", "*.go", "--y", "~/a"}},
		{"中文值", `--rules "请简短回答"`, []string{"--rules", "请简短回答"}},
		// 名字与保留参数只是前缀相同、不相等：放行。
		{"名字只是以保留参数开头", `--model-alias x --workspace-x --cwd-hint`, []string{"--model-alias", "x", "--workspace-x", "--cwd-hint"}},
		{"别的短参数", `-v -h`, []string{"-v", "-h"}},
		{"值里出现保留参数的字样但没有空格", `--x=--resume`, []string{"--x=--resume"}},
	} {
		got, err := ParseHeadlessExtraArgs(tc.in)
		if err != nil {
			t.Errorf("%s：%q 不该出错：%v", tc.name, tc.in, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s：ParseHeadlessExtraArgs(%q)\n got %#v\nwant %#v", tc.name, tc.in, got, tc.want)
		}
	}

	// 出错的写法：错误是一句面向用户的话，点名出问题的参数。
	long := func(n int) string { return strings.Repeat("x", n) }
	for _, tc := range []struct {
		name string
		in   string
		want string // 错误里应包含的片段
	}{
		// Hub 自己拼进命令的参数：名字、别名、等号写法、短参数连写的值都要认。
		{"-p", "-p", "「-p」"},
		{"--print", "--print", "「--print」"},
		{"--single", "--single", "「--single」"},
		{"--resume", "--resume abc", "「--resume」"},
		{"--resume= 写法", "--resume=abc", "「--resume」"},
		{"-r", "-r abc", "「-r」"},
		{"--continue", "--continue", "「--continue」"},
		{"-c", "-c", "「-c」"},
		{"-m 连写值", "-mgrok-4", "「-m」"},
		{"--model", "--model x", "「--model」"},
		{"--model= 写法", "--model=x", "「--model」"},
		{"--force", "--force", "「--force」"},
		{"--trust", "--trust", "「--trust」"},
		{"--approve-mcps", "--approve-mcps", "「--approve-mcps」"},
		{"--workspace", "--workspace /tmp", "「--workspace」"},
		{"--workspace= 写法", "--workspace=/tmp", "「--workspace」"},
		{"--cwd", "--cwd /tmp", "「--cwd」"},
		{"--output-format", "--output-format json", "「--output-format」"},
		{"--output-format= 写法", "--output-format=json", "「--output-format」"},
		{"裸的 --", "--", "「--」"},
		{"排在后面的保留参数也要抓到", "--no-wait-for-background --model x", "「--model」"},
		{"引号包着的保留参数也是参数", `"--resume" abc`, "「--resume」"},
		// 写法问题。
		{"第一个不是选项", "no-wait", "以 - 开头"},
		{"第一个是值", "5 --x", "以 - 开头"},
		{"单引号没关", "--x 'abc", "引号没有成对"},
		{"双引号没关", `--x "abc`, "引号没有成对"},
		{"空的参数（双引号）", `--x ""`, "空的参数"},
		{"空的参数（单引号）", `--x ''`, "空的参数"},
		{"全角空格", "--x\u3000--y", "不是普通空格"},
		{"不换行空格", "--x\u00a0--y", "不是普通空格"},
		{"换行", "--x\n--y", "只能是一行"},
		{"回车", "--x\r--y", "只能是一行"},
		{"控制字符", "--x\x00", "只能是一行"},
		{"引号里的换行", "--x 'a\nb'", "只能是一行"},
		// 数量与长度。
		{"17 个参数", strings.TrimSpace(strings.Repeat("--a ", 17)), "最多 16 个"},
		{"单个参数 201 个字", "--x=" + long(197), "最长 200"},
		{"整行 1001 个字", strings.Repeat(long(199)+" ", 5) + "-x", "最长 1000"},
		// 值里带空格又出现了会被命令识别误认的字样：Hub 读命令文本来认对话来源与引擎。
		{"空格加 --resume 的值", `--rules "a --resume abc"`, "--resume"},
		{"空格加 --continue 的值", `--rules "x --continue y"`, "--continue"},
		{"空格加 --output-format 的值", `--rules "x --output-format stream-json --mode agent"`, "--output-format"},
		{"值以 --resume 开头且带空格", `--rules "--resume abc"`, "--resume"},
	} {
		got, err := ParseHeadlessExtraArgs(tc.in)
		if err == nil || !strings.Contains(err.Error(), tc.want) || got != nil {
			t.Errorf("%s：ParseHeadlessExtraArgs(%q) 应报错并包含 %q，得到 %#v err=%v", tc.name, tc.in, tc.want, got, err)
		}
	}

	// 边界上的合法写法：16 个参数、单个 200 个字、整行 1000 个字。
	if got, err := ParseHeadlessExtraArgs(strings.TrimSpace(strings.Repeat("--a ", 16))); err != nil || len(got) != MaxHeadlessExtraArgs {
		t.Errorf("正好 %d 个参数应合法：n=%d err=%v", MaxHeadlessExtraArgs, len(got), err)
	}
	if got, err := ParseHeadlessExtraArgs("--x=" + long(196)); err != nil || len(got) != 1 {
		t.Errorf("正好 %d 个字的参数应合法：%v", MaxHeadlessExtraArgRunes, err)
	}
	if line := strings.Repeat("--x="+long(195)+" ", 4) + "--x=" + long(196); len([]rune(line)) != MaxHeadlessExtraArgsRunes {
		t.Fatalf("测试数据有误：整行 %d 个字，想要 %d", len([]rune(line)), MaxHeadlessExtraArgsRunes)
	} else if got, err := ParseHeadlessExtraArgs(line); err != nil || len(got) != 5 {
		t.Errorf("正好 %d 个字的整行应合法：n=%d err=%v", MaxHeadlessExtraArgsRunes, len(got), err)
	}
	// 长度按字符数算，不是字节数：200 个中文的参数合法。
	if _, err := ParseHeadlessExtraArgs("--x=" + strings.Repeat("长", 196)); err != nil {
		t.Errorf("按字符数算长度，196 个中文加前缀正好 200 个字，应合法：%v", err)
	}

}

func TestNormalizeHeadlessRunExtraArgs(t *testing.T) {
	base := func(extra string) HeadlessRun { return HeadlessRun{WorkflowID: "wf-1", ExtraArgs: extra} }

	// 规整只去首尾空白：引号与参数之间的写法是用户的语法，原样留着；再规整一次不变。
	r, err := NormalizeHeadlessRun(base("  --no-wait-for-background  --add-dir \"/tmp/a b\"  "))
	if err != nil || r.ExtraArgs != `--no-wait-for-background  --add-dir "/tmp/a b"` {
		t.Fatalf("规整后 ExtraArgs = %q (%v)", r.ExtraArgs, err)
	}
	if r2, err := NormalizeHeadlessRun(r); err != nil || r2.ExtraArgs != r.ExtraArgs {
		t.Fatalf("规整不是幂等的：%q → %q (%v)", r.ExtraArgs, r2.ExtraArgs, err)
	}
	// 只有空白 = 没写。
	if r, err := NormalizeHeadlessRun(base(" \t ")); err != nil || r.ExtraArgs != "" {
		t.Fatalf("只有空白应规整成空：%q (%v)", r.ExtraArgs, err)
	}

	// 写错的：错误是一句面向用户的话（NormalizeHeadlessRun 已去掉通用前缀），点名「额外参数」与出问题的参数。
	for _, tc := range []struct{ in, want string }{
		{"--model x", "「--model」"},
		{"--force", "「--force」"},
		{"no-wait", "以 - 开头"},
		{"--x 'abc", "引号没有成对"},
		{`--rules "a --resume b"`, "--resume"},
	} {
		_, err := NormalizeHeadlessRun(base(tc.in))
		if err == nil || !strings.HasPrefix(err.Error(), "额外参数：") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q 应报错、点名额外参数并包含 %q：%v", tc.in, tc.want, err)
		}
	}

	// 引擎：CLI（含显式 cli）可以；SDK 引擎明确拒绝，不默默丢掉；SDK 不写额外参数照常通过。
	for _, engine := range []string{"", "cli", " CLI "} {
		cli := base("--no-wait-for-background")
		cli.Engine = engine
		if got, err := NormalizeHeadlessRun(cli); err != nil || got.ExtraArgs != "--no-wait-for-background" {
			t.Errorf("引擎 %q 带额外参数应通过且保留：%q (%v)", engine, got.ExtraArgs, err)
		}
	}
	sdk := base("--no-wait-for-background")
	sdk.Engine = HeadlessEngineSDK
	if _, err := NormalizeHeadlessRun(sdk); err == nil || !strings.Contains(err.Error(), "SDK") || !strings.Contains(err.Error(), "额外参数") {
		t.Errorf("SDK 引擎带额外参数应明确拒绝并说明原因：%v", err)
	}
	sdk.ExtraArgs = ""
	if _, err := NormalizeHeadlessRun(sdk); err != nil {
		t.Errorf("SDK 引擎不带额外参数应照常通过：%v", err)
	}
}

// 保存路径：预设里的额外参数经 UpsertTerminalLauncher 校验。写错的、SDK 引擎上写了的拒绝（ErrInvalidLauncher）且不落库；
// 写对的存取一致、只去首尾空白、不改调用方的数据；清空后再保存就是没有了。
func TestHeadlessLauncherExtraArgsSavePath(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	bad := okHeadless("h-bad", "坏的")
	bad.Run.ExtraArgs = "--model x"
	if _, _, err := st.UpsertTerminalLauncher(ctx, bad); !errors.Is(err, ErrInvalidLauncher) || !strings.Contains(err.Error(), "额外参数") || !strings.Contains(err.Error(), "「--model」") {
		t.Fatalf("写了 Hub 自己管的参数应拒绝并点名：%v", err)
	}
	sdk := okHeadless("h-sdk", "SDK")
	sdk.Run.Engine, sdk.Run.ExtraArgs = HeadlessEngineSDK, "--no-wait-for-background"
	if _, _, err := st.UpsertTerminalLauncher(ctx, sdk); !errors.Is(err, ErrInvalidLauncher) || !strings.Contains(err.Error(), "SDK") {
		t.Fatalf("SDK 引擎写了额外参数应拒绝并说明原因：%v", err)
	}
	if list, err := st.ListTerminalLaunchers(ctx); err != nil || len(list) != 0 {
		t.Fatalf("被拒绝的预设不该落库：%+v (%v)", list, err)
	}

	ok := okHeadless("h-ok", "好的")
	ok.Run.ExtraArgs = "  --no-wait-for-background --add-dir \"/tmp/a b\"  "
	list, created, err := st.UpsertTerminalLauncher(ctx, ok)
	if err != nil || !created || len(list) != 1 || list[0].Run == nil {
		t.Fatalf("写对的额外参数应保存成功：%+v created=%v err=%v", list, created, err)
	}
	if want := `--no-wait-for-background --add-dir "/tmp/a b"`; list[0].Run.ExtraArgs != want {
		t.Fatalf("规整后 ExtraArgs = %q，想要 %q", list[0].Run.ExtraArgs, want)
	}
	if ok.Run.ExtraArgs != "  --no-wait-for-background --add-dir \"/tmp/a b\"  " {
		t.Fatalf("规整改到了调用方的运行配置：%q", ok.Run.ExtraArgs)
	}
	again, err := st.ListTerminalLaunchers(ctx)
	if err != nil || len(again) != 1 || again[0].Run == nil || again[0].Run.ExtraArgs != list[0].Run.ExtraArgs {
		t.Fatalf("读回不一致：%+v (%v)", again, err)
	}

	cleared := okHeadless("h-ok", "好的")
	if list, created, err = st.UpsertTerminalLauncher(ctx, cleared); err != nil || created || len(list) != 1 || list[0].Run.ExtraArgs != "" {
		t.Fatalf("清空额外参数再保存应是修改、且没有额外参数：%+v created=%v err=%v", list, created, err)
	}
}

// 存档形态：没写额外参数的预设 JSON 里没有 extra_args（与升级前一个字节不差）；写了的存取一致；旧版本读到它会忽略。
func TestHeadlessRunExtraArgsJSONShape(t *testing.T) {
	plain, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Posture: "force"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(plain); strings.Contains(string(b), "extra_args") {
		t.Fatalf("没写额外参数的预设存档里不该出现 extra_args：%s", b)
	}

	with, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", ExtraArgs: `--no-wait-for-background --add-dir "/tmp/a b"`})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(with)
	if string(b) != `{"workflow_id":"w","extra_args":"--no-wait-for-background --add-dir \"/tmp/a b\""}` {
		t.Fatalf("写了额外参数的预设存档形态不对：%s", b)
	}
	var back HeadlessRun
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, with) {
		t.Fatalf("存取不一致：\n got %+v\nwant %+v", back, with)
	}

	// 旧存档（没有这个字段）读出来就是没写。
	var old HeadlessRun
	if err := json.Unmarshal([]byte(`{"bin":"agent","workflow_id":"w","auto_resume":true}`), &old); err != nil || old.ExtraArgs != "" {
		t.Fatalf("旧存档应读成没写额外参数：%+v (%v)", old, err)
	}
}
