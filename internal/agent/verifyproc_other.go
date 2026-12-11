//go:build !windows

package agent

import "os/exec"

// prepareVersionCmd 设置「运行新程序取版本号」的子进程：它只需要打印版本号，不继承 Agent 的环境。
func prepareVersionCmd(cmd *exec.Cmd) {
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
}
