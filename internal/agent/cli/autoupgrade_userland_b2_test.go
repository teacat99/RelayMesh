//go:build !windows

package cli

// 用户态看护自动升级的无人值守加固（#359 第二期 B2）：
//   - 自动升级的闸门打开（notify / on）时，Agent 声明失败退避（同一个版本上一次尝试之后隔一段时间再试）；闸门关着时一切照旧；
//   - 静默升级开始之前确认看护此刻接得了升级器的活：看护没在运行 / 是旧版本 / 不是看护的子进程 / 无法确认，都「顺延」并说清原因
//     （检查器把它记成 host_busy、不占尝试次数），看护恢复后立刻放行；
//   - 就绪检查是在主机状态之上再加一层，不是替换：看护就绪时主机正在关机照样顺延；
//   - Web 上亲手点的升级（HostImminent）不受这层就绪检查影响。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

func TestUserlandSelfUpgraderDeclaresTheFailureBackoffOnlyWhenTheAutoGateIsOpen(t *testing.T) {
	// 这个时长是「同一个版本隔多久再试」的取舍：太短等于没有（休眠、断网、被系统回收的状态来不及恢复），
	// 太长又会让一次偶然的失败拖一整天。真要改，同时改计划文档与这里的范围。
	if userlandAutoFailureBackoff < time.Hour || userlandAutoFailureBackoff > 24*time.Hour {
		t.Fatalf("失败退避应在 1 小时到 24 小时之间，实际 %v", userlandAutoFailureBackoff)
	}
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		ctx := context.Background()
		setUserlandAutoStage(t, "off")
		su := r.mustUpgrader()
		if su.AutoFailureBackoff != 0 {
			t.Fatalf("自动升级的闸门关着：没有自动升级，也就没有失败退避，实际 %v", su.AutoFailureBackoff)
		}
		// 闸门关着时 HostBusy 是各平台共用的那一份：不去问看护，Web 一键升级与第一期完全一致。
		r.seam.readyErr = supervise.ErrNotRunning
		before := len(r.seam.readyCalls)
		if sig, busy := su.HostBusy(ctx); busy {
			t.Fatalf("闸门关着时 HostBusy 不该因为看护而顺延: %+v", sig)
		}
		if len(r.seam.readyCalls) != before {
			t.Fatal("闸门关着时 HostBusy 不该去问看护")
		}

		for _, stage := range []string{"notify", "on"} {
			setUserlandAutoStage(t, stage)
			r.seam.readyErr = nil
			su = r.mustUpgrader()
			if su.AutoFailureBackoff != userlandAutoFailureBackoff {
				t.Fatalf("自动升级闸门 %q：应声明失败退避 %v，实际 %v", stage, userlandAutoFailureBackoff, su.AutoFailureBackoff)
			}
		}
	})
}

func TestUserlandUnattendedUpgradeWaitsForASupervisorThatCanTakeTheJob(t *testing.T) {
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		ctx := context.Background()
		setUserlandAutoStage(t, "on")
		r.h.sys.host = healthyProbe()
		su := r.mustUpgrader()

		// 看护就绪、主机稳定：不顺延，并且是按本机看护的引用与父进程号去问的。
		r.seam.readyCalls = nil
		if sig, busy := su.HostBusy(ctx); busy {
			t.Fatalf("看护就绪、主机稳定时不该顺延: %+v", sig)
		}
		if len(r.seam.readyCalls) != 1 || r.seam.readyCalls[0].ref != r.ref || r.seam.readyCalls[0].ppid != r.ppid {
			t.Fatalf("应按本机看护的引用与父进程号去问看护: %+v", r.seam.readyCalls)
		}

		// 看护此刻接不了活：顺延，原因照抄看护自查的结论，类别是专属的。
		for _, tc := range []struct {
			name  string
			ready error
		}{
			{"看护没在运行", supervise.ErrNotRunning},
			{"看护是不亮能力的旧程序", supervise.ErrNoUpdaterCap},
			{"当前进程不是看护的子进程", supervise.ErrNotSupervisorChild},
			{"无法确认", errors.New("boom")},
		} {
			r.seam.readyErr = tc.ready
			sig, busy := su.HostBusy(ctx)
			if !busy || sig.Kind != agent.HostSupervisorNotReady {
				t.Fatalf("%s：应以「看护没就绪」顺延: %+v busy=%v", tc.name, sig, busy)
			}
			if !strings.Contains(sig.Detail, "看护此刻接不了升级器的活") || !strings.Contains(sig.Detail, tc.ready.Error()) {
				t.Fatalf("%s：应说清楚是看护的什么问题: %q", tc.name, sig.Detail)
			}
		}

		// 看护恢复：下一次检查立刻放行，不需要重启 Agent。
		r.seam.readyErr = nil
		if sig, busy := su.HostBusy(ctx); busy {
			t.Fatalf("看护恢复之后不该再顺延: %+v", sig)
		}

		// 就绪检查是在主机状态之上再加一层，不是替换：看护就绪、主机正在关机，照样顺延。
		r.h.sys.host = stoppingProbe()
		su = r.mustUpgrader()
		if sig, busy := su.HostBusy(ctx); !busy || sig.Kind != agent.HostShuttingDown {
			t.Fatalf("看护就绪时主机状态仍然要管用: %+v busy=%v", sig, busy)
		}
	})
}

func TestUserlandWebUpgradeIgnoresTheUnattendedSupervisorReadinessCheck(t *testing.T) {
	forEachUlScope(t, func(t *testing.T, r *ulRig) {
		setUserlandAutoStage(t, "on")
		r.h.sys.host = healthyProbe()
		su := r.mustUpgrader()
		r.seam.readyErr = supervise.ErrNotRunning
		before := len(r.seam.readyCalls)
		// 管理员在 Web 上亲手点的升级只在「关机迫在眉睫」时拒绝；看护有没有就绪由交接那一步自己报错，不在受理时拦。
		if sig, busy := su.HostImminent(context.Background()); busy {
			t.Fatalf("Web 一键升级不该被看护就绪检查拦住: %+v", sig)
		}
		if len(r.seam.readyCalls) != before {
			t.Fatal("HostImminent 不该去问看护")
		}
	})
}
