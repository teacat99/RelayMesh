package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 智能体检索额度（#303 C）：MCP 的只读工具 search 每分钟最多能被调用多少次。
//
// 三个数，存在系统设置表里（键 search.agent.keyword_per_minute / semantic_per_minute / semantic_global_per_minute）：
//   - 关键词：每个令牌每分钟最多几次（只读本机索引，没有外发，默认 60）；
//   - 语义：每个令牌每分钟最多几次（每次未命中缓存的查询都会把查询词外发给嵌入服务，默认 6）；
//   - 语义合计：全体令牌共用的每分钟上限（默认 30，不能小于单个令牌的额度；语义检索自己「查询向量外发」的限速也跟着它走）。
//
// 没设过（或值认不出）的一项取默认值，所以从没改过额度的用户行为与以前完全一样；改动立即生效，不需要重启。
// 这里只管「数字存什么、合不合法」；怎么限流在 internal/mcp/search_limiter.go。
const (
	searchAgentKeywordPerMinuteKey        = "search.agent.keyword_per_minute"
	searchAgentSemanticPerMinuteKey       = "search.agent.semantic_per_minute"
	searchAgentSemanticGlobalPerMinuteKey = "search.agent.semantic_global_per_minute"
)

// 默认值与取值范围（下限都是 1：0 或负数没有意义，想彻底禁用请用「允许智能体使用…」的开关）。
const (
	DefaultAgentKeywordPerMinute        = 60
	DefaultAgentSemanticPerMinute       = 6
	DefaultAgentSemanticGlobalPerMinute = 30

	MinAgentSearchPerMinute         = 1
	MaxAgentKeywordPerMinute        = 600
	MaxAgentSemanticPerMinute       = 120
	MaxAgentSemanticGlobalPerMinute = 600
)

var agentSearchQuotaKeys = []string{
	searchAgentKeywordPerMinuteKey, searchAgentSemanticPerMinuteKey, searchAgentSemanticGlobalPerMinuteKey,
}

// AgentSearchQuota 是三个额度的当前值（次 / 分钟）。
type AgentSearchQuota struct {
	KeywordPerMinute        int `json:"keyword_per_minute"`
	SemanticPerMinute       int `json:"semantic_per_minute"`
	SemanticGlobalPerMinute int `json:"semantic_global_per_minute"`
}

// DefaultAgentSearchQuota 是没改过时的值：60 / 6 / 30。
func DefaultAgentSearchQuota() AgentSearchQuota {
	return AgentSearchQuota{
		KeywordPerMinute:        DefaultAgentKeywordPerMinute,
		SemanticPerMinute:       DefaultAgentSemanticPerMinute,
		SemanticGlobalPerMinute: DefaultAgentSemanticGlobalPerMinute,
	}
}

// AgentSearchQuotaRange 是一项额度允许的范围（含两端）。
type AgentSearchQuotaRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// AgentSearchQuotaLimits 是三项额度各自允许的范围，设置页拿它给输入框标范围、做同样的校验。
type AgentSearchQuotaLimits struct {
	KeywordPerMinute        AgentSearchQuotaRange `json:"keyword_per_minute"`
	SemanticPerMinute       AgentSearchQuotaRange `json:"semantic_per_minute"`
	SemanticGlobalPerMinute AgentSearchQuotaRange `json:"semantic_global_per_minute"`
}

// AgentSearchQuotaBounds 返回三项额度的范围。
func AgentSearchQuotaBounds() AgentSearchQuotaLimits {
	return AgentSearchQuotaLimits{
		KeywordPerMinute:        AgentSearchQuotaRange{Min: MinAgentSearchPerMinute, Max: MaxAgentKeywordPerMinute},
		SemanticPerMinute:       AgentSearchQuotaRange{Min: MinAgentSearchPerMinute, Max: MaxAgentSemanticPerMinute},
		SemanticGlobalPerMinute: AgentSearchQuotaRange{Min: MinAgentSearchPerMinute, Max: MaxAgentSemanticGlobalPerMinute},
	}
}

// Validate 检查三项都在范围内，且语义合计不小于单个令牌的额度（合计比单个令牌还少，单个令牌的额度就永远用不满）。
func (q AgentSearchQuota) Validate() error {
	check := func(name string, v int, r AgentSearchQuotaRange) error {
		if v < r.Min || v > r.Max {
			return NewInvalidInputError(fmt.Sprintf("%s要在 %d–%d 之间（收到 %d）", name, r.Min, r.Max, v))
		}
		return nil
	}
	b := AgentSearchQuotaBounds()
	if err := check("关键词检索每个令牌每分钟的次数", q.KeywordPerMinute, b.KeywordPerMinute); err != nil {
		return err
	}
	if err := check("语义检索每个令牌每分钟的次数", q.SemanticPerMinute, b.SemanticPerMinute); err != nil {
		return err
	}
	if err := check("语义检索全体令牌合计每分钟的次数", q.SemanticGlobalPerMinute, b.SemanticGlobalPerMinute); err != nil {
		return err
	}
	if q.SemanticGlobalPerMinute < q.SemanticPerMinute {
		return NewInvalidInputError(fmt.Sprintf("语义检索的全体合计（%d）不能小于每个令牌的额度（%d）：合计比单个令牌还少，单个令牌的额度就永远用不满。请先调大合计，或同时调小每个令牌的额度",
			q.SemanticGlobalPerMinute, q.SemanticPerMinute))
	}
	return nil
}

