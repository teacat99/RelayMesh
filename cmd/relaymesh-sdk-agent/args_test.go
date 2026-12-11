package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
)

func envOf(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

// hubArgs 是 Hub 实际拼出的命令行（除了 <bin>）。
func hubArgs(extra ...string) []string {
	args := []string{"-p"}
	args = append(args, extra...)
	return append(args, "--approve-mcps", "--trust", "--model", "composer-2", "--force", "--workspace", "/ws/proj", "--output-format", "stream-json", "修一下 bug")
}

func TestParseArgsHubCommandLine(t *testing.T) {
	o, err := parseArgs(hubArgs(), envOf())
	if err != nil {
		t.Fatal(err)
	}
	if o.cmd != cmdRun || o.prompt != "修一下 bug" || o.workspace != "/ws/proj" || o.model != "composer-2" {
		t.Errorf("解析结果不对：%+v", o)
	}
	if o.max != sdkbridge.MaxOff || o.resume != "" || o.cont {
		t.Errorf("默认应是新会话、Max 关闭：%+v", o)
	}
	if o.maxRuns != defaultMaxRuns || o.rssMB != defaultRSSLimitMB || o.keyInEnv {
		t.Errorf("默认值不对（Key 默认不放进桥的环境）：%+v", o)
	}

	o, err = parseArgs(hubArgs("--resume", "agent-123"), envOf())
	if err != nil || o.resume != "agent-123" {
		t.Errorf("--resume：%+v %v", o, err)
	}
	o, err = parseArgs(hubArgs("--continue"), envOf())
	if err != nil || !o.cont {
		t.Errorf("--continue：%+v %v", o, err)
	}

	// 简写与别名：-m 是 --model，-f 是 --force，--print 是 -p；都不能被悄悄丢掉。
	o, err = parseArgs([]string{"--print", "-f", "-m", "short-model", "--workspace", "/w", "hi"}, envOf())
	if err != nil || o.model != "short-model" || o.prompt != "hi" {
		t.Errorf("简写参数：%+v %v", o, err)
	}
}

// 并发默认不设上限（用户 #20291：至少 8 路、不设硬上限）：这里直接写 0，不用常量，免得常量被改了测试跟着一起改。
func TestParseArgsConcurrencyIsUnlimitedByDefault(t *testing.T) {
	o, err := parseArgs(hubArgs(), envOf())
	if err != nil {
		t.Fatal(err)
	}
	if o.maxRuns != 0 {
		t.Errorf("没有设置时并发上限应该是 0（不限），实际 %d", o.maxRuns)
	}
	cases := []struct {
		name string
		args []string
		env  []string
		want int
	}{
		{"环境变量设软上限 8", hubArgs(), []string{"RELAYMESH_SDK_MAX_RUNS", "8"}, 8},
		{"环境变量显式写 0 仍是不限", hubArgs(), []string{"RELAYMESH_SDK_MAX_RUNS", "0"}, 0},
		{"命令行盖过环境变量", hubArgs("--max-runs", "8"), []string{"RELAYMESH_SDK_MAX_RUNS", "2"}, 8},
		{"命令行写 0 盖过环境变量的上限", hubArgs("--max-runs", "0"), []string{"RELAYMESH_SDK_MAX_RUNS", "2"}, 0},
	}
	for _, c := range cases {
		o, err := parseArgs(c.args, envOf(c.env...))
		if err != nil {
			t.Errorf("%s：%v", c.name, err)
			continue
		}
		if o.maxRuns != c.want {
			t.Errorf("%s：并发上限 = %d，想要 %d", c.name, o.maxRuns, c.want)
		}
	}
}

// 单个运行的桥内存上限默认放宽到 4096 MB（#400，用户 #20749：先保证运行，资源的优化按后续实际占用观测再定）：这里直接写数字，不用常量。
// Hub 预设里的默认（store.DefaultSDKRSSLimitMB）与命令金样里的 --rss-limit-mb 也是 4096，改默认时要一起改。
func TestParseArgsRSSLimitDefaultIsLenient(t *testing.T) {
	o, err := parseArgs(hubArgs(), envOf())
	if err != nil {
		t.Fatal(err)
	}
	if o.rssMB != 4096 {
		t.Errorf("没有设置时桥内存上限应该是 4096 MB，实际 %d", o.rssMB)
	}
	for _, c := range []struct {
		name string
		args []string
		env  []string
		want int
	}{
		{"环境变量调高", hubArgs(), []string{"RELAYMESH_SDK_RSS_LIMIT_MB", "8192"}, 8192},
		{"环境变量写 0 = 不限", hubArgs(), []string{"RELAYMESH_SDK_RSS_LIMIT_MB", "0"}, 0},
		{"命令行盖过环境变量（Hub 总是明写，不受主机环境影响）", hubArgs("--rss-limit-mb", "4096"), []string{"RELAYMESH_SDK_RSS_LIMIT_MB", "1536"}, 4096},
		{"命令行写 0 盖过环境变量的上限", hubArgs("--rss-limit-mb", "0"), []string{"RELAYMESH_SDK_RSS_LIMIT_MB", "1536"}, 0},
	} {
		o, err := parseArgs(c.args, envOf(c.env...))
		if err != nil {
			t.Errorf("%s：%v", c.name, err)
			continue
		}
		if o.rssMB != c.want {
			t.Errorf("%s：桥内存上限 = %d，想要 %d", c.name, o.rssMB, c.want)
		}
	}
}

func TestParseArgsPromptShapes(t *testing.T) {
	base := []string{"--model", "m", "--workspace", "/w"}
	cases := []struct {
		name   string
		args   []string
		prompt string
	}{
		{"以 - 开头且带空白的提示词", append(append([]string{}, base...), "--help me fix this"), "--help me fix this"},
		{"-- 之后的一切都是提示词", append(append([]string{}, base...), "--", "-1 不是合法下标"), "-1 不是合法下标"},
		{"-- 之后单个以 - 开头的词", append(append([]string{}, base...), "--", "-v"), "-v"},
		{"等号写法的值里有空格", []string{"--model=m", "--workspace=/w with space", "hi"}, "hi"},
		{"含等号的提示词", append(append([]string{}, base...), "a=b 然后 c=d"), "a=b 然后 c=d"},
		{"多行提示词", append(append([]string{}, base...), "第一行\n第二行 \"引号\" $HOME"), "第一行\n第二行 \"引号\" $HOME"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o, err := parseArgs(tc.args, envOf())
			if err != nil {
				t.Fatal(err)
			}
			if o.prompt != tc.prompt {
				t.Errorf("prompt = %q，想要 %q", o.prompt, tc.prompt)
			}
		})
	}
	o, _ := parseArgs([]string{"--model=m", "--workspace=/w with space", "hi"}, envOf())
	if o.workspace != "/w with space" {
		t.Errorf("等号写法应保留值里的空格：%q", o.workspace)
	}
}

