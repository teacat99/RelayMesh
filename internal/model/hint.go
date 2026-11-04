package model

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

// Hint 是挂在一条用户消息上的一条「相关线索」（#303 D，Q191 a）：用户给智能体发消息时，服务端在后台按这条消息的含义
// 做一次语义检索，把可能相关的旧内容（文档 / 任务 / 确认项 / 会话轮次）记成线索存在这条消息上。
// 智能体读到这条消息时一并看到「时间 · 类型 · 标题 · 编号」，需要时再自己用 search / project_docs 去看全文；
// 线索只是线索，不是指令，也不会展开正文。
//
// 一条线索只记「它指向什么」，不记内容：标题是写入时已经净化过的单行短文本（见 internal/mcp/hints.go），正文永远不进这里。
type Hint struct {
	Kind string `json:"kind"` // doc / task / confirm / session（与 search 的 kinds 同名）
	// Ref 是给人和智能体看的引用，写成能直接拿去用的样子：d12 / #274 / Q151 / sess-xxxxxxxx。
	Ref string `json:"ref"`
	// RawRef 是命中在库里的引用（文档 / 任务 / 确认项的主键，会话的编号）：投递给智能体时按它再判一次读权限，也用来去重。
	RawRef string `json:"raw_ref"`
	// WorkflowID 是命中所属的工作流：项目权限（ACL）判定要用；文档以库里的归属为准，这里只是兜底。
	WorkflowID string `json:"workflow_id,omitempty"`
	Title      string `json:"title"`
	// At 是命中内容最近一次更新的时间（不是线索算出来的时间）。
	At time.Time `json:"at"`
	// Score 是语义相似度（余弦，0–1，保留 3 位）。
	Score float64 `json:"score"`
}

// Key 是去重用的键：同一类型下同一个库内引用只算一条。
func (h Hint) Key() string { return h.Kind + "\x00" + h.RawRef }

// Hints 是一条消息上的线索列表，按相似度从高到低排列。存成 JSON 文本列；没有线索时存 NULL（不是 "[]"），
// 绝大多数消息都没有线索，不为它们多占行空间；读出来是 nil，接口里不输出这个字段。
type Hints []Hint

func (h Hints) Value() (driver.Value, error) {
	if len(h) == 0 {
		return nil, nil
	}
	return json.Marshal(h)
}

func (h *Hints) Scan(value interface{}) error {
	if value == nil {
		*h = nil
		return nil
	}
	var raw []byte
	switch v := value.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return errors.New("Hints: 期望 []byte 或 string")
	}
	if len(raw) == 0 {
		*h = nil
		return nil
	}
	var out Hints
	if err := json.Unmarshal(raw, &out); err != nil {
		// 手改库留下的坏值：当作没有线索，不让整行读不出来
		*h = nil
		return nil
	}
	if len(out) == 0 {
		out = nil
	}
	*h = out
	return nil
}

// MergeHints 把几组线索并成一组：同一条（类型 + 库内引用）只留相似度高的那份，按相似度从高到低排，最多留 max 条（max ≤ 0 不限）。
// 不改入参；结果为空时返回 nil。
func MergeHints(max int, groups ...Hints) Hints {
	best := map[string]Hint{}
	var order []string
	for _, g := range groups {
		for _, h := range g {
			k := h.Key()
			cur, ok := best[k]
			if !ok {
				order = append(order, k)
				best[k] = h
				continue
			}
			if h.Score > cur.Score {
				best[k] = h
			}
		}
	}
	if len(order) == 0 {
		return nil
	}
	out := make(Hints, 0, len(order))
	for _, k := range order {
		out = append(out, best[k])
	}
	// 稳定排序：分数相同保持先来后到的顺序
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out
}
