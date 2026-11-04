package cli

import (
	"errors"
	"os"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// 服务管理器的稳定标识，用在提示文字与测试里。
const (
	svcSystemd = "systemd"
	svcLaunchd = "launchd"
	svcProcd   = "procd"
)

// svcManager 抽象「常驻服务由谁管理」：Linux 的 systemd、macOS 的 launchd、OpenWrt 系固件的 procd。
//
// 安装、卸载、升级、查看状态这四条流程对三者是同一套步骤（先备份配置、写配置、执行命令、失败回滚……），
// 差别只在少数几处：配置文件怎么写、用什么命令启停、怎么查状态、失败时怎么撤销。流程只写一份（install.go / upgrade.go），
// 这些差异都收在实现里；以后再多一种服务管理器（例如 Alpine 的 OpenRC），只需要再实现这一个接口。
//
// Windows 的计划任务流程完全独立（见 wintask.go），不走这里。
type svcManager interface {
	// kind 是稳定的标识：systemd / launchd / procd。
	kind() string
	// fileMode 是服务配置文件的权限（procd 的 init 脚本必须可执行）。
	fileMode() os.FileMode
	// defaultsToHolder 报告没有显式指定 --holder 时，安装是否默认带一个独立的会话守护进程。
	// 路由器这类内存与闪存都很紧的设备默认不带（会话与 Agent 同进程）。
	defaultsToHolder() bool
	// preflight 在安装之前确认服务管理器可用、安装参数在这个平台上讲得通；不行时返回要告诉管理员的原因。
	preflight(env Env, s sysOps, scope serviceScope, cfg resolved) error
	// render 生成服务配置：Agent 一份；withHolder 为真时再生成会话守护进程的一份。
	render(agentArgv, holderArgv []string, scope serviceScope, withHolder bool) (agentContent, holderContent string, err error)
	// installCmds 是「启用并（重）启动」要执行的命令序列；已经在运行的会话守护进程必须保持不动（那会结束其中的会话）。
	installCmds(s sysOps, scope serviceScope, withHolder bool) []svcCmd
	// rollback 在安装命令失败之后，让服务管理器回到安装前的样子（配置文件由调用方先还原）。
	rollback(s sysOps, scope serviceScope, rb rollbackInfo)
	// uninstallCmds 是卸载时「停止并停用」的命令，在删除配置文件之前执行。
	uninstallCmds(s sysOps, scope serviceScope, agentFound, holderFound bool) [][]string
	// afterUninstallCmds 是删除配置文件之后的善后命令（systemd 要 daemon-reload）。
	afterUninstallCmds(scope serviceScope) [][]string
	// upgradeRestartCmds 是升级时只重启 Agent 的命令；守护进程不动，它里面有正在运行的会话。
	upgradeRestartCmds(s sysOps, scope serviceScope) []svcCmd
	// afterUpgradeCheck 在升级重启之后看一眼服务状态：返回状态文字；服务明确没在运行时再给一句提示。
	// 没有这一步的管理器（launchd）返回两个空串。
	afterUpgradeCheck(s sysOps, scope serviceScope) (state, note string)
	// state 是服务当前状态的人话（holder 为真时查会话守护进程）；查不到就写「未知」。
	state(s sysOps, scope serviceScope, holder bool) string
	// installFooter 在安装成功之后补充「怎么看日志」等与服务管理器有关的提示。
	installFooter(env Env, res installResult, scope serviceScope)
	// selfUpgradeBlocker 说明这种服务管理器下为什么不能自动升级 / 从 Web 一键升级；可以则返回 nil。
	selfUpgradeBlocker() error
}

// rollbackInfo 是安装失败回滚时服务管理器需要知道的事实。
type rollbackInfo struct {
	// agentHad / holderHad：本次安装之前，对应的服务配置是否已经存在（已存在的不能当成「新装的」去撤销）。
	agentHad, holderHad bool
	// withHolder：本次安装是否包含会话守护进程。
	withHolder bool
	// done 是已经成功执行的命令标记。
	done []string
}

func (r rollbackInfo) has(tag string) bool {
	for _, d := range r.done {
		if d == tag {
			return true
		}
	}
	return false
}

// manager 返回这台主机（测试里是假主机）的服务管理器；不支持的系统返回 nil。
func (s sysOps) manager() svcManager {
	switch s.goos {
	case "linux":
		if s.onProcdHost() {
			return procdMgr{}
		}
		return systemdMgr{}
	case "darwin":
		return launchdMgr{}
	}
	return nil
}

// exists 报告（加了测试根前缀的）路径是否存在。
func (s sysOps) exists(path string) bool {
	_, err := os.Stat(s.p(path))
	return err == nil
}

// onProcdHost 报告这是不是一台由 procd 管理服务的 OpenWrt 系固件（QWRT、ImmortalWrt、iStoreOS 等都属于此类）。
// 三个条件同时成立：没有在运行的 systemd；带 OpenWrt 的版本文件；有 procd 与 rc.common（init 脚本的运行框架）。
// 少任何一个都不当作 procd 主机——宁可保持「未检测到 systemd」的原有报错，也不往不认识的系统里写 init 脚本。
func (s sysOps) onProcdHost() bool {
	if s.goos != "linux" || s.exists("/run/systemd/system") {
		return false
	}
	return s.exists(agent.OpenWrtReleaseFile) && s.exists("/etc/rc.common") && s.exists("/sbin/procd")
}

var (
	errProcdNoUser = errors.New("OpenWrt 系固件（服务由 procd 管理）没有用户级服务：请去掉 --user，用 root 安装系统级服务")
	errProcdNoSelf = errors.New("这台主机是 OpenWrt 系固件（服务由 procd 管理）：暂不支持自动升级和 Web 一键升级；" +
		"请继续用手动升级（relaymesh-agent upgrade），或在 Web 上用「升级窗口」拿到命令")
)

// settleWait 在升级重启之后给新进程一点时间再看状态；走 sysOps.wait，所以测试里不会真的睡。
func (s sysOps) settleWait() { s.wait(2 * time.Second) }
