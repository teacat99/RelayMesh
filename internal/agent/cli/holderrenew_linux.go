//go:build linux

package cli

import "github.com/teacat99/RelayMesh/v2/internal/agent"

// holderRenewer 返回交给 agent.Options.HolderRenew 的设置（#337 / M4：守护进程空闲换新）。
// 这个能力本身默认关闭——只有主机所有者在本机执行过 holder auto-renew enable（写下同意文件）它才会真的动手；
// 这里只是把「判断守护进程是不是由 systemd 托管」和「核对磁盘上的程序」两个本机核对接上。
// nil 表示这台机器连这两个核对都做不了（取不到可执行文件路径等），此时 Agent 不启动换新。
func holderRenewer(_ Env, _ common, cfg resolved) *agent.HolderRenewOptions {
	ops, ok := realSelfOps()
	if !ok {
		return nil
	}
	return linuxHolderRenew(ops, cfg)
}
