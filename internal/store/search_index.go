package store

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/search"
)

// 全文检索引擎（#266 步骤 1b）。设计与不变量见 .cursor/planning/2026-10-26-266-step1-lexical-index-plan.md，要点：
//
//   - 索引只负责「提议候选」，不是真相：每个命中在交给用户之前都回源重新加载、重新校验文本、重新校验归属（I1）；
//   - 不靠数据库触发器：业务写入经 GORM 回调把受影响的行标成「待重新索引」（内存里的脏集合，不碰数据库），
//     由后台协程批量同步；Search 在查询前先同步已知的脏行，所以「自己刚写完马上搜」总能搜到（I2、读己之写）；
//     回调没覆盖到的写法（原始 SQL、批量更新）由周期性对账兜底：三条集合查询找出缺条目 / 版本戳变了 / 条目已无源行的行；
//   - 全库只有一个数据库连接（SetMaxOpenConns(1)），后台同步只做小批量事务并在批次之间让出，前台查询最多等一个批次（I7）；
//   - 关掉开关（环境变量或设置）就回到原来的行为：不写索引、不处理脏集合、Search 返回「不可用」（I6）。

const (
	// 启动后过多久做第一次回填 / 对账：让出启动阶段的数据库争用。
	// 原先是 3 秒，正好撞上热更新后的冒烟与浏览器重连的第一批请求（原先那一轮是完整对账，生产库备份副本上要读约 189 MB）；错开到 45 秒。
	// 新写入不受影响：脏行由 wake 通道随时处理，这里只是兜底的整库对账。
	searchStartDelay = 45 * time.Second
	// 一次写入后等多久再处理脏集合：合并连续的写入。
	searchDebounce = 300 * time.Millisecond
	// 周期性对账的间隔：兜住回调没覆盖到的写法。这一档只做「轻对账」（撤孤儿 + 补缺条目）。
	// 原先 10 分钟一次完整对账；轻对账在生产库备份副本上仍要读约 92 MB（表行带几 KB 正文，连「只看主键与有没有条目」也要把表的叶子页走一遍），
	// 而它兜的是「绕过回调的写法」这种少见情形，拉长到 30 分钟。
	searchRepairEvery = 30 * time.Minute
	// 完整对账（在轻对账之外再比版本戳，会把所有带正文的表整个再读一遍，比轻对账多读约 97 MB，合计约 189 MB）的间隔。
	// 原先每 10 分钟做一次完整对账：生产机内存紧、页缓存常被挤掉，每轮都是读盘，还和用户请求抢唯一的库连接（#346）。
	// 索引只负责提议候选、命中回源重校验，所以「绕过回调的写法」晚几个小时才被索引到只影响召回，不影响正确性。
	searchDeepRepairEvery = 6 * time.Hour
	// 后台批次之间的让出时间：给前台请求让出唯一的数据库连接。
	searchPace = 5 * time.Millisecond
	// 一批最多处理的源行数。
	searchBatchRows = 100
	// 某类内容的脏集合超过这个数量就不再逐条记，改成「这一类要整体对账」。
	searchDirtyCap = 5000
	// 作废条目累积到多少、并且不少于有效条目数时整体重建索引。
	searchStaleRebuildMin = 2000

	searchEnvSwitch  = "RELAYMESH_SEARCH_INDEX"
	searchSettingKey = "search.index.enabled"

	searchStateVersion = "index_version"
	searchStateSynced  = "last_sync_ms"
	searchStateReady   = "ready." // + 类型：该类内容回填完成的时间
)

// SearchUnavailableError 表示全文索引现在不能用；Reason 是给调用方分支用的稳定代码。
type SearchUnavailableError struct {
	Reason string // disabled | env_off | unsupported | error
	Detail string
}

func (e *SearchUnavailableError) Error() string {
	if e.Detail != "" {
		return "全文检索不可用（" + e.Reason + "）：" + e.Detail
	}
	return "全文检索不可用（" + e.Reason + "）"
}

// IsSearchUnavailable 报告 err 是否是「全文索引不可用」。
func IsSearchUnavailable(err error) bool {
	var u *SearchUnavailableError
	return errors.As(err, &u)
}

