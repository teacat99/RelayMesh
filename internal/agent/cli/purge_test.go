//go:build !windows

package cli

// 卸载对数据目录的清理（#343 F6 / F8；POSIX 与 Windows 两条卸载流程各一组）。要钉住的几件事：
//   - 升级机制的产物（升级目录、升级器日志、程序旁边的 .prev 备份）每次卸载都跟着程序走，不论 --purge；
//   - --purge 把 Agent 与会话守护进程在数据目录里创建的已知内容删到干净（Q279 a）：身份、同意标记与设置、
//     GUI 唤醒文件、SSH 网关密钥与凭据、命令输出、终端记录；
//   - 不带 --purge 时这些一律保留（默认的卸载承诺保留身份与设置，重装后机器码不变）；
//   - 只按已知名字删：名单之外的文件与目录不动，符号链接只删链接本身，同名的普通文件不是我们的、不动；
//   - 数据目录没有确定（空串）时不拿当前目录去拼路径。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
)

// dataDirFixture 是一个装满了「Agent 会在数据目录里创建的东西」的目录，按卸载时的归属分成三组。
type dataDirFixture struct {
	dir string
	// artifacts 是升级机制的产物：每次卸载都清。
	artifacts []string
	// purge 是只有 --purge 才清的已知内容。
	purge []string
	// keep 是名单之外的东西：任何卸载都不能动。
	keep []string
}

func writeUnder(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newDataDirFixture(t *testing.T, dir string) *dataDirFixture {
	t.Helper()
	f := &dataDirFixture{dir: dir}
	up := agent.UpgradeDir(dir)
	for _, name := range []string{
		"relaymesh-agent.new", "txn.json", "online.json", "last.json", "job.json", "claim.json", "report-queue.json",
		"auto-check.json", "auto-attempts.json", "relaymesh-agent-updater.plist",
	} {
		f.artifacts = append(f.artifacts, writeUnder(t, filepath.Join(up, name), "升级机制的产物"))
	}
	f.artifacts = append(f.artifacts,
		writeUnder(t, filepath.Join(dir, agent.UpdaterLogName), "升级器日志"),
		writeUnder(t, filepath.Join(dir, agent.UpdaterLogName+".1"), "升级器日志（轮转）"),
	)

	if _, err := agent.LoadOrCreateIdentity(dir); err != nil {
		t.Fatal(err)
	}
	f.purge = append(f.purge, agent.IdentityPath(dir))
	if err := agent.SetWebUpgradeAllowed(dir, true); err != nil {
		t.Fatal(err)
	}
	f.purge = append(f.purge, agent.WebUpgradeFlagPath(dir))
	for _, p := range []string{
		agent.AutoUpgradePath(dir), agent.HolderRenewPath(dir), agent.HolderRenewStatePath(dir),
		agent.DeviceLogSharePath(dir), agent.DeviceLogLastPath(dir),
		guiwake.ConsentPath(dir), filepath.Join(dir, "gui-wake-state.json"), guiwake.AuditPath(dir), guiwake.AuditPath(dir) + ".1",
		filepath.Join(holder.StateDir(dir), "state.json"),
		filepath.Join(holder.RunsDir(dir), "run-1", "meta.json"), filepath.Join(holder.RunsDir(dir), "run-1", "head.log"),
		filepath.Join(holder.RecordDir(dir), "sessions", "s1", "meta.json"), filepath.Join(holder.RecordDir(dir), "sessions", "s1", "index.jsonl"),
		filepath.Join(holder.SSHCredDir(dir), "key"), filepath.Join(holder.SSHCredDir(dir), "credentials.json"),
	} {
		f.purge = append(f.purge, writeUnder(t, p, "已知内容"))
	}

	f.keep = []string{
		writeUnder(t, filepath.Join(dir, "notes.txt"), "用户自己的文件"),
		writeUnder(t, filepath.Join(dir, "mine", "data.bin"), "用户自己的目录"),
	}
	return f
}

func (f *dataDirFixture) wantExist(t *testing.T, group string, paths []string, want bool) {
	t.Helper()
	for _, p := range paths {
		if got := pathExists(p); got != want {
			t.Errorf("%s %s: 存在=%v，应为 %v", group, p, got, want)
		}
	}
}

// 不带 --purge：升级机制的产物与程序旁边的 .prev 备份被清掉，其余（身份、同意标记、设置、记录……）原样保留。
func TestUninstallWithoutPurgeRemovesOnlyTheUpgradeArtifacts(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		f := newDataDirFixture(t, r.dataDir)
		prev := writeUnder(t, r.h.sys.p(r.bin+prevSuffix), "上一版的备份")
		res, err := doUninstall(r.env, common{}, false, resolved{dataDir: r.dataDir}, r.h.sys)
		if err != nil {
			t.Fatal(err)
		}
		f.wantExist(t, "升级机制的产物应随程序卸载", f.artifacts, false)
		if pathExists(prev) {
			t.Errorf("程序旁边的 .prev 备份应随程序卸载: %s", prev)
		}
		f.wantExist(t, "不带 --purge 应保留", f.purge, true)
		f.wantExist(t, "名单之外的文件不动", f.keep, true)
		removed := strings.Join(res.Removed, "\n")
		for _, want := range []string{r.bin + prevSuffix, agent.UpgradeDir(r.dataDir), filepath.Join(r.dataDir, agent.UpdaterLogName)} {
			if !strings.Contains(removed, want) {
				t.Errorf("清掉的东西要如实列出（%s）: %v", want, res.Removed)
			}
		}
		if len(res.Leftovers) != 0 {
			t.Errorf("没有删不掉的东西: %v", res.Leftovers)
		}
	})
}

