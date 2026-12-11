package cli

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// 守护进程空闲换新（#337 / M4）在 Linux 上的两个本机核对：见 agent.HolderRenewOptions。
// 它们只读：systemctl show 与已安装程序的 selfcheck，不改动任何东西。平台无关的部分放在这个文件里（不带构建标记），
// 方便在任何系统上做单元测试；只有「真实的 selfOps」在 holderrenew_linux.go。

// linuxHolderRenew 返回 agent.Options.HolderRenew。范围（系统级 / 用户级 systemd）按 systemdScopeOrder 去问：
// 普通用户只问用户级；root 先问系统级、再问用户级——哪一级的守护进程单元正托管着这个守护进程，就按哪一级核对（#413：
// root 用 `install --user` 装在自己的用户管理器里时，系统级根本没有这个单元，只问系统级永远得到「不是由服务管理器托管的」）。
// 不要求 Agent 自己是以服务运行的（INVOCATION_ID）：前台运行的 Agent 去换一个由 systemd 托管的守护进程同样安全，
// 要不要换由同意文件与下面两个核对决定。
func linuxHolderRenew(ops selfOps, cfg resolved) *agent.HolderRenewOptions {
	scopes := systemdScopeOrder(ops.geteuid())
	// 托管核对找到了「哪一级托管着它」，磁盘上程序的核对必须读同一级的单元（两级可能各有一个单元、指向不同的程序）。
	// 换新流程里 Installed 总是紧跟在 Managed 通过之后（agent.holderRenewer.preflight），这里记下来即可。
	var (
		mu      sync.Mutex
		managed *bool
	)
	return &agent.HolderRenewOptions{
		DataDir: cfg.dataDir,
		Managed: func(_ context.Context, pid int) (bool, string) {
			user, ok, why := holderManagedInAnyScope(ops, scopes, pid)
			mu.Lock()
			if ok {
				managed = &user
			} else {
				managed = nil
			}
			mu.Unlock()
			return ok, why
		},
		Installed: func(_ context.Context, version string) error {
			mu.Lock()
			found := managed
			mu.Unlock()
			if found != nil {
				return holderInstalledProgramCheck(ops, *found, version)
			}
			// 没有先通过托管核对（单独调用）：每一级都试，哪一级通过都行；都不通过就报第一级的错
			var first error
			for _, user := range scopes {
				err := holderInstalledProgramCheck(ops, user, version)
				if err == nil {
					return nil
				}
				if first == nil {
					first = err
				}
			}
			return first
		},
	}
}

// holderManagedInAnyScope 依次问每一级 systemd，返回托管着这个守护进程的那一级。都不是时，原因里写明每一级各自看到了什么
// （只有一级可问时原样给出，不加范围前缀）。
func holderManagedInAnyScope(ops selfOps, scopes []bool, pid int) (user, ok bool, why string) {
	whys := make([]string, 0, len(scopes))
	for _, u := range scopes {
		managed, w := holderManagedBySystemd(ops, u, pid)
		if managed {
			return u, true, ""
		}
		if len(scopes) > 1 {
			w = systemdScopeName(u) + "：" + w
		}
		whys = append(whys, w)
	}
	return false, false, strings.Join(whys, "；")
}

// systemctlShow 运行 systemctl [--user] show -p … <守护进程单元> 并解析成 key=value；不用 --value，兼容较老的 systemd。
func systemctlShow(ops selfOps, user bool, props ...string) (map[string]string, error) {
	args := []string{"show"}
	for _, p := range props {
		args = append(args, "-p", p)
	}
	args = append(args, systemdHolderUnitName)
	argv := systemctlArgs(serviceScope{user: user}, args...)
	out, err := ops.run(argv[0], argv[1:]...)
	if err != nil {
		return nil, fmt.Errorf("systemctl show 失败: %v %s", err, tailText(out, 160))
	}
	m := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			m[k] = v
		}
	}
	return m, nil
}

