package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// 守护进程空闲换新（#337 / M4）在 Linux 上的两个本机核对：systemd 托管核对与磁盘上程序的核对。
// 它们是「是否放行换新」的最后一道关：判错放行，等于让守护进程退出之后拉起一个起不来、或者仍是旧版本的程序。

// holderUnitShow 造一份 systemctl show 的输出。
func holderUnitShow(mainPID, active, restart string) string {
	return "MainPID=" + mainPID + "\nActiveState=" + active + "\nRestart=" + restart + "\n"
}

const holderExecStartOut = "ExecStart={ path=/usr/local/bin/relaymesh-agent ; " +
	"argv[]=/usr/local/bin/relaymesh-agent holder run --data-dir /var/lib/relaymesh-agent ; ignore_errors=no ; " +
	"start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }"

// recordingOps 是脚本化的 selfOps：按命令行前缀回答，并记下所有命令。
type recordingOps struct {
	euid    int
	answers map[string]string
	errs    map[string]error
	cmds    []string
}

func (r *recordingOps) ops() selfOps {
	return selfOps{
		geteuid: func() int { return r.euid },
		run: func(name string, args ...string) (string, error) {
			line := strings.TrimSpace(name + " " + strings.Join(args, " "))
			r.cmds = append(r.cmds, line)
			for prefix, err := range r.errs {
				if strings.HasPrefix(line, prefix) {
					return r.answers[prefix], err
				}
			}
			for prefix, out := range r.answers {
				if strings.HasPrefix(line, prefix) {
					return out, nil
				}
			}
			return "", errors.New("没有预设的回答: " + line)
		},
	}
}

func TestHolderManagedBySystemdAcceptsOnlyAUnitThatOwnsThisHolderAndRestartsIt(t *testing.T) {
	cases := []struct {
		name    string
		show    string
		pid     int
		managed bool
		why     string
	}{
		{"托管、主进程就是它、退出后会被拉起", holderUnitShow("1234", "active", "always"), 1234, true, ""},
		{"Restart=on-success 也会在正常退出之后拉起", holderUnitShow("1234", "active", "on-success"), 1234, true, ""},
		{"单元的主进程是另一个进程（守护进程是手动起的）", holderUnitShow("999", "active", "always"), 1234, false, "不是这个守护进程"},
		{"单元没在运行", holderUnitShow("0", "inactive", "always"), 1234, false, "不是 active"},
		{"单元在重启中", holderUnitShow("0", "activating", "always"), 1234, false, "不是 active"},
		{"Restart=no：退出就没了", holderUnitShow("1234", "active", "no"), 1234, false, "不会被自动拉起"},
		{"Restart=on-failure：正常退出不拉起", holderUnitShow("1234", "active", "on-failure"), 1234, false, "不会被自动拉起"},
		{"Restart=on-abnormal", holderUnitShow("1234", "active", "on-abnormal"), 1234, false, "不会被自动拉起"},
		{"没有 MainPID", "ActiveState=active\nRestart=always\n", 1234, false, "不是这个守护进程"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &recordingOps{answers: map[string]string{"systemctl show": c.show}}
			ok, why := holderManagedBySystemd(r.ops(), false, c.pid)
			if ok != c.managed || (c.why != "" && !strings.Contains(why, c.why)) || (c.managed && why != "") {
				t.Fatalf("ok=%v why=%q，期望 managed=%v 且原因含 %q", ok, why, c.managed, c.why)
			}
		})
	}
}

func TestHolderManagedBySystemdAsksTheRightScopeAndUnit(t *testing.T) {
	r := &recordingOps{answers: map[string]string{"systemctl": holderUnitShow("7", "active", "always")}}
	holderManagedBySystemd(r.ops(), false, 7)
	holderManagedBySystemd(r.ops(), true, 7)
	if len(r.cmds) != 2 {
		t.Fatalf("命令: %v", r.cmds)
	}
	if strings.Contains(r.cmds[0], "--user") || !strings.HasSuffix(r.cmds[0], systemdHolderUnitName) {
		t.Errorf("系统级: %s", r.cmds[0])
	}
	if !strings.HasPrefix(r.cmds[1], "systemctl --user show") || !strings.HasSuffix(r.cmds[1], systemdHolderUnitName) {
		t.Errorf("用户级: %s", r.cmds[1])
	}
	for _, p := range []string{"-p MainPID", "-p ActiveState", "-p Restart"} {
		if !strings.Contains(r.cmds[0], p) {
			t.Errorf("应只读地问 %s: %s", p, r.cmds[0])
		}
	}
}

