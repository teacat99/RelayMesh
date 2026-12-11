//go:build !unix

package bridgeinst

import "errors"

// 非 Unix 平台（Windows）：Hub 本来就拒绝 Windows 主机的 SDK 运行，桥的安装也不支持；这里只为让包能编译。
func lockLayout(l Layout) (func(), error) {
	return nil, errf(CodeUnsupportedPlatform, "这个平台不支持桥的安装")
}

func freeBytes(dir string) (uint64, error) { return 0, errors.New("不支持") }
