package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// procd 是 OpenWrt 系固件（QWRT、ImmortalWrt、iStoreOS 等）的进程管理器：服务写成 /etc/init.d 下的脚本，
// 由 /etc/rc.common 载入；procd 负责拉起、崩溃后重启与开机自启（/etc/rc.d 里的符号链接）。
//
// 与 systemd 的几处关键差别，决定了下面的实现：
//   - 没有「用户级服务」：只支持 root 安装的系统级服务；
//   - 日志进 logd 的内存环形缓冲（logread 查看），不写闪存；
//   - 没有 daemon-reload；启用 / 停用靠 init 脚本自己的 enable / disable 子命令；
//   - 查询状态走 ubus（procd 的 service 对象），不依赖脚本是否支持 status 子命令（老版本没有）。
const (
	// init 脚本的文件名同时就是 procd 里的服务名。
	procdAgentName  = "relaymesh-agent"
	procdHolderName = "relaymesh-holder"
	procdInitDir    = "/etc/init.d"
	procdRcDir      = "/etc/rc.d"
)

func procdInitScript(name string) string { return procdInitDir + "/" + name }

// procdSystemScope 是 procd 主机上服务的固定位置。程序仍放在 /usr/local/bin：安装脚本总是先把它放在那里再交给 install，
// 沿用同一个位置就不会在只有几十 MB 的闪存上再复制出第二份。
func procdSystemScope() serviceScope {
	return serviceScope{
		binDir:         "/usr/local/bin",
		unitPath:       procdInitScript(procdAgentName),
		holderUnitPath: procdInitScript(procdHolderName),
	}
}

// procdMgr 管理 OpenWrt 系固件上由 procd 运行的服务。
type procdMgr struct{}

func (procdMgr) kind() string { return svcProcd }

// fileMode：init 脚本必须可执行，/etc/rc.common 才会载入它。
func (procdMgr) fileMode() os.FileMode { return 0o755 }

// defaultsToHolder：路由器的内存与闪存都很紧，默认让会话与 Agent 同进程；想要独立守护进程可以显式 --holder external。
func (procdMgr) defaultsToHolder() bool { return false }

// preflight：身份文件放在内存盘上，每次开机都会变成一台新主机（机器码变了，Web 上多出一台永远离线的旧主机）。
// 默认目录已经避开了这种位置；这里拦住的是显式写了 --data-dir /var/lib/… 或 /tmp/… 的情形。
func (procdMgr) preflight(_ Env, _ sysOps, _ serviceScope, cfg resolved) error {
	if dir, volatile := procdVolatileDir(cfg.dataDir); volatile {
		return fmt.Errorf("数据目录 %s 在内存盘上（OpenWrt 的 /tmp、/var、/run、/dev/shm 重启就清空）：身份文件放在这里，每次开机都会变成一台新主机。"+
			"请换一个在闪存上的目录：不指定 --data-dir 时默认用 %s", dir, agent.OpenWrtDataDir)
	}
	return nil
}

// procdRAMDirs 是 OpenWrt 上放在内存里的目录（/var 是指向 /tmp 的符号链接）；测试里替换，因为测试的临时目录就在 /tmp 下。
var procdRAMDirs = []string{"/tmp", "/var", "/run", "/dev/shm"}

// procdVolatileDir 判断路径是否落在 OpenWrt 的内存盘上；返回清理后的路径。
func procdVolatileDir(dir string) (string, bool) {
	clean := path.Clean(filepath.ToSlash(dir))
	for _, prefix := range procdRAMDirs {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return clean, true
		}
	}
	return clean, false
}

func (procdMgr) render(agentArgv, holderArgv []string, _ serviceScope, withHolder bool) (agentContent, holderContent string, err error) {
	agentContent, err = renderProcdScript(procdSpec{
		description: "RelayMesh Terminal Agent",
		argv:        agentArgv,
		start:       99, // 排在网络等基础服务之后；连不上 Hub 时 Agent 自己会重试
		stop:        10,
		respawnSec:  5,
	})
	if err != nil || !withHolder {
		return agentContent, "", err
	}
	holderContent, err = renderProcdScript(procdSpec{
		description: "RelayMesh Terminal Session Holder",
		argv:        holderArgv,
		start:       98, // 先于 Agent 启动、晚于 Agent 停止
		stop:        11,
		respawnSec:  2,
	})
	return agentContent, holderContent, err
}

