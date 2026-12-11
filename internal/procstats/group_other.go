//go:build !linux

package procstats

// Available 报告本平台能不能采样：不能（没有 /proc）。调用方据此干脆不去包输出、不起采样协程。
func Available() bool { return false }

// Group 在本平台不统计（没有 /proc）：返回 ok=false，Loop 第一次采样就退出，运行照常、只是没有资源行。
func Group(pgid int) (GroupStats, bool) { return GroupStats{}, false }
