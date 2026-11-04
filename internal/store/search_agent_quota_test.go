package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 智能体检索额度的存取与校验（#303 C）。（intp / boolp 复用本包其它测试文件里的同名小工具。）

func TestAgentSearchQuotaDefaults(t *testing.T) {
	st := setupTestStore(t)
	q, err := st.AgentSearchQuota(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if q != DefaultAgentSearchQuota() || q.KeywordPerMinute != 60 || q.SemanticPerMinute != 6 || q.SemanticGlobalPerMinute != 30 {
		t.Fatalf("没设过应是 60 / 6 / 30（与出厂行为一致）：%+v", q)
	}
	b := AgentSearchQuotaBounds()
	if b.KeywordPerMinute != (AgentSearchQuotaRange{1, 600}) || b.SemanticPerMinute != (AgentSearchQuotaRange{1, 120}) || b.SemanticGlobalPerMinute != (AgentSearchQuotaRange{1, 600}) {
		t.Fatalf("范围应是 1–600 / 1–120 / 1–600：%+v", b)
	}
	if err := q.Validate(); err != nil {
		t.Fatalf("默认值必须合法：%v", err)
	}
}

func TestSetAgentSearchQuotaPartialUpdatePersists(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()

	q, err := st.SetAgentSearchQuota(ctx, AgentSearchQuotaPatch{KeywordPerMinute: intp(120)})
	if err != nil || q.KeywordPerMinute != 120 || q.SemanticPerMinute != 6 || q.SemanticGlobalPerMinute != 30 {
		t.Fatalf("只改全文，其它两项保持默认：%+v %v", q, err)
	}
	q, err = st.SetAgentSearchQuota(ctx, AgentSearchQuotaPatch{SemanticGlobalPerMinute: intp(90), SemanticPerMinute: intp(40)})
	if err != nil || q != (AgentSearchQuota{KeywordPerMinute: 120, SemanticPerMinute: 40, SemanticGlobalPerMinute: 90}) {
		t.Fatalf("语义两项一起改，全文保持：%+v %v", q, err)
	}
	// 持久化：重新读得到的就是改完的值
	got, err := st.AgentSearchQuota(ctx)
	if err != nil || got != q {
		t.Fatalf("读回应与刚改的一致：%+v %v", got, err)
	}
	// 边界值合法：下限 1，上限 600 / 120 / 600，且合计 == 单令牌也允许
	for _, p := range []AgentSearchQuotaPatch{
		{KeywordPerMinute: intp(1), SemanticPerMinute: intp(1), SemanticGlobalPerMinute: intp(1)},
		{KeywordPerMinute: intp(600), SemanticPerMinute: intp(120), SemanticGlobalPerMinute: intp(600)},
		{SemanticPerMinute: intp(120), SemanticGlobalPerMinute: intp(120)},
	} {
		if _, err := st.SetAgentSearchQuota(ctx, p); err != nil {
			t.Fatalf("边界值应合法：%v", err)
		}
	}
}

func TestSetAgentSearchQuotaRejectsInvalidAndWritesNothing(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	if _, err := st.SetAgentSearchQuota(ctx, AgentSearchQuotaPatch{KeywordPerMinute: intp(100)}); err != nil {
		t.Fatal(err)
	}
	before, _ := st.AgentSearchQuota(ctx)

	cases := []struct {
		name string
		p    AgentSearchQuotaPatch
		want string
	}{
		{"全文为 0", AgentSearchQuotaPatch{KeywordPerMinute: intp(0)}, "关键词"},
		{"全文为负", AgentSearchQuotaPatch{KeywordPerMinute: intp(-3)}, "关键词"},
		{"全文超上限", AgentSearchQuotaPatch{KeywordPerMinute: intp(601)}, "1–600"},
		{"语义单令牌为 0", AgentSearchQuotaPatch{SemanticPerMinute: intp(0)}, "每个令牌"},
		{"语义单令牌超上限", AgentSearchQuotaPatch{SemanticPerMinute: intp(121), SemanticGlobalPerMinute: intp(600)}, "1–120"},
		{"语义合计为 0", AgentSearchQuotaPatch{SemanticGlobalPerMinute: intp(0)}, "合计"},
		{"语义合计超上限", AgentSearchQuotaPatch{SemanticGlobalPerMinute: intp(601)}, "1–600"},
		{"合计小于单令牌（只改单令牌，合计还是 30）", AgentSearchQuotaPatch{SemanticPerMinute: intp(50)}, "不能小于"},
		{"合计小于单令牌（只改合计）", AgentSearchQuotaPatch{SemanticGlobalPerMinute: intp(5)}, "不能小于"},
		{"一项合法一项不合法：整体不写", AgentSearchQuotaPatch{KeywordPerMinute: intp(300), SemanticPerMinute: intp(50)}, "不能小于"},
		{"什么都没给", AgentSearchQuotaPatch{}, "没有给出"},
	}
	for _, c := range cases {
		_, err := st.SetAgentSearchQuota(ctx, c.p)
		var ae *AppError
		if err == nil || !errors.As(err, &ae) || ae.Kind != ErrInvalidInput || !strings.Contains(ae.Message, c.want) {
			t.Errorf("%s：应是含 %q 的 InvalidInput 错误：%v", c.name, c.want, err)
		}
		if got, _ := st.AgentSearchQuota(ctx); got != before {
			t.Fatalf("%s：失败后库里不该有任何变化：%+v → %+v", c.name, before, got)
		}
	}
}

func TestResetAgentSearchQuotaRestoresDefaults(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	if _, err := st.SetAgentSearchQuota(ctx, AgentSearchQuotaPatch{KeywordPerMinute: intp(200), SemanticPerMinute: intp(20), SemanticGlobalPerMinute: intp(100)}); err != nil {
		t.Fatal(err)
	}
	q, err := st.ResetAgentSearchQuota(ctx)
	if err != nil || q != DefaultAgentSearchQuota() {
		t.Fatalf("重置应返回默认值：%+v %v", q, err)
	}
	if got, _ := st.AgentSearchQuota(ctx); got != DefaultAgentSearchQuota() {
		t.Fatalf("重置后读到的应是默认值：%+v", got)
	}
	// 存的三行都删掉了（以后默认值变了会跟着变），也没误删别的设置
	var n int64
	st.db.Model(&model.SystemSetting{}).Where("key IN ?", agentSearchQuotaKeys).Count(&n)
	if n != 0 {
		t.Fatalf("重置后不该还有额度的存档行：%d", n)
	}
	if _, err := st.SetAgentSearchAccess(ctx, nil, boolp(true)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResetAgentSearchQuota(ctx); err != nil {
		t.Fatal(err)
	}
	if acc, _ := st.AgentSearchAccess(ctx); !acc.Semantic {
		t.Fatalf("重置额度不该动「允许智能体使用…」的开关")
	}
}

// 库里的值被手改坏（不是整数 / 越界 / 合计小于单令牌）时，读取不报错，坏项取默认值，不让限流变成「全拒」或「不限」。
func TestAgentSearchQuotaReadsCorruptValuesLeniently(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	put := func(key, value string) {
		t.Helper()
		if err := st.db.Create(&model.SystemSetting{Key: key, Value: value}).Error; err != nil {
			t.Fatal(err)
		}
	}
	put(searchAgentKeywordPerMinuteKey, "abc")
	put(searchAgentSemanticPerMinuteKey, "0")
	put(searchAgentSemanticGlobalPerMinuteKey, "99999")
	q, err := st.AgentSearchQuota(ctx)
	if err != nil || q != DefaultAgentSearchQuota() {
		t.Fatalf("三项都是坏值应全取默认：%+v %v", q, err)
	}

	// 合计小于单令牌：合计被抬到单令牌的值
	if err := st.db.Model(&model.SystemSetting{}).Where("key = ?", searchAgentSemanticPerMinuteKey).Update("value", " 50 ").Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Model(&model.SystemSetting{}).Where("key = ?", searchAgentSemanticGlobalPerMinuteKey).Update("value", "10").Error; err != nil {
		t.Fatal(err)
	}
	q, _ = st.AgentSearchQuota(ctx)
	if q.SemanticPerMinute != 50 || q.SemanticGlobalPerMinute != 50 || q.KeywordPerMinute != 60 {
		t.Fatalf("矛盾的值：合计应被抬到单令牌的 50（带空格的数字也能解析）：%+v", q)
	}
}
