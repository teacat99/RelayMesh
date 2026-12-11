package store

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/search"
)

// indexRefs 重新加载 refs 对应的源行并同步进索引：行还活着就写入（内容没变只更新版本戳），
// 行没了（被删 / 不再满足存活条件）就撤掉它的条目。一次一个事务，所以前台请求最多等一个批次。
// 加载与写入在同一个事务里：事务期间数据库的唯一连接归本事务，看到的就是这一刻的提交状态，不会「读完源行后源行又被改了」。
func (e *searchEngine) indexRefs(ctx context.Context, src *searchSource, refs []string) error {
	if len(refs) == 0 {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.enabled.Load() {
		return nil
	}
	return e.s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rows, err := src.build(ctx, tx, src, refs)
		if err != nil {
			return err
		}
		live := make(map[string]searchRow, len(rows))
		for _, r := range rows {
			live[r.Ref] = r
		}
		var ents []model.SearchEntry
		if err := tx.Where("kind = ? AND ref IN ?", src.kind, refs).Find(&ents).Error; err != nil {
			return err
		}
		byRef := make(map[string]model.SearchEntry, len(ents))
		for _, en := range ents {
			byRef[en.Ref] = en
		}
		for _, ref := range refs {
			row, isLive := live[ref]
			ent, has := byRef[ref]
			switch {
			case isLive:
				if err := e.putRow(tx, row, ent, has); err != nil {
					return err
				}
			case has:
				if err := e.dropEntry(tx, ent); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// putRow 把一行写进索引。已有条目且文本摘要没变：只更新版本戳；否则写入新的 FTS 行（新 rowid），旧 rowid 记为作废。
func (e *searchEngine) putRow(tx *gorm.DB, row searchRow, ent model.SearchEntry, has bool) error {
	hash := row.hash()
	if has && ent.Hash == hash {
		if ent.Rev == row.FP {
			return nil
		}
		return tx.Model(&model.SearchEntry{}).Where("id = ?", ent.ID).Update("rev", row.FP).Error
	}
	touched := row.Touched
	if has {
		touched = time.Now() // 被编辑过：按「现在」排，越新越靠前
	}
	id, err := e.allocRowID(tx, touched)
	if err != nil {
		return err
	}
	if err := tx.Exec("INSERT INTO "+search.FTSTable+"(rowid, title, body, scope) VALUES (?, ?, ?, ?)",
		id, search.IndexText(row.Title), search.IndexText(row.Body), strings.Join(row.Tokens, " ")).Error; err != nil {
		return err
	}
	if !has {
		return tx.Create(&model.SearchEntry{Kind: row.Kind, Ref: row.Ref, FTSRowID: id, Rev: row.FP, Hash: hash}).Error
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.SearchStale{FTSRowID: ent.FTSRowID}).Error; err != nil {
		return err
	}
	return tx.Model(&model.SearchEntry{}).Where("id = ?", ent.ID).
		Updates(map[string]any{"fts_rowid": id, "rev": row.FP, "hash": hash}).Error
}

// dropEntry 撤掉一个条目：定位行删除，它的 rowid 记为作废（查询时「定位表里没有」就是被屏蔽）。
func (e *searchEngine) dropEntry(tx *gorm.DB, ent model.SearchEntry) error {
	if err := tx.Delete(&model.SearchEntry{}, ent.ID).Error; err != nil {
		return err
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.SearchStale{FTSRowID: ent.FTSRowID}).Error
}

// allocRowID 给一个新条目分配 FTS rowid：高位是时间（毫秒），低 12 位是同一毫秒内的序号，
// 从这个基数起往上探测第一个既不在定位表、也不在作废表里的位置——所以 rowid 永不复用（复用会让旧文本的词「复活」在新行上），
// 又保证「rowid 越大越新」。调用方持有 e.mu。
func (e *searchEngine) allocRowID(tx *gorm.DB, touched time.Time) (int64, error) {
	ms := touched.UnixMilli()
	if ms < 946684800000 { // 2000-01-01 之前的时间戳视为无效（零值时间等）
		ms = time.Now().UnixMilli()
	}
	base := ms << 12
	cand := base
	if h, ok := e.rowHint[base]; ok && h > cand {
		cand = h
	}
	for i := 0; i < 1<<16; i++ {
		var n int64
		if err := tx.Raw("SELECT (SELECT COUNT(*) FROM search_entries WHERE fts_rowid = ?) + (SELECT COUNT(*) FROM search_stales WHERE fts_rowid = ?)",
			cand, cand).Scan(&n).Error; err != nil {
			return 0, err
		}
		if n == 0 {
			if len(e.rowHint) > 4096 {
				e.rowHint = map[int64]int64{}
			}
			e.rowHint[base] = cand + 1
			return cand, nil
		}
		cand++
	}
	return 0, errors.New("全文索引分配 rowid 失败：同一毫秒内的候选位置全部被占用")
}

// reconcileKind 对账一类内容：先撤掉已无源行的条目，再补缺的、再重写版本戳变了的。
// 三步都是库内的集合查询加小批量事务，批次之间让出（pace）；markReady 为 true 时对账完成后记下「该类已回填」。
//
// changed 决定要不要做第三步（比对版本戳）。版本戳里带 length(正文) 一类的项，SQLite 为了数字符得把整段文本（含溢出页）读出来，
// 所以这一步等于把所有带正文的表再读一遍。生产库 11-30 备份副本上按进程读字节数实测：前两步（轻对账）约 92 MB，
// 加上第三步（完整对账）约 189 MB——表行带几 KB 正文，连「只看主键与有没有条目」也要把表的叶子页走一遍。
// 后台的启动 / 30 分钟周期对账只做前两步（changed=false），完整对账 6 小时一次（searchDeepRepairEvery）；
// 刚整体重建完的索引（条目全是新写的）、与启动后第一次对账也不需要比版本戳。
func (e *searchEngine) reconcileKind(ctx context.Context, src *searchSource, pace time.Duration, markReady, changed bool) error {
	db := e.s.db
	var prev string
	for {
		refs, err := src.listOrphans(ctx, db, searchBatchRows)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			break
		}
		if sig := strings.Join(refs, ","); sig == prev {
			return errors.New("全文索引对账没有进展（" + src.kind + " 的孤儿条目撤不掉）")
		} else {
			prev = sig
		}
		if err := e.indexRefs(ctx, src, refs); err != nil {
			return err
		}
		if err := searchPause(ctx, pace); err != nil {
			return err
		}
	}
	lists := []func(context.Context, *gorm.DB, string, int) ([]string, error){src.listMissing}
	if changed {
		lists = append(lists, src.listChanged)
	}
	for _, list := range lists {
		after := ""
		for {
			refs, err := list(ctx, db, after, searchBatchRows)
			if err != nil {
				return err
			}
			if len(refs) == 0 {
				break
			}
			if err := e.indexRefs(ctx, src, refs); err != nil {
				return err
			}
			after = refs[len(refs)-1]
			if err := searchPause(ctx, pace); err != nil {
				return err
			}
		}
	}
	if markReady {
		return e.setState(ctx, searchStateReady+src.kind, strconv.FormatInt(time.Now().UnixMilli(), 10))
	}
	return nil
}

// maybeRebuild 在作废条目累积得够多（不少于最小值、也不少于有效条目数）时整体重建：
// 无内容的 FTS5 表删不掉旧词，只能靠重建回收空间与查询时间。
func (e *searchEngine) maybeRebuild(ctx context.Context, pace time.Duration) error {
	var stale, live int64
	if err := e.s.db.WithContext(ctx).Model(&model.SearchStale{}).Count(&stale).Error; err != nil {
		return err
	}
	if stale < searchStaleRebuildMin {
		return nil
	}
	if err := e.s.db.WithContext(ctx).Model(&model.SearchEntry{}).Count(&live).Error; err != nil {
		return err
	}
	if stale < live {
		return nil
	}
	log.Printf("[search] 作废条目 %d（有效 %d），整体重建全文索引", stale, live)
	return e.rebuild(ctx, pace)
}

// rebuild 清空索引后整体回填。重建期间查询仍可用，只是结果不完整（状态里 Building 为真）。
func (e *searchEngine) rebuild(ctx context.Context, pace time.Duration) error {
	e.rebuilding.Store(true)
	defer e.rebuilding.Store(false)
	e.mu.Lock()
	err := e.resetLocked(ctx)
	e.mu.Unlock()
	if err != nil {
		return err
	}
	for _, src := range searchSources() {
		// 刚清空后回填：条目全是这一刻按源行新写的，比版本戳没有意义（只会白读一遍所有正文）。
		if err := e.reconcileKind(ctx, src, pace, true, false); err != nil {
			return err
		}
	}
	return nil
}

// RebuildSearchIndex 在前台整体重建全文索引（运维与测试用）。
func (s *Store) RebuildSearchIndex(ctx context.Context) error {
	e := s.search
	if e == nil || !s.SearchIndexEnabled() {
		return &SearchUnavailableError{Reason: "disabled"}
	}
	return e.rebuild(ctx, 0)
}

// SearchKindStatus 是一类内容的索引概况。
type SearchKindStatus struct {
	Kind    string `json:"kind"`
	Indexed int64  `json:"indexed"` // 索引里有条目的行数
	Source  int64  `json:"source"`  // 源表里应被索引的行数
	// ReadyAt 是这一类完成回填的时间（Unix 毫秒）；0 = 还没回填完。
	ReadyAt int64 `json:"ready_at"`
}

// SearchIndexStatus 是全文索引的整体状态（运维与 Web 设置页展示用）。
type SearchIndexStatus struct {
	Enabled       bool               `json:"enabled"`
	Available     bool               `json:"available"`
	Reason        string             `json:"reason,omitempty"` // 不可用的原因代码：disabled | env_off | unsupported
	Detail        string             `json:"detail,omitempty"`
	Building      bool               `json:"building"` // 还有类型没回填完（结果可能不完整）
	Rebuilding    bool               `json:"rebuilding"`
	SchemaVersion int                `json:"schema_version"`
	Stale         int64              `json:"stale"`
	Pending       int                `json:"pending"`      // 内存里尚未处理的脏行数
	LastSyncMs    int64              `json:"last_sync_ms"` // 最近一次完整对账完成的时间
	Kinds         []SearchKindStatus `json:"kinds"`
	// PageIndex 是设置里「页面搜索走全文索引」的开关（#266 / 1c；索引不可用时它也照实回显，只是页面会回退）；
	// PageIndexPages 是已经接入这个开关的页面（见 PageSearchWired）。
	PageIndex      bool     `json:"page_index"`
	PageIndexPages []string `json:"page_index_pages"`
}

// SearchStatus 汇总全文索引的状态。关闭或不可用时只返回原因，不做任何计数查询。
func (s *Store) SearchStatus(ctx context.Context) (*SearchIndexStatus, error) {
	e := s.search
	st := &SearchIndexStatus{
		SchemaVersion:  search.SchemaVersion,
		PageIndex:      s.PageSearchViaIndex(ctx),
		PageIndexPages: append([]string{}, PageSearchWired...),
	}
	if e == nil {
		st.Reason = "unsupported"
		return st, nil
	}
	if msg, _ := e.broken.Load().(string); msg != "" {
		st.Reason, st.Detail = "unsupported", msg
		return st, nil
	}
	if e.envOff.Load() {
		st.Reason = "env_off"
		return st, nil
	}
	if !e.enabled.Load() {
		st.Reason = "disabled"
		return st, nil
	}
	st.Enabled, st.Available = true, true
	st.Rebuilding = e.rebuilding.Load()
	e.dirtyMu.Lock()
	for _, set := range e.dirty {
		st.Pending += len(set)
	}
	for range e.unknown {
		st.Pending++
	}
	e.dirtyMu.Unlock()
	db := s.db.WithContext(ctx)
	if err := db.Model(&model.SearchStale{}).Count(&st.Stale).Error; err != nil {
		return nil, err
	}
	if v, err := strconv.ParseInt(e.getState(ctx, searchStateSynced), 10, 64); err == nil {
		st.LastSyncMs = v
	}
	for _, src := range searchSources() {
		ks := SearchKindStatus{Kind: src.kind}
		if err := db.Model(&model.SearchEntry{}).Where("kind = ?", src.kind).Count(&ks.Indexed).Error; err != nil {
			return nil, err
		}
		n, err := src.countLive(ctx, s.db)
		if err != nil {
			return nil, err
		}
		ks.Source = n
		if v, err := strconv.ParseInt(e.getState(ctx, searchStateReady+src.kind), 10, 64); err == nil {
			ks.ReadyAt = v
		}
		if ks.ReadyAt == 0 {
			st.Building = true
		}
		st.Kinds = append(st.Kinds, ks)
	}
	return st, nil
}
