package cli

// systemd 服务单元装在哪一级（系统级还是用户级）——远程卸载、Web 一键升级、守护进程空闲换新三处共用同一条判断（#413）。
//
// 过去三处各写了一句 `user := ops.geteuid() != 0`，把「是不是 root」当成了「装在哪一级」。可是 root 也可以用
// `install --user` 把服务装进自己的用户管理器（一个人用的机器上很常见，tkydev 就是这样）：此时单元在 root 的用户级 systemd 里，
// 系统级 systemd 里根本没有它。按「root = 系统级」去问，得到的是「单元不存在」，后果是三件事一起悄悄失效：
//   - Agent 不声明 Web 一键升级 / 远程卸载的能力（linuxSelfUpgrader / linuxSelfUninstaller 返回 nil）；
//   - 不写「上线标记」，`upgrade --auto-rollback` 等不到新版本上线，把好好的新版本当成没起来而还原；
//   - 守护进程换新的托管核对永远问错一级，永远是「不是由服务管理器托管的」，同意了也不会换。
//
// 规则与 CLI 一侧的 sysOps.installedScope 一致：普通用户只可能是用户级；root 先看系统级，没有再看用户级。

// systemdScopeOrder 是该依次去问的范围（true = 用户级）。
func systemdScopeOrder(euid int) []bool {
	if euid != 0 {
		return []bool{true}
	}
	return []bool{false, true}
}

// systemdScopeName 是范围的中文名，写进记录与原因里。
func systemdScopeName(user bool) string {
	if user {
		return "用户级"
	}
	return "系统级"
}

// agentUnitScope 找出 Agent 服务单元文件所在的范围；两级都没有（不是装成服务运行的）返回 ok=false。
// 两级都装了（不是推荐的装法）时系统级优先，与改动前 root 的行为一致。
func agentUnitScope(ops selfOps) (user, ok bool) {
	for _, u := range systemdScopeOrder(ops.geteuid()) {
		if ops.unitInstalled(u) {
			return u, true
		}
	}
	return false, false
}
