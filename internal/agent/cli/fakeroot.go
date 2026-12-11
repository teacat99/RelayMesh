package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// 「假 root」主机上的安装提示（#371 / Q321）。
//
// 背景：Android 上的 Linux 环境（DroidDeck 一类，靠 proot 把 /proc 与系统调用「翻译」成一个看起来像 root 的世界）里，
// `sudo` 是模拟出来的——进程里 id -u 是 0，内核认的 uid 却仍是应用自己的普通用户（/proc/self/status 里的 Uid 不是 0），
// 没有任何真正的管理员权限。Web 上生成的「系统级」安装命令会在这里自动加上 sudo，结果是：
//   - Agent 的默认身份目录按「是不是 root」区分：加 sudo 的命令用管理员默认位置、不加 sudo 的用普通用户默认位置，
//     同一台主机会冒出两个机器码，status / 升级等命令看到哪个取决于怎么运行它们；
//   - 系统级与用户级的服务清单在不同的位置，之后换一种方式重装就会同时有两套看护抢着拉起 Agent。
//
// 所以安装前先识别这种环境，用人话说清楚，并在有终端的时候问一句「改为仅当前用户安装吗」（默认是）。
// 没有终端（脚本、被管道占着标准输入又打不开 /dev/tty）时只提示、不改变行为——自动化脚本的结果不会因为这里变了。
// 这里的识别与提示都不改动任何东西，只读 /proc/self/status 与已安装服务的清单。

// installAdvice 是安装前主机核对的结果。
type installAdvice int

const (
	adviceNone      installAdvice = iota // 不适用：什么也没打印
	adviceWarned                         // 只做了提示（没有终端、使用者选择照旧，或只是警告）
	adviceSwitched                       // 已改成仅当前用户安装（c.user 与 c.dataDir 已被改写，调用方要重新 resolve）
	adviceCancelled                      // 使用者没有给出有效回答，或明确拒绝在已有另一套安装时继续：什么都不装
)

// kernelUIDs 读 /proc/self/status 里内核认的实际 / 有效 uid；读不到或格式不对时 ok 为 false。
func (s sysOps) kernelUIDs() (real, effective int, ok bool) {
	raw, err := os.ReadFile(s.p("/proc/self/status"))
	if err != nil {
		return 0, 0, false
	}
	return parseStatusUIDs(string(raw))
}

// parseStatusUIDs 取 /proc/<pid>/status 里第一条 "Uid:" 行的前两个数（实际、有效）。
func parseStatusUIDs(status string) (real, effective int, ok bool) {
	for _, line := range strings.Split(status, "\n") {
		rest, found := strings.CutPrefix(line, "Uid:")
		if !found {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 2 {
			return 0, 0, false
		}
		r, err1 := strconv.Atoi(f[0])
		e, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			return 0, 0, false
		}
		return r, e, true
	}
	return 0, 0, false
}

// fakeRoot 报告当前进程是不是「假 root」：程序自己看到的有效 uid 是 0，内核却认一个非 0 的有效 uid。
// 返回内核认的那个 uid。只在 Linux 上有意义；读不到 /proc 时保守地认为不是（宁可不提示，也不对真 root 乱说话）。
func (s sysOps) fakeRoot() (kernelUID int, ok bool) {
	if s.goos != "linux" || s.euid != 0 {
		return 0, false
	}
	_, eff, ok := s.kernelUIDs()
	if !ok || eff == 0 {
		return 0, false
	}
	return eff, true
}

// openTTY 打开控制终端。`curl … | sudo sh -s -- agent install …` 这种管道把标准输入占了，
// 但人通常还坐在终端前——问问题要从 /dev/tty 读。用变量是为了让测试注入。
var openTTY = func() (io.ReadWriteCloser, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	if !isTerminalFile(f) {
		_ = f.Close()
		return nil, errors.New("/dev/tty 不是终端")
	}
	return f, nil
}

// asker 是一条能问人的通道：标准输入是终端就用它，否则退到 /dev/tty。
type asker struct {
	r     *bufio.Reader
	w     io.Writer
	close func()
}

// openAsker 找一条能问人的通道；没有终端（不是交互式运行）时返回 false。
func openAsker(env Env) (*asker, bool) {
	if isInteractive(env.Stdin) {
		return &asker{r: bufio.NewReader(env.Stdin), w: env.Stdout, close: func() {}}, true
	}
	tty, err := openTTY()
	if err != nil || tty == nil {
		return nil, false
	}
	return &asker{r: bufio.NewReader(tty), w: tty, close: func() { _ = tty.Close() }}, true
}

