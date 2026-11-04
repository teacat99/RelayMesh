package store

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 相关线索（#303 D，Q191 a；#304，Q194 b）的设置：用户给智能体发消息时，服务端在后台用这条消息的前 200 字做一次语义检索，
// 把「可能相关」的几条旧内容（时间 · 类型 · 标题 · 编号）挂在这条消息上；智能体读到这条消息时一并看到，只是线索，不是指令。
//
// 五个数，存在系统设置表里（键 search.hints.enabled / max / threshold / session_threshold / per_hour）：
//   - 开关：默认开（用户批准 Q191 a：默认开、设置里可关）；关掉后不再计算、不再附带，已经算好存下的线索也不再给智能体；
//   - 条数：每条消息最多带几条线索（默认 3，1–5）；
//   - 相似度下限：语义检索的余弦相似度达到它才算线索（默认 0.60，0.30–0.95），管文档 / 任务 / 确认项；
//   - 会话汇报类的相似度下限（#304，Q194 b）：只管「会话」这一类（智能体早先的汇报与会话轮次），默认 0.70，范围同上。
//     缘由：生产上用真实追加预演时，短而泛的状态询问只会带出标题就是工作流名、没有信息量的会话汇报（样本里 8 条，相似度都在
//     0.60–0.68），而其余几类线索（文档 / 任务 / 确认项）对题；所以会话类单独抬高，其余类仍用上面的下限，两个数各管各的、互不牵连；
//   - 每小时上限：全站每小时最多算多少次（每次都会把消息的前 200 字外发给嵌入服务，默认 30，1–600）。
//
// 没设过（或值认不出）的一项取默认值，所以从没动过的用户拿到的就是批准时说的那一套；改动立即生效，不需要重启。
// 这里只管「数字存什么、合不合法」；怎么算、怎么限流在 internal/mcp/hints.go。
const (
	searchHintsEnabledKey          = "search.hints.enabled"
	searchHintsMaxKey              = "search.hints.max"
	searchHintsThresholdKey        = "search.hints.threshold"
	searchHintsSessionThresholdKey = "search.hints.session_threshold"
	searchHintsPerHourKey          = "search.hints.per_hour"
)

// 默认值与取值范围。
const (
	DefaultHintsEnabled          = true
	DefaultHintsMax              = 3
	DefaultHintsThreshold        = 0.60
	DefaultHintsSessionThreshold = 0.70
	DefaultHintsPerHour          = 30

	MinHintsMax = 1
	MaxHintsMax = 5
	// 相似度下限的范围（两个下限共用）：太低（< 0.30）几乎什么都算「相关」，太高（> 0.95）等于只有几乎一模一样的才算。
	MinHintsThreshold = 0.30
	MaxHintsThreshold = 0.95
	MinHintsPerHour   = 1
	MaxHintsPerHour   = 600
)

var searchHintsKeys = []string{searchHintsEnabledKey, searchHintsMaxKey, searchHintsThresholdKey, searchHintsSessionThresholdKey, searchHintsPerHourKey}

// SearchHintsConfig 是相关线索五项设置的当前值。
type SearchHintsConfig struct {
	Enabled          bool    `json:"enabled"`
	Max              int     `json:"max"`
	Threshold        float64 `json:"threshold"`
	SessionThreshold float64 `json:"session_threshold"`
	PerHour          int     `json:"per_hour"`
}

// DefaultSearchHintsConfig 是没改过时的值：开 / 3 条 / 0.60（会话类 0.70）/ 每小时 30 次。
func DefaultSearchHintsConfig() SearchHintsConfig {
	return SearchHintsConfig{
		Enabled: DefaultHintsEnabled, Max: DefaultHintsMax, Threshold: DefaultHintsThreshold,
		SessionThreshold: DefaultHintsSessionThreshold, PerHour: DefaultHintsPerHour,
	}
}

// ThresholdFor 返回某一类线索要达到的相似度下限：会话汇报类用 SessionThreshold，其余类（文档 / 任务 / 确认项）用 Threshold。
// SessionThreshold 不是正数（只会出现在没经过校验、直接写出来的结构里）就当作没单独设，会话类也用 Threshold。
func (c SearchHintsConfig) ThresholdFor(kind string) float64 {
	if kind == SearchKindSession && c.SessionThreshold > 0 {
		return c.SessionThreshold
	}
	return c.Threshold
}