// --purge：已知内容全部删干净，名单之外的东西不动（数据目录因此不会被删掉）。
func TestUninstallPurgeRemovesEveryKnownThingAndNothingElse(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		f := newDataDirFixture(t, r.dataDir)
		writeUnder(t, r.h.sys.p(r.bin+prevSuffix), "上一版的备份")
		res, err := doUninstall(r.env, common{}, true, resolved{dataDir: r.dataDir}, r.h.sys)
		if err != nil {
			t.Fatal(err)
		}
		f.wantExist(t, "升级机制的产物", f.artifacts, false)
		f.wantExist(t, "--purge 应删掉已知内容", f.purge, false)
		f.wantExist(t, "名单之外的文件不动", f.keep, true)
		for _, d := range []string{holder.RunsDir(r.dataDir), holder.RecordDir(r.dataDir), holder.SSHCredDir(r.dataDir), holder.StateDir(r.dataDir), agent.UpgradeDir(r.dataDir)} {
			if pathExists(d) {
				t.Errorf("已知的子目录应连同内容一起删掉: %s", d)
			}
		}
		if !pathExists(r.dataDir) {
			t.Error("数据目录里还有名单之外的文件，数据目录不能被删")
		}
		removed := strings.Join(res.Removed, "\n")
		for _, want := range []string{holder.RunsDir(r.dataDir), holder.RecordDir(r.dataDir), holder.SSHCredDir(r.dataDir), agent.WebUpgradeFlagPath(r.dataDir), guiwake.ConsentPath(r.dataDir)} {
			if !strings.Contains(removed, want) {
				t.Errorf("清掉的东西要如实列出（%s）: %v", want, res.Removed)
			}
		}
		if len(res.Leftovers) != 0 {
			t.Errorf("没有删不掉的东西: %v", res.Leftovers)
		}
	})
}

// 数据目录里只有已知内容时，--purge 之后连目录一起没有（卸载不留空壳）。
func TestUninstallPurgeLeavesNoEmptyShellWhenOnlyKnownThingsWereThere(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		f := newDataDirFixture(t, r.dataDir)
		for _, p := range f.keep {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.RemoveAll(filepath.Join(r.dataDir, "mine")); err != nil {
			t.Fatal(err)
		}
		if _, err := doUninstall(r.env, common{}, true, resolved{dataDir: r.dataDir}, r.h.sys); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(r.dataDir); err == nil {
			entries, _ := os.ReadDir(r.dataDir)
			t.Fatalf("已知内容删光后数据目录应一并移除，实际还剩 %d 项", len(entries))
		}
	})
}

