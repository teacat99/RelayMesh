package cli

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 用假的 Windows 验证升级：先真的 doInstallWindows 装一遍，再升级——
// 「任务定义没被重写、守护进程没被动」是对着安装产生的真实文件与命令记录验证的。

// newerExe 让「当前正在运行的程序」变成带标记的新版本。
func newerExe(t *testing.T, f *fakeWin) {
	t.Helper()
	if err := os.WriteFile(f.w.exe, append(makePE(0x20b, peSubsystemCUI), []byte("v2")...), 0o755); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func schtasksVerbs(cmds []string) []string {
	var verbs []string
	for _, c := range cmds {
		if strings.HasPrefix(c, "schtasks ") {
			verbs = append(verbs, strings.Fields(c)[1])
		}
	}
	return verbs
}

func TestUpgradeWindowsUserScopeReplacesImagesWithoutRewritingTasks(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winCfg(t, common{user: true}), f.w); err != nil {
		t.Fatal(err)
	}
	created := len(f.xmls)
	f.cmds = nil
	newerExe(t, f)

	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.User || res.TaskName != "RelayMeshAgent-HOST_alice" || !res.Started {
		t.Fatalf("结果不对: %+v", res)
	}
	con, gui := readFile(t, res.BinPath), readFile(t, res.TaskBinPath)
	if !strings.HasSuffix(string(con), "v2") || !strings.HasSuffix(string(gui), "v2") {
		t.Fatal("控制台版与无窗口版都应换成新版本")
	}
	if binary.LittleEndian.Uint16(gui[0x80+4+20+68:]) != peSubsystemGUI {
		t.Fatal("计划任务启动的应是无窗口版")
	}
	// 任务定义不能被重写（服务端地址、数据目录等保持原样）；顺序：先停、再启动。
	if len(f.xmls) != created {
		t.Fatal("升级不应重新创建计划任务")
	}
	verbs := strings.Join(schtasksVerbs(f.cmds), ",")
	if strings.Contains(verbs, "/Create") || strings.Contains(verbs, "/Delete") {
		t.Fatalf("升级不应创建或删除任务: %s", verbs)
	}
	if !strings.HasSuffix(verbs, "/End,/Run") {
		t.Fatalf("应先停再启动: %s", verbs)
	}
}

func TestUpgradeWindowsSystemScopeWhenElevated(t *testing.T) {
	f := newFakeWin(t, true)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winCfg(t, common{}), f.w); err != nil {
		t.Fatal(err)
	}
	newerExe(t, f)
	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.User || res.TaskName != "RelayMeshAgent" || !strings.HasPrefix(res.BinPath, filepath.Join(f.w.progFiles, "RelayMesh Agent")) {
		t.Fatalf("管理员应升级系统级安装: %+v", res)
	}
}

func TestUpgradeWindowsNonElevatedSeesSystemInstallAndAsksForAdmin(t *testing.T) {
	f := newFakeWin(t, true)
	env := testEnv(t)
	res0, err := doInstallWindows(env, winCfg(t, common{}), f.w)
	if err != nil {
		t.Fatal(err)
	}
	f.w.elevated = false
	f.cmds = nil
	newerExe(t, f)

	_, err = doUpgradeWindows(env, f.w, false)
	if !errors.Is(err, errWinUpgradeNeedsAdmin) {
		t.Fatalf("应提示需要管理员: %v", err)
	}
	if strings.Contains(strings.Join(schtasksVerbs(f.cmds), ","), "/End") {
		t.Fatal("被拒绝时不应停任何任务")
	}
	if strings.HasSuffix(string(readFile(t, res0.BinPath)), "v2") {
		t.Fatal("被拒绝时不应替换程序")
	}
}

func TestUpgradeWindowsWhenNothingIsInstalled(t *testing.T) {
	f := newFakeWin(t, true)
	if _, err := doUpgradeWindows(testEnv(t), f.w, false); !errors.Is(err, errWinNothingToUpgrade) {
		t.Fatalf("没装任务时应指向 install: %v", err)
	}
	if _, err := doUpgradeWindows(testEnv(t), f.w, true); !errors.Is(err, errWinNothingToUpgrade) {
		t.Fatalf("--user 同样: %v", err)
	}
	for _, c := range f.cmds {
		if strings.Contains(c, "/End") || strings.Contains(c, "/Run") {
			t.Fatalf("没装任务时不应停 / 启: %s", c)
		}
	}
}