func TestHolderManagedBySystemdSaysWhySystemctlFailed(t *testing.T) {
	r := &recordingOps{
		answers: map[string]string{"systemctl --user show": "Failed to connect to bus: No medium found"},
		errs:    map[string]error{"systemctl --user show": errors.New("exit status 1")},
	}
	ok, why := holderManagedBySystemd(r.ops(), true, 5)
	if ok || !strings.Contains(why, "systemctl show 失败") || !strings.Contains(why, "Failed to connect to bus") {
		t.Fatalf("问不出来就不放行，并把原因带上: ok=%v why=%q", ok, why)
	}
	if strings.Contains(why, "\n") {
		t.Fatalf("原因应是一行: %q", why)
	}
}

func TestParseHolderExecStart(t *testing.T) {
	cases := []struct {
		name   string
		out    string
		path   string
		prefix []string
		ok     bool
	}{
		{"常见写法", holderExecStartOut, "/usr/local/bin/relaymesh-agent", nil, true},
		{"holder 前面还有子命令", "ExecStart={ path=/usr/bin/relaymesh ; argv[]=/usr/bin/relaymesh agent holder run --x 1 ; ignore_errors=no ; start_time=[n/a] }",
			"/usr/bin/relaymesh", []string{"agent"}, true},
		{"没有 ExecStart", "", "", nil, false},
		{"没有 argv", "ExecStart={ path=/usr/bin/x ; ignore_errors=no }", "", nil, false},
		{"相对路径不认", "ExecStart={ path=relaymesh-agent ; argv[]=relaymesh-agent holder run ; ignore_errors=no }", "", nil, false},
		{"不是 holder run（例如这是 Agent 单元）", "ExecStart={ path=/usr/bin/x ; argv[]=/usr/bin/x run --server https://h ; ignore_errors=no }", "", nil, false},
		{"只有 holder 没有 run", "ExecStart={ path=/usr/bin/x ; argv[]=/usr/bin/x holder status ; ignore_errors=no }", "", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, prefix, ok := parseHolderExecStart(c.out)
			if ok != c.ok || path != c.path || strings.Join(prefix, " ") != strings.Join(c.prefix, " ") {
				t.Fatalf("path=%q prefix=%q ok=%v", path, prefix, ok)
			}
		})
	}
}

func renewSelfcheckOut(version, class, detail string) string {
	line := `RM-SELFCHECK {"v":1,"version":"` + version + `","protocol":1,"os":"linux","arch":"amd64","probe":"skipped"`
	if class != "" {
		line += `,"class":"` + class + `","detail":"` + detail + `"`
	}
	return line + "}"
}

func TestHolderInstalledProgramCheck(t *testing.T) {
	const prog = "/usr/local/bin/relaymesh-agent"
	cases := []struct {
		name    string
		out     string
		runErr  error
		wantErr string // 空表示应通过
	}{
		{"磁盘上的程序就是正在运行的版本", renewSelfcheckOut("v1.7.0", "", ""), nil, ""},
		{"版本不同：Agent 还没换上它或被覆盖", renewSelfcheckOut("v1.6.0", "", ""), nil, "自报版本是 \"v1.6.0\""},
		{"比 Agent 还旧、不认识 selfcheck：不是同一个版本，不放行", "未知命令 selfcheck", errors.New("exit status 2"), "没有给出可识别的自检结果"},
		{"程序起不来", "", errors.New("fork/exec: no such file or directory"), "没有给出可识别的自检结果"},
		{"自检自己报告了失败", renewSelfcheckOut("v1.7.0", "identity", "身份文件读不了"), errors.New("exit status 1"), "身份文件读不了"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &recordingOps{
				answers: map[string]string{"systemctl show": holderExecStartOut, prog: c.out},
				errs:    map[string]error{},
			}
			if c.runErr != nil {
				r.errs[prog] = c.runErr
			}
			err := holderInstalledProgramCheck(r.ops(), false, "v1.7.0")
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("应通过: %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("应拒绝并含 %q: %v", c.wantErr, err)
			}
			// 命令序列：先读单元的 ExecStart，再用那一份程序做不探测 Hub 的自检，并核对版本。
			if len(r.cmds) != 2 || !strings.HasPrefix(r.cmds[0], "systemctl show -p ExecStart") ||
				r.cmds[1] != prog+" selfcheck --no-probe --expect-version v1.7.0" {
				t.Fatalf("命令序列不对: %q", r.cmds)
			}
		})
	}
}

