package model

// 全文检索索引的三张辅助表（#266 步骤 1b）。索引本体 search_fts 是 FTS5 虚表，由引擎用原始 SQL 建（GORM 管不了虚表）；
// 这三张是它的「户口本」：哪一行源数据对应哪个索引条目、哪些旧条目已经作废、引擎自己的状态。
// 全部是只增的新表，旧版本二进制不认识它们、直接忽略，回滚不受影响；删掉它们不丢任何业务数据（引擎会重新回填）。

// SearchEntry 是定位表：(类型, 源行编号) → 当前有效的 FTS rowid。
// 源行被编辑时索引里写一个新条目（新 rowid），旧 rowid 进 SearchStale；源行被删时定位行删掉、rowid 进 SearchStale。
type SearchEntry struct {
	ID   uint   `gorm:"primaryKey;autoIncrement"`
	Kind string `gorm:"size:16;not null;uniqueIndex:ux_search_entry_ref,priority:1"`
	Ref  string `gorm:"size:128;not null;uniqueIndex:ux_search_entry_ref,priority:2"`
	// FTSRowID 是这一行在 search_fts 里的 rowid：高位是源行的时间（毫秒），低 12 位是同一毫秒内的序号，
	// 所以「按 rowid 倒序」就是「越新越靠前」，宽泛查询可以提前结束。永不复用（见 SearchStale）。
	FTSRowID int64 `gorm:"column:fts_rowid;not null;uniqueIndex:ux_search_entry_rowid"`
	// Rev 是写入索引时源行的版本戳（由 SQL 表达式算出，与对账时算的逐字相同）；对账时对不上就重新加载这一行。
	Rev string `gorm:"size:256;not null;default:''"`
	// Hash 是写入索引的文本（标题、正文、范围词条）的内容摘要：重新加载后摘要没变就不重写索引，
	// 避免与检索无关的字段更新（已读标记、状态位……）把索引写成一堆作废条目。
	Hash string `gorm:"size:32;not null;default:''"`
}

// SearchStale 记下已经作废的 FTS rowid：它们的倒排记录还留在无内容的 FTS 表里（当前 SQLite 3.41 不支持无内容表的 DELETE），
// 靠「定位表里没有它」来屏蔽，并且永远不再被分配给新条目（否则旧版本的词会「复活」在新行上）。累积到一定数量就整体重建。
type SearchStale struct {
	FTSRowID int64 `gorm:"column:fts_rowid;primaryKey;autoIncrement:false"`
}

// SearchState 是引擎的键值状态：索引版本、各类型的回填完成时间、最近一次对账 / 重建的时间等。
type SearchState struct {
	Key   string `gorm:"primaryKey;size:64"`
	Value string `gorm:"size:256;not null;default:''"`
}
