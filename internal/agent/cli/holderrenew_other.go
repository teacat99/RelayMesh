//go:build !linux

package cli

import "github.com/teacat99/RelayMesh/v2/internal/agent"

// holderRenewer 在 Windows、macOS 等系统上总是返回 nil：守护进程空闲换新暂时只支持 Linux 上由 systemd 托管的守护进程
// （其余平台需要的「退出后被服务管理器拉起」与「核对磁盘上的程序」没有对应的实现，宁可不做，也不在不确定的平台上动守护进程）。
// 需要换上新版本时仍用 holder restart 手动执行。
func holderRenewer(Env, common, resolved) *agent.HolderRenewOptions { return nil }
