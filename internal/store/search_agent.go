package store

import (
	"context"
	"strings"

	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 智能体检索开关（#274）：MCP 的只读工具 search 能不能替智能体做全文 / 语义检索。
//
// 两个开关彼此独立，存在系统设置表里（键 search.agent.keyword / search.agent.semantic）：
//   - 全文（keyword）：没设过时默认开——全文检索只读本机的索引，没有任何外发，智能体能读到的内容它本来就能经 project_docs / task_board 读到；
//   - 语义（semantic）：没设过时默认关——语义检索每次查询都会把查询词外发给嵌入服务（花钱），所以要用户明确放开；
//     它还要同时满足语义检索自己的总开关与「已勾选的项目」，这里只是「允许智能体用」这一层。
//
// 开关只决定「智能体能不能用」，不改变网页上的搜索，也不改变任何索引。
const (
	searchAgentKeywordKey  = "search.agent.keyword"
	searchAgentSemanticKey = "search.agent.semantic"
)

// AgentSearchAccess 是两个开关的当前值。
type AgentSearchAccess struct {
	Keyword  bool `json:"keyword"`
	Semantic bool `json:"semantic"`
}

// DefaultAgentSearchAccess 是没设过时的值：全文开、语义关。
func DefaultAgentSearchAccess() AgentSearchAccess {
	return AgentSearchAccess{Keyword: true, Semantic: false}
}

func parseSettingBool(v string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on", "yes":
		return true
	case "0", "false", "off", "no":
		return false
	}
	return def
}

// AgentSearchAccess 读开关；没设过（或值认不出）的那一项取默认值。
func (s *Store) AgentSearchAccess(ctx context.Context) (AgentSearchAccess, error) {
	out := DefaultAgentSearchAccess()
	var rows []model.SystemSetting
	if err := s.db.WithContext(ctx).Where("key IN ?", []string{searchAgentKeywordKey, searchAgentSemanticKey}).Find(&rows).Error; err != nil {
		return out, err
	}
	for _, r := range rows {
		switch r.Key {
		case searchAgentKeywordKey:
			out.Keyword = parseSettingBool(r.Value, out.Keyword)
		case searchAgentSemanticKey:
			out.Semantic = parseSettingBool(r.Value, out.Semantic)
		}
	}
	return out, nil
}

func boolSetting(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

// DocACLFact 是对一篇文档做访问判定要用到的元数据（不含正文）。
type DocACLFact struct {
	ID              uint
	WorkflowID      string
	ProjectID       uint
	ModulePath      string
	OwnerIdentityID uint
	Path            string
}

// DocACLFacts 按文档编号批量取访问判定用的元数据：search 工具在权限档位为 audit / enforce 时，对命中的文档逐条判定读权限。
// 已删除的文档取不到（调用方按「没有这条」处理，宁可不给）。
func (s *Store) DocACLFacts(ctx context.Context, ids []uint) (map[uint]DocACLFact, error) {
	out := make(map[uint]DocACLFact, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []model.ProjectDoc
	if err := s.db.WithContext(ctx).
		Select("id", "workflow_id", "project_id", "module_path", "owner_identity_id", "path").
		Where("id IN ? AND deleted_at IS NULL", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, d := range rows {
		out[d.ID] = DocACLFact{ID: d.ID, WorkflowID: d.WorkflowID, ProjectID: d.ProjectID, ModulePath: d.ModulePath, OwnerIdentityID: d.OwnerIdentityID, Path: d.Path}
	}
	return out, nil
}

// SetAgentSearchAccess 局部更新开关：nil 表示这一项不动。返回更新后的完整值。
func (s *Store) SetAgentSearchAccess(ctx context.Context, keyword, semantic *bool) (AgentSearchAccess, error) {
	save := func(key string, on bool) error {
		return s.db.WithContext(ctx).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
		}).Create(&model.SystemSetting{Key: key, Value: boolSetting(on)}).Error
	}
	if keyword != nil {
		if err := save(searchAgentKeywordKey, *keyword); err != nil {
			return AgentSearchAccess{}, err
		}
	}
	if semantic != nil {
		if err := save(searchAgentSemanticKey, *semantic); err != nil {
			return AgentSearchAccess{}, err
		}
	}
	return s.AgentSearchAccess(ctx)
}
