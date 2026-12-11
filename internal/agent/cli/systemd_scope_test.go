package cli

import (
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
)

// 服务单元装在哪一级（#413）：root 不等于系统级。过去三处各写一句 `euid != 0`，root 用 `install --user` 装在自己的
// 用户级 systemd 里时，Agent 去系统级问单元、什么都找不到——Web 升级 / 远程卸载能力不声明、不写上线标记、守护进程换新核对永远失败。

func TestSystemdScopeOrder(t *testing.T) {
	if got := systemdScopeOrder(1000); len(got) != 1 || !got[0] {
		t.Fatalf("普通用户只可能是用户级: %v", got)
	}
	if got := systemdScopeOrder(0); len(got) != 2 || got[0] || !got[1] {
		t.Fatalf("root 先系统级、再用户级: %v", got)
	}
	if systemdScopeName(true) != "用户级" || systemdScopeName(false) != "系统级" {
		t.Fatalf("范围名: %q %q", systemdScopeName(true), systemdScopeName(false))
	}
}

func TestAgentUnitScope(t *testing.T) {
	cases := []struct {
		name     string
		euid     int
		units    map[bool]bool
		wantUser bool
		wantOK   bool
	}{
		{"root 装的系统级服务", 0, map[bool]bool{false: true}, false, true},
		{"root 用 install --user 装在自己的用户级 systemd 里（#413 的现场）", 0, map[bool]bool{true: true}, true, true},
		{"root 两级都装了：系统级优先（与改动前 root 的行为一致）", 0, map[bool]bool{false: true, true: true}, false, true},
		{"root 哪一级都没装（前台运行，或在某个服务里开的终端里手动运行）", 0, map[bool]bool{}, false, false},
		{"普通用户的用户级服务", 1000, map[bool]bool{true: true}, true, true},
		{"普通用户：系统级单元存在也不算（它管不了）", 1000, map[bool]bool{false: true}, false, false},
		{"普通用户两级都装了：只看用户级", 1000, map[bool]bool{false: true, true: true}, true, true},
		{"普通用户什么都没装", 1000, map[bool]bool{}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSelfOps()
			f.euid = tc.euid
			f.units = tc.units
			user, ok := agentUnitScope(f.ops())
			if ok != tc.wantOK || (ok && user != tc.wantUser) {
				t.Fatalf("user=%v ok=%v，期望 user=%v ok=%v", user, ok, tc.wantUser, tc.wantOK)
			}
		})
	}
}

// root 的 Agent 装在自己的用户级 systemd 里时，三项能力都要成立：
// Web 升级（含「上线标记」，升级进程靠它确认新版本真的连上了 Hub）、远程卸载，且都把动作交给用户级 systemd。
func TestRootWithUserLevelServiceGetsEveryServiceCapability(t *testing.T) {
	newOps := func() *fakeSelfOps {
		f := newFakeSelfOps()
		f.euid = 0
		f.units = map[bool]bool{true: true}
		f.exe = "/root/.local/bin/relaymesh-agent"
		return f
	}

	t.Run("Web 升级：声明能力，交接给用户级 systemd，并且写上线标记", func(t *testing.T) {
		f := newOps()
		dataDir := t.TempDir()
		su := linuxSelfUpgrader(f.ops(), testEnv(t), resolved{dataDir: dataDir})
		if su == nil {
			t.Fatal("root 的用户级服务也应具备 Web 升级能力（改动前返回 nil，主机卡片上看不到「一键升级」）")
		}
		if su.Connected == nil {
			t.Fatal("没有 Connected 回调就不会写上线标记，`upgrade --auto-rollback` 会把好好的新版本还原")
		}
		su.Connected("2.2.0-dev")
		if m, ok := agent.ReadOnlineMarker(dataDir); !ok || m.Version != "2.2.0-dev" {
			t.Fatalf("握手成功应留下上线标记: %+v %v", m, ok)
		}
		if err := su.Handoff(t.Context(), "/root/.local/state/relaymesh-agent/upgrade/relaymesh-agent.new", "2.2.0-dev"); err != nil {
			t.Fatal(err)
		}
		args := f.ran[0][1:]
		if f.ran[0][0] != "systemd-run" || args[0] != "--user" {
			t.Fatalf("应交给用户级 systemd（systemd-run --user）: %v", f.ran[0])
		}
		if joined := strings.Join(args, " "); !strings.Contains(joined, "upgrade --from ") || !strings.Contains(joined, " --user --data-dir "+dataDir) {
			t.Fatalf("升级进程应带 --user 去找用户级服务: %s", joined)
		}
	})

	t.Run("远程卸载：声明能力，交给用户级 systemd 卸载用户级服务", func(t *testing.T) {
		f := newOps()
		fn := linuxSelfUninstaller(f.ops(), testEnv(t), resolved{dataDir: "/root/.local/state/relaymesh-agent"})
		if fn == nil {
			t.Fatal("root 的用户级服务也应具备远程卸载能力")
		}
		if err := fn(false); err != nil {
			t.Fatal(err)
		}
		args := f.ran[0]
		if args[0] != "systemd-run" || args[1] != "--user" || !strings.Contains(strings.Join(args, " "), "uninstall --yes --user") {
			t.Fatalf("应同时带 systemd-run --user 与 uninstall --user: %v", args)
		}
	})
}
