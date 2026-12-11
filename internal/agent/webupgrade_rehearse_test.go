package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// 升级前预演（#336 / M3）接在 Agent 的升级链路里：下载 → 验签 → 运行 `version` 确认 → **预演** → 再看一次所有者的开关 → 交接。
// 要钉住的几件事：没通过就不交接、不留暂存文件、原因如实报给 Hub（沿用 verify 失败码，不新增协议常量）；
// 预演发生在所有者最后一次复核之前（预演要花几十秒，期间收回授权必须算数）；没配预演的 Agent 行为与以前完全一样。

type rehearseCall struct {
	file, version string
	staged        bool // 预演那一刻暂存文件是否在
	handoffs      int  // 预演那一刻已经交接了几次
}

func TestUpgradeRehearsalFailureStopsBeforeHandoff(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []rehearseCall
		h     *upgradeHarness
	)
	h = newUpgradeHarness(t, []byte("#!/bin/sh\necho new\n"), func(c *SelfUpgrade) {
		c.Rehearse = func(_ context.Context, file, version string, _ func(string, ...any)) error {
			_, statErr := os.Stat(file)
			mu.Lock()
			calls = append(calls, rehearseCall{file: file, version: version, staged: statErr == nil, handoffs: len(h.calls())})
			mu.Unlock()
			return errors.New("新程序连不上服务端：拨号失败")
		}
	})

	got := h.run(h.frame())
	wantStages(t, got, "downloading/", "failed/verify")
	detail := got[len(got)-1].Detail
	for _, want := range []string{"升级前预演没有通过", "没有改动任何东西", "新程序连不上服务端：拨号失败"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("原因应含 %q: %q", want, detail)
		}
	}
	if len(h.calls()) != 0 {
		t.Fatal("预演没通过不能交接")
	}
	if names := h.stageFiles(); len(names) != 0 {
		t.Fatalf("预演没通过不应留下暂存的新程序: %v", names)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("应预演一次: %+v", calls)
	}
	c := calls[0]
	if c.file != filepath.Join(h.stage, stagedBinaryName) || c.version != upgradeTestVersion || !c.staged {
		t.Fatalf("应对暂存的新程序、按期望的版本预演: %+v", c)
	}
}

func TestUpgradeRehearsalPassHandsOffAfterwards(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []rehearseCall
		h    *upgradeHarness
	)
	h = newUpgradeHarness(t, []byte("#!/bin/sh\necho new\n"), func(c *SelfUpgrade) {
		c.Rehearse = func(_ context.Context, file, version string, logf func(string, ...any)) error {
			mu.Lock()
			seen = append(seen, rehearseCall{file: file, version: version, handoffs: len(h.calls())})
			mu.Unlock()
			if logf == nil {
				t.Error("预演应拿到 Agent 的日志函数")
			} else {
				logf("预演自己的一行日志")
			}
			return nil
		}
	})

	wantStages(t, h.run(h.frame()), "downloading/", "handoff/")
	if len(h.calls()) != 1 {
		t.Fatalf("预演通过后应照常交接一次: %+v", h.calls())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0].handoffs != 0 {
		t.Fatalf("预演必须发生在交接之前: %+v", seen)
	}
}

func TestUpgradeRehearsalRunsBeforeTheOwnerRecheck(t *testing.T) {
	var h *upgradeHarness
	h = newUpgradeHarness(t, []byte("payload"), func(c *SelfUpgrade) {
		c.Rehearse = func(context.Context, string, string, func(string, ...any)) error {
			h.allowed.Store(false) // 预演要花几十秒：期间所有者执行了 `web-upgrade off`
			return nil
		}
	})
	wantStages(t, h.run(h.frame()), "downloading/", "refused/not_allowed")
	if len(h.calls()) != 0 {
		t.Fatal("预演期间所有者收回了授权，就不能交接")
	}
	if names := h.stageFiles(); len(names) != 0 {
		t.Fatalf("放弃后不应留下暂存的程序: %v", names)
	}
}

func TestUpgradeRehearsalIsSkippedWhenNotConfigured(t *testing.T) {
	h := newUpgradeHarness(t, []byte("payload"), nil) // Rehearse 为 nil：与以前的行为完全一样
	wantStages(t, h.run(h.frame()), "downloading/", "handoff/")
	if len(h.calls()) != 1 {
		t.Fatalf("没配预演应照常交接: %+v", h.calls())
	}
}

func TestUpgradeRehearsalFailureAllowsRetry(t *testing.T) {
	var mu sync.Mutex
	fail := true
	h := newUpgradeHarness(t, []byte("payload"), func(c *SelfUpgrade) {
		c.Rehearse = func(context.Context, string, string, func(string, ...any)) error {
			mu.Lock()
			defer mu.Unlock()
			if fail {
				return errors.New("暂时的")
			}
			return nil
		}
	})
	wantStages(t, h.run(h.frame()), "downloading/", "failed/verify")
	mu.Lock()
	fail = false
	mu.Unlock()
	// 预演失败不占「进行中」名额：管理员（或下一次自动检查）可以马上重试。
	wantStages(t, h.run(h.frame()), "downloading/", "handoff/")
}
