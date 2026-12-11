package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// web-upgrade on 的平台判断（#343 F1）：此前写死了 goos != "linux"，Windows 与 OpenWrt 的升级器闸门即使打开了，
// 主机所有者也没法执行 web-upgrade on——而 Hub 的「未获允许」提示偏偏叫他去敲这条命令。现在看的是「这个平台的闸门有没有打开」
// 与「有没有装成常驻服务」。

func setWindowsGate(t *testing.T, stage string) {
	t.Helper()
	restore := windowsSelfUpgradeStage
	t.Cleanup(func() { windowsSelfUpgradeStage = restore })
	windowsSelfUpgradeStage = stage
}

func winSys(f *fakeWin) sysOps { return sysOps{goos: "windows", win: &f.w} }

func TestWebUpgradeHostErrorOnWindowsFollowsTheGateAndTheInstall(t *testing.T) {
	t.Run("闸门关着：明确说还没开放，不写开关", func(t *testing.T) {
		setWindowsGate(t, "off")
		f := newFakeWin(t, false)
		if _, err := doInstallWindows(testEnv(t), winCfg(t, common{user: true}), f.w); err != nil {
			t.Fatal(err)
		}
		dataDir := t.TempDir()
		_, err := doWebUpgrade(winSys(f), "on", dataDir, false)
		if !errors.Is(err, errWindowsNoWebUpgrade) || !strings.Contains(err.Error(), "手动升级") {
			t.Fatalf("闸门关着时应拒绝，并指向手动路径: %v", err)
		}
		if agent.WebUpgradeAllowed(dataDir) {
			t.Fatal("拒绝时不应写开关（否则会造成「以为开了」的错觉）")
		}
	})

	t.Run("闸门打开 + 用户级安装：可以允许，开关文件写在数据目录里", func(t *testing.T) {
		setWindowsGate(t, winSelfUpgradeStageOn)
		f := newFakeWin(t, false)
		if _, err := doInstallWindows(testEnv(t), winCfg(t, common{user: true}), f.w); err != nil {
			t.Fatal(err)
		}
		dataDir := t.TempDir()
		res, err := doWebUpgrade(winSys(f), "on", dataDir, false)
		if err != nil || !res.Allowed || !agent.WebUpgradeAllowed(dataDir) {
			t.Fatalf("应允许: %+v %v", res, err)
		}
		if res, err := doWebUpgrade(winSys(f), "off", dataDir, false); err != nil || res.Allowed || agent.WebUpgradeAllowed(dataDir) {
			t.Fatalf("应能收回: %+v %v", res, err)
		}
	})

	t.Run("闸门打开 + 管理员面对系统级安装：可以允许", func(t *testing.T) {
		setWindowsGate(t, winSelfUpgradeStageOn)
		f := newFakeWin(t, true)
		if _, err := doInstallWindows(testEnv(t), winCfg(t, common{}), f.w); err != nil {
			t.Fatal(err)
		}
		if err := webUpgradeHostError(winSys(f), false); err != nil {
			t.Fatalf("管理员应能为系统级安装打开 Web 一键升级: %v", err)
		}
	})

	t.Run("闸门打开 + 普通用户面对系统级安装：提示需要管理员权限，不写开关", func(t *testing.T) {
		setWindowsGate(t, winSelfUpgradeStageOn)
		f := newFakeWin(t, true)
		if _, err := doInstallWindows(testEnv(t), winCfg(t, common{}), f.w); err != nil {
			t.Fatal(err)
		}
		f.w.elevated = false
		dataDir := t.TempDir()
		if _, err := doWebUpgrade(winSys(f), "on", dataDir, false); !errors.Is(err, errWinUpgradeNeedsAdmin) {
			t.Fatalf("应提示需要管理员权限（而不是笼统地说没装）: %v", err)
		}
		if agent.WebUpgradeAllowed(dataDir) {
			t.Fatal("拒绝时不应写开关")
		}
	})

	t.Run("闸门打开 + 没有装常驻任务：拒绝并说明只有常驻服务才行", func(t *testing.T) {
		setWindowsGate(t, winSelfUpgradeStageOn)
		f := newFakeWin(t, false)
		dataDir := t.TempDir()
		_, err := doWebUpgrade(winSys(f), "on", dataDir, false)
		if !errors.Is(err, errNotInstalledResident) || !strings.Contains(err.Error(), "没有检测到已安装的 RelayMesh Agent 常驻服务") {
			t.Fatalf("没装应拒绝并说明: %v", err)
		}
		if agent.WebUpgradeAllowed(dataDir) {
			t.Fatal("拒绝时不应写开关")
		}
	})

	t.Run("--user 只看用户级：系统级安装不算", func(t *testing.T) {
		setWindowsGate(t, winSelfUpgradeStageOn)
		f := newFakeWin(t, true)
		if _, err := doInstallWindows(testEnv(t), winCfg(t, common{}), f.w); err != nil {
			t.Fatal(err)
		}
		if err := webUpgradeHostError(winSys(f), true); !errors.Is(err, errNotInstalledResident) {
			t.Fatalf("--user 面对只有系统级的安装应说没装: %v", err)
		}
	})

	t.Run("闸门打开但取不到计划任务操作：如实说无法确认，不误报成功", func(t *testing.T) {
		setWindowsGate(t, winSelfUpgradeStageOn)
		err := webUpgradeHostError(sysOps{goos: "windows"}, false)
		if err == nil || !strings.Contains(err.Error(), "无法读取") {
			t.Fatalf("应如实说明: %v", err)
		}
	})
}

// off 与 status 在任何平台都不看闸门：收回授权永远是安全的。
func TestWebUpgradeOffAndStatusIgnoreTheWindowsGate(t *testing.T) {
	setWindowsGate(t, "off")
	dataDir := t.TempDir()
	if err := agent.SetWebUpgradeAllowed(dataDir, true); err != nil {
		t.Fatal(err)
	}
	s := sysOps{goos: "windows"}
	if res, err := doWebUpgrade(s, "status", dataDir, false); err != nil || !res.Allowed {
		t.Fatalf("status: %+v %v", res, err)
	}
	if res, err := doWebUpgrade(s, "off", dataDir, false); err != nil || res.Allowed {
		t.Fatalf("off: %+v %v", res, err)
	}
}