type searchEngine struct {
	s *Store

	enabled atomic.Bool  // 开关是否打开（环境变量与设置共同决定）
	envOff  atomic.Bool  // 环境变量强制关闭：设置里再打开也无效
	broken  atomic.Value // string：FTS5 建不出来等原因；空串 = 可用

	// mu 串行化所有「写索引」的事务（含 rowid 分配与重建）。后台协程与前台读己之写都走它。
	mu sync.Mutex
	// rowHint 记下每个 rowid 基数下一个可能空闲的位置：同一毫秒里大批行进索引时，探测不会退化成二次方。
	rowHint map[int64]int64

	dirtyMu sync.Mutex
	dirty   map[string]map[string]struct{}
	unknown map[string]bool
	wake    chan struct{}

	workerMu sync.Mutex
	cancel   context.CancelFunc
	done     chan struct{}

	rebuilding atomic.Bool

	// startDelay 是启动后第一次对账前的等待（默认 searchStartDelay）。放在引擎上而不是做成包级变量：
	// 测试要把它缩到几百毫秒，必须在 StartSearchIndexer 之前设置、不会和别的测试里已在跑的后台协程抢同一个变量。
	startDelay time.Duration
}

func (s *Store) initSearch(ctx context.Context) {
	e := &searchEngine{
		s:          s,
		rowHint:    map[int64]int64{},
		dirty:      map[string]map[string]struct{}{},
		unknown:    map[string]bool{},
		wake:       make(chan struct{}, 1),
		startDelay: searchStartDelay,
	}
	e.broken.Store("")
	s.search = e
	e.registerCallbacks()

	switch strings.ToLower(strings.TrimSpace(os.Getenv(searchEnvSwitch))) {
	case "off", "0", "false", "no", "disabled":
		e.envOff.Store(true)
		return
	}
	enabled := true
	if v, ok := s.searchSetting(ctx); ok {
		enabled = v
	}
	if !enabled {
		return
	}
	if err := e.activate(ctx); err != nil {
		log.Printf("[search] 全文索引不可用，已关闭（旧的 LIKE 检索照常工作）: %v", err)
		return
	}
}

// activate 建好虚表、核对索引版本，并把开关打开。
func (e *searchEngine) activate(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureSchema(ctx); err != nil {
		e.broken.Store(err.Error())
		return err
	}
	e.broken.Store("")
	e.enabled.Store(true)
	return nil
}

// ensureSchema 建 FTS5 虚表；索引文本约定的版本不一致（升级后规则变了）就整体作废重建。调用方持有 e.mu。
func (e *searchEngine) ensureSchema(ctx context.Context) error {
	db := e.s.db.WithContext(ctx)
	if err := db.Exec(search.CreateFTSSQL).Error; err != nil {
		return fmt.Errorf("建全文索引虚表失败（SQLite 需要 FTS5）: %w", err)
	}
	want := strconv.Itoa(search.SchemaVersion)
	if e.getState(ctx, searchStateVersion) == want {
		return nil
	}
	if err := e.resetLocked(ctx); err != nil {
		return err
	}
	return e.setState(ctx, searchStateVersion, want)
}

// resetLocked 清空整个索引（虚表重建、定位表与作废表清空、回填标记清除）。调用方持有 e.mu。
func (e *searchEngine) resetLocked(ctx context.Context) error {
	err := e.s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("DROP TABLE IF EXISTS " + search.FTSTable).Error; err != nil {
			return err
		}
		if err := tx.Exec(search.CreateFTSSQL).Error; err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM search_entries").Error; err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM search_stales").Error; err != nil {
			return err
		}
		return tx.Exec("DELETE FROM search_states WHERE key LIKE ?", searchStateReady+"%").Error
	})
	if err == nil {
		e.rowHint = map[int64]int64{}
	}
	return err
}

func (e *searchEngine) getState(ctx context.Context, key string) string {
	var st model.SearchState
	if err := e.s.db.WithContext(ctx).Where("key = ?", key).Limit(1).Find(&st).Error; err != nil {
		return ""
	}
	return st.Value
}

func (e *searchEngine) setState(ctx context.Context, key, value string) error {
	return e.s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value"}),
	}).Create(&model.SearchState{Key: key, Value: value}).Error
}

// searchSetting 读设置里的开关；没设过返回 ok=false（按默认开启）。
func (s *Store) searchSetting(ctx context.Context) (enabled bool, ok bool) {
	var rec model.SystemSetting
	if err := s.db.WithContext(ctx).Where("key = ?", searchSettingKey).Limit(1).Find(&rec).Error; err != nil || rec.Key == "" {
		return false, false
	}
	switch strings.TrimSpace(rec.Value) {
	case "0", "false", "off":
		return false, true
	}
	return true, true
}

// SearchIndexEnabled 报告全文索引当前是否在工作（开关打开且引擎可用）。
func (s *Store) SearchIndexEnabled() bool {
	e := s.search
	return e != nil && e.enabled.Load() && e.broken.Load().(string) == ""
}