func TestHolderInstalledProgramCheckKeepsTheSubcommandPrefix(t *testing.T) {
	r := &recordingOps{answers: map[string]string{
		"systemctl --user show": "ExecStart={ path=/usr/bin/relaymesh ; argv[]=/usr/bin/relaymesh agent holder run ; ignore_errors=no }",
		"/usr/bin/relaymesh":    renewSelfcheckOut("v1.7.0", "", ""),
	}}
	if err := holderInstalledProgramCheck(r.ops(), true, "v1.7.0"); err != nil {
		t.Fatal(err)
	}
	if got, want := r.cmds[1], "/usr/bin/relaymesh agent selfcheck --no-probe --expect-version v1.7.0"; got != want {
		t.Fatalf("单元里程序后面的前缀参数要原样带上: %q", got)
	}
	if !strings.HasPrefix(r.cmds[0], "systemctl --user show") {
		t.Fatalf("用户级单元要问用户级 systemd: %q", r.cmds[0])
	}
}

func TestHolderInstalledProgramCheckRefusesWhatItCannotRead(t *testing.T) {
	// 读不懂单元（或 systemctl 失败）就不放行，而且根本不会去运行任何程序。
	for name, r := range map[string]*recordingOps{
		"读不懂 ExecStart": {answers: map[string]string{"systemctl show": "ExecStart=\n"}},
		"systemctl 失败": {
			answers: map[string]string{"systemctl show": "Unit not found."},
			errs:    map[string]error{"systemctl show": errors.New("exit status 1")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := holderInstalledProgramCheck(r.ops(), false, "v1.7.0"); err == nil {
				t.Fatal("应拒绝")
			}
			if len(r.cmds) != 1 {
				t.Fatalf("不该运行任何程序: %q", r.cmds)
			}
		})
	}
}

func TestLinuxHolderRenewWiring(t *testing.T) {
	r := &recordingOps{
		euid: 1000,
		answers: map[string]string{
			"systemctl --user show -p MainPID":   holderUnitShow("77", "active", "always"),
			"systemctl --user show -p ExecStart": holderExecStartOut,
			"/usr/local/bin/relaymesh-agent":     renewSelfcheckOut("v1.7.0", "", ""),
		},
	}
	opts := linuxHolderRenew(r.ops(), resolved{dataDir: "/var/lib/rm"})
	if opts == nil || opts.DataDir != "/var/lib/rm" || opts.Managed == nil || opts.Installed == nil {
		t.Fatalf("应带上数据目录与两个核对: %+v", opts)
	}
	if ok, why := opts.Managed(context.Background(), 77); !ok {
		t.Fatalf("普通用户应问用户级 systemd: %s", why)
	}
	if err := opts.Installed(context.Background(), "v1.7.0"); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.cmds {
		if strings.HasPrefix(c, "systemctl ") && !strings.HasPrefix(c, "systemctl --user ") {
			t.Errorf("非 root 不该碰系统级 systemd: %q", c)
		}
	}

	root := &recordingOps{euid: 0, answers: map[string]string{"systemctl show": holderUnitShow("77", "active", "always")}}
	opts = linuxHolderRenew(root.ops(), resolved{dataDir: "/var/lib/rm"})
	if ok, why := opts.Managed(context.Background(), 77); !ok {
		t.Fatalf("root 应问系统级 systemd: %s", why)
	}
	if strings.Contains(root.cmds[0], "--user") {
		t.Errorf("root 不该带 --user: %q", root.cmds[0])
	}
}

