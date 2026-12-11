package installer

import (
	"io/fs"
	"os"
	"regexp"
)

// SDK 垫片（cmd/relaymesh-sdk-agent，Cursor SDK 启动器）也放在 agent-dist 里分发，名字白名单与 hook 分开：
// 只有 Linux 与 macOS（垫片不支持 Windows，桥也没有 Windows 版）、没有扩展名。
// 它不进公开发行物（Release 里没有它），所以与 hook 不同，Hub 没有垫片时没有「回退到 GitHub」这条路。
var sdkShimAssetRe = regexp.MustCompile(`^relaymesh-sdk-agent-(linux|darwin)-(amd64|arm64)$`)

// ValidSDKShimAssetName 判断 name 是否是允许分发的 SDK 垫片文件名。
func ValidSDKShimAssetName(name string) bool { return sdkShimAssetRe.MatchString(name) }

// ListSDKShims 列出目录里可分发的 SDK 垫片。
func (d *Dist) ListSDKShims() []Asset { return d.listMatching(sdkShimAssetRe) }

// SDKShimsAvailable 判断是否有 SDK 垫片可分发。
func (d *Dist) SDKShimsAvailable() bool { return len(d.ListSDKShims()) > 0 }

// OpenSDKShim 打开 SDK 垫片。
func (d *Dist) OpenSDKShim(name string) (*os.File, fs.FileInfo, error) {
	return d.openMatching(sdkShimAssetRe, name)
}

// SDKShimChecksums 只包含 SDK 垫片的 checksums.txt。
func (d *Dist) SDKShimChecksums() ([]byte, error) { return d.checksumsMatching(sdkShimAssetRe) }
