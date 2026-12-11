package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// 升级前预演（#336 / M3，Agent 升级改造 #333）：交接给升级进程之前，让**新程序自己**跑一次 `selfcheck`——
// 版本对不对、能不能对着 Hub 做一次探测握手（拨号、证书与指纹、代理、协议版本、身份签名、Hub 对这台主机的判定）。
// 没通过就不交接：已安装的程序一个字节都没动，原因当场报给 Hub 与管理员，而不是换上去、重启、等 90 秒超时、再回滚之后才知道。
//
// 为什么由 Agent 进程来跑，而不是升级进程：
//   - 新程序要在**和真实服务相同的环境**里试——同一个用户、同样的环境变量（代理设置 HTTPS_PROXY 等都靠它）、同样的网络。
//     升级进程是 systemd-run 起的瞬态单元，不继承服务单元里的环境，用它来试会在需要代理的主机上误报「连不上」，
//     那就成了「永远升不上去」，比不预演还糟；
//   - 此时事务日志还没建、什么都没改，失败只是一次干净的「没有开始」，不需要任何善后。
//
// 预演宁可漏报也不误报：新程序不认识 selfcheck（版本较旧）、服务端是不认识探测握手的旧版 Hub，都按「没法预演」放行——
// 真正的保险仍然是替换之后「等新版本上线、等不到就回滚」。

// rehearseNewBinary 对新程序运行 selfcheck，返回 nil 表示可以交接。
// 新程序继承 Agent 的环境（ops.run 不改环境），受 ops.run 的 60 秒硬上限约束；selfcheck 自己的探测上限更短。
func rehearseNewBinary(ctx context.Context, ops selfOps, cfg resolved, newBinary, version string, logf func(string, ...any)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	out, runErr := ops.run(newBinary, rehearseArgs(cfg, version)...)
	verdict, err := judgeSelfcheck(out, runErr, version)
	if err != nil {
		return err
	}
	if logf != nil {
		logf("升级前预演：%s", verdict)
	}
	return nil
}

// rehearseArgs 是 selfcheck 的命令行：服务端地址、证书指纹、是否允许明文、数据目录都取自正在运行的 Agent 的配置。
func rehearseArgs(cfg resolved, version string) []string {
	args := []string{"selfcheck", "--expect-version", version}
	if cfg.target.URL == "" {
		return append(args, "--no-probe")
	}
	args = append(args, "--server", cfg.target.URL)
	for _, p := range cfg.trust.Pins {
		args = append(args, "--pin", p)
	}
	if cfg.trust.Insecure {
		args = append(args, "--insecure")
	}
	if cfg.dataDir != "" {
		args = append(args, "--data-dir", cfg.dataDir)
	}
	return args
}

// judgeSelfcheck 解读新程序 selfcheck 的输出与退出情况：通过（含「没法预演而放行」）返回一句结论，没通过返回原因。
// 只认输出里的结果行，不单凭退出码下结论。
func judgeSelfcheck(out string, runErr error, version string) (string, error) {
	rep, ok := parseSelfcheck(out)
	if !ok {
		switch {
		case strings.Contains(out, "未知命令"):
			return "新程序还不认识 selfcheck（版本较旧），没法预演，放行", nil
		case runErr != nil:
			return "", fmt.Errorf("新程序在这台主机上没能完成自检（%v）：%s", runErr, tailText(out, 300))
		}
		return "", errors.New("新程序的自检没有给出可识别的结果：" + tailText(out, 300))
	}
	if rep.Version != version {
		return "", fmt.Errorf("新程序自报的版本是 %q，不是期望的 %q", rep.Version, version)
	}
	if rep.Class != "" || rep.Probe == selfcheckProbeFailed {
		switch rep.Class {
		case selfcheckClassVersion:
			return "", errors.New(rep.Detail)
		case "connect":
			return "", errors.New("新程序连不上服务端：" + rep.Detail)
		case "rejected":
			return "", errors.New("服务端拒绝了新程序的探测握手：" + rep.Detail)
		case "identity":
			return "", errors.New("新程序读不到这台主机的身份：" + rep.Detail)
		}
		return "", errors.New("新程序的自检没有通过：" + rep.Detail)
	}
	switch rep.Probe {
	case selfcheckProbeOK:
		return fmt.Sprintf("新程序 %s 对服务端做了探测握手，通过（服务端判定这台主机为 %s）", rep.Version, rep.Status), nil
	case selfcheckProbeReachable:
		return fmt.Sprintf("新程序 %s 能连上服务端（服务端是不认识探测握手的旧版本，没有做进一步验证）", rep.Version), nil
	}
	return fmt.Sprintf("新程序 %s 版本正确（没有做探测握手）", rep.Version), nil
}

// tailText 取输出末尾至多 n 个字符，去掉首尾空白；用于把新程序的报错带进失败原因。
func tailText(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
}
