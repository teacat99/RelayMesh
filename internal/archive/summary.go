package archive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Marshal 是清单写进压缩包（manifest.json）的字节：固定缩进、末尾换行；map 的键有序，所以同一份清单总是得到同样的字节。
func (m *Manifest) Marshal() ([]byte, error) {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// SHA256 是 manifest.json 的 SHA-256（十六进制）。清单里有每个数据文件的校验和，所以这一个值就能证明整个包没有被改过；
// 定时备份的脚本把它与下载完成后自己算的值核对即可。
func (m *Manifest) SHA256() (string, error) {
	raw, err := m.Marshal()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// GroupSummary 是 Summary 里的一个群：id 与水位（last_seq）是续导要用的，messages 是这次会导出的消息数（见 Summary 的说明）。
type GroupSummary struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	LastSeq int64  `json:"last_seq"`
	// Messages = last_seq - after_seq：群消息的 seq 是连续的（含系统行），所以它就是这次会写出的条数；读不到的极端情况下以导出后清单里的 counts 为准。
	Messages int64 `json:"messages"`
	Members  int   `json:"members"`
}

// Summary 是一次导出「会包含什么」的只读预览：不写任何文件、不读正文，只数条数、取水位。
// 数字是此刻的快照——真正导出时水位以那一刻为准，写进清单。
type Summary struct {
	Format        string          `json:"format"`
	FormatVersion int             `json:"format_version"`
	Project       SummaryProject  `json:"project"`
	Include       []string        `json:"include"`
	Scope         ManifestScope   `json:"scope"`
	Counts        Counts          `json:"counts"`
	Watermark     Watermark       `json:"watermark"`
	Groups        []GroupSummary  `json:"groups"`
	Excluded      []string        `json:"excluded"`
	Workflows     []WorkflowBrief `json:"workflows"`
}

// SummaryProject 是预览里的项目（只有身份，不带登记的目录）。
type SummaryProject struct {
	ID   uint   `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// WorkflowBrief 是预览里的一个工作流：编号、标题与会话轮数（会话文件的条数）。
type WorkflowBrief struct {
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Rounds int    `json:"rounds"`
}

// Summary 只读地描述这次导出：包含的类别、各类记录的条数、各群的水位。它读的数据比真正导出少得多
// （群消息与会话只数条数，文档只数篇数），能放心地反复调用。
func (p *Plan) Summary(ctx context.Context) (*Summary, error) {
	s := &Summary{
		Format: FormatName, FormatVersion: FormatVersion,
		Project:   SummaryProject{ID: p.project.ID, Slug: p.project.Slug, Name: p.project.Name},
		Include:   EffectiveInclude(p.includeList),
		Scope:     ManifestScope{AfterSeq: p.opts.AfterSeq, Groups: []string{}, Include: append([]string(nil), p.includeList...)},
		Watermark: Watermark{GroupLastSeq: map[string]int64{}},
		Groups:    []GroupSummary{},
		Workflows: make([]WorkflowBrief, 0, len(p.workflows)),
		Excluded:  p.excludedNotes(),
	}
	for _, id := range p.opts.Groups {
		if id = strings.TrimSpace(id); id != "" {
			s.Scope.Groups = append(s.Scope.Groups, id)
		}
	}
	sort.Strings(s.Scope.Groups)
	s.Scope.Groups = dedupSorted(s.Scope.Groups)

	s.Counts.Workflows = len(p.workflows)
	for _, w := range p.workflows {
		s.Workflows = append(s.Workflows, WorkflowBrief{ID: w.ID, Title: w.Title, Rounds: w.Rounds})
	}

	if p.has(IncludeGroups) {
		s.Counts.Groups = len(p.groups)
		for _, g := range p.groups {
			last := p.lastSeq[g.ID]
			msgs := last - p.opts.AfterSeq
			if msgs < 0 {
				msgs = 0
			}
			s.Groups = append(s.Groups, GroupSummary{ID: g.ID, Title: g.Title, LastSeq: last, Messages: msgs, Members: len(g.Members)})
			s.Counts.GroupMessages += int(msgs)
			s.Watermark.GroupLastSeq[g.ID] = last
		}
	}
	if p.has(IncludeTasks) {
		set, err := p.src.Tasks(ctx)
		if err != nil {
			return nil, err
		}
		if set != nil {
			s.Counts.Tasks, s.Counts.TaskModules = len(set.Items), len(set.Modules)
			for _, it := range set.Items {
				if it.ID > s.Watermark.TaskMaxID {
					s.Watermark.TaskMaxID = it.ID
				}
			}
		}
	}
	if p.has(IncludeConfirms) {
		items, err := p.src.Confirms(ctx)
		if err != nil {
			return nil, err
		}
		s.Counts.Confirms = len(items)
		for _, it := range items {
			if it.ID > s.Watermark.ConfirmMaxID {
				s.Watermark.ConfirmMaxID = it.ID
			}
		}
	}
	if p.has(IncludeInbox) {
		s.Counts.Inbox = len(p.inboxIDs)
		if n := len(p.inboxIDs); n > 0 {
			s.Watermark.InboxMaxID = p.inboxIDs[n-1]
		}
	}
	if p.has(IncludeSessions) {
		for _, w := range p.workflows {
			if _, ok := p.sessionFiles[w.ID]; ok {
				s.Counts.Sessions += w.Rounds
			}
		}
		s.Watermark.SessionsMaxRowID = p.sessionsMax
	}
	if p.has(IncludeDocs) && p.opts.DocsCount != nil {
		n, err := p.opts.DocsCount(ctx)
		if err != nil {
			return nil, fmt.Errorf("archive: 数文档失败：%w", err)
		}
		s.Counts.Docs = n
	}
	return s, nil
}
