package store

import (
	"context"
	"sort"
	"time"
)

// 项目页「任务」页签用的任务板清单（#291，Q171 = b）。
//
// 项目页要给出「这个项目的任务」。任务归「板」（board.go），而项目的成员工作流并不都在项目板上：
// 先有任务、后来才把目录归进项目的工作流，粘性规则让它们的任务一直留在各自的独立板上（换板只能经显式合并）。
// 所以「这个项目的任务」不是一张板，而是：项目自己的板，加上成员工作流还钉着的那些独立板（极少数情形是别的项目的板）。
// 这里把它们列出来，并给每张板一个「代表工作流」——任务接口传的是工作流编号、由服务端解析到板——页面据此切板、复用任务清单。
// 只读：不合并板，不写库。

const (
	// ProjectBoardKindProject 是项目板（"p<项目编号>"），ProjectBoardKindStandalone 是工作流的独立板（"w:<工作流编号>"）。
	ProjectBoardKindProject    = "project"
	ProjectBoardKindStandalone = "standalone"
)

// maxAnchorProbe 是给「还没有任何任务的项目板」找代表工作流时最多试几个成员（每试一个要查几次库）。
const maxAnchorProbe = 60

// ProjectBoardView 是项目相关的一张任务板。
type ProjectBoardView struct {
	BoardKey string `json:"board_key"`
	// Kind 是 ProjectBoardKindProject / ProjectBoardKindStandalone。
	Kind string `json:"kind"`
	// Own 为真：这是这个项目自己的项目板。
	Own bool `json:"own"`
	// ProjectID / ProjectName：项目板才有；别的项目的板（成员工作流从那边带来的任务）带项目名，页面据此起名。
	ProjectID   uint   `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	// WorkflowID 是代表这张板的工作流（任务接口按它解析到板）；项目板还没有任何任务、成员又都不在这张板上时为空。
	WorkflowID string `json:"workflow_id"`
	// Members 是项目成员里「有任务、且任务在这张板上」的工作流。
	Members []string `json:"workflows"`
	// 下面几个数是整张板的（口径同任务清单的概况）。
	Total      int       `json:"total"`
	Active     int       `json:"active"`
	Doing      int       `json:"doing"`
	Review     int       `json:"review"`
	UserReview int       `json:"user_review"` // 评审中（球在用户手里，#325）
	UpdatedAt  time.Time `json:"updated_at"`
}

// ProjectBoardList 是 ProjectBoardsOf 的结果。
type ProjectBoardList struct {
	// Boards：项目自己的板排第一（即使还没有任务——空项目也能在页面里建第一条任务），其余按最近有动静排。
	Boards []ProjectBoardView `json:"boards"`
	// DefaultBoard 是页面默认打开的板：项目板有任务（或别的板都没有任务）就是项目板，否则是最近有动静的那张有任务的板。
	DefaultBoard string `json:"default_board"`
}

// ProjectBoardsOf 列出项目相关的任务板：项目自己的板 + 项目成员工作流名下任务所在的其它板。
func (s *Store) ProjectBoardsOf(ctx context.Context, projectID uint) (*ProjectBoardList, error) {
	members, err := s.ProjectWorkflowIDs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	memberSet := make(map[string]bool, len(members))
	for _, wf := range members {
		memberSet[wf] = true
	}
	stats, err := s.ListWorkItemWorkflows(ctx)
	if err != nil {
		return nil, err
	}

	own := ProjectBoardKey(projectID)
	byKey := map[string]*ProjectBoardView{
		own: {BoardKey: own, Kind: ProjectBoardKindProject, Own: true, ProjectID: projectID, Members: []string{}},
	}
	counted := map[string]bool{} // 已经取过数字的板：同一张板每个成员一条、数字相同，只取一次
	others := make([]string, 0)
	for _, st := range stats {
		isOwn := st.BoardKey == own
		if !isOwn && !memberSet[st.WorkflowID] {
			continue // 与这个项目无关的板
		}
		b := byKey[st.BoardKey]
		if b == nil {
			b = &ProjectBoardView{BoardKey: st.BoardKey, Members: []string{}}
			if pid, _, ok := ParseBoardKey(st.BoardKey); ok && pid != 0 {
				b.Kind, b.ProjectID = ProjectBoardKindProject, pid
			} else {
				b.Kind = ProjectBoardKindStandalone
			}
			byKey[st.BoardKey] = b
			others = append(others, st.BoardKey)
		}
		if !counted[st.BoardKey] {
			counted[st.BoardKey] = true
			b.Total, b.Active, b.Doing, b.Review, b.UserReview, b.UpdatedAt = st.Total, st.Active, st.Doing, st.Review, st.UserReview, st.UpdatedAt
		}
		// 代表工作流优先取项目成员（页面里以项目为单位，成员更贴切）；板上没有成员时取第一个有任务的工作流。
		if b.WorkflowID == "" || (memberSet[st.WorkflowID] && !memberSet[b.WorkflowID]) {
			b.WorkflowID = st.WorkflowID
		}
		if memberSet[st.WorkflowID] {
			b.Members = append(b.Members, st.WorkflowID)
		}
	}

	// 项目板还没有任何任务：找一个按目录会落在项目板上的成员当代表，页面里才建得出第一条任务。
	if ob := byKey[own]; ob.WorkflowID == "" {
		ob.WorkflowID = s.projectBoardAnchor(ctx, own, members)
	}

	// 别的项目的板：带上项目名，页面给它起名用。
	for _, k := range others {
		b := byKey[k]
		if b.Kind != ProjectBoardKindProject || b.ProjectID == 0 {
			continue
		}
		if p, err := s.GetProject(ctx, b.ProjectID); err == nil && p != nil {
			b.ProjectName = p.Name
		}
	}

	sort.SliceStable(others, func(i, j int) bool {
		a, b := byKey[others[i]], byKey[others[j]]
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.BoardKey < b.BoardKey
	})
	out := &ProjectBoardList{Boards: make([]ProjectBoardView, 0, 1+len(others)), DefaultBoard: own}
	out.Boards = append(out.Boards, *byKey[own])
	for _, k := range others {
		out.Boards = append(out.Boards, *byKey[k])
	}
	if byKey[own].Total == 0 {
		// 项目板还是空的：有别的板有任务，就默认看最近有动静的那张，免得打开「任务」页签是一片空白而任务其实在旁边的板上
		for _, k := range others {
			if byKey[k].Total > 0 {
				out.DefaultBoard = k
				break
			}
		}
	}
	return out, nil
}

// projectBoardAnchor 在项目成员里找一个现在解析到 key 这张板的工作流（按编号顺序，最多试 maxAnchorProbe 个）；找不到返回空串。
func (s *Store) projectBoardAnchor(ctx context.Context, key string, members []string) string {
	for i, wf := range members {
		if i >= maxAnchorProbe {
			break
		}
		if k, err := s.BoardKeyOf(ctx, wf); err == nil && k == key {
			return wf
		}
	}
	return ""
}
