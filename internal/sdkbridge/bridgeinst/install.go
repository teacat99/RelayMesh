package bridgeinst

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
)

// InstallOptions 是 bridge install 的参数。
type InstallOptions struct {
	// Version 是 "" / "latest" / X.Y.Z。
	Version string
	// Source 是 "" / "auto"（官方 + 全部镜像，探测择优）/ "github"（只官方）/ 镜像名。
	Source string
	// Force 在已经是这个版本时仍然重装。
	Force bool
}

// InstallResult 是一次成功安装的结果。
type InstallResult struct {
	Version       string          `json:"version"`
	Previous      string          `json:"previous,omitempty"`
	Source        string          `json:"source"`
	HashSources   []string        `json:"hash_sources"`
	Verified      bool            `json:"verified"` // 这个版本的哈希在垫片内置清单里
	ArchiveSHA256 string          `json:"archive_sha256"`
	ExeSHA256     string          `json:"exe_sha256"`
	ExeSize       int64           `json:"exe_size"`
	Downloaded    int64           `json:"downloaded_bytes"`
	Pruned        []string        `json:"pruned,omitempty"`
	SelfCheck     SelfCheckResult `json:"selfcheck"`
	ElapsedMS     int64           `json:"elapsed_ms"`
}

// hashFile 算文件的 SHA-256 与大小。
func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Install 解析版本 → 取可信哈希 → 择源 → 下载并核对 → 安全解包 → 握手自检 → 原子切换 current。
// 任何一步失败都不会动 current（新版本只在自检通过之后才改名到位）。
func (c Config) Install(ctx context.Context, opt InstallOptions) (InstallResult, error) {
	c = c.withDefaults()
	var res InstallResult
	t0 := c.now()
	platKey, err := c.Platform.Key()
	if err != nil {
		return res, err
	}
	// 参数错误先于一切网络与磁盘动作：下载源名与版本号写法都在这里验完。
	srcs, err := c.sources(opt.Source)
	if err != nil {
		return res, err
	}
	want := strings.TrimSpace(opt.Version)
	latest := want == "" || strings.EqualFold(want, "latest")
	var pinned string
	if !latest {
		if pinned, err = NormalizeVersion(want); err != nil {
			return res, errf(CodeInvalidArgument, "版本 %q 不是 X.Y.Z 的写法（或写 latest）", clipText(want, 30))
		}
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
	l.cleanStale(c.now())

	// 1. 解析版本
	c.Out.Phase("resolve", "查询要安装的版本")
	var (
		rel     *Release
		apiErr  error
		version string
	)
	if latest {
		rel, err = c.latestRelease(ctx)
		if err != nil {
			return res, err
		}
		version = rel.Version
	} else {
		version = pinned
		rel, err = c.releaseByVersion(ctx, version)
		if err != nil {
			if CodeOf(err) == CodeVersionNotFound || CodeOf(err) == CodeInvalidArgument {
				return res, err
			}
			// 接口暂时不通 / 限额：哈希还可以靠内置清单、发布页的校验文件与手工钉；够不够由下面的裁决说了算
			apiErr, rel = err, nil
			c.Out.Phase("resolve", "官方发布接口暂时用不了（"+c.Out.red.Scrub(err.Error())+"），改走内置清单与发布页的校验文件")
		}
	}
	res.Version = version
	if cur, _ := l.link(linkCurrent); cur == version && !opt.Force {
		if _, st := l.linkState(linkCurrent); st == "ok" {
			return res, errf(CodeAlreadyLatest, "已经装着 %s，不需要动（要重装请加 --force）", version)
		}
	}

	// 2. 可信哈希
	c.Out.Phase("trust", fmt.Sprintf("核对 %s 的 %s 有哪些可信的哈希来源", version, AssetName(platKey)))
	h, err := c.resolveHash(ctx, version, platKey, rel)
	if err != nil {
		if apiErr != nil && CodeOf(err) == CodeNoTrustedHash {
			err = &Error{Code: CodeNoTrustedHash, Message: err.Error() + "（官方发布接口的情况：" + c.Out.red.Scrub(apiErr.Error()) + "）", Err: err}
		}
		return res, err
	}
	res.HashSources = h.Sources
	res.ArchiveSHA256 = h.SHA256
	for _, s := range h.Sources {
		if s == "builtin" {
			res.Verified = true
		}
	}
	c.Out.Info("trust", map[string]any{"version": version, "hash_sources": h.Sources, "verified": res.Verified, "size": h.Size},
		fmt.Sprintf("可信哈希来源：%s", strings.Join(h.Sources, " + ")))

	// 3. 磁盘空间
	if free, ferr := freeBytes(l.Root); ferr == nil && int64(free) < c.MinFreeBytes {
		return res, errf(CodeDiskSpace, "状态目录所在分区只剩 %d MB 可用，安装至少需要 %d MB", free>>20, c.MinFreeBytes>>20)
	}

	// 4. 择源 + 下载 + 核对哈希
	asset := AssetName(platKey)
	officialURL := releaseDownloadURL(c.ReleaseBase, version, asset)
	dlCtx, cancel := context.WithTimeout(ctx, c.TotalTimeout)
	defer cancel()
	order := srcs
	if len(srcs) > 1 {
		c.Out.Phase("probe", "探测下载源（谁先答复用谁）")
		var probes []ProbeResult
		order, probes = c.pickOrder(dlCtx, srcs, officialURL, h.Size, l.readLastSource())
		c.Out.Info("probe", map[string]any{"results": probes}, probeText(probes))
	}
	dl := filepath.Join(l.Root, downloadDir)
	if err := os.MkdirAll(dl, 0o700); err != nil {
		return res, wrapf(CodeLocalIO, err, "建下载临时目录失败：%v", err)
	}
	part := filepath.Join(dl, fmt.Sprintf("%s.%s.part", asset, version))
	_ = os.Remove(part)
	defer os.Remove(part)
	used, got, err := c.fetchVerified(dlCtx, order, officialURL, part, h)
	if err != nil {
		return res, err
	}
	res.Source, res.Downloaded = used, got

	// 5. 安全解包
	c.Out.Phase("unpack", "解包并核对 manifest.json")
	tmpDir := filepath.Join(l.Root, version+".tmp")
	_ = os.RemoveAll(tmpDir)
	if err := os.Mkdir(tmpDir, 0o755); err != nil {
		return res, wrapf(CodeLocalIO, err, "建解包目录失败：%v", err)
	}
	activated := false
	defer func() {
		if !activated {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	up, err := c.unpack(part, tmpDir, c.Platform)
	if err != nil {
		return res, err
	}
	res.ExeSHA256, res.ExeSize = up.ExeSHA256, up.ExeSize
	if up.Manifest.SDKVersion != "" && up.Manifest.SDKVersion != version {
		c.Out.Info("warning", map[string]any{"code": "manifest_version_differs", "manifest_sdk_version": up.Manifest.SDKVersion, "version": version},
			fmt.Sprintf("注意：manifest.json 里的 SDK 版本是 %s，与发布版本 %s 不同（哈希已核对，照常安装）", clipText(up.Manifest.SDKVersion, 30), version))
	}

	// 6. 握手自检（不需要 Key）
	c.Out.Phase("selfcheck", "启动刚解出来的桥做一次握手自检（不需要 Cursor Key，不花额度）")
	sc, err := c.selfCheck(ctx, l.Root, filepath.Join(tmpDir, ExeName))
	if err != nil {
		return res, err
	}
	res.SelfCheck = sc
	if up.Manifest.BridgeVersion != "" && sc.BridgeVersion != "" && sc.BridgeVersion != up.Manifest.BridgeVersion {
		c.Out.Info("warning", map[string]any{"code": "bridge_version_differs", "manifest": up.Manifest.BridgeVersion, "reported": sc.BridgeVersion},
			fmt.Sprintf("注意：桥自报的版本 %s 与 manifest.json 里的 %s 不同", clipText(sc.BridgeVersion, 30), clipText(up.Manifest.BridgeVersion, 30)))
	}

	// 7. 记录 + 原子切换
	c.Out.Phase("activate", "切换到新版本")
	rec := Record{
		Version: version, Platform: platKey, ArchiveSHA256: h.SHA256, ArchiveSize: got,
		ExeSHA256: up.ExeSHA256, ExeSize: up.ExeSize, ManifestSHA256: up.ManifestSHA256,
		SDKVersion: up.Manifest.SDKVersion, BridgeVersion: up.Manifest.BridgeVersion,
		Source: used, HashSources: h.Sources, InstalledAt: c.now().UTC().Format(time.RFC3339), ShimVersion: sdkbridge.ShimVersion,
	}
	if err := writeRecord(tmpDir, rec); err != nil {
		return res, wrapf(CodeLocalIO, err, "写安装记录失败：%v", err)
	}
	if err := l.replaceDir(tmpDir, l.VersionDir(version)); err != nil {
		return res, wrapf(CodeLocalIO, err, "把新版本放到位失败：%v", err)
	}
	activated = true
	prev, err := l.Switch(version)
	if err != nil {
		return res, wrapf(CodeLocalIO, err, "切换 current 失败：%v", err)
	}
	if prev != version {
		res.Previous = prev
	}
	l.writeLastSource(used)

	// 8. 只留 current 与 previous
	prevName, _ := l.link(linkPrevious)
	res.Pruned = l.prune(version, prevName)
	res.ElapsedMS = c.now().Sub(t0).Milliseconds()
	return res, nil
}

// fetchVerified 在候选源之间下载并核对哈希，返回成功的源名与下载字节数。
// 每个源最多连续试两次（第二次尽量续传），总共最多 MaxAttempts 次；哈希不符 / 大小不对的源直接标坏、不再试。
func (c Config) fetchVerified(ctx context.Context, order []source, officialURL, part string, h resolvedHash) (string, int64, error) {
	st := &partState{}
	bad := map[string]bool{}
	var lastErr error
	var lastProgress time.Time
	backoff := c.RetryBackoff
	if backoff == 0 {
		backoff = time.Second
	}
	for attempt := 0; attempt < c.MaxAttempts; attempt++ {
		var avail []source
		for _, s := range order {
			if !bad[s.Name] {
				avail = append(avail, s)
			}
		}
		if len(avail) == 0 {
			break
		}
		s := avail[(attempt/2)%len(avail)]
		if attempt > 0 && backoff > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
		}
		if ctx.Err() != nil {
			break
		}
		c.Out.Phase("download", fmt.Sprintf("从 %s 下载（第 %d/%d 次）", s.Name, attempt+1, c.MaxAttempts))
		err := c.download(ctx, s, officialURL, part, st, h.Size, func(done, total int64) {
			if now := time.Now(); now.Sub(lastProgress) >= time.Second || (total > 0 && done == total) {
				lastProgress = now
				c.Out.Progress("download", done, total, s.Name)
			}
		})
		if err == nil {
			c.Out.Phase("verify", "核对压缩包的 SHA-256")
			sum, size, herr := hashFile(part)
			if herr != nil {
				return "", 0, wrapf(CodeLocalIO, herr, "读下载好的文件失败：%v", herr)
			}
			if sum == h.SHA256 {
				return s.Name, size, nil
			}
			lastErr = errf(CodeHashMismatch, "从 %s 下载的文件 SHA-256 与可信值不符（实际 %s…，应为 %s…）：已丢弃，这个下载源可能被篡改或传输损坏", s.Name, sum[:12], h.SHA256[:12])
			bad[s.Name] = true
			_ = os.Remove(part)
			*st = partState{}
			c.Out.Info("warning", map[string]any{"code": CodeHashMismatch, "source": s.Name}, lastErr.Error())
			continue
		}
		lastErr = err
		switch CodeOf(err) {
		case CodeLocalIO:
			return "", 0, err
		case CodeTooLarge, CodeBadPackage:
			bad[s.Name] = true
			_ = os.Remove(part)
			*st = partState{}
		}
		if attempt+1 < c.MaxAttempts && ctx.Err() == nil {
			c.Out.Info("warning", map[string]any{"code": CodeOf(err), "source": s.Name}, err.Error()+"；换个机会再试")
		}
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = errf(CodeNoNetwork, "没有可用的下载源")
	}
	return "", 0, lastErr
}

func probeText(ps []ProbeResult) string {
	var parts []string
	for _, p := range ps {
		if p.OK {
			parts = append(parts, fmt.Sprintf("%s 可用（%d ms）", p.Source, p.Millis))
		} else {
			parts = append(parts, fmt.Sprintf("%s 不可用（%s）", p.Source, p.Message))
		}
	}
	return "探测结果：" + strings.Join(parts, "；")
}
