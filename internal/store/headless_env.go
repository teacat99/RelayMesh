package store

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// 非交互续聊的「可执行文件」可以带环境变量前缀（#432）：`GROK_TITLE_REFRESH=0 agent`。
//
// 它不是新字段，仍是 HeadlessRun.Bin 这一个字符串；前缀只在 Linux / macOS 主机的 Cursor CLI 引擎上有意义——
// 拼装器（internal/terminal 的 headlessCmd）把每个值放进 shell 的单引号再接上命令：`GROK_TITLE_REFRESH='0' agent -p …`，
// 经主机的 `bash -l -c` 执行时就是普通的前缀赋值，只对这一条命令生效。
// 命令仍然只由已校验的字段拼出：变量名与值都是很窄的字符集，没有空白、引号、变量展开，所以不需要、也不做任何 shell 解析。
// Windows 主机（PowerShell 的写法不同）与 Cursor SDK 引擎（可执行文件是垫片的路径）明确拒绝，不会默默忽略。
const (
	// MaxHeadlessEnvVars 是一条预设的可执行文件前缀里最多几个「变量=值」。
	MaxHeadlessEnvVars = 8
	// MaxHeadlessEnvNameRunes / MaxHeadlessEnvValueRunes 是单个变量名与变量值的最大长度（按字符数）。
	MaxHeadlessEnvNameRunes  = 64
	MaxHeadlessEnvValueRunes = 128
)

var (
	// headlessEnvNameRe 是变量名允许的写法：字母、数字、下划线，不以数字开头（大小写都行：http_proxy 这类小写名很常见）。
	headlessEnvNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// headlessEnvValueRe 是变量值允许的字符：不含空白、引号、$、反引号、分号、~ 等，所以值放进单引号之前不需要任何转义，
	// 也不会在主机的 shell 里被展开。允许为空（`FOO=` 表示设成空串）。
	headlessEnvValueRe = regexp.MustCompile(`^[A-Za-z0-9_.,:/@%+=-]*$`)
)

// headlessEnvDeniedExact 是不能在预设里改的变量名（大写后比较）：它们会改变命令查找、shell 或加载器的行为，
// 或者是 Hub 自己的通道。名单不求穷尽——真正的边界是保存与运行预设都要刚刚解锁，可执行文件本来也能指向主机上的任何路径；
// 这里只挡最常见的「一个变量就能让别的程序被带进来」的写法。
var headlessEnvDeniedExact = map[string]bool{
	"PATH": true, "ENV": true, "IFS": true, "SHELLOPTS": true, "BASHOPTS": true, "PS4": true, "PROMPT_COMMAND": true,
	"NODE_OPTIONS": true,
}

// headlessEnvDeniedPrefix 是不能在预设里改的变量名前缀（大写后比较）；RELAYMESH_ 开头的在 headlessEnvDenied 里单独说明原因。
var headlessEnvDeniedPrefix = []string{"LD_", "DYLD_", "BASH_"}

// HeadlessEnvVar 是可执行文件前缀里的一个「变量=值」。
type HeadlessEnvVar struct {
	Name  string
	Value string
}

// headlessEnvDenied 判断一个变量名能不能写进预设；不能时返回一句原因（可直接接在「变量 X」后面），能就返回空串。
func headlessEnvDenied(name string) string {
	up := strings.ToUpper(name)
	if strings.HasPrefix(up, "RELAYMESH_") {
		return "是 Hub 自己的通道与令牌用的变量，预设里不能改"
	}
	if headlessEnvDeniedExact[up] {
		return "会改变命令查找或 shell / 运行时的行为，预设里不能改"
	}
	for _, p := range headlessEnvDeniedPrefix {
		if strings.HasPrefix(up, p) {
			return "会改变程序的加载方式或 shell 的行为，预设里不能改"
		}
	}
	return ""
}

// headlessBinWord 取出 s 开头的一个词（以空格或制表符为界），返回这个词和它后面的部分（已去掉词后的空白）。
func headlessBinWord(s string) (word, rest string) {
	i := strings.IndexAny(s, " \t")
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimLeft(s[i:], " \t")
}

// HeadlessBinHasEnvPrefix 判断「可执行文件」是不是以「变量=值」开头（只看第一个词的写法，不校验内容）：
// 运行前核对主机系统时用它给出「Windows 主机不支持」这样明确的原因，而不是笼统的「写法不合法」。
func HeadlessBinHasEnvPrefix(bin string) bool {
	word, _ := headlessBinWord(strings.TrimLeft(bin, " \t"))
	name, _, ok := strings.Cut(word, "=")
	return ok && headlessEnvNameRe.MatchString(name)
}

// SplitHeadlessBin 把「可执行文件」一栏拆成环境变量前缀与可执行文件本身：`[变量=值 …] <命令或路径>`，词之间用空格或制表符隔开。
//
// 第一个词不是「变量=值」的写法时原样返回（环境变量为空，可执行文件就是整个字符串，包括 Windows 路径里的空格）：
// 没有前缀的写法从这里经过不会有任何变化。前缀里的变量名、值、个数与名单（见上）出错时返回面向用户的一句话；
// 返回的可执行文件只是「前缀之后剩下的部分」，它本身合不合法由调用方按原来的规则校验。
func SplitHeadlessBin(bin string) (env []HeadlessEnvVar, exe string, err error) {
	rest := strings.TrimLeft(bin, " \t")
	seen := map[string]bool{}
	for {
		word, after := headlessBinWord(rest)
		name, value, ok := strings.Cut(word, "=")
		if !ok || !headlessEnvNameRe.MatchString(name) {
			break
		}
		switch {
		case len(env) >= MaxHeadlessEnvVars:
			return nil, "", fmt.Errorf("环境变量最多 %d 个", MaxHeadlessEnvVars)
		case utf8.RuneCountInString(name) > MaxHeadlessEnvNameRunes:
			return nil, "", fmt.Errorf("变量名 %s… 最长 %d 个字", string([]rune(name)[:8]), MaxHeadlessEnvNameRunes)
		case headlessEnvDenied(name) != "":
			return nil, "", fmt.Errorf("变量 %s %s", name, headlessEnvDenied(name))
		case seen[name]:
			return nil, "", fmt.Errorf("变量 %s 写了不止一次", name)
		case utf8.RuneCountInString(value) > MaxHeadlessEnvValueRunes:
			return nil, "", fmt.Errorf("变量 %s 的值最长 %d 个字", name, MaxHeadlessEnvValueRunes)
		case !headlessEnvValueRe.MatchString(value):
			return nil, "", fmt.Errorf("变量 %s 的值只能含字母、数字和 _ . , : / @ %% + = -（不能有空格、引号、$、反引号、分号、~ 等）", name)
		}
		seen[name] = true
		env = append(env, HeadlessEnvVar{Name: name, Value: value})
		rest = after
	}
	if len(env) == 0 {
		return nil, bin, nil
	}
	exe = strings.TrimRight(rest, " \t")
	if exe == "" {
		return nil, "", fmt.Errorf("环境变量后面要写命令或路径，例如 %s=%s agent", env[0].Name, env[0].Value)
	}
	return env, exe, nil
}

// JoinHeadlessBin 是 SplitHeadlessBin 的反向：用单个空格把「变量=值」和可执行文件接成规整的一栏。
func JoinHeadlessBin(env []HeadlessEnvVar, exe string) string {
	parts := make([]string, 0, len(env)+1)
	for _, e := range env {
		parts = append(parts, e.Name+"="+e.Value)
	}
	parts = append(parts, exe)
	return strings.Join(parts, " ")
}
