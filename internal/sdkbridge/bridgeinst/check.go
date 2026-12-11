package bridgeinst

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// CheckResult 是 bridge check 的结果。
type CheckResult struct {
	Platform        string        `json:"platform"`
	Installed       string        `json:"installed,omitempty"`
	Latest          string        `json:"latest"`
	UpdateAvailable bool          `json:"update_available"`
	Verified        bool          `json:"verified"` // 最新版本的包哈希在垫片内置清单里
	HashSources     []string      `json:"hash_sources"`
	Via             string        `json:"via"` // api：直连 api.github.com（有附件 digest）；redirect：只取到了标签
	Probe           []ProbeResult `json:"probe,omitempty"`
	CheckedAt       string        `json:"checked_at"`
}

// Check 查官方最新版本并与已装的比较；probe 为真时再并行探测各下载源（不下载）。
// 哈希来源只列不联网就能知道的（内置清单、接口 digest）；两者不一致直接报 hash_conflict（安装也会被拒绝）。
func (c Config) Check(ctx context.Context, probe bool) (CheckResult, error) {
	c = c.withDefaults()
	var res CheckResult
	platKey, err := c.Platform.Key()
	if err != nil {
		return res, err
	}
	res.Platform = platKey
	l := NewLayout(c.StateDir)

	c.Out.Phase("resolve", "查询官方最新版本")
	rel, err := c.latestRelease(ctx)
	if err != nil {
		return res, err
	}
	res.Latest, res.Via = rel.Version, rel.Via
	if cur, ok := l.link(linkCurrent); ok {
		res.Installed = cur
	}
	res.UpdateAvailable = res.Installed == "" || CompareVersions(rel.Version, res.Installed) > 0

	evs, size, err := c.gatherEvidence(rel.Version, platKey, rel)
	if err != nil {
		return res, err
	}
	if len(evs) > 0 {
		h, derr := decideHash(evs, size, rel.Version, AssetName(platKey))
		if derr != nil {
			return res, derr
		}
		res.HashSources = h.Sources
		for _, s := range h.Sources {
			if s == "builtin" {
				res.Verified = true
			}
		}
	}
	if res.HashSources == nil {
		res.HashSources = []string{}
	}

	if probe {
		srcs, err := c.sources("auto")
		if err != nil {
			return res, err
		}
		c.Out.Phase("probe", "探测下载源")
		official := releaseDownloadURL(c.ReleaseBase, rel.Version, AssetName(platKey))
		res.Probe = c.probeAll(ctx, srcs, official, size)
		c.Out.Info("probe", map[string]any{"results": res.Probe}, probeText(res.Probe))
	}
	res.CheckedAt = c.now().UTC().Format(time.RFC3339)
	return res, nil
}

// RollbackResult 是 bridge rollback 的结果。
type RollbackResult struct {
	From      string          `json:"from,omitempty"`
	To        string          `json:"to"`
	SelfCheck SelfCheckResult `json:"selfcheck"`
}

// Rollback 把 current 与 previous 对调。先对 previous 做握手自检：它也起不来就不切换（报 selfcheck_failed），免得「回退」把人带到另一个坏桥上。
func (c Config) Rollback(ctx context.Context) (RollbackResult, error) {
	c = c.withDefaults()
	var res RollbackResult
	if _, err := c.Platform.Key(); err != nil {
		return res, err
	}
	l := NewLayout(c.StateDir)
	if err := l.ensureRoot(); err != nil {
		return res, err
	}
	unlock, err := lockLayout(l)
	if err != nil {
		return res, err
	}
	defer unlock()

	prev, ok := l.link(linkPrevious)
	if !ok {
		return res, errf(CodeNoPrevious, "没有上一个版本可以回退")
	}
	if st, err := os.Stat(l.ExePath(prev)); err != nil || !st.Mode().IsRegular() {
		return res, errf(CodeNoPrevious, "上一个版本 %s 的文件已经不在了，没法回退", prev)
	}
	c.Out.Phase("selfcheck", fmt.Sprintf("先对上一个版本 %s 做握手自检（不需要 Cursor Key）", prev))
	sc, err := c.selfCheck(ctx, l.Root, filepath.Join(l.VersionDir(prev), ExeName))
	if err != nil {
		if CodeOf(err) == CodeSelfcheckFailed {
			err = &Error{Code: CodeSelfcheckFailed, Message: "上一个版本 " + prev + " 也没通过握手自检，没有切换：" + err.Error(), Err: err}
		}
		return res, err
	}
	c.Out.Phase("activate", "对调 current 与 previous")
	from, to, err := l.Swap()
	res.From, res.To, res.SelfCheck = from, to, sc
	return res, err
}