// QueryFloor 是向语义检索要候选时用的下限：各类下限里最低的那个，保证哪一类的下限调得再低，候选也不会在查询那一层就被截掉；
// 之后每条命中还要再按自己那一类的下限筛一次（见 internal/mcp/hints.go 的 hintsFromHits）。
func (c SearchHintsConfig) QueryFloor() float64 {
	return math.Min(c.Threshold, c.ThresholdFor(SearchKindSession))
}

// SearchHintsLimits 是各项允许的范围，设置页拿它给输入框标范围、做同样的校验。
type SearchHintsLimits struct {
	Max              SearchHintsIntRange   `json:"max"`
	Threshold        SearchHintsFloatRange `json:"threshold"`
	SessionThreshold SearchHintsFloatRange `json:"session_threshold"`
	PerHour          SearchHintsIntRange   `json:"per_hour"`
}

// SearchHintsIntRange 是整数项允许的范围（含两端）。
type SearchHintsIntRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// SearchHintsFloatRange 是相似度下限允许的范围（含两端）。
type SearchHintsFloatRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// SearchHintsBounds 返回各项的范围。
func SearchHintsBounds() SearchHintsLimits {
	return SearchHintsLimits{
		Max:              SearchHintsIntRange{Min: MinHintsMax, Max: MaxHintsMax},
		Threshold:        SearchHintsFloatRange{Min: MinHintsThreshold, Max: MaxHintsThreshold},
		SessionThreshold: SearchHintsFloatRange{Min: MinHintsThreshold, Max: MaxHintsThreshold},
		PerHour:          SearchHintsIntRange{Min: MinHintsPerHour, Max: MaxHintsPerHour},
	}
}

// roundHintThreshold 把相似度下限收成两位小数：界面上就是 0.60 这样的写法，存储与比较都按这个精度，
// 免得 0.6000000000000001 这种浮点尾巴被当成「和默认值不同」。
func roundHintThreshold(v float64) float64 { return math.Round(v*100) / 100 }

// thresholdInRange 判断一个相似度下限在不在范围内（容忍浮点尾巴）。
func thresholdInRange(v float64, r SearchHintsFloatRange) bool {
	return !math.IsNaN(v) && v >= r.Min-1e-9 && v <= r.Max+1e-9
}

// Validate 检查各个数都在范围内（开关不需要）。
func (c SearchHintsConfig) Validate() error {
	b := SearchHintsBounds()
	if c.Max < b.Max.Min || c.Max > b.Max.Max {
		return NewInvalidInputError(fmt.Sprintf("每条消息最多带的线索条数要在 %d–%d 之间（收到 %d）", b.Max.Min, b.Max.Max, c.Max))
	}
	if !thresholdInRange(c.Threshold, b.Threshold) {
		return NewInvalidInputError(fmt.Sprintf("相似度下限要在 %.2f–%.2f 之间（收到 %v）", b.Threshold.Min, b.Threshold.Max, c.Threshold))
	}
	if !thresholdInRange(c.SessionThreshold, b.SessionThreshold) {
		return NewInvalidInputError(fmt.Sprintf("会话汇报类线索的相似度下限要在 %.2f–%.2f 之间（收到 %v）", b.SessionThreshold.Min, b.SessionThreshold.Max, c.SessionThreshold))
	}
	if c.PerHour < b.PerHour.Min || c.PerHour > b.PerHour.Max {
		return NewInvalidInputError(fmt.Sprintf("每小时最多计算的次数要在 %d–%d 之间（收到 %d）", b.PerHour.Min, b.PerHour.Max, c.PerHour))
	}
	return nil
}

// SearchHintsPatch 是一次局部修改：nil 表示这一项不动。
type SearchHintsPatch struct {
	Enabled          *bool
	Max              *int
	Threshold        *float64
	SessionThreshold *float64
	PerHour          *int
}

// Empty 表示一项都没给。
func (p SearchHintsPatch) Empty() bool {
	return p.Enabled == nil && p.Max == nil && p.Threshold == nil && p.SessionThreshold == nil && p.PerHour == nil
}

