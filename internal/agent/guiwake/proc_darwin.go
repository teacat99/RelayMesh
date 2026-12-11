//go:build darwin

package guiwake

import (
	"context"
	"os"
	"os/exec"
	"time"
)

// systemProcSource 返回本机的进程读取器（macOS：调用 /bin/ps，解析在 proc_ps.go）。
// 不依赖 cgo：macOS 上读别的进程的命令行与 CPU 时间需要 sysctl / libproc，用 ps 最省事，也是 Apple 自带、路径固定的工具。
func systemProcSource() ProcSource {
	return psSource{
		run: func(ctx context.Context) ([]byte, error) {
			cmd := exec.CommandContext(ctx, "/bin/ps", "-axww", "-o", "pid=,ppid=,etime=,time=,rss=,command=")
			cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C") // 数字与时长的写法不随语言变
			return cmd.Output()
		},
		now: time.Now,
	}
}
