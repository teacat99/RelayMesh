package store

import (
	"context"
	"testing"
)

// 「异步下默认不阻塞」开关（#369 / E1）：没存过、读不到都按开（新默认）；存了什么就读到什么；
// 显式的 false 与「没存过」分得开；没带键的整份覆盖保存回到默认（沿用旧值是 API 层的职责，见 internal/api）。
func TestAsyncDefaultNonBlockingDefaultAndRoundTrip(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	if !st.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("没存过设置应按开")
	}
	gs, err := st.GetGlobalAppSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !gs.AsyncDefaultNonBlocking {
		t.Fatal("全局设置的默认值应是开")
	}

	// 存了别的设置但没带这个键：仍按开（键不存在不等于 false）。
	if err := st.SaveSettings(ctx, map[string]any{"hostName": "lab"}); err != nil {
		t.Fatal(err)
	}
	if !st.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("没带键应按开，而不是 Go 的零值 false")
	}

	if err := st.SaveSettings(ctx, map[string]any{"asyncDefaultNonBlocking": false, "hostName": "lab"}); err != nil {
		t.Fatal(err)
	}
	if st.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("存了 false 应读到关")
	}
	if gs, _ = st.GetGlobalAppSettings(ctx); gs.HostName != "lab" || gs.AsyncDefaultNonBlocking {
		t.Fatalf("应原样读回开关与别的设置：%+v", gs)
	}

	if err := st.SaveSettings(ctx, map[string]any{"asyncDefaultNonBlocking": true}); err != nil {
		t.Fatal(err)
	}
	if !st.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("存了 true 应读到开")
	}

	// 整份覆盖：没带这个键就回到没设过（默认开）。
	if err := st.SaveSettings(ctx, map[string]any{"asyncDefaultNonBlocking": false}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(ctx, map[string]any{"hostName": "other"}); err != nil {
		t.Fatal(err)
	}
	if !st.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("存储层是整份覆盖：没带键应回到默认开")
	}
}
