package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「记录与保留」里可以在界面上改的三项（#363 第一步）：保留天数两项与加密开关，都是可空的——
// nil 表示没设置过、沿用环境变量 / 内置默认；非 nil 是界面上显式设置的值。

func TestTerminalPrefsRetentionFieldsDefaultToUnsetAndRoundTrip(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	got, err := st.GetTerminalPrefs(ctx)
	if err != nil || got.RecordDays != nil || got.RunDays != nil || got.RecordEncrypt != nil {
		t.Fatalf("从未设置时三项都应是 nil（沿用环境变量 / 默认）: %+v err=%v", got, err)
	}

	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		p.RecordDays, p.RunDays, p.RecordEncrypt = IntPtr(14), IntPtr(7), BoolPtr(true)
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalPrefs(ctx)
	if got.RecordDays == nil || *got.RecordDays != 14 || got.RunDays == nil || *got.RunDays != 7 || got.RecordEncrypt == nil || !*got.RecordEncrypt {
		t.Fatalf("应读回设置的值: %+v", got)
	}

	// 0 是合法的显式值：终端记录「不额外限制」；加密 false 是显式关闭（与 nil 不同：nil 沿用环境变量）。
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.RecordDays, p.RecordEncrypt = IntPtr(0), BoolPtr(false) }); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalPrefs(ctx)
	if got.RecordDays == nil || *got.RecordDays != 0 || got.RecordEncrypt == nil || *got.RecordEncrypt {
		t.Fatalf("显式的 0 / false 必须与「未设置」区分开: %+v", got)
	}

	// 改回 nil = 恢复默认；别的项不受影响。
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.RecordDays, p.RecordEncrypt = nil, nil }); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalPrefs(ctx)
	if got.RecordDays != nil || got.RecordEncrypt != nil || got.RunDays == nil || *got.RunDays != 7 {
		t.Fatalf("恢复默认只影响被恢复的项: %+v", got)
	}
}

func TestTerminalPrefsRetentionFieldsDoNotDisturbOtherPrefsAndViceVersa(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.FixedCols, p.RecordMaxLines = 120, 20000 }); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.RecordDays = IntPtr(30) }); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetTerminalPrefs(ctx)
	if got.FixedCols != 120 || got.RecordMaxLines != 20000 || got.RecordDays == nil || *got.RecordDays != 30 {
		t.Fatalf("两类设置互不覆盖: %+v", got)
	}
	// 自动升级总闸（另一个设置项）改动时也不能把这三项冲掉。
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.AgentAutoUpgrade = true }); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalPrefs(ctx)
	if !got.AgentAutoUpgrade || got.RecordDays == nil || *got.RecordDays != 30 {
		t.Fatalf("改总闸不应冲掉保留天数: %+v", got)
	}
}

func TestTerminalPrefsRetentionValidation(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.RecordDays, p.RunDays = IntPtr(30), IntPtr(10) }); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*TerminalPrefs){
		"终端记录天数为负":       func(p *TerminalPrefs) { p.RecordDays = IntPtr(-1) },
		"终端记录天数超过上限":     func(p *TerminalPrefs) { p.RecordDays = IntPtr(MaxRecordDays + 1) },
		"运行记录天数为 0":      func(p *TerminalPrefs) { p.RunDays = IntPtr(0) },
		"运行记录天数为负":       func(p *TerminalPrefs) { p.RunDays = IntPtr(-5) },
		"运行记录天数超过上限":     func(p *TerminalPrefs) { p.RunDays = IntPtr(MaxRunDays + 1) },
		"一个合法一个不合法也整体拒绝": func(p *TerminalPrefs) { p.RecordDays, p.RunDays = IntPtr(5), IntPtr(0) },
	}
	for name, mut := range bad {
		if _, err := st.UpdateTerminalPrefs(ctx, mut); !errors.Is(err, ErrInvalidTerminalPrefs) {
			t.Fatalf("%s 应被拒绝，得到 %v", name, err)
		}
	}
	got, _ := st.GetTerminalPrefs(ctx)
	if got.RecordDays == nil || *got.RecordDays != 30 || got.RunDays == nil || *got.RunDays != 10 {
		t.Fatalf("被拒绝的修改不应改动已保存的值: %+v", got)
	}
	for _, v := range []int{0, MinRecordDays, MaxRecordDays} {
		if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.RecordDays = IntPtr(v) }); err != nil {
			t.Fatalf("终端记录天数 %d 应合法: %v", v, err)
		}
	}
	for _, v := range []int{MinRunDays, DefaultRunDays, MaxRunDays} {
		if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.RunDays = IntPtr(v) }); err != nil {
			t.Fatalf("运行记录天数 %d 应合法: %v", v, err)
		}
	}
}