func TestParseArgsRejections(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		contains string
	}{
		{"不认识的参数", hubArgs("--sandbox"), "不认识的参数"},
		{"不认识的短参数", hubArgs("-z"), "不认识的参数"},
		{"没有提示词", []string{"-p", "--model", "m", "--workspace", "/w"}, "缺少提示词"},
		{"两个位置参数", []string{"--model", "m", "--workspace", "/w", "a", "b"}, "只能有一个"},
		{"空提示词", []string{"--model", "m", "--workspace", "/w", "  "}, "不能为空"},
		{"输出格式不支持", []string{"--model", "m", "--workspace", "/w", "--output-format", "json", "hi"}, "只输出 stream-json"},
		{"没有工作目录", []string{"--model", "m", "hi"}, "--workspace"},
		{"没有模型", []string{"--workspace", "/w", "hi"}, "没有指定模型"},
		{"resume 与 continue", hubArgs("--resume", "x", "--continue"), "不能同时"},
		{"resume 的值为空", hubArgs("--resume="), "不能为空"},
		{"值参数缺值", []string{"--workspace"}, "缺少值"},
		{"布尔参数带值", hubArgs("--force=yes"), "不接受值"},
		{"--max 不是 on / off", hubArgs("--max", "maybe"), "--max"},
		{"model-param 格式错", hubArgs("--model-param", "novalue"), "--model-param"},
		{"max-runs 不是整数", hubArgs("--max-runs", "many"), "--max-runs"},
		{"max-runs 为负", hubArgs("--max-runs", "-1"), "--max-runs"},
		{"rss 上限不是整数", hubArgs("--rss-limit-mb", "big"), "--rss-limit-mb"},
		{"models 带位置参数", []string{"models", "extra"}, "不接受位置参数"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseArgs(tc.args, envOf())
			if err == nil {
				t.Fatalf("应该报错")
			}
			if _, ok := err.(*argError); !ok {
				t.Errorf("应是用法错误（退出码 2），得到 %T", err)
			}
			if !strings.Contains(err.Error(), tc.contains) {
				t.Errorf("错误 %q 应包含 %q", err.Error(), tc.contains)
			}
		})
	}
}

