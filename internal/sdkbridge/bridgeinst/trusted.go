package bridgeinst

import "sort"

// archiveFact 是内置清单里一个压缩包的已核对事实。
type archiveFact struct {
	SHA256 string // 压缩包（.tar.gz）的 SHA-256，十六进制小写
	Size   int64  // 压缩包字节数
}

// builtinArchives 是垫片内置的「已核对清单」：版本 → 平台 → 压缩包事实。它是哈希可信来源的第一条（见 hashsrc.go），随垫片版本更新。
//
// 1.5.5（官方发布于 2026-12-05）的核对记录（2026-12-08）：
//   - 来源 ① 官方发布 API（api.github.com，HTTPS）里每个附件的 digest 与 size；
//   - 来源 ② 同一发布页的 SHA256SUMS.txt（github.com 下载，经 release-assets.githubusercontent.com 跳转）逐项与 ① 一致；
//   - linux-x64 另外用真实下载逐字节核对：压缩包 SHA-256 与 ①② 一致，解出的可执行文件（bin/cursor-sdk-bridge，122407088 字节）
//     的 SHA-256 为 dbc5d386d743527eefe361ea53dd96b6545781b978b20b20a6c34d7c64210194，与用户机器上已经在用的桥完全一致；
//     不带 Key 的握手自检（Ping + GetVersion，12 项能力，协议 sdk.v1）在真桥上通过；
//   - linux-arm64 / darwin-arm64 / darwin-x64 只有 ①② 两条依据（没有对应机器，没下载核对包内容；macOS 路径文档里标明未实测）。
//
// win32-x64 不收：Hub 拒绝 Windows 主机上的 SDK 运行。
var builtinArchives = map[string]map[string]archiveFact{
	"1.5.5": {
		"linux-x64":    {SHA256: "585bb7988b44998d5f17a4aa74e7fb82ecced99da0bf3d462faae15d922d3620", Size: 54041140},
		"linux-arm64":  {SHA256: "138f6a8856dc25311203527ab83f1575654b1c49fa1acb1fdda61b8b213ac8b6", Size: 53905093},
		"darwin-arm64": {SHA256: "6894a4264f66ffb4828e5f713489f5535f9b9aa92c05f92a423da295dd31bf17", Size: 42592270},
		"darwin-x64":   {SHA256: "3843248aff6dac0331bdce4d139c77a5fb5dda553c811a99701f51446b77030e", Size: 45789249},
	},
}

// BuiltinArchive 查内置清单：这个版本在这个平台上的压缩包事实。
func BuiltinArchive(version, platKey string) (sha256hex string, size int64, ok bool) {
	f, ok := builtinArchives[version][platKey]
	if !ok {
		return "", 0, false
	}
	return f.SHA256, f.Size, true
}

// BuiltinVersions 返回内置清单覆盖的版本（升序）。
func BuiltinVersions() []string {
	out := make([]string, 0, len(builtinArchives))
	for v := range builtinArchives {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return CompareVersions(out[i], out[j]) < 0 })
	return out
}
