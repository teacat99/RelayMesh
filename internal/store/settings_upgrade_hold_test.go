package store

import (
	"context"
	"testing"
)

// 升级前置门的等待时长（#341）：没设过是 -1（前置门按默认 30 秒），设了就原样读回，0 与「没设过」分得开。
func TestUpgradeHoldSecondsDefaultAndRoundTrip(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	got, err := st.GetGlobalAppSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.UpgradeHoldSeconds != -1 {
		t.Fatalf("没设过应为 -1（哨兵值），got %d", got.UpgradeHoldSeconds)
	}

	if err := st.SaveSettings(ctx, map[string]any{"upgradeHoldSeconds": 45, "hostName": "lab"}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetGlobalAppSettings(ctx)
	if got.UpgradeHoldSeconds != 45 || got.HostName != "lab" {
		t.Fatalf("应原样读回 45 与别的设置：hold=%d host=%q", got.UpgradeHoldSeconds, got.HostName)
	}

	// 显式的 0 是「不等待、立即回执」，和「没设过」必须分得开。
	if err := st.SaveSettings(ctx, map[string]any{"upgradeHoldSeconds": 0}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetGlobalAppSettings(ctx)
	if got.UpgradeHoldSeconds != 0 {
		t.Fatalf("显式 0 应读回 0，got %d", got.UpgradeHoldSeconds)
	}

	// -1 表示恢复默认。
	if err := st.SaveSettings(ctx, map[string]any{"upgradeHoldSeconds": -1}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetGlobalAppSettings(ctx)
	if got.UpgradeHoldSeconds != -1 {
		t.Fatalf("-1 应读回 -1，got %d", got.UpgradeHoldSeconds)
	}
}

// 存储层的 SaveSettings 是「整份覆盖」：没带这个键就回到没设过。
// 「没带键的保存沿用旧值」是 API 层（UpdateSettings）的职责，见 internal/api 的 front_sync_test.go。
// 这条测试把存储层的契约写下来，免得以后有人以为这里会自动合并。
func TestSaveSettingsReplacesWholeObject(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	if err := st.SaveSettings(ctx, map[string]any{"upgradeHoldSeconds": 45, "hostName": "lab"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(ctx, map[string]any{"hostName": "other"}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetGlobalAppSettings(ctx)
	if got.UpgradeHoldSeconds != -1 || got.HostName != "other" {
		t.Fatalf("整份覆盖：没带的键应回到没设过，hold=%d host=%q", got.UpgradeHoldSeconds, got.HostName)
	}
}
