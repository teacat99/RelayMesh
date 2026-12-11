//go:build !unix

package sdkbridge

import (
	"context"
	"time"
)

// AcquireSlot 在没有 flock 的平台（Windows）上不限制并发：返回空操作的 release。文档写明这一点。
func AcquireSlot(ctx context.Context, dir string, max int, wait time.Duration, onWait func(max int)) (func(), error) {
	return func() {}, nil
}

// SlotsInUse 在没有 flock 的平台上不统计：返回 -1。
func SlotsInUse(dir string, max int) int { return -1 }
