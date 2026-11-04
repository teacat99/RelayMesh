package search

// FTSTable 是全文索引虚表的名字。
const FTSTable = "search_fts"

// CreateFTSSQL 建全文索引虚表。几个选项都是有意的：
//   - content 设为空串（无内容表）：索引里不存原文副本，原文只在业务表里，查询时回源校验；
//   - detail=column：只记「词出现在哪一列」，不记位置，索引体积约为原文的 1.2 倍（完整模式约 1.6 倍）。
//     代价有两个：不支持短语 / NEAR 查询——NewPlan 因此只生成单词条的 AND，短语语义靠原文子串校验；
//     bm25 排序失效（实测所有分数都是 0）——所以不用 bm25，排序由引擎按「标题命中优先、再按时间倒序」完成，
//     而且这样 ORDER BY rowid DESC LIMIT n 可以提前结束，宽泛查询也不用把全部命中算一遍；
//   - columnsize=0：不存每行每列的词数，进一步压缩体积并加快写入；
//   - ascii 分词器：分词在 Go 一侧做完（见包注释），FTS5 只按空格切开。
//
// 三列含义：title 标题类文本（权重高）、body 正文、scope 范围词条（不透明字母数字串，只用于限定可见范围）。
const CreateFTSSQL = "CREATE VIRTUAL TABLE IF NOT EXISTS " + FTSTable +
	" USING fts5(title, body, scope, content='', detail=column, columnsize=0, tokenize='ascii')"
