//go:build unix

package sdkbridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 假桥学真桥的令牌目录习惯：正常退出（Shutdown / SIGTERM）会删，崩溃（os.Exit）和 SIGKILL 删不了。
// run_scratch_test.go 里「崩溃之后私有目录被清掉」这类断言靠这个前提才有意义，所以单独钉住它。

func TestFakeBridgeTokenDirIsRemovedOnNormalExitButLeftByACrash(t *testing.T) {
	t.Run("正常关闭会删", func(t *testing.T) {
		lab := newLab(t, fakebridge.Scenario{})
		b := lab.launch()
		if n := len(tokenDirsIn(t, lab.tmp)); n != 1 {
			t.Fatalf("桥在跑的时候 TMPDIR 里应有一个令牌目录：%d", n)
		}
		// 先让桥自己正常退出（和垫片 Close 的第一步一样发 Shutdown），垫片还没来得及收尾：这一刻目录必须是假桥自己删的。
		// 只看 Close 之后的话，垫片的 cleanup 会盖住假桥「不删」的退化（反过来假桥会盖住垫片「不收尾」，见下一个用例），
		// 「正常退出会删」这半条习惯就没人钉住了。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = b.Client.Unary(ctx, "SdkBridgeControlService", "Shutdown", map[string]any{"graceSeconds": 0}, nil)
		cancel()
		select {
		case <-b.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("桥在 Shutdown 之后没有退出")
		}
		if left := tokenDirsIn(t, lab.tmp); len(left) != 0 {
			t.Errorf("假桥正常退出时应自己删掉令牌目录（像真桥）：%v", left)
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		if left := tokenDirsIn(t, lab.tmp); len(left) != 0 {
			t.Errorf("正常关闭之后令牌目录应被删掉：%v", left)
		}
	})
	t.Run("崩溃删不了", func(t *testing.T) {
		lab := newLab(t, fakebridge.Scenario{Scripts: []fakebridge.ScriptRule{{Steps: []fakebridge.Step{{Crash: 7}}}}})
		b := lab.launch()
		var created struct {
			AgentID string `json:"agentId"`
		}
		if err := b.Client.Unary(context.Background(), "SdkAgentService", "CreateAgent", map[string]any{"options": map[string]any{}}, &created); err != nil {
			t.Fatal(err)
		}
		_ = b.Client.Stream(context.Background(), "SdkAgentService", "Send",
			map[string]any{"agentId": created.AgentID, "message": map[string]any{"text": "go"}}, func(json.RawMessage) error { return nil })
		<-b.Done()
		left := tokenDirsIn(t, lab.tmp)
		if len(left) != 1 || !strings.HasPrefix(left[0], "cursor-sdk-bridge-") {
			t.Errorf("崩溃之后令牌目录应还在（和真桥被 SIGKILL 一样）：%v", left)
		}
	})
}

// 桥崩溃或被 SIGKILL 时删不了自己的令牌目录，只能靠垫片收尾：Close 必须把它清掉。
// 正常关闭那一路是假桥自己删的（上面的用例），崩溃那一路上面只验证了「假桥确实删不了」；
// run_scratch_test.go 里整块私有目录最后一起被删，也会盖住这一层——没有这条用例，
// 把 cleanup 里的 removeTokenDir 拿掉，整套测试照样全绿（#381 最终树变异检查 LN36 存活，补）。
func TestCloseRemovesTheTokenDirACrashedBridgeLeftBehind(t *testing.T) {
	lab := newLab(t, fakebridge.Scenario{Scripts: []fakebridge.ScriptRule{{Steps: []fakebridge.Step{{Crash: 7}}}}})
	b := lab.launch()
	var created struct {
		AgentID string `json:"agentId"`
	}
	if err := b.Client.Unary(context.Background(), "SdkAgentService", "CreateAgent", map[string]any{"options": map[string]any{}}, &created); err != nil {
		t.Fatal(err)
	}
	_ = b.Client.Stream(context.Background(), "SdkAgentService", "Send",
		map[string]any{"agentId": created.AgentID, "message": map[string]any{"text": "go"}}, func(json.RawMessage) error { return nil })
	<-b.Done()
	if left := tokenDirsIn(t, lab.tmp); len(left) != 1 {
		t.Fatalf("前提：崩溃之后令牌目录应还在（假桥删不了），实际 %v", left)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if left := tokenDirsIn(t, lab.tmp); len(left) != 0 {
		t.Errorf("Close 之后崩溃的桥留下的令牌目录应被垫片清掉：%v", left)
	}
}

func TestFakeBridgeStartRecordShowsTmpdirAndItsEntries(t *testing.T) {
	lab := newLab(t, fakebridge.Scenario{})
	// 启动前往 TMPDIR 里放两样东西：start 记录应当按名字排序列出它们，供「私有目录一上来是空的」这类断言用。
	for _, name := range []string{"zzz-file", "aaa-file"} {
		if err := writeEmpty(lab.tmp, name); err != nil {
			t.Fatal(err)
		}
	}
	lab.launch()
	start := lab.first("start")
	if got, _ := start["tmpdir"].(string); got != lab.tmp {
		t.Errorf("tmpdir = %q，想要 %q", got, lab.tmp)
	}
	es, _ := start["tmpEntries"].([]any)
	if len(es) != 2 || es[0] != "aaa-file" || es[1] != "zzz-file" {
		t.Errorf("tmpEntries 应是桥自己建令牌目录之前已有的条目，按名字排序：%v", es)
	}
}

func writeEmpty(dir, name string) error { return os.WriteFile(filepath.Join(dir, name), nil, 0o600) }