// AgentSearchQuotaPatch 是一次局部修改：nil 表示这一项不动。
type AgentSearchQuotaPatch struct {
	KeywordPerMinute        *int
	SemanticPerMinute       *int
	SemanticGlobalPerMinute *int
}

// Empty 表示一项都没给。
func (p AgentSearchQuotaPatch) Empty() bool {
	return p.KeywordPerMinute == nil && p.SemanticPerMinute == nil && p.SemanticGlobalPerMinute == nil
}

// parseQuotaSetting 解析库里存的一项额度：不是整数或越界（只可能是手改库）就取默认值，不让坏值把限流搞成「全拒」或「不限」。
func parseQuotaSetting(v string, def, max int) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < MinAgentSearchPerMinute || n > max {
		return def
	}
	return n
}

func agentSearchQuotaFrom(tx *gorm.DB) (AgentSearchQuota, error) {
	out := DefaultAgentSearchQuota()
	var rows []model.SystemSetting
	if err := tx.Where("key IN ?", agentSearchQuotaKeys).Find(&rows).Error; err != nil {
		return out, err
	}
	for _, r := range rows {
		switch r.Key {
		case searchAgentKeywordPerMinuteKey:
			out.KeywordPerMinute = parseQuotaSetting(r.Value, out.KeywordPerMinute, MaxAgentKeywordPerMinute)
		case searchAgentSemanticPerMinuteKey:
			out.SemanticPerMinute = parseQuotaSetting(r.Value, out.SemanticPerMinute, MaxAgentSemanticPerMinute)
		case searchAgentSemanticGlobalPerMinuteKey:
			out.SemanticGlobalPerMinute = parseQuotaSetting(r.Value, out.SemanticGlobalPerMinute, MaxAgentSemanticGlobalPerMinute)
		}
	}
	// 读到的几项互相矛盾（只可能是手改库）：保证合计不小于单个令牌，否则单个令牌的额度形同虚设。
	if out.SemanticGlobalPerMinute < out.SemanticPerMinute {
		out.SemanticGlobalPerMinute = out.SemanticPerMinute
	}
	return out, nil
}

// AgentSearchQuota 读三项额度；没设过（或值认不出）的那一项取默认值。search 工具每次调用都会读一次，三行主键查询，开销可以忽略。
func (s *Store) AgentSearchQuota(ctx context.Context) (AgentSearchQuota, error) {
	return agentSearchQuotaFrom(s.db.WithContext(ctx))
}

// SetAgentSearchQuota 局部更新额度：先把改动合并到当前值上，再整体校验（范围 + 合计不小于单令牌），通过了才写，一项也不会写一半。
// 返回更新后的完整值；不合法返回 InvalidInput，库里不变。
func (s *Store) SetAgentSearchQuota(ctx context.Context, p AgentSearchQuotaPatch) (AgentSearchQuota, error) {
	if p.Empty() {
		return AgentSearchQuota{}, NewInvalidInputError("没有给出要修改的额度")
	}
	var out AgentSearchQuota
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cur, err := agentSearchQuotaFrom(tx)
		if err != nil {
			return err
		}
		next := cur
		type change struct {
			key string
			v   int
		}
		var changes []change
		if p.KeywordPerMinute != nil {
			next.KeywordPerMinute = *p.KeywordPerMinute
			changes = append(changes, change{searchAgentKeywordPerMinuteKey, next.KeywordPerMinute})
		}
		if p.SemanticPerMinute != nil {
			next.SemanticPerMinute = *p.SemanticPerMinute
			changes = append(changes, change{searchAgentSemanticPerMinuteKey, next.SemanticPerMinute})
		}
		if p.SemanticGlobalPerMinute != nil {
			next.SemanticGlobalPerMinute = *p.SemanticGlobalPerMinute
			changes = append(changes, change{searchAgentSemanticGlobalPerMinuteKey, next.SemanticGlobalPerMinute})
		}
		if err := next.Validate(); err != nil {
			return err
		}
		for _, c := range changes {
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "key"}},
				DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
			}).Create(&model.SystemSetting{Key: c.key, Value: strconv.Itoa(c.v)}).Error; err != nil {
				return err
			}
		}
		out = next
		return nil
	})
	if err != nil {
		return AgentSearchQuota{}, err
	}
	return out, nil
}

// ResetAgentSearchQuota 把三项额度恢复成默认值（删掉存的三行，以后升级改了默认值也会跟着变）。
func (s *Store) ResetAgentSearchQuota(ctx context.Context) (AgentSearchQuota, error) {
	if err := s.db.WithContext(ctx).Where("key IN ?", agentSearchQuotaKeys).Delete(&model.SystemSetting{}).Error; err != nil {
		return AgentSearchQuota{}, err
	}
	return DefaultAgentSearchQuota(), nil
}
