//go:build windows

package cli

import "github.com/teacat99/RelayMesh/v2/internal/agent"

// realUpdaterDriver 构造 Windows 升级器的真实驱动：真实的 schtasks / 进程表，主机状态探测用 Windows 的实现。
func realUpdaterDriver(env Env) (updaterDriver, error) {
	w, err := realWinOps()
	if err != nil {
		return nil, err
	}
	return winUpdaterDriver{
		env: env, w: w, host: agent.DefaultHostProbe(),
		txnEnv: agent.TxnEnv{Logf: func(format string, args ...any) { env.errorf("升级事务: "+format+"\n", args...) }},
	}, nil
}