// searchHintsConfigFrom 读五项设置：没设过的取默认，认不出（只可能是手改库）的也取默认，不让一个坏值把功能搞成「全开」或「全拒」。
func searchHintsConfigFrom(tx *gorm.DB) (SearchHintsConfig, error) {
	out := DefaultSearchHintsConfig()
	var rows []model.SystemSetting
	if err := tx.Where("key IN ?", searchHintsKeys).Find(&rows).Error; err != nil {
		return out, err
	}
	b := SearchHintsBounds()
	for _, r := range rows {
		v := strings.TrimSpace(r.Value)
		switch r.Key {
		case searchHintsEnabledKey:
			out.Enabled = parseSettingBool(v, out.Enabled)
		case searchHintsMaxKey:
			if n, err := strconv.Atoi(v); err == nil && n >= b.Max.Min && n <= b.Max.Max {
				out.Max = n
			}
		case searchHintsThresholdKey:
			if f, err := strconv.ParseFloat(v, 64); err == nil && thresholdInRange(f, b.Threshold) {
				out.Threshold = roundHintThreshold(f)
			}
		case searchHintsSessionThresholdKey:
			if f, err := strconv.ParseFloat(v, 64); err == nil && thresholdInRange(f, b.SessionThreshold) {
				out.SessionThreshold = roundHintThreshold(f)
			}
		case searchHintsPerHourKey:
			if n, err := strconv.Atoi(v); err == nil && n >= b.PerHour.Min && n <= b.PerHour.Max {
				out.PerHour = n
			}
		}
	}
	return out, nil
}

// SearchHintsConfig 读相关线索的五项设置。每次给智能体附线索、每次用户发消息都会读一次，五行主键查询，开销可以忽略。
func (s *Store) SearchHintsConfig(ctx context.Context) (SearchHintsConfig, error) {
	return searchHintsConfigFrom(s.db.WithContext(ctx))
}

// SetSearchHintsConfig 局部更新：先把改动合并到当前值上，再整体校验，通过了才写，一项也不会写一半。
// 返回更新后的完整值；不合法返回 InvalidInput，库里不变。
func (s *Store) SetSearchHintsConfig(ctx context.Context, p SearchHintsPatch) (SearchHintsConfig, error) {
	if p.Empty() {
		return SearchHintsConfig{}, NewInvalidInputError("没有给出要修改的设置")
	}
	var out SearchHintsConfig
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cur, err := searchHintsConfigFrom(tx)
		if err != nil {
			return err
		}
		next := cur
		type change struct{ key, value string }
		var changes []change
		if p.Enabled != nil {
			next.Enabled = *p.Enabled
			changes = append(changes, change{searchHintsEnabledKey, boolSetting(next.Enabled)})
		}
		if p.Max != nil {
			next.Max = *p.Max
			changes = append(changes, change{searchHintsMaxKey, strconv.Itoa(next.Max)})
		}
		if p.Threshold != nil {
			next.Threshold = roundHintThreshold(*p.Threshold)
			changes = append(changes, change{searchHintsThresholdKey, strconv.FormatFloat(next.Threshold, 'f', 2, 64)})
		}
		if p.SessionThreshold != nil {
			next.SessionThreshold = roundHintThreshold(*p.SessionThreshold)
			changes = append(changes, change{searchHintsSessionThresholdKey, strconv.FormatFloat(next.SessionThreshold, 'f', 2, 64)})
		}
		if p.PerHour != nil {
			next.PerHour = *p.PerHour
			changes = append(changes, change{searchHintsPerHourKey, strconv.Itoa(next.PerHour)})
		}
		if err := next.Validate(); err != nil {
			return err
		}
		for _, c := range changes {
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "key"}},
				DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
			}).Create(&model.SystemSetting{Key: c.key, Value: c.value}).Error; err != nil {
				return err
			}
		}
		out = next
		return nil
	})
	if err != nil {
		return SearchHintsConfig{}, err
	}
	return out, nil
}

// ResetSearchHintsConfig 把五项恢复成默认值（删掉存的五行，以后升级改了默认值也会跟着变）。
func (s *Store) ResetSearchHintsConfig(ctx context.Context) (SearchHintsConfig, error) {
	if err := s.db.WithContext(ctx).Where("key IN ?", searchHintsKeys).Delete(&model.SystemSetting{}).Error; err != nil {
		return SearchHintsConfig{}, err
	}
	return DefaultSearchHintsConfig(), nil
}
