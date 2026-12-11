//go:build linux

// relaymesh-agent-android-exec 是 Android 特权宿主的可执行文件（#372 阶段 2：su 渠道）。
//
// App 用 `su -c <本文件>` 把它拉成一个独立的 root 进程，通过标准输入 / 标准输出上的 JSON 行协议控制它（协议与实现见 internal/agent/mobile/exec.go）：
// 它在进程内运行一个带自己数据目录与身份的 Agent（与 App 进程内的 Native 宿主是两台「机器」），没有任何常驻的守护或脚本。
// 本文件只负责进程级的事：参数、信号、标准输出的保护；协议与租约逻辑都在 mobile 包里（Linux 上可测）。
//
// 为什么要编成 GOOS=android + cgo（NDK 的 clang）而不是静态的 GOOS=linux：见 scripts/android/build-agent-lib.sh 的说明，
// 在 App 身份下静态构建没有 DNS / 系统根证书，还会因 faccessat2 被 seccomp 杀掉；su 拉起的进程同样走 bionic 更稳。
// 这个文件本身是纯 Go、没有 cgo 依赖，所以在普通 Linux 上也能编译与测试。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/mobile"
)

// version / rev 由构建通过 -ldflags "-X main.version=… -X main.rev=…" 注入（见 scripts/android/build-agent-lib.sh），与 cmd/relaymesh-agent 同一套。
var (
	version = "dev"
	rev     = ""
)

const prog = "relaymesh-agent-exec"

func main() {
	agent.Version = version
	agent.Rev = rev
	os.Exit(realMain(os.Args[1:]))
}

// options 是命令行参数。
type options struct {
	provider string
}

// parseArgs 解析命令行。done 为真表示已经处理完（--version，或参数有误）：code 是进程退出码。
func parseArgs(args []string, stdout, stderr io.Writer) (o options, code int, done bool) {
	fs := flag.NewFlagSet(prog, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "用法: %s [--provider su] [--version]\n\n由 App 经 su 拉起，通过标准输入 / 标准输出上的 JSON 行协议控制；不要手工运行。\n", prog)
		fs.PrintDefaults()
	}
	provider := fs.String("provider", "su", "权限提供者（su；shizuku 只是为后续阶段预留的名字）")
	showVersion := fs.Bool("version", false, "打印版本号、代码指纹与协议版本后退出")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return o, 0, true
		}
		return o, 2, true
	}
	if *showVersion {
		fmt.Fprintf(stdout, "%s version=%s rev=%s proto=%d\n", prog, version, rev, mobile.ExecProto)
		return o, 0, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: 不认识的参数 %q\n", prog, fs.Arg(0))
		fs.Usage()
		return o, 2, true
	}
	switch *provider {
	case "su", "shizuku":
	default:
		fmt.Fprintf(stderr, "%s: 不认识的权限提供者 %q（只能是 su 或 shizuku）\n", prog, *provider)
		return o, 2, true
	}
	o.provider = *provider
	return o, 0, false
}

func realMain(args []string) int {
	o, code, done := parseArgs(args, os.Stdout, os.Stderr)
	if done {
		return code
	}
	out, err := protectStdout()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return mobile.ExecExitFailed
	}
	return serve(o, os.Stdin, out)
}

// serve 在标准输入 / 协议输出上运行协议，直到该退出，返回退出码。
func serve(o options, in io.Reader, out io.Writer) int {
	// 协议输出是 protectStdout 复制出来的私有描述符：对端（App）没了，写只会返回 EPIPE，驱动据此判定「App 已离开」，先停 Agent 再退出。
	// 标准输出 / 标准错误（fd 1 / 2）上的写失败则是 Go 运行时的特例：默认直接以 SIGPIPE 杀死进程，来不及停 Agent；
	// 订阅 SIGPIPE 之后它们也只返回错误（stderr 的对端先走一步时就会遇到）。
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	// su 会话结束 / App 杀掉 su 都会以信号到达：当作被要求停止。
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	return mobile.RunExec(ctx, mobile.ExecOptions{
		In:       in,
		Out:      out,
		Runner:   mobile.NewRunner(version, rev),
		Version:  version,
		Rev:      rev,
		Provider: o.provider,
		Uid:      os.Geteuid(),
		Pid:      os.Getpid(),
	})
}

// protectStdout 把真正的标准输出复制到一个私有描述符并返回它，再让 fd 1 指向标准错误：
// 此后任何误写 os.Stdout 的代码（fmt.Println、第三方库、Go 运行时的告警）都进 stderr，不会混进协议行。
// 协议只走返回的这个文件。
func protectStdout() (*os.File, error) {
	fd, err := syscall.Dup(1)
	if err != nil {
		return nil, fmt.Errorf("复制标准输出失败: %w", err)
	}
	syscall.CloseOnExec(fd)
	if err := syscall.Dup3(2, 1, 0); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("让标准输出改指向标准错误失败: %w", err)
	}
	return os.NewFile(uintptr(fd), "protocol-stdout"), nil
}