// SetSearchIndexEnabled 打开或关闭全文索引（持久化到设置，立即生效）。
// 关闭只是停止维护与使用，索引数据保留；再打开时由后台对账补齐关闭期间的变化。
// 环境变量 RELAYMESH_SEARCH_INDEX=off 强制关闭时，打开会返回错误。
func (s *Store) SetSearchIndexEnabled(ctx context.Context, on bool) error {
	e := s.search
	if e == nil {
		return &SearchUnavailableError{Reason: "error", Detail: "引擎未初始化"}
	}
	if on && e.envOff.Load() {
		return &SearchUnavailableError{Reason: "env_off", Detail: "环境变量 " + searchEnvSwitch + " 强制关闭了全文索引"}
	}
	val := "0"
	if on {
		val = "1"
	}
	if err := s.db.WithContext(ctx).Save(&model.SystemSetting{Key: searchSettingKey, Value: val}).Error; err != nil {
		return err
	}
	if !on {
		e.enabled.Store(false)
		e.dirtyMu.Lock()
		e.dirty = map[string]map[string]struct{}{}
		e.unknown = map[string]bool{}
		e.dirtyMu.Unlock()
		return nil
	}
	if err := e.activate(ctx); err != nil {
		return &SearchUnavailableError{Reason: "unsupported", Detail: err.Error()}
	}
	// 关闭期间的变化没有被记录：全部类型整体对账一次。
	e.markAllUnknown()
	return nil
}

// ---- GORM 回调：把受影响的行标成「待重新索引」 ----

// searchTableKinds 是会触发标记的表。
var searchTableKinds = map[string]string{
	"project_docs":      SearchKindDoc,
	"work_items":        SearchKindTask,
	"confirm_items":     SearchKindConfirm,
	"feedback_sessions": SearchKindSession,
	"queued_feedbacks":  SearchKindMessage,
	"chat_messages":     SearchKindChat,
}

func (e *searchEngine) registerCallbacks() {
	cb := e.s.db.Callback()
	_ = cb.Create().After("gorm:create").Register("relaymesh:search:create", func(tx *gorm.DB) { e.onWrite(tx, true) })
	_ = cb.Update().After("gorm:update").Register("relaymesh:search:update", func(tx *gorm.DB) { e.onWrite(tx, false) })
	_ = cb.Delete().After("gorm:delete").Register("relaymesh:search:delete", func(tx *gorm.DB) { e.onWrite(tx, false) })
}

// onWrite 只改内存里的脏集合，绝不访问数据库：它在业务事务内部被调用，数据库只有一个连接。
func (e *searchEngine) onWrite(tx *gorm.DB, create bool) {
	if tx.Error != nil || tx.Statement == nil || !e.enabled.Load() {
		return
	}
	kind, ok := searchTableKinds[tx.Statement.Table]
	if !ok {
		return
	}
	refs, exact := searchStatementRefs(tx, create)
	switch {
	case exact:
		e.markDirty(kind, refs, false)
	case create:
		// 创建却没有拿到主键（冲突时被忽略的插入）：没有新行，什么也不用做。
	default:
		e.markDirty(kind, nil, true)
	}
}