func TestParseArgsEnvironmentDefaultsAndOverrides(t *testing.T) {
	env := envOf(
		"RELAYMESH_SDK_MODEL", "env-model",
		"RELAYMESH_SDK_MAX", "on",
		"RELAYMESH_SDK_MODEL_PARAMS", "effort=high, tier=fast",
		"RELAYMESH_SDK_BRIDGE_BIN", "/opt/bridge",
		"RELAYMESH_SDK_BRIDGE_SHA256", "abc123",
		"RELAYMESH_SDK_KEY_FILE", "/keys/k",
		"RELAYMESH_SDK_STATE_DIR", "/state",
		"RELAYMESH_SDK_MAX_RUNS", "5",
		"RELAYMESH_SDK_RSS_LIMIT_MB", "2048",
		"RELAYMESH_SDK_PASS_ENV", "HTTPS_PROXY, MY_CA",
		"RELAYMESH_SDK_KEY_IN_ENV", "on",
	)
	// 只靠环境：不给 --model 也行。
	o, err := parseArgs([]string{"--workspace", "/w", "hi"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if o.model != "env-model" || o.max != sdkbridge.MaxOn || o.bridgeBin != "/opt/bridge" || o.bridgeSHA != "abc123" ||
		o.keyFile != "/keys/k" || o.stateDir != "/state" || o.maxRuns != 5 || o.rssMB != 2048 || !o.keyInEnv {
		t.Errorf("环境变量没有生效：%+v", o)
	}
	if !reflect.DeepEqual(o.passEnv, []string{"HTTPS_PROXY", "MY_CA"}) {
		t.Errorf("passEnv = %v", o.passEnv)
	}
	if !reflect.DeepEqual(o.params, []sdkbridge.ModelParam{{ID: "effort", Value: "high"}, {ID: "tier", Value: "fast"}}) {
		t.Errorf("模型参数 = %v", o.params)
	}

	// 命令行覆盖环境；同一个模型参数 id 以命令行为准，其余保留。
	o, err = parseArgs([]string{"--workspace", "/w", "--model", "cli-model", "--max", "off", "--model-param", "effort=low", "--model-param", "extra=1",
		"--bridge-bin", "/cli/bridge", "--key-file", "/cli/key", "--state-dir", "/cli/state", "--max-runs", "1", "--rss-limit-mb", "0", "hi"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if o.model != "cli-model" || o.max != sdkbridge.MaxOff || o.bridgeBin != "/cli/bridge" || o.keyFile != "/cli/key" ||
		o.stateDir != "/cli/state" || o.maxRuns != 1 || o.rssMB != 0 {
		t.Errorf("命令行没有覆盖环境：%+v", o)
	}
	want := []sdkbridge.ModelParam{{ID: "effort", Value: "low"}, {ID: "tier", Value: "fast"}, {ID: "extra", Value: "1"}}
	if !reflect.DeepEqual(o.params, want) {
		t.Errorf("模型参数 = %v，想要 %v", o.params, want)
	}
}

// Max 状态默认在发请求之前用公开目录核对（官方桥的目录不带 Max 标记）：默认严格、地址是官方的；
// 只有明写 off 才跳过，地址只能靠环境变量换（Key 会发给它，所以 https 校验在运行入口那一层做，见 sdkbridge 的测试）。
func TestParseArgsMaxCheckAndBackendURL(t *testing.T) {
	o, err := parseArgs(hubArgs(), envOf())
	if err != nil {
		t.Fatal(err)
	}
	if o.maxCheck != sdkbridge.MaxCheckStrict || o.backendURL != sdkbridge.DefaultBackendURL {
		t.Errorf("默认应是严格核对 + 官方目录地址：%v %q", o.maxCheck, o.backendURL)
	}
	for _, tc := range []struct {
		name string
		env  []string
		want sdkbridge.MaxCheck
	}{
		{"off 跳过核对", []string{"RELAYMESH_SDK_MAX_CHECK", "off"}, sdkbridge.MaxCheckOff},
		{"大小写与空白不敏感", []string{"RELAYMESH_SDK_MAX_CHECK", "  OFF "}, sdkbridge.MaxCheckOff},
		{"strict 显式写", []string{"RELAYMESH_SDK_MAX_CHECK", "strict"}, sdkbridge.MaxCheckStrict},
		{"空串等于默认（严格）", []string{"RELAYMESH_SDK_MAX_CHECK", "  "}, sdkbridge.MaxCheckStrict},
	} {
		o, err := parseArgs(hubArgs(), envOf(tc.env...))
		if err != nil || o.maxCheck != tc.want {
			t.Errorf("%s：maxCheck = %v（%v），想要 %v", tc.name, o.maxCheck, err, tc.want)
		}
	}
	o, err = parseArgs(hubArgs(), envOf("RELAYMESH_SDK_BACKEND_URL", " https://backend.example.test/base "))
	if err != nil || o.backendURL != "https://backend.example.test/base" {
		t.Errorf("目录地址应取环境变量并去掉空白：%q %v", o.backendURL, err)
	}
	o, err = parseArgs(hubArgs(), envOf("RELAYMESH_SDK_BACKEND_URL", "   "))
	if err != nil || o.backendURL != sdkbridge.DefaultBackendURL {
		t.Errorf("空白的目录地址应回到官方地址：%q %v", o.backendURL, err)
	}
}

func TestParseArgsBadEnvironment(t *testing.T) {
	for _, tc := range []struct{ name, key, val string }{
		{"max check", "RELAYMESH_SDK_MAX_CHECK", "maybe"},
		{"max", "RELAYMESH_SDK_MAX", "sometimes"},
		{"model params", "RELAYMESH_SDK_MODEL_PARAMS", "oops"},
		{"max runs", "RELAYMESH_SDK_MAX_RUNS", "x"},
		{"rss", "RELAYMESH_SDK_RSS_LIMIT_MB", "-5"},
		{"key in env", "RELAYMESH_SDK_KEY_IN_ENV", "perhaps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseArgs(hubArgs(), envOf(tc.key, tc.val))
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("环境变量 %s=%q 应报错并点名变量：%v", tc.key, tc.val, err)
			}
		})
	}
}

func TestParseArgsSubcommands(t *testing.T) {
	o, err := parseArgs([]string{"models", "--workspace", "/w"}, envOf())
	if err != nil || o.cmd != cmdModels || o.workspace != "/w" {
		t.Errorf("models：%+v %v", o, err)
	}
	if o, err = parseArgs([]string{"version"}, envOf()); err != nil || o.cmd != cmdVersion {
		t.Errorf("version：%+v %v", o, err)
	}
	if o, err = parseArgs([]string{"--version"}, envOf()); err != nil || o.cmd != cmdVersion {
		t.Errorf("--version：%+v %v", o, err)
	}
	for _, a := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		if o, err = parseArgs(a, envOf()); err != nil || o.cmd != cmdHelp {
			t.Errorf("%v：%+v %v", a, o, err)
		}
	}
	// 子命令只在第一个参数位置才算：提示词恰好叫 models 时仍是提示词。
	o, err = parseArgs([]string{"-p", "--model", "m", "--workspace", "/w", "models"}, envOf())
	if err != nil || o.cmd != cmdRun || o.prompt != "models" {
		t.Errorf("最后一个位置参数叫 models 应是提示词：%+v %v", o, err)
	}
	// version / help 不要求别的参数齐全，但不认识的参数仍然报错。
	if _, err = parseArgs([]string{"version", "--bogus"}, envOf()); err == nil {
		t.Errorf("version 后面的不认识的参数也应报错")
	}
}

func TestEnvLookupFirstWins(t *testing.T) {
	get := envLookup([]string{"A=1", "B=2=3", "A=9", "NOEQUALS"})
	if get("A") != "1" || get("B") != "2=3" || get("NOEQUALS") != "" || get("MISSING") != "" {
		t.Errorf("envLookup 不对：A=%q B=%q", get("A"), get("B"))
	}
}
