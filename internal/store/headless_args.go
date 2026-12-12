package store

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 非交互续聊预设的「额外参数」（#435）：给命令行追加 CLI 自己的参数，例如 Grok CLI 的 --no-wait-for-background。
//
// 它不是命令：仍是 HeadlessRun 里的一个字符串字段（extra_args），语法是「用空格隔开的参数，含空格的值用单引号或双引号包起来」，
// 没有转义、没有变量展开、没有命令替换。拼装器（internal/terminal 的 headlessCmd）把它拆成参数列表，每个参数单独放进 shell 的单引号再接进命令，
// 所以参数里无论写了什么都只是字面量，不会引入新的 shell 注入面——预设仍然「只存选项、不存任意命令」。
//
// 边界（与环境变量前缀 #432 同一思路）：
//   - Hub 自己拼进命令的参数（对话来源、模型、权限姿态、目录、输出格式）不许在这里写：它们有自己的选项，
//     而且命令的运行分类与对话识别是读命令文本的（isSDKCommand、resumeArgRe、continueArgRe），不能被参数里的字样骗过；
//   - Hub 不维护「允许的参数」名单：CLI 会升级、有隐藏参数，名单会很快过时；Hub 不解释这些参数，只保证它们原样、单独地交给 CLI；
//   - 只在 Linux / macOS 主机的 CLI 引擎上有意义：Windows 主机（PowerShell / cmd.exe 对参数有二次解析，注入风险已在真机上实测过）
//     与 Cursor SDK 引擎（命令行由 Hub 固定拼出）明确拒绝，不会默默忽略。
const (
	// MaxHeadlessExtraArgs 是一条预设最多几个额外参数（按拆开之后的个数）。
	MaxHeadlessExtraArgs = 16
	// MaxHeadlessExtraArgRunes 是单个额外参数的最大长度（按字符数）。
	MaxHeadlessExtraArgRunes = 200
	// MaxHeadlessExtraArgsRunes 是整行额外参数的最大长度（按字符数，含引号与空格）。
	MaxHeadlessExtraArgsRunes = 1000
)

// headlessReservedArgs 是不能写在额外参数里的参数（名字 → 该怎么办），都是 Hub 自己拼进命令的，加上它们最常见的别名。
// 名单不求穷尽（CLI 可能还有缩写、别名）：真正的边界是保存与运行预设都要刚刚解锁，可执行文件本来也能指向主机上的任何路径；
// 这里挡的是「会让 Hub 自己的选项、命令识别或预览失真」的写法。
var headlessReservedArgs = map[string]string{
	"-p": "Hub 固定用它启动非交互运行", "--print": "Hub 固定用它启动非交互运行", "--single": "Hub 固定用它启动非交互运行",
	"-r": "请用「对话来源」选项", "--resume": "请用「对话来源」选项",
	"-c": "请用「对话来源」选项", "--continue": "请用「对话来源」选项",
	"-m": "请用「模型」选项", "--model": "请用「模型」选项",
	"--force":         "请用「权限姿态」选项",
	"--trust":         "Hub 固定拼进命令",
	"--approve-mcps":  "Hub 固定拼进命令",
	"--workspace":     "请用「目录」",
	"--cwd":           "请用「目录」",
	"--output-format": "Hub 靠它解析运行输出，固定拼进命令",
	"--":              "它会让后面 Hub 自己的参数都被当成普通文字",
}

// headlessSpoofWords 是带空格的参数值里不能出现的字样：Hub 读命令文本来认「对话来源」与「引擎」，
// 这些字样出现在引号包着的值里（前面有空格）也会被正则当成真的参数。
var headlessSpoofWords = []string{"--resume", "--continue", "--output-format"}

// ParseHeadlessExtraArgs 把「额外参数」一行文字拆成参数列表（语法与边界见上）。空串返回 nil。
// 错误是一句面向用户的话，点名出问题的参数；返回的列表里每一项都可以各自放进单引号接进命令。
// 这是保存时与拼命令时共用的一道校验（拼命令时是第二道关）。
func ParseHeadlessExtraArgs(line string) ([]string, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil, nil
	}
	if n := utf8.RuneCountInString(line); n > MaxHeadlessExtraArgsRunes {
		return nil, fmt.Errorf("最长 %d 个字，现在是 %d 个字", MaxHeadlessExtraArgsRunes, n)
	}
	for _, r := range line {
		if r != '\t' && unicode.IsControl(r) {
			return nil, errors.New("只能是一行，不能有换行或其他控制字符")
		}
	}

	var (
		toks  []string
		cur   strings.Builder
		in    bool // 正在一个参数里（包括刚遇到一对空引号）
		quote rune // 0，或当前打开的引号（' 或 "）
	)
	for _, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				toks = append(toks, cur.String())
				cur.Reset()
				in = false
			}
		case unicode.IsSpace(r):
			return nil, errors.New("里面有不是普通空格的空白字符（全角空格？）：请改成普通空格，或把整个值放进引号里")
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("引号没有成对：%c 打开之后没有关上", quote)
	}
	if in {
		toks = append(toks, cur.String())
	}

	if len(toks) > MaxHeadlessExtraArgs {
		return nil, fmt.Errorf("最多 %d 个参数，现在有 %d 个", MaxHeadlessExtraArgs, len(toks))
	}
	for _, t := range toks {
		if err := checkHeadlessExtraArg(t); err != nil {
			return nil, err
		}
	}
	if !strings.HasPrefix(toks[0], "-") {
		return nil, fmt.Errorf("第一个参数应该是以 - 开头的选项（例如 --no-wait-for-background），现在是%s", quoteForMessage(toks[0]))
	}
	return toks, nil
}

// checkHeadlessExtraArg 检查拆开之后的一个参数：非空、不超长、不是 Hub 自己管的参数、值里没有会骗过命令识别的字样。
func checkHeadlessExtraArg(t string) error {
	if t == "" {
		return errors.New("有空的参数（成对的空引号）：请删掉它")
	}
	if n := utf8.RuneCountInString(t); n > MaxHeadlessExtraArgRunes {
		return fmt.Errorf("参数%s最长 %d 个字，现在是 %d 个字", quoteForMessage(t), MaxHeadlessExtraArgRunes, n)
	}
	// 「--model=x」「-mfoo」这类带值的写法也要认：长参数取等号之前，单横线的短参数只看前两个字符。
	name := t
	if i := strings.IndexByte(t, '='); i > 0 {
		name = t[:i]
	}
	if len(name) > 2 && name[0] == '-' && name[1] != '-' {
		name = name[:2]
	}
	if hint, ok := headlessReservedArgs[name]; ok {
		return fmt.Errorf("参数%s是 Hub 自己拼进命令的，不能写在额外参数里（%s）", quoteForMessage(name), hint)
	}
	if strings.IndexFunc(t, unicode.IsSpace) >= 0 {
		for _, w := range headlessSpoofWords {
			if strings.Contains(t, w) {
				return fmt.Errorf("参数%s的值里带空格，又出现了 %s 字样：Hub 读命令文本来识别对话与引擎，这样写会被误认，请换个写法", quoteForMessage(t), w)
			}
		}
	}
	return nil
}

// quoteForMessage 给错误信息里的参数加上括号式的引号，并截短过长的内容。
func quoteForMessage(s string) string {
	r := []rune(s)
	if len(r) > 40 {
		s = string(r[:40]) + "…"
	}
	return "「" + s + "」"
}