// 符号链接只删链接本身，不顺着删到别处；同名的普通文件不是我们创建的，不动，也不算「没删掉」。
func TestUninstallPurgeNeverFollowsSymlinksAndLeavesLookalikeFilesAlone(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		outside := t.TempDir()
		precious := writeUnder(t, filepath.Join(outside, "precious.txt"), "别处的东西")
		if err := os.Symlink(outside, holder.RecordDir(r.dataDir)); err != nil { // records 是指向别处的符号链接
			t.Fatal(err)
		}
		lookalike := writeUnder(t, holder.RunsDir(r.dataDir), "我是个叫 runs 的普通文件") // runs 是普通文件，不是目录
		res, err := doUninstall(r.env, common{}, true, resolved{dataDir: r.dataDir}, r.h.sys)
		if err != nil {
			t.Fatal(err)
		}
		if !pathExists(precious) {
			t.Fatal("符号链接指向的目录里的东西绝不能被删")
		}
		if _, err := os.Lstat(holder.RecordDir(r.dataDir)); err == nil {
			t.Error("符号链接本身应被删掉")
		}
		if !pathExists(lookalike) {
			t.Error("同名的普通文件不是我们创建的，不能动")
		}
		if len(res.Leftovers) != 0 {
			t.Errorf("同名的普通文件不算没删掉的已知内容: %v", res.Leftovers)
		}
	})
}

// 没有确定的数据目录（空串）时，不能拿当前目录去拼路径：当前目录里同名的东西一个都不能动。
func TestUninstallWithoutADataDirNeverTouchesRelativeKnownNames(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		t.Chdir(t.TempDir())
		var rel []string
		for _, p := range []string{
			filepath.Join("upgrade", "txn.json"), "updater.log", "web-upgrade", "auto-upgrade.json",
			filepath.Join("runs", "x"), filepath.Join("records", "y"), filepath.Join("ssh-gateway", "key"), "gui-wake.json",
		} {
			rel = append(rel, writeUnder(t, p, "当前目录里的同名文件"))
		}
		if _, err := doUninstall(r.env, common{}, true, resolved{}, r.h.sys); err != nil {
			t.Fatal(err)
		}
		for _, p := range rel {
			if !pathExists(p) {
				t.Errorf("没有数据目录时不能删当前目录里的 %s", p)
			}
		}
	})
}

// 文件系统的根不是数据目录：哪怕被指到了它，也不去按名字删。
func TestDataDirUndeterminedIsEmptyOrAFilesystemRoot(t *testing.T) {
	// 不能真去清根目录，所以直接钉判断本身：空串与根不清，其余（含相对路径）都是确定的数据目录。
	for dir, want := range map[string]bool{
		"":                 true,
		"/":                true,
		"//":               true,
		"/.":               true,
		"/tmp/..":          true,
		"/tmp":             false,
		"/var/lib/agent":   false,
		"/var/lib/agent/":  false,
		"relative/dir":     false,
		"./relative":       false,
		"/tmp/../var/lib/": false,
	} {
		if got := dataDirUndetermined(dir); got != want {
			t.Errorf("dataDirUndetermined(%q) = %v，应为 %v", dir, got, want)
		}
	}
	// 空串走一遍真实的清理入口（在一个空的临时目录里跑，不会碰到任何真东西）。
	t.Chdir(t.TempDir())
	var res uninstallResult
	removeUpgradeArtifacts(&res, "")
	purgeData(&res, "")
	if len(res.Removed) != 0 || len(res.Leftovers) != 0 {
		t.Fatalf("没有确定的数据目录就什么都不清: %+v", res)
	}
}

// 没能删掉的已知内容要如实说出来（卸载本身已经完成，所以只是警告，不影响退出码）。
func TestPrintLeftoversTellsTheTruth(t *testing.T) {
	env := testEnv(t)
	printLeftovers(env, uninstallResult{})
	if out(env) != "" {
		t.Fatalf("没有残留就不该输出: %q", out(env))
	}
	printLeftovers(env, uninstallResult{Leftovers: []string{"/data/records", "/data/ssh-gateway"}})
	for _, want := range []string{"/data/records", "/data/ssh-gateway", "手动删除"} {
		if !strings.Contains(out(env), want) {
			t.Errorf("警告里应有 %q: %q", want, out(env))
		}
	}
}