// ---------- #413：守护进程单元装在哪一级 ----------
//
// root 的守护进程单元可能在系统级，也可能在 root 自己的用户级 systemd 里（`install --user`，tkydev 就是这样）。
// 过去 root 一律只问系统级：用户级装法下系统级没有这个单元（systemctl show 以 0 退出，给出 inactive / MainPID=0），
// 托管核对永远是「不是由服务管理器托管的」，同意了守护进程换新也永远不会发生。
// 现在按「哪一级的单元正托管着这个守护进程」来问，磁盘上程序的核对读同一级的单元。

const (
	holderShowSys      = "systemctl show -p MainPID -p ActiveState -p Restart " + systemdHolderUnitName
	holderShowUser     = "systemctl --user show -p MainPID -p ActiveState -p Restart " + systemdHolderUnitName
	holderExecStartSys = "systemctl show -p ExecStart " + systemdHolderUnitName
	holderExecStartUsr = "systemctl --user show -p ExecStart " + systemdHolderUnitName
	holderSelfcheckCmd = "/usr/local/bin/relaymesh-agent selfcheck --no-probe --expect-version v1.7.0"
)

func TestLinuxHolderRenewRootFindsAUserLevelUnit(t *testing.T) {
	r := &recordingOps{
		euid: 0,
		answers: map[string]string{
			// 系统级没有这个单元：不存在的单元 systemctl show 也以 0 退出
			"systemctl show -p MainPID":          holderUnitShow("0", "inactive", "no"),
			"systemctl show -p ExecStart":        "ExecStart=\n",
			"systemctl --user show -p MainPID":   holderUnitShow("77", "active", "always"),
			"systemctl --user show -p ExecStart": holderExecStartOut,
			"/usr/local/bin/relaymesh-agent":     renewSelfcheckOut("v1.7.0", "", ""),
		},
	}
	opts := linuxHolderRenew(r.ops(), resolved{dataDir: "/root/.local/state/rm"})
	if ok, why := opts.Managed(context.Background(), 77); !ok {
		t.Fatalf("系统级没有单元、用户级托管着它：托管核对应通过: %s", why)
	}
	if err := opts.Installed(context.Background(), "v1.7.0"); err != nil {
		t.Fatalf("程序核对应读用户级单元的程序并通过: %v", err)
	}
	want := []string{holderShowSys, holderShowUser, holderExecStartUsr, holderSelfcheckCmd}
	if strings.Join(r.cmds, "\n") != strings.Join(want, "\n") {
		t.Fatalf("先问系统级、再问用户级；程序核对只读托管着它的那一级，不碰系统级:\n got %q\nwant %q", r.cmds, want)
	}
}

func TestLinuxHolderRenewRootUsesTheSystemLevelUnitThatOwnsTheHolder(t *testing.T) {
	r := &recordingOps{
		euid: 0,
		answers: map[string]string{
			"systemctl show -p MainPID":      holderUnitShow("77", "active", "always"),
			"systemctl show -p ExecStart":    holderExecStartOut,
			"/usr/local/bin/relaymesh-agent": renewSelfcheckOut("v1.7.0", "", ""),
		},
	}
	opts := linuxHolderRenew(r.ops(), resolved{dataDir: "/var/lib/rm"})
	if ok, why := opts.Managed(context.Background(), 77); !ok {
		t.Fatalf("系统级托管着它应通过: %s", why)
	}
	if err := opts.Installed(context.Background(), "v1.7.0"); err != nil {
		t.Fatal(err)
	}
	// 系统级已经托管着它，就不必再去问用户级（root 没有用户管理器时那一问还会白白失败）
	want := []string{holderShowSys, holderExecStartSys, holderSelfcheckCmd}
	if strings.Join(r.cmds, "\n") != strings.Join(want, "\n") {
		t.Fatalf("命令序列不对:\n got %q\nwant %q", r.cmds, want)
	}
}

