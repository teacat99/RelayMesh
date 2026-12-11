package bridgeinst

import (
	"fmt"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// Platform 是目标主机的操作系统与架构（Go 的写法）。
type Platform struct {
	OS   string
	Arch string
}

// HostPlatform 是运行本程序的主机。
func HostPlatform() Platform { return Platform{OS: runtime.GOOS, Arch: runtime.GOARCH} }

func (p Platform) String() string { return p.OS + "/" + p.Arch }

// Key 返回官方发布包名里的平台串（linux-x64 / linux-arm64 / darwin-arm64 / darwin-x64）。
// Windows 与其它平台报 unsupported_platform：Hub 本来就拒绝 Windows 主机上的 SDK 运行。
func (p Platform) Key() (string, error) {
	switch p.OS + "/" + p.Arch {
	case "linux/amd64":
		return "linux-x64", nil
	case "linux/arm64":
		return "linux-arm64", nil
	case "darwin/arm64":
		return "darwin-arm64", nil
	case "darwin/amd64":
		return "darwin-x64", nil
	}
	return "", errf(CodeUnsupportedPlatform, "不支持的平台 %s：官方 SDK Bridge 只提供 Linux 与 macOS 的 x64 / arm64 包，Hub 也不支持在 Windows 主机上跑 SDK 运行", p)
}

// ManifestOSArch 是 manifest.json 里的 os / arch 写法（x64 而不是 amd64）。
func (p Platform) ManifestOSArch() (osName, arch string) {
	osName, arch = p.OS, p.Arch
	if arch == "amd64" {
		arch = "x64"
	}
	return
}

// AssetName 是官方发布附件的文件名。
func AssetName(platKey string) string { return "cursor-sdk-bridge-standalone-" + platKey + ".tar.gz" }

// 官方发布仓库。
const (
	OfficialRepo      = "cursor/sdk-bridge"
	checksumsAsset    = "SHA256SUMS.txt"
	defaultAPIBase    = "https://api.github.com"
	defaultReleaseURL = "https://github.com/" + OfficialRepo + "/releases"
)

// versionRe：安装目录名直接用版本号，所以只认 X.Y.Z（可带预发布后缀），杜绝路径穿越。
var versionRe = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z.]{1,24})?$`)

// NormalizeVersion 去掉前导 v 并校验写法。
func NormalizeVersion(s string) (string, error) {
	v := strings.TrimPrefix(strings.TrimSpace(s), "v")
	if !versionRe.MatchString(v) {
		return "", errf(CodeInvalidArgument, "版本号 %q 不合法：写 latest 或 X.Y.Z（例如 1.5.5，可带 v 前缀）", s)
	}
	return v, nil
}

// CompareVersions 比较两个已规范化的版本号：a < b 返回 -1，相等 0，a > b 返回 1。数字段按数值比；带预发布后缀的比同号正式版小。
func CompareVersions(a, b string) int {
	an, as := splitVersion(a)
	bn, bs := splitVersion(b)
	for i := 0; i < 3; i++ {
		if an[i] != bn[i] {
			if an[i] < bn[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case as == bs:
		return 0
	case as == "":
		return 1
	case bs == "":
		return -1
	case as < bs:
		return -1
	}
	return 1
}

func splitVersion(v string) ([3]int, string) {
	core, suffix, _ := strings.Cut(v, "-")
	var n [3]int
	for i, part := range strings.SplitN(core, ".", 3) {
		n[i], _ = strconv.Atoi(part)
	}
	return n, suffix
}

// releaseDownloadURL 是官方发布附件的下载地址。
func releaseDownloadURL(releaseBase, version, asset string) string {
	return fmt.Sprintf("%s/download/v%s/%s", strings.TrimRight(releaseBase, "/"), version, asset)
}