// holderManagedBySystemd 判断进程号为 pid 的守护进程是不是由 systemd 的守护进程单元托管、并且退出后会被拉起。
// 三个条件缺一不可：单元在运行；单元的主进程正是这个守护进程（不是手动起的另一个）；Restart= 会在它正常退出之后重启它。
func holderManagedBySystemd(ops selfOps, user bool, pid int) (bool, string) {
	m, err := systemctlShow(ops, user, "MainPID", "ActiveState", "Restart")
	if err != nil {
		return false, oneLineText(err.Error())
	}
	if st := m["ActiveState"]; st != "active" {
		return false, fmt.Sprintf("服务单元 %s 的状态是 %q，不是 active", systemdHolderUnitName, st)
	}
	if got := m["MainPID"]; got != strconv.Itoa(pid) {
		return false, fmt.Sprintf("服务单元 %s 的主进程是 %s，不是这个守护进程（%d）——它不是由这个单元启动的", systemdHolderUnitName, got, pid)
	}
	switch r := m["Restart"]; r {
	case "always", "on-success":
		return true, ""
	default:
		return false, fmt.Sprintf("服务单元的 Restart= 是 %q，守护进程正常退出之后不会被自动拉起", r)
	}
}

var (
	execStartPathRe = regexp.MustCompile(`path=(\S+) ;`)
	execStartArgvRe = regexp.MustCompile(`argv\[\]=(.*?) ; ignore_errors`)
)

// parseHolderExecStart 从 systemctl show -p ExecStart 的输出里取出可执行文件路径，以及它与 holder 子命令之间的前缀参数
// （主程序以子命令形式装成服务时，守护进程单元的命令行是 <程序> <前缀…> holder run …）。解析不出就返回 ok=false。
func parseHolderExecStart(out string) (path string, prefix []string, ok bool) {
	pm := execStartPathRe.FindStringSubmatch(out)
	am := execStartArgvRe.FindStringSubmatch(out)
	if pm == nil || am == nil {
		return "", nil, false
	}
	path = pm[1]
	if !strings.HasPrefix(path, "/") {
		return "", nil, false
	}
	argv := strings.Fields(am[1])
	if len(argv) < 3 {
		return "", nil, false
	}
	for i := 1; i+1 < len(argv); i++ {
		if argv[i] == "holder" && argv[i+1] == "run" {
			return path, append([]string(nil), argv[1:i]...), true
		}
	}
	return "", nil, false
}

// holderInstalledProgramCheck 核对「systemd 拉起新守护进程时会运行的那份程序」：让它自己跑一次 selfcheck（不碰 Hub），
// 能运行、并且自报的版本就是正在运行的 Agent 的版本才算通过。换新之前做这一步，是为了不让守护进程退出之后拉起一个起不来的、
// 或者仍是旧版本的程序——后者等于白换一次，前者会让这台主机没有守护进程。
//
// 与升级前预演不同，这里不接受「新程序不认识 selfcheck」：不认识说明磁盘上的程序比正在运行的 Agent 还旧，它们不是同一个版本。
func holderInstalledProgramCheck(ops selfOps, user bool, version string) error {
	m, err := systemctlShow(ops, user, "ExecStart")
	if err != nil {
		return err
	}
	path, prefix, ok := parseHolderExecStart(m["ExecStart"])
	if !ok {
		return fmt.Errorf("读不懂服务单元 %s 的 ExecStart（%s）", systemdHolderUnitName, tailText(m["ExecStart"], 120))
	}
	args := append(append([]string(nil), prefix...), "selfcheck", "--no-probe", "--expect-version", version)
	out, runErr := ops.run(path, args...)
	return checkInstalledSelfcheck(out, runErr, path, version)
}

// checkInstalledSelfcheck 解读已安装程序 selfcheck 的输出：只认输出里的结果行，不单凭退出码下结论。
func checkInstalledSelfcheck(out string, runErr error, path, version string) error {
	rep, ok := parseSelfcheck(out)
	if !ok {
		return fmt.Errorf("磁盘上的程序 %s 没有给出可识别的自检结果（%v）：%s", path, runErr, tailText(out, 200))
	}
	if rep.Version != version {
		return fmt.Errorf("磁盘上的程序 %s 自报版本是 %q，不是 Agent 正在运行的 %q（Agent 还没有换上它，或它被别的版本覆盖了）", path, rep.Version, version)
	}
	if rep.Class != "" {
		return errors.New(rep.Detail)
	}
	return nil
}

// oneLineText 把多行文字折成一行（写进记录与日志）。
func oneLineText(s string) string { return strings.Join(strings.Fields(s), " ") }