func (procdMgr) installCmds(s sysOps, _ serviceScope, withHolder bool) []svcCmd {
	step := func(tag, name, action string) svcCmd {
		return svcCmd{argv: []string{procdInitScript(name), action}, tag: tag}
	}
	var cmds []svcCmd
	if withHolder {
		cmds = append(cmds, step("holder-enable", procdHolderName, "enable"))
		// 已经在运行的守护进程不要碰：init 脚本重新载入时，只要启动参数有一点变化 procd 就会重启它，会话随之结束。
		if _, running := procdState(s, procdHolderName); !running {
			cmds = append(cmds, step("holder-start", procdHolderName, "start"))
		}
	}
	return append(cmds, step("agent-enable", procdAgentName, "enable"), step("agent-restart", procdAgentName, "restart"))
}

// rollback 把本次新装的服务从 procd 与开机启动里撤掉。它不依赖 init 脚本——调用方已经把脚本还原（或删除）了，
// 所以直接向 procd 要求删除服务、再清掉 /etc/rc.d 里的链接。此前就装着的服务保持调用方还原后的样子。
func (procdMgr) rollback(s sysOps, _ serviceScope, rb rollbackInfo) {
	drop := func(name string) {
		_, _ = s.run("ubus", "call", "service", "delete", procdServiceJSON(name))
		removeProcdRcLinks(s, name)
	}
	if !rb.agentHad {
		drop(procdAgentName)
	}
	if rb.withHolder && !rb.holderHad {
		drop(procdHolderName)
	}
}

func (procdMgr) uninstallCmds(_ sysOps, _ serviceScope, agentFound, holderFound bool) [][]string {
	var cmds [][]string
	// 先停先停用：init 脚本在命令之后才被删除，stop / disable 都需要它。
	if agentFound {
		cmds = append(cmds, []string{procdInitScript(procdAgentName), "stop"}, []string{procdInitScript(procdAgentName), "disable"})
	}
	if holderFound {
		cmds = append(cmds, []string{procdInitScript(procdHolderName), "stop"}, []string{procdInitScript(procdHolderName), "disable"})
	}
	return cmds
}

func (procdMgr) afterUninstallCmds(serviceScope) [][]string { return nil }

func (procdMgr) upgradeRestartCmds(sysOps, serviceScope) []svcCmd {
	return []svcCmd{{argv: []string{procdInitScript(procdAgentName), "restart"}, tag: "agent-restart"}}
}

// rollbackRestartCmds：procd 没有启动频率限制要清，还原之后的重启与升级时的重启是同一条命令。
func (m procdMgr) rollbackRestartCmds(s sysOps, scope serviceScope) []svcCmd {
	return m.upgradeRestartCmds(s, scope)
}

func (procdMgr) logHint(serviceScope) string { return "logread -e " + procdAgentName }

func (m procdMgr) afterUpgradeCheck(s sysOps, scope serviceScope) (state, note string) {
	s.settleWait()
	text, running := procdState(s, procdAgentName)
	if !running && !strings.HasPrefix(text, "未知") {
		note = "重启后服务的状态是 " + text + "，不是运行中：请查看日志：" + cmdLine(m.logHint(scope))
	}
	return text, note
}

func (procdMgr) state(s sysOps, _ serviceScope, holder bool) string {
	name := procdAgentName
	if holder {
		name = procdHolderName
	}
	text, _ := procdState(s, name)
	if procdEnabled(s, name) {
		return text + " · 已设为开机自启"
	}
	return text + " · 没有设开机自启"
}

