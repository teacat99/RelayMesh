package store

import (
	"context"
	"database/sql"
	"sort"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 任务队列视图（#378）的查库部分：规划顺序、给列表套队列位置、回执里的「下一个」。
// 排序与分段的规则本身只在 model.BuildWorkQueue 一份，这里只负责把它需要的输入查齐。

// workQueueNextScan 是算回执「下一个」时最多扫多少条待办（按编号从小到大）：名下待办远多于这个数的工作流不存在，
// 真遇到了也只是在最早的这些里挑，不会拖慢回执。是变量只为了让测试能把它调小来验证「只在最早的里面挑」。
var workQueueNextScan = 500

// workModuleOrders 返回「模块 / 功能编号 → 规划顺序」：每张板按规划树的先序（模块、它的各功能、下一个模块……）从 0 编号，
// 与任务页「按规划」的分组顺序一致。模块编号全局唯一，所以几张板的结果装在一个 map 里互不干扰；没有归类的任务不在表里。
func (s *Store) workModuleOrders(ctx context.Context, boardKeys []string) (map[uint]int, error) {
	out := map[uint]int{}
	for _, bk := range boardKeys {
		if bk == "" {
			continue
		}
		f, err := loadModuleForest(s.db.WithContext(ctx), bk)
		if err != nil {
			return nil, err
		}
		for i, m := range f.flat() {
			out[m.ID] = i
		}
	}
	return out, nil
}

// boardKeysOfItems 返回这些任务所在的板（去重、排序，空板号略过）。
func boardKeysOfItems(items []*model.WorkItem) []string {
	set := map[string]bool{}
	for _, it := range items {
		if it != nil && it.BoardKey != "" {
			set[it.BoardKey] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// annotateWorkQueue 给列表里的任务套上队列位置（Queue）。items 必须已经套好计划字段的派生状态（annotateWorkItems 做过）。
func (s *Store) annotateWorkQueue(ctx context.Context, items []model.WorkItem, now time.Time) error {
	ptrs := make([]*model.WorkItem, len(items))
	for i := range items {
		ptrs[i] = &items[i]
	}
	order, err := s.workModuleOrders(ctx, boardKeysOfItems(ptrs))
	if err != nil {
		return err
	}
	model.ApplyWorkQueue(ptrs, order, now)
	return nil
}

// WorkQueuePick 是回执 next: 行要用的「下一个该做什么」。
type WorkQueuePick struct {
	Seq   int
	Title string
	// Why 是命中的规则（与任务页「下一步」里那一行的理由是同一句）。
	Why string
}

// WorkQueueNext 返回 wf 名下「下一个该做什么」：待办里可以开工、按队列规则排第一的那条；没有候选返回 nil。
// 「名下」按收尾门的口径（gateWhere）：没有指派的算创建者，已指派的算承接者，被拒绝的回到派发者——
// 同一张共享板上别人的任务不会成为「你的下一个」。已被前置挡住、还没到「不早于」的待办不是候选。
// 这是软提示：出错时由调用方当作没有，绝不能拖垮回执。
func (s *Store) WorkQueueNext(ctx context.Context, wf string, now time.Time) (*WorkQueuePick, error) {
	var rows []model.WorkItem
	if err := s.db.WithContext(ctx).Model(&model.WorkItem{}).
		Where(gateWhere, sql.Named("wf", wf)).Where("state = ?", model.WorkStateTodo).
		Order("seq ASC, id ASC").Limit(workQueueNextScan).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	ptrs := make([]*model.WorkItem, len(rows))
	for i := range rows {
		ptrs[i] = &rows[i]
	}
	if err := s.fillWorkSchedulesAt(ctx, ptrs, now); err != nil {
		return nil, err
	}
	order, err := s.workModuleOrders(ctx, boardKeysOfItems(ptrs))
	if err != nil {
		return nil, err
	}
	it, e := model.NextWorkItem(ptrs, order, now)
	if it == nil {
		return nil, nil
	}
	return &WorkQueuePick{Seq: it.Seq, Title: it.Title, Why: e.Why}, nil
}