func TestUpgradeWindowsKeepsARunningHolder(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	inst, err := doInstallWindows(env, winHolderCfg(t, common{user: true}), f.w)
	if err != nil {
		t.Fatal(err)
	}
	holderBefore := readFile(t, inst.HolderTaskBinPath)
	f.cmds = nil
	newerExe(t, f)

	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.HolderState != "kept" || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "holder restart") {
		t.Fatalf("运行中的守护进程应保持不动并给出提示: %+v", res)
	}
	// 回归：PowerShell 里照抄「`…holder restart`」会把结尾的反引号一起带走，得到「未知的 holder 子命令 "restart`"」
	assertCommandLineEndsWith(t, res.Notes[0], "holder restart")
	if string(readFile(t, inst.HolderTaskBinPath)) != string(holderBefore) {
		t.Fatal("守护进程的映像不能被替换（它正持有终端会话）")
	}
	for _, c := range f.cmds {
		if strings.Contains(c, winHolderTaskName) {
			t.Fatalf("不应碰守护进程的任务: %s", c)
		}
	}
	if !strings.HasSuffix(string(readFile(t, res.TaskBinPath)), "v2") {
		t.Fatal("Agent 自己的映像应换成新版本")
	}
}

func TestUpgradeWindowsRefreshesAStoppedHolder(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	inst, err := doInstallWindows(env, winHolderCfg(t, common{user: true}), f.w)
	if err != nil {
		t.Fatal(err)
	}
	f.running[inst.HolderTaskBinPath] = false // 守护进程此刻没在运行
	newerExe(t, f)

	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.HolderState != "refreshed" || !strings.HasSuffix(string(readFile(t, inst.HolderTaskBinPath)), "v2") {
		t.Fatalf("没在运行的守护进程应换上新版本的程序: %+v", res)
	}
}

func TestUpgradeWindowsFailsIfTheOldInstanceWontExit(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	inst, err := doInstallWindows(env, winCfg(t, common{user: true}), f.w)
	if err != nil {
		t.Fatal(err)
	}
	f.w.procs = func(image string) []int {
		if image == inst.TaskBinPath {
			return []int{4242}
		}
		return nil
	}
	f.failOn["schtasks /End"] = errors.New("exit status 1")
	f.outOn["schtasks /End"] = "错误: 拒绝访问。"
	newerExe(t, f)

	_, err = doUpgradeWindows(env, f.w, false)
	if err == nil || !strings.Contains(err.Error(), "没有退出") || !strings.Contains(err.Error(), "拒绝访问") {
		t.Fatalf("应说明旧进程没退出并带上 schtasks 的输出: %v", err)
	}
	if strings.HasSuffix(string(readFile(t, inst.BinPath)), "v2") {
		t.Fatal("旧进程没退出时不应替换程序")
	}
}

func TestUpgradeWindowsRefusesToUpgradeFromTheInstalledImage(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	inst, err := doInstallWindows(env, winCfg(t, common{user: true}), f.w)
	if err != nil {
		t.Fatal(err)
	}
	f.cmds = nil
	f.w.exe = strings.ToUpper(inst.BinPath) // Windows 路径不分大小写
	_, err = doUpgradeWindows(env, f.w, false)
	if err == nil || !strings.Contains(err.Error(), "已安装的程序本身") {
		t.Fatalf("应提示先获取新版本: %v", err)
	}
	if strings.Contains(strings.Join(schtasksVerbs(f.cmds), ","), "/End") {
		t.Fatal("拒绝时不应停任务")
	}
}

// TM1801 的第一次真实升级：旧实例刚被 /End 停掉，立刻到来的 /Run 报成功却没起进程（任务的策略是「实例已存在则忽略」），
// 新 Agent 直到 3 分 50 秒后看门狗的触发点才被拉起来。升级现在要自己再启动一次。
func TestUpgradeWindowsRetriesTheRunWhenTheFirstStartIsSwallowed(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winCfg(t, common{user: true}), f.w); err != nil {
		t.Fatal(err)
	}
	f.cmds = nil
	f.ignoreRuns = 1 // 第 1 次启动被吞掉
	newerExe(t, f)

	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Started || res.RunAttempts != 2 {
		t.Fatalf("应在第 2 次启动时看到进程: %+v", res)
	}
	if verbs := strings.Join(schtasksVerbs(f.cmds), ","); !strings.HasSuffix(verbs, "/End,/Run,/Run") {
		t.Fatalf("应先停、再启动两次: %s", verbs)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "前 1 次启动没有拉起进程") || !strings.Contains(res.Notes[0], "第 2 次成功") {
		t.Fatalf("应把重试如实写进提示: %v", res.Notes)
	}
	printWindowsUpgrade(env, res)
	out := env.Stdout.(*syncBuffer).String()
	if !strings.Contains(out, "状态      : 运行中") || strings.Contains(out, "看门狗") {
		t.Fatalf("重试成功后不该再吓人，只需要如实提一句:\n%s", out)
	}
}