func (e *searchEngine) markDirty(kind string, refs []string, unknown bool) {
	e.dirtyMu.Lock()
	if unknown {
		e.unknown[kind] = true
	}
	if len(refs) > 0 && !e.unknown[kind] {
		set := e.dirty[kind]
		if set == nil {
			set = map[string]struct{}{}
			e.dirty[kind] = set
		}
		for _, r := range refs {
			set[r] = struct{}{}
		}
		if len(set) > searchDirtyCap {
			delete(e.dirty, kind)
			e.unknown[kind] = true
		}
	}
	e.dirtyMu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *searchEngine) markAllUnknown() {
	e.dirtyMu.Lock()
	for _, k := range SearchKinds {
		e.unknown[k] = true
		delete(e.dirty, k)
	}
	e.dirtyMu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// takeDirty 取走（并清空）指定类型的脏集合；withUnknown 为 false 时「整体对账」标记留给后台。
func (e *searchEngine) takeDirty(kinds []string, withUnknown bool) (exact map[string][]string, unknown []string) {
	e.dirtyMu.Lock()
	defer e.dirtyMu.Unlock()
	exact = map[string][]string{}
	for _, k := range kinds {
		if e.unknown[k] {
			if withUnknown {
				unknown = append(unknown, k)
				delete(e.unknown, k)
				delete(e.dirty, k) // 整体对账会覆盖它们
			}
			continue
		}
		if set := e.dirty[k]; len(set) > 0 {
			refs := make([]string, 0, len(set))
			for r := range set {
				refs = append(refs, r)
			}
			exact[k] = refs
			delete(e.dirty, k)
		}
	}
	return exact, unknown
}

// 把标识 id 的主键条件识别出来：ReflectValue 里的主键、或 WHERE 里钉死主键的等值 / IN 条件。
// 识别不出来（批量条件更新、原始 SQL）就返回 exact=false，由整体对账兜底。
func searchStatementRefs(tx *gorm.DB, create bool) (refs []string, exact bool) {
	st := tx.Statement
	if st.Schema != nil && st.Schema.PrioritizedPrimaryField != nil && st.ReflectValue.IsValid() {
		field := st.Schema.PrioritizedPrimaryField
		rv := reflect.Indirect(st.ReflectValue)
		switch rv.Kind() {
		case reflect.Struct:
			if v, zero := field.ValueOf(st.Context, rv); !zero {
				return []string{fmt.Sprint(v)}, true
			}
		case reflect.Slice, reflect.Array:
			all := rv.Len() > 0
			var got []string
			for i := 0; i < rv.Len(); i++ {
				el := reflect.Indirect(rv.Index(i))
				if el.Kind() != reflect.Struct {
					all = false
					break
				}
				v, zero := field.ValueOf(st.Context, el)
				if zero {
					all = false
					continue
				}
				got = append(got, fmt.Sprint(v))
			}
			if all || (create && len(got) > 0) {
				return got, true
			}
		}
	}
	if create {
		return nil, false
	}
	return searchWhereIDs(st)
}

func searchWhereIDs(st *gorm.Statement) ([]string, bool) {
	c, ok := st.Clauses["WHERE"]
	if !ok {
		return nil, false
	}
	w, ok := c.Expression.(clause.Where)
	if !ok {
		return nil, false
	}
	pk := "id"
	if st.Schema != nil && st.Schema.PrioritizedPrimaryField != nil {
		pk = st.Schema.PrioritizedPrimaryField.DBName
	}
	var ids []string
	found := false
	for _, ex := range w.Exprs {
		switch v := ex.(type) {
		case clause.Eq:
			if searchIsPKColumn(v.Column, pk) {
				ids = append(ids, searchFlatten(v.Value)...)
				found = true
			}
		case clause.IN:
			if searchIsPKColumn(v.Column, pk) {
				for _, x := range v.Values {
					ids = append(ids, searchFlatten(x)...)
				}
				found = true
			}
		case clause.Expr:
			if vals, ok := searchExprIDs(v, pk); ok {
				ids = append(ids, vals...)
				found = true
			}
		case clause.OrConditions:
			// 有 OR：受影响的行不止被钉死的那几个，放弃识别。
			return nil, false
		}
	}
	return ids, found && len(ids) > 0
}

func searchIsPKColumn(c any, pk string) bool {
	switch x := c.(type) {
	case string:
		return x == pk || strings.HasSuffix(x, "."+pk)
	case clause.Column:
		return x.Name == pk || x.Name == clause.PrimaryKey
	}
	return false
}

var searchPKExprRe = regexp.MustCompile("^(?:[\\w\"`]+\\.)?[\"`]?id[\"`]?\\s*(?:=\\s*\\?|in\\s*\\(?\\s*\\?\\s*\\)?)(?:\\s+and\\b.*)?$")

// searchExprIDs 识别 Where("id = ?", x) / Where("id IN ?", xs) 这类以主键条件开头的表达式（后面只允许 AND 连接别的条件）。
func searchExprIDs(v clause.Expr, pk string) ([]string, bool) {
	if pk != "id" || len(v.Vars) == 0 {
		return nil, false
	}
	sql := strings.ToLower(strings.Join(strings.Fields(v.SQL), " "))
	if strings.Contains(sql, " or ") || !searchPKExprRe.MatchString(sql) {
		return nil, false
	}
	return searchFlatten(v.Vars[0]), true
}

// searchFlatten 把条件值（标量或任意切片）展开成 ref 文本。
func searchFlatten(v any) []string {
	rv := reflect.ValueOf(v)
	for rv.IsValid() && (rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return nil
	}
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		out := make([]string, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out = append(out, searchFlatten(rv.Index(i).Interface())...)
		}
		return out
	}
	return []string{fmt.Sprint(rv.Interface())}
}

// ---- 后台协程 ----

