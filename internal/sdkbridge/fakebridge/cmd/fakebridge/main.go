// Command fakebridge 是官方 SDK 桥的行为级替身的独立可执行文件，只给测试与 e2e 用（见 internal/sdkbridge/fakebridge）。
//
// 行为由环境变量 FAKEBRIDGE_SCENARIO（内联 JSON 或文件路径）设定，请求日志写到 FAKEBRIDGE_LOG；
// 命令行与官方桥一致：--host 127.0.0.1 --port 0 [--workspace <dir>] [--state-root <dir>]。
package main

import (
	"os"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

func main() { os.Exit(fakebridge.Main(os.Args[1:])) }