func TestDecodeTerminalPrefsDropsOutOfRangeRetentionToUnset(t *testing.T) {
	cases := map[string]struct {
		raw                         string
		wantRecordDays, wantRunDays *int
	}{
		"合法值原样保留":    {`{"record_days":14,"run_days":7}`, IntPtr(14), IntPtr(7)},
		"0 对终端记录合法":  {`{"record_days":0}`, IntPtr(0), nil},
		"终端记录越界归未设置": {`{"record_days":99999,"run_days":7}`, nil, IntPtr(7)},
		"运行记录 0 越界":  {`{"record_days":3,"run_days":0}`, IntPtr(3), nil},
		"运行记录为负":     {`{"run_days":-1}`, nil, nil},
		"旧库没有这些字段":   {`{"fixed_cols":0,"record_max_lines":0,"agent_auto_upgrade":false}`, nil, nil},
		"损坏的 JSON":   {`{not json`, nil, nil},
	}
	eq := func(a, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
	for name, c := range cases {
		got := decodeTerminalPrefs(c.raw)
		if !eq(got.RecordDays, c.wantRecordDays) || !eq(got.RunDays, c.wantRunDays) {
			t.Errorf("%s: RecordDays=%v RunDays=%v", name, got.RecordDays, got.RunDays)
		}
	}
}

func TestDecodeTerminalPrefsKeepsEncryptOverrideAndIgnoresUnknownFields(t *testing.T) {
	on := decodeTerminalPrefs(`{"record_encrypt":true,"some_future_field":123}`)
	if on.RecordEncrypt == nil || !*on.RecordEncrypt {
		t.Fatalf("显式开启应保留: %+v", on)
	}
	off := decodeTerminalPrefs(`{"record_encrypt":false}`)
	if off.RecordEncrypt == nil || *off.RecordEncrypt {
		t.Fatalf("显式关闭应保留（不能被当成未设置）: %+v", off)
	}
	if none := decodeTerminalPrefs(`{}`); none.RecordEncrypt != nil {
		t.Fatalf("没写就是未设置: %+v", none)
	}
}

// 新版本写下的偏好，旧版本（没有这三个字段）读到时会忽略它们——回滚后退回环境变量默认，不会读坏别的项。
// 这里用只认旧字段的结构体模拟旧版本的解码。
func TestRetentionFieldsAreIgnoredByAnOlderReader(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) {
		p.FixedCols, p.RecordMaxLines = 100, 30000
		p.RecordDays, p.RunDays, p.RecordEncrypt = IntPtr(5), IntPtr(9), BoolPtr(true)
	}); err != nil {
		t.Fatal(err)
	}
	var rec model.SystemSetting
	if err := st.db.WithContext(ctx).Where("key = ?", TerminalPrefsKey).First(&rec).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal(err)
	}
	type olderPrefs struct {
		FixedCols        int  `json:"fixed_cols"`
		RecordMaxLines   int  `json:"record_max_lines"`
		AgentAutoUpgrade bool `json:"agent_auto_upgrade"`
	}
	var old olderPrefs
	if err := json.Unmarshal([]byte(rec.Value), &old); err != nil {
		t.Fatalf("旧版本读新写下的值不应出错: %v", err)
	}
	if old.FixedCols != 100 || old.RecordMaxLines != 30000 {
		t.Fatalf("旧字段应原样可读: %+v", old)
	}
}

// 保留天数没有设置过的旧库，升级后读到的偏好与此前逐字节等价（omitempty：不写出这三个键）。
func TestUnsetRetentionFieldsAreNotWrittenToTheDatabase(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.UpdateTerminalPrefs(ctx, func(p *TerminalPrefs) { p.FixedCols = 100 }); err != nil {
		t.Fatal(err)
	}
	var rec model.SystemSetting
	if err := st.db.WithContext(ctx).Where("key = ?", TerminalPrefsKey).First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"record_days", "run_days", "record_encrypt"} {
		if strings.Contains(rec.Value, key) {
			t.Fatalf("没设置过的 %s 不应写进库里: %s", key, rec.Value)
		}
	}
}