func (procdMgr) installFooter(env Env, res installResult, _ serviceScope) {
	env.printf("查看日志: logread -e %s -f", procdAgentName)
	if res.WithHolder {
		env.printf("（Agent 与会话守护进程的日志都在里面）")
	}
	env.printf("\n")
	env.printf("服务由 procd 管理（开机自启已设置，崩溃会自动拉起）：%s {start|stop|restart}\n", procdInitScript(procdAgentName))
	if res.DataDir != "" {
		env.printf("数据目录: %s（身份文件在这里，重启不会丢；刷固件 sysupgrade 会清掉它，想保留机器码就把它加进 /etc/sysupgrade.conf）\n", res.DataDir)
	}
	if procdSelfUpgradeStage == posixSelfUpgradeStageOn {
		// 闸门打开：Web 一键升级可用（主机所有者先在本机允许），自动升级仍不支持（Q277 b 只批准 Web 一键升级）。
		if res.UpgradeUnsupportedShown {
			// 这次安装已经因为 --auto-upgrade 说过「暂不支持自动升级」（⚠ 那一行），不再重复。
			env.printf("支持 Web 一键升级：先在这台主机上执行 %s web-upgrade on 允许；升级时由 procd 现建一个一次性服务运行升级器，结束后自行删除；也可以手动运行 %s upgrade。\n", res.BinPath, res.BinPath)
			return
		}
		env.printf("支持 Web 一键升级（先在这台主机上执行 %s web-upgrade on 允许；升级时由 procd 现建一个一次性服务运行升级器，结束后自行删除），暂不支持自动升级；也可以手动运行 %s upgrade。\n", res.BinPath, res.BinPath)
		return
	}
	if res.UpgradeUnsupportedShown {
		// 同上：⚠ 已经说过暂不支持，这里只讲怎么手动升级（#358 对看护后端做过同样的去重，OpenWrt 在 #343 里补上）。
		env.printf("升级时在主机上重新执行 Web「升级窗口」给出的命令，或运行 %s upgrade。\n", res.BinPath)
		return
	}
	env.printf("暂不支持自动升级和 Web 一键升级；升级时在主机上重新执行 Web「升级窗口」给出的命令，或运行 %s upgrade。\n", res.BinPath)
}

// selfUpgradeBlocker：OpenWrt 的升级器已经实现，能力闸门（procdSelfUpgradeStage）关着时不对外开放。
// 返回 nil 只代表 Web 一键升级可用；自动升级另有平台检查（autoUpgradePlatformError），OpenWrt 上仍不支持。
func (procdMgr) selfUpgradeBlocker() error {
	if procdSelfUpgradeStage == posixSelfUpgradeStageOn {
		return nil
	}
	return errProcdNoSelf
}

// ---------- init 脚本 ----------

// procdSpec 描述一个 init 脚本。
type procdSpec struct {
	description string
	argv        []string
	// start / stop 是 /etc/rc.d 里开机启动 / 关机停止的顺序号（越小越早）。
	start, stop int
	// respawnSec 是崩溃后重新拉起前等待的秒数；重试次数不限。
	respawnSec int
	// oneShot 为真时生成升级器的一次性服务脚本：不设 respawn（进程退出就结束），注释也换成「现建、用后即删」。
	oneShot bool
}

// procdQuote 按 POSIX shell 的规则引用一个参数（init 脚本由 ash 载入）；含控制字符的参数无法安全写入。
func procdQuote(arg string) (string, error) {
	for _, r := range arg {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("参数含有控制字符，无法安全写入服务脚本: %q", arg)
		}
	}
	return shellQuote(arg), nil
}

