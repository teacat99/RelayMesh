package mcp

import (
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/config"
)

// 「一秒等待」的真实时长是测试接缝（Server.waitUnit，见 testWaitUnit）：生产代码从不设置它，所以
// NewServer 出来的服务必须恒为真实的 1 秒——这条守住「接缝没有改动生产默认值」。

func TestWaitSecondDefaultsToOneRealSecond(t *testing.T) {
	srv := NewServer(&config.Config{ProjectID: "p"}, nil, nil)
	if got := srv.waitSecond(); got != time.Second {
		t.Fatalf("生产默认的等待单位应为 1 秒，实际 %v", got)
	}
	srv.waitUnit = 5 * time.Millisecond
	if got := srv.waitSecond(); got != 5*time.Millisecond {
		t.Fatalf("测试调小单位后应按它折算，实际 %v", got)
	}
}

// 挂起的剩余时间（holdRemaining，决定超时后要不要接着挂）与起挂时的时长必须用同一个单位，
// 否则单位调小后第一次超时会被「还剩一整秒」判成没到期、接着挂满真实的秒数。
func TestHoldRemainingFollowsTheWaitUnit(t *testing.T) {
	srv := NewServer(&config.Config{ProjectID: "p"}, nil, nil)
	ch := srv.registerSessionWaiter("s-unit", 2)
	if left := srv.holdRemaining("s-unit", ch); left <= time.Second || left > 2*time.Second {
		t.Fatalf("默认单位下 2 秒的挂起刚开始，剩余应在 (1s, 2s]：%v", left)
	}
	srv.waitUnit = 10 * time.Millisecond
	if left := srv.holdRemaining("s-unit", ch); left > 20*time.Millisecond {
		t.Fatalf("单位调到 10ms 后 2 个单位的挂起至多剩 20ms：%v", left)
	}
}