func TestLinuxHolderRenewUnmanagedReasonNamesEveryScopeThatWasAsked(t *testing.T) {
	// root：系统级的单元在运行、但主进程是另一个进程；用户级没有单元。原因里两级各说各的，不能只剩一级。
	r := &recordingOps{euid: 0, answers: map[string]string{
		"systemctl show":        holderUnitShow("999", "active", "always"),
		"systemctl --user show": holderUnitShow("0", "inactive", "no"),
	}}
	ok, why := linuxHolderRenew(r.ops(), resolved{}).Managed(context.Background(), 77)
	if ok {
		t.Fatal("两级都不托管它，不应通过")
	}
	for _, want := range []string{"系统级：", "用户级：", "主进程是 999", "不是 active"} {
		if !strings.Contains(why, want) {
			t.Errorf("原因里应有 %q: %s", want, why)
		}
	}
	if strings.Contains(why, "\n") {
		t.Errorf("原因应是一行: %q", why)
	}

	// 普通用户只有一级可问：原因原样给出，不加范围前缀
	u := &recordingOps{euid: 1000, answers: map[string]string{"systemctl --user show": holderUnitShow("0", "inactive", "no")}}
	if ok, why := linuxHolderRenew(u.ops(), resolved{}).Managed(context.Background(), 77); ok ||
		strings.Contains(why, "用户级：") || strings.Contains(why, "系统级：") || !strings.Contains(why, "不是 active") {
		t.Fatalf("单一范围的原因不加前缀: ok=%v why=%q", ok, why)
	}
	if len(u.cmds) != 1 || !strings.HasPrefix(u.cmds[0], "systemctl --user ") {
		t.Fatalf("普通用户只问用户级: %q", u.cmds)
	}
}

func TestLinuxHolderRenewInstalledWithoutManagedTriesEveryScope(t *testing.T) {
	prog := "/usr/local/bin/relaymesh-agent"

	// 没有先走托管核对（单独调用）：系统级读不出单元、用户级读得出 → 通过
	r := &recordingOps{euid: 0, answers: map[string]string{
		"systemctl show -p ExecStart":        "ExecStart=\n",
		"systemctl --user show -p ExecStart": holderExecStartOut,
		prog:                                 renewSelfcheckOut("v1.7.0", "", ""),
	}}
	if err := linuxHolderRenew(r.ops(), resolved{}).Installed(context.Background(), "v1.7.0"); err != nil {
		t.Fatalf("用户级的程序核对通过就该通过: %v", err)
	}

	// 两级都不行：报第一级（系统级）的错
	bad := &recordingOps{
		euid: 0,
		answers: map[string]string{
			"systemctl show -p ExecStart":        "Unit not found.",
			"systemctl --user show -p ExecStart": "ExecStart=\n",
		},
		errs: map[string]error{"systemctl show -p ExecStart": errors.New("exit status 1")},
	}
	err := linuxHolderRenew(bad.ops(), resolved{}).Installed(context.Background(), "v1.7.0")
	if err == nil || !strings.Contains(err.Error(), "systemctl show 失败") {
		t.Fatalf("都不通过应报第一级的错: %v", err)
	}
}

func TestLinuxHolderRenewForgetsTheScopeWhenManagedFailsLater(t *testing.T) {
	// 第一次托管核对在用户级通过；第二次（守护进程已不在了）没有任何一级托管它。
	// 之后单独调用的程序核对不能还拿着上一次的「用户级」——要从头按顺序试。
	prog := "/usr/local/bin/relaymesh-agent"
	r := &recordingOps{euid: 0, answers: map[string]string{
		"systemctl show -p MainPID":          holderUnitShow("0", "inactive", "no"),
		"systemctl --user show -p MainPID":   holderUnitShow("77", "active", "always"),
		"systemctl show -p ExecStart":        holderExecStartOut,
		"systemctl --user show -p ExecStart": holderExecStartOut,
		prog:                                 renewSelfcheckOut("v1.7.0", "", ""),
	}}
	opts := linuxHolderRenew(r.ops(), resolved{})
	if ok, why := opts.Managed(context.Background(), 77); !ok {
		t.Fatal(why)
	}
	if ok, _ := opts.Managed(context.Background(), 88); ok { // 主进程是 77，不是 88
		t.Fatal("第二次问的是另一个进程号，不应通过")
	}
	r.cmds = nil
	if err := opts.Installed(context.Background(), "v1.7.0"); err != nil {
		t.Fatal(err)
	}
	if len(r.cmds) == 0 || r.cmds[0] != holderExecStartSys {
		t.Fatalf("托管核对失败之后不该沿用上一次的范围，应从系统级开始试: %q", r.cmds)
	}
}