// StartSearchIndexer 启动后台索引协程：启动后回填 / 对账一次，之后处理脏集合并周期性对账。幂等。
func (s *Store) StartSearchIndexer(parent context.Context) {
	e := s.search
	if e == nil {
		return
	}
	e.workerMu.Lock()
	defer e.workerMu.Unlock()
	if e.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	e.cancel = cancel
	e.done = make(chan struct{})
	go e.run(ctx, e.done)
}

// StopSearchIndexer 停止后台协程并等它退出。幂等。
func (s *Store) StopSearchIndexer() {
	e := s.search
	if e == nil {
		return
	}
	e.workerMu.Lock()
	cancel, done := e.cancel, e.done
	e.cancel, e.done = nil, nil
	e.workerMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (e *searchEngine) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	start := time.NewTimer(e.startDelay)
	defer start.Stop()
	repair := time.NewTicker(searchRepairEvery)
	defer repair.Stop()
	deep := time.NewTicker(searchDeepRepairEvery)
	defer deep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-start.C:
			// 启动后只做轻对账：回填缺的条目、撤掉孤儿；版本戳比对留给 6 小时一次的完整对账（见 searchDeepRepairEvery）。
			e.guard("启动对账", func() error { return e.syncAll(ctx, searchPace, false) })
		case <-repair.C:
			e.guard("周期对账", func() error { return e.syncAll(ctx, searchPace, false) })
		case <-deep.C:
			e.guard("完整对账", func() error { return e.syncAll(ctx, searchPace, true) })
		case <-e.wake:
			select {
			case <-ctx.Done():
				return
			case <-time.After(searchDebounce):
			}
			e.guard("处理脏行", func() error { return e.drain(ctx, SearchKinds, true, searchPace) })
		}
	}
}

// guard 运行一段后台工作：panic 与错误只记日志，不让后台协程把 Hub 带崩。
func (e *searchEngine) guard(what string, fn func() error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[search] %s时发生 panic: %v", what, r)
		}
	}()
	if !e.enabled.Load() || e.broken.Load().(string) != "" {
		return
	}
	if err := fn(); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("[search] %s失败: %v", what, err)
	}
}

// SyncSearchIndex 在前台把索引整体追到最新：处理脏行并对账全部类型（测试、运维命令、查询前的强制同步用）。
func (s *Store) SyncSearchIndex(ctx context.Context) error {
	e := s.search
	if e == nil || !s.SearchIndexEnabled() {
		return &SearchUnavailableError{Reason: "disabled"}
	}
	return e.syncAll(ctx, 0, true)
}

// syncAll 处理脏行、对账全部类型、必要时整体重建。pace 是批次之间的让出时间（前台调用传 0）。
// deep 为真时对账里还要比版本戳（把所有带正文的表读一遍，贵）；后台的启动 / 10 分钟周期对账传 false，见 reconcileKind。
func (e *searchEngine) syncAll(ctx context.Context, pace time.Duration, deep bool) error {
	if err := e.drain(ctx, SearchKinds, true, pace); err != nil {
		return err
	}
	for _, src := range searchSources() {
		if err := e.reconcileKind(ctx, src, pace, true, deep); err != nil {
			return err
		}
	}
	_ = e.setState(ctx, searchStateSynced, strconv.FormatInt(time.Now().UnixMilli(), 10))
	return e.maybeRebuild(ctx, pace)
}

// drain 把指定类型的脏集合同步进索引。withUnknown 为 true 时「整体对账」标记也一并处理。
func (e *searchEngine) drain(ctx context.Context, kinds []string, withUnknown bool, pace time.Duration) error {
	exact, unknown := e.takeDirty(kinds, withUnknown)
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, kind := range kinds {
		refs := exact[kind]
		src := searchSourceOf(kind)
		if src == nil {
			continue
		}
		for len(refs) > 0 {
			n := min(len(refs), searchBatchRows)
			if err := e.indexRefs(ctx, src, refs[:n]); err != nil {
				// 没处理成功的重新放回脏集合，下一轮再试。
				e.markDirty(kind, refs, false)
				keep(err)
				break
			}
			refs = refs[n:]
			if err := searchPause(ctx, pace); err != nil {
				e.markDirty(kind, refs, false)
				return err
			}
		}
	}
	for _, kind := range unknown {
		src := searchSourceOf(kind)
		if src == nil {
			continue
		}
		// 脏集合溢出（记不下逐条的变化）才会走到这里：这是需要比版本戳的深度修复，保持完整对账。
		if err := e.reconcileKind(ctx, src, pace, false, true); err != nil {
			e.markDirty(kind, nil, true)
			keep(err)
		}
	}
	return firstErr
}

func searchPause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