// ---------- Windows（假任务计划程序 + 真文件系统） ----------

// Windows 不带 --purge：升级目录、升级器日志与三个映像（Agent 无窗口版、控制台版、守护进程）的 .prev 备份随程序卸载，其余已知内容保留。
func TestUninstallWindowsWithoutPurgeRemovesOnlyTheUpgradeArtifacts(t *testing.T) {
	fw := newFakeWin(t, false)
	env := testEnv(t)
	c := winCfg(t, common{user: true})
	inst, err := doInstallWindows(env, c, fw.w)
	if err != nil {
		t.Fatal(err)
	}
	f := newDataDirFixture(t, inst.DataDir)
	guiPrev := writeUnder(t, filepath.Join(filepath.Dir(inst.BinPath), "relaymesh-agentw.exe"+prevSuffix), "上一版的备份")
	// holder restart 换守护进程映像时留下的备份（#364）：VM 实测 uninstall --purge 后它是唯一的残留。
	holderPrev := writeUnder(t, filepath.Join(filepath.Dir(inst.BinPath), "relaymesh-agent-holderw.exe"+prevSuffix), "守护进程上一版的备份")
	res, err := doUninstallWindows(env, c, false, resolved{}, fw.w)
	if err != nil {
		t.Fatal(err)
	}
	f.wantExist(t, "升级机制的产物应随程序卸载", f.artifacts, false)
	if pathExists(guiPrev) {
		t.Errorf("映像旁边的 .prev 备份应随程序卸载: %s", guiPrev)
	}
	if pathExists(holderPrev) {
		t.Errorf("守护进程映像旁边的 .prev 备份应随程序卸载（holder restart 留下的）: %s", holderPrev)
	}
	f.wantExist(t, "不带 --purge 应保留", f.purge, true)
	f.wantExist(t, "名单之外的文件不动", f.keep, true)
	if removed := strings.Join(res.Removed, "\n"); !strings.Contains(removed, agent.UpgradeDir(inst.DataDir)) {
		t.Errorf("清掉的东西要如实列出: %v", res.Removed)
	}
}

// Windows --purge：已知内容全部删干净，名单之外的东西不动。
func TestUninstallWindowsPurgeRemovesEveryKnownThingAndNothingElse(t *testing.T) {
	fw := newFakeWin(t, false)
	env := testEnv(t)
	c := winCfg(t, common{user: true})
	inst, err := doInstallWindows(env, c, fw.w)
	if err != nil {
		t.Fatal(err)
	}
	f := newDataDirFixture(t, inst.DataDir)
	for _, name := range windowsDataDirNames { // Windows 才有的日志与已信任服务器记录（名单见 purge_names_test.go）
		f.purge = append(f.purge, writeUnder(t, filepath.Join(inst.DataDir, name), "已知内容"))
	}
	res, err := doUninstallWindows(env, c, true, resolved{}, fw.w)
	if err != nil {
		t.Fatal(err)
	}
	f.wantExist(t, "升级机制的产物", f.artifacts, false)
	f.wantExist(t, "--purge 应删掉已知内容", f.purge, false)
	f.wantExist(t, "名单之外的文件不动", f.keep, true)
	for _, d := range []string{holder.RunsDir(inst.DataDir), holder.RecordDir(inst.DataDir), holder.SSHCredDir(inst.DataDir), holder.StateDir(inst.DataDir), agent.UpgradeDir(inst.DataDir)} {
		if pathExists(d) {
			t.Errorf("已知的子目录应连同内容一起删掉: %s", d)
		}
	}
	if !pathExists(inst.DataDir) {
		t.Error("数据目录里还有名单之外的文件，数据目录不能被删")
	}
	if len(res.Leftovers) != 0 {
		t.Errorf("没有删不掉的东西: %v", res.Leftovers)
	}
}