func TestUpgradeWindowsStartsOnlyOnceWhenTheProcessAppearsImmediately(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winCfg(t, common{user: true}), f.w); err != nil {
		t.Fatal(err)
	}
	f.cmds = nil
	newerExe(t, f)

	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Started || res.RunAttempts != 1 || len(res.Notes) != 0 {
		t.Fatalf("一次就起来时不该重试也不该有提示: %+v", res)
	}
	if verbs := strings.Join(schtasksVerbs(f.cmds), ","); strings.Count(verbs, "/Run") != 1 {
		t.Fatalf("只应启动一次: %s", verbs)
	}
}

func TestUpgradeWindowsGivesUpAfterThreeRunsAndExplainsTheWatchdog(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winCfg(t, common{user: true}), f.w); err != nil {
		t.Fatal(err)
	}
	f.cmds = nil
	f.ignoreRuns = 99 // 一直起不来
	newerExe(t, f)

	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatalf("程序已经换好，起不来不算升级失败（看门狗会兜底）: %v", err)
	}
	if res.Started || res.RunAttempts != winUpgradeRunAttempts {
		t.Fatalf("应试满 %d 次仍没起来: %+v", winUpgradeRunAttempts, res)
	}
	if verbs := strings.Join(schtasksVerbs(f.cmds), ","); strings.Count(verbs, "/Run") != winUpgradeRunAttempts {
		t.Fatalf("应恰好启动 %d 次: %s", winUpgradeRunAttempts, verbs)
	}
	printWindowsUpgrade(env, res)
	out := env.Stdout.(*syncBuffer).String()
	for _, want := range []string{"已启动 3 次", "看门狗", "每 5 分钟", "最迟约 5 分钟", "显示离线", "agent.log"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出里应有 %q:\n%s", want, out)
		}
	}
	// 命令单独占一行（缩进），前面没有反引号等多余字符，PowerShell 里整行照抄就能运行。
	if !strings.Contains(out, "\n    schtasks /Run /TN RelayMeshAgent-HOST_alice\n") || strings.ContainsRune(out, '`') {
		t.Fatalf("应给出可直接粘贴的立即启动命令（独占一行、无反引号）:\n%s", out)
	}
}

func TestUpgradeWindowsLaterRunFailureIsNotFatal(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winCfg(t, common{user: true}), f.w); err != nil {
		t.Fatal(err)
	}
	f.cmds = nil
	f.ignoreRuns = 1
	newerExe(t, f)
	base, runs := f.w.run, 0
	f.w.run = func(name string, args ...string) (string, error) {
		if name == "schtasks" && len(args) > 0 && args[0] == "/Run" {
			runs++
			if runs == 2 { // 第 1 次被吞掉，第 2 次才报错
				return "错误: 拒绝访问。", errors.New("exit status 1")
			}
		}
		return base(name, args...)
	}

	res, err := doUpgradeWindows(env, f.w, false)
	if err != nil {
		t.Fatalf("前面已有一次启动请求被接受，后面的重试失败不该让升级报错: %v", err)
	}
	if res.Started || res.RunAttempts != 2 {
		t.Fatalf("应在第 2 次失败后停止重试: %+v", res)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "第 2 次启动计划任务失败") || !strings.Contains(res.Notes[0], "看门狗") {
		t.Fatalf("应记一条提示: %v", res.Notes)
	}
}

func TestPrintWindowsUpgradeWhenStartedStaysQuiet(t *testing.T) {
	env := testEnv(t)
	printWindowsUpgrade(env, winUpgradeResult{
		TaskName: "RelayMeshAgent-HOST_alice", BinPath: `C:\Apps\relaymesh-agent.exe`, Started: true, RunAttempts: 1,
		HolderState: "kept", Notes: []string{"一条提示"},
	})
	out := env.Stdout.(*syncBuffer).String()
	for _, want := range []string{"已升级 RelayMesh Agent 到 1.7.0-test", "状态      : 运行中", "没有动它", "提示：一条提示", "机器码与启用状态不变"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出里应有 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "看门狗") || strings.Contains(out, "schtasks") {
		t.Fatalf("起来了就不该提看门狗与启动命令:\n%s", out)
	}
}

func TestUpgradeWindowsStartFailureStillReportsTheReplacedBinary(t *testing.T) {
	f := newFakeWin(t, false)
	env := testEnv(t)
	if _, err := doInstallWindows(env, winCfg(t, common{user: true}), f.w); err != nil {
		t.Fatal(err)
	}
	f.failOn["schtasks /Run"] = errors.New("exit status 1")
	f.outOn["schtasks /Run"] = "错误: 系统找不到指定的文件。"
	newerExe(t, f)
	_, err := doUpgradeWindows(env, f.w, false)
	if err == nil || !strings.Contains(err.Error(), "已经换成新版本") || !strings.Contains(err.Error(), "系统找不到") {
		t.Fatalf("启动失败应说明程序已换并带上输出: %v", err)
	}
}