func (a *asker) Close() { a.close() }

func (a *asker) say(format string, args ...any) { fmt.Fprintf(a.w, format, args...) }

// yesNo 问一个是 / 否的问题：直接回车取 defaultYes 指定的默认答案。
// ok 为 false 表示没有得到有效回答——输入读到头（没有人在回答）、读失败，或连着三次答不上来；调用方应当取消，而不是替人选。
func (a *asker) yesNo(prompt string, defaultYes bool) (yes, ok bool) {
	hint := "[y/N]"
	if defaultYes {
		hint = "[Y/n]"
	}
	for range 3 {
		a.say("%s %s: ", prompt, hint)
		line, err := a.r.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "":
			if err != nil {
				return false, false
			}
			return defaultYes, true
		case "y", "yes", "是":
			return true, true
		case "n", "no", "否":
			return false, true
		}
		if err != nil {
			return false, false
		}
		a.say("请回答 y 或 n。\n")
	}
	return false, false
}

// preflightInstallHost 在安装之前核对这台主机：假 root 上做系统级安装、或者已经有另一套安装时，先说清楚再问。
// 可能改写 c（改成仅当前用户时设置 c.user 与 c.dataDir）；返回 adviceSwitched 时调用方要用新的 c 重新 resolve。
// 只对没有系统服务管理器的 Linux 主机（程序自带看护的那一类）生效——那是这类环境出现的地方，别处不增加任何输出。
func preflightInstallHost(env Env, s sysOps, c *common) installAdvice {
	if !s.onUserlandHost() {
		return adviceNone
	}
	result := adviceNone
	if kuid, fake := s.fakeRoot(); fake {
		if c.user {
			result = adviseFakeRootUserInstall(env, s, c, kuid)
		} else {
			result = adviseFakeRootSystemInstall(env, s, c, kuid)
		}
		if result == adviceCancelled {
			return result
		}
	}
	// 上面可能已经把系统级改成了用户级，所以另一套是谁要在那之后再判断。
	switch adviseOtherInstall(env, s, *c) {
	case adviceCancelled:
		return adviceCancelled
	case adviceWarned:
		if result == adviceNone {
			result = adviceWarned
		}
	}
	return result
}

// fakeRootExplain 是「假 root」的说明段，安装与升级的提示共用。
func fakeRootExplain(kernelUID int) string {
	return fmt.Sprintf("这台主机的「root」是模拟出来的（proot 一类的环境，常见于 Android 上的 Linux，例如 DroidDeck）："+
		"进程里看到的 uid 是 0，内核认的却是普通用户 uid %d，并没有真正的管理员权限。", kernelUID)
}

// userDataDirChoice 是改成仅当前用户安装时身份与数据放的位置：已有的用户级清单写明了目录就沿用它（不让机器码换掉），
// 否则用普通用户身份的默认位置。
func (s sysOps) userDataDirChoice(user serviceScope) string {
	if raw, err := os.ReadFile(s.p(user.unitPath)); err == nil {
		if dir := declaredDataDirOf(raw); dir != "" {
			return dir
		}
	}
	return defaultDataDirFor(false)
}

