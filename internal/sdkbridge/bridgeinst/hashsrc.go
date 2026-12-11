package bridgeinst

import (
	"bufio"
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

// 压缩包哈希的可信来源（镜像只影响速度，不影响信任）。按这个顺序取，**多个来源都拿到而且不一致 = 拒绝**（hash_conflict，这本身就是安全信号）：
//
//	builtin  垫片内置的已核对清单（trusted.go）；
//	api      直连 api.github.com 取到的附件 digest（HTTPS、系统根证书、重定向只许去 GitHub 自己的域名）；
//	sums     直连 github.com 的同一发布页里的 SHA256SUMS.txt（经镜像取到的校验文件一概不采信——镜像能同时改压缩包与校验文件）；
//	pin      手工钉的压缩包哈希（--archive-sha256）。
//
// 一个都没有就拒绝（no_trusted_hash）。sums 只在前面几项加起来不足两条依据时才去取（少一次请求，镜像用户在 github.com 慢的时候也不被拖住）。

// resolvedHash 是裁决结果：所有来源一致的哈希、已知的大小（0 = 未知）、以及给出它的来源名。
type resolvedHash struct {
	SHA256  string
	Size    int64
	Sources []string
}

type evidence struct {
	source string
	sha    string
}

var (
	sha256HexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sumsLineRe  = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(\S+)$`)
)

// normalizeSHA256 把输入规范成小写的 64 位十六进制；允许 "sha256:" 前缀。
func normalizeSHA256(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "sha256:")
	if !sha256HexRe.MatchString(s) {
		return "", false
	}
	return s, true
}

// gatherEvidence 汇总不需要联网的依据：内置清单、官方接口的附件 digest、手工钉。rel 可以为 nil（没取到官方发布信息）。
func (c Config) gatherEvidence(version, platKey string, rel *Release) ([]evidence, int64, error) {
	var evs []evidence
	var size int64
	asset := AssetName(platKey)

	if sha, sz, ok := BuiltinArchive(version, platKey); ok {
		evs = append(evs, evidence{"builtin", sha})
		size = sz
	}
	if rel != nil && rel.Via == "api" && rel.Version == version {
		if a, ok := rel.Assets[asset]; ok {
			if sha, ok := normalizeSHA256(a.Digest); ok && strings.HasPrefix(strings.ToLower(a.Digest), "sha256:") {
				evs = append(evs, evidence{"api", sha})
			}
			if a.Size > 0 {
				if size > 0 && size != a.Size {
					return nil, 0, errf(CodeHashConflict, "内置清单与官方接口对 %s 的大小说法不一致（%d 与 %d 字节），不安装", asset, size, a.Size)
				}
				size = a.Size
			}
		}
	}
	if pin := strings.TrimSpace(c.ArchiveSHA256); pin != "" {
		sha, ok := normalizeSHA256(pin)
		if !ok {
			return nil, 0, errf(CodeInvalidArgument, "--archive-sha256 要 64 位十六进制（可带 sha256: 前缀）")
		}
		evs = append(evs, evidence{"pin", sha})
	}
	return evs, size, nil
}

// resolveHash 汇总可信来源并裁决：先取不联网的依据；不足两条时再去官方发布页取 SHA256SUMS.txt 交叉核对。
func (c Config) resolveHash(ctx context.Context, version, platKey string, rel *Release) (resolvedHash, error) {
	evs, size, err := c.gatherEvidence(version, platKey, rel)
	if err != nil {
		return resolvedHash{}, err
	}
	asset := AssetName(platKey)
	if len(evs) < 2 {
		timeout := c.APITimeout
		if len(evs) > 0 && timeout > 5*time.Second {
			timeout = 5 * time.Second // 已经有一条依据：这只是加一道交叉核对，别拖住安装
		}
		if sha, err := c.fetchSumsHash(ctx, version, asset, timeout); err == nil {
			evs = append(evs, evidence{"sums", sha})
		} else if len(evs) == 0 {
			return resolvedHash{}, errf(CodeNoTrustedHash,
				"没有可信的哈希来源能核对 %s 的 %s：内置清单里没有这个版本、官方发布接口与发布页的校验文件也没取到（%s）。"+
					"可以等网络恢复、升级垫片拿到新的内置清单，或在核对过官方发布页之后用 --archive-sha256 手工钉住压缩包的 SHA-256",
				version, asset, c.Out.red.Scrub(err.Error()))
		}
	}
	return decideHash(evs, size, version, asset)
}

// decideHash 对依据做裁决：没有 = no_trusted_hash；不一致 = hash_conflict；一致 = 通过。
func decideHash(evs []evidence, size int64, version, asset string) (resolvedHash, error) {
	if len(evs) == 0 {
		return resolvedHash{}, errf(CodeNoTrustedHash, "没有可信的哈希来源能核对 %s 的 %s", version, asset)
	}
	first := evs[0].sha
	var names []string
	conflict := false
	for _, e := range evs {
		names = append(names, e.source)
		if e.sha != first {
			conflict = true
		}
	}
	if conflict {
		var parts []string
		for _, e := range evs {
			parts = append(parts, e.source+" 说 "+e.sha[:12]+"…")
		}
		return resolvedHash{}, errf(CodeHashConflict,
			"可信来源给出的哈希不一致（%s）：不安装。可能是官方重新发布了同版本的包、也可能是网络被劫持；请核对官方发布页，必要时升级垫片拿到新的内置清单",
			strings.Join(parts, "；"))
	}
	sort.Strings(names)
	return resolvedHash{SHA256: first, Size: size, Sources: names}, nil
}

// fetchSumsHash 直连官方发布页取 SHA256SUMS.txt，找出这个附件的哈希。只走官方源（不走镜像）。
func (c Config) fetchSumsHash(ctx context.Context, version, asset string, timeout time.Duration) (string, error) {
	full := releaseDownloadURL(c.ReleaseBase, version, checksumsAsset)
	if err := c.checkScheme(full); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := c.newRequest(ctx, http.MethodGet, full)
	if err != nil {
		return "", errf(CodeInvalidArgument, "校验文件的地址不合法")
	}
	resp, err := c.newClient(kindOfficial).Do(req)
	if err != nil {
		return "", c.netError(err, "取官方发布页的校验文件")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errf(CodeNoNetwork, "官方发布页的校验文件取不到（HTTP %d）", resp.StatusCode)
	}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 64<<10))
	for sc.Scan() {
		m := sumsLineRe.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m != nil && m[2] == asset {
			sha, _ := normalizeSHA256(m[1])
			if _, err := hex.DecodeString(sha); err == nil && sha != "" {
				return sha, nil
			}
		}
	}
	return "", errf(CodeNoTrustedHash, "官方发布页的校验文件里没有 %s 的条目", asset)
}
