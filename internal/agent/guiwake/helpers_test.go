package guiwake

import (
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 各个测试文件共用的小工具与常量。这个文件不带构建标签：不需要 Chrome 的测试在所有平台上都要能编译。

const testRepo = "repo:github.com/teacat99/relaymesh-private"

// 一组固定的会话编号（合法的小写 UUID）。
const (
	idA = "11111111-1111-4111-8111-111111111111"
	idB = "22222222-2222-4222-8222-222222222222"
	idC = "33333333-3333-4333-8333-333333333333"
)

func fastTiming() Timing {
	return Timing{
		Total: 20 * time.Second, Call: 5 * time.Second, Select: 600 * time.Millisecond, Poll: 15 * time.Millisecond,
		Input: 600 * time.Millisecond, SendReady: 500 * time.Millisecond, Evidence: 1200 * time.Millisecond,
		NewComposer: 800 * time.Millisecond, NewRow: 1500 * time.Millisecond, Settle: 120 * time.Millisecond,
	}
}

func allOps() []string {
	return []string{termproto.GuiOpProbe, termproto.GuiOpResume, termproto.GuiOpNew}
}

func hasEvidence(res termproto.GuiRes, tokens ...string) bool {
	for _, tk := range tokens {
		found := false
		for _, e := range res.Evidence {
			if e == tk {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func mustOutcome(t *testing.T, res termproto.GuiRes, outcome, code string) {
	t.Helper()
	if res.Outcome != outcome || res.Code != code {
		t.Fatalf("结果不符：want outcome=%s code=%q，got outcome=%s code=%q msg=%q evidence=%v", outcome, code, res.Outcome, res.Code, res.Msg, res.Evidence)
	}
}