// renderProcdScript 生成 init 脚本。
//
// 与 systemd 单元一样刻意不加任何限制（沙箱、资源上限……）：Agent 的职责就是给管理员一个完整权限的 shell。
// respawn 的三个参数依次是「运行满多少秒才算一次成功启动」「拉起前等几秒」「重试次数（0 = 不限）」，
// 对应 systemd 的 Restart=always + RestartSec。日志走 procd 的 stdout / stderr 捕获进 syslog，不写闪存。
func renderProcdScript(sp procdSpec) (string, error) {
	if len(sp.argv) == 0 || !strings.HasPrefix(sp.argv[0], "/") {
		return "", errors.New("可执行文件必须是绝对路径")
	}
	words := make([]string, len(sp.argv))
	for i, a := range sp.argv {
		q, err := procdQuote(a)
		if err != nil {
			return "", err
		}
		words[i] = q
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh /etc/rc.common\n")
	b.WriteString("# " + sp.description + "\n")
	if sp.oneShot {
		b.WriteString("# 由 Agent 在 Web 升级时现建，运行一次，升级结束后自行删除；没有 enable，开机不会运行。\n")
	} else {
		b.WriteString("# 由 relaymesh-agent install 生成：重新执行 install 会覆盖本文件，卸载请用 relaymesh-agent uninstall。\n")
	}
	b.WriteString("# 文档: https://github.com/teacat99/RelayMesh\n\n")
	b.WriteString("USE_PROCD=1\n")
	fmt.Fprintf(&b, "START=%d\nSTOP=%d\n\n", sp.start, sp.stop)
	b.WriteString("start_service() {\n")
	b.WriteString("\tprocd_open_instance\n")
	b.WriteString("\tprocd_set_param command " + strings.Join(words, " ") + "\n")
	if !sp.oneShot {
		fmt.Fprintf(&b, "\tprocd_set_param respawn 3600 %d 0\n", sp.respawnSec)
	}
	b.WriteString("\tprocd_set_param stdout 1\n")
	b.WriteString("\tprocd_set_param stderr 1\n")
	b.WriteString("\tprocd_close_instance\n")
	b.WriteString("}\n")
	return b.String(), nil
}

// ---------- 状态与开机自启 ----------

func procdServiceJSON(name string) string { return `{"name":"` + name + `"}` }

// procdState 用 ubus 向 procd 查询服务状态；返回人话与「是否在运行」。
func procdState(s sysOps, name string) (string, bool) {
	out, err := s.run("ubus", "call", "service", "list", procdServiceJSON(name))
	return describeProcdState(out, err, name)
}

// describeProcdState 解析 `ubus call service list '{"name":"…"}'` 的输出。
// 服务没有注册（没在运行）时 procd 返回空对象；查不到（没有 ubus、权限不足）如实写「未知」，不能当成「没在运行」。
func describeProcdState(out string, err error, name string) (string, bool) {
	out = strings.TrimSpace(out)
	if err != nil {
		return "未知（无法向 procd 查询：ubus 不可用，或没有权限）", false
	}
	var doc map[string]struct {
		Instances map[string]struct {
			Running bool `json:"running"`
			Pid     int  `json:"pid"`
		} `json:"instances"`
	}
	if jsonErr := json.Unmarshal([]byte(out), &doc); jsonErr != nil {
		return "未知（procd 返回了读不懂的内容）", false
	}
	svc, ok := doc[name]
	if !ok {
		return "未运行（procd 里没有这个服务）", false
	}
	for _, in := range svc.Instances {
		if in.Running {
			return fmt.Sprintf("运行中（pid %d）", in.Pid), true
		}
	}
	return "未运行", false
}

// procdRcLinks 列出 /etc/rc.d 里属于这个服务的开机启动 / 关机停止链接（S99name、K10name……）。
func procdRcLinks(s sysOps, name string) []string {
	entries, err := os.ReadDir(s.p(procdRcDir))
	if err != nil {
		return nil
	}
	var links []string
	for _, e := range entries {
		n := e.Name()
		if len(n) == 3+len(name) && (n[0] == 'S' || n[0] == 'K') && n[1] >= '0' && n[1] <= '9' && n[2] >= '0' && n[2] <= '9' && n[3:] == name {
			links = append(links, procdRcDir+"/"+n)
		}
	}
	return links
}

// procdEnabled 报告服务是否已设为开机自启（/etc/rc.d 里有 S 开头的启动链接）。
func procdEnabled(s sysOps, name string) bool {
	for _, l := range procdRcLinks(s, name) {
		if strings.HasPrefix(l[len(procdRcDir)+1:], "S") {
			return true
		}
	}
	return false
}

func removeProcdRcLinks(s sysOps, name string) {
	for _, l := range procdRcLinks(s, name) {
		_ = os.Remove(s.p(l))
	}
}
