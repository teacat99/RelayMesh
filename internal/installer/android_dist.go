package installer

import (
	"io/fs"
	"os"
	"regexp"
	"strings"
)

// Android App（io.relaymesh.agent，#355 / #414 / #415）的安装包也放在 agent-dist 里分发，名字白名单与 Agent、hook、SDK 垫片分开。
// 只有两个固定的名字，不带版本号（版本由这个 Hub 的 VERSION 决定，目录里放的就是与它同一次构建的包，见 scripts/android/stage-apk.sh）：
//   - relaymesh-agent-android-universal.apk：通用包，带 arm64-v8a 与 x86_64 两套原生库（界面默认推荐，一个包适配绝大多数手机，也能装进 x86_64 模拟器）；
//   - relaymesh-agent-android-arm64.apk：精简包，只带 arm64-v8a（体积约小一半，只想装在真机上时用）。
//
// 32 位 ARM 的老手机不支持（用户 Q366），没有对应的包；界面上写明「只支持 64 位」。
// APK 不走 Agent 的校验文件 checksums.txt（Agent 的安装脚本按名字查校验和，用不到 APK，也不该因为多了 APK 而变样），
// 校验和随 /status 的 install.android 一起下发给界面（AndroidAssets）。

// 通用包与精简包的文件名。
const (
	AndroidUniversalAPK = "relaymesh-agent-android-universal.apk"
	AndroidArm64APK     = "relaymesh-agent-android-arm64.apk"
)

var androidAssetRe = regexp.MustCompile(`^relaymesh-agent-android-(universal|arm64)\.apk$`)

// ValidAndroidAssetName 判断 name 是否是允许分发的 Android 安装包文件名。
func ValidAndroidAssetName(name string) bool { return androidAssetRe.MatchString(name) }

// ListAndroid 列出目录里可分发的 Android 安装包。
func (d *Dist) ListAndroid() []Asset { return d.listMatching(androidAssetRe) }

// AndroidAvailable 判断是否有 Android 安装包可分发。
func (d *Dist) AndroidAvailable() bool { return len(d.ListAndroid()) > 0 }

// OpenAndroid 打开 Android 安装包。
func (d *Dist) OpenAndroid(name string) (*os.File, fs.FileInfo, error) {
	return d.openMatching(androidAssetRe, name)
}

// AndroidChecksums 只包含 Android 安装包的 checksums.txt（sha256sum 格式）。
func (d *Dist) AndroidChecksums() ([]byte, error) { return d.checksumsMatching(androidAssetRe) }

// AndroidABIs 返回某个安装包里带的原生库架构，界面据此说明「适用于哪些手机」；不认识的名字返回 nil。
func AndroidABIs(name string) []string {
	switch name {
	case AndroidUniversalAPK:
		return []string{"arm64-v8a", "x86_64"}
	case AndroidArm64APK:
		return []string{"arm64-v8a"}
	}
	return nil
}

// AndroidAsset 是一个可分发的 Android 安装包，连同界面要展示的校验信息。
type AndroidAsset struct {
	Asset
	// SHA256 是文件内容的 SHA-256（小写十六进制）；算不出来（文件刚好被删）的包不会出现在列表里。
	SHA256 string
	ABIs   []string
}

// AndroidAssets 列出可分发的 Android 安装包与各自的 SHA-256（按文件名排序）。哈希按（大小, 修改时间）缓存，与校验文件共用。
func (d *Dist) AndroidAssets() []AndroidAsset {
	assets := d.ListAndroid()
	if len(assets) == 0 {
		return nil
	}
	sums, err := d.AndroidChecksums()
	if err != nil {
		return nil
	}
	hex := make(map[string]string, len(assets))
	for _, line := range strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n") {
		if sum, name, ok := strings.Cut(line, "  "); ok {
			hex[name] = sum
		}
	}
	out := make([]AndroidAsset, 0, len(assets))
	for _, a := range assets {
		if sum := hex[a.Name]; sum != "" {
			out = append(out, AndroidAsset{Asset: a, SHA256: sum, ABIs: AndroidABIs(a.Name)})
		}
	}
	return out
}
