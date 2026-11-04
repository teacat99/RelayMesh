package store

import (
	"context"
	"errors"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 相关线索五项设置的存取与校验（#303 D；#304 加了会话汇报类的单独下限）。（intp / boolp 复用本包其它测试文件里的同名小工具。）

func hintFloatp(v float64) *float64 { return &v }

func TestSearchHintsConfigDefaults(t *testing.T) {
	st := setupTestStore(t)
	c, err := st.SearchHintsConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c != DefaultSearchHintsConfig() || !c.Enabled || c.Max != 3 || c.Threshold != 0.60 || c.SessionThreshold != 0.70 || c.PerHour != 30 {
		t.Fatalf("没设过应是 开 / 3 / 0.60 / 会话类 0.70 / 30（Q191 a 的那一套加上 Q194 b 的会话类下限；老库没有这一行也一样）：%+v", c)
	}
	b := SearchHintsBounds()
	if b.Max != (SearchHintsIntRange{1, 5}) || b.Threshold != (SearchHintsFloatRange{0.30, 0.95}) ||
		b.SessionThreshold != (SearchHintsFloatRange{0.30, 0.95}) || b.PerHour != (SearchHintsIntRange{1, 600}) {
		t.Fatalf("范围应是 1–5 / 0.30–0.95 / 会话类 0.30–0.95 / 1–600：%+v", b)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("默认值必须合法：%v", err)
	}
}

func TestSetSearchHintsConfigPartialUpdatePersists(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	c, err := st.SetSearchHintsConfig(ctx, SearchHintsPatch{Max: intp(5)})
	if err != nil || c != (SearchHintsConfig{Enabled: true, Max: 5, Threshold: 0.60, SessionThreshold: 0.70, PerHour: 30}) {
		t.Fatalf("只改条数，其它四项保持默认：%+v %v", c, err)
	}
	c, err = st.SetSearchHintsConfig(ctx, SearchHintsPatch{Enabled: boolp(false), Threshold: hintFloatp(0.72), SessionThreshold: hintFloatp(0.85), PerHour: intp(100)})
	if err != nil || c != (SearchHintsConfig{Enabled: false, Max: 5, Threshold: 0.72, SessionThreshold: 0.85, PerHour: 100}) {
		t.Fatalf("四项一起改，条数保持：%+v %v", c, err)
	}
	got, err := st.SearchHintsConfig(ctx)
	if err != nil || got != c {
		t.Fatalf("重新读得到的就是改完的值：%+v %v", got, err)
	}
	// 只改开关不需要碰数字，开回去之后数字还在
	c, err = st.SetSearchHintsConfig(ctx, SearchHintsPatch{Enabled: boolp(true)})
	if err != nil || !c.Enabled || c.Max != 5 || c.Threshold != 0.72 || c.SessionThreshold != 0.85 || c.PerHour != 100 {
		t.Fatalf("开关开回去，数字保持：%+v %v", c, err)
	}
	// 边界值合法
	for _, p := range []SearchHintsPatch{
		{Max: intp(1), Threshold: hintFloatp(0.30), SessionThreshold: hintFloatp(0.30), PerHour: intp(1)},
		{Max: intp(5), Threshold: hintFloatp(0.95), SessionThreshold: hintFloatp(0.95), PerHour: intp(600)},
	} {
		if _, err := st.SetSearchHintsConfig(ctx, p); err != nil {
			t.Fatalf("边界值应当合法：%v", err)
		}
	}
}

// 两个下限各管各的：改一个不动另一个，会话类的下限比全局低也是允许的（设置页写多少就是多少，没有「取较大者」之类的隐藏规则）。
func TestSetSearchHintsConfigSessionThresholdIsIndependent(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	c, err := st.SetSearchHintsConfig(ctx, SearchHintsPatch{SessionThreshold: hintFloatp(0.82)})
	if err != nil || c.SessionThreshold != 0.82 || c.Threshold != 0.60 {
		t.Fatalf("只改会话类下限，全局下限保持：%+v %v", c, err)
	}
	c, err = st.SetSearchHintsConfig(ctx, SearchHintsPatch{Threshold: hintFloatp(0.90)})
	if err != nil || c.Threshold != 0.90 || c.SessionThreshold != 0.82 {
		t.Fatalf("只改全局下限，会话类下限保持（不被「取较大者」悄悄抬高或压低）：%+v %v", c, err)
	}
	c, err = st.SetSearchHintsConfig(ctx, SearchHintsPatch{SessionThreshold: hintFloatp(0.40)})
	if err != nil || c.SessionThreshold != 0.40 || c.Threshold != 0.90 {
		t.Fatalf("会话类下限比全局低是允许的：%+v %v", c, err)
	}
	if got, err := st.SearchHintsConfig(ctx); err != nil || got != c {
		t.Fatalf("重新读得到的就是改完的值：%+v %v", got, err)
	}
}

// 每一类线索用哪个下限、查询层的地板是多少。
func TestSearchHintsConfigThresholdForIsPerKind(t *testing.T) {
	c := DefaultSearchHintsConfig()
	for kind, want := range map[string]float64{
		SearchKindSession: 0.70, SearchKindDoc: 0.60, SearchKindTask: 0.60, SearchKindConfirm: 0.60,
	} {
		if got := c.ThresholdFor(kind); got != want {
			t.Fatalf("%s 类的下限应是 %.2f，得到 %.2f", kind, want, got)
		}
	}
	if got := c.QueryFloor(); got != 0.60 {
		t.Fatalf("会话类比全局高时，查询层的地板是全局下限 0.60，得到 %.2f", got)
	}
	// 会话类调得比全局低：地板跟着降，候选才不会在查询那一层就被截掉
	c.SessionThreshold = 0.50
	if c.ThresholdFor(SearchKindSession) != 0.50 || c.ThresholdFor(SearchKindDoc) != 0.60 || c.QueryFloor() != 0.50 {
		t.Fatalf("会话类调低后：会话 0.50 / 文档 0.60 / 地板 0.50：%v %v %v", c.ThresholdFor(SearchKindSession), c.ThresholdFor(SearchKindDoc), c.QueryFloor())
	}
	// 没经过校验的结构（会话类下限是 0，只会出现在手写的结构里）：会话类按全局下限算，地板也是全局下限，不会变成「什么都放行」
	z := SearchHintsConfig{Enabled: true, Max: 3, Threshold: 0.60, PerHour: 30}
	if z.ThresholdFor(SearchKindSession) != 0.60 || z.QueryFloor() != 0.60 {
		t.Fatalf("会话类下限没设（0）时按全局下限算：%v %v", z.ThresholdFor(SearchKindSession), z.QueryFloor())
	}
}

func TestSetSearchHintsConfigRoundsThresholdToTwoDecimals(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	c, err := st.SetSearchHintsConfig(ctx, SearchHintsPatch{Threshold: hintFloatp(0.6000000000000001), SessionThreshold: hintFloatp(0.7000000000000001)})
	if err != nil || c.Threshold != 0.60 || c.SessionThreshold != 0.70 {
		t.Fatalf("浮点尾巴要收掉：%+v %v", c, err)
	}
	if c != DefaultSearchHintsConfig() {
		t.Fatalf("收完就和默认值一样：%+v", c)
	}
	c, err = st.SetSearchHintsConfig(ctx, SearchHintsPatch{Threshold: hintFloatp(0.456), SessionThreshold: hintFloatp(0.734)})
	if err != nil || c.Threshold != 0.46 || c.SessionThreshold != 0.73 {
		t.Fatalf("两位小数，四舍五入：%+v %v", c, err)
	}
}

func TestSetSearchHintsConfigRejectsOutOfRangeAndIsAtomic(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	bad := []SearchHintsPatch{
		{Max: intp(0)}, {Max: intp(6)}, {Max: intp(-1)},
		{Threshold: hintFloatp(0.29)}, {Threshold: hintFloatp(0.96)}, {Threshold: hintFloatp(-0.1)}, {Threshold: hintFloatp(1.5)},
		{SessionThreshold: hintFloatp(0.29)}, {SessionThreshold: hintFloatp(0.96)}, {SessionThreshold: hintFloatp(0)}, {SessionThreshold: hintFloatp(-0.7)}, {SessionThreshold: hintFloatp(1.5)},
		{PerHour: intp(0)}, {PerHour: intp(601)},
		// 一项合法 + 一项不合法：整个不写，合法的那一项也不能写进去
		{Max: intp(4), PerHour: intp(0)},
		{Enabled: boolp(false), Threshold: hintFloatp(2)},
		{Threshold: hintFloatp(0.65), SessionThreshold: hintFloatp(0.99)},
	}
	for i, p := range bad {
		_, err := st.SetSearchHintsConfig(ctx, p)
		var app *AppError
		if !errors.As(err, &app) || app.Kind != ErrInvalidInput {
			t.Fatalf("第 %d 个应当被拒绝（InvalidInput）：%v", i, err)
		}
	}
	got, err := st.SearchHintsConfig(ctx)
	if err != nil || got != DefaultSearchHintsConfig() {
		t.Fatalf("被拒绝的修改不能留下任何痕迹：%+v %v", got, err)
	}
	if _, err := st.SetSearchHintsConfig(ctx, SearchHintsPatch{}); err == nil {
		t.Fatal("什么都没给应当报错")
	}
}

func TestSearchHintsConfigIgnoresCorruptStoredValues(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	for k, v := range map[string]string{
		searchHintsEnabledKey: "maybe", searchHintsMaxKey: "99", searchHintsThresholdKey: "NaN",
		searchHintsSessionThresholdKey: "high", searchHintsPerHourKey: "abc",
	} {
		if err := st.db.Create(&model.SystemSetting{Key: k, Value: v}).Error; err != nil {
			t.Fatal(err)
		}
	}
	c, err := st.SearchHintsConfig(ctx)
	if err != nil || c != DefaultSearchHintsConfig() {
		t.Fatalf("手改库留下的坏值要退回默认，不能把功能搞成全开或全拒：%+v %v", c, err)
	}
	// 越界的阈值也退回默认
	if err := st.db.Model(&model.SystemSetting{}).Where("key = ?", searchHintsThresholdKey).Update("value", "0.05").Error; err != nil {
		t.Fatal(err)
	}
	if c, _ = st.SearchHintsConfig(ctx); c.Threshold != DefaultHintsThreshold {
		t.Fatalf("越界的阈值退回默认：%+v", c)
	}
	if err := st.db.Model(&model.SystemSetting{}).Where("key = ?", searchHintsSessionThresholdKey).Update("value", "0.99").Error; err != nil {
		t.Fatal(err)
	}
	if c, _ = st.SearchHintsConfig(ctx); c.SessionThreshold != DefaultHintsSessionThreshold {
		t.Fatalf("越界的会话类下限退回它自己的默认（0.70，不是全局的 0.60）：%+v", c)
	}
}

func TestResetSearchHintsConfig(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	if _, err := st.SetSearchHintsConfig(ctx, SearchHintsPatch{Enabled: boolp(false), Max: intp(2), Threshold: hintFloatp(0.8), SessionThreshold: hintFloatp(0.9), PerHour: intp(5)}); err != nil {
		t.Fatal(err)
	}
	c, err := st.ResetSearchHintsConfig(ctx)
	if err != nil || c != DefaultSearchHintsConfig() {
		t.Fatalf("恢复默认：%+v %v", c, err)
	}
	var n int64
	st.db.Model(&model.SystemSetting{}).Where("key IN ?", searchHintsKeys).Count(&n)
	if n != 0 {
		t.Fatalf("恢复默认应当把存的五行删掉（以后默认值升级会跟着变）：剩 %d 行", n)
	}
	if got, _ := st.SearchHintsConfig(ctx); got != DefaultSearchHintsConfig() {
		t.Fatalf("读回应当是默认值：%+v", got)
	}
}
