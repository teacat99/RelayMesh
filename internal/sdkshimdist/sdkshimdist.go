// Package sdkshimdist 提供 Cursor SDK 垫片（cmd/relaymesh-sdk-agent）的安装入口：一键安装脚本 install.sh，
// 以及垫片二进制在 Hub 上的下载路径。
//
// 与 internal/cursorhook（hook 的安装入口）同一个思路：由 Hub 提供脚本和二进制，垫片就与 Hub 的版本对得上，
// 也不依赖公开仓库有没有同步。两处不同：
//   - 垫片不随公开发行物分发（GitHub Release 里没有它），所以脚本没有「回退到 GitHub」，Hub 没带垫片就明说；
//   - 脚本装完垫片后默认接着调用 `relaymesh-sdk-agent bridge install` 装 Cursor SDK 桥。
//
// 垫片文件放在 agent-dist 目录里，由 scripts/build-agent-dist.sh（本地预览）或 Dockerfile.multistage 的
// WITH_SDK_SHIM=1（scripts/deploy-direct.sh 默认传）构建出来；名字白名单与列出 / 打开 / 校验和在
// internal/installer 的 sdkshim_dist.go。
package sdkshimdist

import (
	_ "embed"
)

const (
	// InstallShPath 是垫片一键安装脚本的路径。
	InstallShPath = "/sdk/cursor/install.sh"
	// BinPrefix 是垫片二进制与 checksums.txt 的下载路径前缀。
	BinPrefix = "/sdk/cursor/bin/"
	// BinaryBaseName 是垫片装到主机上的文件名（不含平台后缀）。
	BinaryBaseName = "relaymesh-sdk-agent"
)

//go:embed install.sh
var installSh []byte

// InstallSh 返回 install.sh 的副本。脚本是静态的：Hub 的地址由调用方通过 RELAYMESH_SDK_INSTALL_BASE 传入，
// 不写进脚本，所以 Hub 前面有多少层反代 / 多少个域名都不影响它。
func InstallSh() []byte {
	out := make([]byte, len(installSh))
	copy(out, installSh)
	return out
}
