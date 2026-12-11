//go:build !windows

package cli

import "errors"

// realUpdaterDriver 构造 macOS（launchd）、OpenWrt（procd）与用户态看护（闸门打开时）升级器的真实驱动：真实的 launchctl / init 脚本 / supervise、真实的进程表。
// 其他系统没有专用升级器（Linux 的 systemd 靠 systemd-run 启动 `upgrade --auto-rollback`）。
func realUpdaterDriver(env Env) (updaterDriver, error) {
	s, err := realSys()
	if err != nil {
		return nil, err
	}
	return updaterDriverFor(env, s)
}

// updaterDriverFor 按这台主机的服务管理器选升级器的驱动（拆出来是为了用假的主机测试选择逻辑）。
func updaterDriverFor(env Env, s sysOps) (updaterDriver, error) {
	m := s.manager()
	userland := m != nil && m.kind() == svcUserland && userlandSelfUpgradeStage == posixSelfUpgradeStageOn
	if m == nil || m.kind() == svcSystemd || (m.kind() == svcUserland && !userland) {
		return nil, errors.New("这个系统没有专用升级器：Linux 的 systemd 靠 systemd-run 启动 upgrade --auto-rollback 完成升级；没有 systemd 的主机（程序自带看护）的升级器通道还没有开放")
	}
	s.txnEnv.Logf = func(format string, args ...any) { env.errorf("升级事务: "+format+"\n", args...) }
	if userland {
		// 用户态看护的升级器（#359）：由看护拉起，比 launchd / procd 的多一个补跑（Rerun）。
		return userlandUpdaterDriver{posixUpdaterDriver: posixUpdaterDriver{env: env, s: s}}, nil
	}
	return posixUpdaterDriver{env: env, s: s}, nil
}