// adviseFakeRootSystemInstall 处理「假 root + 系统级安装」：说明情况，有终端时问要不要改成仅当前用户安装（默认是）。
func adviseFakeRootSystemInstall(env Env, s sysOps, c *common, kuid int) installAdvice {
	user, uerr := s.userlandUserScope()
	asRoot, asUser := defaultDataDirFor(true), defaultDataDirFor(false)
	dir := c.dataDir
	if dir == "" && uerr == nil {
		dir = s.userDataDirChoice(user)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "⚠ %s\n", fakeRootExplain(kuid))
	b.WriteString("  在这里做「系统级」安装（你现在这条命令的做法）得不到任何好处，反而会留下两个麻烦：\n")
	if asRoot != asUser {
		fmt.Fprintf(&b, "    · Agent 的身份放在哪里按「是不是 root」区分：加 sudo 运行时默认用 %s，不加 sudo 时用 %s——\n"+
			"      同一台主机会冒出两个机器码，status、升级这些命令看到哪一个，取决于你用什么方式运行它们；\n", asRoot, asUser)
	}
	b.WriteString("    · 系统级与用户级的服务清单放在不同的地方，之后换一种方式重装，就会同时有两套看护抢着拉起 Agent。\n")
	if uerr == nil {
		fmt.Fprintf(&b, "  建议改为「仅当前用户」安装（等同于去掉 sudo、加上 --user）：服务清单放在 %s，身份与数据放在 %s。\n",
			filepath.Dir(user.unitPath), dir)
	}

	a, ok := openAsker(env)
	if !ok || uerr != nil {
		env.errorf("%s", b.String())
		if uerr == nil {
			env.errorf("  当前没有终端可以确认，已按你给的命令继续做系统级安装。想改成仅当前用户：去掉 sudo，改用%s\n    （其余选项照旧）\n",
				cmdLine(env.Prog+" install --user …"))
		}
		return adviceWarned
	}
	defer a.Close()
	a.say("%s", b.String())
	yes, answered := a.yesNo("改为仅当前用户安装吗？", true)
	switch {
	case !answered:
		a.say("没有得到有效回答，已取消安装（什么都没有改动）。\n")
		return adviceCancelled
	case !yes:
		a.say("好的，继续按系统级安装。\n")
		return adviceWarned
	}
	c.user = true
	c.dataDir = dir
	a.say("已改为仅当前用户安装（等同于加了 --user）。\n")
	return adviceSwitched
}

// adviseFakeRootUserInstall 处理「假 root + 仅当前用户安装」：身份目录取决于有没有 sudo，没给 --data-dir 时提醒一句（不拦）。
func adviseFakeRootUserInstall(env Env, s sysOps, c *common, kuid int) installAdvice {
	asRoot, asUser := defaultDataDirFor(true), defaultDataDirFor(false)
	if c.dataDir != "" || asRoot == asUser {
		return adviceNone
	}
	env.errorf("⚠ %s\n"+
		"  不加 sudo 运行时 Agent 的身份放在 %s，加 sudo 运行时（现在这样）默认放在 %s，两处各有一个机器码。\n"+
		"  这次是 --user 安装、又没有给 --data-dir，身份会落在 %s。要沿用不加 sudo 时的身份：去掉 sudo 重新执行，或加上 --data-dir %s。\n",
		fakeRootExplain(kuid), asUser, asRoot, asRoot, asUser)
	return adviceWarned
}

// adviseOtherInstall 处理「另一个范围里已经装过」：系统级与用户级各有一套看护，同时存在就会抢着拉起 Agent。
// 有终端时问要不要继续（默认否）；没有终端只提示、照常安装。
func adviseOtherInstall(env Env, s sysOps, c common) installAdvice {
	var other serviceScope
	var otherKind, uninstall string
	if c.user {
		sys, ok := s.systemScope()
		if !ok {
			return adviceNone
		}
		other, otherKind, uninstall = sys, "系统级", "sudo "+env.Prog+" uninstall"
	} else {
		user, err := s.userlandUserScope()
		if err != nil {
			return adviceNone
		}
		other, otherKind, uninstall = user, "仅当前用户", env.Prog+" uninstall --user"
	}
	found := other.unitPath
	if !s.exists(found) {
		found = other.holderUnitPath
		if found == "" || !s.exists(found) {
			return adviceNone
		}
	}
	thisKind := "系统级"
	if c.user {
		thisKind = "仅当前用户"
	}
	text := fmt.Sprintf("⚠ 这台主机上已经装过「%s」的常驻服务（%s）。\n"+
		"  再装「%s」会让两套看护同时拉起 Agent：各自读各自清单里的数据目录，要么抢同一个机器码的连接来回掉线，要么冒出第二个机器码。\n"+
		"  建议先卸载已有的那一套（不加 --purge，机器码与数据都保留）：%s\n",
		otherKind, found, thisKind, cmdLine(uninstall))
	a, ok := openAsker(env)
	if !ok {
		env.errorf("%s  当前没有终端可以确认，按你给的命令继续安装；两套并存由你自己负责。\n", text)
		return adviceWarned
	}
	defer a.Close()
	a.say("%s", text)
	yes, answered := a.yesNo("两套并存也要继续安装吗？", false)
	if !answered || !yes {
		a.say("已取消安装（什么都没有改动）。先卸载已有的那一套再装即可。\n")
		return adviceCancelled
	}
	return adviceWarned
}
