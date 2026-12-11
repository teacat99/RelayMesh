//go:build rmfiledb

package store

// 构建标签 rmfiledb：`go test -tags rmfiledb ./...` 让所有 New(":memory:") 改建临时文件库，
// 并开启 3 条只读连接——整个测试套件在 WAL + 只读连接组下再跑一遍（见 store.go 的 memoryAsFile）。
func init() { memoryAsFile = true }

// FileDBHarness 为真表示当前是 rmfiledb 模式：少数用例的前提就是「内存库」或「回滚日志模式」，在这个模式下前提不成立，
// 用它显式跳过并写明原因（默认模式的运行照常覆盖它们）。
const FileDBHarness = true
